package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The started-test request harness runs the merge bot's passes, 2 minutes apart as production
// paces them, over a staging whose test started and whose every read of its test then fails:
// GitHub answers 503 to each read of the staging's runs, and a build tester has no worker reader.
// It counts the GitHub requests of each pass, total and charged (a 304 answer is not charged). The
// same file runs at main, where such a test waits for ever, so main's counts below are measured,
// not derived.
const (
	limitReqRepo    = "acme/started-limit"
	limitReqHead    = "3434343434343434343434343434343434343434"
	limitReqStaged  = "5454545454545454545454545454545454545454"
	limitReqTree    = "6464646464646464646464646464646464646464"
	limitReqStaging = "019404f0-0000-7000-8000-000000000254"
	limitReqRunID   = 502
	limitReqPasses  = 60
	limitReqPerms   = `{"actions":"read","checks":"read","contents":"read","metadata":"read","pull_requests":"read"}`
)

type limitReqCount struct{ total, charged int }

// limitReqSpan is n passes in a row that each sent count.
type limitReqSpan struct {
	n     int
	count limitReqCount
}

// limitReqCase is one path: the tester, how long before the first pass the push was sent, the
// counts main and stackBase, #20230's head, the branch this change stacks on, sent on it, and the
// named limit.
type limitReqCase struct {
	tester            string
	sentAgo           string
	main, stackBase   []limitReqSpan
	lostRunAllowance  limitReqCount
	lowerTotalThanAll bool
}

// The named limit: at its test limit a started test ends lost, and its push runs again in the same
// pass. That push reads each member's change, as every push does (the pull request, its files and
// the pull request again: 3 requests for the one member here), and on the GitHub tester it lists
// the new push's runs, 1 request. The bot adds this once for each lost run, at most twice for a
// staging, as the third run with no result ends it. It charges the merge bot's App installation.
var limitReqCases = map[string]limitReqCase{
	"github": {tester: mergebot.TesterGitHub, sentAgo: "6 hours 20 minutes", lostRunAllowance: limitReqCount{4, 4}, lowerTotalThanAll: true},
	"build":  {tester: mergebot.TesterBuild, sentAgo: "9 hours 20 minutes", lostRunAllowance: limitReqCount{3, 3}},
}

type limitReqGitHub struct {
	t       *testing.T
	mu      sync.Mutex
	count   limitReqCount
	plant   bool
	planted bool
}

