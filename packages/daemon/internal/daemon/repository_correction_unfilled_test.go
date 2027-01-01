package daemon

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

const unfilledKey = "LEGION-1121"

func recordUnfilled(t *testing.T, w *workflowRuntime, key string) {
	t.Helper()
	recordCorrectionRoot(t, w.pool, w.records, key, key, 0)
	if _, err := w.pool.Exec(context.Background(), "update issues set repo = '', default_branch = '', github_repo = '' where key = $1", key); err != nil {
		t.Fatalf("empty the repository of %s: %v", key, err)
	}
}

func applyCorrection(t *testing.T, w *workflowRuntime, fact intake.DispatchIssue) {
	t.Helper()
	if err := store.Transact(context.Background(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := w.records.Issue(ctx, tx, fact.Key)
		if err != nil {
			return err
		}
		return w.engine.ApplyRepositoryChange(ctx, tx, *stored, fact)
	}); err != nil {
		t.Fatalf("apply the correction of %s: %v", fact.Key, err)
	}
}

func TestNoPassCorrectsARecordWithNoRepositoryAndTheBackfillFillsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	implement := "implement " + strangerRepo
	for _, tc := range []struct {
		name string
		pass func(t *testing.T, w *workflowRuntime)
	}{
		{name: "a live event", pass: func(t *testing.T, w *workflowRuntime) {
			prepared, err := prepareAsDelivered(t, w, intake.DispatchIssue{Key: unfilledKey, Seq: 2, Type: "issue.updated", Status: "in_progress",
				Title: unfilledKey, Rank: "A", HandedOver: true, ResolvedRepo: strangerRepo})
			if err != nil {
				t.Fatalf("prepare the event: %v", err)
			}
			applyCorrection(t, w, prepared)
		}},
		{name: "a hand-over the outbox prepares", pass: func(t *testing.T, w *workflowRuntime) {
			handover, err := w.prepareHandover(ctx, intake.Handover{Issue: unfilledKey, ResolvedRepo: strangerRepo}, false)
			if err != nil {
				t.Fatalf("prepare the hand-over: %v", err)
			}
			applyCorrection(t, w, intake.DispatchIssue{Key: unfilledKey, ResolvedRepo: handover.ResolvedRepo,
				RepositoryRead: handover.RepositoryRead, RepositoryRefusal: handover.RepositoryRefusal,
				RepositoryRefusalKind: handover.RepositoryRefusalKind, PreparedAgainst: handover.PreparedAgainst})
		}},
		{name: "the follow", pass: func(t *testing.T, w *workflowRuntime) {
			if left, err := w.followListing(ctx, map[string]bool{unfilledKey: true}); err != nil || len(left) != 0 {
				t.Fatalf("the follow left %v (%v), want nothing left and no error", left, err)
			}
		}},
		{name: "the boot's listing", pass: func(t *testing.T, w *workflowRuntime) {
			asked := w.followRequested.Load()
			recorded := recordedIssue(t, w, unfilledKey)
			w.prepareRecorded(ctx, intake.DispatchIssue{Key: unfilledKey, Seq: 1, Status: "in_progress", Title: unfilledKey,
				ResolvedRepo: strangerRepo}, recorded, true, nil)
			if w.followRequested.Load() != asked {
				t.Fatal("the boot's listing asked for a follow of a record with no repository, want none: the backfill fills it")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installs := &installations{}
			w, client, github := changingRig(t, installs)
			recordUnfilled(t, w, unfilledKey)
			client.show(dispatch.Issue{Key: unfilledKey, ResolvedRepo: strangerRepo, Title: unfilledKey, Status: "in_progress", Rank: "A",
				HandedOver: true, LastSeq: 1})

			tc.pass(t, w)

			if reads, named := installs.reads(implement), github.reads.Load(); reads != 0 || named != 0 {
				t.Fatalf("the pass read %s's implement App %d times and its name %d times, want neither: a record with no repository is the backfill's",
					strangerRepo, reads, named)
			}
			got := recordedIssue(t, w, unfilledKey)
			if got == nil || got.Repo != "" || got.DefaultBranch != "" || got.GitHubRepo != "" || got.RepoChange != nil {
				t.Fatalf("%s = %+v, want it still with no repository and nothing waiting", unfilledKey, got)
			}
			var corrected bool
			if err := w.pool.QueryRow(ctx, "select repo_corrected_at is not null from issues where key = $1", unfilledKey).Scan(&corrected); err != nil {
				t.Fatalf("read whether %s records a correction: %v", unfilledKey, err)
			}
			if corrected {
				t.Fatalf("%s records the moment of a correction, want none: nothing corrected it", unfilledKey)
			}
			if notes := repositoryNotes(t, w, unfilledKey); len(notes) != 0 {
				t.Fatalf("notes on %s = %q, want none", unfilledKey, notes)
			}

			if left, err := backfillRepositories(ctx, repositoryBackfill{
				pool: w.pool, records: w.records, client: client, project: "LEGION", stateDir: t.TempDir(), acts: ownActs{}, named: w.defaultBranches, reads: w.reads(), log: quietLogger(),
			}); err != nil || left {
				t.Fatalf("the backfill left a record = %t (%v), want every record filled", left, err)
			}
			got = recordedIssue(t, w, unfilledKey)
			if got == nil || got.Repo != strangerNamed || got.DefaultBranch != "trunk" || got.GitHubRepo != strangerNamed {
				t.Fatalf("%s after the backfill = %+v, want it filled onto %s at trunk, GitHub's spelling and default branch", unfilledKey, got, strangerNamed)
			}
		})
	}
}

