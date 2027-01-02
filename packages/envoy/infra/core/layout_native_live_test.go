package core_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

func newNativeHub(t *testing.T) *rigHub {
	t.Helper()
	h := newRigHub(t, natslayout.StepNative)
	h.auth.Users = slices.DeleteFunc(h.auth.Users, func(u core.User) bool { return u.Name != rigAuth })
	h.auth.NoAuthUser = ""
	return h
}

func nativeLogin(l natslayout.Layout, kind, user string, grant natsgrant.Permissions) *rigStatic {
	return &rigStatic{name: kind + "/" + user, account: l.Place(natslayout.Occupant{Kind: kind, User: user}), grant: grant}
}

func loginsOfTheLogAtNative(t *testing.T, l natslayout.Layout) []*rigStatic {
	t.Helper()
	var logins []*rigStatic
	for _, row := range []struct {
		kind     string
		families natsgrant.FamilyGrant
	}{
		{natsgrant.KindDispatch, natsgrant.FamilyGrantDispatch},
		{natsgrant.KindDispatchListener, natsgrant.FamilyGrantDispatchListener},
		{natsgrant.KindListener, natsgrant.FamilyGrantListener},
		{natsgrant.KindWebhookListener, natsgrant.FamilyGrantListener},
	} {
		grant, err := natsgrant.ListenerEntry(row.kind, rigDispatch, natslayout.StoreAccountWords(), true, nil)
		require.NoError(t, err)
		logins = append(logins, nativeLogin(l, row.kind, natscred.ServiceUser, natsgrant.FamilyDeny(natslayout.AtNative(row.kind, grant), row.families)))
	}
	return append(logins,
		nativeLogin(l, natsgrant.KindSessionWatch, natscred.ServiceUser, natsgrant.SessionWatch()),
		nativeLogin(l, natsgrant.KindCaptureRead, natscred.CaptureReadUser, natsgrant.CaptureRead()),
		nativeLogin(l, natsgrant.KindConsumerAge, natscred.ServiceUser, natsgrant.ConsumerAge()),
		nativeLogin(l, natsgrant.KindConsumerDrill, natscred.ServiceUser, natsgrant.ConsumerDrill()),
	)
}

func (u *rigStatic) connect(t *testing.T, url string) *rigClient {
	t.Helper()
	var inboxes []string
	for _, entry := range u.grant.Subscribe {
		if prefix, whole := strings.CutSuffix(entry, ".>"); whole && strings.HasPrefix(prefix, "_INBOX") {
			inboxes = append(inboxes, prefix)
		}
	}
	require.NotEmpty(t, inboxes, "%s hears no inbox", u.name)
	return static(t, url, u.name, u.seed, natsgo.CustomInboxPrefix(inboxes[0]))
}

func (u *rigStatic) sends(t *testing.T, pattern string) string {
	t.Helper()
	subject := instance(pattern)
	for slices.ContainsFunc(u.grant.PublishDeny, func(deny string) bool { return bus.SubjectContains(deny, subject) }) {
		require.True(t, strings.HasSuffix(pattern, ">") && len(subject) < 2*len(pattern), "%s may send nothing under %s", u.name, pattern)
		subject += ".x"
	}
	return subject
}

type nativeStoreOnServer struct {
	cluster         *rigCluster
	account, sample string
	stream          jetstream.Stream
	admin, near     *rigClient
}

const copiesOfAPull = 3

func (s nativeStoreOnServer) body(t *testing.T, operation, consumer, filter string) []byte {
	t.Helper()
	ctx := rigContext(t)
	name := s.stream.CachedInfo().Config.Name
	seq := storeOn(t, s.admin.Conn, s.sample, "sample")
	if strings.HasPrefix(operation, "CONSUMER.") && operation != "CONSUMER.CREATE" {
		_, err := s.stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{Name: consumer, AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true})
		require.NoError(t, err)
		s.cluster.awaitWhatIsDecided(t)
	}
	if operation == "CONSUMER.RESET" || operation == "CONSUMER.MSG.NEXT" {
		testwait.Until(t, "the program's server knows the reader "+consumer, func() (error, bool) {
			_, err := s.near.Request("$JS.API.CONSUMER.RESET."+name+"."+consumer, nil, noAnswer)
			return err, err == nil
		})
	}
	var body any
	switch operation {
	case "STREAM.MSG.GET", "DIRECT.GET":
		body = map[string]any{"last_by_subj": s.sample}
	case "STREAM.MSG.DELETE":
		body = map[string]any{"seq": seq}
	case "CONSUMER.MSG.NEXT":
		for range copiesOfAPull - 1 {
			storeOn(t, s.admin.Conn, s.sample, "sample")
		}
		body = map[string]any{"batch": copiesOfAPull}
	case "STREAM.PURGE":
		body = map[string]any{"filter": s.sample}
	case "STREAM.CREATE", "STREAM.UPDATE":
		body = s.stream.CachedInfo().Config
	case "CONSUMER.CREATE":
		config := map[string]any{"name": consumer, "ack_policy": "none", "deliver_policy": "all", "replay_policy": "instant", "mem_storage": true}
		if filter != "" {
			config["filter_subject"] = filter
		}
		body = map[string]any{"stream_name": name, "config": config}
	default:
		return nil
	}
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	return encoded
}

