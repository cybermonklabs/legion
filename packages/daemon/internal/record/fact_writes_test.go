package record

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// The end rule of a step's run reads three inputs the store writes - the issue's record, its pull
// request and its hand-over fence - and the fact's settle reads the runs of each issue its
// transaction wrote one of them for (IssuesWritten). So each writer of those inputs keeps its
// issue, once, in the order of its first write, in a ctx that keeps writes (WithIssueWrites); a
// writer that kept none would leave the run its write ends unended. The owner's sign-off
// (MarkSignedOff) keeps its issue too, so the fact that applies a sign-off settles that issue
// (workflow's SettleFact): without it, a sign-off that writes no other input left the issue
// unsettled. A ctx that keeps no writes keeps nothing, which is the control.
func TestEachWriterOfAnEndInputKeepsItsIssue(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	keys := []string{"LEGION-301", "LEGION-302", "LEGION-303", "LEGION-304", "LEGION-305", "LEGION-306"}
	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range keys {
			must(t, writeIssue(t.Context(), tx, store, issueFixture(key)))
		}
	})
	acceptance := TaskPlace{Kind: "step", Position: 5}
	signedAt := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	write := func(ctx context.Context, tx pgx.Tx) {
		t.Helper()
		must(t, writeIssue(ctx, tx, store, issueFixture(keys[0])))
		must(t, store.PutPullRequest(ctx, tx, PullRequest{Issue: keys[1], Repo: "sjawhar/legion", Number: 1302, Branch: "legion/" + keys[1],
			HeadSHA: "b1", State: PullRequestOpen, Failing: []string{}, Cancelled: []string{}}))
		must(t, store.PutHandover(ctx, tx, Handover{Issue: keys[2], Tree: keys[2], Generation: 1}))
		must(t, store.DeleteHandover(ctx, tx, keys[3]))
		must(t, store.DeleteHandoverAt(ctx, tx, keys[4], keys[4], 1))
		must(t, store.MarkSignedOff(ctx, tx, runTask(t, tx, keys[5], 1, "default"), acceptance, signedAt))
		must(t, writeIssue(ctx, tx, store, issueFixture(keys[0])))
	}
	inTx(t, st, func(tx pgx.Tx) {
		kept := WithIssueWrites(t.Context())
		write(kept, tx)
		if got := IssuesWritten(kept); !slices.Equal(got, keys) {
			t.Fatalf("the issues the writes kept = %v, want each writer's issue once, in order: %v", got, keys)
		}
		plain := t.Context()
		write(plain, tx)
		if got := IssuesWritten(plain); got != nil {
			t.Fatalf("a ctx that keeps no writes kept %v, want nothing", got)
		}
	})
}

