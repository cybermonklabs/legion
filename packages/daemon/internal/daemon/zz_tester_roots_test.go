package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const rootsChild = "LEGION-543"

type stepBoard struct {
	*historyBoard
	mu             sync.Mutex
	armed          bool
	reads          int
	fails          func(n int, name string) bool
	after          func(n int, name string)
	omit           map[int64]bool
	hit            string
	refuses, loses int
	status         int
}

func (b *stepBoard) enter(name string) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.armed {
		return 0, nil
	}
	b.reads++
	if b.fails != nil && b.fails(b.reads, name) {
		b.hit = name
		return b.reads, &dispatch.Error{Status: cmp.Or(b.status, http.StatusServiceUnavailable), Message: "the board refuses " + name}
	}
	return b.reads, nil
}

func (b *stepBoard) leave(n int, name string) {
	b.mu.Lock()
	then := b.after
	b.mu.Unlock()
	if n > 0 && then != nil {
		then(n, name)
	}
}

func (b *stepBoard) arm(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed = on
}

func stepRead[T any](b *stepBoard, name string, read func() (T, error)) (T, error) {
	n, err := b.enter(name)
	if err != nil {
		var none T
		return none, err
	}
	got, err := read()
	b.leave(n, name)
	return got, err
}

func (b *stepBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	return stepRead(b, "WorkflowSnapshot "+key, func() (dispatch.WorkflowSnapshot, error) { return b.historyBoard.WorkflowSnapshot(ctx, key) })
}

func (b *stepBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	return stepRead(b, fmt.Sprintf("EventsPage %s after %d", key, after), func() (dispatch.EventPage, error) {
		page, err := b.historyBoard.EventsPage(ctx, key, after)
		b.mu.Lock()
		omit := maps.Clone(b.omit)
		b.mu.Unlock()
		if err == nil && len(omit) > 0 {
			page.Events = slices.DeleteFunc(slices.Clone(page.Events), func(raw json.RawMessage) bool {
				var event struct {
					Seq int64 `json:"seq"`
				}
				return json.Unmarshal(raw, &event) == nil && omit[event.Seq]
			})
		}
		return page, err
	})
}

func (b *stepBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	return stepRead(b, "IssueRow "+key, func() (dispatch.Issue, error) { return b.historyBoard.IssueRow(ctx, key) })
}

func (b *stepBoard) ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error) {
	return stepRead(b, "ListChildren "+parent, func() ([]dispatch.IssueSummary, error) { return b.historyBoard.ListChildren(ctx, parent) })
}

func (b *stepBoard) ListIssues(ctx context.Context, project string, statuses []string) ([]dispatch.IssueSummary, error) {
	return stepRead(b, "ListIssues", func() ([]dispatch.IssueSummary, error) { return b.historyBoard.ListIssues(ctx, project, statuses) })
}

func (b *stepBoard) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	n, err := b.enter("IssueEvent " + key)
	if err != nil {
		return nil, false, err
	}
	raw, found, err := b.historyBoard.IssueEvent(ctx, key, id)
	b.leave(n, "IssueEvent "+key)
	return raw, found, err
}

func (b *stepBoard) CloseTaskRelease(ctx context.Context, issue, task string, asked dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	b.mu.Lock()
	refuse := b.refuses > 0
	if refuse {
		b.refuses--
	}
	lose := !refuse && b.loses > 0
	if lose {
		b.loses--
	}
	b.mu.Unlock()
	if refuse {
		return dispatch.TaskRelease{}, &dispatch.Error{Status: http.StatusServiceUnavailable, Message: "the board refuses the release"}
	}
	if len(b.tasks) == 1 && b.tasks[0].ClosedAt != nil && asked.Attempt == b.tasks[0].Attempt {
		return dispatch.TaskRelease{Task: task, ReleaseID: b.tasks[0].ReleaseID, ClosedAt: b.tasks[0].ClosedAt}, nil
	}
	closed, err := b.historyBoard.CloseTaskRelease(ctx, issue, task, asked)
	if err == nil && lose {
		return dispatch.TaskRelease{}, &dispatch.Error{Status: http.StatusBadGateway, Message: "the answer to the release was lost"}
	}
	return closed, err
}

type stepRig struct {
	*historyRig
	b *stepBoard
}

func newStepRig(t *testing.T, edit rootEdit) *stepRig {
	t.Helper()
	h := newHistoryRig(t, edit)
	b := &stepBoard{historyBoard: h.served}
	h.w.dispatch, h.queue.client = b, b
	return &stepRig{historyRig: h, b: b}
}

func (r *stepRig) knows(steps ...rootStep) {
	r.t.Helper()
	for _, step := range steps {
		r.deliver(r.store(step))
		r.admit()
	}
}

func (r *stepRig) starts() int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
		xpRoot).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

func (r *stepRig) again() {
	r.t.Helper()
	apply := r.queue.apply
	queue, err := testerQueue(newTaskIssueQueue, r.w, r.b)
	if err != nil {
		r.t.Fatal(err)
	}
	queue.life, queue.lifecycleHandlers, queue.apply = r.w.life, r.w.handlers, apply
	r.w.taskIssues, r.queue = queue, queue
	r.list(true)
	if r.labeled && (r.status == "todo" || r.status == "in_progress") {
		r.deliver(intake.IssueHint{Issue: xpRoot, Revision: r.board.revision(xpRoot), Reload: true})
	}
}

func (r *stepRig) read(order string, hints []intake.IssueHint) {
	r.t.Helper()
	switch order {
	case "late":
	case "newest first":
		hints = slices.Clone(hints)
		slices.Reverse(hints)
	case "after a listing":
		r.list(false)
	case "after a restart":
		r.again()
	case "a listing alone":
		r.list(false)
		r.admit()
		r.list(false)
		return
	default:
		r.t.Fatalf("no order %q", order)
	}
	r.deliver(hints...)
}

func (r *stepRig) finish() rootEnd {
	r.t.Helper()
	var last rootEnd
	starts, same := -1, 0
	for round := 1; round <= 8; round++ {
		r.broken = nil
		r.list(false)
		r.admit()
		r.deliver()
		r.admit()
		got := r.end()
		if got == last && starts == r.starts() {
			if same++; same == 2 {
				return got
			}
		} else {
			same = 0
		}
		last, starts = got, r.starts()
	}
	last.Failing = strings.TrimSpace(last.Failing + " it did not settle in 8 rounds")
	return last
}

func (r *stepRig) custom(kind string, actor dispatch.Actor, status string, changed []string, extra map[string]any) intake.IssueHint {
	r.t.Helper()
	payload := map[string]any{"key": xpRoot, "title": xpRoot, "rank": "Y", "resolved_repo": gcRepo, "labels": []string{dispatch.LegionLabel},
		"status": status, "changed": changed, "parent": nil}
	if r.parent != "" {
		payload["parent"] = r.parent
	}
	maps.Copy(payload, extra)
	r.status = status
	r.board.setStatus(xpRoot, status)
	hint := r.board.store(xpRoot, kind, actor, payload)
	hint.ParentChanged = slices.Contains(changed, "parent")
	hint.Lifecycle = kind == "issue.updated" && slices.Contains(changed, "status") && (status == "backlog" || status == "todo")
	return hint
}

func (r *stepRig) resumed(when string, todo int64, generation uint64) {
	r.t.Helper()
	settled := r.finish()
	got := r.issue()
	if settled.Failing != "" || got.Tree != xpRoot || got.Generation != generation || got.ReadmittedSeq != todo || got.StoppedBy != "" || got.StopSeq != 0 ||
		intake.ParentKey(got.Parent) != r.parent || !record.InWorkflow(got) || !r.slotted() || r.starts() != 1 || got.LastDispatchSeq < todo {
		r.t.Errorf("T8526|%s|the root is not running once from the todo at %d under %q: tree %s generation %d readmitted %d stopped %q at %d parent %q phase %s status %s/%s cursor %d slot %t starts %d",
			when, todo, r.parent, got.Tree, got.Generation, got.ReadmittedSeq, got.StoppedBy, got.StopSeq, intake.ParentKey(got.Parent), got.Phase, got.Status,
			got.DispatchStatus, got.LastDispatchSeq, r.slotted(), r.starts())
	}
}

