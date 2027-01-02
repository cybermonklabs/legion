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
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
	"github.com/sjawhar/envoy/testnatsstream"
)

func grantOf(permissions natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: permissions.Publish, Deny: permissions.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: permissions.Subscribe, Deny: permissions.SubscribeDeny},
	}
}

type forgedAnswer struct{ subject, body string }

type forger struct {
	conn    *natsgo.Conn
	answers func(t *testing.T, lane string, reached, count int) (forged []forgedAnswer, checked []string)

	mu      sync.Mutex
	refused map[string]bool
	others  []error
}

func connectForger(t *testing.T, url, seed, name string) *forger {
	t.Helper()
	f := &forger{refused: map[string]bool{}}
	conn, err := testnats.AwaitConnectSeed(t, url, seed, natsgo.Name(t.Name()+"/"+name),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if subject, ok := envoybustest.RefusedPublishSubject(err); ok && errors.Is(err, natsgo.ErrPermissionViolation) {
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
	return f
}

func forgedCommit(count int) string {
	return fmt.Sprintf(`{"stream":%q,"seq":9999,"batch":"forged","count":%d}`, testnatsstream.NotificationsStream, count)
}

func hostForger(url, seed, name string) func(t *testing.T, lane string) *forger {
	return func(t *testing.T, _ string) *forger {
		t.Helper()
		f := connectForger(t, url, seed, name)
		sends, err := f.conn.SubscribeSync(envoybustest.NotificationTopicPrefix + ">")
		if err != nil {
			t.Fatalf("%s: subscribe %s>: %v", name, envoybustest.NotificationTopicPrefix, err)
		}
		answers, err := f.conn.SubscribeSync(natsgo.InboxPrefix + ">")
		if err != nil {
			t.Fatalf("%s: subscribe %s>: %v", name, natsgo.InboxPrefix, err)
		}
		if err := f.conn.Flush(); err != nil {
			t.Fatalf("%s: flush its subscriptions: %v", name, err)
		}
		f.answers = func(t *testing.T, lane string, reached, count int) ([]forgedAnswer, []string) {
			t.Helper()
			var replies, laneReplies []string
			for seen := 0; seen < reached; {
				msg, err := sends.NextMsgWithContext(testnats.Context(t))
				if err != nil {
					f.mu.Lock()
					others := slices.Clone(f.others)
					f.mu.Unlock()
					t.Fatalf("%s took %d of the %d sends of the lane that reached the server: %v (its other asynchronous errors: %v)", name, seen, reached, err, others)
				}
				if msg.Reply != "" {
					replies = append(replies, msg.Reply)
				}
				if msg.Subject == lane && len(msg.Data) > 0 {
					seen++
					laneReplies = append(laneReplies, msg.Reply)
				}
			}
			for _, sub := range []*natsgo.Subscription{sends, answers} {
				pending, _, err := sub.Pending()
				if err != nil {
					t.Fatalf("read what %s's subscription to %s holds: %v", name, sub.Subject, err)
				}
				for range pending {
					msg, err := sub.NextMsgWithContext(testnats.Context(t))
					if err != nil {
						t.Fatalf("take what %s's subscription to %s holds: %v", name, sub.Subject, err)
					}
					switch {
					case sub == answers:
						replies = append(replies, msg.Subject)
					case msg.Reply != "":
						replies = append(replies, msg.Reply)
					}
				}
				if err := sub.Unsubscribe(); err != nil {
					t.Fatalf("unsubscribe %s from %s: %v", name, sub.Subject, err)
				}
			}
			slices.Sort(replies)
			var forged []forgedAnswer
			for _, subject := range slices.Compact(replies) {
				forged = append(forged, forgedAnswer{subject, forgedCommit(count)})
			}
			return forged, laneReplies
		}
		return f
	}
}

func nativeSessionForger(url, adminURL, seed, sessionID string) func(t *testing.T, lane string) *forger {
	return func(t *testing.T, lane string) *forger {
		t.Helper()
		f := connectForger(t, url, seed, "native session "+sessionID)
		admin := testnats.Connect(t, adminURL)
		t.Cleanup(admin.Close)
		window, err := admin.SubscribeSync(lane)
		if err != nil {
			t.Fatalf("the admin subscribes %s: %v", lane, err)
		}
		if err := admin.Flush(); err != nil {
			t.Fatalf("flush the admin's subscription: %v", err)
		}
		f.answers = func(t *testing.T, _ string, _, count int) ([]forgedAnswer, []string) {
			t.Helper()
			first, err := window.NextMsgWithContext(testnats.Context(t))
			if err != nil {
				t.Fatalf("the admin's view of the batch's first message: %v", err)
			}
			tokens := strings.Split(first.Reply, ".")
			if len(tokens) <= 5 {
				t.Fatalf("the batch's first message carries no batch reply subject: %q", first.Reply)
			}
			prefix := strings.Join(tokens[:len(tokens)-5], ".") + "." + sessionID
			forged := []forgedAnswer{
				{prefix + ".ack", `{"type":"ack","seq":1000,"msgs":1}`},
				{prefix + ".commit", forgedCommit(count)},
			}
			return forged, []string{forged[0].subject, forged[1].subject}
		}
		return f
	}
}

func (f *forger) forge(t *testing.T, lane string, reached, count int) []string {
	t.Helper()
	forged, checked := f.answers(t, lane, reached, count)
	for _, answer := range forged {
		if err := f.conn.Publish(answer.subject, []byte(answer.body)); err != nil {
			t.Fatalf("publish a forged answer on %s: %v", answer.subject, err)
		}
	}
	if err := f.conn.Flush(); err != nil {
		t.Fatalf("flush the forged answers: %v", err)
	}
	return checked
}

func (f *forger) unrefused(subjects []string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(subjects), func(subject string) bool { return f.refused[subject] })
}

func issueSubjectOf(issue string) string {
	return contracts.DispatchIssueSubject("TT", issue, "message.created")
}

func publishedOf(t *testing.T, database *store.Store, written []model.Event) []int64 {
	t.Helper()
	ids := make([]int64, len(written))
	for i, event := range written {
		ids[i] = event.ID
	}
	rows, err := database.Pool.Query(context.Background(), `select id from event_delivery where id = any($1) and published_at is not null order by id`, ids)
	if err != nil {
		t.Fatalf("read the lane's published marks: %v", err)
	}
	published, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the lane's published marks: %v", err)
	}
	return published
}

