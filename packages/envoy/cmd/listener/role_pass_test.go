package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func withoutOwnIDs(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	for _, own := range []string{"event_id", "source_event_id", "issued_at", "dedupe_key", "trace_id", "kept_until", "last_seen"} {
		delete(fields, own)
	}
	return fields
}

func withoutOwnID(t *testing.T, item contracts.Envelope) map[string]any {
	t.Helper()
	return withoutOwnIDs(t, marshalListenerEnvelope(t, item))
}

func TestAHandOverAnswersAndStoresAsThePublishRouteDoesForItsCaller(t *testing.T) {
	t.Parallel()
	const privateRole = "legion-priv-priv-9-reviewer"
	subagent := contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(passSender)) + "~Worker"
	for _, row := range []struct {
		name      string
		role      string
		projects  []string
		source    string
		session   string
		message   string
		key       string
		payload   string
		connected bool
		arrange   func(t *testing.T, rig *passRig)
		subject   string
		keepFor   time.Duration
		status    int
		stored    int
		says      string
		hides     string
		code      string
	}{
		{name: "a live holder", arrange: func(t *testing.T, rig *passRig) { rig.claimed(t, passHolder, passRole, "INFRA") },
			subject: contracts.LegacyAgentSubject(passHolder), status: http.StatusOK, stored: 2, says: passHolder},
		{name: "no holder", status: http.StatusAccepted, stored: 2},
		{name: "a controller without a holder", role: contracts.ControllerRoleToken("infra"), keepFor: directControllerKeepWindow, status: http.StatusAccepted, stored: 2},
		{name: "a lapsed holder", arrange: func(t *testing.T, rig *passRig) {
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.deregister(t, passHolder, "")
		}, status: http.StatusAccepted, stored: 2},
		{name: "connected_only to a live holder", connected: true, arrange: func(t *testing.T, rig *passRig) { rig.claimed(t, passHolder, passRole, "INFRA") },
			subject: contracts.LegacyAgentSubject(passHolder), status: http.StatusOK, stored: 2},
		{name: "connected_only without a holder", connected: true, status: http.StatusConflict},
		{name: "a private project that the caller's projects do not name", role: privateRole, arrange: func(t *testing.T, rig *passRig) { rig.makePrivate(t, "PRIV") },
			status: http.StatusForbidden, says: "topic_not_in_project"},
		{name: "a private project that the caller's projects name", role: privateRole, projects: []string{"INFRA", "PRIV"},
			arrange: func(t *testing.T, rig *passRig) { rig.makePrivate(t, "PRIV") }, status: http.StatusAccepted, stored: 2},
		{name: "a holder that works for a private project", arrange: func(t *testing.T, rig *passRig) {
			rig.claimed(t, passHolder, "reviewers", "PRIV")
			rig.makePrivate(t, "PRIV")
		}, role: "reviewers", subject: contracts.LegacyAgentSubject(passHolder), status: http.StatusOK, stored: 2, hides: passHolder},
		{name: "another session as the source", session: passOther, status: http.StatusForbidden, says: "source_session"},
		{name: "a task subagent's address as the source", session: subagent, status: http.StatusForbidden, says: subagent},
		{name: "no source session", session: "-", status: http.StatusNotFound, code: listenerwire.CodeRoleNotKept},
		{name: "Dispatch as the source", source: "dispatch", status: http.StatusBadRequest},
		{name: "a mode that the holder does not take", payload: `{"delivery":{"mode":"steer"}}`,
			arrange: func(t *testing.T, rig *passRig) { rig.claimed(t, passHolder, passRole, "INFRA") }, status: http.StatusForbidden, says: `"reason":"capability"`},
		{name: "a reserved key", key: roleForwardDedupePrefix + "own-", status: http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			if row.role == "" {
				row.role = passRole
			}
			if row.projects == nil {
				row.projects = []string{"INFRA"}
			}
			if row.source == "" {
				row.source = "agent"
			}
			switch row.session {
			case "":
				row.session = passSender
			case "-":
				row.session = ""
			}
			if row.message == "" {
				row.message = "both ways"
			}
			if row.key == "" {
				row.key = bus.PublishDedupePrefix
			}
			if row.subject == "" {
				row.subject = keptLane{role: row.role, keepFor: row.keepFor}.subject()
			}
			if row.arrange != nil {
				row.arrange(t, rig)
			}
			answer := sessionAnswer(passSender, "ada@example.com", rig.caller.JKT())
			answer.Projects = row.projects
			rig.broker.Says("both-ways", answer)
			caller := passSession(passSender, row.projects...)
			caller.Scope.Scope = answer.ProjectScope

			item := func() contracts.Envelope {
				item := passEnvelope(row.role, row.source, row.session, row.key+id.New(), row.message)
				item.Payload = row.payload
				return item
			}
			routed := rig.route(t, "both-ways", item(), map[string]any{"connected_only": row.connected})
			request := passOf(t, caller, item())
			if row.connected {
				request.DeliveryMode = native.RoleDeliveryConnectedOnly
			}
			passed := rig.send(t, request)

			passed.require(t, "the hand-over", row.status)
			routed.require(t, "the publish route", row.status)
			handed, called := withoutOwnIDs(t, []byte(passed.body)), withoutOwnIDs(t, []byte(routed.body))
			if row.code != "" {
				if handed["code"] != row.code || called["code"] != nil {
					t.Fatalf("the hand-over answered %s and the publish route %s, want the code %s in the first alone", passed.body, routed.body, row.code)
				}
				delete(handed, "code")
			}
			if !reflect.DeepEqual(handed, called) {
				t.Fatalf("the hand-over answered %v, want the publish route's %v", handed, called)
			}
			if !strings.Contains(passed.body, row.says) || row.hides != "" && strings.Contains(passed.body, row.hides) {
				t.Fatalf("the hand-over answered %s, want it to say %q and never %q", passed.body, row.says, row.hides)
			}
			copies := rig.copies(t, row.subject)
			if len(copies) != row.stored {
				t.Fatalf("the stream holds %d copies on %s, want %d", len(copies), row.subject, row.stored)
			}
			if row.stored == 2 && !reflect.DeepEqual(withoutOwnID(t, copies[0]), withoutOwnID(t, copies[1])) {
				t.Fatalf("the hand-over stored %+v, want the route's %+v", copies[1], copies[0])
			}
			if row.status == http.StatusAccepted {
				rig.requireKeptWakes(t, row.role, 2)
				for i, stored := range rig.stored(t, row.subject) {
					until, want := []passedAs{routed, passed}[i].taken.KeptUntil, stored.Time.Add(cmp.Or(row.keepFor, listenerRoleKeepWindow)).UnixMilli()
					if until != want {
						t.Errorf("send %d was answered kept until %d, want %d", i, until, want)
					}
				}
			}
		})
	}
}

func TestAMessageThatNoReaderTakesIsRefusedOverTheRouteAndTheHandOver(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	nanoseconds := time.Now().Add(time.Hour).UnixNano()
	for _, row := range []struct {
		name          string
		change        func(item *contracts.Envelope)
		fields        map[string]any // of the route's request, beside what it takes from the envelope
		route, handed string         // what each refusal names
	}{
		{"a blank text", func(item *contracts.Envelope) { item.PayloadSummary = " " }, nil, "message", "payload_summary is blank"},
		{"a time in nanoseconds", func(item *contracts.Envelope) { item.ExpiresAt = &nanoseconds },
			map[string]any{"expires_at": nanoseconds}, "expires_at", "expires_at must be a whole number"},
	} {
		sound := passEnvelope(passRole, "agent", passSender, "no-reader-"+id.New(), "both ways")
		item := sound
		row.change(&item)
		var handed map[string]any
		if err := json.Unmarshal(encodedPass(t, passOf(t, passSession(passSender, "INFRA"), sound)), &handed); err != nil {
			t.Fatal(err)
		}
		handed["envelope"] = string(marshalListenerEnvelope(t, item))
		body, err := json.Marshal(handed)
		if err != nil {
			t.Fatal(err)
		}
		for _, way := range []struct {
			name, says string
			answer     passedAs
		}{
			{"the publish route", row.route, rig.route(t, rig.token, item, row.fields)},
			{"the hand-over", row.handed, rig.askRaw(t, body)},
		} {
			if way.answer.status != http.StatusBadRequest || !strings.Contains(way.answer.body, way.says) {
				t.Errorf("%s answered %s with %d %s, want 400 and %q", way.name, row.name, way.answer.status, way.answer.body, way.says)
			}
		}
	}
	if copies := rig.keptCopies(t, passRole); len(copies) != 0 {
		t.Errorf("the lane holds %+v, want nothing", copies)
	}
}

