//go:build natslive

package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/programclient"
	"github.com/sjawhar/envoy/publish"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/topology"
)

const (
	dispatchAccount = "system:serviceaccount:example-ns:example-dispatch"
	dispatchMachine = "dispatch-stg"

	reportTopic = native.ProgramTopicPrefix + "billing.reports"
	oneIssue    = "notifications.dispatch.issue.ACME-4.>"

	rightEndsWithin = 15 * time.Minute
)

type programLogins struct {
	areShort, outlastARight atomic.Bool
}

func (l *programLogins) decide(ctx context.Context, deps natscallout.Deps, services []config.NATSService, request natscallout.Request) (natscallout.Decision, error) {
	decision, err := natscallout.Decide(ctx, deps, services, request)
	if request.User != natscred.ProgramUser {
		return decision, err
	}
	if err != nil {
		decision, err = onNewServers(ctx, deps, services, request)
	}
	if decision.Expires.Sub(request.Received) > rightEndsWithin {
		l.outlastARight.Store(true)
	}
	if err == nil && l.areShort.Load() {
		decision.Expires = request.Received.Add(3 * time.Second)
	}
	return decision, err
}

func recordsWith(t *testing.T, first []byte, rights map[string][]string) string {
	t.Helper()
	record := map[string]any{"issuer": testIssuer, "account": programAccounts + "reports"}
	for part, topics := range rights {
		record[part] = topics
	}
	file := map[string]any{}
	if err := json.Unmarshal(first, &file); err != nil {
		t.Fatal(err)
	}
	file["programs"] = []any{record}
	text, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func (e *envoy) hears(t *testing.T, records, says string) {
	t.Helper()
	heard := func(log *logtest.Buffer) int { return strings.Count(log.String(), says) }
	login, reading := heard(e.loginLog), heard(e.readingLog)
	e.writesRecords(t, records)
	testwait.Eventually(t, "the login and the read service to say "+says, func() bool { return heard(e.loginLog) > login && heard(e.readingLog) > reading })
}

func (e *envoy) takes(t *testing.T, records string) {
	t.Helper()
	e.hears(t, records, "the changed file counts from now on")
}

func (e *envoy) asDispatch(t *testing.T) *envoy {
	t.Helper()
	token, _ := testnatscallout.ServiceToken(t, dispatchAccount, time.Now())
	conn, err := nats.Connect(strings.Join(e.urls, ","), nats.UserInfo(natscred.ServiceUser, token), nats.Timeout(testwait.UntilGiveUp(t)),
		nats.CustomInboxPrefix(natsgrant.DispatchOutboxInbox(dispatchMachine)))
	if err != nil {
		t.Fatalf("Dispatch does not get in with its first record: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return &envoy{admin: conn, js: js}
}

func (e *envoy) asReports(t *testing.T) *programclient.Client {
	t.Helper()
	client, err := programclient.Connect(e.urls, natscred.ServiceFile(tokenFile(t, programAccounts+"reports"), natscred.ServiceTokenFileEnvVar), nats.Timeout(testwait.UntilGiveUp(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func report(t *testing.T, text string) publish.ProgramMessage {
	t.Helper()
	made, err := publish.NewProgramMessage(listenerwire.Envelope{
		EventID: "e-" + text, Source: "program", SourceEventID: "s-" + text, Topic: reportTopic, DedupeKey: "d-" + text,
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: text, TraceID: "t-" + text,
	})
	if err != nil {
		t.Fatal(err)
	}
	return made
}

func publishes(t *testing.T, client *programclient.Client, message publish.ProgramMessage) (err error) {
	t.Helper()
	testwait.Eventually(t, "Envoy to take or to refuse the program's message", func() bool {
		_, err = client.Publish(t.Context(), message)
		_, isOpen := errors.AsType[*publish.Outage](err)
		return !isOpen
	})
	return err
}

func isOutsideItsRights(err error) bool {
	refused, is := errors.AsType[*publish.Refused](err)
	return is && refused.Reason == publish.ReasonOutsideGrant
}

func TestAProgramGetsARightByAChangeOfSettings(t *testing.T) {
	t.Parallel()
	first, err := natsgrant.FirstProgramRecords(natslayout.StoreAccountWords())
	if err != nil {
		t.Fatal(err)
	}
	logins := &programLogins{}
	e := startEnvoyWith(t, servicesListed+" dispatch/"+dispatchMachine+"/*="+dispatchAccount, string(first), logins.decide)

	watch, reports := newReceiver(t, "watch"), newReceiver(t, "reports")
	gets := func(p *receiver, text string) {
		t.Helper()
		p.awaits(t, text, func() bool { return len(p.of("e-"+text)) == 1 })
	}
	e.startsFollowing(t, watch, everyIssue, reportTopic)
	following := e.startsFollowing(t, reports, everyIssue)

	dispatch := e.asDispatch(t)
	dispatch.comments(t, "ACME", "from-dispatch")
	gets(watch, "from-dispatch")
	gets(reports, "from-dispatch")
	if _, err := kvpublish.Update(testnats.Context(t), dispatch.admin, "$KV."+topology.PrivateProjectsBucket+".LEDGER", []byte("124 committed"), 0); err != nil {
		t.Errorf("Dispatch cannot say that a project is private: %v", err)
	}

	if err := publishes(t, e.asReports(t), report(t, "too-early")); !isOutsideItsRights(err) {
		t.Fatalf("a program without a record publishes, and gets %v", err)
	}

	recorded := recordsWith(t, first, map[string][]string{"publish": {reportTopic}})
	e.takes(t, recorded)
	client := e.asReports(t)
	if err := publishes(t, client, report(t, "allowed")); err != nil {
		t.Fatalf("with its record the program's message is refused: %v", err)
	}
	gets(watch, "allowed")

	following.stops(t)
	following = e.startsFollowing(t, reports, everyIssue, reportTopic)
	dispatch.comments(t, "ACME", "after-the-change")
	gets(reports, "after-the-change")
	if err := publishes(t, client, report(t, "followed")); err != nil {
		t.Fatal(err)
	}
	gets(reports, "followed")

	for name, row := range map[string]struct {
		rights map[string][]string
		reason string
	}{
		"publishes to an agent":           {map[string][]string{"publish": {"notifications.agent.ses_a"}}, "a program publishes only under " + native.ProgramTopicPrefix},
		"reads with a consumer":           {map[string][]string{"consumers": {reportTopic}}, "a program gets no consumer of its own; it follows the topic"},
		"follows a private project":       {map[string][]string{"follow": {"private." + privateProject + ".>"}}, "it belongs to a private project"},
		"publishes for a private project": {map[string][]string{"publish": {"private." + privateProject + ".notifications.team.program.billing"}}, "it belongs to a private project"},
	} {
		wrong := &envoy{urls: e.urls, records: filepath.Join(t.TempDir(), "wrong.json"), readingLog: &logtest.Buffer{}}
		wrong.writesRecords(t, recordsWith(t, first, row.rights))
		settings, deps := e.login, e.signsIn
		settings.ProgramRecordsFile = wrong.records
		deps.Log, deps.Metrics = slog.New(slog.DiscardHandler), natscallout.NewMetrics(metrics.New())
		login, err := natscallout.Start(t.Context(), settings, deps)
		if err == nil {
			login.Close()
		}
		if err == nil || !strings.Contains(err.Error(), row.reason) {
			t.Errorf("%s: a login starts with the record: %v, want %q", name, err, row.reason)
		}
		if err := wrong.readService(t, clock.Real()).Run(testnats.Context(t)); err == nil || !strings.Contains(err.Error(), row.reason) {
			t.Errorf("%s: a read service runs with the record: %v, want %q", name, err, row.reason)
		}
	}

	e.hears(t, recordsWith(t, first, map[string][]string{"publish": {"notifications.agent.ses_a"}}), "the file cannot be used")
	logins.areShort.Store(true)
	client = e.asReports(t)
	if err := publishes(t, client, report(t, "with-a-wrong-file")); err != nil {
		t.Errorf("a wrong file takes the program's right: %v", err)
	}

	e.takes(t, recordsWith(t, first, map[string][]string{"follow": {oneIssue}, "publish": {reportTopic}}))
	following.stops(t)
	e.startsFollowing(t, reports, oneIssue).stops(t)
	dispatch.comments(t, "ACME", "while-it-was-away")
	e.startsFollowing(t, reports, oneIssue, reportTopic).says(t, reportTopic+": Envoy's settings do not let this program follow it")
	if err := publishes(t, client, report(t, "no-longer-followed")); err != nil {
		t.Errorf("the program loses its right to publish with the one to follow: %v", err)
	}
	gets(watch, "no-longer-followed")
	gets(reports, "while-it-was-away")
	dispatch.comments(t, "ACME", "at-the-end")
	gets(reports, "at-the-end")
	if heard := len(reports.of("e-no-longer-followed")); heard != 0 {
		t.Errorf("a program hears %d messages of a topic that its record took back", heard)
	}

	e.takes(t, recordsWith(t, first, map[string][]string{"follow": {everyIssue}}))
	late := report(t, "late")
	testwait.Eventually(t, "the right to publish to end at a later sign-in of the program", func() bool { return isOutsideItsRights(publishes(t, client, late)) })
	logins.areShort.Store(false)
	if logins.outlastARight.Load() {
		t.Errorf("a program can stay signed in for more than %s, and a right that it lost with it", rightEndsWithin)
	}
}
