//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var resumeSession = listenerSession{
	SessionID: "resume-session", Title: "resume", Roles: []string{}, Capabilities: []string{"btw", "aside", "steer"},
}

type deliveryUnderTest struct {
	what, table, key string
}

func messageDelivery(what, key string) deliveryUnderTest {
	return deliveryUnderTest{what: what, table: "message_deliveries", key: key}
}

func mentionDelivery(what, key string) deliveryUnderTest {
	return deliveryUnderTest{what: what, table: "comment_deliveries", key: key}
}

func (d deliveryUnderTest) owner() (column, receipt, field, id string) {
	id, _, _ = strings.Cut(d.key, ":")
	if d.table == "message_deliveries" {
		return "message_id", "message.delivery", "message_id", id
	}
	return "comment_id", "comment.delivery", "comment_id", id
}

func (d deliveryUnderTest) attempts(t *testing.T, database *store.Store) []string {
	t.Helper()
	column, _, _, id := d.owner()
	rows, err := database.Pool.Query(context.Background(),
		`select attempt::text || ':' || state from `+d.table+` where `+column+` = $1 order by attempt`, id)
	if err != nil {
		t.Fatalf("read the attempts of %s: %v", d.what, err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the attempts of %s: %v", d.what, err)
	}
	return states
}

func (d deliveryUnderTest) receipts(t *testing.T, database *store.Store) int {
	t.Helper()
	_, receipt, field, id := d.owner()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events
		where type = $1 and payload ->> $2 = $3 and (payload ->> 'attempt')::int = 1
	`, receipt, field, id).Scan(&count); err != nil {
		t.Fatalf("count the receipts of %s: %v", d.what, err)
	}
	return count
}

func requireDeliveredOnce(t *testing.T, pair *dispatchPair, listener *fakeListener, within time.Duration, deliveries ...deliveryUnderTest) {
	t.Helper()
	began := time.Now()
	unsettled := false
	for _, delivery := range deliveries {
		states := testwait.UntilPolling(t, 100*time.Millisecond, fmt.Sprintf("%s to end each of its attempts, or %v to pass", delivery.what, within), func() ([]string, bool) {
			states := delivery.attempts(t, pair.database)
			pending := len(states) == 0 || slices.ContainsFunc(states, func(state string) bool {
				return strings.HasSuffix(state, ":pending")
			})
			return states, !pending || time.Since(began) >= within
		})
		waited := time.Since(began)
		if !slices.Equal(states, []string{"1:sent"}) {
			t.Errorf("%s reads %v %v after the row began waiting; want attempt 1 alone, sent", delivery.what, states, waited.Round(time.Millisecond))
			unsettled = true
			continue
		}
		t.Logf("%s read sent %v after the row began waiting, %v inside its %v bound",
			delivery.what, waited.Round(time.Millisecond), (within - waited).Round(time.Millisecond), within)
		if sends := listener.sendsUnder(delivery.key); len(sends) != 1 || sends[0].Duplicate || sends[0].Recipient != resumeSession.SessionID {
			t.Errorf("%s: the listener answered %+v under %s; want one new send to %s",
				delivery.what, sends, delivery.key, resumeSession.SessionID)
		}
		if receipts := delivery.receipts(t, pair.database); receipts != 1 {
			t.Errorf("%s: attempt 1 has %d delivery receipts, want one", delivery.what, receipts)
		}
	}
	if unsettled {
		t.Fatalf("the processes' output:\nA:\n%s\nB:\n%s", pair.a.Output.String(), pair.b.Output.String())
	}
}

func recordChosenWaits(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create table chosen_waits (post_id uuid, wait interval);
		create function record_intent_wait() returns trigger language plpgsql as $$
		begin
			insert into chosen_waits select new.post_id, new.next_attempt_at - now()
			where not exists (select from event_delivery_state s where s.id = new.event_id and s.published_at is null);
			return new;
		end $$;
		create function record_event_wait() returns trigger language plpgsql as $$
		begin
			insert into chosen_waits select d.post_id, greatest(new.next_attempt_at - now(), '0')
			from delivery_intents d where d.event_id = new.id and d.state = 'pending';
			return new;
		end $$;
		create trigger intent_wait after update of next_attempt_at on delivery_intents for each row
			when (new.next_attempt_at is distinct from old.next_attempt_at and new.next_attempt_at is not null)
			execute function record_intent_wait();
		create trigger event_wait after update of next_attempt_at on event_delivery_state for each row
			when (new.next_attempt_at is distinct from old.next_attempt_at and new.next_attempt_at is not null)
			execute function record_event_wait();
	`); err != nil {
		t.Fatalf("record the waits that the relay chooses: %v", err)
	}
}

