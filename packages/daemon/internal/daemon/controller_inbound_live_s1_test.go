//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *controllerInboundRig) keepAddressedContact() {
	t := r.t
	session := r.controllerSession()
	architect := r.inboundRoleSession(r.architect)
	agent := r.agent(architect)
	observer := r.observe(r.controller)
	comments := "/api/v2/issues/" + r.rootIssue + "/comments"
	direct := "/api/v2/agents/" + session + "/messages"
	roleTopic := "notifications.role." + string(r.controller)
	prefix := "inbound-keep-" + randomSuffix(t) + "-"
	wrong := prefix + "invalid-mode"

	var thread struct {
		ID     string `json:"id"`
		Author struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"author"`
	}
	r.agent(session).request(t, http.MethodPost, comments,
		map[string]string{"body": prefix + "thread-root"}, http.StatusCreated, &thread)
	if thread.ID == "" || thread.Author.Kind != "session" || thread.Author.ID != session {
		t.Fatalf("Dispatch thread %q author = %+v, want controller session %s", thread.ID, thread.Author, session)
	}
	r.awaitInboundIdle(r.controller)
	before := observer.snapshot(t)
	var inboxAfter uint64
	if stored := r.storedFor(session); len(stored) != 0 {
		inboxAfter = stored[len(stored)-1].seq
	}
	var witnessID string

	r.person.request(t, http.MethodPost, direct,
		map[string]string{"body": wrong, "delivery": "not-a-mode"}, http.StatusBadRequest, nil)
	mention := func(t *testing.T, client controllerInboundClient, marker string) {
		client.request(t, http.MethodPost, comments, map[string]any{
			"body": marker, "mentions": []map[string]string{{"target": "role:" + string(r.controller)}},
		}, http.StatusCreated, nil)
	}
	reply := func(t *testing.T, client controllerInboundClient, marker string) {
		var posted struct{ ID string }
		client.request(t, http.MethodPost, comments, map[string]string{
			"body": marker, "reply_to": thread.ID,
		}, http.StatusCreated, &posted)
		if posted.ID == "" {
			t.Fatal("Dispatch returned no ID for the addressed reply")
		}
		t.Cleanup(func() { r.logAddressedReply(t, session, thread.ID, posted.ID, marker) })
	}
	var markers []string
	deliver := func(name string, send func(*testing.T, string)) bool {
		marker := prefix + name
		markers = append(markers, marker)
		return t.Run(name, func(t *testing.T) {
			r.awaitInboundIdle(r.controller)
			send(t, marker)
			observer.await(t, controllerInboundTurnWith(marker))
		})
	}
	for _, tc := range []struct {
		name string
		send func(*testing.T, string)
	}{
		{"listener-send", func(t *testing.T, marker string) {
			witnessID = r.sendInboundAgentMessage(t, architect, "/v1/messages/send", "target_session", session, marker)
		}},
		{"listener-publish", func(t *testing.T, marker string) {
			r.sendInboundAgentMessage(t, architect, "/v1/messages/publish", "topic", roleTopic, marker)
		}},
		{"operator-task", func(t *testing.T, marker string) {
			if out, err := r.legionClaimsTry("deliver", "--claim", string(r.controller), "--task", marker); err != nil {
				t.Fatalf("deliver the addressed task: %v\n%s", err, out)
			}
		}},
		{"dispatch-agent-mention", func(t *testing.T, marker string) { mention(t, agent, marker) }},
		{"dispatch-agent-reply", func(t *testing.T, marker string) { reply(t, agent, marker) }},
		{"dispatch-person-mention", func(t *testing.T, marker string) { mention(t, r.person, marker) }},
		{"dispatch-person-reply", func(t *testing.T, marker string) { reply(t, r.person, marker) }},
	} {
		deliver(tc.name, tc.send)
	}
	var probes [2]string
	staged := t.Run("settle-dispatch-copy-probes", func(t *testing.T) {
		probes = r.stageDispatchCopyProbes(t, session, agent, prefix)
	})
	directTurn := deliver("dispatch-person-direct", func(t *testing.T, marker string) {
		r.person.request(t, http.MethodPost, direct,
			map[string]string{"body": marker, "delivery": "steer"}, http.StatusCreated, nil)
	})
	t.Run("no-dispatch-automatic-copies", func(t *testing.T) {
		if !staged || !directTurn {
			t.Fatal("silence requires both settled copy probes and a subsequent direct message that starts a turn")
		}
		r.checkDispatchCopySilence(t, observer, session, probes[:]...)
	})
	t.Run("controller-search-intake", func(t *testing.T) {
		const path = "/api/v2/settings/new-issue"
		const label = "from-the-bar"
		for _, tc := range []struct{ configured, usable string }{
			{architect, architect},
			{session, ""},
		} {
			r.person.request(t, http.MethodPut, path, map[string]string{
				"label": label, "session": tc.configured,
			}, http.StatusOK, nil)
			var settings struct{ Label, Session string }
			r.person.request(t, http.MethodGet, "/api/v1/settings/new-issue", nil, http.StatusOK, &settings)
			if settings.Label != label || settings.Session != tc.usable {
				t.Errorf("search intake configured for %q reads %+v, want label %q and session %q",
					tc.configured, settings, label, tc.usable)
			}
		}
		r.person.request(t, http.MethodDelete, path, nil, http.StatusNoContent, nil)
	})
	r.step("keep-copies-are-not-repeated", func() {
		const want = 8
		r.awaitInboundIdle(r.controller)
		if os.Getenv("CONTROLLER_INBOUND_CONTROL") == "inbox-only" {
			r.injectInboxOnlyReceipt(r.t, session, witnessID)
		}
		var assertion, detail string
		var addressedInputs []controllerInboundInput
		if testwait.Holds(6*time.Second, 100*time.Millisecond, func() bool {
			inputs := observer.snapshot(r.t)
			if len(inputs) < len(before) || !slices.Equal(inputs[:len(before)], before) {
				assertion = "transcript-history"
				detail = fmt.Sprintf("%s lost or changed inputs before the addressed sends", session)
				return true
			}
			inputs = inputs[len(before):]
			totalTurns := 0
			for _, input := range inputs {
				if strings.Contains(input.Text, wrong) {
					assertion = "invalid-delivery"
					detail = fmt.Sprintf("the rejected request reached %s", session)
					return true
				}
				totalTurns += input.Turns
			}
			for _, marker := range markers {
				copies, turns := 0, 0
				for _, input := range inputs {
					if strings.Contains(input.Text, marker) {
						copies++
						turns += input.Turns
					}
				}
				if copies != 1 || turns != 1 {
					assertion = "one-input"
					detail = fmt.Sprintf("%s received %d copies and %d answered inputs for %q, want 1 of each", session, copies, turns, marker)
					return true
				}
			}
			if len(inputs) != want || totalTurns != want {
				assertion = "eight-inputs"
				detail = fmt.Sprintf("%s received %d inputs and %d answered inputs, want %d of each: %+v",
					session, len(inputs), totalTurns, want, inputs)
				return true
			}
			addressedInputs = inputs
			return false
		}) {
			r.fails(assertion, "%s", detail)
		}
		r.t.Logf("%s received exactly %d addressed inputs and started one turn for each", session, want)
		if os.Getenv("CONTROLLER_INBOUND_CONTROL") == "inbox-only" {
			r.t.Logf("inbox-only control left the eight transcript inputs and turns unchanged in %s", session)
		}
		if holder := r.controllerSession(); holder != session {
			r.t.Fatalf("controller changed sessions during silence check: got %s, want %s", holder, session)
		}
		if err := controllerInboundInboxDelta(inboxAfter, r.storedFor(session), addressedInputs, witnessID); err != nil {
			r.fails("inbox-delta", "controller inbox %s: %v", session, err)
		}
		r.t.Logf("controller inbox %s: addressed receipt %s and no unexpected receipt after sequence %d", session, witnessID, inboxAfter)
	})
}

func (r *controllerInboundRig) searchIntakeSendTime() {
	t := r.t
	session := r.inboundRoleSession(r.architect)
	observer := r.observe(r.architect)
	prefix := "search-intake-" + randomSuffix(t)
	issue := "/api/v1/issues/" + r.rootIssue
	const settingsPath = "/api/v1/settings/new-issue"
	r.person.request(t, http.MethodPut, settingsPath, map[string]string{"label": "intake", "session": session}, http.StatusOK, nil)
	var configured struct{ Label, Session string }
	r.person.request(t, http.MethodGet, settingsPath, nil, http.StatusOK, &configured)
	if configured.Session != session || configured.Label != "intake" {
		t.Fatalf("before the controller claim, search settings were %+v", configured)
	}
	r.person.request(t, http.MethodPatch, issue, map[string]string{"route": "session:" + configured.Session}, http.StatusOK, nil)
	db, err := pgxpool.New(t.Context(), r.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sendSearch := func(body string) (string, string) {
		var posted struct{ ID string }
		r.person.request(t, http.MethodPost, "/api/v2/issues/"+r.rootIssue+"/search-intake", map[string]string{
			"body": body, "session": configured.Session,
		}, http.StatusCreated, &posted)
		if posted.ID == "" {
			t.Fatal("Dispatch did not return the automatic attempt's message")
		}
		var state string
		r.await("the search intake intent to settle", paneReady, func() bool {
			var count int
			if err := db.QueryRow(t.Context(), `
				select count(*), coalesce(min(state), '') from delivery_intents
				where post_id = $1 and reason = 'search-intake' and target = $2
			`, posted.ID, "session:"+session).Scan(&count, &state); err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Fatalf("search message %s has %d tagged intents to %s, want one", posted.ID, count, session)
			}
			return state != "pending"
		})
		return posted.ID, state
	}
	ordinary := prefix + "-ordinary"
	ordinaryID, ordinaryState := sendSearch(ordinary)
	if ordinaryState != "sent" {
		t.Fatalf("ordinary search intent %s settled %q, want sent", ordinaryID, ordinaryState)
	}
	matchesOrdinary := func(input controllerInboundInput) bool {
		return input.Card && strings.Contains(input.Text, ordinary) && strings.Contains(input.Text, ordinaryID)
	}
	observer.await(t, matchesOrdinary)
	var inboxCopies, transcriptCards int
	for _, stored := range r.storedFor(session) {
		if strings.Contains(string(stored.data), ordinary) && strings.Contains(string(stored.data), ordinaryID) {
			inboxCopies++
		}
	}
	for _, input := range observer.snapshot(t) {
		if matchesOrdinary(input) {
			transcriptCards++
		}
	}
	if inboxCopies != 1 || transcriptCards != 1 {
		t.Fatalf("ordinary search %s: %d inbox envelopes and %d transcript cards, want one each", ordinaryID, inboxCopies, transcriptCards)
	}
	t.Logf("ordinary search %s settled sent to %s with one inbox envelope and one transcript card", ordinaryID, session)

	role := claim.ControllerToken("intakeproof")
	claimBody, err := json.Marshal(map[string]string{"role": string(role), "session_id": session})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.listenerURL+"/v1/roles/set", bytes.NewReader(claimBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.listenerToken)
	res, err := rigListenerClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("claim the controller role: %d %s", res.StatusCode, body)
	}
	r.await("the intake session to hold a controller role", paneReady, func() bool {
		holder, _, err := r.roleHolder(role)
		return err == nil && holder == session
	})
	ignored := prefix + "-automatic-after-claim"
	ignoredID, ignoredState := sendSearch(ignored)
	if ignoredState != "refused" {
		t.Errorf("automatic search delivery settled %q, want refused without a send", ignoredState)
	}
	t.Logf("automatic search %s settled %s after the target acquired the controller role", ignoredID, ignoredState)
	r.awaitInboundIdle(r.architect)
	addressed := prefix + "-addressed-after-claim"
	r.person.request(t, http.MethodPost, issue+"/messages", map[string]string{
		"body": addressed, "target": "session:" + session, "delivery": "aside",
	}, http.StatusCreated, nil)
	observer.await(t, controllerInboundTurnWith(addressed))
	r.checkDispatchCopySilence(t, observer, session, ignored)
}

func (r *controllerInboundRig) logAddressedReply(t *testing.T, session, thread, reply, marker string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, r.scratch.database)
	if err != nil {
		t.Logf("Dispatch reply %s: published destinations UNKNOWN: %v", reply, err)
	} else {
		defer db.Close()
		var event int64
		var notify, published bool
		var destinations []string
		var refused string
		err := db.QueryRow(ctx, `
			select id, notify, published_at is not null, coalesce(published_destinations, '{}'),
				coalesce(refused_destinations::text, '{}')
			from events where issue_key = $1 and type = 'comment.created'
				and payload->>'id' = $2 and payload->>'reply_to' = $3 and payload->>'body' = $4
		`, r.rootIssue, reply, thread, marker).Scan(&event, &notify, &published, &destinations, &refused)
		if err != nil {
			t.Logf("Dispatch reply %s: matching event and published destinations UNKNOWN: %v", reply, err)
		} else {
			t.Logf("Dispatch reply %s event=%d notify=%t published=%t destinations=%q refused=%s",
				reply, event, notify, published, destinations, refused)
		}
	}
	var sequences []uint64
	for _, receipt := range r.storedFor(session) {
		if bytes.Contains(receipt.data, []byte(reply)) && bytes.Contains(receipt.data, []byte(marker)) {
			sequences = append(sequences, receipt.seq)
		}
	}
	t.Logf("Dispatch reply %s controller inbox %s matching sequences=%v", reply, session, sequences)
}

func (r *controllerInboundRig) stageDispatchCopyProbes(t *testing.T, session string, agent controllerInboundClient, prefix string) [2]string {
	t.Helper()
	db, err := pgxpool.New(t.Context(), r.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	settled := func(kind, id string) {
		t.Helper()
		if id == "" {
			t.Fatalf("Dispatch returned no ID for %s", kind)
		}
		r.await("Dispatch outbox to settle "+kind+" "+id, paneReady, func() bool {
			var published bool
			if err := db.QueryRow(t.Context(), `
				select exists (select 1 from events
				where issue_key = $1 and type = $2 and payload->>'id' = $3 and published_at is not null)
			`, r.rootIssue, kind, id).Scan(&published); err != nil {
				t.Fatal(err)
			}
			return published
		})
		t.Logf("Dispatch settled %s %s on %s", kind, id, r.rootIssue)
	}
	routed, followed := prefix+"automatic-route", prefix+"automatic-follower"
	root := "/api/v2/issues/" + r.rootIssue
	r.person.request(t, http.MethodPatch, root, map[string]string{"route": "role:" + string(r.controller)}, http.StatusOK, nil)
	var post struct{ ID string }
	r.person.request(t, http.MethodPost, root+"/comments",
		map[string]string{"body": routed}, http.StatusCreated, &post)
	settled("comment.created", post.ID)
	r.person.request(t, http.MethodPatch, root, map[string]any{"route": nil}, http.StatusOK, nil)

	var ask struct{ ID string }
	agent.request(t, http.MethodPost, root+"/asks", map[string]string{
		"question": prefix + "question", "asked_of": controllerInboundPerson,
	}, http.StatusCreated, &ask)
	if ask.ID == "" {
		t.Fatal("Dispatch opened a test ask without an ID")
	}
	askPath := "/api/v1/asks/" + ask.ID
	r.person.request(t, http.MethodPut, askPath+"/followers/"+session, nil, http.StatusNoContent, nil)
	r.person.request(t, http.MethodPost, askPath+"/answer", map[string]any{
		"text": followed, "expected_edited_at": nil,
	}, http.StatusOK, nil)
	settled("ask.answered", ask.ID)
	r.observe(r.architect).await(t, func(input controllerInboundInput) bool { return strings.Contains(input.Text, followed) })
	return [2]string{routed, followed}
}

func (r *controllerInboundRig) checkDispatchCopySilence(t *testing.T, observer controllerInboundObserver, session string, probes ...string) {
	t.Helper()
	inputs, stored := observer.snapshot(t), r.storedFor(session)
	for _, marker := range probes {
		for _, input := range inputs {
			if strings.Contains(input.Text, marker) {
				t.Errorf("controller transcript includes automatic copy %q", marker)
			}
		}
		for _, msg := range stored {
			if strings.Contains(string(msg.data), marker) {
				t.Errorf("controller inbox stores automatic copy %q", marker)
			}
		}
	}
}

func controllerInboundInboxDelta(after uint64, stored []storedMessage, addressed []controllerInboundInput, witnessID string) error {
	allowed := make(map[string]bool, len(addressed))
	for _, input := range addressed {
		if input.Card && input.EventID != "" {
			allowed[input.EventID] = true
		}
	}
	if !allowed[witnessID] {
		return fmt.Errorf("addressed listener send %q has no matching transcript card", witnessID)
	}
	seen := make(map[string]bool, len(allowed))
	for _, message := range stored {
		if message.seq <= after {
			continue
		}
		id := rigEventID(message.data)
		if !allowed[id] {
			return fmt.Errorf("unexpected receipt event=%q seq=%d: %s", id, message.seq, message.data)
		}
		if seen[id] {
			return fmt.Errorf("unexpected duplicate receipt event=%q seq=%d", id, message.seq)
		}
		seen[id] = true
	}
	if !seen[witnessID] {
		return fmt.Errorf("no receipt for addressed listener send %q after sequence %d", witnessID, after)
	}
	return nil
}

func (r *controllerInboundRig) injectInboxOnlyReceipt(t *testing.T, session, witnessID string) {
	t.Helper()
	if witnessID == "" {
		t.Fatal("inbox-only control requires the event ID of the addressed listener send")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stream, err := r.nats.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range r.storedFor(session) {
		if rigEventID(message.data) != witnessID {
			continue
		}
		original, err := stream.GetMsg(ctx, message.seq)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := r.nats.js.Publish(ctx, original.Subject, original.Data)
		if err != nil || ack.Duplicate {
			t.Fatalf("inbox-only control not stored for %s: ack=%+v, err=%v", session, ack, err)
		}
		t.Logf("inbox-only control stored for %s: event=%s seq=%d", session, witnessID, ack.Sequence)
		return
	}
	t.Fatalf("inbox-only control: witness %s absent from inbox of %s", witnessID, session)
}

func (r *controllerInboundRig) sendInboundAgentMessage(t *testing.T, source, path, field, address, marker string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{
		field: address, "source": "agent", "source_session": source, "message": marker,
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.listenerURL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.listenerToken)
	response, err := rigListenerClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(response.Body)
		t.Fatalf("%s to controller returned %d: %s", path, response.StatusCode, detail)
	}
	var receipt struct {
		EventID string `json:"event_id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&receipt); err != nil || receipt.EventID == "" {
		t.Fatalf("%s returned no event ID: %v", path, err)
	}
	return receipt.EventID
}

func controllerInboundTurnWith(marker string) func(controllerInboundInput) bool {
	return func(input controllerInboundInput) bool {
		return input.Turns > 0 && strings.Contains(input.Text, marker)
	}
}
