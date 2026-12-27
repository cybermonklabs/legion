//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type standaloneSlot struct {
	issue      string
	index      int
	admittedAt time.Time
}

func readStandaloneSlot(t *testing.T, r *personHandoverRig, issue string) standaloneSlot {
	t.Helper()
	var slot standaloneSlot
	if err := r.pool.QueryRow(t.Context(), `select issue, index, admitted_at from slots where issue = $1`, issue).
		Scan(&slot.issue, &slot.index, &slot.admittedAt); err != nil || slot.issue != issue || slot.index < 0 || slot.admittedAt.IsZero() {
		t.Fatalf("read original slot for %s: %+v (%v)", issue, slot, err)
	}
	return slot
}

func standaloneSlotWatermark(t *testing.T, r *personHandoverRig) int64 {
	t.Helper()
	var mark int64
	if err := r.pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox_written`).Scan(&mark); err != nil || mark <= 0 {
		t.Fatalf("outbox capture has no real initial watermark: %d (%v)", mark, err)
	}
	return mark
}

type slotDelta struct {
	old *string
	new *string
}

func standaloneSlotDeltas(t *testing.T, r *personHandoverRig, issue string, watermark int64) []slotDelta {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select change->>'old', change->>'new'
		from outbox_written, lateral jsonb_array_elements(payload->'changes') change
		where id > $1 and kind = $2 and payload->>'issue' = $3 and change->>'field' = 'slot' order by id`,
		watermark, string(record.OutboxKindStateChange), issue)
	if err != nil {
		t.Fatalf("read slot change capture for %s: %v", issue, err)
	}
	defer rows.Close()
	var deltas []slotDelta
	for rows.Next() {
		var delta slotDelta
		if err := rows.Scan(&delta.old, &delta.new); err != nil {
			t.Fatalf("scan slot change for %s: %v", issue, err)
		}
		deltas = append(deltas, delta)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read every slot change for %s: %v", issue, err)
	}
	return deltas
}

func requireStandaloneParentSlot(t *testing.T, r *personHandoverRig, parent string, original standaloneSlot, watermark int64, checkpoint string) {
	t.Helper()
	current := readStandaloneSlot(t, r, parent)
	if current.issue != original.issue || current.index != original.index || !current.admittedAt.Equal(original.admittedAt) {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL parent-slot %s: parent %s changed its slot: before=%+v after=%+v", checkpoint, parent, original, current)
	}
	// The no-transition read below is meaningful only if the same capture saw the parent's own grant.
	captured := standaloneSlotDeltas(t, r, parent, 0)
	granted := slices.ContainsFunc(captured, func(delta slotDelta) bool {
		return delta.old == nil && delta.new != nil && *delta.new == strconv.Itoa(original.index)
	})
	t.Logf("CAPACITY_NOTICE_SUBJECT claim=parent-slot-capture checkpoint=%s parent=%s size=%d granted=%t", checkpoint, parent, len(captured), granted)
	if !granted {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=parent-slot-capture checkpoint=%s parent=%s: %d captured slot changes, none grants slot %d",
			checkpoint, parent, len(captured), original.index)
	}
	if deltas := standaloneSlotDeltas(t, r, parent, watermark); len(deltas) != 0 {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL parent-slot %s: parent %s had %d slot transitions after marker %d", checkpoint, parent, len(deltas), watermark)
	}
	if stop := r.issue(parent); stop.Status == "done" || stop.Status == "backlog" {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL parent-slot %s: the managing parent stopped: %+v", checkpoint, stop)
	}
	t.Logf("STANDALONE_CANCEL_PARENT_SLOT checkpoint=%s parent=%s index=%d admitted_at=%s watermark=%d changes=0",
		checkpoint, parent, original.index, original.admittedAt.UTC().Format(time.RFC3339Nano), watermark)
}

func requireStandaloneChildRelease(t *testing.T, r *personHandoverRig, child string, original standaloneSlot, watermark int64) {
	t.Helper()
	var stillHeld bool
	if err := r.pool.QueryRow(t.Context(), `select exists(select 1 from slots where issue = $1)`, child).Scan(&stillHeld); err != nil || stillHeld {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL child-slot-release read the released child slot %s: still held=%t (%v)", child, stillHeld, err)
	}
	deltas := standaloneSlotDeltas(t, r, child, watermark)
	if len(deltas) != 1 || deltas[0].old == nil || *deltas[0].old != strconv.Itoa(original.index) || deltas[0].new != nil {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL child-slot-release the slot trace did not see exactly one release of original child %s's slot %d: %+v", child, original.index, deltas)
	}
	t.Logf("STANDALONE_CANCEL_SLOT_CONTROL child=%s released_index=%d watermark=%d releases=1", child, original.index, watermark)
}

