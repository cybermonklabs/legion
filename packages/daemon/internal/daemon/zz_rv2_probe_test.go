package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var rv2Leaves = map[string]func(*historyRig) intake.IssueHint{
	"parked": func(h *historyRig) intake.IssueHint {
		return h.storeLiveParent("issue.updated", "backlog", true, map[string]any{"changed": []string{"status"}})
	},
	"closed": func(h *historyRig) intake.IssueHint {
		return h.storeLiveParent("issue.closed", record.DoneStatus, true, map[string]any{"closed_at": time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC),
			"close": map[string]any{"disposition": "cancelled", "request_id": nil, "reason": "The work is not wanted."}})
	},
	"unlabelled": func(h *historyRig) intake.IssueHint {
		return h.storeLiveParent("issue.updated", "in_progress", false, map[string]any{"changed": []string{"labels"}, "legion_label_change": "removed"})
	},
}

func rv2Rig(t *testing.T) *historyRig {
	h := historyRigOf(t, rootEdit{name: "a rename", field: "title", before: liveParent, after: liveParent}, xpShape{unrecorded: true})
	if page, err := h.board.EventsPage(t.Context(), xpRoot, 0); err != nil {
		t.Fatal(err)
	} else if len(page.Events) == 0 {
		h.board.mu.Lock()
		h.board.issues[xpRoot].seq = 0
		h.board.mu.Unlock()
		h.board.store(xpRoot, "issue.created", gcPerson, map[string]any{"key": xpRoot, "title": xpRoot, "rank": "Y", "resolved_repo": gcRepo,
			"status": "in_progress", "parent": liveParent, "labels": []string{dispatch.LegionLabel}})
	}
	return h
}

func (h *historyRig) rv2Notice() intake.IssueHint {
	return h.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": liveParent, "by_seq": h.board.revision(liveParent), "cause": "backlog"})
}

func (h *historyRig) rv2Say(name string) {
	got := readIssue(h.t, h.pool, xpRoot)
	parent := readIssue(h.t, h.pool, liveParent)
	state := "no record"
	if got != nil {
		state = fmt.Sprintf("tree=%s stoppedBy=%q stopSeq=%d phase=%s status=%s slot=%t cursor=%d readmitted=%d", got.Tree, got.StoppedBy, got.StopSeq, got.Phase, got.Status, h.slotted(), got.LastDispatchSeq, got.ReadmittedSeq)
	}
	fmt.Printf("RESULT %s | %s | parent stoppedBy=%q status=%s cursor=%d shown=%d | owes=%t retry=%t | broken=%q failing=%q\n", name, state, parent.StoppedBy, parent.Status, parent.LastDispatchSeq,
		h.board.revision(liveParent), h.w.owesIssueReconcile(), h.queue.owesRetry(), h.broken, h.failing)
}

func (h *historyRig) rv2List(times int) {
	for range times {
		h.list(false)
		h.admit()
		h.deliver()
	}
}

func (h *historyRig) rv2Unlabel() {
	h.labeled = false
	h.board.mu.Lock()
	h.board.issues[xpRoot].labeled = false
	h.board.mu.Unlock()
}

func TestRV2OldListing(t *testing.T) {
	t.Parallel()
	for state, leave := range rv2Leaves {
		for _, todo := range []struct {
			who  string
			step rootStep
		}{{"person", todoRoot}, {"session", sessionTodo}} {
			for _, taken := range []string{"both", "notice only", "stop only"} {
				t.Run(state+" "+todo.who+" "+taken, func(t *testing.T) {
					t.Parallel()
					h := rv2Rig(t)
					h.store(todo.step)
					rows, err := h.board.ListIssues(t.Context(), "LEGION", nil)
					if err != nil {
						t.Fatal(err)
					}
					left := leave(h)
					notice := h.rv2Notice()
					switch taken {
					case "both":
						h.deliver(left, notice)
					case "notice only":
						h.deliver(notice)
					case "stop only":
						h.deliver(left)
					}
					if err := h.w.reconcileTaskAdmission(t.Context(), rows, false); err != nil {
						h.broken = append(h.broken, err.Error())
					}
					h.settle()
					h.admit()
					h.rv2Say("A old listing, " + state + ", " + todo.who + ", taken before the pass: " + taken + ", at once")
					h.rv2List(3)
					h.rv2Say("A old listing, " + state + ", " + todo.who + ", taken before the pass: " + taken + ", after 3 listings")
					h.restart()
					h.admit()
					h.rv2Say("A old listing, " + state + ", " + todo.who + ", taken before the pass: " + taken + ", after a restart")
				})
			}
		}
	}
}

