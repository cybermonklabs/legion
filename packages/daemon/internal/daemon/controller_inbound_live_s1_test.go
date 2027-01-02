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
	"github.com/sjawhar/legion/daemon/internal/config"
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
	// Task E: the R1 feed copies and start messages made during setup are counted apart from the eight turns.
	for index, input := range before {
		text := input.Text
		if len(text) > 400 {
			text = text[:400]
		}
		t.Logf("setup census %s input %d: card=%t turns=%d event=%q text=%q", session, index+1, input.Card, input.Turns, input.EventID, text)
	}
	for _, stored := range r.storedFor(session) {
		if stored.seq <= inboxAfter {
			t.Logf("setup census %s inbox seq=%d event=%q", session, stored.seq, rigEventID(stored.data))
		}
	}
	t.Logf("setup census %s: %d transcript inputs before the addressed sends, inbox through sequence %d", session, len(before), inboxAfter)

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
	if refusedRoute := os.Getenv("CONTROLLER_INBOUND_REFUSAL_MODE"); refusedRoute != "" {
		defer func() {
			r.awaitInboundIdle(r.controller)
			if holder := r.controllerSession(); holder != session {
				t.Fatalf("addressed refusal changed holder from %s to %s", session, holder)
			}
			marker := prefix + refusedRoute
			inputs := observer.snapshot(t)
			for _, input := range inputs {
				if strings.Contains(input.Text, marker) {
					t.Fatalf("restored refusal %s left a matching transcript input", refusedRoute)
				}
			}
			for _, stored := range r.storedFor(session) {
				if strings.Contains(string(stored.data), marker) {
					t.Fatalf("restored refusal %s left an inbox envelope at sequence %d", refusedRoute, stored.seq)
				}
			}
			if requests := r.standin.turnsHolding(marker); requests != 0 {
				t.Fatalf("restored refusal %s left %d matching model requests", refusedRoute, requests)
			}
			if len(markers) != 8 || !slices.Contains(markers, marker) {
				t.Fatalf("restored refusal %s enumerated the wrong population: %v", refusedRoute, markers)
			}
			for _, other := range markers {
				if other == marker {
					continue
				}
				count, turns := 0, 0
				for _, input := range inputs {
					if strings.Contains(input.Text, other) {
						count++
						turns += input.Turns
					}
				}
				if count != 1 || turns != 1 || r.standin.turnsHolding(other) == 0 {
					t.Fatalf("restored refusal %s also affected %s: %d inputs and %d turns", refusedRoute, other, count, turns)
				}
			}
			t.Logf("addressed refusal witnessed %s in holder %s: zero inbox envelopes, zero transcript inputs, zero model requests; seven other inputs started one turn each", refusedRoute, session)
		}()
	}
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
			witnessID = r.sendInboundAgentMessage(t, agent, architect, session, "/v1/messages/send", "target_session", session, marker, wrong)
		}},
		{"listener-publish", func(t *testing.T, marker string) {
			r.sendInboundAgentMessage(t, agent, architect, session, "/v1/messages/publish", "topic", roleTopic, marker, wrong)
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
	var personDirect controllerInboundDirectReceipt
	directTurn := deliver("dispatch-person-direct", func(t *testing.T, marker string) {
		var posted struct{ ID string }
		r.person.request(t, http.MethodPost, direct,
			map[string]string{"body": marker, "delivery": "steer"}, http.StatusCreated, &posted)
		if posted.ID == "" {
			t.Fatal("Dispatch returned no ID for the person's direct message")
		}
		personDirect = controllerInboundDirectReceipt{id: posted.ID, body: marker, session: session}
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
			r.person.request(t, http.MethodGet, "/api/v2/settings/new-issue", nil, http.StatusOK, &settings)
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
		directSeq, err := controllerInboundInboxDelta(inboxAfter, r.storedFor(session), addressedInputs, witnessID, personDirect)
		if directSeq != 0 {
			r.t.Logf("controller inbox %s: matched Dispatch message %s to its native turn at sequence %d", session, personDirect.id, directSeq)
		}
		if err != nil {
			r.fails("inbox-delta", "controller inbox %s: %v", session, err)
		}
		r.t.Logf("controller inbox %s: addressed receipt %s and no unexpected receipt after sequence %d", session, witnessID, inboxAfter)
	})
	if os.Getenv("CONTROLLER_INBOUND_REFUSAL_MODE") == "" {
		r.keepInboxAfterTakeover(session, prefix, observer, before, markers, witnessID)
	}
}

// keepInboxAfterTakeover is Task E's pass criterion 1 for c-silence (INFRA-9487 plan, verification v27): the inbox
// comparison covers the same controller session after a new controller takes the role, the eight addressed inputs
// and their turns stay unchanged, and the successor's inbox and transcript hold no replay of any of them.
// CONTROLLER_INBOUND_CONTROL=inbox-only-takeover stores a replay of the addressed listener send in the first
// session's inbox after the takeover; only this comparison can catch it.
func (r *controllerInboundRig) keepInboxAfterTakeover(session, prefix string, observer controllerInboundObserver, before []controllerInboundInput, markers []string, witnessID string) {
	r.step("keep-inbox-after-takeover", func() {
		t := r.t
		if len(markers) != 8 || witnessID == "" {
			r.fails("takeover-population", "the takeover comparison needs the eight addressed markers and the listener send's event, got %d markers and event %q", len(markers), witnessID)
		}
		r.awaitInboundIdle(r.controller)
		inputs := observer.snapshot(t)
		if len(inputs) < len(before)+len(markers) {
			r.fails("takeover-population", "%s holds %d transcript inputs before the takeover, want at least %d", session, len(inputs), len(before)+len(markers))
		}
		eight := slices.Clone(inputs[len(before):])
		events := map[string]bool{witnessID: true}
		for _, input := range eight {
			if input.EventID != "" {
				events[input.EventID] = true
			}
		}
		replays := func(data []byte) bool {
			if events[rigEventID(data)] {
				return true
			}
			for _, marker := range markers {
				if bytes.Contains(data, []byte(marker)) {
					return true
				}
			}
			return false
		}
		var oldAfter uint64
		if stored := r.storedFor(session); len(stored) != 0 {
			oldAfter = stored[len(stored)-1].seq
		}
		maxAge, launch := r.cfg.ControllerSessionMaxAge, r.cfg.ControllerLaunch
		r.cfg.ControllerLaunch = config.ControllerLaunchOperator
		r.restartDaemon()
		r.await("the controller role to be released for the takeover", paneReady, func() bool {
			holder, state, err := r.roleHolder(r.controller)
			return err == nil && holder == "" && state == ""
		})
		r.cfg.ControllerSessionMaxAge, r.cfg.ControllerLaunch = time.Millisecond, launch
		r.restartDaemon()
		var successor string
		r.await("a new controller session to take the role", paneReady, func() bool {
			holder, state, err := r.roleHolder(r.controller)
			successor = holder
			return err == nil && holder != "" && holder != session && state == "live"
		})
		r.cfg.ControllerSessionMaxAge = maxAge
		r.restartDaemon()
		if holder := r.controllerSession(); holder != successor {
			r.fails("takeover-holder", "restoring the session age limit moved the role from %s to %s", successor, holder)
		}
		r.awaitInboundIdle(r.controller)
		t.Logf("takeover: controller session %s took the role from %s; %s inbox through sequence %d before the takeover", successor, session, session, oldAfter)
		if os.Getenv("CONTROLLER_INBOUND_CONTROL") == "inbox-only-takeover" {
			r.injectInboxOnlyReceipt(t, session, witnessID)
		}

		next := r.observe(r.controller)
		if next.session != successor {
			r.fails("takeover-holder", "the observer found %s, want the successor %s", next.session, successor)
		}
		nextBefore := next.snapshot(t)
		witness := prefix + "after-takeover"
		var posted struct{ ID string }
		r.person.request(t, http.MethodPost, "/api/v2/agents/"+successor+"/messages",
			map[string]string{"body": witness, "delivery": "steer"}, http.StatusCreated, &posted)
		if posted.ID == "" {
			r.fails("successor-witness", "Dispatch returned no ID for the person's message to the successor %s", successor)
		}
		next.await(t, controllerInboundTurnWith(witness))
		r.awaitInboundIdle(r.controller)

		after := observer.snapshot(t)
		if len(after) < len(before)+len(eight) || !slices.Equal(after[len(before):len(before)+len(eight)], eight) {
			r.fails("takeover-eight-turns", "%s changed its eight addressed inputs after the takeover", session)
		}
		if extra := after[len(before)+len(eight):]; len(extra) != 0 {
			r.fails("takeover-eight-turns", "%s received %d transcript inputs after the takeover: %+v", session, len(extra), extra)
		}
		t.Logf("takeover: the eight addressed inputs and turns of %s are unchanged after the takeover", session)
		for _, message := range r.storedFor(session) {
			if message.seq > oldAfter {
				kind := "unexpected receipt"
				if replays(message.data) {
					kind = "replayed receipt"
				}
				r.fails("inbox-after-takeover", "controller inbox %s after takeover: %s event=%q seq=%d", session, kind, rigEventID(message.data), message.seq)
			}
		}

		direct := controllerInboundDirectReceipt{id: posted.ID, body: witness, session: successor}
		var witnessSeq uint64
		others := 0
		for _, message := range r.storedFor(successor) {
			switch {
			case direct.matches(message):
				if witnessSeq != 0 {
					r.fails("successor-inbox", "controller inbox %s: duplicate witness receipt at sequences %d and %d", successor, witnessSeq, message.seq)
				}
				witnessSeq = message.seq
			case replays(message.data):
				r.fails("successor-inbox", "controller inbox %s: replayed receipt event=%q seq=%d", successor, rigEventID(message.data), message.seq)
			default:
				others++
				t.Logf("successor census %s inbox seq=%d event=%q", successor, message.seq, rigEventID(message.data))
			}
		}
		if witnessSeq == 0 {
			r.fails("successor-witness", "controller inbox %s holds no receipt for Dispatch message %s", successor, posted.ID)
		}
		turns := 0
		for _, input := range next.snapshot(t) {
			for _, marker := range markers {
				if strings.Contains(input.Text, marker) {
					r.fails("successor-transcript", "%s received a transcript input holding %q", successor, marker)
				}
			}
			if strings.Contains(input.Text, witness) {
				turns += input.Turns
			}
		}
		if turns != 1 {
			r.fails("successor-witness", "%s answered the witness message %d times, want 1 (%d inputs before it)", successor, turns, len(nextBefore))
		}
		t.Logf("controller inbox %s after takeover: no receipt after sequence %d; successor %s: witness %s at sequence %d and one turn, no replay of the eight, %d other envelopes (census)",
			session, oldAfter, successor, posted.ID, witnessSeq, others)
	})
}

func (r *controllerInboundRig) searchIntakeSendTime() {
	t := r.t
	session := r.inboundRoleSession(r.architect)
	observer := r.observe(r.architect)
	prefix := "search-intake-" + randomSuffix(t)
	issue := "/api/v1/issues/" + r.rootIssue
	// Task E port: A S13 and later answer PUT /api/v1/settings/new-issue with 410 API_V1_ENDED
	// (run 20270102T080204Z-67bebcecfa65-1db7, controller_inbound_live_s1_test.go:181).
	const settingsPath = "/api/v2/settings/new-issue"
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
		holder, state, err := r.roleHolder(role)
		return err == nil && holder == session && state == "live"
	})
	ignored := prefix + "-automatic-after-claim"
	ignoredID, ignoredState := sendSearch(ignored)
	if ignoredState != "refused" {
		t.Errorf("automatic search delivery settled %q, want refused without a send", ignoredState)
	}
	t.Logf("automatic search %s settled %s after the target acquired the controller role", ignoredID, ignoredState)
	r.awaitInboundIdle(r.architect)
	addressed := prefix + "-addressed-after-claim"
	var posted struct{ ID string }
	r.person.request(t, http.MethodPost, issue+"/messages", map[string]string{
		"body": addressed, "target": "session:" + session, "delivery": "aside",
	}, http.StatusCreated, &posted)
	if posted.ID == "" {
		t.Fatal("Dispatch returned no ID for the deliberately addressed Search message")
	}
	observer.await(t, controllerInboundTurnWith(addressed))
	r.awaitInboundIdle(r.architect)
	holder, state, err := r.roleHolder(role)
	if err != nil || holder != observer.session || state != "live" {
		t.Fatalf("after the Search send, role %s has holder %q in state %q, want live session %s: %v", role, holder, state, observer.session, err)
	}
	copies, turns := 0, 0
	for _, input := range observer.snapshot(t) {
		if strings.Contains(input.Text, addressed) {
			copies++
			turns += input.Turns
		}
	}
	if copies != 1 || turns != 1 {
		t.Fatalf("deliberate Search message %s reached session %s as %d inputs and %d turns, want one of each", posted.ID, session, copies, turns)
	}
	t.Logf("deliberate Search message %s reached the same live controller holder %s as one model input and one turn", posted.ID, session)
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

