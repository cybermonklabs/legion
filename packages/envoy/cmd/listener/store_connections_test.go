package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	storesMachine  = "stores"
	storesInstance = "stores-pod"
	storesPrefix   = "_INBOX_envoy.listener.stores."
)

var storesWebhookEnv = []string{"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + webhookTestSecret, "ENVOY_VERDICT_APP_ID=123"}

func oneConnection(client *bus.Client) storeOn {
	return func(string) *bus.Client { return client }
}

func provisionSyncedPrivateProjects(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision the private projects' bucket: %v", err)
	}
	putFromOutside(t, js, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, []byte("synced"))
}

func putFromOutside(t *testing.T, js natsgo.JetStreamContext, bucket, key string, value []byte) {
	t.Helper()
	kv, err := js.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open %s: %v", bucket, err)
	}
	if _, err := kv.Put(key, value); err != nil {
		t.Fatalf("put %s in %s: %v", key, bucket, err)
	}
}

type pushReader struct {
	name, stream, word string
	webhook            bool
	creates            int
	made               func(testnats.ConsumerCreate) bool
}

const historySession = "ses_stores_history"

func pushReaders() []pushReader {
	every := func(testnats.ConsumerCreate) bool { return true }
	historyOf := func(create testnats.ConsumerCreate) bool {
		subject := "$KV." + bus.SessionBucket + "." + historySession
		return create.FilterSubject == subject || slices.Contains(create.FilterSubjects, subject)
	}
	return []pushReader{
		{name: "the listener's durable", stream: "ENVOY_NOTIFICATIONS", word: "notifications", creates: 1, made: every},
		{name: "the watcher of the interests", stream: "KV_envoy_interests", word: "legacy", creates: 1, made: func(create testnats.ConsumerCreate) bool { return !create.HeadersOnly }},
		{name: "the scan of the interest markers", stream: "KV_envoy_interests", word: "legacy", creates: 1, made: func(create testnats.ConsumerCreate) bool { return create.HeadersOnly }},
		{name: "the watcher of the sessions", stream: "KV_envoy_sessions", word: "legacy", creates: 1, made: func(create testnats.ConsumerCreate) bool { return !historyOf(create) }},
		{name: "the history of a deleted session", stream: "KV_envoy_sessions", word: "legacy", creates: 1, made: historyOf},
		{name: "the watcher of the known sessions", stream: "KV_envoy_known_sessions", word: "legacy", creates: 1, made: every},
		{name: "the scan of the Legion agents", stream: "KV_legion_agents", word: "legacy", creates: 1, made: every},
		{name: "the first scan and the watcher of the role claims", stream: "KV_envoy_roles", word: "roleclaims", creates: 2, made: every},
		{name: "the watcher of the CI state", stream: "KV_envoy_ci_state", word: "cistate", webhook: true, creates: 1, made: every},
		{name: "the scan of the merge state", stream: "KV_envoy_merge_state", word: "cistate", webhook: true, creates: 1, made: every},
		{name: "the list of the private projects", stream: "KV_envoy_private_projects", word: "cistate", creates: 1, made: every},
	}
}

