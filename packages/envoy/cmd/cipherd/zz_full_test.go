//go:build unix

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

const (
	fullShared    = "notifications.dispatch.issue.DEMO.DEMO-1.>"
	fullMailEvery = 5 * time.Second
	fullSampled   = 500 * time.Millisecond
)

type fullMail struct {
	n     int
	topic string
	seq   uint64
	at    time.Time
}

type fullGot struct {
	n   int
	seq uint64
	at  time.Time
}

type fullEvent struct {
	at   time.Time
	seq  uint64
	what string
}

type fullSample struct {
	at           time.Time
	last, lowest uint64
}

type fullPhase struct {
	name string
	from time.Time
}

type full struct {
	*batch
	urls         []string
	serviceToken string
	states       *state.State
	count        atomic.Int64
	isCompared   bool
	stopFanout   func()
	said         map[string]*logtest.Buffer
	asks         map[string]http.Handler

	lock    sync.Mutex
	samples []fullSample
	phases  []fullPhase
}

type fullAgent struct {
	*jobAgent
	f        *full
	number   int
	podToken string
	dials    atomic.Uint64

	lock    sync.Mutex
	rights  nativeclient.Rights
	client  *nativeclient.Session
	login   *cipherclient.Client
	keeper  natscred.Keeper
	mail    nativeclient.SessionMail
	follows []string
	sent    []fullMail
	got     []fullGot
	words   map[string]int
	gaps    map[string]int
	line    []fullEvent
	log     logtest.Buffer

	elsewhere map[uint64]string
	subagents map[string]int
	started   time.Time
	stops     func()
	waits     chan struct{}
	conn      nativeclient.Connection
	lose      func(error)
	offline   atomic.Bool
	keepsOpen bool
	open      []func()
}

type fullProgram interface {
	Run(context.Context) error
	Handler() http.Handler
}

const fullOldMail = 2 << 30

func newFull(t *testing.T, build cmdtest.Command, loginConnections int, member string, oldMail int) *full {
	t.Helper()
	f := &full{batch: newJobBatchFor(t, build, loginConnections, member)}
	f.batch.alsoFollows = []string{fullShared}
	f.urls = strings.Split(f.hub, ",")
	f.serviceToken = filepath.Join(t.TempDir(), "service-token")
	mint := func() {
		if err := os.WriteFile(f.serviceToken+".new", []byte(f.platformToken(t, jobMailAccount)), 0o600); err != nil {
			t.Error(err)
		}
		if err := os.Rename(f.serviceToken+".new", f.serviceToken); err != nil {
			t.Error(err)
		}
	}
	mint()
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	var renewing sync.WaitGroup
	f.every(&renewing, stop, 3*time.Minute, 3*time.Minute, func(int) { mint() })
	f.makesStores()
	f.stopFanout = f.startsFanout()
	if oldMail != 0 {
		f.makesTheReader()
	}
	f.startsReads("the read service", oldMail)
	return f
}

func (f *full) makesTheReader() {
	f.t.Helper()
	config := topology.CatchupOldMail().Config
	if _, err := f.js.AddConsumer(native.MailboxStream, &config); err != nil {
		f.t.Fatalf("make the consumer of old mail: %v", err)
	}
}

func (f *full) startsReads(name string, oldMail int) {
	f.t.Helper()
	f.starts(name, func(logger *slog.Logger) fullProgram {
		return catchup.New(catchup.Values{NATSURLs: f.urls, TokenFile: f.serviceToken, OldMailBytes: oldMail}, logger, clock.Real())
	})
}

func (f *full) makesStores() {
	t := f.t
	t.Helper()
	admin := f.moveStand.oldSide.admin
	info, err := f.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	config := info.Config
	hasLists := slices.ContainsFunc(config.Subjects, func(s string) bool { return strings.HasPrefix(s, native.SessionListPrefix) })
	if !hasLists {
		config = fanouttest.LogStream(config)
	}
	config.DenyDelete, config.DenyPurge = true, true
	if _, err := f.js.UpdateStream(&config); err != nil {
		t.Fatalf("set what fan-out needs of the log: %v", err)
	}
	t.Logf("the log had the subject of the lists already: %t; it is stored as %v with %d copies", hasLists, config.Storage, config.Replicas)
	rows := fanouttest.FanoutBucket(id.New())
	rows.MaxBytes = 64 << 20
	wanted := []nats.StreamConfig{fanouttest.MailboxStream(256<<20, id.New()), rows}
	for _, store := range topology.Declared() {
		switch store.Name() {
		case "KV_" + topology.SessionRecordsBucket, "KV_" + topology.PrivateProjectsBucket, "KV_" + topology.PresenceBucket, "KV_" + topology.FanoutLivenessBucket:
			config := store.Config()
			config.MaxBytes = 64 << 20
			wanted = append(wanted, config)
		}
	}
	if len(wanted) != 6 {
		t.Fatalf("the topology declares %d of the 6 stores", len(wanted))
	}
	for _, config := range wanted {
		if info, err := f.js.StreamInfo(config.Name); err == nil {
			t.Logf("the store %s is there already", config.Name)
			config = info.Config
		}
		config.Replicas, config.Metadata = 3, maps.Clone(config.Metadata)
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		if config.Metadata[bus.StreamIDMetadataKey] == "" {
			config.Metadata[bus.StreamIDMetadataKey] = id.New()
		}
		if _, err := f.js.AddStream(&config); err != nil {
			if _, err := f.js.UpdateStream(&config); err != nil {
				t.Fatalf("make the store %s: %v", config.Name, err)
			}
		}
	}
	for _, reader := range topology.FanoutReaders() {
		if _, err := f.js.AddConsumer(reader.Stream, &reader.Consumer.Config); err != nil {
			t.Fatalf("make fan-out's reader %s: %v", reader.Consumer.Config.Durable, err)
		}
	}
	now := time.Now()
	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now.Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	f.puts(native.PresenceBucket, native.ReadServiceKey, record)
	f.puts(topology.PrivateProjectsBucket, "SECRET", []byte("1 committed"))
	f.puts(topology.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, []byte(now.UTC().Format(time.RFC3339)))
	raw, err := bus.JetStreamOn(admin, nats.MaxWait(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(testwait.Context(t), admin, raw, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	f.states = state.New(kv)
}

func (f *full) puts(bucket, key string, value []byte) {
	f.t.Helper()
	if _, err := kvpublish.Update(testwait.Context(f.t), f.moveStand.oldSide.admin, "$KV."+bucket+"."+key, value, 0); err != nil {
		f.t.Fatalf("put %s in %s: %v", key, bucket, err)
	}
}

func (f *full) startsFanout() (stop func()) {
	f.t.Helper()
	values := service.Values{TokenFile: f.serviceToken, QuietCopies: 1}
	for _, address := range f.urls {
		values.LogURLs = append(values.LogURLs, f.asListed(address))
	}
	stop = f.starts("fan-out", func(logger *slog.Logger) fullProgram {
		return service.New(values, logger, clock.Real(), service.Copying(values))
	})
	if !f.isCompared {
		f.isCompared = true
		f.comparesTheLists()
	}
	return stop
}

func (f *full) comparesTheLists() {
	t := f.t
	t.Helper()
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	if err != nil {
		t.Fatal(err)
	}
	stored := testwait.Until(t, "fan-out to draw the identity of the log", func() (*nats.RawStreamMsg, bool) {
		stored, err := f.js.GetLastMsg("KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key)
		return stored, err == nil
	})
	loss, err := native.DecodeFanoutLoss(stored.Data)
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.js.StreamInfo("KV_" + topology.SessionRecordsBucket)
	if err != nil {
		t.Fatal(err)
	}
	done, err := stores.EncodeCompared(stores.Compared{LogID: look.Identity{Stream: loss.StreamID, Loss: loss.Value}.String(), RecordsID: info.Config.Metadata[bus.StreamIDMetadataKey]})
	if err != nil {
		t.Fatal(err)
	}
	duty, err := stores.EncodeDuty(stores.Duty{Holder: strings.Repeat("a", 32), Since: 1, DoneFor: done, FirstSeen: done})
	if err != nil {
		t.Fatal(err)
	}
	f.puts(topology.SessionRecordsBucket, "duty."+stores.DutyLists, duty)
}

func (f *full) starts(name string, of func(*slog.Logger) fullProgram) (stop func()) {
	t := f.t
	t.Helper()
	logs := &logtest.Buffer{}
	if f.said == nil {
		f.said = map[string]*logtest.Buffer{}
	}
	f.said[name] = logs
	p := of(slog.New(slog.NewJSONHandler(logs, nil)))
	if f.asks == nil {
		f.asks = map[string]http.Handler{}
	}
	f.asks[name] = p.Handler()
	ctx, cancel := context.WithCancel(context.Background())
	ended, over := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(over)
		ended <- p.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, name+" to stop", over)
		said, words := logs.String(), map[string]int{}
		for line := range strings.Lines(said) {
			var read struct{ Level, Msg, Message, Error string }
			if json.Unmarshal([]byte(line), &read) == nil && read.Level != "INFO" {
				words[fmt.Sprintf("%s %s %.120s", read.Level, cmp.Or(read.Msg, read.Message), read.Error)]++
			}
		}
		t.Logf("RESULT what %s warned of: %s", name, batchCounts(words))
		if t.Failed() {
			t.Logf("%s said at last:\n%s", name, said[max(0, len(said)-12_000):])
		}
	})
	began := time.Now()
	last := ""
	for {
		select {
		case err := <-ended:
			t.Fatalf("%s has stopped: %v", name, err)
		default:
		}
		answer := httptest.NewRecorder()
		p.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if answer.Code == http.StatusOK {
			break
		}
		if last = answer.Body.String(); time.Since(began) > 2*time.Minute {
			t.Fatalf("%s is not ready after %s: %s", name, time.Since(began).Round(time.Second), last)
		}
		testwait.Pause(100 * time.Millisecond)
	}
	t.Logf("%s is ready after %s", name, time.Since(began).Round(time.Millisecond))
	return func() {
		cancel()
		testwait.Receive(t, name+" to stop", over)
	}
}

func (f *full) asListed(address string) string {
	t := f.t
	t.Helper()
	target, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	build := natsversion.CurrentHubRule().Patched[0]
	relay := func(client net.Conn) {
		defer client.Close()
		server, err := net.Dial("tcp", target.Host)
		if err != nil {
			return
		}
		defer server.Close()
		from := bufio.NewReader(server)
		first, err := from.ReadBytes('\n')
		info := map[string]any{}
		if err != nil || json.Unmarshal(bytes.TrimPrefix(first, []byte("INFO ")), &info) != nil {
			return
		}
		info["version"], info["git_commit"] = build.Version, build.GitCommit
		delete(info, "connect_urls")
		named, err := json.Marshal(info)
		if err != nil {
			return
		}
		if _, err := fmt.Fprintf(client, "INFO %s\r\n", named); err != nil {
			return
		}
		go func() {
			defer server.Close()
			_, _ = io.Copy(server, client)
		}()
		_, _ = io.Copy(client, from)
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go relay(client)
		}
	}()
	return "nats://" + listener.Addr().String()
}

