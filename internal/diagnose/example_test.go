package diagnose_test

import (
	"fmt"
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Satya-jit/kubectl-why/internal/diagnose"
	"github.com/Satya-jit/kubectl-why/internal/report"
)

// These examples double as the demo output in the README. Run with:
//
//	go test ./internal/diagnose/ -run Example -v
func Example_crashLoop() {
	p := basePod(corev1.PodRunning)
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: "app", RestartCount: 7,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			Reason: "Error", ExitCode: 1,
		}},
	}}
	print(p, []corev1.Event{{
		Reason: "BackOff", Message: "Back-off restarting failed container", Count: 12,
	}})
	// Output:
	// prod/checkout-7d9f4b6c5-x2abc (Running)
	//
	// CrashLoopBackOff — the app keeps exiting
	//
	// Container app starts, exits, and kubelet keeps restarting it with growing backoff (CrashLoopBackOff). The app itself is failing — this is rarely a Kubernetes problem. Exit code 1 is the app's own generic failure — its logs will say why.
	//
	// Evidence:
	//   - container app restarts: 7
	//   - last termination: Error, exit code 1
	//   - BackOff: Back-off restarting failed container (x12)
	//
	// Try:
	//   kubectl logs checkout-7d9f4b6c5-x2abc -n prod -c app --previous  # logs from the crashed run
	//   Check config/env the app needs at startup — missing values are the usual cause
	//   kubectl describe pod checkout-7d9f4b6c5-x2abc -n prod
}

func Example_imagePull() {
	p := basePod(corev1.PodPending)
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: "app", Image: "registry.example.com/checkout:v9.9.9",
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
			Reason:  "ImagePullBackOff",
			Message: `Failed to pull image "registry.example.com/checkout:v9.9.9": manifest unknown`,
		}},
	}}
	p.Spec.Containers[0].Image = "registry.example.com/checkout:v9.9.9"
	print(p, nil)
	// Output:
	// prod/checkout-7d9f4b6c5-x2abc (Pending)
	//
	// Cannot pull the image (ImagePullBackOff)
	//
	// Kubelet cannot pull registry.example.com/checkout:v9.9.9 for container app. The registry says that image or tag does not exist — usually a typo in the tag, or the image was never pushed.
	//
	// Evidence:
	//   - container app waiting: ImagePullBackOff
	//   - image: registry.example.com/checkout:v9.9.9
	//   - kubelet says: Failed to pull image "registry.example.com/checkout:v9.9.9": manifest unknown
	//
	// Try:
	//   Check the tag exists: the image reference is registry.example.com/checkout:v9.9.9
	//   Fix the tag in the Deployment/Helm values and redeploy
}

func Example_pending() {
	p := basePod(corev1.PodPending)
	p.Spec.NodeName = ""
	print(p, []corev1.Event{{
		Reason:  "FailedScheduling",
		Message: "0/3 nodes are available: 3 Insufficient memory.",
		Count:   5,
	}})
	// Output:
	// prod/checkout-7d9f4b6c5-x2abc (Pending)
	//
	// Pending — not scheduled
	//
	// The scheduler cannot place this pod on any node. Nodes do not have enough free CPU/memory for this pod's requests. Either the cluster is full, or the requests are set higher than the app needs.
	//
	// Evidence:
	//   - phase: Pending, no node assigned
	//   - FailedScheduling: 0/3 nodes are available: 3 Insufficient memory. (x5)
	//
	// Try:
	//   kubectl top nodes  # who is full?
	//   Lower the requests if they overshoot real usage, or add node capacity
}

func basePod(phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "checkout-7d9f4b6c5-x2abc",
			Namespace:         "prod",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Hour)),
		},
		Spec: corev1.PodSpec{
			NodeName:   "node-1",
			Containers: []corev1.Container{{Name: "app", Image: "registry.example.com/checkout:v1.2.3"}},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func print(p *corev1.Pod, events []corev1.Event) {
	d := diagnose.New().Diagnose(diagnose.Input{Pod: p, Events: events, Now: time.Now()})
	if err := report.Text(os.Stdout, report.Result{
		Pod: p.Name, Namespace: p.Namespace, Phase: string(p.Status.Phase), Diagnosis: d,
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}
