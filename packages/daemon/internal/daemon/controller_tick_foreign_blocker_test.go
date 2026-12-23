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

// foreignProject is the Dispatch project of the blocker these tests wait on, which is not the
// daemon's own ("CAPTURE"): a key names its project (`<PROJECT>-<number>`), as the daemon reads
// it everywhere (blockers.OwnKey).
const (
	foreignProject = "OTHER"
	foreignBlocker = "OTHER-7"
	foreignOther   = "OTHER-9"
)

// refusingOwnerTokens makes GitHub unavailable without recording an owner or an installation.
type refusingOwnerTokens struct{}

func (refusingOwnerTokens) Token(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{}, errors.New("GitHub is down")
}

func (refusingOwnerTokens) ReadToken(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{}, errors.New("GitHub is down")
}

// The turn is the one way the daemon learns what Dispatch says of a blocker outside its own
// project: no event of another project writes the mirror (the consumer decodes one to no fact, or
// to a rank input that names no issue, intake.ForeignIssue), and the listing it reads is of its
// own project alone. So the turn reads such a key one at a time, in both of its branches, and the
// mirror row it writes carries the project the key names
// rather than the daemon's, which is what keeps the row readable by the daemon of that other
// project on a shared database.
func TestTheTurnReadsABlockerOutsideTheProject(t *testing.T) {
	t.Parallel()
	t.Run("above the fan-out, beside the one project listing", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{issues: map[string]dispatch.Issue{
			foreignBlocker: {Key: foreignBlocker, Project: foreignProject, Status: "in_progress", LastSeq: 5},
		}}
		w := tickRuntime(t, pool, client)
		// The project's own waiting set, far enough above the bound that the turn lists the
		// project instead of reading each of those keys, and the listing says they are all open
		// so that nothing of this project competes for the one slot.
		seedBlockedRoots(t, pool, blockers.ReadFanout)
		for i := 1; i <= blockers.ReadFanout; i++ {
			client.summaries = append(client.summaries,
				dispatch.IssueSummary{Key: ownBlocker(i), Status: "in_progress", LastSeq: 1})
		}
		seedStartedWaiter(t, pool, "CAPTURE-50", foreignBlocker)
		// A row of the other project's own daemon, written before the turn: nothing this turn
		// does may touch it.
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
		// Read rank while the blocker is still open, so the closing tick's judgement holds a decision.
		drainFixtureRank(t, pool, w.admission, client, w.handlers...)

		// The foreign issue closes. Its close reaches this daemon on the next turn and nowhere
		// else: that pass sees the issue start to wait for a slot, which the decision read while
		// it waited on the blocker still ranks, so the issue takes the slot on that turn, and the
		// turn asks for a fresh read for the slots reading.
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
		// The one listing is the read of CAPTURE-50's children, which the turn makes for every
		// issue whose phases have started (readObserved), and which takes only the summaries of
		// this project: the waited-on key is another project's, so it is read singly all the same.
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

func TestThePeriodicTurnUsesTheBlockerEvidenceSnapshot(t *testing.T) {
	t.Parallel()
	const dependent = "CAPTURE-50"
	for _, tc := range []struct {
		name, before, after, acceptance string
		failGitHub, older               bool
		slots                           []string
	}{
		{name: "reopened after the summary", before: "done", after: "in_progress"},
		{name: "reopened before a failed GitHub read", before: "done", after: "in_progress", failGitHub: true},
		{name: "closed after the summary", before: "in_progress", after: "done", acceptance: "done", slots: []string{dependent}},
		{name: "older evidence leaves the summary in place", before: "done", after: "in_progress", older: true, acceptance: "done", slots: []string{dependent}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, pool := t.Context(), isolatedOutboxPool(t)
			client := &tickDispatch{issues: map[string]dispatch.Issue{
				foreignBlocker: {Key: foreignBlocker, Project: foreignProject, Status: tc.before, LastSeq: 5},
			}}
			at := time.Now()
			records := record.NewStoreWithBlockerMerges("CAPTURE", time.Minute, func() time.Time { return at })
			w := tickRuntimeWithStore(t, pool, client, "CAPTURE", records)
			w.now = func() time.Time { return at }
			evidenceSeq := int64(6)
			if tc.older {
				evidenceSeq = 4
			}
			w.blockerEvidence = func(_ context.Context, key string) (dispatch.BlockerEvidence, error) {
				if key != foreignBlocker {
					t.Fatalf("read evidence for %s, want %s", key, foreignBlocker)
				}
				evidence := dispatch.BlockerEvidence{Issue: dispatch.Issue{
					Key: key, Project: foreignProject, Status: tc.after, LastSeq: evidenceSeq,
					BlockedBy: []string{foreignOther}, LinksKnown: true, ResolvedRepo: "acme/widgets",
				}}
				if tc.failGitHub {
					evidence.PullRequests = []dispatch.BlockerPull{{Repo: "acme/widgets", Number: 1}}
				}
				return evidence, nil
			}
			w.tokens = refusingOwnerTokens{}

			seedWaitingRoot(t, pool, dependent, "A")
			seedTickMirror(t, pool, dependent, "todo", 1, foreignBlocker)
			seedForeignMirror(t, pool, foreignBlocker, "in_progress", 4)
			seedFixtureRank(t, pool, "CAPTURE", nil, []string{dependent}, nil)

			w.applyControllerTick(ctx, at)

			if slots := tickSlotted(t, pool); !slices.Equal(slots, tc.slots) {
				t.Errorf("slotted issues = %v, want %v", slots, tc.slots)
			}
			rows, err := store.ReadOnly(ctx, pool, "read the tick's mirror", func(ctx context.Context, tx pgx.Tx) ([]record.DispatchIssueRow, error) {
				return records.DispatchIssuesOf(ctx, tx, []string{dependent})
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 2 || rows[0].Key != dependent || rows[1].Key != foreignBlocker {
				t.Fatalf("mirror read = %+v, want %s and %s", rows, dependent, foreignBlocker)
			}
			if kind := rows[0].Accepted[foreignBlocker]; kind != tc.acceptance {
				t.Errorf("provisional acceptance = %q, want %q", kind, tc.acceptance)
			}
			row := rows[1]
			if tc.older {
				if row.Seq != 5 || row.Status != tc.before || len(row.Blockers) != 0 || row.Merge != nil {
					t.Errorf("mirror row = %+v, want the newer summary at sequence 5 without its older evidence", row)
				}
				return
			}
			if row.Seq != 6 || row.Status != tc.after || !slices.Equal(row.Blockers, []string{foreignOther}) {
				t.Errorf("mirror row = %+v, want sequence 6, status %q and blocker %s", row, tc.after, foreignOther)
			}
			if row.Merge == nil || row.Merge.Seq != 6 || row.Merge.Known == tc.failGitHub {
				t.Errorf("joined evidence = %+v, want sequence 6 and known = %t", row.Merge, !tc.failGitHub)
			}
		})
	}
}

func TestThePeriodicTurnUsesTheSameProjectBlockerEvidenceSnapshot(t *testing.T) {
	t.Parallel()
	const project, dependent, blocker = "CAPTURE", "CAPTURE-50", "CAPTURE-7"
	for _, tc := range []struct {
		name        string
		evidenceSeq int64
		wantStatus  string
		wantSeq     int64
		wantSlots   []string
	}{
		{name: "reopened after the summary", evidenceSeq: 6, wantStatus: "in_progress", wantSeq: 6},
		{name: "older evidence leaves the summary in place", evidenceSeq: 4, wantStatus: "done", wantSeq: 5, wantSlots: []string{dependent}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			// The started dependent makes the tick list the project to check for children.
			seedStartedWaiter(t, pool, dependent, blocker)
			seedTickMirror(t, pool, blocker, "in_progress", 3)
			seedFixtureRank(t, pool, project, []string{dependent}, nil, []string{dependent})

			client := &tickDispatch{summaries: []dispatch.IssueSummary{
				{Key: blocker, Status: "done", LastSeq: 5},
			}}
			at := time.Now()
			records := record.NewStoreWithBlockerMerges(project, time.Minute, func() time.Time { return at })
			w := tickRuntimeWithStore(t, pool, client, project, records)
			w.now = func() time.Time { return at }
			w.blockerEvidence = func(_ context.Context, key string) (dispatch.BlockerEvidence, error) {
				if key != blocker {
					t.Fatalf("read evidence for %s, want %s", key, blocker)
				}
				return dispatch.BlockerEvidence{Issue: dispatch.Issue{
					Key: key, Project: project, Status: "in_progress", LastSeq: tc.evidenceSeq,
					LinksKnown: true, ResolvedRepo: "acme/widgets",
				}}, nil
			}
			w.tokens = refusingOwnerTokens{}

			w.applyControllerTick(t.Context(), at)

			if slots := tickSlotted(t, pool); !slices.Equal(slots, tc.wantSlots) {
				t.Errorf("slotted issues = %v, want %v", slots, tc.wantSlots)
			}
			if row := tickMirrored(t, pool)[blocker]; row.Status != tc.wantStatus || row.Seq != tc.wantSeq {
				t.Errorf("mirror status of %s = %q at sequence %d, want %q at sequence %d", blocker, row.Status, row.Seq, tc.wantStatus, tc.wantSeq)
			}
		})
	}
}

// seedStartedWaiter records key as an issue the daemon has started that waits on blocker: it took
// a slot, gave it back for the wait, and so stands in the project's waiting line
// (record.Issue.ReleasedForWaitAt), which is where the turn finds the key it waits on
// (workflowRuntime.waitedOn).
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
		// The tree runs: the slot rule counts an issue of a live tree alone (record.NeedsSlot).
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

// seedForeignMirror writes a mirror row of the other project, as that project's own daemon
// writes one: the table is keyed by the issue alone, so a row of either project stands in the
// same table.
func seedForeignMirror(t *testing.T, pool *store.Pool, key, status string, seq int64) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: key, Project: foreignProject, Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		t.Fatalf("seed the mirror row of %s: %v", key, err)
	}
}

// foreignMirrored is the mirror rows of the other project, by key: tickMirrored reads this
// daemon's own project, and a row the turn wrote for a foreign key is in neither that listing nor
// that project.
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

// ownBlocker is the key seedBlockedRoots gives the i-th root to wait on.
func ownBlocker(i int) string { return fmt.Sprintf("CAPTURE-B%d", i) }