func (f *full) enters(phase string) {
	f.inPhase(phase)
	f.lock.Lock()
	f.phases = append(f.phases, fullPhase{phase, time.Now()})
	f.lock.Unlock()
	f.t.Logf("PHASE %s at %s", phase, time.Now().UTC().Format(time.TimeOnly))
}

func (f *full) phaseAt(at time.Time) string {
	name := ""
	for _, p := range f.phases {
		if !p.from.After(at) {
			name = p.name
		}
	}
	return name
}

func (f *full) sends(source, topic, payload string, to ...*fullAgent) {
	n := int(f.count.Add(1))
	text, event := fmt.Sprintf("mail-%d-end", n), "evt-"+id.New()
	raw, err := json.Marshal(contracts.Envelope{
		EventID: event, Source: source, SourceEventID: event, Topic: topic, DedupeKey: event, IssuedAt: contracts.NowMillis(),
		PayloadSummary: text, Payload: cmp.Or(payload, text), TraceID: event,
	})
	if err != nil {
		f.t.Error(err)
		return
	}
	at := time.Now()
	stored, err := f.js.Publish(topic, raw)
	if err != nil {
		f.fault("mail: " + err.Error())
		return
	}
	for _, a := range to {
		a.lock.Lock()
		a.sent = append(a.sent, fullMail{n, topic, stored.Sequence, at})
		a.lock.Unlock()
	}
}

func (f *full) sendsAllTheTime(wait *sync.WaitGroup, stop <-chan struct{}, agents []*fullAgent) {
	for i, a := range agents {
		f.every(wait, stop, fullMailEvery, fullMailEvery*time.Duration(i)/time.Duration(len(agents)), func(k int) {
			if k%2 == 0 {
				f.sends("agent", contracts.LegacyAgentSubject(a.id), "", a)
			} else {
				f.sends("agent", a.batchSession.follows, "", a)
			}
		})
	}
	f.every(wait, stop, fullMailEvery, 0, func(k int) {
		f.sends("dispatch", contracts.DispatchIssueSubject("DEMO", "DEMO-1", "comment.created"),
			fmt.Sprintf(`{"id":%d,"type":"comment.created","issue_key":"DEMO-1","project":"DEMO","actor":{"kind":"user","id":"alex"},"payload":{}}`, k+1), agents...)
	})
}

func (f *full) watchesFanout(wait *sync.WaitGroup, stop <-chan struct{}) {
	f.every(wait, stop, fullSampled, 0, func(int) {
		info, err := f.js.StreamInfo(bus.Stream)
		if err != nil {
			f.fault("read the log's end: " + err.Error())
			return
		}
		lowest := uint64(1<<63 - 1)
		for number := range native.FanoutSlices {
			place, _, err := f.states.ReadPlace(f.t.Context(), number)
			if err != nil {
				f.fault("read a place of fan-out: " + err.Error())
				return
			}
			lowest = min(lowest, place.LogSeq)
		}
		f.lock.Lock()
		f.samples = append(f.samples, fullSample{time.Now(), info.State.LastSeq, lowest})
		f.lock.Unlock()
	})
}

func (f *full) agentsOf(name string, count int) []*fullAgent {
	made := f.agents(f.t, name, count)
	agents := make([]*fullAgent, count)
	for i, a := range made {
		agents[i] = &fullAgent{
			jobAgent: a, f: f, number: i, podToken: filepath.Join(f.t.TempDir(), a.id), words: map[string]int{}, gaps: map[string]int{}, elsewhere: map[uint64]string{}, subagents: map[string]int{}, follows: []string{a.batchSession.follows, fullShared},
		}
		agents[i].dials.Store(uint64(i))
		agents[i].mints()
	}
	return agents
}

func (a *fullAgent) mints() {
	if err := os.WriteFile(a.podToken+".new", []byte(a.batchSession.podToken(a.f.t)), 0o600); err != nil {
		a.f.t.Error(err)
	}
	if err := os.Rename(a.podToken+".new", a.podToken); err != nil {
		a.f.t.Error(err)
	}
}

func (a *fullAgent) hears(word string) {
	a.lock.Lock()
	a.words[word]++
	a.line = append(a.line, fullEvent{at: time.Now(), what: word})
	a.lock.Unlock()
}

func (f *full) lives(wait *sync.WaitGroup, stop <-chan struct{}, agents []*fullAgent, tokenEvery time.Duration) {
	for i, a := range agents {
		share := func(d time.Duration) time.Duration { return d * time.Duration(i) / time.Duration(len(agents)) }
		f.every(wait, stop, 3*time.Minute, 2*time.Minute+share(time.Minute), func(int) { a.mints() })
		ends := make(chan struct{})
		var old sync.WaitGroup
		f.every(&old, ends, clientBeatEvery, share(clientBeatEvery), func(int) {
			for try := range clientTries {
				if try > 0 {
					testwait.Pause(clientTryAgain())
				}
				status, text := f.beat(a.jobAgent)
				if status == http.StatusOK {
					return
				}
				f.fault(fmt.Sprintf("a registration of a moving agent: %d %s", status, jobReason(status, text)))
			}
		})
		wait.Go(func() {
			endOld := sync.OnceFunc(func() { close(ends) })
			defer endOld()
			for next := time.After(share(tokenEvery)); ; next = time.After(tokenEvery) {
				select {
				case <-stop:
					return
				case <-next:
				}
				f.renewToken(a.jobAgent, i)
				a.jobAgent.mu.Lock()
				told := a.told
				a.jobAgent.mu.Unlock()
				if told == "native" {
					if a.waits != nil {
						a.away.Store(true)
						endOld()
						select {
						case <-a.waits:
						case <-stop:
							return
						}
					}
					if err := a.startsNative(); err != nil {
						f.t.Errorf("%s does not start on native: %v", a.id, err)
					}
					return
				}
			}
		})
	}
}

