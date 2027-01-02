//go:build natslive

package main

import (
	"context"
	"encoding/base64"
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
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/calloutinventory"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/topology"
)

const (
	readAccount   = "system:serviceaccount:example-ns:example-read-service"
	fanoutAccount = "system:serviceaccount:example-ns:example-fanout"
	agentAccount  = "system:serviceaccount:example-agents:agent-session"

	privateProject = "OPS"
)

// envoy is the real Envoy of a program: three message servers, the login, fan-out and the read service.
type envoy struct {
	admin       *nats.Conn
	js          nats.JetStreamContext
	urls        []string
	stopReading func()
}

func startEnvoy(t *testing.T) *envoy {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, admin := testnats.User(t)
	cluster := testnats.StartClusterWithCallout(t, 3, keys, testnats.StaticUser{NKey: admin, Publish: []string{">"}, Subscribe: []string{">"}})
	e := &envoy{urls: cluster.URLs()}
	var err error
	if e.admin, err = testnats.ConnectSeed(t, cluster.URL(), adminSeed); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.admin.Close)
	if e.js, err = e.admin.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	e.makesTheStores(t)
	e.letsIn(t, keys)
	e.startsFanOut(t)
	e.comparesTheLists(t)
	e.stopReading = e.startsTheReadService(t, clock.Real())
	return e
}

func (e *envoy) makesTheStores(t *testing.T) {
	t.Helper()
	all := map[string]nats.StreamConfig{
		bus.Stream: {
			Name: bus.Stream, Subjects: slices.Concat(bus.StreamSubjects(), []string{native.SessionListPrefix + ">", native.DeadLetterPrefix + ">"}),
			Storage: nats.FileStorage, Discard: nats.DiscardNew, DenyDelete: true, DenyPurge: true,
		},
		"KV_" + native.TransfersBucket: topology.Store{Bucket: &nats.KeyValueConfig{Bucket: native.TransfersBucket, History: 1, Storage: nats.FileStorage}}.Config(),
	}
	for _, store := range topology.Declared() {
		switch store.Name() {
		case native.MailboxStream, "KV_" + native.FanoutBucket, "KV_" + topology.FanoutLivenessBucket, "KV_" + topology.SessionRecordsBucket,
			"KV_" + topology.PrivateProjectsBucket, "KV_" + topology.PresenceBucket:
			all[store.Name()] = store.Config()
		}
	}
	if len(all) != 8 {
		t.Fatalf("the topology declares %q, and fan-out and the read service need 6 stores of it", slices.Sorted(maps.Keys(all)))
	}
	for name, made := range all {
		made.Replicas, made.MaxBytes = 3, 64<<20
		made.Metadata = maps.Clone(made.Metadata)
		if made.Metadata == nil {
			made.Metadata = map[string]string{}
		}
		made.Metadata[bus.StreamIDMetadataKey] = idOf(name)
		testnats.CreateStreamOn(t, e.admin, made)
	}
	for _, reader := range topology.FanoutReaders() {
		if _, err := e.js.AddConsumer(reader.Stream, &reader.Consumer.Config, nats.Context(testnats.Context(t))); err != nil {
			t.Fatalf("make the reader %s of %s: %v", reader.Consumer.Config.Durable, reader.Stream, err)
		}
	}
	oldMail := topology.CatchupOldMail().Config
	if _, err := e.js.AddConsumer(native.MailboxStream, &oldMail, nats.Context(testnats.Context(t))); err != nil {
		t.Fatalf("make the reader of old mail: %v", err)
	}
	now := time.Now()
	e.puts(t, native.PresenceBucket, native.ReadServiceKey, func() ([]byte, error) {
		return native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now.Add(-time.Second)})
	})
	e.puts(t, topology.PrivateProjectsBucket, privateProject, func() ([]byte, error) { return []byte("123 committed"), nil })
	e.puts(t, topology.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, func() ([]byte, error) { return []byte(now.UTC().Format(time.RFC3339)), nil })
}

func idOf(stream string) string { return "the-" + strings.ToLower(stream) }

func (e *envoy) puts(t *testing.T, bucket, key string, encode func() ([]byte, error)) {
	t.Helper()
	value, err := encode()
	if err == nil {
		_, err = kvpublish.Update(testnats.Context(t), e.admin, "$KV."+bucket+"."+key, value, 0)
	}
	if err != nil {
		t.Fatalf("put %s in %s: %v", key, bucket, err)
	}
}

