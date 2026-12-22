package main

// private_faults_test.go holds the private rule (private_projects.go, private_frames.go) where a
// path other than a read's success answers: a role claim refused or landed, a holder a takeover
// fault or a hand-off names, a successor read that fails, a frame of a listener's own lane or of
// a Dispatch announcement, and a registration refused for its topics.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// leaderEntry is sessionID's entry as the session bucket's stream leader holds it.
func leaderEntry(t *testing.T, rig *privateRig, sessionID string) session.SessionEntry {
	t.Helper()
	entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), sessionID)
	if err != nil || !found {
		t.Fatalf("read %s's entry: found %t, %v", sessionID, found, err)
	}
	return entry
}

// A role claim that is refused leaves the session's credential as it was: a session a token
// naming PRIV registered whose soft claim, made with a token naming INFRA, of a role another live
// session holds is answered 409, still reads as PRIV's. Control: its hard claim of a role nobody
// holds lands, and the session reads as INFRA's from then on.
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

// A session a token naming PUB registered, which claimed a role with a token naming PRIV and then
// stopped cleanly, is judged by PRIV, the scope its last broker claim recorded on its known-session
// record: a token naming only INFRA reads it, while PRIV is private, as a session nobody has heard
// of. Control: while PRIV is public the same read shows it.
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

// A takeover claim whose record did not store is answered 503 naming the holder the try read only
// where the claim's 409 would name it: a holder the caller may not see is left out, the record's
// failure with it, while a write nothing answered still opens with busUnansweredPrefix. Control: a
// holder the caller may see is named, and a contended claim answers its own error.
func TestATakeoverFaultNamesNoHolderTheCallerMayNotSee(t *testing.T) {
	t.Parallel()
	refused := takeoverUnrecordedError{previous: privOwner, err: fmt.Errorf("publish %s: %w", bus.TakeoverSubject("lead-reviewer", privOwner, "attempt1"), bus.ErrStreamFull)}
	unanswered := takeoverUnrecordedError{previous: privOwner, err: errors.New("nothing answered the record's write")}
	for _, row := range []struct {
		name   string
		err    error
		named  bool
		names  bool
		prefix bool
	}{
		{"a refused record of a hidden holder", refused, false, false, false},
		{"an unanswered record of a hidden holder", unanswered, false, false, true},
		{"a refused record of a holder the caller sees (control)", refused, true, true, false},
		{"a contended claim (control)", fmt.Errorf("claim: %w", errors.New("contended")), false, false, false},
	} {
		text := takeoverRefusalText(row.err, row.named)
		if got := strings.Contains(text, privOwner); got != row.names {
			t.Errorf("%s: the answer %q names the holder: %t, want %t", row.name, text, got, row.names)
		}
		if got := strings.HasPrefix(text, busUnansweredPrefix); got != row.prefix {
			t.Errorf("%s: the answer %q opens with the unanswered prefix: %t, want %t", row.name, text, got, row.prefix)
		}
	}
}

// A role publish handed to a stopped Legion agent names that agent as its recipient only where the
// private rule shows it: a session whose known-session record scopes it to PRIV alone is no
// recipient a token naming only INFRA is answered while PRIV is private. Controls: a session scoped
// to PUB is named, and a send the rule does not hold names it whatever its scope.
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

// A successor read whose chain holds a successor whose record cannot be read is the retryable 503
// naming only the session asked about, never that successor; a hidden starting session is answered
// with no successors before its chain is read, so its unreadable successor costs it nothing.
// Control: with the successor's record readable, the same read names it.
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

// A visibility check of a successor that could not be made names no successor where the read is
// held to a scope: its answer is the bus-unavailable 503 whatever the successor's id, its cause
// kept beneath for the status. Controls: the same failure read by a service credential names the
// successor, and a list the listener cannot read is private_projects_unknown as it was.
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

// A Dispatch frame whose payload is no event passes, to a session whose token names only INFRA while
// PRIV is private, only as Dispatch's server.started announcement: on that subject, with exactly
// its {commit, started_at} strings. Any other such payload is withheld as one no read can place: one
// naming PRIV in any key's spelling or type, one with another key or a missing one, one on another
// subject, one holding an object, and one that is no JSON. A failed delivery's report is the
// project's of the subject it reports on: one of a PRIV role lane is dropped, and one of a PUB role
// lane passes.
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
	report := func(lane string) []byte {
		frame, err := json.Marshal(map[string]any{"topic": bus.ExceptionTopicPrefix + lane, "source": "envoy"})
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	privLane, pubLane := contracts.RoleTopicPrefix+"PRIV.lead", contracts.RoleTopicPrefix+"PUB.lead"
	for _, row := range []struct {
		name    string
		subject string
		data    []byte
		want    frameAction
		reason  string
	}{
		{"server.started", started, dispatch(`{"commit":"abc123","started_at":"2026-12-21T00:00:00Z"}`), framePass, ""},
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
	} {
		got := (&sessionRelays{sessions: rig.deps.sessions, private: listedCopy("PRIV")}).privateWithholds(payloadSession, bus.SessionMessage{Subject: row.subject, Data: row.data})
		if got.action != row.want || (row.want == frameDrop && got.reason != row.reason) {
			t.Errorf("%s: action %d (%q), want %d (%q)", row.name, got.action, got.reason, row.want, row.reason)
		}
	}
}

// A broker token naming only INFRA follows no failed-delivery report of a private project's
// subjects while PRIV is private: a literal report of a PRIV role lane and a wildcard reaching
// every role lane's reports are refused 403 topic_not_in_project. Control: a report of a PUB role
// lane registers.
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

