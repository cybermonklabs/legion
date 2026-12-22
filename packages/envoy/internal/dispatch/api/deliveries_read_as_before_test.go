package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// readAsBeforeGolden is where TestTheDeliveriesOfACommentAndAMessageReadAsBefore holds what the
// base wrote for each delivery outcome, from this package's directory.
var readAsBeforeGolden = filepath.Join("testdata", "deliveries-read-as-before.json")

// readAsBeforeRewrite is the command that writes readAsBeforeGolden again.
const readAsBeforeRewrite = "go -C packages/envoy test -count=1 -run '^TestTheDeliveriesOfACommentAndAMessageReadAsBefore$' ./internal/dispatch/api -update"

// TestTheDeliveriesOfACommentAndAMessageReadAsBefore holds what a comment mention's and a
// targeted message's delivery reads say for each outcome of the outcome table of
// dispatch://INFRA-7343's plan (v9, W4) that this build's senders produce, to the bytes recorded
// at the base, before the change that moves those sends to the outbox's relay. For each outcome
// row it drives a write to that outcome through a stand-in listener, waits until no attempt is
// pending (awaitNoPendingAttempt), and holds the row's deliveries as GET
// /api/v1/issues/{key}/comments and GET /api/v2/issues/{key}/comments read them, or as GET
// /api/v1/messages/{id} and GET /api/v2/messages/{id} do, and the actor and the payload of every
// comment.delivery or message.delivery receipt of the post. It holds too the comment create's
// 201 answer and the comment.created payload of a role: mention whose lookup the listener did not
// answer, and of a session: mention whose lookup pinned its session; the second answer is held
// through requireTheSessionMentionAnswerAsRecorded. The reads' mentions are not held. The file's
// Retry rows (readAsBeforeRetries), a Retry's whole 201 answer for each outcome, recorded at the
// base, are TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled's to hold: a Retry's answer
// waits for the relay's settle notice, which this test's servers, relaying only in
// awaitNoPendingAttempt and hearing no notice (no testServerOptions.relay), never get.
//
// The outcome rows are driven with session: mentions and with role: mentions whose lookup the
// listener holds past the create's bound, so no row's outcome rests on a session the create's
// lookup pinned. Every comment is on an issue with no route, no claimant and no session credit,
// so no mention's resolution decides the comment's other routes (mentions_decide_routes).
//
// Rows of that table this build cannot produce, and so this test does not hold:
//   - a role_not_kept answer inside the role holder wait: the attempt stays pending for the
//     role's next holder, which is no settled outcome to read (the row past the wait is held);
//   - a transport failure that is a connection refused or reset, and an account token Dispatch
//     could not present: the first's text names the stand-in's address and the operating
//     system's words, which differ between runs, and every test server writes a live token file
//     (testEnvoyAccountTokenFile); the outage status, maybe_stored and the receipt timeout are
//     held;
//   - a mention an edit removed: no route of this build removes a comment_mentions row, so the
//     delivery sweep's settle of one (undeliverableMentionGone) has no write that leads to it;
//   - a document gone: this build's sweep cannot settle such an attempt, its owner being gone
//     (settleUndeliverable), so the attempt stays pending;
//   - an attempt a session's reply settled before its send: a session answers only an attempt
//     that names it, which is a pin the create's lookup made, and the head names no session on
//     an attempt until its relay sends it.
//
// Every value that differs between runs - an id, a time, an envelope Dispatch minted, an event id
// a write's answer names - is a placeholder of its own form, numbered within its entry
// (normalizeReadAsBefore, normalizeEventIDs), so a changed state, error text, field or field order
// still changes the entry.
// `go -C packages/envoy test -count=1 -run '^TestTheDeliveriesOfACommentAndAMessageReadAsBefore$' ./internal/dispatch/api -update`
// writes the file.
func TestTheDeliveriesOfACommentAndAMessageReadAsBefore(t *testing.T) {
	t.Parallel()
	steer := []string{"steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-connected":              {title: "connected", capabilities: steer},
		"s-role-holder":            {title: "role holder", capabilities: steer},
		"s-no-receiver":            {title: "no receiver", capabilities: steer, answer: readAsBeforeNoReceiver},
		"s-stopped":                {title: "stopped", capabilities: steer, registry: readAsBeforeStopped, answer: readAsBeforeAnswersStopped},
		"s-duplicate":              {title: "duplicate", capabilities: steer, answer: readAsBeforeDuplicate},
		"s-duplicate-stopped":      {title: "duplicate stopped", capabilities: steer, registry: readAsBeforeStopped, answer: readAsBeforeDuplicateStopped},
		"s-kept":                   {title: "kept", capabilities: steer, answer: readAsBeforeKept},
		"s-gone":                   {title: "gone", capabilities: steer, registry: readAsBeforeGone},
		"s-vanished":               {title: "vanished", capabilities: steer, answer: readAsBeforeNoLiveSession},
		"s-unkept":                 {title: "unkept", capabilities: steer, answer: readAsBeforeRoleNotKept},
		"s-outage":                 {title: "outage", capabilities: steer, answer: readAsBeforeOutage},
		"s-maybe-stored":           {title: "maybe stored", capabilities: steer, answer: readAsBeforeMaybeStored},
		"s-mode-refused":           {title: "mode refused", capabilities: steer, answer: readAsBeforeModeRefused},
		"s-btw-only":               {title: "btw only", capabilities: []string{"btw"}},
		"s-other":                  {title: "other", capabilities: steer, answer: readAsBeforeOtherAnswer},
		"s-comment-deleted":        {title: "comment deleted", capabilities: steer},
		"s-superseded":             {title: "superseded", capabilities: steer},
		"s-message-deleted":        {title: "message deleted", capabilities: steer},
		"s-message-retried":        {title: "message retried", capabilities: steer, answer: readAsBeforeOncePerKey},
		"s-connected-only-gone":    {title: "connected only gone", capabilities: steer, registry: readAsBeforeGone},
		"s-connected-only-stopped": {title: "connected only stopped", capabilities: steer, registry: readAsBeforeStopped, answer: readAsBeforeAnswersStopped},
	}, map[string]string{
		"mention-holder": "s-role-holder", "message-holder": "s-role-holder",
		"mention-kept": "s-kept", "message-kept": "s-kept",
		"mention-unkept": "s-unkept", "message-unkept": "s-unkept",
	})
	rig := newReadAsBeforeRig(t, "GLD", listener, nil)
	var rows []readAsBeforeRow
	comment := func(name, target string) (string, *httptest.ResponseRecorder) {
		t.Helper()
		var id string
		var created *httptest.ResponseRecorder
		if strings.HasPrefix(target, "role:") {
			id, created = rig.unansweredMention(t, name, target)
		} else {
			id, created = rig.mention(t, name, target)
		}
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, comment: id})
		return id, created
	}
	message := func(name, session string, input map[string]any) {
		t.Helper()
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, message: rig.directMessage(t, name, session, input)})
	}
	roleMessage := func(name, target string) {
		t.Helper()
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, message: rig.issueMessage(t, name, target)})
	}

	sessionMention, sessionAnswer := comment("a mention answered 200 connected", "session:s-connected")
	roleMention, roleAnswer := comment("a role mention whose holder answered 200 connected", "role:mention-holder")
	comment("a mention answered 200 no_receiver", "session:s-no-receiver")
	comment("a mention of a stopped session answered 200 stopped", "session:s-stopped")
	comment("a mention answered 200 duplicate", "session:s-duplicate")
	comment("a mention of a stopped session answered 200 duplicate", "session:s-duplicate-stopped")
	comment("a role mention answered 202 kept by the role-marked send", "role:mention-kept")
	comment("a mention of a session the listener has no record of, past the take-over window", "session:s-gone")
	comment("a mention whose send the listener answered 404 no live session, past the take-over window", "session:s-vanished")
	comment("a mention answered a listener outage 503, past the take-over window", "session:s-outage")
	comment("a mention answered 503 maybe_stored, past the take-over window", "session:s-maybe-stored")
	comment("a mention answered 403 for its delivery mode", "session:s-mode-refused")
	comment("a mention of a session that does not advertise its delivery mode", "session:s-btw-only")
	comment("a mention answered 400 by the listener", "session:s-other")

	// role_not_kept past the role holder wait: the attempt is an hour old when its send is
	// answered, so it settles failed rather than waiting for the role's next holder.
	{
		const name = "a role mention answered 404 role_not_kept past the role holder wait"
		release := listener.holdLookups(t, listenerLookupPath("role:mention-unkept"))
		id, _ := rig.mention(t, name, "role:mention-unkept")
		ageAttemptPastTheRoleHolderWait(t, rig.database, "comment_deliveries", "comment_id", id)
		release()
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, comment: id})
	}
	// A comment deleted before its mention's send: the lookup is held until the delete has
	// committed, so nothing is sent and the delete settles the attempt.
	{
		const name = "a mention whose comment was deleted before its send"
		release := listener.holdLookups(t, listenerLookupPath("session:s-comment-deleted"))
		id, _ := rig.mention(t, name, "session:s-comment-deleted")
		rig.deleteAs(t, "/api/v1/comments/"+id)
		release()
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, comment: id})
	}
	// An older attempt a Retry's attempt delivered: the comment's attempt 1 waits on its
	// session's lane behind an earlier comment whose send the listener holds, and another person's
	// Retry (bob's, of alice's comment) opens attempt 2, which is sent, its receipt naming bob;
	// attempt 1 then settles superseded.
	{
		const name = "a mention's older attempt whose mention a Retry's attempt delivered"
		const holder = "An earlier comment that holds the superseded session's lane."
		releaseLane := listener.stall(t, holder, 0)
		rig.mention(t, holder, "session:s-superseded")
		id, _ := rig.mention(t, name, "session:s-superseded")
		retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+id+"/deliveries",
			map[string]any{"delivery": "steer"}, "bob")
		if retried.Code != http.StatusCreated {
			t.Fatalf("retry the mention: status=%d body=%s", retried.Code, retried.Body.String())
		}
		releaseLane()
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, comment: id})
	}

	message("a direct message answered 200 connected", "s-connected", nil)
	roleMessage("a role message whose holder answered 200 connected", "role:message-holder")
	message("a direct message answered 200 no_receiver", "s-no-receiver", nil)
	message("a direct message to a stopped session answered 200 stopped", "s-stopped", nil)
	message("a direct message answered 200 duplicate", "s-duplicate", nil)
	message("a direct message to a stopped session answered 200 duplicate", "s-duplicate-stopped", nil)
	roleMessage("a role message answered 202 kept by the role-marked send", "role:message-kept")
	message("a direct message to a session the listener has no record of, queued by Dispatch itself", "s-gone", nil)
	message("a direct message whose send the listener answered 404 no live session, queued by Dispatch itself", "s-vanished", nil)
	message("a direct message asking for a running session the listener has no record of, past the take-over window",
		"s-connected-only-gone", map[string]any{"connected_only": true})
	message("a direct message answered a listener outage 503, past the take-over window", "s-outage", nil)
	message("a direct message answered 503 maybe_stored, past the take-over window", "s-maybe-stored", nil)
	message("a direct message answered 403 for its delivery mode", "s-mode-refused", nil)
	message("a direct message to a session that does not advertise its delivery mode", "s-btw-only", nil)
	message("a direct message asking for a running session answered 409 the session is stopped",
		"s-connected-only-stopped", map[string]any{"connected_only": true})
	message("a direct message answered 400 by the listener", "s-other", nil)

	{
		const name = "a role message answered 404 role_not_kept past the role holder wait"
		release := listener.holdLookups(t, listenerLookupPath("role:message-unkept"))
		answered := rig.issueMessageInBackground(t, name, "role:message-unkept")
		id := rig.messageWithFirstAttempt(t, name, false)
		ageAttemptPastTheRoleHolderWait(t, rig.database, "comment_deliveries", "comment_id", id)
		release()
		rig.requireMessageCreated(t, name, id, testwait.Receive(t, "the message "+name+" to answer", answered))
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, message: id})
	}
	{
		const name = "an issue message deleted before its send"
		release := listener.holdLookups(t, listenerLookupPath("session:s-message-deleted"))
		answered := rig.issueMessageInBackground(t, name, "session:s-message-deleted")
		id := rig.messageWithFirstAttempt(t, name, false)
		rig.deleteAs(t, "/api/v1/messages/"+id)
		release()
		rig.requireMessageCreated(t, name, id, testwait.Receive(t, "the message "+name+" to answer", answered))
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, message: id})
	}
	// An older attempt beside a Retry's of the same mode: attempt 1's send is held at the
	// listener under its claim while another person's Retry (bob's, of alice's message) opens
	// attempt 2 and sends it, under the same key, its receipt naming bob; attempt 1's send then
	// lands as the repeat it is.
	{
		const name = "a message's older attempt sent after a Retry's attempt of the same mode landed"
		releaseFirst := listener.stall(t, name, 1)
		answered := rig.issueMessageInBackground(t, name, "session:s-message-retried")
		id := rig.messageWithFirstAttempt(t, name, true)
		retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+id+"/deliveries",
			map[string]any{"delivery": "steer"}, "bob")
		if retried.Code != http.StatusCreated {
			t.Fatalf("retry the message: status=%d body=%s", retried.Code, retried.Body.String())
		}
		releaseFirst()
		rig.requireMessageCreated(t, name, id, testwait.Receive(t, "the message "+name+" to answer", answered))
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, message: id})
	}

	// A receipt timeout: the listener holds the send unanswered until the listener client's
	// window, on the server's fake clock, ends it.
	//
	// A rig of its own for each of the two rows, each with a stand-in of its own. The relay makes
	// a lookup of its own before every send, and on a fake that stands still a lookup armed while
	// another row's send is held carries the very deadline that held send was taken under: the
	// step that ends the held send would end that lookup too, and the row would record the
	// lookup's window rather than the send's (stepListenerWaits, dispatch://INFRA-7343). One row
	// to a rig leaves no held send of another row's for a lookup to share a deadline with.
	silentMessage := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-silent": {title: "silent", capabilities: steer, answer: readAsBeforeSilent},
	}, nil)
	messageTimeouts := newReadAsBeforeRig(t, "SIL", silentMessage, clocktest.New(time.Now()))
	{
		const name = "a direct message whose send the listener never answered, past the take-over window"
		answered := messageTimeouts.inBackground(t, http.MethodPost, "/api/v1/agents/s-silent/messages",
			map[string]any{"body": name, "delivery": "steer"})
		created := answerWhileCallsAreHeld(t, messageTimeouts.clock, &silentMessage.calls, answered)
		rows = append(rows, readAsBeforeRow{name: name, rig: messageTimeouts, message: messageTimeouts.createdMessage(t, name, created)})
	}
	silentMention := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-silent": {title: "silent", capabilities: steer, answer: readAsBeforeSilent},
	}, nil)
	mentionTimeouts := newReadAsBeforeRig(t, "SILM", silentMention, clocktest.New(time.Now()))
	{
		const name = "a mention whose send the listener never answered, past the take-over window"
		id, _ := mentionTimeouts.mention(t, name, "session:s-silent")
		rows = append(rows, readAsBeforeRow{name: name, rig: mentionTimeouts, comment: id})
	}

	// A server with no listener configured.
	unconfigured := newReadAsBeforeRig(t, "OFF", nil, nil)
	{
		const name = "a mention on a server with no listener configured"
		id, _ := unconfigured.mention(t, name, "session:s-nowhere")
		rows = append(rows, readAsBeforeRow{name: name, rig: unconfigured, comment: id})
	}
	{
		const name = "an issue message to a session on a server with no listener configured"
		rows = append(rows, readAsBeforeRow{name: name, rig: unconfigured, message: unconfigured.issueMessage(t, name, "session:s-nowhere")})
	}

	for _, settled := range []*readAsBeforeRig{rig, messageTimeouts, mentionTimeouts, unconfigured} {
		awaitNoPendingAttempt(t, settled)
	}
	assertReadAsBeforeIntentStates(t, rows)

	var entries []readAsBeforeEntry
	reads := map[*readAsBeforeRig]readAsBeforeCommentReads{}
	for _, row := range rows {
		if _, read := reads[row.rig]; !read {
			reads[row.rig] = row.rig.commentReads(t)
		}
		entry := readAsBeforeEntry{name: row.name, bytes: encodeReadAsBefore(t, row.read(t, reads[row.rig]))}
		if row.message != "" {
			entry.compare = requireTheMessageRowAsRecorded
		}
		entries = append(entries, entry)
	}
	entries = append(entries,
		readAsBeforeEntry{
			name:  "the comment create's 201 answer for a role mention whose lookup the listener did not answer",
			bytes: encodeReadAsBefore(t, readAsBeforeShape{Row: "the comment create's 201 answer for a role mention whose lookup the listener did not answer", Body: roleAnswer.Body.Bytes()}),
		},
		readAsBeforeEntry{
			name:  "the comment.created payload of a role mention whose lookup the listener did not answer",
			bytes: encodeReadAsBefore(t, readAsBeforeShape{Row: "the comment.created payload of a role mention whose lookup the listener did not answer", Body: commentCreatedPayload(t, rig.database, roleMention)}),
		},
		readAsBeforeEntry{
			name:  "the comment.created payload of a session mention whose lookup pinned its session",
			bytes: encodeReadAsBefore(t, readAsBeforeShape{Row: "the comment.created payload of a session mention whose lookup pinned its session", Body: commentCreatedPayload(t, rig.database, sessionMention)}),
		},
		readAsBeforeEntry{
			name:    "the comment create's 201 answer for a session mention whose lookup pinned its session",
			bytes:   encodeReadAsBefore(t, readAsBeforeShape{Row: "the comment create's 201 answer for a session mention whose lookup pinned its session", Body: sessionAnswer.Body.Bytes()}),
			compare: requireTheSessionMentionAnswerAsRecorded,
		},
	)

	if *updateFixtures {
		var file bytes.Buffer
		file.WriteString("[\n")
		for index, entry := range entries {
			if index > 0 {
				file.WriteString(",\n")
			}
			file.WriteString("  ")
			file.Write(entry.bytes)
		}
		file.WriteString("\n]\n")
		if err := os.WriteFile(readAsBeforeGolden, file.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", readAsBeforeGolden)
		return
	}
	recorded, err := os.ReadFile(readAsBeforeGolden)
	if err != nil {
		t.Fatalf("read %s (%s writes it): %v", readAsBeforeGolden, readAsBeforeRewrite, err)
	}
	var held []json.RawMessage
	if err := json.Unmarshal(recorded, &held); err != nil {
		t.Fatalf("decode %s: %v", readAsBeforeGolden, err)
	}
	heldNames := make([]string, 0, len(held))
	byName := make(map[string][]byte, len(held))
	for _, raw := range held {
		var named struct {
			Row string `json:"row"`
		}
		if err := json.Unmarshal(raw, &named); err != nil {
			t.Fatalf("decode an entry of %s: %v", readAsBeforeGolden, err)
		}
		heldNames = append(heldNames, named.Row)
		byName[named.Row] = raw
	}
	gotNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		gotNames = append(gotNames, entry.name)
	}
	// The Retry rows are the answers test's to hold, as the doc comment says.
	expected := slices.DeleteFunc(slices.Clone(heldNames), func(name string) bool {
		return slices.ContainsFunc(readAsBeforeRetries(), func(retry readAsBeforeRetry) bool { return retry.name == name })
	})
	if len(expected) != len(heldNames)-len(readAsBeforeRetries()) {
		t.Fatalf("%s holds the rows %q, which lack a Retry row of %+v", readAsBeforeGolden, heldNames, readAsBeforeRetries())
	}
	if !slices.Equal(expected, gotNames) {
		t.Fatalf("%s holds the rows %q besides its Retry rows, and this run read the rows %q", readAsBeforeGolden, expected, gotNames)
	}
	for _, entry := range entries {
		if entry.compare != nil {
			entry.compare(t, byName[entry.name], entry.bytes)
			continue
		}
		if !bytes.Equal(byName[entry.name], entry.bytes) {
			t.Errorf("%q reads otherwise than %s recorded it at the base:\nrecorded: %s\nread:     %s",
				entry.name, readAsBeforeGolden, byName[entry.name], entry.bytes)
		}
	}
}