func accountOf(token string) (string, time.Time, time.Time, error) {
	var claims struct {
		Subject string `json:"sub"`
		Issued  int64  `json:"iat"`
		Expires int64  `json:"exp"`
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", time.Time{}, time.Time{}, errors.New("this is no token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err == nil {
		err = json.Unmarshal(raw, &claims)
	}
	return claims.Subject, time.Unix(claims.Issued, 0), time.Unix(claims.Expires, 0), err
}

func (e *envoy) letsIn(t *testing.T, keys testnats.CalloutKeys) {
	t.Helper()
	entries := fmt.Sprintf("catchup-store/-/*=%[1]s catchup-answer/-/*=%[1]s fanout/-/*=%[2]s fanout-answer/-/*=%[2]s", readAccount, fanoutAccount)
	services, err := config.ParseNATSServices(entries, boot.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	protected, err := calloutinventory.Of(services, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, log := t.TempDir(), &logtest.Buffer{}
	seed := func(name, text string) string {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	auth, err := natscallout.StartDeciding(t.Context(), natscallout.Settings{
		URLs: e.urls, SeedFile: seed("service", keys.ServiceSeed), IssuerSeedFile: seed("issuer", keys.IssuerSeed), XKeySeedFile: seed("xkey", keys.XKeySeed),
		Services: services, Protected: protected,
		Programs: &natscallout.Programs{AgentAccounts: []identity.Account{{Kind: "kubernetes", Address: agentAccount}}},
	}, natscallout.Deps{
		ServiceToken: func(_ context.Context, token string) (identity.Caller, error) {
			account, issued, expires, err := accountOf(token)
			if lead := time.Until(issued); lead > 0 {
				issued, expires = issued.Add(-lead), expires.Add(-lead)
			}
			return identity.Caller{Account: identity.Account{Kind: "kubernetes", Address: account}, IssuedAt: issued, Expiry: expires}, err
		},
		Log: slog.New(slog.NewTextHandler(log, nil)), Metrics: natscallout.NewMetrics(metrics.New()),
	}, onNewServers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(auth.Close)
	if err := auth.Ready(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	logsWhenFailed(t, "the login", log)
}

func logsWhenFailed(t *testing.T, who string, log fmt.Stringer) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s logged:\n%s", who, log)
		}
	})
}

func runs(t *testing.T, who string, run func(ctx context.Context) error, handler http.Handler) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	over := make(chan struct{})
	var ended error
	go func() {
		defer close(over)
		ended = run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, who+" to stop", over)
	})
	testwait.Eventually(t, who+" to be ready", func() bool {
		select {
		case <-over:
			t.Fatalf("%s has stopped: %v", who, ended)
		default:
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return answer.Code == http.StatusOK
	})
	return func() {
		cancel()
		testwait.Receive(t, who+" to stop", over)
	}
}

func (e *envoy) startsFanOut(t *testing.T) {
	t.Helper()
	_, token := testnatscallout.ServiceToken(t, fanoutAccount, time.Now())
	log := &logtest.Buffer{}
	logsWhenFailed(t, "fan-out", log)
	values := service.Values{LogURLs: e.urls, TokenFile: token, QuietCopies: 1}
	fanout := service.New(values, slog.New(slog.NewJSONHandler(log, nil)), clock.Real(), service.Copying(values))
	runs(t, "fan-out", fanout.Run, fanout.Handler())
	for slice := range native.FanoutSlices {
		key, err := native.FanoutPlaceKey(slice)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, fmt.Sprintf("the first place of slice %d", slice), func() bool {
			_, err := e.js.GetLastMsg("KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key)
			return err == nil
		})
	}
}

func (e *envoy) comparesTheLists(t *testing.T) {
	t.Helper()
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := e.js.GetLastMsg("KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key)
	if err != nil {
		t.Fatal(err)
	}
	loss, err := native.DecodeFanoutLoss(kept.Data)
	if err != nil {
		t.Fatal(err)
	}
	e.puts(t, topology.SessionRecordsBucket, "duty.lists", func() ([]byte, error) {
		done, err := stores.EncodeCompared(stores.Compared{LogID: loss.StreamID + "." + loss.Value, RecordsID: idOf("KV_" + topology.SessionRecordsBucket)})
		if err != nil {
			return nil, err
		}
		return stores.EncodeDuty(stores.Duty{Holder: strings.Repeat("a", 32), Since: 1, DoneFor: done, FirstSeen: done})
	})
}

func (e *envoy) startsTheReadService(t *testing.T, c clock.Clock) (stop func()) {
	t.Helper()
	_, token := testnatscallout.ServiceToken(t, readAccount, c.Now())
	log := &logtest.Buffer{}
	logsWhenFailed(t, "the read service", log)
	reads := catchup.New(catchup.Values{NATSURLs: e.urls, TokenFile: token, OldMailBytes: 1 << 30}, slog.New(slog.NewJSONHandler(log, nil)), c)
	return runs(t, "the read service", reads.Run, reads.Handler())
}

// ahead is the real clock with its hands moved on.
type ahead struct {
	clock.Clock
	by time.Duration
}

func (a ahead) Now() time.Time { return a.Clock.Now().Add(a.by) }

func (a ahead) NewTimer(d time.Duration) clock.Timer { return aheadTimer{a.Clock.NewTimer(d), a.by} }

func (a ahead) NewTimerAt(at time.Time) clock.Timer {
	return aheadTimer{a.Clock.NewTimerAt(at.Add(-a.by)), a.by}
}

func (a ahead) AfterFunc(d time.Duration, f func()) clock.Timer {
	return aheadTimer{a.Clock.AfterFunc(d, f), a.by}
}

func (a ahead) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return a.Clock.WithDeadline(ctx, at.Add(-a.by))
}

