package daemon

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	missingStateWebhookSecret = "missing-state-webhook"
	missingStateFirst         = "first-proof"
	missingStateSecond        = "second-proof"
	missingStateOther         = "other-proof"
	missingStateWait          = 30 * time.Second
	missingStateDecision      = 10 * time.Second
	missingStatePoll          = 100 * time.Millisecond
)

// TestABoundTesterWaitsForTheHeadAndTheCompleteStateOfItsPull runs one issue through the running
// daemon, its controlled runtime and a scratch Dispatch built from this tree. The plan has an
// implementer that reports a pull request, a tester bound to that pull request and a reviewer that
// needs the tester. Two checks apply to the pull request's branch and a third to another pull
// request's branch. Each part is a subtest, in story order, on the same issue, tasks and sessions:
// the tester's report without a commit while its pull request has no head, a result for another
// pull request at the same commit, a result for this pull request at another commit and a failure
// beside an absent state, each replayed and held across restarts of the daemon and Dispatch; then
// the late failure that decides the report, held across restarts and a replay.
func TestABoundTesterWaitsForTheHeadAndTheCompleteStateOfItsPull(t *testing.T) {
	t.Parallel()
	s := newMissingStateStory(t)
	r := s.r
	launched := s.tester.placement.Revision

	s.results = append(s.results, s.record(missingStateFirst, "pass", launched), s.record(missingStateSecond, "pass", launched))
	s.awaitSet(t, launched, "a pass of both checks at the launch revision", func(checks map[string]dispatch.WorkflowCheck) bool {
		return missingStatePassed(checks[missingStateFirst]) && missingStatePassed(checks[missingStateSecond])
	})
	s.exec("hold the pull request's head", `delete from pull_request_heads where repo = $1 and number = $2`, liveRepo, s.pull)
	s.part("the report names no commit", func(t *testing.T) {
		s.receipt = s.tester.submit(t, s.client, report.Facts{Summary: "Tested the change.", Body: "{}"})
		if s.receipt.Status != report.Accepted || s.receipt.Commit != "" {
			t.Fatalf("the tester's receipt %+v, want an accepted receipt that names no commit", s.receipt)
		}
		s.requireBinding(t, s.tester)
		s.requireUndecided(t, "the report", s.tester, s.receipt, "")
		s.requireNotices(t, "the report", s.receipt.ID, 1)
	})
	s.part("the report is replayed", func(t *testing.T) {
		s.replay(t, "a replay of the report", s.tester, s.receipt)
		s.requireUndecided(t, "a replay of the report", s.tester, s.receipt, "")
		s.requireNotices(t, "a replay of the report", s.receipt.ID, 1)
	})
	s.tester.worker.endTurn()
	s.restart()
	s.results = append(s.results, s.record(missingStateFirst, "pass", launched))
	s.part("the report waits across restarts", func(t *testing.T) {
		s.settled(t)
		s.replay(t, "a replay after restarts", s.tester, s.receipt)
		s.requireUndecided(t, "a replay after restarts", s.tester, s.receipt, "")
		s.requireNotices(t, "a replay after restarts", s.receipt.ID, 1)
	})

	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+s.other, launched)
	tested := r.repo.Commit(t, s.other, map[string]string{"change.txt": "second change\n"}, "Change the other pull request")
	var opened attestationPullObservation
	r.hub("join", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"head": s.other, "base": "main", "title": r.key + " other pull"}, http.StatusCreated, &opened)
	s.otherPull = opened.Number
	s.deliverPull("opened", s.otherPull, "", tested)
	otherResult := s.record(missingStateOther, "fail", tested)
	s.part("a result for another pull at the same commit", func(t *testing.T) {
		s.awaitSet(t, tested, "the other pull request's failure", func(checks map[string]dispatch.WorkflowCheck) bool {
			return missingStateFailed(checks[missingStateOther])
		})
		s.requireSetPulls(t, tested, []int{s.otherPull})
		s.requireUndecided(t, "a result for another pull at the same commit", s.tester, s.receipt, "")
		s.requireNotices(t, "a result for another pull at the same commit", s.receipt.ID, 1)
	})

	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+s.branch, tested)
	s.deliverPull("synchronize", s.pull, launched, tested)
	s.part("a result for this pull at another commit", func(t *testing.T) {
		testwait.WithinPolling(t, missingStateWait, missingStatePoll, "the waiting report to take the pull request's new head", func() bool {
			return attestationAttempt(t, readTypedPlan(t, s.client, r.key), s.tester.start.Run).TestedCommit == tested
		})
		s.awaitSet(t, tested, "the pull request's checks with no result", func(checks map[string]dispatch.WorkflowCheck) bool {
			return missingStateOpen(checks[missingStateFirst]) && missingStateOpen(checks[missingStateSecond])
		})
		s.requireSetPulls(t, tested, []int{s.pull, s.otherPull})
		s.requireResults(t, map[string][3]string{
			s.results[0]: {missingStateFirst, launched, "pass"}, s.results[1]: {missingStateSecond, launched, "pass"},
			otherResult: {missingStateOther, tested, "fail"},
		})
		s.requireUndecided(t, "a result for this pull at another commit", s.tester, s.receipt, tested)
		s.requireNotices(t, "a result for this pull at another commit", s.receipt.ID, 1)
	})

	s.record(missingStateFirst, "fail", tested)
	s.part("a failure beside an absent state", func(t *testing.T) {
		s.awaitSet(t, tested, "the first check's failure beside the second check with no result", func(checks map[string]dispatch.WorkflowCheck) bool {
			return missingStateFailed(checks[missingStateFirst]) && missingStateOpen(checks[missingStateSecond])
		})
		s.requireUndecided(t, "a failure beside an absent state", s.tester, s.receipt, tested)
	})
	s.restart()
	s.record(missingStateFirst, "fail", tested)
	s.part("the failure waits across restarts", func(t *testing.T) {
		s.settled(t)
		s.replay(t, "a replay beside the failure", s.tester, s.receipt)
		s.requireUndecided(t, "a replay beside the failure", s.tester, s.receipt, tested)
		s.requireNotices(t, "a replay beside the failure", s.receipt.ID, 1)
	})

	s.record(missingStateSecond, "fail", tested)
	var decided int64
	s.part("the late failure decides", func(t *testing.T) {
		set := s.awaitSet(t, tested, "both failures", func(checks map[string]dispatch.WorkflowCheck) bool {
			return missingStateFailed(checks[missingStateFirst]) && missingStateFailed(checks[missingStateSecond])
		})
		decided = set.Serial
		s.requireDecided(t, "the late failure", s.tester, s.receipt, tested, "fail", decided, []string{missingStateFirst, missingStateSecond})
		s.requireNotices(t, "the late failure", s.receipt.ID, 1)
	})
	s.restart()
	s.part("the late failure holds across restarts", func(t *testing.T) {
		s.settled(t)
		s.replay(t, "a replay of the failed report", s.tester, s.receipt)
		s.requireDecided(t, "the failure after restarts", s.tester, s.receipt, tested, "fail", decided, []string{missingStateFirst, missingStateSecond})
		s.requireNotices(t, "the failure after restarts", s.receipt.ID, 1)
	})
}

