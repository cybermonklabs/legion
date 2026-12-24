package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func grantOf(permissions natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: permissions.Publish, Deny: permissions.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: permissions.Subscribe, Deny: permissions.SubscribeDeny},
	}
}

type forger struct {
	conn    *natsgo.Conn
	sends   *natsgo.Subscription
	answers *natsgo.Subscription

	mu      sync.Mutex
	refused map[string]bool
	others  []error
}

func startForger(t *testing.T, url, seed, name string) *forger {
	t.Helper()
	f := &forger{refused: map[string]bool{}}
	conn, err := testnats.AwaitConnectSeed(t, url, seed, natsgo.Name(t.Name()+"/"+name),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if subject, ok := bus.RefusedPublishSubject(err); ok && errors.Is(err, natsgo.ErrPermissionViolation) {
				f.refused[subject] = true
				return
			}
			f.others = append(f.others, err)
		}))
	if err != nil {
		t.Fatalf("%s: connect: %v", name, err)
	}
	t.Cleanup(conn.Close)
	f.conn = conn
	if f.sends, err = conn.SubscribeSync(bus.NotificationTopicPrefix + ">"); err != nil {
		t.Fatalf("%s: subscribe %s>: %v", name, bus.NotificationTopicPrefix, err)
	}
	if f.answers, err = conn.SubscribeSync(natsgo.InboxPrefix + ">"); err != nil {
		t.Fatalf("%s: subscribe %s>: %v", name, natsgo.InboxPrefix, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("%s: flush its subscriptions: %v", name, err)
	}
	return f
}

func (f *forger) forge(t *testing.T, lane []string, reached, count int) []string {
	t.Helper()
	var replies, laneReplies []string
	for seen := 0; seen < reached; {
		msg, err := f.sends.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			f.mu.Lock()
			others := slices.Clone(f.others)
			f.mu.Unlock()
			t.Fatalf("the session took %d of the %d sends of the lane that reached the server: %v (its other asynchronous errors: %v)", seen, reached, err, others)
		}
		if msg.Reply != "" {
			replies = append(replies, msg.Reply)
		}
		if slices.Contains(lane, msg.Subject) && len(msg.Data) > 0 {
			seen++
			laneReplies = append(laneReplies, msg.Reply)
		}
	}
	for _, sub := range []*natsgo.Subscription{f.sends, f.answers} {
		pending, _, err := sub.Pending()
		if err != nil {
			t.Fatalf("read what the session's subscription to %s holds: %v", sub.Subject, err)
		}
		for range pending {
			msg, err := sub.NextMsgWithContext(testnats.Context(t))
			if err != nil {
				t.Fatalf("take what the session's subscription to %s holds: %v", sub.Subject, err)
			}
			switch {
			case sub == f.answers:
				replies = append(replies, msg.Subject)
			case msg.Reply != "":
				replies = append(replies, msg.Reply)
			}
		}
		if err := sub.Unsubscribe(); err != nil {
			t.Fatalf("unsubscribe the session from %s: %v", sub.Subject, err)
		}
	}
	body := fmt.Sprintf(`{"stream":%q,"seq":9999,"batch":"forged","count":%d}`, bus.Stream, count)
	slices.Sort(replies)
	for _, subject := range slices.Compact(replies) {
		if err := f.conn.Publish(subject, []byte(body)); err != nil {
			t.Fatalf("publish a forged commit answer on %s: %v", subject, err)
		}
	}
	if err := f.conn.Flush(); err != nil {
		t.Fatalf("flush the forged commit answers: %v", err)
	}
	return laneReplies
}

func (f *forger) unrefused(subjects []string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(subjects), func(subject string) bool { return f.refused[subject] })
}

func issueSubjectsOf(issue string) []string {
	return []string{
		contracts.LegacyDispatchIssueSubject(issue, "message.created"),
		contracts.DispatchIssueSubject("TT", issue, "message.created"),
	}
}

func publishedOf(t *testing.T, database *store.Store, written []model.Event) []int64 {
	t.Helper()
	ids := make([]int64, len(written))
	for i, event := range written {
		ids[i] = event.ID
	}
	rows, err := database.Pool.Query(context.Background(), `select id from events where id = any($1) and published_at is not null order by id`, ids)
	if err != nil {
		t.Fatalf("read the lane's published marks: %v", err)
	}
	published, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the lane's published marks: %v", err)
	}
	return published
}