func TestEveryDeliveryAddressOfAListenerNamesTheAccountOfItsStore(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for _, row := range []struct {
		name    string
		env     []string
		webhook bool
		one     bool
	}{
		{name: "with-githubs-webhook", env: storesWebhookEnv, webhook: true},
		{name: "without-a-webhook"},
		{name: "a-hosts-listener", env: []string{bus.ListenerRoleEnvVar + "=" + bus.ListenerRoleHost}, one: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, uri := testnats.Start(t)
			outside := testnats.Connect(t, uri)
			js, err := outside.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			provisionSyncedPrivateProjects(t, js)
			if row.one {
				setupPublishTestClientOn(t, uri)
			}
			readers := pushReaders()
			follows, made := map[string]*testnats.ConsumerCreates{}, map[string][]testnats.ConsumerCreate{}
			for _, reader := range readers {
				if follows[reader.stream] == nil {
					follows[reader.stream] = testnats.FollowConsumerCreates(t, outside, reader.stream)
				}
			}
			listener := startListenerProcess(t, binary, uri, storesMachine, append(slices.Clone(row.env), "ENVOY_INSTANCE_ID="+storesInstance)...)
			listener.waitHealthy(t)
			registerAsTheClientDoes(t, listener.port, fmt.Sprintf(`{"session_id":%q,"topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"}}`, historySession))
			for _, request := range []struct{ method, path string }{
				{http.MethodDelete, "/v1/sessions/" + historySession},
				{http.MethodGet, "/v1/legion/agents/roles/" + privRole},
			} {
				if status, body := callListener(t, listener.port, request.method, request.path, ""); status != http.StatusOK {
					t.Fatalf("%s %s: status %d: %s", request.method, request.path, status, body)
				}
			}
			testwait.Until(t, "each push reader of the listener to have made its consumer", func() (string, bool) {
				for stream, follow := range follows {
					made[stream] = append(made[stream], slices.DeleteFunc(follow.Take(t), func(create testnats.ConsumerCreate) bool { return create.DeliverSubject == "" })...)
				}
				var waiting []string
				for _, reader := range readers {
					creates := slices.DeleteFunc(slices.Clone(made[reader.stream]), func(create testnats.ConsumerCreate) bool { return !reader.made(create) })
					if (row.webhook || !reader.webhook) && len(creates) < reader.creates {
						waiting = append(waiting, reader.name)
					}
				}
				return "waiting for " + strings.Join(waiting, ", "), len(waiting) == 0
			})
			for _, reader := range readers {
				prefix := storesPrefix + reader.word + "."
				if row.one {
					prefix = natsgo.InboxPrefix
				}
				if reader.webhook && !row.webhook && len(made[reader.stream]) != 0 {
					t.Errorf("a listener without GitHub's webhook made %d push consumers on %s, want none", len(made[reader.stream]), reader.stream)
				}
				for _, create := range made[reader.stream] {
					if reader.made(create) && !strings.HasPrefix(create.DeliverSubject, prefix) {
						t.Errorf("%s has its deliveries from %s sent to %s, want an address under %s", reader.name, reader.stream, create.DeliverSubject, prefix)
					}
				}
			}
			if !row.one {
				return
			}
			for _, connection := range server.Connections(t) {
				if strings.HasPrefix(connection.Name, "envoy-listener-") {
					t.Errorf("a host's listener opened the connection %q; want every store on its main connection", connection.Name)
				}
			}
		})
	}
}

func TestAnEdgeListenerAndAHostsListenerReadEveryStoreOnTheMainConnection(t *testing.T) {
	t.Parallel()
	main := setupPublishTestClient(t)
	for _, row := range []struct {
		name string
		cfg  config.Service
		edge *edgeGrant
	}{
		{name: "an edge listener", edge: testEdgeGrant(t, metrics.New())},
		{name: "a host's listener", cfg: config.Service{HostListener: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stores := newStoreConnections(row.cfg, row.edge, storesInstance, newNATSStart(listenerCredentialWait), main, logging.New("test"))
			for _, reader := range pushReaders()[1:] {
				bucket := strings.TrimPrefix(reader.stream, "KV_")
				if client, err := stores.on(bucket); err != nil || client != main {
					t.Fatalf("%s reads %s on another connection than its main one (%v)", row.name, bucket, err)
				}
			}
			if opened := stores.opened(); len(opened) != 0 {
				t.Fatalf("%s opened %d connections beside its main one, want none", row.name, len(opened))
			}
		})
	}
}

