package kube

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestPodFetchesPodAndEvents(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "checkout-abc", Namespace: "prod"}}
	ev := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "checkout-abc.1", Namespace: "prod"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "checkout-abc"},
		Reason:         "BackOff",
		Message:        "Back-off restarting failed container",
	}
	c := &Client{API: fake.NewSimpleClientset(pod, ev), Namespace: "prod"}

	gotPod, gotEvents, err := c.Pod(context.Background(), "checkout-abc")
	if err != nil {
		t.Fatal(err)
	}
	if gotPod.Name != "checkout-abc" {
		t.Errorf("pod = %q", gotPod.Name)
	}
	// The fake clientset does not honour field selectors, so just check
	// the call path returns what the API gives back.
	if len(gotEvents) != 1 || gotEvents[0].Reason != "BackOff" {
		t.Errorf("events = %+v", gotEvents)
	}
}

func TestPodNotFound(t *testing.T) {
	c := &Client{API: fake.NewSimpleClientset(), Namespace: "prod"}
	if _, _, err := c.Pod(context.Background(), "nope"); err == nil {
		t.Fatal("expected error for missing pod")
	}
}
