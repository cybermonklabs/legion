package record_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

func TestForgetDispatchIssueTakesAnIssueOutOfEachWait(t *testing.T) {
	t.Parallel()
	const parent, dependent, hidden, hiddenToo, open = "LEGION-220", "LEGION-221", "OTHR-5", "OTHR-6", "LEGION-230"
	const clause = "a child of it is open, while these Dispatch children of LEGION-220 were open: "
	for _, tc := range []struct {
		name             string
		children, left   []string
		reason, leftText string
		kept             bool
	}{
		{name: "the only child", children: []string{hidden}, left: []string{},
			reason: clause + "OTHR-5 (in_progress)", leftText: "a child of it is open"},
		{name: "the first child", children: []string{hidden, open}, left: []string{open},
			reason: clause + "OTHR-5 (todo), LEGION-230 (in_progress)", leftText: clause + "LEGION-230 (in_progress)"},
		{name: "the last child", children: []string{open, hidden}, left: []string{open},
			reason: clause + "LEGION-230 (in_progress), OTHR-5 (todo)", leftText: clause + "LEGION-230 (in_progress)"},
		{name: "beside a longer key", children: []string{"OTHR-55", hidden}, left: []string{"OTHR-55"},
			reason: clause + "OTHR-55 (todo), OTHR-5 (todo)", leftText: clause + "OTHR-55 (todo)"},
		{name: "of a project with records here", children: []string{hidden}, left: []string{},
			reason: clause + "OTHR-5 (in_progress)", leftText: "a child of it is open", kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, st, records := context.Background(), migratedStore(t), NewStore()
			waiting := issueFixture(parent)
			waiting.Phase = phase.AwaitingChildren
			waiting.ChildrenWait = &ChildrenWait{Start: phase.Implementing, Task: "finish it", Reason: tc.reason,
				Since: time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC), Children: tc.children}
			inTx(t, st, func(tx pgx.Tx) {
				seedAt(t, tx, waiting, waiting.Phase)
				if tc.kept {
					own := issueFixture("OTHR-9")
					own.Project, own.Parent = "OTHR", nil
					seedAt(t, tx, own, own.Phase)
				}
				must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: hidden, Project: "OTHR", Seq: 1,
					Status: Carry("todo"), Parent: Carry(parent), Blockers: Carry([]string{})}))
				shown := DispatchReading{Key: dependent, Project: "LEGION", Seq: 4,
					Status: Carry("todo"), Parent: Carry(""), Blockers: Carry([]string{hidden, hiddenToo, open})}
				must(t, records.PutDispatchIssue(ctx, tx, shown))

				must(t, records.ForgetDispatchIssue(ctx, tx, "LEGION", hidden))
				must(t, records.ForgetDispatchIssue(ctx, tx, "LEGION", hiddenToo))

				older := shown
				older.Seq = 3
				must(t, records.PutDispatchIssue(ctx, tx, older))
				rows, err := records.DispatchIssuesOf(ctx, tx, []string{hidden, dependent})
				must(t, err)
				held := slices.ContainsFunc(rows, func(row DispatchIssueRow) bool { return row.Key == hidden })
				if held != tc.kept {
					t.Errorf("the copy holds %s %t, want %t", hidden, held, tc.kept)
				}
				for _, row := range rows {
					if row.Key == dependent && !slices.Equal(row.Blockers, []string{open}) {
						t.Errorf("%s waits on %v, want %s alone", dependent, row.Blockers, open)
					}
				}
				got, err := records.Issue(ctx, tx, parent)
				must(t, err)
				if wait := got.ChildrenWait; wait == nil || !slices.Equal(wait.Children, tc.left) || wait.Reason != tc.leftText {
					t.Errorf("the wait of %s is %+v, want children %v and reason %q", parent, wait, tc.left, tc.leftText)
				}

				must(t, records.PutDispatchIssue(ctx, tx, shown))
				rows, err = records.DispatchIssuesOf(ctx, tx, []string{dependent})
				must(t, err)
				at := slices.IndexFunc(rows, func(row DispatchIssueRow) bool { return row.Key == dependent })
				if at < 0 || !slices.Equal(rows[at].Blockers, shown.Blockers.Value) {
					t.Errorf("after Dispatch shows the blockers of %s again at its sequence, the copy holds %+v, want %v", dependent, rows, shown.Blockers.Value)
				}
			})
		})
	}
}

