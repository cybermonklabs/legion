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
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// TestCapacityNoticeUnadmittedParkIsRefused measures the check's first sentence on this product:
// the managing parent's todo->backlog write on its child that holds no slot is refused and leaves
// the stored status and revision exactly as they were. This product has no managing-parent park
// right at all, so the discriminating positive (parking an active child) is measured on the park
// carrier's composition, not here.
func TestCapacityNoticeUnadmittedParkIsRefused(t *testing.T) {
	f := newCapacityNoticeRig(t, "capacity-notice-unadmitted-park")
	parent := f.issue(f.home, "Managing parent", "backlog", "")
	child := f.issue(f.home, "Unadmitted child the parent tries to park", "backlog", parent.Key)
	f.admitWithApprovedSpec(f.home, parent)
	client, principal := f.architectClient(f.planTeam(f.home, parent.Key))
	if principal == "" {
		t.Fatal("missing the actual managing architect")
	}
	for i := 1; i < f.home.cfg.AdmissionCap; i++ {
		filler := f.issue(f.home, "Capacity filler "+strconv.Itoa(i), "backlog", "")
		f.admitWithApprovedSpec(f.home, filler)
	}
	seedCapacityNoticeChild(f, child)
	settled(t, f.home.d, "the unadmitted child waiting at capacity", func(s api.State) bool {
		return len(s.Admission.Active) == s.Admission.Cap && slices.Contains(s.Admission.Waiting, child.Key)
	})
	requireStandaloneUnslotted(t, f.home, child.Key)
	status, revision := capacityNoticeChildStatus(f, child.Key, parent.Key, "unadmitted-before")
	if status != "todo" {
		t.Fatalf("the park request needs a todo child, got %s", status)
	}
	t.Log("CAPACITY_NOTICE_ASSERT unadmitted-park")
	accepted, code := capacityNoticePark(f, client, child.Key, "unadmitted-parent-park")
	afterStatus, afterRevision := capacityNoticeChildStatus(f, child.Key, parent.Key, "unadmitted-after")
	if accepted || code != "STATUS_WRITE_NOT_PERMITTED" || afterStatus != "todo" || afterRevision != revision {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL unadmitted-park issue=%s accepted=%t code=%s status=%s->%s revision=%d->%d",
			child.Key, accepted, code, status, afterStatus, revision, afterRevision)
	}
	requireStandaloneUnslotted(t, f.home, child.Key)
	t.Logf("CAPACITY_NOTICE_UNADMITTED_PARK_REFUSED parent=%s principal=%s child=%s code=%s status=%s revision=%d",
		parent.Key, principal, child.Key, code, afterStatus, afterRevision)
}

func capacityNoticeChildStatus(f *composedOutside, child, parent, label string) (string, int64) {
	f.t.Helper()
	var status, managing string
	var revision int64
	if err := f.deliveryBoard().QueryRow(f.t.Context(), `select status, last_seq, parent_key from issues where key = $1`, child).
		Scan(&status, &revision, &managing); err != nil || managing != parent || revision <= 0 {
		f.t.Fatalf("%s child store read status=%s sequence=%d parent=%s: %v", label, status, revision, managing, err)
	}
	composedCapture(f.t, f.name+"-"+label+".json", map[string]any{"issue": child, "status": status, "sequence": revision, "parent": managing})
	return status, revision
}