func TestOneIDOverTheRouteAndTheHandOverStoresOneMessage(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	n := 0
	routeAsSession := func(t *testing.T, item contracts.Envelope) passedAs { return rig.route(t, rig.token, item, nil) }
	notice := func(role string) contracts.Envelope {
		item := passEnvelope(role, "agent", "", "legion-notice:"+id.New(), "one notice")
		item.Payload = `{"notice":1}`
		return item
	}
	routeAsDaemon := func(t *testing.T, item contracts.Envelope) passedAs {
		return rig.route(t, "daemon", item, map[string]any{"keep": false, "handoff": false})
	}
	for _, sender := range []struct {
		name   string
		caller native.VerifiedDelegatedCaller
		item   func(role string) contracts.Envelope
		route  func(t *testing.T, item contracts.Envelope) passedAs

		routeKnowsItsRepeat bool
		toController        bool
	}{
		{"a session's idempotency key", passSession(passSender, "INFRA"),
			func(role string) contracts.Envelope {
				return passEnvelope(role, "agent", passSender, bus.PublishDedupePrefix+id.New(), "one id")
			},
			routeAsSession, true, false},
		{"a session's dedupe key", passSession(passSender, "INFRA"),
			func(role string) contracts.Envelope {
				return passEnvelope(role, "agent", passSender, "own-key-"+id.New(), "one id")
			},
			routeAsSession, true, false},
		{"a session's message to a controller", passSession(passSender, "INFRA"),
			func(role string) contracts.Envelope {
				return passEnvelope(role, "agent", passSender, "to-a-controller-"+id.New(), "one id")
			},
			routeAsSession, true, true},
		{"the daemon's notice", passDaemon("INFRA"), notice, routeAsDaemon, true, false},
		{"the notice of a daemon that names itself on its own route", passDaemon("INFRA"), notice,
			func(t *testing.T, item contracts.Envelope) passedAs {
				item.SourceSession = ciphertoken.LegionDaemonSessionPrefix + "INFRA"
				return routeAsDaemon(t, item)
			}, true, false},
		{"the notice of a daemon that names itself both ways", passDaemon("INFRA"),
			func(role string) contracts.Envelope {
				item := notice(role)
				item.SourceSession = ciphertoken.LegionDaemonSessionPrefix + "INFRA"
				return item
			}, routeAsDaemon, true, false},
		{"Dispatch's post", passDispatch(),
			func(role string) contracts.Envelope {
				item := passEnvelope(role, "dispatch", "", bus.PublishDedupePrefix+id.New(), "one post")
				item.SourceEventID = bus.DispatchPostEventID(deliveredPost)
				return item
			}, rig.routeAsDispatch, false, false},
	} {
		for _, held := range []bool{true, false} {
			if !held && sender.caller.Kind == native.RoleCallerDaemon {
				continue
			}
			for _, routeFirst := range []bool{true, false} {
				n++
				role, holder := fmt.Sprintf("legion-infra-infra-%d-reviewer", 900+n), fmt.Sprintf("ses_pass_one_id_%d", n)
				kept := keptLane{role: role}
				if sender.toController {
					role = contracts.ControllerRoleToken(fmt.Sprintf("one%d", n))
					kept = keptLane{role: role, keepFor: directControllerKeepWindow}
				}
				t.Run(fmt.Sprintf("%s, held %t, route first %t", sender.name, held, routeFirst), func(t *testing.T) {
					subject, status := kept.subject(), http.StatusAccepted
					if held {
						subject, status = contracts.LegacyAgentSubject(holder), http.StatusOK
						rig.claimed(t, holder, role, "INFRA")
					}
					item := sender.item(role)
					route := func() passedAs { return sender.route(t, item) }
					handOver := func() passedAs { return rig.send(t, passOf(t, sender.caller, item)) }
					first, second := route, handOver
					if !routeFirst {
						first, second = handOver, route
					}
					first().require(t, "the first send", status)
					stored := rig.one(t, subject)
					again := second().require(t, "the second send", status)
					rig.one(t, subject)
					if routeFirst || sender.routeKnowsItsRepeat {
						again.requireOwnRepeat(t, "the second send", stored.EventID)
					}
				})
			}
		}
	}
}

func TestAHandOverToAControllerKeepsOnlyAProvedSessionsMessageLonger(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		caller native.VerifiedDelegatedCaller
		item   func(role string) contracts.Envelope
	}{
		"Dispatch's post":  {passDispatch(), passPost},
		"an issue's event": {passDispatch(), passEvent},
		"a session without a name": {passSession(passSender, "INFRA"), func(role string) contracts.Envelope {
			return passEnvelope(role, "agent", "", "no-name-"+id.New(), "a message that names no session")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.deps.keepRoleWithoutSourceSession = true
			role := contracts.ControllerRoleToken("infra")
			rig.send(t, passOf(t, row.caller, row.item(role))).require(t, "the message to the controller", http.StatusAccepted)
			rig.one(t, bus.KeptRoleSubject(role))
			if longer := rig.copies(t, bus.KeptRoleForSubject(directControllerKeepWindow, role)); len(longer) != 0 {
				t.Fatalf("the stream keeps %+v for %s, want nothing there", longer, directControllerKeepWindow)
			}
		})
	}
}

func TestADaemonsHandOverUnderAnOutboxKeyOwesNoReceiptAndKeepsNothing(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	item := func() contracts.Envelope {
		return passEnvelope(passRole, "agent", "", "legion-outbox:"+id.New(), "the daemon's task")
	}
	rig.send(t, passOf(t, passDaemon("INFRA"), item())).require(t, "the daemon's task for a role that nobody holds", http.StatusNotFound)
	if kept := rig.keptCopies(t, passRole); len(kept) != 0 {
		t.Fatalf("the stream keeps %+v, want nothing", kept)
	}
	rig.claimed(t, passHolder, passRole, "INFRA")
	rig.route(t, "daemon", item(), nil).require(t, "the daemon's task on its own route", http.StatusOK)
	rig.send(t, passOf(t, passDaemon("INFRA"), item())).require(t, "the daemon's task, handed over", http.StatusOK)
	forwards := rig.stored(t, contracts.LegacyAgentSubject(passHolder))
	if len(forwards) != 2 {
		t.Fatalf("the holder was sent %d messages, want 2", len(forwards))
	}
	if routed, passed := forwards[0].Keep.Receipt, forwards[1].Keep.Receipt; routed.Project != "INFRA" || passed != (bus.KeptReceipt{}) {
		t.Fatalf("the route's forward owes the receipt %+v and the hand-over's %+v, want one to INFRA and none", routed, passed)
	}
}

func TestASendWhoseAnswerWasLostIsAcceptedAgainAndStoredOnce(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	for _, send := range []struct {
		role   string
		caller native.VerifiedDelegatedCaller
		item   contracts.Envelope
	}{
		{"legion-infra-infra-31-reviewer", passSession(passSender, "INFRA"), passEnvelope("legion-infra-infra-31-reviewer", "agent", passSender, "lost-"+id.New(), "a session's")},
		{"legion-infra-infra-32-reviewer", passDispatch(), passPost("legion-infra-infra-32-reviewer")},
		{"legion-infra-infra-33-reviewer", passDispatch(), passEvent("legion-infra-infra-33-reviewer")},
	} {
		request, subject := passOf(t, send.caller, send.item), bus.KeptRoleSubject(send.role)
		if err := rig.service.PublishRequest(native.RolePassSubject, natsgrant.RoleServiceInbox+".nobody", encodedPass(t, request)); err != nil {
			t.Fatalf("hand over with nobody to read the answer: %v", err)
		}
		testwait.Eventually(t, "the send whose answer was lost to be stored", func() bool { return len(rig.copies(t, subject)) == 1 })
		rig.send(t, request).require(t, "the same send again", http.StatusAccepted).requireOwnRepeat(t, "the same send again", rig.one(t, subject).EventID)
	}
}

func TestAMessageThatFitsTheHandOverAndNotTheStreamIsRefusedAsTooLarge(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	requireStatus(t, rig.call(t, http.MethodPost, rig.token, "/v1/interests/subscribe", consumerRegistrationIn(t, passSender, "epoch-1", "/"+strings.Repeat("d", 2048))),
		http.StatusOK, "the registration of a sender whose stamp is long")
	item := passEnvelope(passRole, "agent", passSender, "large-"+id.New(), "too large")
	limit := int(rig.service.MaxPayload())
	item.Payload = strings.Repeat("p", limit-len(encodedPass(t, passOf(t, passSession(passSender, "INFRA"), item)))-len(`,\"payload\":\"\"`))
	request := passOf(t, passSession(passSender, "INFRA"), item)
	if size := len(encodedPass(t, request)); size > limit {
		t.Fatalf("the hand-over has %d bytes, over the server's limit of %d", size, limit)
	}
	rig.send(t, request).require(t, "the message", http.StatusRequestEntityTooLarge)
	if copies := rig.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("the lane holds %d messages, want none", len(copies))
	}
}

func TestASendHandedOverPastTheFinishedBodyLimitIsRefusedAndCountedOnce(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	met := metrics.New()
	rig.deps.finishedBodyLimit, rig.deps.finishedBodyRefused = true, newFinishedBodyRefusedCounter(met)
	item := passEnvelope(passRole, "agent", passSender, "finished-"+id.New(), "past the limit")
	item.Payload = strings.Repeat("p", copyrules.MaxFinishedBody)
	request := passOf(t, passSession(passSender, "INFRA"), item)
	if size, limit := len(encodedPass(t, request)), int(rig.service.MaxPayload()); size > limit {
		t.Fatalf("the hand-over has %d bytes, over the server's limit of %d", size, limit)
	}
	rig.send(t, request).require(t, "the message", http.StatusRequestEntityTooLarge)
	if count := counterValue(t, string(met.Text(finishedBodyRefusedMetric)), finishedBodyRefusedMetric); count != 1 {
		t.Errorf("%s reads %d, want 1", finishedBodyRefusedMetric, count)
	}
	if copies := rig.keptCopies(t, passRole); len(copies) != 0 {
		t.Errorf("the lane holds %d messages, want none", len(copies))
	}
}

