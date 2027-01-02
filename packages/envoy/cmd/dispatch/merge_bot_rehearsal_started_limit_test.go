//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const startedLimitControl = "started-limit-blame-any-error"
const startedTargetsError = "started-limit rehearsal failed-target artifacts unavailable"
const startedBoundReadError = "started-limit rehearsal bound run read unavailable"
const startedHeldReadError = "started-limit rehearsal held bound run read unavailable"

func init() {
	runtimeControls[startedLimitControl] = runtimeControl{"started-limit", "jobs", "server", []runtimeMutation{
		{runtimeBot + "staging.go", " && errors.As(err, new(*testUnreadError))", ""},
	}}
}

type startedReplicaKey struct{}

type startedRunFaults struct {
	mu                        sync.Mutex
	sha                       string
	run                       int64
	mode                      string
	holdCompletion            bool
	runReads                  [2]int
	refusals                  [2]int
	jobsRefused               int
	entered, release, expired chan struct{}
	enteredOnce, expiredOnce  sync.Once
}

func (f *startedRunFaults) serve(_ *mergeBotRuntime, r *http.Request, _ []byte, next func() (int, []byte)) (int, []byte) {
	if r.Method != http.MethodGet {
		return next()
	}
	f.mu.Lock()
	sha, run, mode, hold := f.sha, f.run, f.mode, f.holdCompletion
	replica, _ := r.Context().Value(startedReplicaKey{}).(int)
	list := r.URL.Path == runtimeRepoPath+"/actions/workflows/ci.yaml/runs" && r.URL.Query().Get("event") == "push"
	target := list && sha != "" && r.URL.Query().Get("head_sha") == sha
	runPath := fmt.Sprintf("%s/actions/runs/%d/", runtimeRepoPath, run)
	jobs := run != 0 && strings.HasPrefix(r.URL.Path, runPath) && strings.HasSuffix(r.URL.Path, "/jobs")
	if jobs && mode == "jobs" {
		f.jobsRefused++
		f.mu.Unlock()
		return githubMessage(http.StatusServiceUnavailable, "started-limit rehearsal jobs listing unavailable")
	}
	if target && (mode == "all" || (mode == "one" || mode == "race") && replica == 0) {
		f.refusals[replica]++
		f.mu.Unlock()
		if mode == "race" {
			f.enteredOnce.Do(func() { close(f.entered) })
			select {
			case <-f.release:
			case <-r.Context().Done():
				f.expiredOnce.Do(func() { close(f.expired) })
			}
			return githubMessage(http.StatusServiceUnavailable, startedHeldReadError)
		}
		return githubMessage(http.StatusServiceUnavailable, startedBoundReadError)
	}
	f.mu.Unlock()
	if run != 0 && mode == "targets" {
		switch {
		case jobs:
			return http.StatusOK, fmt.Appendf(nil, `{"total_count":1,"jobs":[{"id":501,"name":"ci","head_sha":%q,"check_run_url":"https://api.github.com%s/check-runs/501","status":"completed","conclusion":"failure","steps":[{"name":"Set up job","number":1,"status":"completed","conclusion":"failure"}]}]}`, sha, runtimeRepoPath)
		case r.URL.Path == runPath+"artifacts":
			return githubMessage(http.StatusServiceUnavailable, startedTargetsError)
		}
	}
	if target && mode == "race" {
		select {
		case <-f.entered:
		case <-r.Context().Done():
			return githubMessage(http.StatusServiceUnavailable, "started-limit rehearsal race gate expired")
		}
	}
	if list {
		r.Header.Del("If-None-Match")
		r.Header.Del("If-Modified-Since")
	}
	status, answer := next()
	if !list || status != http.StatusOK {
		return status, answer
	}
	if target {
		f.mu.Lock()
		f.runReads[replica]++
		f.mu.Unlock()
	}
	if !hold {
		return status, answer
	}
	var result struct {
		Total int              `json:"total_count"`
		Runs  []map[string]any `json:"workflow_runs"`
	}
	if json.Unmarshal(answer, &result) != nil {
		return status, answer
	}
	for _, row := range result.Runs {
		if branch, ok := row["head_branch"].(string); ok && runtimeStagingBranch(branch) && row["status"] == "completed" {
			row["status"], row["conclusion"] = "in_progress", nil
		}
	}
	body, err := json.Marshal(result)
	if err != nil {
		return githubMessage(http.StatusInternalServerError, "encode the held staging run")
	}
	return status, body
}

