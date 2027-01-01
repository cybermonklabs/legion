package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// decodedSendAnswer decodes a send route's 200 answer; any other answer decodes to no fields.
func decodedSendAnswer(t *testing.T, response *httptest.ResponseRecorder) listenerwire.SendResponse {
	t.Helper()
	var answer listenerwire.SendResponse
	if response.Code != http.StatusOK {
		return answer
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("UNKNOWN: decode the send's 200 answer %s: %v", response.Body.String(), err)
	}
	return answer
}

// agentEntry is the Legion agent entry of sessionID for issue <PROJECT>-number of project.
func agentEntry(sessionID, project, number, role string) legionagents.Entry {
	issue := strings.ToUpper(project) + "-" + number
	entry := legionAgentEntry(sessionID, issue, role)
	entry.LegionProject, entry.RoleToken = project, legionclaim.RoleToken(project, issue, role)
	return entry
}

// handingOffDeps builds deps that hand off, as a shared listener's do, over the stores of an
// edge rig, whose own deps hand nothing off, as main builds an edge. Entry's agent is recorded, and
// its project answers.
func handingOffDeps(t *testing.T, rig *edgeRig, entry legionagents.Entry) *listenerDeps {
	t.Helper()
	if rig.deps.handoff != nil {
		t.Fatal("UNKNOWN: the edge's deps hand off; main builds an edge whose deps hand nothing off")
	}
	shared := holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{client: rig.deps.client, registry: rig.deps.registry, sessions: rig.deps.sessions,
		known: openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)}))
	holdDeliveryBounds(shared.delivery)
	useDispatchPrincipal(shared, rigDispatchPrincipal)
	stateAnswering(t, withLegionAgent(t, shared, entry), entry.LegionProject, true)
	return shared
}

// edgeSend sends from reader through the edge's routes to target with key.
func edgeSend(t *testing.T, rig *edgeRig, token, reader, target, key string) (*httptest.ResponseRecorder, listenerwire.SendResponse) {
	t.Helper()
	retry := rig.call(t, http.MethodPost, token, sendRoute, fmt.Sprintf(
		`{"target_session":%q,"source_session":%q,"source":"agent","message":"repeat the addressed key","idempotency_key":%q}`, target, reader, key))
	return retry, decodedSendAnswer(t, retry)
}

// requireHandoffAnswer requires the stored hand-off to recipient as the answer, as a duplicate. A
// hand-off answer names no state (handoffSendResponse), which tells it from the stored copy's
// answer to a stopped session.
func requireHandoffAnswer(t *testing.T, what string, retry *httptest.ResponseRecorder, answer listenerwire.SendResponse, recipient string) {
	t.Helper()
	if retry.Code != http.StatusOK || answer.Recipient != recipient || answer.RecipientState != session.Gone || answer.State != "" || !answer.Duplicate {
		t.Errorf("%s answers %d %s; want 200, the stored hand-off to %s, recipient_state gone and no state, as a duplicate",
			what, retry.Code, retry.Body.String(), recipient)
	}
}

// requireOrdinaryAnswer requires the answer a keyed retry to target gets where the listener answers
// no stored hand-off: 200, the stored copy as a duplicate, and what an ordinary send reads of target,
// a live session whose entry names no consumer delivery, so the send probes no relay: recipient_state
// live and state connected. Why says what any other answer tells the caller.
func requireOrdinaryAnswer(t *testing.T, what string, retry *httptest.ResponseRecorder, answer listenerwire.SendResponse, target, why string) {
	t.Helper()
	if retry.Code != http.StatusOK || !answer.Duplicate || answer.Recipient != target || answer.RecipientState != session.Live || answer.State != sessionStateConnected {
		t.Errorf("%s answers %d %s; want 200, the stored copy as a duplicate for %s, recipient_state %s and state %s, as an ordinary send reads the live session: %s",
			what, retry.Code, retry.Body.String(), target, session.Live, sessionStateConnected, why)
	}
}

// requireHiddenRecipientAnswer requires the answer a keyed retry gets where the listener does not show
// hidden, the stored hand-off's recipient: 200, the stored hand-off as a duplicate, recipient "", and
// no mention of hidden. Why says what any other answer tells the caller.
func requireHiddenRecipientAnswer(t *testing.T, what string, retry *httptest.ResponseRecorder, answer listenerwire.SendResponse, hidden, why string) {
	t.Helper()
	if retry.Code != http.StatusOK || !answer.Duplicate || answer.Recipient != "" || strings.Contains(retry.Body.String(), hidden) {
		t.Errorf("%s answers %d %s; want 200, the stored hand-off as a duplicate, recipient \"\" and no mention of %s: %s",
			what, retry.Code, retry.Body.String(), hidden, why)
	}
}