// TestABoundTesterDecidesOnlyOnAPublishedCurrentAndCompleteCheckSet runs one issue through the
// running daemon, its controlled runtime and a scratch Dispatch built from this tree, with the
// plan and checks of TestABoundTesterWaitsForTheHeadAndTheCompleteStateOfItsPull. Each part is a
// subtest, in story order, on the same issue, tasks and sessions, one tester attempt per case: a
// withheld check set and a stale check set, each replayed across restarts of the daemon and
// Dispatch while another Dispatch process holds the issue's check state settlement, and a pass
// beside an absent state, replayed across restarts of the daemon and Dispatch. Then the late
// states decide each report, the pass starts the reviewer once, and the pass holds across
// restarts and a replay.
func TestABoundTesterDecidesOnlyOnAPublishedCurrentAndCompleteCheckSet(t *testing.T) {
	t.Parallel()
	s := newMissingStateStory(t)
	r := s.r
	withheld := s.tester.placement.Revision
	var withheldReport report.Receipt
	s.recordBoth("fail", withheld)
	s.holdSettlement()
	s.exec("withhold the check set", `delete from check_states where issue_key = $1 and head_sha = $2`, r.key, withheld)
	s.exec("withhold the check set", `delete from check_state_sets where issue_key = $1 and head_sha = $2`, r.key, withheld)
	s.part("a withheld check set", func(t *testing.T) {
		withheldReport = s.tester.submit(t, s.client, report.Facts{Summary: "Tested the change at its head.", Commit: withheld, Body: "{}"})
		s.requireNoSet(t, withheld)
		s.requireUndecided(t, "a withheld check set", s.tester, withheldReport, withheld)
		s.requireNotices(t, "a withheld check set", withheldReport.ID, 0)
	})
	s.tester.worker.endTurn()
	s.restart()
	s.part("the withheld set waits across restarts", func(t *testing.T) {
		s.replay(t, "a replay of the withheld set", s.tester, withheldReport)
		s.requireNoSet(t, withheld)
		s.requireUndecided(t, "a replay of the withheld set", s.tester, withheldReport, withheld)
	})
	s.releaseSettlement()
	s.record(missingStateFirst, "fail", withheld)
	s.part("the published set decides", func(t *testing.T) {
		set := s.awaitSet(t, withheld, "both failures", func(checks map[string]dispatch.WorkflowCheck) bool {
			return missingStateFailed(checks[missingStateFirst]) && missingStateFailed(checks[missingStateSecond])
		})
		s.requireDecided(t, "the published set", s.tester, withheldReport, withheld, "fail", set.Serial, []string{missingStateFirst, missingStateSecond})
	})

	stale := s.nextAttempt("second change", withheld, withheldReport)
	var staleReport report.Receipt
	s.recordBoth("fail", stale)
	s.holdSettlement()
	s.exec("owe the verification basis", `update check_state_serials set basis_owed = pg_current_xact_id() where issue_key = $1`, r.key)
	s.part("a stale check set", func(t *testing.T) {
		staleReport = s.tester.submit(t, s.client, report.Facts{Summary: "Tested the second change.", Commit: stale, Body: "{}"})
		s.requireUndecided(t, "a stale check set", s.tester, staleReport, stale)
		s.requireNotices(t, "a stale check set", staleReport.ID, 0)
	})
	s.tester.worker.endTurn()
	s.restart()
	s.part("the stale set waits across restarts", func(t *testing.T) {
		s.replay(t, "a replay of the stale set", s.tester, staleReport)
		s.requireStale(t)
		s.requireUndecided(t, "a replay of the stale set", s.tester, staleReport, stale)
	})
	s.releaseSettlement()
	s.record(missingStateFirst, "fail", stale)
	s.part("the current set decides", func(t *testing.T) {
		set := s.awaitSet(t, stale, "both failures", func(checks map[string]dispatch.WorkflowCheck) bool {
			return missingStateFailed(checks[missingStateFirst]) && missingStateFailed(checks[missingStateSecond])
		})
		s.requireDecided(t, "the current set", s.tester, staleReport, stale, "fail", set.Serial, []string{missingStateFirst, missingStateSecond})
	})

	final := s.nextAttempt("third change", stale, staleReport)
	var finalReport report.Receipt
	s.record(missingStateFirst, "pass", final)
	s.awaitSet(t, final, "the first check's pass beside the second check with no result", func(checks map[string]dispatch.WorkflowCheck) bool {
		return missingStatePassed(checks[missingStateFirst]) && missingStateOpen(checks[missingStateSecond])
	})
	s.holdSettlement()
	s.exec("leave the second check without a state", `delete from check_states where issue_key = $1 and head_sha = $2 and check_block_id = $3`, r.key, final, missingStateSecond)
	s.part("a pass beside an absent state", func(t *testing.T) {
		finalReport = s.tester.submit(t, s.client, report.Facts{Summary: "Tested the third change.", Commit: final, Body: "{}"})
		s.requireUndecided(t, "a pass beside an absent state", s.tester, finalReport, final)
		s.requireNotices(t, "a pass beside an absent state", finalReport.ID, 0)
	})
	s.releaseSettlement()
	s.tester.worker.endTurn()
	s.restart()
	s.record(missingStateFirst, "pass", final)
	s.part("the pass waits across restarts", func(t *testing.T) {
		s.settled(t)
		s.replay(t, "a replay beside the pass", s.tester, finalReport)
		s.requireUndecided(t, "a replay beside the pass", s.tester, finalReport, final)
	})

	s.record(missingStateSecond, "pass", final)
	var decided int64
	s.part("the late pass decides", func(t *testing.T) {
		set := s.awaitSet(t, final, "both passes", func(checks map[string]dispatch.WorkflowCheck) bool {
			return missingStatePassed(checks[missingStateFirst]) && missingStatePassed(checks[missingStateSecond])
		})
		decided = set.Serial
		s.requireDecided(t, "the late pass", s.tester, finalReport, final, "pass", decided, nil)
	})
	next := takeAttestationTask(r, s.client, "next", claim.RoleReviewer, "", 0, s.pull)
	s.part("the dependent starts once", func(t *testing.T) {
		s.requireOneDependentStart(t, next, finalReport)
	})
	s.restart()
	s.part("the pass holds across restarts", func(t *testing.T) {
		s.settled(t)
		s.replay(t, "a replay of the passed report", s.tester, finalReport)
		s.requireDecided(t, "the pass after restarts", s.tester, finalReport, final, "pass", decided, nil)
		s.requireOneDependentStart(t, next, finalReport)
	})
}

