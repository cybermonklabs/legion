//go:build unix && testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// reachStand is the auth service with fan-out, the read service and the role service's endpoint on servers of three.
// The log is on today's servers. The mail of sessions is there too, or on the new servers.
type reachStand struct {
	*setsStand
	todays, sessions []string
	// transports are the addresses at which a session meets the servers that hold its mail.
	transports map[string]string
	// makers are logins with every right, one in each account that holds a store or the role service. Today's
	// servers have one account, which has no name here.
	makers  map[string]*nats.Conn
	records string
	passes  chan native.RolePassRequest
}

func newReachStand(t *testing.T, onNewServers bool) *reachStand {
	t.Helper()
	at(t, `newReachStand: s := newReachServers(t, cmdtest.Command{Name: "broker"}, onN`)
	t.Cleanup(func() { at(t, `CLEAN after newReachStand: s := newReachServers(t, cmdtest.Command{Name: "broker"}, onN`) })
	s := newReachServers(t, cmdtest.Command{Name: "broker"}, onNewServers)
	at(t, `newReachStand: s.makesReachStores(t)`)
	t.Cleanup(func() { at(t, `CLEAN after newReachStand: s.makesReachStores(t)`) })
	s.makesReachStores(t)
	at(t, `newReachStand: s.letsIn(t, startsOnNative)`)
	t.Cleanup(func() { at(t, `CLEAN after newReachStand: s.letsIn(t, startsOnNative)`) })
	s.letsIn(t, startsOnNative)
	at(t, `newReachStand: s.startsPrograms(t)`)
	t.Cleanup(func() { at(t, `CLEAN after newReachStand: s.startsPrograms(t)`) })
	s.startsPrograms(t)
	at(t, `newReachStand: return s`)
	return s
}

// newReachServers starts the servers, and no program yet. Login is the build of the auth service.
func newReachServers(t *testing.T, login cmdtest.Command, onNewServers bool) *reachStand {
	t.Helper()
	at(t, `newReachServers: keys := testnats.NewCalloutKeys(t)`)
	t.Cleanup(func() { at(t, `CLEAN after newReachServers: keys := testnats.NewCalloutKeys(t)`) })
	keys := testnats.NewCalloutKeys(t)
	at(t, `newReachServers: seed, key := testnats.User(t)`)
	t.Cleanup(func() { at(t, `CLEAN after newReachServers: seed, key := testnats.User(t)`) })
	seed, key := testnats.User(t)
	at(t, `newReachServers: binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "hub`)
	t.Cleanup(func() { at(t, `CLEAN after newReachServers: binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "hub`) })
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "hubprocess", Target: "../../internal/testnats/cmd/hubprocess"})
	at(t, `newReachServers: hubs := testnats.StartCalloutHubProcesses(t, binary, keys, f`)
	t.Cleanup(func() { at(t, `CLEAN after newReachServers: hubs := testnats.StartCalloutHubProcesses(t, binary, keys, f`) })
	hubs := testnats.StartCalloutHubProcesses(t, binary, keys, func(_, address string) string { return address },
		testnats.StaticUser{NKey: key, Publish: []string{">"}, Subscribe: []string{">"}})
	at(t, `newReachServers: s := &reachStand{`)
	t.Cleanup(func() { at(t, `CLEAN after newReachServers: s := &reachStand{`) })
	s := &reachStand{
		setsStand: &setsStand{pathStand: newPathStandAt(t, storetest.URL(t), login, keys, hubs[0].URL()), makerSeed: seed},
		makers:    map[string]*nats.Conn{}, passes: make(chan native.RolePassRequest, 8),
		transports: map[string]string{"TCP": hubs[0].URL(), "WebSocket": hubs[0].WebSocketURL()},
	}
	at(t, `newReachServers: for _, hub := range hubs {`)
	t.Cleanup(func() { at(t, `CLEAN after newReachServers: for _, hub := range hubs {`) })
	for _, hub := range hubs {
		s.todays = append(s.todays, hub.URL())
	}
	at(t, `newReachServers: s.sessions = s.todays`)
	t.Cleanup(func() { at(t, `CLEAN after newReachServers: s.sessions = s.todays`) })
	s.sessions = s.todays
	at(t, `newReachServers: s.signsInMaker(t, "", hubs[0].URL(), seed)`)
	t.Cleanup(func() { at(t, `CLEAN after newReachServers: s.signsInMaker(t, "", hubs[0].URL(), seed)`) })
	s.signsInMaker(t, "", hubs[0].URL(), seed)
	at(t, `newReachServers: if onNewServers {`)
	t.Cleanup(func() { at(t, `CLEAN after newReachServers: if onNewServers {`) })
	if onNewServers {
		s.startsNewServers(t, keys)
	}
	at(t, `newReachServers: s.env = slices.DeleteFunc(s.env, func(line string) bool { re`)
	t.Cleanup(func() { at(t, `CLEAN after newReachServers: s.env = slices.DeleteFunc(s.env, func(line string) bool { re`) })
	s.env = slices.DeleteFunc(s.env, func(line string) bool { return strings.HasPrefix(line, "BROKER_TEST_GIVE_UP=") })
	at(t, `newReachServers: s.env = append(s.env, "BROKER_NATS_SERVICES="+everyProgram()`)
	t.Cleanup(func() { at(t, `CLEAN after newReachServers: s.env = append(s.env, "BROKER_NATS_SERVICES="+everyProgram()`) })
	s.env = append(s.env, "BROKER_NATS_SERVICES="+everyProgram(), config.NATSWakeReadersVariable+"="+natsgrant.SessionWatchDurable)
	at(t, `newReachServers: return s`)
	return s
}