// requireNothingStoredAgain requires the first send's one hand-off to recipient on the stream,
// in project, and no session copy for target.
func requireNothingStoredAgain(t *testing.T, client *bus.Client, project, recipient, target string) {
	t.Helper()
	if count, _ := projectHandoffs(t, client, project, recipient); count != 1 {
		t.Errorf("after the retry the stream holds %d hand-offs for %s; want the first send's one", count, recipient)
	}
	if count := keyedBoundaryStoredOn(t, client, contracts.LegacyAgentSubject(target)); count != 0 {
		t.Errorf("after the retry the stream holds %d session copies for %s; want none", count, target)
	}
}

// requireStoredHandoff requires the first send's one hand-off to recipient, in project, and, with
// bare, that it carries no project and no role token.
func requireStoredHandoff(t *testing.T, client *bus.Client, project, recipient string, bare bool) {
	t.Helper()
	count, data := projectHandoffs(t, client, project, recipient)
	if count != 1 {
		t.Fatalf("UNKNOWN: the stream holds %d hand-offs for %s after the first send; want 1", count, recipient)
	}
	if !bare {
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("UNKNOWN: decode the stored hand-off %s: %v", data, err)
	}
	for _, field := range []string{"project", "role_token"} {
		if _, carried := fields[field]; carried {
			t.Fatalf("UNKNOWN: the stored hand-off %s carries %q; want the form a build stored before hand-offs carried it", data, field)
		}
	}
}

// bareHandoffs stores each hand-off as a build did before hand-offs carried their agent's project and
// role token: under the same subject and message id, without those two fields. It stands in for
// legionHandoff.retain.
func bareHandoffs(client *bus.Client) func(context.Context, string, []byte, string) (bus.StoredAck, error) {
	return func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			return bus.StoredAck{}, fmt.Errorf("decode the hand-off to store it without its project and role token: %w", err)
		}
		delete(fields, "project")
		delete(fields, "role_token")
		bare, err := json.Marshal(fields)
		if err != nil {
			return bus.StoredAck{}, fmt.Errorf("encode the hand-off without its project and role token: %w", err)
		}
		return client.PublishRetained(ctx, subject, bare, msgID)
	}
}

// offsetNow is the time offset ahead of the wall clock.
func offsetNow(offset *atomic.Int64) func() time.Time {
	return func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
}

// ageListPastStale moves the clock of the listener's copy of the private-project list, which
// offsetNow(offset) runs, past privateProjectsStale, so the listener no longer knows which projects
// are private.
func ageListPastStale(t *testing.T, rig *privateRig, offset *atomic.Int64) {
	t.Helper()
	offset.Store(int64(privateProjectsStale + time.Minute))
	if _, readable := rig.private.current(); readable {
		t.Fatal("UNKNOWN: the listener still reads the private-project list after its copy aged past privateProjectsStale")
	}
}

// wakeWatch counts the agent wake reports a listener's deps publish.
type wakeWatch struct {
	reporter *wakeReporter
	wakes    *natsgo.Subscription
}

// watchEdgeWakes gives the edge's deps a wake reporter, as main gives every listener one, and watches it.
func watchEdgeWakes(t *testing.T, rig *edgeRig) wakeWatch {
	t.Helper()
	rig.deps.wakes = newRigWakeReporter(t, rig.url)
	return wakeWatch{reporter: rig.deps.wakes, wakes: subscribeWakes(t, rig.harness.client.Conn)}
}

// privateWakes watches the wake reporter a private rig's deps hold.
func privateWakes(rig *privateRig) wakeWatch {
	return wakeWatch{reporter: rig.deps.wakes, wakes: rig.wakes}
}