// readAsBeforeRetry is one Retry row of the golden file: the base's 201 answer to a Retry, made
// once its post's attempt 1 had settled, of a session mention (mention) or of a direct message,
// to session.
type readAsBeforeRetry struct {
	name    string
	session string
	mention bool
}

// readAsBeforeRetries are the Retry rows, by the outcome each Retry's attempt settled to at the
// base: sent for a running session, queued for a stopped one, failed for one that does not
// advertise the mode. Each name is the row's name in the golden file.
func readAsBeforeRetries() []readAsBeforeRetry {
	return []readAsBeforeRetry{
		{name: "a Retry's 201 answer for a mention answered 200 connected", session: "s-connected", mention: true},
		{name: "a Retry's 201 answer for a mention of a stopped session answered 200 stopped", session: "s-stopped", mention: true},
		{name: "a Retry's 201 answer for a mention of a session that does not advertise its delivery mode", session: "s-btw-only", mention: true},
		{name: "a Retry's 201 answer for a direct message answered 200 connected", session: "s-connected"},
		{name: "a Retry's 201 answer for a direct message to a stopped session answered 200 stopped", session: "s-stopped"},
		{name: "a Retry's 201 answer for a direct message to a session that does not advertise its delivery mode", session: "s-btw-only"},
	}
}

