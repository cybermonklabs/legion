// Package testrollback runs migration ways back through a test's own SQL executor.
package testrollback

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// Run executes the ways back above below and at or below through, newest first.
// A zero through includes every migration above below. Global blocks run once;
// a block naming <PROJECT> runs once for each project, with its key substituted.
// The caller supplies the executor so its connection and transaction handling stay local.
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