// agentWakes counts the agent wake reports published since the last count: once the reporter has
// none in flight, it publishes a marker report through the reporter's client and counts the agent
// reports the watch receives before the marker.
func (w wakeWatch) agentWakes(t *testing.T) int {
	t.Helper()
	awaitNoWakeInFlight(t, w.reporter)
	marker, eventID := "ses_wake_marker_"+id.New(), id.New()
	item, ok := wakeReportEnvelope(logging.NewWithWriter("test", io.Discard), wakeReport{Kind: wakeKindAgent, Session: marker, At: contracts.NowMillis()}, eventID, "legion.wake."+eventID)
	if !ok {
		t.Fatalf("UNKNOWN: build the marker wake report naming %s", marker)
	}
	if err := w.reporter.client.PublishWithin(testwait.Context(t), item); err != nil {
		t.Fatalf("UNKNOWN: publish the marker wake report naming %s: %v", marker, err)
	}
	ctx := testwait.Context(t)
	count := 0
	for {
		msg, err := w.wakes.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("UNKNOWN: no marker wake report naming %s arrived: %v", marker, err)
		}
		report := wakeReportIn(t, msg)
		if wakeNamed(report, wakeKindAgent, marker) {
			return count
		}
		if report.Kind == wakeKindAgent {
			count++
		}
	}
}

// requireNone requires that what published no agent wake report since the last count. A keyed retry
// publishes nothing again: the first send handed the message off and raised no wake.
func (w wakeWatch) requireNone(t *testing.T, what string) {
	t.Helper()
	if count := w.agentWakes(t); count != 0 {
		t.Errorf("%s published %d agent wake reports; want none, since the first send handed the message off and raised none", what, count)
	}
}

// An edge listener answers a keyed retry that meets a Legion hand-off, which a shared listener
// stored under the target's keyed id for another recipient, B, by B's Legion agent as well as by
// B's session record. B's record lists PRIV, a project the edge serves, since the edge rig's
// repository stand-in serves PRIV, and its gone state is dropped, so the record alone would show B.
// The answer names no B where the edge does not show B's agent: a gone agent of INFRA, a project
// the edge does not serve; the same agent after B registers again in PRIV; and a gone agent of PRIV.
// Such an answer is 200, the stored hand-off as a duplicate, with recipient "", and the retry
// publishes no wake.
//
// The path is latent in production. The first send must be role-marked under Dispatch's principal
// with a caller-key source (source agent), and Dispatch's client always sends source dispatch. The
// test drives that first send as TestAKeyedRepeatShowsOnlyAnAuthorizedStoredHandoffRecipient does,
// through callerKeyPost, on deps that hand off as a shared listener's do. The retry goes through the
// edge's routes, whose deps hand nothing off, as main builds an edge.
//
// Control: B's agent works for PRIV and B registers again in PRIV before the retry. The edge shows
// that agent, so the answer names B as the recipient of the stored hand-off.
func TestAnEdgeKeyedRetryNamesNoHiddenAgentOfAStoredHandoff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		agentProject   string
		registersAgain bool
		control        bool
	}{
		{"a gone agent of a project the edge does not serve", "infra", false, false},
		{"a live agent of a project the edge does not serve", "infra", true, false},
		{"a gone agent of the edge's project", "priv", false, false},
		{"control: a live agent of the edge's project", "priv", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const original, actual, reader = "ses_tester_edge_original", "ses_tester_edge_actual", "ses_tester_edge_reader"
			const key = "tester-edge-handoff:steer"
			rig := newEdgeRigServing(t, []string{"PRIV"})
			watch := watchEdgeWakes(t, rig)
			entry := agentEntry(actual, row.agentProject, "206", "reviewer")
			shared := handingOffDeps(t, rig, entry)
			rig.placeElsewhere(t, original, "PRIV")
			putFields(t, rig.harness.client.JS(), bus.SessionBucket, actual, map[string]any{"session_id": actual, "machine_id": "shared-listener",
				"projects": []string{"PRIV"}, "updated_at": rig.harness.sessionClock.Now().Add(-3 * time.Hour).UnixMilli(), "self_subscribed": true})
			testwait.Eventually(t, "the edge's copy of the gone record of "+actual, func() bool {
				found, state := rig.deps.sessions.Lookup(actual)
				return found.SessionID == actual && state == session.Gone
			})
			token := rig.personToken(reader, "PRIV")
			requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "UNKNOWN: the edge reader's registration")

			first := callerKeyPost(t, shared, "send", map[string]any{
				"target_session": original, "role": entry.RoleToken,
				"source": "agent", "source_session": "ses_tester_edge_first_sender",
				"message": "for the role's recipient", "idempotency_key": key,
			}, callerKeyCredential{principal: rigDispatchPrincipal})
			if stored := decodedSendAnswer(t, first); first.Code != http.StatusOK || stored.Recipient != actual || stored.Duplicate {
				t.Fatalf("UNKNOWN: the role-marked first send to %s answers %d %s; want 200, a new hand-off to %s", original, first.Code, first.Body.String(), actual)
			}
			requireStoredHandoff(t, rig.harness.client, entry.LegionProject, actual, false)
			if row.registersAgain {
				rig.placeElsewhere(t, actual, "PRIV")
				if _, state := rig.deps.sessions.Lookup(actual); state != session.Live {
					t.Fatalf("UNKNOWN: %s is %s after it registered again; want live", actual, state)
				}
			}

			watch.agentWakes(t)
			retry, answer := edgeSend(t, rig, token, reader, original, key)
			what := "the edge reader's keyed retry to " + original
			if row.control {
				requireHandoffAnswer(t, what, retry, answer, actual)
			} else {
				requireHiddenRecipientAnswer(t, what, retry, answer, actual,
					fmt.Sprintf("naming %s tells the reader of %s, %s (issue %s), which the edge does not show", actual, actual, row.name, entry.Issue))
			}
			watch.requireNone(t, what)
			requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, actual, original)
		})
	}
}