func (f *limitReqGitHub) answer(r *http.Request) (int, string) {
	const repo = "/repos/" + limitReqRepo
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && (path == repo+"/installation" || path == "/app/installations/1"):
		return http.StatusOK, `{"id":1,"permissions":` + limitReqPerms + `}`
	case r.Method == http.MethodPost && path == "/app/installations/1/access_tokens":
		return http.StatusCreated, fmt.Sprintf(`{"token":"ghs_limit","expires_at":%q,"permissions":%s}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339), limitReqPerms)
	case r.Method == http.MethodGet && path == "/app":
		return http.StatusOK, `{"id":42,"slug":"merge-bot-started-limit"}`
	case r.Method == http.MethodGet && strings.HasPrefix(path, repo+"/actions/"):
		return http.StatusServiceUnavailable, `{"message":"Service Unavailable"}`
	case r.Method == http.MethodGet && path == repo+"/pulls/7":
		return http.StatusOK, `{"number":7,"state":"open","merged":false,"merged_at":null,"changed_files":1,"user":{"login":"alice"},` +
			`"head":{"sha":"` + limitReqHead + `","ref":"feature","repo":{"full_name":"` + limitReqRepo + `"}},"base":{"ref":"main","repo":{"archived":false}}}`
	case r.Method == http.MethodGet && path == repo+"/pulls/7/files":
		return http.StatusOK, `[{"filename":"pkg/a.go","status":"modified"}]`
	}
	f.t.Logf("the fake GitHub answers 404 to %s %s", r.Method, r.URL)
	return http.StatusNotFound, `{"message":"Not Found"}`
}

func (f *limitReqGitHub) serve(w http.ResponseWriter, r *http.Request) {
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
	f.mu.Unlock()
	if notModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, body)
}

func (f *limitReqGitHub) startPass(plant bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count, f.plant, f.planted = limitReqCount{}, plant, false
}

func (f *limitReqGitHub) endPass() limitReqCount {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count
}

func (f *limitReqGitHub) takePlant(r *http.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.plant || f.planted || r.Method != http.MethodGet {
		return false
	}
	f.planted = true
	return true
}

// limitReqTransport sends, in a planting pass, the first GET of the pass a second time, fresh: the
// excess the harness must find.
type limitReqTransport struct {
	base http.RoundTripper
	fake *limitReqGitHub
}

func (p limitReqTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := p.base.RoundTrip(r)
	if err != nil || !p.fake.takePlant(r) {
		return response, err
	}
	again := r.Clone(r.Context())
	again.Header.Del("If-None-Match")
	if extra, err := p.base.RoundTrip(again); err == nil {
		_, _ = io.Copy(io.Discard, extra.Body)
		_ = extra.Body.Close()
	}
	return response, nil
}

// limitReqBuilder takes each push, as the conflict worker does when GitHub takes it.
type limitReqBuilder struct{}

func (limitReqBuilder) Stage(_ context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	return conflicts.StageAnswer{Commits: []string{limitReqStaged}, SHA: limitReqStaged, Tree: limitReqTree, Pushed: req.Push}, nil
}

func (limitReqBuilder) DeleteStagingRefs(context.Context, conflicts.DeleteRefsRequest) error {
	return nil
}

// limitReqTokens grants the staging's push, as the credential broker does; a grant is no GitHub
// request of the dispatch process.
type limitReqTokens struct{}

func (limitReqTokens) StagingAccess(context.Context, string, bool) (mergebot.StagingAccess, error) {
	return mergebot.StagingAccess{Token: "ghs_stage"}, nil
}

// limitReqEnd is what became of the staging after the passes.
type limitReqEnd struct {
	verdict string
	pushes  int
}

func runLimitReqCase(t *testing.T, c limitReqCase, plant bool) ([]limitReqCount, limitReqEnd) {
	t.Helper()
	database := storetest.Open(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	fake := &limitReqGitHub{t: t}
	server := githubtest.Serve(t, githubtest.Spec{Handle: fake.serve})
	own := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(own.CloseIdleConnections)
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.limit", PEM: pem}, server.URL,
		githubapp.WithHTTPClient(&http.Client{Transport: limitReqTransport{base: own, fake: fake}}))
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "the request harness serves no conflict worker", http.StatusServiceUnavailable)
	}))
	t.Cleanup(refusing.Close)
	bot := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{limitReqRepo: mergebot.ModeStage}, MergeBotGroupSizes: mergebot.GroupSizes{limitReqRepo: 4}},
		database.Pool, client, core.Deps{Store: database}, conflicts.NewClient(refusing.URL, nil), mergeBotWriter{}, nil)
	bot.Builder, bot.Tokens = limitReqBuilder{}, limitReqTokens{}

	id := uuid.MustParse(limitReqStaging)
	stagings := mergebotstore.New(database.Pool)
	if ok, err := stagings.StartStaging(t.Context(), mergebot.Staging{Repo: limitReqRepo, ID: id, Group: id, BaseSHA: strings.Repeat("c", 40),
		Members: []mergebot.Member{{Number: 7, Head: limitReqHead}}, Tester: c.tester}, nil); err != nil || !ok {
		t.Fatalf("seed the staging: %t, %v", ok, err)
	}
	if ok, err := stagings.RecordStagingBuild(t.Context(), limitReqRepo, id, limitReqStaged, limitReqTree, []string{limitReqStaged}); err != nil || !ok {
		t.Fatalf("seed the staging's build: %t, %v", ok, err)
	}
	var run any = int64(limitReqRunID)
	if c.tester == mergebot.TesterBuild {
		run = nil
		bot.BuildTester = &mergebot.BuildTester{Journal: stagings, Settings: mergebot.BuildSettings{}.WithDefaults()}
		if err := stagings.AppendBuildEvent(t.Context(), mergebot.BuildEvent{Repo: limitReqRepo, Staging: id, Push: 1, Kind: mergebot.BuildJobIntent,
			Job: "merge-bot-build-plan", Token: "limit", At: time.Now().UTC()}); err != nil {
			t.Fatalf("seed the build's Job intent: %v", err)
		}
	}
	exec(`update merge_bot_stagings set started_at = now() - $2::interval - interval '5 minutes' where repo = $1`, limitReqRepo, c.sentAgo)
	exec(`insert into merge_bot_staging_pushes (repo, staging, n, ref, reason, intended_at, sent_at, run)
		values ($1, $2, 1, $3, 'first', now() - $4::interval - interval '1 minute', now() - $4::interval, $5::bigint)`,
		limitReqRepo, limitReqStaging, conflicts.StagingRef(mergebot.StagingRefPrefix(c.tester), limitReqStaging, 1), c.sentAgo, run)

	counts := make([]limitReqCount, limitReqPasses)
	for i := range counts {
		if i > 0 {
			exec(`update merge_bot_staging_pushes set intended_at = intended_at - interval '2 minutes', sent_at = sent_at - interval '2 minutes',
				completed_at = completed_at - interval '2 minutes' where repo = $1`, limitReqRepo)
			exec(`update merge_bot_stagings set started_at = started_at - interval '2 minutes', ended_at = ended_at - interval '2 minutes' where repo = $1`, limitReqRepo)
		}
		exec(`delete from merge_bot_outcome_claims`)
		exec(`delete from merge_bot_staging_claims`)
		fake.startPass(plant)
		bot.OnPass(t.Context(), limitReqRepo)
		bot.Step(t.Context())
		counts[i] = fake.endPass()
	}
	var end limitReqEnd
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(s.verdict, ''),
		(select count(*) from merge_bot_staging_pushes p where p.repo = s.repo and p.staging = s.id)
		from merge_bot_stagings s where s.repo = $1 and s.id = $2`, limitReqRepo, limitReqStaging).Scan(&end.verdict, &end.pushes); err != nil {
		t.Fatalf("read the staging's end: %v", err)
	}
	return counts, end
}

