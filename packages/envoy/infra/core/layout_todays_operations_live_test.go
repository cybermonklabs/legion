package core_test

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

// todayStaticKinds are the reviewed kinds whose operations the rig's static users run, by name: a
// listener's own user, a listener's host user and a host's run the listener's, the webhook
// listener's host user the webhook listener's, and the session user a session's.
var todayStaticKinds = map[string]string{
	rigListener:     natsgrant.KindListener,
	rigListenerHost: natsgrant.KindListener,
	rigWebhook:      natsgrant.KindWebhookListener,
	rigDispatch:     natsgrant.KindDispatch,
	rigHost:         natsgrant.KindListener,
	rigDaemon:       natsgrant.KindDaemon,
	rigSessions:     natslayout.KindSession,
}

// Every operation today's grants allow succeeds through CLIENTS' imports with real clients. On the
// containment cut's render, where CLIENTS imports each store's calls one by one, every static user
// of the rig and, through the callout, a client of each kind the reviewed placements put in
// CLIENTS sit in CLIENTS; on the first hold's render the webhook listener's and a host's users do.
// Each runs the reviewed supported operations of its kind (reviewed.SupportedOperations) that
// cross: a static user those its rendered grant admits, and its core publishes, and a callout
// client all of its kind's. A stored publish and a key write get a PubAck naming the stream that
// captures them, whose count rises; a core publish reaches another CLIENTS subscriber; each
// JetStream request is answered with no API error and names what it asked for, a pull delivers a
// message of its consumer, and an acknowledgement is confirmed and takes its message from the
// consumer's pending count. Between two test users of CLIENTS a nested request, answered after a
// stream info of the responder's own, carries that info, and an SDK service answers.
func TestEveryOperationTodaysGrantsAllowSucceedsThroughCLIENTS(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		step     natslayout.Step
		static   []string
		services bool
	}{
		{natslayout.StepContainment, []string{rigListener, rigListenerHost, rigWebhook, rigDispatch, rigHost, rigDaemon, rigSessions}, true},
		{natslayout.StepFirstHold, []string{rigWebhook, rigHost}, false},
	} {
		t.Run(string(run.step), func(t *testing.T) {
			t.Parallel()
			step := string(run.step)
			var clients []todayClient
			for _, name := range run.static {
				clients = append(clients, todayClient{name: name, kind: todayStaticKinds[name], static: true})
			}
			if run.services {
				clients = append(clients, todayServices(t, step)...)
			}
			d := startTodayRig(t, run.step, clients)
			for _, c := range clients {
				t.Run(c.name, func(t *testing.T) { d.drive(t, step, c) })
			}
			t.Run("nested-request", d.nestedRequest)
			t.Run("sdk-reply", d.sdkReply)
		})
	}
}

// todayClient is a real client of CLIENTS the test drives: the name of its subtest, a static
// user's name or service-<kind> for the callout's client, the reviewed kind whose operations it
// runs, and whether it is the rig's static user.
type todayClient struct {
	name, kind string
	static     bool
}

// todayCrossings are the reviewed operations of kind that cross into a store account at step.
func todayCrossings(kind, step string) []reviewed.SupportedOperation {
	return slices.DeleteFunc(reviewed.SupportedOperations(), func(op reviewed.SupportedOperation) bool {
		return op.Kind != kind || !op.Crosses || !op.AppliesTo(step)
	})
}

