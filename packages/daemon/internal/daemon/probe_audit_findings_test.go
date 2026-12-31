package daemon

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func say(line string, args ...any) { fmt.Fprintf(os.Stdout, "APROBE|"+line+"\n", args...) }

func (h *historyRig) verifying() {
	h.t.Helper()
	issue := h.issue()
	issue.Phase, issue.Status, issue.DispatchStatus = phase.Verifying, "testing", "testing"
	putOutboxIssue(h.t, h.pool, record.NewStore(), issue)
	h.exec(`delete from slots where issue = $1`, xpRoot)
	h.board.setStatus(xpRoot, "testing")
	h.status = "testing"
	if got := h.issue(); got.Phase != phase.Verifying {
		h.t.Fatalf("premise: %s stands at %s", xpRoot, got.Phase)
	}
}

func TestProbeAuditVerifying(t *testing.T) {
	t.Parallel()
	sessionTodo := rootStep{status: "todo", session: "ses_other"}
	orders := map[string]func(*historyRig, []rootStep){}
	for name, read := range readOrders {
		orders[name] = read
	}
	histories := []rootHistory{
		{name: "edit", steps: []rootStep{editRoot}},
		{name: "edit, todo", steps: []rootStep{editRoot, todoRoot}},
		{name: "todo, edit", steps: []rootStep{todoRoot, editRoot}},
		{name: "edit, park", steps: []rootStep{editRoot, parkRoot}},
		{name: "park, edit, todo", steps: []rootStep{parkRoot, editRoot, todoRoot}},
		{name: "known park, edit, todo", known: 1, steps: []rootStep{parkRoot, editRoot, todoRoot}},
		{name: "todo, edit, park", steps: []rootStep{todoRoot, editRoot, parkRoot}},
		{name: "edit, a session's todo", steps: []rootStep{editRoot, sessionTodo}},
		{name: "park, edit, a session's todo", steps: []rootStep{parkRoot, editRoot, sessionTodo}},
		{name: "known edit, park, a session's todo", known: 1, steps: []rootStep{editRoot, parkRoot, sessionTodo}},
		{name: "close, edit, todo", steps: []rootStep{verifiedClose, editRoot, todoRoot}},
	}
	edits := append(append([]rootEdit{}, linkUnderALiveTree, unlink, linkEdits[4]), probeEdits...)
	for _, history := range histories {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			end := func(edit rootEdit, read func(*historyRig, []rootStep)) rootEnd {
				h := newHistoryRig(t, edit)
				h.verifying()
				for _, step := range history.steps[:history.known] {
					h.deliver(h.store(step))
					h.admit()
				}
				read(h, history.steps[history.known:])
				h.list(false)
				h.admit()
				h.deliver()
				h.admit()
				return h.end()
			}
			for order, read := range orders {
				want := end(renameOfAFreeRoot, read)
				say("V|free|%s|%s|%s|%+v", renameOfAFreeRoot.name, order, history.name, want)
				for _, edit := range edits {
					got := end(edit, read)
					mark := "same"
					if got.Ends != want.Ends {
						mark = "OTHER-END"
					} else if got.Failing != want.Failing {
						mark = "FAILING"
					} else if got != want {
						mark = "detail"
					}
					say("V|%s|%s|%s|%s|%+v", mark, edit.name, order, history.name, got)
				}
			}
		})
	}
}

type hookedBoard struct {
	*historyBoard
	mu    sync.Mutex
	after func()
	fired bool
}

func (b *hookedBoard) ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error) {
	children, err := b.historyBoard.ListChildren(ctx, parent)
	b.mu.Lock()
	after := b.after
	if parent == xpRoot {
		b.after = nil
	}
	b.mu.Unlock()
	if parent == xpRoot && after != nil {
		b.fired = true
		after()
	}
	return children, err
}