func (d deliveryUnderTest) chosenWaits(t *testing.T, database *store.Store) []time.Duration {
	t.Helper()
	_, _, _, id := d.owner()
	rows, err := database.Pool.Query(context.Background(), `select wait from chosen_waits where post_id = $1`, id)
	if err != nil {
		t.Fatalf("read the waits chosen for %s: %v", d.what, err)
	}
	waits, err := pgx.CollectRows(rows, pgx.RowTo[time.Duration])
	if err != nil {
		t.Fatalf("read the waits chosen for %s: %v", d.what, err)
	}
	return waits
}

func (p *dispatchProcess) sendInBackground(method, path, body string) {
	go func() { _, _ = p.trySend(method, path, body, asUser(dispatchTestLogin)) }()
}

const relayWait = 30 * time.Second

func TestADeliveryAKilledProcessLeftPendingIsSentByTheOther(t *testing.T) {
	t.Parallel()
	t.Run("killed while sending", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		listener := startFakeListener(t, resumeSession)
		sends := listener.hold(listenerSend)
		env := listener.quickSweepEnv()
		env["DISPATCH_TEST_ENVOY_CALL_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
		pair := startPair(t, env)
		holder, _ := waitForPublisher(t, pair)
		project := uniqueProjectKey(t, "RSM")
		pair.a.createProject(t, project, "Resumed deliveries")
		issue, _ := pair.a.createIssueIn(t, project, "Mentioned while sending", "spec")

		pair.a.sendInBackground(http.MethodPost, "/api/v1/agents/"+resumeSession.SessionID+"/messages",
			`{"body":"A direct message","delivery":"steer"}`)
		direct := sends.next(t, "the direct message's send")
		pair.a.sendInBackground(http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			fmt.Sprintf(`{"body":"A mention","mentions":[{"target":"session:%s"}]}`, resumeSession.SessionID))
		mention := sends.next(t, "the mention's send")
		if !strings.Contains(mention.subject, ":session:"+resumeSession.SessionID+":") {
			t.Fatalf("the send after the direct message's is %s %s, want the mention's: the 5 s call window no longer ends a held call, so no retry of one comes first", mention.route, mention.subject)
		}
		var broadcast struct {
			Recipients []struct {
				Message struct {
					ID string `json:"id"`
				} `json:"message"`
			} `json:"recipients"`
		}
		answer := pair.a.call(t, http.MethodPost, "/api/v1/broadcasts", fmt.Sprintf(
			`{"body":"A broadcast","delivery":"steer","session_ids":[%q]}`,
			resumeSession.SessionID), http.StatusCreated)
		if err := json.Unmarshal(answer, &broadcast); err != nil || len(broadcast.Recipients) != 1 || broadcast.Recipients[0].Message.ID == "" {
			t.Fatalf("read the broadcast's one recipient: %v: %s", err, answer)
		}

		holder.kill(t)
		requireAbandoned(t, direct, mention)
		sends.Release()
		requireDeliveredOnce(t, pair, listener, relayWait,
			messageDelivery("the direct message", direct.subject),
			mentionDelivery("the mention", mention.subject),
			messageDelivery("the broadcast recipient's message", broadcast.Recipients[0].Message.ID+":steer"),
		)
	})

	t.Run("killed before the send", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		listener := startFakeListener(t, resumeSession)
		lookups := listener.hold(listenerRegistry)
		env := listener.quickSweepEnv()
		env["DISPATCH_TEST_ENVOY_CALL_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
		pair := startPair(t, env)
		holder, _ := waitForPublisher(t, pair)
		pair.a.sendInBackground(http.MethodPost, "/api/v1/agents/"+resumeSession.SessionID+"/messages",
			`{"body":"Stored, then killed","delivery":"steer"}`)
		lookup := lookups.next(t, "the direct message's registry read")
		holder.kill(t)
		requireAbandoned(t, lookup)
		lookups.Release()
		var messageID string
		if err := pair.database.Pool.QueryRow(context.Background(),
			`select id::text from messages where target = $1`, "session:"+resumeSession.SessionID,
		).Scan(&messageID); err != nil {
			t.Fatalf("read the stored message: %v", err)
		}
		requireDeliveredOnce(t, pair, listener, relayWait,
			messageDelivery("the message stored before the kill", messageID+":steer"))
	})
}