// todayServices are a client of each kind of the rig's services that the reviewed placements put
// in CLIENTS at step with a reviewed operation crossing there, and every kind CLIENTS holds with
// such an operation has one.
func todayServices(t *testing.T, step string) []todayClient {
	t.Helper()
	placements := reviewed.Placements(step)
	var clients []todayClient
	for _, s := range rigServices {
		placed := reviewed.Placement{Occupant: reviewed.Occupant{Kind: s.kind, User: s.user}, Account: natslayout.ClientsAccount}
		if slices.Contains(placements, placed) && len(todayCrossings(s.kind, step)) > 0 {
			clients = append(clients, todayClient{name: "service-" + s.kind, kind: s.kind})
		}
	}
	for _, op := range reviewed.SupportedOperations() {
		inClients := slices.ContainsFunc(placements, func(p reviewed.Placement) bool {
			return p.Kind == op.Kind && p.Account == natslayout.ClientsAccount
		})
		if op.Crosses && op.AppliesTo(step) && inClients {
			require.True(t, slices.ContainsFunc(clients, func(c todayClient) bool { return c.kind == op.Kind }),
				"CLIENTS holds %s at %s, whose %s crosses, and the rig admits no client of it", op.Kind, step, op.Subject)
		}
	}
	return clients
}

// todayCaptures are the subjects of the streams a stored publish of today's clients lands in.
func todayCaptures() map[string][]string {
	return map[string][]string{bus.Stream: bus.StreamCarriedSubjects(), topology.CIEventsStream: {topology.CIEventsSubjects}}
}

// todayCall is what a reviewed operation's subject names: a JetStream API request's operation, its
// tokens after $JS.API. up to the stream ("ACK" for an acknowledgement); the stream it reaches, the
// capturing one for a stored publish, a key write's bucket stream, "" for none; the consumer it
// names; and what follows them, a direct get's subject or a consumer create's filter.
type todayCall struct {
	api, stream, consumer, rest string
}

// todayCallOf is what op's subject names.
func todayCallOf(t *testing.T, op reviewed.SupportedOperation) todayCall {
	t.Helper()
	tokens := strings.Split(op.Subject, ".")
	switch {
	case strings.HasPrefix(op.Subject, "$JS.API."):
		api := tokens[2:]
		if len(api) == 1 {
			return todayCall{api: api[0]}
		}
		named := 2
		if api[1] == "MSG" || api[1] == "LEADER" {
			named = 3
		}
		call := todayCall{api: strings.Join(api[:named], ".")}
		if len(api) == named {
			return call
		}
		call.stream = api[named]
		rest := api[named+1:]
		if api[0] == "CONSUMER" && call.api != "CONSUMER.LIST" && call.api != "CONSUMER.NAMES" {
			call.consumer, rest = rest[0], rest[1:]
		}
		call.rest = strings.Join(rest, ".")
		return call
	case strings.HasPrefix(op.Subject, "$JS.ACK."):
		return todayCall{api: "ACK", stream: tokens[2], consumer: tokens[3]}
	case strings.HasPrefix(op.Subject, "$KV."):
		return todayCall{stream: kvStream(tokens[1])}
	case op.Operation == reviewed.OperationCorePublish:
		return todayCall{}
	}
	for stream, subjects := range todayCaptures() {
		if slices.ContainsFunc(subjects, func(subject string) bool { return natsserver.SubjectMatchesFilter(op.Subject, subject) }) {
			return todayCall{stream: stream}
		}
	}
	t.Fatalf("no stream of the test captures %s's %s of %s", op.Kind, op.Operation, op.Subject)
	return todayCall{}
}

// todayRig is one step's server with the streams today's operations reach, each made in the
// account the step holds it in, with a store-side connection there: a seed message in each, and a
// message on each subject a reviewed direct get reads. The watcher, a test user of CLIENTS allowed
// every subscription, receives the core publishes; the responder and the requester make the
// nested request and the SDK call.
type todayRig struct {
	hub     *rigHub
	s       *rigServer
	sides   map[string]*rigClient
	streams map[string]jetstream.Stream
	// filters are the filter subjects of the consumers a reviewed consumer create names one for,
	// by <stream>.<consumer>.
	filters              map[string]string
	watcher              *rigClient
	responder, requester *rigStatic
}