func TestAListenerWhoseLoginMayNotTakeAnAccountsDeliveriesEndsItsStartNamingBoth(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for _, word := range []string{"notifications", "legacy", "roleclaims", "cistate"} {
		t.Run(word, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: []string{">"}},
				Subscribe: testnats.GrantRules{Allow: []string{">"}, Deny: []string{storesPrefix + word + ".>"}},
			}})
			bustest.ProvisionURL(t, server.AdminURL, 1)
			listener := startListenerProcessAsIs(t, binary, server.URL(), storesMachine, bus.NkeySeedEnvVar+"="+seed)
			testwait.Until(t, "the listener to end its start or to serve", func() (string, bool) {
				select {
				case <-listener.Exited:
					return "exited", true
				default:
				}
				output := listener.Output.String()
				return lastOutputLine(output), strings.Contains(output, `"msg":"envoy-listener ready (NATS connected)"`)
			})
			output := listener.Output.String()
			named := slices.ContainsFunc(strings.Split(output, "\n"), func(line string) bool {
				return strings.Contains(line, storesPrefix+word+",") && strings.Contains(line, "nkey user "+public)
			})
			if !named {
				t.Fatalf("no line of the listener names both the reply prefix %s and the login %s:\n%s", storesPrefix+word, public, output)
			}
			select {
			case <-listener.Exited:
			default:
				t.Fatalf("the listener serves, and hears nothing under %s:\n%s", storesPrefix+word, output)
			}
			if code := listener.Cmd.ProcessState.ExitCode(); code != 1 {
				t.Fatalf("the listener exited %d, want 1:\n%s", code, output)
			}
		})
	}
}

type connectionRelay struct {
	listener net.Listener
	server   string
	dialing  context.Context

	mu   sync.Mutex
	cut  string
	open map[string][]net.Conn
}

func startConnectionRelay(t *testing.T, target string) *connectionRelay {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil {
		t.Fatalf("read the NATS URL %q: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	r := &connectionRelay{listener: listener, server: server.Host, dialing: testwait.Context(t), open: map[string][]net.Conn{}}
	t.Cleanup(func() {
		_ = listener.Close()
		r.mu.Lock()
		defer r.mu.Unlock()
		for name := range r.open {
			r.closeLocked(name)
		}
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go r.relay(client)
		}
	}()
	return r
}

func (r *connectionRelay) url() string { return "nats://" + r.listener.Addr().String() }

func (r *connectionRelay) relay(client net.Conn) {
	defer func() { _ = client.Close() }()
	server, err := (&net.Dialer{}).DialContext(r.dialing, "tcp", r.server)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	sent := bufio.NewReader(client)
	for {
		line, err := sent.ReadBytes('\n')
		if err != nil {
			return
		}
		connect, isConnect := bytes.CutPrefix(line, []byte("CONNECT "))
		if isConnect && !r.admits(connect, client) {
			return
		}
		if _, err := server.Write(line); err != nil {
			return
		}
		if isConnect {
			break
		}
	}
	_, _ = io.Copy(server, sent)
}

func (r *connectionRelay) admits(connect []byte, client net.Conn) bool {
	var login struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(connect, &login) != nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if login.Name == r.cut {
		return false
	}
	r.open[login.Name] = append(r.open[login.Name], client)
	return true
}

func (r *connectionRelay) closeLocked(name string) {
	for _, conn := range r.open[name] {
		_ = conn.Close()
	}
	delete(r.open, name)
}

func (r *connectionRelay) cutConnection(t *testing.T, name string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.open[name]) != 1 {
		t.Fatalf("the listener has %d connections named %q, want one", len(r.open[name]), name)
	}
	r.cut = name
	r.closeLocked(name)
}

func (r *connectionRelay) restore() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = ""
}