// The target itself at the edge. Deps that hand off, as a shared listener's do, hand a keyed send
// to S, a stopped Legion agent with no session entry and no record, to S's daemon. S then registers
// again in PRIV, and a reader at the edge, which serves PRIV, sends to S with the key. The retry
// finds S's entry standing, and the keyed lookup finds the stored hand-off to S itself. When S's
// agent works for INFRA, the edge does not show it, so the reader is not answered recipient_state
// gone for the live S, which would tell it that S has such an agent: the answer is the ordinary one
// to the live S, the stored copy as a duplicate, and the retry publishes no wake. No Dispatch
// principal is needed.
//
// Where S's agent works for PRIV and its hand-off is stored with no project and no role token
// (bareHandoffs), the edge cannot judge the agent by that hand-off, and the reader gets the
// ordinary answer too.
//
// Control: S's agent works for PRIV, which the edge shows, and the reader is answered the hand-off.
func TestAnEdgeKeyedRetryToItsTargetTellsNoHiddenHandoff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		agentProject string
		bare         bool
		control      bool
	}{
		{"an agent of a project the edge does not serve", "infra", false, false},
		{"an agent of the edge's project whose stored hand-off carries no project or role token", "priv", true, false},
		{"control: an agent of the edge's project", "priv", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const agent, reader = "ses_tester_edge_target", "ses_tester_edge_target_reader"
			const key = "tester-edge-target:steer"
			rig := newEdgeRigServing(t, []string{"PRIV"})
			watch := watchEdgeWakes(t, rig)
			entry := agentEntry(agent, row.agentProject, "31", "implementer")
			shared := handingOffDeps(t, rig, entry)
			if row.bare {
				shared.handoff.retain = bareHandoffs(shared.client)
			}
			token := rig.personToken(reader, "PRIV")
			requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "UNKNOWN: the edge reader's registration")

			first := callerKeyPost(t, shared, "send", map[string]any{
				"target_session": agent, "source": "agent", "source_session": "ses_tester_edge_target_first_sender",
				"message": "for the agent", "idempotency_key": key,
			}, callerKeyCredential{})
			if handed := decodedSendAnswer(t, first); first.Code != http.StatusOK || handed.Recipient != agent || handed.RecipientState != session.Gone || handed.Duplicate {
				t.Fatalf("UNKNOWN: the first keyed send to the stopped agent %s answers %d %s; want 200, a new hand-off to its daemon", agent, first.Code, first.Body.String())
			}
			requireStoredHandoff(t, rig.harness.client, entry.LegionProject, agent, row.bare)
			rig.placeElsewhere(t, agent, "PRIV")
			if _, state := rig.deps.sessions.Lookup(agent); state != session.Live {
				t.Fatalf("UNKNOWN: %s is %s after it registered again; want live", agent, state)
			}

			watch.agentWakes(t)
			retry, answer := edgeSend(t, rig, token, reader, agent, key)
			what := "the edge reader's keyed retry to the live session " + agent
			if row.control {
				requireHandoffAnswer(t, what, retry, answer, agent)
			} else {
				requireOrdinaryAnswer(t, what, retry, answer, agent,
					fmt.Sprintf("recipient_state gone tells it that %s has a Legion agent of %s, which the edge does not show", agent, entry.Issue))
			}
			watch.requireNone(t, what)
			requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, agent, agent)
		})
	}
}

