package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seriesCount(t *testing.T, text, sample string) float64 {
	t.Helper()
	for line := range strings.SplitSeq(text, "\n") {
		if value, ok := strings.CutPrefix(line, sample+" "); ok {
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the line %q: %v", line, err)
			}
			return parsed
		}
	}
	t.Fatalf("no line %s in\n%s", sample, text)
	return 0
}

func observedBy(observer *accesslog.Observer, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(accesslog.WithObserver(r.Context(), observer)))
	})
}

func observedRouter(t *testing.T, overrides map[string]string, database *store.Store) (http.Handler, *metrics.Registry) {
	t.Helper()
	registry := metrics.New()
	router := routerFor(t, resolveWith(t, overrides), routes.AppContextOptions{Store: database})
	return observedBy(accesslog.NewObserver(registry, mountedMethods()), router), registry
}

func agentGet(handler http.Handler, target string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

//nolint:paralleltest // it holds GET /api/v1/projects under the hook's 1 s delay, a wall-clock bound the load of tests running beside it could use up.
func TestTheRouteDelayHookDelaysOnlyItsRoute(t *testing.T) {
	const delay = time.Second
	handler, registry := observedRouter(t, map[string]string{
		"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROUTE_DELAY": "GET /api/v1/whoami=" + delay.String(),
	}, storetest.Open(t))
	if response := agentGet(handler, "/api/v1/whoami"); response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/whoami: %d %s", response.Code, response.Body.String())
	}
	if response := agentGet(handler, "/api/v1/projects"); response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/projects: %d %s", response.Code, response.Body.String())
	}
	text := string(registry.Text(accesslog.RequestDurationMetric))
	if took := seriesCount(t, text, accesslog.RequestDurationMetric+`_sum{method="GET",route="/api/v1/whoami",code="2xx"}`); took < delay.Seconds() {
		t.Errorf("the delayed route was observed at %g s, want at least its %s delay", took, delay)
	}
	if took := seriesCount(t, text, accesslog.RequestDurationMetric+`_sum{method="GET",route="/api/v1/projects",code="2xx"}`); took >= delay.Seconds() {
		t.Errorf("the route the hook does not name was observed at %g s, as delayed as the hooked one", took)
	}
}

func TestTheRouteDelayHookIsRefusedWithoutTestHooks(t *testing.T) {
	t.Parallel()
	refusedWith(t, map[string]string{"DISPATCH_TEST_ROUTE_DELAY": "GET /api/v1/whoami=1s"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_ROUTE_DELAY")
	for value, naming := range map[string]string{
		"GET /api/v1/whoami=0s": "not a positive Go duration",
		"GET /api/v1/whoami":    "is not <METHOD> <pattern>=<value>",
	} {
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROUTE_DELAY": value}, naming)
	}
	if hooks := resolveWith(t, nil).TestRouteHooks; hooks.DelayRoute != "" || hooks.Delay != 0 {
		t.Errorf("unset, the delay hook reads %+v, want none", hooks)
	}
}

func TestThePlantHookAddsTheItemToOnlyItsRoute(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('TT-1', 'TT', 1, 'Read', '{"kind":"user","id":"alice"}', 'U'),
			('TT-2', 'TT', 2, 'Planted', '{"kind":"user","id":"alice"}', 'V')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	handler, _ := observedRouter(t, map[string]string{
		"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_PLANT_ITEM": "GET /api/v1/projects=TT-2",
	}, database)
	hooked := agentGet(handler, "/api/v1/projects")
	if hooked.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/projects: %d %s", hooked.Code, hooked.Body.String())
	}
	var planted struct {
		Key   string `json:"key"`
		Title string `json:"title"`
	}
	var answer any
	if err := json.Unmarshal(hooked.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode GET /api/v1/projects: %v", err)
	}
	var item any
	switch answer := answer.(type) {
	case []any:
		if len(answer) == 0 {
			t.Fatalf("GET /api/v1/projects answered an empty array: %s", hooked.Body.String())
		}
		item = answer[len(answer)-1]
	case map[string]any:
		item = answer["planted"]
	}
	encoded, _ := json.Marshal(item)
	if err := json.Unmarshal(encoded, &planted); err != nil || planted.Key != "TT-2" || planted.Title != "Planted" {
		t.Fatalf("GET /api/v1/projects answered %s, want TT-2's read planted in it", hooked.Body.String())
	}
	other := agentGet(handler, "/api/v1/issues/TT-1")
	if other.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/TT-1: %d %s", other.Code, other.Body.String())
	}
	var read map[string]json.RawMessage
	if err := json.Unmarshal(other.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode GET /api/v1/issues/TT-1: %v", err)
	}
	if _, found := read["planted"]; found || strings.Contains(other.Body.String(), `"TT-2"`) {
		t.Fatalf("a route the hook does not name answered a planted item: %s", other.Body.String())
	}
}