func (a *fullAgent) startsNative() error {
	a.away.Store(true)
	key, err := proof.NewKey()
	if err != nil {
		return err
	}
	broker := a.brokers[a.number%len(a.brokers)]
	client := cipherclient.HTTPClient()
	client.Transport = broker.plain.Transport
	login, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker.base), Key: key, Subject: cipherclient.NewProjectedToken(a.podToken), Session: a.id,
		Paths: []string{"legacy", "native"}, NoLauncherCredential: true, HTTP: client, Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		return err
	}
	option, keeper := natscred.Session(login)
	ctx, cancel := context.WithCancel(context.Background())
	over, hasRights := make(chan struct{}), make(chan struct{})
	first := sync.OnceFunc(func() { close(hasRights) })
	go func() {
		defer close(over)
		if err := login.Run(ctx, func(_ context.Context, token *cipherclient.Token) error {
			if token.Path != "native" {
				a.hears("a token names the path " + token.Path + token.PathProblem)
				return nil
			}
			answer, err := token.Authority()
			if err != nil {
				return err
			}
			rights, err := nativeclient.NewRights(a.id, answer, option)
			if err != nil {
				return err
			}
			if token.PathPlace != nil {
				place := uint64(*token.PathPlace)
				rights.PathChange = &place
			}
			a.lock.Lock()
			a.rights = rights
			if a.client != nil {
				a.client.SetRights(rights)
			}
			a.lock.Unlock()
			first()
			return nil
		}); err != nil && ctx.Err() == nil {
			a.hears("the sign-in ended: " + err.Error())
		}
	}()
	a.stops = sync.OnceFunc(func() {
		a.lock.Lock()
		running := a.client
		a.client = nil
		a.lock.Unlock()
		if running != nil {
			running.Close()
		}
		cancel()
		<-over
	})
	a.f.t.Cleanup(a.stops)
	select {
	case <-hasRights:
	case <-time.After(2 * time.Minute):
		return fmt.Errorf("no native token after 2 minutes: %v", a.words)
	}
	a.lock.Lock()
	a.login, a.keeper = login, keeper
	a.mail.ListConfirmedAt = time.Now()
	mail, rights := a.mail, a.rights
	a.started = time.Now()
	a.lock.Unlock()
	started, err := nativeclient.Start(nativeclient.Config{
		Session: a.id, ClientInstanceID: id.New(), Host: a, Rights: rights, Dial: a.dial, Log: slog.New(slog.NewJSONHandler(&a.log, &slog.HandlerOptions{Level: slog.LevelDebug})), Mail: &mail,
		Presence: func() native.Presence {
			return native.Presence{Plugin: "example", PluginVersion: "1", MachineID: "moves-a", Host: "example", Dir: "/", Title: a.id, Capabilities: []string{"steer"}}
		},
	})
	if err != nil {
		return err
	}
	a.lock.Lock()
	defer a.lock.Unlock()
	a.client = started
	started.SetRights(a.rights)
	return nil
}

func (a *fullAgent) dial(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	failed, lost := events.Failed, events.Lost
	events.Failed = func(err error) { a.hears("the hub refuses: " + err.Error()); failed(err) }
	events.Lost = func(err error) { a.hears("the connection is lost: " + err.Error()); lost(err) }
	rights.NATS = append(slices.Clone(rights.NATS), nats.IgnoreDiscoveredServers())
	if a.offline.Load() {
		return nil, errors.New("the network of this agent is cut")
	}
	server := a.f.urls[a.dials.Add(1)%uint64(len(a.f.urls))]
	conn, err := nativeclient.NATS(nativeclient.NATSConfig{Servers: []string{server}, Session: a.id, Name: "the program of " + a.id})(ctx, rights, events)
	if err != nil {
		a.hears("no connection: " + err.Error())
		a.keeper.Failed(err)
		return nil, err
	}
	a.hears("signed in at the hub")
	a.lock.Lock()
	a.conn, a.lose = conn, events.Lost
	a.lock.Unlock()
	return conn, nil
}

func (a *fullAgent) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	at := time.Now()
	switch mail := item.Mail; {
	case mail == nil:
		a.hears("an item that is no session mail: " + item.Role.String())
	case mail.Message != nil:
		a.lock.Lock()
		a.got = append(a.got, fullGot{numberIn(mail.Message.Mail.Body), mail.Message.Mail.LogSeq, at})
		a.line = append(a.line, fullEvent{at, mail.Message.Mail.LogSeq, "mail"})
		if text := subagentText.FindString(mail.Message.Mail.Body); text != "" {
			a.subagents[text]++
		}
		a.elsewhere[mail.Message.Mail.LogSeq] = fmt.Sprint(mail.Message.Mail.HandledElsewhere)
		a.lock.Unlock()
	case mail.Unreadable != nil:
		a.hears("a message that cannot be read")
	case mail.Gap != nil:
		a.hears("a gap in the mail: " + mail.Gap.Gap.Kind)
		a.lock.Lock()
		a.gaps[mail.Gap.Gap.GapID]++
		a.line = append(a.line, fullEvent{at: at, what: fmt.Sprintf("the gap is %+v", *mail.Gap)})
		a.lock.Unlock()
	}
	a.lock.Lock()
	keeps := a.keepsOpen
	if keeps {
		a.open = append(a.open, func() { answer(nativeclient.Handled) })
	}
	a.lock.Unlock()
	if !keeps {
		answer(nativeclient.Handled)
	}
	return nil
}

func (a *fullAgent) given() int {
	a.lock.Lock()
	defer a.lock.Unlock()
	return len(a.got)
}

func (a *fullAgent) cuts() {
	a.offline.Store(true)
	a.lock.Lock()
	conn, lose := a.conn, a.lose
	a.lock.Unlock()
	conn.Close()
	lose(errors.New("the test cut the network"))
}

func (a *fullAgent) Tell(w nativeclient.Word) {
	a.hears("told " + string(w.Kind) + " " + w.Reason)
	if w.Kind == nativeclient.WordRightsWanted {
		go func() {
			a.lock.Lock()
			login := a.login
			a.lock.Unlock()
			if login != nil {
				login.Wake()
			}
		}()
	}
}

func (a *fullAgent) Save(_ context.Context, news nativeclient.SessionNews, stored func(error)) {
	a.lock.Lock()
	a.mail.Changes = slices.DeleteFunc(slices.Concat(news.Changes, a.mail.Changes), func(c nativeclient.TopicChange) bool { return slices.Contains(news.Answered, c.ID) })
	if news.List != nil {
		if a.mail.List == nil {
			a.words["has its first list"]++
		}
		a.mail.List = news.List
	}
	a.mail.ListWasAsked = (a.mail.ListWasAsked || news.ListWasAsked) && !news.ListAskIsOver
	a.mail.PathChangeSaved = cmp.Or(news.PathChangeSaved, a.mail.PathChangeSaved)
	a.mail.ProjectRecord = cmp.Or(news.ProjectRecord, a.mail.ProjectRecord)
	for _, r := range news.Refused {
		a.words["a topic is refused: "+r.Reason]++
	}
	for _, n := range news.TakenOff {
		a.words["a topic is taken off: "+n.Reason]++
	}
	if news.FollowsGone {
		a.words["the topics are gone"]++
	}
	if news.Gap != nil {
		a.words["a gap with the list: "+news.Gap.Gap.Kind]++
	}
	for range news.Missing {
		a.words["mail can be missing"]++
	}
	a.lock.Unlock()
	stored(nil)
}

func (a *fullAgent) WholeList(_ context.Context, answer func([]nativeclient.TopicChange, bool, error)) {
	a.lock.Lock()
	defer a.lock.Unlock()
	a.words["asked for its whole list"]++
	var all []nativeclient.TopicChange
	for _, topic := range a.follows {
		at := slices.IndexFunc(a.mail.Changes, func(c nativeclient.TopicChange) bool { return c.Topic == topic && !c.Ends })
		if at < 0 {
			at = len(a.mail.Changes)
			a.mail.Changes = append(a.mail.Changes, nativeclient.TopicChange{ID: id.New(), Topic: topic, WasFollowed: true})
		}
		all = append(all, a.mail.Changes[at])
	}
	answer(all, true, nil)
}

func (a *fullAgent) hasAllUpTo(seq uint64) (missing int) {
	a.batchSession.mu.Lock()
	old := map[int]bool{}
	for _, h := range a.heard {
		old[h.n] = true
	}
	a.batchSession.mu.Unlock()
	a.lock.Lock()
	defer a.lock.Unlock()
	has := map[uint64]bool{}
	for _, g := range a.got {
		has[g.seq] = true
	}
	for _, m := range a.sent {
		if m.seq > a.places[1] && m.seq <= seq && !has[m.seq] && !old[m.n] {
			missing++
		}
	}
	return missing
}

func (f *full) tellsTheFirstLists(name string, agents []*fullAgent) {
	forms := map[string]int{}
	for _, a := range agents {
		sub, err := f.js.SubscribeSync(native.SessionListPrefix+a.id, nats.OrderedConsumer(), nats.DeliverAll())
		if err != nil {
			f.t.Errorf("read the lists of %s: %v", a.id, err)
			continue
		}
		said := "there is no list"
		for count := 0; ; count++ {
			msg, err := sub.NextMsg(3 * time.Second)
			if err != nil {
				break
			}
			entry, err := listentry.Decode(msg.Header, msg.Data)
			if err != nil {
				said = err.Error()
				break
			}
			from := "no start"
			if at := entry.List.From; at != nil {
				_, value, _ := strings.Cut(at.LogID, ".")
				from = fmt.Sprintf("a start with a value of fan-out: %t, right behind the record's place: %t", value != "", at.LogSeq == a.places[1])
			}
			said = fmt.Sprintf("%d topics, came by a move: %t, %s", len(entry.List.Topics), entry.List.CameBy != nil, from)
			if meta, err := msg.Metadata(); err == nil && a.number < 3 {
				f.t.Logf("%s: list %d of %s is message %d, stored %s: %s", name, count+1, a.id, meta.Sequence.Stream, meta.Timestamp.UTC().Format(time.TimeOnly), said)
			}
			break
		}
		_ = sub.Unsubscribe()
		forms[said]++
	}
	f.t.Logf("RESULT %s: the first list of each agent after its move: %s", name, batchCounts(forms))
}

