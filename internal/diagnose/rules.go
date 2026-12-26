package diagnose

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// evicted: pod was kicked off its node, usually memory/disk pressure.
func evicted(in Input) (Diagnosis, bool) {
	p := in.Pod
	if p.Status.Phase != corev1.PodFailed || p.Status.Reason != "Evicted" {
		return Diagnosis{}, false
	}
	ev := []string{"phase: Failed, reason: Evicted"}
	if p.Status.Message != "" {
		ev = append(ev, "message: "+p.Status.Message)
	}
	ev = append(ev, eventLines(in.Events, 3)...)
	return Diagnosis{
		Title:      "Evicted from its node",
		Summary:    fmt.Sprintf("Pod %s was evicted — the node ran short of memory or disk and kubelet chose this pod to remove. A replacement should be scheduled by its controller; if this is a bare pod, nothing will recreate it.", p.Name),
		Confidence: High,
		Evidence:   ev,
		Try: []string{
			"kubectl describe node " + nodeName(p) + "  # check MemoryPressure / DiskPressure",
			"Set memory requests close to real usage so kubelet evicts someone else first",
			describeCmd(p),
		},
	}, true
}

// nodeLost: node stopped reporting; pod is stuck in a Terminating limbo.
func nodeLost(in Input) (Diagnosis, bool) {
	p := in.Pod
	if p.Status.Reason != "NodeLost" && len(findEvents(in.Events, "NodeLost", "NodeNotReady")) == 0 {
		return Diagnosis{}, false
	}
	if p.Status.Reason != "NodeLost" && p.DeletionTimestamp == nil {
		return Diagnosis{}, false
	}
	return Diagnosis{
		Title:      "Node lost",
		Summary:    fmt.Sprintf("The node running %s stopped reporting to the control plane, so the pod's real state is unknown. It will be force-deleted after the eviction timeout if the node does not come back.", p.Name),
		Confidence: High,
		Evidence:   append([]string{"node: " + nodeName(p)}, eventLines(findEvents(in.Events, "NodeLost", "NodeNotReady"), 3)...),
		Try: []string{
			"kubectl get node " + nodeName(p),
			"Check the node itself (cloud console / kubelet) before force-deleting the pod",
		},
	}, true
}

// oomKilled: a container was killed for exceeding its memory limit.
// Checked before crashLoop because OOM is the root cause there.
func oomKilled(in Input) (Diagnosis, bool) {
	p := in.Pod
	for _, cs := range allStatuses(p) {
		term := lastTermination(cs)
		if term == nil || term.Reason != "OOMKilled" {
			continue
		}
		ev := []string{
			fmt.Sprintf("container %s last terminated: OOMKilled, exit code %d", cs.Name, term.ExitCode),
			fmt.Sprintf("restarts: %d", cs.RestartCount),
		}
		limit := ""
		if c := specContainer(p, cs.Name); c != nil {
			if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
				limit = q.String()
				ev = append(ev, "memory limit: "+limit)
			}
		}
		summary := fmt.Sprintf("Container %s ran out of memory and the kernel killed it (OOMKilled).", cs.Name)
		if limit != "" {
			summary += fmt.Sprintf(" Its memory limit is %s — the app needs more than that, or it has a leak.", limit)
		} else {
			summary += " It has no memory limit set, so it was killed under node memory pressure."
		}
		return Diagnosis{
			Title:      "OOMKilled — out of memory",
			Summary:    summary,
			Confidence: High,
			Evidence:   ev,
			Try: []string{
				"kubectl top pod " + p.Name + " -n " + p.Namespace + "  # current usage, if metrics-server is installed",
				"Raise the memory limit, or fix the leak if usage grows without bound",
				logsCmd(p, cs.Name),
			},
		}, true
	}
	return Diagnosis{}, false
}

// imagePull: ImagePullBackOff / ErrImagePull / InvalidImageName.
func imagePull(in Input) (Diagnosis, bool) {
	p := in.Pod
	for _, cs := range allStatuses(p) {
		if cs.State.Waiting == nil {
			continue
		}
		reason := cs.State.Waiting.Reason
		if reason != "ImagePullBackOff" && reason != "ErrImagePull" && reason != "InvalidImageName" {
			continue
		}
		image := cs.Image
		if c := specContainer(p, cs.Name); c != nil && c.Image != "" {
			image = c.Image
		}
		msg := cs.State.Waiting.Message
		cause, try := imagePullCause(msg, image)
		ev := []string{
			fmt.Sprintf("container %s waiting: %s", cs.Name, reason),
			"image: " + image,
		}
		if msg != "" {
			ev = append(ev, "kubelet says: "+msg)
		}
		ev = append(ev, eventLines(findEvents(in.Events, "Failed"), 2)...)
		return Diagnosis{
			Title:      "Cannot pull the image (" + reason + ")",
			Summary:    fmt.Sprintf("Kubelet cannot pull %s for container %s. %s", image, cs.Name, cause),
			Confidence: High,
			Evidence:   ev,
			Try:        try,
		}, true
	}
	return Diagnosis{}, false
}