// awaitNoPendingAttempt runs the outbox's relay over rig's database until no delivery attempt and
// no delivery intent of the posts rig wrote is pending (dispatch://INFRA-7343, plan v9 W4).
// Intents that back off on transport or take-over retries are aged past their retry window and
// made due on each poll so every outcome row reaches its settled state promptly without waiting
// 24 hours on wall time.
func awaitNoPendingAttempt(t *testing.T, rig *readAsBeforeRig) {
	t.Helper()
	if rig.served == nil {
		t.Fatal("readAsBeforeRig has no server to relay delivery intents")
	}
	requireRelay(t, rig.served)
	outboxClock := clocktest.New(time.Now())
	deps := outbox.Deps{
		Store:   rig.database,
		Broker:  events.NewBroker(),
		Listen:  rig.database.Pool.Listener,
		Intents: rig.served.background().RelayIntent,
		Clock:   outboxClock,
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(deps).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
	allPosts := slices.Concat(rig.comments, rig.messages)
	testwait.Until(t, "no delivery attempt or intent of the rig's posts to be pending", func() (string, bool) {
		if rig.clock != nil {
			stepListenerWaits(rig.clock, &rig.listener.calls)
		}
		// Advance any pending intent that has already been tried once past the 24-hour retry
		// bound, and its first try past the listener take-over window, and make it due, so
		// transport and take-over retries settle to their final state.
		if _, err := rig.database.Pool.Exec(context.Background(), `
			update delivery_intents
			set created_at = created_at - interval '25 hours',
			    first_tried_at = first_tried_at - interval '25 hours',
			    next_attempt_at = now()
			where post_id = any($1::uuid[])
			  and state = 'pending'
			  and attempt_count >= 1
			  and next_attempt_at is not null
		`, allPosts); err != nil {
			t.Fatalf("advance backed-off delivery intents: %v", err)
		}
		outboxClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return now, false
			}
			return slices.MaxFunc(armed, func(a, b time.Time) int { return a.Compare(b) }), true
		})
		var pending, unattempted, pendingIntents int
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select
				(select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and state = 'pending'),
				(select count(*) from unnest($1::uuid[]) as c(id)
				 where not exists (select from comment_deliveries d where d.comment_id = c.id)),
				(select count(*) from delivery_intents where post_id = any($1::uuid[]) and state = 'pending')
		`, allPosts).Scan(&pending, &unattempted, &pendingIntents); err != nil {
			t.Fatalf("read the rig's pending attempts: %v", err)
		}
		return fmt.Sprintf("%d attempts pending, %d posts with no attempt, %d intents pending", pending, unattempted, pendingIntents),
			pending == 0 && unattempted == 0 && pendingIntents == 0
	})
}

// assertReadAsBeforeIntentStates checks delivery_intents.state per outcome row outside the golden
// file (dispatch://INFRA-7343, plan v9 requirement trace R2: "the listener's answer sets the
// intent's state").
func assertReadAsBeforeIntentStates(t *testing.T, rows []readAsBeforeRow) {
	t.Helper()
	wantStates := map[string][]string{
		"a mention answered 200 connected":                                                                       {model.IntentSent},
		"a role mention whose holder answered 200 connected":                                                     {model.IntentSent},
		"a mention answered 200 no_receiver":                                                                     {model.IntentSent},
		"a mention of a stopped session answered 200 stopped":                                                    {model.IntentQueued},
		"a mention answered 200 duplicate":                                                                       {model.IntentSent},
		"a mention of a stopped session answered 200 duplicate":                                                  {model.IntentQueued},
		"a role mention answered 202 kept by the role-marked send":                                               {model.IntentKept},
		"a mention of a session the listener has no record of, past the take-over window":                        {model.IntentFailed},
		"a mention whose send the listener answered 404 no live session, past the take-over window":              {model.IntentFailed},
		"a mention answered a listener outage 503, past the take-over window":                                    {model.IntentFailed},
		"a mention answered 503 maybe_stored, past the take-over window":                                         {model.IntentFailed},
		"a mention answered 403 for its delivery mode":                                                           {model.IntentFailed},
		"a mention of a session that does not advertise its delivery mode":                                       {model.IntentFailed},
		"a mention answered 400 by the listener":                                                                 {model.IntentFailed},
		"a role mention answered 404 role_not_kept past the role holder wait":                                    {model.IntentFailed},
		"a mention whose comment was deleted before its send":                                                    {model.IntentFailed},
		"a mention's older attempt whose mention a Retry's attempt delivered":                                    {model.IntentRefused, model.IntentSent},
		"a direct message answered 200 connected":                                                                {model.IntentSent},
		"a role message whose holder answered 200 connected":                                                     {model.IntentSent},
		"a direct message answered 200 no_receiver":                                                              {model.IntentSent},
		"a direct message to a stopped session answered 200 stopped":                                             {model.IntentQueued},
		"a direct message answered 200 duplicate":                                                                {model.IntentSent},
		"a direct message to a stopped session answered 200 duplicate":                                           {model.IntentQueued},
		"a role message answered 202 kept by the role-marked send":                                               {model.IntentKept},
		"a direct message to a session the listener has no record of, queued by Dispatch itself":                 {model.IntentQueued},
		"a direct message whose send the listener answered 404 no live session, queued by Dispatch itself":       {model.IntentQueued},
		"a direct message asking for a running session the listener has no record of, past the take-over window": {model.IntentFailed},
		"a direct message answered a listener outage 503, past the take-over window":                             {model.IntentFailed},
		"a direct message answered 503 maybe_stored, past the take-over window":                                  {model.IntentFailed},
		"a direct message answered 403 for its delivery mode":                                                    {model.IntentFailed},
		"a direct message to a session that does not advertise its delivery mode":                                {model.IntentFailed},
		"a direct message asking for a running session answered 409 the session is stopped":                      {model.IntentFailed},
		"a direct message answered 400 by the listener":                                                          {model.IntentFailed},
		"a role message answered 404 role_not_kept past the role holder wait":                                    {model.IntentFailed},
		"an issue message deleted before its send":                                                               {model.IntentFailed},
		"a message's older attempt sent after a Retry's attempt of the same mode landed":                         {model.IntentSent, model.IntentSent},
		"a direct message whose send the listener never answered, past the take-over window":                     {model.IntentFailed},
		"a mention whose send the listener never answered, past the take-over window":                            {model.IntentFailed},
		"a mention on a server with no listener configured":                                                      {model.IntentFailed},
		"an issue message to a session on a server with no listener configured":                                  {model.IntentFailed},
	}
	for _, row := range rows {
		want, ok := wantStates[row.name]
		if !ok {
			t.Errorf("no expected delivery_intents.state declared for row %q", row.name)
			continue
		}
		postID := row.comment
		if postID == "" {
			postID = row.message
		}
		intents := intentsOf(t, row.rig.database, postID)
		got := make([]string, len(intents))
		for i, intent := range intents {
			got[i] = intent.State
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: delivery_intents.state = %v, want %v", row.name, got, want)
		}
	}
}

// requireTheSessionMentionAnswerAsRecorded holds the comment create's 201 answer for a session:
// mention whose lookup pinned its session, read is the entry this run read, to recorded, the
// entry the base recorded: at the base byte for byte.
//
// Step W3 of dispatch://INFRA-7343's plan changes this helper, and only it: from W3 a mention's
// attempt names no session until the relay sends it (spec v5), so the helper compares read with
// recorded's deliveries[].session_id set to null, the one field that changes, and every other
// byte as recorded; the golden file stays as the base recorded it.
func requireTheSessionMentionAnswerAsRecorded(t *testing.T, recorded, read []byte) {
	t.Helper()
	at := bytes.Index(recorded, []byte(`"deliveries":`))
	if at < 0 {
		t.Fatalf("%s holds no deliveries member in the session mention answer", readAsBeforeGolden)
	}
	want := append(append([]byte(nil), recorded[:at]...),
		bytes.Replace(recorded[at:], []byte(`"session_id": "s-connected"`), []byte(`"session_id": null`), 1)...)
	if !bytes.Equal(want, read) {
		t.Errorf("the comment create's 201 answer for a session mention reads otherwise than %s recorded it at the base (with deliveries[].session_id null):\nwant: %s\nread: %s",
			readAsBeforeGolden, want, read)
	}
}

// ageAttemptPastTheRoleHolderWait moves the creation of attempt 1 of the post id names in table
// (comment_deliveries by comment_id) back past roleHolderWait:
// a role_not_kept answer to its send then settles it failed, as an attempt that old is, rather
// than leaving it pending for the role's next holder (intentShouldRetry, which judges the wait
// against the attempt's created_at).
func ageAttemptPastTheRoleHolderWait(t *testing.T, database *store.Store, table, column, id string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update `+table+` set created_at = created_at - make_interval(secs => $2)
		where `+column+` = $1 and attempt = 1
	`, id, (roleHolderWait + time.Minute).Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age attempt 1 of %s past the role holder wait: %v (%d rows)", id, err, tag.RowsAffected())
	}
}