func TestProbeAuditAnOldDoneListingMeetsANewerTodo(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, renameOfAFreeRoot)
	board := &hookedBoard{historyBoard: h.served}
	h.w.dispatch = board
	old := h.storeAll([]rootStep{{unlabels: true}, otherClose})
	newer := func() { h.deliver(append(old, h.storeAll([]rootStep{{labels: true}, parkRoot, todoRoot})...)...) }
	board.after = newer
	h.list(false)
	if !board.fired {
		board.after = nil
		newer()
	}
	say("RACE|fired=%t|after the listing|%+v", board.fired, h.end())
	for i := range 3 {
		h.admit()
		h.list(false)
		say("RACE|fired=%t|after pass %d|%+v", board.fired, i+1, h.end())
	}
}

func (h *historyRig) standing(key string) string {
	got := readIssue(h.t, h.pool, key)
	tree := &gcRig{t: h.t, pool: h.pool, queue: h.queue}
	var slotted bool
	if err := h.pool.QueryRow(h.t.Context(), `select exists (select 1 from slots where issue = $1)`, key).Scan(&slotted); err != nil {
		h.t.Fatal(err)
	}
	var written string
	if err := h.pool.QueryRow(h.t.Context(), `select coalesce(string_agg(kind || '=' || n, ' ' order by kind), '') from (select kind, count(*) as n from outbox_written where issue = $1 group by kind) w`, key).Scan(&written); err != nil {
		h.t.Fatal(err)
	}
	return fmt.Sprintf("phase=%s status=%s dispatch=%s stopped_by=%q stop_seq=%d generation=%d cursor=%d handed=%t lingers=%t slotted=%t ends=%d written=[%s] broken=%q failing=%q",
		got.Phase, got.Status, got.DispatchStatus, got.StoppedBy, got.StopSeq, got.Generation, got.LastDispatchSeq, got.HandedOver, got.Lingers(), slotted,
		tree.sessionEnds(key, 0), written, h.broken, h.failing)
}

func (h *historyRig) move(key, status string, labeled bool, changed ...string) intake.IssueHint {
	h.board.mu.Lock()
	issue := h.board.issues[key]
	payload := map[string]any{"key": key, "title": key, "rank": "Z", "resolved_repo": gcRepo, "status": status, "changed": changed, "parent": nil}
	if issue.parent != "" {
		payload["parent"] = issue.parent
	}
	labels := []string{}
	if labeled {
		labels = append(labels, dispatch.LegionLabel)
	}
	payload["labels"] = labels
	if labeled != issue.labeled {
		payload["legion_label_change"] = map[bool]string{true: "added", false: "removed"}[labeled]
	}
	issue.status, issue.labeled = status, labeled
	h.board.mu.Unlock()
	return h.board.store(key, "issue.updated", gcPerson, payload)
}

func TestProbeAuditAWaitingRootLosesItsLabel(t *testing.T) {
	t.Parallel()
	const waiting = "LEGION-571"
	for _, listing := range []bool{false, true} {
		t.Run(fmt.Sprintf("listing=%t", listing), func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			recordOutboxWrites(t, h.pool)
			putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: waiting, Tree: waiting, Project: "LEGION", Title: waiting, Repo: gcRepo,
				DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Admitted, Status: "todo", DispatchStatus: "todo", Generation: 1, Rank: "Z", LastDispatchSeq: 1, HandedOver: true})
			h.board.put(waiting, "todo", "", true)
			h.admit()
			say("WAITG|listing=%t|before|%s", listing, h.standing(waiting))
			hint := h.move(waiting, "todo", false, "labels")
			if listing {
				h.list(false)
			} else {
				h.deliver(hint)
			}
			say("WAITG|listing=%t|after the read|%s", listing, h.standing(waiting))
			h.list(false)
			h.admit()
			if listing {
				h.deliver(hint)
			}
			h.admit()
			say("WAITG|listing=%t|after a pass and the event|%s", listing, h.standing(waiting))
			h.deliver(h.move(waiting, "todo", true, "labels"))
			h.list(false)
			h.admit()
			say("WAITG|listing=%t|after the label came back|%s", listing, h.standing(waiting))
		})
	}
}

