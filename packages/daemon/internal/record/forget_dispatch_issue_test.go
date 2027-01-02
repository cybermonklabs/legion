package record_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	. "github.com/cybermonklabs/legion/packages/daemon/internal/record"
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