// readAsBeforeRow is one outcome row: its name, the rig it was driven on, and the comment or
// the message whose deliveries it reads.
type readAsBeforeRow struct {
	name             string
	rig              *readAsBeforeRig
	comment, message string
}

// readAsBeforeDeliveries is a row's entry in the golden file: its deliveries as the v1 and the v2
// read give them, and each of its receipts' actor and payload, oldest attempt first.
type readAsBeforeDeliveries struct {
	Row      string            `json:"row"`
	V1       json.RawMessage   `json:"v1_deliveries"`
	V2       json.RawMessage   `json:"v2_deliveries"`
	Receipts []json.RawMessage `json:"receipts"`
}

// readAsBeforeShape is the golden file's entry of a write's answer or an event's payload.
type readAsBeforeShape struct {
	Row  string          `json:"row"`
	Body json.RawMessage `json:"body"`
}

// readAsBeforeEntry is one entry of the golden file as this run encoded it, and compare, where
// it is set, the helper that holds it to the entry recorded; nil is byte for byte.
type readAsBeforeEntry struct {
	name    string
	bytes   []byte
	compare func(t *testing.T, recorded, read []byte)
}

// read is the row's entry: the deliveries of its comment as reads (the issue's comment lists)
// give them, or of its message as its reads give them, and its receipts.
func (row readAsBeforeRow) read(t *testing.T, reads readAsBeforeCommentReads) readAsBeforeDeliveries {
	t.Helper()
	entry := readAsBeforeDeliveries{Row: row.name}
	if row.comment != "" {
		entry.V1, entry.V2 = reads.v1[row.comment], reads.v2[row.comment]
		if entry.V1 == nil || entry.V2 == nil {
			t.Fatalf("%s: comment %s is missing from the issue's comment lists", row.name, row.comment)
		}
		entry.Receipts = readAsBeforeReceipts(t, row.rig.database, "comment.delivery", "comment_id", row.comment)
		return entry
	}
	entry.V1 = readDecoded[struct {
		Message struct {
			Deliveries json.RawMessage `json:"deliveries"`
		} `json:"message"`
	}](t, row.rig.handler, "/api/v1/messages/"+row.message).Message.Deliveries
	entry.V2 = readDecoded[struct {
		Deliveries json.RawMessage `json:"deliveries"`
	}](t, row.rig.handler, "/api/v2/messages/"+row.message).Deliveries
	entry.Receipts = readAsBeforeMessageReceipts(t, row.rig.database, row.message)
	return entry
}

