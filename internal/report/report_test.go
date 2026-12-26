package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Satya-jit/kubectl-why/internal/diagnose"
)

func sample() Result {
	return Result{
		Pod: "checkout-abc", Namespace: "prod", Phase: "Running",
		Warning: "could not read events",
		Diagnosis: diagnose.Diagnosis{
			Code: "crash_loop", Container: "app",
			Title: "CrashLoopBackOff — the app keeps exiting", Summary: "It exits.",
			Confidence: diagnose.High,
			Evidence:   []string{"restarts: 7"},
			Try:        []string{"kubectl logs checkout-abc -n prod --previous"},
		},
	}
}

func TestText(t *testing.T) {
	var buf bytes.Buffer
	if err := Text(&buf, sample()); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"prod/checkout-abc (Running)", "Evidence:", "restarts: 7", "Try:", "--previous"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestJSON(t *testing.T) {
	var buf bytes.Buffer
	if err := JSON(&buf, sample()); err != nil {
		t.Fatal(err)
	}
	var decoded Result
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Diagnosis.Title == "" || decoded.Pod != "checkout-abc" || decoded.Diagnosis.Code != "crash_loop" || decoded.Warning == "" {
		t.Errorf("decoded = %+v", decoded)
	}
}