// A registration refused 403 for a topic of a private project still holds what the session had
// stored to the rule before it answers: a session that followed a PRIV issue topic and held a PRIV
// role while PRIV was public, whose one registration after PRIV turned private asks for a PRIV topic
// and is refused, with no retry, holds neither the stored topic nor the role. Control: a public
// topic it had stored stays.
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

// A registration refused for a private project's topic decides what to remove from the session's
// row as the interest bucket's leader holds it, not as this listener's copy does: a topic of PRIV
// another listener added to the row after this listener's copy stopped following the bucket is
// removed all the same. Control: the public topic beside it stays.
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

// A registration refused for a private project's topic whose consumer filter repair fails answers
// the retryable 503, the row already clean: the repair waits for the session's lock, which another
// call on the session holds past the repair's own bound, so the filter write itself fails, below
// the repair, and a best-effort repair would read that failure as done. The next refused
// registration, the lock free, finds the row clean and repairs the filter all the same, answering
// the 403. Control: the public topic's subject stays in the filter throughout.
//
// What the row decides is an order, not a time: the repair's bound runs on a fake clock the row
// moves past it once it has seen the repair wait for the lock as its second user.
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

// A registration refused for a private project's topic whose filter repair the listener's grant
// denies - the consumer update answered as a hub's grant answers it, ErrConsumerNotGranted around
// ErrPublishDenied (bus.SessionConsumers.SetUpdateFault) - answers the dedicated retryable 503,
// registration_repair_failed with Retry-After: 1, whose body names no cause, rather than the 403 the
// store's answer gives a denial and no client retries; the listener logs the denial. The next
// refused registration, the grant back, repairs the filter and answers the 403. Control: the
// public topic's subject stays in the filter throughout.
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

// A registration refused for a private project's topic, whose session's interest row is missing
// while the session is not gone, answers the 403 only where the filter repair holds over the
// missing row (holdForMissingRow), which keeps the consumer's filter and the session held: a hold
// is no failure of the repair. Only a registration the rule takes stores the row again, so a 503
// there would answer each retry of the refused one alike and its client would never learn to drop
// the topic. The next registration without the refused topic stores the row, and the minute's
// re-check then drops the hold. A repair whose judgement of the missing row could not read the row
// from the leader holds nothing, and answers the retryable 503 as any other failed repair does
// (TestADeniedFilterRepairAnswersTheRetryable503).
func TestARefusedRegistrationOverAMissingRowAnswersTheForbiddenOnlyForAHold(t *testing.T) {
	t.Parallel()
	const sessionID = privIntruder
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	asking := consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.issue.PRIV.PRIV-2.comment.created")
	// overMissingRow registers the session with a PRIV and a PUB topic while PRIV is public, turns
	// PRIV private and deletes the session's row. It answers the rig, the session's broker token,
	// a reader of its consumer's filter, sorted, and the filter the registration left.
	overMissingRow := func(t *testing.T) (*privateRig, string, func() []string, []string) {
		t.Helper()
		rig := newPrivateRig(t)
		token := rig.namedToken(sessionID, "INFRA")
		requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", stored, public)), http.StatusOK, "the registration while PRIV is public")
		filters := func() []string {
			t.Helper()
			info, err := rig.deps.consumers.consumers.Info(testwait.Context(t), sessionID)
			if err != nil {
				t.Fatalf("read the consumer of %s: %v", sessionID, err)
			}
			return slices.Sorted(slices.Values(append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject)))
		}
		before := filters()
		if !slices.Contains(before, stored) || !slices.Contains(before, public) {
			t.Fatalf("the consumer filters %v; the row needs both topics' subjects in it", before)
		}
		rig.makePrivate(t, "PRIV")
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatal(err)
		}
		if err := kv.Delete(sessionID); err != nil {
			t.Fatalf("delete %s's interest row: %v", sessionID, err)
		}
		return rig, token, filters, before
	}
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		rig, token, filters, before := overMissingRow(t)
		_, held := heldMetrics(t, rig.sessionConsumerRig)
		requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", asking), http.StatusForbidden, "the registration refused over the missing row")
		if got := filters(); !slices.Equal(got, before) {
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
	t.Run("judgement_unread", func(t *testing.T) {
		t.Parallel()
		rig, token, filters, before := overMissingRow(t)
		logs := &logtest.Buffer{}
		rig.harness.config.logger = logging.NewWithWriter("test", logs)
		rig.rebuildRoutes()
		_, held := heldMetrics(t, rig.sessionConsumerRig)
		// The first leader read is the repair's own read of what to remove, which finds no row; the
		// second is the judgement of the missing row, which fails.
		reads := failLeaderReadsAfter(t, rig.harness.registry, sessionID, 1)
		refused := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", asking)
		requireStatus(t, refused, http.StatusServiceUnavailable, "the registration refused over the missing row whose judgement could not read it")
		if !strings.Contains(refused.Body.String(), registrationRepairFailed) {
			t.Errorf("the refusal whose judgement could not read the row answered %s, want %s", refused.Body.String(), registrationRepairFailed)
		}
		if got := reads.Load(); got < 2 {
			t.Fatalf("UNKNOWN: the refusal made %d leader reads of the row, so the judgement's read never failed and the case tests nothing", got)
		}
		if !strings.Contains(logs.String(), `"step":"set the consumer filter"`) {
			t.Errorf("the listener's log %q names no failed filter repair; the 503 is not the repair's", logs.String())
		}
		if got := filters(); !slices.Equal(got, before) {
			t.Errorf("after the refusal whose judgement could not read the row the consumer filters %v, want the %v it had", got, before)
		}
		if got := held(); got != 0 {
			t.Errorf("after the refusal whose judgement could not read the row the listener serves %d sessions held, want 0", got)
		}
	})
}