func TestARepeatOverTheHandOverIsKnownAsItsCallersOwnOnlyByWhatThatCallerWrote(t *testing.T) {
	t.Parallel()
	t.Run("two sessions under one id", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		key := "shared-" + id.New()
		first := rig.send(t, passOf(t, passSession(passOther, "INFRA"), passEnvelope(passRole, "agent", passOther, key, "the first sender's words"))).
			require(t, "the first session's send", http.StatusAccepted)
		second := rig.send(t, passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, key, "the second sender's words")))
		second.requireKeyTaken(t, "the second session's send", "the first sender's words")
		if stored := rig.one(t, bus.KeptRoleSubject(passRole)); stored.EventID != first.taken.EventID || second.taken.EventID != stored.EventID {
			t.Fatalf("the lane holds event %s, want the first session's %s", stored.EventID, first.taken.EventID)
		}
		rig.send(t, passOf(t, passSession(passOther, "INFRA"), passEnvelope(passRole, "agent", passOther, key, "the first sender's words"))).
			requireOwnRepeat(t, "the first session's repeat", first.taken.EventID)
	})
	t.Run("a session's text under the daemon's key", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.deps.legionKeyPolicy, rig.deps.keepRoleWithoutSourceSession = legionKeyObserve, true
		rig.claimed(t, passHolder, passRole, "INFRA")
		item := passEnvelope(passRole, "agent", "", "legion-notice:"+id.New(), "the daemon's notice")
		forged := item
		forged.PayloadSummary = "a forged notice"
		rig.route(t, rig.token, forged, nil).require(t, "the session's forged notice", http.StatusOK)
		rig.send(t, passOf(t, passDaemon("INFRA"), item)).requireKeyTaken(t, "the daemon's notice", "a forged notice")
	})
	t.Run("the words of another project's daemon under the daemon's key", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.broker.Says("other-daemon", daemonAnswer("OTHER", "ada@example.com", rig.caller.JKT()))
		rig.claimed(t, passHolder, passRole, "INFRA")
		item := passEnvelope(passRole, "agent", "", "legion-notice:"+id.New(), "the daemon's notice")
		others := item
		others.SourceSession = ciphertoken.LegionDaemonSessionPrefix + "OTHER"
		rig.route(t, "other-daemon", others, map[string]any{"keep": false, "handoff": false}).require(t, "the other daemon's notice", http.StatusOK)
		rig.send(t, passOf(t, passDaemon("INFRA"), item)).requireKeyTaken(t, "the daemon's notice", item.PayloadSummary)
	})
	t.Run("another post under Dispatch's key", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		item := passEnvelope(passRole, "dispatch", "", bus.PublishDedupePrefix+id.New(), "the first post")
		item.SourceEventID = bus.DispatchPostEventID(deliveredPost)
		rig.send(t, passOf(t, passDispatch(), item)).require(t, "the first post", http.StatusAccepted)
		other := deliveredPost
		other.ID = "0f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"
		next := item
		next.EventID, next.SourceEventID, next.PayloadSummary = id.New(), bus.DispatchPostEventID(other), "the second post"
		rig.send(t, passOf(t, passDispatch(), next)).requireKeyTaken(t, "the second post", "the first post")
	})
	t.Run("a session's message that names no source session", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.claimed(t, passHolder, passRole, "INFRA")
		item := passEnvelope(passRole, "agent", "", "unsigned-"+id.New(), "the first sender's words")
		item.InReplyTo, item.Supersedes, item.Urgency, item.ExpectsReply = "an-earlier-event", "an-older-event", "high", contracts.ExpectsReplyOptional
		first := rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).require(t, "the send", http.StatusOK)
		rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).requireOwnRepeat(t, "the same send again", first.taken.EventID)
		for name, change := range map[string]func(item *contracts.Envelope){
			"other words":                          func(item *contracts.Envelope) { item.PayloadSummary = "other words" },
			"another payload":                      func(item *contracts.Envelope) { item.Payload = `{"other":true}` },
			"an answer to another message":         func(item *contracts.Envelope) { item.InReplyTo = "another-event" },
			"no answer to any message":             func(item *contracts.Envelope) { item.InReplyTo = "" },
			"another message replaced":             func(item *contracts.Envelope) { item.Supersedes = "another-event" },
			"another urgency":                      func(item *contracts.Envelope) { item.Urgency = "low" },
			"no reply expected":                    func(item *contracts.Envelope) { item.ExpectsReply = contracts.ExpectsReplyUnset },
			"the same words from a session's name": func(item *contracts.Envelope) { item.SourceSession = passOther },
		} {
			next := item
			next.EventID = id.New()
			change(&next)
			rig.send(t, passOf(t, passSession(passOther, "INFRA"), next)).requireKeyTaken(t, name+" under the id", item.PayloadSummary)
		}
		rig.one(t, contracts.LegacyAgentSubject(passHolder))
	})
	t.Run("a session's words under the daemon's key", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.deps.legionKeyPolicy = legionKeyObserve
		rig.claimed(t, passHolder, passRole, "INFRA")
		item := passEnvelope(passRole, "agent", "", "legion-notice:"+id.New(), "the daemon's notice")
		rig.send(t, passOf(t, passDaemon("INFRA"), item)).require(t, "the daemon's notice", http.StatusOK)
		rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).requireKeyTaken(t, "a session's send of the daemon's words", item.PayloadSummary)
	})
	t.Run("a comment's key that only its own event names", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.claimed(t, passHolder, passRole, "INFRA")
		comment := passPost(passRole)
		rig.send(t, passOf(t, passDispatch(), comment)).require(t, "the comment", http.StatusOK)
		held := rig.one(t, contracts.LegacyAgentSubject(passHolder))
		other := deliveredPost
		other.ID = "0f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"
		next := passEnvelope(passRole, "dispatch", "", comment.DedupeKey, "another comment")
		next.SourceEventID, next.MentionDedupeKeys = bus.DispatchPostEventID(other), map[string]string{passOther: held.DedupeKey + "-other"}
		rig.send(t, passOf(t, passDispatch(), next)).requireKeyTaken(t, "another comment that names another key", comment.PayloadSummary)
		rig.one(t, contracts.LegacyAgentSubject(passHolder))
		for name, sender := range map[string]struct {
			caller        native.VerifiedDelegatedCaller
			sourceSession string
		}{"a session": {passSession(passSender, "INFRA"), passSender}, "a daemon": {passDaemon("INFRA"), ""}} {
			item := passEnvelope(passRole, "agent", sender.sourceSession, comment.DedupeKey, "words of "+name)
			item.MentionDedupeKeys = map[string]string{passHolder: held.DedupeKey}
			if answer := rig.send(t, passOf(t, sender.caller, item)); strings.Contains(answer.body, comment.PayloadSummary) || strings.Contains(answer.body, comment.EventID) {
				t.Errorf("%s that names the comment's key was answered %s, want nothing of the comment", name, answer.body)
			}
			ctx, err := withPassedCaller(t.Context(), sender.caller)
			if err != nil {
				t.Fatal(err)
			}
			if senderOf((&http.Request{}).WithContext(ctx), item).answer(held, item).EventID == held.EventID {
				t.Errorf("the comment counts as the message of %s that names its key", name)
			}
		}
	})
}

func TestTheSendersBudgetCountsTheRouteAndTheHandOverTogether(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	rig.deps.senderLimit = newSenderLimit(1, 2, func() time.Time { return senderLimitStart })
	item := func() contracts.Envelope {
		return passEnvelope(passRole, "agent", passSender, "budget-"+id.New(), "counted")
	}
	caller := passSession(passSender, "INFRA")
	rig.route(t, rig.token, item(), nil).require(t, "the first message, over the route", http.StatusOK)
	rig.send(t, passOf(t, caller, item())).require(t, "the second message, handed over", http.StatusOK)
	passed := rig.send(t, passOf(t, caller, item())).require(t, "the third message, handed over", http.StatusTooManyRequests)
	routed := rig.route(t, rig.token, item(), nil).require(t, "the third message, over the route", http.StatusTooManyRequests)
	if passed.retryAfterMS == 0 || passed.retryAfterMS != routed.retryAfterMS || passed.body != routed.body {
		t.Fatalf("the hand-over answered %s, again after %d ms; want the route's %s, again after %d ms", passed.body, passed.retryAfterMS, routed.body, routed.retryAfterMS)
	}
	rig.send(t, passOf(t, passSession(passOther, "INFRA"), passEnvelope(passRole, "agent", passOther, "budget-"+id.New(), "another sender's"))).
		require(t, "another session's message", http.StatusOK)
}

