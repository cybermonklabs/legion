package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLiveDeliveryFreshnessProjectsErrorsPerRecipient(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"bob", "alice"} {
		t.Run(first+"_first", func(t *testing.T) {
			database := storetest.Open(t)
			seedPeople(t, database, "alice", "bob")
			clock := clocktest.New(noonToday())
			rig := newLiveSocketRig(t, testServerOptions{
				store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			}, nil)
			hub := rig.hubOnClock(clock)
			public := createPlainIssue(t, rig.handler, "OPEN")
			hidden := createPlainIssue(t, rig.handler, "VAULT")
			hideSocketProject(t, rig)
			seedHubSettings(t, database)
			raw := "GitHub 502 retry " + public + " after dispatch://" + hidden + " failed"
			redacted := "GitHub 502 retry " + public + " after failed"
			if err := delivery.RecordReconcileError(t.Context(), database.Pool, raw); err != nil {
				t.Fatalf("persist the bootstrap error: %v", err)
			}
			want := map[string]string{"alice": raw, "bob": redacted}
			clients := map[string]*socketClient{}
			view := timelineRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")
			order := []string{first, "alice"}
			if first == "alice" {
				order[1] = "bob"
			}
			for i, login := range order {
				client := rig.dialBuild(t, "dev", asUser(login))
				clients[login] = client
				client.send(t, deliverySubscribe("timeline", view))
				snapshot := client.snapshot(t, "timeline")
				requireLiveFreshnessBody(t, snapshot.Body, new(want[login]), true, login+" bootstrap snapshot")
				if login == "bob" && strings.Contains(string(snapshot.Body), hidden) {
					t.Fatalf("Bob's actual snapshot body leaked %s: %s", hidden, snapshot.Body)
				}
				if i > 0 {
					requireLiveFreshnessError(t, client, new(want[login]), login+" bootstrap verdict")
				}
				hub.settleConnected(t)
				requireRawLiveFreshness(t, hub, raw)
			}

			pr := hubPR(1, clock.Now().Add(-time.Hour))
			// A pull request whose words are unread shows only to a reader of every project.
			pr.IssueKey, pr.Attribution = &public, &delivery.AttributionInputs{BranchKeys: []string{public}, HeadRepo: &pr.Repo}
			upsertPR(t, database, pr)
			hub.passQuiet(t)
			for _, login := range []string{order[1], order[0]} {
				delta := clients[login].delta(t, "timeline")
				measures, ok := delta.Set["measures"]
				if !ok {
					t.Fatalf("%s's actual timeline delta has no measures: %+v", login, delta)
				}
				requireLiveFreshnessBody(t, measures, new(want[login]), false, login+" timeline delta")
				if login == "bob" && strings.Contains(string(measures), hidden) {
					t.Fatalf("Bob's actual measures delta leaked %s: %s", hidden, measures)
				}
			}

			for _, kind := range []string{deliveryLiveMeasures, deliveryLivePipeline} {
				other := measuresRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")
				if kind == deliveryLivePipeline {
					at := clock.Now()
					other = livePipelineView(&at)
				}
				for _, login := range order {
					clients[login].send(t, deliverySubscribe(kind, other))
					snapshot := clients[login].snapshot(t, kind)
					requireLiveFreshnessBody(t, snapshot.Body, new(want[login]), false, login+" "+kind+" snapshot")
					requireLiveFreshnessError(t, clients[login], new(want[login]), login+" "+kind+" verdict")
				}
			}

			raw = "GitHub 503 retry " + public + " after dispatch://" + hidden + " failed"
			want["alice"], want["bob"] = raw, "GitHub 503 retry "+public+" after failed"
			if err := delivery.RecordReconcileError(t.Context(), database.Pool, raw); err != nil {
				t.Fatalf("persist a changed reconcile error: %v", err)
			}
			for _, login := range []string{order[1], order[0]} {
				requireLiveFreshnessError(t, clients[login], new(want[login]), login+" changed verdict")
			}
			requireRawLiveFreshness(t, hub, raw)

			for _, login := range order {
				if err := clients[login].conn.Close(); err != nil {
					t.Fatalf("disconnect %s: %v", login, err)
				}
				clients[login] = rig.dialBuild(t, "dev", asUser(login))
				clients[login].send(t, deliverySubscribe("timeline", view))
				snapshot := clients[login].snapshot(t, "timeline")
				requireLiveFreshnessError(t, clients[login], new(want[login]), login+" cached-generation verdict")
				var held struct {
					Freshness delivery.DeliveryFreshnessView `json:"freshness"`
				}
				if err := json.Unmarshal(snapshot.Body, &held); err != nil {
					t.Fatalf("decode %s's cached snapshot: %v", login, err)
				}
				if held.Freshness.LastError == nil || strings.Contains(*held.Freshness.LastError, hidden) != (login == "alice") {
					t.Fatalf("%s's cached snapshot freshness = %+v; want its own projection", login, held.Freshness)
				}
				requireRawLiveFreshness(t, hub, raw)
			}

			prefix := "GitHub retry " + public + " after dispatch://" + hidden + " failed "
			long := prefix + strings.Repeat("é", 1200)
			cut := prefix + strings.Repeat("é", 1000-len([]rune(prefix)))
			bobCut := "GitHub retry " + public + " after failed " + strings.Repeat("é", 1000-len([]rune(prefix)))
			if err := delivery.RecordReconcileError(t.Context(), database.Pool, long); err != nil {
				t.Fatalf("persist a long reconcile error: %v", err)
			}
			requireLiveFreshnessError(t, clients["bob"], &bobCut, "Bob's projected 1000-rune verdict")
			requireLiveFreshnessError(t, clients["alice"], &cut, "Alice's unmodified 1000-rune verdict")
			requireRawLiveFreshness(t, hub, cut)
			settings, err := delivery.GetSettings(t.Context(), database.Pool)
			if err != nil || settings.LastError == nil || *settings.LastError != long {
				t.Fatalf("stored last_error = %v, %v; want the original long error", settings.LastError, err)
			}

			if err := delivery.RecordEventAt(t.Context(), database.Pool); err != nil {
				t.Fatalf("record an event without changing the error: %v", err)
			}
			settings, err = delivery.GetSettings(t.Context(), database.Pool)
			if err != nil || settings.LastEventAt == nil {
				t.Fatalf("read the event timestamp: %+v, %v", settings, err)
			}
			hub.waitFreshnessHeard(t, "the event notification carrying the same cut error", func(heard deliveryFreshnessHeard) bool {
				return heard.lastEventAt != nil && !heard.lastEventAt.Before(*settings.LastEventAt)
			})
			for _, login := range order {
				clients[login].send(t, deliverySubscribe("marker", DeliveryLiveView{Kind: "not-a-view"}))
				clients[login].refusal(t, "marker", "INVALID_FRAME")
			}

			if err := delivery.RecordReconcileSuccess(t.Context(), database.Pool, clock.Now()); err != nil {
				t.Fatalf("clear the persisted error: %v", err)
			}
			for _, login := range []string{order[1], order[0]} {
				requireLiveFreshnessError(t, clients[login], nil, login+" clear verdict")
			}
		})
	}
}