func startTodayRig(t *testing.T, step natslayout.Step, clients []todayClient) *todayRig {
	t.Helper()
	kinds := map[string]bool{}
	for _, c := range clients {
		kinds[c.kind] = true
	}
	var crossings []reviewed.SupportedOperation
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		crossings = append(crossings, todayCrossings(kind, string(step))...)
	}
	needed := map[string]bool{}
	for _, op := range crossings {
		if call := todayCallOf(t, op); call.stream != "" {
			needed[call.stream] = true
		}
	}
	streams := slices.Sorted(maps.Keys(needed))
	sides, added := storeSides(t, natsLayout(t, step), streams...)
	watcher := &rigStatic{name: "fixture-today-watcher", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"layout.today.watcher"}, Subscribe: []string{">"}}}
	d := &todayRig{
		sides:     map[string]*rigClient{},
		streams:   map[string]jetstream.Stream{},
		filters:   map[string]string{},
		responder: &rigStatic{name: "fixture-today-responder", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>", "$SRV.>", "_INBOX.>"}, Subscribe: []string{"layout.>", "$SRV.>", "_INBOX.>"}}},
		requester: &rigStatic{name: "fixture-today-requester", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"layout.>"}, Subscribe: []string{"_INBOX.>"}}},
	}
	r := startStepRig(t, step, nil, "released", append(added, watcher, d.responder, d.requester)...)
	d.hub, d.s = r.hub, r.s
	d.watcher = static(t, r.s.url, watcher.name, watcher.seed)
	byAccount := map[string]*rigClient{}
	for _, stream := range streams {
		side := sides[stream]
		if byAccount[side.account] == nil {
			byAccount[side.account] = static(t, r.s.url, side.name, side.seed)
		}
		d.sides[stream] = byAccount[side.account]
		s, err := rigJetStream(t, d.sides[stream].Conn).CreateStream(rigContext(t), jetstream.StreamConfig{
			Name: stream, Subjects: todaySubjects(t, stream), Storage: jetstream.MemoryStorage, AllowDirect: true,
		})
		require.NoError(t, err, "the store side's create of %s", stream)
		d.streams[stream] = s
		storeOn(t, d.sides[stream].Conn, d.seed(t, stream), "seed")
	}
	for _, op := range crossings {
		call := todayCallOf(t, op)
		switch {
		case call.api == "DIRECT.GET" && call.rest != "":
			storeOn(t, d.sides[call.stream].Conn, call.rest, "seeded")
		case call.api == "CONSUMER.CREATE" && call.rest != "":
			d.filters[call.stream+"."+call.consumer] = call.rest
		}
	}
	return d
}

// todaySubjects are the subjects the test makes stream with: a bucket's keys, or the captures.
func todaySubjects(t *testing.T, stream string) []string {
	t.Helper()
	if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
		return []string{"$KV." + bucket + ".>"}
	}
	subjects, ok := todayCaptures()[stream]
	require.True(t, ok, "the test makes no stream %s", stream)
	return subjects
}

// seed is a subject stream captures, which a consumer of it with no filter delivers.
func (d *todayRig) seed(t *testing.T, stream string) string {
	t.Helper()
	return strings.NewReplacer("*", "seed", ">", "seed").Replace(todaySubjects(t, stream)[0])
}

// deliverable is a subject call's consumer delivers: its filter, else stream's seed subject.
func (d *todayRig) deliverable(t *testing.T, call todayCall) string {
	t.Helper()
	if filter := d.filters[call.stream+"."+call.consumer]; filter != "" {
		return filter
	}
	return d.seed(t, call.stream)
}

// consumerConfig is the pull durable the test makes as call's consumer, the store side and the
// clients alike, so a client's create of one the store side made changes nothing.
func (d *todayRig) consumerConfig(call todayCall) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{Name: call.consumer, Durable: call.consumer, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: d.filters[call.stream+"."+call.consumer]}
}

// ensureConsumer makes call's consumer on the store side unless it is there, and returns it.
func (d *todayRig) ensureConsumer(t *testing.T, call todayCall) jetstream.Consumer {
	t.Helper()
	consumer, err := rigJetStream(t, d.sides[call.stream].Conn).CreateOrUpdateConsumer(rigContext(t), call.stream, d.consumerConfig(call))
	require.NoError(t, err, "the store side's create of %s.%s", call.stream, call.consumer)
	return consumer
}