func imagePullCause(msg, image string) (string, []string) {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "not found") || strings.Contains(lower, "manifest unknown") || strings.Contains(lower, "name unknown"):
		return "The registry says that image or tag does not exist — usually a typo in the tag, or the image was never pushed.",
			[]string{"Check the tag exists: the image reference is " + image, "Fix the tag in the Deployment/Helm values and redeploy"}
	case strings.Contains(lower, "unauthorized") || strings.Contains(lower, "denied") || strings.Contains(lower, "authentication required") || strings.Contains(lower, "pull access denied"):
		return "The registry refused access. This is a private image and the pod has no working pull secret for it.",
			[]string{
				"kubectl get secret -n <namespace>  # is there a docker-registry secret?",
				"Add imagePullSecrets to the pod spec (or the ServiceAccount), and check the credentials have not expired",
			}
	case strings.Contains(lower, "invalidimagename") || strings.Contains(lower, "invalid reference"):
		return "The image name itself is malformed.",
			[]string{"Fix the image reference: " + image}
	default:
		return "The pull keeps failing and kubelet is backing off between retries. The kubelet message in the evidence usually names the exact cause.",
			[]string{"Check the tag exists and, for private registries, that imagePullSecrets is set and valid", "Check node network/DNS access to the registry"}
	}
}

// configError: CreateContainerConfigError — missing ConfigMap/Secret/key.
func configError(in Input) (Diagnosis, bool) {
	p := in.Pod
	for _, cs := range allStatuses(p) {
		if cs.State.Waiting == nil || cs.State.Waiting.Reason != "CreateContainerConfigError" {
			continue
		}
		msg := cs.State.Waiting.Message
		ev := []string{fmt.Sprintf("container %s waiting: CreateContainerConfigError", cs.Name)}
		if msg != "" {
			ev = append(ev, "kubelet says: "+msg)
		}
		return Diagnosis{
			Title:      "Missing ConfigMap or Secret",
			Summary:    fmt.Sprintf("Container %s cannot start because a ConfigMap, Secret, or key it references does not exist. The kubelet message names the missing object — create it in namespace %s, or fix the reference.", cs.Name, p.Namespace),
			Confidence: High,
			Evidence:   ev,
			Try: []string{
				"kubectl get configmap,secret -n " + p.Namespace,
				"If it is managed by External Secrets / sealed-secrets, check that sync first",
				describeCmd(p),
			},
		}, true
	}
	return Diagnosis{}, false
}

// initContainer: an init container is failing or stuck, so the app
// containers never start.
func initContainer(in Input) (Diagnosis, bool) {
	p := in.Pod
	for _, cs := range p.Status.InitContainerStatuses {
		if cs.State.Running != nil || (cs.State.Terminated != nil && cs.State.Terminated.ExitCode == 0) {
			continue
		}
		// Still waiting its turn behind an earlier init container is normal
		// only if that earlier one is the problem; the first non-done init
		// container is the one to blame.
		ev := []string{fmt.Sprintf("init container %s: %s", cs.Name, stateText(cs))}
		if term := lastTermination(cs); term != nil {
			ev = append(ev, fmt.Sprintf("last exit code: %d (%s), restarts: %d", term.ExitCode, term.Reason, cs.RestartCount))
		}
		ev = append(ev, eventLines(in.Events, 3)...)
		return Diagnosis{
			Title:      "Init container " + cs.Name + " is not finishing",
			Summary:    fmt.Sprintf("Init container %s has not completed, so the app containers have not started yet. Init containers run to completion in order — fix this one's failure and the pod proceeds.", cs.Name),
			Confidence: High,
			Evidence:   ev,
			Try: []string{
				logsCmd(p, cs.Name),
				"If it waits on a dependency (DB, migration, DNS), check that dependency is actually reachable",
				describeCmd(p),
			},
		}, true
	}
	return Diagnosis{}, false
}