func TestAHandOverToAnyTopicButARolesIsRefused(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	for _, topic := range []string{contracts.LegacyAgentSubject(passHolder), "notifications.team.example", "notifications.dispatch.issue.INFRA.INFRA-1.comment", contracts.RoleTopicPrefix} {
		item := passEnvelope(passRole, "agent", passSender, "direct-"+id.New(), "not to a role")
		item.Topic = topic
		rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).require(t, "a hand-over to "+topic, http.StatusBadRequest)
		if topic == contracts.RoleTopicPrefix {
			continue
		}
		if copies := rig.copies(t, topic); len(copies) != 0 {
			t.Fatalf("the stream holds %+v on %s, want nothing", copies, topic)
		}
	}
}

func TestAHandOverWithoutACompleteVerifiedCallerIsRefusedBeforeTheRouteRuns(t *testing.T) {
	t.Parallel()
	const privateRole = "legion-priv-priv-9-reviewer"
	rig := newPassRig(t)
	rig.makePrivate(t, "PRIV")
	var complete struct {
		Caller map[string]any `json:"caller"`
	}
	if err := json.Unmarshal(encodedPass(t, passOf(t, passSession(passSender, "PRIV"), passEnvelope(privateRole, "agent", passSender, "complete", "complete"))), &complete); err != nil {
		t.Fatal(err)
	}
	changed := func(of, change map[string]any) map[string]any {
		stated := maps.Clone(of)
		maps.Copy(stated, change)
		return stated
	}
	scope := func(change map[string]any) map[string]any {
		return changed(complete.Caller["scope"].(map[string]any), change)
	}
	caller := func(change map[string]any) map[string]any { return changed(complete.Caller, change) }
	hand := func(t *testing.T, caller any) passedAs {
		t.Helper()
		item := passEnvelope(privateRole, "agent", "", "forged-"+id.New(), "for a private project")
		if stated, ok := caller.(map[string]any); ok && stated["session"] == passSender {
			item.SourceSession = passSender
		}
		body := map[string]any{"protocol": 1, "publication_id": item.DedupeKey, "envelope": string(marshalListenerEnvelope(t, item)), "delivery_mode": "ordinary"}
		if caller != nil {
			body["caller"] = caller
		}
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return rig.askRaw(t, data)
	}
	for _, row := range []struct {
		name   string
		caller any
		says   string
	}{
		{name: "no caller"},
		{name: "a null caller", caller: json.RawMessage("null")},
		{name: "no kind", caller: caller(map[string]any{"kind": ""})},
		{name: "an unknown kind", caller: caller(map[string]any{"kind": "robot", "session": ""})},
		{name: "a listener", caller: caller(map[string]any{"kind": "listener", "session": ""})},
		{name: "an operator", caller: caller(map[string]any{"kind": "operator", "identity": "example-operator", "session": "", "scope": scope(map[string]any{"scope": "all", "projects": []string{}})})},
		{name: "no identity", caller: caller(map[string]any{"identity": ""})},
		{name: "a session that is not the identity", caller: caller(map[string]any{"session": passOther})},
		{name: "no scope", caller: caller(map[string]any{"scope": nil})},
		{name: "an empty scope", caller: caller(map[string]any{"scope": scope(map[string]any{"scope": ""})})},
		{name: "a scope that sends nothing", caller: caller(map[string]any{"scope": scope(map[string]any{"scope": "none"})})},
		{name: "a read-only scope", caller: caller(map[string]any{"scope": scope(map[string]any{"read_only": true})})},
		{name: "an approve-only scope", caller: caller(map[string]any{"scope": scope(map[string]any{"approve_only": true})})},
		{name: "a session of every project", caller: caller(map[string]any{"scope": scope(map[string]any{"scope": "all", "projects": []string{}})}), says: "holds a service's scope"},
		{name: "Dispatch of one project", caller: caller(map[string]any{"kind": "dispatch", "identity": "example-dispatch", "session": ""}), says: "Dispatch sends to every project"},
		{name: "a daemon of two projects", caller: caller(map[string]any{"kind": "daemon", "identity": "example-daemon", "session": "", "scope": scope(map[string]any{"projects": []string{"INFRA", "PRIV"}})})},
		{name: "a daemon of every project", caller: caller(map[string]any{"kind": "daemon", "identity": "example-daemon", "session": "", "scope": scope(map[string]any{"scope": "all", "projects": []string{}})})},
	} {
		if answer := hand(t, row.caller); answer.status != http.StatusBadRequest && answer.status != http.StatusForbidden || !strings.Contains(answer.body, row.says) {
			t.Errorf("a hand-over with %s answered %d %s, want 400 or 403, saying %q", row.name, answer.status, answer.body, row.says)
		}
	}
	if copies := rig.keptCopies(t, privateRole); len(copies) != 0 {
		t.Fatalf("the private project's lane holds %+v, want nothing", copies)
	}
	hand(t, caller(nil)).require(t, "the control, a complete caller that names the project", http.StatusAccepted)
}

var passTakenFields = []string{"Source", "SourceSession", "Topic", "DedupeKey", "ExpiresAt", "PayloadSummary", "Payload", "InReplyTo", "Supersedes", "Urgency", "ExpectsReply"}

var passWrittenFields = []string{
	"IgnoredFormat", "Format", "EventID", "SourceEventID", "SourceDedupeKey", "IssuedAt", "KeptAt", "HolderEpoch", "MentionDedupeKeys", "Role",
	"PayloadRef", "TraceID", "Sender", "GithubEvent", "GithubBody", "GithubBodyOmitted",
}

func membersOf(t *testing.T, value any) map[string]any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var members map[string]any
	if err := json.Unmarshal(data, &members); err != nil {
		t.Fatal(err)
	}
	return members
}

func TestEachEnvelopeFieldOfASessionsHandOverIsTakenOrWrittenNew(t *testing.T) {
	t.Parallel()
	base := passEnvelope(passRole, "agent", passSender, "sorted", "every field")
	plain, err := passedPublishRequest(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[contracts.Envelope]()) {
		taken, written := slices.Contains(passTakenFields, field.Name), slices.Contains(passWrittenFields, field.Name)
		if taken == written {
			t.Errorf("envelope field %s is taken %t and written new %t; sort it into one of passTakenFields and passWrittenFields", field.Name, taken, written)
			continue
		}
		if field.Name == "IgnoredFormat" {
			continue
		}
		changed := base
		value := reflect.ValueOf(&changed).Elem().FieldByIndex(field.Index)
		switch value.Kind() {
		case reflect.String:
			value.SetString("none")
			if field.Name == "ExpectsReply" {
				value.SetString(string(contracts.ExpectsReplyRequired))
			}
		case reflect.Int64:
			value.SetInt(1)
		case reflect.Float64:
			value.SetFloat(1)
		case reflect.Map:
			value.Set(reflect.ValueOf(map[string]string{passHolder: "forged"}))
		case reflect.Pointer:
			value.Set(reflect.New(value.Type().Elem()))
		default:
			t.Fatalf("envelope field %s is a %s, which this test cannot fill", field.Name, value.Kind())
		}
		request, err := passedPublishRequest(changed)
		if err != nil {
			t.Fatalf("read an envelope with %s set: %v", field.Name, err)
		}
		if carried := !reflect.DeepEqual(request, plain); carried != taken {
			t.Errorf("envelope field %s reaches the publish %t, want %t", field.Name, carried, taken)
		}
		if taken {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			stated := membersOf(t, changed)[name]
			if name == "payload_summary" {
				name = "message"
			}
			if got := membersOf(t, request)[name]; !reflect.DeepEqual(got, stated) {
				t.Errorf("envelope field %s reaches the publish as %s %v, want %v", field.Name, name, got, stated)
			}
		}
	}
}

func TestASessionsHandOverStoresNoneOfTheFieldsThatOnlyEnvoyWrites(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	earlier := rig.send(t, passOf(t, passSession(passOther, "INFRA"), passEnvelope(passRole, "agent", passOther, "earlier-"+id.New(), "a real event"))).
		require(t, "the earlier message", http.StatusOK)

	forged := passEnvelope(passRole, "agent", passSender, "false-fields-"+id.New(), "with false fields")
	forged.EventID, forged.SourceEventID = earlier.taken.EventID, bus.DispatchPostEventID(deliveredPost)
	forged.Sender = &contracts.EnvelopeSender{SessionID: passOther, Title: "a false sender"}
	forged.HolderEpoch, forged.KeptAt, forged.IssuedAt = new(int64(77)), new(int64(1)), 1
	forged.MentionDedupeKeys = map[string]string{passHolder: "a-false-mention"}
	forged.Role, forged.PayloadRef, forged.SourceDedupeKey, forged.TraceID = "another-role", "a-false-reference", "a-false-key", "a-false-trace"
	forged.GithubEvent, forged.GithubBody = "push", `{"a":"false body"}`
	answer := rig.send(t, passOf(t, passSession(passSender, "INFRA"), forged)).require(t, "the hand-over with false fields", http.StatusOK)

	copies := rig.forwards(t, passHolder)
	if len(copies) != 2 {
		t.Fatalf("%s was sent %d messages, want the earlier one and this", passHolder, len(copies))
	}
	stored := copies[1]
	if stored.EventID == earlier.taken.EventID || stored.EventID != answer.taken.EventID {
		t.Fatalf("the message is stored as event %s and answered as %s, want a new event that is not %s", stored.EventID, answer.taken.EventID, earlier.taken.EventID)
	}
	if stored.Sender != nil && stored.Sender.SessionID != passSender || stored.SourceEventID == forged.SourceEventID || stored.MentionDedupeKeys != nil || stored.KeptAt != nil ||
		stored.IssuedAt < forgedAfter || stored.HolderEpoch == nil || *stored.HolderEpoch == 77 || stored.Role != "" || stored.PayloadRef != "" ||
		stored.SourceDedupeKey != "" || stored.TraceID == forged.TraceID || stored.GithubEvent != "" || stored.GithubBody != "" {
		t.Fatalf("the stored message is %+v, which holds a field that the session stated for Envoy", stored)
	}
	if want := roleForwardDedupePrefix + forged.DedupeKey; stored.DedupeKey != want {
		t.Fatalf("the forward's key is %q, want %q", stored.DedupeKey, want)
	}
}

