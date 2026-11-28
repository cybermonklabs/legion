// Two answers of a publish whose stream verdict names no other request's copy: a verdict on the
// request's own first send, which the bus's resend after a closed connection can get, answers as
// a first send does, and a verdict that names no copy at all answers the stored-copy 503 at once.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// resendUnderClose serves one request through serve while the server behind closing stops
// answering: the request's publish goes out on the frozen connection, the connection is closed
// under it, and the server answers again, so the bus sends the publish again on the connection it
// dials in its place (bus.StoredAck.Resent). It answers what the route answered.
func resendUnderClose(t *testing.T, server *testnats.Server, closing *natsgo.Conn, serve func(*httptest.ResponseRecorder)) *httptest.ResponseRecorder {
	t.Helper()
	thaw := server.Freeze(t)
	t.Cleanup(thaw)
	before := closing.Stats().OutMsgs
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		serve(recorder)
		answered <- recorder
	}()
	testwait.Until(t, "the publish to go out on the frozen connection", func() (uint64, bool) {
		out := closing.Stats().OutMsgs
		return out, out > before
	})
	closing.Close()
	thaw()
	return testwait.Receive(t, "the answer of the publish whose connection closed under it", answered)
}

// ownCopyAnswer is what a resent request answered, as these rows read it.
type ownCopyAnswer struct {
	contracts.Envelope
	Duplicate bool `json:"duplicate"`
}