// letsIn starts the auth service, one process for each path that it gives a new session.
func (s *reachStand) letsIn(t *testing.T, newSessions ...string) {
	t.Helper()
	at(t, `letsIn: var processes [][]string`)
	var processes [][]string
	at(t, `letsIn: for _, starts := range newSessions {`)
	for _, starts := range newSessions {
		settings := []string{offersNative, starts}
		if s.native != nil {
			settings = append(settings, "BROKER_NATIVE_NATS_URLS="+strings.Join(s.sessions, ","), todayLetsInLegacy)
		}
		processes = append(processes, settings)
	}
	at(t, `letsIn: s.start(t, processes...)`)
	s.start(t, processes...)
}

// tokenOf is a file with the platform token of the programs of one kind.
func (s *reachStand) tokenOf(t *testing.T, kind config.NATSServiceKind) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(s.platformToken(t, programAccount(kind))), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func (s *reachStand) signsInMaker(t *testing.T, account, url, seed string) {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, url, seed)
	if err != nil {
		t.Fatalf("sign in the maker of %q: %v", account, err)
	}
	t.Cleanup(conn.Close)
	testnats.AwaitJetStream(t, conn)
	s.makers[account] = conn
}

func (s *reachStand) startsNewServers(t *testing.T, keys testnats.CalloutKeys) {
	t.Helper()
	at(t, `startsNewServers: hubs := newNativeCluster(t, keys)`)
	hubs := newNativeCluster(t, keys)
	at(t, `startsNewServers: seeds, users := map[string]string{}, map[string]string{}`)
	seeds, users := map[string]string{}, map[string]string{}
	at(t, `startsNewServers: for _, account := range []string{"MAILBOXES", "STORE", "CLIE`)
	for _, account := range []string{"MAILBOXES", "STORE", "CLIENTS"} {
		seeds[account], users[account] = testnats.User(t)
	}
	at(t, `startsNewServers: s.sessions = nil`)
	s.sessions = nil
	at(t, `startsNewServers: for _, hub := range hubs {`)
	for _, hub := range hubs {
		webSocket := reservedAddress(t)
		hub.cluster += fmt.Sprintf("websocket { listen: %q, no_tls: true }\n", webSocket)
		if s.native == nil {
			s.native, s.transports = hub, map[string]string{"TCP": hub.url(), "WebSocket": "ws://" + webSocket}
		}
		hub.startOn(t, withUsers(t, hub.file, users))
		s.sessions = append(s.sessions, hub.url())
	}
	at(t, `startsNewServers: for account, seed := range seeds {`)
	for account, seed := range seeds {
		s.signsInMaker(t, account, s.native.url(), seed)
	}
}

