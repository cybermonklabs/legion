package native

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/transport"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/cmd/envoy-probe/probe/mailtest"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	testSession   = "ses_native_host"
	testAccess    = "fixture-native-broker-token"
	testAuthority = `{"scope":"named","read_only":false,"approve_only":false,"projects":["ACME"],"binding_generation":1,"on_behalf_of":"service:fixture"}`
	testMessage   = `{"format":1,"event_id":"example-event","source_event_id":"fixture-send","topic":"notifications.agent.ses_native_host","source":"agent","source_session":"ses_example_sender","dedupe_key":"fixture-dedupe","issued_at":1798896000000,"trace_id":"fixture-trace","payload":"hello native session","payload_summary":"hello native session"}`
)

func TestNativeSessionSignsIn(t *testing.T) {
	rig := startHub(t)
	var replaces []string
	for number := range 17 {
		replaces = append(replaces, fmt.Sprintf("ses_native_earlier_%d", number))
	}
	inbound, stop := rig.run(t, newSink(), newStore(t), "native", replaces...)
	defer stop()
	beat := take(t, rig.beats)
	if beat.Presence.SessionID != testSession || beat.Presence.Title != "Native fixture" {
		t.Fatalf("heartbeat named %#v", beat.Presence)
	}
	if got := take(t, rig.trades); got.paths != "legacy native" || !slices.Equal(strings.Fields(got.replaces), replaces[:16]) {
		t.Fatalf("first broker request = %+v, want both paths and the first 16 replaced sessions", got)
	}
	client := inbound.(*host).cfg.Broker
	token, err := client.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	client.Drop(token)
	if _, err := client.Token(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := take(t, rig.trades); got.paths != "legacy native" || got.replaces != "" {
		t.Fatalf("broker request after admission = %+v, want both paths without replaced sessions", got)
	}
	t.Run("legacy token has no native connection", func(t *testing.T) {
		cfg := rig.config(t, newSink(), newStore(t), "legacy")
		inbound, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := inbound.Run(ctx); err == nil || inbound.Connected() {
			t.Fatalf("native receiver accepted legacy sign-in: %v", err)
		}
	})
}

func TestNativeSessionShowsAndSettlesMail(t *testing.T) {
	rig := startHub(t)
	sink := newSink()
	store := &heldFlush{Store: newStore(t), entered: make(chan struct{}, 1), allow: make(chan struct{})}
	inbound, stop := rig.run(t, sink, store, "native")
	defer stop()
	release := sync.OnceFunc(func() { close(store.allow) })
	defer release()
	recent := inbound.(*host).Recent
	take(t, rig.beats)
	rig.publish(t, testMessage)
	got := take(t, sink.messages)
	if !strings.Contains(got.msg.Text, "hello native session") || got.msg.From != "agent:ses_example_sender" {
		t.Fatalf("delivered message = %#v", got.msg)
	}
	if n := rig.mail.Handled(); n != 0 {
		t.Fatalf("hub had receipt %d before the display settled", n)
	}
	got.settle(abi.Evidence{Status: abi.Applied})
	take(t, store.entered)
	if inbox := recent(50); len(inbox) != 1 || inbox[0].ID != got.msg.ID || inbox[0].State != "waiting" {
		t.Fatalf("inbox while saving: %+v", inbox)
	}
	if n := rig.mail.Handled(); n != 0 {
		t.Fatalf("hub had receipt %d before the record was flushed", n)
	}
	release()
	await(t, "hub receipt", func() bool { return rig.mail.Handled() == 1 })
	await(t, "saved inbox row", func() bool {
		inbox := recent(50)
		return len(inbox) == 1 && inbox[0].State == "saved"
	})
}

type heldFlush struct {
	abi.Store
	handled atomic.Bool
	entered chan struct{}
	allow   chan struct{}
}

func (s *heldFlush) Append(ctx context.Context, record abi.Record) error {
	if err := s.Store.Append(ctx, record); err != nil {
		return err
	}
	if record.Kind == handledRecord {
		s.handled.Store(true)
	}
	return nil
}

func (s *heldFlush) FlushState(ctx context.Context) error {
	if s.handled.Load() {
		select {
		case s.entered <- struct{}{}:
		default:
		}
		select {
		case <-s.allow:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.Store.FlushState(ctx)
}

func TestNativeSessionRestartDoesNotShowSettledMail(t *testing.T) {
	for _, keepRecords := range []bool{true, false} {
		t.Run(fmt.Sprintf("keep_records=%t", keepRecords), func(t *testing.T) {
			rig := startHub(t)
			rig.dropReceipts.Store(true)
			sink, store := newSink(), newStore(t)
			_, stop := rig.run(t, sink, store, "native")
			take(t, rig.beats)
			rig.publish(t, testMessage)
			first := take(t, sink.messages)
			if first.msg.ID != fmt.Sprintf("%064x", 0xdef001) || !strings.Contains(first.msg.Text, "hello native session") {
				t.Fatalf("first delivery = %#v", first.msg)
			}
			first.settle(abi.Evidence{Status: abi.Applied})
			await(t, "the hub to lose a receipt", func() bool { return rig.missedReceipts.Load() > 0 })
			stop()
			if got := rig.mail.Handled(); got != 0 {
				t.Fatalf("the hub has receipt %d despite the control", got)
			}
			restored := abi.Store(&fileStore{path: store.path})
			if !keepRecords {
				restored = withoutHandled{restored}
			}
			rig.dropReceipts.Store(false)
			resumed := newSink()
			_, stop = rig.run(t, resumed, restored, "native")
			defer stop()
			if !keepRecords {
				second := take(t, resumed.messages)
				if second.msg.ID != first.msg.ID {
					t.Fatalf("control displayed %#v, want message %q", second.msg, first.msg.ID)
				}
				second.settle(abi.Evidence{Status: abi.AlreadyApplied})
			}
			await(t, "receipt of the replay after restart", func() bool {
				select {
				case msg := <-resumed.messages:
					t.Fatalf("restart displayed the message again: %#v", msg.msg)
					return false
				default:
					return rig.mail.Handled() == 1
				}
			})
		})
	}
}

type withoutHandled struct{ abi.Store }

func (s withoutHandled) Load(ctx context.Context) ([]abi.Record, error) {
	records, err := s.Store.Load(ctx)
	return slices.DeleteFunc(records, func(r abi.Record) bool { return r.Kind == handledRecord }), err
}

func TestNativeSessionWaitsWhenStoreCannotBeRead(t *testing.T) {
	rig := startHub(t)
	rig.publish(t, testMessage)
	sink := newSink()
	store := &fileStore{path: t.TempDir()}
	cfg := rig.config(t, sink, store, "native")
	inbound, err := New(cfg)
	if err == nil {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err = inbound.Run(ctx)
	}
	if err == nil || !strings.Contains(err.Error(), "native records") {
		t.Fatalf("unreadable records gave %v", err)
	}
	select {
	case got := <-sink.messages:
		t.Fatalf("session showed %#v with unreadable records", got.msg)
	default:
	}
	if rig.mail.Handled() != 0 {
		t.Fatal("hub had a receipt for a session with unreadable records")
	}
}

type delivered struct {
	msg    abi.Message
	settle func(abi.Evidence)
}

type fixtureSink struct{ messages chan delivered }

func newSink() *fixtureSink { return &fixtureSink{messages: make(chan delivered, 16)} }

func (s *fixtureSink) Deliver(ctx context.Context, msg abi.Message, settle func(abi.Evidence)) error {
	select {
	case s.messages <- delivered{msg, settle}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (*fixtureSink) Withdraw(string, string)                       {}
func (*fixtureSink) Sources(context.Context) ([]abi.Source, error) { return nil, nil }

func newStore(t *testing.T) *fileStore {
	return &fileStore{path: filepath.Join(t.TempDir(), "records.jsonl")}
}

type fileStore struct {
	path string
	mu   sync.Mutex
}

func (s *fileStore) Load(ctx context.Context) ([]abi.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var records []abi.Record
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		var record abi.Record
		if err := json.Unmarshal(lines.Bytes(), &record); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, errors.Join(lines.Err(), ctx.Err())
}

func (s *fileStore) Append(ctx context.Context, record abi.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(f).Encode(record), f.Sync(), f.Close())
}

func (*fileStore) FlushState(context.Context) error { return nil }

type tradeRequest struct{ paths, replaces string }

type hub struct {
	urls           []string
	context        string
	admin          *nats.Conn
	mail           *mailtest.Service
	beats          chan native.HeartbeatRequest
	trades         chan tradeRequest
	dropReceipts   atomic.Bool
	missedReceipts atomic.Int64
	ends           atomic.Int64
}

func startHub(t *testing.T) *hub {
	t.Helper()
	var authority native.TokenAnswer
	if err := json.Unmarshal([]byte(testAuthority), &authority); err != nil {
		t.Fatal(err)
	}
	contextID, err := authority.ContextID(testSession)
	if err != nil {
		t.Fatal(err)
	}
	keys := testnats.NewCalloutKeys(t)
	seed, pub := testnats.User(t)
	cluster := testnats.StartClusterWithCallout(t, 3, keys, testnats.StaticUser{NKey: pub, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, cluster.URL(), seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	r := &hub{urls: cluster.URLs(), context: contextID, admin: admin, mail: mailtest.New(t, testSession), beats: make(chan native.HeartbeatRequest, 16), trades: make(chan tradeRequest, 16)}
	grant, err := natsgrant.NativeSession(testSession, contextID)
	if err != nil {
		t.Fatal(err)
	}
	callout(t, cluster.URL(), keys, func(claims *jwt.AuthorizationRequestClaims) (natsgrant.Permissions, error) {
		if !strings.HasPrefix(claims.ConnectOptions.Token, testAccess) {
			return natsgrant.Permissions{}, errors.New("native connection did not present the broker token")
		}
		return grant, nil
	})
	if _, err := admin.Subscribe(native.CatchupPrefix+">", func(msg *nats.Msg) { r.reply(t, msg) }); err != nil {
		t.Fatal(err)
	}
	if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return r
}

func callout(t *testing.T, url string, keys testnats.CalloutKeys, admit func(*jwt.AuthorizationRequestClaims) (natsgrant.Permissions, error)) {
	t.Helper()
	issuer, err := nkeys.FromSeed([]byte(keys.IssuerSeed))
	if err != nil {
		t.Fatal(err)
	}
	curve, err := nkeys.FromCurveSeed([]byte(keys.XKeySeed))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := testnats.ConnectSeed(t, url, keys.ServiceSeed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	reply := func(m *nats.Msg) error {
		opened, err := curve.Open(m.Data, m.Header.Get("Nats-Server-Xkey"))
		if err != nil {
			return err
		}
		claims, err := jwt.DecodeAuthorizationRequestClaims(string(opened))
		if err != nil {
			return err
		}
		grant, err := admit(claims)
		if err != nil {
			return err
		}
		user := jwt.NewUserClaims(claims.UserNkey)
		user.Audience, user.Name, user.Expires = "$G", claims.ConnectOptions.Name, time.Now().Add(natsgrant.MailLoginLife).Unix()
		user.Pub.Allow, user.Pub.Deny, user.Sub.Allow = grant.Publish, grant.PublishDeny, grant.Subscribe
		response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
		response.Audience = claims.Server.ID
		if response.Jwt, err = user.Encode(issuer); err != nil {
			return err
		}
		token, err := response.Encode(issuer)
		if err != nil {
			return err
		}
		sealed, err := curve.Seal([]byte(token), claims.Server.XKey)
		if err != nil {
			return err
		}
		return m.Respond(sealed)
	}
	if _, err := conn.Subscribe("$SYS.REQ.USER.AUTH", func(m *nats.Msg) {
		if err := reply(m); err != nil {
			t.Errorf("admit a login: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func (h *hub) reply(t *testing.T, msg *nats.Msg) {
	if h.dropReceipts.Load() && strings.HasPrefix(msg.Subject, native.CatchupPrefix+native.SessionCallVerbReceipt+".") {
		h.missedReceipts.Add(1)
		return
	}
	raw, known := h.mail.Answers(msg.Subject, msg.Header, msg.Data)
	var id struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(msg.Data, &id); err != nil {
		t.Error(err)
		return
	}
	if !known {
		beat, err := native.DecodeHeartbeatRequest(msg.Data, testSession)
		if err != nil {
			t.Error(err)
			return
		}
		answer := native.HeartbeatAnswer{RequestID: beat.RequestID, Presence: native.HeartbeatPresenceStands, Mail: h.mail.Mail()}
		if beat.End != "" {
			h.ends.Add(1)
			answer.Presence, answer.Mail = native.HeartbeatPresenceEnded, nil
		} else {
			select {
			case h.beats <- beat:
			default:
			}
		}
		raw, err = native.EncodeHeartbeatAnswer(answer)
		if err != nil {
			t.Error(err)
			return
		}
	}
	prefix, err := native.SessionReplyPrefix(testSession, h.context)
	if err == nil {
		err = h.admin.Publish(prefix+"."+native.CatchupReplyToken+"."+id.RequestID, raw)
	}
	if err != nil {
		t.Error(err)
	}
}

func (h *hub) publish(t *testing.T, body string) {
	t.Helper()
	header, data := h.mail.Stores(body, h.context)
	subject, err := native.SessionLiveSubject(testSession, h.context)
	if err == nil {
		err = h.admin.PublishMsg(&nats.Msg{Subject: subject, Header: header, Data: data})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (h *hub) config(t *testing.T, sink abi.Sink, store abi.Store, path string, replaces ...string) transport.Config {
	return h.configOnPath(t, sink, store, func() string { return path }, replaces...)
}

func (h *hub) configOnPath(t *testing.T, sink abi.Sink, store abi.Store, path func() string, replaces ...string) transport.Config {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.PostForm.Get("session") != testSession || r.Header.Get("DPoP") == "" {
			http.Error(w, "bad sign-in", http.StatusBadRequest)
			return
		}
		select {
		case h.trades <- tradeRequest{r.PostForm.Get("envoy_paths"), r.PostForm.Get("envoy_replaces")}:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":%q,"token_type":"DPoP","expires_in":3600,"envoy_path":%q,"authority":%s}`, testAccess, path(), testAuthority)
	}))
	t.Cleanup(server.Close)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.Config{
		Session: testSession, Build: "fixture-build", Settings: envoysettings.Settings{NativeNatsURLs: h.urls},
		Sink: sink, Store: store, Registration: abi.Registration{SessionID: testSession, Title: "Native fixture"},
		Credential: &cipherclient.Config{BrokerURL: cipheraddr.New(server.URL), Key: key, Subject: fixtureIdentity{}, NoLauncherCredential: true, HTTP: server.Client()},
		Native: transport.NativeCapabilities{DurableRecords: true, ConfirmsDurableWrites: true, RemovalRequestsAndReports: true,
			LibraryAdmitsAgents: true, LibrarySessionMailR7ToR11: true, LibraryRoleMail: true, TakesBackQueued: true},
		Replaces: replaces,
	}
	var registry transport.Registry
	registry.Register(transport.Native, New)
	cfg.Broker, err = registry.SessionBroker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

type fixtureIdentity struct{}

func (fixtureIdentity) Token(context.Context) (string, string, error) {
	return "fixture-projected-token", "urn:ietf:params:oauth:token-type:id_token", nil
}
func (fixtureIdentity) Describe() string { return "fixture identity" }

func (h *hub) run(t *testing.T, sink abi.Sink, store abi.Store, path string, replaces ...string) (abi.Inbound, func()) {
	t.Helper()
	return startFixture(t, h.config(t, sink, store, path, replaces...))
}

func startFixture(t *testing.T, cfg transport.Config) (abi.Inbound, func()) {
	t.Helper()
	inbound, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inbound.Run(ctx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := take(t, done); err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	return inbound, stop
}

func take[T any](t *testing.T, values <-chan T) T {
	t.Helper()
	select {
	case v := <-values:
		return v
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for the native host")
	}
	var zero T
	return zero
}

func await(t *testing.T, name string, condition func() bool) {
	t.Helper()
	deadline := time.After(8 * time.Second)
	for !condition() {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for %s", name)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
