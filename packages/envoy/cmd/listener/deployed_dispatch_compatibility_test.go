package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestDeployedDispatchRequestsKeepTodaysAnswers checks that requests without the new fields
// still get whole rows, the same role refusals and the same one-hour expiry notices.
func TestDeployedDispatchRequestsKeepTodaysAnswers(t *testing.T) {
	t.Parallel()
	t.Run("session and interest reads", checkDeployedDispatchReads)
	t.Run("role messages and outbox expiry", checkDeployedDispatchRoleMessages)
}

// checkDeployedDispatchReads checks the lists and the single interest read as deployed Dispatch
// calls them, with live and unresponsive sessions and a stopped interest that still has topics.
func checkDeployedDispatchReads(t *testing.T) {
	const (
		liveA   = "ses_a_live"
		stalled = "ses_b_stalled"
		stopped = "ses_c_stopped"
		liveZ   = "ses_z_live"
		machine = "test-machine"
		legacy  = "notifications.dispatch.issue.TEST-1"
		project = "notifications.dispatch.issue.TEST.TEST-1"
	)
	d, clock := stalledSessionsRig(t)
	register(t, d, "ses_gone", session.SessionEntry{MachineID: machine})
	clock.advance(90 * time.Second)
	stalledAt := register(t, d, stalled, session.SessionEntry{MachineID: machine})
	clock.advance(90 * time.Second)
	liveAAt := register(t, d, liveA, session.SessionEntry{MachineID: machine, Title: "A", Dir: "/work/a"})
	liveZAt := register(t, d, liveZ, session.SessionEntry{MachineID: machine})

	interests := []listenerwire.InterestRow{
		{Interest: listenerwire.Interest{SessionID: liveA, MachineID: machine, Dir: "/work/a", Topics: []string{project + ".>", "notifications.team.side.>"}, UpdatedAt: liveAAt}, LastSeen: liveAAt},
		{Interest: listenerwire.Interest{SessionID: stalled, MachineID: machine, Topics: []string{"notifications.team.stalled.>"}, UpdatedAt: stalledAt}, LastSeen: stalledAt},
		{Interest: listenerwire.Interest{SessionID: stopped, Stopped: true, Topics: []string{legacy + ".>", "notifications.team.stopped.>"}, UpdatedAt: stalledAt}},
		{Interest: listenerwire.Interest{SessionID: liveZ, MachineID: machine, Topics: []string{"notifications.team.other.>"}, UpdatedAt: liveZAt}, LastSeen: liveZAt},
	}
	kv := rawInterestBucket(t, d.client)
	for _, row := range interests {
		raw, err := json.Marshal(row.Interest)
		if err != nil {
			t.Fatalf("encode interest %s: %v", row.SessionID, err)
		}
		if _, err := kv.Put(row.SessionID, raw); err != nil {
			t.Fatalf("store interest %s: %v", row.SessionID, err)
		}
	}
	testwait.Eventually(t, "the interest watcher to read the last row", func() bool {
		_, ok := d.registry.Cached(liveZ)
		return ok
	})
	routes := v1Routes(t, d)
	get := func(path string) *http.Response {
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		return response.Result()
	}
	for _, tc := range []struct {
		path string
		want []listenerwire.InterestRow
	}{
		{"/v1/interests/", interests},
		{"/v1/interests/?subject=" + url.QueryEscape(legacy+".marker"), []listenerwire.InterestRow{interests[0], interests[2]}},
	} {
		got := readFilteredQuery[[]listenerwire.InterestRow](t, get(tc.path), tc.path, http.StatusOK)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("GET %s = %+v, want whole rows %+v", tc.path, got, tc.want)
		}
	}
	path := "/v1/interests/" + liveA
	if got := readFilteredQuery[listenerwire.InterestRow](t, get(path), path, http.StatusOK); !reflect.DeepEqual(got, interests[0]) {
		t.Errorf("GET %s = %+v, want the whole row %+v", path, got, interests[0])
	}

	for _, tc := range []struct {
		path string
		want []listenerwire.InterestRow
	}{
		{"/v1/sessions", []listenerwire.InterestRow{interests[0], interests[3]}},
		{"/v1/sessions?include=unresponsive", []listenerwire.InterestRow{interests[0], interests[1], interests[3]}},
	} {
		got := readFilteredQuery[[]listenerwire.SessionInfo](t, get(tc.path), tc.path, http.StatusOK)
		if len(got) != len(tc.want) {
			t.Fatalf("GET %s = %+v, want %d rows", tc.path, got, len(tc.want))
		}
		for i, row := range got {
			want := tc.want[i]
			state := session.Live
			if want.SessionID == stalled {
				state = session.Unresponsive
			}
			if row.SessionID != want.SessionID || row.State != state || row.LastSeen != want.LastSeen ||
				row.MachineID != machine || row.Dir != want.Dir || !slices.Equal(row.Topics, want.Topics) ||
				row.Roles == nil || len(row.Roles) != 0 || row.Port != 0 || (row.SessionID == liveA && row.Title != "A") {
				t.Errorf("GET %s row %d = %+v, want %s session for interest %+v", tc.path, i, row, state, want)
			}
		}
	}
}