func capacityNoticePark(f *composedOutside, client *http.Client, child, label string) (bool, string) {
	f.t.Helper()
	body := f.callWith(client, label, http.MethodPatch, "/api/v2/issues/"+child, map[string]string{"status": "backlog"},
		http.StatusOK, http.StatusForbidden, http.StatusConflict)
	var answer struct {
		Code   string `json:"code"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || (answer.Code == "" && answer.Status != "backlog") {
		f.t.Fatalf("%s could not read the actual status write: %s (%v)", label, body, err)
	}
	return answer.Code == "", answer.Code
}

// TestCapacityNoticeVerifiedCloseKeepsParentSlot has the managing parent request close of an
// admitted child whose close conditions hold, then reads the child's status, the close result and
// the parent's slot separately. Each read runs in its own subtest, so a failure in one cannot hide
// the others.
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
	if active := f.home.d.state().Admission.Active; !slices.Contains(active, parent.Key) || !slices.Contains(active, child.Key) {
		t.Fatalf("the parent and child must both hold live slots before the close: active=%v", active)
	}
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

	// Settle on the daemon's own slot effect of the close before the reads. This wait never fails
	// the test: the parent-slot read below runs whether or not the child's slot was released.
	began := time.Now()
	childReleased := false
	for deadline := began.Add(30 * time.Second); ; time.Sleep(testwait.Poll) {
		var held bool
		if err := f.home.pool.QueryRow(t.Context(), `select exists(select 1 from slots where issue = $1)`, child.Key).Scan(&held); err != nil {
			t.Fatalf("read the child's slot after the verified close: %v", err)
		}
		if !held {
			childReleased = true
			break
		}
		if time.Now().After(deadline) {
			break
		}
	}
	childDeltas := standaloneSlotDeltas(t, f.home, child.Key, watermark)
	composedCapture(t, f.name+"-child-slot-after-close.json", map[string]any{
		"child": child.Key, "original_index": childSlot.index, "released": childReleased,
		"waited_ms": time.Since(began).Milliseconds(), "transitions": len(childDeltas),
	})
	t.Logf("CAPACITY_NOTICE_OBSERVATION child-slot child=%s released=%t waited=%s transitions=%d",
		child.Key, childReleased, time.Since(began).Round(time.Millisecond), len(childDeltas))

	t.Run("status", func(t *testing.T) {
		var stored string
		if err := board.QueryRow(t.Context(), `select status from issues where key=$1`, child.Key).Scan(&stored); err != nil {
			t.Fatalf("CAPACITY_NOTICE_INCOMPLETE verified-close-status store read failed: %v", err)
		}
		served := scratchIssueOf(t, f.home.baseURL, child.Key).Status
		composedCapture(t, f.name+"-stored-child-status.json", map[string]string{"issue": child.Key, "store": stored, "api": served})
		if stored != "done" || served != "done" {
			t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL verified-close-status issue=%s store=%s api=%s", child.Key, stored, served)
		}
		t.Logf("CAPACITY_NOTICE_VERIFIED_CLOSE_STATUS issue=%s store=%s api=%s", child.Key, stored, served)
	})

	t.Run("result", func(t *testing.T) {
		var outcome, actor, disposition, markedRequest string
		var storedSequence, storedEvent int64
		if err := board.QueryRow(t.Context(), `select r.outcome, r.actor->>'id', e.payload#>>'{close,disposition}',
			e.payload#>>'{close,request_id}', e.seq, e.id from issue_close_requests r join events e
			  on e.issue_key=r.issue_key and e.seq=r.revision and e.type='issue.closed'
			where r.issue_key=$1 and r.request_id=$2`, child.Key, requestID).
			Scan(&outcome, &actor, &disposition, &markedRequest, &storedSequence, &storedEvent); err != nil {
			t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL verified-close-result issue=%s request=%s has no stored close record and event: %v", child.Key, requestID, err)
		}
		var passes int
		var standing string
		if err := board.QueryRow(t.Context(), `select count(*), coalesce(max(id::text), '') from check_results
			where check_issue_key=$1 and verdict='pass'`, child.Key).Scan(&passes, &standing); err != nil {
			t.Fatalf("CAPACITY_NOTICE_INCOMPLETE verified-close-result pass read failed: %v", err)
		}
		code, raw := dispatchAnswerAs(t, f.board.base, http.MethodGet, "/api/v2/issues/"+child.Key+"/close", nil, asPerson)
		var served composedCloseState
		if code != http.StatusOK || json.Unmarshal(raw, &served) != nil || served.Issue != child.Key {
			t.Fatalf("CAPACITY_NOTICE_INCOMPLETE verified-close-result GET /close for %s answered HTTP %d %s", child.Key, code, raw)
		}
		composedCapture(t, f.name+"-after-parent-verified-close.json", json.RawMessage(raw))
		servedDisposition := ""
		if served.Disposition != nil {
			servedDisposition = *served.Disposition
		}
		composedCapture(t, f.name+"-stored-verified-result.json", map[string]any{
			"issue": child.Key, "request": requestID, "disposition": disposition, "outcome": outcome, "actor": actor,
			"event": storedEvent, "sequence": storedSequence, "positive_pass_id": recordedID, "passes": passes,
			"standing_pass_id": standing, "api_state": served.State, "api_disposition": servedDisposition,
		})
		if outcome != "closed" || actor != principal || disposition != "verified" || markedRequest != requestID ||
			storedSequence != event.Seq || storedEvent != event.ID || served.State != "closed" || servedDisposition != "verified" ||
			passes != 1 || standing != recordedID {
			t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL verified-close-result issue=%s outcome=%s actor=%s disposition=%s request=%s event=%d sequence=%d api=%s/%s passes=%d pass=%s",
				child.Key, outcome, actor, disposition, markedRequest, storedEvent, storedSequence, served.State, servedDisposition, passes, standing)
		}
		t.Logf("CAPACITY_NOTICE_VERIFIED_CLOSE_RESULT issue=%s request=%s disposition=%s event=%d sequence=%d api=%s/%s pass=%s",
			child.Key, requestID, disposition, storedEvent, storedSequence, served.State, servedDisposition, standing)
	})

	t.Run("parent_slot", func(t *testing.T) {
		var current standaloneSlot
		err := f.home.pool.QueryRow(t.Context(), `select issue, index, admitted_at from slots where issue=$1`, parent.Key).
			Scan(&current.issue, &current.index, &current.admittedAt)
		released := errors.Is(err, pgx.ErrNoRows)
		if err != nil && !released {
			t.Fatalf("CAPACITY_NOTICE_INCOMPLETE parent-slot store read failed: %v", err)
		}
		deltas := standaloneSlotDeltas(t, f.home, parent.Key, watermark)
		live := slices.Contains(f.home.d.state().Admission.Active, parent.Key)
		parentStatus := scratchIssueOf(t, f.home.baseURL, parent.Key).Status
		composedCapture(t, f.name+"-stored-parent-slot.json", map[string]any{
			"parent": parent.Key, "released": released, "index": current.index, "admitted_at": current.admittedAt,
			"original_index": parentSlot.index, "original_admitted_at": parentSlot.admittedAt, "watermark": watermark,
			"transitions": len(deltas), "live_admission": live, "parent_status": parentStatus,
		})
		if released || current.index != parentSlot.index || !current.admittedAt.Equal(parentSlot.admittedAt) ||
			len(deltas) != 0 || !live || parentStatus == "done" || parentStatus == "backlog" {
			t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL parent-slot parent=%s released=%t before=%+v after=%+v transitions=%+v live=%t status=%s",
				parent.Key, released, parentSlot, current, deltas, live, parentStatus)
		}
		t.Logf("CAPACITY_NOTICE_VERIFIED_CLOSE_PARENT_SLOT parent=%s index=%d admitted_at=%s watermark=%d transitions=0 live=true status=%s",
			parent.Key, current.index, current.admittedAt.UTC().Format(time.RFC3339Nano), watermark, parentStatus)
	})
	if !t.Failed() {
		t.Logf("CAPACITY_NOTICE_VERIFIED_CLOSE child=%s request=%s event=%d sequence=%d parent=%s slot=%d pass=%s",
			child.Key, requestID, event.ID, event.Seq, parent.Key, parentSlot.index, recordedID)
	}
}