// crashLoop: CrashLoopBackOff, or repeated non-zero exits.
func crashLoop(in Input) (Diagnosis, bool) {
	p := in.Pod
	for _, cs := range p.Status.ContainerStatuses {
		waiting := cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff"
		term := lastTermination(cs)
		repeated := term != nil && term.ExitCode != 0 && cs.RestartCount >= 2
		if !waiting && !repeated {
			continue
		}
		ev := []string{fmt.Sprintf("container %s restarts: %d", cs.Name, cs.RestartCount)}
		exit := ""
		if term != nil {
			ev = append(ev, fmt.Sprintf("last termination: %s, exit code %d", term.Reason, term.ExitCode))
			exit = exitCodeHint(term.ExitCode)
		}
		ev = append(ev, eventLines(findEvents(in.Events, "BackOff"), 2)...)
		summary := fmt.Sprintf("Container %s starts, exits, and kubelet keeps restarting it with growing backoff (CrashLoopBackOff). The app itself is failing — this is rarely a Kubernetes problem.", cs.Name)
		if exit != "" {
			summary += " " + exit
		}
		return Diagnosis{
			Title:      "CrashLoopBackOff — the app keeps exiting",
			Summary:    summary,
			Confidence: High,
			Evidence:   ev,
			Try: []string{
				logsCmd(p, cs.Name) + "  # logs from the crashed run",
				"Check config/env the app needs at startup — missing values are the usual cause",
				describeCmd(p),
			},
		}, true
	}
	return Diagnosis{}, false
}

func exitCodeHint(code int32) string {
	switch code {
	case 1:
		return "Exit code 1 is the app's own generic failure — its logs will say why."
	case 126:
		return "Exit code 126 means the entrypoint exists but is not executable."
	case 127:
		return "Exit code 127 means the entrypoint command was not found in the image."
	case 137:
		return "Exit code 137 is SIGKILL — often OOM, or a liveness probe / termination grace issue."
	case 139:
		return "Exit code 139 is a segfault in the app or a native library."
	case 143:
		return "Exit code 143 is SIGTERM — something is asking it to stop, possibly a failing liveness probe."
	default:
		return fmt.Sprintf("Exit code %d — check the app logs for what it means.", code)
	}
}

// pending: not scheduled yet. The scheduler's FailedScheduling event
// carries the reason; translate the common ones.
func pending(in Input) (Diagnosis, bool) {
	p := in.Pod
	if p.Status.Phase != corev1.PodPending || p.Spec.NodeName != "" {
		return Diagnosis{}, false
	}
	// Init/image problems on a pending pod are caught by earlier rules;
	// here the pod has no node at all.
	sched := findEvents(in.Events, "FailedScheduling")
	ev := []string{"phase: Pending, no node assigned"}
	ev = append(ev, eventLines(sched, 2)...)

	summary := "The scheduler cannot place this pod on any node."
	try := []string{describeCmd(p) + "  # the FailedScheduling event lists every node's reason"}
	conf := Medium

	msg := ""
	if len(sched) > 0 {
		msg = strings.ToLower(sched[len(sched)-1].Message)
	}
	switch {
	case strings.Contains(msg, "insufficient cpu") || strings.Contains(msg, "insufficient memory"):
		summary += " Nodes do not have enough free CPU/memory for this pod's requests. Either the cluster is full, or the requests are set higher than the app needs."
		try = []string{"kubectl top nodes  # who is full?", "Lower the requests if they overshoot real usage, or add node capacity"}
		conf = High
	case strings.Contains(msg, "untolerated taint"):
		summary += " Every node carries a taint this pod does not tolerate."
		try = []string{"kubectl get nodes -o custom-columns=NAME:.metadata.name,TAINTS:.spec.taints", "Add the matching toleration, or schedule onto an untainted node pool"}
		conf = High
	case strings.Contains(msg, "node(s) didn't match") && (strings.Contains(msg, "selector") || strings.Contains(msg, "affinity")):
		summary += " Its nodeSelector/affinity matches no node — often a label typo, or the node pool it targets does not exist in this cluster."
		try = []string{"kubectl get nodes --show-labels", "Compare with the pod's nodeSelector/affinity for typos"}
		conf = High
	case strings.Contains(msg, "unbound immediate persistentvolumeclaims") || strings.Contains(msg, "persistentvolumeclaim"):
		summary += " A PersistentVolumeClaim it mounts is not bound — no volume could be provisioned or matched."
		try = []string{"kubectl get pvc -n " + p.Namespace, "kubectl describe pvc -n " + p.Namespace + "  # storage class / provisioner errors"}
		conf = High
	case len(sched) == 0:
		summary += " There is no FailedScheduling event yet — it may have just been created, or the scheduler is backlogged. Give it a minute."
		conf = Low
	}

	return Diagnosis{
		Title:      "Pending — not scheduled",
		Summary:    summary,
		Confidence: conf,
		Evidence:   ev,
		Try:        try,
	}, true
}

