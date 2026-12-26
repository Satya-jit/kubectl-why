package main

import (
	"reflect"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	tests := []struct {
		args      []string
		wantPos   []string
		wantFlags []string
	}{
		{[]string{"pod", "x", "-n", "prod"}, []string{"pod", "x"}, []string{"-n", "prod"}},
		{[]string{"-n", "prod", "pod", "x"}, []string{"pod", "x"}, []string{"-n", "prod"}},
		{[]string{"pod", "x", "--namespace=prod", "-o", "json"}, []string{"pod", "x"}, []string{"--namespace=prod", "-o", "json"}},
		{[]string{"x"}, []string{"x"}, nil},
		{[]string{"pod", "x", "-nprod", "-ojson"}, []string{"pod", "x"}, []string{"-n", "prod", "-o", "json"}},
		{[]string{"pod", "--", "-weird-name"}, []string{"pod", "-weird-name"}, nil},
		{[]string{"--", "pod", "x"}, []string{"pod", "x"}, nil},
	}
	for _, tc := range tests {
		pos, flags := splitArgs(tc.args)
		if !reflect.DeepEqual(pos, tc.wantPos) || !reflect.DeepEqual(flags, tc.wantFlags) {
			t.Errorf("splitArgs(%v) = %v, %v; want %v, %v", tc.args, pos, flags, tc.wantPos, tc.wantFlags)
		}
	}
}

func TestPodName(t *testing.T) {
	for _, in := range [][]string{{"x"}, {"pod", "x"}, {"po", "x"}} {
		if name, err := podName(in); err != nil || name != "x" {
			t.Errorf("podName(%v) = %q, %v", in, name, err)
		}
	}
	if _, err := podName([]string{"deployment", "x"}); err == nil {
		t.Error("expected error for non-pod resource")
	}
	if _, err := podName(nil); err == nil {
		t.Error("expected error for no args")
	}
	if _, err := podName([]string{"pod"}); err == nil {
		t.Error("expected error for bare pod with no name")
	}
}

func TestRunHelpExitsZero(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"pod", "x", "-h"}} {
		if code := run(args); code != 0 {
			t.Errorf("run(%v) = %d, want 0", args, code)
		}
	}
}
