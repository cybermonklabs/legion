package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func (m *sessionRelays) expiryAccessFacts(sessionID string, stored bus.StoredMessage) session.ExpiryAccessFacts {
	facts, _ := m.expiryFactsAndRecipient(sessionID, stored)
	return facts
}

func (m *sessionRelays) permitsExpiry(ctx context.Context, sessionID string, lost ...session.ExpiryAccessFacts) func(session.ExpiryAccessFacts) bool {
	candidates := make([]session.ExpiryCandidate, len(lost))
	for i, facts := range lost {
		candidates[i].AccessFacts = facts
	}
	verdicts := m.expiryVerdicts(ctx, sessionID, candidates)
	return func(facts session.ExpiryAccessFacts) bool { return verdicts(facts).action == framePass }
}

func listenerCredentialToken(t *testing.T, rig *privateRig, sessionID, person string, projects ...string) string {
	t.Helper()
	token := sessionID + ":" + person + ":" + strings.Join(projects, ",")
	answer := sessionAnswer(sessionID, person, rig.caller.JKT())
	answer.Projects = slices.Sorted(slices.Values(projects))
	rig.broker.Says(token, answer)
	return token
}

func TestAStaleUseReportCannotReplaceANewerReceivingRegistration(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"registration", "claim"} {
		t.Run(path, func(t *testing.T) {
			rig := newPrivateRig(t)
			firstArrived, nextArrived := make(chan struct{}, 1), make(chan struct{}, 4)
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item != nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
				}
				if len(request.Credential.Projects) == 1 {
					firstArrived <- struct{}{}
					select {
					case <-release:
						return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
					case <-ctx.Done():
						return bus.DispatchSessionAccessAnswer{}, ctx.Err()
					}
				}
				nextArrived <- struct{}{}
				return bus.DispatchSessionAccessAnswer{}, errors.New("the newer credential's report failed")
			})
			first := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
			requireStatus(t, rig.subscribe(t, first, privIntruder), http.StatusOK, "registration before its report finishes")
			testwait.Receive(t, "the first replica's delayed report", firstArrived)
			second := *rig.deps
			second.receivingReports = newReceivingReports(rig.harness.client, rig.deps.receivingReports.access, rig.harness.config.logger)
			routes := http.NewServeMux()
			registerV1Routes(routes, &second, "test-machine", rig.harness.config.logger)
			handler := apiAuth(listenerAPIAuth{brokers: rig.brokers, logger: rig.harness.config.logger}, routes)
			changed := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
			call := func(endpoint, body string) *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, brokerTokenRequest(t, rig.caller, http.MethodPost, endpoint, changed, body))
				return response
			}
			if path == "claim" {
				requireStatus(t, call("/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"stale-report-role"}`, privIntruder)),
					http.StatusOK, "the newer credential's claim")
			} else {
				requireStatus(t, call("/v1/interests/subscribe", consumerRegistration(privIntruder, "epoch-1")),
					http.StatusOK, "the newer credential's registration")
			}
			testwait.Receive(t, "the second replica's failed report", nextArrived)
			waitForSecond := func() {
				t.Helper()
				testwait.Eventually(t, "the second replica's report to finish", func() bool {
					second.receivingReports.mu.Lock()
					defer second.receivingReports.mu.Unlock()
					return len(second.receivingReports.pending) == 0
				})
			}
			waitForSecond()
			expected := listenerwire.SessionCredential{Person: "outside@example.com", Projects: []string{"INFRA", "PRIV"}, Broker: true}
			before, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
			credential, known := before.ReceivingCredential()
			if err != nil || !found || !known || !credential.Equal(expected) || before.Receiving.Settled {
				t.Fatalf("the newer operation lost or settled its credential: %+v found=%t known=%t err=%v", before, found, known, err)
			}
			revision := testnats.LastSequence(t, rig.harness.client.Conn, bus.SessionBucket, privIntruder)
			unblock()
			awaitReceivingReports(t, rig)
			after, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
			credential, known = after.ReceivingCredential()
			if err != nil || !found || !known || !credential.Equal(expected) || after.Receiving.Settled ||
				after.AdmissionToken != before.AdmissionToken || testnats.LastSequence(t, rig.harness.client.Conn, bus.SessionBucket, privIntruder) != revision {
				t.Fatalf("the earlier report changed the newer registration: %+v found=%t known=%t err=%v", after, found, known, err)
			}
			requireStatus(t, call("/v1/interests/subscribe", consumerRegistration(privIntruder, "epoch-1")),
				http.StatusOK, "the newer credential's next registration")
			testwait.Receive(t, "the newer credential's retried report", nextArrived)
			waitForSecond()
		})
	}
}

func TestAFailedSessionUseReportRecoversThroughTheExistingReplay(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	var unavailable atomic.Bool
	judged := make(chan struct{}, 8)
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if unavailable.Load() {
			if request.Item != nil {
				judged <- struct{}{}
			}
			return bus.DispatchSessionAccessAnswer{}, errors.New("the database is unavailable")
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	first := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, first, privIntruder, infraEvent), http.StatusOK, "the first registration")
	unavailable.Store(true)
	changed := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, changed, privIntruder, infraEvent), http.StatusOK, "registration despite the failed credential report")
	item := listenerTestEnvelope(infraEvent, "recover-unacknowledged-frame")
	item.Source = "dispatch"
	if _, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the relay's unanswered item authorization", judged)
	marker, _ := rig.storeEvent(t, infraEvent)
	receiver.noneBefore(t, marker)
	unavailable.Store(false)
	requireStatus(t, rig.subscribe(t, changed, privIntruder, infraEvent), http.StatusOK, "the recovered credential report")
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("replay after recovery delivered %s, want retained frame %s", frame.item.EventID, item.EventID)
	}
}