const retryAgent = "ses_tester_handed_then_registered"

// retry is one schedule on a shared listener while PRIV is private. A caller whose token names
// PRIV sends with a key to S, a stopped Legion agent of agentProject with no session entry and no
// record, and the send is handed to S's daemon. S then registers again in INFRA, and a second caller
// who knows S and the key sends to S with the key. That caller's token is a named token of INFRA
// alone, unless sees is set: then it is a person's token that names INFRA and PRIV. With narrowed,
// the stream stops capturing the keyed lookup's lane before the second send, so the lookup is
// skipped and the send's publish meets the stored hand-off as a duplicate. With bare, the listener
// stores the hand-off without its agent's project and role token, as a build did before hand-offs
// carried them (bareHandoffs). With listUnread, the listener's copy of the private-project list is
// past privateProjectsStale before the second send (ageListPastStale).
type retry struct {
	agentProject                     string
	narrowed, sees, bare, listUnread bool
}

func (s retry) run(t *testing.T) (*httptest.ResponseRecorder, listenerwire.SendResponse) {
	t.Helper()
	const agent, sender, reader = retryAgent, "ses_tester_priv_sender", "ses_tester_second_caller"
	const key = "tester-handed-then-registered"
	var offset atomic.Int64
	rig := newPrivateRigWith(t, privateRigOptions{now: offsetNow(&offset),
		relay: newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, bus.WithStreamSubjectsRefresh(100*time.Millisecond))})
	entry := agentEntry(agent, s.agentProject, "31", "implementer")
	stateAnswering(t, withLegionAgent(t, rig.deps, entry), entry.LegionProject, true)
	if s.bare {
		rig.deps.handoff.retain = bareHandoffs(rig.deps.client)
	}
	rig.makePrivate(t, "PRIV")
	watch := privateWakes(rig)
	send := func(token, from string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPost, token, sendRoute,
			fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the agent","idempotency_key":%q}`, agent, from, key))
	}

	first := send(rig.personToken(sender, "PRIV"), sender)
	if handed := decodedSendAnswer(t, first); first.Code != http.StatusOK || handed.Recipient != agent || handed.RecipientState != session.Gone || handed.Duplicate {
		t.Fatalf("UNKNOWN: the first keyed send to the stopped agent %s answers %d %s; want 200, a new hand-off to its daemon", agent, first.Code, first.Body.String())
	}
	requireStoredHandoff(t, rig.harness.client, entry.LegionProject, agent, s.bare)
	rig.placeElsewhere(t, agent, "INFRA")
	if _, state := rig.deps.sessions.Lookup(agent); state != session.Live {
		t.Fatalf("UNKNOWN: %s is %s after it registered again; want live", agent, state)
	}
	if s.narrowed {
		lane := narrowAwayLookupLane(t, rig.deps.client, contracts.LegacyAgentSubject(agent))
		for subject, want := range map[string]bool{
			lane: false, contracts.LegacyAgentSubject(agent): true, listenerwire.LegionHandoffSubject(entry.LegionProject, agent): true,
		} {
			if rig.deps.client.DeployedStreamCaptures(subject) != want {
				t.Fatalf("UNKNOWN: after the narrowing the deployed stream captures %s: %t; want %t", subject, !want, want)
			}
		}
	}
	if s.listUnread {
		ageListPastStale(t, rig, &offset)
	}

	token := rig.namedToken(reader, "INFRA")
	if s.sees {
		token = rig.personToken(reader, "INFRA", "PRIV")
	}
	watch.agentWakes(t)
	retry := send(token, reader)
	watch.requireNone(t, "the second caller's keyed send to "+agent)
	requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, agent, agent)
	return retry, decodedSendAnswer(t, retry)
}

type retryRow struct {
	name     string
	schedule retry
	control  bool
}

// runRetryRows runs each row's schedule. A control requires the stored hand-off as the second
// send's answer; any other row requires the ordinary answer to the live session, and leak says what
// any other answer tells the second caller.
func runRetryRows(t *testing.T, leak string, rows []retryRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			retry, answer := row.schedule.run(t)
			what := "the second caller's keyed send to the live session " + retryAgent
			if row.control {
				requireHandoffAnswer(t, what, retry, answer, retryAgent)
			} else {
				requireOrdinaryAnswer(t, what, retry, answer, retryAgent, leak)
			}
		})
	}
}

const recipientRetryOriginal, recipientRetryActual = "ses_tester_recipient_original", "ses_tester_recipient_actual"