//nolint:paralleltest // The composed runtime owns its process fixtures and evidence directory.
func TestComposedStandaloneCancellationOfAChildWaitingForCapacity(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	f := newComposedOutside(t, "standalone-waiting-child")
	f.home.cfg.AdmissionCap = 1
	parent := f.issue(f.home, "Managing parent uses the only available slot", "backlog", "")
	child := f.issue(f.home, "Unfinished child waiting for capacity", "backlog", parent.Key)
	legacy := f.issue(f.other, "Legacy blocker depends on the queued child", "backlog", "")
	typed := f.issue(f.other, "Typed task depends on the queued child's delivery", "backlog", "")
	consumer := composedTeam{rig: f.other}
	f.selectAs("waiting-child-legacy-plan", consumer, legacy.Key, uuid.NewString(),
		composedPlanBody("default", "", 0, composedOutsideTask("dependent")), http.StatusOK)
	f.other.patch(legacy.Key, asPerson, map[string]any{"blocked_by": []string{child.Key}})
	f.other.approve(legacy.PrimaryArtifactID)
	f.other.addLabel(legacy.Key, asPerson, "legion")
	f.selectAs("waiting-child-typed-plan", consumer, typed.Key, uuid.NewString(), composedPlanBody("owner",
		f.document(typed.Key, "dependent", "independent"), 1,
		composedOutsideTask("dependent", "dispatch://"+child.Key), composedTaskAs("independent", "tester")), http.StatusOK)
	f.sourceApp(f.other)
	f.home.boot()
	f.other.boot()
	recordOutboxWrites(t, f.home.pool)
	f.admitWithApprovedSpec(f.home, parent)
	team := f.planTeam(f.home, parent.Key)
	f.admitWithApprovedSpec(f.other, typed)
	independent := f.worker(f.other, typed.Key, claim.RoleTester)
	f.assertStart(independent, typed.Key, f.workflow("waiting-child-independent", typed.Key).slot(t, "independent"))
	// The waiting child holds a real outside attempt, so the no-delivery read after the close iterates at least one attempt.
	executing := f.team(f.other, "Other team holding the waiting child's outside task")
	f.home.approve(child.PrimaryArtifactID)
	f.ownerPlan("waiting-child-plan", child.Key, f.document(child.Key, "outside"), 1, composedOutsideTask("outside"))
	outsideSlot := f.workflow("waiting-child-before-outside-take", child.Key).slot(t, "outside")
	if !outsideSlot.Ready || outsideSlot.Attempt != "" {
		t.Fatalf("the waiting child's outside task is not available: %+v", outsideSlot)
	}
	grant := f.requireDaemonTaskTake("waiting-child-outside-take", executing, child.Key, outsideSlot)
	outside := f.worker(f.other, child.Key, claim.RoleImplementer)
	if outside.start.Attempt != grant.Attempt || outside.start.Task != outsideSlot.Key || outside.start.TeamIssue != executing.issue {
		t.Fatalf("the waiting child's outside worker is not from the actual take: %+v / %+v", grant, outside.start)
	}
	legacyTodo := f.other.setStatus(legacy.Key, "todo")
	f.other.applied(f.other.newestEvent(legacy.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == legacyTodo.LastSeq }))
	f.home.approve(child.PrimaryArtifactID)
	f.home.addLabel(child.Key, asPerson, "legion")
	f.home.setStatus(child.Key, "todo")
	state, _ := settled(t, f.home.d, "the exact child in the sole-slot parent's capacity queue", func(s api.State) bool {
		return s.Admission.Cap == 1 && slices.Equal(s.Admission.Active, []string{parent.Key}) &&
			slices.Contains(s.Admission.Waiting, child.Key)
	})
	if waits, blocked := blockedOn(state, child.Key); blocked && len(waits) != 0 {
		t.Fatalf("child %s is waiting on blockers as well as capacity: %v", child.Key, waits)
	}
	queued := f.home.issue(child.Key)
	if queued.Status != "todo" || queued.Parent == nil || *queued.Parent != parent.Key {
		t.Fatalf("the queued child is not the parent's open todo: %+v", queued)
	}
	requireStandaloneUnslotted(t, f.home, child.Key)
	homeLaunches := f.workerRuntimes[f.home].launchesFor(parent.Key)
	t.Logf("CAPACITY_NOTICE_SUBJECT claim=waiting-child-home-launches size=%d runtime=%s control_issue=%s",
		len(homeLaunches), f.home.cfg.Project, parent.Key)
	if len(homeLaunches) == 0 {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=waiting-child-home-launches runtime=%s control_issue=%s", f.home.cfg.Project, parent.Key)
	}
	if count := len(f.workerRuntimes[f.home].launchesFor(child.Key)); count != 0 {
		t.Fatalf("the waiting child already launched %d workers", count)
	}
	parentSlot := readStandaloneSlot(t, f.home, parent.Key)
	watermark := standaloneSlotWatermark(t, f.home)
	if grants := standaloneSlotDeltas(t, f.home, parent.Key, 0); !slices.ContainsFunc(grants, func(delta slotDelta) bool {
		return delta.old == nil && delta.new != nil && *delta.new == strconv.Itoa(parentSlot.index)
	}) {
		t.Fatal("the slot capture did not observe the actual managing parent's initial grant")
	}
	requireStandaloneLegacyHeld(f, legacy.Key, child.Key, "before-waiting-child-close")
	requireStandaloneDependentHeld(f, typed.Key, child.Key, "before-waiting-child-close")
	t.Logf("STANDALONE_CANCEL_WAITING child=%s revision=%d parent=%s capacity=%d parent_slot=%d",
		child.Key, queued.LastSeq, parent.Key, state.Admission.Cap, parentSlot.index)

	client, principal := f.architectClient(team)
	requestID := uuid.NewString()
	const reason = "This waiting child will not deliver its work."
	t.Log("CAPACITY_NOTICE_ASSERT waiting-child-close")
	closed := f.callWith(client, "cancel-the-capacity-queued-child", http.MethodPost, "/api/v2/issues/"+child.Key+"/close", map[string]any{
		"request_id": requestID, "expected_revision": queued.LastSeq, "reason": reason,
	}, http.StatusOK, http.StatusBadRequest, http.StatusForbidden, http.StatusConflict, http.StatusUnprocessableEntity,
		http.StatusInternalServerError, http.StatusServiceUnavailable)
	var closedReply composedCloseRecord
	if err := json.Unmarshal(closed, &closedReply); err != nil || closedReply.Outcome != "closed" || closedReply.RequestID != requestID {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL waiting-child-close the parent's reason-bearing close of %s was not accepted: %s (%v)", child.Key, closed, err)
	}
	event := f.home.newestEvent(child.Key, "issue.closed", func(event scratchEvent) bool { return event.Seq > queued.LastSeq })
	var closeBody struct {
		Close struct {
			RequestID string       `json:"request_id"`
			Kind      string       `json:"disposition"`
			Reason    string       `json:"reason"`
			Actor     scratchActor `json:"actor"`
		} `json:"close"`
	}
	if err := json.Unmarshal(event.Payload, &closeBody); err != nil || closeBody.Close.RequestID != requestID ||
		closeBody.Close.Reason != reason || closeBody.Close.Actor.ID != principal || closeBody.Close.Actor.Kind != "session" || closeBody.Close.Kind != "cancelled" {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL waiting-child-close-event waiting-child event does not match the committed request %s: %s (%v)", requestID, event.Payload, err)
	}
	f.home.applied(event)
	settled(t, f.home.d, "the cancelled child removed from the actual admission queue", func(s api.State) bool {
		return !slices.Contains(s.Admission.Waiting, child.Key)
	})
	requireStandaloneUnslotted(t, f.home, child.Key)
	requireStandaloneParentSlot(t, f.home, parent.Key, parentSlot, watermark, "after-waiting-child-close")
	board, err := pgx.Connect(testwait.Context(t), f.board.database)
	if err != nil {
		t.Fatalf("read the isolated Dispatch store: %v", err)
	}
	defer board.Close(t.Context())
	var status, outcome, storedReason, actor string
	var passes int
	if err := board.QueryRow(t.Context(), `select i.status, c.outcome, c.reason, c.actor->>'id',
		(select count(*) from check_results r where (r.issue_key = i.key or r.check_issue_key = i.key) and r.verdict = 'pass')
		from issues i join issue_close_requests c on c.issue_key = i.key where i.key = $1 and c.request_id = $2`, child.Key, requestID).
		Scan(&status, &outcome, &storedReason, &actor, &passes); err != nil || status != "done" || outcome != "closed" ||
		storedReason != reason || actor != principal || passes != 0 {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL waiting-child-stored-close waiting-child stored status=%s outcome=%s reason=%q actor=%s passes=%d: %v", status, outcome, storedReason, actor, passes, err)
	}
	t.Logf("CAPACITY_NOTICE_SUBJECT claim=waiting-child-pass-count size=1 issue=%s request=%s", child.Key, requestID)
	view := r36FoldSnapshot(f, "waiting-child-no-delivery", child.Key)
	t.Logf("CAPACITY_NOTICE_SUBJECT claim=waiting-child-attempts size=%d issue=%s", len(view.Attempts), child.Key)
	if len(view.Attempts) == 0 {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=waiting-child-attempts issue=%s", child.Key)
	}
	if !slices.ContainsFunc(view.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.ID == grant.Attempt }) {
		t.Fatalf("the no-delivery read lost the waiting child's outside attempt %s: %+v", grant.Attempt, view.Attempts)
	}
	if view.Revision < event.Seq ||
		slices.ContainsFunc(view.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.Delivered || attempt.PassStands }) {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL waiting-child-delivery waiting child has missing close revision or recorded delivery: %+v", view)
	}
	requireStandaloneLegacyHeld(f, legacy.Key, child.Key, "after-waiting-child-close")
	requireStandaloneDependentHeld(f, typed.Key, child.Key, "after-waiting-child-close")
	t.Logf("STANDALONE_CANCEL_WAITING_OBSERVED child=%s request=%s issue_event=%d sequence=%d status=%s passes=%d legacy=%s typed=%s",
		child.Key, requestID, event.ID, event.Seq, status, passes, legacy.Key, typed.Key)
}

