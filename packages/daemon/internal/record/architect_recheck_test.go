package record

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestFailedArchitectRecheckCannotCarryAnotherTaskOrTarget(t *testing.T) {
	const issue = "LEGION-208"
	at := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	launch := uint64(0)
	plain := SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Generation: 2, RecheckFailedLaunch: &launch}
	for _, tc := range []struct {
		name   string
		change func(*SuperviseRequest)
	}{
		{"existing architect at launch zero", nil},
		{"a second task", func(r *SuperviseRequest) { r.Task = "duplicate" }},
		{"a child's architect", func(r *SuperviseRequest) { r.Tree = "LEGION-209" }},
		{"a fresh session", func(r *SuperviseRequest) { r.FreshSession = true }},
		{"a different operation", func(r *SuperviseRequest) { r.Op = "suspend" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := plain
			if tc.change != nil {
				tc.change(&payload)
			}
			row, err := NewOutboxRow(issue, payload, at)
			if (err == nil) != (tc.change == nil) {
				t.Fatalf("queue recheck: %v", err)
			}
			if err == nil {
				got, err := DecodeOutboxPayload(row)
				if err != nil || got.(SuperviseRequest).RecheckFailedLaunch == nil || *got.(SuperviseRequest).RecheckFailedLaunch != 0 {
					t.Fatalf("decode launch zero: %+v, %v", got, err)
				}
			}
		})
	}
}