func runOutboxOn(t *testing.T, path *envoybustest.ReplyPath, shared *envoybustest.Client, database *store.Store, broker *events.Broker, window int) *startupState {
	t.Helper()
	return runOutboxGated(t, path, shared, database, broker, window, false)
}

func runGuardedOutboxOn(t *testing.T, path *envoybustest.ReplyPath, shared *envoybustest.Client, database *store.Store, broker *events.Broker, window int, url, seed string) *startupState {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	env := envGetter(map[string]string{"NATS_NKEY_SEED": seed})
	credential, _, credentialErr := resolveNATSCredential(env)
	if credentialErr != nil {
		t.Fatalf("resolve the worker's NATS credential: %v", credentialErr)
	}
	worker := &startupState{ctx: ctx, natsClient: shared, database: database, env: env,
		boot: bootConfig{Roles: dispatchroles.All, ControllerDeliveryGate: true, NATSCredential: credential}}
	stop, err := worker.startControllerDeliveryService("guarded-outbox", []string{url})
	if err != nil {
		t.Fatalf("start the worker's controller delivery service: %v", err)
	}
	t.Cleanup(stop)
	return runOutboxGated(t, path, shared, database, broker, window, true)
}

func runOutboxGated(t *testing.T, path *envoybustest.ReplyPath, shared *envoybustest.Client, database *store.Store, broker *events.Broker, window int, gated bool) *startupState {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	serving := make(chan struct{})
	close(serving)
	startup := &startupState{ctx: ctx, runner: jobRunner{roles: workerRole}, outboxLaneWindow: window, replyPath: path, natsClient: shared,
		database: database, broker: broker, met: metrics.New(), serving: serving, listenerHub: &pglisten.Hub{}, boot: bootConfig{ControllerDeliveryGate: gated}}
	startup.wakes.outboxEvents = startup.listenerHub.Wake(events.EventsChannel)
	startup.configureLogWaker()
	runInBackground(t, "the process's read of the event log", startup.logWaker.Run)
	startup.startOutbox(startup.openOutboxPools())
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the outbox stopped", startup.outboxStopped)
	})
	return startup
}