func TestEachConnectionOfAListenerIsCutAloneAndComesBackByItself(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	outside := testnats.Connect(t, uri)
	js, err := outside.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	relay := startConnectionRelay(t, uri)
	listener := startListenerProcess(t, promptListenerBinary(t), relay.url(), storesMachine, append(slices.Clone(storesWebhookEnv), "ENVOY_INSTANCE_ID="+storesInstance)...)
	listener.waitHealthy(t)
	get := func(t *testing.T, path string) (int, string) {
		t.Helper()
		return callListener(t, listener.port, http.MethodGet, path, "")
	}
	ask := func(t *testing.T, path string) <-chan string {
		t.Helper()
		request := listenerRequest(t, testwait.Context(t), listener.port, http.MethodGet, path, "")
		answered := make(chan string, 1)
		go func() {
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				answered <- err.Error()
				return
			}
			defer func() { _ = response.Body.Close() }()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				answered <- err.Error()
				return
			}
			answered <- fmt.Sprintf("%d %s", response.StatusCode, body)
		}()
		return answered
	}

	const (
		role      = "stores-cut-role"
		sessionID = "ses_stores_cut"
	)
	encoded := func(t *testing.T, value any) []byte {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var stored uint64
	for _, row := range []struct {
		name   string
		caches []string
		before func(t *testing.T)
		write  func(t *testing.T)
		seen   func(t *testing.T, output string) (string, bool)
	}{
		{
			name: "envoy-listener " + storesInstance,
			write: func(t *testing.T) {
				const topic = "notifications.team.stores-cut"
				ack, err := js.Publish(topic, encoded(t, listenerTestEnvelope(topic, "stores-cut")))
				if err != nil {
					t.Fatalf("store a notification: %v", err)
				}
				stored = ack.Sequence
			},
			seen: func(t *testing.T, _ string) (string, bool) {
				info, err := js.ConsumerInfo(bus.Stream, bus.ListenerDurable(storesMachine))
				if err != nil {
					t.Fatalf("read the listener's durable: %v", err)
				}
				return fmt.Sprintf("acknowledged up to %d of %d", info.AckFloor.Stream, stored), info.AckFloor.Stream >= stored
			},
		},
		{
			name:   "envoy-listener-legacy " + storesInstance,
			caches: []string{"interest registry", "session registry", "known session store"},
			write: func(t *testing.T) {
				putFromOutside(t, js, bus.InterestBucket, "ses_stores_outside", encoded(t, store.Interest{
					SessionID: "ses_stores_outside", MachineID: "another-listener",
					Topics: []string{contracts.LegacyAgentSubject("ses_stores_outside")}, UpdatedAt: contracts.NowMillis(),
				}))
			},
			seen: func(t *testing.T, _ string) (string, bool) {
				status, body := get(t, "/v1/interests/")
				return body, status == http.StatusOK && strings.Contains(body, `"ses_stores_outside"`)
			},
		},
		{
			name:   "envoy-listener-roleclaims " + storesInstance,
			caches: []string{"role claims"},
			before: func(t *testing.T) {
				registerAsTheClientDoes(t, listener.port, fmt.Sprintf(`{"session_id":%q,"topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"}}`, sessionID))
			},
			write: func(t *testing.T) {
				putFromOutside(t, js, bus.RoleClaimBucket, role, encoded(t, map[string]string{"holder_session_id": sessionID}))
			},
			seen: func(t *testing.T, _ string) (string, bool) {
				status, body := get(t, "/v1/registry/"+sessionID)
				var info listenerwire.SessionInfo
				return body, status == http.StatusOK && json.Unmarshal([]byte(body), &info) == nil && slices.Contains(info.Roles, role)
			},
		},
		{
			name:   "envoy-listener-cistate " + storesInstance,
			caches: []string{"cistore"},
			write: func(t *testing.T) {
				putFromOutside(t, js, bus.CIStateBucket, "stores-cut", []byte("{}"))
			},
			seen: func(_ *testing.T, output string) (string, bool) {
				read := logRecords(output, "cistore cache warm-up", func(record map[string]any) bool {
					entries, _ := record["entries"].(float64)
					return entries >= 1
				})
				return fmt.Sprintf("%d reads of the CI state found the record", read), read > 0
			},
		},
	} {
		name := row.name
		t.Run(strings.TrimSuffix(name, " "+storesInstance), func(t *testing.T) {
			if row.before != nil {
				row.before(t)
			}
			logged := len(listener.Output.String())
			since := func() string { return listener.Output.String()[logged:] }
			relay.cutConnection(t, name)
			testwait.Until(t, "the listener to log that it lost "+name, func() (string, bool) {
				lost, _ := clientConnection(since(), name)
				return lastOutputLine(since()), lost
			})
			healthz, readyz := ask(t, "/healthz"), ask(t, "/readyz")
			for path, answered := range map[string]<-chan string{"/healthz": healthz, "/readyz": readyz} {
				if answer := testwait.Receive(t, path+" to answer without "+name, answered); !strings.HasPrefix(answer, "503 ") || !strings.Contains(answer, `"nats unavailable"`) {
					t.Errorf("%s without %s answered %s, want 503 nats unavailable", path, name, answer)
				}
			}
			if logRecords(since(), "listener NATS connection did not answer its health check", func(record map[string]any) bool { return record["name"] == name }) == 0 {
				t.Errorf("the health check named no lost connection %s:\n%s", name, since())
			}
			if t.Failed() {
				t.FailNow()
			}
			row.write(t)
			relay.restore()
			listener.waitHealthy(t)
			testwait.Until(t, "the listener to see what was written while "+name+" was cut", func() (string, bool) { return row.seen(t, since()) })
			for _, cache := range row.caches {
				testwait.Until(t, "the reconnect of "+name+" to read the "+cache+" again", func() (string, bool) {
					return lastOutputLine(since()), logRecords(since(), cache+" cache warm-up", func(map[string]any) bool { return true }) > 0
				})
			}
			for _, other := range listenerConnections(storesInstance) {
				if lost, remade := clientConnection(since(), other); other != name && (lost || remade) {
					t.Errorf("the cut of %s reached %s:\n%s", name, other, since())
				}
			}
		})
	}
}