const forgedAfter = 1_700_000_000_000

func TestASendWhoseForwardWaitsHoldsNoOtherHandOver(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	const waitingRole = "legion-infra-infra-10-reviewer"
	rig.claimed(t, passHolder, waitingRole, "INFRA")
	held, release := rig.holdForwards(t, func(item contracts.Envelope) bool { return item.PayloadSummary == "to a silent holder" })
	caller := passSession(passSender, "INFRA")
	first := rig.start(t, passOf(t, caller, passEnvelope(waitingRole, "agent", passSender, "silent-"+id.New(), "to a silent holder")))
	testwait.Receive(t, "the first send's forward to wait", held)
	rig.send(t, passOf(t, caller, passEnvelope(passRole, "agent", passSender, "meanwhile-"+id.New(), "meanwhile"))).
		require(t, "the second send, while the first waits", http.StatusAccepted)
	testwait.Quiet(t, "the first send's answer", first, 50*time.Millisecond, "its forward is still held")
	release()
	receivePassed(t, "the first send", first).require(t, "the first send", http.StatusOK)
}

func TestSixtyFourHandOversRunAtOnce(t *testing.T) {
	t.Parallel()
	const atOnce = 64
	rig := newPassRig(t)
	rig.deps.senderLimit = nil
	rig.claimed(t, passHolder, passRole, "INFRA")
	_, release := rig.holdForwards(t, func(contracts.Envelope) bool { return true })
	var running []<-chan passedResult
	for i := range atOnce {
		envelope := passEnvelope(passRole, "agent", passSender, fmt.Sprintf("at-once-%d-%s", i, id.New()), "one of many")
		running = append(running, rig.start(t, passOf(t, passSession(passSender, "INFRA"), envelope)))
	}
	testwait.Eventually(t, "each hand-over to run, or one to be answered", func() bool {
		return len(rig.pass.slots) == atOnce || slices.ContainsFunc(running, func(one <-chan passedResult) bool { return len(one) > 0 })
	})
	release()
	for i, one := range running {
		what := fmt.Sprintf("hand-over %d of %d", i+1, atOnce)
		receivePassed(t, what, one).require(t, what, http.StatusOK)
	}
}

func TestAHandOverPastTheBoundIsAnsweredBusyAndStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newPassRigOf(t, 1)
	const waitingRole = "legion-infra-infra-10-reviewer"
	rig.claimed(t, passHolder, waitingRole, "INFRA")
	held, release := rig.holdForwards(t, func(item contracts.Envelope) bool { return item.PayloadSummary == "takes the one place" })
	caller := passSession(passSender, "INFRA")
	first := rig.start(t, passOf(t, caller, passEnvelope(waitingRole, "agent", passSender, "place-"+id.New(), "takes the one place")))
	testwait.Receive(t, "the first send to take the one place", held)
	next := passOf(t, caller, passEnvelope(passRole, "agent", passSender, "past-"+id.New(), "past the bound"))
	if busy := rig.send(t, next).require(t, "the send past the bound", http.StatusServiceUnavailable); busy.retryAfterMS != 1000 || busy.refusal.Error == "" || busy.refusal.Code != listenerwire.CodeRolePassBusy {
		t.Fatalf("the send past the bound answered %s, again after %d ms; want a reason, the code %s and 1000 ms", busy.body, busy.retryAfterMS, listenerwire.CodeRolePassBusy)
	}
	if copies := rig.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("the send past the bound stored %+v, want nothing", copies)
	}
	testwait.Eventually(t, "the refused send's line, with its caller and its id", func() bool {
		return len(passLines(t, rig.harness.logs.String(), map[string]any{"msg": "listener publish", "outcome": string(outcomeRolePassBusy),
			"principal": "session/" + passSender, "publication_id": next.PublicationID})) == 1
	})
	release()
	receivePassed(t, "the first send", first).require(t, "the first send", http.StatusOK)
	testwait.Eventually(t, "the place to be free again", func() bool { return len(rig.pass.slots) == 0 })
	rig.send(t, next).require(t, "the same send once the place is free", http.StatusAccepted)
}

func TestAStopTakesNoNewHandOverAndAnswersEachThatRuns(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	held, release := rig.holdForwards(t, func(item contracts.Envelope) bool { return item.PayloadSummary == "runs at the stop" })
	caller := passSession(passSender, "INFRA")
	running := rig.start(t, passOf(t, caller, passEnvelope(passRole, "agent", passSender, "running-"+id.New(), "runs at the stop")))
	testwait.Receive(t, "the send to run", held)

	parts := listenerParts{server: &http.Server{}, client: rig.harness.client, rolePass: rig.pass,
		lane: roleLane{forwards: newRoleForwarder(*rig.deps.delivery), stopWatch: func() {}}}
	past, stopped := make(chan struct{}, 1), make(chan struct{}, 1)
	go func() {
		stopListener(rig.harness.config.logger, parts, listenerLoops{receiver: &durableReceiver{}, beforeKVLoopsWait: func() { past <- struct{}{} }})
		stopped <- struct{}{}
	}()
	testwait.Eventually(t, "a new send to find no listener", func() bool {
		late := encodedPass(t, passOf(t, caller, passEnvelope(passRole, "agent", passSender, "late-"+id.New(), "after the stop")))
		_, err := rig.ask(testwait.Context(t), late)
		return errors.Is(err, natsgo.ErrNoResponders)
	})
	testwait.Quiet(t, "the stop to go past its hand-overs", past, 200*time.Millisecond, "a send still runs")
	release()
	receivePassed(t, "the send that ran at the stop", running).require(t, "the send that ran at the stop", http.StatusOK)
	testwait.Receive(t, "the stop to go past its hand-overs", past)
	testwait.Receive(t, "the stop to end", stopped)
}

func TestAStopAfterTheSubscriptionWasSentAgainAnswersNewHandOversBusy(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	if _, err := rig.deps.client.SubscribeCore(native.RolePassSubject, rig.pass.take, native.RolePassQueue); err != nil {
		t.Fatalf("send the subscription again: %v", err)
	}
	if err := rig.deps.client.Connection().Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	request := passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "again-"+id.New(), "over the later subscription"))
	rig.pass.drain()
	if late := rig.send(t, request).require(t, "a send after the stop", http.StatusServiceUnavailable); late.refusal.Code != listenerwire.CodeListenerStopping {
		t.Fatalf("the send after the stop answered %s, want the code %s", late.body, listenerwire.CodeListenerStopping)
	}
	testwait.Eventually(t, "the refused send's line, which says that the listener stops", func() bool {
		return len(passLines(t, rig.harness.logs.String(), map[string]any{"msg": "listener publish", "outcome": string(outcomeListenerStopping),
			"publication_id": request.PublicationID})) == 1
	})
	if !rig.pass.await(testwait.Context(t)) {
		t.Fatal("the stop waited for a subscription that is gone")
	}
	if copies := rig.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("the send after the stop stored %+v, want nothing", copies)
	}
}

func TestAHandOverFromAPushConsumerIsIgnored(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	request := encodedPass(t, passOf(t, passDispatch(), passEvent(passRole)))
	js := rig.harness.client.JS()
	const lane = "notifications.team.pass-forgery"
	if _, err := js.Publish(lane, request); err != nil {
		t.Fatalf("store the hand-over's body: %v", err)
	}
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: "pass-forgery", FilterSubject: lane, DeliverSubject: native.RolePassSubject, DeliverGroup: native.RolePassQueue, AckPolicy: natsgo.AckNonePolicy,
	}); err != nil {
		t.Fatalf("aim a push consumer at %s: %v", native.RolePassSubject, err)
	}
	ignored := testwait.Until(t, "the push consumer's message to be ignored or stored", func() (bool, bool) {
		ignored := strings.Contains(rig.harness.logs.String(), "role pass ignored")
		return ignored, ignored || len(rig.keptCopies(t, passRole)) > 0
	})
	if copies := rig.keptCopies(t, passRole); !ignored || len(copies) != 0 {
		t.Fatalf("the push consumer's message was ignored %t and stored %+v, want it ignored", ignored, copies)
	}
}

