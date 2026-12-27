package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/publishertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	ciReconcileOwner      = "Acme"
	ciReconcileName       = "Widgets"
	ciReconcileRepository = ciReconcileOwner + "/" + ciReconcileName
	ciReconcileHeadSHA    = "abcdef1234567890abcdef1234567890abcdef12"
	ciReconcileVerdictApp = "5341243"
)

func TestTheCIReconcilePassRunsInTheDispatchProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCIReconcileHead(t, database)
	_, natsURL := testnats.Start(t)
	ci := makeCIStateBucket(t, natsURL)
	t.Cleanup(ci.StopWatch)
	github := startCIReconcileGitHub(t)
	_, pemText := githubtest.Key(t)

	bucket := ciStateBucket(t, natsURL)
	key := cistore.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
	if entry, err := bucket.Get(key); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the CI bucket holds a record of %s before the process starts (%v, %v), so a record read later need not be the pass's", key, entry, err)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL,
		Env: map[string]string{
			"DISPATCH_APP_CLIENT_ID":                   "Iv1.cireconcile",
			"DISPATCH_APP_PEM_B64":                     pemText,
			"DISPATCH_GITHUB_API_BASE":                 github.URL,
			"DISPATCH_VERDICT_APP_ID":                  ciReconcileVerdictApp,
			"DISPATCH_TEST_CI_RECONCILE_INTERVAL":      "1s",
			"DISPATCH_TEST_CI_RECONCILE_AT_START":      "1",
			"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
		},
	})
	process.waitHealthy(t)
	process.WaitForOutput(t, `msg="dispatch duty: leased pass ran" lease=ci-reconcile`)
	waitForCIReconcilePasses(t, process, "a pass that took the one unread head up and read it whole", func(passes []map[string]string) bool {
		for _, pass := range passes {
			if pass["heads_unread"] == "1" && pass["heads_recorded"] == "0" && pass["heads"] == "1" && pass["requests"] == "2" &&
				pass["heads_failed"] == "0" && pass["rate_limited"] == "false" {
				return true
			}
		}
		return false
	})
	awaitCIReconcileHeadRecord(t, bucket, key)
}

func TestCIVerificationReadsWithoutGitHubLoops(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	ci := makeCIStateBucket(t, natsURL)
	t.Cleanup(ci.StopWatch)
	bucket := ciStateBucket(t, natsURL)
	head := cistore.State{
		Owner: "acme", Repo: "widgets", Number: "17", SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		VerifiedRev: 18446744073709551615, VerifiedStream: 1795305734588519172,
	}
	encoded, err := json.Marshal(head)
	if err != nil {
		t.Fatalf("encode a CI head record: %v", err)
	}
	if _, err := bucket.Put(cistore.Key(head.Owner, head.Repo, head.Number, head.SHA), encoded); err != nil {
		t.Fatalf("seed a CI head record: %v", err)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL})
	process.waitHealthy(t)
	issue, _ := process.createIssue(t)
	process.call(t, http.MethodPut, "/api/v1/projects/STOP/default-repository", `{"repo":"acme/widgets"}`, http.StatusOK)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/ci-verification?issue=" + issue +
			"&owner=acme&repo=widgets&number=17&sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		body := process.call(t, http.MethodGet, path, "", http.StatusOK)
		var answer map[string]json.RawMessage
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("%s: decode CI verification %s: %v", version, body, err)
		}
		if len(answer) != 2 || string(answer["verified_rev"]) != `"18446744073709551615"` ||
			string(answer["verified_stream"]) != `"1795305734588519172"` {
			t.Fatalf("%s: CI verification = %s, want only the exact stored decimal strings", version, body)
		}
	}
	broken := strings.Repeat("b", 40)
	if _, err := bucket.Put(cistore.Key(head.Owner, head.Repo, head.Number, broken), []byte("{")); err != nil {
		t.Fatalf("seed a CI head record that does not decode: %v", err)
	}
	for _, row := range []struct {
		sha    string
		status int
		code   string
	}{
		{broken, http.StatusInternalServerError, "INTERNAL"},
		{strings.Repeat("c", 40), http.StatusNotFound, "NOT_FOUND"},
	} {
		path := "/api/v1/ci-verification?issue=" + issue + "&owner=acme&repo=widgets&number=17&sha=" + row.sha
		body := process.call(t, http.MethodGet, path, "", row.status)
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(body, &refusal); err != nil || refusal.Code != row.code {
			t.Fatalf("CI verification of head %s = %s, want %d %s", row.sha, body, row.status, row.code)
		}
	}
}

