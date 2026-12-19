package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// What the reconcile stand-in below serves: the repository under the name and id GitHub itself
// answers with, which pull_request_heads stores and every record is keyed by, and the one open
// pull request's head the pass reads the checks of.
const (
	ciReconcileOwner      = "Acme"
	ciReconcileName       = "Widgets"
	ciReconcileRepository = ciReconcileOwner + "/" + ciReconcileName
	ciReconcileHeadSHA    = "abcdef1234567890abcdef1234567890abcdef12"
	// ciReconcileReviewerApp is DISPATCH_REVIEWER_APP_ID for the process, the App that created
	// the `tester` check run below; a pass that never read the variable would drop that run.
	ciReconcileReviewerApp = "5341243"
)

// The CI reconcile pass is a loop of the real envoy-dispatch binary, so this proves it there:
// the actual process, against a real NATS whose envoy_ci_state bucket the test made as the
// listener makes it (the pass creates no bucket), a loopback GitHub serving the installation
// lookup, the token mint and the two reads one head's read makes, and one open pull request's head
// row, as a `pull_request` event writes it, whose head no pass has taken up and no webhook
// recorded. The evidence is the process's own log and the bucket: the duty loop's leased pass
// under the ci-reconcile lease, a pass line that took the one unread head up and read it whole,
// and the one head's record, which an ordinary completed check run, the review App's `tester`
// verdict and the head's check suite all write. The stand-in serves no listing of open pull
// requests: a pass that asked for one would read GitHub's 404. The bucket holds no record of the
// head before the process starts, so the record read is a write of this process.
// The process's two streams are read apart. Once the pass and its record are in, and a request
// the test made has been served, the process stops: its stdout holds nothing, and each line of its
// stderr is one JSON object in the Cloud form (cloudForm), the pass's lines, a github_rate_reading
// line and the request's access line among them, whose counts are JSON numbers.
// Under -timeout 0, the pass has no deadline of its own.
func TestTheCIReconcilePassRunsInTheDispatchProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCIReconcileHead(t, database)
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	github := startCIReconcileGitHub(t)
	_, pemText := githubtest.Key(t)

	bucket := ciStateBucket(t, natsURL)
	key := cistore.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
	if entry, err := bucket.Get(key); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the CI bucket holds a record of %s before the process starts (%v, %v), so a record read later need not be the pass's", key, entry, err)
	}
	process, stdout := startDispatchStreamsApart(t, database, natsURL, map[string]string{
		"DISPATCH_APP_CLIENT_ID":   "Iv1.cireconcile",
		"DISPATCH_APP_PEM_B64":     pemText,
		"DISPATCH_GITHUB_API_BASE": github.URL,
		"DISPATCH_REVIEWER_APP_ID": ciReconcileReviewerApp,
		// Five minutes is longer than any test may wait for a pass.
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":      "1s",
		"DISPATCH_TEST_CI_RECONCILE_AT_START":      "1",
		"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
	})
	process.waitHealthy(t)
	const userAgent = "ci-reconcile-test"
	request := asUser(dispatchTestLogin)
	request.Set("User-Agent", userAgent)
	if answer := process.send(t, http.MethodGet, "/api/v1/whoami", "", request); answer.status != http.StatusOK {
		t.Fatalf("GET /api/v1/whoami while the process serves = %s, want 200", answer)
	}
	process.awaitLog(t, logLine("dispatch: reconciling the CI records GitHub's webhook never delivered", "client_id", "Iv1.cireconcile", "interval", "1s"))
	process.awaitLog(t, logLine("dispatch duty: leased pass ran", "lease", "ci-reconcile"))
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
	process.awaitLog(t, logLine(githubrate.Msg))
	accessLine := logLine(accesslog.Message, "method", http.MethodGet, "path", "/api/v1/whoami", "user_agent", userAgent, "status", "200")
	process.awaitLog(t, accessLine)

	stopDispatchStreamsApart(t, process)
	if written := stdout.String(); written != "" {
		t.Errorf("the process wrote on its stdout, which carries no log line:\n%s", written)
	}
	logtest.CloudLines(t, process.Output.String())
	access := process.logLines(accessLine)[0]
	members, err := logtest.CloudLine(access.Raw)
	if err != nil {
		t.Fatalf("the access line is not in the Cloud form: %v\n%s", err, access.Raw)
	}
	for _, name := range []string{"method", "path", "user_agent"} {
		if members[name].Kind() != '"' {
			t.Errorf("the access line's %s is not a JSON string: %s", name, access.Raw)
		}
	}
	for _, name := range []string{"status", "elapsed_ms", "bytes"} {
		if members[name].Kind() != '0' {
			t.Errorf("the access line's %s is not a JSON number: %s", name, access.Raw)
		}
	}
}

func TestCIVerificationReadsWithoutGitHubLoops(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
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
	// The process's own reader (ciRecordStamps) keeps a read that failed apart from an absent
	// record: a record that does not decode answers 500, and a head with no record 404.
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

// ciStateBucket binds the CI state bucket on the test's NATS at natsURL.
func ciStateBucket(t *testing.T, natsURL string) natsgo.KeyValue {
	t.Helper()
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	bucket, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("open the CI bucket: %v", err)
	}
	return bucket
}