func TestAHandOversRecordNamesItsCallerItsIDAndItsWay(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	before := rig.harness.logs.Len()
	item := passEnvelope(passRole, "agent", passSender, "recorded-"+id.New(), "recorded")
	rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).require(t, "the hand-over", http.StatusAccepted)
	lines := testwait.Until(t, "the hand-over's line", func() ([]map[string]any, bool) {
		lines := passLines(t, rig.harness.logs.String()[before:], map[string]any{"msg": "listener publish"})
		return lines, len(lines) > 0
	})
	want := map[string]any{"msg": "listener publish", "route": native.RolePassSubject, "credential": credentialRolePass, "principal": "session/" + passSender,
		"publication_id": item.DedupeKey, "source_session": passSender, "topic": item.Topic, "outcome": string(outcomeAccepted)}
	if len(lines) != 1 || len(passLines(t, rig.harness.logs.String()[before:], want)) != 1 {
		t.Fatalf("the hand-over wrote %v, want one line that holds %v", lines, want)
	}
	recorder := httptest.NewRecorder()
	rig.met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if count := counterValue(t, recorder.Body.String(), `envoy_listener_requests_total{credential="role_pass",path="`+native.RolePassSubject+`"}`); count != 1 {
		t.Fatalf("the requests counter holds %d hand-overs, want 1:\n%s", count, recorder.Body.String())
	}
}

func TestADaemonsHandOverIsNeverHandedBackToADaemon(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	const agent = "ses_pass_stopped_agent"
	rig.legionAnswers(t, "infra", "INFRA-9", "reviewer", passRole, agent)
	rig.send(t, passOf(t, passDaemon("INFRA"), passEnvelope(passRole, "agent", "", "legion-notice:"+id.New(), "the daemon's notice"))).
		require(t, "the daemon's notice", http.StatusNotFound)
	mustNotWait := passOf(t, passDaemon("INFRA"), passEnvelope(passRole, "agent", "", "legion-notice:"+id.New(), "a notice that must not wait"))
	mustNotWait.DeliveryMode = native.RoleDeliveryConnectedOnly
	rig.send(t, mustNotWait).require(t, "the daemon's notice that must not wait", http.StatusConflict)
	if handed := rig.send(t, passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "to-the-daemon-"+id.New(), "a session's message"))).
		require(t, "a session's message, handed off", http.StatusOK); handed.taken.Recipient != agent {
		t.Fatalf("the hand-off answered %s, want it to name the stopped agent %s as the recipient", handed.body, agent)
	}
}

func TestADaemonsSendToARoleWithNoLiveHolderIsRefusedWithTheHoldersState(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		leave  func(t *testing.T, rig *passRig)
		reason roles.State
		state  session.State
	}{
		"nobody claims the role": {reason: roles.Unclaimed},
		"the holder is gone": {reason: roles.Lapsed, state: session.Gone, leave: func(t *testing.T, rig *passRig) {
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.deregister(t, passHolder, "")
		}},
		"the holder is unresponsive": {reason: roles.Lapsed, state: session.Unresponsive, leave: func(t *testing.T, rig *passRig) {
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.harness.sessionClock.Advance(session.LiveWindow + time.Second)
		}},
	} {
		for _, keeps := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the setting %t", name, keeps), func(t *testing.T) {
				t.Parallel()
				rig := newPassRig(t)
				rig.deps.keepRoleWithoutSourceSession = keeps
				if row.leave != nil {
					row.leave(t, rig)
				}
				item := passEnvelope(passRole, "agent", "", "legion-notice:"+id.New(), "the daemon's notice")
				rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
				routed := rig.route(t, "daemon", item, map[string]any{"keep": false, "handoff": false}).
					require(t, "the notice on the daemon's own route", http.StatusNotFound)
				passed := rig.send(t, passOf(t, passDaemon("INFRA"), item)).require(t, "the notice, handed over", http.StatusNotFound)
				if !reflect.DeepEqual(passed.refusal, routed.refusal) {
					t.Errorf("the hand-over was refused %s, want the route's own refusal %s", passed.body, routed.body)
				}
				holder := passHolder
				if row.reason == roles.Unclaimed {
					holder = ""
				}
				if got := passed.refusal; got.Reason != row.reason || got.Holder != holder || got.HolderState != row.state || (got.HolderEpoch != 0) != (holder != "") {
					t.Errorf("the hand-over was refused %s, want reason %s, holder %q with its epoch, and state %q", passed.body, row.reason, holder, row.state)
				}
				if kept, sent := rig.keptCopies(t, passRole), rig.forwards(t, passHolder); len(kept)+len(sent) != 0 {
					t.Errorf("the stream keeps %+v and forwarded %+v, want nothing stored", kept, sent)
				}
			})
		}
	}
}

func TestAnAnswerPastTheServersLimitGoesBackWithoutThePayload(t *testing.T) {
	t.Parallel()
	body := []byte(`{"event_id":"evt-1","source":"agent","payload":"` + strings.Repeat("p", 4096) + `"}`)
	answer := passedAnswer{header: http.Header{}, status: http.StatusOK}
	answer.body.Write(body)
	for limit, carries := range map[int64]bool{8192: true, 1024: false} {
		data, err := answer.encoded(limit)
		if err != nil || int64(len(data)) > limit {
			t.Fatalf("the answer under a limit of %d bytes has %d bytes (%v)", limit, len(data), err)
		}
		read, err := native.DecodeRolePassAnswer(data)
		if err != nil || !strings.Contains(string(read.Body), "evt-1") || strings.Contains(string(read.Body), "ppp") != carries {
			t.Fatalf("the answer under a limit of %d bytes is %s (%v), want the event and the payload %t", limit, read.Body, err, carries)
		}
	}
}

func TestTheRoleServiceWaitsForThePublishRoutesLongestAnswer(t *testing.T) {
	t.Parallel()
	const hops = time.Second
	for what, longest := range map[string]time.Duration{
		"a delivery window that ends on a duplicate of a late forward, which is read back and settled": publishDeliveryWindow + 2*roleForwardTimeout,
		"a delivery window that ends on a kept copy, whose lane is handed over":                        publishDeliveryWindow + roleKeepPublishWindow + keptHandOverWait,
	} {
		if native.RolePassWait < longest+hops {
			t.Errorf("the role service waits %s, and %s takes %s and %s for the hops. A second delivery window is left out: "+
				"it needs a forward that waits 55 minutes (roles.ForwardFenceAge) inside the first", native.RolePassWait, what, longest, hops)
		}
	}
}

func TestTheRoleServicesInboxIsTheOnlyReplyAddressThatIsAnswered(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	other, err := natsgo.Connect(rig.url, natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox+"-other"))
	if err != nil {
		t.Fatalf("connect another requester: %v", err)
	}
	t.Cleanup(other.Close)
	request := encodedPass(t, passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "elsewhere-"+id.New(), "answered elsewhere")))
	if err := other.PublishRequest(native.RolePassSubject, natsgrant.RoleServiceInbox+"-other.x", request); err != nil {
		t.Fatalf("hand over with another reply address: %v", err)
	}
	if err := other.Publish(native.RolePassSubject, request); err != nil {
		t.Fatalf("hand over with no reply address: %v", err)
	}
	testwait.Eventually(t, "both hand-overs to be ignored", func() bool {
		return strings.Count(rig.harness.logs.String(), "role pass ignored") == 2
	})
	if copies := rig.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("the lane holds %+v, want nothing", copies)
	}
}

func TestAHandOverWhoseOnBehalfOfDoesNotFitIsRefusedWithoutItsText(t *testing.T) {
	t.Parallel()
	const person = "person:somebody@example.com"
	rig := newPassRig(t)
	stated := func(onBehalfOf any) func(scope map[string]any) {
		return func(scope map[string]any) { scope["on_behalf_of"] = onBehalfOf }
	}
	hand := func(change func(scope map[string]any)) passedAs {
		item := passEnvelope(passRole, "agent", passSender, "on-behalf-of-"+id.New(), "a message")
		var body map[string]any
		if err := json.Unmarshal(encodedPass(t, passOf(t, passSession(passSender, "INFRA"), item)), &body); err != nil {
			t.Fatal(err)
		}
		change(body["caller"].(map[string]any)["scope"].(map[string]any))
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return rig.askRaw(t, data)
	}
	for name, change := range map[string]func(scope map[string]any){
		"no on_behalf_of":      func(scope map[string]any) { delete(scope, "on_behalf_of") },
		"an empty one":         stated(""),
		"one of 513 bytes":     stated(person + strings.Repeat("x", 513-len(person))),
		"one that has a space": stated(person + " and another"),
		"one past ASCII":       stated(person + "é"),
		"one in two lines":     stated(person + "\n" + person),
		"a list":               stated([]string{person}),
	} {
		if answer := hand(change); answer.status != http.StatusBadRequest || strings.Contains(answer.body, person) {
			t.Errorf("a hand-over with %s answered %d %s, want 400 without the text of on_behalf_of", name, answer.status, answer.body)
		}
	}
	if copies := rig.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("the lane holds %+v, want nothing", copies)
	}
	longest := hand(stated(person+strings.Repeat("x", 512-len(person)))).require(t, "a hand-over with an on_behalf_of of 512 bytes", http.StatusAccepted)
	if stored := string(marshalListenerEnvelope(t, rig.one(t, bus.KeptRoleSubject(passRole)))); strings.Contains(stored+longest.body, person) {
		t.Errorf("the message is stored as %s and answered %s, want the text of on_behalf_of in neither", stored, longest.body)
	}
	for name, shown := range map[string]string{"log": rig.harness.logs.String(), "metrics": registryBody(t, rig.met)} {
		if strings.Contains(shown, person) {
			t.Errorf("the listener's %s holds the text of on_behalf_of:\n%s", name, shown)
		}
	}
}