func (f *full) end() uint64 {
	info, err := f.js.StreamInfo(bus.Stream)
	if err != nil {
		f.t.Fatal(err)
	}
	return info.State.LastSeq
}

func (f *full) awaitsAll(what string, agents []*fullAgent, bound time.Duration) (took time.Duration) {
	began, end := time.Now(), f.end()
	for {
		missing, without := 0, 0
		for _, a := range agents {
			if n := a.hasAllUpTo(end); n > 0 {
				missing += n
				without++
			}
		}
		if took = time.Since(began); missing == 0 {
			f.t.Logf("RESULT %s: all %d agents have all mail up to message %d of the log, %s after the look at its end", what, len(agents), end, took.Round(100*time.Millisecond))
			return took
		}
		if took > bound {
			f.t.Errorf("RESULT %s: after %s %d agents still miss %d messages up to message %d of the log", what, took.Round(time.Second), without, missing, end)
			f.tellsWhoStands(what, agents, end)
			return took
		}
		testwait.Pause(250 * time.Millisecond)
	}
}

func (f *full) tellsTheChain(what string, a *fullAgent) {
	info, err := f.js.StreamInfo(native.MailboxStream, &nats.StreamInfoRequest{SubjectsFilter: ">"})
	if err != nil {
		f.t.Logf("STORED %s: the chain of %s cannot be read: %v", what, a.id, err)
		return
	}
	for subject := range info.State.Subjects {
		if !slices.Contains(strings.Split(subject, "."), a.id) {
			continue
		}
		sub, err := f.js.SubscribeSync(subject, nats.OrderedConsumer(), nats.DeliverAll())
		if err != nil {
			f.t.Logf("STORED %s: the chain of %s cannot be read: %v", what, a.id, err)
			continue
		}
		for count := 0; count < 12; count++ {
			msg, err := sub.NextMsg(3 * time.Second)
			if err != nil {
				break
			}
			if meta, err := msg.Metadata(); err == nil {
				f.t.Logf("STORED %s: copy %d of %s is %d of %s, headers %.400s", what, count+1, a.id, meta.Sequence.Stream, meta.Timestamp.UTC().Format("15:04:05.000"), fmt.Sprint(msg.Header))
			}
		}
		_ = sub.Unsubscribe()
	}
}

func (f *full) tellsWhatIsStored(what string, a *fullAgent) {
	for _, store := range []struct{ stream, filter string }{
		{bus.Stream, native.SessionListPrefix + ">"}, {native.MailboxStream, ">"}, {"KV_" + topology.SessionRecordsBucket, ">"},
		{"KV_" + topology.PresenceBucket, ">"}, {"KV_" + native.FanoutBucket, ">"}, {"KV_" + topology.FanoutLivenessBucket, ">"}, {"KV_" + native.TransfersBucket, ">"},
	} {
		info, err := f.js.StreamInfo(store.stream, &nats.StreamInfoRequest{SubjectsFilter: store.filter})
		if err != nil {
			f.t.Logf("STORED %s: %s in %s cannot be read: %v", what, a.id, store.stream, err)
			continue
		}
		found := 0
		for _, subject := range slices.Sorted(maps.Keys(info.State.Subjects)) {
			if !slices.Contains(strings.Split(subject, "."), a.id) {
				continue
			}
			found++
			last, err := f.js.GetLastMsg(store.stream, subject)
			if err != nil {
				f.t.Logf("STORED %s: %s in %s: %s cannot be read: %v", what, a.id, store.stream, subject, err)
				continue
			}
			f.t.Logf("STORED %s: %s in %s: %s has %d messages, the last is %d of %s, headers %.400s, data %.1200s", what, a.id, store.stream, subject, info.State.Subjects[subject], last.Sequence, last.Time.UTC().Format("15:04:05.000"), fmt.Sprint(last.Header), last.Data)
		}
		if store.stream == native.MailboxStream && found > 0 {
			f.tellsTheChain(what, a)
		}
		f.t.Logf("STORED %s: %s has %d subjects of %d in %s, whose last message is %d", what, a.id, found, len(info.State.Subjects), store.stream, info.State.LastSeq)
	}
	for number := range native.FanoutSlices {
		place, _, err := f.states.ReadPlace(f.t.Context(), number)
		f.t.Logf("STORED %s: fan-out's place of slice %d is %+v, %v", what, number, place, err)
	}
}

func (f *full) tellsWhoStands(what string, agents []*fullAgent, end uint64) {
	shown := 0
	for i, a := range agents {
		missing := a.hasAllUpTo(end)
		if missing == 0 && i != 0 {
			continue
		}
		if shown++; shown > 4 {
			break
		}
		a.lock.Lock()
		f.t.Logf("STANDS %s: %s (on native since %s) misses %d and has %d; words %s", what, a.id, a.started.UTC().Format(time.TimeOnly), missing, len(a.got), batchCounts(a.words))
		f.t.Logf("STANDS %s: %s has the list %+v, %d changes, the change of path %v", what, a.id, a.mail.List, len(a.mail.Changes), a.mail.PathChangeSaved)
		for _, e := range a.line[:min(len(a.line), 25)] {
			f.t.Logf("STANDS %s: %s at %s: %d %.300s", what, a.id, e.at.UTC().Format("15:04:05.000"), e.seq, e.what)
		}
		a.lock.Unlock()
		lines := strings.Split(a.log.String(), "\n")
		for n, line := range lines {
			if n < 40 || n > len(lines)-15 {
				f.t.Logf("STANDS %s: the client of %s says %.700s", what, a.id, line)
			}
		}
		f.tellsWhatIsStored(what, a)
		for name, logs := range f.said {
			count := 0
			for line := range strings.Lines(logs.String()) {
				if strings.Contains(line, a.id+"\"") {
					if count++; count <= 30 {
						f.t.Logf("STANDS %s: %s says of %s: %.900s", what, name, a.id, strings.TrimSpace(line))
					}
				}
			}
			f.t.Logf("STANDS %s: %s names %s in %d lines", what, name, a.id, count)
		}
	}
	for name, of := range f.asks {
		answer := httptest.NewRecorder()
		of.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for line := range strings.Lines(answer.Body.String()) {
			if strings.HasPrefix(line, "envoy_") && !strings.Contains(line, "_bucket{") && !strings.HasSuffix(strings.TrimSpace(line), " 0") {
				f.t.Logf("STANDS %s: %s counts %.300s", what, name, strings.TrimSpace(line))
			}
		}
	}
	for name, logs := range f.said {
		words := map[string]int{}
		for line := range strings.Lines(logs.String()) {
			var read struct{ Level, Msg, Message, Error string }
			if json.Unmarshal([]byte(line), &read) == nil && read.Level != "INFO" {
				words[fmt.Sprintf("%s %s %.200s", read.Level, cmp.Or(read.Msg, read.Message), read.Error)]++
			}
		}
		f.t.Logf("STANDS %s: what %s warned of: %s", what, name, batchCounts(words))
	}
}

func (f *full) moves(name string, agents []*fullAgent) jobRun {
	moving := make([]*jobAgent, len(agents))
	for i, a := range agents {
		moving[i] = a.jobAgent
	}
	run := f.job(f.t.Context(), name, len(agents), moving)
	for _, a := range agents {
		if run.code[a.id] != 0 {
			f.t.Errorf("%s: the move of %s ended with %d", name, a.id, run.code[a.id])
			continue
		}
		start := f.start(f.t, a.batchSession)
		a.lock.Lock()
		a.places[1] = start.Seq
		a.lock.Unlock()
		f.t.Logf("%s: the new side of %s starts after message %d, from %s", name, a.id, start.Seq, start.Source)
		if start.Source != native.StartSourceServer && start.Source != native.StartSourceLogEnd || start.Reason != "" || len(start.Lost) > 0 {
			f.t.Errorf("%s: the new side of %s starts at %+v", name, a.id, start)
		}
	}
	return run
}

func lastOf(ended map[string]time.Time) (last time.Time) {
	for _, at := range ended {
		if at.After(last) {
			last = at
		}
	}
	return last
}