func TestRV2ParentWithoutLabel(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{false, true} {
		for _, labeled := range []bool{true, false} {
			for _, behind := range []bool{false, true} {
				for _, order := range []string{"listing", "event", "restart"} {
					name := fmt.Sprintf("child recorded=%t labelled=%t, parent behind=%t, %s", recorded, labeled, behind, order)
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						h := rv2Rig(t)
						h.exec(`update issues set handed_over = false, parent = $2 where key = $1`, liveParent, idleParent)
						h.board.mu.Lock()
						h.board.issues[liveParent].labeled = false
						h.board.issues[liveParent].parent = idleParent
						h.board.mu.Unlock()
						if !labeled {
							h.rv2Unlabel()
						}
						if recorded {
							h.deliver(h.store(todoRoot))
							h.rv2List(1)
							h.deliver(h.store(parkRoot))
							h.rv2List(1)
							h.rv2Say("B before, " + name)
						}
						if behind {
							h.board.store(liveParent, "comment.created", gcPerson, map[string]any{"body": "A question."})
						}
						hint := h.store(todoRoot)
						switch order {
						case "listing":
							h.list(false)
						case "event":
							h.deliver(hint)
						case "restart":
							h.restart()
						}
						h.admit()
						h.rv2List(3)
						h.rv2Say("B after, " + name)
					})
				}
			}
		}
	}
}

func TestRV2ChildWithoutLabel(t *testing.T) {
	t.Parallel()
	for state, leave := range rv2Leaves {
		for _, newer := range []string{"stop newer", "todo newer"} {
			for _, order := range []string{"listing", "event", "restart"} {
				name := state + ", " + newer + ", " + order
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					h := rv2Rig(t)
					h.rv2Unlabel()
					var hint, left intake.IssueHint
					if newer == "stop newer" {
						hint = h.store(todoRoot)
						left = leave(h)
						h.rv2Notice()
					} else {
						left = leave(h)
						h.rv2Notice()
						hint = h.store(todoRoot)
					}
					switch order {
					case "listing":
						h.list(false)
					case "event":
						h.deliver(hint)
					case "restart":
						h.restart()
					}
					h.admit()
					h.deliver(left)
					h.rv2List(3)
					h.rv2Say("C child without a label, " + name)
				})
			}
		}
	}
}

func TestRV2TodoThenStopWhileWaiting(t *testing.T) {
	t.Parallel()
	for state, leave := range rv2Leaves {
		for _, last := range []string{"a second stop", "a park", "a close"} {
			for _, order := range []string{"listing", "event", "restart"} {
				name := state + ", then " + last + ", " + order
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					h := rv2Rig(t)
					left := leave(h)
					h.rv2Notice()
					hint := h.store(todoRoot)
					var after intake.IssueHint
					switch last {
					case "a second stop":
						after = h.rv2Notice()
					case "a park":
						after = h.store(parkRoot)
					case "a close":
						after = h.store(otherClose)
					}
					switch order {
					case "listing":
						h.list(false)
					case "event":
						h.deliver(hint)
					case "restart":
						h.restart()
					}
					h.admit()
					h.deliver(after, left)
					h.rv2List(3)
					h.rv2Say("D todo, " + name)
				})
			}
		}
	}
}

func TestRV2StopDuringThePass(t *testing.T) {
	t.Parallel()
	const other = "LEGION-543"
	for state, leave := range rv2Leaves {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			h := rv2Rig(t)
			h.board.put(other, "todo", idleParent, true)
			h.board.mu.Lock()
			h.board.issues[other].seq = 0
			h.board.mu.Unlock()
			h.board.store(other, "issue.created", gcPerson, map[string]any{"key": other, "title": other, "rank": "A", "resolved_repo": gcRepo,
				"status": "todo", "parent": idleParent, "labels": []string{dispatch.LegionLabel}})
			h.store(todoRoot)
			ran := false
			h.board.mu.Lock()
			h.board.onEventsOf = other
			h.board.onEvents = func() {
				ran = true
				for _, hint := range []intake.IssueHint{leave(h), h.rv2Notice()} {
					done := make(chan error, 1)
					if !h.queue.offer(t.Context(), hint, func(err error) { done <- err }) {
						t.Error("refused")
						return
					}
					if err := <-done; err != nil {
						t.Error(err)
					}
				}
			}
			h.board.mu.Unlock()
			h.list(false)
			h.admit()
			h.rv2Say(fmt.Sprintf("E stop during the pass (hook ran %t), %s, at once", ran, state))
			h.rv2List(3)
			h.rv2Say("E stop during the pass, " + state + ", after 3 listings")
			h.restart()
			h.admit()
			h.rv2Say("E stop during the pass, " + state + ", after a restart")
		})
	}
}