// readAsBeforeMessageReceipts is the receipts of a message route's post, oldest attempt first, in
// the keys the base's message.delivery receipts were recorded in. Release 1 appends no message.*
// event: each attempt's receipt is its comment's comment.delivery, which carries every fact a
// message receipt carried but the session's title. Its payload is read with message_id for
// comment_id, "" for a session_id that names no session, and without the keys only a comment
// receipt has.
func readAsBeforeMessageReceipts(t *testing.T, database *store.Store, id string) []json.RawMessage {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select jsonb_build_object('actor', actor, 'payload',
			(payload - 'comment_id' - 'ask_id' - 'reply_id' - 'direct_session_id')
			|| jsonb_build_object('message_id', payload -> 'comment_id', 'session_id',
				case when jsonb_typeof(payload -> 'session_id') = 'string' then payload -> 'session_id' else to_jsonb(''::text) end))::text
		from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = $1
		order by (payload ->> 'attempt')::int, id
	`, id)
	if err != nil {
		t.Fatalf("read the comment.delivery receipts of %s: %v", id, err)
	}
	payloads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (json.RawMessage, error) {
		var payload string
		err := row.Scan(&payload)
		return json.RawMessage(payload), err
	})
	if err != nil {
		t.Fatalf("read the comment.delivery receipts of %s: %v", id, err)
	}
	return append([]json.RawMessage{}, payloads...)
}

// readAsBeforeReceiptTitle is the title member of a receipt payload as the golden file holds it.
var readAsBeforeReceiptTitle = regexp.MustCompile(`(?m)^[ \t]*"title": "[^"\n]*",\n`)

// requireTheMessageRowAsRecorded holds a message row's entry to the one recorded at the base, but
// for its receipts' title, which no comment.delivery receipt carries (readAsBeforeMessageReceipts):
// its deliveries as the message routes read them, and every other fact of each receipt, byte for
// byte.
func requireTheMessageRowAsRecorded(t *testing.T, recorded, read []byte) {
	t.Helper()
	if want := readAsBeforeReceiptTitle.ReplaceAll(recorded, nil); !bytes.Equal(want, read) {
		t.Errorf("the message row reads otherwise than %s recorded it at the base (receipts read without their title):\nwant: %s\nread: %s",
			readAsBeforeGolden, want, read)
	}
}

// readAsBeforeCommentReads is the deliveries of every comment of a rig's issue, by comment id, as
// the v1 and the v2 comment lists give them.
type readAsBeforeCommentReads struct {
	v1, v2 map[string]json.RawMessage
}

// commentReads reads the rig's issue's comments through both lists.
func (rig *readAsBeforeRig) commentReads(t *testing.T) readAsBeforeCommentReads {
	t.Helper()
	type listed struct {
		ID         string          `json:"id"`
		Deliveries json.RawMessage `json:"deliveries"`
	}
	reads := readAsBeforeCommentReads{v1: map[string]json.RawMessage{}, v2: map[string]json.RawMessage{}}
	for _, comment := range readDecoded[[]listed](t, rig.handler, "/api/v1/issues/"+rig.issue+"/comments") {
		reads.v1[comment.ID] = comment.Deliveries
	}
	for _, comment := range readDecoded[struct {
		Items []listed `json:"items"`
	}](t, rig.handler, "/api/v2/issues/"+rig.issue+"/comments?limit=200").Items {
		reads.v2[comment.ID] = comment.Deliveries
	}
	return reads
}

// readDecoded reads target as alice and decodes its 200 answer.
func readDecoded[T any](t *testing.T, handler http.Handler, target string) T {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return decodeBody[T](t, response)
}