func (r *stepRig) stoppedAt(when string, stop int64, generation uint64) {
	r.t.Helper()
	settled := r.finish()
	got := r.issue()
	if settled.Failing != "" || got.Tree != xpRoot || got.Generation != generation || got.StoppedBy != xpRoot || got.StopSeq < stop || record.InWorkflow(got) || r.slotted() || r.starts() != 0 {
		r.t.Errorf("T8526|%s|the root is not stopped at %d with no start: tree %s generation %d readmitted %d stopped %q at %d parent %q phase %s status %s/%s cursor %d slot %t starts %d",
			when, stop, got.Tree, got.Generation, got.ReadmittedSeq, got.StoppedBy, got.StopSeq, intake.ParentKey(got.Parent), got.Phase, got.Status,
			got.DispatchStatus, got.LastDispatchSeq, r.slotted(), r.starts())
	}
}

func (r *stepRig) note(when string) {
	r.t.Helper()
	got := r.issue()
	r.t.Logf("T8526|NOTE|%s|generation %d readmitted %d stopped %q at %d parent %q phase %s cursor %d slot %t starts %d", when, got.Generation, got.ReadmittedSeq,
		got.StoppedBy, got.StopSeq, intake.ParentKey(got.Parent), got.Phase, got.LastDispatchSeq, r.slotted(), r.starts())
}

func (r *stepRig) seen(hints ...intake.IssueHint) {
	r.t.Helper()
	reversed := slices.Clone(hints)
	slices.Reverse(reversed)
	r.deliver(reversed...)
	r.list(false)
	r.again()
	r.list(false)
	if len(r.broken) != 0 || len(r.failing) != 0 {
		r.t.Errorf("T8526|a second pass failed: %q %q", r.broken, r.failing)
	}
}

func TestT8526APersonsTodoStartsTheLinkedRootOnceFromItsOwnPlace(t *testing.T) {
	t.Parallel()
	for _, x := range []string{liveParent, idleParent} {
		y := idleParent
		if x == idleParent {
			y = liveParent
		}
		unlinks := rootEdit{field: "parent", before: x}
		moves := rootEdit{field: "parent", before: x, after: y}
		renames := rootEdit{field: "title", before: x, after: x}
		for _, tc := range []struct {
			id        string
			edit      rootEdit
			todoFirst bool
			schedule  string
		}{
			{"P1", unlinks, true, "in order"}, {"P2", unlinks, true, "newest first"}, {"P3", unlinks, true, "a listing alone"}, {"P4", unlinks, true, "the later alone, then a restart"},
			{"P5", unlinks, false, "in order"}, {"P6", unlinks, false, "newest first"}, {"P7", unlinks, false, "a listing alone"}, {"P8", unlinks, false, "a listing, then a restart"},
			{"F1", renameOfAFreeRoot, true, "in order"}, {"F2", renameOfAFreeRoot, true, "newest first"}, {"F3", renameOfAFreeRoot, true, "a listing alone"},
			{"F4", renameOfAFreeRoot, true, "the later alone, then a restart"}, {"F5", renameOfAFreeRoot, false, "in order"}, {"F6", renameOfAFreeRoot, false, "newest first"},
			{"F7", renameOfAFreeRoot, false, "a listing alone"}, {"F8", renameOfAFreeRoot, false, "a listing, then a restart"},
			{"L1", rootEdit{field: "parent", after: x}, true, "a listing alone"}, {"L2", rootEdit{field: "parent", after: x}, false, "a listing alone"},
			{"L3", rootEdit{field: "parent", after: x}, false, "a listing, then a restart"},
			{"P9", moves, true, "newest first"}, {"P10", moves, false, "newest first"}, {"P11", renames, true, "newest first"}, {"P12", renames, true, "a listing alone"},
		} {
			t.Run(tc.id+" under "+x, func(t *testing.T) {
				t.Parallel()
				r := newStepRig(t, tc.edit)
				r.knows(parkRoot)
				r.stoppedAt(tc.id+" premise", 2, 1)
				steps, todo := []rootStep{todoRoot, editRoot}, int64(3)
				if !tc.todoFirst {
					steps, todo = []rootStep{editRoot, todoRoot}, 4
				}
				var hints []intake.IssueHint
				if tc.schedule == "in order" {
					first := r.store(steps[0])
					r.deliver(first)
					if tc.todoFirst {
						r.resumed(tc.id+" before the edit", 3, 2)
					}
					second := r.store(steps[1])
					r.deliver(second)
					hints = []intake.IssueHint{first, second}
				} else {
					hints = r.storeAll(steps)
				}
				switch tc.schedule {
				case "newest first":
					r.deliver(hints[1])
					r.note(tc.id + " after the later event alone")
					if got := r.issue(); got.StoppedBy != "" && r.starts() != 0 {
						t.Errorf("T8526|%s|a held root has a start: %+v", tc.id, got)
					}
					r.deliver(hints[0])
				case "a listing alone":
					r.list(false)
				case "the later alone, then a restart":
					r.deliver(hints[1])
					r.note(tc.id + " after the later event alone")
					r.again()
					r.list(false)
				case "a listing, then a restart":
					ready := make(chan struct{})
					r.queue.ready = ready
					rows, err := r.board.ListIssues(t.Context(), "LEGION", nil)
					if err != nil {
						t.Fatal(err)
					}
					if err := r.w.reconcileTaskAdmission(t.Context(), rows, false); err != nil {
						t.Fatal(err)
					}
					r.again()
				}
				r.resumed(tc.id, todo, 2)
				r.seen(hints...)
				r.resumed(tc.id+" after every event a second time", todo, 2)
			})
		}
	}
}

func (r *stepRig) laterParkAndTodo(id string, generation uint64) {
	r.t.Helper()
	hints := r.storeAll([]rootStep{parkRoot, todoRoot})
	r.deliver(hints...)
	r.resumed(id+" after a later park and todo", hints[1].Revision, generation)
	r.seen(hints...)
	r.resumed(id+" after a later park and todo a second time", hints[1].Revision, generation)
}

func TestT8526ARootTakesNoOtherAuthorityForAPersonsTodo(t *testing.T) {
	t.Parallel()
	for _, x := range []string{liveParent, idleParent, ""} {
		still := rootEdit{field: "title", before: x, after: x}
		for _, tc := range []struct {
			id    string
			first func(*stepRig) intake.IssueHint
		}{
			{"B5", func(r *stepRig) intake.IssueHint { return r.store(rootStep{status: "todo", session: "ses_other"}) }},
			{"B6", func(r *stepRig) intake.IssueHint {
				return r.custom("issue.updated", dispatch.Actor{Kind: "session", ID: "ses-controller"}, "todo", []string{"status"}, map[string]any{"status_role": "controller"})
			}},
			{"B7", func(r *stepRig) intake.IssueHint {
				return r.custom("issue.updated", gcPerson, "todo", []string{"title"}, nil)
			}},
			{"B11", func(r *stepRig) intake.IssueHint {
				return r.store(rootStep{status: "todo", session: dispatch.DaemonSession(xpRoot)})
			}},
		} {
			for _, order := range []string{"late", "after a listing", "after a restart", "a listing alone"} {
				t.Run(tc.id+" under "+x+" "+order, func(t *testing.T) {
					t.Parallel()
					r := newStepRig(t, still)
					r.knows(parkRoot)
					r.read(order, []intake.IssueHint{tc.first(r)})
					r.stoppedAt(tc.id+" "+order+" under "+x, 2, 1)
					r.laterParkAndTodo(tc.id+" "+order+" under "+x, 2)
				})
			}
		}
	}
}