func (s *missingStateStory) requireOneDependentStart(t *testing.T, next attestationTask, passed report.Receipt) {
	t.Helper()
	view := readTypedPlan(t, s.client, s.r.key)
	if starts := taskRoleRuntimeStarts(s.r, claim.RoleReviewer); starts != 1 || typedPlanSlot(t, view, "next").Attempt != next.start.Run {
		t.Fatalf("the pass started the dependent %d times, slot %+v, want once as attempt %s", starts, typedPlanSlot(t, view, "next"), next.start.Run)
	}
	for task, want := range map[string]int{"work": 3, "test": 3, "next": 1} {
		if got := len(taskAttempts(view, task)); got != want {
			t.Fatalf("task %s has %d attempts, want %d", task, got, want)
		}
	}
	if rounds := s.roundsOf(t, passed.ID); len(rounds) != 0 {
		t.Fatalf("the passing report opened failure rounds %v", rounds)
	}
}

func (s *missingStateStory) holdSettlement() {
	s.t.Helper()
	testwait.WithinPolling(s.t, missingStateWait, missingStatePoll, "the issue's check state settlement lease", func() bool {
		var held bool
		if err := s.db.QueryRow(s.t.Context(), `select pg_try_advisory_lock(x'4c4f4f50'::int, hashtext('check-states:' || $1))`, s.r.key).Scan(&held); err != nil {
			s.t.Fatal(err)
		}
		return held
	})
}

