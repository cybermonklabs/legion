//go:build twobuild_release_one

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseOneKeySide is one build as a key row drives it: its name in a failure, its process, and
// the sender the listener stand-in records its sends under.
type releaseOneKeySide struct {
	name    string
	process *dispatchProcess
	sender  string
}

// releaseOneKeyRoll is a key row's roll: the base, which serves from before release 1's migration
// to the row's end, release 1 once the row starts it, and the one of them that holds the relay.
type releaseOneKeyRoll struct {
	*releaseOneRoll
	base, head, relay releaseOneKeySide
}

// startReleaseOneKeyRoll starts the base alone on a database release 1 has not migrated, holding
// the relay, and makes the row's issue through it.
func startReleaseOneKeyRoll(t *testing.T, prefix string) *releaseOneKeyRoll {
	t.Helper()
	roll := &releaseOneKeyRoll{releaseOneRoll: newReleaseOneRoll(t, false)}
	dispatchSlots.reserve(t, 2)
	roll.base = releaseOneKeySide{name: "the base", process: roll.startBase(t), sender: releaseOneBaseSender}
	awaitReleaseOnePublisher(t, roll.base.process, roll.base.name)
	roll.relay = roll.base
	roll.makeIssue(t, roll.base.process, prefix)
	return roll
}

// serveReleaseOne runs release 1's migration beside the base and starts release 1, which stands by
// for the relay.
func (r *releaseOneKeyRoll) serveReleaseOne(t *testing.T) {
	t.Helper()
	r.head = releaseOneKeySide{name: "release 1", process: r.startHead(t), sender: releaseOneHeadSender}
}

// handRelay moves the relay to a build while both serve: it ends the holder's hold and wakes the
// standby, as a holder that releases it does, until that build alone reports that it publishes. The
// hold's token ends with its holder's process id, so no poll ends the new holder's.
func (r *releaseOneKeyRoll) handRelay(t *testing.T, to releaseOneKeySide) {
	t.Helper()
	from := r.relay
	testwait.Until(t, from.name+" to hand the relay to "+to.name, func() (string, bool) {
		releaseOneExec(t, r.database, "end "+from.name+"'s hold of the relay", `
			with lapsed as (
				update duty_holds set expires_at = now()
				where name = 'dispatch-outbox' and token like '%/' || $1::text and expires_at > now()
				returning name)
			select pg_notify('dispatch_duty_holds', name) from lapsed`, strconv.Itoa(from.process.Cmd.Process.Pid))
		fromHolds, fromErr := releaseOnePublishing(from.process)
		toHolds, toErr := releaseOnePublishing(to.process)
		return fmt.Sprintf("%s publishes=%v (%v), %s publishes=%v (%v)", from.name, fromHolds, fromErr, to.name, toHolds, toErr),
			fromErr == nil && toErr == nil && toHolds && !fromHolds
	})
	r.relay = to
}

// comment writes alice's comment of body through by on owner ("issues/<key>" or
// "artifacts/<id>"), a reply to replyTo unless it is "", which mentions each of recipients, a
// session by its id or a role as "role:<name>", in mode, and answers its id.
func (r *releaseOneKeyRoll) comment(t *testing.T, by releaseOneKeySide, owner, body, mode, replyTo string, recipients ...string) string {
	t.Helper()
	input := map[string]any{"body": body}
	if replyTo != "" {
		input["reply_to"] = replyTo
	}
	if len(recipients) > 0 {
		mentions := make([]map[string]string, len(recipients))
		for index, recipient := range recipients {
			mentions[index] = map[string]string{"target": releaseOneKeyTarget(recipient)}
		}
		input["mentions"], input["delivery"] = mentions, mode
	}
	return releaseOneID(t, by.name+"'s comment on "+owner,
		releaseOneCall(t, by.process, http.MethodPost, "/api/v1/"+owner+"/comments", input, asReleaseOnePerson()), http.StatusCreated)
}

// releaseOneKeyTarget is the target a mention of recipient names: a session by its id, or a role.
func releaseOneKeyTarget(recipient string) string {
	if strings.HasPrefix(recipient, "role:") {
		return recipient
	}
	return "session:" + recipient
}

// addMention has alice edit post through by to text that also mentions session, which the edit adds
// in steer, and answers the event key of the edit and the time it gave the text.
func (r *releaseOneKeyRoll) addMention(t *testing.T, by releaseOneKeySide, post, session string) (event string, edited *time.Time) {
	t.Helper()
	requireReleaseOneStatus(t, by.name+"'s edit of "+post, releaseOneCall(t, by.process, http.MethodPatch, "/api/v1/comments/"+post,
		map[string]any{"body": "Edited, for [a session](dispatch://agent/" + session + ") too."}, asReleaseOnePerson()), http.StatusOK)
	releaseOneScan(t, r.database, "read when "+post+" was edited", `select edited_at from comments where id = $1::uuid`, []any{post}, &edited)
	return r.eventKey(t, "comment.edited", post), edited
}

// eventKey is the event key of post's newest event of a type, `dispatch-<event>`.
func (r *releaseOneKeyRoll) eventKey(t *testing.T, eventType, post string) string {
	t.Helper()
	var key string
	releaseOneScan(t, r.database, "read the "+eventType+" event of "+post,
		`select 'dispatch-' || max(id)::text from events where type = $1 and payload->>'id' = $2`, []any{eventType, post}, &key)
	return key
}

// sendsTo is every send of post to session the listener stand-in answered, in order.
func (r *releaseOneKeyRoll) sendsTo(post, session string) []releaseOneSend {
	var to []releaseOneSend
	for _, send := range r.listener.sendsOf(post, "") {
		if send.target == session {
			to = append(to, send)
		}
	}
	return to
}

// standing spells post's attempts on both sides and its intents, for a wait that gives up.
func (r *releaseOneKeyRoll) standing(t *testing.T, post string) string {
	t.Helper()
	return strings.Join(releaseOneStrings(t, r.database, "read the attempts and intents of "+post, `
		select 'comment attempt ' || target || '/' || attempt || ' ' || delivery || ' ' || state from comment_deliveries where comment_id = $1::uuid
		union all select 'message attempt ' || attempt || ' ' || delivery || ' ' || state from message_deliveries where message_id = $1::uuid
		union all select post_kind || ' intent ' || target || '/' || attempt || ' ' || delivery || ' ' || state || ' after ' || attempt_count || ' tries'
		from delivery_intents where post_id = $1::uuid
		order by 1`, post), "; ")
}

// awaitSettled waits until no attempt of post is pending on either side, so the next Retry of it
// opens an attempt of its own and supersedes none.
func (r *releaseOneKeyRoll) awaitSettled(t *testing.T, what, post string) {
	t.Helper()
	testwait.Until(t, what+": the attempts of "+post+" to settle", func() (string, bool) {
		pending := releaseOneCount(t, r.database, "count the pending attempts of "+post, `
			select (select count(*) from comment_deliveries where comment_id = $1::uuid and state = 'pending')
			     + (select count(*) from message_deliveries where message_id = $1::uuid and state = 'pending')`, post)
		return r.standing(t, post), pending == 0
	})
}

// refused has write write a post while the listener stand-in refuses every send, and answers the
// post's id once its attempt has settled failed with nothing stored.
func (r *releaseOneKeyRoll) refused(t *testing.T, what string, write func() string) string {
	t.Helper()
	stop := r.listener.refuseSends(func(string, string) bool { return true })
	post := write()
	r.awaitSettled(t, what+"'s refused attempt", post)
	stop()
	failed := releaseOneCount(t, r.database, "count the failed attempts of "+post, `
		select (select count(*) from comment_deliveries where comment_id = $1::uuid and state = 'failed')
		     + (select count(*) from message_deliveries where message_id = $1::uuid and state = 'failed')`, post)
	if sends := r.listener.sendsOf(post, ""); failed == 0 || len(sends) > 0 {
		t.Fatalf("%s's refused attempt left %d failed attempts and the sends %+v, want a failed one and no send: %s",
			what, failed, sends, r.standing(t, post))
	}
	return post
}

// releaseOneKeyed is what a send of a post to a session must hold: the key it goes under, its mode,
// the key of the event that first addressed the session, which marks it ("" where the send has no
// mark), when the text it carries was edited, and whether a person's Retry asked for it; whether
// the listener answers it as a repeat; and the key form the post reads once the send has settled
// ("none" for no form, "" where the row reads none, on a database release 1 has not migrated).
type releaseOneKeyed struct {
	key, mode, event string
	edited           *time.Time
	retry, duplicate bool
	form             string
}

// releaseOneTuple is the parts an id of a marked send encodes behind prefix, or "nothing" for no id.
func releaseOneTuple(id, prefix string) string {
	if id == "" {
		return "nothing"
	}
	encoded, prefixed := strings.CutPrefix(id, prefix)
	parts, err := base64.RawURLEncoding.DecodeString(encoded)
	if !prefixed || err != nil {
		return strconv.Quote(id)
	}
	return string(parts)
}

// releaseOneMarks spells the marks of a send for a comparison and its failure.
func releaseOneMarks(eventKey, eventID string, retry bool, retryKey string, retryNumber *int) string {
	number := "none"
	if retryNumber != nil {
		number = strconv.Itoa(*retryNumber)
	}
	return fmt.Sprintf("event_key %q, event_id of %s, retry %t, retry_key of %s, retry_number %s", eventKey, eventID, retry, retryKey, number)
}

// marks is the marks want gives the send of attempt of post to target. No Retry of a key row
// follows a session's own error or an edit since its mode was last sent, so none has a number.
func (want releaseOneKeyed) marks(t *testing.T, post, target string, attempt int) string {
	t.Helper()
	if want.event == "" {
		return releaseOneMarks("", "nothing", false, "nothing", nil)
	}
	version := model.DeliveryTextVersion(want.edited)
	retryKey := "nothing"
	if want.retry {
		retryKey = jsonBody(t, []any{want.event, target, want.mode, version, nil})
	}
	return releaseOneMarks(want.event, jsonBody(t, []any{post, target, attempt, want.mode, version}), want.retry, retryKey, nil)
}

// requireSend waits for the send of post to session after the first seen of them, and for its
// attempt to settle, and fails the test unless the build that holds the relay made it, once, and it
// holds what want says.
func (r *releaseOneKeyRoll) requireSend(t *testing.T, what, post, session string, seen, attempt int, want releaseOneKeyed) {
	t.Helper()
	var send releaseOneSend
	testwait.Until(t, what+": "+r.relay.name+" to send "+post+" to "+session, func() (string, bool) {
		sends := r.sendsTo(post, session)
		if len(sends) <= seen {
			return r.standing(t, post), false
		}
		send = sends[seen]
		return "", true
	})
	r.awaitSettled(t, what, post)
	if sends := r.sendsTo(post, session); len(sends) != seen+1 {
		t.Errorf("%s: the listener answered %d sends, want one: %+v", what, len(sends)-seen, sends[seen:])
	}
	if send.sender != r.relay.sender {
		t.Errorf("%s: the %s build sent it, want %s, which holds the relay", what, send.sender, r.relay.name)
	}
	if send.key != want.key {
		t.Errorf("%s: sent under %s, want %s", what, send.key, want.key)
	}
	var frame struct {
		Delivery contracts.DispatchCommentDelivery `json:"delivery"`
	}
	if err := json.Unmarshal(send.frame, &frame); err != nil {
		t.Fatalf("%s: decode the delivery part of its frame: %v: %s", what, err, send.frame)
	}
	sent := frame.Delivery
	if sent.Mode != want.mode {
		t.Errorf("%s: sent in %s, want %s", what, sent.Mode, want.mode)
	}
	marks := releaseOneMarks(sent.EventKey, releaseOneTuple(sent.EventID, contracts.DispatchCommentEventIDPrefix),
		sent.Retry, releaseOneTuple(sent.RetryKey, contracts.DispatchCommentRetryKeyPrefix), sent.RetryNumber)
	if wanted := want.marks(t, post, "session:"+session, attempt); marks != wanted {
		t.Errorf("%s: its delivery part holds\n\t%s\nwant\n\t%s", what, marks, wanted)
	}
	if send.duplicate != want.duplicate {
		t.Errorf("%s: the listener answered it duplicate=%t, want %t", what, send.duplicate, want.duplicate)
	}
	if want.form != "" {
		r.requireForm(t, what, post, want.form)
	}
}

