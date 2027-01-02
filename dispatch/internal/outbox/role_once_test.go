package outbox

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/rolesend"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TestARoleMessageArrivesOnce runs Dispatch's outbox and relay against the built auth service, role
// service and listener on a real stream. Each row reads what a session was shown and what the stream
// holds: Dispatch's own records cannot show a message that arrived twice. Each event's write records its
// recipients.
func TestARoleMessageArrivesOnce(t *testing.T) {
	t.Parallel()
	if encoded := os.Getenv(onceKillCopyEnv); encoded != "" {
		sendUntilKilled(t, encoded)
		return
	}
	startOncePrograms(t).requireEachMessageOnce(t)
}

// TestALookedUpRoleMessageArrivesOnce runs the rows of TestARoleMessageArrivesOnce with each event's
// recipients left to the outbox. It is a test of its own so that each of the two has a whole target's time.
func TestALookedUpRoleMessageArrivesOnce(t *testing.T) {
	t.Parallel()
	p := startOncePrograms(t)
	p.recipientsByLookup = true
	p.requireEachMessageOnce(t)
}

func (p *oncePrograms) requireEachMessageOnce(t *testing.T) {
	t.Run("answer-lost", p.answerLost)
	t.Run("answer-lost-and-the-holder-gone", p.answerLostAndHolderGone)
	t.Run("answer-lost-and-the-role-given-up", p.answerLostAndRoleGivenUp)
	t.Run("older-build", p.olderBuild)
	t.Run("two-ways", p.twoWays)
	t.Run("kept-again", p.keptAgain)
	t.Run("retry", p.retry)
	t.Run("turn", p.turn)
	t.Run("too-large", p.tooLarge)
}

func commentIDIn(t *testing.T, item contracts.Envelope) string {
	t.Helper()
	type shownEvent struct {
		Type    string `json:"type"`
		Payload struct {
			ID string `json:"id"`
		} `json:"payload"`
	}
	var frame struct {
		shownEvent
		Event shownEvent `json:"event"`
	}
	noError(t, "decode the payload "+item.Payload, json.Unmarshal([]byte(item.Payload), &frame))
	for _, event := range []shownEvent{frame.shownEvent, frame.Event} {
		if event.Type == "comment.created" {
			return event.Payload.ID
		}
	}
	return ""
}

func eventName(id string) string { return "event " + id }

func contentsOf(t *testing.T, items []contracts.Envelope) []string {
	t.Helper()
	names := make([]string, 0, len(items))
	for _, item := range items {
		name := commentIDIn(t, item)
		if name == "" {
			name = eventName(item.SourceEventID)
		}
		names = append(names, name)
	}
	return names
}

func timesShown(names []string, name string) int {
	return len(slices.DeleteFunc(slices.Clone(names), func(shown string) bool { return shown != name }))
}