func (s *missingStateStory) releaseSettlement() {
	s.t.Helper()
	var released bool
	if err := s.db.QueryRow(s.t.Context(), `select pg_advisory_unlock(x'4c4f4f50'::int, hashtext('check-states:' || $1))`, s.r.key).Scan(&released); err != nil || !released {
		s.t.Fatalf("release the issue's check state settlement lease: released %t (%v)", released, err)
	}
}

func (s *missingStateStory) requireStale(t *testing.T) {
	t.Helper()
	var owed bool
	if err := s.db.QueryRow(t.Context(), `select basis_owed is not null from check_state_serials where issue_key = $1`, s.r.key).Scan(&owed); err != nil || !owed {
		t.Fatalf("the stale check set was settled: basis owed %t (%v)", owed, err)
	}
}

type missingStateStory struct {
	t         *testing.T
	r         *tasksRig
	client    *dispatch.HTTPClient
	listener  *idleRigListener
	db        *pgx.Conn
	branch    string
	other     string
	pull      int
	otherPull int
	architect string
	sent      int
	replays   int
	work      attestationTask
	tester    attestationTask
	receipt   report.Receipt
	results   []string
}

func newMissingStateStory(t *testing.T) *missingStateStory {
	t.Helper()
	var listener *idleRigListener
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "missing-state", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+missingStateWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
	})
	s := &missingStateStory{t: t, r: r, client: client, listener: listener, branch: claim.IssueBranch(r.key),
		other: claim.IssueBranch(r.key) + ".other", architect: r.worker(claim.RoleArchitect).session}
	base := r.repo.Head(t, "main")
	head := r.repo.Commit(t, s.branch, map[string]string{"change.txt": "first change\n"}, "Implement the change")
	s.db, s.pull = attestationPull(r, s.branch, head, base)
	verification := r.document("verification.md", missingStateCheck(missingStateFirst, s.branch, "The change passes its first check.")+"\n"+
		missingStateCheck(missingStateSecond, s.branch, "The change passes its second check.")+"\n"+
		missingStateCheck(missingStateOther, s.other, "The other pull request passes its own check."))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#work role="implementer" merges="false" workspace="worktree"}