func cancelOnceHeld(t *testing.T, p *dispatchProcess, listener *fakeListener, path, body string) string {
	t.Helper()
	sends := listener.hold(listenerSend)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	local := make(chan string, 1)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(got httptrace.GotConnInfo) {
		select {
		case local <- got.Conn.LocalAddr().String():
		default:
		}
	}})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url(path), strings.NewReader(body))
	if err != nil {
		t.Fatalf("build POST %s: %v", path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", dispatchTestLogin)
	served := logLine(accesslog.Message, "method", http.MethodPost, "path", path)
	servedBefore := len(p.linesMatching(served))
	answered := make(chan bool, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if err == nil {
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		answered <- err == nil
	}()
	remote := testwait.Receive(t, "the connection of POST "+path, local)
	held := sends.next(t, "the send of POST "+path)
	cancel()
	ended := contextEndedFor(path, remote)
	if !testwait.Receive(t, "POST "+path+" to return after its cancellation", answered) {
		testwait.Until(t, fmt.Sprintf("Dispatch to end the context of POST %s from %s", path, remote), func() (bool, bool) {
			logged := p.loggedLine(ended) || len(p.linesMatching(served)) > servedBefore
			return logged, logged
		})
	}
	sends.Release()
	return held.subject
}

func sweepPastGiveUp(t *testing.T) time.Duration {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return math.MaxInt64
	}
	return time.Until(end)
}

func TestASendWhoseRequestIsCancelledAfterItsCommitReachesItsRecipient(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	listener := startFakeListener(t, resumeSession)
	env := listener.processEnv()
	env["DISPATCH_TEST_ENVOY_CALL_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = sweepPastGiveUp(t).String()
	pair := startPair(t, env)
	project := uniqueProjectKey(t, "CNL")
	pair.a.createProject(t, project, "Cancelled requests")
	issue, _ := pair.a.createIssueIn(t, project, "Mentioned, then cut off", "spec")

	direct := cancelOnceHeld(t, pair.a, listener, "/api/v1/agents/"+resumeSession.SessionID+"/messages",
		`{"body":"Cut off after its commit","delivery":"steer"}`)
	mention := cancelOnceHeld(t, pair.a, listener, "/api/v1/issues/"+issue+"/comments",
		fmt.Sprintf(`{"body":"A mention cut off after its commit","mentions":[{"target":"session:%s"}]}`, resumeSession.SessionID))
	requireDeliveredOnce(t, pair, listener, 15*time.Second,
		messageDelivery("the direct message", direct),
		mentionDelivery("the mention", mention),
	)
}

func takeOverDeliveries(t *testing.T, database *store.Store, messageBody, commentBody string) (direct, mention deliveryUnderTest) {
	t.Helper()
	storedID := func(table, body string) string {
		return testwait.Until(t, fmt.Sprintf("%q to be stored in %s", body, table), func() (string, bool) {
			var id string
			err := database.Pool.QueryRow(context.Background(),
				`select id::text from `+table+` where body = $1`, body).Scan(&id)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("read the stored %s %q: %v", table, body, err)
			}
			return id, err == nil
		})
	}
	direct = messageDelivery("the direct message", storedID("messages", messageBody)+":steer")
	mention = mentionDelivery("the mention",
		storedID("comments", commentBody)+":session:"+resumeSession.SessionID+":steer")
	return direct, mention
}

func sendDuringTakeOver(t *testing.T, p *dispatchProcess, database *store.Store, issue, what string) (direct, mention deliveryUnderTest) {
	t.Helper()
	messageBody, commentBody := "A direct message "+what, "A mention "+what
	p.sendInBackground(http.MethodPost, "/api/v1/agents/"+resumeSession.SessionID+"/messages",
		fmt.Sprintf(`{"body":%q,"delivery":"steer"}`, messageBody))
	p.sendInBackground(http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		fmt.Sprintf(`{"body":%q,"mentions":[{"target":"session:%s"}]}`, commentBody, resumeSession.SessionID))
	return takeOverDeliveries(t, database, messageBody, commentBody)
}

func requireWaitingOutTheTakeOver(t *testing.T, database *store.Store, listener *fakeListener, deliveries ...deliveryUnderTest) {
	t.Helper()
	claimed := func(delivery deliveryUnderTest) bool {
		column, _, _, id := delivery.owner()
		var held bool
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) = 1 and bool_and(state = 'pending' and claimed_at is not null)
			from `+delivery.table+` where `+column+` = $1
		`, id).Scan(&held); err != nil {
			t.Fatalf("read the attempts of %s: %v", delivery.what, err)
		}
		return held
	}
	testwait.Until(t, "the relay to wait out the take-over: at least 5 reads of the session during it, with every attempt pending under its claim", func() (lazyText, bool) {
		reads := listener.readsDuringTakeOver(resumeSession.SessionID)
		waiting := reads >= 5
		for _, delivery := range deliveries {
			waiting = waiting && claimed(delivery)
		}
		return func() string {
			read := fmt.Sprintf("%d reads of the session", reads)
			for _, delivery := range deliveries {
				read += fmt.Sprintf("; %s reads %v", delivery.what, delivery.attempts(t, database))
			}
			return read
		}, waiting
	})
}

const quickTakeoverWindow = time.Second

// If this test fails because it is brittle, delete it.
func TestASendDuringAListenerTakeOverReachesItsSession(t *testing.T) {
	t.Parallel()
	t.Run("sent during the take-over", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		listener := startFakeListener(t, resumeSession)
		env := listener.processEnv()
		env["DISPATCH_TEST_ENVOY_CALL_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
		env["DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW"] = testwait.UntilGiveUp(t).String()
		pair := startPair(t, env)
		project := uniqueProjectKey(t, "TKO")
		pair.a.createProject(t, project, "Listener take-over")
		issue, _ := pair.a.createIssueIn(t, project, "Mentioned during a take-over", "spec")

		recordChosenWaits(t, pair.database)
		listener.takeOver(time.Second, time.Second, 2500*time.Millisecond, 1500*time.Millisecond)
		direct, mention := sendDuringTakeOver(t, pair.a, pair.database, issue, "sent during a take-over")
		defer func() {
			for _, delivery := range []deliveryUnderTest{direct, mention} {
				if !listener.metStartingGate(delivery.key) {
					t.Errorf("%s: no send under %s met the starting gate; the row must cover a send answered 503 "+
						"\"service starting\"", delivery.what, delivery.key)
				}
				waits := delivery.chosenWaits(t, pair.database)
				if len(waits) == 0 {
					t.Errorf("%s: no wait before a next try was recorded, and its first try met the take-over", delivery.what)
				}
				var planned time.Duration
				for _, wait := range waits {
					planned += wait
				}
				if planned > 10*time.Second {
					t.Errorf("%s: the relay chose the waits %v, %v in all; want it to reach the session within 10s of its first try",
						delivery.what, waits, planned)
				}
			}
		}()
		requireDeliveredOnce(t, pair, listener, testwait.UntilGiveUp(t), direct, mention)
	})

	t.Run("sent to a session the listener never knows", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		listener := startFakeListener(t, resumeSession)
		env := listener.processEnv()
		env["DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW"] = quickTakeoverWindow.String()
		pair := startPair(t, env)
		conn := testnats.Connect(t, pair.nats)
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("JetStream context: %v", err)
		}
		head := streamHead(t, js)
		started := time.Now()
		var message model.Message
		if err := json.Unmarshal(pair.a.call(t, http.MethodPost, "/api/v1/agents/never-known/messages",
			`{"body":"To nobody","delivery":"steer"}`, http.StatusCreated), &message); err != nil {
			t.Fatalf("decode the message: %v", err)
		}
		if len(message.Deliveries) != 1 || message.Deliveries[0].Attempt != 1 ||
			(message.Deliveries[0].State != "queued" && message.Deliveries[0].State != "pending") ||
			message.Deliveries[0].Error != nil || message.Deliveries[0].SessionID != "never-known" {
			t.Fatalf("deliveries = %#v, want attempt 1 for never-known queued or still pending, with no error",
				message.Deliveries)
		}
		gone := messageDelivery("the message to nobody", message.ID+":steer")
		type attemptRead struct{ state, envelope string }
		var read attemptRead
		testwait.WithinPolling(t, 15*time.Second, 100*time.Millisecond, "attempt 1 of "+gone.what+" to leave pending", func() bool {
			if err := pair.database.Pool.QueryRow(context.Background(), `
				select state, coalesce(envelope_id, '') from message_deliveries where message_id = $1 and attempt = 1
			`, message.ID).Scan(&read.state, &read.envelope); err != nil {
				t.Fatalf("read attempt 1 of %s: %v", gone.what, err)
			}
			return read.state != "pending"
		})
		if took := time.Since(started); read.state != "queued" || read.envelope == "" || took > 15*time.Second {
			t.Fatalf("%s reads attempt 1 %s naming the envelope %q %v after the send was made, want it queued "+
				"naming its envelope within 15s: the relay waits the %v take-over window out and settles it queued",
				gone.what, read.state, read.envelope, took, quickTakeoverWindow)
		}
		if states := gone.attempts(t, pair.database); !slices.Equal(states, []string{"1:queued"}) {
			t.Fatalf("%s reads %v, want attempt 1 alone, queued", gone.what, states)
		}
		if receipts := gone.receipts(t, pair.database); receipts != 1 {
			t.Fatalf("%s: attempt 1 has %d delivery receipts, want one", gone.what, receipts)
		}
		subject := contracts.LegacyAgentSubject("never-known")
		var held []string
		for _, stored := range readStreamMessagesFrom(t, js, head) {
			if stored.subject == subject {
				held = append(held, stored.item.EventID+" under "+stored.item.DedupeKey)
			}
		}
		want := read.envelope + " under " +
			contracts.AgentSendDedupeKey("never-known", message.ID+":steer")
		if !slices.Equal(held, []string{want}) {
			t.Fatalf("the stream holds %q on %s, want the one envelope attempt 1 names, %q", held, subject, want)
		}
	})

	t.Run("killed during the wait", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		listener := startFakeListener(t, resumeSession)
		pair := startPair(t, listener.quickSweepEnv())
		holder, _ := waitForPublisher(t, pair)
		project := uniqueProjectKey(t, "TKK")
		pair.a.createProject(t, project, "Killed during a take-over")
		issue, _ := pair.a.createIssueIn(t, project, "Mentioned, then killed", "spec")

		listener.takeOver(time.Hour, 0, 0, 0)
		direct, mention := sendDuringTakeOver(t, pair.a, pair.database, issue, "killed during a take-over")
		requireWaitingOutTheTakeOver(t, pair.database, listener, direct, mention)
		holder.kill(t)
		listener.endTakeOver()
		requireDeliveredOnce(t, pair, listener, relayWait, direct, mention)
	})
}