// recipientRetry is the shared listener's schedule of
// TestAKeyedRepeatShowsOnlyAnAuthorizedStoredHandoffRecipient while PRIV is private. Deps that hand
// off hand a role-marked keyed send to O, a live session of INFRA, to B, the role's Legion agent of
// agentProject, which has no session entry and whose known-session record lists INFRA, so B's
// session shows to a caller of INFRA. A caller whose token is a named token of INFRA alone then sends
// to O with the key, and the keyed lookup finds the stored hand-off to B. Bare and listUnread are as
// for retry.
//
// The first send is latent in production, as TestAnEdgeKeyedRetryNamesNoHiddenAgentOfAStoredHandoff
// says: it is role-marked under Dispatch's principal with a caller-key source (source agent).
type recipientRetry struct {
	agentProject     string
	bare, listUnread bool
}

func (s recipientRetry) run(t *testing.T) (*httptest.ResponseRecorder, listenerwire.SendResponse) {
	t.Helper()
	const original, actual, reader = recipientRetryOriginal, recipientRetryActual, "ses_tester_recipient_caller"
	const key = "tester-stored-recipient:steer"
	var offset atomic.Int64
	rig := newPrivateRigWith(t, privateRigOptions{now: offsetNow(&offset)})
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	entry := agentEntry(actual, s.agentProject, "206", "reviewer")
	stateAnswering(t, withLegionAgent(t, rig.deps, entry), entry.LegionProject, true)
	if s.bare {
		rig.deps.handoff.retain = bareHandoffs(rig.deps.client)
	}
	rig.placeElsewhere(t, original, "INFRA")
	registerScoped(t, rig.deps.known, "named:INFRA:outside@example.com", []string{"INFRA"}, actual)
	rig.makePrivate(t, "PRIV")
	watch := privateWakes(rig)

	first := callerKeyPost(t, rig.deps, "send", map[string]any{
		"target_session": original, "role": entry.RoleToken,
		"source": "agent", "source_session": "ses_tester_recipient_first_sender",
		"message": "for the role's recipient", "idempotency_key": key,
	}, callerKeyCredential{principal: rigDispatchPrincipal})
	if stored := decodedSendAnswer(t, first); first.Code != http.StatusOK || stored.Recipient != actual || stored.Duplicate {
		t.Fatalf("UNKNOWN: the role-marked first send to %s answers %d %s; want 200, a new hand-off to %s", original, first.Code, first.Body.String(), actual)
	}
	requireStoredHandoff(t, rig.harness.client, entry.LegionProject, actual, s.bare)
	if s.listUnread {
		ageListPastStale(t, rig, &offset)
	}

	watch.agentWakes(t)
	retry := rig.call(t, http.MethodPost, rig.namedToken(reader, "INFRA"), sendRoute,
		fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"repeat the addressed key","idempotency_key":%q}`, original, reader, key))
	watch.requireNone(t, "the caller's keyed send to "+original)
	requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, actual, original)
	return retry, decodedSendAnswer(t, retry)
}

type recipientRetryRow struct {
	name     string
	schedule recipientRetry
	control  bool
}

// runRecipientRetryRows runs each row's schedule. A control requires the stored hand-off to B as
// the answer; any other row requires the stored hand-off with no recipient, and leak says what any
// other answer tells the caller.
func runRecipientRetryRows(t *testing.T, leak string, rows []recipientRetryRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			retry, answer := row.schedule.run(t)
			what := "the caller's keyed send to " + recipientRetryOriginal
			if row.control {
				requireHandoffAnswer(t, what, retry, answer, recipientRetryActual)
			} else {
				requireHiddenRecipientAnswer(t, what, retry, answer, recipientRetryActual, leak)
			}
		})
	}
}

// A keyed retry to the same recipient after it registered again finds S's entry standing, and its
// keyed lookup finds the stored hand-off to S itself. A caller of INFRA alone is not answered
// recipient_state gone for the live S when S's agent works for PRIV, since that would tell it that S
// has a Legion agent of PRIV, which it cannot see: it gets the ordinary answer to the live S, and the
// retry publishes no wake. No Dispatch principal is needed.
//
// Controls: the same caller of INFRA alone, when S's agent works for INFRA, and a caller whose token
// names PRIV, when S's agent works for PRIV, are each answered the stored hand-off.
func TestAKeyedRetryToAnAgentThatRegisteredAgainTellsNoHiddenHandoff(t *testing.T) {
	t.Parallel()
	runRetryRows(t, "recipient_state gone tells a caller of INFRA alone that the session has a Legion agent of PRIV, which it does not see", []retryRow{
		{"a caller of INFRA alone and an agent of PRIV", retry{agentProject: "priv"}, false},
		{"control: a caller of INFRA alone and an agent of INFRA", retry{agentProject: "infra"}, true},
		{"control: a caller that sees PRIV and an agent of PRIV", retry{agentProject: "priv", sees: true}, true},
	})
}

// The same schedules, with the stream narrowed as the quiesce narrows it, so it no longer captures
// the lookup's lane (narrowAwayLookupLane): the keyed lookup is skipped, and the send's publish
// under the same keyed id meets the stored hand-off as a duplicate.
//
// Controls: as for the lookup, through the same publish.
func TestAKeyedPublishThatMeetsAStoredHandoffTellsNoHiddenHandoff(t *testing.T) {
	t.Parallel()
	runRetryRows(t, "recipient_state gone tells a caller of INFRA alone that the session has a Legion agent of PRIV, which it does not see", []retryRow{
		{"a caller of INFRA alone and an agent of PRIV", retry{agentProject: "priv", narrowed: true}, false},
		{"control: a caller of INFRA alone and an agent of INFRA", retry{agentProject: "infra", narrowed: true}, true},
		{"control: a caller that sees PRIV and an agent of PRIV", retry{agentProject: "priv", narrowed: true, sees: true}, true},
	})
}

// A failed judgment. A keyed retry meets a stored hand-off while the listener cannot judge whether
// the caller sees the hand-off's agent, and the answer is not that hand-off: the hand-off's target
// gets the ordinary answer, another recipient goes unnamed, and the retry publishes no wake. The
// judgment fails two ways. The stored hand-off carries no project and no role token, as a build
// stored it before hand-offs carried them (bare), and the hand-off's agent works for INFRA, so that
// only the missing fields stand between the caller and an answer. Or, on a shared listener, the
// caller's token does not name the agent's project, and the listener's copy of the private-project
// list is too old to say whether that project is private (listUnread): PRIV, which is private, or
// PUB, which is public.
//
// The target's schedule is the lookup's witness (retry): S registers again in INFRA, and the second
// caller's token names INFRA alone. Another recipient's is the shared listener's of
// TestAKeyedRepeatShowsOnlyAnAuthorizedStoredHandoffRecipient (recipientRetry).
//
// A target with no session entry. The bare hand-off goes to S, which has no session entry and no
// record at the retry, on agentReadRetry's schedule with no fault: the retry's own read places S
// and shows its agent. The ordinary answer to S is the stored copy to a stopped session, state
// stopped and recipient_state gone, and the retry publishes no wake, though the ordinary send to a
// stopped agent with no hand-off raises one: a retry publishes nothing again.
//
// Controls: the hand-off is whole and the list is read, with an agent of INFRA, which the token
// names, or of PUB, which is public; the caller is answered the stored hand-off, which names its
// recipient.
func TestAKeyedRetryWhoseAgentJudgmentFailsTellsNoHandoff(t *testing.T) {
	t.Parallel()
	runRetryRows(t, "the listener cannot judge whether the caller sees the session's Legion agent, so the answer is not the stored hand-off", []retryRow{
		{"a stored hand-off that carries no project or role token", retry{agentProject: "infra", bare: true}, false},
		{"the private-project list unreadable and an agent of PRIV", retry{agentProject: "priv", listUnread: true}, false},
		{"the private-project list unreadable and an agent of PUB", retry{agentProject: "pub", listUnread: true}, false},
		{"control: a whole hand-off and the private-project list read", retry{agentProject: "infra"}, true},
		{"control: an agent of PUB and the private-project list read", retry{agentProject: "pub"}, true},
	})
	runRecipientRetryRows(t, "the listener cannot judge whether the caller sees the recipient's Legion agent, so the answer names no recipient", []recipientRetryRow{
		{"another recipient and a stored hand-off that carries no project or role token", recipientRetry{agentProject: "infra", bare: true}, false},
		{"another recipient, the private-project list unreadable and an agent of PRIV", recipientRetry{agentProject: "priv", listUnread: true}, false},
		{"another recipient, the private-project list unreadable and an agent of PUB", recipientRetry{agentProject: "pub", listUnread: true}, false},
		{"control: another recipient, a whole hand-off and the private-project list read", recipientRetry{agentProject: "infra"}, true},
		{"control: another recipient, an agent of PUB and the private-project list read", recipientRetry{agentProject: "pub"}, true},
	})
	t.Run("a stored hand-off that carries no project or role token, to a target with no session entry", func(t *testing.T) {
		t.Parallel()
		retry, answer := agentReadRetry{agentProject: "infra", bare: true}.run(t)
		if retry.Code != http.StatusOK || !answer.Duplicate || answer.Recipient != agentReadAgent || answer.State != sessionStateStopped || answer.RecipientState != session.Gone {
			t.Errorf("the second caller's keyed send to %s answers %d %s; want 200, the stored copy as a duplicate for %s, state %s and recipient_state %s, the ordinary answer to a session with no entry: the listener cannot judge whether the caller sees its Legion agent, so the answer is not the stored hand-off",
				agentReadAgent, retry.Code, retry.Body.String(), agentReadAgent, sessionStateStopped, session.Gone)
		}
	})
}

func resentHandoffs(retain func(context.Context, string, []byte, string) (bus.StoredAck, error)) func(context.Context, string, []byte, string) (bus.StoredAck, error) {
	return func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error) {
		if _, err := retain(ctx, subject, data, msgID); err != nil {
			return bus.StoredAck{}, err
		}
		ack, err := retain(ctx, subject, data, msgID)
		if err == nil && !ack.Duplicate {
			return bus.StoredAck{}, fmt.Errorf("the hand-off sent again under message id %s was stored again at sequence %d; want the stream's duplicate verdict", msgID, ack.Sequence)
		}
		ack.Resent = true
		return ack, err
	}
}

// An unkeyed send whose hand-off meets its own stored hand-off. A send without idempotency_key
// still hands off under a message id, so a hand-off whose acknowledgement was lost is sent again,
// and the stream answers it as a duplicate of the hand-off it stored (resentHandoffs). S is a
// stopped Legion agent of INFRA with no session entry and no record, on a shared listener while
// PRIV is private, and a caller whose token is a named token of INFRA alone sends to S. Where the
// stored hand-off carries no project and no role token, as a build stored it before hand-offs
// carried them (bareHandoffs), the listener cannot judge whether the caller sees S's agent, so the
// answer is not the hand-off. It is the stored copy's ordinary answer to a session with no entry,
// as a keyed retry that meets that hand-off gets: 200, recipient S, state stopped and
// recipient_state gone. The copy is the send's own, so the answer is no duplicate, and the send
// raises no wake and stores nothing again.
//
// Control: the stored hand-off is whole, and the caller is answered that hand-off to S: recipient
// S, recipient_state gone and no state.
func TestAnUnkeyedSendThatMeetsItsOwnStoredHandoffTellsNoHiddenHandoff(t *testing.T) {
	t.Parallel()
	const agent, caller = "ses_tester_resent_handoff_agent", "ses_tester_resent_handoff_caller"
	for _, row := range []struct {
		name  string
		bare  bool
		state string
	}{
		{"a stored hand-off that carries no project or role token", true, sessionStateStopped},
		{"control: a whole stored hand-off", false, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			entry := agentEntry(agent, "infra", "52", "implementer")
			stateAnswering(t, withLegionAgent(t, rig.deps, entry), entry.LegionProject, true)
			retain := rig.deps.client.PublishRetained
			if row.bare {
				retain = bareHandoffs(rig.deps.client)
			}
			rig.deps.handoff.retain = resentHandoffs(retain)
			rig.makePrivate(t, "PRIV")
			watch := privateWakes(rig)
			watch.agentWakes(t)

			send := rig.call(t, http.MethodPost, rig.namedToken(caller, "INFRA"), sendRoute,
				fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the agent"}`, agent, caller))
			answer := decodedSendAnswer(t, send)
			if count := watch.agentWakes(t); count != 0 {
				t.Errorf("the unkeyed send to %s published %d agent wake reports; want none, since it handed the message off", agent, count)
			}
			requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, agent, agent)
			if send.Code != http.StatusOK || answer.Duplicate || answer.Recipient != agent || answer.RecipientState != session.Gone || answer.State != row.state {
				t.Errorf("the unkeyed send to %s whose hand-off met its own stored hand-off answers %d %s; want 200, recipient %s, recipient_state %s and state %q, as no duplicate",
					agent, send.Code, send.Body.String(), agent, session.Gone, row.state)
			}
		})
	}
}
