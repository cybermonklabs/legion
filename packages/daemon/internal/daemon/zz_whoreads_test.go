package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (h *historyRig) parentShows(key, status string, labeled bool, kind string, more map[string]any) intake.IssueHint {
	h.t.Helper()
	h.board.mu.Lock()
	h.board.issues[key].status, h.board.issues[key].labeled = status, labeled
	above := h.board.issues[key].parent
	h.board.mu.Unlock()
	payload := map[string]any{"key": key, "title": key, "status": status, "rank": "A", "resolved_repo": gcRepo, "labels": []string{}, "parent": record.ParentOf(above)}
	if labeled {
		payload["labels"] = []string{dispatch.LegionLabel}
	}
	for k, v := range more {
		payload[k] = v
	}
	hint := h.board.store(key, kind, gcPerson, payload)
	hint.Lifecycle = kind == "issue.updated"
	return hint
}

func TestWhoReadsTheParent(t *testing.T) {
	t.Parallel()
	const other = "OTHER-7"
	status := map[string]any{"changed": []string{"status"}}
	both := map[string]any{"changed": []string{"status", "labels"}, "legion_label_change": "removed"}
	closes := func(disposition string) map[string]any {
		return map[string]any{"closed_at": time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC), "close": map[string]any{"disposition": disposition, "request_id": nil, "reason": "why"}}
	}
	parents := []struct {
		name, key, tree string
		leaves          func(*historyRig) intake.IssueHint
	}{
		{"labelled, parked", liveParent, liveParent, func(h *historyRig) intake.IssueHint { return h.parentShows(liveParent, "backlog", true, "issue.updated", status) }},
		{"labelled, parked and unlabelled at once", liveParent, liveParent, func(h *historyRig) intake.IssueHint { return h.parentShows(liveParent, "backlog", false, "issue.updated", both) }},
		{"labelled, loses its label", liveParent, liveParent, func(h *historyRig) intake.IssueHint {
			return h.parentShows(liveParent, "in_progress", false, "issue.updated", map[string]any{"changed": []string{"labels"}, "legion_label_change": "removed"})
		}},
		{"labelled, triage", liveParent, liveParent, func(h *historyRig) intake.IssueHint { return h.parentShows(liveParent, "triage", true, "issue.updated", status) }},
		{"labelled, closed cancelled", liveParent, liveParent, func(h *historyRig) intake.IssueHint { return h.parentShows(liveParent, "done", true, "issue.closed", closes("cancelled")) }},
		{"labelled, closed ordinary", liveParent, liveParent, func(h *historyRig) intake.IssueHint { return h.parentShows(liveParent, "done", true, "issue.closed", closes("ordinary")) }},
		{"never labelled, parked", middleParent, liveParent, func(h *historyRig) intake.IssueHint { return h.parentShows(middleParent, "backlog", false, "issue.updated", status) }},
		{"never labelled, closed ordinary", middleParent, liveParent, func(h *historyRig) intake.IssueHint { return h.parentShows(middleParent, "done", false, "issue.closed", closes("ordinary")) }},
		{"not recorded, parked", idleParent, "", func(h *historyRig) intake.IssueHint { return h.parentShows(idleParent, "backlog", false, "issue.updated", status) }},
		{"another project's, recorded, parked", other, "", func(h *historyRig) intake.IssueHint { return h.parentShows(other, "backlog", true, "issue.updated", status) }},
	}
	for _, p := range parents {
		for _, child := range []string{"new", "held by that stop", "held, parent known first"} {
			for _, labeled := range []bool{true, false} {
				if child != "new" && p.tree == "" {
					continue
				}
				t.Run(fmt.Sprintf("parent %s; child %s, label %t", p.name, child, labeled), func(t *testing.T) {
					t.Parallel()
					h := firstSeenUnder(t, liveParent)
					if p.key == other {
						putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: other, Tree: other, Project: "OTHER", Title: other, Repo: gcRepo,
							DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
							Rank: "A", LastDispatchSeq: 1, HandedOver: true})
						h.board.put(other, "in_progress", "", true)
					}
					h.labeled, h.parent = labeled, p.key
					h.board.mu.Lock()
					h.board.issues[xpRoot].parent, h.board.issues[xpRoot].labeled = p.key, labeled
					h.board.mu.Unlock()
					if child != "new" {
						putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: xpRoot, Tree: p.tree, Project: "LEGION", Title: xpRoot, Repo: gcRepo,
							DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
							Rank: "Y", LastDispatchSeq: h.board.revision(xpRoot), Parent: record.ParentOf(p.key), HandedOver: labeled})
					}
					wasLabeled := h.board.issues[p.key].labeled
					left := p.leaves(h)
					if child != "new" {
						notice := h.board.store(xpRoot, "issue.stopped", gcPerson, map[string]any{"by": p.key, "by_seq": h.board.revision(p.key), "cause": "backlog"})
						h.deliver(notice)
						if got := readIssue(t, h.pool, xpRoot); got.StoppedBy != p.key {
							t.Logf("premise: the notice leaves the child stopped by %q, phase %s", got.StoppedBy, got.Phase)
						}
					}
					if child == "held, parent known first" {
						h.deliver(left)
					}
					h.deliver(h.store(todoRoot))
					h.admit()
					say := func(when string) {
						got, above := readIssue(t, h.pool, xpRoot), readIssue(t, h.pool, p.key)
						line := "child not recorded"
						started := false
						if got != nil {
							started = got.StoppedBy == "" && (h.slotted() || got.ReadmittedSeq > 0 && got.Phase != phase.Done)
							line = fmt.Sprintf("tree %s phase %s status %s generation %d readmitted %d cursor %d stopped by %q slot %t", got.Tree, got.Phase, got.Status, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, got.StoppedBy, h.slotted())
						}
						up := "parent not recorded"
						if above != nil {
							up = fmt.Sprintf("parent status %s stopped by %q cursor %d of %d", above.Status, above.StoppedBy, above.LastDispatchSeq, h.board.revision(p.key))
						}
						t.Logf("WHO|%s|%s|%t|%s|started %t|%s|%s|owes %t %t|failing %q", p.name, child, labeled, when, started, line, up, h.w.owesIssueReconcile(), h.queue.owesRetry(), h.failing)
					}
					say("after its event")
					h.listTwice()
					say("after two listings")
					h.deliver(left)
					h.listTwice()
					say("the parent's event is read")
					if p.key == other {
						return
					}
					more := map[string]any{"changed": []string{"status"}}
					if h.board.issues[p.key].labeled != wasLabeled {
						more = map[string]any{"changed": []string{"status", "labels"}, "legion_label_change": "added"}
					}
					h.deliver(h.parentShows(p.key, "todo", wasLabeled, "issue.updated", more))
					h.listTwice()
					h.admit()
					say("the parent is set to todo")
				})
			}
		}
	}
}
