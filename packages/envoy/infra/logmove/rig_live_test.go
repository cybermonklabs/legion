//go:build natslive

package logmove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const storeRoom = testnats.FileStoreLimit(8 << 40)

func user(name, password string, grant natsgrant.Permissions) string {
	list := func(subjects []string) string {
		quoted := []string{}
		for _, subject := range subjects {
			quoted = append(quoted, strconv.Quote(subject))
		}
		return "[" + strings.Join(quoted, ", ") + "]"
	}
	return fmt.Sprintf(`{user: %s, password: %s, permissions: {publish: {allow: %s, deny: %s}, subscribe: {allow: %s}}}`, name, password, list(grant.Publish), list(grant.PublishDeny), list(grant.Subscribe))
}

const authAccount = "AUTH"

func authService(keys testnats.CalloutKeys, step natslayout.Step, users ...string) (account, section string) {
	tags := ""
	if step != natslayout.StepNone {
		tags = fmt.Sprintf("server_tags: [%q]\n", natslayout.StepTag(step))
	}
	return fmt.Sprintf("  %s { users: [{nkey: %s, permissions: {publish: [\"$SYS._INBOX.>\"], subscribe: [\"$SYS.REQ.USER.AUTH\"]}}] }\n", authAccount, keys.ServicePublic),
		fmt.Sprintf("authorization { auth_callout { issuer: %s, xkey: %s, account: %s, auth_users: [%s, %s] } }\n%s", keys.IssuerPublic, keys.XKeyPublic, authAccount, keys.ServicePublic, strings.Join(users, ", "), tags)
}

func newServers(keys testnats.CalloutKeys) string {
	var all strings.Builder
	account := func(name string, users ...string) {
		fmt.Fprintf(&all, `  %s { jetstream: enabled, users: [%s], imports: [
    {service: {account: HUB_LINK, subject: "%[3]s.CONSUMER.CREATE.*"}}
    {service: {account: HUB_LINK, subject: "%[3]s.CONSUMER.DELETE.*.*"}}
    {service: {account: HUB_LINK, subject: "$JS.FC.*.*.*"}}
    {stream: {account: HUB_LINK, subject: "MIRROR.>"}}
  ]}
`, name, strings.Join(users, ", "), natslayout.OldHubAPI)
	}
	static := []string{"plain", "moved", "mover"}
	for name := range accounts {
		account(name, fmt.Sprintf("{user: %[1]s, password: %[1]s}", name))
		static = append(static, name)
	}
	account("MOVED", "{user: moved, password: moved}", user("mover", "mover", natsgrant.LogMoveTarget([]string{"*"})))
	auth, section := authService(keys, natslayout.StepNative, static...)
	return fmt.Sprintf(`
%[4]saccounts {
%[3]s  PLAIN { jetstream: enabled, users: [{user: plain, password: plain}] }
%[1]s  HUB_LINK { exports: [
    {service: "%[2]s.CONSUMER.CREATE.*"}, {service: "%[2]s.CONSUMER.DELETE.*.*"}, {service: "$JS.FC.*.*.*"}, {stream: "MIRROR.>"}
  ]}
}
no_auth_user: plain
leafnodes { listen: "127.0.0.1:-1", authorization { user: link, password: link, account: HUB_LINK } }
`, all.String(), natslayout.OldHubAPI, auth, section)
}

type hubs struct {
	keys           testnats.CalloutKeys
	old, new       *testnats.Cluster
	oldAt, newAt   Conn
	source, target Conn
	stores, nextID atomic.Int64
}

func startHubs(t *testing.T) *hubs {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	h := &hubs{keys: keys, new: storeRoom.StartNamedCluster(t, "new-native", 3, newServers(keys), "")}
	var remotes []string
	for _, server := range h.new.Servers {
		remotes = append(remotes, fmt.Sprintf("%q", "nats-leaf://link:link@127.0.0.1:"+strconv.Itoa(varz(t, server).LeafNode.Port)))
	}
	auth, section := authService(keys, natslayout.StepNone, "plain", "mover")
	mover := natsgrant.LogMoveSource([]string{"*"})
	mover.Publish = append(mover.Publish, apiPrefix+"CONSUMER.INFO.*.*")
	h.old = storeRoom.StartNamedCluster(t, "old", 3, fmt.Sprintf(`
%saccounts {
%s  ALL { jetstream: enabled, mappings: { "%s.>": "$JS.API.>" }, users: [{user: plain, password: plain}, %s] }
}
leafnodes { remotes: [ { urls: [%s], account: ALL } ] }
no_auth_user: plain
`, section, auth, natslayout.OldHubAPI, user("mover", "mover", mover), strings.Join(remotes, ", ")), "")
	h.oldAt, h.newAt = connect(t, h.old, "plain", ""), connect(t, h.new, "moved", "")
	h.source, h.target = connect(t, h.old, "mover", natsgrant.LogMoveInbox), connect(t, h.new, "mover", natsgrant.LogMoveInbox)
	testwait.Until(t, "each of the old servers to link with the new ones", func() (string, bool) {
		var links []int
		linked := true
		for _, server := range h.old.Servers {
			n := varz(t, server).Leafs
			links, linked = append(links, n), linked && n > 0
		}
		return fmt.Sprint(links), linked
	})
	return h
}