func TestRV2RepositoryRecovery(t *testing.T) {
	t.Parallel()
	for state, leave := range rv2Leaves {
		for _, newer := range []string{"stop newer", "todo newer"} {
			for _, when := range []string{"before the owed pass", "after the owed pass"} {
				name := state + ", " + newer + ", recovery " + when
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					h := rv2Rig(t)
					if newer == "stop newer" {
						h.store(todoRoot)
						leave(h)
						h.rv2Notice()
					} else {
						leave(h)
						h.rv2Notice()
						h.store(todoRoot)
					}
					rows, err := h.board.ListIssues(t.Context(), "LEGION", nil)
					if err != nil {
						t.Fatal(err)
					}
					if err := h.w.reconcileTaskAdmission(t.Context(), rows, true); err != nil {
						h.broken = append(h.broken, err.Error())
					}
					if when == "after the owed pass" {
						h.settle()
						h.rv2List(1)
					}
					h.w.consumers = bootClaimConsumers(t, h.pool)
					scope := recoveredOn(map[string]bool{strings.ToLower(gcRepo): true}, map[string]string{}, rows)
					if _, _, err := h.w.reconcileListingWithOptions(t.Context(), rows, func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool {
						_, in := scope(records, summary)
						return in
					}, listingOptions{repositoryRecovery: true}); err != nil {
						h.broken = append(h.broken, "recovery: "+err.Error())
					}
					h.settle()
					h.admit()
					h.rv2Say("F repository recovery, " + name + ", at once")
					h.rv2List(3)
					h.rv2Say("F repository recovery, " + name + ", after 3 listings")
				})
			}
		}
	}
}

func TestRV2CloseWithAGapInTheLog(t *testing.T) {
	t.Parallel()
	for _, closed := range []rootStep{otherClose, verifiedClose} {
		name := fmt.Sprintf("verified=%t", !closed.unverified)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			h.deliver(h.store(editRoot))
			lost := h.store(editRoot)
			h.store(editRoot)
			h.board.mu.Lock()
			delete(h.board.events, gcEventKey{issue: xpRoot, id: lost.Event})
			h.board.mu.Unlock()
			h.deliver(h.store(closed))
			h.rv2Say("G close past a gap, " + name + ", after its event")
			h.rv2List(2)
			h.rv2Say("G close past a gap, " + name + ", after 2 listings")
		})
	}
}

func (h *historyRig) rv2Move(parent string) intake.IssueHint {
	h.parent = parent
	h.board.mu.Lock()
	h.board.issues[xpRoot].parent = parent
	h.board.mu.Unlock()
	payload := map[string]any{"key": xpRoot, "title": xpRoot, "rank": "Y", "resolved_repo": gcRepo, "status": h.status, "changed": []string{"parent"},
		"labels": []string{dispatch.LegionLabel}, "parent": nil}
	if parent != "" {
		payload["parent"] = parent
	}
	hint := h.board.store(xpRoot, "issue.updated", gcPerson, payload)
	hint.ParentChanged, hint.Lifecycle = true, false
	return hint
}

func TestRV2MovedAwayFromTheStop(t *testing.T) {
	t.Parallel()
	for state, leave := range rv2Leaves {
		for _, to := range []string{"", idleParent} {
			for _, first := range []string{"listing before the stop is taken", "all taken, then a listing", "its event before the stop is taken"} {
				for _, then := range []string{"listing", "event"} {
					name := fmt.Sprintf("%s, %s, moved to %q shown by %s", state, first, to, then)
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						h := rv2Rig(t)
						hint := h.store(todoRoot)
						left := leave(h)
						notice := h.rv2Notice()
						switch first {
						case "listing before the stop is taken":
							h.list(false)
							h.deliver(left, notice)
						case "all taken, then a listing":
							h.deliver(left, notice)
							h.list(false)
						case "its event before the stop is taken":
							h.deliver(hint, left, notice)
						}
						h.rv2List(2)
						h.rv2Say("H before the move, " + name)
						moved := h.rv2Move(to)
						if then == "event" {
							h.deliver(moved)
						}
						h.rv2List(3)
						h.rv2Say("H moved away, " + name)
					})
				}
			}
		}
	}
}

func TestRV2ParentResumes(t *testing.T) {
	t.Parallel()
	back := map[string]func(*historyRig) []intake.IssueHint{
		"parked": func(h *historyRig) []intake.IssueHint {
			return []intake.IssueHint{h.storeLiveParent("issue.updated", "todo", true, map[string]any{"changed": []string{"status"}})}
		},
		"unlabelled": func(h *historyRig) []intake.IssueHint {
			return []intake.IssueHint{h.storeLiveParent("issue.updated", "todo", true, map[string]any{"changed": []string{"labels", "status"}, "legion_label_change": "added"})}
		},
	}
	for state, resume := range back {
		for _, labeled := range []bool{true, false} {
			for _, first := range []string{"listing", "event"} {
				name := fmt.Sprintf("%s, child labelled=%t, first seen by %s", state, labeled, first)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					h := rv2Rig(t)
					if !labeled {
						h.rv2Unlabel()
					}
					hint := h.store(todoRoot)
					left := rv2Leaves[state](h)
					notice := h.rv2Notice()
					if first == "listing" {
						h.list(false)
						h.deliver(left, notice)
					} else {
						h.deliver(hint, left, notice)
					}
					h.rv2List(2)
					h.rv2Say("I before the parent resumes, " + name)
					h.deliver(resume(h)...)
					h.admit()
					h.rv2List(3)
					h.rv2Say("I parent resumed, " + name)
				})
			}
		}
	}
}
