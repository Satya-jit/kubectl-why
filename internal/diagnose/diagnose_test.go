package diagnose

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var now = time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)

func pod(phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "checkout-abc",
			Namespace:         "prod",
			CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour)),
		},
		Spec: corev1.PodSpec{
			NodeName:   "node-1",
			Containers: []corev1.Container{{Name: "app", Image: "registry.example.com/checkout:v1.2.3"}},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func waiting(name, reason, msg string) corev1.ContainerStatus {
	return corev1.ContainerStatus{
		Name:  name,
		Image: "registry.example.com/checkout:v1.2.3",
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: msg}},
	}
}

func terminated(name, reason string, code int32, restarts int32) corev1.ContainerStatus {
	return corev1.ContainerStatus{
		Name:         name,
		RestartCount: restarts,
		State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			Reason: reason, ExitCode: code,
		}},
	}
}

func event(reason, msg string) corev1.Event {
	return corev1.Event{
		ObjectMeta:    metav1.ObjectMeta{Name: "checkout-abc.1", Namespace: "prod"},
		Reason:        reason,
		Message:       msg,
		Count:         3,
		LastTimestamp: metav1.NewTime(now.Add(-time.Minute)),
	}
}

func TestDiagnose(t *testing.T) {
	tests := []struct {
		name        string
		build       func() Input
		wantTitle   string
		wantSummary string // substring
		wantHealthy bool
	}{
		{
			name: "image pull bad tag",
			build: func() Input {
				p := pod(corev1.PodPending)
				p.Status.ContainerStatuses = []corev1.ContainerStatus{
					waiting("app", "ImagePullBackOff", `Failed to pull image: rpc error: manifest unknown`),
				}
				return Input{Pod: p, Now: now}
			},
			wantTitle:   "Cannot pull the image",
			wantSummary: "does not exist",
		},
		{
			name: "image pull private registry",
			build: func() Input {
				p := pod(corev1.PodPending)
				p.Status.ContainerStatuses = []corev1.ContainerStatus{
					waiting("app", "ErrImagePull", "pull access denied, repository does not exist or may require authorization"),
				}
				return Input{Pod: p, Now: now}
			},
			wantTitle:   "Cannot pull the image",
			wantSummary: "private image",
		},
		{
			name: "oomkilled beats crashloop",
			build: func() Input {
				p := pod(corev1.PodRunning)
				p.Spec.Containers[0].Resources.Limits = corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("256Mi"),
				}
				p.Status.ContainerStatuses = []corev1.ContainerStatus{terminated("app", "OOMKilled", 137, 5)}
				return Input{Pod: p, Now: now}
			},
			wantTitle:   "OOMKilled",
			wantSummary: "256Mi",
		},
		{
			name: "crashloop exit 1",
			build: func() Input {
				p := pod(corev1.PodRunning)
				p.Status.ContainerStatuses = []corev1.ContainerStatus{terminated("app", "Error", 1, 7)}
				return Input{Pod: p, Events: []corev1.Event{event("BackOff", "Back-off restarting failed container")}, Now: now}
			},
			wantTitle:   "CrashLoopBackOff",
			wantSummary: "generic failure",
		},
		{
			name: "crashloop exit 127",
			build: func() Input {
				p := pod(corev1.PodRunning)
				p.Status.ContainerStatuses = []corev1.ContainerStatus{terminated("app", "Error", 127, 3)}
				return Input{Pod: p, Now: now}
			},
			wantTitle:   "CrashLoopBackOff",
			wantSummary: "not found in the image",
		},
		{
			name: "pending insufficient memory",
			build: func() Input {
				p := pod(corev1.PodPending)
				p.Spec.NodeName = ""
				return Input{Pod: p, Events: []corev1.Event{
					event("FailedScheduling", "0/3 nodes are available: 3 Insufficient memory."),
				}, Now: now}
			},
			wantTitle:   "Pending",
			wantSummary: "not have enough free CPU/memory",
		},
		{
			name: "pending taint",
			build: func() Input {
				p := pod(corev1.PodPending)
				p.Spec.NodeName = ""
				return Input{Pod: p, Events: []corev1.Event{
					event("FailedScheduling", "0/3 nodes are available: 3 node(s) had untolerated taint {dedicated: gpu}."),
				}, Now: now}
			},
			wantTitle:   "Pending",
			wantSummary: "taint",
		},
		{
			name: "pending unbound pvc",
			build: func() Input {
				p := pod(corev1.PodPending)
				p.Spec.NodeName = ""
				return Input{Pod: p, Events: []corev1.Event{
					event("FailedScheduling", "pod has unbound immediate PersistentVolumeClaims"),
				}, Now: now}
			},
			wantTitle:   "Pending",
			wantSummary: "PersistentVolumeClaim",
		},
		{
			name: "pending no event yet",
			build: func() Input {
				p := pod(corev1.PodPending)
				p.Spec.NodeName = ""
				return Input{Pod: p, Now: now}
			},
			wantTitle:   "Pending",
			wantSummary: "just been created",
		},
		{
			name: "create container config error",
			build: func() Input {
				p := pod(corev1.PodPending)
				p.Status.ContainerStatuses = []corev1.ContainerStatus{
					waiting("app", "CreateContainerConfigError", `configmap "checkout-config" not found`),
				}
				return Input{Pod: p, Now: now}
			},
			wantTitle:   "Missing ConfigMap or Secret",
			wantSummary: "does not exist",
		},
		{
			name: "init container failing",
			build: func() Input {
				p := pod(corev1.PodPending)
				p.Spec.InitContainers = []corev1.Container{{Name: "migrate", Image: "registry.example.com/migrate:v1"}}
				p.Status.InitContainerStatuses = []corev1.ContainerStatus{terminated("migrate", "Error", 1, 4)}
				p.Status.ContainerStatuses = []corev1.ContainerStatus{waiting("app", "PodInitializing", "")}
				return Input{Pod: p, Now: now}
			},
			wantTitle:   "Init container migrate",
			wantSummary: "have not started yet",
		},
		{
			name: "evicted",
			build: func() Input {
				p := pod(corev1.PodFailed)
				p.Status.Reason = "Evicted"
				p.Status.Message = "The node was low on resource: memory."
				return Input{Pod: p, Now: now}
			},
			wantTitle:   "Evicted",
			wantSummary: "ran short of memory or disk",
		},
		{
			name: "node lost",
			build: func() Input {
				p := pod(corev1.PodRunning)
				p.Status.Reason = "NodeLost"
				return Input{Pod: p, Events: []corev1.Event{event("NodeLost", "Node node-1 which was running pod is unresponsive")}, Now: now}
			},
			wantTitle:   "Node lost",
			wantSummary: "stopped reporting",
		},
		{
			name: "readiness probe failing",
			build: func() Input {
				p := pod(corev1.PodRunning)
				p.Status.ContainerStatuses = []corev1.ContainerStatus{{
					Name: "app", Ready: false,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				}}
				return Input{Pod: p, Events: []corev1.Event{
					event("Unhealthy", "Readiness probe failed: HTTP probe failed with statuscode: 503"),
				}, Now: now}
			},
			wantTitle:   "Failing readiness probe",
			wantSummary: "no traffic",
		},
		{
			name: "completed",
			build: func() Input {
				return Input{Pod: pod(corev1.PodSucceeded), Now: now}
			},
			wantTitle:   "Completed successfully",
			wantSummary: "ran to completion",
			wantHealthy: true,
		},
		{
			name: "running not ready",
			build: func() Input {
				p := pod(corev1.PodRunning)
				p.Status.ContainerStatuses = []corev1.ContainerStatus{{
					Name: "app", Ready: false,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				}}
				return Input{Pod: p, Now: now}
			},
			wantTitle:   "Running but not ready",
			wantSummary: "will not send it traffic",
		},
		{
			name: "healthy",
			build: func() Input {
				p := pod(corev1.PodRunning)
				p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
				p.Status.ContainerStatuses = []corev1.ContainerStatus{{
					Name: "app", Ready: true, RestartCount: 0,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				}}
				return Input{Pod: p, Now: now}
			},
			wantTitle:   "Healthy",
			wantSummary: "looks healthy",
			wantHealthy: true,
		},
	}

	d := New()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := d.Diagnose(tc.build())
			if !strings.Contains(got.Title, tc.wantTitle) {
				t.Errorf("title = %q, want substring %q", got.Title, tc.wantTitle)
			}
			if !strings.Contains(got.Summary, tc.wantSummary) {
				t.Errorf("summary = %q, want substring %q", got.Summary, tc.wantSummary)
			}
			if got.Healthy != tc.wantHealthy {
				t.Errorf("healthy = %v, want %v", got.Healthy, tc.wantHealthy)
			}
			if len(got.Evidence) == 0 {
				t.Errorf("expected evidence, got none")
			}
			if !got.Healthy && len(got.Try) == 0 {
				t.Errorf("unhealthy diagnosis should suggest next steps")
			}
		})
	}
}
