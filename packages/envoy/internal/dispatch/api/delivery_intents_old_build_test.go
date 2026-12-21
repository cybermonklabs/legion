package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnOldBuildSendsNoIntentOfANewBuildAgain: while an older build and this one serve one
// database, nothing of the older build sends a delivery this build committed as an intent, and
// neither does this build's delivery sweep (dispatch://INFRA-7343, R3; plan v9, Decision 1 and
// W6). This build writes a mention, a direct message and a broadcast's copy, each committing its
// intent, and its relay takes each and holds it at the listener stand-in, its attempt aged past
// the claim lease so that only the claim the relay holds keeps the older build off it. Against
// each intent, while the relay holds it and again once the relay has settled it, the older
// build's paths take nothing - those paths are the model package's predicates, which this issue
// leaves as they were, so reading them here reads what the older build reads:
//   - the sweep's selection (model.OwedMentionAttemptSQL, owedMessageAttempt) selects nothing;
//   - the claim of a Retry and of a keyed repeat (model.DeliveryClaimFreeSQL, which
//     claimCommentDeliveryAttempt, owedCommentMentions and recordPendingMessageDelivery read)
//     takes nothing;
//   - the outbox's reading of the mention (mentionDeliveryQuery's columns, model.MentionAbandonedSQL
//     among them, named as mentionStateOf names them) is never abandoned and reads sent once the
//     relay settled it, which is a reading its fallback pass publishes no copy beside;
//
// and this build's settleOwedDeliveries sends nothing. The stand-in takes one send of each
// delivery, under the intent's dedupe id. The older binary itself is W7's two-build case.
func TestAnOldBuildSendsNoIntentOfANewBuildAgain(t *testing.T) {
	t.Parallel()
	steer := []string{"steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-old-mention":   {title: "old mention", capabilities: steer},
		"s-old-message":   {title: "old message", capabilities: steer},
		"s-old-broadcast": {title: "old broadcast", capabilities: steer},
	}, nil)
	// No relay beside the server: this test reads what an older build takes before any relay has
	// run, and starts the one outbox itself below.
	rig := newIntentRig(t, "OLD", listener, nil, testServerOptions{})
	run := uuid.NewString()
	mention := oldBuildDelivery{name: "the mention", body: "A mention an older build must not send again (" + run + ")", target: "session:s-old-mention"}
	message := oldBuildDelivery{name: "the direct message", body: "A direct message an older build must not send again (" + run + ")"}
	copied := oldBuildDelivery{name: "the broadcast's copy", body: "A broadcast an older build must not send again (" + run + ")"}
	releases := map[string]func(){}
	for _, delivery := range []oldBuildDelivery{mention, message, copied} {
		releases[delivery.name] = listener.stall(t, delivery.body, 0)
	}

	// This build's writes, each of which commits its intent.
	mention.post, _ = rig.mention(t, mention.body, mention.target)
	answered := rig.inBackground(t, http.MethodPost, "/api/v1/agents/s-old-message/messages", map[string]any{
		"body": message.body, "delivery": "steer",
	})
	broadcast := postBroadcast(t, rig.handler, map[string]any{
		"body": copied.body, "delivery": "steer", "session_ids": []string{"s-old-broadcast"},
	}, "alice")
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("the broadcast: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	recipients := decodeBody[broadcastAnswer](t, broadcast).Recipients
	if len(recipients) != 1 {
		t.Fatalf("the broadcast answered %d recipients, want s-old-broadcast: %s", len(recipients), broadcast.Body.String())
	}
	copied.post = recipients[0].Message.ID
	for _, delivery := range []*oldBuildDelivery{&mention, &copied} {
		intents := intentsOf(t, rig.database, delivery.post)
		if len(intents) != 1 || intents[0].State != model.IntentPending {
			t.Fatalf("%s committed the intents %+v, want one, pending (dispatch://INFRA-7343's W3)", delivery.name, intents)
		}
		delivery.intent = intents[0]
	}
	var intents []model.DeliveryIntent
	message.post, intents = awaitIntentOfMessage(t, rig.database, message.body)
	if len(intents) != 1 {
		t.Fatalf("the direct message committed the intents %+v, want one (dispatch://INFRA-7343's W3)", intents)
	}
	message.intent = intents[0]
	deliveries := []oldBuildDelivery{mention, message, copied}

	// Each attempt is aged past the claim lease here, before any relay has run, and read at
	// once: the window between a write's commit and the first touch of a relay is the one a
	// write that committed its attempt unclaimed would open, and nothing but the claim the
	// write itself wrote holds the older build off the attempt in it.
	for _, delivery := range deliveries {
		delivery.age(t, rig)
	}
	for _, delivery := range deliveries {
		delivery.requireOldBuildTakesNothing(t, rig, "before any relay has run", false)
	}
	requireSweepSendsNothing(t, rig, "before any relay has run", deliveries)

	// This build's relay takes each intent and holds it at the stand-in.
	requireRelay(t, rig.served)
	runRelayBeside(t, rig.served)
	for _, delivery := range deliveries {
		rig.listened.awaitSendOf(t, delivery.body)
	}
	for _, delivery := range deliveries {
		delivery.requireOldBuildTakesNothing(t, rig, "while this build's relay holds it", false)
	}
	requireSweepSendsNothing(t, rig, "while this build's relay holds them", deliveries)

	for _, delivery := range deliveries {
		releases[delivery.name]()
	}
	awaitIntentsSettled(t, rig.database, mention.post, message.post, copied.post)
	for _, delivery := range deliveries {
		delivery.requireOldBuildTakesNothing(t, rig, "once this build's relay settled it", true)
	}
	requireSweepSendsNothing(t, rig, "once this build's relay settled them", deliveries)

	for _, delivery := range deliveries {
		sends := rig.listened.sendsOf(delivery.body)
		if len(sends) != 1 || sends[0].idempotencyKey != delivery.intent.DedupeID {
			t.Errorf("the stand-in took %q of %s, want one send under the intent's dedupe id %q", sends, delivery.name, delivery.intent.DedupeID)
		}
	}
	rig.requireMessageCreated(t, message.body, message.post, testwait.Receive(t, "the direct message to answer", answered))
}

