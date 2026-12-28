//go:build !legion_stagefault

package daemon

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"
)

func TestANormalBuildWarnsThatItInjectsNoOwnerFaults(t *testing.T) {
	t.Parallel()
	const path = "/run/legion/owner-faults"
	for _, tc := range []struct {
		name    string
		environ []string
		warns   int
	}{
		{"set", []string{"HOME=/root", "OWNER_FAULTS_FILE=" + path}, 1},
		{"unset", []string{"HOME=/root"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			r := &outbox{log: slog.New(slog.NewJSONHandler(&logs, nil))}
			stagedOwnerFaults(r, tc.environ)
			warns := 0
			for line := range bytes.Lines(logs.Bytes()) {
				var entry map[string]any
				if err := json.Unmarshal(line, &entry); err != nil {
					t.Fatalf("log line %q: %v", line, err)
				}
				if entry[slog.LevelKey] != slog.LevelWarn.String() {
					t.Errorf("log line %q is not a warning", line)
					continue
				}
				for _, value := range entry {
					if value == path {
						warns++
					}
				}
			}
			if warns != tc.warns || r.ownerFaults != "" {
				t.Fatalf("warnings naming %s = %d, owner faults file = %q; want %d warnings and no faults file", path, warns, r.ownerFaults, tc.warns)
			}
		})
	}
}
