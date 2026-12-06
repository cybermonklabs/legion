package requests

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// TestPreservationPatternsResolveOneValidProject reads only trusted enrollment, launcher and
// account mappings. A match from any of them restricts the grant, even where serviceOf cannot
// resolve a service today. Disagreeing keys, overlapping patterns and invalid captures release
// nothing rather than falling through to an ordinary service or taking the union of projects.
// Repeated matches of the same key remain one project. No enrollment project claim is needed.
func TestPreservationPatternsResolveOneValidProject(t *testing.T) {
	const pattern = "legion-{key}-session-preserve"
	const account = "system:serviceaccount:agent-sessions:preserve"
	for _, row := range []struct {
		name, setting, launcher, bound string
		enrollers                      map[string][]string
		want                           preservation
	}{
		{"unset", "", "legion-acme-session-preserve", "legion-acme-session-preserve", nil, preservation{}},
		{"ordinary service", pattern, "worker", "worker", nil, preservation{}},
		{"resolved pod service", pattern, "legion-acme-session-preserve", "legion-acme-session-preserve", nil, preservation{true, "ACME"}},
		{"resolved enrolled service", pattern, "daemon", "legion-acme-session-preserve", map[string][]string{"daemon": {"legion-acme-session-preserve"}}, preservation{true, "ACME"}},
		{"unresolved bound service still restricts", pattern, "worker", "legion-acme-session-preserve", nil, preservation{true, "ACME"}},
		{"recorded launcher still restricts", pattern, "legion-acme-session-preserve", "worker", nil, preservation{true, "ACME"}},
		{"unbound account still restricts", pattern, "legion-acme-session-preserve", "", nil, preservation{true, "ACME"}},
		{"different trusted keys", pattern, "legion-acme-session-preserve", "legion-other-session-preserve", nil, preservation{true, ""}},
		{"different resolved and recorded keys", pattern, "legion-acme-session-preserve", "legion-other-session-preserve", map[string][]string{"legion-acme-session-preserve": {"legion-other-session-preserve"}}, preservation{true, ""}},
		{"empty capture", pattern, "legion--session-preserve", "worker", nil, preservation{true, ""}},
		{"invalid capture", pattern, "legion-1acme-session-preserve", "worker", nil, preservation{true, ""}},
		{"valid and invalid identities", pattern, "legion-acme-session-preserve", "legion--session-preserve", nil, preservation{true, ""}},
		{"overlapping patterns disagree", "preserve-{key} preserve-a{key}", "preserve-aabc", "preserve-aabc", nil, preservation{true, ""}},
		{"repeated same-key matches", pattern + " " + pattern, "legion-acme-session-preserve", "legion-acme-session-preserve", nil, preservation{true, "ACME"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			patterns, err := record.ParseServicePatterns(row.setting)
			if err != nil {
				t.Fatal(err)
			}
			m := &Machine{SessionPreserve: patterns, ServicesByAccount: map[string]string{account: row.bound}, ServiceEnrollers: row.enrollers}
			e := enrollmentRow{Kind: "pod", Service: &row.launcher, Subject: new(account)}
			got := m.preservationOf(e)
			if got != row.want {
				t.Fatalf("preservationOf (resolved %q, launcher %q, bound %q) = %+v; want %+v", m.serviceOf(e), row.launcher, row.bound, got, row.want)
			}
			if got.restricted && got.project == "" {
				if err := m.preserved(t.Context(), got, nil, nil); !errors.Is(err, ErrSessionPreserveScope) || !IsRefusal(err) {
					t.Fatalf("ambiguous or invalid identity releases with %v; want a classified scope refusal", err)
				}
			}
			if !got.restricted {
				if err := m.preserved(t.Context(), got, nil, nil); err != nil {
					t.Fatalf("ordinary service asks preservation dependencies: %v", err)
				}
			}
		})
	}
}