func (a ahead) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	return a.Clock.WithDeadlineCause(ctx, at.Add(-a.by), cause)
}

type aheadTimer struct {
	clock.Timer
	by time.Duration
}

func (a aheadTimer) ResetAt(at time.Time) bool { return a.Timer.ResetAt(at.Add(-a.by)) }

// passes makes the read service live by a clock that is d ahead, and removes the first stored copies of the program's
// mail, as the message servers do once they are 72 hours old.
func (e *envoy) passes(t *testing.T, d time.Duration, program string, removed int) {
	t.Helper()
	e.stopReading()
	var last uint64
	testwait.Eventually(t, "fan-out to copy the program's mail", func() bool {
		last = 0
		copies := e.mailOf(t, program)
		if len(copies) > removed {
			last = copies[removed]
		}
		return last != 0
	})
	if err := e.js.PurgeStream(native.MailboxStream, &nats.StreamPurgeRequest{Sequence: last}); err != nil {
		t.Fatal(err)
	}
	synced := "$KV." + topology.PrivateProjectsBucket + "." + bus.PrivateProjectsSyncedKey
	kept, err := e.js.GetLastMsg("KV_"+topology.PrivateProjectsBucket, synced)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kvpublish.Update(testnats.Context(t), e.admin, synced, []byte(time.Now().Add(d).UTC().Format(time.RFC3339)), kept.Sequence); err != nil {
		t.Fatal(err)
	}
	e.stopReading = e.startsTheReadService(t, ahead{clock.Real(), d})
}

func (e *envoy) mailOf(t *testing.T, program string) (numbers []uint64) {
	t.Helper()
	info, err := e.js.StreamInfo(native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		if kept, err := e.js.GetMsg(native.MailboxStream, seq); err == nil && strings.HasPrefix(kept.Subject, native.SessionMailboxPrefix+program+".") {
			numbers = append(numbers, seq)
		}
	}
	return numbers
}

// comments stores a comment on an issue of project in Envoy. Its event_id is "e-" and the text.
func (e *envoy) comments(t *testing.T, project, text string) {
	t.Helper()
	subject := contracts.DispatchIssueSubject(project, project+"-4", "comment.created")
	event := fmt.Sprintf(`{"id":1,"type":"comment.created","issue_key":"%[1]s-4","project":"%[1]s","actor":{"kind":"user","id":"ada"},"payload":{}}`, project)
	envelope, err := json.Marshal(map[string]any{
		"event_id": "e-" + text, "source": "dispatch", "source_event_id": "s-" + text, "topic": subject, "dedupe_key": "d-" + text, "trace_id": "t-" + text,
		"issued_at": time.Now().UnixMilli(), "payload_summary": text, "payload": event,
	})
	if err == nil {
		_, err = e.js.Publish(subject, envelope)
	}
	if err != nil {
		t.Fatalf("publish %q: %v", text, err)
	}
}

// forgets removes the record in which Envoy keeps a program's topics and its place. The program's mail stays.
func (e *envoy) forgets(t *testing.T, program string) {
	t.Helper()
	subject := "$KV." + topology.SessionRecordsBucket + ".session." + program
	if _, err := e.js.GetLastMsg("KV_"+topology.SessionRecordsBucket, subject); err != nil {
		t.Fatalf("Envoy keeps no place of %s: %v", program, err)
	}
	if err := e.js.PurgeStream("KV_"+topology.SessionRecordsBucket, &nats.StreamPurgeRequest{Subject: subject}); err != nil {
		t.Fatal(err)
	}
}

func (e *envoy) copiesOf(t *testing.T, program string) []string {
	t.Helper()
	prefix := "$KV." + topology.PresenceBucket + "." + program + "."
	info, err := e.js.StreamInfo("KV_"+topology.PresenceBucket, &nats.StreamInfoRequest{SubjectsFilter: prefix + "*"})
	if err != nil {
		t.Fatal(err)
	}
	var copies []string
	for subject := range info.State.Subjects {
		instance, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(subject, prefix))
		if err != nil {
			t.Fatal(err)
		}
		copies = append(copies, string(instance))
	}
	return copies
}