func (f *full) judges(name string, agents []*fullAgent) {
	t := f.t
	var left, twice, both, out, onOld, onNative int
	var first []string
	note := func(format string, args ...any) {
		if len(first) < 12 {
			first = append(first, fmt.Sprintf(format, args...))
		}
	}
	for _, a := range agents {
		a.batchSession.mu.Lock()
		old := map[int]int{}
		for _, h := range a.heard {
			old[h.n]++
		}
		a.batchSession.mu.Unlock()
		a.lock.Lock()
		got, last := map[uint64]int{}, uint64(0)
		for _, g := range a.got {
			if got[g.seq]++; g.seq < last && got[g.seq] == 1 {
				out++
				note("%s gets message %d after %d", a.id, g.seq, last)
			}
			last = max(last, g.seq)
		}
		for _, m := range a.sent {
			onNative += min(1, got[m.seq])
			onOld += min(1, old[m.n])
			switch {
			case old[m.n] > 0 && got[m.seq] > 0:
				both++
				note("%s gets mail %d (message %d, %s) on both sides; its new side starts after %d", a.id, m.n, m.seq, m.topic, a.places[1])
			case old[m.n]+got[m.seq] == 0:
				left++
				note("%s never gets mail %d (message %d, %s), sent in %q; its new side starts after %d", a.id, m.n, m.seq, m.topic, f.phaseAt(m.at), a.places[1])
			case old[m.n]+got[m.seq] > 1:
				twice++
				note("%s gets mail %d (message %d, %s) %d times on the old side and %d times on the new", a.id, m.n, m.seq, m.topic, old[m.n], got[m.seq])
			}
		}
		a.lock.Unlock()
	}
	said := fmt.Sprintf("%s: %d agents; %d messages came on the old side and %d on the new; %d never came, %d came on both sides, %d came twice on one side, %d came out of order", name, len(agents), onOld, onNative, left, both, twice, out)
	t.Logf("RESULT %s", said)
	if left+both+twice > 0 {
		t.Errorf("%s\n%s", said, strings.Join(first, "\n"))
	} else if out > 0 {
		t.Logf("%s", strings.Join(first, "\n"))
	}
}

func (f *full) tellsTheDelays(name string, agents []*fullAgent) {
	delays := map[string][]time.Duration{}
	for _, a := range agents {
		a.lock.Lock()
		at := map[uint64]time.Time{}
		for _, g := range a.got {
			if at[g.seq].IsZero() {
				at[g.seq] = g.at
			}
		}
		for _, m := range a.sent {
			if got := at[m.seq]; !got.IsZero() && !a.started.IsZero() && m.at.After(a.started.Add(time.Minute)) {
				delays[f.phaseAt(m.at)] = append(delays[f.phaseAt(m.at)], got.Sub(m.at))
			}
		}
		a.lock.Unlock()
	}
	for _, p := range f.phases {
		if len(delays[p.name]) > 0 {
			f.t.Logf("RESULT %s: from the send of a message to its agent, sent in phase %q: %s", name, p.name, spread(delays[p.name]))
		}
	}
}

func (f *full) behind() map[string][]time.Duration {
	f.lock.Lock()
	defer f.lock.Unlock()
	behind := map[string][]time.Duration{}
	oldest := 0
	for _, s := range f.samples {
		for oldest < len(f.samples) && f.samples[oldest].last <= s.lowest {
			oldest++
		}
		late := time.Duration(0)
		if oldest < len(f.samples) && f.samples[oldest].at.Before(s.at) {
			late = s.at.Sub(f.samples[oldest].at)
		}
		behind[f.phaseAt(s.at)] = append(behind[f.phaseAt(s.at)], late)
	}
	return behind
}

func (f *full) tellsThePlaces() {
	behind := f.behind()
	for _, p := range f.phases {
		if len(behind[p.name]) == 0 {
			continue
		}
		most := uint64(0)
		for _, s := range f.samples {
			if f.phaseAt(s.at) == p.name && s.last > s.lowest {
				most = max(most, s.last-s.lowest)
			}
		}
		f.t.Logf("RESULT fan-out's slowest place is behind the log's end in phase %q: %s; at most %d messages", p.name, spread(behind[p.name]), most)
	}
}

func (f *full) tellsWhenItHasCaughtUp(name string, after time.Time, agents []*fullAgent) {
	f.lock.Lock()
	samples := slices.Clone(f.samples)
	f.lock.Unlock()
	end, when := uint64(0), time.Duration(-1)
	for _, s := range samples {
		if s.at.Before(after) {
			continue
		}
		if end == 0 {
			end = s.last
		}
		if s.lowest >= end {
			when = s.at.Sub(after)
			break
		}
	}
	f.t.Logf("RESULT %s: at the end of the last move the log stands at message %d; every place of fan-out has passed it %s later", name, end, when.Round(100*time.Millisecond))
	var took []time.Duration
	for _, a := range agents {
		last := after
		a.lock.Lock()
		at := map[uint64]time.Time{}
		for _, g := range a.got {
			if at[g.seq].IsZero() {
				at[g.seq] = g.at
			}
		}
		for _, m := range a.sent {
			if got := at[m.seq]; m.seq <= end && got.After(last) {
				last = got
			}
		}
		a.lock.Unlock()
		took = append(took, last.Sub(after))
	}
	f.t.Logf("RESULT %s: from the end of the last move to the moment when an agent has all mail up to there: %s", name, spread(took))
}

func (f *full) tellsOfTheStarts(name string, run jobRun, agents []*fullAgent) {
	var program, waits []time.Duration
	backlog := 0
	for _, a := range agents {
		ended := run.ended[a.id]
		a.lock.Lock()
		program = append(program, a.started.Sub(run.began))
		at := map[uint64]time.Time{}
		for _, g := range a.got {
			if at[g.seq].IsZero() {
				at[g.seq] = g.at
			}
		}
		last := ended
		for _, m := range a.sent {
			if m.seq > a.places[1] && m.at.Before(ended) {
				backlog++
				if got := at[m.seq]; got.After(last) {
					last = got
				}
			}
		}
		a.lock.Unlock()
		waits = append(waits, last.Sub(ended))
	}
	f.t.Logf("RESULT %s: a program starts on native this long after the start of the Job: %s", name, spread(program))
	f.t.Logf("RESULT %s: %d messages waited for the new side when the moves ended; from the end of an agent's move to the last of its own: %s", name, backlog, spread(waits))
}

func (f *full) tellsTheWords(name string, agents []*fullAgent) {
	words := map[string]int{}
	for _, a := range agents {
		a.lock.Lock()
		for word, n := range a.words {
			words[fmt.Sprintf("%.160s", word)] += n
		}
		a.lock.Unlock()
	}
	f.t.Logf("RESULT %s: what the programs of %d agents heard: %s", name, len(agents), batchCounts(words))
	for _, a := range agents {
		a.lock.Lock()
		again := 0
		for _, n := range a.gaps {
			again += n - 1
		}
		if len(a.gaps) > 0 {
			f.t.Logf("RESULT %s: %s heard of %d different gaps, and %d times of one that it had heard of", name, a.id, len(a.gaps), again)
		}
		if a.number == 0 {
			sent := map[uint64]fullMail{}
			for _, m := range a.sent {
				sent[m.seq] = m
			}
			var said []string
			for _, e := range a.line[:min(len(a.line), 90)] {
				text := e.what
				if m, found := sent[e.seq]; found {
					text = fmt.Sprintf("mail %d, %s, %s after its send", e.seq, m.topic, e.at.Sub(m.at).Round(time.Millisecond))
				}
				said = append(said, e.at.UTC().Format("15:04:05.000")+" "+fmt.Sprintf("%.300s", text))
			}
			f.t.Logf("the first of what %s heard:\n%s", a.id, strings.Join(said, "\n"))
		}
		a.lock.Unlock()
	}
}

func (f *full) tellsOfTheHeld(name string, agents []*fullAgent) {
	for _, a := range agents {
		a.batchSession.mu.Lock()
		held, came := a.held, a.heldCame
		old := map[int]bool{}
		for _, h := range a.heard {
			old[h.n] = true
		}
		a.batchSession.mu.Unlock()
		a.lock.Lock()
		got := map[uint64]int{}
		for _, g := range a.got {
			got[g.seq]++
		}
		var heldAt uint64
		var later, again, never int
		words := map[string]int{}
		for _, m := range a.sent {
			switch {
			case m.n == held:
				heldAt = m.seq
			case m.n > held && old[m.n]:
				later++
				if got[m.seq] > 0 {
					again++
					words[fmt.Sprintf("handled elsewhere %q", a.elsewhere[m.seq])]++
				}
			case m.n > held && got[m.seq] == 0:
				never++
			}
		}
		f.t.Logf("RESULT %s: %s left mail %d (message %d) without an answer, it came %d times on the old side and %d times on the new; the new side starts after message %d; %d later ones were answered on the old side, and %d of them came again on the new; %d never came; %s",
			name, a.id, held, heldAt, came, got[heldAt], a.places[1], later, again, never, batchCounts(words))
		a.lock.Unlock()
	}
}

func numberIn(text string) int {
	n := 0
	if found := batchNumber.FindStringSubmatch(text); found != nil {
		_, _ = fmt.Sscan(found[1], &n)
	}
	return n
}

var subagentText = regexp.MustCompile(`sub-[0-9]+-end`)

const (
	subagentLives  = "Lives"
	subagentEnds   = "Ends"
	subagentStarts = "Starts"
)

type subagentSend struct {
	at       time.Time
	to       string
	parent   *fullAgent
	text     string
	status   int
	answered string
}

type subagentMail struct {
	f       *full
	by      *fullAgent
	parents []*fullAgent

	lock  sync.Mutex
	sends []subagentSend
}

func (a *fullAgent) subagent(name string) string {
	return native.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(a.id)) + "~" + name
}