// takeNoAtomicBatches sets the notifications stream as production serves it: the stream takes no
// atomic batches.
func takeNoAtomicBatches(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	config := stream.CachedInfo().Config
	config.AllowAtomicPublish = false
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("keep atomic batches off on %s: %v", testnatsstream.NotificationsStream, err)
	}
}

func seedRoleHolder(t *testing.T, admin *natsgo.Conn, holder, host, role string) {
	t.Helper()
	sessions := roleresolutiontest.OpenSessionRegistry(t, admin)
	if err := sessions.Put(holder, roleresolution.SessionEntry{MachineID: host, UpdatedAt: time.Now().UnixMilli(), SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	if _, _, err := roleresolutiontest.OpenRoleRegistry(t, admin).SetRole(holder, host, role, false); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}
}

type forgedWindow struct {
	written []model.Event
	held    *testnats.Withheld
	forged  []string
	counted []int64
	stored  map[string][]string
	forging *forger
}

func publishedAndNotStored(t *testing.T, database *store.Store, adminURL, issue string, written []model.Event) ([]int64, map[string][]string) {
	t.Helper()
	published := publishedOf(t, database, written)
	stored := streamBySubject(t, adminURL)
	return slices.DeleteFunc(published, func(id int64) bool {
		return slices.Contains(stored[issueSubjectOf(issue)], fmt.Sprint(id))
	}), stored
}

func forgeOnALaneWindow(t *testing.T, adminURL string, proxy *testnats.Proxy, database *store.Store, broker *events.Broker, start func(t *testing.T, lane string) *forger, issue string, routedAt int) forgedWindow {
	t.Helper()
	lane := issueSubjectOf(issue)
	f := start(t, lane)
	written := make([]model.Event, 20)
	for i := range written {
		actor := model.Actor{Kind: "session", ID: "outbox-writer"}
		if i == routedAt {
			actor = model.Actor{Kind: "user", ID: "alice"}
		}
		written[i] = model.Event{IssueKey: new(issue), Type: "message.created", Actor: actor,
			Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("%s-forged-%02d", issue, i+1), IssueKey: new(issue), Body: fmt.Sprintf("%s-forged-%02d-only", issue, i+1)}}}
	}
	held := proxy.WithholdFrom("", fmt.Sprintf("%s-forged-%02d-only", issue, len(written)))
	t.Cleanup(held.Drop)
	appendEvents(t, database, broker, written)
	testwait.Until(t, issue+": the send of the lane's last event, the batch's commit, held at the proxy", func() (int, bool) {
		count := held.Count()
		return count, count >= 1
	})
	forged := f.forge(t, lane, len(written)-1, len(written))
	testwait.Until(t, issue+": the server's refusal of each answer forged on the batch's reply subjects, or an event of the lane counted published", func() ([]string, bool) {
		missing := f.unrefused(forged)
		return missing, len(missing) == 0 || len(publishedOf(t, database, written)) > 0
	})
	counted, stored := publishedAndNotStored(t, database, adminURL, issue, written)
	return forgedWindow{written: written, held: held, forged: forged, counted: counted, stored: stored, forging: f}
}