func TestAStoredAnswerThatCannotAuthorizeAnItemKeepsItForRecovery(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"refused", "expired", "restricted"} {
		t.Run(mode, func(t *testing.T) {
			rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
			var available atomic.Bool
			var checks atomic.Int32
			listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
				}
				checks.Add(1)
				if available.Load() {
					return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
				}
				return bus.DispatchSessionAccessAnswer{}, errors.New("item authorizer unavailable")
			})
			answer := listenerPrivacyAnswer(t, rig.harness.client, bus.PrivacyAnswerOpen)
			var wallOffset atomic.Int64
			answer.wallNow = func() time.Time { return time.Now().Add(time.Duration(wallOffset.Load())) }
			attachPrivacyAnswer(rig, answer)
			receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
			token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA")
			requireStatus(t, rig.subscribe(t, token, privOwner, infraEvent), http.StatusOK, "the receiving registration")
			switch mode {
			case "refused":
				losePrivacyAnswer(t, answer)
			case "expired":
				wallOffset.Store(int64(31 * time.Second))
			case "restricted":
				if _, err := bus.WritePrivacyAnswer(t.Context(), rig.harness.client, bus.PrivacyAnswerRestricted, nil); err != nil {
					t.Fatal(err)
				}
				answer.refresh(t.Context())
			}
			item := listenerTestEnvelope(infraEvent, "withheld-"+mode)
			item.Source = "dispatch"
			allowed, err := rig.deps.delivery.recipientAllows(testwait.Context(t), privOwner, item)
			if allowed || err == nil {
				t.Fatalf("%s authorization = %t, %v, want unread and held", mode, allowed, err)
			}
			if _, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatal(err)
			}
			marker, _ := rig.storeEvent(t, infraEvent)
			receiver.noneBefore(t, marker)
			if mode != "restricted" && checks.Load() != 0 {
				t.Fatal("an unknown stored answer made a per-item question to Dispatch")
			}
			available.Store(true)
			answer.read = bus.ReadPrivacyAnswer
			answer.refresh(t.Context())
			if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != item.EventID {
				t.Fatalf("recovery delivered %s, want retained %s", got, item.EventID)
			}
		})
	}
}

func publishItem(t *testing.T, rig *privateRig, subject string, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func TestAFrameLosesTheInReplyToThatItsReceiverMayNotRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true, OmitInReplyTo: request.Item != nil && request.Session == privIntruder}, nil
	})
	receiver := func(sessionID, person string, projects ...string) *sessionStandIn {
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		token := listenerCredentialToken(t, rig, sessionID, person, projects...)
		requireStatus(t, rig.subscribe(t, token, sessionID, infraEvent), http.StatusOK, "the registration of "+sessionID)
		return standIn
	}
	inside, outside := receiver(privOwner, "alice", "INFRA", "PRIV"), receiver(privIntruder, "outside@example.com", "INFRA")
	item := listenerTestEnvelope(infraEvent, "a-reply-to-a-hidden-message")
	item.Source, item.InReplyTo = "dispatch", "the-hidden-message"
	publishItem(t, rig, infraEvent, item)

	if got, want := inside.noneBefore(t, item).msg.Data, marshalListenerEnvelope(t, item); !bytes.Equal(got, want) {
		t.Errorf("the frame that Dispatch says nothing about = %s, want the stored bytes %s", got, want)
	}
	unnamed := item
	unnamed.InReplyTo = ""
	if got, want := outside.noneBefore(t, item).msg.Data, marshalListenerEnvelope(t, unnamed); !bytes.Equal(got, want) {
		t.Errorf("the frame of a receiver who may not read the parent = %s, want %s", got, want)
	}
}

func TestAnItemTooLargeToAskAboutReachesItsSessionAsANoticeWithoutItsWords(t *testing.T) {
	t.Parallel()
	const (
		limit   = 64 << 10
		subject = "notifications.dispatch.issue.INFRA.INFRA-1.issue.updated"
		writer  = "ses_hidden_writer"
		summary = "what the writer says"
		repo    = "hidden-owner/hidden-repo"
	)
	_, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", limit), []string{"-js"}, true)
	rig := newPrivateRigWith(t, privateRigOptions{url: url, nakDelay: time.Millisecond})
	named := make(chan listenerwire.SessionAccessItem, 1)
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Named != nil {
			select {
			case named <- *request.Named:
			default:
			}
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true, SeesAll: true}, nil
	})
	person, projects := strings.Repeat("outside.", 12)+"person@example.com", []string{"INFRA"}
	for i := range 15 {
		projects = append(projects, fmt.Sprintf("PROJECT%03d", i))
	}
	standIn := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	token := listenerCredentialToken(t, rig, privIntruder, person, projects...)
	requireStatus(t, rig.subscribe(t, token, privIntruder, subject), http.StatusOK, "the registration with sixteen projects")
	event := func(eventID, title string) []byte {
		return alteredEvent(t, routed(t, issueEvent("INFRA", "issue.updated", map[string]string{"title": title}), subject, ""), func(item *contracts.Envelope) {
			item.EventID, item.SourceSession, item.PayloadSummary = eventID, writer, summary
			item.Payload = strings.Replace(item.Payload, `{`, `{"repo":"`+repo+`",`, 1)
		})
	}
	relayed := func(data []byte) relayedFrame {
		t.Helper()
		if _, err := rig.harness.client.JS().Publish(subject, data); err != nil {
			t.Fatal(err)
		}
		return receiveFrames(t, standIn, 1)[0]
	}
	small := event("dispatch-40", "a short title")
	if got := relayed(small).msg.Data; !bytes.Equal(got, small) {
		t.Fatalf("the frame of an item that fits its question = %s, want the stored bytes %s", got, small)
	}
	large := event("dispatch-42", bandText(t, func(title string) int {
		return len(event("dispatch-42", title)) + bus.RelayFrameHeaderBytes(subject)
	}, limit))
	var item contracts.Envelope
	if err := json.Unmarshal(large, &item); err != nil {
		t.Fatal(err)
	}
	if question := payloadJSON(t, bus.DispatchSessionAccessRequest{
		Session: privIntruder, Credential: &listenerwire.SessionCredential{Person: person, Projects: projects, Broker: true}, Item: &item,
	}); len(question) <= limit {
		t.Fatalf("UNKNOWN: the question about an item that just fits its frame takes %d bytes, want more than %d", len(question), limit)
	}
	frame := relayed(large)
	notice, detail := decodeNotice(t, frame.msg.Data)
	if notice.Source != "envoy" || detail.Reason != "too_large" || detail.EventID != "dispatch-42" || detail.StreamSeq != frame.seq || detail.Size != len(large) {
		t.Fatalf("the frame of an item too large to ask about = %.500s, want its too-large notice", frame.msg.Data)
	}
	for _, words := range []string{writer, summary, repo} {
		if bytes.Contains(frame.msg.Data, []byte(words)) {
			t.Errorf("the notice of an item that Dispatch did not read holds %q: %s", words, frame.msg.Data)
		}
	}
	if got, want := testwait.Receive(t, "the question that names the item", named), (listenerwire.SessionAccessItem{EventID: "dispatch-42", SourceEventID: "41", Topic: subject}); got != want {
		t.Errorf("the listener names %+v, want %+v", got, want)
	}
	socket := &relaySocket{
		sockets: &relaySockets{client: rig.harness.client, logger: rig.harness.config.logger, recipient: rig.relays.recipientWithholds, dispatchJudges: rig.relays.dispatchJudges},
		session: privIntruder, admitted: ciphertoken.Caller{Projects: projects}, repositories: &edgeRepositories{},
	}
	verdict, err := socket.noticeVerdict(&natsgo.Msg{Header: frame.msg.Header, Data: frame.msg.Data}, subject)
	if err != nil || verdict.action != framePass || !bytes.Equal(verdict.data(frame.msg.Data), frame.msg.Data) {
		t.Errorf("the relay socket gives the relay's notice the action %d and the reason %q, %v; want it passed with its bytes unchanged", verdict.action, verdict.reason, err)
	}
}

