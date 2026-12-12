package collect

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// localReads is every git subcommand the collector runs: each reads the clone it is given and
// none reaches a remote.
var localReads = []string{"cat-file", "rev-parse", "rev-list", "merge-base", "diff", "diff-tree", "merge-tree", "for-each-ref"}

// The collector's git reaches no remote: every command it runs is one of the local reads, and
// every one of them carries protocol.allow=never, which leaves git no transport to reach one
// with. A clone whose origin is a URL nothing answers, and a head that clone does not hold,
// changes none of that: the head is a missing input of the window, and no command fetches it.
func TestTheCollectorsGitReachesNoRemote(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// origin, where set, is the remote the clone names before the collect.
		origin string
		check  func(t *testing.T, out string, fixture *fixture)
	}{
		{
			name: "a clone with no remote at all",
			check: func(t *testing.T, out string, fixture *fixture) {
				t.Helper()
				if len(fixture.gitCommands()) == 0 {
					t.Error("the collector ran no git command, so this test read none")
				}
			},
		},
		{
			name:   "a clone whose origin nothing answers, and a head it does not hold",
			origin: "https://127.0.0.1:1/acme/repo-1.git",
			check: func(t *testing.T, out string, fixture *fixture) {
				t.Helper()
				lacking := strings.Repeat("c", 40)
				var missing []raw.GitMissing
				for _, line := range rawLines(t, out, filepath.Join(raw.RawGitDir, "acme__repo-1.jsonl")) {
					read, err := raw.ParseGitLine([]byte(line))
					if err != nil {
						t.Fatalf("the git line %s: %v", line, err)
					}
					if read.Kind == raw.GitMissingLine {
						missing = append(missing, read.Missing)
					}
				}
				held := slices.ContainsFunc(missing, func(m raw.GitMissing) bool {
					return m.PR == 77 && m.Head == lacking && m.Reason == raw.GitHeadUnreachable
				})
				if !held {
					t.Errorf("the git file holds the missing inputs %+v, want the head %s of #77 as %s",
						missing, lacking, raw.GitHeadUnreachable)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			fixture := newFixture(t, out)
			if row.origin != "" {
				run := fixturegit.Isolated(t, t.TempDir())
				run.Run(fixture.clone, "git", "remote", "add", "origin", row.origin)
			}
			before := cloneObjects(t, fixture.clone)
			if _, err := Collect(context.Background(), fixture.cfg); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			for _, argv := range fixture.gitCommands() {
				if sub := gitSubcommand(argv); !slices.Contains(localReads, sub) {
					t.Errorf("the collector ran `%s`; it runs only %s", strings.Join(argv, " "), strings.Join(localReads, ", "))
				}
				if !slices.Contains(argv, "protocol.allow=never") {
					t.Errorf("the collector ran `%s` without protocol.allow=never", strings.Join(argv, " "))
				}
			}
			if after := cloneObjects(t, fixture.clone); !slices.Equal(before, after) {
				t.Errorf("the clone's refs are %v after the collect and were %v before: the collector fetched", after, before)
			}
			row.check(t, out, fixture)
		})
	}
}

// A clone's own configuration cannot let the collector's git reach a remote, and neither can the
// environment the collection runs in: git reads GIT_ALLOW_PROTOCOL ahead of protocol.allow, so
// the collector's git sets it itself and leaves no transport at all. The test process allows the
// file transport (fixtureenv.Guard), and a read of a file remote that this environment answers
// is refused under the collector's.
func TestTheCollectorsGitTakesNoTransportFromTheProcesssEnvironment(t *testing.T) {
	t.Parallel()
	if allowed := os.Getenv("GIT_ALLOW_PROTOCOL"); allowed != "file" {
		t.Fatalf("the test process allows the transports %q, want file: this test proves nothing without one it allows", allowed)
	}
	clone, _, _, _, _, _, _ := buildRepository(t)
	remote := "file://" + clone
	run := fixturegit.Isolated(t, t.TempDir())
	if out, err := run.Try(clone, "git", "ls-remote", remote); err != nil {
		t.Fatalf("`git ls-remote %s` in the test's own environment: %v\n%s; this test proves nothing unless it answers", remote, err, out)
	}
	guarded := &gitClone{dir: clone, guard: &gitGuard{limit: DefaultMemoryCap}}
	read := guarded.read(context.Background(), nil, "ls-remote", remote)
	if read.ok() {
		t.Errorf("the collector's git read the remote %s:\n%s", remote, read.stdout)
	}
}

// gitSubcommand is the subcommand of one git command line: the first word after git's own -c and
// -C options, which every command the collector runs carries.
func gitSubcommand(argv []string) string {
	for i := 1; i < len(argv); i++ {
		switch argv[i] {
		case "-c", "-C":
			i++
		default:
			return argv[i]
		}
	}
	return ""
}

// cloneObjects is the refs the clone holds, by name and commit: a fetch would add one.
func cloneObjects(t *testing.T, clone string) []string {
	t.Helper()
	run := fixturegit.Isolated(t, t.TempDir())
	refs := strings.Fields(run.Out(clone, "git", "for-each-ref", "--format=%(refname) %(objectname)"))
	slices.Sort(refs)
	return refs
}

// rawLines is the lines of the raw directory's file name, which the collector wrote.
func rawLines(t *testing.T, dir, name string) []string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read the raw directory's %s: %v", name, err)
	}
	return strings.Split(strings.TrimSpace(string(content)), "\n")
}