func TestAStoppingListenerDecidesADeliveryUnderWayByItsStores(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	outside := testnats.Connect(t, uri)
	js, err := outside.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	proxy := testnats.StartProxy(t, uri)
	listener := startListenerProcess(t, heldBoundsListenerBinary(t), proxy.URL(), storesMachine, "ENVOY_INSTANCE_ID="+storesInstance)
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)

	const sessionID = "ses_stores_stop"
	read := proxy.Withhold("$JS.API.DIRECT.GET.KV_envoy_sessions.$KV.envoy_sessions."+sessionID, "")
	topic := contracts.LegacyAgentSubject(sessionID)
	ack, err := js.Publish(topic, marshalListenerEnvelope(t, listenerTestEnvelope(topic, "stores-stop")))
	if err != nil {
		t.Fatalf("store a message to %s: %v", sessionID, err)
	}
	testwait.Receive(t, "the delivery to ask for the session's record", read.Held())
	putFromOutside(t, js, bus.SessionBucket, sessionID, fmt.Appendf(nil,
		`{"session_id":%q,"machine_id":"another-listener","projects":[],"self_subscribed":true,"updated_at":%d}`, sessionID, contracts.NowMillis()))

	durable := bus.ListenerDurable(storesMachine)
	info, err := js.ConsumerInfo(bus.Stream, durable)
	if err != nil {
		t.Fatalf("read the durable %s: %v", durable, err)
	}
	listener.Terminate(t)
	testnats.AwaitNoSubscription(t, outside, info.Config.DeliverSubject)
	read.Release()
	listener.WaitExit(t, "SIGTERM")

	info, err = js.ConsumerInfo(bus.Stream, durable)
	if err != nil {
		t.Fatalf("read the durable %s after the stop: %v", durable, err)
	}
	if info.AckFloor.Stream < ack.Sequence {
		t.Fatalf("after the stop the durable is acknowledged up to %d, want %d, the message that the store's record decides:\n%s",
			info.AckFloor.Stream, ack.Sequence, listener.Output.String())
	}
	streams, err := jetstream.New(outside, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []string{bus.InterestBucket, bus.SessionBucket, bus.KnownSessionBucket, bus.RoleClaimBucket} {
		if left := consumersLeft(t, streams, "KV_"+bucket); len(left) != 0 {
			t.Errorf("%s carries consumers %v after the stop, want none", bucket, left)
		}
	}
}