func TestT8526AHistoryThatCannotBeReadLosesNothing(t *testing.T) {
	t.Parallel()
	retracts := func(r *stepRig, failed int64) intake.IssueHint {
		return r.board.store(xpRoot, "result.retracted", gcPerson, map[string]any{"issue": xpRoot, "check_issue": xpRoot,
			"result_id": fmt.Sprintf("3ab0fc1f-926a-4b93-a902-%012d", failed), "check_block_id": "default-doc", "verdict": "fail",
			"commit_sha": "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"})
	}
	for _, x := range []string{liveParent, idleParent, ""} {
		y := idleParent
		if x == idleParent {
			y = liveParent
		}
		unlinks, moves := rootEdit{field: "parent", before: x}, rootEdit{field: "parent", before: x, after: y}
		if x == "" {
			unlinks = renameOfAFreeRoot
		}
		for name, breaks := range map[string]func(*stepRig){
			"no page of the log": func(r *stepRig) {
				r.b.fails = func(_ int, name string) bool { return strings.HasPrefix(name, "EventsPage "+xpRoot) }
			},
			"no page and no event": func(r *stepRig) {
				r.b.fails = func(_ int, name string) bool {
					return strings.HasPrefix(name, "EventsPage "+xpRoot) || strings.HasPrefix(name, "IssueEvent "+xpRoot)
				}
			},
			"one event is missing": func(r *stepRig) { r.b.omit = map[int64]bool{3: true} },
			"no snapshot": func(r *stepRig) {
				r.b.fails = func(_ int, name string) bool { return name == "WorkflowSnapshot "+xpRoot }
			},
			"no answer at all": func(r *stepRig) { r.b.fails = func(int, string) bool { return true } },
		} {
			for _, first := range []string{"late", "newest first", "after a listing", "after a restart", "a listing alone"} {
				broken := func(r *stepRig, id string, hints []intake.IssueHint) {
					t := r.t
					t.Helper()
					breaks(r)
					r.b.arm(true)
					r.read(first, hints)
					r.b.arm(false)
					r.b.mu.Lock()
					r.b.fails, r.b.omit = nil, nil
					r.b.mu.Unlock()
					r.note(id + ", " + name + ", " + first)
				}
				t.Run(fmt.Sprintf("B1 under %s, %s, %s", x, name, first), func(t *testing.T) {
					t.Parallel()
					r := newStepRig(t, unlinks)
					hints := r.storeAll([]rootStep{verifiedClose, parkRoot, editRoot})
					id := "B1, " + name + ", " + first
					broken(r, id, hints)
					if r.starts() != 0 {
						t.Errorf("T8526|%s|a start with no todo", id)
					}
					r.deliver(hints...)
					r.list(false)
					r.stoppedAt(id, 3, 1)
					todo := r.store(todoRoot)
					r.deliver(todo)
					r.resumed(id+", then a todo", todo.Revision, 2)
				})
				for id, edit := range map[string]rootEdit{"B2": unlinks, "B3": moves} {
					t.Run(fmt.Sprintf("%s under %s, %s, %s", id, x, name, first), func(t *testing.T) {
						t.Parallel()
						r := newStepRig(t, edit)
						hints := r.storeAll([]rootStep{verifiedClose, failedCheck, failedCheck})
						hints = append(hints, retracts(r, hints[2].Revision-1))
						hints = append(hints, r.storeAll([]rootStep{parkRoot, editRoot, todoRoot})...)
						id := id + ", " + name + ", " + first
						broken(r, id, hints)
						if r.starts() > 1 {
							t.Errorf("T8526|%s|%d starts", id, r.starts())
						}
						r.deliver(hints...)
						r.list(false)
						r.resumed(id, hints[6].Revision, 2)
						if kept := r.end().Kept; kept != 1 {
							t.Errorf("T8526|%s|%d failures are kept, want the one that was not retracted", id, kept)
						}
						r.seen(hints...)
						r.resumed(id+", a second time", hints[6].Revision, 2)
					})
				}
				t.Run(fmt.Sprintf("B4 under %s, %s, %s", x, name, first), func(t *testing.T) {
					t.Parallel()
					r := newStepRig(t, unlinks)
					r.knows(parkRoot)
					hints := r.storeAll([]rootStep{todoRoot, editRoot})
					id := "B4, " + name + ", " + first
					broken(r, id, hints)
					r.deliver(hints...)
					r.list(false)
					r.resumed(id, 3, 2)
					r.seen(hints...)
					r.resumed(id+", a second time", 3, 2)
				})
			}
		}
	}
}

func TestT8526ALaterParkOrTheDaemonsOwnTodoOfALinkedRoot(t *testing.T) {
	t.Parallel()
	for _, x := range []string{liveParent, idleParent} {
		unlinks := rootEdit{field: "parent", before: x}
		for _, order := range []string{"late", "newest first", "after a listing", "after a restart", "a listing alone"} {
			t.Run("B8 under "+x+" "+order, func(t *testing.T) {
				t.Parallel()
				r := newStepRig(t, unlinks)
				hints := r.storeAll([]rootStep{todoRoot, parkRoot, editRoot})
				r.read(order, hints)
				r.stoppedAt("B8 "+order, 3, 1)
				r.seen(hints...)
				r.stoppedAt("B8 "+order+" a second time", 3, 1)
				todo := r.store(todoRoot)
				r.deliver(todo)
				r.resumed("B8 "+order+", then a todo", 5, 2)
			})
			t.Run("B9 and B10 under "+x+" "+order, func(t *testing.T) {
				t.Parallel()
				r := newStepRig(t, unlinks)
				r.knows(parkRoot)
				hints := r.storeAll([]rootStep{askedTodo, editRoot})
				r.read(order, hints)
				r.resumed("B9 "+order, 3, 2)
				r.seen(hints...)
				r.resumed("B9 "+order+" a second time", 3, 2)
				var askers int
				if err := r.pool.QueryRow(t.Context(), `select count(*) from own_write_askers where issue = $1 and status = 'todo' and landed_seq = 0`, xpRoot).Scan(&askers); err != nil {
					t.Fatal(err)
				}
				if askers != 0 {
					t.Errorf("T8526|B9 %s|%d of the person's requests are still open", order, askers)
				}
			})
		}
	}
}

var stepLink = rootEdit{name: "a link", field: "parent", after: liveParent}
var stepUnlink = rootEdit{name: "an unlink", field: "parent", before: liveParent}
var stepMove = rootEdit{name: "a move", field: "parent", before: liveParent, after: idleParent}

func TestT8526OneFailedReadChangesNoEnd(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"edit, park", "park, edit", "edit and park in one event", "park, edit, todo", "known park, todo, edit", "known park, edit, todo",
		"label removed, edit", "close, edit, todo", "close, failed check, edit, todo", "close, park, edit, todo", "a waiting root, edit, park",
		"known park, the todo a person asked the daemon for, edit"} {
		at := slices.IndexFunc(rootHistories, func(h rootHistory) bool { return h.name == name })
		if at < 0 {
			t.Fatalf("no history %q", name)
		}
		history := rootHistories[at]
		for _, edit := range []rootEdit{stepLink, stepUnlink, renameOfAFreeRoot} {
			for _, order := range []string{"late", "newest first", "after a listing", "after a restart"} {
				t.Run(name+"/"+edit.name+"/"+order, func(t *testing.T) {
					t.Parallel()
					run := func(t *testing.T, fails func(int, string) bool) (rootEnd, int, string) {
						r := newStepRig(t, edit)
						for _, step := range history.steps[:history.known] {
							r.deliver(r.store(step))
							if !history.waits {
								r.admit()
							}
						}
						hints := r.storeAll(history.steps[history.known:])
						r.b.fails = fails
						r.b.arm(true)
						r.read(order, hints)
						r.admit()
						r.b.arm(false)
						return r.finish(), r.b.reads, r.b.hit
					}
					want, reads, _ := run(t, nil)
					t.Logf("T8526|READS|%s|%s|%s|%d", name, edit.name, order, reads)
					if want.Ends != history.ends || want.Kept != history.kept || want.Failing != "" {
						t.Errorf("T8526|READ|%s|%s|%s|0|none|the end with no failure is %+v", name, edit.name, order, want)
					}
					for n := 0; n <= reads; n++ {
						t.Run(fmt.Sprint(n), func(t *testing.T) {
							got, _, hit := run(t, func(k int, _ string) bool { return k == n || n == 0 })
							if n > 0 && hit == "" {
								t.Skip("the read did not happen this time")
							}
							place := got.StopSeq
							got.StopSeq, got.Cursor = want.StopSeq, want.Cursor
							if got != want {
								t.Errorf("T8526|READ|%s|%s|%s|%d|%s|stop at %d|got %+v|want %+v", name, edit.name, order, n, hit, place, got, want)
							}
						})
					}
				})
			}
		}
	}
}