func runOutboxOn(t *testing.T, conn *outboxConnection, database *store.Store, broker *events.Broker) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	serving := make(chan struct{})
	close(serving)
	startup := startupState{ctx: ctx, boot: bootConfig{OutboxLaneWindow: 200}, outboxClient: conn,
		database: database, broker: broker, met: metrics.New(), serving: serving}
	startup.startOutbox(startup.openOutboxPools())
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the outbox stopped", startup.outboxStopped)
	})
}

type forgedWindow struct {
	written []model.Event
	held    *testnats.Withheld
	forged  []string
	counted []int64
	stored  map[string][]string
}

func forgeOnALaneWindow(t *testing.T, adminURL string, proxy *testnats.Proxy, database *store.Store, broker *events.Broker, f *forger, issue string, routedAt int) forgedWindow {
	t.Helper()
	written := make([]model.Event, 20)
	for i := range written {
		actor := model.Actor{Kind: "session", ID: "outbox-writer"}
		if i == routedAt {
			actor = model.Actor{Kind: "user", ID: "alice"}
		}
		written[i] = model.Event{IssueKey: new(issue), Type: "message.created", Actor: actor,
			Payload: model.Message{ID: fmt.Sprintf("%s-forged-%02d", issue, i+1), IssueKey: new(issue), Body: fmt.Sprintf("%s-forged-%02d-only", issue, i+1)}}
	}
	held := proxy.Withhold("", fmt.Sprintf("%s-forged-%02d-only", issue, len(written)))
	t.Cleanup(held.Drop)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := store.RunWrite(t.Context(), tx, func(batch *store.WriteBatch) error {
		for i, event := range written {
			if err := broker.QueueAppend(batch, event, func(event model.Event) { written[i] = event }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("%s: append the lane's events: %v", issue, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, event := range written {
		broker.Publish(event)
	}
	testwait.Until(t, issue+": both sends of the lane's last event, the batch's commit among them, held at the proxy", func() (int, bool) {
		count := held.Count()
		return count, count == 2
	})
	lane := issueSubjectsOf(issue)
	sends := len(lane) * len(written)
	forged := f.forge(t, lane, sends-2, sends)
	testwait.Until(t, issue+": the server's refusal of each commit answer forged on the batch's reply subjects, or an event of the lane counted published", func() ([]string, bool) {
		missing := f.unrefused(forged)
		return missing, len(missing) == 0 || len(publishedOf(t, database, written)) > 0
	})
	stored := streamBySubject(t, adminURL)
	var counted []int64
	for _, id := range publishedOf(t, database, written) {
		for _, subject := range lane {
			if !slices.Contains(stored[subject], fmt.Sprint(id)) {
				counted = append(counted, id)
				break
			}
		}
	}
	return forgedWindow{written: written, held: held, forged: forged, counted: counted, stored: stored}
}

// A session's forged commit answer counts no event of Dispatch's outbox published, on the
// connection dialOutbox makes, over Postgres and a NATS server that enforces natsgrant's grants.
// Twenty events of one issue, committed in one transaction, go as one fast batch of their forty
// topic sends, and a proxy holds the batch's last event's two sends, its commit among them, so the
// stream holds thirty-eight and has not answered the commit. A session on a host's user, whose
// grant subscribes notifications.> and _INBOX.>, then publishes a whole-batch commit answer on
// every reply subject it has seen: the server refuses each one on the batch's reply subjects, and
// no event is counted published that the stream does not hold. Once the proxy lets the two sends
// go, every event is published and the stream holds each once, in order. The tenth event, a
// person's message on an issue routed to a role, is forwarded to the role's live holder on the
// same connection, and answered on the outbox's inbox (natsgrant.DispatchOutboxInbox) by the
// stream's acknowledgement of the copy it stores: the forward names its reply there, the stream
// holds the holder's copy once under the forward's Msg-Id, and the event is published.
// The control is a host's session whose grant also publishes Dispatch's reply prefix: its forged
// commit is taken, and the outbox counts the last event of that window published while the stream
// holds none of its sends.
func TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished(t *testing.T) {
	t.Parallel()
	const machine, host, role, holder = "outbox-forged-answer", "forged-answer-host", "reviewer", "forged-answer-holder"
	dispatchSeed, dispatchKey := testnats.User(t)
	sessionSeed, sessionKey := testnats.User(t)
	controlSeed, controlKey := testnats.User(t)
	control := natsgrant.Host(host)
	control.Publish = append(control.Publish, natsgrant.DispatchReplyPrefix(machine)+".>")
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: dispatchKey, Grant: grantOf(natsgrant.Dispatch(machine))},
		testnats.GrantedUser{Public: sessionKey, Grant: grantOf(natsgrant.Host(host))},
		testnats.GrantedUser{Public: controlKey, Grant: grantOf(control)},
	)
	admin := bustest.Fixture(testnats.Connect(t, server.AdminURL, natsgo.CustomInboxPrefix("_TEST_ADMIN")))
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	bustest.SetStreamAllowsBatches(t, admin, true)
	sessions := listenertest.OpenSessionRegistry(t, admin)
	if err := sessions.Put(holder, session.SessionEntry{MachineID: host, UpdatedAt: time.Now().UnixMilli(), SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	if _, _, err := listenertest.OpenRoleRegistry(t, admin).SetRole(holder, host, role, false); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}
	agent := contracts.LegacyAgentSubject(holder)
	forwards, err := admin.SubscribeSync(agent)
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatal(err)
	}

	database, broker := storetest.Open(t), events.NewBroker()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank) values ('T-1', 'TT', 1, 'Routed issue', 'role:` + role + `', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-2', 'TT', 2, 'Control issue', '{"kind":"user","id":"alice"}', 'V')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the issues: %v", err)
		}
	}
	proxy := testnats.StartProxy(t, server.URL())
	conn := dialOutboxAs(t, proxy.URL(), dispatchSeed, machine)
	testwait.Until(t, "the outbox's connection ready", func() (bool, bool) { return true, conn.Connected() })
	runOutboxOn(t, conn, database, broker)

	forging := startForger(t, server.URL(), sessionSeed, "a host's session")
	window := forgeOnALaneWindow(t, server.AdminURL, proxy, database, broker, forging, "T-1", 9)
	if len(window.counted) != 0 {
		t.Fatalf("events %v counted published that the stream does not hold (it holds %v): a session's forged commit answer reached the outbox's fast publisher before the stream's",
			window.counted, window.stored)
	}
	testwait.Until(t, "the server's refusal of each commit answer forged on the batch's reply subjects", func() ([]string, bool) {
		missing := forging.unrefused(window.forged)
		return missing, len(missing) == 0
	})

	window.held.Release()
	testwait.Until(t, "every event of the lane published", func() (int, bool) {
		published := len(publishedOf(t, database, window.written))
		return published, published == len(window.written)
	})
	want := make([]string, len(window.written))
	for i, event := range window.written {
		want[i] = fmt.Sprint(event.ID)
	}
	stored := streamBySubject(t, server.AdminURL)
	for _, subject := range issueSubjectsOf("T-1") {
		if !slices.Equal(stored[subject], want) {
			t.Fatalf("%s holds events %v, want each once in order %v", subject, stored[subject], want)
		}
	}
	if routed := want[9]; !slices.Equal(stored[agent], []string{routed}) {
		t.Fatalf("%s holds %v, want event %s's role forward once", agent, stored[agent], routed)
	}
	if len(stored) != 3 {
		t.Fatalf("the stream holds other subjects too: %v", stored)
	}
	forward, err := forwards.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatalf("the role forward to %s: %v", agent, err)
	}
	if inbox := natsgrant.DispatchOutboxInbox(machine) + "."; !strings.HasPrefix(forward.Reply, inbox) {
		t.Fatalf("the role forward to %s is answered on %q, want under the outbox's inbox %s", agent, forward.Reply, inbox)
	}
	kept, err := js.GetLastMsg(bus.Stream, agent)
	if err != nil {
		t.Fatalf("read the holder's stored copy: %v", err)
	}
	if id := forward.Header.Get(natsgo.MsgIdHdr); id == "" || kept.Header.Get(natsgo.MsgIdHdr) != id {
		t.Fatalf("the holder's stored copy carries Msg-Id %q, want the forward's %q", kept.Header.Get(natsgo.MsgIdHdr), id)
	}

	t.Run("control: a host's session whose grant also publishes Dispatch's reply prefix has its forged commit taken", func(t *testing.T) {
		taken := forgeOnALaneWindow(t, server.AdminURL, proxy, database, broker, startForger(t, server.URL(), controlSeed, "the control session"), "T-2", -1)
		if last := taken.written[len(taken.written)-1].ID; !slices.Contains(taken.counted, last) {
			t.Fatalf("the control window counts %v published that the stream does not hold (it holds %v), want its last event %d among them: the forged commit was not taken",
				taken.counted, taken.stored, last)
		}
	})
}