// oldBuildDelivery is one delivery this build committed: a mention of target by the comment post,
// or, where target is empty, the first attempt of the message post; body is its text, the one its
// send carries, and intent its delivery intent.
type oldBuildDelivery struct {
	name, body   string
	post, target string
	intent       model.DeliveryIntent
}

// oldBuildAge is how far back the test moves an attempt's creation: past the claim lease, so the
// older build's sweep would owe it but for the claim on it.
const oldBuildAge = 2 * model.DeliveryClaimLapse

// age moves the creation of the delivery's attempt back by oldBuildAge, leaving its claim as the
// relay holds it.
func (d oldBuildDelivery) age(t *testing.T, rig *intentRig) {
	t.Helper()
	statement := `update message_deliveries set created_at = created_at - make_interval(secs => $3) where message_id = $1 and attempt = $2`
	args := []any{d.post, d.intent.Attempt, oldBuildAge.Seconds()}
	if d.target != "" {
		statement = `update comment_deliveries set created_at = created_at - make_interval(secs => $4) where comment_id = $1 and target = $2 and attempt = $3`
		args = []any{d.post, d.target, d.intent.Attempt, oldBuildAge.Seconds()}
	}
	tag, err := rig.database.Pool.Exec(context.Background(), statement, args...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the attempt of %s past the claim lease: %v (%d rows)", d.name, err, tag.RowsAffected())
	}
}

// requireOldBuildTakesNothing fails t for each path of the older build that would take the
// delivery's attempt now, when: while this build's relay holds the attempt pending, or once it has
// settled it.
func (d oldBuildDelivery) requireOldBuildTakesNothing(t *testing.T, rig *intentRig, when string, settled bool) {
	t.Helper()
	ctx := context.Background()
	if state := attemptStateOf(t, rig, d); (state == "pending") == settled {
		t.Fatalf("%s, the attempt of %s reads %s", when, d.name, state)
	}
	count := func(what, statement string, args ...any) {
		t.Helper()
		var n int
		if err := rig.database.Pool.QueryRow(ctx, statement, args...).Scan(&n); err != nil {
			t.Fatalf("%s, read %s of %s: %v", when, what, d.name, err)
		}
		if n != 0 {
			t.Errorf("%s, %s takes the attempt of %s (%d rows): an older build would send it again", when, what, d.name, n)
		}
	}
	if d.target != "" {
		count("the older build's sweep (model.OwedMentionAttemptSQL)", `
			select count(*) from comment_deliveries d
			where d.comment_id = $1 and d.target = $2 and d.state = 'pending' and `+model.OwedMentionAttemptSQL("d"), d.post, d.target)
		count("the claim of an older build's Retry and keyed repeat (model.DeliveryClaimFreeSQL)", `
			select count(*) from comment_deliveries
			where comment_id = $1 and target = $2 and state = 'pending' and `+model.DeliveryClaimFreeSQL, d.post, d.target)
		switch state := oldOutboxMentionState(t, rig, d.post, d.target); {
		case state == "abandoned" || state == "failed":
			t.Errorf("%s, the older build's outbox reads the mention of %s %s, and its fallback pass publishes the session's copy beside it", when, d.name, state)
		case settled && state != "sent":
			t.Errorf("%s, the older build's outbox reads the mention of %s %s, want sent, which its fallback pass publishes no copy beside", when, d.name, state)
		}
		return
	}
	count("the older build's sweep (its model.OwedMessageAttemptSQL)", `
		select count(*) from message_deliveries d
		where `+oldBuildOwedMessageAttemptSQL("d", "$1")+` and d.message_id = $2`, contracts.DeliveryDuplicateWindow.Seconds(), d.post)
	count("the claim of an older build's Retry and keyed repeat (recordPendingMessageDelivery's model.DeliveryClaimFreeSQL)", `
		select count(*) from message_deliveries
		where message_id = $1 and state = 'pending' and `+model.DeliveryClaimFreeSQL, d.post)
}

