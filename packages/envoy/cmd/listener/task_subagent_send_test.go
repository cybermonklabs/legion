package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func TestTaskSubagentDirectSend(t *testing.T) {
	t.Parallel()
	const (
		parent       = "parent"
		peer         = "peer"
		child        = "subagent~cGFyZW50~task"
		unknown      = "subagent~cGFyZW50~task2"
		childSubject = "notifications.agent." + child
		peerSubject  = "notifications.agent.peer"
	)
	rig := newEdgeRigServing(t, []string{"PRIV"})
	parentToken := rig.namedToken(parent, "PRIV")
	peerToken := rig.namedToken(peer, "PRIV")
	parentRelay := startSessionStandIn(t, rig.url, parent, answerDone)
	peerRelay := startSessionStandIn(t, rig.url, peer, answerDone)
	subscribe := func(t *testing.T, token, id string, topics ...string) *httptest.ResponseRecorder {
		t.Helper()
		response := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", marshalled(t, listenerwire.SubscribeRequest{
			SessionID: id, Topics: topics, SelfSubscribed: true, Capabilities: []string{"aside"},
			Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
		}))
		requireStatus(t, response, http.StatusOK, "registration of "+id)
		return response
	}
	registration := subscribe(t, parentToken, parent, childSubject)
	var capabilities struct {
		SubagentDirect bool `json:"subagent_direct"`
	}
	if err := json.Unmarshal(registration.Body.Bytes(), &capabilities); err != nil || !capabilities.SubagentDirect {
		t.Errorf("registration = %s (%v), want subagent_direct: true", registration.Body.String(), err)
	}
	subscribe(t, peerToken, peer)
	send := func(t *testing.T, token, source, target, key string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPost, token, "/v1/messages/send", marshalled(t, map[string]any{
			"source_session": source, "target_session": target, "message": "direct message", "idempotency_key": key,
		}))
	}
	delivered := func(t *testing.T, res *httptest.ResponseRecorder, relay *sessionStandIn, recipient, topic, source, stamp string) listenerwire.SendResponse {
		t.Helper()
		requireStatus(t, res, http.StatusOK, "direct send to "+recipient)
		var answer listenerwire.SendResponse
		if err := json.Unmarshal(res.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode send response: %v", err)
		}
		frame := receiveFrames(t, relay, 1)[0].item
		if answer.Recipient != recipient || answer.State != sessionStateConnected || frame.EventID != answer.EventID ||
			frame.Topic != topic || frame.SourceSession != source || frame.Sender == nil || frame.Sender.SessionID != stamp {
			t.Fatalf("send response %+v, frame %+v; want connected recipient %s on %s from %s stamped as %s", answer, frame, recipient, topic, source, stamp)
		}
		return answer
	}
	t.Run("child sends as child and repeats its own receipt", func(t *testing.T) {
		first := delivered(t, send(t, parentToken, child, peer, "question"), peerRelay, peer, peerSubject, child, parent)
		repeat := send(t, parentToken, child, peer, "question")
		requireStatus(t, repeat, http.StatusOK, "repeated child send")
		var answer listenerwire.SendResponse
		if err := json.Unmarshal(repeat.Body.Bytes(), &answer); err != nil || !answer.Duplicate || answer.EventID != first.EventID || answer.SourceSession != child {
			t.Fatalf("repeat = %s (%v), want the child's stored event %s", repeat.Body.String(), err, first.EventID)
		}
	})
	t.Run("peer reply goes to the alias through its parent relay", func(t *testing.T) {
		delivered(t, send(t, peerToken, peer, child, "reply"), parentRelay, child, childSubject, peer, peer)
	})
	t.Run("peer cannot send as another parent's child", func(t *testing.T) {
		requireStatus(t, send(t, peerToken, child, parent, "cross-parent"), http.StatusForbidden, "cross-parent source alias")
	})
	t.Run("parent cannot send as an unregistered child", func(t *testing.T) {
		requireStatus(t, send(t, parentToken, unknown, parent, "unknown-source"), http.StatusForbidden, "unknown source alias")
	})
	t.Run("unknown target does not publish or wake", func(t *testing.T) {
		requireStatus(t, send(t, peerToken, peer, unknown, "unknown-target"), http.StatusNotFound, "unknown target alias")
		for _, subject := range []string{"notifications.agent." + unknown, "notifications.agent.parent", bus.LegionWakeTopic} {
			if _, err := rig.deps.client.LastStoredMessage(t.Context(), subject); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("read %s after refusing unknown alias: %v, want no stored message", subject, err)
			}
		}
	})
	t.Run("ordinary send still reaches the parent", func(t *testing.T) {
		delivered(t, send(t, peerToken, peer, parent, "parent-send"), parentRelay, parent, "notifications.agent.parent", peer, peer)
	})
	t.Run("alias lookup is not a queueable missing session", func(t *testing.T) {
		for _, query := range []string{"?include=unresponsive,stopped", "?view=registration"} {
			reply := rig.call(t, http.MethodGet, peerToken, "/v1/registry/"+child+query, "")
			requireStatus(t, reply, http.StatusForbidden, "lookup of "+child+query)
		}
	})
	t.Run("disconnected parent cannot receive an alias reply", func(t *testing.T) {
		const offline = "offline"
		const offlineAlias = "subagent~b2ZmbGluZQ~task"
		const offlineSubject = "notifications.agent." + offlineAlias
		subscribe(t, rig.namedToken(offline, "PRIV"), offline, offlineSubject)
		requireStatus(t, send(t, peerToken, peer, offlineAlias, "parent-disconnected"), http.StatusConflict, "send to a disconnected alias")
		if _, err := rig.deps.client.LastStoredMessage(t.Context(), offlineSubject); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("read %s after refusing the disconnected alias: %v, want no stored message", offlineSubject, err)
		}
	})
	t.Run("reserved prefix cannot register a real session", func(t *testing.T) {
		for _, id := range []string{child, "subagent~invalid"} {
			token := rig.namedToken(id, "PRIV")
			requireStatus(t, rig.subscribe(t, token, id), http.StatusBadRequest, "registration of "+id)
		}
	})
}