func TestT8526ASecondPersonActsWhileTheFirstChangeIsRead(t *testing.T) {
	t.Parallel()
	second := dispatch.Actor{Kind: "user", ID: "second"}
	for _, tc := range []struct {
		name         string
		known, first []rootStep
		then         rootStep
		ends         string
	}{
		{"a todo, meanwhile an edit", []rootStep{parkRoot}, []rootStep{todoRoot}, editRoot, "runs"},
		{"an edit, meanwhile a todo", []rootStep{parkRoot}, []rootStep{editRoot}, todoRoot, "runs"},
		{"a todo, meanwhile a park", []rootStep{parkRoot}, []rootStep{todoRoot}, parkRoot, "stopped"},
		{"a todo and an edit, meanwhile a park", []rootStep{parkRoot}, []rootStep{todoRoot, editRoot}, parkRoot, "stopped"},
		{"an edit and a todo, meanwhile a park", []rootStep{parkRoot}, []rootStep{editRoot, todoRoot}, parkRoot, "stopped"},
		{"a park, meanwhile an edit", nil, []rootStep{parkRoot}, editRoot, "stopped"},
		{"a park and an edit, meanwhile a todo", nil, []rootStep{parkRoot, editRoot}, todoRoot, "runs"},
		{"an edit, meanwhile a park", nil, []rootStep{editRoot}, parkRoot, "stopped"},
		{"an edit with a park, meanwhile a todo", nil, []rootStep{parkRoot.withEdit()}, todoRoot, "runs"},
		{"an edit of a closed root, meanwhile a todo", []rootStep{verifiedClose}, []rootStep{editRoot}, todoRoot, "runs"},
		{"a todo of a closed root, meanwhile an edit", []rootStep{verifiedClose}, []rootStep{todoRoot}, editRoot, "runs"},
		{"a close and an edit, meanwhile a todo", nil, []rootStep{verifiedClose, editRoot}, todoRoot, "runs"},
		{"a todo of a closed root, meanwhile a park with an edit", []rootStep{verifiedClose}, []rootStep{todoRoot}, parkRoot.withEdit(), "stopped"},
		{"a todo and an edit, meanwhile the label is removed", []rootStep{parkRoot}, []rootStep{todoRoot, editRoot}, rootStep{unlabels: true}, "stopped"},
	} {
		for _, edit := range []rootEdit{stepLink, stepUnlink, stepMove, renameOfAFreeRoot} {
			for _, heard := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/heard %t", tc.name, edit.name, heard), func(t *testing.T) {
					t.Parallel()
					for n := 0; ; n++ {
						more := false
						t.Run(fmt.Sprint(n), func(t *testing.T) {
							r := newStepRig(t, edit)
							r.knows(tc.known...)
							var late []intake.IssueHint
							where := "before every read"
							act := func() {
								hint := r.store(tc.then)
								r.board.mu.Lock()
								at := gcEventKey{issue: xpRoot, id: hint.Event}
								r.board.events[at] = json.RawMessage(strings.Replace(string(r.board.events[at]), `"id":"`+gcPerson.ID+`"`, `"id":"`+second.ID+`"`, 1))
								r.board.mu.Unlock()
								late = append(late, hint)
							}
							hints := r.storeAll(tc.first)
							if n == 0 {
								act()
							}
							r.b.after = func(k int, name string) {
								if k == n && len(late) == 0 {
									where = name
									act()
								}
							}
							r.b.arm(true)
							r.deliver(hints...)
							r.list(false)
							r.admit()
							r.b.arm(false)
							more = len(late) > 0
							if !more {
								return
							}
							if heard {
								r.deliver(late...)
							} else {
								r.list(false)
								r.admit()
							}
							got := r.finish()
							issue := r.issue()
							todos := 0
							for _, step := range append(slices.Clone(tc.first), tc.then) {
								if step.status == "todo" {
									todos++
								}
							}
							bad := got.Ends != tc.ends || intake.ParentKey(issue.Parent) != r.parent && got.Ends == "runs" || got.Failing != "" || r.starts() > todos ||
								got.Ends == "runs" && r.starts() != 1 || got.Ends == "stopped" && issue.StoppedBy != xpRoot
							if got.Ends == "runs" && got.ClosedOnChecks {
								if err := r.startReadmittedArchitect(issue.Generation - 1); err != nil {
									bad, got.Failing = true, err.Error()
								}
							}
							if bad {
								t.Errorf("T8526|MEET|%s|%s|heard %t|%d|%s|want %s under %q|starts %d parent %q|%+v", tc.name, edit.name, heard, n, where, tc.ends, r.parent,
									r.starts(), intake.ParentKey(issue.Parent), got)
							}
						})
						if !more {
							t.Logf("T8526|MEETS|%s|%s|heard %t|%d moments", tc.name, edit.name, heard, n)
							return
						}
					}
				})
			}
		}
	}
}

func TestT8526EveryDeliveryAListingAndAnAdmissionAtOnce(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"edit, park", "park, edit", "park, edit, todo", "park, todo, edit", "known park, todo, edit", "known park, edit, todo", "park, todo, park, edit",
		"park, todo, park, edit, todo", "close, edit, todo", "close, todo, edit", "close, failed check, edit, todo", "close, park, edit, todo",
		"known park, the todo a person asked the daemon for, edit, park"} {
		at := slices.IndexFunc(rootHistories, func(h rootHistory) bool { return h.name == name })
		history := rootHistories[at]
		for _, edit := range []rootEdit{stepLink, stepUnlink, renameOfAFreeRoot} {
			for n := range 5 {
				t.Run(fmt.Sprintf("%s/%s/%d", name, edit.name, n), func(t *testing.T) {
					t.Parallel()
					r := newStepRig(t, edit)
					for _, step := range history.steps[:history.known] {
						r.deliver(r.store(step))
						r.admit()
					}
					hints := r.storeAll(history.steps[history.known:])
					rows, err := r.board.ListIssues(t.Context(), "LEGION", nil)
					if err != nil {
						t.Fatal(err)
					}
					var all sync.WaitGroup
					var left sync.Mutex
					for i, hint := range hints {
						all.Go(func() {
							time.Sleep(time.Duration((i*7+n*3)%5) * time.Millisecond)
							for range 40 {
								done := make(chan error, 1)
								if r.queue.offer(t.Context(), hint, func(err error) { done <- err }) && <-done == nil {
									return
								}
								time.Sleep(5 * time.Millisecond)
							}
							left.Lock()
							defer left.Unlock()
							r.owed = append(r.owed, hint)
						})
					}
					all.Go(func() {
						for range 3 {
							_ = r.w.reconcileTaskAdmission(t.Context(), rows, false)
							time.Sleep(2 * time.Millisecond)
						}
					})
					all.Go(func() {
						for i := range 3 {
							_, _ = r.w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("burst-%d", i), intake.OwedPass{Since: time.Now()})
							time.Sleep(3 * time.Millisecond)
						}
					})
					all.Wait()
					r.settle()
					got := r.finish()
					issue := r.issue()
					if got.Ends != history.ends || got.Failing != "" || got.Kept != history.kept || got.Ends == "runs" && (intake.ParentKey(issue.Parent) != r.parent || r.starts() < 1) {
						t.Errorf("T8526|BURST|%s|%s|%d|want %s under %q with %d kept|starts %d parent %q|%+v", name, edit.name, n, history.ends, r.parent, history.kept,
							r.starts(), intake.ParentKey(issue.Parent), got)
					}
				})
			}
		}
	}
}

func TestT8526AFailedReleaseIsWrittenAgainOnceForALinkedRoot(t *testing.T) {
	t.Parallel()
	for _, edit := range []rootEdit{stepLink, stepUnlink, stepMove, renameOfAFreeRoot} {
		for _, order := range []string{"late", "newest first", "after a listing", "after a restart", "a listing alone"} {
			for name, fault := range map[string][2]int{"refused once": {1, 0}, "refused three times": {3, 0}, "the answer is lost": {0, 1}, "no fault": {}} {
				t.Run(edit.name+"/"+order+"/"+name, func(t *testing.T) {
					t.Parallel()
					r := newStepRig(t, edit)
					r.openAttempt()
					r.b.refuses, r.b.loses = fault[0], fault[1]
					hints := r.storeAll([]rootStep{parkRoot, editRoot, todoRoot})
					r.read(order, hints)
					got := r.finish()
					for range 3 {
						if r.served.closes > 0 && got.Ends == "runs" {
							break
						}
						got = r.finish()
					}
					if r.served.closes != 1 || got.Ends != "runs" || got.Failing != "" || got.ReadmittedSeq != hints[2].Revision || got.Generation != 2 || r.starts() != 1 {
						t.Errorf("T8526|WRITE|%s|%s|%s|released %d times, starts %d|%+v", edit.name, order, name, r.served.closes, r.starts(), got)
					}
				})
			}
		}
	}
}

