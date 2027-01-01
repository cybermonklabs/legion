package cistore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
)

const (
	verdictApp = 5341240
	otherApp   = 5341243
	actionsApp = 15368

	verdictSecret = "s"
	verdictHead   = "abcdef1234567890abcdef1234567890abcdef12"

	buildSuite = 900

	verdictOwner  = "acme"
	verdictMarker = "marker: published once the summary passes ended"
)

var verdictRepos atomic.Int32

var processLog = func() *logtest.Buffer {
	written := &logtest.Buffer{}
	log.SetOutput(io.MultiWriter(log.Writer(), written))
	return written
}()

type verdictDeployment struct {
	t         *testing.T
	repo      string
	client    *bus.Client
	fake      *clocktest.Fake
	listeners []*verdictListener
}

func newVerdictDeployment(t *testing.T) *verdictDeployment {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	t.Cleanup(client.Close)
	fake := clocktest.New(time.Date(2026, 11, 20, 3, 0, 0, 0, time.UTC))
	t.Cleanup(func() { fake.Advance(time.Hour) })
	return &verdictDeployment{t: t, repo: fmt.Sprintf("widgets-%d", verdictRepos.Add(1)), client: client, fake: fake}
}

func (d *verdictDeployment) subject() string {
	return contracts.GithubSubject(verdictOwner, d.repo, "pr.42.checks")
}

func (d *verdictDeployment) logged() string {
	d.t.Helper()
	repository := verdictOwner + "/" + d.repo
	var lines strings.Builder
	for line := range strings.Lines(processLog.String()) {
		if strings.Contains(line, "repo="+repository+" ") || strings.Contains(line, fmt.Sprintf("repository=%q", repository)) {
			lines.WriteString(line)
		}
	}
	if lines.Len() == 0 {
		d.t.Fatalf("the process's log names %s in no line, want one of each delivery the listener served", repository)
	}
	return lines.String()
}

type verdictListener struct {
	t          *testing.T
	deployment *verdictDeployment
	handler    func(event, body string)
	store      *cistore.Store
	loopStart  time.Time
	messages   chan *nats.Msg
}

func newVerdictListener(t *testing.T) *verdictListener {
	t.Helper()
	return verdictListenerOn(newVerdictDeployment(t), fmt.Sprint(verdictApp))
}

func verdictListenerOn(d *verdictDeployment, verdictAppID string) *verdictListener {
	t := d.t
	t.Helper()
	store := openListener(t, d.client.Conn, cistore.WithClock(d.fake))
	loop, endLoop := context.WithCancel(t.Context())
	t.Cleanup(endLoop)
	loopStart := d.fake.Now()
	cistore.StartSummaryLoop(loop, store, d.client, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("e2e"))
	started := 1
	for _, other := range d.listeners {
		if other.loopStart.Equal(loopStart) {
			started++
		}
	}
	d.fake.AwaitArmedCountAt(t, fmt.Sprintf("the first pass of each of the %d summary loops started at %s", started, loopStart.Format(time.RFC3339Nano)), loopStart.Add(loopTick), started)
	messages := make(chan *nats.Msg, 64)
	sub, err := d.client.Conn.ChanSubscribe(d.subject(), messages)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	handler := webhook.GitHubHandler(verdictSecret, "@legion", verdictAppID, d.client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	deliveries := 0
	l := &verdictListener{t: t, deployment: d, store: store, loopStart: loopStart, messages: messages, handler: func(event, body string) {
		t.Helper()
		deliveries++
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("d-verdict-%s-%d", verdictAppID, deliveries))
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-Hub-Signature-256", sign(verdictSecret, []byte(body)))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != 200 {
			t.Fatalf("handler status = %d, body=%s", rr.Code, rr.Body.String())
		}
	}}
	d.listeners = append(d.listeners, l)
	return l
}

func (d *verdictDeployment) pastDebounce() time.Time {
	return d.fake.Now().Add(loopDebounce + loopTick)
}

func (d *verdictDeployment) cached() {
	d.t.Helper()
	key := cistore.Key(verdictOwner, d.repo, "42", verdictHead)
	for _, l := range d.listeners {
		awaitCachedAsStored(d.t, l.store, d.client.Conn, key)
	}
}

func (l *verdictListener) repository() string {
	return fmt.Sprintf(`{"name": %q, "owner": {"login": %q}, "full_name": %q}`, l.deployment.repo, verdictOwner, verdictOwner+"/"+l.deployment.repo)
}

func (l *verdictListener) run(id int, name, conclusion string, app int) {
	l.t.Helper()
	l.handler("check_run", fmt.Sprintf(`{
		"action": "completed",
		"check_run": {"id": %d, "name": %q, "status": "completed", "conclusion": %q, "completed_at": "2026-11-20T03:00:00Z",
			"head_sha": %q, "app": {"id": %d}, "check_suite": {"id": %d}, "pull_requests": [{"number": 42}]},
		"repository": %s
	}`, id, name, conclusion, verdictHead, app, buildSuite, l.repository()))
}