//nolint:paralleltest // The positive control owns both daemon fixtures and its evidence directory.
func TestComposedStandaloneDependencyDeliveryControl(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	composedWholeIssueDeliveryWithIdentity(t, "standalone-protected-delivery-control", false, standaloneOriginalRepoID)
	t.Log("STANDALONE_CANCEL_DELIVERY_CONTROL both dependent readers accepted exact protected delivery")
}

// requireStandaloneCreditVisible reads the attempt surface the waiting child's no-delivery check reads
// and requires the named attempts of a genuinely delivered source to hold delivery and a standing pass.
func requireStandaloneCreditVisible(f *composedOutside, label, issue string, attempts ...string) {
	t := f.t
	t.Helper()
	view := r36FoldSnapshot(f, label, issue)
	if len(attempts) == 0 {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=%s issue=%s: no attempt named", label, issue)
	}
	var delivered, standing []string
	for _, attempt := range view.Attempts {
		if attempt.Delivered {
			delivered = append(delivered, attempt.ID)
		}
		if attempt.PassStands {
			standing = append(standing, attempt.ID)
		}
	}
	t.Logf("CAPACITY_NOTICE_CREDIT_VISIBLE claim=%s issue=%s attempts=%d delivered=%v pass_stands=%v want=%v",
		label, issue, len(view.Attempts), delivered, standing, attempts)
	for _, want := range attempts {
		if !slices.Contains(delivered, want) || !slices.Contains(standing, want) {
			t.Fatalf("CAPACITY_NOTICE_INCOMPLETE credit-not-observable %s: the no-delivery surface shows no credit for delivered attempt %s of %s: delivered=%v pass_stands=%v, want it on both",
				label, want, issue, delivered, standing)
		}
	}
}