func TestAFrameFieldLeavesFromEveryPlace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, frame, want string }{
		{"first", `{"in_reply_to":"a" , "topic":"t"}`, `{ "topic":"t"}`},
		{"between others", `{"topic":"t", "in_reply_to":"a","role":"r"}`, `{"topic":"t","role":"r"}`},
		{"last", `{"topic":"t","in_reply_to":"a"}`, `{"topic":"t"}`},
		{"alone", `{"in_reply_to":"a"}`, `{}`},
		{"absent", `{"topic":"t"}`, `{"topic":"t"}`},
		{"only inside another field", `{"payload":{"in_reply_to":"a"}}`, `{"payload":{"in_reply_to":"a"}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, err := removeFrameField([]byte(row.frame), "in_reply_to"); err != nil || string(got) != row.want {
				t.Errorf("%s without its in_reply_to = %s, %v; want %s", row.frame, got, err, row.want)
			}
		})
	}
	if got, err := removeFrameField([]byte(`{"in_reply_to":"a","In_Reply_To":"b"}`), "in_reply_to"); err == nil {
		t.Errorf("a frame that names in_reply_to twice loses one of them: %s", got)
	}
}

func TestEveryUndecidedRecipientAnswerGivesItsFrameBack(t *testing.T) {
	t.Parallel()
	const role = "judged-role"
	type rigState struct {
		rig    *privateRig
		answer *privacyAnswer
		entry  session.SessionEntry
	}
	stored := func(change func(*session.SessionEntry), found bool, err error) func(rigState) {
		return func(state rigState) {
			entry := state.entry
			if change != nil {
				change(&entry)
			}
			state.rig.deps.sessions.SetStoredByWriterSeamForTest(privOwner, entry, found, err)
		}
	}
	answered := func(value string) func(rigState) {
		return func(state rigState) {
			started, wall := state.answer.times()
			state.answer.view.Store(&privacySnapshot{value: value, started: started, wall: wall})
		}
	}
	unread := errors.New("the session store cannot answer")
	replaced := func(entry *session.SessionEntry) { entry.AdmissionToken = id.New() }
	allows := bus.DispatchSessionAccessAnswer{Allowed: true, Payload: `{}`, PayloadSummary: "projected"}
	partHidden := bus.DispatchSessionAccessAnswer{PartHidden: true}
	for _, row := range []struct {
		name                    string
		answer                  bus.DispatchSessionAccessAnswer
		err                     error
		before, during, reading func(rigState)
		away, own, unasked      bool
		form                    bool
		holder                  string
		outcome                 recipientOutcome
		action                  frameAction
	}{
		{name: "a refused event of a followed topic (control)", outcome: recipientRefused, action: frameDrop},
		{name: "a refused item on the session's own subject", own: true, outcome: recipientRefused, action: frameGiveBack},
		{name: "a refused item on the session's own Dispatch form", form: true, outcome: recipientRefused, action: frameGiveBack},
		{name: "a refused copy of a role that the session holds", own: true, holder: privOwner, outcome: recipientRefused, action: frameGiveBack},
		{name: "an allowed item (control)", answer: allows, outcome: recipientAllowed, action: framePass},
		{name: "Dispatch fails", answer: allows, err: errors.New("the database is unavailable"), action: frameGiveBack},
		{name: "nothing answers", away: true, action: frameGiveBack},
		{name: "this process has no way to ask", unasked: true, action: frameGiveBack},
		{name: "the privacy answer is unknown", answer: allows, before: func(state rigState) { state.answer.view.Store(nil) }, action: frameGiveBack},
		{name: "the registration cannot be read", answer: allows, before: stored(nil, false, unread), action: frameGiveBack},
		{name: "no registration is stored", answer: allows, before: stored(nil, false, nil), action: frameGiveBack},
		{name: "a refusal without a recorded credential", before: stored(func(entry *session.SessionEntry) { entry.Receiving = nil }, true, nil), action: frameGiveBack},
		{name: "an allowed item without a recorded credential", answer: allows, before: stored(func(entry *session.SessionEntry) { entry.Receiving = nil }, true, nil), action: frameGiveBack},
		{name: "a refusal whose registration cannot be read again", during: stored(nil, false, unread), action: frameGiveBack},
		{name: "a refusal whose registration ended", during: stored(nil, false, nil), action: frameGiveBack},
		{name: "a refusal of an earlier registration", during: stored(replaced, true, nil), action: frameGiveBack},
		{name: "an allowed item of an earlier registration", answer: allows, during: stored(replaced, true, nil), action: frameGiveBack},
		{name: "a refusal once the privacy answer opened", during: answered(bus.PrivacyAnswerOpen), action: frameGiveBack},
		{name: "an allowed item once the privacy answer is unknown", answer: allows, during: func(state rigState) { state.answer.view.Store(nil) }, action: frameGiveBack},
		{name: "a refusal of a role that another session holds", holder: privIntruder, action: frameGiveBack},
		{name: "an allowed item of a role that another session holds", answer: allows, holder: privIntruder, action: frameGiveBack},
		{name: "a refusal of a role's item whose holder registers again while the claim is read", holder: privOwner, reading: stored(replaced, true, nil), action: frameGiveBack},
		{name: "an allowed item of a role whose holder registers again while the claim is read", answer: allows, holder: privOwner, reading: stored(replaced, true, nil), action: frameGiveBack},
		{name: "an allowed item of a role whose holder stays registered while the claim is read (control)", answer: allows, holder: privOwner, reading: stored(nil, true, nil), outcome: recipientAllowed, action: framePass},
		{name: "a role's item that another session holds, with nothing restricted and no Dispatch", away: true, holder: privIntruder, before: answered(bus.PrivacyAnswerOpen), outcome: recipientAllowed, action: framePass},
		{name: "an item with a hidden part on the session's own subject", answer: partHidden, own: true, outcome: recipientPartHidden, action: frameDrop},
		{name: "an item with a hidden part for an earlier registration", answer: partHidden, during: stored(replaced, true, nil), action: frameGiveBack},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state := rigState{rig: newPrivateRig(t)}
			var during atomic.Pointer[func()]
			listenerAccessService(t, state.rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
				}
				if change := during.Load(); change != nil {
					(*change)()
				}
				return row.answer, row.err
			})
			state.answer = listenerPrivacyAnswer(t, state.rig.harness.client, bus.PrivacyAnswerRestricted)
			attachPrivacyAnswer(state.rig, state.answer)
			token := listenerCredentialToken(t, state.rig, privOwner, "alice", "INFRA", "PRIV")
			requireStatus(t, state.rig.subscribe(t, token, privOwner), http.StatusOK, "the receiving registration")
			awaitReceivingReports(t, state.rig)
			item := listenerTestEnvelope(infraEvent, "undecided")
			item.Source, item.Payload = "dispatch", `{"key":"INFRA-1"}`
			if row.holder != "" {
				claimer := token
				if row.holder != privOwner {
					claimer = listenerCredentialToken(t, state.rig, row.holder, "outside@example.com", "INFRA")
					requireStatus(t, state.rig.subscribe(t, claimer, row.holder), http.StatusOK, "the role holder's registration")
				}
				requireStatus(t, state.rig.claimAs(t, claimer, row.holder, role), http.StatusOK, "the role claim of "+row.holder)
				awaitReceivingReports(t, state.rig)
				item.Topic = contracts.RoleTopicPrefix + role
			}
			entry, found, err := state.rig.deps.sessions.StoredByWriter(testwait.Context(t), privOwner)
			if err != nil || !found {
				t.Fatalf("read the registration: found=%t err=%v", found, err)
			}
			state.entry = entry
			if row.during != nil {
				change := func() { row.during(state) }
				during.Store(&change)
			}
			cfg := *state.rig.deps.delivery
			if row.away {
				_, elsewhere := testnats.Start(t)
				cfg.sessionAccess = bus.NewDispatchSessionAccess(setupPublishTestClientOn(t, elsewhere))
			}
			if row.reading != nil {
				claims := testnats.StartPublishRewriteRelayOn(t, state.rig.url, "$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket, func(request []byte) ([]byte, error) {
					row.reading(state)
					return request, nil
				})
				if cfg.registry, err = store.Open(t.Context(), setupPublishTestClientOn(t, claims.URL()).Conn, store.WithReplicas(1)); err != nil {
					t.Fatalf("open the registry that reads the role's claim: %v", err)
				}
			}
			relays := &sessionRelays{cfg: cfg, sessions: cfg.sessions, logger: cfg.logger}
			arrange := func() {
				state.rig.deps.sessions.SetStoredByWriterSeamForTest(privOwner, session.SessionEntry{}, false, nil)()
				answered(bus.PrivacyAnswerRestricted)(state)
				if row.before != nil {
					row.before(state)
				}
			}
			arrange()
			if row.unasked {
				cfg.sessionAccess, relays.cfg.sessionAccess = nil, nil
			}
			if recipient, err := cfg.judgeRecipient(testwait.Context(t), privOwner, item); recipient.outcome != row.outcome {
				t.Errorf("the recipient's outcome = %d (%v), want %d", recipient.outcome, err, row.outcome)
			}
			arrange()
			message := bus.SessionMessage{Subject: infraEvent, Data: marshalListenerEnvelope(t, item)}
			if row.own {
				message.Subject = contracts.LegacyAgentSubject(privOwner)
			}
			if row.form {
				message.Subject = "notifications.dispatch.agent.INFRA." + privOwner
			}
			verdict := relays.recipientWithholds(testwait.Context(t), privOwner, message)
			if verdict.action != row.action {
				t.Fatalf("the frame's verdict = %d (%q), want %d", verdict.action, verdict.reason, row.action)
			}
			if row.action == framePass {
				payload, summary := row.answer.Payload, row.answer.PayloadSummary
				if row.away {
					payload, summary = item.Payload, item.PayloadSummary
				}
				var passed contracts.Envelope
				if err := json.Unmarshal(verdict.data(message.Data), &passed); err != nil || passed.Payload != payload || passed.PayloadSummary != summary {
					t.Errorf("the frame holds the payload %q and the summary %q (%v), want %q and %q", passed.Payload, passed.PayloadSummary, err, payload, summary)
				}
			}
		})
	}
}

func TestARoleSendWhoseHolderRegistersAgainDuringTheQuestionIsUndecided(t *testing.T) {
	t.Parallel()
	const role = "judged-role"
	allows := bus.DispatchSessionAccessAnswer{Allowed: true}
	for _, row := range []struct {
		name                    string
		connectedOnly, replaced bool
		answer                  bus.DispatchSessionAccessAnswer
		status, forwarded, kept int
	}{
		{name: "allowed, connected_only", connectedOnly: true, replaced: true, answer: allows, status: http.StatusServiceUnavailable},
		{name: "refused, connected_only", connectedOnly: true, replaced: true, status: http.StatusServiceUnavailable},
		{name: "allowed, without connected_only", replaced: true, answer: allows, status: http.StatusAccepted, kept: 1},
		{name: "refused to the one registration, connected_only (control)", connectedOnly: true, status: http.StatusConflict},
		{name: "allowed to the one registration, connected_only (control)", connectedOnly: true, answer: allows, status: http.StatusOK, forwarded: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
			listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
				}
				if row.replaced {
					entry, found, err := rig.deps.sessions.StoredByWriter(ctx, privOwner)
					if err != nil || !found {
						t.Errorf("read the holder's registration: found=%t err=%v", found, err)
					}
					entry.AdmissionToken = id.New()
					rig.deps.sessions.SetStoredByWriterSeamForTest(privOwner, entry, true, nil)
				}
				return row.answer, nil
			})
			token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA")
			requireStatus(t, rig.subscribe(t, token, privOwner), http.StatusOK, "the holder's registration")
			requireStatus(t, rig.claimAs(t, token, privOwner, role), http.StatusOK, "the holder's claim")
			awaitReceivingReports(t, rig)
			publish := dispatchRolePublish(role)
			publish.Payload, publish.ConnectedOnly = new(`{}`), row.connectedOnly
			request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", bytes.NewReader(mustJSON(t, publish)))
			request.Header.Set("Content-Type", "application/json")
			answer := httptest.NewRecorder()
			rig.mux.ServeHTTP(answer, request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal)))
			requireStatus(t, answer, row.status, "the send to the role")
			forwarded := len(storedEnvelopes(t, rig.harness.client, contracts.LegacyAgentSubject(privOwner)))
			kept := len(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)))
			if forwarded != row.forwarded || kept != row.kept {
				t.Errorf("the send left %d copies for the holder and %d for the next one, want %d and %d", forwarded, kept, row.forwarded, row.kept)
			}
		})
	}
}

// The connection that sends frames is lost while Dispatch allows one, and the session loses the item meanwhile.
func TestAFrameThatALostConnectionHeldBackIsJudgedAgain(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	rig := newPrivateRigWith(t, privateRigOptions{url: url, deliveryURL: hold.URL()})
	const withdrawn = "an-item-that-the-session-loses"
	sending := rig.deps.consumers.consumers
	var judged atomic.Int32
	cut := make(chan struct{})
	listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		allowed := bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}
		if request.Item == nil || request.Item.DedupeKey != withdrawn {
			return allowed, nil
		}
		if judged.Add(1) != 1 {
			return bus.DispatchSessionAccessAnswer{Settled: true}, nil
		}
		hold.Cut()
		for lost := false; !lost && ctx.Err() == nil; {
			probe, cancel := context.WithTimeout(ctx, time.Millisecond)
			lost = sending.AwaitConnection(probe) != nil
			cancel()
		}
		close(cut)
		return allowed, nil
	})
	receiver := startSessionStandIn(t, url, privOwner, answerDone)
	token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, token, privOwner, infraEvent), http.StatusOK, "the receiving registration")
	awaitReceivingReports(t, rig)
	publish := func(key string) contracts.Envelope {
		item := listenerTestEnvelope(infraEvent, key)
		item.Source, item.Payload = "dispatch", `{"key":"INFRA-1"}`
		publishItem(t, rig, infraEvent, item)
		return item
	}
	publish(withdrawn)
	testwait.Receive(t, "the connection to be cut while Dispatch allows the frame", cut)
	hold.Restore()
	receiver.noneBefore(t, publish("a-later-item"))
	if got := judged.Load(); got < 2 {
		t.Errorf("Dispatch judged the frame %d times, want once more after the connection was lost", got)
	}
}

func TestSessionAccessAnswersReadBetweenBuildsWithAndWithoutAPayload(t *testing.T) {
	t.Parallel()
	type earlierAnswer struct {
		Allowed bool   `json:"allowed"`
		Settled bool   `json:"settled"`
		Error   string `json:"error,omitempty"`
	}
	var earlier earlierAnswer
	projected := payloadJSON(t, bus.DispatchSessionAccessAnswer{Allowed: true, Payload: `{"type":"issue.updated"}`, PayloadSummary: "INFRA-1 issue updated", OmitInReplyTo: true, SeesAll: true})
	if err := json.Unmarshal([]byte(projected), &earlier); err != nil || earlier != (earlierAnswer{Allowed: true}) {
		t.Errorf("an earlier listener reads %s as %+v, %v; want it allowed", projected, earlier, err)
	}
	unchanged := payloadJSON(t, earlierAnswer{Allowed: true})
	if got := payloadJSON(t, bus.DispatchSessionAccessAnswer{Allowed: true}); got != unchanged {
		t.Errorf("an answer that changes nothing = %s, want the earlier build's %s", got, unchanged)
	}
	partHidden := payloadJSON(t, bus.DispatchSessionAccessAnswer{PartHidden: true})
	if err := json.Unmarshal([]byte(partHidden), &earlier); err != nil || earlier != (earlierAnswer{}) {
		t.Errorf("an earlier listener reads %s as %+v, %v; want it refused", partHidden, earlier, err)
	}
	for name, answer := range map[string]string{
		"an earlier Dispatch": unchanged,
		"a later Dispatch":    `{"allowed":true,"settled":false,"a_later_field":{"holds":1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, uri := testnats.Start(t)
			client := setupPublishTestClientOn(t, uri)
			service, err := client.Connection().Subscribe(bus.DispatchSessionAccessSubject, func(message *natsgo.Msg) { _ = message.Respond([]byte(answer)) })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = service.Unsubscribe() })
			got, err := bus.NewDispatchSessionAccess(client).Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "receiving", Item: &contracts.Envelope{Source: "dispatch"}})
			if err != nil || got != (bus.DispatchSessionAccessAnswer{Allowed: true}) {
				t.Errorf("the listener reads %s as %+v, %v; want it allowed with no payload", answer, got, err)
			}
		})
	}
}