func (l *verdictListener) suite(id int, action, status, conclusion string, app int) {
	l.t.Helper()
	runs := 0
	if id == buildSuite {
		runs = 1
	}
	l.handler("check_suite", fmt.Sprintf(`{
		"action": %q,
		"check_suite": {"id": %d, "status": %q, "conclusion": %q, "updated_at": "2026-11-20T03:00:00Z",
			"head_sha": %q, "app": {"id": %d}, "latest_check_runs_count": %d, "pull_requests": [{"number": 42}]},
		"repository": %s
	}`, action, id, status, conclusion, verdictHead, app, runs, l.repository()))
}

func (l *verdictListener) suiteWithoutApp(id int, action, status, conclusion string) {
	l.t.Helper()
	l.handler("check_suite", fmt.Sprintf(`{
		"action": %q,
		"check_suite": {"id": %d, "status": %q, "conclusion": %q, "updated_at": "2026-11-20T03:00:00Z",
			"head_sha": %q, "latest_check_runs_count": 0, "pull_requests": [{"number": 42}]},
		"repository": %s
	}`, action, id, status, conclusion, verdictHead, l.repository()))
}

func (l *verdictListener) recorded(id int, status, app string) {
	l.t.Helper()
	if _, err := l.store.RecordSuite(l.t.Context(), contracts.CIObservation{
		Owner: verdictOwner, Repo: l.deployment.repo, Number: "42", SHA: verdictHead,
		AppID: app, SuiteID: fmt.Sprint(id), Status: status, ObservedAt: "2026-11-20T02:00:00Z",
	}); err != nil {
		l.t.Fatalf("record suite %d: %v", id, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestASuiteWithNoAppIDStillHoldsTheHead(t *testing.T) {
	t.Parallel()
	l := newVerdictListener(t)
	l.recorded(820, "queued", "")
	l.suite(900, "completed", "completed", "success", actionsApp)
	l.run(1, "build", "success", actionsApp)
	if settled, ok := l.settledByDebounce(); ok {
		t.Fatalf("the head settled as %+v while a suite naming no App was queued, want it held", settled)
	}
	if strings.Contains(l.deployment.logged(), "ci: left out the verdict App's own check suite") {
		t.Fatalf("the listener left a suite naming no App out:\n%s", l.deployment.logged())
	}
	l.suiteWithoutApp(820, "completed", "completed", "success")
	l.settlement("a settlement once the suite naming no App completed")
}

func (l *verdictListener) settledByDebounce() (cistore.Summary, bool) {
	t, d := l.t, l.deployment
	t.Helper()
	d.cached()
	until := d.pastDebounce()
	testwait.Until(t, fmt.Sprintf("each of the %d summary loops parked with the fake at %s, or a message on the subscription", len(d.listeners), until.Format(time.RFC3339Nano)), func() (string, bool) {
		if len(l.messages) > 0 {
			return "a message reached the subscription", true
		}
		there := false
		armed, _ := d.fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			switch {
			case len(armed) < len(d.listeners):
				return now, false
			case !armed[0].After(until):
				return armed[0], true
			case now.Before(until):
				return until, true
			default:
				there = true
				return now, false
			}
		})
		return fmt.Sprintf("the fake at %s, %d timers armed at %v", d.fake.Now().Format(time.RFC3339Nano), len(armed), armed), there
	})
	if err := d.client.Conn.Publish(d.subject(), []byte(verdictMarker)); err != nil {
		t.Fatalf("publish the marker: %v", err)
	}
	msg := testwait.Receive(t, "the marker published once every summary loop parked", l.messages)
	if string(msg.Data) == verdictMarker {
		return cistore.Summary{}, false
	}
	return l.decode(msg), true
}

func (l *verdictListener) settlement(what string) cistore.Summary {
	t, d := l.t, l.deployment
	t.Helper()
	until := d.pastDebounce()
	var msg *nats.Msg
	testwait.Until(t, what, func() (string, bool) {
		select {
		case msg = <-l.messages:
			return "a settlement", true
		default:
		}
		armed, _ := d.fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 || armed[0].After(until) {
				return now, false
			}
			return armed[0], true
		})
		return fmt.Sprintf("no settlement with the fake at %s, timers armed at %v, moved up to %s",
			d.fake.Now().Format(time.RFC3339Nano), armed, until.Format(time.RFC3339Nano)), false
	})
	return l.decode(msg)
}

func (l *verdictListener) decode(msg *nats.Msg) cistore.Summary {
	l.t.Helper()
	var env contracts.Envelope
	if err := json.Unmarshal(msg.Data, &env); err != nil {
		l.t.Fatalf("checks envelope not JSON: %v", err)
	}
	var sum cistore.Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		l.t.Fatalf("checks payload not JSON: %v\n%s", err, env.Payload)
	}
	return sum
}