type controllerInboundDirectReceipt struct {
	id      string
	body    string
	session string
}

func (d controllerInboundDirectReceipt) matches(message storedMessage) bool {
	var envelope struct {
		Source  string `json:"source"`
		Topic   string `json:"topic"`
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(message.data, &envelope); err != nil ||
		envelope.Source != "dispatch" || envelope.Topic != "notifications.agent."+d.session {
		return false
	}
	var payload struct {
		Event struct {
			Type    string `json:"type"`
			Payload struct {
				ID     string `json:"id"`
				Body   string `json:"body"`
				Target string `json:"target"`
			} `json:"payload"`
		} `json:"event"`
		Delivery struct {
			Mode    string `json:"mode"`
			Attempt int    `json:"attempt"`
		} `json:"delivery"`
	}
	return json.Unmarshal([]byte(envelope.Payload), &payload) == nil &&
		payload.Event.Type == "message.created" && payload.Event.Payload.ID == d.id &&
		payload.Event.Payload.Body == d.body && payload.Event.Payload.Target == "session:"+d.session &&
		payload.Delivery.Mode == "steer" && payload.Delivery.Attempt == 1
}

func controllerInboundInboxDelta(after uint64, stored []storedMessage, addressed []controllerInboundInput, witnessID string, direct controllerInboundDirectReceipt) (uint64, error) {
	allowed := make(map[string]bool, len(addressed))
	for _, input := range addressed {
		if input.Card && input.EventID != "" {
			allowed[input.EventID] = true
		}
	}
	if !allowed[witnessID] {
		return 0, fmt.Errorf("addressed listener send %q has no matching transcript card", witnessID)
	}
	if direct.id == "" || !slices.ContainsFunc(addressed, func(input controllerInboundInput) bool {
		return !input.Card && input.Turns == 1 && input.Text == direct.body
	}) {
		return 0, fmt.Errorf("Dispatch message %q has no matching native turn", direct.id)
	}
	var directSeq uint64
	seen := make(map[string]bool, len(allowed))
	for _, message := range stored {
		if message.seq <= after {
			continue
		}
		id := rigEventID(message.data)
		native := id != "" && direct.matches(message)
		if !allowed[id] && !native {
			return directSeq, fmt.Errorf("unexpected receipt event=%q seq=%d: %s", id, message.seq, message.data)
		}
		if seen[id] || (native && directSeq != 0) {
			return directSeq, fmt.Errorf("unexpected duplicate receipt event=%q seq=%d", id, message.seq)
		}
		seen[id] = true
		if native {
			directSeq = message.seq
		}
	}
	if !seen[witnessID] {
		return directSeq, fmt.Errorf("no receipt for addressed listener send %q after sequence %d", witnessID, after)
	}
	if directSeq == 0 {
		return 0, fmt.Errorf("no receipt for addressed Dispatch message %q after sequence %d", direct.id, after)
	}
	return directSeq, nil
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

func (r *controllerInboundRig) sendInboundAgentMessage(t *testing.T, agent controllerInboundClient, source, other, path, field, address, marker, rejected string) string {
	t.Helper()
	if r.brokerListenerURL == "" || agent.transport == nil || source == other {
		t.Fatal("the listener proof needs a broker origin and two distinct session IDs")
	}
	client := *rigListenerClient
	client.Transport = agent.transport
	post := func(session, message string) (int, []byte) {
		body, err := json.Marshal(map[string]string{
			field: address, "source": "agent", "source_session": session, "message": message,
		})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.brokerListenerURL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		reply, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, reply
	}
	status, body := post(other, rejected)
	want := fmt.Sprintf("this access token acts as session %s, so it may not act as %s", source, other)
	if status != http.StatusForbidden || !bytes.Contains(body, []byte(want)) {
		t.Fatalf("%s did not reject the mismatched sender session: status %d, body %s", path, status, body)
	}
	t.Logf("%s refused a different source session for the architect's broker credential", path)
	status, body = post(source, marker)
	if status != http.StatusOK {
		t.Fatalf("%s from the bound agent returned %d: %s", path, status, body)
	}
	var receipt struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal(body, &receipt); err != nil || receipt.EventID == "" {
		t.Fatalf("%s returned no event ID: %v", path, err)
	}
	return receipt.EventID
}

func controllerInboundTurnWith(marker string) func(controllerInboundInput) bool {
	return func(input controllerInboundInput) bool {
		return input.Turns > 0 && strings.Contains(input.Text, marker)
	}
}