// requireForm fails the test unless post stores the key form want ("none" for no form) and release
// 1's comment read gives the same one. The base's reads give no form: its sends show the one it reads.
func (r *releaseOneKeyRoll) requireForm(t *testing.T, what, post, want string) {
	t.Helper()
	var stored string
	releaseOneScan(t, r.database, "read the key form of "+post, `select coalesce(send_key_form, 'none') from comments where id = $1::uuid`, []any{post}, &stored)
	if stored != want {
		t.Errorf("%s: the post stores the key form %s, want %s", what, stored, want)
	}
	read, ok := releaseOneComment(t, r.head.process, post)["send_key_form"].(string)
	if !ok {
		read = "none"
	}
	if read != want {
		t.Errorf("%s: release 1 reads the key form %s, want %s", what, read, want)
	}
}

// requireFirst fails the test unless post's first send to session holds what want says.
func (r *releaseOneKeyRoll) requireFirst(t *testing.T, what, post, session string, want releaseOneKeyed) {
	t.Helper()
	r.requireSend(t, "the first send of "+what, post, session, 0, 1, want)
}

// retry has alice Retry post in mode through by's route, "comments", which names recipient's
// mention, or "messages", which names none, and answers the attempt its 201 names by the number of
// its own target: a message route's answer names it by its number across the post. ok is false, and
// the test has failed, where the Retry answered anything else.
func (r *releaseOneKeyRoll) retry(t *testing.T, by releaseOneKeySide, route, what, post, recipient, mode string) (attempt int, ok bool) {
	t.Helper()
	input := map[string]any{"delivery": mode}
	if route == "comments" {
		input["target"] = releaseOneKeyTarget(recipient)
	}
	answer := releaseOneCall(t, by.process, http.MethodPost, "/api/v1/"+route+"/"+post+"/deliveries", input, asReleaseOnePerson())
	if answer.status != http.StatusCreated {
		t.Errorf("%s through its %s route answered %s, want 201", what, route, answer)
		return 0, false
	}
	attempt = releaseOneAnsweredAttempt(t, answer)
	if route == "messages" && r.head.process != nil {
		attempt = releaseOneCount(t, r.database, "read the number at its target of attempt "+strconv.Itoa(attempt)+" of "+post,
			`select attempt from comment_deliveries where comment_id = $1::uuid and post_attempt = $2`, post, attempt)
	}
	return attempt, true
}

// requireRetry has alice Retry post's mention of session in want's mode through by's route (retry),
// and fails the test unless the Retry's one send holds what want says.
func (r *releaseOneKeyRoll) requireRetry(t *testing.T, by releaseOneKeySide, route, what, post, session string, want releaseOneKeyed) {
	t.Helper()
	what = by.name + "'s Retry of " + what + " in " + want.mode
	want.retry = true
	seen := len(r.sendsTo(post, session))
	if attempt, ok := r.retry(t, by, route, what, post, session, want.mode); ok {
		r.requireSend(t, what, post, session, seen, attempt, want)
	}
}

// ───── (37) the key forms read the same on both builds ──────────────────────

