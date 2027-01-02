package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	foreignProject = "OTHER"
	foreignBlocker = "OTHER-7"
	foreignOther   = "OTHER-9"
)

type refusingOwnerTokens struct{}

func (refusingOwnerTokens) Token(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{}, errors.New("GitHub is down")
}

func (refusingOwnerTokens) ReadToken(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{}, errors.New("GitHub is down")
}

func TestTheTurnReadsABlockerOutsideTheProject(t *testing.T) {
	t.Parallel()
	t.Run("above the fan-out, beside the one project listing", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{issues: map[string]dispatch.Issue{
			foreignBlocker: {Key: foreignBlocker, Project: foreignProject, Status: "in_progress", LastSeq: 5},
		}}
		w := tickRuntime(t, pool, client)
		seedBlockedRoots(t, pool, blockers.ReadFanout)
		for i := 1; i <= blockers.ReadFanout; i++ {
			client.summaries = append(client.summaries,
				dispatch.IssueSummary{Key: ownBlocker(i), Status: "in_progress", LastSeq: 1})
		}
		seedStartedWaiter(t, pool, "CAPTURE-50", foreignBlocker)
		seedForeignMirror(t, pool, foreignOther, "todo", 3)

		w.applyControllerTick(context.Background(), time.Now())

		if asked, want := client.asked(), []string{foreignBlocker}; !slices.Equal(asked, want) {
			t.Fatalf("the turn read %v one at a time, want exactly %v: the listing names no issue of another project", asked, want)
		}
		if listings := client.listings(); listings != 1 {
			t.Fatalf("the turn listed the project %d times, want one: its own waiting set is above the bound", listings)
		}
		if slotted := tickSlotted(t, pool); len(slotted) != 0 {
			t.Fatalf("slots = %v, want none: the started issue waits on an open issue of another project", slotted)
		}
		if row := foreignMirrored(t, pool)[foreignBlocker]; row.Project != foreignProject || row.Status != "in_progress" || row.Seq != 5 {
			t.Fatalf("the mirror holds %s as project %q at %q seq %d, want the turn's own reading (%s, in_progress, 5)",
				foreignBlocker, row.Project, row.Status, row.Seq, foreignProject)
		}
		if row := foreignMirrored(t, pool)[foreignOther]; row.Status != "todo" || row.Seq != 3 {
			t.Fatalf("the row of %s stands at %q seq %d, want the other project's own (todo, 3) untouched", foreignOther, row.Status, row.Seq)
		}
		drainFixtureRank(t, pool, w.admission, client, w.handlers...)

		client.serve(dispatch.Issue{Key: foreignBlocker, Project: foreignProject, Status: "done", LastSeq: 6})

		w.applyControllerTick(context.Background(), time.Now().Add(time.Second))

		if unread := tickRankUnread(t, pool); unread != "" {
			t.Fatalf("the closing turn's rank state is unread %q, want none: the decision read before still ranks the waiting issue", unread)
		}
		if slotted := tickSlotted(t, pool); !slices.Equal(slotted, []string{"CAPTURE-50"}) {
			t.Fatalf("slots = %v, want the waiting issue admitted on the turn that saw the foreign blocker is done", slotted)
		}
		drainFixtureRank(t, pool, w.admission, client, w.handlers...)
		if _, decision := w.admission.RankDecision(); decision == nil || len(decision.Holders) != 1 || decision.Holders[0].Issue != "CAPTURE-50" {
			t.Fatalf("the decision after the closing turn is %+v, want the fresh read the turn asked for, with CAPTURE-50 holding", decision)
		}
		if row := foreignMirrored(t, pool)[foreignBlocker]; row.Project != foreignProject || row.Status != "done" || row.Seq != 6 {
			t.Fatalf("the mirror holds %s as project %q at %q seq %d, want (%s, done, 6)",
				foreignBlocker, row.Project, row.Status, row.Seq, foreignProject)
		}
		if row := foreignMirrored(t, pool)[foreignOther]; row.Status != "todo" || row.Seq != 3 {
			t.Fatalf("the row of %s stands at %q seq %d, want the other project's own (todo, 3) untouched", foreignOther, row.Status, row.Seq)
		}
	})

	t.Run("below the fan-out, read singly as every other key is", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{issues: map[string]dispatch.Issue{
			foreignBlocker: {Key: foreignBlocker, Project: foreignProject, Status: "in_progress", LastSeq: 5},
		}}
		w := tickRuntime(t, pool, client)
		seedStartedWaiter(t, pool, "CAPTURE-50", foreignBlocker)

		w.applyControllerTick(context.Background(), time.Now())

		if asked, want := client.asked(), []string{foreignBlocker}; !slices.Equal(asked, want) {
			t.Fatalf("the turn read %v one at a time, want exactly %v", asked, want)
		}
		if listings := client.listings(); listings != 1 {
			t.Fatalf("the turn listed the project %d times, want one, for the children of CAPTURE-50, an issue in implementing", listings)
		}
		if slotted := tickSlotted(t, pool); len(slotted) != 0 {
			t.Fatalf("slots = %v, want none while the foreign blocker is open", slotted)
		}
		drainFixtureRank(t, pool, w.admission, client, w.handlers...)

		client.serve(dispatch.Issue{Key: foreignBlocker, Project: foreignProject, Status: "done", LastSeq: 6})

		w.applyControllerTick(context.Background(), time.Now().Add(time.Second))
		drainFixtureRank(t, pool, w.admission, client, w.handlers...)

		if slotted := tickSlotted(t, pool); !slices.Equal(slotted, []string{"CAPTURE-50"}) {
			t.Fatalf("slots = %v, want the waiting issue admitted once the turn saw the foreign blocker is done", slotted)
		}
	})

	t.Run("a failed read of the foreign key ends no wait", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{err: errors.New("dispatch is unreachable")}
		w := tickRuntime(t, pool, client)
		seedStartedWaiter(t, pool, "CAPTURE-50", foreignBlocker)
		seedForeignMirror(t, pool, foreignBlocker, "in_progress", 5)

		w.applyControllerTick(context.Background(), time.Now())

		if row := foreignMirrored(t, pool)[foreignBlocker]; row.Project != foreignProject || row.Status != "in_progress" || row.Seq != 5 {
			t.Fatalf("the mirror holds %s as project %q at %q seq %d after a failed read, want the row as it stood (%s, in_progress, 5)",
				foreignBlocker, row.Project, row.Status, row.Seq, foreignProject)
		}
		if slotted := tickSlotted(t, pool); len(slotted) != 0 {
			t.Fatalf("slots = %v, want none: a failed read tells the daemon nothing new about the wait", slotted)
		}
	})
}