Implement the change on its pull request.
:::

:::plan_task{#test role="tester" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Test the change on its pull request.
:::

:::plan_task{#next role="reviewer" needs=%[3]q attests=%[3]q}
Review the tested change.
:::
`, block+"work", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, s.pull), block+"test"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	s.work = takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	s.work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: s.pull}})
	s.work.worker.endTurn()
	s.tester = takeAttestationTask(r, client, "test", claim.RoleTester, head, s.pull)
	return s
}

func missingStateCheck(id, branch, words string) string {
	return fmt.Sprintf(`:::check{#%s when="before_merge" surface="cli" run="check the change" negative_control="Break the change and require a failure." branches=%q}
%s
:::
`, id, branch, words)
}

func missingStatePassed(check dispatch.WorkflowCheck) bool {
	return check.Cursor > 0 && check.State == "yes"
}

func missingStateFailed(check dispatch.WorkflowCheck) bool {
	return check.Cursor > 0 && check.State == "no" && check.Reason == "fail"
}

func missingStateOpen(check dispatch.WorkflowCheck) bool {
	return check.Cursor > 0 && check.State != "yes" && check.Reason != "fail"
}

func (s *missingStateStory) part(name string, check func(t *testing.T)) {
	s.t.Helper()
	if !s.t.Run(name, check) {
		s.t.FailNow()
	}
}

func (s *missingStateStory) exec(what, sql string, args ...any) {
	s.t.Helper()
	if _, err := s.db.Exec(s.t.Context(), sql, args...); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
}

func (s *missingStateStory) record(check, verdict, commit string) string {
	s.t.Helper()
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	s.r.person(http.MethodPost, "/api/v1/issues/"+s.r.key+"/results", map[string]string{
		"check": check, "verdict": verdict, "commit": commit, "surface": "cli", "run": "check the change",
		"observed": "The check reported " + verdict + ".", "negative_control": "Break the change and require a failure.",
	}, http.StatusCreated, &recorded)
	if recorded.Result.ID == "" {
		s.t.Fatalf("Dispatch named no result for %s %s at %s", check, verdict, commit)
	}
	return recorded.Result.ID
}

func (s *missingStateStory) recordBoth(verdict, commit string) {
	s.t.Helper()
	s.record(missingStateFirst, verdict, commit)
	s.record(missingStateSecond, verdict, commit)
	s.awaitSet(s.t, commit, "both checks' "+verdict, func(checks map[string]dispatch.WorkflowCheck) bool {
		if verdict == "pass" {
			return missingStatePassed(checks[missingStateFirst]) && missingStatePassed(checks[missingStateSecond])
		}
		return missingStateFailed(checks[missingStateFirst]) && missingStateFailed(checks[missingStateSecond])
	})
}

func (s *missingStateStory) restart() {
	s.t.Helper()
	s.r.restartAttestation()
	s.r.dispatch.stop()
	s.r.dispatch.start()
}

func (s *missingStateStory) deliverPull(action string, number int, before, want string) {
	t, r := s.t, s.r
	t.Helper()
	var pull map[string]any
	r.hub("join", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), nil, http.StatusOK, &pull)
	head, _ := pull["head"].(map[string]any)
	if sha, _ := head["sha"].(string); sha != want {
		t.Fatalf("pull request #%d has head %q in the GitHub stand-in, want %s", number, sha, want)
	}
	pull["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	pull["user"] = map[string]any{"login": "fixture-worker", "type": "User"}
	body := map[string]any{
		"action": action, "number": number, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker", "type": "User"},
	}
	if before != "" {
		body["before"], body["after"] = before, want
	}
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	s.sent++
	mac := hmac.New(sha256.New, []byte(missingStateWebhookSecret))
	mac.Write(payload)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.listener.url+"/webhook/github", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", fmt.Sprintf("missing-state-%s-%d", r.key, s.sent))
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		answer, _ := io.ReadAll(response.Body)
		t.Fatalf("the Envoy webhook of %s pull request #%d = %d %s", action, number, response.StatusCode, answer)
	}
	testwait.WithinPolling(t, missingStateWait, missingStatePoll, fmt.Sprintf("Dispatch to record pull request #%d at %s from the %s webhook", number, want, action), func() bool {
		var held string
		err := s.db.QueryRow(t.Context(), `select head_sha from pull_request_heads where repo = $1 and number = $2 and issue_key = $3`,
			liveRepo, number, r.key).Scan(&held)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return held == want
	})
}

func (s *missingStateStory) nextAttempt(content, previous string, failure report.Receipt) string {
	t, r := s.t, s.r
	t.Helper()
	successor := awaitTaskReturn(r, s.client, "work", failure)
	head := r.repo.Commit(t, s.branch, map[string]string{"change.txt": content + "\n"}, "Repair the change")
	s.deliverPull("synchronize", s.pull, previous, head)
	s.work = takeAttestationTask(r, s.client, "work", claim.RoleImplementer, "", 0, s.pull)
	if s.work.start.Run != successor {
		t.Fatalf("the returned implementer started attempt %s, want %s", s.work.start.Run, successor)
	}
	s.work.submit(t, s.client, report.Facts{Summary: "Repaired the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: s.pull}})
	s.work.worker.endTurn()
	previousTester := s.tester.start.Run
	s.tester = takeAttestationTask(r, s.client, "test", claim.RoleTester, head, s.pull)
	if s.tester.start.Run == previousTester {
		t.Fatalf("the tester kept attempt %s after its failure", previousTester)
	}
	return head
}

func (s *missingStateStory) awaitSet(t *testing.T, head, want string, match func(map[string]dispatch.WorkflowCheck) bool) dispatch.WorkflowCheckSet {
	t.Helper()
	var found dispatch.WorkflowCheckSet
	testwait.WithinPolling(t, missingStateWait, missingStatePoll, "the checks at "+head+" to show "+want, func() bool {
		for _, set := range readTypedPlan(t, s.client, s.r.key).Checks {
			if set.Repository != liveRepo || set.Head != head || !set.Current || set.Serial == 0 {
				continue
			}
			checks := make(map[string]dispatch.WorkflowCheck, len(set.Checks))
			for _, check := range set.Checks {
				checks[check.ID] = check
			}
			if match(checks) {
				found = set
				return true
			}
		}
		return false
	})
	return found
}

func (s *missingStateStory) requireNoSet(t *testing.T, head string) {
	t.Helper()
	for _, set := range readTypedPlan(t, s.client, s.r.key).Checks {
		if set.Head == head {
			t.Fatalf("the withheld head %s holds the check set %+v", head, set)
		}
	}
}

func (s *missingStateStory) requireSetPulls(t *testing.T, head string, want []int) {
	t.Helper()
	var pulls []int
	if err := s.db.QueryRow(t.Context(), `select pull_requests from check_state_sets where issue_key = $1 and head_sha = $2`,
		s.r.key, head).Scan(&pulls); err != nil {
		t.Fatalf("read the check set at %s: %v", head, err)
	}
	slices.Sort(pulls)
	if !slices.Equal(pulls, want) {
		t.Fatalf("the check set at %s names pull requests %v, want %v", head, pulls, want)
	}
}

func (s *missingStateStory) requireResults(t *testing.T, want map[string][3]string) {
	t.Helper()
	for id, fields := range want {
		var check, commit, verdict string
		if err := s.db.QueryRow(t.Context(), `select check_block_id, commit_sha, verdict from check_results where issue_key = $1 and id = $2::uuid`,
			s.r.key, id).Scan(&check, &commit, &verdict); err != nil || [3]string{check, commit, verdict} != fields {
			t.Fatalf("result %s holds %s %s %s (%v), want %v", id, check, commit, verdict, err, fields)
		}
	}
}

func (s *missingStateStory) requireBinding(t *testing.T, tester attestationTask) {
	t.Helper()
	var binding, session string
	if err := s.db.QueryRow(t.Context(), `select binding_id::text, session from workflow_run_launches
		where issue_key = $1 and run_id = $2::uuid and launch = $3 and durable_reports and not retired`,
		s.r.key, tester.start.Run, tester.start.Launch).Scan(&binding, &session); err != nil ||
		binding != tester.start.BindingID || session != tester.saved.Session {
		t.Fatalf("the tester's launch %s/%d holds binding %s in session %s (%v), want %s in %s",
			tester.start.Run, tester.start.Launch, binding, session, err, tester.start.BindingID, tester.saved.Session)
	}
}

func (s *missingStateStory) replay(t *testing.T, stage string, tester attestationTask, receipt report.Receipt) {
	t.Helper()
	replayed, err := tester.send(t, s.client, receipt.Facts)
	if err != nil || replayed.ID != receipt.ID || !replayed.Facts.SameAs(receipt.Facts) {
		t.Fatalf("%s answered %+v (%v), want the original receipt %s", stage, replayed, err, receipt.ID)
	}
	s.replays++
	body, err := json.Marshal(report.Submission{Launch: tester.start.Launch, BindingID: tester.start.BindingID, Session: tester.saved.Session, Facts: receipt.Facts})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := s.client.SubmitRunReportBody(t.Context(), s.r.key, tester.start.Run, fmt.Sprintf("missing-state-replay-%s-%d", receipt.ID, s.replays), body)
	var fresh report.Receipt
	if err == nil && answer.Status == http.StatusOK {
		err = json.Unmarshal(answer.Body, &fresh)
	}
	if err != nil || answer.Status != http.StatusOK || fresh.ID != receipt.ID || !fresh.Facts.SameAs(receipt.Facts) {
		t.Fatalf("%s under a new key answered %d %s (%v), want the original receipt %s", stage, answer.Status, answer.Body, err, receipt.ID)
	}
	kept, err := s.client.RunReportReceipt(t.Context(), s.r.key, tester.start.Run, receipt.ID)
	if err != nil || kept.ID != receipt.ID || !kept.Facts.SameAs(receipt.Facts) || kept.Launch != tester.start.Launch {
		t.Fatalf("%s: the stored receipt is %+v (%v), want %s of launch %d", stage, kept, err, receipt.ID, tester.start.Launch)
	}
}

func (s *missingStateStory) settled(t *testing.T) {
	t.Helper()
	testwait.WithinPolling(t, missingStateWait, missingStatePoll, "Dispatch to settle the issue's owed check states", func() bool {
		var owed bool
		if err := s.db.QueryRow(t.Context(), `select exists (select from check_states_owed where issue_key = $1)`, s.r.key).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return !owed
	})
}

func (s *missingStateStory) roundsOf(t *testing.T, receipt string) [][]string {
	t.Helper()
	rows, err := s.db.Query(t.Context(), `select failed::text[] from workflow_task_failure_rounds
		where issue_key = $1 and $2::uuid = any(reports) order by id`, s.r.key, receipt)
	if err != nil {
		t.Fatal(err)
	}
	rounds, err := pgx.CollectRows(rows, pgx.RowTo[[]string])
	if err != nil {
		t.Fatal(err)
	}
	return rounds
}

func (s *missingStateStory) requireUndecided(t *testing.T, stage string, tester attestationTask, receipt report.Receipt, tested string) {
	t.Helper()
	view := readTypedPlan(t, s.client, s.r.key)
	got := attestationAttempt(t, view, tester.start.Run)
	if tested == "" && got.TestedCommit != "" && got.TestedCommit == tester.placement.Revision {
		t.Fatal("bound tester report used the launch revision without a head for its pull")
	}
	rounds := s.roundsOf(t, receipt.ID)
	starts := taskRoleRuntimeStarts(s.r, claim.RoleReviewer)
	next := typedPlanSlot(t, view, "next")
	if got.Decision != string(report.TaskWaiting) || got.PassStands || got.FailureRound != "" || len(rounds) != 0 || starts != 0 || next.Attempt != "" {
		t.Fatalf("%s: receipt %s has stored decision %q at cursor %d, want it waiting with no failure round and no dependent start; failure rounds %v, dependent starts %d, dependent %+v",
			stage, receipt.ID, got.Decision, got.CheckSerial, rounds, starts, next)
	}
	if !got.Current || got.Report == nil || got.Report.ID != receipt.ID || got.TestedCommit != tested ||
		typedPlanSlot(t, view, "test").Attempt != tester.start.Run || !slices.ContainsFunc(got.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return launch.Number == tester.start.Launch && !launch.Retired && launch.Session == tester.saved.Session
	}) {
		t.Fatalf("%s: the current attempt %s holds %+v, want receipt %s tested at %q on launch %d", stage, tester.start.Run, got, receipt.ID, tested, tester.start.Launch)
	}
}

func (s *missingStateStory) requireDecided(t *testing.T, stage string, tester attestationTask, receipt report.Receipt, tested, want string, serial int64, notPassed []string) {
	t.Helper()
	var got dispatch.WorkflowAttempt
	testwait.Holds(missingStateDecision, missingStatePoll, func() bool {
		got = attestationAttempt(t, readTypedPlan(t, s.client, s.r.key), tester.start.Run)
		return got.Decision != string(report.TaskWaiting)
	})
	if got.Decision != want || got.CheckSerial <= 0 {
		t.Fatalf("%s: receipt %s has stored decision %q at cursor %d, want %q at a positive cursor", stage, receipt.ID, got.Decision, got.CheckSerial, want)
	}
	if got.Report == nil || got.Report.ID != receipt.ID || got.TestedCommit != tested || got.CheckSerial != serial ||
		got.PassStands != (want == "pass") || !slices.Equal(got.ChecksNotPassed, notPassed) {
		t.Fatalf("%s: the attempt %s holds %+v, want receipt %s decided %s at %s on check serial %d, not passed %v",
			stage, tester.start.Run, got, receipt.ID, want, tested, serial, notPassed)
	}
	rounds := s.roundsOf(t, receipt.ID)
	starts := taskRoleRuntimeStarts(s.r, claim.RoleReviewer)
	if want == "fail" {
		inputs := attestationAttempt(t, readTypedPlan(t, s.client, s.r.key), tester.start.Run).Inputs
		if len(rounds) != 1 || len(inputs) != 1 || !slices.Equal(rounds[0], []string{inputs[0].Attempt}) || starts != 0 {
			t.Fatalf("%s: receipt %s opened failure rounds %v for inputs %+v and %d dependent starts, want one round failing its input and no start",
				stage, receipt.ID, rounds, inputs, starts)
		}
		return
	}
	if len(rounds) != 0 {
		t.Fatalf("%s: the passing receipt %s opened failure rounds %v", stage, receipt.ID, rounds)
	}
}

func (s *missingStateStory) requireNotices(t *testing.T, stage, receipt string, want int) {
	t.Helper()
	type notice struct {
		Target string
		Body   string
	}
	rows, err := s.db.Query(t.Context(), `select m.target, c.body from comments c join comment_mentions m on m.comment_id = c.id
		where c.issue_key = $1 and strpos(c.body, $2) > 0 and strpos(c.body, 'names no tested revision') > 0
		order by c.created_at, c.id`, s.r.key, receipt)
	if err != nil {
		t.Fatal(err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[notice])
	if err != nil {
		t.Fatal(err)
	}
	var keyed int
	if err := s.db.QueryRow(t.Context(), `select count(*) from delivery_intents where dedupe_id = $1`, "task-tester-wait:"+receipt).Scan(&keyed); err != nil {
		t.Fatal(err)
	}
	owner := "session:" + s.architect
	count := map[int]string{0: "none", 1: "one"}[want]
	if len(notices) != want || keyed != want || slices.ContainsFunc(notices, func(n notice) bool { return n.Target != owner }) {
		t.Fatalf("%s left owner notices %q, want %s to %s naming receipt %s; %d keyed delivery intents", stage, notices, count, owner, receipt, keyed)
	}
}
