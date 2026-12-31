package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const aloneLinkURL = "https://github.com/acme/widgets/pull/8"

func showAloneLink(rig *issueReconcileRig, key string) {
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	if rig.client.links == nil {
		rig.client.links = map[string][]dispatch.IssueLink{}
	}
	rig.client.links[key] = append(rig.client.links[key], dispatch.IssueLink{URL: aloneLinkURL})
}

func hideAloneLinks(rig *issueReconcileRig, key string) {
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	delete(rig.client.links, key)
}

func payOwedIssueReads(t *testing.T, rig *issueReconcileRig) {
	t.Helper()
	rig.settleTaskAdmission(t)
	for range 3 {
		if !rig.w.owesIssueReconcile() {
			return
		}
		rig.w.reconcileOwed(t.Context())
		rig.settleTaskAdmission(t)
	}
}

func requireAloneLinks(t *testing.T, rig *issueReconcileRig, key string, want int, when string) {
	t.Helper()
	if got := linksOf(t, rig, key); len(got) != want {
		t.Fatalf("%s: %s holds the links %v, want %d link(s), as Dispatch shows", when, key, got, want)
	}
}

func TestAnEventThatChangesTheLinksWithAnotherFieldGivesTheRecordTheLinks(t *testing.T) {
	session := dispatch.Actor{Kind: "session", ID: "a-session"}
	for _, c := range []struct {
		name    string
		by      dispatch.Actor
		changed []string
		change  func(*dispatch.IssueSummary)
	}{
		{"links alone", aPerson, []string{"external_links"}, func(*dispatch.IssueSummary) {}},
		{"links and a new parent", aPerson, []string{"external_links", "parent"}, func(s *dispatch.IssueSummary) { p := reconcileWaiting; s.Parent = &p }},
		{"links and a session's todo", session, []string{"external_links", "status"}, func(s *dispatch.IssueSummary) { s.Status = "todo" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			showAloneLink(rig, reconcileRunning)
			event := rig.client.moveWith(t, reconcileRunning, c.changed[len(c.changed)-1], c.by, map[string]any{"changed": c.changed}, c.change)
			rig.receiveWithTaskWorker(t, event)
			rig.settleTaskAdmission(t)
			if c.by.Kind == "session" {
				got := readIssue(t, rig.w.pool, reconcileRunning)
				if got == nil || got.DispatchStatus != "in_progress" {
					t.Fatalf("after declining the session's todo, the root is %+v, want its recorded status to remain in_progress", got)
				}
			}
			requireAloneLinks(t, rig, reconcileRunning, 1, "after the delivered event, with no listing")
		})
	}
}

func TestTheBootsListingGivesARunningTodoRootTheLinkItMovesPast(t *testing.T) {
	for _, deliver := range []bool{false, true} {
		name := "the link's event is lost"
		if deliver {
			name = "the link's event comes after the boot"
		}
		t.Run(name, func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			rig.receiveWithTaskWorker(t, rig.client.move(t, reconcileRunning, "status", func(s *dispatch.IssueSummary) { s.Status = "todo" }))
			payOwedIssueReads(t, rig)
			event := rig.client.linkPullRequest(t, reconcileRunning, aloneLinkURL)
			if err := rig.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
				t.Fatalf("the boot's listing: %v", err)
			}
			rig.settleTaskAdmission(t)
			requireAloneLinks(t, rig, reconcileRunning, 1, "after the boot's listing")
			if deliver {
				rig.receiveWithTaskWorker(t, event)
				payOwedIssueReads(t, rig)
				requireAloneLinks(t, rig, reconcileRunning, 1, "after the link's own event")
			}
		})
	}
}

func TestAGapOwedWithTheReadOfAGivenUpLinkEventKeepsThatRead(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	rig.giveUp(t, rig.client.linkPullRequest(t, reconcileRunning, aloneLinkURL), 11)
	rig.w.wakeIssueReconcile(reconcileRunning)
	rig.w.wakeIssueRelist()
	rig.w.reconcileOwed(t.Context())
	rig.settleTaskAdmission(t)
	requireAloneLinks(t, rig, reconcileRunning, 1, "after one pass of the owed gap and the owed read")
}

func TestALateLinkEventLeavesTheNewerPriority(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	event := func(seq int64) intake.DispatchIssue { return intake.DispatchIssue{Key: reconcileRunning, Seq: seq} }
	rig.receiveWithTaskWorker(t, event(rig.client.showPriority(reconcileRunning, 1)))
	rig.settleTaskAdmission(t)
	showAloneLink(rig, reconcileRunning)
	link := rig.client.moveWith(t, reconcileRunning, "external_links", aPerson,
		map[string]any{"priority": 1, "resolved_priority": 1, "priority_from": nil}, func(*dispatch.IssueSummary) {})
	rig.receiveWithTaskWorker(t, event(rig.client.showPriority(reconcileRunning, 0)))
	rig.settleTaskAdmission(t)
	rig.receiveWithTaskWorker(t, link)
	payOwedIssueReads(t, rig)
	if got := readIssue(t, rig.w.pool, reconcileRunning); got.Priority != record.P0 {
		t.Fatalf("after the older link event, the record's priority is %s, want P0, the priority Dispatch shows", got.Priority)
	}
	requireAloneLinks(t, rig, reconcileRunning, 1, "after the older link event")
}

func TestAnOlderEventOfAnotherIssueLeavesTheLinkWithTheIssueDispatchShowsItOn(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	for range 4 {
		rig.client.move(t, b, "title", func(*dispatch.IssueSummary) {})
	}
	linked := rig.client.linkPullRequest(t, a, aloneLinkURL)
	hideAloneLinks(rig, a)
	unlinked := rig.client.move(t, a, "external_links", func(*dispatch.IssueSummary) {})
	taken := rig.client.linkPullRequest(t, b, aloneLinkURL)
	rig.receiveWithTaskWorker(t, taken)
	payOwedIssueReads(t, rig)
	requireAloneLinks(t, rig, b, 1, "after B's link event")
	rig.receiveWithTaskWorker(t, linked)
	requireAloneLinks(t, rig, b, 1, "immediately after A's older link event")
	requireAloneLinks(t, rig, a, 0, "immediately after A's older link event")
	payOwedIssueReads(t, rig)
	rig.receiveWithTaskWorker(t, unlinked)
	payOwedIssueReads(t, rig)
	requireAloneLinks(t, rig, b, 1, "after B's link event and then A's two older events")
	requireAloneLinks(t, rig, a, 0, "after B's link event and then A's two older events")
}