type hookedListing struct {
	*repositoryDispatch
	onList atomic.Pointer[func()]
}

func (d *hookedListing) ListIssues(ctx context.Context, project string, statuses []string) ([]dispatch.IssueSummary, error) {
	listed, err := d.repositoryDispatch.ListIssues(ctx, project, statuses)
	if hook := d.onList.Swap(nil); hook != nil {
		(*hook)()
	}
	return listed, err
}

func TestAMoveDuringTheRefreshersBackfillIsFollowedWhereItApplies(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1122"
	var hooked *hookedListing
	w, client, _ := changingRig(t, &installations{}, func(w *workflowRuntime) {
		hooked = &hookedListing{repositoryDispatch: w.dispatch.(*repositoryDispatch)}
		w.dispatch, w.stateDir = hooked, t.TempDir()
	})
	recordUnfilled(t, w, key)
	client.show(issue(key, strangerRepo, "in_progress", true, "", 1))

	moved := issue(key, answeredRepo, "in_progress", true, "", 2)
	var prepared *intake.DispatchIssue
	move := func() {
		client.show(moved)
		asked := w.followRequested.Load()
		fact, err := prepareAsDelivered(t, w, intake.DispatchIssue{Key: key, Seq: moved.LastSeq, Type: "issue.updated", Status: moved.Status,
			Title: moved.Title, Rank: moved.Rank, HandedOver: true, ResolvedRepo: answeredRepo})
		if err != nil {
			t.Fatalf("prepare the move: %v", err)
		}
		if follows := w.followRequested.Load() - asked; fact.RepositoryRead != nil || fact.PreparedAgainst != "" || follows != 0 {
			t.Fatalf("the prepared move = %+v, asking %d follows; want no read of GitHub, no repository stamped and no follow: its record holds none",
				fact, follows)
		}
		prepared = &fact
	}
	hooked.onList.Store(&move)
	w.backfillLater(context.Background())
	if prepared == nil {
		t.Fatal("the backfill listed no Dispatch issue, want the move prepared after its listing")
	}
	if got := recordedIssue(t, w, key); got == nil || got.Repo != strangerNamed {
		t.Fatalf("%s after the backfill = %+v, want it filled onto %s, which the listing resolved", key, got, strangerNamed)
	}

	asked := w.followRequested.Load()
	if _, err := intake.ApplyFact(context.Background(), w.pool, "dispatch", key+"-moved", *prepared, w.handlers...); err != nil {
		t.Fatalf("apply the move: %v", err)
	}
	if follows := w.followRequested.Load() - asked; follows != 1 {
		t.Fatalf("the move's apply asked for %d follows, want one: its correction wrote nothing, and no preparation stamped it", follows)
	}
	followsSettled(t, w)
	if got := onRepository(t, w, key, answeredNamed, strangerNamed); got.LastDispatchSeq != 2 {
		t.Fatalf("%s is at Dispatch sequence %d, want the move's 2: the move applies though its correction writes nothing", key, got.LastDispatchSeq)
	}
}
