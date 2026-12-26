package diagnose

import (
	"fmt"
	"strings"
	"time"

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
		Code:       "evicted",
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
// Status reason NodeLost is authoritative. The event-only path is weaker:
// a NodeNotReady event plus a deletion timestamp also matches a normal
// drain, so it needs a recent event and only claims medium confidence.
func nodeLost(in Input) (Diagnosis, bool) {
	p := in.Pod
	events := findEvents(in.Events, "NodeLost", "NodeNotReady")
	conf := High
	if p.Status.Reason != "NodeLost" {
		if p.DeletionTimestamp == nil || len(events) == 0 {
			return Diagnosis{}, false
		}
		if t := eventTime(events[len(events)-1]); !t.IsZero() && in.Now.Sub(t) > 10*time.Minute {
			return Diagnosis{}, false
		}
		conf = Medium
	}
	return Diagnosis{
		Code:       "node_lost",
		Title:      "Node lost",
		Summary:    fmt.Sprintf("The node running %s stopped reporting to the control plane, so the pod's real state is unknown. It will be force-deleted after the eviction timeout if the node does not come back.", p.Name),
		Confidence: conf,
		Evidence:   append([]string{"node: " + nodeName(p)}, eventLines(events, 3)...),
		Try: []string{
			"kubectl get node " + nodeName(p),
			"Check the node itself (cloud console / kubelet) before force-deleting the pod",
		},
	}, true
}

// terminating: deletionTimestamp is set. Within the grace period this is
// normal shutdown; past it, something is holding the pod — usually a
// finalizer whose controller is gone, or a node that cannot confirm kill.
func terminating(in Input) (Diagnosis, bool) {
	p := in.Pod
	if p.DeletionTimestamp == nil {
		return Diagnosis{}, false
	}
	grace := int64(30)
	if p.DeletionGracePeriodSeconds != nil {
		grace = *p.DeletionGracePeriodSeconds
	}
	deadline := p.DeletionTimestamp.Time.Add(time.Duration(grace) * time.Second)
	ev := []string{
		fmt.Sprintf("deletion requested %s ago, grace period %ds", humanDuration(in.Now.Sub(p.DeletionTimestamp.Time)), grace),
		"node: " + nodeName(p),
	}
	if len(p.Finalizers) > 0 {
		ev = append(ev, "finalizers: "+strings.Join(p.Finalizers, ", "))
	}
	if in.Now.After(deadline) {
		summary := fmt.Sprintf("Pod %s is stuck Terminating — deletion was requested %s ago, well past its %ds grace period.", p.Name, humanDuration(in.Now.Sub(p.DeletionTimestamp.Time)), grace)
		if len(p.Finalizers) > 0 {
			summary += " A finalizer is almost certainly holding it: the controller that owns it must finish its cleanup (or be gone). Removing the finalizer by hand skips that cleanup — only do it if you know the external resource is already handled."
		} else {
			summary += " No finalizers are holding it, so kubelet on the node likely cannot confirm the containers stopped — check the node."
		}
		return Diagnosis{
			Code:       "terminating_stuck",
			Title:      "Stuck Terminating",
			Summary:    summary,
			Confidence: High,
			Evidence:   ev,
			Try: []string{
				describeCmd(p),
				"kubectl get node " + nodeName(p) + "  # is the node Ready?",
				"Force-delete (--grace-period=0 --force) is a last resort: it only removes the API object, the containers may keep running",
			},
		}, true
	}
	return Diagnosis{
		Code:       "terminating",
		Title:      "Terminating",
		Summary:    fmt.Sprintf("Pod %s is being deleted and is still inside its %ds grace period — containers get SIGTERM, then SIGKILL when the grace runs out. Nothing is wrong unless it is still here after that.", p.Name, grace),
		Confidence: High,
		Evidence:   ev,
		Try:        []string{"Wait for the grace period, then check again: " + describeCmd(p)},
	}, true
}

// oomKilled: a container was killed for exceeding its memory limit.
// Checked before crashLoop because OOM is the root cause there.
// Current state decides: a pod that OOM'd days ago and recovered is
// healthy, not OOMKilled. So this fires only when the container is
// currently terminated OOMKilled, waiting in CrashLoopBackOff after an
// OOM, or the pod itself Failed.
func oomKilled(in Input) (Diagnosis, bool) {
	p := in.Pod
	for _, cs := range allStatuses(p) {
		term, current := oomTermination(p, cs)
		if term == nil {
			continue
		}
		when := "last terminated"
		if current {
			when = "terminated"
		}
		ev := []string{
			fmt.Sprintf("container %s %s: OOMKilled, exit code %d", cs.Name, when, term.ExitCode),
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
			Code:       "oom_killed",
			Container:  cs.Name,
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

// oomTermination returns the OOM termination that describes the
// container's present, not its history.
func oomTermination(p *corev1.Pod, cs corev1.ContainerStatus) (*corev1.ContainerStateTerminated, bool) {
	if t := cs.State.Terminated; t != nil && t.Reason == "OOMKilled" {
		return t, true
	}
	if cs.State.Running != nil {
		return nil, false // recovered; history is not a diagnosis
	}
	waitingCrash := cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff"
	if (waitingCrash || p.Status.Phase == corev1.PodFailed) &&
		cs.LastTerminationState.Terminated != nil &&
		cs.LastTerminationState.Terminated.Reason == "OOMKilled" {
		return cs.LastTerminationState.Terminated, false
	}
	return nil, false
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
		cause, try := imagePullCause(p.Namespace, msg, image)
		ev := []string{
			fmt.Sprintf("container %s waiting: %s", cs.Name, reason),
			"image: " + image,
		}
		if msg != "" {
			ev = append(ev, "kubelet says: "+msg)
		}
		ev = append(ev, eventLines(findEvents(in.Events, "Failed"), 2)...)
		return Diagnosis{
			Code:       "image_pull",
			Container:  cs.Name,
			Title:      "Cannot pull the image (" + reason + ")",
			Summary:    fmt.Sprintf("Kubelet cannot pull %s for container %s. %s", image, cs.Name, cause),
			Confidence: High,
			Evidence:   ev,
			Try:        try,
		}, true
	}
	return Diagnosis{}, false
}

func imagePullCause(namespace, msg, image string) (string, []string) {
	lower := strings.ToLower(msg)
	switch {
	// Auth first: some registries answer "not found" for private images
	// the caller cannot see, and the fix (pull secret) is different.
	case strings.Contains(lower, "unauthorized") || strings.Contains(lower, "denied") || strings.Contains(lower, "authentication required") || strings.Contains(lower, "pull access denied") || strings.Contains(lower, "may require authorization"):
		return "The registry refused access. This is a private image and the pod has no working pull secret for it.",
			[]string{
				"kubectl get secret -n " + namespace + "  # is there a docker-registry secret?",
				"Add imagePullSecrets to the pod spec (or the ServiceAccount), and check the credentials have not expired",
			}
	case strings.Contains(lower, "not found") || strings.Contains(lower, "manifest unknown") || strings.Contains(lower, "name unknown"):
		return "The registry says that image or tag does not exist — usually a typo in the tag, or the image was never pushed.",
			[]string{"Check the tag exists: the image reference is " + image, "Fix the tag in the Deployment/Helm values and redeploy"}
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
			Code:       "config_error",
			Container:  cs.Name,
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

// initContainer: the first init container that has not completed is the
// subject — including one that is running. Blaming a later init that is
// merely waiting its turn sends people to the wrong container. Native
// sidecars (restartPolicy: Always) are worded as sidecars: the app has
// started, the sidecar is the problem.
func initContainer(in Input) (Diagnosis, bool) {
	p := in.Pod
	for _, cs := range p.Status.InitContainerStatuses {
		sidecar := isSidecar(p, cs.Name)
		if cs.State.Terminated != nil && cs.State.Terminated.ExitCode == 0 && !sidecar {
			continue // done, next init container's turn
		}
		if sidecar && cs.State.Running != nil && cs.Ready {
			continue // healthy sidecar
		}
		ev := []string{fmt.Sprintf("init container %s: %s", cs.Name, stateText(cs))}
		if term := lastTermination(cs); term != nil && cs.State.Running == nil {
			ev = append(ev, fmt.Sprintf("last exit code: %d (%s), restarts: %d", term.ExitCode, term.Reason, cs.RestartCount))
		}
		ev = append(ev, eventLines(in.Events, 3)...)

		if sidecar {
			return Diagnosis{
				Code:       "sidecar_not_ready",
				Container:  cs.Name,
				Title:      "Sidecar " + cs.Name + " is not healthy",
				Summary:    fmt.Sprintf("%s is a native sidecar (init container with restartPolicy: Always), so the app containers have started — but the sidecar itself is %s. Traffic or telemetry that depends on it will misbehave until it is healthy.", cs.Name, stateText(cs)),
				Confidence: High,
				Evidence:   ev,
				Try: []string{
					logsCmd(p, cs.Name),
					describeCmd(p),
				},
			}, true
		}

		if cs.State.Running != nil {
			ran := in.Now.Sub(cs.State.Running.StartedAt.Time)
			summary := fmt.Sprintf("Init container %s is still running (for %s), so the app containers have not started yet. That is normal for a migration or a wait-for-dependency loop — it only becomes a problem if it never finishes.", cs.Name, humanDuration(ran))
			conf := Medium
			if ran > 5*time.Minute {
				summary = fmt.Sprintf("Init container %s has been running for %s and the app containers still have not started. For most init containers that is stuck, not working — check its logs for what it is waiting on.", cs.Name, humanDuration(ran))
				conf = High
			}
			return Diagnosis{
				Code:       "init_container_running",
				Container:  cs.Name,
				Title:      "Init container " + cs.Name + " is still running",
				Summary:    summary,
				Confidence: conf,
				Evidence:   ev,
				Try: []string{
					logsCmdCurrent(p, cs.Name),
					"If it waits on a dependency (DB, migration, DNS), check that dependency is actually reachable",
					describeCmd(p),
				},
			}, true
		}

		return Diagnosis{
			Code:       "init_container",
			Container:  cs.Name,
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

func isSidecar(p *corev1.Pod, name string) bool {
	c := specContainer(p, name)
	return c != nil && c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
}

// crashLoop: CrashLoopBackOff, or repeated non-zero exits. A container
// that is currently running again has recovered — history alone does
// not make it a crash loop.
func crashLoop(in Input) (Diagnosis, bool) {
	p := in.Pod
	for _, cs := range p.Status.ContainerStatuses {
		waiting := cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff"
		term := lastTermination(cs)
		repeated := term != nil && term.ExitCode != 0 && cs.RestartCount >= 2 && cs.State.Running == nil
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
			Code:       "crash_loop",
			Container:  cs.Name,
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
		Code:       "pending_unscheduled",
		Title:      "Pending — not scheduled",
		Summary:    summary,
		Confidence: conf,
		Evidence:   ev,
		Try:        try,
	}, true
}

// pendingAssigned: the pod has a node but containers have not started.
// The usual culprits are volume mounts and sandbox creation, which only
// show up in events; ContainerCreating with age is the fallback.
func pendingAssigned(in Input) (Diagnosis, bool) {
	p := in.Pod
	if p.Status.Phase != corev1.PodPending || p.Spec.NodeName == "" {
		return Diagnosis{}, false
	}
	mount := findEvents(in.Events, "FailedMount", "FailedAttachVolume", "FailedCreatePodSandBox", "FailedMapVolume")
	ev := []string{"phase: Pending, assigned to node " + p.Spec.NodeName + ", age: " + age(p, in.Now)}
	ev = append(ev, eventLines(mount, 3)...)

	if len(mount) > 0 {
		last := mount[len(mount)-1]
		var summary string
		var try []string
		switch last.Reason {
		case "FailedMount", "FailedMapVolume":
			summary = "The pod is scheduled but kubelet cannot mount a volume it needs, so containers cannot start. The event names the volume — a missing Secret/ConfigMap volume and an unbound PVC are the usual causes."
			try = []string{
				"kubectl get pvc,secret,configmap -n " + p.Namespace + "  # does everything it mounts exist?",
				describeCmd(p) + "  # the FailedMount event names the exact volume",
			}
		case "FailedAttachVolume":
			summary = "The pod is scheduled but its volume cannot attach to the node — often the volume is still attached to another node, or the CSI driver is failing."
			try = []string{
				"kubectl get volumeattachment  # is the volume stuck attached elsewhere?",
				"kubectl get pvc -n " + p.Namespace,
				describeCmd(p),
			}
		default: // FailedCreatePodSandBox
			summary = "Kubelet cannot create the pod sandbox (the pause container and its network namespace). That points at the node's container runtime or CNI, not the app."
			try = []string{
				"kubectl describe node " + p.Spec.NodeName + "  # runtime/CNI errors show up here",
				describeCmd(p),
			}
		}
		return Diagnosis{
			Code:       "pending_assigned",
			Title:      "Pending — " + last.Reason,
			Summary:    summary,
			Confidence: High,
			Evidence:   ev,
			Try:        try,
		}, true
	}

	// No mount/sandbox event: say what the containers are waiting on.
	waiting := ""
	for _, cs := range allStatuses(p) {
		if cs.State.Waiting != nil && (cs.State.Waiting.Reason == "ContainerCreating" || cs.State.Waiting.Reason == "PodInitializing") {
			waiting = cs.State.Waiting.Reason
			ev = append(ev, fmt.Sprintf("container %s waiting: %s", cs.Name, waiting))
			break
		}
	}
	summary := fmt.Sprintf("The pod is assigned to node %s but its containers have not started (age %s).", p.Spec.NodeName, age(p, in.Now))
	conf := Medium
	if waiting != "" {
		summary += fmt.Sprintf(" A container is %s — for a few seconds that is image pull and volume setup; if it sits there for minutes, it is usually a slow pull or a mount that never completes, and the events say which.", waiting)
	} else {
		summary += " No container state yet — kubelet may still be setting up networking and volumes."
		conf = Low
	}
	return Diagnosis{
		Code:       "pending_assigned",
		Title:      "Pending — containers not started",
		Summary:    summary,
		Confidence: conf,
		Evidence:   append(ev, eventLines(in.Events, 3)...),
		Try:        []string{describeCmd(p) + "  # mount/pull errors live in the events"},
	}, true
}

// probeFailure: liveness/readiness probes failing (from events). Only
// when the pod is not currently Ready and the failure is recent — a
// transient blip 50 minutes ago on a healthy pod is history, not news.
func probeFailure(in Input) (Diagnosis, bool) {
	p := in.Pod
	if podReady(p) {
		return Diagnosis{}, false
	}
	unhealthy := findEvents(in.Events, "Unhealthy")
	if len(unhealthy) == 0 {
		return Diagnosis{}, false
	}
	last := unhealthy[len(unhealthy)-1]
	if t := eventTime(last); !t.IsZero() && in.Now.Sub(t) > 10*time.Minute {
		return Diagnosis{}, false
	}
	kind := "probe"
	switch {
	case strings.Contains(last.Message, "Liveness"):
		kind = "liveness probe"
	case strings.Contains(last.Message, "Readiness"):
		kind = "readiness probe"
	case strings.Contains(last.Message, "Startup"):
		kind = "startup probe"
	}
	summary := fmt.Sprintf("The %s keeps failing, so Kubernetes does not trust this pod.", kind)
	if kind == "liveness probe" {
		summary += " Liveness failure means kubelet restarts the container — if the app is fine but slow, the probe is too strict."
	} else if kind == "readiness probe" {
		summary += " Readiness failure keeps the pod out of Service endpoints, so it gets no traffic even though it runs."
	}
	return Diagnosis{
		Code:       "probe_failure",
		Title:      "Failing " + kind,
		Summary:    summary,
		Confidence: Medium,
		Evidence:   eventLines(unhealthy, 3),
		Try: []string{
			probeTryStep(p, kind),
			"Check probe path/port match what the app actually serves, and initialDelaySeconds covers slow starts",
			describeCmd(p),
		},
	}, true
}

// probeTryStep builds a concrete test command from the pod's own probe
// spec instead of a <port><path> placeholder.
func probeTryStep(p *corev1.Pod, kind string) string {
	for i := range p.Spec.Containers {
		c := &p.Spec.Containers[i]
		var probe *corev1.Probe
		switch kind {
		case "liveness probe":
			probe = c.LivenessProbe
		case "readiness probe":
			probe = c.ReadinessProbe
		case "startup probe":
			probe = c.StartupProbe
		}
		if probe == nil {
			continue
		}
		if probe.HTTPGet != nil {
			port := probe.HTTPGet.Port.String()
			path := probe.HTTPGet.Path
			if path == "" {
				path = "/"
			}
			return fmt.Sprintf("kubectl exec %s -n %s -c %s -- wget -qO- localhost:%s%s  # test the %s endpoint from inside", p.Name, p.Namespace, c.Name, port, path, kind)
		}
		if probe.Exec != nil && len(probe.Exec.Command) > 0 {
			return fmt.Sprintf("kubectl exec %s -n %s -c %s -- %s  # run the %s command yourself", p.Name, p.Namespace, c.Name, strings.Join(probe.Exec.Command, " "), kind)
		}
		if probe.TCPSocket != nil {
			return fmt.Sprintf("kubectl exec %s -n %s -c %s -- sh -c 'cat < /dev/null > /dev/tcp/localhost/%s'  # test the %s port from inside", p.Name, p.Namespace, c.Name, probe.TCPSocket.Port.String(), kind)
		}
	}
	return describeCmd(p) + "  # probe results live in the events"
}

// terminalFailed: phase Failed and nothing more specific matched —
// a Job pod that exited non-zero, or DeadlineExceeded. The container is
// terminated, so its logs are the current logs, not --previous.
func terminalFailed(in Input) (Diagnosis, bool) {
	p := in.Pod
	if p.Status.Phase != corev1.PodFailed {
		return Diagnosis{}, false
	}
	ev := []string{"phase: Failed"}
	if p.Status.Reason != "" {
		ev = append(ev, "reason: "+p.Status.Reason)
	}
	if p.Status.Message != "" {
		ev = append(ev, "message: "+p.Status.Message)
	}
	container := ""
	exit := ""
	for _, cs := range allStatuses(p) {
		if t := cs.State.Terminated; t != nil && t.ExitCode != 0 {
			container = cs.Name
			ev = append(ev, fmt.Sprintf("container %s terminated: %s, exit code %d", cs.Name, t.Reason, t.ExitCode))
			exit = exitCodeHint(t.ExitCode)
			break
		}
	}
	summary := fmt.Sprintf("Pod %s failed and will not be restarted by kubelet (restartPolicy: %s).", p.Name, p.Spec.RestartPolicy)
	if p.Status.Reason == "DeadlineExceeded" {
		summary = fmt.Sprintf("Pod %s was killed for exceeding its active deadline (DeadlineExceeded) — it ran longer than the Job allowed.", p.Name)
	}
	if exit != "" {
		summary += " " + exit
	}
	summary += " For a Job, the controller may start a replacement pod; this one is done."
	return Diagnosis{
		Code:       "failed",
		Container:  container,
		Title:      "Failed — exited with an error",
		Summary:    summary,
		Confidence: High,
		Evidence:   append(ev, eventLines(in.Events, 3)...),
		Try: []string{
			logsCmdCurrent(p, container),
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
		Code:       "completed",
		Title:      "Completed successfully",
		Summary:    fmt.Sprintf("Pod %s ran to completion (exit code 0). For a Job that is success; for a long-running service it means the process exited on its own — check whether it should still be running.", p.Name),
		Confidence: High,
		Healthy:    true,
		Evidence:   []string{"phase: Succeeded", fmt.Sprintf("age: %s, restarts: %d", age(p, in.Now), totalRestarts(p))},
		Try:        []string{logsCmdCurrent(p, "")},
	}, true
}

// runningNotReady: running but not passing readiness / not all
// containers ready. If every container is ready but PodReady is false,
// a readiness gate is holding it — blaming the probe would be wrong.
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

	if len(notReady) == 0 {
		gates := make([]string, 0, len(p.Spec.ReadinessGates))
		for _, g := range p.Spec.ReadinessGates {
			gates = append(gates, string(g.ConditionType))
		}
		summary := fmt.Sprintf("Every container in %s is ready, but the pod is not — a readiness gate is holding it out of Service endpoints. Gates are set by an external controller (load balancer, service mesh), so the fix is in whatever owns that condition, not in the app.", p.Name)
		if len(gates) > 0 {
			ev = append(ev, "readiness gates: "+strings.Join(gates, ", "))
		}
		return Diagnosis{
			Code:       "readiness_gate",
			Title:      "Running but held by a readiness gate",
			Summary:    summary,
			Confidence: Medium,
			Evidence:   ev,
			Try: []string{
				describeCmd(p) + "  # conditions show which gate is false",
				"Check the controller that owns the gate condition",
			},
		}, true
	}

	return Diagnosis{
		Code:       "running_not_ready",
		Title:      "Running but not ready",
		Summary:    fmt.Sprintf("Pod %s is running but not ready, so Services will not send it traffic. Usually a readiness probe failing, or the app still warming up.", p.Name),
		Confidence: Medium,
		Evidence:   ev,
		Try: []string{
			describeCmd(p) + "  # probe results live in the events",
			logsCmdCurrent(p, ""),
		},
	}, true
}

// healthy: the fallback. Say so plainly. "Ready for" is time since the
// PodReady condition last flipped true, not pod age.
func healthy(in Input) (Diagnosis, bool) {
	p := in.Pod
	if p.Status.Phase != corev1.PodRunning || !podReady(p) {
		return Diagnosis{}, false
	}
	readyFor := age(p, in.Now)
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && !c.LastTransitionTime.IsZero() {
			readyFor = humanDuration(in.Now.Sub(c.LastTransitionTime.Time))
		}
	}
	ev := []string{
		fmt.Sprintf("phase: Running, ready: true, age: %s, restarts: %d", age(p, in.Now), totalRestarts(p)),
		"node: " + nodeName(p),
	}
	summary := fmt.Sprintf("Pod %s looks healthy — running and ready for %s with %d restart(s).", p.Name, readyFor, totalRestarts(p))
	if totalRestarts(p) > 0 {
		summary += " It has restarted before; if that was recent, the previous logs are worth a look."
	}
	return Diagnosis{
		Code:       "healthy",
		Title:      "Healthy",
		Summary:    summary,
		Confidence: High,
		Healthy:    true,
		Evidence:   ev,
	}, true
}

// --- small state helpers ----------------------------------------------------

// lastTermination prefers the current terminated state over the previous
// run's: if the container is terminated now, that is the termination
// that matters.
func lastTermination(cs corev1.ContainerStatus) *corev1.ContainerStateTerminated {
	if cs.State.Terminated != nil {
		return cs.State.Terminated
	}
	if cs.LastTerminationState.Terminated != nil {
		return cs.LastTerminationState.Terminated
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
