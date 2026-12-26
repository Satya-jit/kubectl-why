// kubectl-why explains, in plain English, why a pod is not running or
// not healthy. Installed as a kubectl plugin it runs as:
//
//	kubectl why pod <name> [-n namespace]
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/Satya-jit/kubectl-why/internal/diagnose"
	"github.com/Satya-jit/kubectl-why/internal/kube"
	"github.com/Satya-jit/kubectl-why/internal/report"
)

var version = "dev"

const usage = `kubectl-why — why is this pod not running?

Usage:
  kubectl why pod <name> [-n namespace] [flags]
  kubectl-why pod <name> [-n namespace] [flags]

Flags:
  -n, --namespace string   namespace (default: from kubeconfig context)
      --context string     kubeconfig context to use
      --kubeconfig string  path to kubeconfig file
  -o, --output string      output format: text or json (default "text")
      --version            print version and exit

Exit code is 0 whenever a diagnosis is produced, even for an unhealthy
pod. It is 1 only on error (pod not found, no cluster access, bad flags).
`

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	// Help is a success, on stdout, wherever it appears before "--".
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" || a == "-help" {
			fmt.Fprint(os.Stdout, usage)
			return 0
		}
	}
	// Accept "pod <name>" as kubectl passes it, and bare "<name>".
	// Flags may come before or after the name, so pull positionals out
	// first with a tolerant scan, then let flag parse the rest.
	positionals, flagArgs := splitArgs(args)

	fs := flag.NewFlagSet("kubectl-why", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	var namespace, kubeContext, kubeconfig, output string
	var showVersion bool
	fs.StringVar(&namespace, "n", "", "")
	fs.StringVar(&namespace, "namespace", "", "")
	fs.StringVar(&kubeContext, "context", "", "")
	fs.StringVar(&kubeconfig, "kubeconfig", "", "")
	fs.StringVar(&output, "o", "text", "")
	fs.StringVar(&output, "output", "text", "")
	fs.BoolVar(&showVersion, "version", false, "")
	if err := fs.Parse(flagArgs); err != nil {
		return 1
	}
	if showVersion {
		fmt.Println("kubectl-why", version)
		return 0
	}
	output = strings.ToLower(output)
	if output != "text" && output != "json" {
		fmt.Fprintf(os.Stderr, "unknown output format %q (want text or json)\n", output)
		return 1
	}

	name, err := podName(positionals)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprint(os.Stderr, usage)
		return 1
	}

	client, err := kube.New(kube.Options{
		Kubeconfig: kubeconfig,
		Context:    kubeContext,
		Namespace:  namespace,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pod, events, warning, err := client.Pod(ctx, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			fmt.Fprintf(os.Stderr, "pod %q not found in namespace %q\n", name, client.Namespace)
		} else {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		return 1
	}

	diag := diagnose.New().Diagnose(diagnose.Input{
		Pod:    pod,
		Events: events,
		Now:    time.Now(),
	})
	result := report.Result{
		Pod:       pod.Name,
		Namespace: pod.Namespace,
		Phase:     string(pod.Status.Phase),
		Diagnosis: diag,
		Warning:   warning,
	}
	if warning != "" && output != "json" {
		fmt.Fprintln(os.Stderr, "warning:", warning)
	}
	if output == "json" {
		err = report.JSON(os.Stdout, result)
	} else {
		err = report.Text(os.Stdout, result)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

// podName accepts ["pod", name], ["pods", name], ["po", name] or [name].
func podName(positionals []string) (string, error) {
	switch len(positionals) {
	case 1:
		// Bare "pod" is a missing name, not a pod called "pod".
		if positionals[0] == "pod" || positionals[0] == "pods" || positionals[0] == "po" {
			return "", fmt.Errorf("expected a pod name after %q", positionals[0])
		}
		return positionals[0], nil
	case 2:
		switch positionals[0] {
		case "pod", "pods", "po":
			return positionals[1], nil
		}
		return "", fmt.Errorf("only pods are supported for now, not %q", positionals[0])
	default:
		return "", fmt.Errorf("expected a pod name")
	}
}

var valueFlags = map[string]bool{
	"-n": true, "--namespace": true, "-namespace": true,
	"--context": true, "-context": true,
	"--kubeconfig": true, "-kubeconfig": true,
	"-o": true, "--output": true, "-output": true,
}

// splitArgs separates positionals from flags so both
// "kubectl why pod x -n prod" and "kubectl why -n prod pod x" work.
func splitArgs(args []string) (positionals, flags []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			// Everything after "--" is positional, even if it
			// looks like a flag.
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			positionals = append(positionals, a)
			continue
		}
		// Joined short flags kubectl users type: -nprod, -ojson.
		if len(a) > 2 && a[1] != '-' && valueFlags[a[:2]] && !strings.Contains(a, "=") {
			flags = append(flags, a[:2], a[2:])
			continue
		}
		flags = append(flags, a)
		name := a
		if eq := strings.Index(a, "="); eq >= 0 {
			name = a[:eq]
		} else if valueFlags[name] && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return positionals, flags
}