func (f *full) mailsSubagents(wait *sync.WaitGroup, stop <-chan struct{}, by *fullAgent, parents []*fullAgent) *subagentMail {
	s := &subagentMail{f: f, by: by, parents: parents}
	for _, a := range parents {
		a.jobAgent.mu.Lock()
		a.names = []string{contracts.LegacyAgentSubject(a.subagent(subagentLives)), contracts.LegacyAgentSubject(a.subagent(subagentEnds))}
		a.jobAgent.mu.Unlock()
		if status, text := f.beat(a.jobAgent); status != http.StatusOK {
			f.t.Fatalf("the registration of %s with two subagents is answered %d %s", a.id, status, text)
		}
	}
	for i, a := range parents {
		for j, to := range []string{subagentLives, subagentEnds, subagentStarts} {
			f.every(wait, stop, fullMailEvery, fullMailEvery*time.Duration(3*i+j)/time.Duration(3*len(parents)), func(int) {
				send := subagentSend{at: time.Now(), to: to, parent: a, text: fmt.Sprintf("sub-%d-end", f.count.Add(1))}
				status, answer := f.call(by.jobAgent, http.MethodPost, "/v1/messages/send", map[string]any{"target_session": a.subagent(to), "source_session": by.id, "message": send.text})
				send.status, send.answered = status, jobReason(status, answer)
				s.lock.Lock()
				s.sends = append(s.sends, send)
				s.lock.Unlock()
			})
		}
	}
	return s
}

func (s *subagentMail) changes(after time.Duration) {
	testwait.Pause(after)
	for _, a := range s.parents {
		ends, starts := contracts.LegacyAgentSubject(a.subagent(subagentEnds)), contracts.LegacyAgentSubject(a.subagent(subagentStarts))
		a.jobAgent.mu.Lock()
		a.names = []string{contracts.LegacyAgentSubject(a.subagent(subagentLives)), starts}
		a.jobAgent.mu.Unlock()
		status, text := s.f.call(a.jobAgent, http.MethodPost, "/v1/interests/unsubscribe", map[string]any{"session_id": a.id, "topics": []string{ends}})
		s.f.t.Logf("RESULT subagents: %s into the Job %s takes the name of its ended subagent off: %d %s", after, a.id, status, jobReason(status, text))
		status, text = s.f.beat(a.jobAgent)
		s.f.t.Logf("RESULT subagents: %s into the Job %s registers a subagent that starts now: %d %s", after, a.id, status, jobReason(status, text))
	}
}

func (s *subagentMail) tells(began time.Time, ended map[string]time.Time) {
	t := s.f.t
	s.lock.Lock()
	defer s.lock.Unlock()
	counts := map[string]map[string]int{}
	var order, lost []string
	for _, when := range []string{"before the Job", "in the move", "after the move"} {
		for _, to := range []string{subagentLives, subagentEnds, subagentStarts} {
			order = append(order, when+", to the subagent that "+strings.ToLower(to))
		}
	}
	firstAfter := map[string]string{}
	for _, send := range s.sends {
		when := "before the Job"
		if over := ended[send.parent.id]; send.at.After(over) {
			when = "after the move"
		} else if send.at.After(began) {
			when = "in the move"
		}
		old, _ := send.parent.gotTimes(strings.TrimSuffix(send.text, "-end"), began)
		send.parent.lock.Lock()
		onNative := send.parent.subagents[send.text]
		send.parent.lock.Unlock()
		said := fmt.Sprintf("its sender hears %d %s", send.status, send.answered)
		if send.status == http.StatusOK {
			said = fmt.Sprintf("taken, came %d times on the old side and %d times on the new", old, onNative)
			if old+onNative != 1 {
				lost = append(lost, fmt.Sprintf("%s to %s of %s, sent at %s %s: %s", send.text, send.to, send.parent.id, send.at.UTC().Format(time.TimeOnly), when, said))
			}
		} else if old+onNative > 0 {
			lost = append(lost, fmt.Sprintf("%s to %s of %s is refused with %d, and it came %d times", send.text, send.to, send.parent.id, send.status, old+onNative))
		}
		key := when + ", to the subagent that " + strings.ToLower(send.to)
		if counts[key] == nil {
			counts[key] = map[string]int{}
		}
		counts[key][said]++
		if key := send.parent.id + " " + send.to; when == "after the move" && firstAfter[key] == "" {
			firstAfter[key] = fmt.Sprintf("the first send to %s, %s after the end of the move: %s", key, send.at.Sub(ended[send.parent.id]).Round(time.Millisecond), said)
		}
	}
	for _, key := range order {
		t.Logf("RESULT subagents: %s: %s", key, batchCounts(counts[key]))
	}
	for _, key := range slices.Sorted(maps.Keys(firstAfter)) {
		t.Logf("RESULT subagents: %s", firstAfter[key])
	}
	if len(lost) > 0 {
		t.Errorf("RESULT subagents: %d sends were neither refused nor came exactly once\n%s", len(lost), strings.Join(lost[:min(len(lost), 20)], "\n"))
	}
}

type fullTimes struct {
	token, quiet, after, stopped time.Duration
	bound, subagents             time.Duration
	member                       string
}

func runFull(t *testing.T, build cmdtest.Command, loginConnections, early, moving, staying int, times fullTimes) {
	f := newFull(t, build, loginConnections, cmp.Or(times.member, projectaccess.MemberFull), 0)
	bound := cmp.Or(times.bound, 10*time.Minute)
	t.Cleanup(f.report)
	began := time.Now()
	first, second, stays := f.agentsOf("early", early), f.agentsOf("job", moving), f.agentsOf("legacy", staying)
	holders, parents := f.agentsOf("held", 3), f.agentsOf("parent", 3)
	all := slices.Concat(first, second, stays, holders, parents)
	t.Logf("%d agents signed in and registered in %s", len(all), time.Since(began).Round(time.Second))
	stop, stopMail := make(chan struct{}), make(chan struct{})
	var wait, mailing sync.WaitGroup
	t.Cleanup(func() { close(stop); wait.Wait() })
	f.enters("0 all are on legacy")
	f.sendsAllTheTime(&mailing, stopMail, all)
	subagents := f.mailsSubagents(&mailing, stopMail, stays[0], parents)
	f.lives(&wait, stop, all, times.token)
	f.watchesFanout(&wait, stop)
	testwait.Pause(times.quiet)

	f.enters("1 the first Job")
	one := f.moves("the first Job", first)
	f.awaitsAll("after the first Job", first, bound)
	testwait.Pause(time.Minute)
	f.enters("2 nothing moves, some are on native")
	for _, a := range holders {
		a.batchSession.mu.Lock()
		a.holds = true
		a.batchSession.mu.Unlock()
	}
	testwait.Pause(times.quiet)

	f.enters("3 the Job")
	over := make(chan struct{})
	go func() {
		for _, later := range []fullPhase{{"4 the Job, from minute 1 to 11:30", time.Now().Add(time.Minute)}, {"5 the Job, from minute 11:30", time.Now().Add(11*time.Minute + 30*time.Second)}} {
			select {
			case <-over:
				return
			case <-time.After(time.Until(later.from)):
				f.enters(later.name)
			}
		}
	}()
	secondBegan := time.Now()
	go subagents.changes(times.subagents)
	two := f.moves("the Job", slices.Concat(second, holders, parents))
	close(over)
	f.enters("6 after the Job")
	moved := slices.Concat(first, second, holders, parents)
	f.awaitsAll("after the Job", moved, bound)
	testwait.Pause(times.after)

	f.enters("7 fan-out is stopped, the control")
	f.stopFanout()
	testwait.Pause(times.stopped)
	f.enters("8 fan-out runs again, the control")
	f.stopFanout = f.startsFanout()
	f.awaitsAll("after the control", moved, bound/2)
	testwait.Pause(10 * time.Second)
	close(stopMail)
	mailing.Wait()
	f.enters("9 the end")
	f.awaitsAll("at the end", moved, bound/2)
	testwait.Pause(15 * time.Second)

	f.tellsOfTheStarts("the first Job", one, first)
	f.tellsOfTheStarts("the Job", two, second)
	f.tellsTheFirstLists("the first Job", first)
	f.tellsTheFirstLists("the Job", second)
	f.judges("(a) the agents that moved in the Job", second)
	f.judges("the agents that moved before it", first)
	f.judges("the agents that stay on the old side", stays)
	f.tellsOfTheHeld("one message without an answer", holders)
	f.judges("the agents with subagents", parents)
	subagents.tells(secondBegan, two.ended)
	f.tellsTheDelays("(b) the agents that moved before the Job", first)
	f.tellsTheDelays("the agents that moved in the Job", second)
	f.tellsThePlaces()
	f.tellsWhenItHasCaughtUp("(c) the first Job", lastOf(one.ended), first)
	f.tellsWhenItHasCaughtUp("(c) the Job", lastOf(two.ended), slices.Concat(first, second))
	f.tellsTheWords("the agents that moved before the Job", first)
	f.tellsTheWords("the agents that moved in the Job", second)
	f.tellsTheWords("the agents with one message without an answer", holders)
	f.tellsTheWords("the agents with subagents", parents)
	control := slices.Max(append(f.behind()["7 fan-out is stopped, the control"], f.behind()["8 fan-out runs again, the control"]...))
	t.Logf("RESULT the control: fan-out was stopped for %s, and the measure shows it %s behind", times.stopped, control.Round(100*time.Millisecond))
	if control < times.stopped*3/4 {
		t.Errorf("the measure does not see a stopped fan-out")
	}
}