// maker is the login of the account that holds the stream.
func (s *reachStand) maker(stream string) *nats.Conn {
	for _, store := range nativeStores() {
		if conn := s.makers[store.account]; conn != nil && store.stream == stream {
			return conn
		}
	}
	return s.makers[""]
}

func jetStreamOf(t *testing.T, conn *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return js
}

func (s *reachStand) makesReachStores(t *testing.T) {
	t.Helper()
	made := []nats.StreamConfig{fanouttest.MailboxStream(64<<20, id.New()), fanouttest.FanoutBucket(id.New())}
	wanted := []string{topology.SessionRecordsBucket, topology.PrivateProjectsBucket, topology.PresenceBucket, topology.FanoutLivenessBucket, native.TransfersBucket}
	transfers := topology.Store{Bucket: &nats.KeyValueConfig{Bucket: native.TransfersBucket, History: 1, Storage: nats.FileStorage}}
	for _, store := range append(topology.Declared(), transfers) {
		if !slices.Contains(wanted, strings.TrimPrefix(store.Name(), "KV_")) {
			continue
		}
		declared := store.Config()
		declared.Replicas, declared.Metadata = 3, maps.Clone(declared.Metadata)
		if declared.Metadata == nil {
			declared.Metadata = map[string]string{}
		}
		declared.Metadata[bus.StreamIDMetadataKey] = id.New()
		if store.Name() == "KV_"+topology.SessionRecordsBucket {
			s.records = declared.Metadata[bus.StreamIDMetadataKey]
		}
		made = append(made, declared)
	}
	for _, stream := range made {
		stream.MaxBytes = -1
		if _, err := jetStreamOf(t, s.maker(stream.Name)).StreamInfo(stream.Name); errors.Is(err, nats.ErrStreamNotFound) {
			testnats.CreateStreamOn(t, s.maker(stream.Name), stream)
		} else if err != nil {
			t.Fatalf("read the stream %s: %v", stream.Name, err)
		}
	}

	log, err := bus.ConnectOwningStream(s.todays, bus.WithReplicas(3), bus.WithCredential(testnats.SeedOption(t, s.makerSeed), nil))
	if err != nil {
		t.Fatalf("make the log as the listener does: %v", err)
	}
	log.Close()
	ctx, todays := testwait.Context(t), jetStreamOf(t, s.makers[""])
	info, err := todays.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	logged := fanouttest.LogStream(info.Config)
	testnats.UpdateStream(t, todays, logged)
	for _, reader := range topology.FanoutReaders() {
		if _, err := jetStreamOf(t, s.maker(reader.Stream)).AddConsumer(reader.Stream, &reader.Consumer.Config, nats.Context(ctx)); err != nil {
			t.Fatalf("make the reader %s: %v", reader.Consumer.Config.Durable, err)
		}
	}
	now := time.Now()
	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now.Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	s.puts(t, native.PresenceBucket, native.ReadServiceKey, record)
	s.puts(t, topology.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, []byte(now.UTC().Format(time.RFC3339)))
}

func (s *reachStand) puts(t *testing.T, bucket, key string, value []byte) {
	t.Helper()
	if _, err := kvpublish.Update(testwait.Context(t), s.maker("KV_"+bucket), "$KV."+bucket+"."+key, value, 0); err != nil {
		t.Fatalf("put %s in %s: %v", key, bucket, err)
	}
}

type mailProgram interface {
	Run(context.Context) error
	Handler() http.Handler
}

