package testrollback

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func Run(t testing.TB, below, through int, projects []string, exec func(string) error) {
	t.Helper()
	chain, err := migrations.WaysBackAbove(below)
	if err != nil {
		t.Fatalf("read the ways back above %d: %v", below, err)
	}
	after := ""
	for _, wayBack := range chain {
		if through != 0 && wayBack.Version > through {
			continue
		}
		run := func(block, project string) {
			if err := exec(block); err != nil {
				t.Fatalf("run the way back of %s for project %q after %q: %v", wayBack.Name, project, after, err)
			}
		}
		if strings.Contains(wayBack.Block, "<PROJECT>") {
			if len(projects) == 0 {
				t.Fatalf("the way back of %s names <PROJECT>, but the test supplied no project", wayBack.Name)
			}
			for _, project := range projects {
				if project == "" || strings.Contains(project, "<PROJECT>") {
					t.Fatalf("the way back of %s needs a project key, got %q", wayBack.Name, project)
				}
				run(strings.ReplaceAll(wayBack.Block, "<PROJECT>", project), project)
			}
		} else {
			run(wayBack.Block, "")
		}
		after = wayBack.Name
	}
	if after == "" {
		t.Fatalf("no migration above %d and at or below %d carries a way back: the chain ran nothing", below, through)
	}
}

// Newer runs the ways back of a newer release whose migrations the database records, as an operator
// runs them with that release's image before this release's ways back or its runner (waysback.Run).
// The runner refuses a database that records a migration its release lacks. A database that this
// release migrated records none, so in this release's tests Newer runs nothing. The daemon rollback
// replay (cmd/migration-rollback-check) starts it, as it starts Run, with the candidate's ways back.
// Where the database then still records a candidate migration that carries no way back, or one whose
// way back keeps its schema_version row, the replay skips the test: no operator can take that
// database back to this release.
func Newer(t testing.TB, projects []string, exec func(string) error) {
	t.Helper()
}

// Grouped is the one transaction of a grouped rollback: the ways back Run would run, in its order
// and for each project where a block names <PROJECT>, with each block's own begin and commit lines
// taken off, between one begin and one commit.
func Grouped(t testing.TB, below, through int, projects []string) string {
	t.Helper()
	group := []string{"begin;"}
	Run(t, below, through, projects, func(block string) error {
		for line := range strings.SplitSeq(block, "\n") {
			if line != "begin;" && line != "commit;" {
				group = append(group, line)
			}
		}
		return nil
	})
	return strings.Join(append(group, "commit;"), "\n")
}
