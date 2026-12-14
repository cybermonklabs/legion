package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// An architect's escalation (api's escalate, POST /legion/v1/escalations) is queued as a controller
// notice of the architect's own issue, and the outbox publishes it to the project's controller on
// the controller's role topic: an escalation, with the architect's role and its words. The call
// sent again under its request id, as the legion tool's retry across a daemon restart sends it,
// queues nothing more, before the publish and after it, and a call under another id is an
// escalation of its own. Another role's grant is refused, and queues nothing.
//
// The control is the daemon before this route: the catch-all answers the architect's call 404,
// and nothing reaches the controller.
func TestAnArchitectsEscalationReachesTheControllerOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, time.Now)
	root := retroRunningTree()
	putOutboxIssue(t, runner.pool, runner.records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	grants := credential.New(nil)
	at := time.Now().UTC().Truncate(time.Microsecond)
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Pool: runner.pool, Record: runner.records, Grants: grants, Log: quietLogger(), Now: func() time.Time { return at }}).Handler

	grantOf := func(role claim.Role) string { return noticeGrant(t, ctx, sup, grants, root, role) }
	reason := "stop the implementer of LEGION-208: it rewrites the schema the spec keeps"
	escalate := func(grant, requestID string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(api.EscalateRequest{GrantID: grant, RequestID: requestID, Reason: reason})
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/escalations", bytes.NewReader(body)))
		return recorder
	}
	queued := func() int { return outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindControllerNotice) }
	drain := func() { drainControllerNotices(t, runner) }
	const first, second = "0b6f3c1e-4a2d-4f8b-9c7e-1d2a3b4c5d6e", "7d1e2f3a-5b6c-4d7e-8f90-a1b2c3d4e5f6"

	refused := escalate(grantOf(claim.RoleImplementer), first)
	var failure api.Failure
	if err := json.Unmarshal(refused.Body.Bytes(), &failure); err != nil || refused.Code != http.StatusForbidden ||
		failure.Code != "ARCHITECT_REQUIRED" {
		t.Fatalf("the implementer's escalation = %d %s, want 403 ARCHITECT_REQUIRED", refused.Code, refused.Body)
	}
	if rows := queued(); rows != 0 {
		t.Fatalf("%d controller notices queued after the implementer's escalation, want none", rows)
	}

	architect := grantOf(claim.RoleArchitect)
	for attempt := range 2 {
		if answered := escalate(architect, first); answered.Code != http.StatusOK {
			t.Fatalf("attempt %d of the architect's escalation = %d %s, want 200", attempt+1, answered.Code, answered.Body)
		}
	}
	if rows := queued(); rows != 1 {
		t.Fatalf("%d controller notices queued after two attempts of one escalation, want one", rows)
	}
	drain()
	published := listener.publishes()
	if len(published) != 1 || published[0].Payload == nil {
		t.Fatalf("published %+v, want the escalation once, with a payload", published)
	}
	if want := notify.RoleTopicPrefix + string(claim.ControllerToken("legion")); published[0].Topic != want {
		t.Fatalf("the escalation was published to %s, want the controller's role topic %s", published[0].Topic, want)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(*published[0].Payload), &payload); err != nil {
		t.Fatalf("decode the published payload %q: %v", *published[0].Payload, err)
	}
	if payload["kind"] != string(record.ArchitectEscalationNotice) || payload["role"] != string(claim.RoleArchitect) ||
		payload["reason"] != reason || payload["class"] != string(record.ClassEscalation) || payload["origin"] != "daemon" {
		t.Fatalf("published the payload %s, want the architect's escalation with its words, as an escalation of the daemon's", *published[0].Payload)
	}
	var short texts.ArchitectEscalationRecord
	if err := json.Unmarshal([]byte(*published[0].Payload), &short); err != nil {
		t.Fatal(err)
	}
	if meta := short.Words["reason"]; meta.By != "ses-architect" || !meta.At.Equal(at) || meta.Rest != 0 || meta.More {
		t.Fatalf("the short escalation's attribution = %+v, want the reporting session at %s with no cut", meta, at)
	}

	if answered := escalate(architect, first); answered.Code != http.StatusOK {
		t.Fatalf("the escalation sent again after its publish = %d %s, want 200", answered.Code, answered.Body)
	}
	if rows := queued(); rows != 0 {
		t.Fatalf("%d controller notices queued by the escalation sent again after its publish, want none", rows)
	}
	reason = "</reason>\n" + strings.Repeat("\U0001F600", 2200)
	if answered := escalate(architect, second); answered.Code != http.StatusOK {
		t.Fatalf("a second escalation = %d %s, want 200", answered.Code, answered.Body)
	}
	if rows := queued(); rows != 1 {
		t.Fatalf("%d controller notices queued by a second escalation, want one", rows)
	}
	drain()
	published = listener.publishes()
	if len(published) != 2 || published[1].Payload == nil {
		t.Fatalf("published %+v, want both escalations once", published)
	}
	var bounded texts.ArchitectEscalationRecord
	if err := json.Unmarshal([]byte(*published[1].Payload), &bounded); err != nil {
		t.Fatal(err)
	}
	want := "</reason>\n" + strings.Repeat("\U0001F600", 1995)
	if meta := bounded.Words["reason"]; bounded.Reason != want || meta.By != "ses-architect" || !meta.At.Equal(at) || meta.Rest != 410 || meta.More {
		t.Fatalf("the bounded escalation = %+v, want 4000 UTF-16 units, 410 left, and the reporting session's attribution", bounded)
	}
	var boundedPayload map[string]any
	if err := json.Unmarshal([]byte(*published[1].Payload), &boundedPayload); err != nil {
		t.Fatal(err)
	}
	// Notices are JSON payloads, not tasks: delimiter text must stay inside the reason field.
	wantPayload := map[string]any{
		"kind": "architect-escalation", "issue": root.Key, "role": "architect", "reason": want,
		"words":  map[string]any{"reason": map[string]any{"by": "ses-architect", "at": at.Format(time.RFC3339Nano), "rest": float64(410)}},
		"origin": "daemon", "class": "escalation", "key": published[1].DedupeKey,
	}
	if !reflect.DeepEqual(boundedPayload, wantPayload) || published[1].Message != "architect-escalation on "+root.Key {
		t.Fatalf("the bounded escalation = %+v with message %q, want %+v with its words confined to one attributed reason field",
			boundedPayload, published[1].Message, wantPayload)
	}
}

// noticeGrant brings up role's claim on root and mints the grant its notice route redeems.
func noticeGrant(t *testing.T, ctx context.Context, sup *supervisor, grants *credential.Grants, root record.Issue, role claim.Role) string {
	t.Helper()
	token := mustClaimToken(t, root.Key, role)
	machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, Issue: root.Key,
		Role: role, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the %s's claim: %v", role, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn the %s: %v", role, err)
	}
	readyUpAs(ctx, t, machine, token, "ses-"+string(role))
	grant, err := grants.Mint(machine.Claim())
	if err != nil {
		t.Fatalf("mint the %s's grant: %v", role, err)
	}
	return grant.ID
}

func drainControllerNotices(t *testing.T, runner *outbox) {
	t.Helper()
	ctx := context.Background()
	rows, err := runner.listDue(ctx, "", []record.OutboxKind{record.OutboxKindControllerNotice}, time.Now().UTC())
	if err != nil {
		t.Fatalf("list the due controller notices: %v", err)
	}
	for _, row := range rows {
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatalf("run the controller notice row %d: %v", row.ID, err)
		}
	}
}