func TestZFullInShort(t *testing.T) { runHunt(t, 120, 0, 0, "a new start", "a way back") }

func TestZFullInShortLimited(t *testing.T) { runHunt(t, 119, 0, 0, "a way back", "a new start") }

func TestZFullOf100(t *testing.T) {
	runFull(t, deployedTimesBuild(), loginConnectionsInProduction, 25, 94, 5, fullTimes{subagents: time.Minute, token: jobTokenEvery, quiet: 2 * time.Minute, after: 2 * time.Minute, stopped: time.Minute, bound: 5 * time.Minute})
}

func (f *full) waitsFor(what string, a *fullAgent, end uint64, bound time.Duration) bool {
	began := time.Now()
	for time.Since(began) < bound {
		if a.hasAllUpTo(end) == 0 {
			f.t.Logf("REMEDY %s: %s has all its mail up to message %d after %s", what, a.id, end, time.Since(began).Round(100*time.Millisecond))
			return true
		}
		testwait.Pause(250 * time.Millisecond)
	}
	f.t.Logf("REMEDY %s: %s still misses %d messages up to message %d after %s", what, a.id, a.hasAllUpTo(end), end, bound)
	return false
}

func (f *full) remedies(a *fullAgent, which string) bool {
	end := f.end()
	f.t.Logf("REMEDY %s: %s misses %d messages up to message %d before it", which, a.id, a.hasAllUpTo(end), end)
	if which == "a new start" {
		a.stops()
		if err := a.startsNative(); err != nil {
			f.t.Logf("REMEDY %s: %s does not start: %v", which, a.id, err)
			return false
		}
		return f.waitsFor(which, a, end, 4*time.Minute)
	}
	began := time.Now()
	done := make(chan batchRun, 1)
	go func() { done <- f.command(a.id, "--to", "legacy") }()
	isBack := false
	for {
		select {
		case run := <-done:
			f.t.Logf("REMEDY %s: the command ends with %d after %s: %s %s", which, run.code, run.took.Round(time.Second), strings.ReplaceAll(strings.TrimSpace(run.out), "\n", " | "), strings.ReplaceAll(strings.TrimSpace(run.errout), "\n", " | "))
			if run.code != 0 || !isBack {
				return false
			}
			a.lock.Lock()
			f.t.Logf("REMEDY %s: the program that was silent heard %s", which, batchCounts(a.words))
			a.lock.Unlock()
			return f.waitsFor(which, a, end, 4*time.Minute)
		case <-time.After(10 * time.Second):
			f.renewToken(a.jobAgent, 0)
			a.jobAgent.mu.Lock()
			told := a.told
			a.jobAgent.mu.Unlock()
			if told != "legacy" {
				continue
			}
			if !isBack {
				isBack = true
				testwait.Pause(5 * time.Second)
				f.t.Logf("REMEDY %s: its tokens name the old path after %s", which, time.Since(began).Round(time.Second))
				a.stops()
				a.away.Store(false)
			}
			if status, text := f.beat(a.jobAgent); status != http.StatusOK {
				f.t.Logf("REMEDY %s: its registration is answered %d %s", which, status, jobReason(status, text))
			}
		}
	}
}

func TestZFullWithTheReader(t *testing.T) {
	runHunt(t, 150, fullOldMail, 25, "a new start", "a way back")
}

func runHunt(t *testing.T, count, oldMail, late int, remedies ...string) {
	f := newFull(t, deployedTimesBuild(), loginConnectionsInProduction, projectaccess.MemberFull, oldMail)
	t.Cleanup(f.report)
	agents := f.agentsOf("job", count)
	stop, stopMail := make(chan struct{}), make(chan struct{})
	var wait, mailing sync.WaitGroup
	t.Cleanup(func() { close(stop); wait.Wait() })
	f.enters("0 all are on legacy")
	f.sendsAllTheTime(&mailing, stopMail, agents)
	f.lives(&wait, stop, agents, jobTokenEvery)
	if oldMail != 0 {
		f.every(&wait, stop, 30*time.Second, 0, func(int) {
			t.Logf("COUNT at %s: %s", time.Now().UTC().Format(time.TimeOnly), f.counts("the read service", `outcome="page_waits_for_old"`, `outcome="page"`, "duty_held{duty=\"backlog\"}", "oldest_owed"))
		})
	}
	testwait.Pause(90 * time.Second)
	f.enters("1 the Job")
	f.moves("the Job", agents)
	f.enters("2 after the Job")
	f.awaitsAll("after the Job", agents, 8*time.Minute)
	if late > 0 {
		f.enters("3 some are away while 300 messages come for each")
		returning := agents[count-late:]
		for _, a := range returning {
			a.stops()
		}
		f.sendsWhileAway(returning, 300)
		f.tellsTheWaiting("before they come back", returning)
		f.enters("4 they come back at once")
		f.startsAll(returning)
		f.awaitsAll("the ones that came back with 300 waiting", agents, 8*time.Minute)
		f.enters("5 nothing special any more")
	}
	if oldMail != 0 {
		testwait.Pause(6 * time.Minute)
	}
	t.Logf("RESULT the read service counts %s", f.counts("the read service", `call="mail"`, "duty_held", "oldest_owed"))
	end := f.end()
	testwait.Pause(time.Minute)
	for i, a := range agents {
		if a.hasAllUpTo(end) == 0 {
			continue
		}
		f.t.Logf("REMEDY silent: %s", a.id)
		for k := range remedies {
			if f.remedies(a, remedies[(i+k)%len(remedies)]) {
				break
			}
		}
	}
	close(stopMail)
	mailing.Wait()
	f.judges("the agents of the hunt", agents)
	f.tellsTheWords("the agents of the hunt", agents)
}

func (f *full) counts(name string, parts ...string) string {
	answer := httptest.NewRecorder()
	f.asks[name].ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var found []string
	for line := range strings.Lines(answer.Body.String()) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "envoy_catchup") && !strings.Contains(line, "_bucket{") && slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(line, part) }) &&
			(!strings.HasSuffix(line, " 0") || strings.Contains(line, "oldest_owed") || strings.Contains(line, "duty_held")) {
			found = append(found, line)
		}
	}
	return strings.Join(found, "; ")
}

func (f *full) copies() map[string]int {
	f.t.Helper()
	info, err := f.js.StreamInfo(native.MailboxStream, &nats.StreamInfoRequest{SubjectsFilter: ">"})
	if err != nil {
		f.t.Fatalf("count the copies: %v", err)
	}
	counts := map[string]int{}
	for subject, n := range info.State.Subjects {
		for part := range strings.SplitSeq(subject, ".") {
			if strings.HasPrefix(part, "ses_") {
				counts[part] += int(n)
			}
		}
	}
	return counts
}

func (f *full) tellsTheWaiting(what string, agents []*fullAgent) {
	counts := f.copies()
	info, err := f.js.StreamInfo("KV_"+native.FanoutBucket, &nats.StreamInfoRequest{SubjectsFilter: ">"})
	if err != nil {
		f.t.Fatalf("read the rows: %v", err)
	}
	for _, a := range agents {
		steps := "no row"
		for subject := range info.State.Subjects {
			if !slices.Contains(strings.Split(subject, "."), a.id) {
				continue
			}
			last, err := f.js.GetLastMsg("KV_"+native.FanoutBucket, subject)
			var row struct {
				Steps []json.RawMessage `json:"steps"`
			}
			if err == nil && json.Unmarshal(last.Data, &row) == nil && len(row.Steps) > 0 {
				steps = fmt.Sprintf("%d steps", len(row.Steps))
			}
		}
		a.lock.Lock()
		f.t.Logf("WAITING %s: %s has %d copies in its mailbox, its row has %s, and its program was given %d", what, a.id, counts[a.id], steps, len(a.got))
		a.lock.Unlock()
	}
}

func (f *full) tellsTheStuck(what string, agents []*fullAgent, services ...string) {
	for _, a := range agents {
		a.lock.Lock()
		got := len(a.got)
		a.lock.Unlock()
		said := ""
		for line := range strings.Lines(a.log.String()) {
			if strings.Contains(line, "stands still") || strings.Contains(line, "cannot be") || strings.Contains(line, "moves again") {
				said = strings.TrimSpace(line)
			}
		}
		f.t.Logf("STUCK %s: %s was given %d; its client said last: %.300s", what, a.id, got, said)
	}
	for _, name := range services {
		f.t.Logf("STUCK %s: %s counts %s", what, name, f.counts(name, `call="mail"`, "duty_held", "oldest_owed"))
	}
}

