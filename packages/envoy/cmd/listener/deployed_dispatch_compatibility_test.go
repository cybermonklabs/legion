package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestDeployedDispatchRequestsKeepTodaysAnswers(t *testing.T) {
	t.Parallel()
	t.Run("session and interest reads", checkDeployedDispatchReads)
	t.Run("role messages and outbox expiry", checkDeployedDispatchRoleMessages)
	t.Run("targeted messages", checkDeployedDispatchTargetedMessages)
}

func checkDeployedDispatchReads(t *testing.T) {
	const (
		liveA    = "ses_a_live"
		stalled  = "ses_b_stalled"
		stopped  = "ses_c_stopped"
		liveZ    = "ses_z_live"
		machine  = "test-machine"
		legacy   = "notifications.dispatch.issue.TEST-1"
		project  = "notifications.dispatch.issue.TEST.TEST-1"
		wildcard = "notifications.dispatch.issue.*.marker"
		broad    = "notifications.dispatch.>"
	)
	d, clock := stalledSessionsRig(t)
	register(t, d, "ses_gone", session.SessionEntry{MachineID: machine})
	clock.advance(90 * time.Second)
	stalledAt := register(t, d, stalled, session.SessionEntry{MachineID: machine})
	clock.advance(90 * time.Second)
	liveAAt := register(t, d, liveA, session.SessionEntry{MachineID: machine, Title: "A", Dir: "/work/a"})
	liveZAt := register(t, d, liveZ, session.SessionEntry{MachineID: machine})

	interests := []listenerwire.InterestRow{
		{Interest: listenerwire.Interest{SessionID: liveA, MachineID: machine, Dir: "/work/a", Topics: []string{project + ".>", legacy + ".>", "notifications.team.side.>"}, UpdatedAt: liveAAt}, LastSeen: liveAAt},
		{Interest: listenerwire.Interest{SessionID: stalled, MachineID: machine, Topics: []string{"notifications.team.stalled.>"}, UpdatedAt: stalledAt}, LastSeen: stalledAt},
		{Interest: listenerwire.Interest{SessionID: stopped, Stopped: true, Topics: []string{legacy + ".>", "notifications.team.stopped.>"}, UpdatedAt: stalledAt}},
		{Interest: listenerwire.Interest{SessionID: liveZ, MachineID: machine, Topics: []string{wildcard, "notifications.team.other.>", broad}, UpdatedAt: liveZAt}, LastSeen: liveZAt},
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
	const route = "/v1/interests/"
	whole := readFilteredQuery[[]listenerwire.InterestRow](t, get(route), route, http.StatusOK)
	if !reflect.DeepEqual(whole, interests) {
		t.Errorf("GET %s = %+v, want whole rows %+v", route, whole, interests)
	}

	path := route + "?subject=" + url.QueryEscape(legacy+subscriberSubjectSuffix)
	narrowed := readFilteredQuery[[]listenerwire.InterestRow](t, get(path), path, http.StatusOK)
	want := []listenerwire.InterestRow{interests[0], interests[2], interests[3]}
	want[0].Topics = []string{project + ".>", legacy + ".>"}
	want[1].Topics = []string{legacy + ".>"}
	want[2].Topics = []string{wildcard, broad}
	if !reflect.DeepEqual(narrowed, want) {
		t.Errorf("GET %s = %+v, want narrowed rows %+v", path, narrowed, want)
	}

	type subscriberTopics struct {
		SessionID string
		Topics    []string
		Via       string
		Removable []string
	}
	subscribers := func(rows []listenerwire.InterestRow) []subscriberTopics {
		var result []subscriberTopics
		for _, row := range rows {
			matched := matchingTopics(row.Topics, legacy)
			if len(matched) == 0 {
				continue
			}
			entry := subscriberTopics{SessionID: row.SessionID, Topics: matched, Removable: exactTopics(matched, legacy)}
			if len(entry.Removable) == 0 {
				entry.Via = matched[0]
			}
			result = append(result, entry)
		}
		return result
	}
	if got, want := subscribers(narrowed), subscribers(whole); !reflect.DeepEqual(got, want) {
		t.Errorf("Dispatch subscribers from narrowed rows = %+v, want subscribers from whole rows %+v", got, want)
	}

	path = route + liveA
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

const subscriberSubjectSuffix = ".marker"

func matchingTopics(topics []string, base string) []string {
	candidate := base + subscriberSubjectSuffix
	matched := make([]string, 0, len(topics))
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.Match(form, candidate) }) {
			matched = append(matched, topic)
		}
	}
	return matched
}