// TestTheKeyFormsReadTheSameOnBothBuilds: before release 1's migration the base writes to S a
// message M whose attempt stores no frame, a comment C0 that mentions S in btw, and three messages
// M3 that S receives, one of them left with no intent and one with an intent that names no event.
// After it the base writes a comment B, a message M2, a reply in M's moved thread and a comment W on
// a document, and release 1 a comment C, a direct post D, a reply R in M's moved thread, a post P
// through the issue's message route and a comment W of its own. Release 1, holding the relay, and
// then the base, holding it, Retry them. The listener stand-in is given each send under the key that
// the post's form gives, one for each mode for the message form and the mention's one key for the
// comment form and for no form, with the event that first addressed S as its mark, or none on a post
// written before the migration, a base message and a direct post; and the form of each post reads
// the same after each build's Retry.
//
// Production changes that fail it: a moved message's Retry or R given the comment form; the marks
// left off a new post that has the message form, off a comment on a document or off C's Retry, or
// decided by the message form alone; a Retry's event read from its own intent; a missing intent, or
// one that names no event, taken for a comment's event; a pre-change comment's Retry marked, or
// keyed by the Retry's mode; the column's default dropped, or left to a copied, a mirrored or a
// base-written reply; and a moved post left with no form.
func TestTheKeyFormsReadTheSameOnBothBuilds(t *testing.T) {
	t.Parallel()
	roll := startReleaseOneKeyRoll(t, "KFB")
	defer roll.logActions(t)
	s, added := releaseOneSessionID(), releaseOneSessionID()
	target, issue := "session:"+s, "issues/"+roll.issue
	mentionKey := func(post string) string { return post + ":" + target + ":btw" }

	base := roll.base
	m := roll.refused(t, "M", func() string {
		return releaseOneIssueMessage(t, base.process, roll.issue, "M, whose steer attempt stores no frame.", target, nil)
	})
	early := roll.comment(t, base, issue, "C0, a comment from before the migration.", "btw", "", s)
	roll.requireFirst(t, "C0", early, s, releaseOneKeyed{key: mentionKey(early), mode: "btw"})
	received := []struct{ what, lose, post string }{
		{what: "M3"},
		{what: "the M3 with no intent", lose: `delete from delivery_intents where post_id = $1::uuid`},
		{what: "the M3 whose intent names no event", lose: `update delivery_intents set event_id = null where post_id = $1::uuid`},
	}
	for index := range received {
		one := &received[index]
		one.post = releaseOneIssueMessage(t, base.process, roll.issue, "A message S received before the migration.", target, nil)
		roll.requireFirst(t, one.what, one.post, s, releaseOneKeyed{key: one.post + ":steer", mode: "steer"})
		if one.lose == "" {
			continue
		}
		if rows := releaseOneExec(t, roll.database, "lose what the intent of "+one.what+" names", one.lose, one.post); rows != 1 {
			t.Fatalf("%s had %d intents before the migration, want one", one.what, rows)
		}
	}
	roll.markPhase(t, "the base's writes before the migration")

	roll.serveReleaseOne(t)
	head := roll.head
	roll.requireForm(t, "M once release 1 moved it", m, model.SendKeyFormMessage)
	b := roll.comment(t, base, issue, "B, a base comment after the migration.", "btw", "", s)
	bEvent := roll.eventKey(t, "comment.created", b)
	roll.requireFirst(t, "B", b, s, releaseOneKeyed{key: mentionKey(b), mode: "btw", event: bEvent, form: model.SendKeyFormComment})
	m2 := releaseOneIssueMessage(t, base.process, roll.issue, "M2, a base message after the migration.", target, nil)
	roll.requireFirst(t, "M2", m2, s, releaseOneKeyed{key: m2 + ":steer", mode: "steer", form: model.SendKeyFormMessage})
	baseReply := roll.comment(t, base, issue, "The base's reply in M's moved thread.", "btw", m, s)
	roll.requireFirst(t, "the base's reply in a moved thread", baseReply, s, releaseOneKeyed{
		key: baseReply + ":btw", mode: "btw", event: roll.eventKey(t, "comment.created", baseReply), form: model.SendKeyFormMessage,
	})
	document := "artifacts/" + seedProjectDocument(t, base.process, "key-forms.md", "# Notes\n\nThe document both builds comment on.\n")
	baseW := roll.comment(t, base, document, "W, the base's comment on a document.", "btw", "", s)
	baseWEvent := roll.eventKey(t, "comment.created", baseW)
	roll.requireFirst(t, "the base's W", baseW, s, releaseOneKeyed{key: mentionKey(baseW), mode: "btw", event: baseWEvent, form: model.SendKeyFormComment})
	roll.markPhase(t, "the base's writes after the migration")

	roll.handRelay(t, head)
	c := roll.comment(t, head, issue, "C, release 1's comment.", "btw", "", s)
	cEvent := roll.eventKey(t, "comment.created", c)
	roll.requireFirst(t, "C", c, s, releaseOneKeyed{key: mentionKey(c), mode: "btw", event: cEvent, form: model.SendKeyFormComment})
	d := releaseOneDirectPost(t, head.process, s, "D, release 1's direct post.", "steer", nil)
	roll.requireFirst(t, "D", d, s, releaseOneKeyed{key: d + ":steer", mode: "steer", form: model.SendKeyFormMessage})
	r := roll.comment(t, head, issue, "R, release 1's reply in M's moved thread.", "btw", m, s)
	rEvent := roll.eventKey(t, "comment.created", r)
	roll.requireFirst(t, "R", r, s, releaseOneKeyed{key: r + ":btw", mode: "btw", event: rEvent, form: model.SendKeyFormMessage})
	p := releaseOneIssueMessage(t, head.process, roll.issue, "P, release 1's post through the message route.", target, nil)
	pEvent := roll.eventKey(t, "comment.created", p)
	roll.requireFirst(t, "P", p, s, releaseOneKeyed{key: p + ":steer", mode: "steer", event: pEvent, form: model.SendKeyFormMessage})
	headW := roll.comment(t, head, document, "W, release 1's comment on a document.", "btw", "", s)
	headWEvent := roll.eventKey(t, "comment.created", headW)
	roll.requireFirst(t, "release 1's W", headW, s, releaseOneKeyed{key: mentionKey(headW), mode: "btw", event: headWEvent, form: model.SendKeyFormComment})
	roll.markPhase(t, "release 1's writes")

	roll.requireRetry(t, head, "comments", "M", m, s, releaseOneKeyed{key: m + ":steer", mode: "steer", form: model.SendKeyFormMessage})
	roll.requireRetry(t, head, "comments", "M", m, s, releaseOneKeyed{key: m + ":aside", mode: "aside", form: model.SendKeyFormMessage})
	for _, one := range received {
		roll.requireRetry(t, head, "comments", one.what, one.post, s, releaseOneKeyed{key: one.post + ":steer", mode: "steer", duplicate: true, form: model.SendKeyFormMessage})
	}
	roll.requireRetry(t, head, "comments", "C", c, s, releaseOneKeyed{key: mentionKey(c), mode: "steer", event: cEvent, form: model.SendKeyFormComment})
	editEvent, edited := roll.addMention(t, head, c, added)
	roll.requireFirst(t, "C to the session an edit added", c, added, releaseOneKeyed{
		key: c + ":session:" + added + ":steer", mode: "steer", event: editEvent, edited: edited, form: model.SendKeyFormComment,
	})
	roll.requireRetry(t, head, "comments", "C to the session an edit added", c, added, releaseOneKeyed{
		key: c + ":session:" + added + ":steer", mode: "btw", event: editEvent, edited: edited, form: model.SendKeyFormComment,
	})
	roll.requireRetry(t, head, "comments", "D", d, s, releaseOneKeyed{key: d + ":btw", mode: "btw", form: model.SendKeyFormMessage})
	roll.requireRetry(t, head, "comments", "R", r, s, releaseOneKeyed{key: r + ":aside", mode: "aside", event: rEvent, form: model.SendKeyFormMessage})
	roll.requireRetry(t, head, "comments", "C0", early, s, releaseOneKeyed{key: mentionKey(early), mode: "steer", duplicate: true, form: "none"})
	roll.requireRetry(t, head, "comments", "B", b, s, releaseOneKeyed{key: mentionKey(b), mode: "steer", event: bEvent, form: model.SendKeyFormComment})
	roll.requireRetry(t, head, "comments", "M2", m2, s, releaseOneKeyed{key: m2 + ":steer", mode: "steer", duplicate: true, form: model.SendKeyFormMessage})
	roll.requireRetry(t, head, "messages", "P", p, s, releaseOneKeyed{key: p + ":aside", mode: "aside", event: pEvent, form: model.SendKeyFormMessage})
	roll.requireRetry(t, head, "comments", "its W", headW, s, releaseOneKeyed{key: mentionKey(headW), mode: "steer", event: headWEvent, form: model.SendKeyFormComment})
	roll.markPhase(t, "release 1's Retries")

	roll.handRelay(t, base)
	roll.requireRetry(t, base, "messages", "M", m, s, releaseOneKeyed{key: m + ":steer", mode: "steer", duplicate: true, form: model.SendKeyFormMessage})
	roll.requireRetry(t, base, "messages", "M", m, s, releaseOneKeyed{key: m + ":aside", mode: "aside", duplicate: true, form: model.SendKeyFormMessage})
	for _, one := range received {
		roll.requireRetry(t, base, "messages", one.what, one.post, s, releaseOneKeyed{key: one.post + ":steer", mode: "steer", duplicate: true, form: model.SendKeyFormMessage})
	}
	roll.requireRetry(t, base, "messages", "M2", m2, s, releaseOneKeyed{key: m2 + ":steer", mode: "steer", duplicate: true, form: model.SendKeyFormMessage})
	roll.requireRetry(t, base, "comments", "C0", early, s, releaseOneKeyed{key: mentionKey(early), mode: "steer", duplicate: true, form: "none"})
	roll.requireRetry(t, base, "comments", "its W", baseW, s, releaseOneKeyed{key: mentionKey(baseW), mode: "steer", event: baseWEvent, form: model.SendKeyFormComment})
	roll.markPhase(t, "the base's Retries")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// TestTheKeyFormsReadTheSameOnBothBuildsWhereARetryTakesAnAttemptOver: release 1's attempt of a post
// P written through the issue's message route is left with a lapsed claim and no known session, as
// a process that ended before it resolved the session leaves one. Release 1's message Retry of P in
// another mode takes that attempt over: the attempt and its intent take the Retry's mode and key,
// and its send goes under P:<that mode> with the event_key of P's creation and the retry_key of a
// person's Retry.
//
// Production changes that fail it: the Retry leaves its intent the first mode or the first mode's
// key; or the taken attempt's send is not marked as a Retry's.
func TestTheKeyFormsReadTheSameOnBothBuildsWhereARetryTakesAnAttemptOver(t *testing.T) {
	t.Parallel()
	roll := startReleaseOneKeyRoll(t, "KFT")
	defer roll.logActions(t)
	roll.serveReleaseOne(t)
	roll.handRelay(t, roll.head)
	s := releaseOneSessionID()
	stopFailing := roll.listener.failSends(func(string, string) bool { return true })
	p := releaseOneIssueMessage(t, roll.head.process, roll.issue, "P, whose first attempt no process finished.", "session:"+s, nil)
	roll.leaveLapsed(t, p, true)
	stopFailing()

	if attempt, ok := roll.retry(t, roll.head, "messages", "release 1's Retry of P in another mode", p, s, "aside"); ok {
		releaseOneEndBackOff(t, roll.database, p)
		roll.requireSend(t, "release 1's Retry that takes P's attempt over", p, s, 0, attempt, releaseOneKeyed{
			key: p + ":aside", mode: "aside", event: roll.eventKey(t, "comment.created", p), retry: true, form: model.SendKeyFormMessage,
		})
	}
	attempts := releaseOneStrings(t, roll.database, "read P's attempts and their intents", `
		select d.attempt || ' in ' || d.delivery || ', its intent in ' || i.delivery || ' under ' || i.dedupe_id
		from comment_deliveries d join delivery_intents i on i.post_kind = 'comment' and i.post_id = d.comment_id and i.target = d.target and i.attempt = d.attempt
		where d.comment_id = $1::uuid order by d.attempt`, p)
	if want := "1 in aside, its intent in aside under " + p + ":aside"; len(attempts) != 1 || attempts[0] != want {
		t.Errorf("P holds the attempts %q after the Retry took its first over, want %q alone", attempts, want)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (39) the base Retries under a post's key form ────────────────────────

// TestTheBaseRetriesUnderAPostsKeyForm: one base process serves from before release 1's migration
// to the end. Before it, its Retry in steer of a comment that mentions S in btw goes under that
// comment's btw key. After it, while the base holds the relay, the base Retries in steer a release-1
// comment C whose btw attempt stored nothing, and in btw release 1's reply R in a moved thread,
// which S received in btw; and it writes a reply R3 there itself. Once release 1 holds the relay,
// release 1 Retries C and R3 in btw, and a base edit gives a moved post M, written to nobody, a
// mention of S, which the base then Retries. The listener stand-in is given each send under the key
// that the post's recorded form gives, with the event that first addressed S as its mark, and a
// same-mode Retry of a post with a message side reads as a repeat. The base's message route
// refuses M, which has no target.
//
// Production changes that fail it: release 1's Retry of C in btw given the retry_key and the stream
// id of the base's Retry in steer, so that S never receives btw; release 1's Retry of R3 given the
// comment form; release 1's send of the mention the base's edit added left unmarked or given the
// comment's key; and a moved message given a target from an edit.
func TestTheBaseRetriesUnderAPostsKeyForm(t *testing.T) {
	t.Parallel()
	roll := startReleaseOneKeyRoll(t, "KBR")
	defer roll.logActions(t)
	s := releaseOneSessionID()
	target, issue := "session:"+s, "issues/"+roll.issue
	base := roll.base
	early := roll.comment(t, base, issue, "A comment on a database release 1 has not migrated.", "btw", "", s)
	roll.requireFirst(t, "a comment before the migration", early, s, releaseOneKeyed{key: early + ":" + target + ":btw", mode: "btw"})
	roll.requireRetry(t, base, "comments", "a comment before the migration", early, s,
		releaseOneKeyed{key: early + ":" + target + ":btw", mode: "steer", duplicate: true})
	root := releaseOneIssueMessage(t, base.process, roll.issue, "The root of a moved issue thread.", "", nil)
	m := releaseOneIssueMessage(t, base.process, roll.issue, "M, a message to nobody.", "", nil)
	roll.markPhase(t, "the base before the migration")

	roll.serveReleaseOne(t)
	head := roll.head
	c := roll.refused(t, "C", func() string {
		return roll.comment(t, head, issue, "C, whose btw attempt stores no frame.", "btw", "", s)
	})
	cEvent := roll.eventKey(t, "comment.created", c)
	roll.requireRetry(t, base, "comments", "C", c, s, releaseOneKeyed{key: c + ":" + target + ":btw", mode: "steer", event: cEvent, form: model.SendKeyFormComment})
	r := roll.comment(t, head, issue, "R, release 1's reply in a moved thread.", "btw", root, s)
	rEvent := roll.eventKey(t, "comment.created", r)
	roll.requireFirst(t, "R", r, s, releaseOneKeyed{key: r + ":btw", mode: "btw", event: rEvent, form: model.SendKeyFormMessage})
	roll.requireRetry(t, base, "comments", "R", r, s, releaseOneKeyed{key: r + ":btw", mode: "btw", event: rEvent, duplicate: true, form: model.SendKeyFormMessage})
	r3 := roll.comment(t, base, issue, "R3, the base's reply in a moved thread.", "btw", root, s)
	r3Event := roll.eventKey(t, "comment.created", r3)
	roll.requireFirst(t, "R3", r3, s, releaseOneKeyed{key: r3 + ":btw", mode: "btw", event: r3Event, form: model.SendKeyFormMessage})
	roll.markPhase(t, "the base's Retries while it holds the relay")

	roll.handRelay(t, head)
	roll.requireRetry(t, head, "comments", "C", c, s, releaseOneKeyed{key: c + ":" + target + ":btw", mode: "btw", event: cEvent, form: model.SendKeyFormComment})
	roll.requireRetry(t, head, "comments", "R3", r3, s, releaseOneKeyed{key: r3 + ":btw", mode: "btw", event: r3Event, duplicate: true, form: model.SendKeyFormMessage})
	roll.requireAnEditsMention(t, m, s)
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// requireAnEditsMention has a base edit give moved post m, written to nobody, its mention of
// session, and fails the test unless the base's message Retry of m answers 404, the build that holds
// the relay sends the mention under m's message key, marked with the edit, and the base's comment
// Retry of it in btw does the same.
func (r *releaseOneKeyRoll) requireAnEditsMention(t *testing.T, m, session string) {
	t.Helper()
	event, edited := r.addMention(t, r.base, m, session)
	refused := releaseOneCall(t, r.base.process, http.MethodPost, "/api/v1/messages/"+m+"/deliveries", map[string]any{"delivery": "btw"}, asReleaseOnePerson())
	if refused.status != http.StatusNotFound {
		t.Errorf("the base's message Retry of M, written to nobody, answered %s, want 404", refused)
	}
	r.requireFirst(t, "M to the session a base edit added", m, session, releaseOneKeyed{
		key: m + ":steer", mode: "steer", event: event, edited: edited, form: model.SendKeyFormMessage,
	})
	r.requireRetry(t, r.base, "comments", "M to the session its edit added", m, session, releaseOneKeyed{
		key: m + ":btw", mode: "btw", event: event, edited: edited, form: model.SendKeyFormMessage,
	})
}

// TestTheBaseRetriesUnderAPostsKeyFormWhileItHoldsTheRelay: the second run of the edit's mention, with
// the base holding the relay from its start to its end. An edit gives release 1's reply R4 in M's
// moved thread, written with no mention, one of S in steer, and the base's message Retry of R4 in
// btw goes under R4:btw with the edit's event_key and a retry_key. Then a base edit gives moved
// post M a mention of S, and its sends hold the keys and marks that they hold while release 1 has
// the relay (TestTheBaseRetriesUnderAPostsKeyForm).
//
// Production changes that fail it: the mirror gives R4 no target from the edit's one mention, and
// the base's message route refuses it; or a moved message is given a target from an edit, and that
// route retries M.
func TestTheBaseRetriesUnderAPostsKeyFormWhileItHoldsTheRelay(t *testing.T) {
	t.Parallel()
	roll := startReleaseOneKeyRoll(t, "KBH")
	defer roll.logActions(t)
	s := releaseOneSessionID()
	m := releaseOneIssueMessage(t, roll.base.process, roll.issue, "M, a message to nobody.", "", nil)
	roll.serveReleaseOne(t)
	r4 := roll.comment(t, roll.head, "issues/"+roll.issue, "R4, release 1's reply with no mention.", "", m)
	event, edited := roll.addMention(t, roll.head, r4, s)
	roll.requireFirst(t, "R4 to the session its edit added", r4, s, releaseOneKeyed{
		key: r4 + ":steer", mode: "steer", event: event, edited: edited, form: model.SendKeyFormMessage,
	})
	roll.requireRetry(t, roll.base, "messages", "R4", r4, s, releaseOneKeyed{
		key: r4 + ":btw", mode: "btw", event: event, edited: edited, form: model.SendKeyFormMessage,
	})
	roll.requireAnEditsMention(t, m, s)
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// releaseOneBackground sends a request to a build and answers at once with where its answer comes, so
// a row can hold the write inside the build's transaction. A request the build never answers comes
// back with no status and the error as its body.
func releaseOneBackground(t *testing.T, to releaseOneKeySide, method, path string, body any, header http.Header) <-chan httpAnswer {
	t.Helper()
	text := jsonBody(t, body)
	answered := make(chan httpAnswer, 1)
	go func() {
		answer, err := to.process.trySend(method, path, text, header)
		if err != nil {
			answer = httpAnswer{body: []byte(err.Error())}
		}
		answered <- answer
	}()
	return answered
}

// backgroundRetry is a Retry of post's mention of recipient in mode through by's comment route, sent
// in the background (releaseOneBackground).
func (r *releaseOneKeyRoll) backgroundRetry(t *testing.T, by releaseOneKeySide, post, recipient, mode string) <-chan httpAnswer {
	t.Helper()
	return releaseOneBackground(t, by, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
		map[string]any{"delivery": mode, "target": releaseOneKeyTarget(recipient)}, asReleaseOnePerson())
}

// releaseOneHolding opens a transaction of the test's own on the roll's database and runs hold in it,
// for a row that makes a build's write wait; the row ends it, and the test's end does where it does not.
func (r *releaseOneKeyRoll) releaseOneHolding(t *testing.T, what string, hold func(ctx context.Context, tx pgx.Tx) error) pgx.Tx {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin: %v", what, err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := hold(ctx, tx); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return tx
}

// awaitBehind waits until backends of the database's other backends wait behind holder's locks, one
// behind another counted.
func (r *releaseOneKeyRoll) awaitBehind(t *testing.T, holder pgx.Tx, backends int, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		waiting := releaseOneCount(t, r.database, "count the backends behind the test's transaction", `
			with recursive waiting(pid) as (
				select a.pid from pg_stat_activity a where $1::int = any(pg_blocking_pids(a.pid))
				union
				select a.pid from pg_stat_activity a join waiting w on w.pid = any(pg_blocking_pids(a.pid)))
			select count(*) from waiting`, int(holder.Conn().PgConn().PID()))
		return waiting, waiting >= backends
	})
}

// numbers is each attempt of post as `<number across the post>=<target>/<number at its target>`, or
// `none=...` for one with no number across the post, in that order.
func (r *releaseOneKeyRoll) numbers(t *testing.T, post string) []string {
	t.Helper()
	return releaseOneStrings(t, r.database, "read the attempt numbers of "+post, `
		select coalesce(post_attempt::text, 'none') || '=' || target || '/' || attempt
		from comment_deliveries where comment_id = $1::uuid order by post_attempt nulls first, target, attempt`, post)
}

// requireNumbers fails the test unless post's attempts hold want (numbers), and each attempt of its
// message side, where it has one, names the same attempt by the same two numbers.
func (r *releaseOneKeyRoll) requireNumbers(t *testing.T, what, post string, want ...string) {
	t.Helper()
	if got := r.numbers(t, post); !slices.Equal(got, want) {
		t.Errorf("%s: its attempts are numbered %q, want %q", what, got, want)
	}
	if apart := releaseOneStrings(t, r.database, "compare the two sides' numbers of "+post, `
		select coalesce(m.attempt::text, 'none') || '=' || coalesce(m.comment_target, 'none') || '/' || coalesce(m.comment_attempt::text, 'none')
		from message_deliveries m full join comment_deliveries c on c.comment_id = m.message_id and c.post_attempt = m.attempt
		where m.message_id = $1::uuid and (m.comment_target, m.comment_attempt) is distinct from (c.target, c.attempt)`, post); len(apart) > 0 {
		t.Errorf("%s: its message side numbers the attempts %q otherwise than its comment side", what, apart)
	}
}

// answer has session answer attempt of post on by's reply route of kind ("comments" or
// "messages"), whose own numbers the route takes, and answers the reply's id.
func (r *releaseOneKeyRoll) answer(t *testing.T, by releaseOneKeySide, kind, post, session string, attempt int) string {
	t.Helper()
	return releaseOneID(t, session+"'s answer to attempt "+strconv.Itoa(attempt)+" of "+post+" on "+by.name,
		releaseOneCall(t, by.process, http.MethodPost, "/api/v1/"+kind+"/"+post+"/reply",
			releaseOneSessionAnswer(session, "An answer to that attempt.", attempt), agentBearer()), http.StatusCreated)
}

// TestTheBaseTakesUpAttemptNumbersAtTheArmWithoutARestart: one base process Retries a comment on a
// database with none of release 1's schema, on one that holds it with its mirror not armed, and on
// one release 1 has armed, copied and serves. Until the arm its Retry waits for the arm's key before
// it locks or writes a row of a post, and the arm waits for a Retry that holds that key and commits
// only after it, so that attempt has no number across its post, as every attempt before it has none.
// After it the copy numbers each of them, and the same base process's next Retry takes the next
// number.
//
// Production changes that fail it: a migration that arms the mirror without the arm's key; and a
// copy that leaves a comment's attempts with no number, or numbers them out of their order.
func TestTheBaseTakesUpAttemptNumbersAtTheArmWithoutARestart(t *testing.T) {
	t.Parallel()
	roll := startReleaseOneKeyRoll(t, "KBA")
	defer roll.logActions(t)
	ctx := testwait.Context(t)
	s := releaseOneSessionID()
	target := "session:" + s
	post := roll.comment(t, roll.base, "issues/"+roll.issue, "A comment the base Retries across the arm.", "btw", "", s)
	key := post + ":" + target + ":btw"
	roll.requireFirst(t, "the comment", post, s, releaseOneKeyed{key: key, mode: "btw"})
	if err := roll.database.MigrateThrough(ctx, releaseOneArmMigration-1); err != nil {
		t.Fatalf("migrate through the migration before the arm: %v", err)
	}
	roll.requireRetry(t, roll.base, "comments", "the comment before the arm", post, s, releaseOneKeyed{key: key, mode: "steer", duplicate: true})

	arming := roll.releaseOneHolding(t, "hold the arm's key", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(x'41524d44'::int, 0)`)
		return err
	})
	retried := roll.backgroundRetry(t, roll.base, post, s, "aside")
	roll.awaitBehind(t, arming, 1, "the base's Retry to wait for the arm's key")
	if touched := releaseOneStrings(t, roll.database, "read what the waiting Retry locked", `
		select l.relation::regclass::text || ' ' || l.mode from pg_locks l
		where $1::int = any(pg_blocking_pids(l.pid)) and l.locktype = 'relation' and l.mode <> 'AccessShareLock'
		  and l.relation = any(array['messages', 'message_deliveries', 'comments', 'comment_mentions', 'comment_deliveries']::regclass[])`,
		int(arming.Conn().PgConn().PID())); len(touched) > 0 {
		t.Errorf("the base's Retry locked %q before it held the arm's key", touched)
	}
	if err := arming.Rollback(ctx); err != nil {
		t.Fatalf("release the arm's key: %v", err)
	}
	requireReleaseOneStatus(t, "the base's Retry once the arm's key was free", testwait.Receive(t, "the base's Retry", retried), http.StatusCreated)
	roll.awaitSettled(t, "the Retry that waited for the arm's key", post)

	mention := roll.releaseOneHolding(t, "hold the mention the base's Retry locks", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select 1 from comment_mentions where comment_id = $1::uuid for update`, post)
		return err
	})
	retried = roll.backgroundRetry(t, roll.base, post, s, "btw")
	roll.awaitBehind(t, mention, 1, "the base's Retry to wait for its mention")
	armed := make(chan error, 1)
	go func() { armed <- roll.database.MigrateThrough(ctx, releaseOneArmMigration) }()
	testwait.Until(t, "the arm to wait for the base's Retry", func() (int, bool) {
		waiting := releaseOneCount(t, roll.database, "count the waits for the arm's key",
			`select count(*) from pg_locks where locktype = 'advisory' and classid = x'41524d44'::int::oid and not granted`)
		return waiting, waiting > 0
	})
	var on bool
	if releaseOneScan(t, roll.database, "read whether the mirror is armed", `select armed from mirror_carry_armed`, nil, &on); on {
		t.Errorf("the mirror is armed while a base Retry that began before the arm has not committed")
	}
	if err := mention.Rollback(ctx); err != nil {
		t.Fatalf("release the mention: %v", err)
	}
	requireReleaseOneStatus(t, "the base's Retry the arm waited for", testwait.Receive(t, "the base's Retry the arm waited for", retried), http.StatusCreated)
	if err := testwait.Receive(t, "the arm's migration", armed); err != nil {
		t.Fatalf("migrate through the arm: %v", err)
	}
	if releaseOneScan(t, roll.database, "read whether the mirror is armed", `select armed from mirror_carry_armed`, nil, &on); !on {
		t.Fatalf("the arm's migration left the mirror unarmed")
	}
	roll.awaitSettled(t, "the Retry the arm waited for", post)
	roll.requireNumbers(t, "the comment's attempts from before the arm", post,
		"none="+target+"/1", "none="+target+"/2", "none="+target+"/3", "none="+target+"/4")

	roll.serveReleaseOne(t)
	roll.requireNumbers(t, "the comment once release 1 serves", post, "1="+target+"/1", "2="+target+"/2", "3="+target+"/3", "4="+target+"/4")
	roll.requireRetry(t, roll.base, "comments", "the comment once release 1 serves", post, s, releaseOneKeyed{key: key, mode: "steer", duplicate: true, form: "none"})
	roll.requireNumbers(t, "the comment after the base's next Retry", post,
		"1="+target+"/1", "2="+target+"/2", "3="+target+"/3", "4="+target+"/4", "5="+target+"/5")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// TestBothBuildsReserveAttemptNumbersOfOnePostApart: once release 1 serves beside the base, the two
// builds Retry the two mentions of one comment at once, each mention once by each build, behind a
// writer that reserved the post's next number and aborted. Every attempt takes a number across the
// post of its own, the aborted writer's among them, and the next number at its own target. An
// attempt one build left with a lapsed claim, which the other's Retry resumes, keeps both numbers,
// and each attempt has one receipt. A pending attempt to a role is superseded by no later attempt
// to the session that holds the role, and is sent. And a direct message's second attempt is refused
// on both builds once its first was accepted.
//
// Production changes that fail it: release 1 numbers an attempt outside the shared reservation, by
// its number at its target alone or from the newest attempt it read; gives a resumed attempt new
// numbers; supersedes an attempt of another target that reached the same session; or takes an
// acceptance for one attempt alone.
func TestBothBuildsReserveAttemptNumbersOfOnePostApart(t *testing.T) {
	t.Parallel()
	roll := startReleaseOneKeyRoll(t, "KBR")
	defer roll.logActions(t)
	ctx := testwait.Context(t)
	roll.serveReleaseOne(t)
	base, head, issue := roll.base, roll.head, "issues/"+roll.issue
	s, other := releaseOneSessionID(), releaseOneSessionID()
	post := roll.comment(t, base, issue, "A comment whose two mentions both builds Retry.", "btw", "", s, other)
	roll.awaitSettled(t, "the comment's first attempts", post)
	for index, turn := range []struct {
		toS, toOther releaseOneKeySide
		mode         string
	}{{base, head, "steer"}, {head, base, "aside"}} {
		aborted := roll.releaseOneHolding(t, "reserve the post's next number", func(ctx context.Context, tx pgx.Tx) error {
			if active, err := store.EnterPostAttemptWrite(ctx, tx, []string{post}); err != nil || !active {
				return fmt.Errorf("enter the post's attempts: active=%v: %w", active, err)
			}
			_, err := tx.Exec(ctx, `select from public.reserve_post_attempt($1::uuid, $2)`, post, "session:"+s)
			return err
		})
		first := roll.backgroundRetry(t, turn.toS, post, s, turn.mode)
		second := roll.backgroundRetry(t, turn.toOther, post, other, turn.mode)
		roll.awaitBehind(t, aborted, 2, "both builds' Retries to wait behind the reservation")
		if err := aborted.Rollback(ctx); err != nil {
			t.Fatalf("abort the reservation: %v", err)
		}
		for what, answered := range map[string]<-chan httpAnswer{turn.toS.name + "'s Retry to S": first, turn.toOther.name + "'s Retry to the other session": second} {
			answer := requireReleaseOneStatus(t, what, testwait.Receive(t, what, answered), http.StatusCreated)
			if attempt := releaseOneAnsweredAttempt(t, answer); attempt != index+2 {
				t.Errorf("%s answered attempt %d of its mention, want %d", what, attempt, index+2)
			}
		}
		roll.awaitSettled(t, "the Retries both builds made at once", post)
	}
	numbers := roll.numbers(t, post)
	across, atTarget := map[string]bool{}, map[string]bool{}
	for _, number := range numbers {
		k, n, _ := strings.Cut(number, "=")
		across[k], atTarget[n] = true, true
	}
	for number := 1; number <= 6; number++ {
		if !across[strconv.Itoa(number)] {
			t.Errorf("the comment's six attempts are numbered %q, want each of 1 to 6 across the post", numbers)
			break
		}
	}
	for _, session := range []string{s, other} {
		for number := 1; number <= 3; number++ {
			if !atTarget["session:"+session+"/"+strconv.Itoa(number)] {
				t.Errorf("the comment's attempts are numbered %q, want 1 to 3 at %s", numbers, session)
			}
		}
	}
	roll.markPhase(t, "the Retries at once")

	stopFailing := roll.listener.failSends(func(string, string) bool { return true })
	if attempt, ok := roll.retry(t, base, "comments", "the base's Retry whose sends fail", post, s, "btw"); ok && attempt != 4 {
		t.Errorf("the base's Retry whose sends fail opened attempt %d, want 4", attempt)
	}
	roll.leaveLapsed(t, post, false)
	stopFailing()
	numbers = roll.numbers(t, post)
	if attempt, ok := roll.retry(t, head, "comments", "release 1's Retry of the lapsed attempt", post, s, "btw"); ok && attempt != 4 {
		t.Errorf("release 1's Retry of the lapsed attempt answered attempt %d, want 4, resumed", attempt)
	}
	releaseOneEndBackOff(t, roll.database, post)
	roll.awaitSettled(t, "the resumed attempt", post)
	if after := roll.numbers(t, post); !slices.Equal(after, numbers) {
		t.Errorf("the comment's attempts are numbered %q once one was resumed, want them as they were, %q", after, numbers)
	}
	if receipts := releaseOneStrings(t, roll.database, "count each attempt's receipts", `
		select d.target || '/' || d.attempt || ' ' || count(e.id) from comment_deliveries d
		left join events e on e.type = 'comment.delivery' and e.payload->>'comment_id' = d.comment_id::text
		  and e.payload->>'target' = d.target and e.payload->>'attempt' = d.attempt::text
		where d.comment_id = $1::uuid group by d.target, d.attempt having count(e.id) <> 1`, post); len(receipts) > 0 {
		t.Errorf("the attempts %q have another number of receipts than one", receipts)
	}
	roll.markPhase(t, "the resumed attempt")

	role := "r-kbr-" + strings.ToLower(uniqueProjectKey(t, "R"))
	roll.listener.setRole(role, s)
	shared := roll.comment(t, base, issue, "A comment to a role and to the session that holds it.", "btw", "", "role:"+role, s)
	roll.awaitSettled(t, "the comment to the role and its holder", shared)
	stopFailing = roll.listener.failSends(func(_, key string) bool { return strings.Contains(key, ":role:") })
	toRole, _ := roll.retry(t, base, "comments", "the base's Retry to the role", shared, "role:"+role, "steer")
	toHolder, _ := roll.retry(t, head, "comments", "release 1's Retry to the role's holder", shared, s, "aside")
	awaitReleaseOneAttemptTo(t, roll, shared, "session:"+s, toHolder, model.DeliveryStateSent)
	awaitReleaseOneAttemptTo(t, roll, shared, "role:"+role, toRole, model.DeliveryStatePending)
	stopFailing()
	releaseOneEndBackOff(t, roll.database, shared)
	awaitReleaseOneAttemptTo(t, roll, shared, "role:"+role, toRole, model.DeliveryStateSent)
	roll.markPhase(t, "the role's attempt")

	direct := releaseOneDirectMessage(t, base.process, s, "A direct message S accepts once.", "steer", nil)
	roll.awaitSettled(t, "the direct message", direct)
	accept := func(by releaseOneKeySide, attempt int) httpAnswer {
		return releaseOneCall(t, by.process, http.MethodPost, "/api/v1/messages/"+direct+"/deliveries/"+strconv.Itoa(attempt)+"/accept",
			map[string]any{"actor": releaseOneSessionActor(s)}, agentBearer())
	}
	if first := accept(base, 1); first.status < 200 || first.status > 299 {
		t.Errorf("S's acceptance of the direct message's first attempt answered %s, want a 2xx", first)
	}
	if attempt, ok := roll.retry(t, base, "messages", "the base's Retry of the accepted direct message", direct, s, "steer"); ok && attempt != 2 {
		t.Errorf("the base's Retry of the accepted direct message opened attempt %d, want 2", attempt)
	}
	roll.awaitSettled(t, "the accepted direct message's Retry", direct)
	for _, by := range []releaseOneKeySide{base, head} {
		if again := accept(by, 2); again.status != http.StatusConflict || again.code() != "ACCEPT_ALREADY_ACCEPTED" {
			t.Errorf("S's acceptance of the second attempt on %s answered %s, want 409 ACCEPT_ALREADY_ACCEPTED", by.name, again)
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// leaveLapsed waits until post's pending attempt has failed a try, then puts its claim and its
// intent's five minutes back and its intent an hour into back-off, as a process that ended leaves an
// attempt no relay takes before a Retry does; with unresolved it has no session either.
func (r *releaseOneKeyRoll) leaveLapsed(t *testing.T, post string, unresolved bool) {
	t.Helper()
	testwait.Until(t, "the intent of "+post+" to back off after a failed try", func() (string, bool) {
		var tries int
		var later bool
		releaseOneScan(t, r.database, "read the intent's back-off", `
			select coalesce(max(attempt_count), 0), coalesce(bool_or(next_attempt_at > now()), false)
			from delivery_intents where post_id = $1::uuid and state = 'pending'`, []any{post}, &tries, &later)
		return fmt.Sprintf("tries=%d backed_off=%v", tries, later), tries > 0 && later
	})
	releaseOneExec(t, r.database, "leave the attempt of "+post+" with a lapsed claim", `
		with held as (
			update delivery_intents set next_attempt_at = now() + interval '1 hour', claimed_at = now() - interval '5 minutes'
			where post_id = $1::uuid and state = 'pending'
		)
		update comment_deliveries set session_id = case when $2 then null else session_id end, claimed_at = now() - interval '5 minutes'
		where comment_id = $1::uuid and state = 'pending'`, post, unresolved)
}

// awaitReleaseOneAttemptTo waits until attempt of post at target reads state, and fails the test
// where it settled otherwise.
func awaitReleaseOneAttemptTo(t *testing.T, roll *releaseOneKeyRoll, post, target string, attempt int, state string) {
	t.Helper()
	read := testwait.Until(t, "attempt "+strconv.Itoa(attempt)+" of "+post+" at "+target+" to read "+state, func() (releaseOneAttempt, bool) {
		one := releaseOneAttemptOf(t, roll.database, post, target, attempt)
		return one, one.State == state || one.State != model.DeliveryStatePending
	})
	if read.State != state {
		t.Errorf("attempt %d of %s at %s settled %+v, want %s", attempt, post, target, read, state)
	}
}

// TestTheBasesAttemptsKeepTheirNumbersWhileTheCopyIsPaused: release 1's migrations have run and its
// copy stands between two committed batches, before the row's posts, while the base serves alone.
// The base Retries a message the copy has not reached, beside another transaction that carries it
// first; S answers an attempt of one message with no comment yet, and of a reply whose comment, and
// its thread's root's, a base edit made; and the base writes a message and a comment and Retries the
// comment. S answers a comment from before the migration while a transaction holds that post's
// attempts, which neither waits nor numbers its attempt. Once the copy runs to its end every
// attempt keeps the numbers it had, each original one its own number at its target, and the
// comment's attempt has its number across the post and the number at its target that it had.
//
// Production changes that fail it: a carry that keeps the range a losing transaction read, or leaves
// out an entry's thread; a write of an attempt's outcome that reserves a number; and a copy that
// gives an original attempt a new number, or renumbers one the base wrote.
func TestTheBasesAttemptsKeepTheirNumbersWhileTheCopyIsPaused(t *testing.T) {
	t.Parallel()
	roll := startReleaseOneKeyRoll(t, "KBP")
	defer roll.logActions(t)
	ctx := testwait.Context(t)
	base, issue := roll.base, "issues/"+roll.issue
	s := releaseOneSessionID()
	target := "session:" + s
	message := func(body string, inReplyTo *string) string {
		id := releaseOneIssueMessage(t, base.process, roll.issue, body, target, inReplyTo)
		roll.awaitSettled(t, body, id)
		return id
	}
	retried, answered, root := message("A message the base Retries.", nil), message("A message S answers.", nil), message("A thread's root.", nil)
	reply := message("A reply in that thread.", &root)
	lone := roll.comment(t, base, issue, "A comment from before the migration.", "btw", "", s)
	roll.awaitSettled(t, "the comment from before the migration", lone)

	if err := roll.database.Migrate(ctx); err != nil {
		t.Fatalf("run release 1's migrations: %v", err)
	}
	if _, err := store.CopyMovedPosts(ctx, roll.database.Pool, store.MovedPostsCopy{
		BatchRows: 1, StopAt: store.MovedPostsCopyStop{Step: store.MovedPostsCopyComments, Batches: 1},
	}); err != nil {
		t.Fatalf("run the copy's first batch of comments: %v", err)
	}
	for _, id := range []string{retried, answered, root, reply} {
		if releaseOneMovedPost(t, roll.database, id) {
			t.Fatalf("the copy's first batch of one row reached %s, which the row writes after the seed", id)
		}
	}

	winner := roll.releaseOneHolding(t, "carry the message the base Retries", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select public.mirror_enter()`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select public.mirror_carry_message($1::uuid)`, retried)
		return err
	})
	again := releaseOneBackground(t, base, http.MethodPost, "/api/v1/messages/"+retried+"/deliveries", map[string]any{"delivery": "steer"}, asReleaseOnePerson())
	roll.awaitBehind(t, winner, 1, "the base's Retry to wait for the message's carry")
	if err := winner.Commit(ctx); err != nil {
		t.Fatalf("commit the message's carry: %v", err)
	}
	answer := requireReleaseOneStatus(t, "the base's Retry beside the carry", testwait.Receive(t, "the base's Retry beside the carry", again), http.StatusCreated)
	if attempt := releaseOneAnsweredAttempt(t, answer); attempt != 2 {
		t.Errorf("the base's Retry beside the carry answered attempt %d, want 2, after the original one", attempt)
	}
	roll.answer(t, base, "messages", answered, s, 1)
	requireReleaseOneStatus(t, "the base's edit of the reply", releaseOneCall(t, base.process, http.MethodPatch, "/api/v1/messages/"+reply,
		map[string]any{"body": "A reply in that thread, edited."}, asReleaseOnePerson()), http.StatusOK)
	for what, id := range map[string]string{"the answered message": answered, "the edited reply": reply, "its thread's root": root} {
		if !releaseOneMovedPost(t, roll.database, id) {
			t.Errorf("%s has no comment after the base's write of its thread", what)
		}
	}
	roll.answer(t, base, "messages", reply, s, 1)
	written := message("A message the base writes while the copy is paused.", nil)
	comment := roll.comment(t, base, issue, "A comment the base writes while the copy is paused.", "btw", "", s)
	roll.awaitSettled(t, "the comment written while the copy is paused", comment)
	roll.retry(t, base, "comments", "the base's Retry while the copy is paused", comment, s, "steer")
	roll.awaitSettled(t, "the Retry while the copy is paused", comment)

	attempts := roll.releaseOneHolding(t, "hold the comment's attempts", func(ctx context.Context, tx pgx.Tx) error {
		active, err := store.EnterPostAttemptWrite(ctx, tx, []string{lone})
		if err == nil && !active {
			err = errors.New("the mirror is not armed")
		}
		return err
	})
	loneAnswer := releaseOneBackground(t, base, http.MethodPost, "/api/v1/comments/"+lone+"/reply", releaseOneSessionAnswer(s, "An answer while the attempts are held.", 1), agentBearer())
	requireReleaseOneStatus(t, "S's answer to the comment while its attempts are held",
		testwait.Receive(t, "S's answer to the comment while its attempts are held", loneAnswer), http.StatusCreated)
	if err := attempts.Rollback(ctx); err != nil {
		t.Fatalf("release the comment's attempts: %v", err)
	}
	roll.requireNumbers(t, "the comment from before the migration, answered", lone, "none="+target+"/1")

	paused := map[string][]string{
		retried: {"1=" + target + "/1", "2=" + target + "/2"}, answered: {"1=" + target + "/1"}, root: {"1=" + target + "/1"}, reply: {"1=" + target + "/1"},
		written: {"1=" + target + "/1"}, comment: {"1=" + target + "/1", "2=" + target + "/2"},
	}
	for id, want := range paused {
		roll.requireNumbers(t, "while the copy is paused, "+id, id, want...)
	}
	roll.markPhase(t, "the base's writes while the copy is paused")
	copyReleaseOneMovedPosts(t, roll.database)
	paused[lone] = []string{"1=" + target + "/1"}
	for id, want := range paused {
		roll.requireNumbers(t, "once the copy ended, "+id, id, want...)
	}
	roll.serveReleaseOne(t)
	if attempt, ok := roll.retry(t, roll.head, "comments", "release 1's Retry of the copied message", retried, s, "aside"); ok && attempt != 3 {
		t.Errorf("release 1's Retry of the copied message opened attempt %d, want 3", attempt)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// TestANewMentionsFirstAttemptIsItsEventsToSend: with the base and then release 1 holding the relay,
// release 1 writes a reply that mentions S and another session in a moved thread, while a send of an
// earlier comment of the issue to S is held, so the reply's event is not published. Its attempt to S
// is not tried while the relay's passes run, and once the earlier send is answered each of its two
// mentions is sent as the first attempt at its target, marked with the reply's own event and as no
// Retry. A base edit then adds a third session, whose first attempt is the first at its target too.
//
// Production changes that fail it: a creation attempt numbered across the post at its target, which
// the relay's pass then sends as a Retry's before its event; and a creation attempt marked as one.
func TestANewMentionsFirstAttemptIsItsEventsToSend(t *testing.T) {
	t.Parallel()
	roll := startReleaseOneKeyRoll(t, "KBC")
	defer roll.logActions(t)
	base, issue := roll.base, "issues/"+roll.issue
	root := releaseOneIssueMessage(t, base.process, roll.issue, "The root of a moved issue thread.", "", nil)
	roll.serveReleaseOne(t)
	for _, holder := range []releaseOneKeySide{base, roll.head} {
		if roll.relay != holder {
			roll.handRelay(t, holder)
		}
		s, other, added := releaseOneSessionID(), releaseOneSessionID(), releaseOneSessionID()
		hold := roll.listener.hold(func(string, string) bool { return true })
		earlier := roll.comment(t, roll.head, issue, "An earlier comment whose send is held.", "btw", "", s)
		roll.listener.awaitArrival(t, releaseOneRelayWait, holder.name+"'s send of the earlier comment", func(a releaseOneArrival) bool { return strings.HasPrefix(a.key, earlier) })
		reply := roll.comment(t, roll.head, issue, "A reply that mentions two sessions.", "btw", root, s, other)
		event := roll.eventKey(t, "comment.created", reply)
		releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 2, "the passes while the reply's event waits")
		if tried := releaseOneCount(t, roll.database, "count the tries of the reply's attempt to S", `
			select count(*) from delivery_intents i join events e on e.id = i.event_id
			where i.post_id = $1::uuid and i.target = $2 and (i.attempt_count > 0 or i.first_tried_at is not null or e.published_at is not null)`,
			reply, "session:"+s); tried != 0 {
			t.Errorf("%s tried the reply's attempt to S, or published its event, while an earlier send to S was held", holder.name)
		}
		hold.Release()
		for _, session := range []string{s, other} {
			roll.requireFirst(t, "the reply to "+session+", "+holder.name+" holding the relay", reply, session, releaseOneKeyed{
				key: reply + ":btw", mode: "btw", event: event, form: model.SendKeyFormMessage,
			})
		}
		edit, edited := roll.addMention(t, base, reply, added)
		roll.requireFirst(t, "the reply to the session a base edit added, "+holder.name+" holding the relay", reply, added, releaseOneKeyed{
			key: reply + ":steer", mode: "steer", event: edit, edited: edited, form: model.SendKeyFormMessage,
		})
		numbers := roll.numbers(t, reply)
		if len(numbers) != 3 || numbers[2] != "3=session:"+added+"/1" || !strings.HasPrefix(numbers[0], "1=") || !strings.HasSuffix(numbers[0], "/1") ||
			!strings.HasPrefix(numbers[1], "2=") || !strings.HasSuffix(numbers[1], "/1") {
			t.Errorf("the reply's attempts are numbered %q, want 1 to 3 across the post, each the first at its target and the added session's last", numbers)
		}
		roll.markPhase(t, "the relay held by "+holder.name)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// releaseOneCut is the database's time now, for a read at that cut (as_of).
func releaseOneCut(t *testing.T, roll *releaseOneKeyRoll) string {
	t.Helper()
	var cut string
	releaseOneScan(t, roll.database, "read the database's clock",
		`select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`, nil, &cut)
	return cut
}

// releaseOnePastPost is what a build's read of a post at a cut gives: its body, whether it carries
// the mark of a delete, its attempts, each spelled by releaseOnePastAttempt, and the bodies its
// history holds, newest first.
type releaseOnePastPost struct {
	Body     string
	Deleted  bool
	Attempts []string
	History  []string
}

// releaseOnePastAttempt spells an attempt at a cut by its number, its mode, its state, its session,
// whether it read as a repeat, its error and its reply. No event at the cut names an attempt with
// no state.
func releaseOnePastAttempt(number, mode, state, session string, duplicate bool, failure, reply string) string {
	if state == "" {
		return number + " undated"
	}
	return fmt.Sprintf("%s %s %s to %s duplicate=%t error=%q reply=%q", number, mode, state, session, duplicate, failure, reply)
}

// at is by's read of post at cut through its routes of kind: "messages", which number an attempt
// across the post, or "comments", which number it at its target.
func (r *releaseOneKeyRoll) at(t *testing.T, by releaseOneKeySide, kind, post, cut string) releaseOnePastPost {
	t.Helper()
	type read struct {
		ID         string     `json:"id"`
		Body       string     `json:"body"`
		DeletedAt  *time.Time `json:"deleted_at"`
		Deliveries []struct {
			Target    string  `json:"target"`
			Attempt   int     `json:"attempt"`
			Delivery  string  `json:"delivery"`
			State     string  `json:"state"`
			SessionID *string `json:"session_id"`
			Duplicate bool    `json:"duplicate"`
			Error     *string `json:"error"`
			ReplyID   *string `json:"reply_id"`
		} `json:"deliveries"`
	}
	var thread struct {
		Message read   `json:"message"`
		Comment read   `json:"comment"`
		Replies []read `json:"replies"`
	}
	what := by.name + "'s " + kind + " read of " + post + " at " + cut
	answer := requireReleaseOneStatus(t, what, releaseOneCall(t, by.process, http.MethodGet,
		"/api/v1/"+kind+"/"+post+"?as_of="+url.QueryEscape(cut), nil, asReleaseOnePerson()), http.StatusOK)
	if err := json.Unmarshal(answer.body, &thread); err != nil {
		t.Fatalf("%s: decode the thread: %v: %s", what, err, answer)
	}
	posts := append([]read{thread.Message, thread.Comment}, thread.Replies...)
	at := slices.IndexFunc(posts, func(one read) bool { return one.ID == post })
	if at < 0 {
		t.Fatalf("%s holds no such post: %s", what, answer)
	}
	past := releaseOnePastPost{Body: posts[at].Body, Deleted: posts[at].DeletedAt != nil, Attempts: []string{}, History: []string{}}
	for _, one := range posts[at].Deliveries {
		number := strconv.Itoa(one.Attempt)
		if kind == "comments" {
			number = one.Target + "/" + number
		}
		text := func(value *string) string {
			if value == nil {
				return ""
			}
			return *value
		}
		past.Attempts = append(past.Attempts, releaseOnePastAttempt(number, one.Delivery, one.State, text(one.SessionID), one.Duplicate, text(one.Error), text(one.ReplyID)))
	}
	slices.Sort(past.Attempts)
	var history struct {
		Entries []struct {
			Body string `json:"body"`
		} `json:"entries"`
	}
	answer = requireReleaseOneStatus(t, what+"'s history", releaseOneCall(t, by.process, http.MethodGet,
		"/api/v1/"+kind+"/"+post+"/history?as_of="+url.QueryEscape(cut), nil, asReleaseOnePerson()), http.StatusOK)
	if err := json.Unmarshal(answer.body, &history); err != nil {
		t.Fatalf("%s: decode its history: %v: %s", what, err, answer)
	}
	for _, entry := range history.Entries {
		past.History = append(past.History, entry.Body)
	}
	return past
}

// releaseOneCutRead is a cut a row reads its posts at, named by what happened before it.
type releaseOneCutRead struct{ name, cut string }

// requireAt fails the test for each member of post that by's read of kind at a cut gives otherwise
// than want.
func (r *releaseOneKeyRoll) requireAt(t *testing.T, by releaseOneKeySide, kind, what, post string, at releaseOneCutRead, want releaseOnePastPost) {
	t.Helper()
	got := r.at(t, by, kind, post, at.cut)
	slices.Sort(want.Attempts)
	what = by.name + "'s " + kind + " read of " + what + " at the cut " + at.name
	if got.Body != want.Body || got.Deleted != want.Deleted {
		t.Errorf("%s gives the body %q deleted=%t, want %q deleted=%t", what, got.Body, got.Deleted, want.Body, want.Deleted)
	}
	if !slices.Equal(got.Attempts, want.Attempts) {
		t.Errorf("%s gives the attempts\n\t%q\nwant\n\t%q", what, got.Attempts, want.Attempts)
	}
	if !slices.Equal(got.History, want.History) {
		t.Errorf("%s gives the replaced bodies %q, want %q", what, got.History, want.History)
	}
}

// edit has alice edit post through by's route of kind to body.
func (r *releaseOneKeyRoll) edit(t *testing.T, by releaseOneKeySide, kind, post, body string) {
	t.Helper()
	requireReleaseOneStatus(t, by.name+"'s edit of "+post, releaseOneCall(t, by.process, http.MethodPatch, "/api/v1/"+kind+"/"+post,
		map[string]any{"body": body}, asReleaseOnePerson()), http.StatusOK)
}

// TestAnImportedPostReadsTheSameAtEachCutOnBothBuilds: before release 1's migration the base writes a
// message Q in btw to a stopped session, which the stream keeps, and a message E, which it edits
// once. After it, with that session back and release 1 holding the relay, release 1 Retries Q in
// btw: a new attempt, whose comment-kind intent goes under Q:btw and reads as a repeat, with no
// second stored frame. The session answers the original attempt, release 1 edits E, and the base
// edits it after release 1. The base then writes a reply that mentions two sessions, whose attempts
// fail, are sent, repeat and are answered under numbers across the post that differ from their
// numbers at their targets. At a cut after each step both builds read, through their message routes
// and release 1 also through its comment routes, each attempt under that route's number, with its
// state, error, repeat, session and reply then, and the body and the replaced bodies then. Once
// release 1 has deleted E, every cut gives its mark and no text.
//
// Production changes that fail it: release 1 sends Q's settled original again in place of its
// Retry; or leaves the message receipts or edits of an imported post, or either build's receipts of
// a mirrored one, out of its reads at a cut.
func TestAnImportedPostReadsTheSameAtEachCutOnBothBuilds(t *testing.T) {
	t.Parallel()
	roll := startReleaseOneKeyRoll(t, "KBQ")
	defer roll.logActions(t)
	base := roll.base
	s, stopped, third := releaseOneSessionID(), releaseOneSessionID(), releaseOneSessionID()
	var cuts []releaseOneCutRead
	cut := func(name string) releaseOneCutRead {
		cuts = append(cuts, releaseOneCutRead{name: name, cut: releaseOneCut(t, roll)})
		return cuts[len(cuts)-1]
	}
	roll.listener.setStopped(stopped, true)
	q := releaseOneID(t, "the base's message to the stopped session", releaseOneCall(t, base.process, http.MethodPost, "/api/v1/issues/"+roll.issue+"/messages",
		map[string]any{"body": "Q, kept for a stopped session.", "target": "session:" + stopped, "delivery": "btw"}, asReleaseOnePerson()), http.StatusCreated)
	testwait.Until(t, "Q's attempt to be queued", func() (string, bool) {
		var state string
		releaseOneScan(t, roll.database, "read Q's attempt", `select state from message_deliveries where message_id = $1::uuid and attempt = 1`, []any{q}, &state)
		return state, state == model.DeliveryStateQueued
	})
	e := releaseOneIssueMessage(t, base.process, roll.issue, "One.", "session:"+s, nil)
	roll.awaitSettled(t, "E", e)
	written := cut("after the base's writes")
	roll.edit(t, base, "messages", e, "Two.")
	baseEdited := cut("after the base's edit")

	roll.serveReleaseOne(t)
	head := roll.head
	roll.handRelay(t, head)
	roll.listener.setStopped(stopped, false)
	roll.requireRetry(t, head, "comments", "the imported Q", q, stopped, releaseOneKeyed{key: q + ":btw", mode: "btw", duplicate: true, form: model.SendKeyFormMessage})
	if intents := releaseOneStrings(t, roll.database, "read the intent of Q's Retry",
		`select post_kind || ' ' || dedupe_id || ' ' || state from delivery_intents where post_id = $1::uuid and attempt = 2`, q); !slices.Equal(intents, []string{"comment " + q + ":btw sent"}) {
		t.Errorf("release 1's Retry of Q left the intents %q, want one comment-kind intent sent under Q:btw", intents)
	}
	if receipts := releaseOneCount(t, roll.database, "count the repeat receipts of Q's Retry", `
		select count(*) from events where type = 'comment.delivery' and payload->>'comment_id' = $1 and payload->>'attempt' = '2'
		  and payload->>'state' = 'sent' and (payload->>'duplicate')::boolean and coalesce(payload->>'error', '') = ''`, q); receipts != 1 {
		t.Errorf("release 1's Retry of Q has %d receipts of a repeat with no error, want one", receipts)
	}
	retried := cut("after release 1's Retry of Q")
	qReply := roll.answer(t, head, "comments", q, stopped, 1)
	roll.edit(t, head, "comments", e, "Three.")
	headEdited := cut("after Q's answer and release 1's edit")
	roll.edit(t, base, "messages", e, "Four.")
	baseEditedLast := cut("after the base's edit of release 1's")
	roll.markPhase(t, "the imported posts")

	roll.handRelay(t, base)
	y := roll.refused(t, "the base's reply to two sessions", func() string {
		return roll.comment(t, base, "issues/"+roll.issue, "Y, a reply to two sessions.", "btw", e, s, third)
	})
	event := roll.eventKey(t, "comment.created", y)
	failed := cut("after Y's refused attempts")
	roll.requireRetry(t, base, "comments", "Y", y, s, releaseOneKeyed{key: y + ":btw", mode: "btw", event: event, form: model.SendKeyFormMessage})
	roll.requireRetry(t, base, "comments", "Y sent before", y, s, releaseOneKeyed{key: y + ":btw", mode: "btw", event: event, duplicate: true, form: model.SendKeyFormMessage})
	roll.requireRetry(t, base, "comments", "Y to its other session", y, third, releaseOneKeyed{key: y + ":btw", mode: "btw", event: event, form: model.SendKeyFormMessage})
	sent := cut("after the base's Retries of Y")
	across := map[string]int{}
	for _, number := range roll.numbers(t, y) {
		k, n, _ := strings.Cut(number, "=")
		across[n], _ = strconv.Atoi(k)
	}
	if last := across["session:"+third+"/2"]; len(across) != 5 || last != 5 {
		t.Fatalf("Y's attempts are numbered %q, want five with the last the other session's second", roll.numbers(t, y))
	}
	yReply := roll.answer(t, base, "messages", y, third, 5)
	answered := cut("after Y's answer on the base's message route")
	if one := releaseOneAttemptOf(t, roll.database, y, "session:"+third, 2); one.Reply == nil || *one.Reply != yReply {
		t.Errorf("the answer to Y's fifth attempt is held by %+v at its target, want the second there to hold %s", one, yReply)
	}
	roll.markPhase(t, "the mirrored reply")

	readers := []struct {
		by   releaseOneKeySide
		kind string
	}{{base, "messages"}, {head, "messages"}, {head, "comments"}}
	number := func(kind, session string, n int) string {
		atTarget := "session:" + session + "/" + strconv.Itoa(n)
		if kind == "messages" {
			return strconv.Itoa(across[atTarget])
		}
		return atTarget
	}
	first := func(kind, session string) string {
		if kind == "messages" {
			return "1"
		}
		return "session:" + session + "/1"
	}
	for _, reader := range readers {
		eAttempts := []string{releaseOnePastAttempt(first(reader.kind, s), "steer", "sent", s, false, "", "")}
		for _, at := range []struct {
			at      releaseOneCutRead
			body    string
			history []string
		}{
			{written, "One.", []string{}},
			{baseEdited, "Two.", []string{"One."}},
			{retried, "Two.", []string{"One."}},
			{headEdited, "Three.", []string{"Two.", "One."}},
			{baseEditedLast, "Four.", []string{"Three.", "Two.", "One."}},
		} {
			roll.requireAt(t, reader.by, reader.kind, "E", e, at.at, releaseOnePastPost{Body: at.body, Attempts: slices.Clone(eAttempts), History: at.history})
		}
		qSecond := strings.TrimSuffix(first(reader.kind, stopped), "1") + "2"
		queued := releaseOnePastAttempt(first(reader.kind, stopped), "btw", "queued", stopped, false, "", "")
		repeat := releaseOnePastAttempt(qSecond, "btw", "sent", stopped, true, "", "")
		qBody := "Q, kept for a stopped session."
		roll.requireAt(t, reader.by, reader.kind, "Q", q, baseEdited, releaseOnePastPost{Body: qBody, Attempts: []string{queued}, History: []string{}})
		roll.requireAt(t, reader.by, reader.kind, "Q", q, retried, releaseOnePastPost{Body: qBody, Attempts: []string{queued, repeat}, History: []string{}})
		roll.requireAt(t, reader.by, reader.kind, "Q", q, headEdited, releaseOnePastPost{Body: qBody, History: []string{}, Attempts: []string{
			releaseOnePastAttempt(first(reader.kind, stopped), "btw", "sent", stopped, false, "", qReply), repeat,
		}})
		refusedOf := func(session string) string {
			return releaseOnePastAttempt(number(reader.kind, session, 1), "btw", "failed", session, false, releaseOneRefusal, "")
		}
		yBody := "Y, a reply to two sessions."
		roll.requireAt(t, reader.by, reader.kind, "Y", y, failed, releaseOnePastPost{Body: yBody, History: []string{}, Attempts: []string{refusedOf(s), refusedOf(third)}})
		later := []string{
			refusedOf(s), refusedOf(third),
			releaseOnePastAttempt(number(reader.kind, s, 2), "btw", "sent", s, false, "", ""),
			releaseOnePastAttempt(number(reader.kind, s, 3), "btw", "sent", s, true, "", ""),
		}
		roll.requireAt(t, reader.by, reader.kind, "Y", y, sent, releaseOnePastPost{Body: yBody, History: []string{},
			Attempts: append(slices.Clone(later), releaseOnePastAttempt(number(reader.kind, third, 2), "btw", "sent", third, false, "", ""))})
		roll.requireAt(t, reader.by, reader.kind, "Y", y, answered, releaseOnePastPost{Body: yBody, History: []string{},
			Attempts: append(slices.Clone(later), releaseOnePastAttempt(number(reader.kind, third, 2), "btw", "sent", third, false, "", yReply))})
	}
	roll.markPhase(t, "the reads at each cut")

	requireReleaseOneStatus(t, "release 1's delete of E", releaseOneCall(t, head.process, http.MethodDelete, "/api/v1/comments/"+e, nil, asReleaseOnePerson()), http.StatusOK)
	entries := map[string]int{written.name: 0, baseEdited.name: 1, retried.name: 1, headEdited.name: 2, baseEditedLast.name: 3, failed.name: 3, sent.name: 3, answered.name: 3}
	for _, reader := range readers {
		for _, at := range append(slices.Clone(cuts), releaseOneCutRead{name: "after the delete", cut: releaseOneCut(t, roll)}) {
			got := roll.at(t, reader.by, reader.kind, e, at.cut)
			count, known := entries[at.name]
			if !known {
				count = 4
			}
			if got.Body != "" || !got.Deleted || !slices.Equal(got.History, slices.Repeat([]string{""}, count)) {
				t.Errorf("%s's %s read of the deleted E at the cut %s gives the body %q deleted=%t and the replaced bodies %q, want the mark, no text and %d empty bodies",
					reader.by.name, reader.kind, at.name, got.Body, got.Deleted, got.History, count)
			}
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// requireReleaseOneAudience fails the test unless answer's recorded audience names one attempt of
// post, that of target by its number there.
func requireReleaseOneAudience(t *testing.T, what string, answer httpAnswer, post, target string, attempt int) {
	t.Helper()
	var read struct {
		Recipients *struct {
			Items []struct {
				Attempts []struct {
					ItemID  string `json:"item_id"`
					Target  string `json:"target"`
					Attempt int    `json:"attempt"`
				} `json:"attempts"`
			} `json:"items"`
		} `json:"write_recipients"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil || read.Recipients == nil {
		t.Errorf("%s names no audience: %v: %s", what, err, answer)
		return
	}
	named := []string{}
	for _, item := range read.Recipients.Items {
		for _, one := range item.Attempts {
			if one.ItemID == post {
				named = append(named, one.Target+"/"+strconv.Itoa(one.Attempt))
			}
		}
	}
	if want := []string{target + "/" + strconv.Itoa(attempt)}; !slices.Equal(named, want) {
		t.Errorf("%s names the attempts %q of the post in its audience, want %q: %s", what, named, want, answer)
	}
}

// TestABaseRetryOfAMirroredReplyReadsTheSameAtEachCut: with the base holding the relay, its message
// Retry of a reply that release 1 wrote to A in a moved thread leaves a message receipt, which both
// builds' comment reads at a cut date that attempt from. On a second such reply, once an edit
// added B, the storage transition that takes A off leaves B the message's one target: the base's
// message Retries send B its second attempt, the post's third, and then its third, which is held
// pending, and at a cut between, the receipt of the post's third attempt dates B's second and
// leaves B's third undated. With A back, the base's message Retry is sent to A again. A keyed Retry
// to A through each build's route, asked again under its key on both builds, names the attempt it
// opened by its number at A. A reply that release 1 wrote to two sessions has no one target, and the
// base's message route refuses it and opens no attempt. A base message edit and then a delete of
// the first reply read at each cut as a comment's do. At last release 1 Retries B, whose fourth
// attempt there has the number that the base's held Retry has across the post, and the base sends it.
//
// Production changes that fail it: release 1 matches a message receipt by its number at the target,
// by the message's target now or by the session it reached; numbers a base Retry's attempt at its
// target across the post; or gives a reply written to two sessions one target.
func TestABaseRetryOfAMirroredReplyReadsTheSameAtEachCut(t *testing.T) {
	t.Parallel()
	roll := startReleaseOneKeyRoll(t, "KBM")
	defer roll.logActions(t)
	base, issue := roll.base, "issues/"+roll.issue
	a, b := releaseOneSessionID(), releaseOneSessionID()
	root := releaseOneIssueMessage(t, base.process, roll.issue, "The root of a moved issue thread.", "", nil)
	roll.serveReleaseOne(t)
	head := roll.head
	readers := []releaseOneKeySide{base, head}
	cut := func(name string) releaseOneCutRead { return releaseOneCutRead{name: name, cut: releaseOneCut(t, roll)} }

	reply := roll.comment(t, head, issue, "A reply to A.", "btw", root, a)
	event := roll.eventKey(t, "comment.created", reply)
	roll.requireFirst(t, "the reply to A", reply, a, releaseOneKeyed{key: reply + ":btw", mode: "btw", event: event, form: model.SendKeyFormMessage})
	roll.requireRetry(t, base, "messages", "the reply to A", reply, a, releaseOneKeyed{key: reply + ":steer", mode: "steer", event: event, form: model.SendKeyFormMessage})
	if receipts := releaseOneCount(t, roll.database, "count the message receipts of the base's Retry",
		`select count(*) from events where type = 'message.delivery' and payload->>'message_id' = $1 and payload->>'attempt' = '2'`, reply); receipts != 1 {
		t.Errorf("the base's message Retry of the reply to A left %d message receipts, want one", receipts)
	}
	toA := []string{
		releaseOnePastAttempt("session:"+a+"/1", "btw", "sent", a, false, "", ""), releaseOnePastAttempt("session:"+a+"/2", "steer", "sent", a, false, "", ""),
	}
	retried := cut("after the base's Retry")
	for _, by := range readers {
		roll.requireAt(t, by, "comments", "the reply to A", reply, retried, releaseOnePastPost{Body: "A reply to A.", Attempts: slices.Clone(toA), History: []string{}})
	}
	roll.markPhase(t, "the reply to one session")

	target := func(post string) string {
		var read string
		releaseOneScan(t, roll.database, "read the message's target", `select coalesce(target, 'none') from messages where id = $1::uuid`, []any{post}, &read)
		return read
	}
	mirrored := roll.comment(t, head, issue, "A second reply to A.", "btw", root, a)
	created := roll.eventKey(t, "comment.created", mirrored)
	roll.requireFirst(t, "the second reply to A", mirrored, a, releaseOneKeyed{key: mirrored + ":btw", mode: "btw", event: created, form: model.SendKeyFormMessage})
	edit, edited := roll.addMention(t, base, mirrored, b)
	roll.requireFirst(t, "the second reply to B", mirrored, b, releaseOneKeyed{key: mirrored + ":steer", mode: "steer", event: edit, edited: edited, form: model.SendKeyFormMessage})
	releaseOneExec(t, roll.database, "take A off the reply's mentions", `delete from comment_mentions where comment_id = $1::uuid and target = $2`, mirrored, "session:"+a)
	if got := target(mirrored); got != "session:"+b {
		t.Fatalf("the reply's message names the target %s once B is its one mention, want session:%s", got, b)
	}
	roll.requireRetry(t, base, "messages", "the second reply to B", mirrored, b, releaseOneKeyed{key: mirrored + ":aside", mode: "aside", event: edit, edited: edited, form: model.SendKeyFormMessage})
	hold := roll.listener.hold(func(string, string) bool { return true })
	roll.retry(t, base, "messages", "the base's Retry that is held", mirrored, b, "btw")
	roll.requireNumbers(t, "the second reply with B's third attempt held", mirrored,
		"1=session:"+a+"/1", "2=session:"+b+"/1", "3=session:"+b+"/2", "4=session:"+b+"/3")
	decoy := cut("with B's third attempt held")
	for _, by := range readers {
		past := roll.at(t, by, "comments", mirrored, decoy.cut)
		for _, want := range []string{releaseOnePastAttempt("session:"+b+"/2", "aside", "sent", b, false, "", ""), releaseOnePastAttempt("session:"+b+"/3", "", "", "", false, "", "")} {
			if !slices.Contains(past.Attempts, want) {
				t.Errorf("%s's comment read of the second reply at the cut %s gives the attempts %q, want %q among them", by.name, decoy.name, past.Attempts, want)
			}
		}
	}
	if held := releaseOneAttemptOf(t, roll.database, mirrored, "session:"+b, 3); held.State != model.DeliveryStatePending {
		t.Errorf("B's held third attempt reads %+v, want pending", held)
	}
	hold.Release()
	roll.awaitSettled(t, "B's third attempt", mirrored)
	releaseOneExec(t, roll.database, "put A back among the reply's mentions", `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1::uuid, 'session:' || $2::text, 'btw', $2::text)`, mirrored, a)
	if got := target(mirrored); got != "session:"+a {
		t.Fatalf("the reply's message names the target %s once A is back beside B, want session:%s", got, a)
	}
	roll.requireRetry(t, base, "messages", "the second reply to A again", mirrored, a, releaseOneKeyed{key: mirrored + ":steer", mode: "steer", event: created, edited: edited, form: model.SendKeyFormMessage})
	roll.markPhase(t, "the second reply")

	for _, asked := range []struct {
		by      releaseOneKeySide
		kind    string
		attempt int
		body    map[string]any
	}{
		{base, "messages", 3, map[string]any{"delivery": "aside"}},
		{head, "comments", 4, map[string]any{"delivery": "btw", "target": "session:" + a}},
	} {
		key, path := asReleaseOneKeyed(uuid.NewString()), "/api/v1/"+asked.kind+"/"+mirrored+"/deliveries"
		what := "the keyed Retry through " + asked.by.name + "'s " + asked.kind + " route"
		first := releaseOneCall(t, asked.by.process, http.MethodPost, path, asked.body, key)
		if first.status != http.StatusCreated {
			t.Errorf("%s answered %s, want 201", what, first)
			continue
		}
		roll.awaitSettled(t, what, mirrored)
		for _, by := range readers {
			again := releaseOneCall(t, by.process, http.MethodPost, path, asked.body, key)
			if again.status != http.StatusCreated || again.header.Get("Idempotency-Replayed") != "?1" {
				t.Errorf("%s asked again on %s answered %s (Idempotency-Replayed %q), want its 201 replayed", what, by.name, again, again.header.Get("Idempotency-Replayed"))
				continue
			}
			requireReleaseOneAudience(t, what+" asked again on "+by.name, again, mirrored, "session:"+a, asked.attempt)
		}
	}

	several := roll.comment(t, head, issue, "A reply to A and B.", "btw", root, a, b)
	roll.awaitSettled(t, "the reply to A and B", several)
	refused := releaseOneCall(t, base.process, http.MethodPost, "/api/v1/messages/"+several+"/deliveries", map[string]any{"delivery": "steer"}, asReleaseOnePerson())
	if refused.status != http.StatusNotFound || target(several) != "none" {
		t.Errorf("the base's message Retry of the reply to A and B answered %s with the target %s, want 404 and none", refused, target(several))
	}
	if numbers := roll.numbers(t, several); len(numbers) != 2 {
		t.Errorf("the reply to A and B holds the attempts %q after the refused Retry, want its two first ones", numbers)
	}

	before := cut("before the base's message edit")
	roll.edit(t, base, "messages", reply, "A reply to A, edited.")
	after := cut("after the base's message edit")
	for _, by := range readers {
		roll.requireAt(t, by, "comments", "the reply to A", reply, before, releaseOnePastPost{Body: "A reply to A.", Attempts: slices.Clone(toA), History: []string{}})
		roll.requireAt(t, by, "comments", "the reply to A", reply, after, releaseOnePastPost{Body: "A reply to A, edited.", Attempts: slices.Clone(toA), History: []string{"A reply to A."}})
	}
	requireReleaseOneStatus(t, "the base's message delete of the reply to A", releaseOneCall(t, base.process, http.MethodDelete, "/api/v1/messages/"+reply, nil, asReleaseOnePerson()), http.StatusOK)
	for _, by := range readers {
		for index, at := range []releaseOneCutRead{before, after, cut("after the base's message delete")} {
			roll.requireAt(t, by, "comments", "the deleted reply to A", reply, at, releaseOnePastPost{Deleted: true, Attempts: slices.Clone(toA), History: slices.Repeat([]string{""}, index)})
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
	roll.requireRetry(t, head, "comments", "the second reply to B, by a number the base's intent has across the post,", mirrored, b,
		releaseOneKeyed{key: mirrored + ":aside", mode: "aside", event: edit, edited: edited, duplicate: true, form: model.SendKeyFormMessage})
}