const (
	jobAccount = "system:serviceaccount:envoy:envoy-log-move"
	jobToken   = "the-token-of-the-job"
)

func (h *hubs) startAuthServices(t *testing.T) {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: filepath.Join("..", ".."), Target: "./internal/testnats/cmd/calloutd"})
	keys, tokens := t.TempDir(), t.TempDir()
	require.NoError(t, h.keys.WriteSeeds(keys))
	require.NoError(t, os.WriteFile(filepath.Join(tokens, jobAccount), []byte(jobToken), 0o600))
	for set, native := range map[*testnats.Cluster]bool{h.old: false, h.new: true} {
		process := cmdtest.Start(t, "calloutd", exec.CommandContext(testwait.Context(t), binary, "-keys", keys, "-nats", set.URL(), "-account", "ALL", "-native="+strconv.FormatBool(native),
			"-streams-operator-made", "-service-tokens", tokens, "-services", "log-move/-/*="+jobAccount+" connection-cut/-/*="+jobAccount))
		process.WaitForOutput(t, "calloutd: ready")
	}
}

func varz(t *testing.T, server *testnats.Server) natsserver.Varz {
	t.Helper()
	answer, err := http.Get(server.MonitorURL() + "/varz")
	require.NoError(t, err)
	defer func() { _ = answer.Body.Close() }()
	var told natsserver.Varz
	require.NoError(t, json.NewDecoder(answer.Body).Decode(&told))
	return told
}

func connect(t *testing.T, to *testnats.Cluster, user, inbox string) Conn {
	t.Helper()
	options := []nats.Option{nats.UserInfo(user, user), nats.MaxReconnects(-1), nats.ReconnectWait(50 * time.Millisecond)}
	if inbox != "" {
		options = append(options, nats.CustomInboxPrefix(inbox), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrPermissionViolation) {
				t.Errorf("the command lacks a right: %v", err)
			}
		}))
	}
	conn, err := nats.Connect(to.URL(), options...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return Conn{conn}
}

var errDied = errors.New("the command died here")

type life struct {
	mu      sync.Mutex
	changes []string
	dieAt   int
	dead    bool
	done    func(what string)
}

func (l *life) through(what string, do func() error) error {
	l.mu.Lock()
	if l.dead {
		l.mu.Unlock()
		return errDied
	}
	l.changes = append(l.changes, what)
	dies := len(l.changes) == l.dieAt
	l.dead = dies
	l.mu.Unlock()
	err := do()
	if dies {
		return errDied
	}
	if l.done != nil {
		l.done(what)
	}
	return err
}

func (l *life) over() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dead
}

type mortal struct {
	Asker
	life *life
	side string
}

func (m mortal) Ask(ctx context.Context, subject string, body []byte) ([]byte, error) {
	if m.life.over() {
		return nil, errDied
	}
	if at, ok := strings.CutPrefix(subject, apiPrefix+"STREAM."); ok && (strings.HasPrefix(at, "CREATE.") || strings.HasPrefix(at, "UPDATE.")) {
		if err := onlyItsOwnMirror(at[strings.LastIndex(at, ".")+1:], m.side, body); err != nil {
			return nil, err
		}
	}
	for _, read := range []string{"STREAM.INFO.", "STREAM.MSG.GET.", "CONSUMER.LIST.", "CONSUMER.INFO."} {
		if strings.HasPrefix(subject, apiPrefix+read) {
			return m.Asker.Ask(ctx, subject, body)
		}
	}
	var answer []byte
	err := m.life.through(m.side+" "+strings.TrimPrefix(subject, apiPrefix), func() (err error) {
		answer, err = m.Asker.Ask(ctx, subject, body)
		return err
	})
	return answer, err
}