func (f *full) reports(what string, a *fullAgent) (said string) {
	began := time.Now()
	operator := filepath.Join(f.t.TempDir(), "operator")
	if err := os.WriteFile(operator, []byte(f.operatorToken(f.t)), 0o600); err != nil {
		f.t.Fatal(err)
	}
	out, err := exec.CommandContext(f.t.Context(), f.admin, "session", "report", a.id, "--servers", f.hub, "--token-file", operator).CombinedOutput()
	f.t.Logf("REPORT %s: %s after %s, %v: %.2500s", what, a.id, time.Since(began).Round(10*time.Millisecond), err, strings.Join(strings.Fields(string(out)), " "))
	return string(out)
}

func (f *full) sendsEach(agents []*fullAgent, n int) {
	for range n {
		for _, a := range agents {
			f.sends("agent", a.batchSession.follows, "", a)
		}
	}
}

func (f *full) sendsWhileAway(agents []*fullAgent, n int) {
	f.t.Helper()
	before := f.copies()
	f.sendsEach(agents, n)
	began := time.Now()
	for {
		counts := f.copies()
		if !slices.ContainsFunc(agents, func(a *fullAgent) bool { return counts[a.id] < before[a.id]+n }) {
			return
		}
		if time.Since(began) > 2*time.Minute {
			f.tellsTheWaiting("fan-out did not write the copies", agents)
			f.t.Fatalf("fan-out did not write %d copies for each of %d agents in %s", n, len(agents), time.Since(began).Round(time.Second))
		}
		testwait.Pause(time.Second)
	}
}

func (f *full) startsAll(agents []*fullAgent) {
	var all sync.WaitGroup
	for _, a := range agents {
		all.Go(func() {
			if err := a.startsNative(); err != nil {
				f.t.Errorf("%s does not start: %v", a.id, err)
			}
		})
	}
	all.Wait()
}

func TestZOldMail(t *testing.T) {
	const few, many = 200, 300
	f := newFull(t, deployedTimesBuild(), loginConnectionsInProduction, projectaccess.MemberFull, 0)
	t.Cleanup(f.report)
	below, above, cut, held, late := f.agentsOf("below", 2), f.agentsOf("above", 3), f.agentsOf("cut", 1), f.agentsOf("held", 1), f.agentsOf("late", 3)
	all, stuck := slices.Concat(below, above, cut, held, late), slices.Concat(above, cut, held)
	stop := make(chan struct{})
	var wait sync.WaitGroup
	t.Cleanup(func() { close(stop); wait.Wait() })
	f.enters("0 all are on legacy")
	f.lives(&wait, stop, all, time.Minute)
	testwait.Pause(10 * time.Second)
	f.enters("1 the Job")
	f.moves("the Job", all)

	f.enters("2 all get two messages, then they are away while more come")
	f.sendsEach(all, 2)
	f.awaitsAll("the first two copies", all, 4*time.Minute)
	held[0].lock.Lock()
	held[0].keepsOpen = true
	held[0].lock.Unlock()
	f.sendsEach(held, 1)
	f.awaitsAll("the copy that is not confirmed", held, time.Minute)
	for _, a := range slices.Concat(below, above, late) {
		a.stops()
	}
	for _, a := range slices.Concat(cut, held) {
		a.cuts()
	}
	f.sendsWhileAway(below, few)
	f.sendsWhileAway(slices.Concat(stuck, late), many)
	f.tellsTheWaiting("before they come back", all)
	had := map[string]int{}
	for _, a := range all {
		had[a.id] = a.given()
	}

	f.enters("3a the one with an unconfirmed message comes back alone, without the reader")
	held[0].offline.Store(false)
	for minute := range 4 {
		testwait.Pause(time.Minute)
		f.tellsTheStuck(fmt.Sprintf("alone, minute %d", minute+1), held, "the read service")
	}
	f.reports("one message is not confirmed, without the reader", held[0])

	f.enters("3b the others come back without the reader")
	cut[0].offline.Store(false)
	f.startsAll(slices.Concat(below, above))
	f.awaitsAll("200 copies without the reader", below, 2*time.Minute)
	for minute := range 6 {
		testwait.Pause(time.Minute)
		f.tellsTheStuck(fmt.Sprintf("minute %d without the reader", minute+1), stuck, "the read service")
		if minute == 1 {
			f.sendsEach(stuck, 5)
		}
		if minute == 0 || minute == 5 {
			for _, a := range []*fullAgent{below[0], above[0], cut[0]} {
				f.reports(fmt.Sprintf("minute %d without the reader", minute+1), a)
			}
		}
	}
	for _, a := range stuck {
		if got := a.given() - had[a.id]; got > 0 {
			t.Errorf("RESULT 300 copies without the reader: %s was given %d of them, so it does not stop", a.id, got)
		} else {
			t.Logf("RESULT 300 copies without the reader: %s was given none of them and misses %d after 6 minutes", a.id, a.hasAllUpTo(f.end()))
		}
	}
	f.enters("4 a new start without the reader")
	end := f.end()
	above[0].stops()
	f.startsAll(above[:1])
	f.waitsFor("a new start without the reader", above[0], end, 90*time.Second)

	f.enters("5 the reader is switched on")
	f.reports("its program does not run", late[0])
	f.makesTheReader()
	f.startsReads("the read service with the reader", fullOldMail)
	f.awaitsAll("the stuck agents once the reader runs", stuck, 5*time.Minute)
	f.enters("6 later ones come back with the reader")
	f.startsAll(late)
	f.awaitsAll("300 copies with the reader", late, 3*time.Minute)
	f.reports("the reader runs, and one message is not confirmed", held[0])
	held[0].lock.Lock()
	open := held[0].open
	held[0].keepsOpen, held[0].open = false, nil
	held[0].lock.Unlock()
	for _, answer := range open {
		answer()
	}
	for minute := range 4 {
		f.tellsTheStuck(fmt.Sprintf("with the reader, minute %d", minute), slices.Concat(stuck, late), "the read service", "the read service with the reader")
		testwait.Pause(time.Minute)
	}
	f.reports("at the end, with the reader", above[0])
	f.judges("200 copies, without the reader", below)
	f.judges("300 copies, stuck until the reader ran", stuck)
	f.judges("300 copies, with the reader from the start", late)
}

func TestZOldMailReports(t *testing.T) {
	f := newFull(t, deployedTimesBuild(), loginConnectionsInProduction, projectaccess.MemberFull, 0)
	t.Cleanup(f.report)
	few, many, held, away := f.agentsOf("few", 1)[0], f.agentsOf("many", 1)[0], f.agentsOf("held", 1)[0], f.agentsOf("away", 1)[0]
	all := []*fullAgent{few, many, held, away}
	stop := make(chan struct{})
	var wait sync.WaitGroup
	t.Cleanup(func() { close(stop); wait.Wait() })
	f.enters("0 all are on legacy")
	f.lives(&wait, stop, all, time.Minute)
	testwait.Pause(75 * time.Second)
	if said := f.reports("before the move", few); strings.Contains(said, "refused the operator") {
		t.Fatal("the hub refuses this token too")
	}
	f.enters("1 the Job")
	f.moves("the Job", all)
	f.enters("2 away while mail comes")
	f.sendsEach(all, 2)
	f.awaitsAll("the first two copies", all, 4*time.Minute)
	f.reports("healthy, nothing waits", many)
	held.lock.Lock()
	held.keepsOpen = true
	held.lock.Unlock()
	f.sendsEach([]*fullAgent{held}, 1)
	f.awaitsAll("the copy that is not confirmed", []*fullAgent{held}, time.Minute)
	f.reports("healthy, one message is not confirmed", held)
	for _, a := range []*fullAgent{few, many, away} {
		a.stops()
	}
	held.cuts()
	f.sendsWhileAway([]*fullAgent{few}, 200)
	f.sendsWhileAway([]*fullAgent{many, held, away}, 300)
	f.enters("3 three come back without the reader")
	held.offline.Store(false)
	f.startsAll([]*fullAgent{few, many})
	f.awaitsAll("200 copies without the reader", []*fullAgent{few}, 2*time.Minute)
	for minute := range 5 {
		testwait.Pause(time.Minute)
		f.tellsTheStuck(fmt.Sprintf("minute %d without the reader", minute+1), []*fullAgent{many, held}, "the read service")
		if minute == 0 || minute == 4 {
			f.reports(fmt.Sprintf("200 waited, all came, minute %d", minute+1), few)
			f.reports(fmt.Sprintf("300 wait, stuck, minute %d", minute+1), many)
			f.reports(fmt.Sprintf("300 wait, stuck, one message is not confirmed, minute %d", minute+1), held)
			f.reports(fmt.Sprintf("300 wait, its program does not run, minute %d", minute+1), away)
		}
	}
	f.enters("4 the reader is switched on")
	f.makesTheReader()
	f.startsReads("the read service with the reader", fullOldMail)
	f.awaitsAll("the stuck one once the reader runs", []*fullAgent{many}, 3*time.Minute)
	testwait.Pause(time.Minute)
	f.reports("with the reader, all came", many)
	f.reports("with the reader, its program leaves 16 messages unanswered", held)
	f.reports("with the reader, its program does not run", away)
}