func namedStore(t *testing.T, subject string, m *natsgo.Msg) string {
	t.Helper()
	if stream := m.Header.Get(jetstream.StreamHeader); stream != "" {
		return stream
	}
	if delivered, err := m.Metadata(); err == nil {
		return delivered.Stream
	}
	var answer struct {
		Error  *jetstream.APIError `json:"error"`
		Stream string              `json:"stream"`
		Of     string              `json:"stream_name"`
		Config struct {
			Name string `json:"name"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal(m.Data, &answer), "%s was answered %q, with %v", subject, m.Data, m.Header)
	require.Nil(t, answer.Error, "%s was answered %s", subject, m.Data)
	for _, name := range []string{answer.Stream, answer.Of, answer.Config.Name} {
		if name != "" {
			return name
		}
	}
	return ""
}

func nativeCall(entry, stream string) (subject, operation, consumer string, ok bool) {
	streamAt, consumerAt := apiTarget(entry)
	tokens := strings.Split(entry, ".")
	const before = 2
	if !strings.HasPrefix(entry, "$JS.API.") || streamAt < 0 || (tokens[before+streamAt] != "*" && tokens[before+streamAt] != stream) {
		return "", "", "", false
	}
	tokens[before+streamAt] = stream
	if consumerAt >= 0 {
		consumer = "layout-" + strings.ToLower(tokens[before+1])
		if last := tokens[before+consumerAt]; last != "*" && last != ">" {
			consumer = last
		}
		tokens[before+consumerAt] = consumer
	}
	return strings.Join(tokens, "."), apiOperation(entry), consumer, true
}

// Each call that a program's right allows on a store of the new servers gets one answer, with no error, from
// that store, and a call for the next copies gets each copy that it asks for. A call on a store that stands on
// other servers gets none.
func TestEachProgramReachesItsStoresAtNative(t *testing.T) {
	t.Parallel()
	h := newNativeHub(t)
	l := h.layout(t, nil)
	programs := []*rigStatic{
		nativeLogin(l, natsgrant.KindCatchupStore, natscred.CatchupStoreUser, natsgrant.CatchupStore()),
		nativeLogin(l, natsgrant.KindRoleStorage, natscred.RoleStorageUser, natsgrant.FamilyDeny(natsgrant.RoleStorage(), natsgrant.FamilyGrantRoleStorage)),
		nativeLogin(l, natsgrant.KindRoleMove, natscred.RoleMoveUser, natsgrant.FamilyDeny(natsgrant.RoleMove(), natsgrant.FamilyGrantRoleMove)),
		nativeLogin(l, natsgrant.KindFanout, natscred.FanoutUser, natsgrant.Fanout()),
		nativeLogin(l, natsgrant.KindTopology, natscred.ServiceUser, natsgrant.Topology()),
		nativeLogin(l, natsgrant.KindOperator, natscred.ServiceUser, natslayout.OperatorAtNative()),
		nativeLogin(l, natsgrant.KindStepDown, natscred.StepDownUser, natslayout.AtNative(natsgrant.KindStepDown, natsgrant.StepDown())),
		nativeLogin(l, natsgrant.KindSessionMove, natscred.ServiceUser, natsgrant.SessionMove()),
		nativeLogin(l, natsgrant.KindDaemon, natscred.ServiceUser, natsgrant.Daemon()),
		nativeLogin(l, natsgrant.KindClickHouse, natscred.ClickHouseUser, natsgrant.ClickHouse()),
	}
	programs = append(programs, loginsOfTheLogAtNative(t, l)...)
	admins := map[string]*rigStatic{}
	users := slices.Clone(programs)
	for _, account := range reviewed.Native().Accounts {
		if len(account.Stores) == 0 {
			continue
		}
		admin := everythingIn(account.Name)
		admin.grant.Subscribe = []string{">"}
		admins[account.Name] = admin
		reader := nativeLogin(l, natsgrant.KindJSRead, "jsread-"+natslayout.AccountWord(account.Name), natsgrant.JSRead())
		require.Equal(t, "READER_"+account.Name, reader.account)
		programs, users = append(programs, reader), append(users, admin, reader)
	}
	c := startRigCluster(t, withStatic(t, h.text(t, l), users...))
	c.awaitMetaLeader(t)
	stores := map[string]nativeStoreOnServer{}
	for _, account := range reviewed.Native().Accounts {
		for _, store := range account.Stores {
			on := func(server int) *rigClient {
				return static(t, c.servers[server].url, fmt.Sprintf("%s/%s/%d", admins[account.Name].name, store.Stream, server), admins[account.Name].seed)
			}
			admin := on(0)
			stores[store.Stream] = nativeStoreOnServer{c, account.Name, instance(store.Subjects[0]), createIn(t, admin.Conn, store.Stream, store.Subjects...), admin, on(1)}
		}
	}
	require.Len(t, stores, 27)

	for _, program := range programs {
		t.Run(strings.ReplaceAll(program.name, "/", "-"), func(t *testing.T) {
			conn := program.connect(t, c.servers[1].url)
			readsOnlyOf, reader := strings.CutPrefix(program.account, "READER_")
			type question struct {
				subject string
				answers *natsgo.Subscription
				want    int
			}
			var asked []question
			ask := func(subject string, body []byte, want int) []*natsgo.Msg {
				t.Helper()
				inbox := conn.NewInbox()
				answers, err := conn.SubscribeSync(inbox)
				require.NoError(t, err)
				asked = append(asked, question{subject, answers, want})
				require.NoError(t, conn.PublishRequest(subject, inbox, body))
				var heard []*natsgo.Msg
				for range want {
					answer, err := answers.NextMsgWithContext(testwait.Context(t))
					require.NoError(t, err, "%s got %d answers of %d", subject, len(heard), want)
					heard = append(heard, answer)
				}
				return heard
			}
			reached := 0
			for _, entry := range program.grant.Publish {
				before := reached
				switch {
				case entry == natsgrant.LoginSubject:
					continue
				case entry == "$JS.API.INFO", entry == "$JS.API.STREAM.LIST":
					require.Empty(t, namedStore(t, entry, ask(entry, nil, 1)[0]))
					continue
				case entry == "$JS.API.STREAM.NAMES":
					asks := natslayout.JetStreamAccount
					if reader {
						asks = readsOnlyOf
					}
					var kept []string
					for name, store := range stores {
						if store.account == asks {
							kept = append(kept, name)
						}
					}
					var answer struct {
						Streams []string `json:"streams"`
					}
					require.NoError(t, json.Unmarshal(ask(entry, nil, 1)[0].Data, &answer))
					require.ElementsMatch(t, kept, answer.Streams, "the stores that %s hears of", program.name)
					continue
				case strings.HasPrefix(entry, "$JS.FC."):
					for name, store := range stores {
						if !strings.HasPrefix(entry, "$JS.FC."+name+".") {
							continue
						}
						heard, err := store.admin.SubscribeSync(entry)
						require.NoError(t, err)
						require.NoError(t, store.admin.Flush())
						requireHeard(t, conn, heard, instance(entry))
						reached++
					}
					continue
				}
				for name, store := range stores {
					if reader && store.account != readsOnlyOf {
						continue
					}
					if subject, operation, consumer, ok := nativeCall(entry, name); ok {
						filter := ""
						if untilFilter, filtered := strings.CutSuffix(subject, ".>"); filtered {
							filter = store.sample
							if _, fixed, narrowed := strings.Cut(untilFilter, "."+consumer+"."); operation == "CONSUMER.CREATE" && narrowed {
								filter = fixed + ".x"
								subject = untilFilter + ".x"
							} else {
								subject = untilFilter + "." + filter
							}
						} else if operation == "CONSUMER.CREATE" {
							_, afterConsumer, found := strings.Cut(subject, "."+consumer+".")
							if found {
								filter = afterConsumer
							}
						}
						want := 1
						if operation == "CONSUMER.MSG.NEXT" {
							want = copiesOfAPull
						}
						body := store.body(t, operation, consumer, filter)
						if kept, byKey := strings.CutPrefix(subject, "$JS.API.DIRECT.GET."+name+"."); byKey {
							storeOn(t, store.admin.Conn, instance(kept), "kept")
							subject, body = instance(subject), nil
							testwait.Until(t, "the program's server has "+kept, func() (error, bool) {
								found, err := store.near.Request(subject, nil, noAnswer)
								return err, err == nil && string(found.Data) == "kept"
							})
						}
						for i, answer := range ask(subject, body, want) {
							if got := namedStore(t, subject, answer); got != "" {
								require.Equal(t, name, got, "%s was answered by another store", subject)
							}
							switch operation {
							case "STREAM.MSG.GET":
								require.Contains(t, string(answer.Data), `"subject":"`+store.sample+`"`, subject)
							case "CONSUMER.MSG.NEXT":
								copied, err := answer.Metadata()
								require.NoError(t, err, "%s was answered with %v", subject, answer.Header)
								require.Equal(t, consumer, copied.Consumer, subject)
								require.EqualValues(t, i+1, copied.Sequence.Consumer, "the copies of %s", subject)
							}
						}
						reached++
					}
					for _, kept := range store.stream.CachedInfo().Config.Subjects {
						patterns := []string{kept}
						if kept == "notifications.legion.>" {
							patterns = reviewed.LegionLanes()
						}
						for _, pattern := range patterns {
							meet, ok := natsgrant.SubjectsMeet(entry, pattern)
							if !ok || slices.ContainsFunc(program.grant.PublishDeny, func(deny string) bool { return bus.SubjectContains(deny, meet) }) {
								continue
							}
							answers := ask(program.sends(t, meet), []byte("stored"), 1)
							require.Equal(t, name, namedStore(t, meet, answers[0]), "%s was stored elsewhere", meet)
							reached++
						}
					}
				}
				if reached == before {
					ask(instance(entry), nil, 0)
				}
			}
			require.NotZero(t, reached+len(asked))
			require.NoError(t, conn.Flush())
			testwait.Span(t, noAnswer, "a second answer comes as fast as the first")
			for _, q := range asked {
				got := q.want
				for {
					m, err := q.answers.NextMsg(1)
					if errors.Is(err, natsgo.ErrNoResponders) {
						continue
					}
					if err != nil {
						break
					}
					t.Logf("%s: %s", q.subject, m.Data)
					got++
				}
				require.Equal(t, q.want, got, "the answers to %s", q.subject)
			}
			require.Empty(t, conn.errs.String(), "the server refused %s", program.name)
		})
	}
}

// What a store delivers by itself has to cross into CLIENTS: the log's copies for Dispatch on addresses of their
// own, and each change of a bucket that a login there watches on a plain one.
func TestWhatTheStoresDeliverReachesTheClientsAtNative(t *testing.T) {
	t.Parallel()
	h := newNativeHub(t)
	l := h.layout(t, nil)
	logins := loginsOfTheLogAtNative(t, l)
	users := slices.Clone(logins)
	admins := map[string]*rigStatic{}
	for _, account := range []string{natslayout.JetStreamAccount, natslayout.CIStateAccount} {
		admins[account] = everythingIn(account)
		users = append(users, admins[account])
	}
	c := startRigCluster(t, withStatic(t, h.text(t, l), users...))
	c.awaitMetaLeader(t)
	stores := map[string]*rigClient{}
	for _, account := range reviewed.Native().Accounts {
		for _, store := range account.Stores {
			if admin, placed := admins[account.Name]; placed {
				stores[store.Stream] = static(t, c.servers[0].url, admin.name+"/"+store.Stream, admin.seed)
				createIn(t, stores[store.Stream].Conn, store.Stream, store.Subjects...)
			}
		}
	}
	c.awaitWhatIsDecided(t)

	watched := map[string]bool{bus.Stream: false}
	for stream := range stores {
		watched[stream] = false
	}
	for i, login := range logins {
		conn := login.connect(t, c.servers[1+i%2].url)
		if login.name == natsgrant.KindDispatch+"/"+natscred.ServiceUser {
			const durable, subject = bus.DispatchPullRequestDurable, "notifications.github.example.repository.pr.1"
			js, err := conn.JetStream()
			require.NoError(t, err)
			address := bus.NewLogInbox()
			copies, err := conn.SubscribeSync(address)
			require.NoError(t, err)
			_, err = js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: durable, DeliverSubject: address, FilterSubject: "notifications.github.*.*.pr.*", AckPolicy: natsgo.AckExplicitPolicy})
			require.NoError(t, err)
			storeOn(t, stores[bus.Stream].Conn, subject, "a copy")
			got, err := copies.NextMsgWithContext(rigContext(t))
			require.NoError(t, err)
			require.Equal(t, subject, got.Subject)
			require.NoError(t, got.AckSync(natsgo.Context(rigContext(t))))
			watched[bus.Stream] = true
		}
		js := rigJetStream(t, conn.Conn)
		for stream, admin := range stores {
			bucket, isBucket := strings.CutPrefix(stream, "KV_")
			create := "$JS.API.CONSUMER.CREATE." + stream + "."
			if !isBucket || !slices.ContainsFunc(login.grant.Publish, func(entry string) bool { return strings.HasPrefix(entry, create) }) {
				continue
			}
			kv, err := js.KeyValue(rigContext(t), bucket)
			require.NoError(t, err)
			watch, err := kv.WatchAll(rigContext(t), jetstream.UpdatesOnly())
			require.NoError(t, err, "%s watches %s", login.name, bucket)
			storeOn(t, admin.Conn, "$KV."+bucket+".key", login.name)
			select {
			case change := <-watch.Updates():
				require.NotNil(t, change)
				require.Equal(t, login.name, string(change.Value()))
			case <-rigContext(t).Done():
				t.Fatalf("%s heard no change of %s", login.name, bucket)
			}
			require.NoError(t, watch.Stop())
			watched[stream] = true
		}
		require.Empty(t, conn.errs.String(), "the server refused %s", login.name)
	}
	for stream, heard := range watched {
		require.True(t, heard, "no login of CLIENTS hears what %s delivers", stream)
	}
}

func TestTheReadServiceAnswersTheMoveToolAtNative(t *testing.T) {
	t.Parallel()
	h := newNativeHub(t)
	l := h.layout(t, nil)
	tool := nativeLogin(l, natsgrant.KindSessionMove, natscred.ServiceUser, natsgrant.SessionMove())
	service := nativeLogin(l, natsgrant.KindCatchupAnswer, natscred.CatchupAnswerUser, natsgrant.CatchupAnswer())
	c := startRigCluster(t, withStatic(t, h.text(t, l), tool, service))
	answering := service.connect(t, c.servers[0].url)
	asking := static(t, c.servers[1].url, tool.name, tool.seed, natsgo.CustomInboxPrefix(natsgrant.CatchupSessionMoveInbox))
	_, err := answering.QueueSubscribe(native.CatchupMoveEndPrefix+"*", natsgrant.CatchupQueue, func(m *natsgo.Msg) {
		_ = answering.Publish(m.Reply, []byte(m.Subject))
	})
	require.NoError(t, err)
	require.NoError(t, answering.Flush())
	subject, err := native.CatchupMoveEndSubject("ses_a")
	require.NoError(t, err)
	answer := testwait.Until(t, "the read service answers the move tool", func() (*natsgo.Msg, bool) {
		answer, err := asking.Request(subject, nil, noAnswer)
		return answer, err == nil
	})
	require.Equal(t, subject, string(answer.Data))
	require.Empty(t, asking.errs.String()+answering.errs.String(), "the server refused the call or its answer")
}

// Dispatch asks at the endpoints of the listener beside it, and that listener's login answers. No other login that
// writes to the log hears a request there, Dispatch's own included, so none takes one out of the listener's queue.
func TestTheListenerBesideDispatchAnswersItAtNative(t *testing.T) {
	t.Parallel()
	h := newNativeHub(t)
	l := h.layout(t, nil)
	logins := loginsOfTheLogAtNative(t, l)[:4]
	r := startRigServer(t, "layout-native", "", withStatic(t, h.text(t, l), logins...))
	connected := map[string]*rigClient{}
	for _, login := range logins {
		kind, _, _ := strings.Cut(login.name, "/")
		connected[kind] = static(t, r.url, login.name, login.seed, natsgo.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(rigDispatch)))
	}
	for _, endpoint := range native.DispatchEndpoints() {
		subject, err := native.DispatchEndpointSubject(endpoint, bus.ListenerSpelling(rigDispatch))
		require.NoError(t, err)
		for _, kind := range []string{natsgrant.KindDispatch, natsgrant.KindListener, natsgrant.KindWebhookListener} {
			before := connected[kind].LastError()
			_, err := connected[kind].QueueSubscribeSync(subject, bus.DispatchEndpointsQueue)
			require.NoError(t, err)
			requireNewViolation(t, connected[kind], before, "Subscription", subject)
		}
		answering := connected[natsgrant.KindDispatchListener]
		_, err = answering.QueueSubscribe(subject, bus.DispatchEndpointsQueue, func(m *natsgo.Msg) { _ = m.Respond([]byte(endpoint)) })
		require.NoError(t, err)
		require.NoError(t, answering.Flush())
		answer, err := connected[natsgrant.KindDispatch].RequestWithContext(rigContext(t), subject, nil)
		require.NoError(t, err, "nobody answers %s", subject)
		require.Equal(t, endpoint, string(answer.Data))
		require.Empty(t, answering.errs.String(), "the server refused the listener beside Dispatch")
	}
}

func requireHeard(t *testing.T, sender *rigClient, heard *natsgo.Subscription, subject string) {
	t.Helper()
	testwait.Until(t, subject+" arrives", func() (int, bool) {
		require.NoError(t, sender.Publish(subject, []byte("sent")))
		require.NoError(t, sender.Flush())
		n, _, err := heard.Pending()
		require.NoError(t, err)
		return n, n > 0
	})
}

func drain(t *testing.T, sub *natsgo.Subscription) []string {
	t.Helper()
	var got []string
	for {
		m, err := sub.NextMsg(1)
		if errors.Is(err, natsgo.ErrNoResponders) {
			continue
		}
		if err != nil {
			require.ErrorIs(t, err, natsgo.ErrTimeout)
			return got
		}
		got = append(got, string(m.Data))
	}
}

// A session of the new servers hears the copies of its stored mail and what the role service sends it, once.
// The read service and the role service take its calls, and it hears their answers, once. Every other login
// that stands in CLIENTS tries to send it something: by itself, and with the answer of the server to a
// question whose reply address is the session's. The session and who sends are on each of three servers.
func TestASessionHearsOnlyItsMailAtNative(t *testing.T) {
	t.Parallel()
	const id = "ses-layout"
	contextID := strings.Repeat("a", 64)
	h := newNativeHub(t)
	l := h.layout(t, nil)
	live, err := native.SessionLiveSubject(id, contextID)
	require.NoError(t, err)
	mail := "notifications.envoy.mailbox.session." + id + "." + contextID
	right, err := natsgrant.NativeSession(id, contextID)
	require.NoError(t, err)
	session := &rigStatic{name: "session", account: l.Place(natslayout.Occupant{Kind: natslayout.KindSession}), grant: right}
	sends := natsgrant.RoleService()
	sends.Publish = append(slices.Clone(sends.Publish), native.SessionLivePrefix+">")
	roles := nativeLogin(l, natsgrant.KindRoleService, natscred.RoleServiceUser, sends)
	others := append(loginsOfTheLogAtNative(t, l),
		nativeLogin(l, natsgrant.KindOperator, natscred.ServiceUser, natslayout.OperatorAtNative()),
		nativeLogin(l, natsgrant.KindAuditRead, natscred.ServiceUser, natsgrant.AuditRead()),
		nativeLogin(l, natsgrant.KindFanoutAnswer, natscred.FanoutAnswerUser, natsgrant.FanoutAnswer()),
		nativeLogin(l, natsgrant.KindCatchupAnswer, natscred.CatchupAnswerUser, natsgrant.CatchupAnswer()),
	)
	reads := others[len(others)-1]
	placed := 0
	for _, p := range l.Placements {
		if p.Account == natslayout.ClientsAccount {
			placed++
		}
	}
	require.Equal(t, len(others)+1, placed, "each login of CLIENTS tries")
	fanout := nativeLogin(l, natsgrant.KindFanout, natscred.FanoutUser, natsgrant.Fanout())
	admin := everythingIn(natslayout.MailboxesAccount)
	tap := &rigStatic{name: "fixture-tap", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"layout.none"}, Subscribe: []string{native.SessionLivePrefix + ">", native.SessionInboxPrefix + ">"}}}
	c := startRigCluster(t, withStatic(t, h.text(t, l), append([]*rigStatic{session, roles, fanout, admin, tap}, others...)...))
	c.awaitMetaLeader(t)
	_, err = rigJetStream(t, static(t, c.servers[0].url, admin.name, admin.seed).Conn).CreateStream(rigContext(t), jetstream.StreamConfig{
		Name: native.MailboxStream, Subjects: []string{"notifications.envoy.mailbox.session.>"}, Storage: jetstream.MemoryStorage, Replicas: 3,
		RePublish: &jetstream.RePublish{Source: "notifications.envoy.mailbox.session.>", Destination: native.SessionLivePrefix + ">"},
	})
	require.NoError(t, err)

	answers := native.SessionInboxPrefix + id + "." + contextID + "."
	addresses := []string{live, answers + native.CatchupReplyToken + ".r1", answers + native.RoleReplyToken + ".r1"}
	readCall, err := native.SessionServiceSubject("list", id, contextID)
	require.NoError(t, err)
	roleCall, err := native.RoleServiceSubject(native.RoleSendVerb, native.RoleCallerSession, id, contextID)
	require.NoError(t, err)
	type listening struct {
		asks        *rigClient
		hears, taps []*natsgo.Subscription
	}
	sessions := make([]listening, len(c.servers))
	var conns []*rigClient
	for i, s := range c.servers {
		hearing, tapping := static(t, s.url, session.name, session.seed), static(t, s.url, tap.name, tap.seed)
		sessions[i].asks = hearing
		for _, address := range addresses {
			heard, err := hearing.SubscribeSync(address)
			require.NoError(t, err)
			tapped, err := tapping.SubscribeSync(address)
			require.NoError(t, err)
			sessions[i].hears, sessions[i].taps = append(sessions[i].hears, heard), append(sessions[i].taps, tapped)
		}
		conns = append(conns, hearing, tapping)
	}
	for _, conn := range conns {
		require.NoError(t, conn.Flush())
		require.NoError(t, conn.LastError())
	}

	for from, s := range c.servers {
		pusher := roles.connect(t, s.url)
		for to := range sessions {
			requireHeard(t, pusher, sessions[to].hears[0], live)
		}
		testwait.Span(t, noAnswer, "the role service's sends reach every server")
		for to := range sessions {
			drain(t, sessions[to].hears[0])
		}
		once := fmt.Sprintf("once from %s", c.names[from])
		require.NoError(t, pusher.Publish(live, []byte("role "+once)))
		require.NoError(t, pusher.Flush())
		_, err := rigJetStream(t, fanout.connect(t, s.url).Conn).Publish(rigContext(t), mail, []byte("mail "+once))
		require.NoError(t, err)
		testwait.Span(t, noAnswer, "a second copy comes as fast as the first")
		for to := range sessions {
			require.ElementsMatch(t, []string{"role " + once, "mail " + once}, drain(t, sessions[to].hears[0]), "the session on %s", c.names[to])
		}
		asker := sessions[(from+1)%len(sessions)]
		for i, service := range []struct {
			login       *rigStatic
			call, queue string
		}{{reads, readCall, natsgrant.CatchupQueue}, {roles, roleCall, native.RoleServiceName}} {
			serving := service.login.connect(t, s.url)
			calls, err := serving.QueueSubscribeSync(service.call, service.queue)
			require.NoError(t, err)
			require.NoError(t, serving.Flush())
			question := testwait.Until(t, service.login.name+" hears the session's call", func() (*natsgo.Msg, bool) {
				require.NoError(t, asker.asks.PublishRequest(service.call, addresses[i+1], nil))
				m, err := calls.NextMsg(noAnswer)
				return m, err == nil
			})
			require.NoError(t, asker.asks.Flush())
			drain(t, asker.hears[i+1])
			require.NoError(t, question.Respond([]byte(once)))
			require.NoError(t, serving.Flush())
			testwait.Span(t, noAnswer, "a second copy comes as fast as the first")
			for to := range sessions {
				require.Equal(t, []string{once}, drain(t, sessions[to].hears[i+1]), "the answer of %s at the session on %s", service.login.name, c.names[to])
			}
			require.NoError(t, calls.Unsubscribe())
			require.NoError(t, serving.Flush())
		}
	}
	for to := range sessions {
		for i := range addresses {
			drain(t, sessions[to].taps[i])
		}
	}

	asked := make([]int, len(addresses))
	for _, s := range c.servers {
		for _, other := range others {
			conn := static(t, s.url, other.name, other.seed)
			for i, address := range addresses {
				answersTheSession := i == 1 && strings.HasPrefix(other.name, natsgrant.KindCatchupAnswer+"/")
				if !answersTheSession {
					requireRefusedPublish(t, conn, address, "", []byte("by "+other.name))
				}
				if slices.Contains(other.grant.Publish, "$JS.API.INFO") {
					require.NoError(t, conn.PublishRequest("$JS.API.INFO", address, nil))
					require.NoError(t, conn.Flush())
					asked[i]++
				}
			}
		}
	}
	require.NotZero(t, asked[0], "nobody in CLIENTS asks the server anything")
	for i, address := range addresses {
		for to := range sessions {
			testwait.Until(t, "the server's answers at "+address+" in CLIENTS", func() (int, bool) {
				n, _, err := sessions[to].taps[i].Pending()
				require.NoError(t, err)
				return n, n >= asked[i]
			})
		}
	}
	testwait.Span(t, noAnswer, "an answer that crosses comes as fast as the one that the tap heard")
	for to := range sessions {
		for i, address := range addresses {
			require.Empty(t, drain(t, sessions[to].hears[i]), "the session on %s heard at %s what neither its mail nor the role service sent", c.names[to], address)
		}
	}
}

func TestAnAnswerToTheBackupReachesNoSessionAndNoStoreAtNative(t *testing.T) {
	t.Parallel()
	h := newNativeHub(t)
	l := h.layout(t, nil)
	const id, contextID = "ses-layout", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const stored = `"data":"c3RvcmVk"`
	live, err := native.SessionLiveSubject(id, contextID)
	require.NoError(t, err)
	mail := native.SessionMailboxPrefix + id + "." + contextID
	hears := func(account string, subjects ...string) *rigStatic {
		return &rigStatic{name: "fixture-hears-" + account, account: account, grant: natsgrant.Permissions{Publish: []string{"layout.none"}, Subscribe: subjects}}
	}
	backup := nativeLogin(l, natsgrant.KindBackup, natscred.BackupUserPrefix+"mailboxes", natsgrant.Backup())
	admin := everythingIn(natslayout.MailboxesAccount)
	own, session, program := hears(backup.account, live, mail), hears(natslayout.SessionAccount, live), hears(natslayout.ProgramsAccount, live)
	c := startRigCluster(t, withStatic(t, h.text(t, l), backup, admin, own, session, program))
	c.awaitMetaLeader(t)
	storing := static(t, c.servers[0].url, admin.name, admin.seed)
	mailbox := createIn(t, storing.Conn, native.MailboxStream, "notifications.envoy.mailbox.session.>")
	storeOn(t, storing.Conn, mail, "stored")
	hear := func(s *rigServer, user *rigStatic, subject string) *natsgo.Subscription {
		conn := static(t, s.url, user.name, user.seed)
		sub, err := conn.SubscribeSync(subject)
		require.NoError(t, err)
		require.NoError(t, conn.Flush())
		return sub
	}
	var others []*natsgo.Subscription
	for _, s := range c.servers {
		others = append(others, hear(s, session, live), hear(s, program, live))
	}
	answers := map[string]*natsgo.Subscription{live: hear(c.servers[0], own, live), mail: hear(c.servers[0], own, mail)}
	testwait.Until(t, "a live message that the session and the program hear on each server", func() (int, bool) {
		require.NoError(t, storing.Publish(live, []byte("live")))
		require.NoError(t, storing.Flush())
		heard := 0
		for _, sub := range others {
			if n, _, err := sub.Pending(); err == nil && n > 0 {
				heard++
			}
		}
		return heard, heard == len(others)
	})

	asking := backup.connect(t, c.servers[0].url)
	get, question := "$JS.API.STREAM.MSG.GET."+native.MailboxStream, []byte(`{"seq":1}`)
	answer, err := asking.RequestWithContext(rigContext(t), get, question)
	require.NoError(t, err)
	require.Contains(t, string(answer.Data), stored)
	for _, aimed := range []string{live, mail} {
		require.NoError(t, asking.PublishRequest(get, aimed, question))
		for said := ""; !strings.Contains(said, stored); {
			m, err := answers[aimed].NextMsgWithContext(rigContext(t))
			require.NoError(t, err, "the answer to %s", aimed)
			said = string(m.Data)
		}
	}
	testwait.Span(t, noAnswer, "an answer that crosses comes as fast as the one in the backup's account")
	heard := 0
	for _, sub := range others {
		n, _, err := sub.Pending()
		require.NoError(t, err)
		for range n {
			m, err := sub.NextMsgWithContext(rigContext(t))
			require.NoError(t, err)
			if strings.Contains(string(m.Data), stored) {
				heard++
			}
		}
	}
	require.Equal(t, map[string]uint64{"heard": 0, "stored": 1}, map[string]uint64{"heard": uint64(heard), "stored": streamMsgs(t, mailbox)})
}

// Each account with stores reports the calls on them to the audit reader under its own name, once, and the
// report says which login made the call.
func TestAReportNamesWhoMadeTheChange(t *testing.T) {
	t.Parallel()
	h := newNativeHub(t)
	l := h.layout(t, nil)
	job := nativeLogin(l, natsgrant.KindTopology, natscred.ServiceUser, natsgrant.Topology())
	mover := nativeLogin(l, natsgrant.KindStepDown, natscred.StepDownUser, natslayout.AtNative(natsgrant.KindStepDown, natsgrant.StepDown()))
	reader := nativeLogin(l, natsgrant.KindAuditRead, natscred.ServiceUser, natsgrant.AuditRead())
	drill := nativeLogin(l, natsgrant.KindAuditDrill, natscred.AuditDrillUser, natsgrant.AuditDrill())
	control := nativeLogin(l, natsgrant.KindAuditDrillControl, natscred.AuditDrillControlUser, natsgrant.AuditDrillControl())
	s := startRigServer(t, "layout-native", "", withStatic(t, h.text(t, l), job, mover, reader, drill, control))
	hearing := static(t, s.url, reader.name, reader.seed)
	reports, err := hearing.SubscribeSync(natsgrant.AuditAccountSubjects)
	require.NoError(t, err)
	local, err := hearing.SubscribeSync(natsgrant.AuditSubject)
	require.NoError(t, err)
	require.NoError(t, hearing.Flush())
	require.Empty(t, hearing.errs.String(), "the server refused the audit reader")

	const records = "KV_envoy_session_records"
	config, err := json.Marshal(jetstream.StreamConfig{Name: records, Subjects: []string{"$KV.envoy_session_records.>"}, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	type call struct {
		by            *rigStatic
		subject, word string
		body          []byte
	}
	calls := []call{{job, "$JS.API.STREAM.CREATE." + records, "store", config}}
	for stream, word := range map[string]string{
		native.MailboxStream: "mailboxes", "KV_" + bus.RoleLeasesBucket: "roleleases", "KV_" + bus.RoleSuccessionBucket: "rolesuccession", records: "store",
		bus.Stream: "notifications", "KV_" + bus.CIStateBucket: "cistate",
	} {
		calls = append(calls, call{mover, "$JS.API.STREAM.LEADER.STEPDOWN." + stream, word, nil})
	}
	conns := map[*rigStatic]*rigClient{job: job.connect(t, s.url), mover: mover.connect(t, s.url)}
	for _, login := range []*rigStatic{drill, control} {
		calls = append(calls, call{login, auditDrillDelete, "store", nil})
		conns[login] = login.connect(t, s.url)
	}
	for _, call := range calls {
		_, err := conns[call.by].RequestWithContext(rigContext(t), call.subject, call.body)
		require.NoError(t, err, "%s was not answered", call.subject)
	}
	require.NoError(t, hearing.Publish(natsgrant.AccountInfo, nil))
	require.NoError(t, hearing.Flush())
	testwait.Span(t, noAnswer, "a report comes as fast as the answer")
	type report struct{ name, call, login string }
	want, got := []report{{"envoy.audit.store", natsgrant.AccountInfo, reader.key}}, []report(nil)
	for _, call := range calls {
		want = append(want, report{"envoy.audit." + call.word, call.subject, call.by.key})
	}
	for {
		m, err := reports.NextMsg(1)
		if err != nil {
			break
		}
		var advisory struct {
			Subject string `json:"subject"`
			Client  struct {
				User string `json:"user"`
			} `json:"client"`
		}
		require.NoError(t, json.Unmarshal(m.Data, &advisory), "%s", m.Data)
		got = append(got, report{m.Subject, advisory.Subject, advisory.Client.User})
	}
	require.ElementsMatch(t, want, got)
	n, _, err := local.Pending()
	require.NoError(t, err)
	require.Zero(t, n, "CLIENTS has no stores, and the server reported a call there")
}