func (s *reachStand) startsPrograms(t *testing.T) {
	t.Helper()
	at(t, `startsPrograms: logs := &logtest.Buffer{}`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: logs := &logtest.Buffer{}`) })
	logs := &logtest.Buffer{}
	at(t, `startsPrograms: logger := slog.New(slog.NewJSONHandler(logs, nil))`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: logger := slog.New(slog.NewJSONHandler(logs, nil))`) })
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	at(t, `startsPrograms: t.Cleanup(func() {`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: t.Cleanup(func() {`) })
	t.Cleanup(func() {
		if said := logs.String(); t.Failed() {
			t.Logf("the programs said at last:\n%s", said[max(0, len(said)-20_000):])
		}
	})
	at(t, `startsPrograms: values := service.Values{LogURLs: s.todays, TokenFile: s.tok`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: values := service.Values{LogURLs: s.todays, TokenFile: s.tok`) })
	values := service.Values{LogURLs: s.todays, TokenFile: s.tokenOf(t, config.NATSFanout), QuietCopies: 1}
	at(t, `startsPrograms: reads := catchup.Values{NATSURLs: s.todays, TokenFile: s.tok`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: reads := catchup.Values{NATSURLs: s.todays, TokenFile: s.tok`) })
	reads := catchup.Values{NATSURLs: s.todays, TokenFile: s.tokenOf(t, config.NATSCatchupStore)}
	at(t, `startsPrograms: if s.native != nil {`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: if s.native != nil {`) })
	if s.native != nil {
		values.NativeURLs, reads.NativeNATSURLs = s.sessions, s.sessions
	}
	at(t, `startsPrograms: fanout := service.New(values, logger, clock.Real(), service.`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: fanout := service.New(values, logger, clock.Real(), service.`) })
	fanout := service.New(values, logger, clock.Real(), service.Copying(values))
	at(t, `startsPrograms: fanout.Hook(service.Hooks{})`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: fanout.Hook(service.Hooks{})`) })
	fanout.Hook(service.Hooks{})
	at(t, `startsPrograms: runs(t, "fan-out", fanout)`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: runs(t, "fan-out", fanout)`) })
	runs(t, "fan-out", fanout)
	at(t, `startsPrograms: s.comparesLists(t)`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: s.comparesLists(t)`) })
	s.comparesLists(t)
	at(t, `startsPrograms: runs(t, "the read service", catchup.New(reads, logger, clock`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: runs(t, "the read service", catchup.New(reads, logger, clock`) })
	runs(t, "the read service", catchup.New(reads, logger, clock.Real()))
	at(t, `startsPrograms: s.servesRoles(t, logger)`)
	t.Cleanup(func() { at(t, `CLEAN after startsPrograms: s.servesRoles(t, logger)`) })
	s.servesRoles(t, logger)
}

// servesRoles has the role service's endpoint take the messages to a role. A stand-in takes the listener's part. The
// endpoint's connection asks for its own login first, as the role service does: the endpoint ends at once only where the
// connection made a request before it.
func (s *reachStand) servesRoles(t *testing.T, logger *slog.Logger) {
	t.Helper()
	at(t, `servesRoles: roles := s.requireIn(t, s.sessions[0], program{kind: config.`)
	t.Cleanup(func() { at(t, `CLEAN after servesRoles: roles := s.requireIn(t, s.sessions[0], program{kind: config.`) })
	roles := s.requireIn(t, s.sessions[0], program{kind: config.NATSRoleService, user: natscred.RoleServiceUser, inbox: natsgrant.RoleServiceInbox})
	at(t, `servesRoles: if _, err := roles.RequestWithContext(testwait.Context(t), n`)
	t.Cleanup(func() { at(t, `CLEAN after servesRoles: if _, err := roles.RequestWithContext(testwait.Context(t), n`) })
	if _, err := roles.RequestWithContext(testwait.Context(t), natsgrant.LoginSubject, nil); err != nil {
		t.Fatal(err)
	}
	at(t, `servesRoles: sends := server.NewSends(metrics.New())`)
	t.Cleanup(func() { at(t, `CLEAN after servesRoles: sends := server.NewSends(metrics.New())`) })
	sends := server.NewSends(metrics.New())
	at(t, `servesRoles: endpoint, err := server.Serve(roles, server.NewPass(roles, l`)
	t.Cleanup(func() { at(t, `CLEAN after servesRoles: endpoint, err := server.Serve(roles, server.NewPass(roles, l`) })
	endpoint, err := server.Serve(roles, server.NewPass(roles, logger, sends), nil, sends, logger)
	at(t, `servesRoles: if err != nil {`)
	t.Cleanup(func() { at(t, `CLEAN after servesRoles: if err != nil {`) })
	if err != nil {
		t.Fatal(err)
	}
	at(t, `servesRoles: t.Cleanup(func() {`)
	t.Cleanup(func() { at(t, `CLEAN after servesRoles: t.Cleanup(func() {`) })
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), testwait.CleanupShare())
		defer cancel()
		_ = endpoint.Stop(ctx)
	})
	at(t, `servesRoles: s.takesPasses(t)`)
	t.Cleanup(func() { at(t, `CLEAN after servesRoles: s.takesPasses(t)`) })
	s.takesPasses(t)
	at(t, `servesRoles: flushAll(t, roles)`)
	t.Cleanup(func() { at(t, `CLEAN after servesRoles: flushAll(t, roles)`) })
	flushAll(t, roles)
}

// takesPasses answers the role service as the listener does, and keeps what the role service says of each sender.
func (s *reachStand) takesPasses(t *testing.T) {
	t.Helper()
	listener := s.makers[""]
	if s.native != nil {
		listener = s.makers["CLIENTS"]
	}
	if _, err := listener.QueueSubscribe(native.RolePassSubject, native.RolePassQueue, func(message *nats.Msg) {
		pass, err := native.DecodeRolePassRequest(message.Data)
		if err != nil {
			t.Errorf("read what the role service hands over: %v", err)
			return
		}
		s.passes <- pass
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(pass.Envelope, &envelope); err != nil {
			t.Errorf("read the envelope that the role service hands over: %v", err)
			return
		}
		body, err := json.Marshal(listenerwire.PublishResponse{Envelope: envelope, Holder: "ses_holder", HolderState: "live"})
		if err != nil {
			t.Error(err)
			return
		}
		answer, err := native.EncodeRolePassAnswer(native.RolePassAnswer{Status: http.StatusOK, Body: body})
		if err != nil {
			t.Error(err)
			return
		}
		if err := message.Respond(answer); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	flushAll(t, listener)
}

func runs(t *testing.T, name string, p mailProgram) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ended, over := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(over)
		ended <- p.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, name+" to stop", over)
	})
	testwait.Until(t, name+" to be ready", func() (string, bool) {
		select {
		case err := <-ended:
			t.Fatalf("%s has stopped: %v", name, err)
		default:
		}
		answer := httptest.NewRecorder()
		p.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return answer.Body.String(), answer.Code == http.StatusOK
	})
}

// comparesLists says that the lists in the log were compared with the records of the sessions, as the read service
// does once for each log.
func (s *reachStand) comparesLists(t *testing.T) {
	t.Helper()
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	if err != nil {
		t.Fatal(err)
	}
	marks := jetStreamOf(t, s.maker("KV_"+native.FanoutBucket))
	stored := testwait.Until(t, "fan-out to name the log", func() (*nats.RawStreamMsg, bool) {
		stored, err := marks.GetLastMsg("KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key, nats.Context(testwait.Context(t)))
		return stored, err == nil
	})
	loss, err := native.DecodeFanoutLoss(stored.Data)
	if err != nil {
		t.Fatal(err)
	}
	done, err := stores.EncodeCompared(stores.Compared{LogID: look.Identity{Stream: loss.StreamID, Loss: loss.Value}.String(), RecordsID: s.records})
	if err != nil {
		t.Fatal(err)
	}
	duty, err := stores.EncodeDuty(stores.Duty{Holder: strings.Repeat("a", 32), Since: 1, DoneFor: done, FirstSeen: done})
	if err != nil {
		t.Fatal(err)
	}
	s.puts(t, topology.SessionRecordsBucket, "duty."+stores.DutyLists, duty)
}

// reachSession is a session whose program is the client library that the agents' programs use. It also has a plain
// connection with the same token, and so with the same rights.
type reachSession struct {
	pathSession
	authority native.TokenAnswer
	rights    nativeclient.Rights
	library   *nativeclient.Session
	conn      *nats.Conn
	contextID string
	// instance is the client's own name among the clients of its session.
	instance string
	confirms bool
	mail     chan nativeclient.SessionMessage
	topics   chan []string
}

func (p *reachSession) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	if item.Mail != nil && item.Mail.Message != nil {
		p.mail <- *item.Mail.Message
	}
	if p.confirms {
		answer(nativeclient.Handled)
	}
	return nil
}

func (p *reachSession) Tell(nativeclient.Word) {}

func (p *reachSession) Save(_ context.Context, news nativeclient.SessionNews, stored func(error)) {
	if news.List != nil {
		p.topics <- news.List.Topics
	}
	stored(nil)
}

func (p *reachSession) WholeList(_ context.Context, answer func([]nativeclient.TopicChange, bool, error)) {
	answer(nil, false, nil)
}

func (s *reachStand) joins(t *testing.T, name, address string, confirms bool) *reachSession {
	t.Helper()
	return s.joinsAs(t, s.session(t, name), s.brokers[0], address, confirms)
}

func (s *reachStand) joinsAs(t *testing.T, as pathSession, broker *brokerProcess, address string, confirms bool) *reachSession {
	t.Helper()
	at(t, `joinsAs: name := as.name`)
	name := as.name
	at(t, `joinsAs: p := &reachSession{`)
	p := &reachSession{
		pathSession: as, confirms: confirms, instance: id.New(),
		mail: make(chan nativeclient.SessionMessage, 16), topics: make(chan []string, 16),
	}
	at(t, `joinsAs: login := p.client(t, broker)`)
	login := p.client(t, broker)
	at(t, `joinsAs: token, err := login.Token(testwait.Context(t))`)
	token, err := login.Token(testwait.Context(t))
	at(t, `joinsAs: if err != nil {`)
	if err != nil {
		t.Fatalf("sign in %s: %v", name, err)
	}
	at(t, `joinsAs: if token.Path != "native" || token.PathProblem != "" {`)
	if token.Path != "native" || token.PathProblem != "" {
		t.Fatalf("the token of %s names the path %q and the problem %q, want native and none", name, token.Path, token.PathProblem)
	}
	at(t, `joinsAs: if p.authority, err = token.Authority(); err != nil {`)
	if p.authority, err = token.Authority(); err != nil {
		t.Fatal(err)
	}
	at(t, `joinsAs: if p.contextID, err = p.authority.ContextID(name); err != ni`)
	if p.contextID, err = p.authority.ContextID(name); err != nil {
		t.Fatal(err)
	}
	at(t, `joinsAs: option, _ := natscred.Session(login)`)
	option, _ := natscred.Session(login)
	at(t, `joinsAs: if p.rights, err = nativeclient.NewRights(name, p.authority,`)
	if p.rights, err = nativeclient.NewRights(name, p.authority, option); err != nil {
		t.Fatal(err)
	}
	at(t, `joinsAs: p.rights.NATS = append(p.rights.NATS, nats.IgnoreDiscoveredS`)
	p.rights.NATS = append(p.rights.NATS, nats.IgnoreDiscoveredServers())
	at(t, `joinsAs: if token.PathPlace != nil {`)
	if token.PathPlace != nil {
		p.rights.PathChange = new(uint64(*token.PathPlace))
	}
	at(t, `joinsAs: presence := native.Presence{Plugin: "example", PluginVersion`)
	presence := native.Presence{Plugin: "example", PluginVersion: "1", MachineID: "example", Host: "example", Dir: "/", Title: name}
	at(t, `joinsAs: p.library, err = nativeclient.Start(nativeclient.Config{`)
	p.library, err = nativeclient.Start(nativeclient.Config{
		Session: name, ClientInstanceID: p.instance, Host: p, Rights: p.rights, Presence: func() native.Presence { return presence },
		Dial: nativeclient.NATS(nativeclient.NATSConfig{Servers: []string{address}, Session: name, Name: name}),
		Mail: &nativeclient.SessionMail{ListConfirmedAt: time.Now(), IsNew: token.PathPlace == nil || *token.PathPlace == 0},
	})
	at(t, `joinsAs: if err != nil {`)
	if err != nil {
		t.Fatal(err)
	}
	at(t, `joinsAs: t.Cleanup(p.library.Close)`)
	t.Cleanup(p.library.Close)
	at(t, `joinsAs: testwait.Receive(t, name+" to have a list of topics", p.topi`)
	testwait.Receive(t, name+" to have a list of topics", p.topics)
	at(t, `joinsAs: p.conn = p.letIn(t, func() (*nats.Conn, error) { return p.si`)
	p.conn = p.letIn(t, func() (*nats.Conn, error) { return p.signInAt(address, token.AccessToken) })
	at(t, `joinsAs: return p`)
	return p
}

func (p *reachSession) follows(t *testing.T, topic string) {
	t.Helper()
	p.library.Change(nativeclient.TopicChange{ID: id.New(), Topic: topic})
	for !slices.Contains(testwait.Receive(t, p.name+" to follow "+topic, p.topics), topic) {
	}
}

// publishes stores a message in the log, as the listener does, and answers its name.
func (s *reachStand) publishes(t *testing.T, topic string) string {
	t.Helper()
	name := id.New()
	body, err := json.Marshal(listenerwire.Envelope{
		EventID: name, Source: "agent", SourceEventID: name, Topic: topic, DedupeKey: name, IssuedAt: time.Now().UnixMilli(), PayloadSummary: name, TraceID: name,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jetStreamOf(t, s.makers[""]).Publish(topic, body, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("publish on %s: %v", topic, err)
	}
	return name
}

func (p *reachSession) requireGets(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if got := testwait.Receive(t, p.name+" to get "+name, p.mail); got.Envelope.EventID != name || got.Mail.Session != p.name {
			t.Fatalf("%s gets %s from the mailbox of %s, want %s from its own", p.name, got.Envelope.EventID, got.Mail.Session, name)
		}
	}
}

// asks sends one request of the session's own, with the rights that it has, and answers what comes back. The read
// service names its answer by the request's ID, and the role service takes the reply that the request names.
func (p *reachSession) asks(t *testing.T, subject, replies, requestID string, body []byte) []byte {
	t.Helper()
	answers, err := p.conn.SubscribeSync(replies + "." + requestID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answers.Unsubscribe() }()
	if err := p.conn.PublishMsg(&nats.Msg{Subject: subject, Reply: answers.Subject, Data: body, Header: nats.Header{native.RoleAuthorityHeader: {p.rights.Authority}}}); err != nil {
		t.Fatal(err)
	}
	flushAll(t, p.conn)
	if refused := p.conn.LastError(); refused != nil {
		t.Fatalf("the servers refuse what %s asks on %s: %v", p.name, subject, refused)
	}
	answer, err := answers.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("no answer to %s on %s: %v", p.name, subject, err)
	}
	return answer.Data
}

// asksReadService sends body as the session's call of one verb to the read service.
func (p *reachSession) asksReadService(t *testing.T, verb, requestID string, body []byte) []byte {
	t.Helper()
	subject, err := native.SessionServiceSubject(verb, p.name, p.contextID)
	if err != nil {
		t.Fatal(err)
	}
	replies, err := native.SessionServiceReplyPrefix(p.name, p.contextID)
	if err != nil {
		t.Fatal(err)
	}
	return p.asks(t, subject, replies, requestID, body)
}

var began = time.Now()

func at(t *testing.T, what string) {
	t.Helper()
	t.Logf("AT %6.2f %s", time.Since(began).Seconds(), what)
}