func requireShownOnce(t *testing.T, items []contracts.Envelope, wanted ...string) {
	t.Helper()
	names := contentsOf(t, items)
	for _, name := range wanted {
		if times := timesShown(names, name); times != 1 {
			t.Errorf("the session was shown %s %d times, want once; all that it was shown: %q", name, times, names)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

func (p *oncePrograms) requireKept(t *testing.T, role string, wanted ...string) []envoybustest.StoredMessage {
	t.Helper()
	kept := keptLane(t, p.stream, role)
	items := make([]contracts.Envelope, 0, len(kept))
	for _, held := range kept {
		items = append(items, envelopeOf(t, held))
	}
	names := contentsOf(t, items)
	slices.Sort(names)
	slices.Sort(wanted)
	if !slices.Equal(names, wanted) {
		t.Fatalf("the stream keeps %q for %s, want %q", names, role, wanted)
	}
	return kept
}

func (p *oncePrograms) logHeld(t *testing.T, role string, s *onceSession) {
	t.Helper()
	for _, held := range append(keptLane(t, p.stream, role), storedOn(t, p.stream, contracts.LegacyAgentSubject(s.id))...) {
		t.Logf("the stream holds at %d on %s: %s", held.Sequence, held.Subject, held.MsgID)
	}
}

func (p *oncePrograms) answerLost(t *testing.T) {
	d := p.openDatabase(t)
	for _, row := range []struct {
		name   string
		killed bool
		early  bool
	}{
		{"lost-and-the-role-taken-before-the-second-send", false, true},
		{"lost-and-the-role-taken-after-the-second-send", false, false},
		{"killed-and-the-role-taken-before-the-second-send", true, true},
		{"killed-and-the-role-taken-after-the-second-send", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue, routed := d.issue(t), d.issue(t)
			d.route(t, routed, issue.role)
			target := "role:" + issue.role
			dispatch := startDispatch(t, d, true)
			comment, event := dispatch.comment(t, issue, target), dispatch.event(t, routed)
			shows := []string{comment, eventName(fmt.Sprint(event.ID))}
			ids := []string{"dispatch-" + fmt.Sprint(event.ID), "publish." + comment + ":" + target + ":steer"}
			if row.killed {
				sent := killAfterTheAnswers(t, d)
				slices.Sort(sent)
				if !slices.Equal(sent, ids) {
					t.Fatalf("the killed Dispatch had sent %q, want %q", sent, ids)
				}
				dispatch = startDispatch(t, d, true)
			} else {
				dispatch.passLosing(t)
				for _, id := range ids {
					if given := dispatch.service.answers(id); len(given) != 1 || given[0].Outcome != native.RoleSendOutcomeStored {
						t.Fatalf("the role service answered the first send of %s with %+v, want stored", id, given)
					}
				}
			}
			p.requireKept(t, issue.role, slices.Clone(shows)...)
			d.requireDelivery(t, comment, target, model.DeliveryStatePending)
			d.requireOwed(t, event)

			session := p.newSession(t)
			if row.early {
				p.takeRole(t, session, issue.role)
			}
			before := map[string]int{}
			for _, id := range ids {
				before[id] = len(dispatch.service.answers(id))
			}
			dispatch.pass(t)
			for _, id := range ids {
				if given := dispatch.service.answers(id); len(given) != before[id]+1 {
					t.Fatalf("the role service answered %s with %+v, want one answer to its second send", id, given)
				}
			}
			if !row.early {
				p.takeRole(t, session, issue.role)
			}

			p.logHeld(t, issue.role, session)
			requireShownOnce(t, p.shown(t, session), shows...)
			if delivery := d.delivery(t, comment, target); !model.DeliveryTaken(delivery.state) {
				t.Fatalf("the comment's delivery reads %+v after the second send, want it taken", delivery)
			}
			if publishedAt(t, d.store, event.ID) == nil {
				t.Fatalf("event %d is still owed after the second send", event.ID)
			}
		})
	}
}

func (p *oncePrograms) answerLostAndHolderGone(t *testing.T) {
	d := p.openDatabase(t)
	issue, routed := d.issue(t), d.issue(t)
	d.route(t, routed, issue.role)
	target := "role:" + issue.role
	holder := p.newSession(t)
	p.takeRole(t, holder, issue.role)
	dispatch := startDispatch(t, d, true)
	comment, event := dispatch.comment(t, issue, target), dispatch.event(t, routed)
	name := eventName(fmt.Sprint(event.ID))
	dispatch.passLosing(t)
	requireShownOnce(t, p.shown(t, holder), comment, name)
	d.requireDelivery(t, comment, target, model.DeliveryStatePending)
	d.requireOwed(t, event)

	p.leave(t, holder)
	dispatch.pass(t)
	d.requireDelivery(t, comment, target, model.DeliveryStateQueued)
	for lane := p.requireKept(t, issue.role, comment, name); len(lane) != 0; {
		p.expire(t, issue.role, lane[0])
		dispatch.pass(t)
		dispatch.pass(t)
		all := keptLane(t, p.stream, issue.role)
		lane = slices.DeleteFunc(all, func(held envoybustest.StoredMessage) bool { return held.Sequence <= lane[0].Sequence })
	}

	for _, row := range []struct{ what, issue string }{{"the comment", issue.key}, {"the event", routed.key}} {
		told := undeliveredRecords(t, d.store, row.issue)
		if len(told) != 1 || !strings.HasPrefix(told[0].body, "Dispatch does not know whether ") {
			t.Errorf("%s was shown to a session and then expired; its issue got the comments %+v, want one that does not know whether it arrived", row.what, told)
		}
	}
	if delivery := d.requireDelivery(t, comment, target, model.DeliveryStateFailed); delivery.error != rolesend.UnconfirmedCause {
		t.Errorf("the comment's delivery reads %q, want %q", delivery.error, rolesend.UnconfirmedCause)
	}
}

// answerLostAndRoleGivenUp: a session has read a mention whose answer was lost, and its role is another's, or
// nobody's, before the second send. The mention's delivery then does not name the session, which gets the comment
// once more for another reason. It sees that copy only where the mention is then kept: a copy under the key of a
// mention that can still come could take the mention from the session that it comes to.
func (p *oncePrograms) answerLostAndRoleGivenUp(t *testing.T) {
	d := p.openDatabase(t)
	dispatch := startDispatch(t, d, true)
	for _, row := range []struct {
		name           string
		free, claimant bool
	}{
		{"the-reader-holds-the-issues-role-and-another-session-the-mentioned-one", false, false},
		{"the-reader-holds-the-issues-role-and-nobody-the-mentioned-one", true, false},
		{"the-reader-works-on-the-issue-and-another-session-holds-the-mentioned-role", false, true},
		{"the-reader-works-on-the-issue-and-nobody-holds-the-mentioned-role", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue, reader, next := d.issue(t), p.newSession(t), p.newSession(t)
			target := "role:" + issue.role
			p.takeRole(t, reader, issue.role)
			if row.claimant {
				d.exec(t, `update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $1::text), claimed_at = now() where key = $2`, reader.id, issue.key)
			} else {
				d.route(t, issue, issue.other)
				p.takeRole(t, reader, issue.other)
			}
			comment := dispatch.comment(t, issue, target)
			dispatch.passLosing(t)
			requireShownOnce(t, p.shown(t, reader), comment)
			d.requireDelivery(t, comment, target, model.DeliveryStatePending)

			p.takeRole(t, next, issue.role)
			state := model.DeliveryStateSent
			if row.free {
				p.leave(t, next)
				state = model.DeliveryStateQueued
			}
			dispatch.pass(t)
			dispatch.pass(t)
			if delivery := d.requireDelivery(t, comment, target, state); delivery.session == reader.id {
				t.Fatalf("the mention's delivery reads %+v, want it to name the reader no more", delivery)
			}
			p.logHeld(t, issue.other, reader)
			again := p.shown(t, reader)
			if row.free {
				requireShownOnce(t, again, comment)
				return
			}
			if names := contentsOf(t, again); len(names) != 0 {
				t.Errorf("the reader was shown %q again", names)
			}
			requireShownOnce(t, p.shown(t, next), comment)
		})
	}

	t.Run("a-session-that-never-had-the-mention-holds-the-issues-role", func(t *testing.T) {
		issue, reader, holder := d.issue(t), p.newSession(t), p.newSession(t)
		d.route(t, issue, issue.other)
		p.takeRole(t, reader, issue.role)
		p.takeRole(t, holder, issue.other)
		comment := dispatch.comment(t, issue, "role:"+issue.role)
		dispatch.passLosing(t)
		dispatch.pass(t)
		dispatch.pass(t)
		d.requireDelivery(t, comment, "role:"+issue.role, model.DeliveryStateSent)
		p.logHeld(t, issue.other, holder)
		requireShownOnce(t, p.shown(t, reader), comment)
		copies := p.shown(t, holder)
		requireShownOnce(t, copies, comment)
		if strings.Contains(copies[0].DedupeKey, comment) {
			t.Errorf("the copy for the issue's role goes under the mention's key %q, so its session could not take the mention later", copies[0].DedupeKey)
		}
	})
}

func (p *oncePrograms) olderBuild(t *testing.T) {
	d := p.openDatabase(t)
	issue, routed := d.issue(t), d.issue(t)
	d.route(t, routed, issue.role)
	target := "role:" + issue.role
	dispatch := startDispatch(t, d, true)
	comment, sent, unsent := dispatch.comment(t, issue, target), dispatch.event(t, routed), dispatch.event(t, routed)

	frame := fmt.Sprintf(`{"event":{"issue_key":%q,"artifact_id":null,"project":"TT","type":"comment.created","payload":{"id":%q,"body":"Work for the role."}},"delivery":{"attempt":1,"comment_id":%q,"mode":"steer","target":%q}}`,
		issue.key, comment, comment, target)
	var stored struct {
		EventID string `json:"event_id"`
	}
	noError(t, "decode the listener's answer to main's comment", json.Unmarshal(p.post(t, nil, "/v1/messages/publish", map[string]any{
		"source": "dispatch", "message": "Work for the role.", "payload": frame, "idempotency_key": comment + ":" + target + ":steer",
		"topic": "notifications.role." + issue.role, "keep": true, "dispatch_post": map[string]any{"kind": "comment", "id": comment},
	}), &stored))
	lane := "notifications.envoy.kept.role." + issue.role
	payload := fmt.Sprintf(`{"id":%d,"issue_key":%q,"artifact_id":null,"project":"TT","seq":%d,"type":"child.status","actor":{"kind":"user","id":"alice"},"notify":true,"created_at":%q,"payload":{"child_key":"KID-7","from":"todo","to":"done"},"quiet":false}`,
		sent.ID, routed.key, sent.Seq, sent.CreatedAt.Format(time.RFC3339Nano))
	p.store(t, lane, fmt.Sprintf("dispatch-%d:%s", sent.ID, lane), fmt.Sprintf(
		`{"event_id":"dispatch-%[1]d","source":"dispatch","source_event_id":"%[1]d","topic":"notifications.role.%[2]s","dedupe_key":"dispatch-%[1]d","issued_at":%[3]d,"payload_summary":"%[4]s child status","payload":%[5]q,"trace_id":"dispatch-%[1]d"}`,
		sent.ID, issue.role, sent.CreatedAt.UnixMilli(), routed.key, payload))

	dispatch.pass(t)
	dispatch.pass(t)

	sentName, unsentName := eventName(fmt.Sprint(sent.ID)), eventName(fmt.Sprint(unsent.ID))
	kept := p.requireKept(t, issue.role, comment, sentName, unsentName)
	if delivery := d.requireDelivery(t, comment, target, model.DeliveryStateQueued); delivery.envelope != stored.EventID {
		t.Errorf("the comment's delivery records event id %q, want %q, that of the message that main stored", delivery.envelope, stored.EventID)
	}
	p.expire(t, issue.role, kept[0])
	dispatch.pass(t)
	if delivery := d.requireDelivery(t, comment, target, model.DeliveryStateFailed); delivery.envelope != "" {
		t.Errorf("the comment's delivery records event id %q after its message expired, want none", delivery.envelope)
	}

	session := p.newSession(t)
	p.takeRole(t, session, issue.role)
	p.logHeld(t, issue.role, session)
	requireShownOnce(t, p.shown(t, session), sentName, unsentName)
}

func (p *oncePrograms) twoWays(t *testing.T) {
	d := p.openDatabase(t)
	dispatch := startDispatch(t, d, true)
	const before, onItsWay, after = "the-routed-role-held-before", "the-routed-role-taken-on-its-way", "the-routed-role-taken-after"
	for _, mention := range []string{"by-id", "by-role"} {
		for _, taken := range []string{before, onItsWay, after} {
			for _, end := range []string{"arrived", "arrived-and-failed"} {
				t.Run(mention+"/"+taken+"/"+end, func(t *testing.T) {
					issue, session := d.issue(t), p.newSession(t)
					d.route(t, issue, issue.other)
					p.takeRole(t, session, issue.role)
					target := map[string]string{"by-id": "session:" + session.id, "by-role": "role:" + issue.role}[mention]
					failed := end == "arrived-and-failed"
					if taken == before {
						p.takeRole(t, session, issue.other)
					}
					comment := dispatch.comment(t, issue, target)
					if failed || taken == onItsWay {
						dispatch.passLosing(t)
						d.requireDelivery(t, comment, target, model.DeliveryStatePending)
					}
					if taken == onItsWay {
						p.takeRole(t, session, issue.other)
					}
					if failed {
						d.age(t, comment)
					}
					dispatch.pass(t)
					dispatch.pass(t)
					if taken == after {
						p.takeRole(t, session, issue.other)
					}

					state := model.DeliveryStateSent
					if failed {
						state = model.DeliveryStateFailed
					}
					d.requireDelivery(t, comment, target, state)
					p.logHeld(t, issue.other, session)
					requireShownOnce(t, p.shown(t, session), comment)
				})
			}
		}
	}

	t.Run("only-the-answer-names-the-session", func(t *testing.T) {
		issue, session := d.issue(t), p.newSession(t)
		d.route(t, issue, issue.other)
		target := "role:" + issue.role
		comment := dispatch.comment(t, issue, target)
		dispatch.passWhile(t, issue.role, func() { p.takeRole(t, session, issue.role) })
		if delivery := d.requireDelivery(t, comment, target, model.DeliveryStateSent); delivery.session != session.id {
			t.Fatalf("the comment's delivery reads %+v, want it to name %s, as the answer does", delivery, session.id)
		}
		p.takeRole(t, session, issue.other)
		p.logHeld(t, issue.other, session)
		requireShownOnce(t, p.shown(t, session), comment)
	})

	t.Run("the-routed-role-taken-between-the-read-and-the-send", func(t *testing.T) {
		issue, session := d.issue(t), p.newSession(t)
		d.route(t, issue, issue.other)
		p.takeRole(t, session, issue.role)
		target := "role:" + issue.role
		comment := dispatch.comment(t, issue, target)
		dispatch.passWhile(t, issue.other, func() { p.takeRole(t, session, issue.other) })
		d.requireDelivery(t, comment, target, model.DeliveryStateSent)
		p.logHeld(t, issue.other, session)
		requireShownOnce(t, p.shown(t, session), comment)
		if told := undeliveredRecords(t, d.store, issue.key); len(told) != 0 {
			t.Fatalf("the issue got the undelivered comments %+v, want none", told)
		}
	})
}

func (p *oncePrograms) keptAgain(t *testing.T) {
	d := p.openDatabase(t)
	for _, row := range []struct {
		name string
		lost bool
	}{{"the-first-answer-arrives", false}, {"the-first-answer-is-lost", true}} {
		t.Run(row.name, func(t *testing.T) {
			issue := d.issue(t)
			d.route(t, issue, issue.role)
			dispatch := startDispatch(t, d, true)
			event := dispatch.event(t, issue)
			name := eventName(fmt.Sprint(event.ID))
			dispatch.pass(t)
			p.expire(t, issue.role, p.requireKept(t, issue.role, name)[0])

			p.withoutRoleService(t, func() {
				dispatch.pass(t)
				dispatch.pass(t)
				p.requireKept(t, issue.role, name)
			})

			if row.lost {
				dispatch.passLosing(t)
			}
			dispatch.pass(t)
			dispatch.pass(t)
			kept := p.requireKept(t, issue.role, name, name)
			if want := kept[0].MsgID + ":attempt:2"; kept[1].MsgID != want {
				t.Fatalf("the second keep has the id %q, want %q", kept[1].MsgID, want)
			}

			session := p.newSession(t)
			p.takeRole(t, session, issue.role)
			p.logHeld(t, issue.role, session)
			requireShownOnce(t, p.shown(t, session), name)
		})
	}
}

func (p *oncePrograms) tooLarge(t *testing.T) {
	d := p.openDatabase(t)
	dispatch := startDispatch(t, d, true)
	issue, session := d.issue(t), p.newSession(t)
	p.takeRole(t, session, issue.role)
	target := "role:" + issue.role
	replacement := strings.Repeat("&", 170_000)

	uploaded := dispatchAs(t, dispatch.handler, http.MethodPost, "/api/v1/issues/"+issue.key+"/artifacts",
		map[string]any{"name": "notes.md", "content": "The quick brown fox.\n"})
	var document struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	noError(t, "decode the uploaded document "+uploaded.Body.String(), json.Unmarshal(uploaded.Body.Bytes(), &document))
	comment := createdID(t, "the suggestion", dispatchAs(t, dispatch.handler, http.MethodPost, "/api/v1/issues/"+issue.key+"/comments",
		map[string]any{
			"body": "Say this instead.", "mentions": []map[string]any{{"target": target}},
			"anchor": map[string]any{"artifact": document.Artifact.ID, "quote": "quick"}, "suggestion": map[string]any{"replace_with": replacement},
		}))
	dispatch.pass(t)
	d.requireDelivery(t, comment, target, model.DeliveryStateSent)
	p.logHeld(t, issue.role, session)
	items := p.shown(t, session)
	requireShownOnce(t, items, comment)
	leftOut := `"left_out":"suggestion; read the comment whole with GET /api/v1/comments/` + comment + `"`
	for _, item := range items {
		if commentIDIn(t, item) == comment && (!strings.Contains(item.Payload, leftOut) || strings.Contains(item.Payload, `\u0026\u0026`)) {
			t.Errorf("the session was shown %.2000s, want the suggestion with its replacement left out and %s", item.Payload, leftOut)
		}
	}
}

func (p *oncePrograms) retry(t *testing.T) {
	d := p.openDatabase(t)
	issue := d.issue(t)
	target := "role:" + issue.role
	dispatch := startDispatch(t, d, true)

	expired := dispatch.comment(t, issue, target)
	dispatch.pass(t)
	p.expire(t, issue.role, p.requireKept(t, issue.role, expired)[0])
	dispatch.pass(t)
	d.requireDelivery(t, expired, target, model.DeliveryStateFailed)

	unanswered := dispatch.comment(t, issue, target)
	p.withoutRoleService(t, func() {
		dispatch.pass(t)
		d.requireDelivery(t, unanswered, target, model.DeliveryStatePending)
		d.age(t, unanswered)
		dispatch.pass(t)
		d.requireDelivery(t, unanswered, target, model.DeliveryStateFailed)
	})

	p.takeRole(t, p.newSession(t, "aside"), issue.role)
	refused := dispatch.comment(t, issue, target)
	dispatch.pass(t)
	d.requireDelivery(t, refused, target, model.DeliveryStateFailed)

	session := p.newSession(t)
	p.takeRole(t, session, issue.role)
	for _, comment := range []string{refused, expired, unanswered} {
		dispatch.retry(t, comment, target)
		dispatch.pass(t)
		d.requireDelivery(t, comment, target, model.DeliveryStateSent)
	}
	p.logHeld(t, issue.role, session)
	requireShownOnce(t, p.shown(t, session), refused, expired, unanswered)
}

func (p *oncePrograms) turn(t *testing.T) {
	d := p.openDatabase(t)
	for _, row := range []struct {
		name    string
		service bool
	}{{"from-listener-to-service", false}, {"from-service-to-listener", true}} {
		t.Run(row.name, func(t *testing.T) {
			issue, routed, held, late := d.issue(t), d.issue(t), d.issue(t), d.issue(t)
			d.route(t, routed, issue.role)
			holder := p.newSession(t)
			p.takeRole(t, holder, held.role)
			first := startDispatch(t, d, row.service)
			kept, event, toHolder := first.comment(t, issue, "role:"+issue.role), first.event(t, routed), first.comment(t, held, "role:"+held.role)
			name := eventName(fmt.Sprint(event.ID))
			first.losing.Store(true)
			first.pass(t)
			p.requireKept(t, issue.role, kept, name)

			waiting := first.comment(t, late, "role:"+late.role)
			unheard := func() {
				first.pass(t)
				p.requireKept(t, late.role)
				d.requireDelivery(t, kept, "role:"+issue.role, model.DeliveryStatePending)
				d.requireDelivery(t, toHolder, "role:"+held.role, model.DeliveryStatePending)
				d.requireDelivery(t, waiting, "role:"+late.role, model.DeliveryStatePending)
				d.requireOwed(t, event)
			}
			if row.service {
				p.withoutRoleService(t, unheard)
			} else {
				first.listener.down.Store(true)
				unheard()
			}

			second := startDispatch(t, d, !row.service)
			second.pass(t)
			second.pass(t)
			session := p.newSession(t)
			p.takeRole(t, session, issue.role)
			p.takeRole(t, session, late.role)
			p.logHeld(t, issue.role, session)
			requireShownOnce(t, p.shown(t, session), kept, name, waiting)

			p.logHeld(t, held.role, holder)
			names := contentsOf(t, p.shown(t, holder))
			if times := timesShown(names, toHolder); times != len(names) || times < 1 || times > 2 {
				t.Fatalf("the session that held its role was shown %q, want %s once or twice and nothing else", names, toHolder)
			}
		})
	}
}