func TestAListenerReportsNoUseBeforeAnAnswerIsStored(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	reports := make(chan string, 4)
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		reports <- request.Session
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	answer := newPrivacyAnswer(rig.harness.client, logging.New("test"))
	entry := bus.LeaderEntry{Kind: bus.LeaderAbsent}
	answer.read = func(context.Context, *bus.Client) (bus.LeaderEntry, error) { return entry, nil }
	answer.refresh(t.Context())
	attachPrivacyAnswer(rig, answer)
	const early, late = "registers-before-the-answer", "registers-after-the-answer"
	register := func(sessionID string) {
		t.Helper()
		token := listenerCredentialToken(t, rig, sessionID, "alice", "INFRA")
		requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the registration of "+sessionID)
		awaitReceivingReports(t, rig)
	}
	register(early)
	entry = bus.LeaderEntry{Kind: bus.LeaderPut, Value: []byte(bus.PrivacyAnswerOpen)}
	answer.refresh(t.Context())
	register(late)
	if first := testwait.Receive(t, "the first report", reports); first != late {
		t.Fatalf("the first report is of %s, want none before an answer is stored", first)
	}
	register(early)
	if next := testwait.Receive(t, "the report of the earlier session's next registration", reports); next != early {
		t.Fatalf("the next report is of %s, want %s", next, early)
	}
}