func TestAHandOverWhoseTryMayBeStoredIsAnsweredMaybeStored(t *testing.T) {
	t.Parallel()
	words := func(message string) contracts.Envelope {
		return passEnvelope(passRole, "agent", passSender, "unknown-"+id.New(), message)
	}
	t.Run("a session's keep", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.loseAKeepsAck(t)
		exceptions := exceptionProbe(t, rig.harness.client)
		request := passOf(t, passSession(passSender, "INFRA"), words("kept, and not acknowledged"))
		rig.requireMaybeStored(t, "the send", request, rig.send(t, request), outcomeBusUnavailable, sendFailed)
		stored := rig.one(t, bus.KeptRoleSubject(passRole))
		if _, err := exceptions.NextMsg(100 * time.Millisecond); !errors.Is(err, natsgo.ErrTimeout) {
			t.Fatalf("the send raised an exception that says it reached nobody (%v)", err)
		}
		rig.send(t, request).require(t, "the same send again", http.StatusAccepted).requireOwnRepeat(t, "the same send again", stored.EventID)
		rig.one(t, bus.KeptRoleSubject(passRole))
	})
	notice := passEnvelope(passRole, "agent", "", "legion-notice:"+id.New(), "the daemon's notice")
	mustNotWait := passOf(t, passSession(passSender, "INFRA"), words("not to wait"))
	mustNotWait.DeliveryMode = native.RoleDeliveryConnectedOnly
	steer := words("a steer")
	steer.Payload = `{"delivery":{"mode":"steer"}}`
	for name, row := range map[string]struct {
		request native.RolePassRequest
		next    string
	}{
		"a daemon's forward, and the claim is released":         {request: passOf(t, passDaemon("INFRA"), notice)},
		"a connected_only forward, and the claim is released":   {request: mustNotWait},
		"a forward, and the next holder does not take its mode": {request: passOf(t, passSession(passSender, "INFRA"), steer), next: passOther},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			requireStatus(t, rig.call(t, http.MethodPost, rig.namedToken(passHolder, "INFRA"), "/v1/interests/subscribe",
				`{"session_id":"`+passHolder+`","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"epoch-1"},"capabilities":["steer"]}`), http.StatusOK, "the holder's registration")
			requireStatus(t, rig.claimAs(t, rig.namedToken(passHolder, "INFRA"), passHolder, passRole), http.StatusOK, "the holder's claim")
			stored, release := rig.loseAForwardsAck(t)
			answered := rig.start(t, row.request)
			testwait.Receive(t, "the forward that is stored", stored)
			rig.released(t, passHolder, passRole)
			if row.next != "" {
				rig.claimed(t, row.next, passRole, "INFRA")
			}
			release()
			rig.requireMaybeStored(t, "the send", row.request, receivePassed(t, "the send", answered), outcomeBusUnavailable, sendDeliveryFailed)
			rig.one(t, contracts.LegacyAgentSubject(passHolder))
		})
	}
	t.Run("a forward, and the next holder has another sender's message under the id", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		key := "shared-" + id.New()
		startSessionStandIn(t, rig.url, passHolder, answerDone)
		rig.claimed(t, passHolder, passRole, "INFRA")
		rig.send(t, passOf(t, passSession(passOther, "INFRA"), passEnvelope(passRole, "agent", passOther, key, "the first sender's words"))).
			require(t, "the first sender's send", http.StatusOK)
		handed := rig.stored(t, contracts.LegacyAgentSubject(passHolder))
		awaitAcked(t, rig.consumers, passHolder, handed[len(handed)-1].Sequence)
		rig.logsRead = rig.harness.logs.Len()
		rig.released(t, passHolder, passRole)
		const next = "ses_pass_next"
		rig.claimed(t, next, passRole, "INFRA")
		time.Sleep(3 * time.Second)
		stored, release := rig.loseAForwardsAck(t)
		request := passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, key, "the second sender's words"))
		answered := rig.start(t, request)
		testwait.Receive(t, "the forward that is stored", stored)
		rig.released(t, next, passRole)
		rig.claimed(t, passHolder, passRole, "INFRA")
		release()
		rig.requireMaybeStored(t, "the send", request, receivePassed(t, "the send", answered), outcomeBusUnavailable, sendDeliveryFailed)
		if held := rig.one(t, contracts.LegacyAgentSubject(next)); held.PayloadSummary != "the second sender's words" {
			t.Fatalf("%s holds %q, want the send that was answered maybe_stored", next, held.PayloadSummary)
		}
	})
	t.Run("a forward of Dispatch's event, which then waits behind a kept one until the holder is silent", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		older, event := passEvent(passRole), passEvent(passRole)
		rig.claimed(t, passHolder, passRole, "INFRA")
		awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
		rig.holdSendClock()
		stored, release := rig.loseAForwardsAck(t)
		request := passOf(t, passDispatch(), event)
		answered := rig.start(t, request)
		testwait.Receive(t, "the forward that is stored", stored)
		rig.holdDrains(t)
		if _, err := keepRoleMessage(*rig.deps.delivery, passRole, older, bus.Keep{}); err != nil {
			t.Fatalf("keep the older event: %v", err)
		}
		release()
		rig.awaitDrains(t, "the send to have started the lane's drain", 1)
		rig.goesSilent()
		testwait.Quiet(t, "the send's answer", answered, 3*publishRetryPause, "the holder may have the event, so nothing takes its place")
		rig.sends.Advance(publishDeliveryWindow)
		rig.requireMaybeStored(t, "the send", request, receivePassed(t, "the send", answered), outcomeBusUnavailable, sendDeliveryFailed)
		requireInOrder(t, "the holder", rig.forwards(t, passHolder), event)
		requireInOrder(t, "the lane", rig.keptCopies(t, passRole), older)
	})
	t.Run("a forward that the stream holds already and nobody can read", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.claimed(t, passHolder, passRole, "INFRA")
		delivery := *rig.deps.delivery
		delivery.forwardRole = func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep) (func() (bus.StoredAck, error), error) {
			return func() (bus.StoredAck, error) { return bus.StoredAck{Duplicate: true, Sequence: 1 << 40}, nil }, nil
		}
		rig.deps.delivery = &delivery
		request := passOf(t, passSession(passSender, "INFRA"), words("held already"))
		rig.requireMaybeStored(t, "the send", request, rig.send(t, request), outcomeStoredCopyUnreadable, sendFailed)
	})
	t.Run("a forward, and another sender's message is kept for the role under the id", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		key := "shared-" + id.New()
		rig.send(t, passOf(t, passSession(passOther, "INFRA"), passEnvelope(passRole, "agent", passOther, key, "the first sender's words"))).
			require(t, "the first sender's send", http.StatusAccepted)
		rig.logsRead = rig.harness.logs.Len()
		rig.holdDrains(t)
		rig.claimed(t, passHolder, passRole, "INFRA")
		stored, release := rig.loseAForwardsAck(t)
		request := passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, key, "the second sender's words"))
		answered := rig.start(t, request)
		testwait.Receive(t, "the forward that is stored", stored)
		rig.released(t, passHolder, passRole)
		release()
		rig.requireMaybeStored(t, "the send", request, receivePassed(t, "the send", answered), outcomeBusUnavailable, sendDeliveryFailed)
		if held := rig.one(t, contracts.LegacyAgentSubject(passHolder)); held.PayloadSummary != "the second sender's words" {
			t.Fatalf("%s holds %q, want the send that was answered maybe_stored", passHolder, held.PayloadSummary)
		}
		takenFromTheHoldersMail := func(item contracts.Envelope) bool {
			return strings.HasPrefix(item.DedupeKey, contracts.TakeoverKeyPrefix)
		}
		if sent := slices.DeleteFunc(rig.copies(t, bus.KeptRoleSubject(passRole)), takenFromTheHoldersMail); len(sent) != 1 || sent[0].PayloadSummary != "the first sender's words" {
			t.Fatalf("the sends kept %+v, want the first sender's message alone", sent)
		}
	})
	t.Run("a forward, and the role's daemon has another sender's message under the id", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		const agent, next = "ses_pass_stopped_agent", "ses_pass_next"
		rig.legionAnswers(t, "infra", "INFRA-9", "reviewer", passRole, agent)
		key := "shared-" + id.New()
		rig.send(t, passOf(t, passSession(passOther, "INFRA"), passEnvelope(passRole, "agent", passOther, key, "the first sender's words"))).
			require(t, "the first sender's send", http.StatusOK)
		rig.logsRead = rig.harness.logs.Len()
		rig.claimed(t, next, passRole, "INFRA")
		stored, release := rig.loseAForwardsAck(t)
		request := passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, key, "the second sender's words"))
		answered := rig.start(t, request)
		testwait.Receive(t, "the forward that is stored", stored)
		rig.released(t, next, passRole)
		release()
		rig.requireMaybeStored(t, "the send", request, receivePassed(t, "the send", answered), outcomeBusUnavailable, sendDeliveryFailed)
		if held := rig.one(t, contracts.LegacyAgentSubject(next)); held.PayloadSummary != "the second sender's words" {
			t.Fatalf("%s holds %q, want the send that was answered maybe_stored", next, held.PayloadSummary)
		}
	})
	t.Run("a keep that the stream holds already and nobody can read", func(t *testing.T) {
		t.Parallel()
		reads := bustest.StartUnreadableReads(t, testnats.URL(t))
		rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{url: reads.URL()})
		request := passOf(t, passSession(passSender, "INFRA"), words("kept already"))
		rig.send(t, request).require(t, "the first send", http.StatusAccepted)
		rig.logsRead = rig.harness.logs.Len()
		rig.failRead(t, reads, bustest.SequenceRead, bus.KeptRoleSubject(passRole))
		rig.requireMaybeStored(t, "the same send again", request, rig.send(t, request), outcomeStoredCopyUnreadable, sendFailed)
		requireRefusedRead(t, reads)
		reads.Heal()
		rig.one(t, bus.KeptRoleSubject(passRole))
	})
	t.Run("a hand-off to the role's daemon that the stream holds already and nobody can read", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.legionAnswers(t, "infra", "INFRA-9", "reviewer", passRole, "ses_pass_stopped_agent")
		rig.deps.handoff.retain = func(context.Context, string, []byte, string) (bus.StoredAck, error) {
			return bus.StoredAck{Duplicate: true, Sequence: 1 << 40}, nil
		}
		request := passOf(t, passSession(passSender, "INFRA"), words("handed off already"))
		rig.requireMaybeStored(t, "the send", request, rig.send(t, request), outcomeStoredCopyUnreadable, sendFailed)
	})
	t.Run("control: a keep that went nowhere", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.keepAnswers(func() (bus.StoredAck, error) { return bus.StoredAck{}, natsgo.ErrNoResponders })
		request := passOf(t, passSession(passSender, "INFRA"), words("kept nowhere"))
		if answer := rig.send(t, request).require(t, "the send", http.StatusNotFound); answer.refusal.Reason != roles.Unclaimed || answer.refusal.Code != "" {
			t.Fatalf("the send answered %s, want a refusal that says unclaimed", answer.body)
		}
	})
}