func ciReconcilePasses(output string) []map[string]string {
	var passes []map[string]string
	for line := range strings.Lines(output) {
		if !strings.Contains(line, `msg="ci reconcile pass"`) {
			continue
		}
		fields := map[string]string{}
		for _, word := range strings.Fields(line) {
			key, value, ok := strings.Cut(word, "=")
			if !ok {
				continue
			}
			fields[key] = strings.Trim(value, `"`)
		}
		passes = append(passes, fields)
	}
	return passes
}

func waitForCIReconcilePasses(t *testing.T, process *dispatchProcess, what string, enough func([]map[string]string) bool) []map[string]string {
	t.Helper()
	var passes []map[string]string
	testwait.Until(t, what, func() (fmt.Stringer, bool) {
		passes = ciReconcilePasses(process.Output.String())
		return process.Output, enough(passes)
	})
	return passes
}

func awaitCIReconcileHeadRecord(t *testing.T, bucket natsgo.KeyValue, key string) {
	t.Helper()
	testwait.Until(t, "the CI bucket's record of the one head holding build's run, the tester verdict and the check suite", func() (string, bool) {
		entry, err := bucket.Get(key)
		if err != nil {
			return fmt.Sprintf("no record of %s: %v", key, err), false
		}
		var state cistore.State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			return fmt.Sprintf("the record of %s does not decode: %v", key, err), false
		}
		build, tester := state.Checks["build"], state.Checks["tester"]
		suite := false
		for _, s := range state.Suites {
			suite = suite || (s.ID == "21" && s.Status == "completed" && s.Conclusion == "success")
		}
		held := uint64(build.CheckRunID) == 11 && build.Status == "completed" && build.Conclusion == "success" &&
			uint64(tester.CheckRunID) == 12 && tester.Status == "completed" && tester.Conclusion == "success" && suite
		return fmt.Sprintf("checks %+v, suites %+v", state.Checks, state.Suites), held
	})
}

func seedCIReconcileHead(t *testing.T, database *store.Store) {
	t.Helper()
	eventAt := time.Now().Add(-time.Hour)
	read := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
		Repo: ciReconcileRepository, Number: 7, HeadSHA: ciReconcileHeadSHA, HeadRef: "topic", BaseRef: "main",
		State: "open", AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: "https://github.com/" + ciReconcileRepository + "/pull/7", EventAt: &eventAt, CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store the head row of %s#7: %v", ciReconcileRepository, err)
	}
}

func startCIReconcileGitHub(t *testing.T) *httptest.Server {
	t.Helper()
	installation := map[string]any{
		"id":          1,
		"app_slug":    "cireconcile",
		"permissions": map[string]string{"checks": "read", "pull_requests": "read", "contents": "read"},
	}
	write := func(w http.ResponseWriter, status int, payload any) {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Errorf("encode the stand-in's answer: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, installation)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusCreated, map[string]any{
			"token":      "ghs_cireconcile",
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the CI reconcile pass listed a repository's open pull requests")
		write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"total_count": 2, "check_runs": []map[string]any{
			{
				"id": 11, "name": "build", "head_sha": ciReconcileHeadSHA,
				"status": "completed", "conclusion": "success",
				"completed_at": "2026-01-02T03:04:05Z",
				"app":          map[string]any{"id": 777},
			},
			{
				"id": 12, "name": "tester", "head_sha": ciReconcileHeadSHA,
				"status": "completed", "conclusion": "success",
				"completed_at": "2026-01-02T03:04:06Z",
				"app":          map[string]any{"id": json.Number(ciReconcileVerdictApp)},
			},
		}})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-suites", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"total_count": 1, "check_suites": []map[string]any{
			{
				"id": 21, "head_sha": ciReconcileHeadSHA,
				"status": "completed", "conclusion": "success",
				"updated_at": "2026-01-02T03:04:07Z",
			},
		}})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/hook/deliveries" {
			write(w, http.StatusOK, []any{})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	})
	return githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