// No store of the move ever takes another store's messages, or sends its own elsewhere: none has a source, and a
// mirror is one of the store of the same name on the old servers.
func onlyItsOwnMirror(stream, side string, body []byte) error {
	var config settings
	if err := json.Unmarshal(body, &config); err != nil {
		return err
	}
	for _, key := range []string{"sources", "republish", "subject_transform"} {
		if config[key] != nil {
			return fmt.Errorf("%s gets %s: %v", stream, key, config[key])
		}
	}
	if config["mirror"] == nil {
		return nil
	}
	want := map[string]any{"name": stream, "external": map[string]any{"api": natslayout.OldHubAPI, "deliver": natslayout.MirrorDelivery(stream)}}
	if side != "new" || !reflect.DeepEqual(config["mirror"], want) {
		return fmt.Errorf("%s on the %s servers gets the mirror %v, not %v", stream, side, config["mirror"], want)
	}
	return nil
}

type scene struct {
	*hubs
	t        *testing.T
	tag      string
	stores   []Store
	toNew    atomic.Bool
	listener atomic.Bool
	left     atomic.Int64
	writers  sync.WaitGroup
	readers  sync.WaitGroup

	stopWriting, stopReading context.CancelFunc

	mu     sync.Mutex
	stored map[string]int
	read   map[string]map[string]int
	values map[string]int
}

func (s *scene) name(store string) string { return store + "_" + s.tag }

func (s *scene) at() Conn {
	if s.toNew.Load() {
		return s.newAt
	}
	return s.oldAt
}

func (h *hubs) scene(t *testing.T) *scene {
	t.Helper()
	s := &scene{hubs: h, t: t, tag: strconv.FormatInt(h.nextID.Add(1), 10), stored: map[string]int{}, read: map[string]map[string]int{}, values: map[string]int{}}
	s.listener.Store(true)
	t.Cleanup(s.drop)
	day := int64(24 * time.Hour)
	log := settings{"subjects": []string{"log." + s.tag + ".>"}, "max_bytes": 4 << 30, "max_age": 3 * day, "duplicate_window": 3 * day}
	copies := settings{"subjects": []string{"copies." + s.tag + ".>"}, "max_bytes": 1 << 30, "max_age": day / 2, "duplicate_window": day / 2, "deny_delete": true}
	values := func(store string, age time.Duration) settings {
		return settings{"subjects": []string{"$KV." + s.name(store) + ".>"}, "max_msgs_per_subject": 1, "max_age": int64(age), "deny_delete": true, "allow_rollup_hdrs": true, "allow_direct": true, "max_bytes": 1 << 30}
	}
	for _, store := range []struct {
		name string
		settings
		room int64
	}{
		{"LOG", log, 0}, {"COPIES", copies, 1 << 29}, {"KV_state", values("state", 7*24*time.Hour), 0}, {"KV_proofs", values("proofs", 3*time.Minute), 0}, {"KV_empty", values("empty", 0), 0},
	} {
		config := maps.Clone(store.settings)
		config["name"], config["storage"], config["num_replicas"], config["discard"], config["retention"] = s.name(store.name), "file", 3, "new", "limits"
		config["max_msgs"] = -1
		require.NoError(t, createStream(t.Context(), h.oldAt, config))
		s.stores = append(s.stores, Store{Stream: s.name(store.name), To: h.target, MaxBytes: store.room, Log: store.name == "LOG"})
	}
	s.reader("LOG", "all", "all", "")
	s.reader("LOG", "newest", "new", "")
	s.reader("COPIES", "copies", "all", "copies."+s.tag+".one")
	s.put("copies."+s.tag+".other", "not for the reader")
	for range 3 {
		s.put("$KV."+s.name("empty")+".key", "gone")
	}
	require.NoError(t, purge(t.Context(), h.oldAt, s.name("KV_empty"), settings{}))
	s.put("$KV."+s.name("state")+".deleted", "deleted by a call")
	s.put("log."+s.tag+".deleted", "deleted by a call")
	return s
}

func (s *scene) drop() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.t.Context()), askWait)
	defer cancel()
	for _, store := range s.stores {
		for _, at := range []Conn{s.oldAt, s.newAt} {
			_ = deleteStream(ctx, at, store.Stream)
		}
	}
}

func (s *scene) reader(store, name, policy, subject string) {
	s.t.Helper()
	config := settings{"durable_name": name, "deliver_policy": policy, "ack_policy": "explicit", "ack_wait": int64(2 * time.Second), "max_deliver": -1, "max_ack_pending": 50, "replay_policy": "instant"}
	if subject != "" {
		config["filter_subject"] = subject
	}
	require.NoError(s.t, call(s.t.Context(), s.oldAt, "CONSUMER.CREATE."+s.name(store)+"."+name, settings{"stream_name": s.name(store), "config": config}, nil))
	s.read[name] = map[string]int{}
}