// connect connects as c and returns the publish rules the render gives a static user, nil for the
// callout's client.
func (d *todayRig) connect(t *testing.T, c todayClient) (*rigClient, *core.Rules) {
	t.Helper()
	if !c.static {
		conn, err := service(t, d.s.url, c.kind, "", "")
		require.NoError(t, err, "the callout refused %s", c.kind)
		return conn, nil
	}
	i := slices.IndexFunc(d.hub.auth.Users, func(u core.User) bool { return u.Name == c.name })
	require.GreaterOrEqual(t, i, 0, "the rig renders no user %s", c.name)
	u := d.hub.auth.Users[i]
	if !u.HasSeed {
		return mustConnect(t, d.s.url, c.name), u.Publish
	}
	return static(t, d.s.url, c.name, d.hub.seeds[c.name]), u.Publish
}

// todayAdmits reports whether rules admit a publish of subject by the server's subject matcher: an
// allow covers it and no deny does.
func todayAdmits(rules *core.Rules, subject string) bool {
	covers := func(patterns []string) bool {
		return slices.ContainsFunc(patterns, func(pattern string) bool { return natsserver.SubjectMatchesFilter(subject, pattern) })
	}
	return covers(rules.Allow) && !covers(rules.Deny)
}

// drive connects as c, requires CLIENTS to hold it, and runs each operation of c's kind it runs at
// step, each its own subtest, then deletes every consumer they name, so the next client makes its
// own. The callout's client runs each crossing of its kind with no read of its grant, which Cipher
// builds and TestEveryAdmittedKindsStoreOperationCrossesIntoItsAccount holds to admit every
// crossing, and no core publish, which that test holds no grant to; a static user runs each
// crossing and core publish its rendered grant admits.
func (d *todayRig) drive(t *testing.T, step string, c todayClient) {
	conn, publish := d.connect(t, c)
	require.Equal(t, natslayout.ClientsAccount, d.s.account(t, conn.Conn), "%s's account", c.name)
	var ops []reviewed.SupportedOperation
	for _, op := range reviewed.SupportedOperations() {
		switch {
		case op.Kind != c.kind || !op.AppliesTo(step):
		case publish == nil && op.Crosses:
			ops = append(ops, op)
		case publish != nil && (op.Crosses || op.Operation == reviewed.OperationCorePublish) && todayAdmits(publish, op.Subject):
			ops = append(ops, op)
		}
	}
	require.NotEmpty(t, ops, "%s runs no operation of %s at %s", c.name, c.kind, step)
	for _, op := range ops {
		t.Run(op.Operation+"/"+op.Subject, func(t *testing.T) { d.run(t, conn, op) })
	}
	for _, op := range ops {
		call := todayCallOf(t, op)
		if call.consumer == "" {
			continue
		}
		err := rigJetStream(t, d.sides[call.stream].Conn).DeleteConsumer(rigContext(t), call.stream, call.consumer)
		if !errors.Is(err, jetstream.ErrConsumerNotFound) {
			require.NoError(t, err, "the store side's delete of %s.%s", call.stream, call.consumer)
		}
	}
}

