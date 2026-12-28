package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func leaderEntry(t *testing.T, rig *privateRig, sessionID string) session.SessionEntry {
	t.Helper()
	entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), sessionID)
	if err != nil || !found {
		t.Fatalf("read %s's entry: found %t, %v", sessionID, found, err)
	}
	return entry
}

func TestARefusedRoleClaimLeavesTheSessionsCredential(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const holder, claimant = "ses_claim_holder", "ses_claim_refused"
	holding := rig.namedToken(holder, "PUB")
	requireStatus(t, rig.subscribe(t, holding, holder), http.StatusOK, "the holder's registration")
	requireStatus(t, rig.claimAs(t, holding, holder, "lead-reviewer"), http.StatusOK, "the holder's claim")
	requireStatus(t, rig.subscribe(t, rig.namedToken(claimant, "PRIV"), claimant), http.StatusOK, "the claimant's registration")
	claiming := rig.personToken(claimant, "INFRA")
	refused := rig.call(t, http.MethodPost, claiming, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"lead-reviewer","soft":true}`, claimant))
	requireStatus(t, refused, http.StatusConflict, "the claimant's soft claim of the held role")
	if entry := leaderEntry(t, rig, claimant); !slices.Equal(entry.Projects, []string{"PRIV"}) || !entry.BrokerToken || !entry.CredentialRecorded() {
		t.Errorf("after the refused claim the entry reads projects %v, broker token %t, recorded %t; want the registration's [PRIV], true, recorded",
			entry.Projects, entry.BrokerToken, entry.CredentialRecorded())
	}
	requireStatus(t, rig.claimAs(t, claiming, claimant, "free-reviewer"), http.StatusOK, "the claimant's hard claim of a free role")
	if entry := leaderEntry(t, rig, claimant); !slices.Equal(entry.Projects, []string{"INFRA"}) || !entry.BrokerToken || !entry.CredentialRecorded() {
		t.Errorf("control: after the landed claim the entry reads projects %v, broker token %t, recorded %t; want the claim's [INFRA], true, recorded",
			entry.Projects, entry.BrokerToken, entry.CredentialRecorded())
	}
}

func TestAStoppedSessionIsJudgedByTheScopeOfItsLastBrokerClaim(t *testing.T) {
	t.Parallel()
	const claimant = "ses_claimed_then_stopped"
	setUp := func(t *testing.T, private bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		requireStatus(t, rig.subscribe(t, rig.namedToken(claimant, "PUB"), claimant), http.StatusOK, "the registration")
		requireStatus(t, rig.claimAs(t, rig.personToken(claimant, "PRIV"), claimant, "lead-reviewer"), http.StatusOK, "the broker claim")
		requireStatus(t, stopSession(t, rig.mux, claimant, ""), http.StatusOK, "the clean stop")
		testwait.Eventually(t, "the stopped session's record naming its claim's scope", func() bool {
			record, recorded := rig.deps.known.Get(claimant)
			return recorded && record.ScopeRecorded() && slices.Equal(record.ScopeProjects(), []string{"PRIV"})
		})
		if private {
			rig.makePrivate(t, "PRIV")
		}
		return rig
	}
	path := "/v1/registry/" + claimant + "?include=stopped"
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		requireStatus(t, rig.call(t, http.MethodGet, rig.namedToken(privIntruder, "INFRA"), path, ""), http.StatusNotFound, "the INFRA token's read")
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		requireStatus(t, rig.call(t, http.MethodGet, rig.namedToken(privIntruder, "INFRA"), path, ""), http.StatusOK, "the INFRA token's read")
	})
}

func TestTheAnswerOfARoleClaimsUnwrittenRecordNamesNoSession(t *testing.T) {
	t.Parallel()
	const role, claimant = "lead-reviewer", "ses_fault_claimant"
	refused := takeoverUnrecordedError{previous: privOwner, err: fmt.Errorf("publish %s: %w", bus.TakeoverSubject(role, privOwner, "attempt1"), bus.ErrStreamFull)}
	unanswered := takeoverUnrecordedError{previous: privOwner, err: fmt.Errorf("publish %s: nothing answered", bus.TakeoverSubject(role, privOwner, "attempt2"))}
	contended := fmt.Errorf("%w: role %s", store.ErrRoleClaimContended, role)
	inRole := " (role " + role + ")"
	for _, row := range []struct {
		name string
		text string
		want string
	}{
		{"a refused takeover record", takeoverRefusalText(refused, role), errTakeoverUnrecorded.Error() + inRole},
		{"an unanswered takeover record", takeoverRefusalText(unanswered, role), busUnansweredPrefix + ": " + errTakeoverUnrecorded.Error() + inRole},
		{"a contended claim (control)", takeoverRefusalText(contended, role), contended.Error()},
		{"an unwritten handover record", handoverRefusalText(fmt.Errorf("%w: write %s", errHandoverUnrecorded, bus.HandoverSubject(role, privOwner, claimant)), role), errHandoverUnrecorded.Error() + inRole},
		{"a handover whose principals could not be read", handoverRefusalText(fmt.Errorf("%w: read the principal %s last registered as", errHandoverUnjudged, privOwner), role), errHandoverUnjudged.Error() + inRole},
	} {
		if row.text != row.want {
			t.Errorf("%s: the answer reads %q, want %q", row.name, row.text, row.want)
		}
	}
}

func requireClaimFaultAnswered(t *testing.T, recorder *httptest.ResponseRecorder, logs, code, text, role, previous, claimant, failure string) {
	t.Helper()
	var answer listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" || answer.Code != code || answer.Error != text {
		t.Errorf("the claim answered %d (Retry-After %q) %s; want 503 with Retry-After 1, the code %s and the text %q", recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), code, text)
	}
	for _, sessionID := range []string{previous, claimant} {
		if strings.Contains(recorder.Body.String(), sessionID) {
			t.Errorf("the answer %s names %s, want no session: it carries no epoch", recorder.Body.String(), sessionID)
		}
	}
	for line := range strings.Lines(logs) {
		var record struct {
			Role     string `json:"role"`
			Previous string `json:"previous_session_id"`
			Claimant string `json:"session_id"`
			Error    string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Role == role && record.Previous == previous && record.Claimant == claimant && strings.Contains(record.Error, failure) {
			return
		}
	}
	t.Errorf("no log line names role %s, the session %s it is taken from, the claimant %s and %q, so nobody can tell what failed:\n%s", role, previous, claimant, failure, logs)
}

func TestAHandedOffRolePublishNamesNoRecipientThePrivateRuleHides(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const hidden, shown = "ses_handed_priv", "ses_handed_pub"
	registerScoped(t, rig.deps.known, "named:PRIV:agent@example.com", []string{"PRIV"}, hidden)
	registerScoped(t, rig.deps.known, "named:PUB:agent@example.com", []string{"PUB"}, shown)
	send := &roleSend{d: rig.deps, ctx: t.Context(), private: &privateHold{named: []string{"INFRA"}, source: listedCopy("PRIV")}}
	if got := send.shownRecipient(hidden); got != "" {
		t.Errorf("the hand-off to PRIV's session names recipient %q, want none", got)
	}
	if got := send.shownRecipient(shown); got != shown {
		t.Errorf("control: the hand-off to PUB's session names recipient %q, want %s", got, shown)
	}
	unheld := &roleSend{d: rig.deps, ctx: t.Context()}
	if got := unheld.shownRecipient(hidden); got != hidden {
		t.Errorf("control: a send the rule does not hold names recipient %q, want %s", got, hidden)
	}
}

// TestARoleMessageTooLargeToHandOffNamesNoSessionThePrivateRuleHides holds the publish route's 413 for
// a role message whose hand-off to a Legion daemon does not fit: it names the stopped session only to
// a caller whose token names that session's private project.
func TestARoleMessageTooLargeToHandOffNamesNoSessionThePrivateRuleHides(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const agent = "ses_handed_priv"
	entry := legionAgentEntry(agent, "INFRA-204", "implementer")
	withLegionAgent(t, rig.deps, entry)
	registerScoped(t, rig.deps.known, "named:PRIV:agent@example.com", []string{"PRIV"}, agent)
	rig.deps.handoff.client, rig.deps.delivery.logger = setupPublishTestClientOn(t, rig.url, bus.WithMaxPayloadCap(2048)), rig.harness.config.logger
	rig.rebuildRoutes()
	rig.makePrivate(t, "PRIV")
	for _, caller := range []struct {
		session, project string
		names            bool
	}{{"ses_handed_infra_caller", "INFRA", false}, {"ses_handed_priv_caller", "PRIV", true}} {
		token := rig.namedToken(caller.session, caller.project)
		requireStatus(t, rig.subscribe(t, token, caller.session), http.StatusOK, "the registration of "+caller.session)
		body := fmt.Sprintf(`{"topic":%q,"source":"agent","source_session":%q,"message":%q}`, contracts.RoleTopicPrefix+entry.RoleToken, caller.session, strings.Repeat("m", 4096))
		answer := rig.call(t, http.MethodPost, token, "/v1/messages/publish", body)
		if answer.Code != http.StatusRequestEntityTooLarge || strings.Contains(answer.Body.String(), agent) != caller.names {
			t.Errorf("%s's role message answered %d %s; want 413, and the session named: %t", caller.session, answer.Code, answer.Body.String(), caller.names)
		}
	}
	if lines := linesIn(rig.harness.logs.String(), "listener's legion hand-off of a role message failed; its answer names no session", map[string]any{"level": "WARN", "holder_session_id": agent}); len(lines) != 1 {
		t.Errorf("the listener logged %v, want one WARN line naming %s, for the answer that hides it", lines, agent)
	}
}

func TestASuccessorReadNamesNoSuccessorItCouldNotCheck(t *testing.T) {
	t.Parallel()
	const start, privStart, successor = "ses_succ_start", "ses_succ_priv_start", "ses_succ_unreadable"
	setUp := func(t *testing.T, readable bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		const principal = "named:INFRA:fleet@example.com"
		registerScoped(t, rig.deps.known, principal, []string{"PUB"}, start, successor)
		registerScoped(t, rig.deps.known, principal, []string{"PRIV"}, privStart)
		writeHandoverRecords(t, rig.harness.client,
			bus.HandoverSubject("lead-reviewer", start, successor),
			bus.HandoverSubject("lead-reviewer", privStart, successor))
		if !readable {
			kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kv.Put(successor, []byte("not a record")); err != nil {
				t.Fatal(err)
			}
		}
		rig.makePrivate(t, "PRIV")
		return rig
	}
	read := func(rig *privateRig, session string) (listenerwire.SessionSuccessors, int, string) {
		answer := rig.call(t, http.MethodGet, rig.namedToken(privIntruder, "INFRA"), "/v1/sessions/"+session+"/successors", "")
		var read listenerwire.SessionSuccessors
		if answer.Code == http.StatusOK {
			if err := json.Unmarshal(answer.Body.Bytes(), &read); err != nil {
				t.Fatalf("decode %s: %v", answer.Body.String(), err)
			}
		}
		return read, answer.Code, answer.Body.String() + " Retry-After=" + answer.Header().Get("Retry-After")
	}
	t.Run("unreadable", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		_, code, body := read(rig, start)
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "Retry-After=1") || strings.Contains(body, successor) {
			t.Errorf("the read of %s answered %d %s, want the retryable 503 naming no successor", start, code, body)
		}
		answer, code, body := read(rig, privStart)
		if code != http.StatusOK || len(answer.Successors) != 0 {
			t.Errorf("the read of PRIV's %s answered %d %s, want no successors", privStart, code, body)
		}
	})
	t.Run("readable (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		answer, code, body := read(rig, start)
		if code != http.StatusOK || !slices.Equal(answer.Successors, []string{successor}) {
			t.Errorf("the read of %s answered %d %s, want [%s]", start, code, body, successor)
		}
	})
	t.Run("the shared bearer reads the cause", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		answer := rig.callShared(t, http.MethodGet, "/v1/sessions/"+start+"/successors", "")
		if answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), successor) {
			t.Errorf("the shared bearer's read of %s answered %d %s, want the 503 naming the successor it could not check", start, answer.Code, answer.Body.String())
		}
	})
	t.Run("a session id the bus refuses keeps its 400", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		for name, call := range map[string]func(path string) int{
			"the shared bearer": func(path string) int { return rig.callShared(t, http.MethodGet, path, "").Code },
			"a token naming PRIV": func(path string) int {
				return rig.call(t, http.MethodGet, rig.personToken(privIntruder, "INFRA", "PRIV"), path, "").Code
			},
		} {
			if code := call("/v1/sessions/ses:bad/successors"); code != http.StatusBadRequest {
				t.Errorf("%s's read of ses:bad answered %d, want 400", name, code)
			}
		}
	})
}

func TestASuccessorsFailedVisibilityCheckNamesNoSuccessor(t *testing.T) {
	t.Parallel()
	logger := logging.New("test")
	check := fmt.Errorf("read the known-session record of session ses_succ_hidden: %w", session.ErrKnownSessionsUnavailable)
	for _, row := range []struct {
		name     string
		err      error
		sanitize bool
		status   int
		names    bool
	}{
		{"a broker token's read", check, true, http.StatusServiceUnavailable, false},
		{"a service credential's read (control)", check, false, http.StatusServiceUnavailable, true},
	} {
		answered := successorFailure(logger, "ses_succ_start", successorUnchecked{err: row.err}, row.sanitize)
		recorder := httptest.NewRecorder()
		writePrivateHoldError(recorder, answered)
		if recorder.Code != row.status || strings.Contains(recorder.Body.String(), "ses_succ_hidden") != row.names {
			t.Errorf("%s: answered %d %s, want %d naming the successor: %t", row.name, recorder.Code, recorder.Body.String(), row.status, row.names)
		}
	}
	recorder := httptest.NewRecorder()
	writePrivateHoldError(recorder, errPrivateProjectsUnknown)
	if !strings.Contains(recorder.Body.String(), "private_projects_unknown") {
		t.Errorf("control: a list the listener cannot read answered %d %s, want private_projects_unknown", recorder.Code, recorder.Body.String())
	}
}

func TestPrivateFramesOfDispatchAnnouncementsAndListenerLanes(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the registry's copy of the session", func() bool {
		entry, err := rig.deps.sessions.Get(payloadSession)
		return err == nil && entry.BrokerToken
	})
	started := "notifications.dispatch.server.started"
	dispatchOn := func(subject, payload string) []byte {
		fields := map[string]any{"topic": subject, "source": "dispatch"}
		if payload != "" {
			fields["payload"] = payload
		}
		frame, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	dispatch := func(payload string) []byte { return dispatchOn(started, payload) }
	producerFrame, err := os.ReadFile("../../../daemon/internal/intake/testdata/dispatch/server-started.json")
	if err != nil {
		t.Fatal(err)
	}
	var producer contracts.Envelope
	if err := json.Unmarshal(producerFrame, &producer); err != nil {
		t.Fatal(err)
	}
	var producerFields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(producer.Payload), &producerFields); err != nil {
		t.Fatal(err)
	}
	if producer.Topic != started || producer.Source != "dispatch" || len(producerFields) != 4 {
		t.Fatalf("the producer fixture is not a four-field Dispatch announcement: %+v", producer)
	}
	for _, key := range []string{"emits", "emits_fields"} {
		var entries []string
		if err := json.Unmarshal(producerFields[key], &entries); err != nil || len(entries) == 0 {
			t.Fatalf("the producer fixture's %s must be a nonempty list: %s (%v)", key, producerFields[key], err)
		}
	}
	announcement := func(emits, emitsFields string) string {
		fields := map[string]json.RawMessage{"commit": producerFields["commit"], "started_at": producerFields["started_at"]}
		if emits != "" {
			fields["emits"] = json.RawMessage(emits)
		}
		if emitsFields != "" {
			fields["emits_fields"] = json.RawMessage(emitsFields)
		}
		payload, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(payload)
	}
	current := announcement(string(producerFields["emits"]), string(producerFields["emits_fields"]))
	withMember := func(member string) []byte {
		return dispatch(strings.TrimSuffix(current, "}") + "," + member + "}")
	}
	report := func(lane string) []byte {
		frame, err := json.Marshal(map[string]any{"topic": bus.ExceptionTopicPrefix + lane, "source": "envoy"})
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	privLane, pubLane := contracts.RoleTopicPrefix+"PRIV.lead", contracts.RoleTopicPrefix+"PUB.lead"
	type row struct {
		name    string
		subject string
		data    []byte
		want    frameAction
		reason  string
	}
	rows := []row{
		{"server.started", started, dispatch(`{"commit":"abc123","started_at":"2026-12-21T00:00:00Z"}`), framePass, ""},
		{"the legacy fields retain arbitrary string contents", started, dispatch(`{"commit":"","started_at":"noon"}`), framePass, ""},
		{"the current producer's four-field announcement", started, producerFrame, framePass, ""},
		{"an escaped announcement key", started, dispatch(strings.Replace(current, `"emits":`, `"\u0065mits":`, 1)), framePass, ""},
		{"an escaped emits_fields key", started, dispatch(strings.Replace(current, `"emits_fields":`, `"emits_field\u0073":`, 1)), framePass, ""},
		{"future event and field names", started, dispatch(announcement(`["future.event"]`, `["future.event:future_field"]`)), framePass, ""},
		{"nonempty emits strings need no event-name grammar", started, dispatch(announcement(`[" "]`, `[]`)), framePass, ""},
		{"a field containing a character outside the contract's whitespace class", started, dispatch(announcement(`[]`, `["future.event:\u0085field"]`)), framePass, ""},
		{"the current announcement on another stored subject", "notifications.dispatch.server.stopped", dispatch(current), frameDrop, withheldDispatchProjectUnread},
		{"the current announcement with another envelope topic", started, dispatchOn("notifications.dispatch.server.stopped", current), frameDrop, withheldDispatchProjectUnread},
		{"the current announcement on another subject and topic", "notifications.dispatch.server.stopped", dispatchOn("notifications.dispatch.server.stopped", current), frameDrop, withheldDispatchProjectUnread},
		{"a missing commit", started, dispatch(`{"started_at":"2026-12-21T00:00:00Z","emits":[],"emits_fields":[]}`), frameDrop, withheldDispatchProjectUnread},
		{"a commit that is no string", started, dispatch(`{"commit":1,"started_at":"2026-12-21T00:00:00Z","emits":[],"emits_fields":[]}`), frameDrop, withheldDispatchProjectUnread},
		{"a null commit", started, dispatch(`{"commit":null,"started_at":"2026-12-21T00:00:00Z","emits":[],"emits_fields":[]}`), frameDrop, withheldDispatchProjectUnread},
		{"a null started_at", started, dispatch(`{"commit":"abc123","started_at":null,"emits":[],"emits_fields":[]}`), frameDrop, withheldDispatchProjectUnread},
		{"a payload naming PRIV beside the announcement's keys", started, dispatch(`{"project":"PRIV","commit":"abc123","started_at":"2026-12-21T00:00:00Z"}`), frameDrop, withheldDispatchProjectUnread},
		{"a payload naming PRIV under PROJECT", started, dispatch(`{"PROJECT":"PRIV","commit":"abc123"}`), frameDrop, withheldDispatchProjectUnread},
		{"a payload whose project is a number", started, dispatch(`{"project":123,"commit":"abc123"}`), frameDrop, withheldDispatchProjectUnread},
		{"a payload missing started_at", started, dispatch(`{"commit":"abc123"}`), frameDrop, withheldDispatchProjectUnread},
		{"a started_at that is no string", started, dispatch(`{"commit":"abc123","started_at":1}`), frameDrop, withheldDispatchProjectUnread},
		{"the announcement's shape on another subject", "notifications.dispatch.server.stopped", dispatchOn("notifications.dispatch.server.stopped", `{"commit":"abc123","started_at":"2026-12-21T00:00:00Z"}`), frameDrop, withheldDispatchProjectUnread},
		{"no payload", started, dispatch(""), frameDrop, withheldDispatchProjectUnread},
		{"a payload holding an object", started, dispatch(`{"commit":"abc123","detail":{"project":"PRIV"}}`), frameDrop, withheldDispatchProjectUnread},
		{"a payload that is no JSON", started, dispatch(`not json`), frameDrop, withheldDispatchProjectUnread},
		{"a report of a PRIV role lane", bus.ExceptionTopicPrefix + privLane, report(privLane), frameDrop, withheldPrivateProject},
		{"a report of a PUB role lane (control)", bus.ExceptionTopicPrefix + pubLane, report(pubLane), framePass, ""},
	}
	for _, member := range []string{
		`"project":"PRIV"`, `"issue_key":"PRIV-1"`, `"PROJECT":"PRIV"`, `"extra":true`,
		`"detail":{"project":"PRIV"}`, `"emits_field":[]`, `"emitsFields":[]`,
	} {
		rows = append(rows, row{"an unknown member beside current fields: " + member, started, withMember(member), frameDrop, withheldDispatchProjectUnread})
	}
	for _, member := range []string{
		`"commit":"other"`, `"started_at":"other"`, `"emits":[]`, `"emits_fields":[]`,
		`"\u0063ommit":"other"`, `"COMMIT":"other"`, `"STARTED_AT":"other"`,
		`"\u0065mits":[]`, `"EMITS":[]`, `"emit\u017f":[]`,
		`"emits_field\u0073":[]`, `"EMITS_FIELDS":[]`, `"emits_field\u017f":[]`,
	} {
		rows = append(rows, row{"a colliding member beside current fields: " + member, started, withMember(member), frameDrop, withheldAmbiguousKey})
	}
	for _, member := range []string{`"__proto__":{"project":"PRIV"}`, `"__pro\u0074o__":{"project":"PRIV"}`} {
		rows = append(rows, row{"a prototype member beside current fields: " + member, started, withMember(member), frameDrop, withheldPrototypeKey})
	}
	for _, key := range []string{"commit", "started_at", "emits", "emits_fields"} {
		misspelt := strings.Replace(current, `"`+key+`":`, `"`+strings.ToUpper(key)+`":`, 1)
		rows = append(rows, row{"a case-variant key without the exact " + key + " key", started, dispatch(misspelt), frameDrop, withheldDispatchProjectUnread})
	}
	listStates := []struct{ name, emits, fields string }{
		{"omitted", "", ""},
		{"null", "null", "null"},
		{"empty", "[]", "[]"},
		{"populated", string(producerFields["emits"]), string(producerFields["emits_fields"])},
	}
	for _, emits := range listStates {
		for _, emitsFields := range listStates {
			rows = append(rows, row{"emits " + emits.name + " and emits_fields " + emitsFields.name, started,
				dispatch(announcement(emits.emits, emitsFields.fields)), framePass, ""})
		}
	}
	for _, invalid := range []string{`"text"`, `{}`, `1`, `true`, `[null]`, `[""]`, `[1]`, `[true]`, `[{}]`, `[[]]`} {
		rows = append(rows,
			row{"invalid emits " + invalid, started, dispatch(announcement(invalid, string(producerFields["emits_fields"]))), frameDrop, withheldDispatchProjectUnread},
			row{"invalid emits_fields " + invalid, started, dispatch(announcement(string(producerFields["emits"]), invalid)), frameDrop, withheldDispatchProjectUnread})
	}
	rows = append(rows,
		row{"a null emits element after a string", started, dispatch(announcement(`["future.event",null]`, string(producerFields["emits_fields"]))), frameDrop, withheldDispatchProjectUnread},
		row{"a null emits_fields element after a string", started, dispatch(announcement(string(producerFields["emits"]), `["future.event:field",null]`)), frameDrop, withheldDispatchProjectUnread})
	malformedFields := []string{"field", "future.event:", ":field", ":", "future.event:field:extra"}
	for _, whitespace := range "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff" {
		malformedFields = append(malformedFields, "future."+string(whitespace)+"event:field", "future.event:"+string(whitespace)+"field")
	}
	for _, field := range malformedFields {
		entries, err := json.Marshal([]string{field})
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row{fmt.Sprintf("a malformed emitted field %q", field), started,
			dispatch(announcement(string(producerFields["emits"]), string(entries))), frameDrop, withheldDispatchProjectUnread})
	}
	for _, row := range rows {
		got := (&sessionRelays{sessions: rig.deps.sessions, private: listedCopy("PRIV")}).privateWithholds(payloadSession, bus.SessionMessage{Subject: row.subject, Data: row.data})
		if got.action != row.want || got.reason != row.reason {
			t.Errorf("%s: action %d (%q), want %d (%q)", row.name, got.action, got.reason, row.want, row.reason)
		}
	}
}

func TestAFailedDeliveryReportOfAPrivateProjectIsNotFollowed(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	token := rig.namedToken(privIntruder, "INFRA")
	for _, topic := range []string{bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + "PRIV.lead", bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">"} {
		answer := rig.subscribe(t, token, privIntruder, topic)
		requireStatus(t, answer, http.StatusForbidden, "the registration following "+topic)
		if !strings.Contains(answer.Body.String(), edgeTopicNotInProject) {
			t.Errorf("the registration following %s answered %s, want %s", topic, answer.Body.String(), edgeTopicNotInProject)
		}
	}
	requireStatus(t, rig.subscribe(t, token, privIntruder, bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+"PUB.lead"), http.StatusOK, "control: the registration following a PUB report")
}

func TestARegistrationRefusedForItsTopicsStillDropsWhatTheSessionHeld(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const sessionID = privIntruder
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	token := rig.namedToken(sessionID, "INFRA")
	requireStatus(t, rig.subscribe(t, token, sessionID, stored, public), http.StatusOK, "the registration while PRIV is public")
	requireStatus(t, rig.claimAs(t, token, sessionID, privRole), http.StatusOK, "the claim of PRIV's role while PRIV is public")
	rig.makePrivate(t, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"), http.StatusForbidden, "the registration asking for a PRIV topic")
	row, err := rig.deps.registry.Get(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the session's stored interests: %v", err)
	}
	if slices.Contains(row.Topics, stored) || !slices.Contains(row.Topics, public) {
		t.Errorf("after the refused registration the session's row holds %v, want %s gone and %s kept", row.Topics, stored, public)
	}
	if holder := rig.holder(t, privRole); holder == sessionID {
		t.Errorf("after the refused registration %s is still held by %s, want it released", privRole, holder)
	}
}

func TestARefusedRegistrationRemovesWhatTheLeadersRowHolds(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const sessionID = privIntruder
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	token := rig.namedToken(sessionID, "INFRA")
	requireStatus(t, rig.subscribe(t, token, sessionID, public), http.StatusOK, "the registration of the public topic")
	rig.deps.registry.StopWatch()
	kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("read the session's row: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(entry.Value(), &fields); err != nil {
		t.Fatal(err)
	}
	fields["topics"] = []string{public, stored}
	rawPut(t, rig, bus.InterestBucket, sessionID, fields)
	if cached, err := rig.deps.registry.Get(testwait.Context(t), sessionID); err != nil || slices.Contains(cached.Topics, stored) {
		t.Fatalf("the copy holds %v (%v); the row needs a copy that lags the PRIV topic", cached.Topics, err)
	}
	rig.makePrivate(t, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"), http.StatusForbidden, "the registration asking for a PRIV topic")
	row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the session's row from the leader: %v", err)
	}
	if slices.Contains(row.Topics, stored) || !slices.Contains(row.Topics, public) {
		t.Errorf("after the refused registration the leader's row holds %v, want %s gone and %s kept", row.Topics, stored, public)
	}
}

func TestARefusedRegistrationRepairsTheFilterAFailedRepairLeft(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const sessionID = privIntruder
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	token := rig.namedToken(sessionID, "INFRA")
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", stored, public)), http.StatusOK, "the registration while PRIV is public")
	filters := func() []string {
		t.Helper()
		info, err := rig.deps.consumers.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		return append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject)
	}
	if got := filters(); !slices.Contains(got, stored) || !slices.Contains(got, public) {
		t.Fatalf("the consumer filters %v; the row needs both topics' subjects in it", got)
	}
	rig.makePrivate(t, "PRIV")
	bound := clocktest.New(time.Now())
	rig.deps.consumers.clock = bound
	unlock := rig.deps.consumers.locks.lock(sessionID)
	asking := consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.issue.PRIV.PRIV-2.comment.created")
	request := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", token, asking)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.handler.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	testwait.Until(t, "the repair to wait for the session's lock as its second user (the last read is the lock's users)", func() (int, bool) {
		users := lockUsers(&rig.deps.consumers.locks, sessionID)
		return users, users >= 2
	})
	bound.Advance(time.Hour)
	refused := testwait.Receive(t, "the answer of the refused registration whose repair waited for the lock", answered)
	unlock()
	requireStatus(t, refused, http.StatusServiceUnavailable, "the refused registration whose repair could not take the session's lock")
	if got := filters(); !slices.Contains(got, stored) {
		t.Fatalf("after the failed repair the consumer filters %v; the row needs the PRIV subject left there", got)
	}
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", asking), http.StatusForbidden, "the next refused registration")
	if got := filters(); slices.Contains(got, stored) || !slices.Contains(got, public) {
		t.Errorf("after the next refused registration the consumer filters %v, want %s gone and %s kept", got, stored, public)
	}
}

func TestADeniedFilterRepairAnswersTheRetryable503(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	logs := &logtest.Buffer{}
	rig.harness.config.logger = logging.NewWithWriter("test", logs)
	rig.rebuildRoutes()
	const sessionID = privIntruder
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	token := rig.namedToken(sessionID, "INFRA")
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", stored, public)), http.StatusOK, "the registration while PRIV is public")
	filters := func() []string {
		t.Helper()
		info, err := rig.deps.consumers.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		return append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject)
	}
	rig.makePrivate(t, "PRIV")
	denial := "Permissions Violation for Publish to \"$JS.API.CONSUMER.CREATE.envoy\""
	var denied atomic.Bool
	denied.Store(true)
	rig.deps.consumers.consumers.SetUpdateFault(func(string) error {
		if denied.Load() {
			return fmt.Errorf("%w: %w", bus.ErrConsumerNotGranted, fmt.Errorf("%w: nats: %s", bus.ErrPublishDenied, denial))
		}
		return nil
	})
	asking := consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.issue.PRIV.PRIV-2.comment.created")
	refused := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", asking)
	requireStatus(t, refused, http.StatusServiceUnavailable, "the refused registration whose filter repair the grant denied")
	if refused.Header().Get("Retry-After") != "1" || !strings.Contains(refused.Body.String(), registrationRepairFailed) || strings.Contains(refused.Body.String(), "Permissions Violation") {
		t.Errorf("the denied repair answered %s (Retry-After %q), want %s with Retry-After 1 naming no cause", refused.Body.String(), refused.Header().Get("Retry-After"), registrationRepairFailed)
	}
	if !strings.Contains(logs.String(), "Permissions Violation") {
		t.Errorf("the listener's log %q does not name the denial", logs.String())
	}
	if got := filters(); !slices.Contains(got, stored) {
		t.Fatalf("after the denied repair the consumer filters %v; the row needs the PRIV subject left there", got)
	}
	denied.Store(false)
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", asking), http.StatusForbidden, "the next refused registration, the grant back")
	if got := filters(); slices.Contains(got, stored) || !slices.Contains(got, public) {
		t.Errorf("after the next refused registration the consumer filters %v, want %s gone and %s kept", got, stored, public)
	}
}

func TestARefusedRegistrationOverAMissingRowAnswersTheForbidden(t *testing.T) {
	t.Parallel()
	const sessionID = privIntruder
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	refusedTopic := "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"
	registeredUnder := func(t *testing.T, consumer bool, projects []string, topics ...string) (rig *privateRig, token string, logs *logtest.Buffer) {
		t.Helper()
		rig = newPrivateRig(t)
		rig.relays.setOwned(false)
		logs = &logtest.Buffer{}
		rig.harness.config.logger = logging.NewWithWriter("test", logs)
		rig.rebuildRoutes()
		token = rig.namedToken(sessionID, "INFRA")
		registering := token
		if projects != nil {
			registering = rig.personToken(sessionID, projects...)
		}
		requireStatus(t, rig.call(t, http.MethodPost, registering, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", topics...)), http.StatusOK, "the registration while PRIV is public")
		if !consumer {
			entry, err := rig.deps.sessions.Get(sessionID)
			if err != nil {
				t.Fatalf("read %s's entry: %v", sessionID, err)
			}
			entry.Delivery = ""
			if err := rig.deps.sessions.Put(sessionID, entry); err != nil {
				t.Fatalf("write %s's entry naming no delivery: %v", sessionID, err)
			}
			testwait.Until(t, "the session cache to read "+sessionID+"'s entry naming no delivery", func() (string, bool) {
				entry, err := rig.deps.sessions.Get(sessionID)
				return entry.Delivery, err == nil && entry.Delivery == ""
			})
		}
		rig.makePrivate(t, "PRIV")
		return rig, token, logs
	}
	registered := func(t *testing.T, consumer bool, topics ...string) (rig *privateRig, token string, logs *logtest.Buffer) {
		t.Helper()
		return registeredUnder(t, consumer, nil, topics...)
	}
	refuse := func(t *testing.T, rig *privateRig, token string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", refusedTopic))
	}
	filters := func(t *testing.T, rig *privateRig) []string {
		t.Helper()
		info, err := rig.deps.consumers.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		return slices.Sorted(slices.Values(append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject)))
	}
	recorded := func(t *testing.T, rig *privateRig) []string {
		t.Helper()
		record, found, err := rig.deps.known.Read(testwait.Context(t), sessionID)
		if err != nil || !found {
			t.Fatalf("read %s's known-session record: found %v, %v", sessionID, found, err)
		}
		return slices.Sorted(slices.Values(record.Topics))
	}
	deleteRow := func(t *testing.T, rig *privateRig) {
		t.Helper()
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatal(err)
		}
		if err := kv.Delete(sessionID); err != nil {
			t.Fatalf("delete %s's interest row: %v", sessionID, err)
		}
	}
	retryable := func(t *testing.T, refused *httptest.ResponseRecorder, logs *logtest.Buffer, step string) {
		t.Helper()
		requireStatus(t, refused, http.StatusServiceUnavailable, "the refused registration whose repair failed at "+step)
		if !strings.Contains(refused.Body.String(), registrationRepairFailed) {
			t.Errorf("the refusal answered %s, want %s", refused.Body.String(), registrationRepairFailed)
		}
		if step != "" && !strings.Contains(logs.String(), `"step":"`+step+`"`) {
			t.Errorf("the listener's log %q names no failure at step %q; the 503 is not that step's", logs.String(), step)
		}
	}
	for _, stage := range []string{"first_pass", "corrective_pass", "postwrite"} {
		for _, consumer := range []bool{false, true} {
			delivery := "bare"
			if consumer {
				delivery = "consumer"
			}
			t.Run("strict_judgement_"+stage+"_"+delivery, func(t *testing.T) {
				t.Parallel()
				rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
				counted, held := heldMetrics(t, rig.sessionConsumerRig)
				beforeFilter, beforeTopics := filters(t, rig), recorded(t, rig)
				known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
				if err != nil {
					t.Fatal(err)
				}
				beforeRecord, err := known.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
				if err != nil {
					t.Fatal(err)
				}
				stale, err := kv.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				var transitioned atomic.Bool
				transition := func() {
					if !transitioned.CompareAndSwap(false, true) {
						t.Fatal("the delivery transition ran more than once")
					}
					if !consumer {
						if err := rig.harness.client.JS().PurgeStream("KV_"+bus.SessionBucket, &natsgo.StreamPurgeRequest{Subject: testnats.KVSubject(bus.SessionBucket, sessionID)}); err != nil {
							t.Fatal(err)
						}
						_, _, registration, err := rig.deps.sessions.PutClearingGap(testwait.Context(t), sessionID, "test-machine", true)
						if err != nil {
							t.Fatal(err)
						}
						if err := rig.deps.sessions.ClaimCredentialWithin(testwait.Context(t), sessionID, registration, []string{"INFRA", "PRIV"}, true); err != nil {
							t.Fatal(err)
						}
					}
					entry := leaderEntry(t, rig, sessionID)
					if !notGone(rig.deps.sessions.EntryState(entry)) || (entry.Delivery == session.DeliveryConsumer) != consumer {
						t.Fatalf("the judgement's entry is %+v, want not gone and consumer delivery %t", entry, consumer)
					}
					deleteRow(t, rig)
					generation := rig.deps.consumers.registrations.begin(sessionID)
					rig.deps.consumers.registrations.finish(sessionID, generation, &keptRegistration{})
				}
				gets := holdInterestCopyBy(t, rig.harness.registry, sessionID, func(n int32) (natsgo.KeyValueEntry, error) {
					switch stage {
					case "first_pass":
						if n == 1 {
							transition()
							return nil, natsgo.ErrKeyNotFound
						}
					case "corrective_pass":
						switch n {
						case 1:
							return stale, nil
						case 2:
							cleaned, err := kv.Get(sessionID)
							if err != nil {
								t.Fatal(err)
							}
							if cleaned.Revision() <= stale.Revision() {
								t.Fatal("the fence read no newer row to require a corrective pass")
							}
							transition()
							return cleaned, nil
						case 3:
							return nil, natsgo.ErrKeyNotFound
						}
					case "postwrite":
						if n == 1 {
							return nil, nil
						}
						if n == 2 {
							return nil, natsgo.ErrKeyNotFound
						}
					}
					return stale, nil
				})
				if stage == "postwrite" {
					rig.deps.consumers.afterFilterUpdate = transition
					defer func() { rig.deps.consumers.afterFilterUpdate = nil }()
				}
				requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the refusal whose strict judgement sees "+delivery+" delivery")
				if !transitioned.Load() {
					t.Fatal("the strict judgement never reached the delivery transition")
				}
				wantGets := map[string]int32{"first_pass": 1, "corrective_pass": 3, "postwrite": 2}[stage]
				if got := gets.Load(); got != wantGets {
					t.Errorf("the refusal read the row %d times, want %d with no reads after its terminal judgement", got, wantGets)
				}
				afterRecord, err := known.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), beforeTopics) {
					t.Errorf("the terminal judgement changed record revision %d to %d, want topics %v unchanged", beforeRecord.Revision(), afterRecord.Revision(), beforeTopics)
				}
				if stage != "postwrite" {
					if got := filters(t, rig); !slices.Equal(got, beforeFilter) {
						t.Errorf("the terminal judgement changed the filter to %v, want %v", got, beforeFilter)
					}
				}
				if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
					t.Errorf("the terminal judgement left projects %v, want [INFRA]", got)
				}
				wantEffects := int64(0)
				if consumer {
					wantEffects = 1
				}
				if got := counted(filterAfterUnsubscribe, rowAbsent); got != wantEffects {
					t.Errorf("the %s judgement counted %d consumer holds, want %d", delivery, got, wantEffects)
				}
				if got := held(); got != wantEffects {
					t.Errorf("the %s judgement serves %d held sessions, want %d", delivery, got, wantEffects)
				}
				if _, found := rig.deps.consumers.rowsHeld.held(sessionID); found != consumer {
					t.Errorf("the %s judgement added held state %t, want %t", delivery, found, consumer)
				}
				if consumer {
					requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
				} else if lines := heldLines(t, rig.sessionConsumerRig, sessionID); len(lines) != 0 {
					t.Errorf("the bare judgement logged consumer hold errors: %v", lines)
				}
				if kept, _ := rig.deps.consumers.registrations.get(sessionID); (kept == nil) != consumer {
					t.Errorf("the %s judgement requested the full registration path %t, want %t", delivery, kept == nil, consumer)
				}
			})
		}
	}
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registered(t, true, stored, public)
		_, held := heldMetrics(t, rig.sessionConsumerRig)
		before := filters(t, rig)
		if !slices.Contains(before, stored) || !slices.Contains(before, public) {
			t.Fatalf("the consumer filters %v; the row needs both topics' subjects in it", before)
		}
		deleteRow(t, rig)
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration refused over the missing row")
		if got := filters(t, rig); !slices.Equal(got, before) {
			t.Errorf("after the refusal over the missing row the consumer filters %v, want the %v it had", got, before)
		}
		if got := held(); got != 1 {
			t.Errorf("after the refusal over the missing row the listener serves %d sessions held, want 1", got)
		}
		requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", public)), http.StatusOK, "the registration without the refused topic")
		row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), sessionID)
		if err != nil || !slices.Contains(row.Topics, public) || slices.Contains(row.Topics, stored) {
			t.Fatalf("after the registration without the refused topic the leader's row holds %v (%v), want %s and not %s", row.Topics, err, public, stored)
		}
		recheckHeld(t, rig.sessionConsumerRig)
		if got := held(); got != 0 {
			t.Errorf("after the registration stored the row and the re-check ran the listener serves %d sessions held, want 0", got)
		}
	})
	t.Run("no_consumer", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registered(t, false, stored, public)
		_, held := heldMetrics(t, rig.sessionConsumerRig)
		before := recorded(t, rig)
		if !slices.Contains(before, stored) || !slices.Contains(before, public) {
			t.Fatalf("the known-session record names %v; the row needs both topics in it", before)
		}
		deleteRow(t, rig)
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration of a session with no consumer, refused over the missing row")
		if got := recorded(t, rig); !slices.Equal(got, before) {
			t.Errorf("after the refusal over the missing row the known-session record names %v, want the %v it had: a missing row writes no record", got, before)
		}
		if got := held(); got != 0 {
			t.Errorf("after the refusal of a session with no consumer the listener serves %d sessions held, want 0", got)
		}
	})
	for _, name := range []string{"session_cache_misses_consumer", "session_cache_misses_no_consumer", "session_cache_misses_until_record_judgement"} {
		consumer := name != "session_cache_misses_no_consumer"
		late := name == "session_cache_misses_until_record_judgement"
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			topics := []string{stored, public}
			if late {
				topics = []string{public}
			}
			rig, token, _ := registeredUnder(t, consumer, []string{"INFRA", "PRIV"}, topics...)
			counted, held := heldMetrics(t, rig.sessionConsumerRig)
			beforeFilter, beforeTopics := filters(t, rig), recorded(t, rig)
			known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			beforeRecord, err := known.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			sessions, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := sessions.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if err := sessions.Delete(sessionID); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the refusing listener's session cache to miss the session", func() bool {
				_, err := rig.deps.sessions.Get(sessionID)
				return errors.Is(err, natsgo.ErrKeyNotFound)
			})
			rig.deps.sessions.StopWatch()
			if _, err := sessions.Put(sessionID, saved.Value()); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.deps.sessions.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("UNKNOWN: the refusing listener's cache no longer misses the session: %v", err)
			}
			entry := leaderEntry(t, rig, sessionID)
			if !notGone(rig.deps.sessions.EntryState(entry)) || (entry.Delivery == session.DeliveryConsumer) != consumer {
				t.Fatalf("UNKNOWN: the leader holds entry %+v, want a session that is not gone, consumer %t", entry, consumer)
			}
			if !late {
				deleteRow(t, rig)
			}
			var lost atomic.Bool
			if late {
				holdInterestCopyBy(t, rig.harness.registry, sessionID, func(int32) (natsgo.KeyValueEntry, error) {
					if lost.CompareAndSwap(false, true) {
						deleteRow(t, rig)
					}
					return nil, natsgo.ErrKeyNotFound
				})
			}
			runAfterLeaderRead(t, rig.harness.registry, sessionID, func() {
				generation := rig.deps.consumers.registrations.begin(sessionID)
				rig.deps.consumers.registrations.finish(sessionID, generation, &keptRegistration{})
			})
			requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration refused while its listener's session cache misses")
			if late && !lost.Load() {
				t.Error("the cold-cache refusal returned before its record stage read the interest row, so no late deletion or ordered judgement ran")
			}
			if got := filters(t, rig); !slices.Equal(got, beforeFilter) {
				t.Errorf("the refusal changed the filter to %v, want %v", got, beforeFilter)
			}
			afterRecord, err := known.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), beforeTopics) {
				t.Errorf("the refusal rewrote the known-session record from revision %d to %d; want topics %v unchanged", beforeRecord.Revision(), afterRecord.Revision(), beforeTopics)
			}
			want := int64(0)
			if consumer {
				want = 1
			}
			if got := counted(filterAfterUnsubscribe, rowAbsent); got != want {
				t.Errorf("the refusal counted %d held rebuilds, want %d", got, want)
			}
			if got := held(); got != want {
				t.Errorf("the refusal serves %d held sessions, want %d", got, want)
			}
			if _, found := rig.deps.consumers.rowsHeld.held(sessionID); found != consumer {
				t.Errorf("the held set contains the session %t, want %t", found, consumer)
			}
			if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
				t.Errorf("the refusal left projects %v, want [INFRA]", got)
			}
			if consumer {
				requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
				if kept, _ := rig.deps.consumers.registrations.get(sessionID); kept != nil {
					t.Error("the consumer hold left the cached registration reusable instead of requiring the full path")
				}
			}
		})
	}
	for _, staleCopy := range []bool{false, true} {
		name := "lost_after_the_filter_write"
		if staleCopy {
			name = "lost_after_the_filter_write_with_stale_copy"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
			counted, held := heldMetrics(t, rig.sessionConsumerRig)
			before := recorded(t, rig)
			known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			beforeRecord, err := known.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if staleCopy {
				kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
				if err != nil {
					t.Fatal(err)
				}
				stale, err := kv.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				holdInterestCopyBy(t, rig.harness.registry, sessionID, func(n int32) (natsgo.KeyValueEntry, error) {
					switch n {
					case 1:
						return nil, nil
					case 2:
						return nil, natsgo.ErrKeyNotFound
					default:
						return stale, nil
					}
				})
			}
			var lost atomic.Bool
			rig.deps.consumers.afterFilterUpdate = func() {
				if lost.CompareAndSwap(false, true) {
					deleteRow(t, rig)
				}
			}
			refused := refuse(t, rig, token)
			rig.deps.consumers.afterFilterUpdate = nil
			if !lost.Load() {
				t.Fatalf("UNKNOWN: the refusal's filter repair made no filter update, so the row was never lost after one")
			}
			requireStatus(t, refused, http.StatusForbidden, "the registration refused whose row was lost after its filter repair")
			if got := filters(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
				t.Errorf("after the refusal the consumer filters %v, want %s gone and %s kept", got, stored, public)
			}
			afterRecord, err := known.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), before) {
				t.Errorf("the held repair allowed record revision %d to become %d, want topics %v unchanged", beforeRecord.Revision(), afterRecord.Revision(), before)
			}
			if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
				t.Errorf("the held repair left projects %v, want [INFRA]", got)
			}
			if got := counted(filterAfterUnsubscribe, rowAbsent); got != 1 {
				t.Errorf("the repair counted %d holds, want 1", got)
			}
			if got := held(); got != 1 {
				t.Errorf("the listener serves %d held sessions, want 1", got)
			}
			requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
		})
	}
	t.Run("judgement_unread", func(t *testing.T) {
		t.Parallel()
		rig, token, logs := registered(t, true, stored, public)
		_, held := heldMetrics(t, rig.sessionConsumerRig)
		before := filters(t, rig)
		deleteRow(t, rig)
		reads := failLeaderReadsAfter(t, rig.harness.registry, sessionID, 1)
		retryable(t, refuse(t, rig, token), logs, "")
		if got := reads.Load(); got < 2 {
			t.Fatalf("UNKNOWN: the refusal made %d leader reads of the row, so the judgement's read never failed and the case tests nothing", got)
		}
		if got := filters(t, rig); !slices.Equal(got, before) {
			t.Errorf("after the refusal whose judgement could not read the row the consumer filters %v, want the %v it had", got, before)
		}
		if got := held(); got != 0 {
			t.Errorf("after the refusal whose judgement could not read the row the listener serves %d sessions held, want 0", got)
		}
	})
	t.Run("judgement_unread_no_consumer", func(t *testing.T) {
		t.Parallel()
		rig, token, logs := registered(t, false, stored, public)
		before := recorded(t, rig)
		deleteRow(t, rig)
		reads := failLeaderReadsAfter(t, rig.harness.registry, sessionID, 1)
		retryable(t, refuse(t, rig, token), logs, "")
		if got := reads.Load(); got < 2 {
			t.Fatalf("UNKNOWN: the refusal made %d leader reads of the row, so the judgement's read never failed and the case tests nothing", got)
		}
		if got := recorded(t, rig); !slices.Equal(got, before) {
			t.Errorf("after the refusal whose judgement could not read the row the known-session record names %v, want the %v it had", got, before)
		}
	})
	t.Run("record_read_unanswered_consumer", func(t *testing.T) {
		t.Parallel()
		rig, token, logs := registered(t, true, public)
		var gets *atomic.Int32
		rig.deps.consumers.afterFilterUpdate = func() {
			if gets == nil {
				gets = holdInterestCopyBy(t, rig.harness.registry, sessionID, func(n int32) (natsgo.KeyValueEntry, error) {
					if n == 1 {
						return nil, nil
					}
					return nil, natsgo.ErrTimeout
				})
			}
		}
		refused := refuse(t, rig, token)
		rig.deps.consumers.afterFilterUpdate = nil
		retryable(t, refused, logs, "write the known-session record's topics")
		if gets == nil || gets.Load() < 2 {
			t.Fatalf("UNKNOWN: the record write's read of the row never failed, so the case tests nothing")
		}
	})
	t.Run("record_read_unanswered_no_consumer", func(t *testing.T) {
		t.Parallel()
		rig, token, logs := registered(t, false, public)
		gets := holdInterestCopyBy(t, rig.harness.registry, sessionID, func(int32) (natsgo.KeyValueEntry, error) { return nil, natsgo.ErrTimeout })
		retryable(t, refuse(t, rig, token), logs, "write the known-session record's topics")
		if gets.Load() == 0 {
			t.Fatalf("UNKNOWN: the record write made no direct read of the row, so the case tests nothing")
		}
	})
	copyMisses := func(t *testing.T, consumer bool) {
		t.Helper()
		rig, token, _ := registeredUnder(t, consumer, []string{"INFRA", "PRIV"}, stored, public)
		_, held := heldMetrics(t, rig.sessionConsumerRig)
		misses, reads := func(int32) (natsgo.KeyValueEntry, error) { return nil, natsgo.ErrKeyNotFound }, int32(1)
		var gets *atomic.Int32
		if consumer {
			misses, reads = func(n int32) (natsgo.KeyValueEntry, error) {
				if n == 1 {
					return nil, nil
				}
				return nil, natsgo.ErrKeyNotFound
			}, 2
			rig.deps.consumers.afterFilterUpdate = func() {
				if gets == nil {
					gets = holdInterestCopyBy(t, rig.harness.registry, sessionID, misses)
				}
			}
		} else {
			gets = holdInterestCopyBy(t, rig.harness.registry, sessionID, misses)
		}
		refused := refuse(t, rig, token)
		rig.deps.consumers.afterFilterUpdate = nil
		requireStatus(t, refused, http.StatusForbidden, "the registration refused while a copy misses the row the leader holds")
		if gets == nil || gets.Load() < reads {
			t.Fatalf("UNKNOWN: the record write's direct read of the row never reached the copy that misses it, so the case tests nothing")
		}
		if got := recorded(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
			t.Errorf("after the refusal while a copy missed the row the known-session record names %v, want %s gone and %s kept, as the leader's row holds them", got, stored, public)
		}
		if consumer {
			if got := filters(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
				t.Errorf("after the refusal the consumer filters %v, want %s gone and %s kept", got, stored, public)
			}
		}
		if got := held(); got != 0 {
			t.Errorf("after the refusal while only a copy missed the row the listener serves %d sessions held, want 0", got)
		}
		if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA", "PRIV"}) {
			t.Errorf("after the refusal while only a copy missed the row %s's entry names %v, want [INFRA PRIV]: the leader holds the row, so nothing is narrowed", sessionID, got)
		}
	}
	t.Run("copy_misses_the_row_consumer", func(t *testing.T) {
		t.Parallel()
		copyMisses(t, true)
	})
	t.Run("copy_misses_the_row_no_consumer", func(t *testing.T) {
		t.Parallel()
		copyMisses(t, false)
	})
	t.Run("copy_holds_the_row_the_leader_lost", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
		counted, held := heldMetrics(t, rig.sessionConsumerRig)
		beforeFilter, beforeTopics := filters(t, rig), recorded(t, rig)
		known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
		if err != nil {
			t.Fatal(err)
		}
		beforeRecord, err := known.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatal(err)
		}
		read, err := kv.Get(sessionID)
		if err != nil {
			t.Fatalf("read %s's row: %v", sessionID, err)
		}
		var fields map[string]any
		if err := json.Unmarshal(read.Value(), &fields); err != nil {
			t.Fatal(err)
		}
		fields["topics"] = []string{contracts.LegacyAgentSubject(sessionID), public}
		rawPut(t, rig, bus.InterestBucket, sessionID, fields)
		stale, err := kv.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		deleteRow(t, rig)
		holdInterestCopyAt(t, rig.harness.registry, stale)
		runAfterLeaderRead(t, rig.harness.registry, sessionID, func() {
			generation := rig.deps.consumers.registrations.begin(sessionID)
			rig.deps.consumers.registrations.finish(sessionID, generation, &keptRegistration{})
		})
		var writes atomic.Int32
		rig.deps.consumers.consumers.SetUpdateFault(func(string) error {
			writes.Add(1)
			return nil
		})
		defer rig.deps.consumers.consumers.SetUpdateFault(nil)
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration refused while a copy holds the row the leader lost")
		if got := writes.Load(); got != 0 {
			t.Errorf("the refusal sent %d filter writes after the leader found the row missing, want none", got)
		}
		if got := filters(t, rig); !slices.Equal(got, beforeFilter) {
			t.Errorf("after the refusal over the missing row the consumer filters %v, want the %v it had", got, beforeFilter)
		}
		afterRecord, err := known.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), beforeTopics) {
			t.Errorf("the refusal rewrote the known-session record from revision %d to %d; its topics must stay %v", beforeRecord.Revision(), afterRecord.Revision(), beforeTopics)
		}
		if got := counted(filterAfterUnsubscribe, rowAbsent); got != 1 {
			t.Errorf("the refusal counted %d held unsubscribe rebuilds, want 1", got)
		}
		if got := held(); got != 1 {
			t.Errorf("the refusal serves %d held sessions, want 1", got)
		}
		requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
		if kept, _ := rig.deps.consumers.registrations.get(sessionID); kept != nil {
			t.Error("the hold kept the registration cached during its leader read; filterUnconfirmed must force the full registration path")
		}
		if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
			t.Errorf("after the refusal over the row the leader lost %s's entry names %v, want [INFRA]", sessionID, got)
		}
	})
	t.Run("row_lost_after_the_first_leader_read", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
		counted, held := heldMetrics(t, rig.sessionConsumerRig)
		beforeFilter, beforeTopics := filters(t, rig), recorded(t, rig)
		known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
		if err != nil {
			t.Fatal(err)
		}
		beforeRecord, err := known.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatal(err)
		}
		read, err := kv.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(read.Value(), &fields); err != nil {
			t.Fatal(err)
		}
		fields["topics"] = []string{contracts.LegacyAgentSubject(sessionID), public}
		rawPut(t, rig, bus.InterestBucket, sessionID, fields)
		stale, err := kv.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		gets := holdInterestCopyBy(t, rig.harness.registry, sessionID, func(n int32) (natsgo.KeyValueEntry, error) {
			if n == 1 {
				return nil, natsgo.ErrKeyNotFound
			}
			return stale, nil
		})
		var lost atomic.Bool
		runAfterLeaderRead(t, rig.harness.registry, sessionID, func() {
			deleteRow(t, rig)
			lost.Store(true)
		})
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the refusal whose filter repair found the row lost")
		if !lost.Load() || gets.Load() == 0 {
			t.Fatal("UNKNOWN: the row was not lost after the first leader read and read missing by the repair")
		}
		if got := gets.Load(); got != 1 {
			t.Errorf("the refusal made %d direct gets, want only the repair's miss: a held repair must skip the record write", got)
		}
		afterRecord, err := known.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), beforeTopics) {
			t.Errorf("the held repair allowed the known-session record to move from revision %d to %d, topics %v; want its original topics %v", beforeRecord.Revision(), afterRecord.Revision(), recorded(t, rig), beforeTopics)
		}
		if got := filters(t, rig); !slices.Equal(got, beforeFilter) {
			t.Errorf("the held repair changed the filter to %v, want %v", got, beforeFilter)
		}
		if got := counted(filterAfterUnsubscribe, rowAbsent); got != 1 {
			t.Errorf("the repair counted %d held unsubscribe rebuilds, want 1", got)
		}
		if got := held(); got != 1 {
			t.Errorf("the repair serves %d held sessions, want 1", got)
		}
		requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
		if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
			t.Errorf("the held repair left %s's entry naming %v, want [INFRA]", sessionID, got)
		}
	})
	t.Run("row_restored_after_the_first_leader_miss", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
		counted, held := heldMetrics(t, rig.sessionConsumerRig)
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := kv.Get(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		deleteRow(t, rig)
		var restored atomic.Bool
		runAfterLeaderRead(t, rig.harness.registry, sessionID, func() {
			if _, err := kv.Put(sessionID, saved.Value()); err != nil {
				t.Errorf("restore %s's row after its first leader read: %v", sessionID, err)
				return
			}
			restored.Store(true)
		})
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the refusal whose missing row returned before its judgement")
		if !restored.Load() {
			t.Fatal("UNKNOWN: no row returned after the first leader miss")
		}
		row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), sessionID)
		if err != nil || slices.Contains(row.Topics, stored) || !slices.Contains(row.Topics, public) {
			t.Errorf("the restored row holds %v (%v), want the refused topic removed and the public topic kept", row.Topics, err)
		}
		if got := filters(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
			t.Errorf("the restored row's filter is %v, want the refused topic removed and the public topic kept", got)
		}
		if got := recorded(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
			t.Errorf("the restored row's known-session topics are %v, want the refused topic removed and the public topic kept", got)
		}
		if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA", "PRIV"}) {
			t.Errorf("the restored row caused an entry narrowing to %v, want [INFRA PRIV]", got)
		}
		if got := counted(filterAfterUnsubscribe, rowAbsent); got != 0 {
			t.Errorf("the restored row counted %d held rebuilds, want 0", got)
		}
		if got := held(); got != 0 {
			t.Errorf("the restored row left %d held sessions, want 0", got)
		}
	})
	for _, name := range []string{"lost_reply_then_held", "lost_reply_then_postwrite_hold", "lost_reply_without_hold_retries"} {
		holdAfterLoss := name != "lost_reply_without_hold_retries"
		postwriteHold := name == "lost_reply_then_postwrite_hold"
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, replyHold := heldListenerClient(t)
			lostReply := listenerLossAnswered(t, replyHold, client, "the request whose reply is lost", "$JS.API.INFO", false, func() error {
				_, err := client.APIRequester().RequestWithContext(testwait.Context(t), "$JS.API.INFO", nil)
				return err
			})
			if !errors.Is(lostReply, bus.ErrRequestLostWithConnection) || bus.RequestUnsent(lostReply) || !bus.Reconnected(testwait.Context(t), lostReply) {
				t.Fatalf("UNKNOWN: the lost reply is %v, want a sent request lost with a now-reconnected client", lostReply)
			}
			rig, token, _ := registeredUnder(t, true, []string{"INFRA", "PRIV"}, stored, public)
			counted, held := heldMetrics(t, rig.sessionConsumerRig)
			beforeFilter, beforeTopics := filters(t, rig), recorded(t, rig)
			known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			beforeRecord, err := known.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
			if err != nil {
				t.Fatal(err)
			}
			stale, err := kv.Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			var cleaned natsgo.KeyValueEntry
			gets := holdInterestCopyBy(t, rig.harness.registry, sessionID, func(n int32) (natsgo.KeyValueEntry, error) {
				if postwriteHold {
					switch n {
					case 1:
						return kv.Get(sessionID)
					case 2:
						return nil, natsgo.ErrKeyNotFound
					default:
						return stale, nil
					}
				}
				switch n {
				case 1:
					return stale, nil
				case 2:
					var err error
					cleaned, err = kv.Get(sessionID)
					if err != nil {
						return nil, err
					}
					if cleaned.Revision() <= stale.Revision() {
						t.Errorf("UNKNOWN: the refusal did not advance the row beyond revision %d", stale.Revision())
					}
					if holdAfterLoss {
						deleteRow(t, rig)
					}
					return cleaned, nil
				case 3:
					if holdAfterLoss {
						return nil, natsgo.ErrKeyNotFound
					}
				}
				return cleaned, nil
			})
			var infos, writes atomic.Int32
			rig.deps.consumers.consumers.SetInfoFault(func(string) error {
				if infos.Add(1) == 1 && !postwriteHold {
					return lostReply
				}
				return nil
			})
			defer rig.deps.consumers.consumers.SetInfoFault(nil)
			rig.deps.consumers.consumers.SetUpdateFault(func(string) error {
				if writes.Add(1) == 1 && postwriteHold {
					return lostReply
				}
				return nil
			})
			defer rig.deps.consumers.consumers.SetUpdateFault(nil)
			if postwriteHold {
				rig.deps.consumers.afterFilterUpdate = func() { deleteRow(t, rig) }
				defer func() { rig.deps.consumers.afterFilterUpdate = nil }()
			}
			requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration whose first filter call lost its reply")
			if holdAfterLoss {
				if got := infos.Load(); got != 1 {
					t.Errorf("the held repair made %d consumer reads, want only the call whose reply was lost", got)
				}
				wantWrites, wantGets := int32(0), int32(3)
				if postwriteHold {
					wantWrites, wantGets = 1, 2
				}
				if got := writes.Load(); got != wantWrites {
					t.Errorf("the held repair made %d filter update attempts, want %d before the hold and none after it", got, wantWrites)
				}
				if got := gets.Load(); got != wantGets {
					t.Errorf("the held repair made %d direct gets, want %d before the confirmed hold and none after it", got, wantGets)
				}
				afterRecord, err := known.Get(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				if afterRecord.Revision() != beforeRecord.Revision() || !slices.Equal(recorded(t, rig), beforeTopics) {
					t.Errorf("the held repair allowed record revision %d to become %d, want topics %v unchanged", beforeRecord.Revision(), afterRecord.Revision(), beforeTopics)
				}
				if got := filters(t, rig); !slices.Equal(got, beforeFilter) {
					t.Errorf("the held repair changed the filter to %v, want %v", got, beforeFilter)
				}
				if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
					t.Errorf("the held repair left projects %v, want [INFRA]", got)
				}
				if got := counted(filterAfterUnsubscribe, rowAbsent); got != 1 {
					t.Errorf("the repair counted %d holds, want 1", got)
				}
				if got := held(); got != 1 {
					t.Errorf("the listener serves %d held sessions, want 1", got)
				}
				requireHeldLine(t, rig.sessionConsumerRig, sessionID, filterAfterUnsubscribe, rowAbsent)
			} else {
				if got := infos.Load(); got != 3 {
					t.Errorf("the repair made %d consumer reads, want the lost call, corrective call and reconnect retry", got)
				}
				if got := writes.Load(); got != 1 {
					t.Errorf("the repair made %d filter writes, want one successful correction", got)
				}
				if got := filters(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
					t.Errorf("the repaired filter is %v, want the refused topic gone and the public topic kept", got)
				}
				if got := recorded(t, rig); slices.Contains(got, stored) || !slices.Contains(got, public) {
					t.Errorf("the repaired record names %v, want the refused topic gone and the public topic kept", got)
				}
				if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA", "PRIV"}) {
					t.Errorf("the successful repair narrowed projects to %v, want [INFRA PRIV]", got)
				}
				if got := counted(filterAfterUnsubscribe, rowAbsent); got != 0 {
					t.Errorf("the successful repair counted %d holds, want 0", got)
				}
				if got := held(); got != 0 {
					t.Errorf("the listener serves %d held sessions, want 0", got)
				}
			}
		})
	}
	t.Run("gone", func(t *testing.T) {
		t.Parallel()
		rig, token, _ := registeredUnder(t, false, []string{"INFRA", "PRIV"}, stored, public)
		before := recorded(t, rig)
		deleteRow(t, rig)
		rig.harness.sessionClock.Advance(session.LiveWindow + session.GoneHorizon + time.Minute)
		requireStatus(t, refuse(t, rig, token), http.StatusForbidden, "the registration of a gone session refused over its missing row")
		if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA", "PRIV"}) {
			t.Errorf("after the refusal of the gone session its entry names %v, want [INFRA PRIV]: a gone session holds nothing", got)
		}
		if got := recorded(t, rig); !slices.Equal(got, before) {
			t.Errorf("after the refusal of the gone session its known-session record names %v, want the %v it had", got, before)
		}
	})
}

// A registration refused for a private project's topic narrows the projects the session's entry
// records to those its token names, so the relay of every listener withholds a project that token
// does not name, the hold over a missing row included, which keeps that project's topic in the
// consumer's filter: a session registered with a token naming PRIV, following a topic of PRIV and a
// public one, loses its interest row, then registers with a token naming INFRA alone, asking for a
// PRIV topic. The refusal answers the 403 and holds, and the relay of another listener, which
// judges by its own cache of the session registry, withholds a PRIV frame once that cache holds the
// entry the refusal narrowed, and passes a public frame. Where the first token named INFRA and
// PRIV, the entry reads [INFRA] and the PRIV frame is dropped. Where it named PRIV alone, the entry
// reads [] with its credential as one nothing recorded, so the PRIV frame is given back until a
// registration records a scope, and the session stays hidden from a token naming INFRA alone, as
// the first token's entry hid it, rather than shown as a token of no project's would be. The
// refusal writes nothing else of the entry: its machine, delivery, registration time and admission
// token, which the hold's judgement and the relay's owner read, stand. Control: before the refusal
// that relay passes the PRIV frame.
func TestARefusedNarrowerRegistrationWithholdsTheProjectOnEveryListener(t *testing.T) {
	t.Parallel()
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	for _, row := range []struct {
		name            string
		first, narrowed []string
		recorded        bool
		withheld        frameAction
		hidden          bool
	}{
		{"a token naming part of the entry's projects", []string{"INFRA", "PRIV"}, []string{"INFRA"}, true, frameDrop, false},
		{"a token naming none of the entry's projects", []string{"PRIV"}, []string{}, false, frameGiveBack, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const sessionID = "ses_refused_narrower"
			rig := newPrivateRig(t)
			rig.relays.setOwned(false)
			_, held := heldMetrics(t, rig.sessionConsumerRig)
			rig.makePrivate(t, "PRIV")
			requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, row.first...), sessionID, stored, public), http.StatusOK, "the registration of the token naming PRIV")
			other, err := session.OpenSessionRegistry(t.Context(), rig.harness.client.Conn, session.WithSessionReplicas(1))
			if err != nil {
				t.Fatalf("open the other listener's session registry: %v", err)
			}
			t.Cleanup(other.StopWatch)
			relay := &sessionRelays{sessions: other, delivery: &sessionDelivery{}, private: rig.private}
			cached := func(want []string) {
				t.Helper()
				testwait.Until(t, fmt.Sprintf("the other listener's cache to hold %s's entry naming %v (the last read is the projects it holds)", sessionID, want), func() ([]string, bool) {
					entry, err := other.Get(sessionID)
					return entry.Projects, err == nil && slices.Equal(entry.Projects, want)
				})
			}
			reader := rig.namedToken("ses_infra_reader", "INFRA")
			shown := func() bool {
				t.Helper()
				return rig.call(t, http.MethodGet, reader, "/v1/registry/"+sessionID, "").Code != http.StatusNotFound
			}
			privateFrame, publicFrame := bus.SessionMessage{Subject: stored}, bus.SessionMessage{Subject: public}
			cached(row.first)
			if got := relay.privateWithholds(sessionID, privateFrame); got.action != framePass {
				t.Fatalf("UNKNOWN: before the refusal the other listener's relay answers %v (%q) for a PRIV frame, not a pass, so the row tests nothing", got.action, got.reason)
			}
			if hidden := !shown(); hidden != row.hidden {
				t.Fatalf("UNKNOWN: before the refusal a token naming INFRA alone is shown %s's entry: %t, not %t, so the row tests nothing of what it hides", sessionID, !hidden, !row.hidden)
			}
			before := leaderEntry(t, rig, sessionID)
			kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
			if err != nil {
				t.Fatal(err)
			}
			if err := kv.Delete(sessionID); err != nil {
				t.Fatalf("delete %s's interest row: %v", sessionID, err)
			}
			requireStatus(t, rig.subscribe(t, rig.namedToken(sessionID, "INFRA"), sessionID, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"), http.StatusForbidden,
				"the registration of the token naming INFRA alone, asking for a PRIV topic")
			if got := held(); got != 1 {
				t.Fatalf("UNKNOWN: the refusal over the missing row leaves %d sessions held, not 1, so the hold the row is about is not there", got)
			}
			after := leaderEntry(t, rig, sessionID)
			if !slices.Equal(after.Projects, row.narrowed) || after.CredentialRecorded() != row.recorded {
				t.Fatalf("after the refusal %s's entry names %v, recorded %t; want %v, recorded %t: the projects the refused token names among those the entry named",
					sessionID, after.Projects, after.CredentialRecorded(), row.narrowed, row.recorded)
			}
			if after.MachineID != before.MachineID || after.Delivery != before.Delivery || after.Epoch != before.Epoch || after.ConsumerStart != before.ConsumerStart ||
				after.UpdatedAt != before.UpdatedAt || after.AdmissionToken != before.AdmissionToken || after.BrokerToken != before.BrokerToken {
				t.Errorf("the refusal rewrote %s's entry from %+v to %+v, want its projects alone narrowed", sessionID, before, after)
			}
			cached(row.narrowed)
			if got := relay.privateWithholds(sessionID, privateFrame); got.action != row.withheld {
				t.Errorf("after the refusal the other listener's relay answers %v (%q) for a PRIV frame, want %v", got.action, got.reason, row.withheld)
			}
			if got := relay.privateWithholds(sessionID, publicFrame); got.action != framePass {
				t.Errorf("after the refusal the other listener's relay answers %v (%q) for a public frame, want a pass", got.action, got.reason)
			}
			if row.hidden && shown() {
				t.Errorf("after the refusal a token naming INFRA alone is shown %s's entry, which the first token's entry hid from it", sessionID)
			}
		})
	}
}

// A refusal over a row the bucket holds leaves the session's recorded projects as they were, as
// main does: it removes the refused topics from the row and the consumer's filter, and the entry's
// projects wait for the session's next admitted registration. A session registered with a token
// naming INFRA and PRIV, whose registration with a token naming INFRA alone asks for a PRIV topic
// and is refused, keeps [INFRA PRIV] on its entry, and a PRIV frame on its own agent subject still
// passes another listener's relay; the refusal's line names no narrowing, and nothing is held.
func TestARefusalOverAStoredRowLeavesTheRecordedProjects(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_refused_row_stored"
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	rig := newPrivateRig(t)
	rig.relays.setOwned(false)
	logs := &logtest.Buffer{}
	rig.harness.config.logger = logging.NewWithWriter("test", logs)
	rig.rebuildRoutes()
	_, held := heldMetrics(t, rig.sessionConsumerRig)
	rig.makePrivate(t, "PRIV")
	requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "INFRA", "PRIV"), sessionID, stored, public), http.StatusOK, "the registration of the token naming PRIV")
	before := leaderEntry(t, rig, sessionID)
	requireStatus(t, rig.subscribe(t, rig.namedToken(sessionID, "INFRA"), sessionID, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"), http.StatusForbidden,
		"the registration of the token naming INFRA alone, asking for a PRIV topic")
	after := leaderEntry(t, rig, sessionID)
	if !slices.Equal(after.Projects, before.Projects) || after.CredentialAt != before.CredentialAt {
		t.Errorf("after the refusal over the stored row %s's entry names %v (credential at %d), want %v (credential at %d) as before it", sessionID, after.Projects, after.CredentialAt, before.Projects, before.CredentialAt)
	}
	other, err := session.OpenSessionRegistry(t.Context(), rig.harness.client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's session registry: %v", err)
	}
	t.Cleanup(other.StopWatch)
	testwait.Until(t, "the other listener's cache to hold "+sessionID+"'s entry (the last read is the projects it holds)", func() ([]string, bool) {
		entry, err := other.Get(sessionID)
		return entry.Projects, err == nil
	})
	relay := &sessionRelays{sessions: other, delivery: &sessionDelivery{}, private: rig.private}
	own := contracts.LegacyAgentSubject(sessionID)
	if got := relay.privateWithholds(sessionID, bus.SessionMessage{Subject: own, Data: []byte(`{"topic":"` + stored + `"}`)}); got.action != framePass {
		t.Errorf("after the refusal over the stored row the other listener's relay answers %v (%q) for a PRIV frame on the session's own agent subject, want a pass", got.action, got.reason)
	}
	if got := held(); got != 0 {
		t.Errorf("after the refusal over the stored row the listener serves %d sessions held, want 0", got)
	}
	if strings.Contains(logs.String(), "narrowed_projects") {
		t.Errorf("the refusal over the stored row logs a narrowing: %s", logs.String())
	}
}

// A refusal over a missing row answers only once its narrowing of the session's entry has ended, so
// the session's own next registration, which its client sends after the answer, lands after it: a
// narrowing whose write the session bucket refuses (a message limit below the entry's size) answers
// the retryable 503 at that step, never the 403; once the bucket takes writes again, the next
// refusal answers the 403 with the entry already narrowed when the answer comes, and names the
// narrowing and its projects on its line, and the session's next registration, made after that
// answer, writes its own token's projects.
func TestARefusalAnswersOnlyOnceItsNarrowingEnded(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_refusal_order"
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	asking := "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"
	rig := newPrivateRig(t)
	rig.relays.setOwned(false)
	logs := &logtest.Buffer{}
	rig.harness.config.logger = logging.NewWithWriter("test", logs)
	rig.rebuildRoutes()
	rig.makePrivate(t, "PRIV")
	broad, narrow := rig.personToken(sessionID, "INFRA", "PRIV"), rig.namedToken(sessionID, "INFRA")
	requireStatus(t, rig.subscribe(t, broad, sessionID, stored, public), http.StatusOK, "the registration of the token naming PRIV")
	js := rig.harness.client.JS()
	interests, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := interests.Delete(sessionID); err != nil {
		t.Fatalf("delete %s's interest row: %v", sessionID, err)
	}
	limit := func(size int32) {
		t.Helper()
		info, err := js.StreamInfo("KV_" + bus.SessionBucket)
		if err != nil {
			t.Fatalf("read the session bucket's stream: %v", err)
		}
		config := info.Config
		config.MaxMsgSize = size
		if _, err := js.UpdateStream(&config); err != nil {
			t.Fatalf("set the session bucket's message limit to %d: %v", size, err)
		}
	}
	limit(64)
	refused := rig.subscribe(t, narrow, sessionID, asking)
	limit(-1)
	requireStatus(t, refused, http.StatusServiceUnavailable, "the refusal whose narrowing the session bucket refused")
	if !strings.Contains(refused.Body.String(), registrationRepairFailed) || !strings.Contains(logs.String(), `"step":"narrow the session's recorded projects"`) {
		t.Errorf("the refusal whose narrowing failed answered %s, logging %s; want %s at the narrowing's step", refused.Body.String(), logs.String(), registrationRepairFailed)
	}
	if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA", "PRIV"}) {
		t.Fatalf("UNKNOWN: the narrowing the bucket refused left %s's entry naming %v, not [INFRA PRIV], so the bucket took it", sessionID, got)
	}
	requireStatus(t, rig.subscribe(t, narrow, sessionID, asking), http.StatusForbidden, "the refusal once the bucket takes writes again")
	if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA"}) {
		t.Errorf("when the 403 came %s's entry named %v, want [INFRA]: the refusal answered before its narrowing ended", sessionID, got)
	}
	if !strings.Contains(logs.String(), `"narrowed_projects":["INFRA"]`) {
		t.Errorf("the refusal's line names no narrowing to [INFRA]: %s", logs.String())
	}
	rig.harness.sessionClock.Advance(time.Millisecond)
	requireStatus(t, rig.subscribe(t, broad, sessionID, stored, public), http.StatusOK, "the session's next registration, with the token naming PRIV")
	if got := leaderEntry(t, rig, sessionID).Projects; !slices.Equal(got, []string{"INFRA", "PRIV"}) {
		t.Errorf("after the session's next registration its entry names %v, want [INFRA PRIV], the registering token's", got)
	}
}

// A frame of a private project the relay gives back while a refusal left the session's entry naming
// none of its projects is never dropped for the times it came back: the session consumer carries no
// delivery limit (MaxDeliver -1), so a PRIV frame given back again and again reaches the session
// once its next registration, with the token naming PRIV, records that scope again. The relay is
// pulling before the row is lost, as a relay that keeps its pull through a hold is: a relay
// restart over the missing row would pull nothing, and the frame would wait on the consumer.
func TestAFrameGivenBackAfterARefusalReachesTheSessionAtItsNextRegistration(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_refused_to_none"
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: 10 * time.Millisecond})
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.makePrivate(t, "PRIV")
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID, stored, public), http.StatusOK, "the registration of the token naming PRIV")
	pulling, _ := rig.storeEvent(t, public)
	requireFrames(t, standIn.receive(t, 1), pulling)
	interests, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := interests.Delete(sessionID); err != nil {
		t.Fatalf("delete %s's interest row: %v", sessionID, err)
	}
	requireStatus(t, rig.subscribe(t, rig.namedToken(sessionID, "INFRA"), sessionID, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"), http.StatusForbidden,
		"the registration of the token naming INFRA alone, asking for a PRIV topic")
	if entry := leaderEntry(t, rig, sessionID); len(entry.Projects) != 0 || entry.CredentialRecorded() {
		t.Fatalf("UNKNOWN: after the refusal %s's entry names %v, recorded %t, not none unrecorded, so no frame is given back", sessionID, entry.Projects, entry.CredentialRecorded())
	}
	ctx := testwait.Context(t)
	before, err := rig.deps.consumers.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if before.Config.MaxDeliver != -1 {
		t.Errorf("the session consumer limits deliveries to %d: a frame given back that often is dropped before the session's next registration", before.Config.MaxDeliver)
	}
	priv, _ := rig.storeEvent(t, stored)
	testwait.Until(t, "the relay to give the PRIV frame back at least three times (the last read is the consumer's deliveries since it was stored)", func() (uint64, bool) {
		info, err := rig.deps.consumers.consumers.Info(ctx, sessionID)
		if err != nil {
			return 0, false
		}
		delivered := info.Delivered.Consumer - before.Delivered.Consumer
		return delivered, delivered >= 3 && info.NumAckPending == 1
	})
	requireStatus(t, rig.subscribe(t, token, sessionID, stored), http.StatusOK, "the session's next registration, with the token naming PRIV")
	requireFrames(t, standIn.receive(t, 1), priv)
}
