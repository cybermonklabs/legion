package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func followsSettled(t *testing.T, w *workflowRuntime) {
	t.Helper()
	follows := w.followRequested.Load()
	testwait.Eventually(t, "every follow asked for applied", func() bool { return w.followApplied.Load() >= follows })
}

var raceBranches = map[string]string{answeredNamed: "main", "zeta/tools": "main", strangerNamed: "trunk"}

func onRepository(t *testing.T, w *workflowRuntime, key, repo, before string) record.Issue {
	t.Helper()
	got := recordedIssue(t, w, key)
	if got == nil || got.Repo != repo || got.GitHubRepo != repo || got.DefaultBranch != raceBranches[repo] {
		t.Fatalf("%s = %+v, want it on %s at %s", key, got, repo, raceBranches[repo])
	}
	if got.RepoCorrection == nil || got.RepoCorrection.Before != before {
		t.Fatalf("the correction of %s = %+v, want %s left", key, got.RepoCorrection, before)
	}
	if got.RepoChange != nil {
		t.Fatalf("%s waits on %+v, want nothing waiting", key, got.RepoChange)
	}
	return *got
}

const handOverRaceRoot, handOverRaceChild = "LEGION-1151", "LEGION-1152"

func seedHandOverRace(t *testing.T, w *workflowRuntime) {
	t.Helper()
	ctx := context.Background()
	until := time.Now()
	parent := handOverRaceRoot
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, w.records, record.Issue{Key: handOverRaceRoot, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: handOverRaceRoot, Project: "LEGION", Title: handOverRaceRoot,
			Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A", HandedOver: true, LingerUntil: &until}, phase.Done); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, w.records, record.Issue{Key: handOverRaceChild, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: handOverRaceRoot, Project: "LEGION", Title: handOverRaceChild, Parent: &parent,
			Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 4}, phase.Planning); err != nil {
			return err
		}
		return w.records.PutHandover(ctx, tx, record.Handover{Issue: handOverRaceChild, Tree: handOverRaceRoot, Generation: 1})
	}); err != nil {
		t.Fatalf("seed the hand-over: %v", err)
	}
}

func TestAHandOverPreparedBeforeAFollowMovedTheRecordWritesNothingAndIsFollowed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		now, want, before string
		lost              bool
	}{
		{name: "Dispatch still resolves the follow's repository", now: answeredRepo, want: answeredNamed, before: "acme/widgets"},
		{name: "Dispatch resolves a newer repository at the follow's fresh read", now: "zeta/tools", want: "zeta/tools", before: answeredNamed},
		{name: "the process stops before the commit's ask and the next boot follows", now: "zeta/tools", want: "zeta/tools", before: answeredNamed,
			lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w, client, _ := changingRig(t, &installations{})
			seedHandOverRace(t, w)
			client.outboxDispatch.events = createdAtTodoLog(handOverRaceChild, handOverRaceRoot, 1)
			client.show(issue(handOverRaceChild, strangerRepo, "todo", true, "", 4))
			handlers := w.handlers
			if tc.lost {
				engine := workflow.New(w.records, workflow.Config{Project: "LEGION", Repositories: w, NoteUnread: w.noteUnread,
					HearRepository: w.hearRecorded, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
				handlers = []intake.Handler{engine, admit.New(w.records, engine, 3, "LEGION", quietLogger())}
			}
			asked := w.followRequested.Load()
			prepareThenFollow := func(ctx context.Context, fact intake.Handover, stored bool) (intake.Handover, error) {
				handover, err := w.prepareHandover(ctx, fact, stored)
				if err != nil {
					t.Fatalf("prepare the hand-over: %v", err)
				}
				if handover.RepositoryRead == nil {
					t.Fatalf("the prepared hand-over = %+v, want it carrying GitHub's read of %s", handover, strangerRepo)
				}

				client.show(issue(handOverRaceChild, answeredRepo, "todo", true, "", 4))
				w.requestFollowOf(handOverRaceChild)
				followsSettled(t, w)
				onRepository(t, w, handOverRaceChild, answeredNamed, "acme/widgets")
				client.show(issue(handOverRaceChild, tc.now, "todo", true, "", 4))
				asked = w.followRequested.Load()
				return handover, nil
			}
			handOvers := &outbox{pool: w.pool, records: w.records, dispatch: client, handlers: handlers, prepareHandover: prepareThenFollow, log: quietLogger()}
			if err := handOvers.consumeHandover(ctx, record.OutboxRow{ID: 1, Issue: handOverRaceChild},
				record.HandOverStatusWrite("todo", "in_progress", handOverRaceRoot, 1),
				dispatch.Issue{Key: handOverRaceChild, ResolvedRepo: strangerRepo, LastSeq: 4}); err != nil {
				t.Fatalf("apply the hand-over: %v", err)
			}
			got := recordedIssue(t, w, handOverRaceChild)
			if got.Tree != handOverRaceChild || got.Generation != 2 {
				t.Fatalf("the handed-over child = %+v, want it re-admitted as a tree of its own at generation 2", got)
			}
			if got.Repo == strangerNamed {
				t.Fatalf("the hand-over moved %s back onto %s, the resolution it read before the follow's", handOverRaceChild, strangerNamed)
			}
			want := asked + 1
			if tc.lost {
				want = asked
			}
			if follows := w.followRequested.Load(); follows != want {
				t.Fatalf("the hand-over asked for %d follows, want %d", follows-asked, want-asked)
			}
			if tc.lost {
				onRepository(t, w, handOverRaceChild, answeredNamed, "acme/widgets")
				if err := w.reconcile(ctx); err != nil {
					t.Fatalf("the next boot's reconcile: %v", err)
				}
				if follows := w.followRequested.Load(); follows == want {
					t.Fatal("the next boot's listing asked for no follow, want one for the record it finds on another repository than Dispatch resolves")
				}
			}

			followsSettled(t, w)
			onRepository(t, w, handOverRaceChild, tc.want, tc.before)
			if notes := repositoryNotes(t, w, handOverRaceChild); len(notes) != 0 {
				t.Fatalf("notes on %s = %q, want none", handOverRaceChild, notes)
			}
		})
	}
}

