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
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/calloutinventory"
	"github.com/sjawhar/envoy/internal/testnats/ownmail/mailservices"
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

type envoy struct {
	admin       *nats.Conn
	js          nats.JetStreamContext
	urls        []string
	stopReading func()
}

func startEnvoy(t *testing.T) *envoy {
	t.Helper()
	return startEnvoyAfter(t, func(*envoy) {})
}

func startEnvoyAfter(t *testing.T, beforeReading func(e *envoy)) *envoy {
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
	e.letsIn(t, keys)
	_, fanOut := testnatscallout.ServiceToken(t, fanoutAccount, time.Now())
	_, reads := testnatscallout.ServiceToken(t, readAccount, time.Now())
	e.stopReading = mailservices.Start(t, mailservices.Settings{Servers: e.urls, Admin: e.admin, FanOutToken: fanOut, ReadToken: reads, BeforeReading: func() { beforeReading(e) }}, privateProject)
	return e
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
	label, err := natscallout.NewLabel(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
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
		Ended: func(context.Context, string, string, time.Time) (bool, error) { return false, nil },
		Label: func() (func(kind, id string) string, natscallout.ReadResult) { return label, natscallout.ReadOK },
		Log:   slog.New(slog.NewTextHandler(log, nil)), Metrics: natscallout.NewMetrics(metrics.New()),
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
	synced, kept := e.lastListOfPrivateProjects(t)
	if _, err := kvpublish.Update(testnats.Context(t), e.admin, synced, []byte(time.Now().Add(d).UTC().Format(time.RFC3339)), kept); err != nil {
		t.Fatal(err)
	}
	e.readsAnew(t, clocktest.Ahead(clock.Real(), d))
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

func (e *envoy) forgetsWhatIsPrivate(t *testing.T) {
	t.Helper()
	synced, kept := e.lastListOfPrivateProjects(t)
	if err := kvpublish.Delete(testnats.Context(t), e.admin, synced, kept); err != nil {
		t.Fatal(err)
	}
}

func (e *envoy) lastListOfPrivateProjects(t *testing.T) (key string, revision uint64) {
	t.Helper()
	key = "$KV." + topology.PrivateProjectsBucket + "." + bus.PrivateProjectsSyncedKey
	kept, err := e.js.GetLastMsg("KV_"+topology.PrivateProjectsBucket, key)
	if err != nil {
		t.Fatal(err)
	}
	return key, kept.Sequence
}

func (e *envoy) readsAnew(t *testing.T, c clock.Clock) {
	t.Helper()
	_, token := testnatscallout.ServiceToken(t, readAccount, c.Now())
	e.stopReading = mailservices.Read(t, e.urls, token, c)
}

func (e *envoy) comments(t *testing.T, project, text string) {
	t.Helper()
	event := fmt.Sprintf(`{"id":1,"type":"comment.created","issue_key":"%[1]s-4","project":"%[1]s","actor":{"kind":"user","id":"ada"},"payload":{}}`, project)
	e.sends(t, "dispatch", contracts.DispatchIssueSubject(project, project+"-4", "comment.created"), text, event)
}

func (e *envoy) sends(t *testing.T, source, subject, text, event string) {
	t.Helper()
	envelope, err := json.Marshal(map[string]any{
		"event_id": "e-" + text, "source": source, "source_event_id": "s-" + text, "topic": subject, "dedupe_key": "d-" + text, "trace_id": "t-" + text,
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

func (e *envoy) changesOfTheList(t *testing.T, program string) uint64 {
	t.Helper()
	subject := native.SessionListPrefix + program
	info, err := e.js.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatal(err)
	}
	return info.State.Subjects[subject]
}

func (e *envoy) listOf(t *testing.T, program string) []string {
	t.Helper()
	last, err := e.js.GetLastMsg(bus.Stream, native.SessionListPrefix+program)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := listentry.Decode(last.Header, last.Data)
	if err != nil {
		t.Fatalf("the list of %s is %q (%v)", program, last.Data, err)
	}
	return entry.List.Topics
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