func TestATaskSubagentOfAnAgentOnTheNewPathSendsAndIsReached(t *testing.T) {
	t.Parallel()
	const (
		peer                = "ses_peer"
		moved, began        = "ses_moved", "ses_began_there"
		registered          = "ses_moved_with_a_subagent"
		replaced, successor = "ses_before_clear", "ses_after_clear"
		cleared, continued  = "ses_before_stop", "ses_stopped_after_clear"
		stopped             = "ses_stopped_there"
		moving, returning   = "ses_moving", "ses_moving_back"
		again, movedAgain   = "ses_moving_again", "ses_moved_again"
		back, leavesAgain   = "ses_back", "ses_back_and_moving_again"
		unseen              = "ses_moving_back_unseen"
		arrived, lingering  = "ses_arrived_again_unseen", "ses_back_with_a_list"
		refused             = "ses_refused_back_unseen"
	)
	relay := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	records := followMoves(t, relay.sessionConsumerRig)
	rig := newPrivateRigWith(t, privateRigOptions{relay: relay})
	rig.readsListEntries(t)
	rig.placeElsewhere(t, peer, "INFRA")
	rig.placeElsewhere(t, back, "INFRA")
	rig.placeElsewhere(t, lingering, "INFRA")
	for _, parent := range []string{registered, moving, returning, again, leavesAgain, unseen} {
		rig.placeElsewhereFollowing(t, parent, []string{"INFRA"}, contracts.LegacyAgentSubject(taskSubagentOf(parent)))
	}
	for _, parent := range []string{moved, registered, movedAgain, unseen} {
		records.put(t, parent, moveEnded(native.SideNative, false))
	}
	for _, parent := range []string{moving, again} {
		records.put(t, parent, moveOpen)
	}
	goesBack := func(r *native.Transfer) { r.To = native.SideLegacy }
	for _, parent := range []string{returning, refused} {
		records.put(t, parent, goesBack)
	}
	movesAgain := func(r *native.Transfer) {
		r.Change = &native.TransferChange{TransferID: strings.Repeat("e", 32), Place: 2, Link: strings.Repeat("d", 64), At: r.OpenedAt, Side: native.SideLegacy}
		r.Change.Start = &native.TransferStart{Seq: 41, Source: native.StartSourceNewSide, Log: r.Log, Topics: []string{otherTopic}, Back: &native.TransferBack{EndOwed: &native.TransferEndOwed{Stay: 1}}}
	}
	for _, parent := range []string{leavesAgain, arrived} {
		records.put(t, parent, movesAgain)
	}
	for _, parent := range []string{back, lingering} {
		records.put(t, parent, moveEnded(native.SideLegacy, true))
	}
	records.look(t)
	records.put(t, unseen, goesBack)
	records.put(t, arrived, moveEnded(native.SideNative, false))
	records.put(t, refused, func(r *native.Transfer) {
		moveEnded(native.SideNative, false)(r)
		r.To, r.Change.TransferID = native.SideLegacy, strings.Repeat("e", 32)
	})
	for _, parent := range []string{moved, began, registered, successor, continued, stopped, returning, leavesAgain, unseen, arrived, lingering, refused} {
		rig.putListEntry(t, parent, "INFRA", nil)
	}
	for before, after := range map[string]string{replaced: successor, cleared: continued} {
		rig.putListEntry(t, before, "INFRA", func(list *listentry.List) {
			list.Topics, list.Handover = nil, &listentry.HandoverTo{To: after, Since: 1, OfList: 1}
		})
	}
	for _, parent := range []string{back, again, movedAgain} {
		rig.putListEntry(t, parent, "INFRA", func(list *listentry.List) {
			list.Ended, list.CameBy, list.LeftBy = "move", new(uint64(1)), new(uint64(2))
		})
	}
	onTheirWay := []string{moving, returning, again, leavesAgain, unseen}
	for _, parent := range onTheirWay {
		if err := rig.deps.sessions.Put(parent, session.SessionEntry{MachineID: "shared-listener", SelfSubscribed: true, Projects: []string{"INFRA"}, Delivery: session.DeliveryConsumer, Epoch: "epoch-1", Capabilities: []string{"aside"}}); err != nil {
			t.Fatalf("register %s on the old path: %v", parent, err)
		}
		startSessionStandIn(t, rig.url, parent, answerDone)
	}
	for _, sessionID := range []string{moved, began, registered, successor, movedAgain, arrived, refused} {
		if _, err := presence.Write(testwait.Context(t), rig.harness.client.Conn, sessionID, native.Presence{SessionID: sessionID, ClientInstanceID: "process-1"}); err != nil {
			t.Fatalf("write the presence of %s: %v", sessionID, err)
		}
	}
	serves, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: time.Now().Add(-time.Hour), Previous: time.Now().Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	rig.putReadServiceRecord(t, serves)
	rig.rebuildRoutes()
	shared := rig.harness.config
	shared.recipients, shared.handoff = rig.deps.delivery.recipients, rig.deps.handoff
	handle := durableTestHandler(t, shared)
	acks, err := rig.harness.client.Conn.SubscribeSync(nats.NewInbox())
	if err != nil {
		t.Fatal(err)
	}

	send := func(caller, source, target string) sendAnswer {
		t.Helper()
		return readSendAnswer(t, rig.call(t, http.MethodPost, rig.namedToken(caller, "INFRA"), sendRoute, marshalled(t, map[string]any{
			"source_session": source, "target_session": target, "message": "direct message",
		})))
	}
	lastTo := func(address string) (message nats.RawStreamMsg, item contracts.Envelope) {
		t.Helper()
		held, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(address))
		if errors.Is(err, nats.ErrMsgNotFound) {
			return message, item
		}
		if err == nil {
			err = json.Unmarshal(held.Data, &item)
		}
		if err != nil {
			t.Fatalf("read the last message to %s: %v", address, err)
		}
		return *held, item
	}
	wakes := func(sessionID string) int {
		t.Helper()
		awaitNoWakeInFlight(t, rig.deps.wakes)
		return len(storedWakeCopies(t, rig.harness.client, wakeKindAgent, sessionID)[bus.LegionWakeTopic])
	}
	requireSends := func(when string, parents ...string) {
		t.Helper()
		for _, parent := range parents {
			answer := send(parent, taskSubagentOf(parent), peer)
			if _, item := lastTo(peer); answer.status != http.StatusOK || item.EventID != answer.EventID || item.SourceSession != taskSubagentOf(parent) {
				t.Errorf("%s, a message from a subagent of %s is answered %d %s, and the last one to its recipient is from %q, want it stored from the subagent", when, parent, answer.status, answer.raw, item.SourceSession)
			}
		}
	}
	requireAnswered := func(when, parent, state string, recipientState session.State) (message nats.RawStreamMsg, stored bool) {
		t.Helper()
		child := taskSubagentOf(parent)
		answer := send(peer, peer, child)
		message, item := lastTo(child)
		stored = answer.status == http.StatusOK && answer.Recipient == child && answer.State == state && answer.RecipientState == string(recipientState) && item.EventID == answer.EventID
		if !stored {
			t.Errorf("%s, a message to a subagent of %s is answered %d %s, want it stored with state %q and recipient state %q", when, parent, answer.status, answer.raw, state, recipientState)
		}
		return message, stored
	}
	handleLastTry := func(message nats.RawStreamMsg) {
		t.Helper()
		copied := ackedDelivery(acks, "listener-box", message.Sequence, consumerMaxDeliver)
		copied.Subject, copied.Header, copied.Data = message.Subject, message.Header, message.Data
		handle(copied)
	}
	requireStored := func(when, parent, state string, recipientState session.State, woken string, want int) {
		t.Helper()
		child := taskSubagentOf(parent)
		message, stored := requireAnswered(when, parent, state, recipientState)
		if !stored {
			return
		}
		if got := wakes(woken); got != want {
			t.Errorf("%s, the message to a subagent of %s wakes %s %d times after the send, want %d", when, parent, woken, got, want)
		}
		handleLastTry(message)
		if got, unknown := wakes(woken), wakes(child); got != want || unknown != 0 {
			t.Errorf("%s, once the listener has handled the message to a subagent of %s, it has woken %s %d times and the subagent's own name %d times, want %d and 0", when, parent, woken, got, unknown, want)
		}
	}
	requireRefused := func(when, caller, source, target string, status int) {
		t.Helper()
		before, _ := lastTo(target)
		woken := len(storedWakeReports(t, rig.harness.client))
		answer := send(caller, source, target)
		if answer.status != status || status == http.StatusNotFound && !strings.HasPrefix(answer.Error, contracts.NoLiveSession+" "+target) {
			t.Errorf("%s, a message from %s to %s is answered %d %s, want %d", when, source, target, answer.status, answer.raw, status)
		}
		awaitNoWakeInFlight(t, rig.deps.wakes)
		if after, _ := lastTo(target); after.Sequence != before.Sequence {
			t.Errorf("%s, the message from %s to %s is refused and stored at %d", when, source, target, after.Sequence)
		}
		if after := len(storedWakeReports(t, rig.harness.client)); after != woken {
			t.Errorf("%s, the refused message from %s to %s wakes %d sessions, want none", when, source, target, after-woken)
		}
	}

	const settled = "while the listener can read who runs"
	requireSends(settled, moved, began, registered, arrived, refused)
	for _, parent := range []string{moved, began, registered, arrived, refused} {
		requireStored(settled, parent, sessionStateConnected, session.Live, parent, 0)
		requireRefused(settled, peer, taskSubagentOf(parent), moved, http.StatusForbidden)
	}
	requireStored(settled, replaced, sessionStateConnected, session.Live, successor, 0)
	for _, parent := range []string{stopped, cleared, noTarget} {
		requireRefused(settled, peer, peer, taskSubagentOf(parent), http.StatusNotFound)
	}

	const moves = "while the agent moves"
	for _, parent := range onTheirWay {
		if message, stored := requireAnswered(moves, parent, sessionStateConnected, session.Live); stored {
			handleLastTry(message)
			if got, own := wakes(parent), wakes(taskSubagentOf(parent)); got != 0 || own != 1 {
				t.Errorf("%s, once the listener has handled the message to a subagent of %s, it has woken the agent %d times and the subagent's own name %d times, want 0 and 1, as on the old path", moves, parent, got, own)
			}
		}
		another := taskSubagentOf(parent) + "2"
		requireRefused(moves, parent, another, peer, http.StatusForbidden)
		requireSends(moves, parent)
		requireRefused(moves, peer, peer, another, http.StatusNotFound)
	}
	requireRefused("before the first list after a second move", movedAgain, taskSubagentOf(movedAgain), peer, http.StatusForbidden)
	requireRefused("before the first list after a second move", peer, peer, taskSubagentOf(movedAgain), http.StatusNotFound)
	for _, parent := range []string{back, lingering} {
		requireRefused("after the way back", parent, taskSubagentOf(parent), peer, http.StatusForbidden)
		requireRefused("after the way back", peer, peer, taskSubagentOf(parent), http.StatusNotFound)
	}

	records.reads.fail.Store(true)
	const recordsAway = "while no record of a move can be read"
	requireSends(recordsAway, moved, arrived, returning, leavesAgain)
	for _, parent := range []string{returning, leavesAgain, lingering} {
		requireRefused(recordsAway, parent, taskSubagentOf(parent)+"2", peer, http.StatusForbidden)
	}
	records.reads.fail.Store(false)

	rig.putReadServiceRecord(t, []byte("{"))
	const serviceAway = "while nobody can say who stopped"
	requireStored(serviceAway, stopped, "", session.Unresponsive, stopped, 1)
	requireStored(serviceAway, cleared, "", session.Unresponsive, continued, 1)
	if got := wakes(cleared); got != 0 {
		t.Errorf("the message to a subagent of %s wakes it %d times, want its successor alone", cleared, got)
	}
	requireRefused(serviceAway, peer, peer, taskSubagentOf(noTarget), http.StatusNotFound)

	if err := rig.harness.client.JS().DeleteKeyValue(native.PresenceBucket); err != nil {
		t.Fatalf("take the presences away: %v", err)
	}
	const unread = "at a listener that cannot read presences"
	requireSends(unread, moved, began)
	for _, parent := range []string{moved, began} {
		requireStored(unread, parent, "", session.Unresponsive, parent, 1)
	}
	requireRefused(unread, peer, peer, taskSubagentOf(noTarget), http.StatusNotFound)

	rig.losesTheLog(t)
	const unplaced = "while the listener cannot read which path serves the agent"
	requireRefused(unplaced, began, taskSubagentOf(began), peer, http.StatusServiceUnavailable)
	for _, parent := range []string{moved, began, registered, noTarget} {
		requireRefused(unplaced, peer, peer, taskSubagentOf(parent), http.StatusServiceUnavailable)
	}
}