func (r *stepRig) withChild() {
	r.t.Helper()
	parent := xpRoot
	putOutboxIssue(r.t, r.pool, record.NewStore(), record.Issue{Key: rootsChild, Tree: xpRoot, Parent: &parent, Project: "LEGION", Title: rootsChild, Repo: gcRepo,
		DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "Z", LastDispatchSeq: 1})
	gcClaim(r.t, r.pool, rootsChild, xpRoot)
	r.board.put(rootsChild, "in_progress", xpRoot, false)
	r.board.mu.Lock()
	r.board.issues[rootsChild].taskParent = true
	r.board.mu.Unlock()
}

func TestT8526ARunningChildFollowsALinkedRootAsItFollowsAFreeOne(t *testing.T) {
	t.Parallel()
	for _, history := range []struct {
		name  string
		steps []rootStep
		stops bool
	}{
		{"edit", []rootStep{editRoot}, false},
		{"edit, park", []rootStep{editRoot, parkRoot}, true},
		{"park, edit", []rootStep{parkRoot, editRoot}, true},
		{"edit and park in one event", []rootStep{parkRoot.withEdit()}, true},
		{"park, todo, edit", []rootStep{parkRoot, todoRoot, editRoot}, true},
		{"park, edit, todo", []rootStep{parkRoot, editRoot, todoRoot}, true},
		{"label removed, edit", []rootStep{{unlabels: true}, editRoot}, true},
	} {
		for _, edit := range []rootEdit{renameOfAFreeRoot, stepLink, stepUnlink, stepMove} {
			for _, order := range []string{"in order", "late", "newest first", "after a listing", "after a restart", "a listing alone"} {
				t.Run(history.name+"/"+edit.name+"/"+order, func(t *testing.T) {
					t.Parallel()
					r := newStepRig(t, edit)
					r.withChild()
					var own, notices []intake.IssueHint
					for _, step := range history.steps {
						hint := r.store(step)
						own = append(own, hint)
						if step.status == "backlog" {
							notices = append(notices, r.board.store(rootsChild, intake.StopReachedEventType, gcPerson, map[string]any{"by": xpRoot, "by_seq": hint.Revision, "cause": "backlog"}))
						}
						if order == "in order" {
							r.deliver(hint)
							if step.status == "backlog" {
								r.deliver(notices[len(notices)-1])
							}
						}
					}
					if order != "in order" {
						r.read(order, own)
						if order != "a listing alone" {
							r.deliver(notices...)
						}
					}
					root := r.finish()
					root.Cursor = 0
					child := readIssue(t, r.pool, rootsChild)
					releases := len(releasesOf(t, r.pool, rootsChild, claim.RoleImplementer))
					line := fmt.Sprintf("tree %s generation %d phase %s status %s stopped %q at %d in the workflow %t releases %d", child.Tree, child.Generation, child.Phase, child.Status,
						child.StoppedBy, child.StopSeq, record.InWorkflow(*child), releases)
					t.Logf("T8526|KID|%s|%s|%s|%s|%+v", history.name, edit.name, order, line, root)
					stopped := child.StoppedBy != "" && !record.InWorkflow(*child) && releases == 1
					runs := child.StoppedBy == "" && record.InWorkflow(*child) && releases == 0
					if history.stops && !stopped || !history.stops && !runs || child.Tree != xpRoot {
						t.Errorf("T8526|KIDBAD|%s|%s|%s|stops %t|%s", history.name, edit.name, order, history.stops, line)
					}
				})
			}
		}
	}
}

func TestT8526AListingEndsALinkedRootWhoseLabelIsGone(t *testing.T) {
	t.Parallel()
	gone := rootStep{unlabels: true}
	stepLinkIdle := rootEdit{name: "a link under an idle parent", field: "parent", after: idleParent}
	for _, edit := range []rootEdit{renameOfAFreeRoot, stepLink, stepLinkIdle, stepMove, stepUnlink} {
		for _, tc := range []struct {
			name  string
			known []rootStep
			waits bool
			boot  bool
		}{
			{"a running root, in_progress", []rootStep{editRoot}, false, false},
			{"a root back from a park, todo", []rootStep{parkRoot, todoRoot, editRoot}, false, false},
			{"a root back from a park, todo, linked before", []rootStep{editRoot, parkRoot, todoRoot}, false, false},
			{"a root that waits for a slot, todo", []rootStep{parkRoot, todoRoot, editRoot}, true, false},
			{"a root that waits for a slot, todo, then a restart", []rootStep{parkRoot, todoRoot, editRoot}, true, true},
		} {
			t.Run(tc.name+"/"+edit.name, func(t *testing.T) {
				t.Parallel()
				r := newStepRig(t, edit)
				for _, step := range tc.known {
					r.deliver(r.store(step))
					if !tc.waits {
						r.admit()
					}
				}
				r.note("LABEL " + tc.name + ", " + edit.name + ", before the label goes")
				before := r.starts()
				unheard := r.store(gone)
				if tc.boot {
					r.again()
				}
				r.list(false)
				r.list(false)
				got := r.finish()
				issue := r.issue()
				line := fmt.Sprintf("%s|%s|starts %d before, %d after|stopped by %q|%+v", tc.name, edit.name, before, r.starts(), issue.StoppedBy, got)
				t.Logf("T8526|LABEL|%s", line)
				if got.Ends != "stopped" || issue.StoppedBy != xpRoot || got.Failing != "" || r.starts() != before {
					t.Errorf("T8526|LABELBAD|%s", line)
				}
				r.deliver(unheard)
				heard := r.finish()
				t.Logf("T8526|LABELHEARD|%s|%s|%+v", tc.name, edit.name, heard)
				if heard.Ends != "stopped" {
					t.Errorf("T8526|LABELBAD|heard|%s|%s|%+v", tc.name, edit.name, heard)
				}
			})
		}
	}
}

func TestT8526AListingAndAnAdmissionPassBeforeTheEvents(t *testing.T) {
	t.Parallel()
	for _, history := range rootHistories {
		if history.ends == "" {
			continue
		}
		for _, edit := range []rootEdit{renameOfAFreeRoot, stepLink, stepUnlink, stepMove} {
			for _, arrive := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/arrive %t", history.name, edit.name, arrive), func(t *testing.T) {
					t.Parallel()
					r := newStepRig(t, edit)
					for _, step := range history.steps[:history.known] {
						r.deliver(r.store(step))
						if !history.waits {
							r.admit()
						}
					}
					hints := r.storeAll(history.steps[history.known:])
					r.list(false)
					r.admit()
					if arrive {
						r.deliver(hints...)
					}
					got := r.finish()
					ok := got.Ends == history.ends && got.Failing == "" && got.Kept == history.kept
					line := fmt.Sprintf("%s|%s|arrive %t|want %s with %d kept|starts %d|%+v", history.name, edit.name, arrive, history.ends, history.kept, r.starts(), got)
					if arrive && !ok {
						t.Errorf("T8526|EARLY|%s", line)
					} else if !ok {
						t.Logf("T8526|EARLYNOTE|%s", line)
					}
				})
			}
		}
	}
}

func TestT8526AParentGoesBackToItsStepThoughAReadOfTheUnlinkFails(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"late", "after a listing", "a listing alone"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			reads := 0
			for n := -1; n <= reads; n++ {
				t.Run(fmt.Sprint(n), func(t *testing.T) {
					r := newStepRig(t, stepUnlink)
					r.knows(parkRoot, todoRoot)
					if waiting := readIssue(t, r.pool, liveParent); waiting.Phase != phase.AwaitingChildren {
						t.Fatalf("premise: %s stands at %s, want it to wait on its child", liveParent, waiting.Phase)
					}
					hint := r.store(editRoot)
					r.b.fails = func(k int, _ string) bool { return k == n || n == 0 }
					r.b.arm(true)
					r.read(order, []intake.IssueHint{hint})
					r.admit()
					r.b.arm(false)
					if n == -1 {
						reads = r.b.reads
					}
					got := r.finish()
					parent := readIssue(t, r.pool, liveParent)
					if got.Ends != "runs" || got.Failing != "" || parent.Phase != phase.Implementing || parent.ChildrenWait != nil || intake.ParentKey(r.issue().Parent) != "" {
						t.Errorf("T8526|UNLINK|%s|%d|%s|the parent stands at %s, waits %v; the root %+v", order, n, r.b.hit, parent.Phase, parent.ChildrenWait, got)
					}
				})
			}
			t.Logf("T8526|READS|an unlink of a running child|%s|%d", order, reads)
		})
	}
}