func TestProbeAuditAMemberLosesItsLabelAndIsParked(t *testing.T) {
	t.Parallel()
	const member = "LEGION-560"
	for _, listing := range []bool{false, true} {
		t.Run(fmt.Sprintf("listing=%t", listing), func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			recordOutboxWrites(t, h.pool)
			parent := xpRoot
			putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: member, Tree: xpRoot, Parent: &parent, Project: "LEGION", Title: member, Repo: gcRepo,
				DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: "Y1", LastDispatchSeq: 1, HandedOver: true})
			gcClaim(t, h.pool, member, xpRoot)
			h.board.put(member, "in_progress", xpRoot, true)
			hints := []intake.IssueHint{h.move(member, "in_progress", false, "labels")}
			if !listing {
				h.deliver(hints...)
			}
			hints = append(hints, h.move(member, "backlog", false, "status"))
			if listing {
				h.list(false)
			} else {
				h.deliver(hints[1])
			}
			say("MEMBER|listing=%t|after the read|%s", listing, h.standing(member))
			h.list(false)
			h.admit()
			if listing {
				h.deliver(hints...)
			}
			say("MEMBER|listing=%t|after a pass|%s", listing, h.standing(member))
		})
	}
}

func TestProbeAuditALabelRemovedThenTodo(t *testing.T) {
	t.Parallel()
	for _, edit := range append([]rootEdit{renameOfAFreeRoot, linkUnderALiveTree, {name: "a rename of a linked root", field: "title", before: liveParent, after: liveParent}}, probeEdits...) {
		for order := range readOrders {
			for _, late := range []bool{false, true} {
				h := newHistoryRig(t, edit)
				h.deliver(h.store(editRoot))
				h.admit()
				hints := h.storeAll([]rootStep{{unlabels: true}, todoRoot})
				switch order {
				case "in order":
					h.deliver(hints...)
				case "late, after a listing":
					h.list(false)
				case "late, after a restart":
					h.restart()
				default:
					continue
				}
				h.list(false)
				h.admit()
				if late {
					h.deliver(hints...)
					h.admit()
				}
				say("LABELTODO|%s|%s|events later=%t|%+v", edit.name, order, late, h.end())
			}
		}
	}
}

func TestProbeAuditAnUnlinkOfARunningChildFreesItsParent(t *testing.T) {
	t.Parallel()
	for _, running := range []bool{false, true} {
		t.Run(fmt.Sprintf("running=%t", running), func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, unlink)
			for _, step := range []rootStep{parkRoot, todoRoot} {
				h.deliver(h.store(step))
				h.admit()
			}
			if running {
				h.deliver(h.store(rootStep{status: "in_progress", session: dispatch.DaemonSession(xpRoot)}))
				h.list(false)
				h.admit()
			}
			parent := func() record.Issue { return *readIssue(t, h.pool, liveParent) }
			say("UNLINK|running=%t|before|parent %s, child %+v", running, parent().Phase, h.end())
			h.deliver(h.store(editRoot))
			for i := range 3 {
				h.list(false)
				h.admit()
				say("UNLINK|running=%t|pass %d|parent %s, child %s", running, i+1, parent().Phase, h.end().Status)
			}
		})
	}
}

func TestProbeAuditABoundRootWithNoVerifiedCloseStarts(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{true, false} {
		for _, bound := range []bool{false, true} {
			r := newXPRig(t, xpShape{})
			if closed {
				r.exec(`update issues set closed_on_checks_at = now() where key = $1`, xpRoot)
			}
			r.stop(r.notice(), false)
			serving := r.issue().Generation
			r.read(r.todo())
			r.board.issues[xpRoot].taskParent = bound
			say("GATE|an earlier verified close=%t|bound after the todo=%t|start=%v", closed, bound, r.startReadmittedArchitect(serving))
			stop := r.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": xpStopped, "by_seq": xpBySeq + 6, "cause": "backlog"})
			say("GATE|an earlier verified close=%t|bound after the todo=%t|with an unread stop at %d|start=%v", closed, bound, stop.Revision, r.startReadmittedArchitect(serving))
		}
	}
}

var _ = store.Transact
var _ pgx.Tx
var _ = pg.InClass