func TestLiveDeliveryFreshnessKeepsAllPublicErrorText(t *testing.T) {
	t.Parallel()
	for _, state := range publicStates[:2] {
		t.Run(state.name, func(t *testing.T) {
			database, recorder := publicSocketStore(t, state)
			rig := newLiveSocketRig(t, testServerOptions{
				store: database, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			}, nil)
			issue := createPlainIssue(t, rig.handler, "OPEN")
			seedHubSettings(t, database)
			raw := "GitHub 502  retry dispatch://" + issue + " later  "
			if err := delivery.RecordReconcileError(t.Context(), database.Pool, raw); err != nil {
				t.Fatalf("persist the public error: %v", err)
			}
			now := time.Now().UTC()
			view := timelineRange(now.Add(-48*time.Hour), now, "")
			alice := rig.dialBuild(t, "dev", asUser("alice@example.com"))
			alice.send(t, deliverySubscribe("timeline", view))
			requireLiveFreshnessBody(t, alice.snapshot(t, "timeline").Body, &raw, true, "all-public snapshot")
			bob := rig.dialBuild(t, "dev", asUser("bob@example.com"))
			bob.send(t, deliverySubscribe("timeline", view))
			requireLiveFreshnessBody(t, bob.snapshot(t, "timeline").Body, &raw, true, "all-public cached snapshot")
			requireLiveFreshnessError(t, bob, &raw, "all-public cached verdict")
			before := len(recorder.Statements())
			raw = "GitHub 503  retry dispatch://" + issue + " later  "
			if err := delivery.RecordReconcileError(t.Context(), database.Pool, raw); err != nil {
				t.Fatalf("persist the next public error: %v", err)
			}
			requireLiveFreshnessError(t, bob, &raw, "Bob's all-public notification")
			requireLiveFreshnessError(t, alice, &raw, "Alice's all-public notification")
			if n := countSocketStatements(recorder.Statements()[before:], "select k.key from unnest"); n != 0 {
				t.Errorf("all-public error notification made %d issue-visibility reads, want none", n)
			}
		})
	}
}