func (s *scene) put(subject, value string) {
	s.t.Helper()
	_, err := s.oldAt.Request(subject, []byte(value), askWait)
	require.NoError(s.t, err)
}

func (s *scene) send(ctx context.Context, subject, id, value string) bool {
	for ctx.Err() == nil {
		message := &nats.Msg{Subject: subject, Data: []byte(value), Header: nats.Header{}}
		if id != "" {
			message.Header.Set(nats.MsgIdHdr, id)
		}
		asked, cancel := context.WithTimeout(ctx, 2*time.Second)
		answer, err := s.at().RequestMsgWithContext(asked, message)
		cancel()
		var ack struct {
			Error *apiError `json:"error"`
			Seq   uint64    `json:"seq"`
		}
		if err == nil && json.Unmarshal(answer.Data, &ack) == nil && ack.Error == nil && ack.Seq > 0 {
			return true
		}
		_ = pause(ctx, 20*time.Millisecond)
	}
	return false
}

func (s *scene) start() {
	var ctx, reading context.Context
	ctx, s.stopWriting = context.WithCancel(s.t.Context())
	reading, s.stopReading = context.WithCancel(s.t.Context())
	run := func(each time.Duration, do func(n int)) {
		s.writers.Go(func() {
			for n := 0; ctx.Err() == nil; n++ {
				do(n)
				_ = pause(ctx, each)
			}
		})
	}
	for writer, subject := range []string{"log." + s.tag + ".one", "log." + s.tag + ".two", "copies." + s.tag + ".one"} {
		run(3*time.Millisecond, func(n int) {
			if subject[0] == 'c' && !s.listener.Load() {
				return
			}
			id := fmt.Sprintf("%d-%d", writer, n)
			if s.send(ctx, subject, id, id) {
				s.mu.Lock()
				s.stored[id]++
				s.mu.Unlock()
			}
		})
	}
	for _, bucket := range []string{"state", "proofs"} {
		run(5*time.Millisecond, func(n int) {
			key := fmt.Sprintf("$KV.%s.key-%d", s.name(bucket), n%20)
			if s.send(ctx, key, "", strconv.Itoa(n)) {
				s.mu.Lock()
				s.values[key] = n
				s.mu.Unlock()
			}
		})
	}
	for store, names := range map[string][]string{"LOG": {"all", "newest"}, "COPIES": {"copies"}} {
		for _, name := range names {
			s.readers.Go(func() { s.follow(reading, s.name(store), name) })
		}
	}
}

func (s *scene) follow(ctx context.Context, stream, name string) {
	inbox := nats.NewInbox()
	for ctx.Err() == nil {
		at := s.at()
		subscription, err := at.SubscribeSync(inbox)
		if err != nil {
			return
		}
		for ctx.Err() == nil && s.at() == at {
			if at.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+stream+"."+name, inbox, []byte(`{"batch":20,"expires":100000000}`)) != nil {
				break
			}
			for range 20 {
				message, err := subscription.NextMsg(150 * time.Millisecond)
				if err != nil || message.Header.Get("Status") != "" {
					break
				}
				s.mu.Lock()
				s.read[name][string(message.Data)]++
				s.mu.Unlock()
				_ = message.Ack()
			}
		}
		_ = subscription.Unsubscribe()
	}
}

type world struct {
	*scene
	life *life
}

func (w world) Healthy(context.Context) error { return nil }

func (w world) Listener(_ context.Context, on bool) error {
	return w.life.through(fmt.Sprintf("listener on=%v", on), func() error { w.listener.Store(on); return nil })
}

func (w world) Name(_ context.Context, toNew bool) error {
	return w.life.through(fmt.Sprintf("name toNew=%v", toNew), func() error { w.toNew.Store(toNew); return nil })
}

func (w world) Leave(context.Context) error {
	return w.life.through("leave", func() error { w.left.Add(1); return nil })
}

func (s *scene) move(l *life) *Move {
	m := &Move{
		Old: mortal{s.source, l, "old"}, World: world{s, l}, API: natslayout.OldHubAPI, Deliver: natslayout.MirrorDelivery,
		Limit: 30 * time.Second, SlowWrite: time.Second, SlowRequest: 500 * time.Millisecond, Say: func(format string, args ...any) { s.t.Logf("%s: "+format, append([]any{s.tag}, args...)...) },
	}
	for _, store := range s.stores {
		store.To = mortal{store.To, l, "new"}
		m.Stores = append(m.Stores, store)
	}
	return m
}