// The first stage goes by the list of private projects alone, whatever Dispatch has stored. An edge listener cuts a quoted
// reply whose source it cannot place until Dispatch judges the event next.
func TestThePrivateListHoldsUnderEveryStoredAnswer(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	listenerAccessService(t, rig, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the registration of a session outside PRIV")
	private := bus.SessionMessage{Subject: privEvent, Data: routed(t, issueEvent("PRIV", "comment.created", json.RawMessage(`{"body":"words"}`)), privEvent, "")}
	quoting := bus.SessionMessage{Subject: infraEvent, Data: routed(t, issueEvent("INFRA", "comment.created", json.RawMessage(
		`{"body":"words","reply_block":{"node":"comment/00000000-0000-4000-8000-000000000742#b2","block_id":"b2","text":"quoted-words","removed":false}}`)), infraEvent, "")}
	for _, row := range []struct {
		name   string
		entry  bus.LeaderEntry
		quoted bool
	}{
		{"no answer was ever stored", bus.LeaderEntry{Kind: bus.LeaderAbsent}, false},
		{"a stored open answer", bus.LeaderEntry{Kind: bus.LeaderPut, Value: []byte(bus.PrivacyAnswerOpen)}, false},
		{"a stored restricted answer", bus.LeaderEntry{Kind: bus.LeaderPut, Value: []byte(bus.PrivacyAnswerRestricted)}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := newPrivacyAnswer(rig.harness.client, logging.New("test"))
			answer.read = func(context.Context, *bus.Client) (bus.LeaderEntry, error) { return row.entry, nil }
			answer.refresh(t.Context())
			attachPrivacyAnswer(rig, answer)
			if verdict := rig.relays.privateWithholds(privIntruder, private); verdict.action != frameDrop {
				t.Errorf("the frame of PRIV gets the action %d (%q), want it withheld", verdict.action, verdict.reason)
			}
			verdict := cutForProjects(rig.relays.scopeOf(privIntruder, quoting), []string{"INFRA"})
			if verdict.action != framePass || bytes.Contains(verdict.data(quoting.Data), []byte("quoted-words")) != row.quoted {
				t.Errorf("an edge listener's frame has the action %d and reads %s, want it passed with the quote kept: %t", verdict.action, verdict.data(quoting.Data), row.quoted)
			}
		})
	}
}

