package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/auth"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/mergebot"
	"github.com/cybermonklabs/legion/dispatch/internal/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/githubtest"
)

const (
	requestsRepo      = "acme/requests"
	requestsHead      = "3131313131313131313131313131313131313131"
	requestsGroup     = "2121212121212121212121212121212121212121"
	requestsStaged    = "5151515151515151515151515151515151515151"
	requestsStagingID = "019404f0-0000-7000-8000-000000000151"
	requestsRef       = "automation/merge-bot/" + requestsStagingID + "/1"
	requestsPasses    = 3
	requestsPerms     = `{"actions":"read","checks":"read","contents":"read","metadata":"read","pull_requests":"read"}`
)

type passCount struct{ total, charged, listings, attempts, jobs int }

func mainPass(total, charged, listings, attempts int) passCount {
	return passCount{total: total, charged: charged, listings: listings, attempts: attempts}
}

var mainPassCounts = map[string][requestsPasses]passCount{
	"window/store_lacks_run":                {mainPass(4, 4, 1, 0), mainPass(1, 0, 1, 0), mainPass(1, 0, 1, 0)},
	"outcome/store_lacks_run":               {mainPass(4, 4, 1, 1), mainPass(1, 0, 1, 0), mainPass(1, 0, 1, 0)},
	"staging/store_lacks_run":               {mainPass(5, 5, 1, 0), mainPass(3, 0, 1, 0), mainPass(3, 0, 1, 0)},
	"event_run/store_lacks_run":             {mainPass(4, 4, 1, 0), mainPass(2, 0, 1, 0), mainPass(2, 0, 1, 0)},
	"staging_other_rerun/store_lacks_run":   {mainPass(5, 5, 1, 1), mainPass(3, 1, 1, 1), mainPass(3, 1, 1, 1)},
	"event_run_other_rerun/store_lacks_run": {mainPass(5, 5, 1, 1), mainPass(3, 1, 1, 1), mainPass(3, 1, 1, 1)},
}

type plant int

const (
	plantNone plant = iota
	plantFresh
	plantNotModified
)

type requestsGitHub struct {
	t          *testing.T
	otherRerun bool
	mu         sync.Mutex
	count      passCount
	plant      plant
	planted    bool
}

