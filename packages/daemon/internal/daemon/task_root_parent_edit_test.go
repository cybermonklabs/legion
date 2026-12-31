package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type rootParentBoard struct {
	*sharedEventBoard
	rows map[string]dispatch.Issue
}

func (b *rootParentBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	row, ok := b.rows[key]
	if !ok {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Message: "the test board has no row of " + key}
	}
	return row, nil
}

func (b *rootParentBoard) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func TestTheIssueWorkerRecordsARootsParentEditInEveryOrder(t *testing.T) {
	t.Parallel()
	const key, other = "LEGION-300", "LEGION-301"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	type move struct {
		status string
		parent any
		prio   int
		what   []string
	}
	link := move{"in_progress", nativeParkRoot, 2, []string{"parent"}}
	priority := move{"in_progress", nativeParkRoot, 0, []string{"priority", "resolved_priority"}}
	park, restart := move{"backlog", nil, 2, []string{"status"}}, move{"todo", nil, 2, []string{"status"}}
	restartedAndLinked, movedOn := move{"todo", nativeParkRoot, 2, []string{"status", "parent"}}, move{"todo", other, 2, []string{"parent"}}
	queuedLink, queuedUnlink := move{"todo", nativeParkRoot, 2, []string{"parent"}}, move{"todo", nil, 2, []string{"parent"}}
	hintOf := func(seq int64, m move) intake.IssueHint {
		hint := intake.IssueHint{Issue: key, Kind: "issue.updated", Event: 1000 + seq, Revision: seq}
		for _, what := range m.what {
			switch what {
			case "parent":
				hint.ParentChanged = true
			case "priority":
				hint.Priority = true
			case "status":
				hint.Lifecycle = true
			}
		}
		return hint
	}
	for _, tc := range []struct {
		name    string
		queued  bool
		live    bool
		moves   []move
		order   []int64
		shows   []int64
		parents []string
		told    []string
		last    string
		check   func(t *testing.T, got *record.Issue)
	}{
		{name: "a link, then a newer priority, in order", moves: []move{link, priority}, order: []int64{2, 3}, shows: []int64{3, 3},
			parents: []string{nativeParkRoot, nativeParkRoot},
			check: func(t *testing.T, got *record.Issue) {
				rootParentField(t, "priority", got.Priority, record.P0)
				rootParentField(t, "phase", got.Phase, phase.Implementing)
				rootParentField(t, "last Dispatch sequence", got.LastDispatchSeq, int64(1))
				rootParentField(t, "generation", got.Generation, uint64(1))
				rootParentField(t, "parent recorded as told", got.ToldParent, "")
			}},
		{name: "a link, then a newer priority, the link comes late", moves: []move{link, priority}, order: []int64{3, 2}, shows: []int64{3, 3},
			parents: []string{"", nativeParkRoot},
			check: func(t *testing.T, got *record.Issue) {
				rootParentField(t, "priority", got.Priority, record.P0)
				rootParentField(t, "phase", got.Phase, phase.Implementing)
				rootParentField(t, "last Dispatch sequence", got.LastDispatchSeq, int64(1))
				rootParentField(t, "generation", got.Generation, uint64(1))
			}},
		{name: "a queued root linked", queued: true, moves: []move{queuedLink}, order: []int64{2}, shows: []int64{2},
			parents: []string{nativeParkRoot},
			check: func(t *testing.T, got *record.Issue) {
				if !slices.Equal(got.Ancestry, []string{nativeParkRoot}) {
					t.Errorf("the ancestry of the queued root = %q, want %s", got.Ancestry, nativeParkRoot)
				}
				rootParentField(t, "status", got.Status, "todo")
				rootParentField(t, "phase", got.Phase, phase.Admitted)
				rootParentField(t, "last Dispatch sequence", got.LastDispatchSeq, int64(1))
			}},
		{name: "a queued root linked and unlinked before the first read", queued: true, moves: []move{queuedLink, queuedUnlink},
			order: []int64{2, 3}, shows: []int64{3, 3}, parents: []string{"", ""},
			check: func(t *testing.T, got *record.Issue) {
				if len(got.Ancestry) != 0 {
					t.Errorf("the ancestry of the unlinked root = %q, want none", got.Ancestry)
				}
			}},
		{name: "stopped, restarted and linked, in order", moves: []move{park, restart, queuedLink}, order: []int64{2, 3, 4}, shows: []int64{2, 4, 4},
			parents: []string{"", nativeParkRoot, nativeParkRoot},
			check: func(t *testing.T, got *record.Issue) {
				rootParentField(t, "status", got.Status, "todo")
				rootParentField(t, "generation", got.Generation, uint64(2))
				rootParentField(t, "stop", got.StoppedBy, "")
			}},
		{name: "stopped, restarted and linked, the link comes before the restart", moves: []move{park, restart, queuedLink}, order: []int64{2, 4, 3}, shows: []int64{2, 4, 4},
			parents: []string{"", nativeParkRoot, nativeParkRoot},
			check: func(t *testing.T, got *record.Issue) {
				rootParentField(t, "status", got.Status, "todo")
				rootParentField(t, "generation", got.Generation, uint64(2))
				rootParentField(t, "stop", got.StoppedBy, "")
			}},
		{name: "parked and linked in one event", moves: []move{{"backlog", nativeParkRoot, 2, []string{"status", "parent"}}}, order: []int64{2}, shows: []int64{2},
			parents: []string{nativeParkRoot},
			check: func(t *testing.T, got *record.Issue) {
				rootParentField(t, "stop", got.StoppedBy, key)
				rootParentField(t, "generation", got.Generation, uint64(1))
			}},
		{name: "a root that ran, linked under a live tree, delivered twice", live: true, moves: []move{link}, order: []int64{2, 2}, shows: []int64{2, 2},
			parents: []string{nativeParkRoot, nativeParkRoot}, told: []string{nativeParkRoot},
			check: func(t *testing.T, got *record.Issue) {
				rootParentField(t, "parent recorded as told", got.ToldParent, nativeParkRoot)
				rootParentField(t, "status", got.Status, "in_progress")
				rootParentField(t, "phase", got.Phase, phase.Implementing)
				rootParentField(t, "last Dispatch sequence", got.LastDispatchSeq, int64(1))
				rootParentField(t, "generation", got.Generation, uint64(1))
				if len(got.Ancestry) != 0 {
					t.Errorf("the ancestry of the root that ran = %q, want none: it stays its own tree", got.Ancestry)
				}
			}},
		{name: "a running root set to todo and linked in one event, then linked elsewhere, the first comes late", live: true,
			moves: []move{restartedAndLinked, movedOn}, order: []int64{3, 2}, shows: []int64{3, 3},
			parents: []string{other, other}, last: other,
			check: func(t *testing.T, got *record.Issue) {
				rootParentField(t, "parent recorded as told", got.ToldParent, other)
				rootParentField(t, "phase", got.Phase, phase.Implementing)
				rootParentField(t, "generation", got.Generation, uint64(1))
				rootParentField(t, "stop", got.StoppedBy, "")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			seedNativeParkTree(t, pool, records)
			root := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
				Phase: phase.Implementing, Status: "in_progress", DispatchStatus: "in_progress", Generation: 1, Rank: "A", LastDispatchSeq: 1, HandedOver: true,
				Priority: record.P2, Resolved: record.Resolved{Priority: record.P2, Known: true}}
			if tc.queued {
				root.Phase, root.Status, root.DispatchStatus = phase.Admitted, "todo", "todo"
			}
			putOutboxIssue(t, pool, records, root)
			if tc.live {
				putOutboxIssue(t, pool, records, record.Issue{Key: other, Tree: other, Project: "LEGION", Title: other, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
					DefaultBranch: "main", Phase: phase.Implementing, Status: "in_progress", DispatchStatus: "in_progress", Generation: 1, Rank: "V", LastDispatchSeq: 1, HandedOver: true})
				seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
					return errors.Join(openTreeTx(ctx, tx, "LEGION", nativeParkRoot), openTreeTx(ctx, tx, "LEGION", other))
				})
			}
			events := map[int64]json.RawMessage{1001: issueEvent(key, 1, "issue.created", person, map[string]any{"key": key, "title": key,
				"status": root.Status, "rank": "A", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "priority": 2, "resolved_priority": 2})}
			for i, m := range tc.moves {
				seq := int64(i) + 2
				events[1000+seq] = nativeStatusMove(key, seq, person, m.status, map[string]any{"parent": m.parent, "priority": m.prio,
					"resolved_priority": m.prio, "changed": m.what})
			}
			board := &rootParentBoard{sharedEventBoard: &sharedEventBoard{nativeStopBoard: nativeParkBoard(events)}, rows: map[string]dispatch.Issue{
				nativeParkRoot: {Key: nativeParkRoot, Project: "LEGION", Title: "root", Status: "in_progress", Rank: "U", HandedOver: true, LastSeq: 1,
					ResolvedRepo: "acme/widgets", Labels: []string{dispatch.LegionLabel}},
				other: {Key: other, Project: "LEGION", Title: other, Status: "in_progress", Rank: "V", HandedOver: true, LastSeq: 1,
					ResolvedRepo: "acme/widgets", Labels: []string{dispatch.LegionLabel}}}}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
				quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			handlers := admit.Handlers(records, "LEGION", engine, admission)
			queue := nativeStopQueue(t, pool, records, board, handlers...)
			queue.work.engine, queue.work.admission, queue.work.handlers = engine, admission, handlers
			for i, seq := range tc.order {
				revision := tc.shows[i]
				shown := tc.moves[revision-2]
				statusSeq := int64(1)
				for at := revision; at >= 2; at-- {
					if slices.Contains(tc.moves[at-2].what, "status") {
						statusSeq = at
						break
					}
				}
				snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Status: shown.status, Labeled: true, Revision: revision,
					People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: shown.status, IssueRevision: revision,
						Changed: &dispatch.WorkflowPeopleSource{EventID: 1000 + statusSeq, Sequence: statusSeq,
							At: time.Date(2026, 10, 23, 17, 0, int(statusSeq), 0, time.UTC), Actor: person}}}}
				queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}
				row := dispatch.Issue{Key: key, Project: "LEGION", Title: key, Status: shown.status, Rank: "A", HandedOver: true, LastSeq: revision,
					ResolvedRepo: "acme/widgets", Labels: []string{dispatch.LegionLabel}, Priority: &shown.prio,
					Resolved: &dispatch.ResolvedPriority{Priority: &shown.prio}}
				if under, ok := shown.parent.(string); ok {
					row.Parent = &under
				}
				board.rows[key] = row
				if err := queue.reconcile(t.Context(), hintOf(seq, tc.moves[seq-2])); err != nil {
					t.Fatalf("reconcile event %d while Dispatch shows revision %d: %v", seq, revision, err)
				}
				got := readIssue(t, pool, key)
				if parent := intake.ParentKey(got.Parent); parent != tc.parents[i] {
					t.Fatalf("the parent of %s after event %d while Dispatch shows revision %d = %q, want %q", key, seq, revision, parent, tc.parents[i])
				}
			}
			got := readIssue(t, pool, key)
			tc.check(t, got)
			var wantSeeds []record.ReparentSeed
			for _, parent := range tc.told {
				wantSeeds = append(wantSeeds, record.ReparentSeed{Parent: parent, Tree: parent, Ran: "it carries a run handed over to it as a root of its own"})
			}
			seeds := rootParentSeeds(t, pool, key)
			if tc.last != "" {
				if len(seeds) == 0 || seeds[len(seeds)-1].Parent != tc.last {
					t.Errorf("the re-parent seeds of %s = %#v, want the last to name %s", key, seeds, tc.last)
				}
				return
			}
			if !slices.Equal(seeds, wantSeeds) {
				t.Errorf("the re-parent seeds of %s = %#v, want %#v", key, seeds, wantSeeds)
			}
		})
	}
}

func rootParentField[T comparable](t *testing.T, name string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("the %s of the root = %v, want %v", name, got, want)
	}
}

func rootParentSeeds(t *testing.T, pool *store.Pool, issue string) []record.ReparentSeed {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload::text from outbox where kind = 'reparent_seed' and issue = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read the re-parent seeds of %s: %v", issue, err)
	}
	defer rows.Close()
	var seeds []record.ReparentSeed
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a re-parent seed of %s: %v", issue, err)
		}
		var seed record.ReparentSeed
		if err := json.Unmarshal([]byte(payload), &seed); err != nil {
			t.Fatalf("decode a re-parent seed of %s: %v", issue, err)
		}
		seeds = append(seeds, seed)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the re-parent seeds of %s: %v", issue, err)
	}
	return seeds
}