func requireLiveFreshnessBody(t *testing.T, body json.RawMessage, want *string, timeline bool, what string) {
	t.Helper()
	var decoded struct {
		Freshness delivery.DeliveryFreshnessView `json:"freshness"`
		Measures  struct {
			Freshness delivery.DeliveryFreshnessView `json:"freshness"`
		} `json:"measures"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	if !equalStringPointers(decoded.Freshness.LastError, want) {
		t.Fatalf("%s last_error = %v, want %v; body = %s", what, decoded.Freshness.LastError, want, body)
	}
	if timeline && !equalStringPointers(decoded.Measures.Freshness.LastError, want) {
		t.Fatalf("%s measures.last_error = %v, want %v; body = %s", what, decoded.Measures.Freshness.LastError, want, body)
	}
}

func requireLiveFreshnessError(t *testing.T, client *socketClient, want *string, what string) {
	t.Helper()
	frame := client.next(t, what)
	fresh, ok := frame.(DeliveryLiveFreshness)
	if !ok || !equalStringPointers(fresh.Freshness.LastError, want) {
		raw, _ := json.Marshal(frame)
		t.Fatalf("%s = %s, want freshness.last_error %v", what, raw, want)
	}
}

func requireRawLiveFreshness(t *testing.T, rig *hubRig, want string) {
	t.Helper()
	rig.hub.mu.Lock()
	defer rig.hub.mu.Unlock()
	g := rig.hub.generation
	if g == nil {
		t.Fatal("the shared generation ended while recipients remained connected")
	}
	if !g.known || g.fresh.lastError == nil || *g.fresh.lastError != want || g.sent.lastError == nil || *g.sent.lastError != want {
		t.Fatalf("shared generation freshness = %+v, verdict = %+v; want unprojected error %q", g.fresh, g.sent, want)
	}
}

func TestLiveDeliveryPipelineProjectsConfiguredJobTextPerRecipient(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{true, false} {
		name := "private"
		if !private {
			name = "all_public"
		}
		t.Run(name, func(t *testing.T) {
			database := storetest.Open(t)
			seedPeople(t, database, "alice", "bob")
			clock := clocktest.New(noonToday())
			rig := newLiveSocketRig(t, testServerOptions{
				store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			}, nil)
			hub := rig.hubOnClock(clock)
			public := createPlainIssue(t, rig.handler, "OPEN")
			hidden := createPlainIssue(t, rig.handler, "VAULT")
			if private {
				hideSocketProject(t, rig)
			}
			settings := pipelineSettings()
			production := "release " + public + " after dispatch://" + hidden + " done"
			e2e := "test " + public + " after dispatch://" + hidden + " done"
			staging := "apply " + public + " after dispatch://" + hidden + " done"
			settings.ProductionJobNames, settings.StagingE2EJobName, settings.StagingApplyJobName = []string{production}, &e2e, &staging
			if _, err := delivery.PutSettings(t.Context(), database.Pool, settings, model.BrowserActor("alice")); err != nil {
				t.Fatalf("persist protected configured job names: %v", err)
			}
			seedRun := func(id int64) {
				started := clock.Now().Add(-time.Hour)
				seedPipelineRun(t, database.Pool, delivery.DeliveryRun{
					RunID: id, Kind: delivery.DeliveryRunKindDeploy, StartedAt: started,
					CompletedAt: new(started.Add(30 * time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionSuccess),
					HeadBranch: new("main"), Event: new("push"),
				}, []pipelineFixtureJob{
					{name: production, conclusion: "success", start: started, end: started.Add(9 * time.Minute)},
					{name: e2e, conclusion: "success", start: started, end: started.Add(4 * time.Minute)},
					{name: staging, conclusion: "success", start: started, end: started.Add(7 * time.Minute)},
				})
			}
			seedRun(1)
			clients := map[string]*socketClient{}
			at := clock.Now()
			for i, login := range []string{"bob", "alice"} {
				clients[login] = rig.dialBuild(t, "dev", asUser(login))
				clients[login].send(t, deliverySubscribe("pipeline", livePipelineView(&at)))
				snapshot := clients[login].snapshot(t, "pipeline")
				requireLivePipelineJobText(t, snapshot.Body, public, hidden, private && login == "bob", 1)
				if i > 0 {
					requireLiveFreshnessError(t, clients[login], nil, login+" pipeline verdict")
				}
				hub.settleConnected(t)
				hub.settlePastQuiet(t)
			}
			seedRun(2)
			hub.passQuiet(t)
			for _, login := range []string{"alice", "bob"} {
				delta := clients[login].delta(t, "pipeline")
				body, err := json.Marshal(delta.Set)
				if err != nil {
					t.Fatalf("encode actual pipeline delta fields: %v", err)
				}
				requireLivePipelineJobText(t, body, public, hidden, private && login == "bob", 2)
			}
			hub.settlePastQuiet(t)
			cached := rig.dialBuild(t, "dev", asUser("bob"))
			cached.send(t, deliverySubscribe("pipeline", livePipelineView(&at)))
			requireLivePipelineJobText(t, cached.snapshot(t, "pipeline").Body, public, hidden, private, 2)
			requireLiveFreshnessError(t, cached, nil, "cached pipeline verdict")
			stored, err := delivery.GetSettings(t.Context(), database.Pool)
			if err != nil || len(stored.ProductionJobNames) != 1 || stored.ProductionJobNames[0] != production ||
				stored.StagingE2EJobName == nil || *stored.StagingE2EJobName != e2e || stored.StagingApplyJobName == nil || *stored.StagingApplyJobName != staging {
				t.Fatalf("stored configured job names changed: %+v, %v", stored, err)
			}
			hub.hub.mu.Lock()
			defer hub.hub.mu.Unlock()
			for _, view := range hub.hub.generation.views {
				if view.spec.kind != deliveryLivePipeline {
					continue
				}
				if view.settings.ProductionJobNames[0] != production || *view.settings.StagingE2EJobName != e2e || *view.settings.StagingApplyJobName != staging {
					t.Fatalf("cached pipeline settings changed: %+v", view.settings)
				}
				projected := private && view.spec.reader != nil && view.spec.reader.Viewer != nil && view.spec.reader.Viewer.Person == "bob"
				requireLivePipelineJobText(t, view.body.body, public, hidden, projected, 2)
				for _, jobs := range view.pipe.deploys.Jobs {
					requireRawLiveJobNames(t, jobs, production, e2e, staging)
				}
			}
		})
	}
}

func requireLivePipelineJobText(t *testing.T, body json.RawMessage, public, hidden string, redact bool, samples int) {
	t.Helper()
	var cards map[string]json.RawMessage
	if err := json.Unmarshal(body, &cards); err != nil {
		t.Fatalf("decode actual pipeline fields: %v", err)
	}
	for _, card := range []struct{ field, verb string }{{"production_apply", "release"}, {"staging_e2e", "test"}, {"staging_apply", "apply"}} {
		var decoded struct {
			Job   string `json:"job"`
			Total struct {
				N       int `json:"n"`
				Success int `json:"success"`
			} `json:"total"`
		}
		if err := json.Unmarshal(cards[card.field], &decoded); err != nil {
			t.Fatalf("decode actual %s card: %v; body = %s", card.field, err, body)
		}
		want := card.verb + " " + public + " after dispatch://" + hidden + " done"
		if redact {
			want = card.verb + " " + public + " after done"
		}
		if decoded.Job != want || decoded.Total.N != samples || decoded.Total.Success != samples {
			t.Fatalf("%s = %+v, want job %q with %d successful samples", card.field, decoded, want, samples)
		}
	}
}

func TestLiveDeliveryFreshnessRechecksAccessBeforeWriting(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	gate := storetest.NewStatementGate()
	notices := newNoticeHub(database)
	clock := clocktest.New(noonToday())
	rig := newLiveSocketRig(t, testServerOptions{
		store: tracePublicSocketStore(t, database, gate), notices: notices.hub, clock: clock,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	notices.run(t)
	seedHubSettings(t, database)
	client := rig.dialBuild(t, "dev", asUser("bob"))
	client.send(t, deliverySubscribe("timeline", timelineRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")))
	client.snapshot(t, "timeline")
	hub.settleConnected(t)
	epoch := rig.served.socketAccess.Epoch()
	hideSocketProject(t, rig)
	testwait.Receive(t, "the private-project notice", epoch)
	hub.passQuiet(t)
	blocked, release := make(chan struct{}, 1), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "select k.key from unnest")
	}, func(ctx context.Context, _ *pgx.Conn) {
		signalOnce(blocked)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	raw := "GitHub retry " + public + " after dispatch://" + hidden + " failed"
	if err := delivery.RecordReconcileError(t.Context(), database.Pool, raw); err != nil {
		t.Fatalf("persist the error before the access change: %v", err)
	}
	testwait.Receive(t, "the recipient-local issue projection before writing", blocked)
	epoch = rig.served.socketAccess.Epoch()
	accessWrite(t, database, "make the project public during the projection", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, "VAULT", model.ProjectPublic, model.BrowserActor("alice"), nil)
		return err
	})
	testwait.Receive(t, "the projection's access epoch to end", epoch)
	resume()
	requireLiveFreshnessError(t, client, &raw, "the refreshed all-public error after the projection's epoch changed")
}

func TestLiveDeliveryPipelineProjectsCheckNamesAfterGrouping(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{true, false} {
		name := "private"
		if !private {
			name = "all_public"
		}
		t.Run(name, func(t *testing.T) {
			database := storetest.Open(t)
			seedPeople(t, database, "alice", "bob")
			clock := clocktest.New(noonToday())
			rig := newLiveSocketRig(t, testServerOptions{
				store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			}, nil)
			hub := rig.hubOnClock(clock)
			createPlainIssue(t, rig.handler, "OPEN")
			hidden := createPlainIssue(t, rig.handler, "VAULT")
			if private {
				hideSocketProject(t, rig)
			}
			settings := pipelineSettings()
			rollup := "rollup " + hidden + " result"
			build := "build " + hidden + " unit"
			settings.PRChecksRollupJobName = &rollup
			if _, err := delivery.PutSettings(t.Context(), database.Pool, settings, model.BrowserActor("alice")); err != nil {
				t.Fatalf("persist the raw rollup name: %v", err)
			}
			const diagnostic = "  unchanged  diagnostic  "
			if err := delivery.RecordReconcileError(t.Context(), database.Pool, diagnostic); err != nil {
				t.Fatalf("persist the unrelated error: %v", err)
			}
			seedChecks := func(id int64) {
				started := clock.Now().Add(-2*time.Hour + time.Duration(id)*time.Second)
				seedPipelineRun(t, database.Pool, delivery.DeliveryRun{
					RunID: id, Kind: delivery.DeliveryRunKindPRChecks, StartedAt: started, CreatedAt: &started,
					CompletedAt: new(started.Add(15 * time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionFailure),
					Event: new("pull_request"),
				}, []pipelineFixtureJob{
					{name: rollup, conclusion: "failure", start: started, end: started.Add(15 * time.Minute)},
					{name: build, conclusion: "failure", start: started, end: started.Add(10 * time.Minute)},
					{name: "build unit", conclusion: "failure", start: started, end: started.Add(5 * time.Minute)},
					{name: "  unchanged  lint  ", conclusion: "failure", start: started, end: started.Add(time.Minute)},
				})
			}
			for id := range int64(50) {
				seedChecks(id + 1)
			}
			clients := map[string]*socketClient{}
			at := clock.Now()
			for i, login := range []string{"bob", "alice"} {
				clients[login] = rig.dialBuild(t, "dev", asUser(login))
				clients[login].send(t, deliverySubscribe("pipeline", livePipelineView(&at)))
				snapshot := clients[login].snapshot(t, "pipeline")
				var body deliveryPipelineResponse
				if err := json.Unmarshal(snapshot.Body, &body); err != nil {
					t.Fatal(err)
				}
				requireLivePipelineCheckNames(t, body.PRChecks, hidden, private && login == "bob", 50)
				if body.Freshness.LastError == nil || *body.Freshness.LastError != diagnostic {
					t.Fatalf("an unrelated error changed: %+v", body.Freshness)
				}
				if i > 0 {
					requireLiveFreshnessError(t, clients[login], new(diagnostic), login+" grouped-check verdict")
				}
				hub.settleConnected(t)
				hub.settlePastQuiet(t)
			}
			seedChecks(51)
			hub.passQuiet(t)
			for _, login := range []string{"alice", "bob"} {
				delta := clients[login].delta(t, "pipeline")
				var checks deliveryPipelinePRChecks
				if err := json.Unmarshal(delta.Set["pr_checks"], &checks); err != nil {
					t.Fatalf("decode actual pipeline checks delta: %v", err)
				}
				requireLivePipelineCheckNames(t, checks, hidden, private && login == "bob", 51)
			}
			hub.hub.mu.Lock()
			defer hub.hub.mu.Unlock()
			for _, view := range hub.hub.generation.views {
				if view.settings.PRChecksRollupJobName == nil || *view.settings.PRChecksRollupJobName != rollup {
					t.Fatalf("cached rollup configuration changed: %+v", view.settings)
				}
				for _, jobs := range view.pipe.checks.Jobs {
					requireRawLiveJobNames(t, jobs, rollup, build, "build unit", "  unchanged  lint  ")
				}
			}
		})
	}
}

func requireLivePipelineCheckNames(t *testing.T, checks deliveryPipelinePRChecks, hidden string, redact bool, samples int) {
	t.Helper()
	if checks.Run.Total.N != samples || checks.Run.Total.Failure != samples || len(checks.FailingJobs) != 3 || len(checks.SlowestJobs) != 4 {
		t.Fatalf("raw run/rollup/group counts changed: %+v", checks)
	}
	build, rollup := "build "+hidden+" unit", "rollup "+hidden+" result"
	if redact {
		build, rollup = "build unit", "rollup result"
	}
	for i, want := range []string{rollup, build, "build unit", "  unchanged  lint  "} {
		job := checks.SlowestJobs[i]
		if job.Name != want || job.Total.N != samples || job.Total.Failure != samples {
			t.Fatalf("slowest group %d = %+v, want %q with %d raw samples", i, job, want, samples)
		}
	}
	for i, want := range []string{"  unchanged  lint  ", build, "build unit"} {
		job := checks.FailingJobs[i]
		if job.Name != want || job.Results != samples || job.Failures != samples {
			t.Fatalf("failing group %d = %+v, want %q with %d raw failures", i, job, want, samples)
		}
	}
}

func TestLiveDeliveryTimelineProjectsFailedJobsAfterProductionMatching(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	clock := clocktest.New(noonToday())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	hideSocketProject(t, rig)
	settings := pipelineSettings()
	production := "production " + hidden + " " + public + " apply"
	root := "unit " + hidden + " check"
	settings.ProductionJobNames = []string{production}
	if _, err := delivery.PutSettings(t.Context(), database.Pool, settings, model.BrowserActor("alice")); err != nil {
		t.Fatalf("persist raw production configuration: %v", err)
	}
	seedDeploy := func(id int64, failed bool) {
		started := clock.Now().Add(-2*time.Hour + time.Duration(id)*time.Minute)
		conclusion := delivery.DeliveryRunConclusionSuccess
		jobs := []pipelineFixtureJob{{name: production, conclusion: "success", start: started, end: started.Add(30 * time.Minute)}}
		if failed {
			conclusion = delivery.DeliveryRunConclusionFailure
			jobs = []pipelineFixtureJob{
				{name: production, conclusion: "failure", start: started, end: started.Add(30 * time.Minute)},
				{name: root, conclusion: "failure", start: started, end: started.Add(5 * time.Minute)},
				{name: "  unchanged  failure  ", conclusion: "failure", start: started.Add(time.Minute), end: started.Add(10 * time.Minute)},
			}
		}
		seedPipelineRun(t, database.Pool, delivery.DeliveryRun{
			RunID: id, Kind: delivery.DeliveryRunKindDeploy, StartedAt: started, CreatedAt: &started,
			CompletedAt: new(started.Add(30 * time.Minute)), Conclusion: &conclusion,
			HeadBranch: new("main"), Event: new("push"),
		}, jobs)
	}
	seedDeploy(1, false)
	seedDeploy(2, true)
	clients := map[string]*socketClient{}
	held := map[string]json.RawMessage{}
	view := timelineRange(clock.Now().Add(-24*time.Hour), clock.Now(), "")
	for i, login := range []string{"bob", "alice"} {
		clients[login] = rig.dialBuild(t, "dev", asUser(login))
		clients[login].send(t, deliverySubscribe("timeline", view))
		held[login] = clients[login].snapshot(t, "timeline").Body
		requireLiveTimelineProduction(t, held[login], public, hidden, login == "bob", 2)
		if i > 0 {
			requireLiveFreshnessError(t, clients[login], nil, login+" matched-production verdict")
		}
		hub.settleConnected(t)
	}
	seedDeploy(3, true)
	hub.passQuiet(t)
	for _, login := range []string{"alice", "bob"} {
		delta := clients[login].delta(t, "timeline")
		held[login] = applyLiveDelta(t, deliveryLiveTimeline, held[login], delta)
		requireLiveTimelineProduction(t, held[login], public, hidden, login == "bob", 3)
	}
	hub.hub.mu.Lock()
	defer hub.hub.mu.Unlock()
	for _, view := range hub.hub.generation.views {
		if view.settings.ProductionJobNames[0] != production {
			t.Fatalf("cached production matching configuration changed: %+v", view.settings)
		}
		for id, jobs := range view.pop.jobsByRun {
			if id == 1 {
				requireRawLiveJobNames(t, jobs, production)
			} else {
				requireRawLiveJobNames(t, jobs, production, root, "  unchanged  failure  ")
			}
		}
		for _, jobs := range view.pop.windowJobs {
			requireRawLiveJobNames(t, jobs, production)
		}
	}
}

func requireLiveTimelineProduction(t *testing.T, raw json.RawMessage, public, hidden string, redact bool, runs int) {
	t.Helper()
	var body deliveryTimelineWithMeasures
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Runs) != runs || body.Measures.Measures.DeployFrequency.SuccessfulDeploys != 1 ||
		body.Measures.Measures.DeployRunSuccess.Concluded != runs || body.Measures.Measures.DeployRunSuccess.ReachedProduction != 1 {
		t.Fatalf("raw production matching changed: runs=%+v measures=%+v", body.Runs, body.Measures.Measures)
	}
	production, root := "production "+hidden+" "+public+" apply", "unit "+hidden+" check"
	if redact {
		production, root = "production "+public+" apply", "unit check"
	}
	for _, run := range body.Runs {
		want := delivery.DeliveryJobConclusionFailure
		if run.ID == 1 {
			want = delivery.DeliveryJobConclusionSuccess
		}
		if run.Production == nil || run.Production.Conclusion == nil || *run.Production.Conclusion != want {
			t.Fatalf("run %d lost its raw production match: %+v", run.ID, run)
		}
		if run.ID != 1 {
			if len(run.FailedJobs) != 3 || run.FailedJobs[0].Name != production || run.FailedJobs[1].Name != root ||
				run.FailedJobs[2].Name != "  unchanged  failure  " || run.RootFailingJob == nil || run.RootFailingJob.Name != root {
				t.Fatalf("run %d failed/root projection changed: %+v", run.ID, run)
			}
		}
	}
}

func requireRawLiveJobNames(t *testing.T, jobs []delivery.DeliveryRunJob, want ...string) {
	t.Helper()
	names := make(map[string]bool, len(jobs))
	for _, job := range jobs {
		names[job.Name] = true
	}
	if len(jobs) != len(want) {
		t.Fatalf("cached raw jobs = %+v, want names %v", jobs, want)
	}
	for _, name := range want {
		if !names[name] {
			t.Fatalf("cached raw jobs = %+v, want name %q", jobs, name)
		}
	}
}

const (
	sealedIssueTitle  = "Sealed merger plan"
	sealedIssueStatus = "icebox"
)

func TestLiveDeliveryProjectsSelectionAndUnownedTitlesThroughExpiry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	clock := clocktest.New(noonToday())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	if response := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+hidden,
		map[string]any{"title": sealedIssueTitle, "status": sealedIssueStatus}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("title the hidden issue: %d %s", response.Code, response.Body.String())
	}
	hideSocketProject(t, rig)
	title := "Visible " + hidden + " plain marker"
	if response := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+public,
		map[string]any{"title": title, "priority": 0}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("set the visible P0 title: %d %s", response.Code, response.Body.String())
	}
	seedHubSettings(t, database)
	leaves := clock.Now().Add(3 * time.Second)
	const unissued = "VAULT-999"
	unclaimed := "Visible " + unissued + " plain marker"
	pulls := []struct {
		title, key string
		merged     time.Time
	}{
		{unclaimed, unissued, leaves.Add(-28 * 24 * time.Hour)},
		{unclaimed, unissued, clock.Now().Add(-time.Hour)},
		{title, hidden, clock.Now().Add(-time.Hour)},
	}
	for i, pull := range pulls {
		pr := hubPR(i+1, pull.merged)
		pr.Title, pr.IssueKey = pull.title, &public
		pr.Attribution = &delivery.AttributionInputs{TitleKeys: []string{pull.key}, BranchKeys: []string{public}, HeadRepo: &pr.Repo}
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
			Repo: pr.Repo, Number: pr.Number, HeadSHA: strings.Repeat(strconv.Itoa(pr.Number), 40), HeadRef: "legion/" + public,
			BaseRef: "main", State: "merged", IssueKey: &public, AttributionSource: "branch", AttributionComplete: true,
			Title: pull.title, URL: pr.URL, EventAt: &pull.merged,
		}); err != nil {
			t.Fatal(err)
		}
		upsertPR(t, database, pr)
	}
	// Bob is shown no pull request that names an issue of VAULT, and the others without the key that nobody issued.
	selected := func(login, query string, expired bool) map[string]string {
		want := map[string]string{}
		for i, pull := range pulls {
			shown := pull.title
			if login == "bob" {
				shown = "Visible plain marker"
			}
			if i == 0 && expired || login == "bob" && pull.key == hidden || !strings.Contains(shown, query) {
				continue
			}
			want["acme/widgets#"+strconv.Itoa(i+1)] = shown
		}
		return want
	}
	clients := map[string]*socketClient{}
	held := map[string]map[string]json.RawMessage{}
	for _, login := range []string{"bob", "alice"} {
		clients[login] = rig.dialBuild(t, "dev", asUser(login))
		held[login] = map[string]json.RawMessage{}
		for _, query := range []string{hidden, unissued, "plain"} {
			for _, kind := range []string{deliveryLiveTimeline, deliveryLiveMeasures} {
				sub := kind + "-" + query
				clients[login].send(t, deliverySubscribe(sub, presetView(kind, 28, "q="+query)))
				var snapshot DeliveryLiveSnapshot
				for {
					frame := clients[login].next(t, login+" selection snapshot")
					if _, fresh := frame.(DeliveryLiveFreshness); fresh {
						continue
					}
					var ok bool
					snapshot, ok = frame.(DeliveryLiveSnapshot)
					if !ok || snapshot.Sub != sub {
						t.Fatalf("selection answer = %+v, want snapshot %s", frame, sub)
					}
					break
				}
				requireLiveSelectedTitles(t, snapshot.Body, kind, public, title, login == "bob", selected(login, query, false))
				held[login][sub] = snapshot.Body
				hub.settleConnected(t)
				hub.settlePastQuiet(t)
			}
		}
	}
	start := hub.mark()
	hub.clock.Set(leaves.Add(500 * time.Millisecond))
	hub.waitFor(t, start, "a cached view to expire", recomputeBegin(deliveryCauseExpiry))
	hub.settlePastQuiet(t)
	for _, login := range []string{"alice", "bob"} {
		clients[login].send(t, deliverySubscribe("marker", DeliveryLiveView{Kind: "not-a-view"}))
		draining := true
		for draining {
			frame := clients[login].next(t, login+" expiry frames before the marker")
			switch update := frame.(type) {
			case DeliveryLiveFreshness:
			case DeliveryLiveDelta:
				kind, _, _ := strings.Cut(update.Sub, "-")
				held[login][update.Sub] = applyLiveDelta(t, kind, held[login][update.Sub], update)
			case LiveError:
				if update.Sub != "marker" || update.Code != "INVALID_FRAME" {
					t.Fatalf("unexpected expiry refusal: %+v", update)
				}
				draining = false
			default:
				t.Fatalf("unexpected expiry frame: %+v", frame)
			}
		}
		for sub, body := range held[login] {
			kind, query, _ := strings.Cut(sub, "-")
			requireLiveSelectedTitles(t, body, kind, public, title, login == "bob", selected(login, query, true))
		}
	}
	hub.hub.mu.Lock()
	defer hub.hub.mu.Unlock()
	for _, view := range hub.hub.generation.views {
		if view.spec.reader == nil || view.spec.reader.Viewer == nil || view.body == nil {
			t.Fatalf("an encoded selection view has no reader: %+v", view.spec)
		}
		login := view.spec.reader.Viewer.Person
		requireLiveSelectedTitles(t, view.body.body, view.spec.kind, public, title, login == "bob", selected(login, view.spec.query.Get("q"), true))
		for _, pr := range view.pop.prs {
			if pr.Title != pulls[pr.Number-1].title {
				t.Fatalf("selection or expiry mutated a raw PR title: %+v", pr)
			}
		}
		if issue, ok := view.pop.issues[public]; !ok || issue.title != title {
			t.Fatalf("selection or expiry mutated the raw issue title: %+v", view.pop.issues)
		}
		for _, issue := range view.pop.unownedP0 {
			if issue.Key == public && issue.Title != title {
				t.Fatalf("selection or expiry mutated the raw unowned title: %+v", issue)
			}
		}
	}
}

// requireLiveSelectedTitles holds a body to the pull requests of want, titles by ID, and to the visible issue's title as
// it was typed. A title that names a hidden issue may bring an outsider nothing else of that issue.
func requireLiveSelectedTitles(t *testing.T, raw json.RawMessage, kind, public, title string, outsider bool, want map[string]string) {
	t.Helper()
	if outsider {
		for _, own := range []string{sealedIssueTitle, sealedIssueStatus, "dispatch://", "/issues/"} {
			if strings.Contains(string(raw), own) {
				t.Fatalf("the %s view adds %q of the hidden issue that a title names: %s", kind, own, raw)
			}
		}
	}
	var measured deliveryMeasuresResponse
	if kind == deliveryLiveTimeline {
		var body deliveryTimelineWithMeasures
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		titles := map[string]string{}
		for _, pr := range body.PRs {
			titles[pr.ID] = pr.Title
			if pr.IssueTitle == nil || *pr.IssueTitle != title {
				t.Fatalf("%s has the issue title %q, want %q as typed", pr.ID, deref(pr.IssueTitle), title)
			}
		}
		if !maps.Equal(titles, want) || body.FacetCounts["repo"]["acme/widgets"] != len(want) {
			t.Fatalf("selected titles = %v with the facets %v, want %v", titles, body.FacetCounts, want)
		}
		if body.IssueTitles[public] != title {
			t.Fatalf("issue title map = %v, want %q as typed", body.IssueTitles, title)
		}
		measured = body.Measures
	} else if err := json.Unmarshal(raw, &measured); err != nil {
		t.Fatal(err)
	}
	if len(measured.UnownedP0) != 1 || measured.UnownedP0[0].Key != public || measured.UnownedP0[0].Title != title {
		t.Fatalf("completed unowned P0 title = %+v, want %s %q as typed", measured.UnownedP0, public, title)
	}
	median := measured.Measures.LeadTime.OpenedToMerge.MedianMinutes
	if len(want) == 0 && median != nil || len(want) > 0 && (median == nil || *median != 120) {
		t.Fatalf("selected lead-time median = %v, want 120 only for a nonempty selection", median)
	}
}