func (f *requestsGitHub) answer(r *http.Request) (int, string) {
	const actions = "/repos/" + requestsRepo + "/actions/"
	path, query := r.URL.Path, r.URL.Query()
	switch {
	case r.Method == http.MethodGet && (path == "/repos/"+requestsRepo+"/installation" || path == "/app/installations/1"):
		return http.StatusOK, `{"id":1,"permissions":` + requestsPerms + `}`
	case r.Method == http.MethodPost && path == "/app/installations/1/access_tokens":
		return http.StatusCreated, fmt.Sprintf(`{"token":"ghs_requests","expires_at":%q,"permissions":%s}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339), requestsPerms)
	case r.Method == http.MethodGet && path == "/app":
		return http.StatusOK, `{"id":42,"slug":"merge-bot-requests"}`
	case r.Method == http.MethodGet && path == actions+"workflows/ci.yaml/runs":
		var run string
		switch query.Get("event") + " " + query.Get("head_sha") {
		case "pull_request " + requestsHead:
			run = `{"id":31,"run_attempt":1,"head_sha":"` + requestsHead + `","event":"pull_request","path":".github/workflows/ci.yaml","head_branch":"feature",` +
				`"status":"completed","conclusion":"success","created_at":"2026-12-07T09:00:00Z","run_started_at":"2026-12-07T09:00:00Z","updated_at":"2026-12-07T09:30:00Z"}`
		case "merge_group " + requestsGroup:
			run = `{"id":21,"run_attempt":2,"head_sha":"` + requestsGroup + `","event":"merge_group","path":".github/workflows/ci.yaml",` +
				`"status":"completed","conclusion":"success","created_at":"2026-12-07T09:00:00Z","run_started_at":"2026-12-07T09:20:00Z","updated_at":"2026-12-07T09:30:00Z"}`
		case "push " + requestsStaged:
			run = `{"id":501,"run_attempt":1,"head_sha":"` + requestsStaged + `","event":"push","path":".github/workflows/ci.yaml","head_branch":"` + requestsRef + `",` +
				`"status":"in_progress","created_at":"2026-12-07T09:00:00Z","run_started_at":"2026-12-07T09:00:00Z","updated_at":"2026-12-07T09:05:00Z","actor":{"login":"merge-bot-requests[bot]"}}`
			if f.otherRerun {
				return http.StatusOK, `{"total_count":2,"workflow_runs":[` + run + `,{"id":401,"run_attempt":2,"head_sha":"` + requestsStaged + `","event":"push",` +
					`"path":".github/workflows/ci.yaml","head_branch":"automation/merge-bot/019404f0-0000-7000-8000-000000000141/1","status":"completed","conclusion":"success",` +
					`"created_at":"2026-12-07T08:00:00Z","run_started_at":"2026-12-07T08:20:00Z","updated_at":"2026-12-07T08:30:00Z","actor":{"login":"merge-bot-requests[bot]"}}]}`
			}
		default:
			return http.StatusOK, `{"total_count":0,"workflow_runs":[]}`
		}
		return http.StatusOK, `{"total_count":1,"workflow_runs":[` + run + `]}`
	case r.Method == http.MethodGet && path == actions+"runs/21/attempts/1":
		return http.StatusOK, `{"id":21,"run_attempt":1,"head_sha":"` + requestsGroup + `","event":"merge_group","status":"completed","conclusion":"failure","updated_at":"2026-12-07T09:10:00Z"}`
	case r.Method == http.MethodGet && path == actions+"runs/31/attempts/1/jobs":
		return http.StatusOK, `{"total_count":1,"jobs":[{"name":"` + mergebot.CICheck + `","head_sha":"` + requestsHead + `","run_attempt":1,"status":"completed","conclusion":"success",` +
			`"check_run_url":"https://api.github.com/repos/acme/requests/check-runs/3101","steps":[{"name":"Set up job","status":"completed","conclusion":"success"}]}]}`
	case r.Method == http.MethodGet && path == actions+"runs/501/attempts/1/jobs":
		return http.StatusOK, `{"total_count":1,"jobs":[{"name":"shard","head_sha":"` + requestsStaged + `","run_attempt":1,"status":"in_progress",` +
			`"check_run_url":"https://api.github.com/repos/acme/requests/check-runs/5011","steps":[]}]}`
	}
	f.t.Logf("the fake GitHub answers 404 to %s %s", r.Method, r.URL)
	return http.StatusNotFound, `{"message":"Not Found"}`
}

func (f *requestsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	status, body := f.answer(r)
	notModified := false
	if r.Method == http.MethodGet && status == http.StatusOK {
		digest := sha256.Sum256([]byte(body))
		etag := `"` + hex.EncodeToString(digest[:8]) + `"`
		w.Header().Set("ETag", etag)
		notModified = r.Header.Get("If-None-Match") == etag
	}
	f.mu.Lock()
	f.count.total++
	if !notModified {
		f.count.charged++
	}
	if strings.HasSuffix(r.URL.Path, "/actions/workflows/ci.yaml/runs") {
		f.count.listings++
	}
	if strings.HasSuffix(r.URL.Path, "/jobs") {
		f.count.jobs++
	}
	if strings.Contains(r.URL.Path, "/attempts/") && !strings.HasSuffix(r.URL.Path, "/jobs") {
		f.count.attempts++
	}
	f.mu.Unlock()
	if notModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, body)
}

func (f *requestsGitHub) startPass(planting plant) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count, f.plant, f.planted = passCount{}, planting, false
}

func (f *requestsGitHub) endPass() passCount {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count
}

func (f *requestsGitHub) takePlant(r *http.Request) plant {
	f.mu.Lock()
	defer f.mu.Unlock()
	listing := strings.HasSuffix(r.URL.Path, "/actions/workflows/ci.yaml/runs")
	if f.planted || r.Method != http.MethodGet || f.plant == plantNone || f.plant == plantNotModified && !listing {
		return plantNone
	}
	f.planted = true
	return f.plant
}

type plantingTransport struct {
	base http.RoundTripper
	fake *requestsGitHub
}

func (p plantingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := p.base.RoundTrip(r)
	if err != nil {
		return response, err
	}
	again := r.Clone(r.Context())
	switch p.fake.takePlant(r) {
	case plantNone:
		return response, nil
	case plantFresh:
		again.Header.Del("If-None-Match")
	case plantNotModified:
		again.Header.Set("If-None-Match", response.Header.Get("ETag"))
	}
	if extra, err := p.base.RoundTrip(again); err == nil {
		_, _ = io.Copy(io.Discard, extra.Body)
		_ = extra.Body.Close()
	}
	return response, nil
}

func runRequestsCase(t *testing.T, kind, record string, planting plant) []passCount {
	t.Helper()
	stored, serving := record != "store_lacks_run", record != "lane_not_serving"
	kind, otherRerun := strings.CutSuffix(kind, "_other_rerun")
	database := storetest.Open(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	storeRun := func(run int64, attempt int, sha, event, branch, status, conclusion string) {
		t.Helper()
		exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch, status, conclusion,
			run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			values ($1::bigint, $2::int, $1::bigint + 1000, $3, $4, '.github/workflows/ci.yaml', $5, $6, $7, $8, now() - interval '10 minutes',
			now() - interval '5 minutes', now(), now(), now(), now(), 1, 1, 'requests')`, run, attempt, requestsRepo, sha, event, branch, status, conclusion)
	}
	exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'requests', 'test', now() - interval '1 day', 1, 0, 'lane-control:1:requests', '{}', $1::boolean,
		case when $1::boolean then now() - interval '1 hour' end)`, serving)

	fake := &requestsGitHub{t: t, otherRerun: otherRerun}
	server := githubtest.Serve(t, githubtest.Spec{Handle: fake.serve})
	own := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(own.CloseIdleConnections)
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.requests", PEM: pem}, server.URL,
		githubapp.WithHTTPClient(&http.Client{Transport: plantingTransport{base: own, fake: fake}}))
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "the request harness serves no conflict worker", http.StatusServiceUnavailable)
	}))
	t.Cleanup(refusing.Close)
	mode := mergebot.ModePrint
	if kind == "staging" {
		mode = mergebot.ModeStage
	}
	bot := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{requestsRepo: mode}, MergeBotGroupSizes: mergebot.GroupSizes{requestsRepo: 4}},
		database.Pool, client, core.Deps{Store: database}, conflicts.NewClient(refusing.URL, nil), mergeBotWriter{}, nil)

	var pass func()
	switch kind {
	case "window":
		if stored {
			conclusion := "success"
			if record == "stored_failure" {
				conclusion = "failure"
			}
			storeRun(31, 1, requestsHead, "pull_request", "feature", "completed", conclusion)
		}
		pass = func() {
			if fact := bot.OwnCI(t.Context(), requestsRepo, 7, requestsHead, "main"); fact.State != mergebot.OwnCIPassed || fact.Run != 31 {
				t.Errorf("the own-CI read answered %+v, want run 31 passed", fact)
			}
		}
	case "outcome":
		if stored {
			storeRun(21, 1, requestsGroup, "merge_group", "gh-readonly-queue/main/pr-7", "completed", "failure")
			storeRun(21, 2, requestsGroup, "merge_group", "gh-readonly-queue/main/pr-7", "completed", "success")
		}
		pass = func() {
			if runs, err := bot.GitHub.MergeGroupRuns(t.Context(), requestsRepo, requestsGroup); err != nil || len(runs) != 2 {
				t.Errorf("the merge group's runs read %+v, %v; want both attempts of run 21", runs, err)
			}
		}
	case "event_run":
		if stored {
			storeRun(501, 1, requestsStaged, "push", requestsRef, "in_progress", "")
		}
		pass = func() {
			runs, err := bot.StagingGitHub.EventRun(t.Context(), requestsRepo, requestsStaged, mergebot.StagingRunEvent, 501)
			if err != nil || len(runs) != 1 || runs[0].ID != 501 || runs[0].Branch != requestsRef || runs[0].Completed {
				t.Errorf("the bound push run read %+v, %v; want run 501 running on %s", runs, err, requestsRef)
			}
		}
	case "staging":
		id := uuid.MustParse(requestsStagingID)
		stagings := mergebotstore.New(database.Pool)
		if ok, err := stagings.StartStaging(t.Context(), mergebot.Staging{Repo: requestsRepo, ID: id, Group: id, BaseSHA: strings.Repeat("c", 40),
			Members: []mergebot.Member{{Number: 7, Head: requestsHead}}}, nil); err != nil || !ok {
			t.Fatalf("seed the staging: %t, %v", ok, err)
		}
		if ok, err := stagings.RecordStagingBuild(t.Context(), requestsRepo, id, requestsStaged, strings.Repeat("b", 40), []string{requestsStaged}); err != nil || !ok {
			t.Fatalf("seed the staging's build: %t, %v", ok, err)
		}
		var bound any = int64(501)
		if otherRerun {
			bound = nil
		}
		exec(`insert into merge_bot_staging_pushes (repo, staging, n, ref, reason, sent_at, run) values ($1, $2, 1, $3, 'first', now() - interval '20 minutes', $4::bigint)`,
			requestsRepo, requestsStagingID, requestsRef, bound)
		if stored {
			storeRun(501, 1, requestsStaged, "push", requestsRef, "in_progress", "")
		}
		pass = func() {
			exec(`delete from merge_bot_outcome_claims`)
			exec(`delete from merge_bot_staging_claims`)
			bot.OnPass(t.Context(), requestsRepo)
			bot.Step(t.Context())
		}
	}
	counts := make([]passCount, requestsPasses)
	for i := range counts {
		fake.startPass(planting)
		pass()
		counts[i] = fake.endPass()
	}
	if kind == "staging" {
		var waiting bool
		var run int64
		if err := database.Pool.QueryRow(t.Context(), `select s.ended_at is null and (select count(*) from merge_bot_staging_pushes p where p.repo = s.repo and p.staging = s.id) = 1,
			(select coalesce(p.run, 0) from merge_bot_staging_pushes p where p.repo = s.repo and p.staging = s.id and p.n = 1)
			from merge_bot_stagings s where s.repo = $1 and s.id = $2`, requestsRepo, requestsStagingID).Scan(&waiting, &run); err != nil || !waiting || run != 501 {
			t.Errorf("the staging ended, intended another push or did not bind its push to run 501 (waiting %t, run %d, %v), want it waiting on run 501", waiting, run, err)
		}
	}
	return counts
}

func exceeded(c, bound passCount) []string {
	var over []string
	for _, counter := range []struct {
		name      string
		got, most int
	}{{"total", c.total, bound.total}, {"charged", c.charged, bound.charged}, {"listings", c.listings, bound.listings}} {
		if counter.got > counter.most {
			over = append(over, counter.name)
		}
	}
	return over
}

func overBound(counts []passCount, bound []passCount) []string {
	var over []string
	for i, c := range counts {
		b := bound[i]
		if names := exceeded(c, b); len(names) > 0 {
			over = append(over, fmt.Sprintf("pass %d sent total %d, charged %d, listings %d; the bound is %d, %d, %d (over: %s)",
				i+1, c.total, c.charged, c.listings, b.total, b.charged, b.listings, strings.Join(names, ", ")))
		}
	}
	return over
}

func logPassCounts(t *testing.T, name string, counts []passCount) {
	t.Helper()
	for i, c := range counts {
		t.Logf("%s pass %d: total %d, charged %d, listings %d, attempt reads %d, jobs reads %d", name, i+1, c.total, c.charged, c.listings, c.attempts, c.jobs)
	}
}

// Bot.OwnCI, Bot.GitHub.MergeGroupRuns, Bot.StagingGitHub.EventRun, and Bot.OnPass followed by
// Bot.Step on an in-flight staging whose push run is running send no more GitHub requests per pass
// than main does, against a fake GitHub that answers 304 to a matching If-None-Match. Each pass
// lists the runs once from GitHub whatever the CI record holds: the runs whole while the CI lane
// serves (stored), none (store_lacks_run), or the runs while the lane is active and not serving
// (lane_not_serving). Every record is bounded by main's store_lacks_run counts, main's read of
// GitHub. The staging's push was sent past the run grace, so a Step that does not find run 501 on
// its ref cancels the push, which ends the staging or intends push 2; the staging must still wait
// on its one push, bound to run 501. In the _other_rerun kinds GitHub also lists the bot's run 401
// at the same commit on another staging's ref, at its second attempt, and cannot read its first
// attempt: the bound run's read answers run 501 all the same, and the staging, whose push starts
// unbound there, finds run 501 on its ref and binds it. Each Step pass reads the run's jobs, the
// pass that binds the run included, so a Step that does nothing fails. A case with no recorded main
// count fails. Two planted controls check the bound: a pass that sends its first request again
// without If-None-Match (planted_excess) is over it, and a pass that sends one runs listing again
// with the ETag GitHub answered (planted_not_modified) is over it in total and listings alone, its
// charged count unchanged.
func TestMergeBotPassesSendNoMoreGitHubRequestsThanMain(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"window", "outcome", "staging", "event_run", "staging_other_rerun", "event_run_other_rerun"} {
		for _, record := range []string{"stored", "store_lacks_run", "lane_not_serving"} {
			name := kind + "/" + record
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				counts := runRequestsCase(t, kind, record, plantNone)
				logPassCounts(t, name, counts)
				for i, c := range counts {
					if c.listings != 1 {
						t.Errorf("%s pass %d listed runs %d times, want once from GitHub whatever the CI record holds", name, i+1, c.listings)
					}
					if strings.HasPrefix(kind, "staging") && c.jobs == 0 {
						t.Errorf("%s pass %d read no jobs, want the bound run's jobs read", name, i+1)
					}
				}
				bound := kind + "/store_lacks_run"
				measured, recorded := mainPassCounts[bound]
				if !recorded {
					t.Errorf("%s: no count of main's is recorded", bound)
					return
				}
				for _, over := range overBound(counts, measured[:]) {
					t.Errorf("%s sends more than main's %s: %s", name, bound, over)
				}
			})
		}
	}
	const planted = "window/store_lacks_run"
	t.Run("planted_excess", func(t *testing.T) {
		t.Parallel()
		bound, recorded := mainPassCounts[planted]
		if !recorded {
			t.Fatalf("%s: no count of main's is recorded", planted)
		}
		counts := runRequestsCase(t, "window", "store_lacks_run", plantFresh)
		logPassCounts(t, planted+" with one request planted", counts)
		over := overBound(counts, bound[:])
		t.Logf("the bound check reports %q", over)
		if len(over) != requestsPasses {
			t.Errorf("the bound check found %d of %d passes over it, though each sent one request more", len(over), requestsPasses)
		}
	})
	t.Run("planted_not_modified", func(t *testing.T) {
		t.Parallel()
		bound, recorded := mainPassCounts[planted]
		if !recorded {
			t.Fatalf("%s: no count of main's is recorded", planted)
		}
		counts := runRequestsCase(t, "window", "store_lacks_run", plantNotModified)
		logPassCounts(t, planted+" with one 304 listing planted", counts)
		t.Logf("the bound check reports %q", overBound(counts, bound[:]))
		for i, c := range counts {
			if names := exceeded(c, bound[i]); !slices.Equal(names, []string{"total", "listings"}) {
				t.Errorf("pass %d sent one 304 listing more, and the bound check found it over in %q, want total and listings alone", i+1, names)
			}
		}
	})
}

// Bot.OwnCI answers from GitHub where the CI record holds the pull request's run whole and the CI
// lane serves: the record says the run failed and GitHub says it passed, and each read answers
// GitHub's run 31 passed after one runs listing.
func TestMergeBotReadsItsOwnCIFromGitHubWhereTheCIRecordIsWhole(t *testing.T) {
	t.Parallel()
	for i, c := range runRequestsCase(t, "window", "stored_failure", plantNone) {
		if c.listings != 1 {
			t.Errorf("read %d listed runs %d times, want once from GitHub", i+1, c.listings)
		}
	}
}
