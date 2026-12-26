// Package diagnose turns a Pod and its Events into a plain-English
// explanation of why the pod is not healthy. It is pure: no cluster
// access, no clock of its own. Callers fetch the objects, rules read them.
package diagnose

import (
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// Confidence says how sure a rule is about its diagnosis. Rules run in
// order and the first match wins, so ordering carries most of the weight;
// confidence is for the reader, and for JSON consumers.
type Confidence string

const (
	High   Confidence = "high"
	Medium Confidence = "medium"
	Low    Confidence = "low"
)

// Diagnosis is one explanation: a short human summary, the evidence it
// rests on, and concrete next steps.
type Diagnosis struct {
	// Code is a stable machine-readable identifier (e.g. "oom_killed").
	// Titles are for humans and may be reworded; codes will not change.
	Code       string     `json:"code"`
	Container  string     `json:"container,omitempty"`
	Title      string     `json:"title"`
	Summary    string     `json:"summary"`
	Confidence Confidence `json:"confidence"`
	Healthy    bool       `json:"healthy"`
	Evidence   []string   `json:"evidence,omitempty"`
	Try        []string   `json:"try,omitempty"`
}

// Input is everything a rule may look at.
type Input struct {
	Pod    *corev1.Pod
	Events []corev1.Event // events for this pod, any order
	Now    time.Time
}

// Rule is one diagnosis check. Diagnose returns ok=false when the rule
// does not apply, so the next rule gets its turn.
type Rule interface {
	Diagnose(in Input) (Diagnosis, bool)
}

type ruleFunc func(Input) (Diagnosis, bool)

func (f ruleFunc) Diagnose(in Input) (Diagnosis, bool) { return f(in) }

// Diagnoser runs an ordered rule set.
type Diagnoser struct {
	rules []Rule
}

// New returns a Diagnoser with the built-in rules, most specific first.
// Order matters: an OOMKilled container also crash-loops, and the OOM
// explanation is the useful one, so it is checked first.
func New() *Diagnoser {
	return &Diagnoser{rules: []Rule{
		ruleFunc(evicted),
		ruleFunc(nodeLost),
		ruleFunc(terminating),
		ruleFunc(oomKilled),
		ruleFunc(imagePull),
		ruleFunc(configError),
		ruleFunc(initContainer),
		ruleFunc(crashLoop),
		ruleFunc(pending),
		ruleFunc(pendingAssigned),
		ruleFunc(probeFailure),
		ruleFunc(terminalFailed),
		ruleFunc(completed),
		ruleFunc(runningNotReady),
		ruleFunc(healthy),
	}}
}

// Diagnose explains the pod. The healthy rule always matches, so this
// never returns an empty Diagnosis for a non-nil pod.
func (d *Diagnoser) Diagnose(in Input) Diagnosis {
	if in.Now.IsZero() {
		in.Now = time.Now()
	}
	for _, r := range d.rules {
		if diag, ok := r.Diagnose(in); ok {
			return diag
		}
	}
	return Diagnosis{
		Code:       "no_diagnosis",
		Title:      "No clear diagnosis",
		Summary:    fmt.Sprintf("Pod %s is %s and no rule matched. Look at the events below.", in.Pod.Name, in.Pod.Status.Phase),
		Confidence: Low,
		Evidence:   eventLines(in.Events, 5),
		Try:        []string{describeCmd(in.Pod), logsCmd(in.Pod, "")},
	}
}

// --- shared helpers -------------------------------------------------------

func describeCmd(p *corev1.Pod) string {
	return fmt.Sprintf("kubectl describe pod %s -n %s", p.Name, p.Namespace)
}

func logsCmd(p *corev1.Pod, container string) string {
	if container != "" {
		return fmt.Sprintf("kubectl logs %s -n %s -c %s --previous", p.Name, p.Namespace, container)
	}
	return fmt.Sprintf("kubectl logs %s -n %s --previous", p.Name, p.Namespace)
}

// logsCmdCurrent is for a terminated container: its logs are the current
// logs, --previous would ask for a run that may not exist.
func logsCmdCurrent(p *corev1.Pod, container string) string {
	if container != "" {
		return fmt.Sprintf("kubectl logs %s -n %s -c %s", p.Name, p.Namespace, container)
	}
	return fmt.Sprintf("kubectl logs %s -n %s", p.Name, p.Namespace)
}

// allStatuses returns init + regular container statuses, init first.
func allStatuses(p *corev1.Pod) []corev1.ContainerStatus {
	out := make([]corev1.ContainerStatus, 0, len(p.Status.InitContainerStatuses)+len(p.Status.ContainerStatuses))
	out = append(out, p.Status.InitContainerStatuses...)
	out = append(out, p.Status.ContainerStatuses...)
	return out
}

func specContainer(p *corev1.Pod, name string) *corev1.Container {
	for i := range p.Spec.InitContainers {
		if p.Spec.InitContainers[i].Name == name {
			return &p.Spec.InitContainers[i]
		}
	}
	for i := range p.Spec.Containers {
		if p.Spec.Containers[i].Name == name {
			return &p.Spec.Containers[i]
		}
	}
	return nil
}

// sortedEvents returns events oldest-first without mutating the input.
func sortedEvents(events []corev1.Event) []corev1.Event {
	out := append([]corev1.Event(nil), events...)
	sort.SliceStable(out, func(i, j int) bool {
		return eventTime(out[i]).Before(eventTime(out[j]))
	})
	return out
}

func eventTime(e corev1.Event) time.Time {
	// Series/EventTime are the newer fields; LastTimestamp is legacy.
	// Take whichever is latest so recency checks see the freshest signal.
	latest := e.FirstTimestamp.Time
	for _, t := range []time.Time{e.LastTimestamp.Time, e.EventTime.Time} {
		if t.After(latest) {
			latest = t
		}
	}
	if e.Series != nil && e.Series.LastObservedTime.Time.After(latest) {
		latest = e.Series.LastObservedTime.Time
	}
	return latest
}

// eventLines renders the last n events as "Reason: message (xCount)".
func eventLines(events []corev1.Event, n int) []string {
	sorted := sortedEvents(events)
	if len(sorted) > n {
		sorted = sorted[len(sorted)-n:]
	}
	lines := make([]string, 0, len(sorted))
	for _, e := range sorted {
		line := e.Reason + ": " + strings.TrimSpace(e.Message)
		if e.Count > 1 {
			line += fmt.Sprintf(" (x%d)", e.Count)
		}
		lines = append(lines, line)
	}
	return lines
}

// findEvents returns events whose reason matches any of reasons,
// oldest first. API list order is not chronological, so callers that
// take the last element as "newest" depend on this sort.
func findEvents(events []corev1.Event, reasons ...string) []corev1.Event {
	var out []corev1.Event
	for _, e := range sortedEvents(events) {
		for _, r := range reasons {
			if e.Reason == r {
				out = append(out, e)
			}
		}
	}
	return out
}

func age(p *corev1.Pod, now time.Time) string {
	d := now.Sub(p.CreationTimestamp.Time)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// totalRestarts counts app containers only; init restarts are a
// different story and would inflate the healthy summary.
func totalRestarts(p *corev1.Pod) int32 {
	var n int32
	for _, cs := range p.Status.ContainerStatuses {
		n += cs.RestartCount
	}
	return n
}

// humanDuration renders a duration the way age does, for ready-duration
// and stuck-terminating messages.
func humanDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}
