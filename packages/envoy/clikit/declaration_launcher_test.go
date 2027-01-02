package clikit_test

import (
	"strings"
	"testing"
)

func TestDispatchLauncherVerbs(t *testing.T) {
	for _, tc := range []struct {
		path  string
		valid bool
	}{
		{"read", true}, {"search", true}, {"related", true}, {"api", true}, {"report", true},
		{"agent view", true}, {"task start", true}, {"task take", true}, {"task wait", true}, {"task report", true},
		{"plan register", true}, {"deployment plan", true}, {"claim retry", true},
		{"plan", false}, {"wait register", false}, {"publish view", false},
		{"resend", false}, {"start-task", false}, {"declare-wait", false}, {"task resend", false},
		{"wait", false}, {"take", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			err := named("dispatch", strings.Fields(tc.path), declaration()).Check()
			if tc.valid && err != nil {
				t.Fatal(err)
			}
			if !tc.valid && (err == nil || !strings.Contains(err.Error(), "dispatch "+tc.path)) {
				t.Fatalf("validation = %v, want refusal naming dispatch %s", err, tc.path)
			}
		})
	}
}