// run runs op from c and requires the server's success.
func (d *todayRig) run(t *testing.T, c *rigClient, op reviewed.SupportedOperation) {
	t.Helper()
	call := todayCallOf(t, op)
	switch op.Operation {
	case reviewed.OperationStoredPublish, reviewed.OperationKVPut:
		requireStored(t, c.Conn, d.streams[call.stream], op.Subject)
	case reviewed.OperationCorePublish:
		sub, err := d.watcher.SubscribeSync(op.Subject)
		require.NoError(t, err)
		defer func() { _ = sub.Unsubscribe() }()
		require.NoError(t, d.watcher.Flush())
		require.NoError(t, c.Publish(op.Subject, []byte("core")))
		require.NoError(t, c.Flush())
		msg, err := sub.NextMsg(testwait.UntilGiveUp(t))
		require.NoError(t, err, "%s reached no CLIENTS subscriber", op.Subject)
		require.Equal(t, "core", string(msg.Data))
	case reviewed.OperationAck:
		consumer := d.ensureConsumer(t, call)
		storeOn(t, d.sides[call.stream].Conn, d.deliverable(t, call), "acked")
		batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
		require.NoError(t, err)
		var delivered []jetstream.Msg
		for msg := range batch.Messages() {
			delivered = append(delivered, msg)
		}
		require.NoError(t, batch.Error())
		require.Len(t, delivered, 1, "the store side's pull of %s.%s", call.stream, call.consumer)
		before := todayAckPending(t, consumer)
		requireAPIAnswer(t, c.Conn, delivered[0].Reply(), []byte("+ACK"))
		require.Equal(t, before-1, todayAckPending(t, consumer), "the acknowledgement on %s left its message pending", delivered[0].Reply())
	case reviewed.OperationRequest:
		d.request(t, c, op.Subject, call)
	default:
		t.Fatalf("the test runs no %s operation (%s)", op.Operation, op.Subject)
	}
}

// request sends c's JetStream API request on subject, which names call, with the body it takes,
// and requires an answer with no error that names what it asked for.
func (d *todayRig) request(t *testing.T, c *rigClient, subject string, call todayCall) {
	t.Helper()
	if call.consumer != "" && call.api != "CONSUMER.CREATE" {
		d.ensureConsumer(t, call)
	}
	switch call.api {
	case "INFO", "STREAM.NAMES", "STREAM.LIST", "CONSUMER.NAMES", "CONSUMER.LIST":
		requireAPIAnswer(t, c.Conn, subject, nil)
	case "STREAM.INFO":
		require.Equal(t, call.stream, streamInfoName(t, requireAPIAnswer(t, c.Conn, subject, nil).Data))
	case "STREAM.PURGE":
		answer := requireAPIAnswer(t, c.Conn, subject, nil)
		require.True(t, succeeded(t, answer), "%s: %s", subject, answer.Data)
	case "STREAM.MSG.GET":
		info, err := d.streams[call.stream].Info(rigContext(t))
		require.NoError(t, err)
		last := info.State.LastSeq
		var got struct {
			Message struct {
				Seq uint64 `json:"seq"`
			} `json:"message"`
		}
		answer := requireAPIAnswer(t, c.Conn, subject, []byte(`{"seq":`+strconv.FormatUint(last, 10)+`}`))
		require.NoError(t, json.Unmarshal(answer.Data, &got), "%s", answer.Data)
		require.Equal(t, last, got.Message.Seq, "%s's message", subject)
	case "DIRECT.GET":
		require.NotEmpty(t, call.rest, "the test makes no direct get by sequence (%s)", subject)
		answer := requireAPIAnswer(t, c.Conn, subject, nil)
		require.Empty(t, answer.Header.Get("Status"), "%s found no message: %v", subject, answer.Header)
		require.Equal(t, call.rest, answer.Header.Get("Nats-Subject"), "%s's message", subject)
	case "CONSUMER.CREATE":
		body, err := json.Marshal(struct {
			Stream string                   `json:"stream_name"`
			Config jetstream.ConsumerConfig `json:"config"`
		}{call.stream, d.consumerConfig(call)})
		require.NoError(t, err)
		require.Equal(t, call.consumer, todayConsumerName(t, requireAPIAnswer(t, c.Conn, subject, body).Data))
	case "CONSUMER.INFO", "CONSUMER.RESET":
		require.Equal(t, call.consumer, todayConsumerName(t, requireAPIAnswer(t, c.Conn, subject, nil).Data))
	case "CONSUMER.PAUSE":
		until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
		require.True(t, todayPaused(t, requireAPIAnswer(t, c.Conn, subject, []byte(`{"pause_until":"`+until+`"}`)).Data), "%s did not pause it", subject)
		// The store side resumes it, so the client's pull of it delivers.
		require.False(t, todayPaused(t, requireAPIAnswer(t, d.sides[call.stream].Conn, subject, []byte(`{}`)).Data))
	case "CONSUMER.MSG.NEXT":
		storeOn(t, d.sides[call.stream].Conn, d.deliverable(t, call), "pulled")
		expires := strconv.FormatInt(int64(testwait.UntilGiveUp(t)), 10)
		msg := requireAPIAnswer(t, c.Conn, subject, []byte(`{"batch":1,"expires":`+expires+`}`))
		require.Empty(t, msg.Header.Get("Status"), "%s delivered no message: %v", subject, msg.Header)
		require.True(t, strings.HasPrefix(msg.Reply, "$JS.ACK."+call.stream+"."+call.consumer+"."), "%s delivered %q, no message of its consumer", subject, msg.Reply)
	default:
		t.Fatalf("the test makes no %s request (%s)", call.api, subject)
	}
}

