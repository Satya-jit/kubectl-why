// Package kube is the thin cluster-access layer: build a client from
// kubeconfig flags, fetch a pod and its events. Everything testable
// lives in diagnose; this package only talks to the API server.
package kube

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// Options mirror the CLI flags that affect cluster access.
type Options struct {
	Kubeconfig string
	Context    string
	Namespace  string // empty means: namespace from kubeconfig context, else "default"
}

// Client wraps the pieces of client-go we use, so tests can pass a fake.
type Client struct {
	API       kubernetes.Interface
	Namespace string
}

// New builds a real client from kubeconfig (standard loading rules:
// --kubeconfig, else $KUBECONFIG, else ~/.kube/config; in-cluster as a
// last resort via clientcmd defaults).
func New(opts Options) (*Client, error) {
	loading := clientcmd.NewDefaultClientConfigLoadingRules()
	if opts.Kubeconfig != "" {
		loading.ExplicitPath = opts.Kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{}
	if opts.Context != "" {
		overrides.CurrentContext = opts.Context
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loading, overrides)

	cfg, err := cc.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig: %w", err)
	}
	api, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("build client: %w", err)
	}

	ns := opts.Namespace
	if ns == "" {
		if ctxNS, _, err := cc.Namespace(); err == nil && ctxNS != "" {
			ns = ctxNS
		} else {
			ns = "default"
		}
	}
	return &Client{API: api, Namespace: ns}, nil
}

// Pod fetches the pod and its events. Events are best-effort: a pod we
// can read but whose events we cannot (RBAC) still gets a diagnosis,
// with a warning so the reader knows evidence is missing. The event
// selector includes the pod UID so a recreated pod does not inherit
// the previous incarnation's events.
func (c *Client) Pod(ctx context.Context, name string) (pod *corev1.Pod, events []corev1.Event, warning string, err error) {
	pod, err = c.API.CoreV1().Pods(c.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, nil, "", err
	}
	selector := "involvedObject.name=" + name + ",involvedObject.kind=Pod"
	if pod.UID != "" {
		selector += ",involvedObject.uid=" + string(pod.UID)
	}
	list, err := c.API.CoreV1().Events(c.Namespace).List(ctx, metav1.ListOptions{
		FieldSelector: selector,
	})
	if err != nil {
		return pod, nil, fmt.Sprintf("could not read events (%v); diagnosis is based on pod status alone", err), nil
	}
	return pod, list.Items, "", nil
}