func TestT8526AParentWaitsOnlyForTheRunningChildrenItHas(t *testing.T) {
	t.Parallel()
	ownStart := rootStep{status: "in_progress", session: dispatch.DaemonSession(xpRoot)}
	for _, edit := range []rootEdit{stepUnlink, stepMove} {
		for _, order := range []string{"late", "after a listing", "after a restart", "a listing alone"} {
			t.Run(edit.name+"/"+order, func(t *testing.T) {
				t.Parallel()
				reads := 0
				for n := -1; n <= reads; n++ {
					t.Run(fmt.Sprint(n), func(t *testing.T) {
						r := newStepRig(t, edit)
						r.knows(parkRoot, todoRoot, ownStart)
						if waiting := readIssue(t, r.pool, liveParent); waiting.Phase != phase.AwaitingChildren {
							t.Fatalf("premise: %s stands at %s, want it to wait on its child", liveParent, waiting.Phase)
						}
						hint := r.store(editRoot)
						r.b.fails = func(k int, _ string) bool { return k == n || n == 0 }
						r.b.arm(true)
						r.read(order, []intake.IssueHint{hint})
						r.admit()
						r.b.arm(false)
						if n == -1 {
							reads = r.b.reads
						}
						got := r.finish()
						parent := readIssue(t, r.pool, liveParent)
						if got.Ends != "runs" || got.Failing != "" || parent.Phase != phase.Implementing || parent.ChildrenWait != nil || intake.ParentKey(r.issue().Parent) != edit.after {
							t.Errorf("T8526|RUNCHILD|%s|%s|%d|%s|the parent stands at %s, waits %v; the root under %q %+v", edit.name, order, n, r.b.hit, parent.Phase, parent.ChildrenWait,
								intake.ParentKey(r.issue().Parent), got)
						}
						if n != -1 {
							return
						}
						r.edit = rootEdit{field: "parent", before: edit.after, after: liveParent}
						back := r.store(editRoot)
						r.read(order, []intake.IssueHint{back})
						again := r.finish()
						parent = readIssue(t, r.pool, liveParent)
						t.Logf("T8526|RUNCHILDBACK|%s|%s|the parent stands at %s, waits %v; the root under %q %+v", edit.name, order, parent.Phase, parent.ChildrenWait != nil,
							intake.ParentKey(r.issue().Parent), again)
						if again.Ends != "runs" || again.Failing != "" {
							t.Errorf("T8526|RUNCHILD|%s|%s|linked again|the root %+v", edit.name, order, again)
						}
					})
				}
				t.Logf("T8526|READS|%s of a running child|%s|%d", edit.name, order, reads)
			})
		}
	}
}

func TestT8526AStartWaitsForEachReadThatFailsAndIsNotCharged(t *testing.T) {
	t.Parallel()
	for _, known := range []struct {
		name  string
		steps []rootStep
	}{{"a park", []rootStep{parkRoot}}, {"a verified close", []rootStep{verifiedClose}}, {"a close and a park", []rootStep{verifiedClose, parkRoot}}} {
		for _, edit := range []rootEdit{renameOfAFreeRoot, stepLink, stepUnlink, stepMove} {
			t.Run(known.name+"/"+edit.name, func(t *testing.T) {
				t.Parallel()
				r := newStepRig(t, edit)
				r.knows(known.steps...)
				serving := r.issue().Generation
				r.knows(todoRoot, editRoot)
				if got := r.finish(); got.Ends != "runs" || got.Generation != serving+1 {
					t.Fatalf("premise: the root is not readmitted: %+v", got)
				}
				r.b.arm(true)
				if err := r.startReadmittedArchitect(serving); err != nil {
					t.Fatalf("T8526|START|%s|%s|the start with every read answered waits: %v", known.name, edit.name, err)
				}
				reads := r.b.reads
				t.Logf("T8526|READS|the start after %s|%s|%d", known.name, edit.name, reads)
				if reads == 0 {
					t.Errorf("T8526|START|%s|%s|the start read nothing of Dispatch", known.name, edit.name)
				}
				for n := 1; n <= reads; n++ {
					for _, status := range []int{http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusForbidden} {
						r.b.arm(false)
						r.b.reads, r.b.fails, r.b.status = 0, func(k int, _ string) bool { return k == n }, status
						r.b.arm(true)
						err := r.startReadmittedArchitect(serving)
						if !errors.Is(err, supervise.ErrLaunchWaits) {
							t.Errorf("T8526|START|%s|%s|read %d (%s) fails with %d|%v, want a launch wait", known.name, edit.name, n, r.b.hit, status, err)
						}
						r.b.arm(false)
						r.b.fails = nil
						if err := r.startReadmittedArchitect(serving); err != nil {
							t.Errorf("T8526|START|%s|%s|after read %d failed with %d the start still waits: %v", known.name, edit.name, n, status, err)
						}
					}
				}
			})
		}
	}
}

func TestT8526ABoundRootsStartWaitsWithNoVerifiedCloseBefore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		edit  rootEdit
		waits bool
	}{
		{"a task binds it after its todo", rootEdit{field: "parent", after: liveParent, binds: true}, true},
		{"a task binds it from the start", rootEdit{field: "title", before: liveParent, after: liveParent, bound: true}, true},
		{"a plain link after its todo", stepLink, false},
		{"a plain link from the start", rootEdit{field: "title", before: liveParent, after: liveParent}, false},
		{"no parent", renameOfAFreeRoot, false},
	} {
		for _, order := range []string{"in order", "late", "newest first", "after a listing", "a listing alone"} {
			t.Run(tc.name+"/"+order, func(t *testing.T) {
				t.Parallel()
				r := newStepRig(t, tc.edit)
				r.knows(parkRoot)
				serving := r.issue().Generation
				if order == "in order" {
					r.knows(todoRoot, editRoot)
				} else {
					r.read(order, r.storeAll([]rootStep{todoRoot, editRoot}))
				}
				got := r.finish()
				issue := r.issue()
				if got.Failing != "" || got.Ends != "runs" || got.ReadmittedSeq != 3 || got.Generation != serving+1 || issue.ClosedOnChecksAt != nil {
					t.Errorf("T8526|BOUND|%s|%s|the root is not readmitted by its todo: %+v", tc.name, order, got)
					return
				}
				err := r.startReadmittedArchitect(serving)
				if tc.waits != errors.Is(err, supervise.ErrLaunchWaits) || !tc.waits && err != nil {
					t.Errorf("T8526|BOUND|%s|%s|the start answers %v, want a wait %t", tc.name, order, err, tc.waits)
				}
			})
		}
	}
}

func TestT8526AStoppedOrBoundRootTakesATodoThatOnlyListingsShow(t *testing.T) {
	t.Parallel()
	for _, edit := range []rootEdit{
		{name: "a link to a task", field: "parent", after: liveParent, binds: true},
		{name: "a rename of a bound root", field: "title", before: liveParent, after: liveParent, bound: true},
		stepLink, stepUnlink, stepMove, renameOfAFreeRoot,
	} {
		for _, known := range []struct {
			name  string
			steps []rootStep
		}{{"a park", []rootStep{parkRoot}}, {"a verified close", []rootStep{verifiedClose}}, {"a close and a park", []rootStep{verifiedClose, parkRoot}},
			{"a park, a todo and a park", []rootStep{parkRoot, todoRoot, parkRoot}}} {
			for name, steps := range map[string][]rootStep{"todo, edit": {todoRoot, editRoot}, "edit, todo": {editRoot, todoRoot}, "edit with the todo": {todoRoot.withEdit()}} {
				t.Run(known.name+"/"+edit.name+"/"+name, func(t *testing.T) {
					t.Parallel()
					ends := func(heard bool) (rootEnd, int64) {
						r := newStepRig(t, edit)
						r.knows(known.steps...)
						hints := r.storeAll(steps)
						if heard {
							r.deliver(hints...)
						}
						todo := hints[0].Revision
						if name == "edit, todo" {
							todo = hints[1].Revision
						}
						return r.finish(), todo
					}
					want, todo := ends(true)
					if want.Ends != "runs" || !edit.bound && want.ReadmittedSeq != todo || want.Failing != "" {
						t.Errorf("T8526|ONLYLISTED|%s|%s|%s|the delivered events leave %+v, want it to run from %d", known.name, edit.name, name, want, todo)
					}
					if got, _ := ends(false); got != want {
						t.Errorf("T8526|ONLYLISTED|%s|%s|%s|only listings leave %+v|want %+v", known.name, edit.name, name, got, want)
					}
				})
			}
		}
	}
}