func TestThePlantHookIsRefusedWithoutTestHooks(t *testing.T) {
	t.Parallel()
	refusedWith(t, map[string]string{"DISPATCH_TEST_PLANT_ITEM": "GET /api/v1/projects=TT-2"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_PLANT_ITEM")
	for value, naming := range map[string]string{
		"GET /api/v1/projects=tt": "not an issue key",
		"GET /api/v1/projects=":   "is not <METHOD> <pattern>=<value>",
	} {
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_PLANT_ITEM": value}, naming)
	}
	if hooks := resolveWith(t, nil).TestRouteHooks; hooks.PlantRoute != "" || hooks.PlantIssue != "" {
		t.Errorf("unset, the plant hook reads %+v, want none", hooks)
	}
}

func TestARouteHookOnAnUnmountedRouteStopsTheRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ setting, value, route string }{
		{"DISPATCH_TEST_ROUTE_DELAY", "GET /api/v1/nothing=1s", "GET /api/v1/nothing"},
		{"DISPATCH_TEST_ROUTE_DELAY", "GET /ws/live=1s", "GET /ws/live"},
		{"DISPATCH_TEST_PLANT_ITEM", "GET /api/v1/nothing=TT-2", "GET /api/v1/nothing"},
		{"DISPATCH_TEST_PLANT_ITEM", "GET /auth/whoami=TT-2", "GET /auth/whoami"},
	} {
		t.Run(row.setting+" "+row.value, func(t *testing.T) {
			t.Parallel()
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", row.setting: row.value})
			refusal := func() (refusal any) {
				defer func() { refusal = recover() }()
				routerFor(t, boot, routes.AppContextOptions{})
				return nil
			}()
			text, _ := refusal.(string)
			if want := row.setting + ": the route table mounts no " + row.route; !strings.Contains(text, want) {
				t.Fatalf("registering the routes under %s=%q refused with %v, want a refusal naming %q", row.setting, row.value, refusal, want)
			}
		})
	}
}

func TestTheFinalMetricsLogSettingTurnsOnTheFinalLines(t *testing.T) {
	t.Parallel()
	refusedWith(t, map[string]string{"DISPATCH_FINAL_METRICS_LOG": "yes"}, "DISPATCH_FINAL_METRICS_LOG")
	registry := metrics.New()
	if step := finalMetricsStep(resolveWith(t, nil).FinalMetricsLog, nil, registry, slog.Default(), nil); step != nil {
		t.Fatal("unset, DISPATCH_FINAL_METRICS_LOG and no stamp sender gave the shutdown a final step")
	}
	logged := &logtest.Buffer{}
	step := finalMetricsStep(resolveWith(t, map[string]string{"DISPATCH_FINAL_METRICS_LOG": "1"}).FinalMetricsLog, nil, registry,
		slog.New(slog.NewJSONHandler(logged, nil)), nil)
	if step == nil {
		t.Fatal("DISPATCH_FINAL_METRICS_LOG=1 gave the shutdown no final step")
	}
	accesslog.NewObserver(registry, nil)
	step(true)
	lines, end := finalLines(t, logged)
	if len(lines) != 2 || end["lines"] != float64(2) || end["complete"] != true {
		t.Fatalf("the final lines are %q and the end line %v, want the request series' HELP and TYPE and lines=2 complete=true", lines, end)
	}
}

