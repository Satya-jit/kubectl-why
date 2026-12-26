package kube

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestPodFetchesPodAndEvents(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "checkout-abc", Namespace: "prod", UID: "uid-123"}}
	ev := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "checkout-abc.1", Namespace: "prod"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "checkout-abc"},
		Reason:         "BackOff",
		Message:        "Back-off restarting failed container",
	}
	c := &Client{API: fake.NewSimpleClientset(pod, ev), Namespace: "prod"}

	gotPod, gotEvents, warning, err := c.Pod(context.Background(), "checkout-abc")
	if err != nil {
		t.Fatal(err)
	}
	if warning != "" {
		t.Errorf("warning = %q, want empty", warning)
	}
	// Selector must pin the pod UID, not just the name.
	found := false
	for _, a := range c.API.(*fake.Clientset).Actions() {
		if la, ok := a.(k8stesting.ListAction); ok && strings.Contains(la.GetListRestrictions().Fields.String(), "involvedObject.uid=uid-123") {
			found = true
		}
	}
	if !found {
		t.Error("events list did not select by involvedObject.uid")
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
	if _, _, _, err := c.Pod(context.Background(), "nope"); err == nil {
		t.Fatal("expected error for missing pod")
	}
}

func TestPodEventsDeniedWarns(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "checkout-abc", Namespace: "prod", UID: "uid-123"}}
	api := fake.NewSimpleClientset(pod)
	api.PrependReactor("list", "events", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("events is forbidden")
	})
	c := &Client{API: api, Namespace: "prod"}
	gotPod, gotEvents, warning, err := c.Pod(context.Background(), "checkout-abc")
	if err != nil {
		t.Fatal(err)
	}
	if gotPod == nil || gotEvents != nil {
		t.Errorf("pod=%v events=%v, want pod and no events", gotPod, gotEvents)
	}
	if !strings.Contains(warning, "could not read events") {
		t.Errorf("warning = %q, want events warning", warning)
	}
}