func limitReqSpans(counts []limitReqCount) []limitReqSpan {
	var spans []limitReqSpan
	for _, c := range counts {
		if n := len(spans); n > 0 && spans[n-1].count == c {
			spans[n-1].n++
			continue
		}
		spans = append(spans, limitReqSpan{1, c})
	}
	return spans
}

func limitReqPassesOf(spans []limitReqSpan) []limitReqCount {
	var counts []limitReqCount
	for _, s := range spans {
		for range s.n {
			counts = append(counts, s.count)
		}
	}
	return counts
}

func limitReqSum(counts []limitReqCount) limitReqCount {
	var sum limitReqCount
	for _, c := range counts {
		sum.total += c.total
		sum.charged += c.charged
	}
	return sum
}

// limitReqOver names each way got sends more requests than bound: a pass over bound's pass, beyond
// one allowance for each of lost runs, and a sum over bound's sum, beyond the allowances it used, or
// beyond bound's sum itself where lower is set.
func limitReqOver(got, bound []limitReqCount, allowance limitReqCount, lost int, lower bool) []string {
	if len(bound) != len(got) {
		return []string{fmt.Sprintf("UNKNOWN: %d passes measured against %d passes of the bound", len(got), len(bound))}
	}
	var over []string
	used := 0
	for i := range got {
		extra := limitReqCount{got[i].total - bound[i].total, got[i].charged - bound[i].charged}
		if extra.total <= 0 && extra.charged <= 0 {
			continue
		}
		if used < lost && extra.total <= allowance.total && extra.charged <= allowance.charged {
			used++
			continue
		}
		over = append(over, fmt.Sprintf("pass %d sent %+v, over %+v", i+1, got[i], bound[i]))
	}
	sum, most := limitReqSum(got), limitReqSum(bound)
	if !lower {
		most = limitReqCount{most.total + used*allowance.total, most.charged + used*allowance.charged}
	}
	if sum.total > most.total || sum.charged > most.charged {
		over = append(over, fmt.Sprintf("the passes sent %+v in all, over %+v", sum, most))
	}
	return over
}

func limitReqBounds(t *testing.T, name string, c limitReqCase) map[string][]limitReqCount {
	t.Helper()
	bounds := map[string][]limitReqCount{}
	for ref, spans := range map[string][]limitReqSpan{"main": c.main, "#20230": c.stackBase} {
		if len(spans) == 0 {
			t.Errorf("UNKNOWN: the harness holds no counts of %s for %s", ref, name)
			continue
		}
		bounds[ref] = limitReqPassesOf(spans)
	}
	return bounds
}

// lostRuns is how many runs of the staging the bot ended lost: the pushes after the first.
func (e limitReqEnd) lostRuns() int { return max(e.pushes-1, 0) }

func TestMergeBotStartedTestsWhoseReadsFailSendNoMoreGitHubRequestsThanMain(t *testing.T) {
	for _, name := range []string{"github", "build"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := limitReqCases[name]
			counts, end := runLimitReqCase(t, c, false)
			spans := limitReqSpans(counts)
			t.Logf("%s: %d passes sent %+v in all, as spans %+v; the staging ended %q with %d pushes", name, len(counts), limitReqSum(counts), spans, end.verdict, end.pushes)
			if name == "github" && counts[0].total == 0 {
				t.Fatalf("UNKNOWN: the first pass sent no GitHub request, so the harness saw no failing read")
			}
			for ref, bound := range limitReqBounds(t, name, c) {
				if over := limitReqOver(counts, bound, c.lostRunAllowance, end.lostRuns(), c.lowerTotalThanAll); len(over) != 0 {
					t.Errorf("the head sends more GitHub requests than %s: %s", ref, strings.Join(over, "; "))
				}
			}
		})
	}
}

// The control: the same passes with one more fresh GET in each pass that sends one are over main.
func TestMergeBotStartedTestRequestHarnessFindsAPlantedExcess(t *testing.T) {
	c := limitReqCases["github"]
	counts, end := runLimitReqCase(t, c, true)
	bound := limitReqBounds(t, "github", c)["main"]
	if bound == nil {
		t.FailNow()
	}
	if over := limitReqOver(counts, bound, c.lostRunAllowance, end.lostRuns(), c.lowerTotalThanAll); len(over) == 0 {
		t.Fatalf("the harness found no excess in passes that each sent one more request: %+v", limitReqSpans(counts))
	}
}