// A duplicate verdict on the request's own copy answers that copy with no duplicate, and one on
// another request's copy answers it with duplicate: publishHeld tells the two apart by the copy's
// event_id. The first two rows stand in for the stream's answer to a resend (bus.StoredAck.Resent)
// after the copy the verdict names was really stored, one carrying this request's envelope and one
// another request's, so each reaches the rule whichever order the server would have taken. The
// resend's own copy costs its sender one, as any copy the request stored does (senderCharge).
//
// The last two rows are the real resend, on the topic publish and on a send to an unresponsive
// session: the listener's own server stops answering, the publish goes out on the frozen
// connection, the connection is closed under it, and the bus sends it again on the connection it
// dials in its place. The stream holds one copy, which carries this request's own event_id, and
// the 200 names it with no duplicate; the publish costs one and the send is counted as stored for
// an unresponsive session. Whether the first send or the resend stored that copy is the server's
// order, so these rows show the routes end to end, and the first row is the one that fails, every
// run, for a rule that marks every duplicate verdict or forgives a resend's. Each row compares the
// whole answered envelope with the copy the stream holds, so an answer that names the copy's
// event_id over another body fails too.
func TestADuplicateVerdictOnTheRequestsOwnCopyAnswersNoDuplicate(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	topic := "notifications.team.own-copy-" + id.New()
	key := bus.PublishDedupePrefix + uuid.NewString()
	// The publishes below end where a wait of the test gives up (testnats.Context), with no bound
	// of the row's own.
	ctx := testnats.Context(t)
	// storedThen stores stored on topic under key's message id, as the stream holds the first
	// send's copy, and answers the publish as the stream answers the resend.
	storedThen := func(stored contracts.Envelope) storedPublish {
		return func(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error) {
			ack, err := client.PublishStoredAck(ctx, item.Topic, stored, bus.ForwardMsgID(item.DedupeKey, item.Topic))
			if err != nil {
				return bus.StoredAck{}, err
			}
			return bus.StoredAck{Sequence: ack.Sequence, Duplicate: true, Resent: true}, nil
		}
	}
	envelope := func() contracts.Envelope {
		return contracts.MessageEnvelope(contracts.Message{SourceSession: "ses_own_copy", Text: "sent twice"}, topic, key)
	}

	t.Run("case: the verdict names this request's own copy, answered with no duplicate, and costs one", func(t *testing.T) {
		item := envelope()
		own := item
		charge := &senderCharge{sender: "ses_own_copy", giveBack: func() {}}
		duplicate, err := publishHeld(ctx, client, storedThen(own), &requestRecord{charge: charge}, requestSender{source: item.Source, session: item.SourceSession}, &item)
		if err != nil || duplicate || !reflect.DeepEqual(item, own) {
			t.Fatalf("a resend's verdict on the request's own copy answered duplicate %t, %+v (%v); want no duplicate and its own copy whole, %+v",
				duplicate, item, err, own)
		}
		if got := charge.counted(); got != "ses_own_copy" {
			t.Fatalf("a resend's own copy cost the sender %q, want ses_own_copy: the request stored it", got)
		}
	})

	t.Run("control: the verdict names another request's copy, answered with duplicate and that copy", func(t *testing.T) {
		item := envelope()
		item.DedupeKey = bus.PublishDedupePrefix + uuid.NewString()
		other := item
		other.EventID = id.New()
		duplicate, err := publishHeld(ctx, client, storedThen(other), &requestRecord{}, requestSender{source: item.Source, session: item.SourceSession}, &item)
		if err != nil || !duplicate || !reflect.DeepEqual(item, other) {
			t.Fatalf("a verdict on another request's copy answered duplicate %t, %+v (%v); want duplicate and that copy whole, %+v",
				duplicate, item, err, other)
		}
	})

	t.Run("case: a publish sent again after its connection closed under it answers its own copy with no duplicate, and costs one", func(t *testing.T) {
		rig, server := newSenderLimitRigOnServer(t)
		rig.limit(60, 5)
		const sender = "ses_resent_publish_sender"
		subject := "notifications.team.resent-" + id.New()
		body := fmt.Sprintf(`{"topic":%q,"source":"agent","source_session":%q,"message":"sent once, maybe twice","idempotency_key":%q}`, subject, sender, uuid.NewString())
		logged := len(rig.harness.logs.String())
		recorder := resendUnderClose(t, server, rig.harness.client.Connection(), func(recorder *httptest.ResponseRecorder) {
			rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", body))
		})
		var answer ownCopyAnswer
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusOK {
			t.Fatalf("the resent publish answered %d %s (%v), want 200", recorder.Code, recorder.Body.String(), err)
		}
		stored := heldCopy(t, rig.harness.client, subject)
		if answer.Duplicate || !reflect.DeepEqual(answer.Envelope, stored) {
			t.Fatalf("the resent publish answered duplicate %t and %+v; want no duplicate and the one stored copy whole, %+v",
				answer.Duplicate, answer.Envelope, stored)
		}
		// The copy is this request's own, which the stream stored for it: it costs one.
		lines := linesIn(rig.harness.logs.String()[logged:], "listener publish", nil)
		if len(lines) != 1 || lines[0]["sender"] != sender {
			t.Fatalf("the resent publish wrote record lines %v, want one naming the sender %s it cost one", lines, sender)
		}
	})

	t.Run("case: a send to an unresponsive session sent again after its connection closed under it is counted as stored", func(t *testing.T) {
		server, uri := testnats.Start(t)
		d, now := stalledSessionsRigOn(t, uri)
		const target = "ses_resent_unresponsive"
		register(t, d, target, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
		now.advance(90 * time.Second)
		met := metrics.New()
		d.sendsToUnresponsive = met.NewCounter("envoy_sends_unresponsive_total", "Sends accepted and stored for a recipient past the live window")
		body := fmt.Sprintf(`{"target_session":%q,"source":"dispatch","message":"sent once, maybe twice","idempotency_key":%q}`, target, uuid.NewString())
		recorder := resendUnderClose(t, server, d.client.Connection(), func(recorder *httptest.ResponseRecorder) {
			sendHandler(d, logging.New("test")).ServeHTTP(recorder, postJSON("/v1/messages/send", body))
		})
		var answer ownCopyAnswer
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusOK {
			t.Fatalf("the resent send answered %d %s (%v), want 200", recorder.Code, recorder.Body.String(), err)
		}
		stored := heldCopy(t, d.client, contracts.LegacyAgentSubject(target))
		if answer.Duplicate || !reflect.DeepEqual(answer.Envelope, stored) {
			t.Fatalf("the resent send answered duplicate %t and %+v; want no duplicate and the one stored copy whole, %+v",
				answer.Duplicate, answer.Envelope, stored)
		}
		scrape := httptest.NewRecorder()
		met.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if !strings.Contains(scrape.Body.String(), "\nenvoy_sends_unresponsive_total 1\n") {
			t.Fatalf("envoy_sends_unresponsive_total after the resent send stored for an unresponsive session is not 1:\n%s", scrape.Body.String())
		}
	})
}

// A verdict that names no copy is the stored-copy 503 at once, with Retry-After: 1 and no envelope,
// recorded stored_copy_unreadable: a role forward the stream acknowledges as a duplicate with no
// sequence (bus.ErrDuplicateWithoutSequence, as a forward's Wait names it). The control is a role
// forward the stream never acknowledges, which is tried again until the send's window ends and
// answered 504 delivery_failed, on the listener's fake clock: the row moves the clock past the
// pause before the retry once the pause is armed on it, waits for the retry, then moves it to the
// window's end once that is armed on it.
//
// A role send whose earlier forward failed with no refusal may have stored the copy a later
// verdict names, so the stored-copy 503 that follows says maybe_stored, whether the verdict names
// no sequence or a copy that cannot be read, as the send and topic routes' does after a resend.
// The controls are the same two verdicts on a send's first forward, which carry no code.
//
// The rows after the control hold every reading of time on the role send's path to the
// listener's clock (publishHandler, sendToRole), on a fake started an hour ahead of the wall
// clock, with the reads the send's window and its first resolution's budget bound held at their
// calls (publish_window_test.go's heldRead) until their context ends:
//   - a forward is handed what is left of the caller's own earlier deadline, read on the clock
//     (its control, a send with no caller deadline, is handed roleForwardTimeout), and the send's
//     delivery line logs as elapsed the clock's advance from the arrival to the answer;
//   - a retry's resolution held in progress ends with the window's own cause;
//   - the retry pause runs on the clock, so the retry's forward is handed exactly what is left of
//     the window after it;
//   - the first resolution's deadline is the arrival plus sendRequestBudget on the clock, and ends
//     a claim read held in progress with its own cause, as the 503 of
//     TestPublishRouteAnswersBusUnavailableWhenTheClaimReadStalls;
//   - a stored-copy read held in progress ends with the window's own cause, as the stored-copy 503.
func TestADuplicateVerdictThatNamesNoCopyAnswers503AtOnce(t *testing.T) {
	t.Parallel()
	requireUnread := func(t *testing.T, what string, status int, retryAfter string, raw string, outcome any) {
		t.Helper()
		if status != http.StatusServiceUnavailable || retryAfter != "1" {
			t.Fatalf("%s answered %d with Retry-After %q, want 503 with 1; body %s", what, status, retryAfter, raw)
		}
		if !strings.Contains(raw, `"error":"`+storedCopyUnreadablePrefix+": ") || strings.Contains(raw, `"event_id"`) {
			t.Fatalf("%s answered %s, want the stored-copy error and no envelope", what, raw)
		}
		if outcome != string(outcomeStoredCopyUnreadable) {
			t.Fatalf("%s was recorded %v, want %s", what, outcome, outcomeStoredCopyUnreadable)
		}
	}

	rig := newSenderLimitRig(t)
	rig.limit(60, 10)
	// roleSend publishes one role message whose forwards the stream answers with verdict, handed
	// each forward's number from 1, and returns the route's answer and the forwards it made.
	roleSend := func(t *testing.T, verdict func(n int) (bus.StoredAck, error)) (limitedAnswer, int) {
		t.Helper()
		role := "no-copy-" + id.New()
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, "ses_no_copy_holder_"+id.New(), role, nil)
		saved := rig.deps.delivery
		t.Cleanup(func() { rig.deps.delivery = saved })
		forwards := rig.interceptForwards(func(n int, _ func() (func() (bus.StoredAck, error), error)) (func() (bus.StoredAck, error), error) {
			return func() (bus.StoredAck, error) { return verdict(n) }, nil
		})
		answer := rig.publishFrom(t, "ses_no_copy_sender", contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": uuid.NewString()})
		return answer, *forwards
	}
	// always answers every forward with err; unansweredThen answers the first forward with
	// bus.ErrForwardNotStored, a forward that failed with no refusal, and every later one with
	// ack and err.
	always := func(err error) func(int) (bus.StoredAck, error) {
		return func(int) (bus.StoredAck, error) { return bus.StoredAck{}, err }
	}
	unansweredThen := func(ack bus.StoredAck, err error) func(int) (bus.StoredAck, error) {
		return func(n int) (bus.StoredAck, error) {
			if n == 1 {
				return bus.StoredAck{}, bus.ErrForwardNotStored
			}
			return ack, err
		}
	}
	noSequence := fmt.Errorf("%w: %w", bus.ErrForwardNotStored, bus.ErrDuplicateWithoutSequence)
	// unreadable is a duplicate verdict at a sequence the stream holds nothing at.
	unreadable := bus.StoredAck{Sequence: 1 << 40, Duplicate: true}
	// requireCode fails unless the answer's body carries code, "" for none.
	requireCode := func(t *testing.T, what string, answer limitedAnswer, code string) {
		t.Helper()
		var body listenerwire.APIError
		if err := json.Unmarshal([]byte(answer.raw), &body); err != nil || body.Code != code {
			t.Fatalf("%s answered %s (%v), want the code %q", what, answer.raw, err, code)
		}
	}

	t.Run("case: a role forward acknowledged as a duplicate with no sequence, which costs one", func(t *testing.T) {
		answer, forwards := roleSend(t, always(noSequence))
		requireUnread(t, "a role forward acknowledged with no sequence", answer.status, answer.retryAfter, answer.raw, answer.line["outcome"])
		if forwards != 1 {
			t.Fatalf("the role send made %d forwards, want 1: answered at once, with no retry of the forward", forwards)
		}
		answer.requireNamed(t, "a role forward acknowledged with no sequence", "ses_no_copy_sender")
		requireCode(t, "a first role forward acknowledged with no sequence", answer, "")
	})

	t.Run("control: a first role forward acknowledged as a duplicate whose copy cannot be read carries no code", func(t *testing.T) {
		answer, forwards := roleSend(t, func(int) (bus.StoredAck, error) { return unreadable, nil })
		requireUnread(t, "a first role forward whose duplicate cannot be read", answer.status, answer.retryAfter, answer.raw, answer.line["outcome"])
		if forwards != 1 {
			t.Fatalf("the role send made %d forwards, want 1", forwards)
		}
		requireCode(t, "a first role forward whose duplicate cannot be read", answer, "")
	})

	for _, row := range []struct {
		name string
		ack  bus.StoredAck
		err  error
	}{
		{"case: a role forward unanswered once and then acknowledged as a duplicate with no sequence says maybe_stored", bus.StoredAck{}, noSequence},
		{"case: a role forward unanswered once and then acknowledged as a duplicate whose copy cannot be read says maybe_stored", unreadable, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer, forwards := roleSend(t, unansweredThen(row.ack, row.err))
			requireUnread(t, "a role send whose first forward went unanswered", answer.status, answer.retryAfter, answer.raw, answer.line["outcome"])
			if forwards != 2 {
				t.Fatalf("the role send made %d forwards, want 2: the one unanswered and the one whose verdict names a copy", forwards)
			}
			requireCode(t, "a role send whose first forward went unanswered", answer, listenerwire.CodeMaybeStored)
		})
	}

	// roleBody is the body of a role publish from sender to role under an idempotency key of its
	// own, as publishFrom sends one.
	roleBody := func(t *testing.T, sender, role string) string {
		return messageJSON(t, map[string]any{"topic": contracts.RoleTopicPrefix + role, "source_session": sender, "message": countedMessage},
			map[string]any{"idempotency_key": uuid.NewString()})
	}
	// heldRole claims a role of its own for a holder of its own, as roleSend does, and returns it.
	heldRole := func(t *testing.T) string {
		t.Helper()
		role := "no-copy-" + id.New()
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, "ses_no_copy_holder_"+id.New(), role, nil)
		return role
	}
	// unstored answers every forward as the stream never acknowledging it.
	unstored := func(forwardCall) (bus.StoredAck, error) { return bus.StoredAck{}, bus.ErrForwardNotStored }

	t.Run("control: a role forward the stream never acknowledges is tried again and answered 504 when the window ends", func(t *testing.T) {
		start := time.Now().Add(time.Hour)
		fake := rig.onFakeClock(t, start)
		forwards := rig.gateForwards(unstored)
		publish := rig.startPublish(t, fake, postJSON("/v1/messages/publish", roleBody(t, "ses_no_copy_sender", heldRole(t))))
		forwards.next(t, "the role send's first forward")
		// The pause is armed on the listener's clock once the first forward returned:
		// publishRetryPause past the arrival, since the fake has not moved.
		fake.AwaitArmedAt(t, "the pause before the role send's retry", start.Add(publishRetryPause))
		fake.Set(start.Add(publishRetryPause))
		forwards.next(t, "the role send's second forward, its retry")
		fake.AwaitArmedAt(t, "the end of the role send's window", start.Add(publishDeliveryWindow))
		fake.Set(start.Add(publishDeliveryWindow))
		answer := publish.answer(t)
		answer.requireStatus(t, "a role forward never acknowledged", http.StatusGatewayTimeout)
		answer.requireOutcome(t, "a role forward never acknowledged", outcomeDeliveryFailed)
		if made := forwards.made.Load(); made < 2 {
			t.Fatalf("the role send made %d forwards, want it tried again until the window ends", made)
		}
	})

	// The caller's deadline, a wall moment an hour away as the fake reads it, ends the window 3 s
	// after the arrival; with none, the window's own 4 s end it. The clock moves 1.5 s while the
	// handler waits for the body, before the first forward starts, and 250 ms more while that
	// forward is held.
	for _, row := range []struct {
		name            string
		callerDeadline  time.Duration
		handed, elapsed time.Duration
	}{
		{"case: a forward is handed what is left of the caller's own deadline on the listener's clock", 3 * time.Second, 1500 * time.Millisecond, 1750 * time.Millisecond},
		{"control: with no caller deadline a forward is handed roleForwardTimeout", 0, roleForwardTimeout, 1750 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := time.Now().Add(time.Hour)
			fake := rig.onFakeClock(t, start)
			forwards := rig.holdForwards()
			request, body := pipedPublish()
			if row.callerDeadline > 0 {
				ctx, cancel := context.WithDeadline(context.Background(), start.Add(row.callerDeadline))
				t.Cleanup(cancel)
				request = request.WithContext(ctx)
			}
			publish := rig.startPublish(t, fake, request, body.end, forwards.release)
			testwait.Receive(t, "the handler's first read of the body, after its arrival", body.read)
			fake.Set(start.Add(1500 * time.Millisecond))
			body.send(roleBody(t, "ses_window_sender_"+id.New(), heldRole(t)))
			if first := forwards.next(t, "the role send's first forward"); first.timeout != row.handed {
				t.Fatalf("the first forward was handed %s, want %s", first.timeout, row.handed)
			}
			fake.Set(start.Add(row.elapsed))
			forwards.answer(bus.StoredAck{Sequence: 1}, nil)
			answer := publish.answer(t)
			answer.requireStatus(t, "a role send whose forward the stream stored", http.StatusOK)
			lines := linesIn(rig.harness.logs.String(), "listener publish role send", map[string]any{"event_id": answer.EventID})
			if len(lines) != 1 || lines[0]["elapsed"] != row.elapsed.String() {
				t.Fatalf("the send logged %v, want one delivery line whose elapsed is %s, the listener's clock's advance from the arrival to the answer", lines, row.elapsed)
			}
		})
	}

	t.Run("case: a retry's resolution held in progress ends with the window", func(t *testing.T) {
		start := time.Now().Add(time.Hour)
		fake := rig.onFakeClock(t, start)
		rig.gateForwards(unstored)
		read := newHeldRead()
		rig.deps.claimReaders = &heldClaims{claims: rig.deps.registry, from: 2, held: read}
		t.Cleanup(func() { rig.deps.claimReaders = nil })
		publish := rig.startPublish(t, fake, postJSON("/v1/messages/publish", roleBody(t, "ses_window_sender_"+id.New(), heldRole(t))))
		fake.AwaitArmedAt(t, "the pause before the role send's retry", start.Add(publishRetryPause))
		fake.Set(start.Add(publishRetryPause))
		read.awaitStarted(t, "the retry's claim read", publish.served)
		fake.AwaitArmedAt(t, "the end of the role send's window, while the retry's claim read is held", start.Add(publishDeliveryWindow))
		fake.Set(start.Add(publishDeliveryWindow))
		read.requireEndedWith(t, "the retry's claim read", errPublishDeliveryWindowEnded)
		answer := publish.answer(t)
		answer.requireStatus(t, "a role send whose window ended under its retry's resolution", http.StatusGatewayTimeout)
		answer.requireOutcome(t, "a role send whose window ended under its retry's resolution", outcomeDeliveryFailed)
	})

	t.Run("case: the retry's forward is handed exactly what is left of the window after the pause on the listener's clock", func(t *testing.T) {
		start := time.Now().Add(time.Hour)
		fake := rig.onFakeClock(t, start)
		forwards := rig.holdForwards()
		publish := rig.startPublish(t, fake, postJSON("/v1/messages/publish", roleBody(t, "ses_window_sender_"+id.New(), heldRole(t))), forwards.release)
		forwards.next(t, "the role send's first forward")
		fake.Set(start.Add(3650 * time.Millisecond))
		forwards.answer(bus.StoredAck{}, bus.ErrForwardNotStored)
		fake.AwaitArmedAt(t, "the pause before the role send's retry, publishRetryPause past the first forward's return", start.Add(3750*time.Millisecond))
		fake.Set(start.Add(3750 * time.Millisecond))
		if retry := forwards.next(t, "the role send's retry"); retry.timeout != 250*time.Millisecond {
			t.Fatalf("the retry's forward was handed %s, want the 250ms left of the window", retry.timeout)
		}
		forwards.answer(bus.StoredAck{Sequence: 1}, nil)
		publish.answer(t).requireStatus(t, "a role send whose retry the stream stored", http.StatusOK)
	})

	// The arrival is read before the body, and the sender stamp and the first resolution after
	// it, so with the clock moved 250 ms while the handler waits for the body, a budget begun at
	// any later step would end past the arrival plus sendRequestBudget.
	t.Run("case: the first resolution ends at the arrival plus sendRequestBudget on the listener's clock", func(t *testing.T) {
		start := time.Now().Add(time.Hour)
		fake := rig.onFakeClock(t, start)
		read := newHeldRead()
		rig.deps.claimReaders = &heldClaims{claims: rig.deps.registry, from: 1, held: read}
		t.Cleanup(func() { rig.deps.claimReaders = nil })
		request, body := pipedPublish()
		publish := rig.startPublish(t, fake, request, body.end)
		testwait.Receive(t, "the handler's first read of the body, after its arrival", body.read)
		fake.Set(start.Add(250 * time.Millisecond))
		role := heldRole(t)
		body.send(roleBody(t, "ses_window_sender_"+id.New(), role))
		read.awaitStarted(t, "the first resolution's claim read", publish.served)
		fake.AwaitArmedAt(t, "the first resolution's deadline, the arrival plus sendRequestBudget", start.Add(sendRequestBudget))
		fake.Set(start.Add(sendRequestBudget))
		read.requireEndedWith(t, "the first resolution's claim read", errFirstResolutionBudgetSpent)
		answer := publish.answer(t)
		if answer.status != http.StatusServiceUnavailable || answer.retryAfter != "1" ||
			!strings.HasPrefix(answer.Error, busUnansweredPrefix) || !strings.Contains(answer.Error, "read role "+role+"'s claim") {
			t.Fatalf("a role send whose first resolution's budget ended answered %d with Retry-After %q: %s; want the 503 with Retry-After 1 beginning %q and naming the claim read",
				answer.status, answer.retryAfter, answer.raw, busUnansweredPrefix)
		}
	})

	t.Run("case: a stored-copy read held in progress ends with the window as the stored-copy 503", func(t *testing.T) {
		start := time.Now().Add(time.Hour)
		fake := rig.onFakeClock(t, start)
		forwards := rig.gateForwards(func(forwardCall) (bus.StoredAck, error) { return bus.StoredAck{Sequence: 7, Duplicate: true}, nil })
		read := newHeldRead()
		rig.deps.storedReaders = heldStoredReader{reader: rig.deps.client, held: read}
		t.Cleanup(func() { rig.deps.storedReaders = nil })
		publish := rig.startPublish(t, fake, postJSON("/v1/messages/publish", roleBody(t, "ses_window_sender_"+id.New(), heldRole(t))))
		read.awaitStarted(t, "the read of the copy the duplicate verdict names", publish.served)
		fake.AwaitArmedAt(t, "the end of the role send's window, while the stored-copy read is held", start.Add(publishDeliveryWindow))
		fake.Set(start.Add(publishDeliveryWindow))
		read.requireEndedWith(t, "the stored-copy read", errPublishDeliveryWindowEnded)
		answer := publish.answer(t)
		requireUnread(t, "a role send whose stored-copy read the window ended", answer.status, answer.retryAfter, answer.raw, answer.line["outcome"])
		requireCode(t, "a role send whose stored-copy read the window ended", answer, "")
		if made := forwards.made.Load(); made != 1 {
			t.Fatalf("the role send made %d forwards, want the one whose verdict names the copy", made)
		}
	})
}
