// Package report renders a Diagnosis for humans (text) or tools (JSON).
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/Satya-jit/kubectl-why/internal/diagnose"
)

// Result is the full output: which pod, and what we concluded.
type Result struct {
	Pod       string             `json:"pod"`
	Namespace string             `json:"namespace"`
	Phase     string             `json:"phase"`
	Diagnosis diagnose.Diagnosis `json:"diagnosis"`
	// Warning is set when part of the evidence could not be read
	// (e.g. events denied by RBAC). Text mode prints it to stderr;
	// JSON consumers get it here.
	Warning string `json:"warning,omitempty"`
}

// Text writes the human form: summary first, evidence, then next steps.
func Text(w io.Writer, r Result) error {
	d := r.Diagnosis
	var b strings.Builder
	fmt.Fprintf(&b, "%s/%s (%s)\n\n", r.Namespace, r.Pod, r.Phase)
	fmt.Fprintf(&b, "%s\n\n%s\n", d.Title, d.Summary)
	if len(d.Evidence) > 0 {
		b.WriteString("\nEvidence:\n")
		for _, e := range d.Evidence {
			fmt.Fprintf(&b, "  - %s\n", e)
		}
	}
	if len(d.Try) > 0 {
		b.WriteString("\nTry:\n")
		for _, t := range d.Try {
			fmt.Fprintf(&b, "  %s\n", t)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// JSON writes the machine form.
func JSON(w io.Writer, r Result) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}