func TestIssueWriteObserverCoalescesDirectWritesWithoutRequiringSettlement(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	const standingIssue, handoverIssue, requestIssue, rolledBackIssue = "LEGION-311", "LEGION-312", "LEGION-313", "LEGION-314"
	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range []string{standingIssue, handoverIssue, requestIssue, rolledBackIssue} {
			must(t, writeIssue(t.Context(), tx, records, issueFixture(key)))
		}
	})
	var observed []string
	st.Pool().ObserveIssueWrites(func(_ context.Context, _ pgx.Tx, key string) error {
		observed = append(observed, key)
		return nil
	})
	putRequest := func(ctx context.Context, tx pgx.Tx, key string) error {
		_, err := records.PutDefect(ctx, tx, Defect{Issue: key, Generation: 1, Kind: DefectKindRequest, Role: RequesterPerson,
			Text: "Please revise the change.", Person: "the-asker", ReportedAt: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC), CarriedBy: 1})
		return err
	}
	must(t, store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return putRequest(ctx, tx, rolledBackIssue)
	}))
	if len(observed) != 0 {
		t.Fatalf("observer ran without the project barrier: %v", observed)
	}
	scoped := func(write func(context.Context, pgx.Tx) error) error {
		return store.TransactScoped(t.Context(), st.Pool(), "write the records", treelock.Exclusive(), write)
	}
	must(t, scoped(func(ctx context.Context, tx pgx.Tx) error {
		ctx = WithIssueWrites(ctx)
		for range 2 {
			must(t, putRequest(ctx, tx, requestIssue))
		}
		if keys := IssuesWritten(ctx); len(keys) != 0 || RecordsWritten(ctx) {
			t.Errorf("requests alone must not trigger settlement or admission, got %v and %t", keys, RecordsWritten(ctx))
		}
		err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			must(t, putRequest(ctx, tx, requestIssue))
			must(t, putRequest(ctx, tx, rolledBackIssue))
			return errRolledBack
		})
		if !errors.Is(err, errRolledBack) {
			t.Fatalf("savepoint returned %v; want the rollback error", err)
		}
		must(t, records.PutHandover(ctx, tx, Handover{Issue: handoverIssue, Tree: handoverIssue, Generation: 1}))
		must(t, store.TransactScoped(ctx, st.Pool(), "write the standing rows", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			for _, key := range []string{standingIssue, requestIssue} {
				must(t, writeIssue(ctx, tx, records, issueFixture(key)))
			}
			return nil
		}))
		if keys := IssuesWritten(ctx); !slices.Equal(keys, []string{handoverIssue, standingIssue, requestIssue}) || !RecordsWritten(ctx) {
			t.Errorf("settlement after the standing writes: %v, want [%s %s %s] and admission", keys, handoverIssue, standingIssue, requestIssue)
		}
		if len(observed) != 0 {
			t.Errorf("observer ran before the transaction body finished: %v", observed)
		}
		return nil
	}))
	if !slices.Equal(observed, []string{standingIssue, handoverIssue, requestIssue}) {
		t.Fatalf("observer ran for %v; want the committed issues once each in key order", observed)
	}
	observed = nil
	err := scoped(func(ctx context.Context, tx pgx.Tx) error {
		must(t, putRequest(ctx, tx, rolledBackIssue))
		return errRolledBack
	})
	if !errors.Is(err, errRolledBack) || len(observed) != 0 {
		t.Fatalf("rolled-back transaction returned %v, observed %v; want the rollback error and no observation", err, observed)
	}
}