func TestTaskSubagentDirectSendRejectsSpecialRoutes(t *testing.T) {
	t.Parallel()
	const alias = "subagent~cGFyZW50~task"
	d := newEdgeRigServing(t, nil).deps
	useDispatchPrincipal(d, rigDispatchPrincipal)
	for _, tc := range []struct {
		name, body string
	}{
		{"Dispatch source", `{"source":"dispatch","target_session":"` + alias + `","message":"x"}`},
		{"role mark", `{"role":"reviewer","target_session":"` + alias + `","message":"x"}`},
		{"explicit hand-off", `{"handoff":true,"source_session":"` + alias + `","target_session":"peer","message":"x"}`},
		{"targeted Dispatch payload", `{"target_session":"` + alias + `","message":"x","payload":"{\"delivery\":{\"mode\":\"steer\"}}"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(tc.body))
			r = r.WithContext(withVerifiedPrincipal(r.Context(), rigDispatchPrincipal))
			w := httptest.NewRecorder()
			sendHandler(d, logging.New("test")).ServeHTTP(w, r)
			requireStatus(t, w, http.StatusForbidden, tc.name)
		})
	}
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"alias source", `{"source_session":"` + alias + `","topic":"notifications.team.test","message":"x"}`, http.StatusForbidden},
		{"alias target", `{"topic":"notifications.agent.` + alias + `","message":"x"}`, http.StatusBadRequest},
	} {
		t.Run("publish refuses "+tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			publishHandler(d, logging.New("test")).ServeHTTP(w, r)
			requireStatus(t, w, tc.status, tc.name)
		})
	}
}
