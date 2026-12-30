package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func newFreshRootOrderRig(t *testing.T, parent string, later ...json.RawMessage) *parentRootOrderRig {
	t.Helper()
	r := newParentRootOrderRig(t, nil)
	putOutboxIssue(t, r.w.pool, r.w.records, record.Issue{Key: writeChild, Tree: writeChild, Project: "CAPTURE", Title: writeChild,
		Parent: record.ParentOf(parent), Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B",
		LastDispatchSeq: 1, HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	if _, err := r.w.pool.Exec(t.Context(), `update issues set stopped_by = '', stop_actor = '', stop_seq = 0, handout_seq = 0
		where key = $1`, writeChild); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, r.w.pool, writeChild); got.Phase != phase.Admitted || got.HandoutSeq != 0 || got.StoppedBy != "" ||
		got.LastDispatchSeq != 1 || intake.ParentKey(got.Parent) != parent || r.starts() != 0 {
		t.Fatalf("premise: %+v with %d starts, want a never handed out root under %q at cursor 1", got, r.starts(), parent)
	}
	r.board.logs[writeChild] = append([]json.RawMessage{parentRootOrderMove(1, nativePerson, "todo", parent, "status")}, later...)
	return r
}

func TestAFreshLinkedRootRecoversItsMissedStopBeforeUnlinking(t *testing.T) {
	t.Parallel()
	const sourceSeq = 8
	notice := func(seq int64) json.RawMessage {
		return issueEvent(writeChild, seq, intake.StopReachedEventType, nativePerson,
			map[string]any{"by": writeRoot, "by_seq": sourceSeq, "cause": "backlog"})
	}
	edit := func(seq int64) json.RawMessage {
		return parentRootOrderMove(seq, nativePerson, "todo", writeRoot, "title")
	}
	link := parentRootOrderMove(2, nativePerson, "todo", writeRoot, "parent")
	for _, tc := range []struct {
		name       string
		parent     string
		missed     []json.RawMessage
		listedAt   int64
		stop       int64
		statusOnly bool
		unlinked   bool
	}{
		{name: "the unlink's event finds the stop of a linked root", parent: writeRoot, missed: []json.RawMessage{notice(2)}, stop: 2},
		{name: "the unlink's event finds a missed link and its stop", missed: []json.RawMessage{link, notice(3)}, stop: 3},
		{name: "a listing passes the stop of a linked root", parent: writeRoot, missed: []json.RawMessage{notice(2)}, listedAt: 3, stop: 2},
		{name: "a listing first shows the link", missed: []json.RawMessage{link, notice(3), edit(4)}, listedAt: 4, stop: 3},
		{name: "a status-only todo first shows the missed link and stop", missed: []json.RawMessage{
			link, notice(3), parentRootOrderMove(4, nativeManager, "backlog", writeRoot, "status"),
		}, stop: 3, statusOnly: true},
		{name: "a later edit finds a stop between a missed link and its unlink", missed: []json.RawMessage{
			link, notice(3), parentRootOrderMove(4, nativePerson, "todo", "", "parent"),
		}, stop: 3, unlinked: true},
		{name: "control: the unlink's event finds an edit", parent: writeRoot, missed: []json.RawMessage{edit(2)}},
		{name: "control: a listing passes an edit", parent: writeRoot, missed: []json.RawMessage{edit(2)}, listedAt: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			unlink := int64(len(tc.missed) + 2)
			parent := ""
			last := parentRootOrderMove(unlink, nativePerson, "todo", parent, "parent")
			if tc.unlinked {
				last = parentRootOrderMove(unlink, nativePerson, "todo", parent, "title")
			}
			if tc.statusOnly {
				parent = writeRoot
				last = nativeStatusMove(writeChild, unlink, nativeController, "todo",
					map[string]any{"parent": parent, "changed": []string{"status"}, "status_role": "controller"})
			}
			r := newFreshRootOrderRig(t, tc.parent, append(tc.missed, last)...)
			check := func(when string, cursor int64, parent string) {
				t.Helper()
				if _, err := r.w.applyOwedAdmissionPass(t.Context(), "fresh-linked-stop: "+when, intake.OwedPass{Since: time.Now()}); err != nil {
					t.Fatalf("%s: %v", when, err)
				}
				drainFixtureRank(t, r.w.pool, r.w.admission, r.board, r.w.handlers...)
				got := readIssue(t, r.w.pool, writeChild)
				var actor string
				var seen map[string]record.StopSeen
				var slotted bool
				seedCatchUp(t, r.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					var err error
					if _, actor, err = records.IssueStop(ctx, tx, writeChild); err != nil {
						return err
					}
					if seen, err = records.StopsSeen(ctx, tx, writeChild); err != nil {
						return err
					}
					return tx.QueryRow(ctx, `select exists (select 1 from slots where issue = $1)`, writeChild).Scan(&slotted)
				})
				starts := r.starts()
				if got.Tree != writeChild || got.Generation != 1 || got.ReadmittedSeq != 0 || got.LastDispatchSeq != cursor ||
					intake.ParentKey(got.Parent) != parent {
					t.Fatalf("%s: root = %+v starts=%d, want its own tree at generation 1, under %q at cursor %d", when, got, starts, parent, cursor)
				}
				if tc.stop == 0 {
					if got.StoppedBy != "" || got.Status != "in_progress" || !slotted || starts != 1 {
						t.Fatalf("%s: root = %+v slotted=%t starts=%d, want its first slot and one start", when, got, slotted, starts)
					}
					return
				}
				if got.StoppedBy != writeRoot || got.StopSeq != tc.stop || actor != record.StopActorUnnamed || seen[writeRoot].BySeq != sourceSeq ||
					!r.marks(tc.stop) || got.Status != "todo" || got.HandoutSeq != 0 || slotted || starts != 0 {
					t.Fatalf("%s: root = %+v actor=%q receipts=%+v notice processed=%t slotted=%t starts=%d, "+
						"want it held by %s's stop %d at its own notice %d, with no handout, slot or start",
						when, got, actor, seen, r.marks(tc.stop), slotted, starts, writeRoot, sourceSeq, tc.stop)
				}
			}
			deliver := func(when string) {
				t.Helper()
				if err := r.deliver(unlink); err != nil {
					t.Fatalf("%s: the last event: %v", when, err)
				}
				if r.marks(unlink) == tc.unlinked {
					t.Fatalf("%s: the last event at %d is processed %t, want %t", when, unlink, tc.unlinked, !tc.unlinked)
				}
			}

			if tc.listedAt != 0 {
				r.show(tc.listedAt)
				r.listingRead()
				if tc.stop == 0 {
					check("the listing", tc.listedAt, "")
				} else {
					check("the listing", 1, tc.parent)
				}
			}
			r.show(unlink)
			seen := unlink
			if tc.unlinked {
				seen = 1
			}
			deliver("the first delivery")
			check("the first delivery", seen, parent)
			if tc.stop == 0 {
				return
			}
			again := func(when string) {
				t.Helper()
				deliver(when)
				for _, hint := range []intake.IssueHint{
					{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1000 + tc.stop, Revision: tc.stop},
					{Issue: writeChild, Revision: unlink, Reload: true},
				} {
					if err := r.queue.reconcile(t.Context(), hint); err != nil {
						t.Fatalf("%s: %+v: %v", when, hint, err)
					}
				}
				check(when, seen, parent)
			}
			again("a repeated read")
			r.reconstruct()
			again("a read after the queue is reconstructed")
			r.release()
			r.listing()
			r.drain()
			check("a later listing", seen, parent)
			if !tc.unlinked {
				return
			}
			todo := unlink + 1
			r.board.logs[writeChild] = append(r.board.logs[writeChild], parentRootOrderMove(todo, nativePerson, "todo", "", "status"))
			r.show(todo)
			if err := r.deliver(todo); err != nil {
				t.Fatal(err)
			}
			if got := readIssue(t, r.w.pool, writeChild); got.StoppedBy != "" || got.LastDispatchSeq != todo || !r.marks(todo) {
				t.Fatalf("a person's later todo left %+v processed=%t, want the stop cleared at %d", got, r.marks(todo), todo)
			}
		})
	}
}

func TestAFreshParentlessRootIsListedWithoutItsHistory(t *testing.T) {
	t.Parallel()
	r := newFreshRootOrderRig(t, "", parentRootOrderMove(2, nativePerson, "todo", "", "title"))
	r.show(2)
	if err := r.deliver(2); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, r.w.pool, writeChild); got.LastDispatchSeq != 1 || got.Parent != nil || got.StoppedBy != "" ||
		got.Generation != 1 || got.HandoutSeq != 0 || r.starts() != 0 {
		t.Fatalf("the fresh parentless event changed admission custody before listing: %+v, starts=%d", got, r.starts())
	}
	before := r.board.logReads[writeChild]
	r.board.pageRead = func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
		t.Errorf("the listing of a parentless fresh root read the history of %s after %d", key, after)
		return dispatch.EventPage{}, errors.New("the listing reads no history of a parentless fresh root")
	}
	r.listingRead()
	if got, reads := readIssue(t, r.w.pool, writeChild), r.board.logReads[writeChild]-before; got.LastDispatchSeq != 2 || got.StoppedBy != "" || reads != 0 {
		t.Fatalf("listed root = %+v after %d reads of its log, want it unheld at cursor 2 with no read", got, reads)
	}
}