func TestTheTurnReadsAWaitingIssueBeforeItsBlockerOutsideTheProject(t *testing.T) {
	t.Parallel()
	const waiting = "CAPTURE-50"
	for _, tc := range []struct {
		name   string
		client func(*tickDispatch) dispatch.Client
	}{
		{"from the project listing", func(d *tickDispatch) dispatch.Client { return d }},
		{"singly, where the listing fails", func(d *tickDispatch) dispatch.Client { return failingListing{d} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := tickRuntime(t, isolatedOutboxPool(t), tc.client(&tickDispatch{
				issues: map[string]dispatch.Issue{
					waiting:        {Key: waiting, Project: "CAPTURE", Status: "in_progress", LastSeq: 2},
					foreignBlocker: {Key: foreignBlocker, Project: foreignProject, Status: "in_progress", LastSeq: 5},
				},
				summaries: []dispatch.IssueSummary{{Key: waiting, Status: "in_progress", LastSeq: 2}},
			}))

			var read []string
			for _, status := range w.readWaited(t.Context(), []string{waiting, foreignBlocker}, []string{waiting}) {
				read = append(read, status.Key)
			}
			if want := []string{waiting, foreignBlocker}; !slices.Equal(read, want) {
				t.Fatalf("the turn read %v, want %v: a blocker read first cannot prove that a person removed the link", read, want)
			}
		})
	}
}

func seedStartedWaiter(t *testing.T, pool *store.Pool, key, blocker string) {
	t.Helper()
	seedTickIssue(t, pool, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "CAPTURE",
		Title: key, Tree: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A",
		HandedOver: true, LastDispatchSeq: 1,
	})
	seedTickMirror(t, pool, key, "in_progress", 1, blocker)
	ctx := context.Background()
	token, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		at := time.Now().UTC()
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := records.OpenTreeLifecycle(ctx, tx, token, key, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 0, AdmittedAt: at}); err != nil {
			return err
		}
		return records.ReleaseSlotForWait(ctx, tx, key, at)
	}); err != nil {
		t.Fatalf("seed the released slot of %s: %v", key, err)
	}
}

func seedForeignMirror(t *testing.T, pool *store.Pool, key, status string, seq int64) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: key, Project: foreignProject, Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		t.Fatalf("seed the mirror row of %s: %v", key, err)
	}
}

func foreignMirrored(t *testing.T, pool *store.Pool) map[string]record.DispatchIssueRow {
	t.Helper()
	var mirrored []record.DispatchIssueRow
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		mirrored, err = record.NewStore().DispatchIssues(context.Background(), tx, foreignProject)
		return err
	}); err != nil {
		t.Fatalf("read the mirror of %s: %v", foreignProject, err)
	}
	rows := make(map[string]record.DispatchIssueRow, len(mirrored))
	for _, row := range mirrored {
		rows[row.Key] = row
	}
	return rows
}

func ownBlocker(i int) string { return fmt.Sprintf("CAPTURE-B%d", i) }