func TestDispatchTriesAgainAfterAKeepThatStoredNothing(t *testing.T) {
	t.Parallel()
	for kept, item := range map[string]contracts.Envelope{"an event": passEvent(passRole), "a comment": passPost(passRole)} {
		for fault, err := range map[string]error{
			"refused":      fmt.Errorf("%w: %w", bus.ErrStreamFull, &natsgo.APIError{Code: http.StatusServiceUnavailable, ErrorCode: 10077, Description: "maximum messages exceeded"}),
			"not answered": natsgo.ErrNoResponders,
		} {
			t.Run(kept+" whose keep is "+fault, func(t *testing.T) {
				t.Parallel()
				rig := newPassRig(t)
				answering := rig.deps.delivery
				rig.keepAnswers(func() (bus.StoredAck, error) { return bus.StoredAck{}, err })
				request := passOf(t, passDispatch(), item)
				if answer := rig.send(t, request).require(t, "the send", http.StatusServiceUnavailable); answer.refusal.Code == listenerwire.CodeMaybeStored {
					t.Fatalf("the send answered %s, want a 503 that does not say that the message may be stored", answer.body)
				}
				rig.deps.delivery = answering
				rig.send(t, request).require(t, "the same send again", http.StatusAccepted)
				rig.one(t, bus.KeptRoleSubject(passRole))
			})
		}
	}
}

func TestASessionsHandOverIsReadByItsExactlyNamedMembers(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	request := passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "exact-"+id.New(), "an agent's words"))
	request.Envelope = append(bytes.TrimSuffix(request.Envelope, []byte("}")), `,"Source":"human","PAYLOAD_SUMMARY":"a person's words"}`...)
	rig.send(t, request).require(t, "the send", http.StatusAccepted)
	if stored := rig.one(t, bus.KeptRoleSubject(passRole)); stored.Source != "agent" || stored.PayloadSummary != "an agent's words" {
		t.Fatalf("the stream holds source %q and summary %q, want the ones under the exact names", stored.Source, stored.PayloadSummary)
	}
}

func TestTheStoredCopyOfAHandOverNamesItsRolesTopicAsItsOrigin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		caller native.VerifiedDelegatedCaller
		item   contracts.Envelope
	}{
		{"a session's message", passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "origin-"+id.New(), "from a session")},
		{"Dispatch's post", passDispatch(), passPost(passRole)},
		{"Dispatch's event", passDispatch(), passEvent(passRole)},
	} {
		for _, held := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, held %t", row.name, held), func(t *testing.T) {
				t.Parallel()
				rig := newPassRig(t)
				subject, status := bus.KeptRoleSubject(passRole), http.StatusAccepted
				if held {
					subject, status = contracts.LegacyAgentSubject(passHolder), http.StatusOK
					rig.claimed(t, passHolder, passRole, "INFRA")
				}
				rig.send(t, passOf(t, row.caller, row.item)).require(t, "the hand-over", status)
				stored, err := readStored(testwait.Context(t), rig.harness.client, subject)
				if err != nil || len(stored) != 1 {
					t.Fatalf("%s holds %d copies (%v), want 1", subject, len(stored), err)
				}
				if origin := stored[0].Keep.Origin; origin != row.item.Topic {
					t.Fatalf("the copy on %s names the origin %q, want %q", subject, origin, row.item.Topic)
				}
			})
		}
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAHandOverIsCountedOnItsOwnPathUnderItsCaller(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "role-pass-callers", time.Hour)
	rig := newPassRig(t)
	roleSends := func(t *testing.T, request native.RolePassRequest, status int) []string {
		t.Helper()
		before := len(lines.Entries(t))
		rig.send(t, request).require(t, "the hand-over", status)
		var sent []string
		for _, entry := range lines.Entries(t)[before:] {
			if entry["event"] == "envoy.role_send" {
				sent = append(sent, fmt.Sprint(entry["path"], " ", entry["role"], " ", entry["caller_class"], " ", entry["caller"]))
			}
		}
		return sent
	}
	for _, row := range []struct {
		name         string
		caller       native.VerifiedDelegatedCaller
		item         contracts.Envelope
		status       int
		class, named string
	}{
		{"a session", passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "counted-"+id.New(), "from a session"), http.StatusAccepted, "session", passSender},
		{"the daemon", passDaemon("INFRA"), passEnvelope(passRole, "agent", "", "counted-"+id.New(), "from the daemon"), http.StatusNotFound, "daemon", ciphertoken.LegionDaemonSessionPrefix + "INFRA"},
		{"a post of Dispatch's", passDispatch(), passPost(passRole), http.StatusAccepted, "dispatch", "dispatch"},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := "role_service " + passRole + " " + row.class + " " + row.named
			if sent := roleSends(t, passOf(t, row.caller, row.item), row.status); !slices.Equal(sent, []string{want}) {
				t.Fatalf("the hand-over wrote the role sends %q, want %q", sent, want)
			}
		})
	}

	const dispatchs = "role_service " + passRole + " dispatch dispatch"
	altered := func(caller native.VerifiedDelegatedCaller, item contracts.Envelope, publicationID string) native.RolePassRequest {
		request := passOf(t, caller, item)
		request.PublicationID = publicationID
		return request
	}
	post, event, words, elsewhere := passPost(passRole), passEvent(passRole), passEvent(passRole), passEvent(passRole)
	words.SourceEventID, elsewhere.Topic = "an event", contracts.LegacyAgentSubject(passHolder)
	for _, row := range []struct {
		name    string
		request native.RolePassRequest
		status  int
		want    []string
	}{
		{"an event, which Dispatch's outbox counts", passOf(t, passDispatch(), event), http.StatusAccepted, nil},
		{"that event under a wrong id", altered(passDispatch(), event, "another-id"), http.StatusBadRequest, nil},
		{"a post that Dispatch keeps again", altered(passDispatch(), post, bus.KeptAttemptMsgID(post.DedupeKey, passRole, 2)), http.StatusAccepted, nil},
		{"a post under a wrong id", altered(passDispatch(), post, "another-id"), http.StatusBadRequest, []string{dispatchs}},
		{"an event that no outbox sends", passOf(t, passDispatch(), words), http.StatusBadRequest, []string{dispatchs}},
		{"that event under the id of a later attempt", altered(passDispatch(), words, bus.KeptAttemptMsgID(words.DedupeKey, passRole, 2)), http.StatusBadRequest, []string{dispatchs}},
		{"a session's message under a wrong id", altered(passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "refused-"+id.New(), "refused"), "another-id"),
			http.StatusBadRequest, []string{"role_service " + passRole + " session " + passSender}},
		{"a message to no role", passOf(t, passDispatch(), elsewhere), http.StatusBadRequest, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			if sent := roleSends(t, row.request, row.status); !slices.Equal(sent, row.want) {
				t.Fatalf("the hand-over wrote the role sends %q, want %q", sent, row.want)
			}
		})
	}
}