func TestStoredRequesterReadsFoldLegacyLogins(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	const key, login = "LEGION-315", "mixed"
	issue := issueFixture(key)
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		must(t, writeIssue(ctx, tx, records, issue))
		id, err := records.PutDefect(ctx, tx, Defect{Issue: key, Generation: issue.Generation, Kind: DefectKindRequest,
			Role: RequesterPerson, Text: "Please revise the change.", Person: login, ReportedAt: at, CarriedBy: issue.Generation})
		must(t, err)
		queued, err := records.QueueMergeRead(ctx, tx, MergeRead{Issue: key, Generation: issue.Generation,
			Requester: RequesterPerson, Request: "Please revise the change.", Person: login,
			Progress: MergeReadProgress{State: MergeReadStateUnread}}, at)
		must(t, err)
		if !queued {
			t.Fatal("no merge read was queued")
		}

		// Write the legacy spelling directly. PutDefect would fold it before storing it.
		_, err = tx.Exec(ctx, `update defects set person = chr(160) || 'MiXeD' || chr(160) where id = $1`, id)
		must(t, err)
		_, err = tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{person}', to_jsonb(chr(160) || 'MiXeD' || chr(160)))
			where issue = $1 and kind = 'merge_read'`, key)
		must(t, err)

		request, err := records.OpenCarriedPersonRequest(ctx, tx, key, issue.Generation, id)
		must(t, err)
		if request == nil || request.ID != id || request.Person != login {
			t.Errorf("carried request = %+v, want request %d by %q", request, id, login)
		}
		pending, err := records.PendingMergeRead(ctx, tx, key)
		must(t, err)
		if pending == nil || pending.Read.Person != login {
			t.Errorf("pending merge read = %+v, want requester %q", pending, login)
		}
		unread, err := records.UnreadMergeReads(ctx, tx, issue.Project)
		must(t, err)
		if len(unread) != 1 || unread[0].Read.Issue != key || unread[0].Read.Person != login {
			t.Errorf("unread merge reads = %+v, want one for %s by %q", unread, key, login)
		}

		ended, left, err := records.CloseDefectsByPerson(ctx, tx, key, login, at.Add(time.Second))
		must(t, err)
		if !slices.Equal(ended, []int64{id}) || len(left) != 0 {
			t.Errorf("closing the legacy request ended %v and left %+v, want only %d ended", ended, left, id)
		}
	})
}

func TestCloseWaitBackfillReadsPreviouslyObservedIssues(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	const (
		observed       = "LEGION-316"
		unobserved     = "LEGION-317"
		clearDone      = "LEGION-318"
		requesterDone  = "LEGION-319"
		waitingDone    = "LEGION-320"
		unobservedDone = "LEGION-321"
		activeClear    = "LEGION-322"
		emptyRequester = "LEGION-323"
	)
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		for _, key := range []string{observed, unobserved, activeClear} {
			must(t, writeIssue(ctx, tx, records, issueFixture(key)))
		}
		for _, key := range []string{clearDone, requesterDone, waitingDone, unobservedDone, emptyRequester} {
			issue := issueFixture(key)
			issue.Status, issue.DispatchStatus = DoneStatus, DoneStatus
			must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: phase.Done}))
		}
		other := issueFixture("OTHER-316")
		other.Project, other.Parent = "OTHER", nil
		must(t, writeIssue(ctx, tx, records, other))
		must(t, records.SetObservedCloseWaits(ctx, tx, observed, true, "requester"))
		must(t, records.SetObservedCloseWaits(ctx, tx, clearDone, false, ""))
		must(t, records.SetObservedCloseWaits(ctx, tx, requesterDone, false, "requester"))
		must(t, records.SetObservedCloseWaits(ctx, tx, waitingDone, true, ""))
		must(t, records.SetObservedCloseWaits(ctx, tx, activeClear, false, ""))
		// The current writer uses NULL for an unnamed requester. A legacy non-NULL value still needs a recheck.
		_, err := tx.Exec(ctx, `update issues set observed_close_waits = false, observed_close_wait_requester = '' where key = $1`, emptyRequester)
		must(t, err)

		inputs, err := records.IssuesForCloseWaitBackfill(ctx, tx, "LEGION")
		must(t, err)
		want := []string{observed, unobserved, requesterDone, waitingDone, unobservedDone, activeClear, emptyRequester}
		if !slices.EqualFunc(inputs, want, func(input CloseWaitInput, key string) bool { return input.Key == key }) {
			t.Errorf("backfill inputs = %+v, want %v", inputs, want)
		}

		rowVersion := func() string {
			var version string
			must(t, tx.QueryRow(ctx, `select ctid::text from issues where key = $1`, observed).Scan(&version))
			return version
		}
		before := rowVersion()
		must(t, records.SetObservedCloseWaits(ctx, tx, observed, true, "requester"))
		if after := rowVersion(); after != before {
			t.Errorf("an unchanged decision rewrote %s: row version %s -> %s", observed, before, after)
		}
		must(t, records.SetObservedCloseWaits(ctx, tx, observed, false, ""))
		if after := rowVersion(); after == before {
			t.Errorf("a changed decision did not rewrite %s: row version %s", observed, after)
		}
	})
}

type loggedIssueWritePool struct{ *pg.Pool }

func (p loggedIssueWritePool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	return p.BeginRaw(ctx, opts)
}

func (p loggedIssueWritePool) PG() *pg.Pool { return p.Pool }

func TestMissingIssueWriteObserverWarnsOncePerOpenTransaction(t *testing.T) {
	st := migratedStore(t)
	var logs bytes.Buffer
	ctx := pg.InClass(t.Context(), pg.ClassFacts)
	pool, err := pg.Open(ctx, st.Pool().Config().ConnString(), pg.WithLog(slog.New(slog.NewTextHandler(&logs, nil))))
	must(t, err)
	t.Cleanup(pool.Close)
	raw := loggedIssueWritePool{pool}
	records := NewStore()
	withStart := issueFixture("LEGION-318")
	withStart.NextChangeStart = Merge{Number: 41, Base: "main"}

	// Write different issues, and repeat one, to distinguish one warning per transaction
	// from one per key. These writes take no project barrier and have no observer.
	for range 2 {
		var finished context.Context
		must(t, store.Transact(ctx, raw, func(ctx context.Context, tx pgx.Tx) error {
			finished = ctx
			for _, issue := range []Issue{withStart, issueFixture("LEGION-319"), withStart} {
				if err := writeIssue(ctx, tx, records, issue); err != nil {
					return err
				}
			}
			return nil
		}))
		pg.TouchIssue(finished, "LEGION-320")
	}
	must(t, store.Transact(ctx, raw, func(ctx context.Context, tx pgx.Tx) error {
		pg.ObserveIssueWrites(ctx, func(context.Context, pgx.Tx, string) error { return nil })
		return writeIssue(ctx, tx, records, issueFixture("LEGION-321"))
	}))
	must(t, store.Transact(pg.QuietUnobservedIssueWrites(ctx), raw, func(ctx context.Context, tx pgx.Tx) error {
		return writeIssue(ctx, tx, records, issueFixture("LEGION-324"))
	}))
	warnings := 0
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "issue write observer") {
			warnings++
			if !strings.Contains(line, "issue=LEGION-318") {
				t.Errorf("warning did not name the transaction's first touched issue: %s", line)
			}
		}
	}
	if warnings != 2 {
		t.Fatalf("got %d missing observer warnings, want one in each of two transactions:\n%s", warnings, &logs)
	}

	logs.Reset()
	must(t, store.Transact(ctx, raw, func(ctx context.Context, tx pgx.Tx) error {
		ctx = WithIssueWrites(ctx)
		written, err := records.FillNextChangeStartHead(ctx, tx, withStart.Key, 41, strings.Repeat("a", 40))
		if err != nil || !written {
			t.Fatalf("FillNextChangeStartHead wrote %t, %v; want true, nil", written, err)
		}
		if got := IssuesWritten(ctx); !slices.Equal(got, []string{withStart.Key}) || !RecordsWritten(ctx) {
			t.Errorf("head fill kept issues %v and admission %t; want [%s] and admission", got, RecordsWritten(ctx), withStart.Key)
		}
		return nil
	}))
	if strings.Contains(logs.String(), "issue write observer") {
		t.Errorf("head-only write warned about the observer:\n%s", &logs)
	}
}

// A fact runs the admission pass only where its transaction wrote a record of the project that
// admission reads (RecordsWritten). Every writer of those rows keeps the mark in a ctx that keeps
// writes when its statement matches a row, a row set to the value it held among them, and only
// the writers of an issue's record, pull request and hand-over fence name the issue among
// IssuesWritten, which the end of a step's run reads: the movement and the phase rows a late
// handoff writes keep the mark and name no issue. The controls are a statement that matches no
// row (a fence that refuses it, a key that names none), the repository backfill, which runs
// outside any fact, and a ctx that keeps no writes. Each case runs in a transaction of its own,
// rolled back, after a seed of its own made without the mark.
func TestEachWriterOfARecordThePassReadsKeepsTheMark(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	const key, generation = "LEGION-310", 3
	at := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := DispatchReading{Key: key, Project: "LEGION", Seq: 5, Status: Carry("todo"), ClaimedBy: "session:ses-1", ClaimSeq: 5}
	ask := RootAsk{Issue: key, Ask: "ask-q", Kind: AskQuestion, Open: true, Seq: 5, WaitingOn: "human", WaitingOnSeq: 5}
	older := ask
	older.Seq, older.WaitingOn, older.WaitingOnSeq = 4, "agent", 4
	gate := DesignGate{Issue: key, Step: DesignStepSpec, ArtifactID: "doc-spec", LatestVersion: 1}
	phaseRow := PhaseRow{Issue: key, Role: claim.RoleTester, Claim: "legion-LEGION-310-tester"}
	slot := Slot{Issue: key, Index: 7, AdmittedAt: at}
	merge := Merge{Number: 1310, Head: "h1", SHA: "m1", Base: "main", Repo: "acme/widgets", MergedAt: at}
	merged := PullRequest{Issue: key, Repo: "acme/widgets", Number: 1310, Branch: "legion/" + key, HeadSHA: "h1", HeadUpdatedAt: at,
		State: PullRequestMerged, Failing: []string{}, Cancelled: []string{}}
	architectRow := PhaseRow{Issue: key, Role: claim.RoleArchitect, Claim: "legion-LEGION-310-architect"}
	type step func(t *testing.T, ctx context.Context, tx pgx.Tx)
	seedPlan := func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		v, tasks, steps := ownersPlan(key, generation, 1, "architect-310", planGivenAt)
		must(t, store.PutPlan(ctx, tx, v, tasks, steps))
	}
	sql := func(statement string) step {
		return func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := tx.Exec(ctx, statement)
			must(t, err)
		}
	}
	for _, tc := range []struct {
		name        string
		seed, write step
		// marks is whether the write keeps the mark, and issue whether it names key among the
		// issues written.
		marks, issue bool
	}{
		{name: "an issue's record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, writeIssue(ctx, tx, store, issueFixture(key)))
		}, marks: true, issue: true},
		{name: "its movement", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MarkIssueMoved(ctx, tx, key, at))
		}, marks: true},
		{name: "control: a movement older than the one recorded", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MarkIssueMoved(ctx, tx, key, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)))
		}},
		{name: "control: the movement of an issue with no record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MarkIssueMoved(ctx, tx, "LEGION-999", at))
		}},
		{name: "its stalled tree told", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MarkTreeStalledTold(ctx, tx, key, at))
		}, marks: true},
		{name: "its merge snapshot", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			if _, err := store.PutMergeSnapshot(ctx, tx, key, merge); err != nil {
				t.Fatal(err)
			}
		}, marks: true, issue: true},
		{name: "control: a merge snapshot older than the one recorded", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			if _, err := store.PutMergeSnapshot(ctx, tx, key, merge); err != nil {
				t.Fatal(err)
			}
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			if _, err := store.PutMergeSnapshot(ctx, tx, key, Merge{Number: 1309, SHA: "m0", MergedAt: at.Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a phase row", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPhase(ctx, tx, phaseRow))
		}, marks: true},
		{name: "a clear of its generation", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPhase(ctx, tx, phaseRow))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearGeneration(ctx, tx, issueFixture(key), forgetNothing)
			must(t, err)
		}, marks: true},
		{name: "a clear of its tree's generation", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPhase(ctx, tx, phaseRow))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearTreeGeneration(ctx, tx, key, issueFixture(key).Generation, forgetNothing)
			must(t, err)
		}, marks: true},
		{name: "a clear of its tree's generation that raises the tree's run alone", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearTreeGeneration(ctx, tx, key, issueFixture(key).Generation, forgetNothing)
			must(t, err)
		}, marks: true},
		{name: "control: a clear of the tree of an issue with no record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearTreeGeneration(ctx, tx, "LEGION-999", 1, forgetNothing)
			must(t, err)
		}},
		{name: "a clear that deletes a gate alone", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutGate(ctx, tx, gate))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearGeneration(ctx, tx, issueFixture(key), forgetNothing)
			must(t, err)
		}, marks: true},
		{name: "control: a clear of a generation that holds nothing", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ClearGeneration(ctx, tx, issueFixture(key), forgetNothing)
			must(t, err)
		}},
		// The clear saves the merged row's merge as the issue's snapshot before it deletes the row
		// (clearPullRequests), and the snapshot's writer names the issue.
		{name: "a next change's clear of its merged pull request", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPullRequest(ctx, tx, merged))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearChangeGeneration(ctx, tx, key, issueFixture(key).Generation))
		}, marks: true, issue: true},
		{name: "a next change's clear of its phase rows", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPhase(ctx, tx, phaseRow))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearChangeGeneration(ctx, tx, key, issueFixture(key).Generation))
		}, marks: true},
		{name: "control: a next change's clear of a root's architect row, which it keeps", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPhase(ctx, tx, architectRow))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearChangeGeneration(ctx, tx, key, issueFixture(key).Generation))
		}},
		{name: "a handout", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.StartHandout(ctx, tx, key))
		}, marks: true},
		{name: "a restart of the catch-up cursor", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.RestartCaughtUp(ctx, tx, key))
		}, marks: true},
		{name: "a hand-back declared", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.Declare(ctx, tx, key, EventMark{Seq: 50, At: at}))
		}, marks: true},
		{name: "the hand-backs taken in", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.TakeInThrough(ctx, tx, key, 50))
		}, marks: true},
		{name: "a hand-back cleared", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearDeclared(ctx, tx, key))
		}, marks: true},
		{name: "the catch-up cursor raised", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.SetCaughtUp(ctx, tx, key, 50))
		}, marks: true},
		{name: "a slot", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutSlot(ctx, tx, slot))
		}, marks: true},
		{name: "a slot released", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutSlot(ctx, tx, slot))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ReleaseSlot(ctx, tx, key))
		}, marks: true},
		{name: "control: the release of a slot nobody holds", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ReleaseSlot(ctx, tx, key))
		}},
		{name: "a slot released for a wait", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutSlot(ctx, tx, slot))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ReleaseSlotForWait(ctx, tx, key, at))
		}, marks: true},
		{name: "the release for a wait cleared", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearReleasedForWait(ctx, tx, key))
		}, marks: true},
		{name: "a tree's slots released", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutSlot(ctx, tx, slot))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ReleaseTreeSlots(ctx, tx, key)
			must(t, err)
		}, marks: true},
		{name: "control: the release of a tree that holds no slot and no release", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.ReleaseTreeSlots(ctx, tx, key)
			must(t, err)
		}},
		{name: "members owed", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.OweMembers(ctx, tx, key))
		}, marks: true},
		{name: "members owed cleared", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearMembersOwed(ctx, tx, key))
		}, marks: true},
		{name: "the claim a release left", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.RecordClaimLeft(ctx, tx, key, &ClaimLeft{Holder: "user:alice", Reason: ClaimLeftPerson, At: at}))
		}, marks: true},
		{name: "control: the claim left of an issue with no record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.RecordClaimLeft(ctx, tx, "LEGION-999", &ClaimLeft{Holder: "user:alice", Reason: ClaimLeftPerson, At: at}))
		}},
		{name: "a withdrawal cleared from the stored wait", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			encoded, err := json.Marshal(StoredWait{Entered: at, Withdrawn: []WaitWithdrawal{{ID: 1, Text: "a defect", Reason: "the architect withdrew it", At: at}}})
			must(t, err)
			_, err = tx.Exec(ctx, "update issues set close_wait = $2 where key = $1", key, encoded)
			must(t, err)
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearWaitShown(ctx, tx, key, StoredWait{Withdrawn: []WaitWithdrawal{{ID: 1, At: at}}}))
		}, marks: true},
		{name: "control: the wait cleared of an issue with no record", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.ClearWaitShown(ctx, tx, "LEGION-999", StoredWait{Withdrawn: []WaitWithdrawal{{ID: 1, At: at}}}))
		}},
		{name: "control: the repository backfill, outside any fact",
			seed: sql(`update issues set github_repo = '' where key = 'LEGION-310'`),
			write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				must(t, store.NameIssueRepository(ctx, tx, key, "acme/widgets", "Acme/Widgets"))
			}},
		{name: "a repository correction", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.CorrectIssueRepository(ctx, tx, key, "acme/tools", "main", "Acme/Tools", at)
			must(t, err)
		}, marks: true},
		{name: "control: a repository correction onto the repository the record holds", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.CorrectIssueRepository(ctx, tx, key, "acme/widgets", "main", "Acme/Widgets", at)
			must(t, err)
		}},
		{name: "a repository change noted", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.NoteIssueRepositoryChange(ctx, tx, key, &RepositoryChange{Pending: "acme/tools", Reason: "not installed"}))
		}, marks: true},
		{name: "a pull request", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPullRequest(ctx, tx, PullRequest{Issue: key, Repo: "acme/widgets", Number: 1310, Branch: "legion/" + key,
				HeadSHA: "b1", State: PullRequestOpen, Failing: []string{}, Cancelled: []string{}}))
		}, marks: true, issue: true},
		{name: "a hand-over fence", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutHandover(ctx, tx, Handover{Issue: key, Tree: key, Generation: 1}))
		}, marks: true, issue: true},
		{name: "a tree's hand-overs cancelled", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutHandover(ctx, tx, Handover{Issue: key, Tree: key, Generation: 1}))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.CancelTreeHandovers(ctx, tx, key, 1))
		}, marks: true},
		{name: "a reading of Dispatch's issue", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchIssue(ctx, tx, reading))
		}, marks: true},
		{name: "control: the same reading of Dispatch's issue again", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchIssue(ctx, tx, reading))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchIssue(ctx, tx, reading))
		}},
		{name: "a newer claim", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchClaim(ctx, tx, key, "session:ses-1", 5))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchClaim(ctx, tx, key, "session:ses-2", 6))
		}, marks: true},
		{name: "control: an older claim", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchClaim(ctx, tx, key, "session:ses-1", 5))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutDispatchClaim(ctx, tx, key, "session:ses-0", 4))
		}},
		{name: "the refill of the copy of Dispatch",
			seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				must(t, store.PutDispatchIssue(ctx, tx, reading))
				sql(`insert into dispatch_issue_refills (project) values ('LEGION') on conflict (project) do update set refilled_at = null`)(t, ctx, tx)
			}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
				_, _, err := store.TakeDispatchRefill(ctx, tx, "LEGION")
				must(t, err)
			}, marks: true},
		{name: "a root's ask", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutRootAsk(ctx, tx, ask))
		}, marks: true},
		{name: "control: an older reading of the ask", seed: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutRootAsk(ctx, tx, ask))
		}, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutRootAsk(ctx, tx, older))
		}},
		{name: "a design gate", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutGate(ctx, tx, gate))
		}, marks: true},
		{name: "a plan", write: seedPlan, marks: true},
		{name: "a plan's roles", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutPlanRoles(ctx, tx, key, generation, 1, []PlanRole{planRole(key, generation, 1, "prober")}))
		}, marks: true},
		{name: "a plan carried to the next generation", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.CarryPlan(ctx, tx, key, generation, generation+1, false))
		}, marks: true},
		{name: "a plan deleted", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.DeletePlan(ctx, tx, key, generation))
		}, marks: true},
		{name: "a plan version's giver added", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.AddPlanGiver(ctx, tx, key, generation, 1, "architect-311", at)
			must(t, err)
		}, marks: true},
		{name: "control: the giver the plan version names already", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			_, err := store.AddPlanGiver(ctx, tx, key, generation, 1, "architect-310", at)
			must(t, err)
		}},
		{name: "control: the delete of a plan nobody gave", write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.DeletePlan(ctx, tx, key, generation))
		}},
		{name: "a plan's task deleted", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.DeleteTasks(ctx, tx, key, generation, []string{"a"}))
		}, marks: true},
		{name: "a plan's task moved", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.MoveTask(ctx, tx, taskOf(t, tx, key, generation, "a").ID, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
		}, marks: true},
		{name: "a plan's task stopped", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.StopTask(ctx, tx, taskOf(t, tx, key, generation, "a").ID, "its owner stopped it"))
		}, marks: true},
		{name: "a plan's task's counts", seed: seedPlan, write: func(t *testing.T, ctx context.Context, tx pgx.Tx) {
			must(t, store.PutReturnCounts(ctx, tx, key, generation, "a", ReturnCounts{Pass: 1}))
		}, marks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inRolledBackTx(t, st, func(ctx context.Context, tx pgx.Tx) {
				must(t, writeIssue(ctx, tx, store, issueFixture(key)))
				if tc.seed != nil {
					tc.seed(t, ctx, tx)
				}
				kept := WithIssueWrites(ctx)
				tc.write(t, kept, tx)
				if got := RecordsWritten(kept); got != tc.marks {
					t.Fatalf("RecordsWritten after %s = %t, want %t", tc.name, got, tc.marks)
				}
				if got := IssuesWritten(kept); slices.Equal(got, []string{key}) != tc.issue || (!tc.issue && got != nil) {
					t.Fatalf("IssuesWritten after %s = %v, want %s named %t", tc.name, got, key, tc.issue)
				}
			})
		})
	}
	inTx(t, st, func(tx pgx.Tx) {
		plain := t.Context()
		must(t, writeIssue(plain, tx, store, issueFixture(key)))
		if RecordsWritten(plain) {
			t.Fatal("a ctx that keeps no writes kept the mark, want none")
		}
	})
}

// errRolledBack is what inRolledBackTx's transaction returns, so that it rolls back.
var errRolledBack = errors.New("the case's transaction is rolled back")

// inRolledBackTx runs fn in a transaction of st that is rolled back, so each case of a test
// starts from the same rows.
func inRolledBackTx(t *testing.T, st *store.Store, fn func(ctx context.Context, tx pgx.Tx)) {
	t.Helper()
	err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		fn(ctx, tx)
		return errRolledBack
	})
	if !errors.Is(err, errRolledBack) {
		t.Fatalf("the case's transaction: %v", err)
	}
}
