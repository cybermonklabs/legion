package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func contextRouteWorkSnapshot(t *testing.T, h *harness) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(t.Context(), `select 'claim:' || row_to_json(c)::text from claims c
		union all select 'task:' || row_to_json(d)::text from pending_task_deliveries d order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestClaimContextAuthenticatesItsSessionAndAcknowledgesOnlyContext(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	owner := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	other := newLiveClaim(t, h, "LEGION-209", claim.RoleTester)
	takeTask(t, h, owner.token, "outbox:entry-7", "test the change", 7, 1)
	c := machineOf(t, owner).Claim()
	c.EndedWork = supervise.EndedWork{At: stillClock{}.Now(), Cause: "the previous process ended", Turn: true, Reported: true, Generation: 1}
	if err := h.store.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	h.supervisor.restart(t, owner.token)
	if c := machineOf(t, owner).Claim(); c.Pending == nil || c.ServingEntry() != 7 || !c.EndedWork.Tells() {
		t.Fatalf("case needs pending work, served entry 7 and an untold loss: %+v", c)
	}
	put := func(id int64, token claim.Token, content string) {
		t.Helper()
		if err := store.PutWakeContext(ctx, h.store.Pool(), store.WakeContext{ID: id, Claim: token,
			Issue: "LEGION-208", Role: claim.RoleTester, WakeKind: pods.WakeRoleMessage, EventID: "event-" + strconv.FormatInt(id, 10),
			Content: content, Recovery: json.RawMessage(`{"op":"start"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	put(10, owner.token, "owner's later context")
	put(2, owner.token, "owner's earlier context")
	put(3, other.token, "foreign context")
	before := contextRouteWorkSnapshot(t, h)
	beforeClaim := machineOf(t, owner).Claim()
	valid := ContextRequest{ClaimToken: owner.token, SessionID: owner.session, Secret: owner.secret}
	readIDs := func(token claim.Token) []int64 {
		t.Helper()
		rows, err := store.ReadWakeContexts(ctx, h.store.Pool(), token)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]int64, len(rows))
		for i, row := range rows {
			ids[i] = row.ID
		}
		return ids
	}
	for _, tc := range []struct {
		name   string
		change func(*ContextRequest)
		status int
	}{
		{"missing claim", func(r *ContextRequest) { r.ClaimToken = "" }, http.StatusBadRequest},
		{"unknown claim", func(r *ContextRequest) { r.ClaimToken = "no-such-claim" }, http.StatusForbidden},
		{"wrong claim", func(r *ContextRequest) { r.ClaimToken = other.token }, http.StatusForbidden},
		{"missing session", func(r *ContextRequest) { r.SessionID = "" }, http.StatusBadRequest},
		{"wrong session", func(r *ContextRequest) { r.SessionID = other.session }, http.StatusForbidden},
		{"missing secret", func(r *ContextRequest) { r.Secret = "" }, http.StatusBadRequest},
		{"wrong secret", func(r *ContextRequest) { r.Secret = other.secret }, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := valid
			req.Saved = []string{"2", "10", "3"}
			tc.change(&req)
			rec := h.request(http.MethodPost, "/legion/v1/claims/context", req, nil)
			for _, content := range []string{"owner's earlier context", "owner's later context", "foreign context"} {
				if strings.Contains(rec.Body.String(), content) {
					t.Fatalf("unauthenticated context request disclosed %q: %s", content, rec.Body)
				}
			}
			if rec.Code != tc.status {
				t.Fatalf("unauthenticated context request = %d %s, want %d", rec.Code, rec.Body, tc.status)
			}
			if ids := readIDs(owner.token); !slices.Equal(ids, []int64{2, 10}) {
				t.Fatalf("refusal acknowledged owner context: %v", ids)
			}
			if ids := readIDs(other.token); !slices.Equal(ids, []int64{3}) {
				t.Fatalf("refusal acknowledged foreign context: %v", ids)
			}
		})
	}
	for _, id := range []string{"", "0", "-1", "+2", "02", "2.0", "9223372036854775808"} {
		req := valid
		req.Saved = []string{"2", id}
		rec := h.request(http.MethodPost, "/legion/v1/claims/context", req, nil)
		if rec.Code != http.StatusBadRequest || !slices.Equal(readIDs(owner.token), []int64{2, 10}) {
			t.Fatalf("saved %q = %d %s, want atomic refusal without acknowledging 2", id, rec.Code, rec.Body)
		}
	}
	rec := h.request(http.MethodPost, "/legion/v1/claims/context", valid, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("context read = %d %s", rec.Code, rec.Body)
	}
	var answer ContextResponse
	decodeInto(t, rec, &answer)
	want := ContextResponse{Contexts: []WakeContext{
		{ID: "2", Content: "owner's earlier context", WakeKind: pods.WakeRoleMessage, EventID: "event-2"},
		{ID: "10", Content: "owner's later context", WakeKind: pods.WakeRoleMessage, EventID: "event-10"},
	}}
	if !reflect.DeepEqual(answer, want) {
		t.Fatalf("context read = %+v, want ordered own rows %+v", answer, want)
	}
	for range 2 {
		req := valid
		req.Saved = []string{"10", "10", "3", "999"}
		rec := h.request(http.MethodPost, "/legion/v1/claims/context", req, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("context save = %d %s", rec.Code, rec.Body)
		}
		var got ContextResponse
		decodeInto(t, rec, &got)
		if !reflect.DeepEqual(got.Contexts, want.Contexts[:1]) || !slices.Equal(readIDs(other.token), []int64{3}) {
			t.Fatalf("save changed more than own context 10: %+v, foreign %v", got, readIDs(other.token))
		}
	}
	if after := contextRouteWorkSnapshot(t, h); !reflect.DeepEqual(before, after) {
		t.Fatalf("context requests changed claim, task or loss state: before %v, after %v", before, after)
	}
	if after := machineOf(t, owner).Claim(); !reflect.DeepEqual(after, beforeClaim) {
		t.Fatalf("context acknowledgement changed live claim: before %+v, after %+v", beforeClaim, after)
	}
	if lines := h.serverLog.lines("level=INFO", "api: a host acknowledged a wake context", "issue=LEGION-208", "role=tester", "wakeKind=role_message", "contextId=10", "eventId=event-10"); len(lines) != 1 {
		t.Fatalf("actual acknowledgement logs = %q, want exactly one metadata-only line; log %s", lines, h.serverLog.String())
	}
	if strings.Contains(h.serverLog.String(), "owner's later context") {
		t.Fatal("context content reached the acknowledgement log")
	}

	failed := newLiveClaim(t, h, "LEGION-210", claim.RoleTester)
	put(20, failed.token, "failed claim context")
	refused, outcome := h.turnOutcome(claim.TurnOutcomeRequest{ClaimToken: failed.token, SessionID: failed.session, Secret: failed.secret,
		Generation: h.stored(failed.token).Generation, Sequence: 1, Outcome: claim.TurnRefused, Message: "400 the provider refused the turn",
		HTTPStatus: http.StatusBadRequest, Unprompted: true})
	if refused.Code != http.StatusOK || !outcome.Failed {
		t.Fatalf("failed-claim fixture = %d %+v, want a failed claim", refused.Code, outcome)
	}
	rec = h.request(http.MethodPost, "/legion/v1/claims/context", ContextRequest{ClaimToken: failed.token, SessionID: failed.session, Secret: failed.secret, Saved: []string{"20"}}, nil)
	wantRefusal(t, rec, claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	if ids := readIDs(failed.token); !slices.Equal(ids, []int64{20}) {
		t.Fatalf("failed claim bypassed context authentication: %v", ids)
	}
}

func TestWakeContextResponseGolden(t *testing.T) {
	golden(t, "wake-context.json", ContextResponse{Contexts: []WakeContext{
		{ID: "12", Content: "The idle release explanation, with the review entry.", WakeKind: pods.WakeRoleMessage, EventID: "original-event"},
		{ID: "20", Content: "The original message was unavailable.", WakeKind: pods.WakeFollowedTopic},
	}})
}