func (f *startedRunFaults) phase(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = mode
}

func (f *startedRunFaults) counts() (reads, refusals [2]int, jobs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runReads, f.refusals, f.jobsRefused
}

func (f *startedRunFaults) age(h *mergeBotRuntime, id uuid.UUID, n int, sent, read, mode string) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	at := ageStartedPush(h, id, n, sent, read)
	f.mode = mode
	return at
}

func startedSQL(t *testing.T, h *mergeBotRuntime, sql string, args ...any) {
	t.Helper()
	if _, err := h.database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func ageStartedPush(h *mergeBotRuntime, id uuid.UUID, n int, sent, read string) time.Time {
	h.t.Helper()
	var aged time.Time
	if err := h.database.Pool.QueryRow(h.t.Context(), `update merge_bot_staging_pushes set
		sent_at=now()-$3::interval, build_read_at=now()-$4::interval
		where staging=$1 and n=$2 returning build_read_at`, id, n, sent, read).Scan(&aged); err != nil {
		h.t.Fatal(err)
	}
	return aged
}

func startedRow(h *mergeBotRuntime, id uuid.UUID) mergebot.Staging {
	h.t.Helper()
	s, found, err := mergebotstore.New(h.database.Pool).Staging(h.t.Context(), runtimeRepo, id)
	if err != nil || !found || len(s.Pushes) == 0 {
		h.t.Fatalf("read staging %s: found=%t pushes=%d error=%v", id, found, len(s.Pushes), err)
	}
	return s
}

func waitStartedRow(h *mergeBotRuntime, id uuid.UUID, what string, ready func(mergebot.Staging) bool) mergebot.Staging {
	h.t.Helper()
	return testwait.Until(h.t, what, func() (withOutput[mergebot.Staging], bool) {
		row := startedRow(h, id)
		return readWith(row, h.process.Output), ready(row)
	}).read
}

func waitStartedLog(h *mergeBotRuntime, p *dispatchProcess, message string) {
	h.t.Helper()
	testwait.Until(h.t, message, func() (withOutput[string], bool) {
		logs := p.Output.String()
		return readWith(message, p.Output), strings.Contains(logs, message)
	})
}

func stillOnlyStartedPush(h *mergeBotRuntime, id uuid.UUID, scenario string) mergebot.Staging {
	h.t.Helper()
	s := startedRow(h, id)
	if len(s.Pushes) != 1 || len(s.Pushes[0].Cancelled) != 0 || len(s.Cancels) != 0 || s.Verdict != "" {
		h.t.Fatalf("%s lost the started run: %+v", scenario, s)
	}
	return s
}

func TestMergeBotRehearsalStartedLimit(t *testing.T) {
	if *mergeBotRehearsalLive == "" {
		t.Skip("set LEGION_MERGE_BOT_REHEARSAL_LIVE through run-live.sh")
	}
	runtimeLiveRequireDatabase(t)
	faults := &startedRunFaults{holdCompletion: true, entered: make(chan struct{}), release: make(chan struct{}), expired: make(chan struct{})}
	var unblock sync.Once
	unblockPrimary := func() { unblock.Do(func() { close(faults.release) }) }
	defer unblockPrimary()
	h := startMergeBotRuntime(t, mergebot.ModeStage, runtimeScenario{Name: "started-limit", Pulls: 1, OneCIJob: true, Replicas: 2, GitHub: faults.serve})
	primary := h.process
	s := h.awaitStaging("a staging push bound to a real GitHub Actions run", func(s mergebot.Staging) bool {
		return len(s.Pushes) == 1 && s.Pushes[0].Run > 0 && !s.Pushes[0].BuildReadAt.IsZero()
	})
	first := s.Pushes[0]
	t.Logf("bound %s staging %s push %s to https://github.com/%s/actions/runs/%d with stamp %s", h.live.run, s.ID, first.Ref, runtimeRepo, first.Run, first.BuildReadAt)
	faults.mu.Lock()
	faults.sha, faults.run = s.SHA, first.Run
	faults.mu.Unlock()

	started := time.Now()
	startedSQL(t, h, `create function refuse_started_limit_stamp() returns trigger language plpgsql as $$ begin
		if new.build_read_at is distinct from old.build_read_at and new.build_read_at >= statement_timestamp()-interval '2 seconds' then
			raise exception 'started-limit rehearsal stamp write unavailable';
		end if;
		return new;
	end $$;
	create trigger refuse_started_limit_stamp before update of build_read_at on merge_bot_staging_pushes
	for each row execute function refuse_started_limit_stamp()`)
	const jobsError = "started-limit rehearsal jobs listing unavailable"
	aged := faults.age(h, s.ID, 1, "6 hours 31 minutes", "31 minutes", "jobs")
	const stampError = "started-limit rehearsal stamp write unavailable"
	waitStartedRow(h, s.ID, "the bot to finish the jobs-error pass", func(row mergebot.Staging) bool {
		_, _, jobs := faults.counts()
		logs := primary.Output.String()
		_, afterStamp, stampFailed := strings.Cut(logs, stampError)
		return jobs > 0 && stampFailed && (len(row.Pushes[0].Cancelled) != 0 || strings.Contains(afterStamp, jobsError))
	})
	row := stillOnlyStartedPush(h, s.ID, "jobs listing HTTP 503 after a successful run read")
	reads, _, jobs := faults.counts()
	if reads[0] == 0 || jobs == 0 || !row.Pushes[0].BuildReadAt.Equal(aged) {
		t.Fatalf("jobs failure control did not reach both reads and the stamp refusal: reads=%v jobs=%d stamp=%v aged=%v", reads, jobs, row.Pushes[0].BuildReadAt, aged)
	}
	t.Logf("jobs-failure held run %d after %d good run reads and %d jobs HTTP 503s with rejected stamp (%s)", first.Run, reads[0], jobs, time.Since(started))
	if *mergeBotRuntimeControl == startedLimitControl {
		return
	}

	started = time.Now()
	faults.phase("targets")
	waitStartedLog(h, primary, startedTargetsError)
	if got := stillOnlyStartedPush(h, s.ID, "failed-target read after a good run read"); !got.Pushes[0].BuildReadAt.Equal(aged) {
		t.Fatalf("the failed-target pass updated the deliberately refused stamp: %v instead of %v", got.Pushes[0].BuildReadAt, aged)
	}
	t.Logf("run %d survived a failed read of setup-failure artifacts after a good run read and a refused stamp (%s)", first.Run, time.Since(started))

	started = time.Now()
	startedSQL(t, h, `alter table merge_bot_groups rename to started_limit_unavailable_groups`)
	testwait.Until(t, "the staging step to report that the queue group read failed", func() (withOutput[string], bool) {
		for line := range strings.SplitSeq(primary.Output.String(), "\n") {
			if strings.Contains(line, "dispatch: merge bot: staging step") && strings.Contains(line, "relation") && strings.Contains(line, "merge_bot_groups") {
				return readWith(line, primary.Output), true
			}
		}
		return readWith("queue read failure", primary.Output), false
	})
	stillOnlyStartedPush(h, s.ID, "queue group read error before the run read")
	startedSQL(t, h, `alter table started_limit_unavailable_groups rename to merge_bot_groups`)
	t.Logf("run %d survived a PostgreSQL queue group read failure after aging (%s)", first.Run, time.Since(started))
	startedSQL(t, h, `drop trigger refuse_started_limit_stamp on merge_bot_staging_pushes`)
	faults.phase("")

	started = time.Now()
	after := waitStartedRow(h, s.ID, "good read to renew the old stamp", func(row mergebot.Staging) bool {
		return row.Pushes[0].BuildReadAt.After(aged)
	}).Pushes[0].BuildReadAt
	reads, _, _ = faults.counts()
	testwait.Eventually(t, "a further good read within one minute", func() bool {
		got, _, _ := faults.counts()
		return got[0] >= reads[0]+2
	})
	row = stillOnlyStartedPush(h, s.ID, "second good read within one minute")
	if time.Since(after) >= time.Minute || !row.Pushes[0].BuildReadAt.Equal(after) {
		t.Fatalf("stamp changed on a good read inside a minute: %v -> %v", after, row.Pushes[0].BuildReadAt)
	}
	t.Logf("throttled stamp for run %d stayed %s through two more good reads (%s)", first.Run, after, time.Since(started))

	started = time.Now()
	faults.age(h, s.ID, 1, "6 hours 29 minutes", "31 minutes", "all")
	waitStartedLog(h, primary, startedBoundReadError)
	stillOnlyStartedPush(h, s.ID, "send younger than 6h30m with an expired stamp")
	before := strings.Count(primary.Output.String(), startedBoundReadError)
	ageStartedPush(h, s.ID, 1, "6 hours 31 minutes", "29 minutes")
	testwait.Eventually(t, "a failed bound-run pass after the second database age", func() bool {
		return strings.Count(primary.Output.String(), startedBoundReadError) > before
	})
	stillOnlyStartedPush(h, s.ID, "send older than 6h30m with a stamp younger than 30m")
	t.Logf("both pre-limit controls held run %d at aged send/read 6h29m/31m and 6h31m/29m (%s)", first.Run, time.Since(started))

	started = time.Now()
	secondary := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		h.serveGitHub(w, r.WithContext(context.WithValue(r.Context(), startedReplicaKey{}, 1)))
	}})
	h.broker.Upstream(secondary.Listener.Addr().String(), secondary.Config.Handler)
	peer := h.startServerAt(secondary.URL)
	_, beforeRace, _ := faults.counts()
	aged = faults.age(h, s.ID, 1, "6 hours 31 minutes", "31 minutes", "race")
	if _, ok := testwait.Within[struct{}](faults.entered, 20*time.Second); !ok {
		t.Fatal("primary did not reach the bound-run HTTP gate")
	}
	refreshed := waitStartedRow(h, s.ID, "second replica to stamp while the primary read is held", func(row mergebot.Staging) bool {
		return row.Pushes[0].BuildReadAt.After(aged)
	}).Pushes[0].BuildReadAt
	select {
	case <-faults.expired:
		t.Fatal("primary HTTP read expired before the peer stamped the push")
	default:
	}
	unblockPrimary()
	waitStartedLog(h, primary, startedHeldReadError)
	faults.phase("one")
	stillOnlyStartedPush(h, s.ID, "late peer stamp on a separate replica")
	reads, failures, _ := faults.counts()
	if reads[1] == 0 || failures[1] != beforeRace[1] {
		t.Fatalf("peer did not successfully read the run: reads=%v refusals=%v", reads, failures)
	}
	t.Logf("two replicas held run %d after the peer stamped %s while the primary HTTP read was held (%s)", first.Run, refreshed, time.Since(started))

	started = time.Now()
	// First establish the second replica's failed read with a fresh stamp, then expire both ages.
	faults.phase("all")
	waitStartedRefusals(t, faults, 1, failures[1]+1)
	ageStartedPush(h, s.ID, 1, "6 hours 31 minutes", "31 minutes")
	lost := waitStartedRow(h, s.ID, "the old push to record the started-test loss", func(row mergebot.Staging) bool {
		return slices.Contains(row.Pushes[0].Cancelled, "workflow (no result within its limit)")
	})
	if lost.Pushes[0].Run != first.Run || !lost.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("loss did not name the old incomplete run %d: %+v", first.Run, lost.Pushes[0])
	}
	faults.phase("")
	second := waitStartedRow(h, s.ID, "the retry to bind a different real GitHub Actions run", func(row mergebot.Staging) bool {
		return len(row.Pushes) >= 2 && row.Pushes[1].Run != 0
	}).Pushes[1]
	if second.Run == first.Run || second.Ref == first.Ref || second.Reason != mergebot.PushOutsideCancel {
		t.Fatalf("retry did not bind a new run on a new push ref: old=%+v new=%+v", first, second)
	}
	t.Logf("all readers failed, run %d lost and push %s bound to https://github.com/%s/actions/runs/%d (%s)", first.Run, second.Ref, runtimeRepo, second.Run, time.Since(started))

	started = time.Now()
	faults.mu.Lock()
	faults.run, faults.mode = second.Run, "jobs"
	faults.mu.Unlock()
	startedSQL(t, h, `create function refuse_started_limit_completion() returns trigger language plpgsql as $$ begin
		if old.completed_at is null and new.completed_at is not null then
			raise exception 'started-limit rehearsal completion write unavailable';
		end if;
		return new;
	end $$;
	create trigger refuse_started_limit_completion before update of completed_at on merge_bot_staging_pushes
	for each row execute function refuse_started_limit_completion();
	create trigger refuse_started_limit_stamp before update of build_read_at on merge_bot_staging_pushes
	for each row execute function refuse_started_limit_stamp()`)
	aged = ageStartedPush(h, s.ID, 2, "6 hours 31 minutes", "31 minutes")
	faults.mu.Lock()
	faults.holdCompletion = false
	faults.mu.Unlock()
	const completionError = "started-limit rehearsal completion write unavailable"
	row = waitStartedRow(h, s.ID, "the bot to finish a pass whose completed run could not be stored", func(row mergebot.Staging) bool {
		return len(row.Pushes) != 2 || len(row.Pushes[1].Cancelled) != 0 ||
			strings.Contains(primary.Output.String(), completionError) || strings.Contains(peer.Output.String(), completionError)
	})
	if len(row.Pushes) != 2 || len(row.Pushes[1].Cancelled) != 0 || !row.Pushes[1].CompletedAt.IsZero() || !row.Pushes[1].BuildReadAt.Equal(aged) {
		t.Fatalf("completion write failure changed the staged retry: %+v", row)
	}
	t.Logf("run %d survived a failed completion write and a refused good-read stamp after aging (%s)", second.Run, time.Since(started))
	startedSQL(t, h, `drop trigger refuse_started_limit_completion on merge_bot_staging_pushes;
		drop trigger refuse_started_limit_stamp on merge_bot_staging_pushes`)

	started = time.Now()
	completed := waitStartedRow(h, s.ID, "GitHub's completion of the retry to be recorded", func(row mergebot.Staging) bool {
		return !row.Pushes[1].CompletedAt.IsZero()
	}).Pushes[1]
	aged = ageStartedPush(h, s.ID, 2, "10 minutes", "2 minutes")
	reads, _, jobs = faults.counts()
	testwait.Eventually(t, "another healthy run read and a jobs refusal after completion", func() bool {
		got, _, count := faults.counts()
		return got[0]+got[1] > reads[0]+reads[1] && count > jobs
	})
	if err := mergebotstore.New(h.database.Pool).RecordBuildRead(t.Context(), runtimeRepo, s.ID, 2); err != nil {
		t.Fatal(err)
	}
	frozen := startedRow(h, s.ID).Pushes[1]
	if !frozen.CompletedAt.Equal(completed.CompletedAt) || !frozen.BuildReadAt.Equal(aged) {
		t.Fatalf("completed run accepted a new stamp: completion=%v stamp=%v aged=%v", frozen.CompletedAt, frozen.BuildReadAt, aged)
	}
	t.Logf("completed run %d kept completion %s and aged stamp %s after another pass and direct store stamp attempt (%s)", second.Run, frozen.CompletedAt, frozen.BuildReadAt, time.Since(started))
	var response struct {
		Stagings []struct {
			ID     string `json:"id"`
			Pushes []struct {
				Run         int64      `json:"run"`
				RunURL      string     `json:"run_url"`
				CompletedAt *time.Time `json:"completed_at"`
			} `json:"pushes"`
		} `json:"stagings"`
	}
	readStartedAPI(t, peer, s.StartedAt, &response)
	for _, entry := range response.Stagings {
		if entry.ID == s.ID.String() && len(entry.Pushes) == 2 && entry.Pushes[0].Run == first.Run && entry.Pushes[1].Run == second.Run && entry.Pushes[1].CompletedAt != nil &&
			strings.HasSuffix(entry.Pushes[1].RunURL, "/actions/runs/"+strconv.FormatInt(second.Run, 10)) {
			t.Logf("curl staging API returned %s for the retry and completion %s", entry.Pushes[1].RunURL, entry.Pushes[1].CompletedAt)
			return
		}
	}
	t.Fatalf("curl staging API did not return the two exact pushes of %s: %+v", s.ID, response)
}

func waitStartedRefusals(t *testing.T, faults *startedRunFaults, replica, minimum int) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("replica %d to return bound-run HTTP 503 number %d", replica, minimum), func() bool {
		_, refused, _ := faults.counts()
		return refused[replica] >= minimum
	})
}

func readStartedAPI(t *testing.T, p *dispatchProcess, day time.Time, destination any) {
	t.Helper()
	query := url.Values{"repo": {runtimeRepo}, "day": {day.UTC().Format(time.DateOnly)}}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "curl", "--silent", "--show-error", "--fail-with-body", "--header", "@-", p.url("/api/v2/merge-bot/staging?"+query.Encode()))
	cmd.Stdin = strings.NewReader("Authorization: Bearer " + dispatchTestAgentToken + "\n")
	body, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("curl /api/v2/merge-bot/staging: %v: %s", err, body)
	}
	if err := json.Unmarshal(body, destination); err != nil {
		t.Fatalf("decode staging API response: %v: %s", err, body)
	}
}
