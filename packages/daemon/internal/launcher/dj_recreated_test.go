package launcher

// LEGION_WORKSPACE_RECREATED on the old path, by a tester of INFRA-8609. Each line DJRECREATED is compared
// with the same line of the parent commit.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// djWritten has milliseconds, as the table keeps them.
var djWritten = time.Date(2026, 10, 8, 12, 0, 0, 123_000_000, time.UTC)

type djRecreatedCase struct {
	name      string
	workspace bool // LEGION_WORKSPACE is set
	resume    bool // the start resumes a session
	record    func(t *testing.T, dir string)
	want      string
}

func djRecordAt(at time.Time) func(*testing.T, string) {
	return func(t *testing.T, dir string) {
		if err := workspace.RecordCreated(dir, at); err != nil {
			t.Fatal(err)
		}
	}
}

func djRecordText(text string) func(*testing.T, string) {
	return func(t *testing.T, dir string) {
		if err := os.WriteFile(filepath.Join(dir, ".jj", "legion-created"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func djRecreatedCases() []djRecreatedCase {
	none := func(*testing.T, string) {}
	return []djRecreatedCase{
		{"no creation record", true, true, none, "false"},
		{"made an hour before the last line", true, true, djRecordAt(djWritten.Add(-time.Hour)), "false"},
		{"made a millisecond before the last line", true, true, djRecordAt(djWritten.Add(-time.Millisecond)), "false"},
		{"made at the instant of the last line", true, true, djRecordAt(djWritten), "false"},
		{"made a nanosecond after the last line", true, true, djRecordAt(djWritten.Add(time.Nanosecond)), "true"},
		{"made 999 microseconds after the last line", true, true, djRecordAt(djWritten.Add(999 * time.Microsecond)), "true"},
		{"made an hour after the last line", true, true, djRecordAt(djWritten.Add(time.Hour)), "true"},
		{"made in 2100", true, true, djRecordAt(time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)), "true"},
		{"made in 1960", true, true, djRecordAt(time.Date(1960, 1, 1, 0, 0, 0, 0, time.UTC)), "false"},
		{"a record of the zero time", true, true, djRecordText("0001-01-01T00:00:00Z\n"), "false"},
		{"a record that is no time", true, true, djRecordText("soon\n"), "false"},
		{"an empty record", true, true, djRecordText(""), "false"},
		{"a record in another zone, after the last line", true, true, djRecordText(djWritten.Add(time.Hour).In(time.FixedZone("X", 5*3600)).Format(time.RFC3339Nano) + "\n"), "true"},
		{"a record that is a directory", true, true, func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, ".jj", "legion-created"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "false"},
		{"no workspace", false, true, none, "false"},
		{"a workspace made after the last line, and no resume", true, false, djRecordAt(djWritten.Add(time.Hour)), "false"},
	}
}

// TestDJRecreatedForAnOmpWorker is not parallel: it sets the process's LEGION_WORKSPACE_RECREATED, as the
// launcher's own test does, to see that the launcher puts its own value in its place.
func TestDJRecreatedForAnOmpWorker(t *testing.T) {
	t.Setenv(WorkspaceRecreatedVariable, "true")
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_djrecreated")
	conn, err := ompsessions.Connect(context.Background(), dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	g := newRig(t)
	for i, tc := range djRecreatedCases() {
		sessionFile := filepath.Join(t.TempDir(), "sessions", fmt.Sprintf("2026-10-08T12-00-00-000Z_%04d.jsonl", i))
		if _, err := ompsessions.Import(context.Background(), conn, sessionFile, []byte("{}\n"), djWritten); err != nil {
			t.Fatal(err)
		}
		dir := newWorkspace(t)
		tc.record(t, dir)
		env := []string{ompsessions.DSNFileVariable + "=" + dsnFile}
		if tc.workspace {
			env = append(env, "LEGION_WORKSPACE="+dir)
		}
		resume := sessionFile
		if !tc.resume {
			resume = ""
		}
		got := g.toldRecreated(uint64(i+1), env, resume)
		t.Logf("DJRECREATED omp %q %q", tc.name, got)
		if got != tc.want {
			t.Errorf("an Oh My Pi worker with %s was told %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDJRecreatedForAClaudeCodeWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range djRecreatedCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newClaudeRig(t, Config{})
			c.seed(c.transcript, "{\"n\":1}\n", djWritten)
			dir := newWorkspace(t)
			tc.record(t, dir)
			var extra []string
			if tc.workspace {
				extra = append(extra, "LEGION_WORKSPACE="+dir)
			}
			file := filepath.Join(t.TempDir(), "told")
			c.launch(1, fmt.Sprintf(`printf '%%s' "$%s" > %q.tmp && mv %q.tmp %q; exec sleep 600`, WorkspaceRecreatedVariable, file, file, file), tc.resume, extra...)
			got := seen(t, file)
			c.stopSaving(1)
			t.Logf("DJRECREATED claude %q %q", tc.name, got)
			if got != tc.want {
				t.Errorf("a Claude Code worker with %s was told %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}