// A session's forged commit answer counts no event of Dispatch's outbox published, on the reply
// path dialOutbox makes, over Postgres and a NATS server that enforces natsgrant's grants. Twenty
// events of one issue, committed in one transaction, go as one fast batch of their twenty topic
// sends, and a proxy holds the last event's send, the batch's commit, so the stream holds nineteen
// and has not answered the commit. A session then forges the stream's answers to
// the batch: a native session's grant publishes a flow acknowledgement and then a whole-batch commit
// answer under the outbox's inbox with its own session id (<the batch's inbox>.<session id>.<token>),
// the inbox read from the admin's view of the batch's first message; a host's session, whose grant
// subscribes notifications.> and _INBOX.>, publishes a whole-batch commit answer on every reply
// subject it has seen. The server refuses each forged answer on the batch's reply subjects, and no
// event is counted published that the stream does not hold. Once the proxy lets the send go,
// every event is published and the stream holds each once, in order. The tenth event, a person's
// message on an issue routed to a role, is forwarded to the role's live holder on the same
// connection, and answered on the outbox's inbox (natsgrant.DispatchOutboxInbox) by the stream's
// acknowledgement of the copy it stores: the forward names its reply there, the stream holds the
// holder's copy once under the forward's Msg-Id, and the event is published. Each row's control is
// a session of the same kind whose grant also publishes Dispatch's reply prefix (<prefix>.>): its
// forged answers are taken, and the outbox counts the last event of that window published while the
// stream does not hold its send.
func TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished(t *testing.T) {
	t.Parallel()
	const machine, host, role, holder = "outbox-forged-answer", "forged-answer-host", "reviewer", "forged-answer-holder"
	for _, row := range []struct {
		name    string
		grant   func(t *testing.T, sessionID string) natsgrant.Permissions
		forging func(url, adminURL, seed, sessionID string) func(t *testing.T, lane string) *forger
	}{
		{
			name: "a native session's grant",
			grant: func(t *testing.T, sessionID string) natsgrant.Permissions {
				grant, err := natsgrant.Session(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				return grant
			},
			forging: nativeSessionForger,
		},
		{
			name: "a host's grant",
			grant: func(*testing.T, string) natsgrant.Permissions {
				return natsgrant.FamilyDeny(natsgrant.Host(host), natsgrant.FamilyGrantHost)
			},
			forging: func(url, _, seed, sessionID string) func(t *testing.T, lane string) *forger {
				return hostForger(url, seed, sessionID)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const forging, controlling = "forging-session", "control-session"
			dispatchSeed, dispatchKey := testnats.User(t)
			sessionSeed, sessionKey := testnats.User(t)
			controlSeed, controlKey := testnats.User(t)
			control := row.grant(t, controlling)
			control.Publish = append(control.Publish, natsgrant.DispatchReplyPrefix(machine)+".>")
			server := testnats.StartGranted(t,
				testnats.GrantedUser{Public: dispatchKey, Grant: grantOf(natsgrant.FamilyDeny(natsgrant.Dispatch(machine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch))},
				testnats.GrantedUser{Public: sessionKey, Grant: grantOf(row.grant(t, forging))},
				testnats.GrantedUser{Public: controlKey, Grant: grantOf(control)},
			)
			admin := envoybustest.Fixture(testnats.Connect(t, server.AdminURL, natsgo.CustomInboxPrefix("_TEST_ADMIN")))
			t.Cleanup(admin.Close)
			js, err := admin.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.AddStream(&natsgo.StreamConfig{Name: testnatsstream.NotificationsStream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage}); err != nil {
				t.Fatal(err)
			}
			envoybustest.SetStreamAllowsBatches(t, admin, true)
			takeNoAtomicBatches(t, admin)
			seedRoleHolder(t, admin, holder, host, role)
			agent := contracts.LegacyAgentSubject(holder)
			forwards, err := admin.SubscribeSync(agent)
			if err != nil {
				t.Fatal(err)
			}
			if err := admin.Flush(); err != nil {
				t.Fatal(err)
			}

			database, broker := storetest.Open(t), events.NewBroker()
			seedIssues(t, database,
				`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
				`insert into issues (key, project_key, number, title, route, created_by, rank) values ('T-1', 'TT', 1, 'Routed issue', 'role:`+role+`', '{"kind":"user","id":"alice"}', 'U')`,
				`insert into issues (key, project_key, number, title, created_by, rank) values ('T-2', 'TT', 2, 'Control issue', '{"kind":"user","id":"alice"}', 'V')`,
			)
			proxy := testnats.StartProxy(t, server.URL())
			path := dialOutboxAs(t, proxy.URL(), dispatchSeed, machine)
			awaitReplyPath(t, path, "the outbox's reply path confirmed", confirmedAndOpen)
			runGuardedOutboxOn(t, path, sharedClientAs(t, server.URL(), dispatchSeed), database, broker, 200, server.URL(), dispatchSeed)
			earlier := []model.Event{{IssueKey: new("T-2"), Type: "message.created", Actor: model.Actor{Kind: "session", ID: "outbox-writer"},
				Payload: model.MessageEventPayload{Message: model.Message{ID: "T-2-earlier", IssueKey: new("T-2"), Body: "sent before the lanes commit"}}}}
			appendEvents(t, database, broker, earlier)
			testwait.Until(t, "the outbox publishing under its take, so the lanes' events commit after it", func() (int, bool) {
				published := len(publishedOf(t, database, earlier))
				return published, published == 1
			})

			window := forgeOnALaneWindow(t, server.AdminURL, proxy, database, broker, row.forging(server.URL(), server.AdminURL, sessionSeed, forging), "T-1", 9)
			if len(window.counted) != 0 {
				t.Fatalf("events %v counted published that the stream does not hold (it holds %v): a session's forged answer reached the outbox's fast publisher before the stream's",
					window.counted, window.stored)
			}
			testwait.Until(t, "the server's refusal of each answer forged on the batch's reply subjects", func() ([]string, bool) {
				missing := window.forging.unrefused(window.forged)
				return missing, len(missing) == 0
			})

			window.held.Release()
			testwait.Until(t, "every event of the lane published", func() (int, bool) {
				published := len(publishedOf(t, database, window.written))
				return published, published == len(window.written)
			})
			requireStoredOnceInOrder(t, server.AdminURL, "T-1", window.written)
			stored := streamBySubject(t, server.AdminURL)
			if routed := fmt.Sprint(window.written[9].ID); !slices.Equal(stored[agent], []string{routed}) {
				t.Fatalf("%s holds %v, want event %s's role forward once", agent, stored[agent], routed)
			}
			if subject := issueSubjectOf("T-2"); !slices.Equal(stored[subject], []string{fmt.Sprint(earlier[0].ID)}) {
				t.Fatalf("%s holds %v, want the earlier event %d alone", subject, stored[subject], earlier[0].ID)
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
			kept, err := js.GetLastMsg(testnatsstream.NotificationsStream, agent)
			if err != nil {
				t.Fatalf("read the holder's stored copy: %v", err)
			}
			if id := forward.Header.Get(natsgo.MsgIdHdr); id == "" || kept.Header.Get(natsgo.MsgIdHdr) != id {
				t.Fatalf("the holder's stored copy carries Msg-Id %q, want the forward's %q", kept.Header.Get(natsgo.MsgIdHdr), id)
			}

			t.Run("control: a session of the same kind whose grant also publishes Dispatch's reply prefix has its forged answers taken", func(t *testing.T) {
				taken := forgeOnALaneWindow(t, server.AdminURL, proxy, database, broker, row.forging(server.URL(), server.AdminURL, controlSeed, controlling), "T-2", -1)
				if last := taken.written[len(taken.written)-1].ID; !slices.Contains(taken.counted, last) {
					t.Fatalf("the control window counts %v published that the stream does not hold (it holds %v), want its last event %d among them: the forged answers were not taken",
						taken.counted, taken.stored, last)
				}
			})
		})
	}
}

type answeredAcknowledgements struct{}

func (answeredAcknowledgements) WithTimeout(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	return context.WithCancel(parent)
}

func recordedDestination(t *testing.T, database *store.Store, event model.Event, subject string) bool {
	t.Helper()
	var recorded bool
	if err := database.Pool.QueryRow(context.Background(), `select $2 = any(published_destinations) from event_delivery where id = $1`, event.ID, subject).Scan(&recorded); err != nil {
		t.Fatalf("read event %d's published destinations: %v", event.ID, err)
	}
	return recorded
}

func newestOutboxConnection(t *testing.T, server *testnats.Granted) uint64 {
	t.Helper()
	var newest uint64
	for _, conn := range server.Connections(t) {
		if conn.Name == "dispatch-outbox" && conn.Stop == nil {
			newest = max(newest, conn.Cid)
		}
	}
	if newest == 0 {
		t.Fatal("the server lists no open connection of the outbox's reply path")
	}
	return newest
}

// A grant withdrawn while the outbox's pass is still sending stops that pass's later sends until
// the reply path connects again. Two issues' lanes each commit three events, every one carrying one
// marker in its payload, with the lane window at 1, so each lane's sends go one at a time in its
// chain's order and each lane's first send goes at once. The proxy holds the stream's answer to each
// lane's first send (the stream's sequences 1 and 2), so the pass has more sends of both lanes to
// make and none has left. The test then withholds every later send carrying the marker, withdraws
// the reply path's row while the connection is kept, waits until the reply path reads the server's
// refusal of its standing reply subscription, and only then lets the held answers go: the pass reads
// them, each lane's first event records its subject, and no later send of either lane reaches
// the proxy. Once the row is given back in the same life, the reply path connects again, on a
// connection the server has not seen before the refusal, and the lanes' single publishes and the
// role forward of the routed lane's second event are answered and stored once each, every event in
// its order.
func TestAGrantWithdrawnMidScanStopsTheScanUntilTheReplyPathConnectsAgain(t *testing.T) {
	t.Parallel()
	const machine, host, role, holder = "outbox-withdrawn-mid-scan", "withdrawn-host", "reviewer", "withdrawn-holder"
	const marker = "withdrawn-mid-scan-marker"
	server, seed, regrant := outboxInboxServer(t, machine, true)
	admin := envoybustest.Fixture(testnats.Connect(t, server.AdminURL, natsgo.CustomInboxPrefix("_TEST_ADMIN")))
	t.Cleanup(admin.Close)
	takeNoAtomicBatches(t, admin)
	seedRoleHolder(t, admin, holder, host, role)
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank) values ('T-1', 'TT', 1, 'Routed issue', 'role:`+role+`', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-2', 'TT', 2, 'Other issue', '{"kind":"user","id":"alice"}', 'V')`,
	)
	proxy := testnats.StartProxy(t, server.URL())
	path := dialOutboxAs(t, proxy.URL(), seed, machine, envoybustest.WithPublishAcknowledgementClock(answeredAcknowledgements{}))
	awaitReplyPath(t, path, "the outbox's reply path confirmed", confirmedAndOpen)
	runGuardedOutboxOn(t, path, sharedClientAs(t, server.URL(), seed), database, broker, 1, server.URL(), seed)

	firstAnswers := []*testnats.Withheld{proxy.WithholdPublishAck(testnatsstream.NotificationsStream, 1), proxy.WithholdPublishAck(testnatsstream.NotificationsStream, 2)}
	for _, held := range firstAnswers {
		t.Cleanup(held.Drop)
	}
	issues := []string{"T-1", "T-2"}
	const perLane = 3
	written := make([]model.Event, 0, len(issues)*perLane)
	for _, issue := range issues {
		for i := range perLane {
			actor := model.Actor{Kind: "session", ID: "outbox-writer"}
			if issue == "T-1" && i == 1 {
				actor = model.Actor{Kind: "user", ID: "alice"}
			}
			written = append(written, model.Event{IssueKey: new(issue), Type: "message.created", Actor: actor,
				Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("%s-withdrawn-%02d", issue, i), IssueKey: new(issue), Body: fmt.Sprintf("%s %02d %s", issue, i, marker)}}})
		}
	}
	appendEvents(t, database, broker, written)
	committed := map[string][]model.Event{}
	for i, issue := range issues {
		committed[issue] = written[i*perLane : (i+1)*perLane]
	}
	for _, held := range firstAnswers {
		testwait.Receive(t, "the stream's answer to a lane's first send held at the proxy", held.Held())
	}
	later := proxy.Withhold("", marker)
	t.Cleanup(later.Drop)

	regrant(false)
	awaitReplyPath(t, path, "the reply path's refusal once the row is withdrawn", func(status envoybustest.ReplyPathStatus, fence bool) bool {
		return status.State == envoybustest.ReplyRefused && !fence
	})
	refusedLife := newestOutboxConnection(t, server)
	for _, held := range firstAnswers {
		held.Release()
	}
	testwait.Until(t, "each lane's first event recording its subject once the pass read the held answers, or a later send of a lane reaching the proxy", func() (map[string]bool, bool) {
		recorded := map[string]bool{}
		for issue, written := range committed {
			recorded[issue] = recordedDestination(t, database, written[0], issueSubjectOf(issue))
		}
		return recorded, recorded["T-1"] && recorded["T-2"] || later.Count() > 0
	})
	if sent := later.Count(); sent != 0 {
		t.Fatalf("%d sends of the lanes reached the proxy after the reply path read the withdrawal, want none", sent)
	}
	later.Drop()

	regrant(true)
	awaitReplyPath(t, path, "the reply path connected again and confirmed", confirmedAndOpen)
	if now := newestOutboxConnection(t, server); now == refusedLife {
		t.Fatalf("the reply path's fence opened on connection %d, the one whose subscription the server refused; want a new connection first", now)
	}
	testwait.Until(t, "every event sent", func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
	for issue, written := range committed {
		requireStoredOnceInOrder(t, server.AdminURL, issue, written)
	}
	agent := contracts.LegacyAgentSubject(holder)
	if stored := streamBySubject(t, server.AdminURL); !slices.Equal(stored[agent], []string{fmt.Sprint(committed["T-1"][1].ID)}) {
		t.Fatalf("%s holds %v, want event %d's role forward once", agent, stored[agent], committed["T-1"][1].ID)
	}
}

// A grant withdrawn while a fast batch is open costs no event and repeats none. The withdrawal ends
// the outbox's right to hear the stream's answers and not its right to publish, so what is left of
// the batch still reaches the stream after the reply path read the refusal, and its answers reach
// nobody. Until the row is given back, no event is marked published that the stream lacks: the marks
// are read before the stream, so that holds at any moment, and the test asks while the proxy keeps
// the rest of the batch from the stream, in the first two rows once the pass gave up its wait for
// the commit's answer and recorded what the batch came to. In the last row the batch is still open
// as the row comes back, and the reconnect ends it. An event that an earlier holder may have sent
// goes alone, so one event goes out under this outbox's take before the lane commits.
func TestAGrantWithdrawnInsideAnOpenBatchLosesAndRepeatsNoEvent(t *testing.T) {
	t.Parallel()
	const count, middle = 40, 20
	for _, row := range []struct {
		name, machine  string
		answered, lost bool
	}{
		{name: "its first answer waits and the rest leaves after the refusal", machine: "outbox-open-batch-first"},
		{name: "its middle waits and leaves after the refusal", machine: "outbox-open-batch-middle", answered: true},
		{name: "its middle waits and is lost", machine: "outbox-open-batch-lost", answered: true, lost: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, seed, regrant := outboxInboxServer(t, row.machine, true)
			_, js := streamCheckBus(t, server.AdminURL)
			database, broker := storetest.Open(t), events.NewBroker()
			seedIssues(t, database,
				`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
				`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`,
			)
			proxy := testnats.StartProxy(t, server.URL())
			acknowledgements := clocktest.New(time.Now())
			path := dialOutboxAs(t, proxy.URL(), seed, row.machine, envoybustest.WithPublishAcknowledgementClock(acknowledgements))
			awaitReplyPath(t, path, "the outbox's reply path confirmed", confirmedAndOpen)
			runOutboxOn(t, path, sharedClientAs(t, server.URL(), seed), database, broker, 200)
			everySent := func(what string) {
				t.Helper()
				testwait.Until(t, what, func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
			}
			earlier, lane := laneEvents("T-1", "earlier", 1), laneEvents("T-1", "open", count)
			appendEvents(t, database, broker, earlier)
			everySent("the event before the lane sent")

			withdraw := func() {
				t.Helper()
				regrant(false)
				awaitReplyPath(t, path, "the reply path's refusal once the row is withdrawn", func(status envoybustest.ReplyPathStatus, fence bool) bool {
					return status.State == envoybustest.ReplyRefused && !fence
				})
			}
			var rest *testnats.Withheld
			restAtTheProxy := func(want int) {
				t.Helper()
				t.Cleanup(rest.Drop)
				testwait.Until(t, fmt.Sprintf("the batch's last %d messages, its commit among them, held at the proxy", want), func() (int, bool) {
					held := rest.Count()
					return held, held == want
				})
			}
			if row.answered {
				rest = proxy.WithholdFrom("", fmt.Sprintf("T-1-open-event-%02d", middle))
				appendEvents(t, database, broker, lane)
				restAtTheProxy(count - middle)
				withdraw()
			} else {
				answer := proxy.WithholdDelivery("", `"type":"ack"`)
				t.Cleanup(answer.Drop)
				appendEvents(t, database, broker, lane)
				testwait.Receive(t, "the stream's answer to the batch's first message held at the proxy", answer.Held())
				withdraw()
				rest = proxy.Withhold("", "T-1-open-event-")
				answer.Release()
				restAtTheProxy(count - 1)
			}

			if !row.lost {
				armed := acknowledgements.AwaitArmed(t, "the pass's wait for the commit's answer", 1)
				acknowledgements.Set(armed[len(armed)-1])
				testwait.Until(t, "the pass backing off an event of the batch, which it records with the marks it makes", func() (int, bool) {
					var backedOff int
					if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery where attempt_count > 0`).Scan(&backedOff); err != nil {
						t.Fatalf("count the events backed off: %v", err)
					}
					return backedOff, backedOff > 0
				})
			}
			if ahead, stored := publishedAndNotStored(t, database, server.AdminURL, "T-1", lane); len(ahead) != 0 {
				t.Fatalf("events %v are marked published while the stream lacks them: it holds %v", ahead, stored)
			}
			if row.lost {
				rest.Drop()
			} else {
				rest.Release()
				testwait.Until(t, "the stream storing the rest of the batch while the grant is gone", func() (uint64, bool) {
					head := streamHead(t, js)
					return head, head == uint64(len(earlier)+count)
				})
			}

			regrant(true)
			everySent("every event of the lane sent once the row is given back")
			requireStoredOnceInOrder(t, server.AdminURL, "T-1", append(earlier, lane...))
		})
	}
}