// oldBuildOwedMessageAttemptSQL is the rule by which the older build's sweep owes a targeted
// message's attempt, read as the row named row, with windowSeconds the duplicate window in
// seconds, as that build spells it (model.OwedMessageAttemptSQL, which release 1's comment-side
// adoption no longer calls): its message's latest attempt, pending, held by no sender, opened
// more than a claim lease ago and less than the duplicate window ago.
func oldBuildOwedMessageAttemptSQL(row, windowSeconds string) string {
	return `(` + row + `.state = 'pending' and ` + model.DeliveryClaimFreeRowSQL(row) + `
			  and ` + row + `.created_at < now() - ` + model.DeliveryClaimLapseInterval + `
			  and ` + row + `.created_at > now() - make_interval(secs => ` + windowSeconds + `)
			  and ` + row + `.attempt = (select max(attempt) from message_deliveries l where l.message_id = ` + row + `.message_id))`
}

// attemptStateOf is the state the delivery's attempt row is in now.
func attemptStateOf(t *testing.T, rig *intentRig, d oldBuildDelivery) string {
	t.Helper()
	var state string
	var err error
	if d.target != "" {
		err = rig.database.Pool.QueryRow(context.Background(), `
			select state from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
		`, d.post, d.target, d.intent.Attempt).Scan(&state)
	} else {
		err = rig.database.Pool.QueryRow(context.Background(), `
			select state from message_deliveries where message_id = $1 and attempt = $2
		`, d.post, d.intent.Attempt).Scan(&state)
	}
	if err != nil {
		t.Fatalf("read the attempt of %s: %v", d.name, err)
	}
	return state
}

// oldOutboxMentionState is the older build's outbox's reading of comment's mention of target: the
// columns its mentionDeliveryQuery reads of the mention's attempts, named as its mentionStateOf
// names them - sent once the listener took an attempt, resending or sending while one is pending
// and the outbox still waits on it, abandoned while one is pending that no send is coming for,
// and failed otherwise. Its fallback pass publishes the session's copy for an abandoned or a
// failed mention, waits while one is sending or resending, and settles the copy unsent for a sent
// one (decideFallbackCopy).
func oldOutboxMentionState(t *testing.T, rig *intentRig, comment, target string) string {
	t.Helper()
	var taken, resending, sending, abandoned bool
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select coalesce(bool_or(d.state in `+model.DeliveryTakenStatesSQL+`), false),
		       coalesce(bool_or(d.state = 'pending' and `+model.MentionResumedSQL("d")+`), false),
		       coalesce(bool_or(d.state = 'pending' and `+model.MentionLiveSQL("d")+`), false),
		       coalesce(bool_or(d.state = 'pending' and `+model.MentionAbandonedSQL("d")+`), false)
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2
	`, comment, target).Scan(&taken, &resending, &sending, &abandoned); err != nil {
		t.Fatalf("read the older build's outbox's reading of the mention of %s by %s: %v", target, comment, err)
	}
	switch {
	case taken:
		return "sent"
	case resending:
		return "resending"
	case sending:
		return "sending"
	case abandoned:
		return "abandoned"
	}
	return "failed"
}

// requireSweepSendsNothing runs one pass of this build's delivery sweep (settleOwedDeliveries)
// and fails t if a delivery of deliveries reaches the stand-in a second time, when: the sends
// are read while the pass runs and once more after it ended, so a send it made just before it
// returned is read too.
func requireSweepSendsNothing(t *testing.T, rig *intentRig, when string, deliveries []oldBuildDelivery) {
	t.Helper()
	requireSentOnce := func() {
		for _, delivery := range deliveries {
			if sends := rig.listened.sendsOf(delivery.body); len(sends) > 1 {
				t.Fatalf("%s, this build's delivery sweep sent %s again: the stand-in took %q", when, delivery.name, sends)
			}
		}
	}
	done := make(chan error, 1)
	go func() { done <- rig.served.settleOwedDeliveries(context.Background()) }()
	testwait.Until(t, "this build's delivery sweep to end "+when, func() (string, bool) {
		requireSentOnce()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s, this build's delivery sweep: %v", when, err)
			}
			return "ended", true
		default:
			return "running", false
		}
	})
	requireSentOnce()
}

// requireRelay fails t when served has no relay of its delivery intents
// (Background.RelayIntent), which a test whose intents must reach the listener needs.
func requireRelay(t *testing.T, served *server) {
	t.Helper()
	if served.background().RelayIntent == nil {
		t.Fatalf("the server's Background has no RelayIntent, so no delivery intent can reach the listener (dispatch://INFRA-7343's W4 writes the relay)")
	}
}