func TestAnEdgeKeepsNoEnvelopeForAReceiverWhoSeesAll(t *testing.T) {
	t.Parallel()
	rig := newEdgeAccessRig(t)
	service := setupPublishTestClientOn(t, rig.url).Connection()
	if _, err := service.Subscribe(bus.EdgeSessionAccessSubject("test-machine"), func(message *natsgo.Msg) {
		_ = message.Respond([]byte(`{"allowed":true,"settled":true,"sees_all":true}`))
	}); err != nil {
		t.Fatal(err)
	}
	if err := service.Flush(); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, rig.subscribe(t, rig.personToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the edge session's registration")
	awaitReceivingReports(t, rig)
	item := namingAnother(t)
	verdict := rig.relays.recipientWithholds(testwait.Context(t), privIntruder, bus.SessionMessage{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
	if shown := verdict.data(marshalListenerEnvelope(t, item)); verdict.action != framePass || bytes.Contains(shown, []byte(otherFollower)) {
		t.Errorf("the edge's frame has the action %d and reads %s, want it passed without %s", verdict.action, shown, otherFollower)
	}
}

func newEdgeAccessRig(t *testing.T) *privateRig {
	t.Helper()
	met := metrics.New()
	edge := newEdgeRigServing(t, []string{"INFRA", "PRIV"}, func(relays *sessionRelays) {
		relays.nakDelay = time.Millisecond
		outcomes := newDeliveryOutcomes(met)
		relays.delivery.outcomes = outcomes
		outcomes.follow(relays)
	})
	access := bus.NewEdgeDispatchSessionAccess(edge.harness.client, "test-machine")
	edge.deps.receivingReports = newReceivingReports(edge.harness.client, access, edge.harness.config.logger)
	edge.deps.delivery.sessionAccess, edge.relays.cfg.sessionAccess = access, access
	answer := listenerPrivacyAnswer(t, edge.harness.client, bus.PrivacyAnswerRestricted)
	pollPrivacyAnswer(t, answer)
	edge.deps.privacy, edge.deps.delivery.privacy, edge.relays.cfg.privacy = answer, answer, answer
	return &privateRig{edgeRig: edge, met: met}
}

func recipientPartHiddenRow(t *testing.T) {
	rig := newEdgeAccessRig(t)
	var judged atomic.Int32
	service := setupPublishTestClientOn(t, rig.url)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), service, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		answer := bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}
		if request.Item != nil && strings.HasPrefix(request.Item.EventID, "hidden-") {
			judged.Add(1)
			answer.Payload = `{}`
		}
		return answer, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	const sessionID = "ses_outcome_part_hidden"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration of "+sessionID)
	storePRIVEvent(t, rig.relayRig, sessionID, "hidden-")
	marker := storePRIVEvent(t, rig.relayRig, sessionID, "done-")
	standIn.noneBefore(t, marker)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries("recipient_part_hidden"): 1})
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 1})
	if got := judged.Load(); got != 1 {
		t.Errorf("Dispatch judged the message with a hidden part %d times, want once", got)
	}
}