func (r *stepRig) once(hints ...intake.IssueHint) []intake.IssueHint {
	r.t.Helper()
	var again []intake.IssueHint
	for _, hint := range hints {
		done := make(chan error, 1)
		if !r.queue.offer(r.t.Context(), hint, func(err error) { done <- err }) {
			r.t.Fatalf("the issue worker refused event %d", hint.Event)
		}
		if err := <-done; err != nil {
			again = append(again, hint)
		}
		r.settle()
	}
	return again
}

var scheduleGaps = []struct {
	name        string
	list, admit bool
}{{"nothing", false, false}, {"a pass", false, true}, {"a listing", true, false}, {"a listing and a pass", true, true}}

func (r *stepRig) gap(n int) string {
	if scheduleGaps[n].list {
		r.list(false)
	}
	if scheduleGaps[n].admit {
		r.admit()
	}
	return scheduleGaps[n].name
}

func (r *stepRig) scheduled(t *testing.T, line string, todo int64, serving uint64, stopped bool) {
	t.Helper()
	got, issue := r.finish(), r.issue()
	again := r.starts() == 1 && got.ReadmittedSeq == todo && got.Generation == serving+1
	kept := !stopped && r.starts() == 0 && got.Generation == serving
	if got.Ends != "runs" || got.Failing != "" || !again && !kept || got.StoppedBy != "" || intake.ParentKey(issue.Parent) != r.parent {
		t.Errorf("T8526|%s|starts %d, want one from %d|cursor %d status %s|%+v", line, r.starts(), todo, issue.LastDispatchSeq, issue.Status, got)
	}
}

var scheduleHistories = []struct {
	name         string
	known, steps []rootStep
	todo         int
}{
	{"a park is known; todo, edit", []rootStep{parkRoot}, []rootStep{todoRoot, editRoot}, 0},
	{"a park is known; edit, todo", []rootStep{parkRoot}, []rootStep{editRoot, todoRoot}, 1},
	{"a verified close is known; todo, edit", []rootStep{verifiedClose}, []rootStep{todoRoot, editRoot}, 0},
	{"a verified close is known; edit, todo", []rootStep{verifiedClose}, []rootStep{editRoot, todoRoot}, 1},
	{"it runs; park, todo, edit", nil, []rootStep{parkRoot, todoRoot, editRoot}, 1},
	{"it runs; park, edit, todo", nil, []rootStep{parkRoot, editRoot, todoRoot}, 2},
	{"it runs; edit, park, todo", nil, []rootStep{editRoot, parkRoot, todoRoot}, 2},
}