// checkDeployedDispatchRoleMessages sends the bodies Dispatch already uses and moves the walk
// across the default deadline, which the post delivery and the outbox copy both depend on.
func checkDeployedDispatchRoleMessages(t *testing.T) {
	const (
		postRole   = "compat-post"
		outboxRole = "compat-outbox"
	)
	rig := newHourRig(t)
	listener := rig.listeners[0]
	useDispatchPrincipal(listener.route, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	mux := keepForMux(t, listener.route, issuer, nil)
	token := issuer.token(t, rigDispatchPrincipal)

	request := dispatchRolePublish(postRole)
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	answer := keepForRequest(mux, "publish", token, body)
	var kept listenerwire.PublishResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil || answer.Code != http.StatusAccepted ||
		!kept.Kept || kept.KeptReason != "unclaimed" || kept.EventID == "" || kept.Topic != request.Topic ||
		kept.Source != "dispatch" || kept.SourceSession != "" || kept.DedupeKey != bus.PublishDedupePrefix+request.IdempotencyKey ||
		kept.SourceEventID != bus.DispatchPostEventID(deliveredPost) || kept.Holder != "" || kept.Recipient != "" {
		t.Fatalf("post publish = %d %s (%v), want 202 kept for the unclaimed role", answer.Code, answer.Body.String(), err)
	}
	post := rig.copyOf(postRole, kept.EventID)
	if want := post.stored.Add(time.Hour).UnixMilli(); kept.KeptUntil != want {
		t.Fatalf("kept_until = %d, want one hour after store time (%d)", kept.KeptUntil, want)
	}

	for _, tc := range []struct {
		route, role, code string
		fields            map[string]any
	}{
		{"publish", "compat-publish", "", map[string]any{"topic": contracts.RoleTopicPrefix + "compat-publish"}},
		{"send", "compat-send", listenerwire.CodeRoleNotKept, map[string]any{"role": "compat-send", "target_session": "ses_former_holder"}},
	} {
		tc.fields["source"], tc.fields["message"], tc.fields["idempotency_key"] = "dispatch", "For the role", tc.role
		answer := keepForRequest(mux, tc.route, token, keepForBody(t, tc.fields))
		var refusal listenerwire.RoleRefusal
		if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || answer.Code != http.StatusNotFound ||
			refusal.Code != tc.code || refusal.Reason != "unclaimed" || refusal.Holder != "" ||
			!strings.Contains(refusal.Error, "nothing was kept, because the "+tc.route+" names no source_session") {
			t.Errorf("%s = %d %s (%v), want 404 unclaimed with code %q and no keep", tc.route, answer.Code, answer.Body.String(), err, tc.code)
		}
		assertNothingKept(t, rig.client(), tc.role)
	}

	outbox := rig.keepAttempt(outboxRole, outboxCopy(outboxRole, "ses_outbox_sender", "A Dispatch event for the role"), 2)
	for _, tc := range []struct {
		role    string
		copy    laneCopy
		kind    bus.KeptCopyKind
		attempt int
	}{
		{postRole, post, bus.KeptCopyDispatchDelivery, 1},
		{outboxRole, outbox, bus.KeptCopyOutbox, 2},
	} {
		raw, err := rig.client().JS().GetMsg(bus.Stream, tc.copy.sequence)
		if err != nil {
			t.Fatalf("read kept copy headers for %s: %v", tc.role, err)
		}
		if _, present := raw.Header[bus.KeptKeepForHeader]; present {
			t.Errorf("%s: legacy kept copy carries %s", tc.role, bus.KeptKeepForHeader)
		}
		rig.settle(tc.role)
		deadline := tc.copy.stored.Add(time.Hour)
		rig.holdClock(deadline.Add(-time.Millisecond))
		rig.sweep()
		if notices := rig.expiryNotices(tc.role); len(notices) != 0 {
			t.Fatalf("%s: expiry notices inside the hour = %+v, want none", tc.role, notices)
		}
		after := deadline.Add(time.Millisecond)
		rig.holdClock(after)
		rig.sweep()
		notices := rig.expiryNotices(tc.role)
		if len(notices) != 1 {
			t.Fatalf("%s: expiry notices after one hour = %+v, want one", tc.role, notices)
		}
		notice := notices[0]
		assertNoticeOf(t, notice, tc.role, tc.copy, tc.attempt, deadline, after)
		if got := notice.notice.CopyKind(); got != tc.kind || notice.notice.ForwardUnconfirmed {
			t.Errorf("%s: notice = %+v, want kind %v and no unconfirmed forward", tc.role, notice.notice, tc.kind)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(notice.stored.Data, &fields); err != nil {
			t.Fatal(err)
		}
		if _, present := fields["keep_for"]; present {
			t.Errorf("%s: legacy expiry notice carries keep_for: %s", tc.role, notice.stored.Data)
		}
	}
	if letters := rig.envoyLetters(); len(letters) != 0 {
		t.Errorf("legacy Dispatch expiries stored dead letters %+v, want none", letters)
	}
}