func TestExpiredMailAsksDispatchByItsRecordedEventBeforeItIsTold(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	var outcome atomic.Int32
	checked := make(chan listenerwire.SessionAccessItem, 8)
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Named == nil {
			return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
		}
		checked <- *request.Named
		switch outcome.Load() {
		case 1:
			return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
		case 2:
			return bus.DispatchSessionAccessAnswer{}, nil
		default:
			return bus.DispatchSessionAccessAnswer{}, errors.New("Dispatch cannot read the event")
		}
	})
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the receiving registration")
	data := routed(t, issueEvent("INFRA", "plan.recorded", map[string]string{"issue": "INFRA-1"}), infraEvent, "")
	facts := rig.relays.expiryAccessFacts(privIntruder, bus.StoredMessage{Subject: infraEvent, Data: data})
	var recorded session.ExpiryAccessFacts
	if err := json.Unmarshal(mustJSON(t, facts), &recorded); err != nil {
		t.Fatal(err)
	}
	permit := func() bool { return rig.relays.permitsExpiry(testwait.Context(t), privIntruder, recorded)(recorded) }
	if permit() {
		t.Fatal("an unanswered event check permits an expiry notice")
	}
	asked := testwait.Receive(t, "Dispatch's expired event question", checked)
	if want := (listenerwire.SessionAccessItem{EventID: "dispatch-41", SourceEventID: "41", Topic: infraEvent}); asked != want {
		t.Fatalf("Dispatch was asked about %+v, want %+v", asked, want)
	}
	outcome.Store(1)
	if !permit() {
		t.Fatal("an allowed event remains withheld")
	}
	testwait.Receive(t, "the allowed expired event question", checked)
	outcome.Store(2)
	expiry := &session.KnownExpiry{Lost: []session.ExpiryCandidate{{StreamID: "stream", Sequence: 1, AccessFacts: recorded}}}
	rig.relays.judgeExpiredRecipients(testwait.Context(t), privIntruder, expiry)
	if len(expiry.Lost) != 0 {
		t.Fatal("Dispatch's clear refusal leaves the expired notice pending")
	}
	testwait.Receive(t, "the refused expired event question", checked)
	outcome.Store(0)
	expiry.Lost = []session.ExpiryCandidate{{StreamID: "stream", Sequence: 1, AccessFacts: recorded}}
	rig.relays.judgeExpiredRecipients(testwait.Context(t), privIntruder, expiry)
	if len(expiry.Lost) != 1 {
		t.Fatal("an unknown answer ends the expired notice instead of waiting")
	}
	testwait.Receive(t, "the unknown expired event question", checked)
	if !rig.relays.permitsExpiry(testwait.Context(t), privIntruder, session.ExpiryAccessFacts{})(session.ExpiryAccessFacts{}) {
		t.Fatal("an older loss whose event is gone does not use its existing access facts")
	}
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerOpen)
	if !rig.relays.permitsExpiry(testwait.Context(t), privIntruder, session.ExpiryAccessFacts{})(session.ExpiryAccessFacts{}) {
		t.Fatal("an open privacy answer prevents a legacy expiry notice")
	}
}

