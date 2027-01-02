//go:build natslive

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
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
	"github.com/sjawhar/envoy/internal/testnats/ownmail"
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

const servicesListed = "catchup-store/-/*=" + readAccount + " catchup-answer/-/*=" + readAccount + " fanout/-/*=" + fanoutAccount + " fanout-answer/-/*=" + fanoutAccount

type envoy struct {
	admin       *nats.Conn
	js          nats.JetStreamContext
	urls        []string
	services    string
	records     string
	login       natscallout.Settings
	signsIn     natscallout.Deps
	loginLog    *logtest.Buffer
	readingLog  *logtest.Buffer
	stopReading func()
}

func startEnvoy(t *testing.T) *envoy {
	t.Helper()
	return startEnvoyWith(t, servicesListed, `{"everyone":{"follow":["notifications.>"]}}`, onNewServers)
}

func startEnvoyWith(t *testing.T, services, records string, decide natscallout.DecideFunc) *envoy {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, admin := testnats.User(t)
	cluster := testnats.StartClusterWithCallout(t, 3, keys, testnats.StaticUser{NKey: admin, Publish: []string{">"}, Subscribe: []string{">"}})
	e := &envoy{urls: cluster.URLs(), services: services, records: filepath.Join(t.TempDir(), "program-records.json"), loginLog: &logtest.Buffer{}, readingLog: &logtest.Buffer{}}
	e.writesRecords(t, records)
	var err error
	if e.admin, err = testnats.ConnectSeed(t, cluster.URL(), adminSeed); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.admin.Close)
	if e.js, err = e.admin.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	e.makesTheStores(t)
	e.letsIn(t, keys, decide)
	e.startsFanOut(t)
	e.comparesTheLists(t)
	logsWhenFailed(t, "the read service", e.readingLog)
	e.stopReading = e.startsTheReadService(t, clock.Real())
	return e
}

func (e *envoy) makesTheStores(t *testing.T) {
	t.Helper()
	ownmail.CreateStores(t, e.admin, privateProject)
	for _, reader := range topology.FanoutReaders() {
		if _, err := e.js.AddConsumer(reader.Stream, &reader.Consumer.Config, nats.Context(testnats.Context(t))); err != nil {
			t.Fatalf("make the reader %s of %s: %v", reader.Consumer.Config.Durable, reader.Stream, err)
		}
	}
	oldMail := topology.CatchupOldMail().Config
	if _, err := e.js.AddConsumer(native.MailboxStream, &oldMail, nats.Context(testnats.Context(t))); err != nil {
		t.Fatalf("make the reader of old mail: %v", err)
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

func (e *envoy) writesRecords(t *testing.T, text string) {
	t.Helper()
	written := e.records + ".new"
	if err := os.WriteFile(written, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(written, e.records); err != nil {
		t.Fatal(err)
	}
}

func serviceCaller(_ context.Context, token string) (identity.Caller, error) {
	account, issued, expires, err := accountOf(token)
	if lead := time.Until(issued); lead > 0 {
		issued, expires = issued.Add(-lead), expires.Add(-lead)
	}
	return identity.Caller{Account: identity.Account{Kind: "kubernetes", Address: account}, IssuedAt: issued, Expiry: expires}, err
}

func (e *envoy) letsIn(t *testing.T, keys testnats.CalloutKeys, decide natscallout.DecideFunc) {
	t.Helper()
	services, err := config.ParseNATSServices(e.services, boot.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	protected, err := calloutinventory.Of(services, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	seed := func(name, text string) string {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	label, err := natscallout.NewLabel(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	e.login = natscallout.Settings{
		URLs: e.urls, SeedFile: seed("service", keys.ServiceSeed), IssuerSeedFile: seed("issuer", keys.IssuerSeed), XKeySeedFile: seed("xkey", keys.XKeySeed),
		Services: services, Protected: protected,
		Programs:           &natscallout.Programs{AgentAccounts: []identity.Account{{Kind: "kubernetes", Address: agentAccount}}},
		ProgramRecordsFile: e.records,
	}
	e.signsIn = natscallout.Deps{
		ServiceToken: serviceCaller, Ended: func(context.Context, string, string, time.Time) (bool, error) { return false, nil },
		Label: func() (func(kind, id string) string, natscallout.ReadResult) { return label, natscallout.ReadOK },
		Log:   slog.New(slog.NewTextHandler(e.loginLog, nil)), Metrics: natscallout.NewMetrics(metrics.New()),
	}
	auth, err := natscallout.StartDeciding(t.Context(), e.login, e.signsIn, decide)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(auth.Close)
	if err := auth.Ready(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	logsWhenFailed(t, "the login", e.loginLog)
}

func logsWhenFailed(t *testing.T, who string, log fmt.Stringer) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s logged:\n%s", who, log)
		}
	})
}

func (e *envoy) startsFanOut(t *testing.T) {
	t.Helper()
	_, token := testnatscallout.ServiceToken(t, fanoutAccount, time.Now())
	log := &logtest.Buffer{}
	logsWhenFailed(t, "fan-out", log)
	values := service.Values{LogURLs: e.urls, TokenFile: token, QuietCopies: 1}
	fanout := service.New(values, slog.New(slog.NewJSONHandler(log, nil)), clock.Real(), service.Copying(values))
	ownmail.Run(t, "fan-out", fanout.Run, fanout.Handler())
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
	done, err := stores.EncodeCompared(stores.Compared{LogID: loss.StreamID + "." + loss.Value, RecordsID: ownmail.StreamID("KV_" + topology.SessionRecordsBucket)})
	if err != nil {
		t.Fatal(err)
	}
	duty, err := stores.EncodeDuty(stores.Duty{Holder: strings.Repeat("a", 32), Since: 1, DoneFor: done, FirstSeen: done})
	if err != nil {
		t.Fatal(err)
	}
	ownmail.Put(t, e.admin, topology.SessionRecordsBucket, "duty.lists", duty)
}

func (e *envoy) startsTheReadService(t *testing.T, c clock.Clock) (stop func()) {
	t.Helper()
	reads := e.readService(t, c)
	return ownmail.Run(t, "the read service", reads.Run, reads.Handler())
}

func (e *envoy) readService(t *testing.T, c clock.Clock) *catchup.Service {
	t.Helper()
	_, token := testnatscallout.ServiceToken(t, readAccount, c.Now())
	return catchup.New(catchup.Values{
		NATSURLs: e.urls, TokenFile: token, OldMailBytes: 1 << 30, ProgramRecordsFile: e.records,
	}, slog.New(slog.NewJSONHandler(e.readingLog, nil)), c)
}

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
	readers := func() int {
		return strings.Count(e.readingLog.String(), `"msg":"catch-up holds a duty","duty":"backlog"`)
	}
	before := readers()
	e.stopReading = e.startsTheReadService(t, clocktest.Ahead(clock.Real(), d))
	testwait.Eventually(t, "the new read service to read old mail", func() bool { return readers() > before })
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