// probeFailure: liveness/readiness probes failing (from events). Only
// reached when nothing more specific matched.
func probeFailure(in Input) (Diagnosis, bool) {
	p := in.Pod
	unhealthy := findEvents(in.Events, "Unhealthy")
	if len(unhealthy) == 0 {
		return Diagnosis{}, false
	}
	last := unhealthy[len(unhealthy)-1]
	kind := "probe"
	if strings.Contains(last.Message, "Liveness") {
		kind = "liveness probe"
	} else if strings.Contains(last.Message, "Readiness") {
		kind = "readiness probe"
	} else if strings.Contains(last.Message, "Startup") {
		kind = "startup probe"
	}
	summary := fmt.Sprintf("The %s keeps failing, so Kubernetes does not trust this pod.", kind)
	if kind == "liveness probe" {
		summary += " Liveness failure means kubelet restarts the container — if the app is fine but slow, the probe is too strict."
	} else if kind == "readiness probe" {
		summary += " Readiness failure keeps the pod out of Service endpoints, so it gets no traffic even though it runs."
	}
	return Diagnosis{
		Title:      "Failing " + kind,
		Summary:    summary,
		Confidence: Medium,
		Evidence:   eventLines(unhealthy, 3),
		Try: []string{
			"kubectl exec " + p.Name + " -n " + p.Namespace + " -- wget -qO- localhost:<port><probe-path>  # test the endpoint from inside",
			"Check probe path/port match what the app actually serves, and initialDelaySeconds covers slow starts",
			describeCmd(p),
		},
	}, true
}

// completed: ran to completion. Healthy for Jobs, a surprise otherwise.
func completed(in Input) (Diagnosis, bool) {
	p := in.Pod
	if p.Status.Phase != corev1.PodSucceeded {
		return Diagnosis{}, false
	}
	return Diagnosis{
		Title:      "Completed successfully",
		Summary:    fmt.Sprintf("Pod %s ran to completion (exit code 0). For a Job that is success; for a long-running service it means the process exited on its own — check whether it should still be running.", p.Name),
		Confidence: High,
		Healthy:    true,
		Evidence:   []string{"phase: Succeeded", fmt.Sprintf("age: %s, restarts: %d", age(p, in.Now), totalRestarts(p))},
		Try:        []string{logsCmd(p, "")},
	}, true
}

// runningNotReady: running but not passing readiness / not all containers ready.
func runningNotReady(in Input) (Diagnosis, bool) {
	p := in.Pod
	if p.Status.Phase != corev1.PodRunning {
		return Diagnosis{}, false
	}
	var notReady []string
	for _, cs := range p.Status.ContainerStatuses {
		if !cs.Ready {
			notReady = append(notReady, cs.Name)
		}
	}
	if len(notReady) == 0 && podReady(p) {
		return Diagnosis{}, false
	}
	ev := []string{"phase: Running, ready: false"}
	if len(notReady) > 0 {
		ev = append(ev, "containers not ready: "+strings.Join(notReady, ", "))
	}
	ev = append(ev, eventLines(in.Events, 3)...)
	return Diagnosis{
		Title:      "Running but not ready",
		Summary:    fmt.Sprintf("Pod %s is running but not ready, so Services will not send it traffic. Usually a readiness probe failing, or the app still warming up.", p.Name),
		Confidence: Medium,
		Evidence:   ev,
		Try: []string{
			describeCmd(p) + "  # probe results live in the events",
			logsCmd(p, ""),
		},
	}, true
}

// healthy: the fallback. Say so plainly.
func healthy(in Input) (Diagnosis, bool) {
	p := in.Pod
	if p.Status.Phase != corev1.PodRunning || !podReady(p) {
		return Diagnosis{}, false
	}
	ev := []string{
		fmt.Sprintf("phase: Running, ready: true, age: %s, restarts: %d", age(p, in.Now), totalRestarts(p)),
		"node: " + nodeName(p),
	}
	summary := fmt.Sprintf("Pod %s looks healthy — running and ready for %s with %d restart(s).", p.Name, age(p, in.Now), totalRestarts(p))
	if totalRestarts(p) > 0 {
		summary += " It has restarted before; if that was recent, the previous logs are worth a look."
	}
	return Diagnosis{
		Title:      "Healthy",
		Summary:    summary,
		Confidence: High,
		Healthy:    true,
		Evidence:   ev,
	}, true
}

// --- small state helpers ----------------------------------------------------

func lastTermination(cs corev1.ContainerStatus) *corev1.ContainerStateTerminated {
	if cs.LastTerminationState.Terminated != nil {
		return cs.LastTerminationState.Terminated
	}
	if cs.State.Terminated != nil {
		return cs.State.Terminated
	}
	return nil
}

func stateText(cs corev1.ContainerStatus) string {
	switch {
	case cs.State.Waiting != nil:
		return "waiting (" + cs.State.Waiting.Reason + ")"
	case cs.State.Running != nil:
		return "running"
	case cs.State.Terminated != nil:
		return fmt.Sprintf("terminated, exit code %d (%s)", cs.State.Terminated.ExitCode, cs.State.Terminated.Reason)
	default:
		return "unknown"
	}
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func nodeName(p *corev1.Pod) string {
	if p.Spec.NodeName == "" {
		return "<none>"
	}
	return p.Spec.NodeName
}