// readAsBeforeReceipts is the actor and the payload of every receipt of eventType whose field
// names id, as the event log stores them, oldest attempt first.
func readAsBeforeReceipts(t *testing.T, database *store.Store, eventType, field, id string) []json.RawMessage {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select jsonb_build_object('actor', actor, 'payload', payload)::text from events
		where type = $1 and payload ->> $2 = $3
		order by (payload ->> 'attempt')::int, id
	`, eventType, field, id)
	if err != nil {
		t.Fatalf("read the %s receipts of %s: %v", eventType, id, err)
	}
	payloads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (json.RawMessage, error) {
		var payload string
		err := row.Scan(&payload)
		return json.RawMessage(payload), err
	})
	if err != nil {
		t.Fatalf("read the %s receipts of %s: %v", eventType, id, err)
	}
	return append([]json.RawMessage{}, payloads...)
}

// commentCreatedPayload is the payload of commentID's comment.created event, as the event log
// stores it.
func commentCreatedPayload(t *testing.T, database *store.Store, commentID string) json.RawMessage {
	t.Helper()
	var payload string
	if err := database.Pool.QueryRow(context.Background(), `
		select payload::text from events where type = 'comment.created' and payload ->> 'id' = $1
	`, commentID).Scan(&payload); err != nil {
		t.Fatalf("read the comment.created payload of %s: %v", commentID, err)
	}
	return json.RawMessage(payload)
}

// encodeReadAsBefore is entry as the golden file holds it: indented under the file's array, HTML
// left as it is, every value that differs between runs a placeholder (normalizeReadAsBefore,
// normalizeEventIDs), and each comment attempt without the members release 1 adds to it
// (withoutReleaseOneDeliveryMembers).
func encodeReadAsBefore(t *testing.T, entry any) []byte {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("  ", "  ")
	if err := encoder.Encode(entry); err != nil {
		t.Fatalf("encode a golden entry: %v", err)
	}
	return normalizeEventIDs(normalizeReadAsBefore(withoutReleaseOneDeliveryMembers(bytes.TrimSuffix(encoded.Bytes(), []byte("\n")))))
}

// releaseOneDeliveryMembers are the members release 1 adds to a comment's delivery attempt, each
// optional (commentDeliveryFields in packages/contracts), which the base never answered for one.
var releaseOneDeliveryMembers = []string{
	`"requested_by":`, `"accepted_at":`, `"accepted_as":`, `"withdrawn_at":`, `"urgency":`, `"connected_only":`, `"command_outcome":`,
}

// withoutReleaseOneDeliveryMembers is encoded, an entry as encodeReadAsBefore indents it, without
// release 1's members of each comment attempt - an object whose first member is comment_id - so
// the attempt is compared with the base's on the members the base answered. A message's attempt,
// which answered those members at the base already, keeps them.
func withoutReleaseOneDeliveryMembers(encoded []byte) []byte {
	lines := strings.Split(string(encoded), "\n")
	kept := make([]string, 0, len(lines))
	attempt := ""
	for index := 0; index < len(lines); index++ {
		line := lines[index]
		trimmed := strings.TrimLeft(line, " ")
		indent := line[:len(line)-len(trimmed)]
		switch {
		case strings.HasPrefix(trimmed, `"comment_id":`):
			attempt = indent
		case attempt != "" && len(indent) < len(attempt):
			attempt = ""
		}
		if attempt == "" || indent != attempt || !slices.ContainsFunc(releaseOneDeliveryMembers, func(member string) bool {
			return strings.HasPrefix(trimmed, member)
		}) {
			kept = append(kept, line)
			continue
		}
		if strings.HasSuffix(trimmed, "{") || strings.HasSuffix(trimmed, "[") {
			for index+1 < len(lines) {
				index++
				if next := lines[index]; strings.HasPrefix(next, indent) && !strings.HasPrefix(next, indent+" ") {
					break
				}
			}
		}
		if index+1 < len(lines) && strings.HasPrefix(strings.TrimLeft(lines[index+1], " "), "}") && len(kept) > 0 {
			kept[len(kept)-1] = strings.TrimSuffix(kept[len(kept)-1], ",")
		}
	}
	return []byte(strings.Join(kept, "\n"))
}

// readAsBeforeEventIDs matches the event_ids list of a write's write_recipients as the encoder
// indents it, the list's contents being its one group, and readAsBeforeNumber each id in it.
var (
	readAsBeforeEventIDs = regexp.MustCompile(`"event_ids": \[([^\]]*)\]`)
	readAsBeforeNumber   = regexp.MustCompile(`\d+`)
)

// normalizeEventIDs replaces each id of an event_ids list in encoded with its place among the
// entry's distinct event ids, in order of first appearance: an id of the events table counts every
// event any earlier write of the run appended, so it differs from one run, and one build, to the
// next, while the list's length, its order and which of its ids recur are the write's own.
func normalizeEventIDs(encoded []byte) []byte {
	places := map[string]int{}
	return readAsBeforeEventIDs.ReplaceAllFunc(encoded, func(list []byte) []byte {
		return readAsBeforeNumber.ReplaceAllFunc(list, func(id []byte) []byte {
			place, seen := places[string(id)]
			if !seen {
				place = len(places) + 1
				places[string(id)] = place
			}
			return fmt.Appendf(nil, "%d", place)
		})
	})
}

// readAsBeforeVarying matches, in an encoded entry, each value that differs from one run to the
// next, the value alone being the one group that matched: a uuid (a post's id), the 32 hex digits
// of an envelope Dispatch minted itself (contracts.MessageEnvelope), and a time in RFC 3339.
var readAsBeforeVarying = regexp.MustCompile(`([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})` +
	`|\b([0-9a-f]{32})\b` +
	`|(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))`)

// readAsBeforeVaryingKinds is the kind of value each group of readAsBeforeVarying matches.
var readAsBeforeVaryingKinds = []string{1: "uuid", 2: "envelope", 3: "time"}

// normalizeReadAsBefore replaces each value of encoded that readAsBeforeVarying matches with a
// placeholder of the same form, numbered within its kind in order of first appearance in the
// entry, so a value that recurs gets the same placeholder each time, and two that differ get two:
// the nth uuid is 00000000-0000-4000-8000-<n in 12 digits>, the nth envelope n in 32 digits, and
// the nth time n seconds past 2026-01-01T00:00:00Z.
func normalizeReadAsBefore(encoded []byte) []byte {
	epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	placeholders := map[string]string{}
	counts := map[string]int{}
	var normalized []byte
	last := 0
	for _, match := range readAsBeforeVarying.FindAllSubmatchIndex(encoded, -1) {
		for group := 1; group < len(readAsBeforeVaryingKinds); group++ {
			start, end := match[2*group], match[2*group+1]
			if start < 0 {
				continue
			}
			kind, value := readAsBeforeVaryingKinds[group], string(encoded[start:end])
			stand, known := placeholders[kind+" "+value]
			if !known {
				counts[kind]++
				switch kind {
				case "uuid":
					stand = fmt.Sprintf("00000000-0000-4000-8000-%012d", counts[kind])
				case "envelope":
					stand = fmt.Sprintf("%032d", counts[kind])
				default:
					stand = epoch.Add(time.Duration(counts[kind]) * time.Second).Format(time.RFC3339)
				}
				placeholders[kind+" "+value] = stand
			}
			normalized = append(normalized, encoded[last:start]...)
			normalized = append(normalized, stand...)
			last = end
			break
		}
	}
	return append(normalized, encoded[last:]...)
}

// readAsBeforeRig is one server the outcome rows are driven on, the stand-in listener it calls
// (nil for a server with no listener configured), the fake clock it runs on (nil for the real
// one), the issue its comments and issue messages are on, and every comment and message it wrote.
type readAsBeforeRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	listener *readAsBeforeListener
	clock    *clocktest.Fake
	issue    string
	comments []string
	messages []string
}

// newReadAsBeforeRig builds a server pointed at listener, and on fake where it is set, and files
// the issue of project its posts go on. No request makes a lookup: the relay looks each target up
// when it sends it (R1, dispatch://INFRA-7343). With no fake, the listener client's window runs on
// a bound no run reaches, so whether a lookup is answered is never the machine's speed; on a fake
// clock the client's window is production's, which the wait for the attempts moves the clock to.
func newReadAsBeforeRig(t *testing.T, project string, listener *readAsBeforeListener, fake *clocktest.Fake) *readAsBeforeRig {
	t.Helper()
	// No outbox beside the server: this rig runs the relay itself once a row's writes are done
	// (awaitNoPendingAttempt), so the relay finds every intent of that row pending together, as
	// W1 recorded each outcome. A relay beside the server would send a row's first attempt at
	// its create, which is another scenario (dispatch://INFRA-7343).
	options := testServerOptions{}
	if listener != nil {
		options.envoyURL = listener.url
		// No lookup runs in a request any more: the relay resolves each mention when it sends it.
		if fake == nil {
			options.envoyTimeout = pastAnyRun
		} else {
			listener.calls.on(fake)
		}
	}
	if fake != nil {
		options.clock = fake
	}
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue := createInteractionIssue(t, handler, project, "Deliveries read as before", "before")
	return &readAsBeforeRig{handler: handler, database: database, served: served, listener: listener, clock: fake, issue: issue.Key}
}

// mention posts a comment of body on the rig's issue mentioning target, and answers its id and
// the create's answer.
func (rig *readAsBeforeRig) mention(t *testing.T, body, target string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	answered := postMentionedCommentInBackground(t, rig.handler, rig.issue, map[string]any{
		"body": body, "mentions": []map[string]any{{"target": target}},
	})
	created := testwait.Receive(t, "the comment mentioning "+target+" to answer", answered)
	id := decodeMentionedComment(t, created).ID
	rig.comments = append(rig.comments, id)
	return id, created
}

// unansweredMention is mention with target's lookup held at the listener until the create has
// answered, so no lookup of the target is answered before the create answers, and the relay
// resolves the target when it sends.
func (rig *readAsBeforeRig) unansweredMention(t *testing.T, body, target string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	release := rig.listener.holdLookups(t, listenerLookupPath(target))
	defer release()
	return rig.mention(t, body, target)
}

// directMessage sends body to session on the agents route, in steer mode with input's other
// members, and answers the message's id.
func (rig *readAsBeforeRig) directMessage(t *testing.T, body, session string, input map[string]any) string {
	t.Helper()
	sent := map[string]any{"body": body, "delivery": "steer"}
	for member, value := range input {
		sent[member] = value
	}
	return rig.createdMessage(t, body, postAgentMessage(t, rig.handler, session, sent, "alice"))
}

// issueMessage posts body on the rig's issue to target, in steer mode, and answers its id.
func (rig *readAsBeforeRig) issueMessage(t *testing.T, body, target string) string {
	t.Helper()
	id := createIssueMessage(t, rig.handler, rig.issue, map[string]any{
		"body": body, "target": target, "delivery": "steer",
	}, "alice").ID
	rig.messages = append(rig.messages, id)
	return id
}

// issueMessageInBackground posts body on the rig's issue to target, in steer mode, on a goroutine
// of its own, and answers the channel its answer arrives on.
func (rig *readAsBeforeRig) issueMessageInBackground(t *testing.T, body, target string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return rig.inBackground(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages", map[string]any{
		"body": body, "target": target, "delivery": "steer",
	})
}

// inBackground serves a request alice makes on a goroutine of its own, built here on the test's
// goroutine, and answers the channel its answer arrives on.
func (rig *readAsBeforeRig) inBackground(t *testing.T, method, target string, body any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, method, target, body, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

// createdMessage records the message a 201 answer carries as the rig's, and answers its id.
func (rig *readAsBeforeRig) createdMessage(t *testing.T, body string, created *httptest.ResponseRecorder) string {
	t.Helper()
	if created.Code != http.StatusCreated {
		t.Fatalf("send %q: status=%d body=%s", body, created.Code, created.Body.String())
	}
	id := decodeBody[model.Message](t, created).ID
	rig.messages = append(rig.messages, id)
	return id
}

// requireMessageCreated requires that the message id, which a request served in the background
// wrote, was answered 201 as that message, and records it as the rig's.
func (rig *readAsBeforeRig) requireMessageCreated(t *testing.T, body, id string, created *httptest.ResponseRecorder) {
	t.Helper()
	if answered := rig.createdMessage(t, body, created); answered != id {
		t.Fatalf("send %q answered message %s, want %s", body, answered, id)
	}
}

// messageWithFirstAttempt waits until the message of body - the comment its message route wrote -
// holds its attempt 1, under a claim when claimed is set, and answers its id. Its one bound is the
// test binary's deadline.
func (rig *readAsBeforeRig) messageWithFirstAttempt(t *testing.T, body string, claimed bool) string {
	t.Helper()
	return testwait.Until(t, "the message "+body+" to hold its first attempt", func() (string, bool) {
		var id string
		err := rig.database.Pool.QueryRow(context.Background(), `
			select c.id::text from comments c join comment_deliveries d on d.comment_id = c.id and d.attempt = 1
			where c.body = $1 and (not $2::boolean or d.claimed_at is not null)
		`, body, claimed).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false
		}
		if err != nil {
			t.Fatalf("read the first attempt of the message %s: %v", body, err)
		}
		return id, true
	})
}

// deleteAs deletes the post at target as alice, its author. A delete that met a sender moving
// the post's pending attempt answers 409 DELETE_CONTENDED, and is made again.
func (rig *readAsBeforeRig) deleteAs(t *testing.T, target string) {
	t.Helper()
	testwait.Until(t, "the delete of "+target+" to commit", func() (string, bool) {
		deleted := dispatchRequest(t, rig.handler, http.MethodDelete, target, nil, "alice")
		switch deleted.Code {
		case http.StatusOK:
			return "", true
		case http.StatusConflict:
			return deleted.Body.String(), false
		}
		t.Fatalf("delete %s: status=%d body=%s", target, deleted.Code, deleted.Body.String())
		return "", false
	})
}

// readAsBeforeLastSeen is the last registration the stand-in listener names for every session.
const readAsBeforeLastSeen = 1762000000000

// The registry entries of a session the stand-in listener knows: a running session (the zero
// value), one it knows only by its known-session record, and one it holds no record of.
const (
	readAsBeforeStopped = "stopped"
	readAsBeforeGone    = "gone"
)

// How the stand-in listener answers a send to a session. The zero value is 200, state connected.
const (
	readAsBeforeNoReceiver       = "no_receiver"
	readAsBeforeAnswersStopped   = "stopped"
	readAsBeforeDuplicate        = "duplicate"
	readAsBeforeDuplicateStopped = "duplicate of a stopped session"
	readAsBeforeKept             = "kept"
	readAsBeforeNoLiveSession    = "no live session"
	readAsBeforeRoleNotKept      = "role not kept"
	readAsBeforeOutage           = "outage"
	readAsBeforeMaybeStored      = "maybe stored"
	readAsBeforeModeRefused      = "mode refused"
	readAsBeforeOtherAnswer      = "other"
	readAsBeforeOncePerKey       = "once per key"
	readAsBeforeSilent           = "silent"
)

// readAsBeforeSession is one session the stand-in listener knows: what it calls it, the modes it
// advertises, its registry entry, and how the listener answers a send to it.
type readAsBeforeSession struct {
	title        string
	capabilities []string
	registry     string
	answer       string
}

// readAsBeforeListener is a stand-in Envoy listener whose answer to each send is the one its
// target session is set to give, as the real listener words it (cmd/listener/api.go sendHandler):
// each session's registry record, each role's holder, and each send's answer, whose envelope it
// names envelope-<session>-<attempt>. It holds a lookup of a held path (holdLookups) and a send of
// a stalled body (stall) until the test releases it, and counts the calls it serves and those it
// holds unanswered (calls), for a rig on a fake clock.
type readAsBeforeListener struct {
	url      string
	sessions map[string]readAsBeforeSession
	roles    map[string]string
	calls    listenerCalls

	mu     sync.Mutex
	gates  map[string]chan struct{}
	stalls []readAsBeforeStall
	keys   map[string]bool
	// successors is what GET /v1/sessions/<id>/successors answers for a session it names: the
	// sessions that replaced it, under principal, or a 503 where unavailable is set. Any other
	// session is answered 404, a listener that names no successor.
	successors map[string]readAsBeforeSuccessors
}

// readAsBeforeSuccessors is the stand-in's answer to a session's successor lookup.
type readAsBeforeSuccessors struct {
	successors  []string
	principal   string
	unavailable bool
}

// nameSuccessors makes the stand-in answer session's successor lookup with answer.
func (l *readAsBeforeListener) nameSuccessors(session string, answer readAsBeforeSuccessors) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.successors[session] = answer
}

// readAsBeforeStall is a send the stand-in holds before it answers it: every send whose message is
// body and, where attempt is not 0, whose frame names that attempt, until release is closed.
type readAsBeforeStall struct {
	body    string
	attempt int
	release chan struct{}
}

func newReadAsBeforeListener(t *testing.T, sessions map[string]readAsBeforeSession, roles map[string]string) *readAsBeforeListener {
	t.Helper()
	listener := &readAsBeforeListener{sessions: sessions, roles: roles, gates: map[string]chan struct{}{}, keys: map[string]bool{},
		successors: map[string]readAsBeforeSuccessors{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer listener.calls.took()()
		if r.Method == http.MethodGet {
			listener.mu.Lock()
			gate := listener.gates[r.URL.Path]
			listener.mu.Unlock()
			if gate != nil {
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
			}
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			listener.writeRegistry(w, r)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			listener.writeRole(w, strings.TrimPrefix(r.URL.Path, "/v1/roles/"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			rows := []map[string]any{}
			for id, session := range sessions {
				if session.registry == "" {
					rows = append(rows, readAsBeforeLiveRow(id, session))
				}
			}
			_ = json.NewEncoder(w).Encode(rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sessions/") && strings.HasSuffix(r.URL.Path, "/successors"):
			listener.writeSuccessors(w, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/successors"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			listener.writeSend(t, w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, server.Close)
	listener.url = server.URL
	return listener
}

// readAsBeforeLiveRow is a running session's registry entry, as GET /v1/sessions and GET
// /v1/registry/<id> answer it.
func readAsBeforeLiveRow(id string, session readAsBeforeSession) map[string]any {
	return map[string]any{
		"session_id": id, "title": session.title, "machine_id": "m1", "host": "m1",
		"capabilities": session.capabilities, "topics": []string{}, "roles": []string{},
		"last_seen": readAsBeforeLastSeen, "state": envoy.StateLive,
	}
}

// writeRegistry answers GET /v1/registry/<id> as the real route does: a running session's entry,
// a stopped session's record only when the include list names stopped, and 404 otherwise.
func (l *readAsBeforeListener) writeRegistry(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
	session, known := l.sessions[id]
	withStopped := slices.Contains(strings.Split(r.URL.Query().Get("include"), ","), envoy.StateStopped)
	switch {
	case !known || session.registry == readAsBeforeGone || (session.registry == readAsBeforeStopped && !withStopped):
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session ` + id + `","state":"gone"}`))
	case session.registry == readAsBeforeStopped:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": id, "state": envoy.StateStopped, "last_seen": readAsBeforeLastSeen,
			"title": session.title, "capabilities": session.capabilities, "topics": []string{},
		})
	default:
		_ = json.NewEncoder(w).Encode(readAsBeforeLiveRow(id, session))
	}
}