// ciReconcilePasses is every "ci reconcile pass" line the process has logged, oldest first, each
// as its attributes, each as logtest.Line.Field reads it.
func ciReconcilePasses(process *dispatchProcess) []map[string]string {
	var passes []map[string]string
	for _, line := range process.logLines(logLine("ci reconcile pass")) {
		fields := map[string]string{}
		for name := range line.Attrs {
			fields[name], _ = line.Field(name)
		}
		passes = append(passes, fields)
	}
	return passes
}

// waitForCIReconcilePasses waits for the pass lines the process has logged to satisfy enough,
// and answers them. The passes run a second apart.
func waitForCIReconcilePasses(t *testing.T, process *dispatchProcess, what string, enough func([]map[string]string) bool) []map[string]string {
	t.Helper()
	var passes []map[string]string
	testwait.Until(t, what, func() (fmt.Stringer, bool) {
		passes = ciReconcilePasses(process)
		return process.Output, enough(passes)
	})
	return passes
}

// awaitCIReconcileHeadRecord waits until bucket's record of the stand-in's one head, key, holds
// all it serves: the completed run 11 of build, the review App's completed `tester` run 12, and
// the completed check suite 21, each a success. A pass whose bound cut off its write of the runs
// writes no suite, so the suite can land a pass later than the runs.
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

// seedCIReconcileHead stores the stand-in's one open pull request's head row as the intake stores
// it from a `pull_request` event (delivery.UpsertPullRequestHead), its event long past the grace a
// pass leaves a head's webhooks, so the first pass takes it up.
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

// makeCIStateBucket makes envoy_ci_state on the test's NATS, as `envoy-infra buckets` makes it for
// a deployment, here through a fixture's connection (bustest.Connect), on which the listener's own
// store creates it. The pass binds that bucket through cistore.OpenWriter and creates none, so a
// process whose NATS has no bucket writes nothing at all.
func makeCIStateBucket(t *testing.T, natsURL string) *cistore.Store {
	t.Helper()
	conn := bustest.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	return listenertest.OpenCIStore(t, conn, cistore.WithTTL(time.Hour), cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
}

// startCIReconcileGitHub is the loopback GitHub the process's App calls go to, so none leaves
// this machine: the installation lookup and the token mint every installation token needs, and
// the two reads of one head. The webhook redelivery sweep's own listing answers empty, and every
// other path -- a repository's open pull requests among them -- answers GitHub's 404, as GitHub
// answers a path the App cannot see.
func startCIReconcileGitHub(t *testing.T) *httptest.Server {
	t.Helper()
	return startCIReconcileGitHubWithTester(t, ciReconcileReviewerApp)
}

// startCIReconcileGitHubWithTester is startCIReconcileGitHub whose `tester` check run, run 12,
// is one testerApp created.
func startCIReconcileGitHubWithTester(t *testing.T, testerApp string) *httptest.Server {
	t.Helper()
	return startCIReconcileGitHubWithStatuses(t, testerApp, nil)
}

// startCIReconcileGitHubWithStatuses is startCIReconcileGitHubWithTester whose installation holds
// Commit statuses, and mints tokens that hold them, so a pass reads the head's statuses
// (githubapp.Client.RepositoryTokenWithStatuses), which it answers with statuses. With no statuses
// it holds no such permission, and a pass reads none.
func startCIReconcileGitHubWithStatuses(t *testing.T, testerApp string, statuses []map[string]any) *httptest.Server {
	t.Helper()
	permissions := map[string]string{"checks": "read", "pull_requests": "read", "contents": "read"}
	if statuses != nil {
		permissions["statuses"] = "read"
	}
	installation := map[string]any{
		"id":          1,
		"app_slug":    "cireconcile",
		"permissions": permissions,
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
		token := map[string]any{
			"token":      "ghs_cireconcile",
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
		}
		if statuses != nil {
			token["permissions"] = permissions
		}
		write(w, http.StatusCreated, token)
	})
	if statuses != nil {
		mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/status", func(w http.ResponseWriter, _ *http.Request) {
			write(w, http.StatusOK, map[string]any{"state": "failure", "total_count": len(statuses), "statuses": statuses})
		})
	}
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
				"app":          map[string]any{"id": json.Number(testerApp)},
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

// ciStatusesPastTheBound is commit statuses of the stand-in's head that together pass the CI
// record's bound (cistore's maxRecordBytes, 384 KiB): nine failed statuses, each with a context, a
// link and a description at the envelope text cap in `<`, which the record writes in 6 bytes a
// character and keys by the context, so each costs the record about 48 KiB.
func ciStatusesPastTheBound() []map[string]any {
	statuses := make([]map[string]any, 9)
	for i := range statuses {
		text := strings.Repeat("<", 2044) + fmt.Sprintf("%04d", i)
		statuses[i] = map[string]any{
			"id": 31 + i, "context": text, "state": "failure", "target_url": text, "description": text,
			"created_at": "2026-01-02T03:04:08Z",
		}
	}
	return statuses
}