func seedDeclaredWait(t *testing.T, tx pgx.Tx, key, words string, ended bool, blockers ...string) StepRef {
	t.Helper()
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	ctx, records, issue := context.Background(), NewStore(), issueFixture(key)
	seedAt(t, tx, issue, issue.Phase)
	runs, err := records.OpenRuns(ctx, tx, []string{key})
	must(t, err)
	if len(runs) != 1 {
		t.Fatalf("%s has %d open runs, want one", key, len(runs))
	}
	must(t, records.PutRunWait(ctx, tx, runs[0].Ref, runs[0].Claim, RunWait{ID: "wait-" + key, WaitingOn: words, Session: "session-" + key,
		DeclaredAt: at, WakeAt: at.Add(time.Hour), Blockers: blockers}))
	if ended {
		_, err = records.EndRunWait(ctx, tx, runs[0].Ref, "wait-"+key, WaitTimeCame, "the test", at.Add(time.Hour))
		must(t, err)
	}
	return runs[0].Ref
}

func TestForgetDispatchIssueTakesAnIssueOutOfTheWordsOfAStandingWait(t *testing.T) {
	t.Parallel()
	const worker, ended, underscored, hidden = "LEGION-222", "LEGION-223", "LEGION-225", "OTHR-5"
	const words = "the merge of OTHR-5, then OTHR-55"
	const underscoredWords = "_OTHR-5_ and OTHR-5_notes.md on legion/othr-5, OTHR-5a, then _OTHR-55_"
	ctx, st, records := context.Background(), migratedStore(t), NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		waits := make(map[string]StepRef)
		for _, key := range []string{worker, ended} {
			waits[key] = seedDeclaredWait(t, tx, key, words, key == ended, hidden)
		}
		waits[underscored] = seedDeclaredWait(t, tx, underscored, underscoredWords, false, hidden)

		must(t, records.ForgetDispatchIssue(ctx, tx, "LEGION", hidden))

		for key, want := range map[string]string{
			worker:      "the merge of an issue that Dispatch does not show, then OTHR-55",
			underscored: "_an issue that Dispatch does not show_ and an issue that Dispatch does not show_notes.md on legion/an issue that Dispatch does not show, an issue that Dispatch does not showa, then _OTHR-55_",
			ended:       words,
		} {
			run, found, err := records.Run(ctx, tx, waits[key])
			must(t, err)
			if !found || run.Wait == nil || run.Wait.WaitingOn != want || !slices.Equal(run.Wait.Blockers, []string{hidden}) {
				t.Errorf("the wait of %s is %+v, want the words %q and the blocker %s kept", key, run.Wait, want, hidden)
			}
		}
	})
}

func TestForgetDispatchIssueTakesAFinishedIssueOutOfTheBlockersOfAStandingWait(t *testing.T) {
	t.Parallel()
	const worker, hidden, open = "LEGION-224", "OTHR-5", "LEGION-230"
	for _, tc := range []struct {
		name            string
		shown           DispatchReading
		ended           bool
		declared, leave []string
	}{
		{name: "done", shown: DispatchReading{Status: Carry("done")}, declared: []string{hidden, open}, leave: []string{open}},
		{name: "done, and no other blocker", shown: DispatchReading{Status: Carry("done")}, declared: []string{hidden}, leave: []string{}},
		{name: "open", shown: DispatchReading{Status: Carry("testing")}, declared: []string{hidden, open}, leave: []string{hidden, open}},
		{name: "closed by a cancel", shown: DispatchReading{Status: Carry("done"), CancelledCloseSeq: 2},
			declared: []string{hidden, open}, leave: []string{hidden, open}},
		{name: "done, and the wait has ended", shown: DispatchReading{Status: Carry("done")}, ended: true,
			declared: []string{hidden, open}, leave: []string{hidden, open}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, st, records := context.Background(), migratedStore(t), NewStore()
			inTx(t, st, func(tx pgx.Tx) {
				ref := seedDeclaredWait(t, tx, worker, "the release", tc.ended, tc.declared...)
				tc.shown.Key, tc.shown.Project, tc.shown.Seq = hidden, "OTHR", 2
				must(t, records.PutDispatchIssue(ctx, tx, tc.shown))

				must(t, records.ForgetDispatchIssue(ctx, tx, "LEGION", hidden))

				read := func(after string) Run {
					t.Helper()
					run, found, err := records.Run(ctx, tx, ref)
					must(t, err)
					if !found || run.Wait == nil || run.Wait.Blockers == nil || !slices.Equal(run.Wait.Blockers, tc.leave) {
						t.Fatalf("after %s the wait of %s is %+v, want the blockers %v in a list that is not null", after, worker, run.Wait, tc.leave)
					}
					return run
				}
				run := read("the forget")
				must(t, records.PutRunWait(ctx, tx, ref, run.Claim, *run.Wait))
				read("the daemon stored the wait it read")
			})
		})
	}
}
