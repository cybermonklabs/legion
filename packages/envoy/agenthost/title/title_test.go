package title

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestTitleResolution(t *testing.T) {
	const session = "12345678-1234-4567-8123-123456789012"
	base := t.TempDir()
	directory := "/workspace/source"
	vars := map[string]string{"TMUX": "/tmp/with,comma,42,0", "TMUX_PANE": "%2"}
	lookup := func(key string) (string, bool) { value, ok := vars[key]; return value, ok }
	calls := 0
	query := func(_ context.Context, socket, pane, format string) (string, error) {
		calls++
		if socket != "/tmp/with,comma" || pane != "%2" || format != "#{session_name}\t#{window_name}\t#{automatic-rename}\t#{session_group}\t#{pid}\t#{pane_pid}" {
			t.Fatalf("tmux lookup %q %q %q", socket, pane, format)
		}
		return "other\twindow\t0\tgroup\t42\t7\n", nil
	}
	path := ChosenFile(base, session)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("Chosen \x1b[35m title\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, each := range []struct {
		name, want, explicit string
		keep                 bool
		ownPID               int
		queries              int
	}{
		{"explicit", "Explicit title", "Explicit\n title", true, 7, 0},
		{"chosen", "Chosen title", "", true, 7, 0},
		{"owned pane", "group:window 12345678", "", false, 7, 1},
		{"unowned pane", "source 12345678", "", false, 8, 1},
	} {
		t.Run(each.name, func(t *testing.T) {
			vars["ENVOY_SESSION_TITLE"] = each.explicit
			if !each.keep {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			before := calls
			got := resolve(t.Context(), base, directory, session, lookup, query, func(pid int) bool { return pid == each.ownPID })
			if got != each.want || calls-before != each.queries {
				t.Fatalf("title = %q with %d tmux calls, want %q with %d", got, calls-before, each.want, each.queries)
			}
			if !each.keep {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("fallback was persisted as chosen title: %v", err)
				}
			}
		})
	}
}