// writeRole answers GET /v1/roles/<role> with the role's holder, or the listener's 404 for a role
// no session claims.
func (l *readAsBeforeListener) writeRole(w http.ResponseWriter, role string) {
	holder, held := l.roles[role]
	if !held {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no holder for role ` + role + `","reason":"unclaimed"}`))
		return
	}
	session := l.sessions[holder]
	_ = json.NewEncoder(w).Encode(map[string]any{
		"role": role, "holder": holder, "title": session.title, "capabilities": session.capabilities,
		"holder_state": envoy.StateLive, "last_seen": readAsBeforeLastSeen,
	})
}

// writeSuccessors answers GET /v1/sessions/<id>/successors as nameSuccessors set it.
func (l *readAsBeforeListener) writeSuccessors(w http.ResponseWriter, session string) {
	l.mu.Lock()
	answer, named := l.successors[session]
	l.mu.Unlock()
	switch {
	case !named:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no session ` + session + `"}`))
	case answer.unavailable:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"the known-session store did not answer"}`))
	default:
		_ = json.NewEncoder(w).Encode(listenerwire.SessionSuccessors{
			SessionID: session, Principal: answer.principal, Successors: answer.successors,
		})
	}
}

// writeSend answers POST /v1/messages/send as the target session is set to, once any stall that
// holds it is released.
func (l *readAsBeforeListener) writeSend(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var send listenerwire.SendRequest
	if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
		t.Errorf("decode a send: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	attempt := 0
	if send.Payload != nil {
		var frame struct {
			Delivery struct {
				Attempt int `json:"attempt"`
			} `json:"delivery"`
		}
		if err := json.Unmarshal([]byte(*send.Payload), &frame); err != nil {
			t.Errorf("decode the frame of a send: %v", err)
		}
		attempt = frame.Delivery.Attempt
	}
	if release := l.stalled(send.Message, attempt); release != nil {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
	}
	target := send.TargetSession
	session := l.sessions[target]
	if send.ConnectedOnly && session.registry == readAsBeforeStopped {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"the session is stopped"}`))
		return
	}
	envelope := "envelope-" + target + "-" + strconv.Itoa(attempt)
	answer := map[string]any{
		"event_id": envelope, "recipient": target, "recipient_state": envoy.StateLive, "state": envoy.SendStateConnected,
	}
	switch session.answer {
	case readAsBeforeNoReceiver:
		answer["state"] = "no_receiver"
		delete(answer, "recipient_state")
	case readAsBeforeAnswersStopped:
		answer["state"], answer["recipient_state"] = envoy.SendStateStopped, envoy.StateGone
	case readAsBeforeDuplicate:
		answer["duplicate"] = true
	case readAsBeforeDuplicateStopped:
		answer["state"], answer["recipient_state"], answer["duplicate"] = envoy.SendStateStopped, envoy.StateGone, true
	case readAsBeforeOncePerKey:
		l.mu.Lock()
		repeat := l.keys[target+" "+send.IdempotencyKey]
		l.keys[target+" "+send.IdempotencyKey] = true
		l.mu.Unlock()
		if repeat {
			answer["duplicate"] = true
		}
	case readAsBeforeKept:
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": "kept-" + envelope, "recipient": target, "holder": "s-took-the-role",
			"kept": true, "kept_until": readAsBeforeLastSeen,
		})
		return
	case readAsBeforeNoLiveSession:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session ` + target + `","state":"gone"}`))
		return
	case readAsBeforeRoleNotKept:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "no holder for role " + send.Role + "; nothing was kept, because the send names no source_session: " +
				"a kept copy that no session took within its hour would expire with no notice to its sender",
			"reason": "unclaimed", "code": listenerwire.CodeRoleNotKept,
		})
		return
	case readAsBeforeOutage:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"service starting"}`))
		return
	case readAsBeforeMaybeStored:
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "the stream did not acknowledge the publish", "code": listenerwire.CodeMaybeStored,
		})
		return
	case readAsBeforeModeRefused:
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"session ` + target + ` (` + session.title + `) does not advertise steer"}`))
		return
	case readAsBeforeOtherAnswer:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"message is required"}`))
		return
	case readAsBeforeSilent:
		// Never answered: the listener client's window ends the call.
		defer l.calls.holding()()
		<-r.Context().Done()
		return
	}
	_ = json.NewEncoder(w).Encode(answer)
}

// holdLookups makes every GET of path wait until the returned release is called, which the
// test's cleanup calls too; release may be called more than once.
func (l *readAsBeforeListener) holdLookups(t *testing.T, path string) func() {
	t.Helper()
	gate := make(chan struct{})
	l.mu.Lock()
	l.gates[path] = gate
	l.mu.Unlock()
	release := sync.OnceFunc(func() {
		l.mu.Lock()
		delete(l.gates, path)
		l.mu.Unlock()
		close(gate)
	})
	testcleanup.Add(t, release)
	return release
}

// stall holds every send whose message is body, and whose frame names attempt where attempt is
// not 0, until the returned release is called, which the test's cleanup calls too; release may be
// called more than once.
func (l *readAsBeforeListener) stall(t *testing.T, body string, attempt int) func() {
	t.Helper()
	stall := readAsBeforeStall{body: body, attempt: attempt, release: make(chan struct{})}
	l.mu.Lock()
	l.stalls = append(l.stalls, stall)
	l.mu.Unlock()
	release := sync.OnceFunc(func() { close(stall.release) })
	testcleanup.Add(t, release)
	return release
}

// stalled is the release a send of body in attempt waits for, nil for one no stall holds.
func (l *readAsBeforeListener) stalled(body string, attempt int) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, stall := range l.stalls {
		if stall.body == body && (stall.attempt == 0 || stall.attempt == attempt) {
			return stall.release
		}
	}
	return nil
}