func TestALossThatDispatchDecidedIsToldBesideOneThatGetsNoAnswer(t *testing.T) {
	t.Parallel()
	const silent, decided = "dispatch-41", "dispatch-42"
	rig := newPrivateRig(t)
	asked, release := make(chan struct{}, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		switch {
		case request.Named == nil:
		case request.Named.EventID == silent:
			select {
			case <-release:
			case <-ctx.Done():
			}
			return bus.DispatchSessionAccessAnswer{}, errors.New("Dispatch cannot read the event")
		default:
			asked <- struct{}{}
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the receiving registration")
	lost := func(sequence uint64, eventID string) session.ExpiryCandidate {
		data := alteredEvent(t, routed(t, issueEvent("INFRA", "plan.recorded", map[string]string{"issue": "INFRA-1"}), infraEvent, ""), func(item *contracts.Envelope) {
			item.EventID = eventID
		})
		return session.ExpiryCandidate{StreamID: "stream", Sequence: sequence, AccessFacts: rig.relays.expiryAccessFacts(privIntruder, bus.StoredMessage{Subject: infraEvent, Data: data})}
	}
	unanswered, answered := lost(1, silent), lost(2, decided)
	expiry := &session.KnownExpiry{Lost: []session.ExpiryCandidate{unanswered, answered}}
	ctx := testwait.Context(t)
	judged := make(chan func(session.ExpiryAccessFacts) bool, 1)
	go func() { judged <- rig.relays.judgeExpiredRecipients(ctx, privIntruder, expiry) }()
	select {
	case <-asked:
	case <-judged:
		t.Fatalf("the judgement ended with no question about %s, because %s got no answer", decided, silent)
	}
	unblock()
	report, _ := expiry.Report(testwait.Receive(t, "the judgement of both losses", judged), session.ExpiryReportKey(1))
	if report == nil || !slices.Equal(report.Losses, []session.ExpiryKey{answered.Key()}) {
		t.Fatalf("the notice = %+v, want one that names %+v alone", report, answered.Key())
	}
	if !slices.ContainsFunc(expiry.Lost, func(held session.ExpiryCandidate) bool { return held.Key() == unanswered.Key() }) {
		t.Errorf("the record holds the losses %+v, want %+v kept until Dispatch answers", expiry.Lost, unanswered.Key())
	}
}

func TestAThousandOrdinaryIssueEventsShareOneExpiredItemQuestion(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	var questions atomic.Int32
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Named != nil {
			questions.Add(1)
			if want := (listenerwire.SessionAccessItem{IssueKey: "INFRA-1"}); *request.Named != want {
				t.Errorf("Dispatch was asked about %+v, want %+v", *request.Named, want)
			}
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the receiving registration")
	expiry := &session.KnownExpiry{}
	for i := range 1000 {
		data := alteredEvent(t, routed(t, issueEvent("INFRA", "comment.created", comment("INFRA-1", "ordinary text")), infraEvent, ""), func(item *contracts.Envelope) {
			item.EventID, item.SourceEventID = fmt.Sprintf("dispatch-%d", i+1), fmt.Sprint(i+1)
		})
		facts := rig.relays.expiryAccessFacts(privIntruder, bus.StoredMessage{Subject: infraEvent, Data: data})
		expiry.Owe(session.ExpiryCandidate{StreamID: "stream", Sequence: uint64(i + 1), AccessFacts: facts})
	}
	if len(expiry.Owed) != 1 {
		t.Fatalf("1000 ordinary events of one issue made %d sets, want one", len(expiry.Owed))
	}
	expiry.Lost, expiry.Owed = expiry.Owed, nil
	permits := rig.relays.judgeExpiredRecipients(testwait.Context(t), privIntruder, expiry)
	if report, _ := expiry.Report(permits, session.ExpiryReportKey(1)); report == nil {
		t.Fatal("the allowed issue's expired mail was not reported")
	}
	if got := questions.Load(); got != 1 {
		t.Fatalf("one issue's expired mail asked %d questions, want one", got)
	}
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerOpen)
	data := routed(t, issueEvent("INFRA", "comment.created", comment("INFRA-1", "ordinary text")), infraEvent, "")
	public := rig.relays.expiryAccessFacts(privIntruder, bus.StoredMessage{Subject: infraEvent, Data: data})
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(mustJSON(t, public), &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"source", "issue_key", "event_id", "source_event_id", "topic", "role"} {
		if _, present := fields[name]; present {
			t.Errorf("all-public expiry facts gained %s: %s", name, mustJSON(t, public))
		}
	}
}

func TestExpiryIdentityCapturedWhileUnknownDoesNotSplitThePublicNotice(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	listenerAccessService(t, rig, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	attachPrivacyAnswer(rig, newPrivacyAnswer(rig.harness.client, logging.New("test")))
	candidate := func(sequence uint64, kind string) session.ExpiryCandidate {
		data := routed(t, issueEvent("INFRA", kind, comment("INFRA-1", "ordinary text")), infraEvent, "")
		return session.ExpiryCandidate{StreamID: "stream", Sequence: sequence, AccessFacts: rig.relays.expiryAccessFacts(privIntruder, bus.StoredMessage{Subject: infraEvent, Data: data})}
	}
	grouped, uncertain := candidate(1, "comment.created"), candidate(2, "plan.recorded")
	if grouped.AccessFacts.IssueKey != "INFRA-1" || uncertain.AccessFacts.EventID != "dispatch-41" {
		t.Fatalf("unknown privacy did not capture the two authority scopes: %+v, %+v", grouped.AccessFacts, uncertain.AccessFacts)
	}
	split := &session.KnownExpiry{Lost: []session.ExpiryCandidate{grouped, uncertain}}
	if report, _ := split.Report(rig.relays.permitsExpiry(testwait.Context(t), privIntruder, grouped.AccessFacts, uncertain.AccessFacts), session.ExpiryReportKey(9)); report != nil {
		t.Fatal("identity-bearing losses were reported without a privacy answer")
	}
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerOpen)
	permits := rig.relays.permitsExpiry(testwait.Context(t), privIntruder, grouped.AccessFacts, uncertain.AccessFacts, session.ExpiryAccessFacts{})
	report, fresh := split.Report(permits, session.ExpiryReportKey(9))
	unsplit := &session.KnownExpiry{Lost: []session.ExpiryCandidate{{StreamID: "stream", Sequence: 1}}}
	original, _ := unsplit.Report(permits, session.ExpiryReportKey(9))
	if report == nil || original == nil || !fresh || report.Key != original.Key || len(split.Reports) != 1 ||
		len(report.Losses) != 2 || !report.NamesMessage() || !original.NamesMessage() {
		t.Fatalf("split authority facts changed the single public notice: report=%+v original=%+v", report, original)
	}
	if next, again := split.Report(permits, session.ExpiryReportKey(10)); next == nil || again || next.Key != report.Key {
		t.Fatalf("the second set acquired another notice number: %+v, fresh=%t", next, again)
	}
}

func TestAnOlderExpiryRecordFillsItsIdentityOnlyWhileTheMessageIsStored(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	listenerAccessService(t, rig, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	data := routed(t, issueEvent("INFRA", "comment.created", comment("INFRA-1", "ordinary text")), infraEvent, "")
	stored, err := rig.harness.client.JS().Publish(infraEvent, data)
	if err != nil {
		t.Fatal(err)
	}
	streamID, err := rig.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	legacy := session.ExpiryCandidate{
		StreamID: streamID, Sequence: stored.Sequence,
		AccessFacts: session.ExpiryAccessFacts{Projects: []string{"INFRA"}, Asks: &session.ExpiryAsks{}},
	}
	expiry := &session.KnownExpiry{Owed: []session.ExpiryCandidate{legacy}}
	if err := rig.relays.fillExpiryRecipients(testwait.Context(t), privIntruder, session.ExpiryRead{StreamID: streamID, First: stored.Sequence}, expiry, make(map[session.ExpiryKey]expiryRecipientInspection)); err != nil {
		t.Fatal(err)
	}
	if facts := expiry.Owed[0].AccessFacts; facts.Source != "dispatch" || facts.IssueKey != "INFRA-1" {
		t.Fatalf("the stored message did not fill its authority: %+v", facts)
	}
	if err := rig.harness.client.JS().DeleteMsg(bus.Stream, stored.Sequence); err != nil {
		t.Fatal(err)
	}
	expiry = &session.KnownExpiry{Lost: []session.ExpiryCandidate{legacy}}
	permits := rig.relays.judgeExpiredRecipients(testwait.Context(t), privIntruder, expiry)
	if report, _ := expiry.Report(permits, session.ExpiryReportKey(7)); report == nil || len(report.Losses) != 1 {
		t.Fatalf("an older loss whose source is gone waited for an identity it cannot read: %+v", report)
	}
}

func TestAnExpiredItemWithoutAReceivingCredentialKeepsTheLoss(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	var questions atomic.Int32
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Named != nil {
			questions.Add(1)
		}
		return bus.DispatchSessionAccessAnswer{Allowed: request.Named != nil}, nil
	})
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the receiving registration")
	awaitReceivingReports(t, rig)
	entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
	if err != nil || !found {
		t.Fatalf("read the receiving registration: found %t, error %v", found, err)
	}
	entry.Receiving = nil
	bucket, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Put(privIntruder, mustJSON(t, entry)); err != nil {
		t.Fatal(err)
	}
	data := routed(t, issueEvent("INFRA", "plan.recorded", map[string]string{"issue": "INFRA-1"}), infraEvent, "")
	facts := rig.relays.expiryAccessFacts(privIntruder, bus.StoredMessage{Subject: infraEvent, Data: data})
	key := session.ExpiryKey{StreamID: "stream", Sequence: 1}
	expiry := &session.KnownExpiry{
		Lost:    []session.ExpiryCandidate{{StreamID: key.StreamID, Sequence: key.Sequence, AccessFacts: facts}},
		Reports: []session.ExpiryReport{{Key: session.ExpiryReportKey(7), Losses: []session.ExpiryKey{key}}},
	}
	permits := rig.relays.judgeExpiredRecipients(testwait.Context(t), privIntruder, expiry)
	if report, _ := expiry.Report(permits, session.ExpiryReportKey(8)); report != nil {
		t.Fatalf("a registration without a receiving credential authorized a notice: %+v", report)
	}
	if len(expiry.Lost) != 1 || len(expiry.Reports) != 1 || !slices.Equal(expiry.Reports[0].Losses, []session.ExpiryKey{key}) {
		t.Fatalf("a registration without a receiving credential cleared the loss or its report: %+v", expiry)
	}
	if got := questions.Load(); got != 0 {
		t.Fatalf("the expiry judgment asked %d questions for a registration without a receiving credential, want none", got)
	}
}