// If this test fails because it is brittle, delete it.
func TestVerdictAppSuiteLeavesTheHeadToSettle(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"requested", "rerequested", "completed"} {
		t.Run(action, func(t *testing.T) {
			l := newVerdictListener(t)
			l.suite(800, action, "queued", "", verdictApp)
			if want := fmt.Sprintf("ci: left out the verdict App's own check suite suite=800 app_id=%d action=%s repo=%s/%s sha=%s pr=42", verdictApp, action, verdictOwner, l.deployment.repo, verdictHead); !strings.Contains(l.deployment.logged(), want) {
				t.Fatalf("the listener logged\n%s\nwant the line %q", l.deployment.logged(), want)
			}
			l.suite(900, "completed", "completed", "success", actionsApp)
			l.run(1, "build", "success", actionsApp)
			settled := l.settlement("a settlement with the verdict App's queued suite at the head")
			if settled.SHA != verdictHead || settled.Passed.Count != 1 || settled.Failed.Count != 0 {
				t.Fatalf("settlement = %+v, want the head settled on its one passing check", settled)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestLegionVerdictRunIsLeftOutOfTheSettlement(t *testing.T) {
	t.Parallel()
	l := newVerdictListener(t)
	l.run(2, checknames.LegionVerdictCheck, "failure", verdictApp)
	l.run(3, checknames.LegionVerdictCheck, "failure", otherApp)
	l.suite(900, "completed", "completed", "success", actionsApp)
	l.run(1, "build", "success", actionsApp)
	settled := l.settlement("a settlement that omits both legion-verdict runs")
	if len(settled.CheckRuns) != 1 || settled.CheckRuns[0].Name != "build" {
		t.Fatalf("the settlement names %+v, want build alone", settled.CheckRuns)
	}
	if settled.Passed.Count != 1 || settled.Failed.Count != 0 {
		t.Fatalf("settlement = %+v, want build passing and nothing failing", settled)
	}
	if want := fmt.Sprintf("ci: left out the verdict App's own legion-verdict run check_run=2 app_id=%d", verdictApp); !strings.Contains(l.deployment.logged(), want) {
		t.Fatalf("the listener logged\n%s\nwant the line %q", l.deployment.logged(), want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnotherAppsIncompleteSuiteHoldsSettlement(t *testing.T) {
	t.Parallel()
	l := newVerdictListener(t)
	l.recorded(810, "queued", fmt.Sprint(actionsApp))
	l.suite(811, "requested", "queued", "", otherApp)
	l.suite(900, "completed", "completed", "success", actionsApp)
	l.run(1, "build", "success", actionsApp)
	if settled, ok := l.settledByDebounce(); ok {
		t.Fatalf("the head settled as %+v while GitHub Actions' suite was queued, want it held", settled)
	}
	if strings.Contains(l.deployment.logged(), "ci: left out the verdict App's own check suite") {
		t.Fatalf("the listener left another App's suite out:\n%s", l.deployment.logged())
	}
	l.suite(810, "completed", "completed", "success", actionsApp)
	l.settlement("a settlement once GitHub Actions' suite completed")
}

// If this test fails because it is brittle, delete it.
func TestAVerdictAppSuiteRecordedBeforeTheSettingDoesNotHoldTheHead(t *testing.T) {
	t.Parallel()
	d := newVerdictDeployment(t)
	before := verdictListenerOn(d, "")
	before.recorded(800, "queued", fmt.Sprint(verdictApp))

	after := verdictListenerOn(d, fmt.Sprint(verdictApp))
	after.suite(800, "completed", "completed", "success", verdictApp)
	if !strings.Contains(d.logged(), "ci: left out the verdict App's own check suite suite=800") {
		t.Fatalf("the listener with the setting logged\n%s\nwant the verdict App's completed suite left out", d.logged())
	}
	after.suite(900, "completed", "completed", "success", actionsApp)
	after.run(1, "build", "success", actionsApp)
	settled := after.settlement("a settlement, which the verdict App's suite recorded before the setting must not hold")
	if settled.SHA != verdictHead || settled.Passed.Count != 1 || settled.Failed.Count != 0 {
		t.Fatalf("settlement = %+v, want the head settled on its one passing check", settled)
	}
}

func TestAnotherAppsSuiteRecordedBeforeTheSettingStillHoldsTheHead(t *testing.T) {
	t.Parallel()
	d := newVerdictDeployment(t)
	before := verdictListenerOn(d, "")
	before.recorded(810, "queued", fmt.Sprint(actionsApp))

	after := verdictListenerOn(d, fmt.Sprint(verdictApp))
	after.suite(900, "completed", "completed", "success", actionsApp)
	after.run(1, "build", "success", actionsApp)
	if settled, ok := after.settledByDebounce(); ok {
		t.Fatalf("the head settled as %+v while GitHub Actions' suite recorded before the setting was queued, want it held", settled)
	}
	after.suite(810, "completed", "completed", "success", actionsApp)
	after.settlement("a settlement once GitHub Actions' suite completed")
}