func exactTopics(topics []string, base string) []string {
	wildcard := base + ".>"
	exact := make([]string, 0, len(topics))
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return form == base || form == wildcard }) {
			exact = append(exact, topic)
		}
	}
	return exact
}

func checkDeployedDispatchRoleMessages(t *testing.T) {
	const (
		postRole   = "compat-post"
		outboxRole = "compat-outbox"
	)
	rig := newHourRig(t)
	listener := rig.listeners[0]
	useDispatchPrincipal(listener.route, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	mux := messageRoutesMux(t, listener.route, issuer, nil)
	token := issuer.token(t, rigDispatchPrincipal)

	request := dispatchRolePublish(postRole)
	answer := postMessage(mux, "publish", token, mustJSON(t, request))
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

	publish := map[string]any{"topic": contracts.RoleTopicPrefix + "compat-publish", "source": "dispatch", "message": "For the role", "idempotency_key": "compat-publish"}
	if answer := postMessage(mux, "publish", token, mustJSON(t, publish)); answer.Code != http.StatusBadRequest ||
		!strings.Contains(answer.Body.String(), `"expected":["source"]`) {
		t.Errorf("publish = %d %s, want 400 naming source", answer.Code, answer.Body.String())
	}
	assertNothingKept(t, rig.client(), "compat-publish")
	send := map[string]any{"role": "compat-send", "target_session": "ses_former_holder", "source": "dispatch", "message": "For the role", "idempotency_key": "compat-send",
		"controller_delivery": contracts.ControllerDeliveryDeliberate}
	answer = postMessage(mux, "send", token, mustJSON(t, send))
	var refusal listenerwire.RoleRefusal
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || answer.Code != http.StatusNotFound ||
		refusal.Code != listenerwire.CodeRoleNotKept || refusal.Reason != "unclaimed" || refusal.Holder != "" ||
		!strings.Contains(refusal.Error, "nothing was kept, because the send names no source_session") {
		t.Errorf("send = %d %s (%v), want 404 unclaimed with code %q and no keep", answer.Code, answer.Body.String(), err, listenerwire.CodeRoleNotKept)
	}
	assertNothingKept(t, rig.client(), "compat-send")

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

func checkDeployedDispatchTargetedMessages(t *testing.T) {
	ctx := testwait.Context(t)
	const recipient, role = "ses_dispatch_compatibility", "legion-test-controller"
	rig := newRoleRouteRig(t)
	rig.register(t, recipient, "Dispatch compatibility recipient")
	reader := rig.warm.client
	subject := contracts.LegacyAgentSubject(recipient)
	token := rig.issuer.token(t, rigDispatchPrincipal)
	rig.cold.legacyDispatchPrincipal = listenerListedSubject
	legacyToken := rig.issuer.token(t, listenerListedSubject)
	send := func(token, key string, extra map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{
			"target_session": recipient, "message": key, "source": "dispatch", "idempotency_key": key,
		}
		for field, value := range extra {
			body[field] = value
		}
		return postMessage(rig.listener, "send", token, mustJSON(t, body))
	}
	copies := func() []bus.StoredMessage {
		t.Helper()
		got, err := readStored(ctx, reader, subject)
		require.NoError(t, err)
		return got
	}

	answer := send(token, "old-direct", nil)
	requireRefusalNaming(t, "old Dispatch direct send", answer.Code, answer.Body.String(),
		http.StatusBadRequest, "controller_delivery")
	require.Empty(t, copies())

	legacySearch := map[string]any{"search_intake": true}
	answer = send(legacyToken, "old-search-without-authority", legacySearch)
	require.Equal(t, http.StatusServiceUnavailable, answer.Code, answer.Body.String())
	require.Empty(t, copies())

	js, err := jetstream.New(reader.Conn)
	require.NoError(t, err)
	stream, err := js.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	info.Config.AllowAtomicPublish = true
	_, err = js.UpdateStream(ctx, info.Config)
	require.NoError(t, err)
	gate := dispatchstore.NewControllerDeliveryGate(rig.database.Pool)
	require.NoError(t, gate.Initialize(ctx, nil))
	serveKeptControllerDelivery(t, reader, gate)
	registry, err := store.Open(t.Context(), reader.Conn, store.WithReplicas(1), store.WithControllerDeliveryClaims(reader))
	require.NoError(t, err)
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)

	answer = send(legacyToken, "old-search-to-ordinary-session", legacySearch)
	require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
	var accepted listenerwire.SendResponse
	require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &accepted))
	require.Equal(t, contracts.ControllerDeliverySearch, accepted.ControllerDelivery)

	found := copies()
	require.Len(t, found, 1)
	stored, err := stream.GetMsg(ctx, found[0].Sequence)
	require.NoError(t, err)
	var item contracts.Envelope
	require.NoError(t, json.Unmarshal(stored.Data, &item))
	require.Equal(t, "old-search-to-ordinary-session", item.PayloadSummary)
	require.Equal(t, accepted.EventID, item.EventID)
	require.Equal(t, contracts.ControllerDeliverySearch, item.ControllerDelivery)
	state, err := reader.ControllerDeliveryState(ctx, recipient)
	require.NoError(t, err)
	require.False(t, state.Controller)
	require.NotZero(t, state.Epoch)
	require.Equal(t, strconv.FormatUint(state.Epoch, 10), stored.Header.Get(bus.ControllerDeliveryEpochHeader))
	intake := &sessionRelays{cfg: *rig.cold.delivery, logger: rig.cold.delivery.logger}
	frame := bus.SessionMessage{Subject: subject, Header: stored.Header, Data: stored.Data, StreamSeq: found[0].Sequence, StoredAt: found[0].Time}
	require.Equal(t, framePasses(), intake.controllerDeliveryFrame(ctx, recipient, "", frame))

	_, claim, err := registry.SetRole(recipient, rigMachineID, role, false)
	require.NoError(t, err)
	require.Equal(t, recipient, claim.HolderSessionID)
	answer = send(legacyToken, "old-search-to-controller", legacySearch)
	require.Equal(t, http.StatusConflict, answer.Code, answer.Body.String())
	var refusal listenerwire.APIError
	require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &refusal))
	require.Equal(t, listenerwire.CodeSearchIntakeController, refusal.Code)
	require.Equal(t, frameGivesBack(), intake.controllerDeliveryFrame(ctx, recipient, "", frame))
	stillStored := copies()
	require.Len(t, stillStored, 1)
	require.Equal(t, found[0].Sequence, stillStored[0].Sequence)

	answer = send(token, "new-deliberate-to-controller", map[string]any{"controller_delivery": "deliberate"})
	require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
	require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &accepted))
	require.Equal(t, contracts.ControllerDeliveryDeliberate, accepted.ControllerDelivery)
	found = copies()
	require.Len(t, found, 2)
	stored, err = stream.GetMsg(ctx, found[1].Sequence)
	require.NoError(t, err)
	require.Empty(t, stored.Header.Get(bus.ControllerDeliveryEpochHeader))
	item = contracts.Envelope{}
	require.NoError(t, json.Unmarshal(stored.Data, &item))
	require.Equal(t, accepted.EventID, item.EventID)
	require.Equal(t, "new-deliberate-to-controller", item.PayloadSummary)
	require.Equal(t, contracts.ControllerDeliveryDeliberate, item.DispatchDeliveryClass())
	require.Empty(t, item.ControllerDelivery, "older readers must not see a guarded class on deliberately addressed mail")
	require.NotZero(t, item.DispatchDeliberate)
}

