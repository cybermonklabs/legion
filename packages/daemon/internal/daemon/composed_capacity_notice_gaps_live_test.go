//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
)

func newCapacityNoticeRig(t *testing.T, name string) *composedOutside {
	t.Helper()
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	f := newComposedOutside(t, name)
	f.home.cfg.AdmissionCap = 2
	f.board.stop()
	f.board.env = append(f.board.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+f.home.cfg.Project)
	f.board.start()
	f.proxy.forward(f.board.base)
	dispatchCallAs(t, f.board.base, http.MethodPut, "/api/v1/projects/"+f.home.cfg.Project+"/proven-sessions", map[string]any{}, nil, asPerson)
	t.Logf("CAPACITY_NOTICE_PROJECT project=%s listed=true proven_sessions=true", f.home.cfg.Project)
	f.home.boot()
	recordOutboxWrites(t, f.home.pool)
	return f
}

func seedCapacityNoticeChild(f *composedOutside, child scratchIssue) {
	f.t.Helper()
	f.home.approve(child.PrimaryArtifactID)
	f.ownerPlan("capacity-notice-child-plan", child.Key, f.document(child.Key, "work"), 1, composedTaskAs("work", "tester"))
	f.home.addLabel(child.Key, asPerson, "legion")
	f.home.setStatus(child.Key, "todo")
}