func requireStandaloneUnslotted(t *testing.T, r *personHandoverRig, issue string) {
	t.Helper()
	var slotted bool
	if err := r.pool.QueryRow(t.Context(), `select exists(select 1 from slots where issue = $1)`, issue).Scan(&slotted); err != nil || slotted {
		t.Fatalf("issue %s expected no persisted slot, has_slot=%t (%v)", issue, slotted, err)
	}
}

func requireStandaloneLegacyHeld(f *composedOutside, dependent, source, label string) {
	t := f.t
	t.Helper()
	var view struct {
		Issue     string                      `json:"issue"`
		Admission *dispatch.WorkflowAdmission `json:"admission"`
	}
	raw := f.callWith(f.clients[f.other], label+"-legacy", http.MethodGet, "/api/v2/issues/"+dependent+"/workflow", nil, http.StatusOK)
	if err := json.Unmarshal(raw, &view); err != nil || view.Issue != dependent || view.Admission == nil ||
		view.Admission.Eligible || !slices.Equal(view.Admission.BlockedBy, []string{source}) {
		t.Fatalf("%s %s: stored legacy dependency on %s is missing or released: %s (%v)", capacityNoticeHeldMarker(label, "legacy-dependent-held"), label, source, raw, err)
	}
	if len(f.other.d.state().Admission.Active) >= f.other.cfg.AdmissionCap {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE %s: the legacy dependent's daemon has no spare capacity", label)
	}
	requireStandaloneUnslotted(t, f.other, dependent)
}

// capacityNoticeHeldMarker names a held-dependency failure for the capacity-notice driver: before
// the close it is an unmet precondition; at or after the close it is the product claim.
func capacityNoticeHeldMarker(label, claim string) string {
	if strings.HasPrefix(label, "before") {
		return "CAPACITY_NOTICE_INCOMPLETE precondition-" + claim
	}
	return "CAPACITY_NOTICE_PRODUCT_FAIL " + claim
}
