package daemon

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestTheBackfillUnderAPaneUserPassesWhatAPaneLeftBelowTheClones(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat(realGit); err != nil {
		t.Skipf("no git at %s: %v", realGit, err)
	}
	for _, entry := range cloneEntries {
		for _, paneUser := range []bool{true, false} {
			deployment := "no pane user"
			if paneUser {
				deployment = "a pane user"
			}
			t.Run(entry.name+"/"+deployment, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				pool := isolatedOutboxPool(t)
				if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
					values ('LEGION-301', 'LEGION-301', 'LEGION', 'existing', 'implementing', 1, 'in_progress', 'A', 1)`); err != nil {
					t.Fatal(err)
				}
				state := t.TempDir()
				located, err := workspace.Location(state, ghrepo.MustParse("acme/widgets"), "LEGION-301")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(located.Clone, ".git"), 0o750); err != nil {
					t.Fatal(err)
				}
				entered, _ := entry.leave(t, workspace.CloneRoot(state))
				github := newNamedGitHub(t, map[string]string{"acme/widgets": "Acme/Widgets@main"})
				client := &listingDispatch{summaries: []dispatch.IssueSummary{{Key: "LEGION-301", ResolvedRepo: "acme/widgets"}}}
				var logs syncBuffer
				acts := newPaneActs(nil, nil, "")
				if paneUser {
					acts = newPaneActs(paneUserOf(t, rigPaneUser, &paneUserSwitch{}), nil, "")
				}

				left, err := backfillRepositories(ctx, repositoryBackfill{
					pool: pool, records: record.NewStore(), client: client, project: "LEGION", stateDir: state, acts: acts,
					named: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now), reads: productionRepositoryReads(),
					log: slog.New(slog.NewTextHandler(&logs, nil)),
				})

				if !paneUser {
					switch {
					case entry.backfillRefusesWithNoPaneUser && err == nil:
						t.Errorf("the backfill with no pane user went on over %s, want the boot stopped: with no pane user every entry there is the daemon's own", entered)
					case !entry.backfillRefusesWithNoPaneUser && err != nil:
						t.Errorf("the backfill with no pane user stopped the boot over %s: %v; want it to go on, as a backfill with no pane user goes on past such an entry", entered, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("the backfill under a pane user stopped the boot over %s: %v; a pane cannot stop a boot", entered, err)
				}
				if got := recordedIssue(t, &workflowRuntime{pool: pool, records: record.NewStore()}, "LEGION-301"); left || got.Repo != "acme/widgets" {
					t.Errorf("LEGION-301 is left %t with the repository %q after the backfill, want it filled from its clone's spelling, acme/widgets", left, got.Repo)
				}
				want := 1
				if entry.aCloneToTheBackfill {
					want = 0
				}
				if named := logLinesNaming(logs.String(), "path", entered); len(named) != want {
					t.Errorf("the backfill named %s in %d lines, want %d; the log reads:\n%s", entered, len(named), want, logs.String())
				}
			})
		}
	}
}