func finalLines(t *testing.T, logged *logtest.Buffer) ([]string, map[string]any) {
	t.Helper()
	var lines []string
	var end map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		message, _ := line["msg"].(string)
		if message == finalMetricsEnd {
			end = line
		} else if carried, ok := strings.CutPrefix(message, finalMetricsMessage); ok {
			lines = append(lines, carried)
		}
	}
	if end == nil {
		t.Fatalf("no end line in\n%s", logged)
	}
	return lines, end
}

type stopRig struct {
	database *store.Store
	registry *metrics.Registry
	logged   *logtest.Buffer
	url      string
	cancel   context.CancelFunc
	served   chan error
}

func startStopRig(t *testing.T, database *store.Store, registry *metrics.Registry, delivery *events.LiveDelivery, handler http.Handler, waitBackground func(), outboxStopped <-chan struct{}) *stopRig {
	t.Helper()
	if handler == nil {
		handler = http.NotFoundHandler()
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	rig := &stopRig{database: database, registry: registry, logged: &logtest.Buffer{}, url: "http://" + listener.Addr().String(), served: make(chan error, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	rig.cancel = cancel
	documentService := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	final := finalMetricsStep(true, delivery, registry, slog.New(slog.NewJSONHandler(rig.logged, nil)), nil)
	server := &http.Server{Handler: handler}
	go func() {
		_, err := serveUntilStopped(ctx, cancel, server, startServing(cancel, server, listener), documentService, database.Pool,
			func(time.Time) {}, waitBackground, func() {}, func() {}, nil, outboxStopped, httpDrainBeforeDocuments, shutdownProbes(0), final)
		rig.served <- err
	}()
	t.Cleanup(cancel)
	return rig
}

func (rig *stopRig) stopped(t *testing.T) ([]string, map[string]any) {
	t.Helper()
	rig.cancel()
	if err := testwait.Receive(t, "the stop and its final lines", rig.served); err != nil {
		t.Fatalf("serveUntilStopped: %v", err)
	}
	return finalLines(t, rig.logged)
}

func finalText(lines []string) string { return strings.Join(lines, "\n") + "\n" }

func TestTheFinalLineHoldsARequestThatEndsAfterSIGTERM(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	requests := clocktest.New(time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC))
	entered, release := make(chan struct{}), make(chan struct{})
	handler := observedBy(accesslog.NewObserver(registry, []string{http.MethodGet}), accesslog.HandlerFuncOn("/slow", func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		requests.Advance(20 * time.Second)
		_, _ = w.Write([]byte("done"))
	}, requests, nil, nil))
	rig := startStopRig(t, storetest.Open(t), registry, nil, handler, func() {}, nil)
	_ = testwait.Until(t, "the server to accept a connection", func() (error, bool) {
		conn, err := net.Dial("tcp", strings.TrimPrefix(rig.url, "http://"))
		if err == nil {
			_ = conn.Close()
		}
		return err, err == nil
	})
	answered := make(chan error, 1)
	go func() {
		response, err := dispatchTestClient.Get(rig.url + "/slow")
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		answered <- err
	}()
	testwait.Receive(t, "the request to reach its handler", entered)
	rig.cancel()
	_ = testwait.Until(t, "the stop to close the listener", func() (error, bool) {
		conn, err := net.Dial("tcp", strings.TrimPrefix(rig.url, "http://"))
		if err == nil {
			_ = conn.Close()
		}
		return err, err != nil
	})
	close(release)
	if err := testwait.Receive(t, "the request in flight at the stop to be answered", answered); err != nil {
		t.Fatalf("GET /slow: %v", err)
	}
	lines, end := rig.stopped(t)
	text := finalText(lines)
	series := accesslog.RequestDurationMetric + `_bucket{method="GET",route="/slow",code="2xx",le="%s"}`
	if seriesCount(t, text, fmt.Sprintf(series, "15")) != 0 || seriesCount(t, text, fmt.Sprintf(series, "20")) != 1 {
		t.Fatalf("the final lines hold\n%s\nwant the request answered 20 s after the stop in the 20 s bucket", text)
	}
	if end["complete"] != true || end["lines"] != float64(len(lines)) {
		t.Fatalf("the end line is %v, want complete=true and lines=%d", end, len(lines))
	}
}

func heardOn(t *testing.T, framing *events.LiveDelivery, pool *store.Pool) {
	t.Helper()
	const probe = -1
	framing.Delivered(events.DeliveredBus, probe, time.Time{}, framing.Now())
	testwait.Until(t, "the framing process to hear a probe stamp", func() (int, bool) {
		if err := store.NotifyCommits(context.Background(), pool, []string{fmt.Sprintf("%d:%d", framing.Now().UnixMicro(), probe)}); err != nil {
			t.Fatalf("send the probe stamp: %v", err)
		}
		waiting := framing.Waiting()
		return waiting, waiting == 0
	})
}

func TestAStampAfterWaitBackgroundStillTimesItsFrame(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	other := storetest.SecondProcess(t, database)
	at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	framingClock, committingClock := clocktest.New(at), clocktest.New(at.Add(-100*time.Millisecond))
	registry := metrics.New()
	framing := events.NewLiveDelivery(registry, framingClock)
	committing := events.NewLiveDelivery(metrics.New(), committingClock)
	broker := events.NewBroker()
	broker.TimeDelivery(committing)
	stamps, stopStamps := context.WithCancel(ctx)
	sender := &commitStampSender{pool: other.Pool}
	var stamping sync.WaitGroup
	stamping.Go(func() { commitStampListener(framing, other.Pool).Run(stamps) })
	stamping.Go(func() { committing.SendCommits(stamps, sender.send) })
	t.Cleanup(func() {
		stopStamps()
		stamping.Wait()
		sender.close()
	})
	heardOn(t, framing, other.Pool)

	tx, err := other.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	event, err := broker.Append(ctx, tx, model.Event{
		Type: "priority.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.PriorityEventPayload{ID: "stamped-after-the-wait", Change: model.PriorityChanged},
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	framing.Delivered(events.DeliveredSocket, event.ID, time.Time{}, framing.Now())
	background := make(chan struct{})
	rig := startStopRig(t, database, registry, framing, nil, func() { close(background) }, nil)
	rig.cancel()
	testwait.Receive(t, "the stop's wait for the background work to return", background)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	lines, _ := rig.stopped(t)
	text := finalText(lines)
	series := events.LiveDeliveryMetric + `_bucket{path="socket",le="%s"}`
	if seriesCount(t, text, fmt.Sprintf(series, "0.075")) != 0 || seriesCount(t, text, fmt.Sprintf(series, "0.1")) != 1 ||
		seriesCount(t, text, fmt.Sprintf(series, "60")) != 1 {
		t.Fatalf("the final lines hold\n%s\nwant the frame at 0.1 s from its commit, not in +Inf", text)
	}
}

func TestTheFinalLinesHoldADeliveryThatEndsAfterHTTPDrained(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	deliveries := clocktest.New(at)
	registry := metrics.New()
	delivery := events.NewLiveDelivery(registry, deliveries)
	delivery.Heard(store.CommitsChannel, fmt.Sprintf("%d:1,2", at.UnixMicro()))
	outboxStopped := make(chan struct{})
	rig := startStopRig(t, storetest.Open(t), registry, delivery, nil, func() {
		deliveries.Advance(50 * time.Millisecond)
		delivery.Delivered(events.DeliveredSocket, 1, time.Time{}, delivery.Now())
		go func() {
			deliveries.Advance(25 * time.Millisecond)
			delivery.Delivered(events.DeliveredBus, 2, time.Time{}, delivery.Now())
			close(outboxStopped)
		}()
	}, outboxStopped)
	lines, end := rig.stopped(t)
	text := finalText(lines)
	if socket := seriesCount(t, text, events.LiveDeliveryMetric+`_sum{path="socket"}`); socket != 0.05 {
		t.Errorf("the final lines hold a socket sum of %g s, want the frame made after the drain, at 0.05 s\n%s", socket, text)
	}
	if bus := seriesCount(t, text, events.LiveDeliveryMetric+`_sum{path="bus"}`); bus != 0.075 {
		t.Errorf("the final lines hold a bus sum of %g s, want the acknowledgement made after the drain, at 0.075 s\n%s", bus, text)
	}
	if end["complete"] != true {
		t.Errorf("the end line is %v, want complete=true", end)
	}
}

func TestAnOutboxThatMissesTheExitDeadlineEndsIncomplete(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documentService := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	began := time.Date(2026, time.November, 17, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve)
	logged := &logtest.Buffer{}
	final := finalMetricsStep(true, nil, metrics.New(), slog.New(slog.NewJSONHandler(logged, nil)), nil)
	done := make(chan bool, 1)
	go func() {
		complete := shutdown(fake, server.Config, documentService, database.Pool, func() {}, func() {}, func() {}, make(chan struct{}), httpDrainBeforeDocuments, exitDeadline, shutdownProbes(0))
		final(complete)
		done <- complete
	}()
	fake.AwaitArmedAt(t, "shutdown's wait for the outbox, until the exit deadline", exitDeadline)
	fake.Set(exitDeadline)
	if complete := testwait.Receive(t, "the stop to end past the exit deadline", done); complete {
		t.Fatal("shutdown answered complete with the outbox still stopping past the exit deadline")
	}
	if _, end := finalLines(t, logged); end["complete"] != false {
		t.Fatalf("the end line is %v, want complete=false", end)
	}
}

func TestAFrameWaitingForItsStampAtShutdownIsTopBucketInTheFinalLine(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	deliveries := clocktest.New(at)
	registry := metrics.New()
	delivery := events.NewLiveDelivery(registry, deliveries)
	delivery.Delivered(events.DeliveredSocket, 9, time.Time{}, delivery.Now())
	rig := startStopRig(t, storetest.Open(t), registry, delivery, nil, func() {}, nil)
	rig.cancel()
	deliveries.AwaitArmedAt(t, "the final lines' wait for the stamps", at.Add(finalStampWait))
	deliveries.Advance(finalStampWait)
	lines, _ := rig.stopped(t)
	text := finalText(lines)
	series := events.LiveDeliveryMetric + `_bucket{path="socket",le="%s"}`
	if seriesCount(t, text, fmt.Sprintf(series, "60")) != 0 || seriesCount(t, text, fmt.Sprintf(series, "+Inf")) != 1 {
		t.Fatalf("the final lines hold\n%s\nwant the unstamped frame in +Inf alone", text)
	}
	if unstamped := delivery.Unstamped(); unstamped != 1 {
		t.Fatalf("Unstamped = %d, want 1", unstamped)
	}
}

func TestFinalMetricsJoinTheStampSenderBeforeSerializingItsCounters(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("logging=%t", on), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, clocktest.New(time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)))
			broker := events.NewBroker()
			broker.TimeDelivery(delivery)
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := broker.Append(t.Context(), tx, model.Event{
				Type: "priority.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.PriorityEventPayload{ID: "unstamped-at-exit", Change: model.PriorityChanged},
			}); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			unavailable := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.BeforeConnect = func(context.Context, *pgx.ConnConfig) error {
					return errors.New("stamp sender cannot dial")
				}
			})
			sender := &commitStampSender{pool: unavailable.Pool}
			ctx, cancel := context.WithCancel(context.Background())
			var stamping sync.WaitGroup
			stamping.Go(func() { delivery.SendCommits(ctx, sender.send) })
			var stopped bool
			stop := sync.OnceFunc(func() {
				cancel()
				stamping.Wait()
				sender.close()
				stopped = true
			})
			t.Cleanup(stop)
			logged := &logtest.Buffer{}
			step := finalMetricsStep(on, delivery, registry, slog.New(slog.NewJSONHandler(logged, nil)), stop)
			if step == nil {
				t.Fatal("the shutdown has no step to join its stamp sender")
			}
			step(true)
			if !stopped {
				t.Fatal("the final step returned before its stamp sender was joined")
			}
			stop()
			metric := "envoy_dispatch_live_delivery_commit_stamps_abandoned_total"
			if got := seriesCount(t, string(registry.Text(metric)), metric+`{reason="shutdown"}`); got != 1 {
				t.Fatalf("the joined sender abandoned %g event stamps, want its one unsent stamp", got)
			}
			if !on {
				if logged.String() != "" {
					t.Fatalf("disabled final metrics wrote %q", logged.String())
				}
				return
			}
			lines, _ := finalLines(t, logged)
			if got := seriesCount(t, finalText(lines), metric+`{reason="shutdown"}`); got != 1 {
				t.Fatalf("the final metrics recorded %g abandoned event stamps, want its one stamp after the sender joined", got)
			}
		})
	}
}