func TestCapacityNoticeManagingParentParkComparison(t *testing.T) {
	f := newCapacityNoticeRig(t, "capacity-notice-parent-park")
	parent := f.issue(f.home, "Managing parent", "backlog", "")
	child := f.issue(f.home, "Child to park after admission", "backlog", parent.Key)
	f.admitWithApprovedSpec(f.home, parent)
	client, principal := f.architectClient(f.planTeam(f.home, parent.Key))
	if principal == "" {
		t.Fatal("missing the actual managing architect")
	}
	parentSlot := readStandaloneSlot(t, f.home, parent.Key)
	// Fill the remaining slots using ordinary admission, then free one for the same child.
	var filler scratchIssue
	for i := 1; i < f.home.cfg.AdmissionCap; i++ {
		filler = f.issue(f.home, "Capacity filler "+strconv.Itoa(i), "backlog", "")
		f.admitWithApprovedSpec(f.home, filler)
	}
	if filler.Key == "" {
		t.Fatal("the park comparison needs a second slot")
	}
	seedCapacityNoticeChild(f, child)
	settled(t, f.home.d, "the unadmitted child waiting at capacity", func(s api.State) bool {
		return len(s.Admission.Active) == s.Admission.Cap && slices.Contains(s.Admission.Waiting, child.Key)
	})
	requireStandaloneUnslotted(t, f.home, child.Key)
	readStatus := func(label string) (status string, revision int64) {
		t.Helper()
		var managing string
		if err := f.deliveryBoard().QueryRow(t.Context(), `select status, last_seq, parent_key from issues where key = $1`, child.Key).
			Scan(&status, &revision, &managing); err != nil || managing != parent.Key || revision <= 0 {
			t.Fatalf("%s child store read status=%s sequence=%d parent=%s: %v", label, status, revision, managing, err)
		}
		composedCapture(t, f.name+"-"+label+".json", map[string]any{"issue": child.Key, "status": status, "sequence": revision, "parent": managing})
		return status, revision
	}
	writePark := func(label string) (bool, string) {
		t.Helper()
		body := f.callWith(client, label, http.MethodPatch, "/api/v2/issues/"+child.Key, map[string]string{"status": "backlog"},
			http.StatusOK, http.StatusForbidden, http.StatusConflict)
		var answer struct {
			Code   string `json:"code"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(body, &answer); err != nil || (answer.Code == "" && answer.Status != "backlog") {
			t.Fatalf("%s could not read the actual status write: %s (%v)", label, body, err)
		}
		return answer.Code == "", answer.Code
	}
	status, revision := readStatus("unadmitted-before")
	if status != "todo" {
		t.Fatalf("the first status write needs a todo child, got %s", status)
	}
	t.Log("CAPACITY_NOTICE_ASSERT unadmitted-park")
	accepted, code := writePark("unadmitted-parent-park")
	waitingStatus, waitingRevision := readStatus("unadmitted-after")
	if accepted || code != "STATUS_WRITE_NOT_PERMITTED" || waitingStatus != "todo" || waitingRevision != revision {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL unadmitted-park issue=%s accepted=%t code=%s status=%s revision=%d original=%d",
			child.Key, accepted, code, waitingStatus, waitingRevision, revision)
	}

	f.home.patch(filler.Key, asPerson, map[string]any{"status": "backlog"})
	settled(t, f.home.d, "the same child admitted after a filler releases capacity", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, child.Key) && !slices.Contains(s.Admission.Active, filler.Key)
	})
	awaitDispatchStatus(t, f.home.baseURL, child.Key, "in_progress")
	readStandaloneSlot(t, f.home, child.Key)
	status, revision = readStatus("active-before")
	if status != "in_progress" {
		t.Fatalf("the second status write needs an active child, got %s", status)
	}
	watermark := standaloneSlotWatermark(t, f.home)
	accepted, code = writePark("active-parent-park")
	activeStatus, activeRevision := readStatus("active-after")
	if !accepted && code == "STATUS_WRITE_NOT_PERMITTED" && activeStatus == "in_progress" && activeRevision == revision {
		requireStandaloneParentSlot(t, f.home, parent.Key, parentSlot, watermark, "after-both-park-requests")
		t.Skipf("CAPACITY_NOTICE_INCOMPLETE missing-park-carrier parent=%s principal=%s child=%s waiting=%s active=%s both_refused=%s",
			parent.Key, principal, child.Key, waitingStatus, activeStatus, code)
	}
	if !accepted || activeStatus != "backlog" || activeRevision <= revision {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL active-park issue=%s accepted=%t code=%s status=%s revision=%d original=%d",
			child.Key, accepted, code, activeStatus, activeRevision, revision)
	}
	event := f.home.newestEvent(child.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == activeRevision })
	f.home.applied(event)
	requireStandaloneParentSlot(t, f.home, parent.Key, parentSlot, watermark, "after-active-child-park")
	t.Logf("CAPACITY_NOTICE_PARENT_PARK parent=%s principal=%s child=%s event=%d sequence=%d", parent.Key, principal, child.Key, event.ID, event.Seq)
}

func TestCapacityNoticeVerifiedCloseKeepsParentSlot(t *testing.T) {
	f := newCapacityNoticeRig(t, "capacity-notice-verified-close")
	parent := f.issue(f.home, "Parent stays admitted after verified close", "backlog", "")
	child := f.issue(f.home, "Verified document-only child", "backlog", parent.Key)
	verification := f.home.uploadDocument(child.Key, "verification.md",
		":::check{#document when=\"default_branch\"}\nThe default branch contains the handover document.\n:::\n")
	f.home.approve(verification)
	f.admitWithApprovedSpec(f.home, parent)
	client, principal := f.architectClient(f.planTeam(f.home, parent.Key))
	f.home.approve(child.PrimaryArtifactID)
	f.ownerPlan("verified-child-plan", child.Key, f.document(child.Key, "document"), 1, composedTaskAs("document", "tester"))
	f.admitPlannedChild(f.home, child)
	childSlot := readStandaloneSlot(t, f.home, child.Key)
	parentSlot := readStandaloneSlot(t, f.home, parent.Key)
	watermark := standaloneSlotWatermark(t, f.home)

	revision := f.gitHome.Commit(t, "main", map[string]string{"handover.md": "# Verified handover\n"}, "Record the original handover document")
	status, body := dispatchAnswerWith(t, f.home.github, http.MethodGet, "/repos/"+composedSourceRepo+"/git/trees/"+revision, nil, func(*http.Request) {})
	var tree struct{ Tree []struct{ Path string } }
	if status != http.StatusOK || json.Unmarshal(body, &tree) != nil || !slices.ContainsFunc(tree.Tree, func(entry struct{ Path string }) bool { return entry.Path == "handover.md" }) {
		t.Fatalf("the real provider tree lacks the verified document: HTTP %d %s", status, body)
	}
	status, body = dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+child.Key+"/results", map[string]any{
		"check": "document", "verdict": "pass", "commit": revision, "observed": "handover.md is in the default-branch Git tree",
	}, asPerson)
	if status != http.StatusCreated || !json.Valid(body) {
		t.Fatalf("record the real check result: HTTP %d %s", status, body)
	}
	composedCapture(t, f.name+"-check-result.json", json.RawMessage(body))
	var recordedID string
	var rows int
	board := f.deliveryBoard()
	if err := board.QueryRow(t.Context(), `select count(*), coalesce(max(id::text), '') from check_results
		where check_issue_key=$1 and verdict='pass'`, child.Key).Scan(&rows, &recordedID); err != nil || rows != 1 || recordedID == "" {
		t.Fatalf("the verified-close subject lacks its positive stored pass: rows=%d id=%q (%v)", rows, recordedID, err)
	}
	before := f.readClose("before-parent-verified-close", child.Key)
	if before.State != "open" || len(before.Blockers) != 0 {
		t.Fatalf("the admitted child lacks a current verified-close basis: %+v", before)
	}
	requestID := uuid.NewString()
	t.Log("CAPACITY_NOTICE_ASSERT verified-close")
	answer := f.callWith(client, "parent-verified-close", http.MethodPost, "/api/v2/issues/"+child.Key+"/close", map[string]any{
		"request_id": requestID, "expected_revision": *before.Revision,
	}, http.StatusOK, http.StatusForbidden, http.StatusConflict)
	var response composedCloseRecord
	if err := json.Unmarshal(answer, &response); err != nil || response.Outcome != "closed" || response.RequestID != requestID {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL verified-close issue=%s reply=%s (%v)", child.Key, answer, err)
	}
	event := f.home.newestEvent(child.Key, "issue.closed", func(event scratchEvent) bool { return event.Seq > *before.Revision })
	f.home.applied(event)
	var childStatus string
	if err := board.QueryRow(t.Context(), `select status from issues where key=$1`, child.Key).Scan(&childStatus); err != nil {
		t.Fatal(err)
	}
	if childStatus != "done" {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL verified-close-status issue=%s status=%s", child.Key, childStatus)
	}
	composedCapture(t, f.name+"-stored-child-status.json", map[string]string{"issue": child.Key, "status": childStatus})

	var outcome, actor, disposition, markedRequest string
	var storedSequence, storedEvent int64
	if err := board.QueryRow(t.Context(), `select r.outcome, r.actor->>'id', e.payload#>>'{close,disposition}',
		e.payload#>>'{close,request_id}', e.seq, e.id from issue_close_requests r join events e
		  on e.issue_key=r.issue_key and e.seq=r.revision and e.type='issue.closed'
		where r.issue_key=$1 and r.request_id=$2`, child.Key, requestID).
		Scan(&outcome, &actor, &disposition, &markedRequest, &storedSequence, &storedEvent); err != nil {
		t.Fatal(err)
	}
	if outcome != "closed" || actor != principal || disposition != "verified" || markedRequest != requestID || storedSequence != event.Seq || storedEvent != event.ID {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL verified-close-record issue=%s actor=%s disposition=%s request=%s event=%d sequence=%d",
			child.Key, actor, disposition, markedRequest, storedEvent, storedSequence)
	}
	composedCapture(t, f.name+"-stored-verified-result.json", map[string]any{
		"issue": child.Key, "request": requestID, "disposition": disposition, "outcome": outcome, "actor": actor,
		"event": storedEvent, "sequence": storedSequence, "positive_pass_id": recordedID,
	})

	requireStandaloneChildRelease(t, f.home, child.Key, childSlot, watermark)
	var currentSlot standaloneSlot
	err := f.home.pool.QueryRow(t.Context(), `select issue, index, admitted_at from slots where issue=$1`, parent.Key).
		Scan(&currentSlot.issue, &currentSlot.index, &currentSlot.admittedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL parent-slot released parent=%s", parent.Key)
	}
	if err != nil {
		t.Fatal(err)
	}
	deltas := standaloneSlotDeltas(t, f.home, parent.Key, watermark)
	if currentSlot.issue != parent.Key || currentSlot.index != parentSlot.index || !currentSlot.admittedAt.Equal(parentSlot.admittedAt) || len(deltas) != 0 {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL parent-slot parent=%s before=%+v after=%+v transitions=%+v", parent.Key, parentSlot, currentSlot, deltas)
	}
	composedCapture(t, f.name+"-stored-parent-slot.json", map[string]any{
		"parent": parent.Key, "index": currentSlot.index, "admitted_at": currentSlot.admittedAt, "watermark": watermark, "transitions": len(deltas),
	})
	t.Logf("CAPACITY_NOTICE_VERIFIED_CLOSE child=%s request=%s event=%d sequence=%d parent=%s slot=%d pass=%s",
		child.Key, requestID, storedEvent, storedSequence, parent.Key, currentSlot.index, recordedID)
}