func scheduleOrders(n int) [][]int {
	if n == 2 {
		return [][]int{{0, 1}, {1, 0}}
	}
	return [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
}

func TestT8526EveryScheduleOfEventsPassesAndListingsKeepsTheTodo(t *testing.T) {
	t.Parallel()
	for _, history := range scheduleHistories {
		for _, edit := range []rootEdit{renameOfAFreeRoot, stepLink, stepUnlink, stepMove} {
			for _, order := range scheduleOrders(len(history.steps)) {
				t.Run(fmt.Sprintf("%s/%s/%v", history.name, edit.name, order), func(t *testing.T) {
					t.Parallel()
					kinds := []int{0, 1, 2, 3}
					if len(order) == 3 {
						kinds = []int{1, 2, 3}
					}
					total := 1
					for range order {
						total *= len(kinds)
					}
					for n := range total {
						t.Run(fmt.Sprint(n), func(t *testing.T) {
							r := newStepRig(t, edit)
							r.knows(history.known...)
							serving := r.issue().Generation
							hints := r.storeAll(history.steps)
							var said []string
							for at, k := range order {
								gap := n
								for range at {
									gap /= len(kinds)
								}
								said = append(said, r.gap(kinds[gap%len(kinds)]), fmt.Sprintf("event %d", hints[k].Revision))
								r.owed = append(r.owed, r.once(hints[k])...)
							}
							r.scheduled(t, fmt.Sprintf("SCHEDULE|%s|%s|%s", history.name, edit.name, strings.Join(said, ", ")), hints[history.todo].Revision, serving, len(history.known) > 0)
						})
					}
				})
			}
		}
	}
}

func TestT8526AChangeDuringTheReadsAndEveryScheduleAfterItKeepsTheTodo(t *testing.T) {
	t.Parallel()
	for _, history := range scheduleHistories {
		for _, edit := range []rootEdit{renameOfAFreeRoot, stepLink, stepUnlink, stepMove} {
			for first := range 2 {
				for before := range scheduleGaps {
					t.Run(fmt.Sprintf("%s/%s/%d/%d", history.name, edit.name, first, before), func(t *testing.T) {
						t.Parallel()
						for n := 1; ; n++ {
							more := false
							t.Run(fmt.Sprint(n), func(t *testing.T) {
								r := newStepRig(t, edit)
								r.knows(history.known...)
								serving := r.issue().Generation
								last := len(history.steps) - 1
								hints, where := r.storeAll(history.steps[:last]), ""
								r.b.after = func(k int, name string) {
									if k == n && where == "" {
										where = name
										hints = append(hints, r.store(history.steps[last]))
									}
								}
								r.b.arm(true)
								again := r.once(hints...)
								if where == "" {
									r.list(false)
									r.admit()
								}
								r.b.arm(false)
								if more = where != ""; !more {
									return
								}
								said := r.gap(before)
								late := hints[last]
								if first == 0 {
									again = append(again, r.once(late)...)
									r.admit()
									r.owed = append(r.owed, r.once(again...)...)
								} else {
									again = r.once(again...)
									r.admit()
									r.owed = append(r.owed, r.once(append(again, late)...)...)
								}
								r.scheduled(t, fmt.Sprintf("DURING|%s|%s|at read %d, %s|then %s|the late event first %t", history.name, edit.name, n, where, said, first == 0),
									hints[history.todo].Revision, serving, len(history.known) > 0)
							})
							if !more {
								return
							}
						}
					})
				}
			}
		}
	}
}

func (r *stepRig) startHeld(serving uint64, last int64) string {
	r.t.Helper()
	issue := r.issue()
	if !r.slotted() || issue.StoppedBy != "" || issue.Readmitted() == nil || last > 0 && issue.ReadmittedSeq == last {
		return ""
	}
	if err := r.startReadmittedArchitect(serving); !errors.Is(err, supervise.ErrLaunchWaits) {
		return fmt.Sprintf(" the start of the readmission at %d answers %v while a later stop is in the log;", issue.ReadmittedSeq, err)
	}
	return ""
}

func (r *stepRig) progressWrites() int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where issue = $1 and payload->>'status' = 'in_progress'`, xpRoot).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

func TestT8526EveryScheduleWithALaterStopKeepsTheStop(t *testing.T) {
	t.Parallel()
	unlabel, relabel := rootStep{unlabels: true}, rootStep{labels: true}
	sessions := rootStep{status: "todo", session: "ses_other"}
	type later struct {
		name  string
		steps []rootStep
		runs  bool
	}
	laters := []later{
		{"park, a session's todo", []rootStep{todoRoot, parkRoot, sessions}, false},
		{"label removed, label", []rootStep{todoRoot, unlabel, relabel}, false},
		{"park, a person's todo", []rootStep{todoRoot, parkRoot, todoRoot}, true},
		{"a verified close, a person's todo", []rootStep{todoRoot, verifiedClose, todoRoot}, true},
	}
	for name, stop := range map[string]rootStep{"park": parkRoot, "label removed": unlabel, "a verified close": verifiedClose} {
		laters = append(laters, later{name, []rootStep{todoRoot, stop}, false}, later{"edit, " + name, []rootStep{todoRoot, editRoot, stop}, false},
			later{name + ", edit", []rootStep{todoRoot, stop, editRoot}, false})
	}
	for name, stop := range map[string]rootStep{"a person's close": {status: record.DoneStatus, closes: true, unverified: true}, "icebox": {status: "icebox"}, "triage": {status: "triage"}} {
		laters = append(laters, later{name, []rootStep{todoRoot, stop}, false})
	}
	for _, known := range []struct {
		name string
		step rootStep
	}{{"a park is known", parkRoot}, {"a verified close is known", verifiedClose}} {
		for _, after := range laters {
			for _, edit := range []rootEdit{renameOfAFreeRoot, stepLink, stepUnlink, stepMove} {
				for _, order := range scheduleOrders(len(after.steps)) {
					head := fmt.Sprintf("%s|todo, %s|%s", known.name, after.name, edit.name)
					t.Run(fmt.Sprintf("%s/%v", strings.ReplaceAll(head, "|", "/"), order), func(t *testing.T) {
						t.Parallel()
						var want rootEnd
						t.Run("in order", func(t *testing.T) {
							r := newStepRig(t, edit)
							r.knows(known.step)
							r.knows(after.steps...)
							want = r.finish()
							if (want.Ends == "runs") != after.runs || want.Failing != "" || want.Slotted != after.runs {
								t.Fatalf("T8526|LATERSTOP|%s|premise: read in order the root ends at %+v", head, want)
							}
						})
						if want.Ends == "" {
							return
						}
						kinds := []int{0, 1, 2, 3}
						if len(order) == 3 {
							kinds = []int{1, 3}
						}
						total := 1
						for range order {
							total *= len(kinds)
						}
						for n := range total {
							t.Run(fmt.Sprint(n), func(t *testing.T) {
								r := newStepRig(t, edit)
								r.knows(known.step)
								serving, wrote := r.issue().Generation, r.progressWrites()
								hints := r.storeAll(after.steps)
								var last int64
								if after.runs {
									last = hints[len(hints)-1].Revision
								}
								var said []string
								early, peak := "", wrote
								for at, k := range order {
									gap := n
									for range at {
										gap /= len(kinds)
									}
									said = append(said, r.gap(kinds[gap%len(kinds)]))
									early += r.startHeld(serving, last)
									r.owed = append(r.owed, r.once(hints[k])...)
									said = append(said, fmt.Sprintf("event %d", hints[k].Revision))
									early += r.startHeld(serving, last)
									peak = max(peak, r.progressWrites())
								}
								r.admit()
								peak = max(peak, r.progressWrites())
								early += r.startHeld(serving, last)
								got := r.finish()
								line := fmt.Sprintf("%s|%s|starts %d|%+v|in order it ends at %+v", head, strings.Join(said, ", "), r.starts(), got, want)
								if early != "" {
									t.Errorf("T8526|EARLYSTART|%s|%s", early, line)
								}
								bad := got.Ends != want.Ends || got.Slotted != after.runs || after.runs && (got.ReadmittedSeq != want.ReadmittedSeq || got.Failing != "")
								if got.Failing != "" || got.ClosedOnChecks != want.ClosedOnChecks || got.DispatchStatus != want.DispatchStatus {
									t.Logf("T8526|LATERNOTE|%s", line)
								}
								if after.runs && !bad {
									if err := r.startReadmittedArchitect(serving); err != nil {
										bad, line = true, line+"|the start answers "+err.Error()
									}
								}
								if bad {
									t.Errorf("T8526|LATERSTOP|%s", line)
								}
								if left := r.progressWrites(); r.status == "todo" && !after.runs && peak > wrote {
									t.Logf("T8526|PROGRESSWRITE|%s|queued %d left %d|%s", known.name+", then todo, "+after.name, peak-wrote, left-wrote, line)
								}
							})
						}
					})
				}
			}
		}
	}
}

func TestT8526AnAdmissionPassInsideAWorkerPassStartsNothingBeforeALaterStop(t *testing.T) {
	t.Parallel()
	unlabel, relabel := rootStep{unlabels: true}, rootStep{labels: true}
	for _, known := range []struct {
		name string
		step rootStep
	}{{"a park is known", parkRoot}, {"a verified close is known", verifiedClose}} {
		for _, after := range []struct {
			name  string
			steps []rootStep
		}{
			{"park", []rootStep{todoRoot, parkRoot}},
			{"park, edit", []rootStep{todoRoot, parkRoot, editRoot}},
			{"park, a session's todo", []rootStep{todoRoot, parkRoot, {status: "todo", session: "ses_other"}}},
			{"label removed", []rootStep{todoRoot, unlabel}},
			{"label removed, label", []rootStep{todoRoot, unlabel, relabel}},
			{"a verified close", []rootStep{todoRoot, verifiedClose}},
			{"a person's close", []rootStep{todoRoot, {status: record.DoneStatus, closes: true, unverified: true}}},
			{"triage", []rootStep{todoRoot, {status: "triage"}}},
		} {
			for _, edit := range []rootEdit{renameOfAFreeRoot, stepLink, stepUnlink, stepMove} {
				for _, variant := range []string{"in order", "a listing, in order", "a listing, newest first", "a listing and a pass, in order"} {
					head := fmt.Sprintf("%s, then todo, %s|%s|%s", known.name, after.name, edit.name, variant)
					t.Run(strings.ReplaceAll(head, "|", "/"), func(t *testing.T) {
						t.Parallel()
						for n := 1; ; n++ {
							acted := false
							t.Run(fmt.Sprint(n), func(t *testing.T) {
								r := newStepRig(t, edit)
								r.knows(known.step)
								serving, wrote := r.issue().Generation, r.progressWrites()
								hints := r.storeAll(after.steps)
								if strings.HasPrefix(variant, "a listing") {
									r.list(false)
								}
								if strings.Contains(variant, "a pass") {
									r.admit()
								}
								if strings.HasSuffix(variant, "newest first") {
									slices.Reverse(hints)
								}
								where, early, open, queued := "", "", false, 0
								r.b.after = func(k int, name string) {
									if k != n || acted {
										return
									}
									acted, where = true, name
									r.b.arm(false)
									passed := make(chan struct{})
									go func() {
										defer close(passed)
										if _, err := r.w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("inside-%d", n), intake.OwedPass{Since: time.Now()}); err != nil {
											t.Logf("T8526|INSIDEPASS|%s|%d|%s|%v", head, n, name, err)
										}
										drainFixtureRank(t, r.pool, r.w.admission, r.served, r.w.handlers...)
										issue := r.issue()
										open = r.slotted() && issue.StoppedBy == "" && issue.Readmitted() != nil
										early = r.startHeld(serving, 0)
										queued = r.progressWrites() - wrote
									}()
									select {
									case <-passed:
									case <-time.After(20 * time.Second):
										t.Errorf("T8526|INSIDEBLOCKED|%s|%d|%s", head, n, name)
									}
								}
								r.b.arm(true)
								r.owed = append(r.owed, r.once(hints...)...)
								r.b.arm(false)
								if !acted {
									return
								}
								got := r.finish()
								left := r.progressWrites() - wrote
								if open {
									t.Logf("T8526|INSIDE|%s|%d|%s|Dispatch shows %s|queued %d left %d", head, n, where, r.status, queued, left)
								}
								if early != "" {
									t.Errorf("T8526|INSIDESTART|%s|%d|%s|%s", head, n, where, early)
								}
								if got.Ends == "runs" || got.Slotted {
									t.Errorf("T8526|INSIDEBAD|%s|%d|%s|slot inside %t|%+v", head, n, where, open, got)
								}
							})
							if !acted {
								return
							}
						}
					})
				}
			}
		}
	}
}

func testerQueue[F any](build func(*workflowRuntime, dispatch.TaskIssueClient, F) (*taskIssueQueue, error), w *workflowRuntime, client dispatch.TaskIssueClient) (*taskIssueQueue, error) {
	var apply F
	kind := reflect.TypeOf(apply)
	reflect.ValueOf(&apply).Elem().Set(reflect.MakeFunc(kind, func([]reflect.Value) []reflect.Value { return []reflect.Value{reflect.Zero(kind.Out(0))} }))
	return build(w, client, apply)
}