func TestCIReconcileWriterKeepsTheWindowsAndTheBotsRunsOutOfTheOtherAppsRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	listener := makeCIStateBucket(t, natsURL)
	t.Cleanup(listener.StopWatch)
	client := connectReconcilerClient(t, natsURL, natsURL)
	bucket := ciStateBucket(t, natsURL)
	_, pemText := githubtest.Key(t)
	const windowApp = 4242
	app := &auth.AppConfig{ID: windowApp, ClientID: "Iv1.cireconcile", PEM: pemText}
	reconciler, err := ciReconciler(client, database, app, "http://"+testport.Refused(t), ciReconcileVerdictApp,
		time.Minute, &registeredInstance{}, nil, nil, newCIVerifyWatch(), clocktest.TimeoutsAtGiveUp(t, clock.Real()))
	if err != nil || reconciler == nil {
		t.Fatalf("build the CI reconciler: %v, %v", reconciler, err)
	}
	writer, err := reconciler.Open()
	if err != nil {
		t.Fatalf("bind the reconciler's CI record writer: %v", err)
	}
	completed := time.Now().UTC().Truncate(time.Second)
	for i, row := range []struct{ name, app string }{
		{checknames.MergeWindowCheck, strconv.Itoa(windowApp)},
		{checknames.MergeBotCheck, strconv.FormatInt(mergewindow.MergeBotApp, 10)},
	} {
		number := strconv.Itoa(i + 1)
		run := func(id uint64, app, conclusion string, at time.Time) contracts.CIObservation {
			return contracts.CIObservation{
				Owner: ciReconcileOwner, Repo: ciReconcileName, Number: number, SHA: ciReconcileHeadSHA,
				AppID: app, CheckName: row.name, CheckRunID: id, Status: "completed", Conclusion: conclusion,
				ObservedAt: at.Format(time.RFC3339), CompletedAt: at.Format(time.RFC3339),
			}
		}
		own := run(100, row.app, "failure", completed)
		foreign := run(101, "15368", "success", completed.Add(time.Minute))
		head := contracts.CIHead{Owner: ciReconcileOwner, Repo: ciReconcileName, Number: number, SHA: ciReconcileHeadSHA}
		if _, err := writer.RecordHeadRuns(t.Context(), head, []contracts.CIObservation{own, foreign}); err != nil {
			t.Fatalf("record App %s's %s run beside another App's newer run: %v", row.app, row.name, err)
		}
		entry, err := bucket.Get(cistore.Key(ciReconcileOwner, ciReconcileName, number, ciReconcileHeadSHA))
		if err != nil {
			t.Fatalf("read the record of %s: %v", row.name, err)
		}
		var state cistore.State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			t.Fatalf("decode the record of %s: %v", row.name, err)
		}
		if primary := state.Checks[row.name]; uint64(primary.CheckRunID) != foreign.CheckRunID {
			t.Fatalf("the record's %s check is run %d, want the other App's newer run %d", row.name, primary.CheckRunID, foreign.CheckRunID)
		}
		for filed, held := range state.ChecksByApp[row.name] {
			if filed == row.app || uint64(held.CheckRunID) == own.CheckRunID {
				t.Errorf("the reconciler's writer filed App %s's own %s run %d among the other Apps' runs under App %s: %+v",
					row.app, row.name, own.CheckRunID, filed, state.ChecksByApp)
			}
		}
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestDispatchCIVerifyWatchEndPreservesCloseReserve(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	makeCIStateBucket(t, url)
	hold := testnats.StartHandshakeHold(t, url)
	publisher := connectReconcilerClient(t, url, hold.URL())
	conn := publisher.Connection()

	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	logger := logging.NewWithWriter("dispatch", &logged)
	requests := cistore.NewVerifyWatch(logger)
	writer, err := cistore.OpenWriter(conn, publisher.JS(), logger, requests, cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the CI writer on Dispatch's publisher: %v", err)
	}
	if _, err := writer.VerifyRequests(t.Context()); err != nil {
		t.Fatalf("start and follow the real CI verify requests watch: %v", err)
	}
	hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}

	fake := clocktest.New(time.Time{})
	reserveAt := fake.Now().Add(time.Second)
	entered, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		endCIVerifyWatch(fake, func(ctx context.Context) {
			close(entered)
			requests.End(ctx)
		}, reserveAt)
	}()
	testwait.Receive(t, "CI verify watch to start ending", entered)
	reachExitBound(t, fake, reserveAt, ended)
	testnats.RequireLockHeld(t, conn)
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestDispatchCIVerifyWatchBoundsTheWholeEnd(t *testing.T) {
	release, entered := make(chan struct{}), make(chan struct{})
	defer close(release)
	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	fake := clocktest.New(time.Time{})
	due := fake.Now().Add(time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		endCIVerifyWatch(fake, func(context.Context) {
			close(entered)
			<-release
		}, due)
	}()
	testwait.Receive(t, "the watch's still-blocked End call to begin", entered)
	reachExitBound(t, fake, due, done)
	cause, _ := oneShutdownWarning(t, &logged)["error"].Any().(error)
	if !errors.Is(cause, context.DeadlineExceeded) {
		t.Errorf("watch timeout cause = %v, want context deadline exceeded", cause)
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestDispatchCIVerifyWatchSkipsEndAfterExitDeadline(t *testing.T) {
	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	fake := clocktest.New(time.Time{})
	deadline := fake.Now().Add(-time.Second)
	entered := make(chan struct{})
	endCIVerifyWatch(fake, func(context.Context) { close(entered) }, deadline)
	select {
	case <-entered:
		t.Fatal("Dispatch tried to end the watch after the exit deadline")
	default:
	}
	warning := oneShutdownWarning(t, &logged)
	if value := warning["deadline"]; value.Kind() != slog.KindTime || !value.Time().Equal(deadline) {
		t.Fatalf("watch skip deadline = %v, want %v", value, deadline)
	}
}

func connectReconcilerClient(t *testing.T, server, via string) *bus.Client {
	t.Helper()
	publishertest.ProvisionStream(t, []string{server}, testnatsstream.Settings{})
	logged := &logtest.Buffer{}
	client, err := bus.Connect([]string{via}, (bootConfig{}).serverClient(bus.WithEnvironment(bootEnvironment(nil).lookup), bus.WithName("dispatch"),
		bus.WithLogger(slog.New(slog.NewJSONHandler(logged, nil))))...)
	if err != nil {
		t.Fatalf("connect Dispatch's publisher: %v", err)
	}
	t.Cleanup(client.Close)
	testwait.Until(t, "Dispatch's publisher to connect and read the deployed subjects", func() (string, bool) {
		if client.Connected() && client.HookedConnectionEvents() >= 1 {
			return "", true
		}
		return fmt.Sprintf("connected %t, hooked events %d, logged %s", client.Connected(), client.HookedConnectionEvents(), logged.String()), false
	})
	if exists, err := client.StreamExists(testnats.Context(t)); err != nil || !exists {
		t.Fatalf("Dispatch's publisher read %s: exists %t, %v; want it there", bus.Stream, exists, err)
	}
	return client
}