// todayConsumerName is the name of the consumer whose info data answers.
func todayConsumerName(t *testing.T, data []byte) string {
	t.Helper()
	var info struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(data, &info), "%s", data)
	return info.Name
}

// todayPaused is whether the pause answer data says its consumer is paused.
func todayPaused(t *testing.T, data []byte) bool {
	t.Helper()
	var answer struct {
		Paused bool `json:"paused"`
	}
	require.NoError(t, json.Unmarshal(data, &answer), "%s", data)
	return answer.Paused
}

// todayAckPending is consumer's count of delivered and unacknowledged messages.
func todayAckPending(t *testing.T, consumer jetstream.Consumer) int {
	t.Helper()
	info, err := consumer.Info(rigContext(t))
	require.NoError(t, err)
	return info.NumAckPending
}

// nestedRequest is a nested request: the responder answers the requester's request with its own
// stream info of the notification stream, the info's data when JetStream answers and the error it
// got when not, which the requester then reads.
func (d *todayRig) nestedRequest(t *testing.T) {
	responder, requester := static(t, d.s.url, d.responder.name, d.responder.seed), static(t, d.s.url, d.requester.name, d.requester.seed)
	nested := "layout.today.nested"
	_, err := responder.Subscribe(nested, func(m *natsgo.Msg) {
		info, err := responder.Request("$JS.API.STREAM.INFO."+bus.Stream, nil, testwait.UntilGiveUp(t))
		if err != nil {
			_ = m.Respond([]byte(err.Error()))
			return
		}
		_ = m.Respond(info.Data)
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	reply, err := requester.Request(nested, nil, testwait.UntilGiveUp(t))
	require.NoError(t, err, "the nested request")
	require.Nil(t, apiErrorOf(reply), "the responder's stream info: %s", reply.Data)
	require.Equal(t, bus.Stream, streamInfoName(t, reply.Data))
}

// sdkReply is an SDK service's reply: the responder's service answers the requester's request.
func (d *todayRig) sdkReply(t *testing.T) {
	responder, requester := static(t, d.s.url, d.responder.name, d.responder.seed), static(t, d.s.url, d.requester.name, d.requester.seed)
	svc, err := micro.AddService(responder.Conn, micro.Config{Name: "layout-today", Version: "0.0.1",
		Endpoint: &micro.EndpointConfig{Subject: "layout.today.service", Handler: micro.HandlerFunc(func(req micro.Request) { _ = req.Respond([]byte("served")) })}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = svc.Stop() })
	require.NoError(t, responder.Flush(), "the service's subscriptions reached no server")
	reply, err := requester.Request("layout.today.service", nil, testwait.UntilGiveUp(t))
	require.NoError(t, err, "the SDK service's reply")
	require.Equal(t, "served", string(reply.Data))
}
