package recon_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/recon"
)

func moment(hour int) time.Time {
	return time.Date(2001, 3, 5, 0, 0, 0, 0, time.UTC).Add(time.Duration(hour) * time.Hour)
}

type auditSpec struct {
	hour   int
	action string
	fields string
}

func audit(t *testing.T, spec auditSpec) recon.AuditEntry {
	t.Helper()
	fields := ""
	if spec.fields != "" {
		fields = "," + spec.fields
	}
	entry, err := recon.ParseAuditEntry([]byte(fmt.Sprintf(`{"@timestamp":%d,"action":%q%s}`, moment(spec.hour).UnixMilli(), spec.action, fields)))
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func auditEntries(t *testing.T, specs []auditSpec) []recon.AuditEntry {
	t.Helper()
	entries := make([]recon.AuditEntry, 0, len(specs))
	for _, spec := range specs {
		entries = append(entries, audit(t, spec))
	}
	return entries
}

// Invalid envelopes must not acquire a fabricated action or epoch timestamp.
func TestAuditEntryRequiresItsEnvelope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		why  string
	}{
		{"no timestamp", `{"action":"repo.add_member"}`, "audit entry has no @timestamp"},
		{"null timestamp", `{"@timestamp":null,"action":"repo.add_member"}`, "audit entry has no @timestamp"},
		{"text timestamp", `{"@timestamp":"yesterday","action":"repo.add_member"}`, "audit entry @timestamp:"},
		{"no action", `{"@timestamp":1}`, "audit entry has no action"},
		{"empty action", `{"@timestamp":1,"action":""}`, "audit entry has no action"},
		{"not an object", `[]`, "audit entry:"},
		{"broken JSON", `{`, "unexpected end of JSON input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := recon.ParseAuditEntry([]byte(tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("ParseAuditEntry = %v; want %q", err, tc.why)
			}
		})
	}
}

// Milliseconds, including the fractional second, must survive decoding.
func TestAuditEntryKeepsMilliseconds(t *testing.T) {
	t.Parallel()
	entry, err := recon.ParseAuditEntry([]byte(`{"@timestamp":983750400123,"action":"repo.update_member","old_permissions":"{\"push\":true}"}`))
	if err != nil {
		t.Fatal(err)
	}
	if entry.At.UnixMilli() != 983750400123 || entry.Action != "repo.update_member" {
		t.Fatalf("entry = %+v; want the exact action and millisecond", entry)
	}
}

// The audit range is shared by both reconstructions; no later event may be
// silently clipped, and an invalid range cannot masquerade as an empty history.
func TestReconstructionsRefuseUnboundedInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		from  time.Time
		to    time.Time
		entry *recon.AuditEntry
		why   string
	}{
		{"zero start", time.Time{}, moment(4), nil, "reconstruction needs From before To, both nonzero"},
		{"zero end", moment(0), time.Time{}, nil, "reconstruction needs From before To, both nonzero"},
		{"reversed", moment(4), moment(0), nil, "reconstruction needs From before To, both nonzero"},
		{"empty span", moment(0), moment(0), nil, "reconstruction needs From before To, both nonzero"},
		{"after collection", moment(0), moment(4), &recon.AuditEntry{At: moment(5), Action: "repo.add_member"}, "audit action repo.add_member at 2001-03-05T05:00:00Z is after collection time 2001-03-05T04:00:00Z"},
		{"no event time", moment(0), moment(4), &recon.AuditEntry{Action: "team.add_member"}, `audit action "team.add_member" has no action or timestamp`},
		{"no event action", moment(0), moment(4), &recon.AuditEntry{At: moment(2)}, `audit action "" has no action or timestamp`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var entries []recon.AuditEntry
			if tc.entry != nil {
				entries = []recon.AuditEntry{*tc.entry}
			}
			_, permissionErr := recon.Permission(recon.PermissionInput{Repository: "acme/repo-1", From: tc.from, To: tc.to, Audit: entries})
			_, checksErr := recon.RequiredChecks(recon.RequiredChecksInput{Repository: "acme/repo-1", Branch: "main", From: tc.from, To: tc.to, Audit: entries})
			for _, err := range []error{permissionErr, checksErr} {
				if err == nil || err.Error() != tc.why {
					t.Errorf("reconstruction error = %v; want %q", err, tc.why)
				}
			}
		})
	}
}