func TestDispatchWriterFloorDistinguishesTheAuthenticatedLegacyAccount(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const recipient = "ses_dispatch_writer_floor"
	rig := newRoleRouteRig(t)
	rig.register(t, recipient, "Dispatch writer floor recipient")
	subject := contracts.LegacyAgentSubject(recipient)
	current, legacy := rigDispatchPrincipal, listenerListedSubject
	currentToken := rig.issuer.token(t, current)
	legacyToken := rig.issuer.token(t, legacy)
	copies := func() []bus.StoredMessage {
		t.Helper()
		stored, err := readStored(ctx, rig.warm.client, subject)
		require.NoError(t, err)
		return stored
	}
	send := func(token, key, delivery string) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{"target_session": recipient, "source": "dispatch", "message": key, "idempotency_key": key}
		if delivery != "" {
			body["controller_delivery"] = delivery
		}
		return postMessage(rig.listener, "send", token, mustJSON(t, body))
	}

	require.ErrorContains(t, validateDispatchWriterFloor(current, current, false), "distinct")
	require.ErrorContains(t, validateDispatchWriterFloor(current, legacy, true), legacy)
	publish := func(token, role string) *httptest.ResponseRecorder {
		t.Helper()
		body := dispatchRolePublish(role)
		body.ControllerDelivery = ""
		return postMessage(rig.listener, "publish", token, mustJSON(t, body))
	}
	require.NoError(t, validateDispatchWriterFloor(current, legacy, false))
	rig.cold.legacyDispatchPrincipal = legacy
	missing := send(currentToken, "classified-writer-omits-its-class", "")
	require.Equal(t, http.StatusBadRequest, missing.Code, missing.Body.String())
	require.Empty(t, copies())
	t.Run("classless_Search_send", func(t *testing.T) {
		path := os.Getenv("ENVOY_PINNED_SEARCH_REQUEST")
		if path == "" {
			path = "testdata/pinned-search-without-gate.json.txt"
		}
		legacySearch, err := os.ReadFile(path)
		require.NoError(t, err)
		var oldRequest listenerwire.SendRequest
		require.NoError(t, json.Unmarshal(legacySearch, &oldRequest))
		require.Equal(t, recipient, oldRequest.TargetSession)
		require.Equal(t, "dispatch", oldRequest.Source)
		require.False(t, oldRequest.SearchIntake)
		require.Empty(t, oldRequest.ControllerDelivery)

		legacyReply := postMessage(rig.listener, "send", legacyToken, legacySearch)
		if stored := copies(); len(stored) != 0 {
			var item contracts.Envelope
			require.NoError(t, json.Unmarshal(stored[0].Data, &item))
			t.Errorf("the classless Search stored %d copies, the first with class %q", len(stored), item.DispatchDeliveryClass())
		}
		requireRefusalNaming(t, "the old Dispatch Search send with its gate off", legacyReply.Code, legacyReply.Body.String(),
			http.StatusBadRequest, "controller_delivery")
	})

	require.Equal(t, http.StatusBadRequest, publish(currentToken, "current-writer-no-class").Code)
	t.Run("classless_role_publish", func(t *testing.T) {
		legacyRole := publish(legacyToken, "verified-legacy-role")
		requireRefusalNaming(t, "the old Dispatch role publish without a class", legacyRole.Code, legacyRole.Body.String(),
			http.StatusBadRequest, "controller_delivery")
		assertNothingKept(t, rig.warm.client, "verified-legacy-role")
	})

	require.NoError(t, validateDispatchWriterFloor(current, "", true))
	rig.cold.legacyDispatchPrincipal = ""
	retired := send(legacyToken, "retired-legacy-direct", "")
	require.Equal(t, http.StatusForbidden, retired.Code, retired.Body.String())
	missing = send(currentToken, "classified-writer-still-missing-class", "")
	require.Equal(t, http.StatusForbidden, publish(legacyToken, "former-legacy-role").Code)
	require.Equal(t, http.StatusBadRequest, missing.Code, missing.Body.String())
	require.Empty(t, copies())
	marked := send(currentToken, "classified-deliberate", contracts.ControllerDeliveryDeliberate)
	require.Equal(t, http.StatusOK, marked.Code, marked.Body.String())
	stored := copies()
	require.Len(t, stored, 1)
	var item contracts.Envelope
	require.NoError(t, json.Unmarshal(stored[0].Data, &item))
	require.Equal(t, contracts.ControllerDeliveryDeliberate, item.DispatchDeliveryClass())
}