func TestALateEventPreparedBeforeAFollowMovedTheRecordWritesNothingAndIsFollowed(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1161"
	for _, tc := range []struct {
		name         string
		unstamped    bool
		want, before string
		asks         uint64
	}{
		{name: "an event its preparation stamped", want: answeredNamed, before: "acme/widgets", asks: 1},
		{name: "an event no preparation stamped", unstamped: true, want: strangerNamed, before: answeredNamed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w, client, _ := changingRig(t, &installations{})
			recordCorrectionRoot(t, w.pool, w.records, key, key, 0)
			late := issue(key, strangerRepo, "in_progress", true, "", 2)
			client.show(late)
			prepared, err := prepareAsDelivered(t, w, intake.DispatchIssue{Key: key, Seq: late.LastSeq, Type: "issue.updated",
				Status: late.Status, Title: late.Title, Rank: late.Rank, HandedOver: true, ResolvedRepo: strangerRepo})
			if err != nil {
				t.Fatal(err)
			}
			if prepared.RepositoryRead == nil {
				t.Fatalf("the prepared event = %+v, want it carrying GitHub's read of %s", prepared, strangerRepo)
			}
			if tc.unstamped {
				prepared.PreparedAgainst = ""
			}

			client.show(issue(key, answeredRepo, "in_progress", true, "", 2))
			w.requestFollowOf(key)
			followsSettled(t, w)
			followed := onRepository(t, w, key, answeredNamed, "acme/widgets")
			if followed.LastDispatchSeq != 1 {
				t.Fatalf("after the follow %s is at Dispatch sequence %d, want 1: a correction moves no sequence", key, followed.LastDispatchSeq)
			}

			asked := w.followRequested.Load()
			if _, err := intake.ApplyFact(ctx, w.pool, "dispatch", key+"-late", prepared, w.handlers...); err != nil {
				t.Fatalf("apply the late event: %v", err)
			}
			if got := recordedIssue(t, w, key); got.Repo != tc.want {
				t.Fatalf("the late event left %s on %s, want %s", key, got.Repo, tc.want)
			}
			if follows := w.followRequested.Load() - asked; follows != tc.asks {
				t.Fatalf("the late event asked for %d follows, want %d", follows, tc.asks)
			}
			followsSettled(t, w)
			got := onRepository(t, w, key, tc.want, tc.before)
			if got.LastDispatchSeq != 2 {
				t.Fatalf("%s is at Dispatch sequence %d, want the late event's 2: it applies though its correction writes nothing", key, got.LastDispatchSeq)
			}
			if !tc.unstamped && !got.RepoCorrection.At.Equal(followed.RepoCorrection.At) {
				t.Fatalf("the correction of %s = %+v, want the follow's %+v: no later correction", key, got.RepoCorrection, followed.RepoCorrection)
			}
			if notes := repositoryNotes(t, w, key); len(notes) != 0 {
				t.Fatalf("notes on %s = %q, want none", key, notes)
			}
		})
	}
}
