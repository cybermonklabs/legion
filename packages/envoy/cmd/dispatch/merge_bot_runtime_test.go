package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type runtimeMutation struct{ File, Old, New string }
type runtimeControl struct {
	Subtest, Case, Component string
	Mutations                []runtimeMutation
}

const runtimeBot = "packages/envoy/internal/dispatch/mergebot/"
const runtimeWorker = "packages/envoy/internal/dispatch/mergewindow/conflicts/stage.go"

// Controls change the executable, not the expected result, the recorded verdict or the oracle.
var runtimeControls = map[string]runtimeControl{
	"skip-member":  {"group", "three-members", "worker", []runtimeMutation{{runtimeWorker, "for _, member := range req.Members {\n\t\tvar options []string", "for index, member := range req.Members {\n\t\tif index == 1 { continue }\n\t\tvar options []string"}}},
	"swap-members": {"group", "three-members", "worker", []runtimeMutation{{runtimeWorker, "tip := req.Base", "req.Members[0], req.Members[1] = req.Members[1], req.Members[0]\n\ttip := req.Base"}}},
	// The upper layer of a stack is grouped with no link to its lower layer.
	"stack-unlinked":            {"group", "stacked-pair", "server", []runtimeMutation{{runtimeBot + "group.go", "m.Lower = run[len(run)-2]", "m.Lower = 0"}}},
	"always-split":              {"red", "one", "server", []runtimeMutation{{runtimeBot + "cause.go", "if len(leave) > 0 {", "if len(leave) > 0 { return CauseSplits, nil }; if len(leave) > 0 {"}}},
	"never-split":               {"red", "two", "server", []runtimeMutation{{runtimeBot + "cause.go", "if several || !c.Complete {", "if several { return CauseLands, nil }; if several || !c.Complete {"}}},
	"hold-unrelated":            {"red", "unrelated", "server", []runtimeMutation{{runtimeBot + "cause.go", "return CauseLands, nil", "return CauseSplits, nil"}}},
	"hold-ignored":              {"staging", "held-unit", "server", []runtimeMutation{{runtimeBot + "staging_selection.go", "out.Members = EligibleAfterStagingHolds(kept, group.BaseSHA, holds)", "out.Members = kept"}}},
	"stale-metadata":            {"red", "stale", "server", []runtimeMutation{{runtimeBot + "cause.go", "if member.Truncated {", "if false && member.Truncated {"}}},
	"missing-metadata":          {"red", "missing", "server", []runtimeMutation{{runtimeBot + "cause.go", "if c.Unknown != \"\" {", "if false && c.Unknown != \"\" {"}, {runtimeBot + "cause_projection.go", "if cause.Unknown != \"\" {", "if false && cause.Unknown != \"\" {"}}},
	"incomplete-work":           {"red", "incomplete", "server", []runtimeMutation{{runtimeBot + "cause.go", "if several || !c.Complete {", "if several {"}}},
	"skip-merge":                {"land", "land", "server", []runtimeMutation{{runtimeBot + "landing.go", "commit, err := l.writes.SquashMerge(", "if len(unit) > 0 {\n\t\treturn false, \"\", nil\n\t}\n\tcommit, err := l.writes.SquashMerge("}}},
	"gate-admits-closed":        {"land", "gate-block", "server", []runtimeMutation{{runtimeBot + "staging_readiness.go", "return published && openPresent && open != nil && *open", "return published && openPresent && open != nil && *open || true"}}},
	"missing-comment":           {"tell", "", "server", []runtimeMutation{{runtimeBot + "staging.go", "if b.Teller != nil {", "if false && b.Teller != nil {"}}},
	"missing-run":               {"tell", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/api/merge_bot_tell.go", "Run: https://github.com/%s/actions/runs/%d\\nFailed test:\\n", "Evidence: %s %d\\nFailed test:\\n"}}},
	"missing-test":              {"tell", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/api/merge_bot_tell.go", "evidence := left.Test", "evidence := \"\""}}},
	"fourth-retry":              {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "CancelLimit               = 3", "CancelLimit               = 4"}}},
	"missing-cause":             {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "stagingLefts(s, numbers, LeftCancelledThrice, push.Run, strings.Join(works, \", \"))", "stagingLefts(s, numbers, LeftCancelledThrice, push.Run, \"\")"}}},
	"reset-attempt":             {"recovery", "fail-fast", "server", []runtimeMutation{{runtimeBot + "staging.go", "if count < CancelLimit {", "if count >= 0 {"}}},
	"admit-scratch":             {"recovery", "scratch", "server", []runtimeMutation{{runtimeBot + "staging.go", "if run.Branch == push.Ref && (push.Run == 0", "if run.Branch != \"\" && (push.Run == 0"}}},
	"drop-member":               {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "req.Push = true\n\t\treq.Ref = push.Ref", "if push.N > 1 { req.Members = req.Members[:len(req.Members)-1] }\n\t\treq.Push = true\n\t\treq.Ref = push.Ref"}}},
	"late-recovery":             {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "return b.intendStagingPush(ctx, s, push.N, push.Run, reason)", "if push.N == 1 {\n\t\tselect {\n\t\tcase <-time.After(2 * b.intervals().StagingRunGrace):\n\t\tcase <-ctx.Done():\n\t\t\treturn false, ctx.Err()\n\t\t}\n\t}\n\treturn b.intendStagingPush(ctx, s, push.N, push.Run, reason)"}}},
	"cancel-is-pass":            {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "return b.cancelStaging(ctx, s, push, recovery.Works, PushOutsideCancel)", "return b.Stagings.EndStaging(ctx, s.Repo, s.ID, push.N, push.Run, StagingPassed, nil, nil, b.Modes[s.Repo])"}}},
	"inactive-journalled-merge": runtimeInactiveFault("merge", true),
	"inactive-merge":            runtimeInactiveFault("merge", false),
	"inactive-stack-merge":      runtimeInactiveFault("stack-merge", false),
	"inactive-check":            runtimeInactiveFault("check", false),
	"inactive-push":             runtimeInactiveFault("push", false),
	"inactive-held-step":        {"inactive", "", "server", []runtimeMutation{{runtimeBot + "bot.go", "inserted, err := b.Store.RecordGroup(ctx, group)", "inserted, err := b.Store.RecordGroup(ctx, group)\n\tif err == nil && inserted && len(group.Members) == 3 { slog.Info(\"runtime held after group record\"); <-ctx.Done() }"}}},
	// A completion line the test reads only after it has seen the group recorded, while the step
	// that recorded the group is still held: the order a reviewer's probe found, where an earlier
	// step's completion arrives late. The held step's own completion and record line never come.
	"inactive-late-completion": {"inactive", "", "server", []runtimeMutation{{runtimeBot + "bot.go", "inserted, err := b.Store.RecordGroup(ctx, group)", "inserted, err := b.Store.RecordGroup(ctx, group)\n\tif err == nil && inserted && len(group.Members) == 3 { time.Sleep(3 * time.Second); slog.Info(\"runtime inactive bot step completed\"); <-ctx.Done() }"}}},
	// The workflow at the head stops naming the bot's branches in its push trigger: GitHub starts no
	// run on the bot's push, so the stand-in must start none either.
	"workflow-drops-push-trigger": {"push-ci", "success", "workflow", []runtimeMutation{{".github/workflows/ci.yaml", "    branches: ['automation/merge-bot/**']", "    branches: ['automation/merge-bot-renamed/**']"}}},
	// A bot that stages in print mode sends the seeded intended push through the staging worker.
	"inactive-print-stager": {"inactive", "", "server", []runtimeMutation{
		{runtimeBot + "bot.go", "if (mode == ModeStage || finishesLanding(mode)) && b.Stagings != nil {\n\t\t\tclaimed, err := b.Stagings.ClaimStagingStep(", "if (mode == ModeStage || finishesLanding(mode) || mode == ModePrint) && b.Stagings != nil {\n\t\t\tclaimed, err := b.Stagings.ClaimStagingStep("},
		{runtimeBot + "staging.go", "if mode := b.Modes.Of(repo); mode != ModeStage && !finishesLanding(mode) {", "if mode := b.Modes.Of(repo); mode != ModeStage && !finishesLanding(mode) && mode != ModePrint {"},
	}},
	// ci.yaml's push trigger names one level under automation/merge-bot/, which GitHub's * matches
	// with no /: the bot's two-level staging ref starts no run, and the staging ends cancelled thrice
	// with no run bound.
	"push-trigger-one-level": {"refs", "", "workflow", []runtimeMutation{{".github/workflows/ci.yaml", "    branches: ['automation/merge-bot/**']", "    branches: ['automation/merge-bot/*']"}}},
	// The gate's read at a head lists every head's check runs at GitHub, as a route's read does.
	"results-lists-github": {"results", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/api/gate_results.go", "&ciSnapshotEvidence{repo: repo, checks: checks}", "nil"}}},
	// The gate reads a check run the window's view holds failed as one that passed.
	"snapshot-failed-is-pass": {"results", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/api/results_ci.go", "status: ciRunCompleted, conclusion: \"failure\"}", "status: ciRunCompleted, conclusion: \"success\"}"}}},
	// Substitute a current recorded result only at the red staging decision, after CI and readiness
	// have both been read. The failed workflow run and the agent's record are unchanged.
	"agent-pass-for-red-group": {"group-ci-and-results", "", "server", []runtimeMutation{
		{runtimeBot + "ready.go", "type IssueResults struct {", "type IssueResults struct {\n\tCurrentAgentPass bool"},
		{"packages/envoy/internal/dispatch/api/gate_results.go", "results.CIHeads = ciHeads", `results.CIHeads = ciHeads
	for _, check := range body.Checks {
		if check.BlockID != "` + runtimeGroupCheck + `" || check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
			continue
		}
		results.CurrentAgentPass = slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
			return result.Session != "" && result.CommitSHA == head && result.Verdict == "pass" && standingCommit(result) == model.CommitAtBasis
		})
	}`},
		{runtimeBot + "staging.go", "cause := Cause{Complete: true}\n\tif state == RunRed {", `if state == RunRed && len(s.Members) == 1 {
		seen := b.latest[s.Repo]
		member := s.Members[0]
		for _, pr := range seen.snapshot.PullRequests {
			if pr.Number == member.Number && pr.Head == member.Head {
				results, err := b.readIssue(ctx, s.Repo, pr, member.Head, s.BaseSHA)
				if err != nil {
					return false, err
				}
				if results.Read && results.CurrentAgentPass {
					state = RunGreen
				}
				break
			}
		}
	}
	cause := Cause{Complete: true}
	if state == RunRed {`},
	}},
	// Treat the staged run's green verdict as a pass for the named test. The control bypasses
	// ci-ok's cutoff only for this check and writes neither a GitHub check nor a Dispatch result.
	"green-group-for-agent-result": {"group-ci-and-results", "", "server", []runtimeMutation{
		{"packages/envoy/internal/dispatch/api/results_ci.go", `"github.com/sjawhar/envoy/internal/dispatch/mergebot"`, `"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"`},
		{"packages/envoy/internal/dispatch/api/results_ci.go", "var proved []provedCI", `if snapshot == nil && reader.at != "" && len(checks) == 1 && checks[0].BlockID == "` + runtimeGroupCheck + `" && len(checks[0].Results) == 0 {
		staged, found, err := mergebotstore.New(s.deps.Store.Pool).LastAuthoritativeStaging(ctx, "` + runtimeRepo + `")
		if err != nil {
			return nil, 0, err
		}
		if found && staged.Verdict == mergebot.StagingPassed && len(staged.Members) == 1 &&
			len(staged.Pushes) == 1 && staged.Pushes[0].Run > 0 && staged.SHA != "" {
			member := staged.Members[0]
			if member.Rank.IssueKey == issueKey {
				jobs, err := mergebotgithub.New(s.deps.GitHub).RunJobs(ctx, staged.Repo, staged.Pushes[0].Run)
				if err != nil {
					return nil, 0, err
				}
				verdict := mergebot.VerdictJobName(
					slices.ContainsFunc(jobs, func(job mergebot.RunJob) bool { return job.Name == mergebot.CIOKCheck }),
					len(jobs) == 1 && jobs[0].Name == mergebot.CICheck,
				)
				for _, job := range jobs {
					if verdict == "" || job.Name != verdict || job.HeadSHA != staged.SHA || job.CheckRunID <= 0 ||
						job.Status != ciRunCompleted || job.Conclusion != "success" {
						continue
					}
					check := &checks[0]
					head := delivery.NewestHead{Repo: staged.Repo, Number: member.Number, HeadSHA: reader.at}
					words, err := s.readLineWords(ctx, s.deps.Store.Pool)
					if err != nil {
						return nil, 0, err
					}
					ci, result := ciAnswerOf(*check, job.Name, head, &ciRun{id: job.CheckRunID, name: job.Name, status: job.Status,
						conclusion: job.Conclusion, completedAt: job.CompletedAt, appSlug: "github-actions"}, false, words)
					if result != nil {
						check.CI = ci
						check.Results = append(check.Results, *result)
						return map[string]map[ciHeadKey]*model.CheckCI{check.BlockID: {ciHeadKeyOf(head.Repo, head.HeadSHA): ci}}, 1, nil
					}
				}
			}
		}
	}
	var proved []provedCI`},
		{"packages/envoy/internal/dispatch/api/results_ci.go", "case ciOKProvesNothing(run):", `case ciOKProvesNothing(run) && check.BlockID != "` + runtimeGroupCheck + `":`},
	}},
	"unnamed-check-nowhere":  {"results", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/checkapply/checkapply.go", "if !doc.named.Matches(repo, branch) {", "if false {"}}},
	"named-check-everywhere": {"results", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/checkapply/checkapply.go", "if c.branches.Matches(repo, branch) {", "if true {"}}},
}

// runtimeMergePath is the path of GitHub's merge of a pull request, and of a stack through its top
// layer.
var runtimeMergePath = regexp.MustCompile(`/pulls/[0-9]+/merge(-async)?$`)

// runtimeInactiveFault plants in the server, beside the bot, one write an inactive bot must not
// make: a merge of #1 (merge), a stack merge on it (stack-merge), a merge-bot success on its head
// (check), or a staging push through the worker (push); journalled first writes a row of
// runtime_merge_journal, so the case can show the planted code ran.
func runtimeInactiveFault(action string, journalled bool) runtimeControl {
	method, path, body := http.MethodPut, runtimeRepoPath+"/pulls/1/merge", `{"merge_method":"squash","sha":"${HEAD}"}`
	switch action {
	case "stack-merge":
		path = runtimeRepoPath + "/pulls/1/merge-async"
	case "check":
		method, path, body = http.MethodPost, runtimeRepoPath+"/check-runs", `{"name":"merge-bot","head_sha":"${HEAD}","status":"completed","conclusion":"success"}`
	}
	base := "boot.GitHubAPIBase"
	if action == "push" {
		method, base = http.MethodPost, "boot.MergeWindowWorkerURL"
		path, body = "/v1/staging", `{"repo":"`+runtimeRepo+`","token":"ghs_runtime_push","base":"${BASE}","members":[{"number":1,"head":"${HEAD}"}],"push":true,"ref":"automation/merge-bot/019404f0-0000-7000-8000-000000000001/1","expect_sha":"${HEAD}"}`
	}
	code := ""
	if journalled {
		code = `_, _ = pool.Exec(context.Background(), "insert into runtime_merge_journal(action) values('merge')")` + "\n"
	}
	code += `token, _ := gitHub.RepositoryToken(context.Background(), ` + strconv.Quote(runtimeOwner) + `, ` + strconv.Quote(runtimeName) + `)` + "\n"
	code += `request, _ := http.NewRequest(` + strconv.Quote(method) + `, ` + base + "+" + strconv.Quote(path) + `, strings.NewReader(` + strconv.Quote(body) + `))` + "\n"
	code += `response, _ := http.DefaultClient.Do(request); if response != nil { response.Body.Close() }` + "\n"
	return runtimeControl{"inactive", "", "server", []runtimeMutation{
		{"packages/envoy/cmd/dispatch/merge_bot.go", `"log/slog"`, "\"log/slog\"\n\"net/http\"\n\"strings\""},
		{"packages/envoy/cmd/dispatch/merge_bot.go", "gate := api.NewGateReader(deps, worker)", code + "gate := api.NewGateReader(deps, worker)"},
	}}
}

func runtimeSelect(t *testing.T, subtest, scenario string) bool {
	t.Helper()
	if *mergeBotRuntimeControl == "" {
		return true
	}
	c, ok := runtimeControls[*mergeBotRuntimeControl]
	if !ok {
		t.Fatalf("unknown control %q", *mergeBotRuntimeControl)
	}
	return c.Subtest == subtest && (c.Case == "" || c.Case == scenario)
}

// TestMergeBotStagingRuntime's cases run beside each other and beside the package's other parallel
// tests, all but the recovery cases whose check holds a wall-clock bound (runtimeNextPollCases),
// which TestMergeBotStagingRuntimeRecoveryOnTheNextPoll runs alone. Each case owns its fixtures (a
// cloned database, a NATS server, an origin, a GitHub stand-in, a worker, and one Dispatch process at
// a time, whose slot it reserves in startMergeBotRuntime) and spends its time waiting on the bot's own
// intervals rather than computing: run one after another on CI's four-CPU runner they took 714 s,
// while the runner kept 0.83 of one core's time busy, of its four (run 49587526865, job
// 152698850120). No case here holds a wall-clock bound: each waits for its event through testwait,
// bounded only by the test binary's deadline.
func TestMergeBotStagingRuntime(t *testing.T) {
	t.Parallel()
	if *mergeBotRuntimeControl != "" {
		if _, ok := runtimeControls[*mergeBotRuntimeControl]; !ok {
			t.Fatalf("unknown control %q", *mergeBotRuntimeControl)
		}
		if runtimeNextPollControl(t) {
			t.Skipf("control %s plants its fault in a case TestMergeBotStagingRuntimeRecoveryOnTheNextPoll runs alone (%v): run that test with it", *mergeBotRuntimeControl, runtimeNextPollCases)
		}
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" { // CI's target starts the server: a skip there tests nothing
			t.Fatal(storetest.DatabaseURLEnv + " must be set for whole-process staging proof")
		}
		t.Skip(storetest.DatabaseURLEnv + " must be set for whole-process staging proof")
	}
	for _, sub := range []struct {
		name string
		run  func(*testing.T)
	}{{"group", runtimeGroup}, {"staging", runtimeStaging}, {"red", runtimeRed}, {"land", runtimeLand}, {"tell", runtimeTell}, {"recovery", runtimeRecovery}, {"inactive", runtimeInactive}, {"refs", runtimeRefs}, {"push-ci", runtimePushCI}} {
		if *mergeBotRuntimeControl != "" && runtimeControls[*mergeBotRuntimeControl].Subtest != sub.name {
			continue
		}
		t.Run(sub.name, func(t *testing.T) {
			t.Parallel()
			sub.run(t)
		})
	}
}

// The bot's CI is GitHub's push run of ci.yaml on each staging branch: the stand-in starts it when
// the bot pushes, the bot binds the run of the push's own branch and judges it by its ci-ok, and the
// bot starts and cancels no run.
func runtimePushCI(t *testing.T) {
	for _, tc := range []struct {
		name, failure, conclusion string
		verdict                   mergebot.StagingVerdict
	}{
		{"success", "", "success", mergebot.StagingPassed},
		{"failure", "two", "failure", mergebot.StagingSplits},
	} {
		if !runtimeSelect(t, "push-ci", tc.name) {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "push-" + tc.name, Failure: tc.failure})
			s := h.awaitStaging("push staging to end", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
			h.assert("push-ci-verdict", "c-staging-runtime", []string{"workflow-drops-push-trigger"}, s.Verdict == tc.verdict, s.Verdict)
			h.assert("pushed-staging-ref", "c-staging-runtime", nil, h.origin.Git(t, h.bare, "rev-parse", "refs/heads/"+s.Pushes[0].Ref) == s.SHA, s.Pushes)
			if s.Verdict == mergebot.StagingPassed {
				h.checkStaging(s)
			}
			h.mu.Lock()
			run, bound := h.runs[s.Pushes[0].Run]
			h.mu.Unlock()
			h.assert("bound-run-is-its-branchs-push-run", "c-staging-runtime", []string{"workflow-drops-push-trigger"},
				bound && run.Event == "push" && run.Branch == s.Pushes[0].Ref && run.SHA == s.SHA, map[string]any{"run": run, "pushes": s.Pushes})
			foundJob := false
			for _, request := range h.recorder.all() {
				jobPath := fmt.Sprintf("/actions/runs/%d/attempts/1/jobs", s.Pushes[0].Run)
				if request.Method != "GET" || !strings.Contains(request.URL, jobPath) {
					continue
				}
				var answer struct {
					Jobs []struct {
						Name, Status, Conclusion string
					} `json:"jobs"`
				}
				if json.Unmarshal([]byte(request.Answer), &answer) == nil {
					for _, job := range answer.Jobs {
						foundJob = foundJob || job.Name == mergebot.CIOKCheck && job.Status == "completed" && job.Conclusion == tc.conclusion
					}
				}
			}
			h.assert("started-run-aggregate", "c-staging-runtime", []string{"workflow-drops-push-trigger"}, foundJob, tc.conclusion)
			started := []runtimeHTTP{}
			for _, request := range h.recorder.all() {
				path := strings.SplitN(request.URL, "?", 2)[0]
				if request.Method == http.MethodPost && (strings.HasSuffix(path, "/dispatches") || strings.HasSuffix(path, "/cancel")) {
					started = append(started, request)
				}
			}
			h.assert("bot-starts-and-cancels-no-run", "c-staging-runtime", nil, len(started) == 0, started)
		})
	}
}

// runtimeLand's cases are siblings, not one inside another, so that each runs one Dispatch process
// of its own (startMergeBotRuntime reserves one process slot a test) and they run beside each
// other.
func runtimeLand(t *testing.T) {
	if runtimeSelect(t, "land", "land") {
		t.Run("land", func(t *testing.T) {
			t.Parallel()
			runtimeLandTestedHeads(t)
		})
	}
	if runtimeSelect(t, "land", "gate-block") {
		t.Run("gate-block", func(t *testing.T) {
			t.Parallel()
			runtimeLandOpenGatesOnly(t)
		})
	}
	for _, name := range []string{"refused-squash", "failed-stack"} {
		if runtimeSelect(t, "land", name) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				runtimeLandRefusal(t, name)
			})
		}
	}
}

func runtimeLandRefusal(t *testing.T, name string) {
	role := os.Getenv("MERGE_BOT_RUNTIME_ROLE")
	binary := os.Getenv("MERGE_BOT_RUNTIME_SERVER_BIN")
	commit := os.Getenv("MERGE_BOT_RUNTIME_SERVER_COMMIT")
	if role != "" && role != "B" && role != "H" {
		t.Fatalf("MERGE_BOT_RUNTIME_ROLE=%q must be B or H", role)
	}
	if role == "B" && (binary == "" || len(commit) != 40) {
		t.Fatal("a B runtime run needs MERGE_BOT_RUNTIME_SERVER_BIN and its 40-character MERGE_BOT_RUNTIME_SERVER_COMMIT")
	}
	if binary != "" && role != "B" {
		t.Fatal("MERGE_BOT_RUNTIME_SERVER_BIN needs MERGE_BOT_RUNTIME_ROLE=B")
	}
	prefix := "Required status check\rfailed: "
	message := prefix + strings.Repeat("a", 511-len(prefix)) + "\r\nend"
	scenario := runtimeScenario{Name: name, Members: 1, Pulls: 1, Refuse: map[int]string{1: message}}
	wantReason := "status 405: " + prefix + strings.Repeat("a", 511-len(prefix)) + "\r… (516 bytes)"
	if name == "failed-stack" {
		scenario.Members, scenario.Pulls, scenario.Stacked, scenario.Refuse = 2, 2, true, nil
		scenario.StackFailure = "Required status check\rfailed.\r\nRead the stack run."
		wantReason = "GitHub failed the stack merge of #2: " + scenario.StackFailure
	}
	h := startMergeBotRuntime(t, "land", scenario)
	s := h.awaitStaging("the refused landing to be discarded", func(s mergebot.Staging) bool {
		return !s.EndedAt.IsZero() && s.Verdict == mergebot.StagingNotReady
	})
	var reason, failure, discarded string
	var stackRequest string
	testwait.Until(t, "the failure journal and the window to settle", func() (withOutput[string], bool) {
		var settled bool
		err := h.database.Pool.QueryRow(t.Context(), `select
			s.landing_failure,coalesce(s.discard_reason,''),m.refused_reason,m.stack_request,
			s.discarded_at is not null and m.action='failure_posted' and m.refused_reason<>''
			and not exists(select 1 from merge_window_events where decided_at is null)
			and exists(select 1 from merge_window_passes where repo=s.repo and pending='')
			and not exists(select 1 from merge_window_post_attempts where unresolved)
			from merge_bot_stagings s join merge_bot_merges m on m.repo=s.repo and m.staging=s.id
			where s.repo=$1 and s.id=$2`, runtimeRepo, s.ID).Scan(&failure, &discarded, &reason, &stackRequest, &settled)
		return readWith(fmt.Sprintf("failure=%q discard=%q refusal=%q stack=%q settled=%t err=%v", failure, discarded, reason, stackRequest, settled, err), h.process.Output),
			err == nil && settled && failure != "" && (name != "failed-stack" || stackRequest != "")
	})
	h.mu.Lock()
	claim := h.heldStagingClaim
	h.mu.Unlock()
	h.assert("staging-claim-held-in-final-answer", "identifier-runtime", nil, !claim.IsZero() && !claim.After(s.EndedAt), map[string]any{"old_claimed_at": claim, "ended_at": s.EndedAt})
	stagings := h.stagings()
	h.assert("one-staging-for-the-case-heads", "identifier-runtime", nil, len(stagings) == 1, stagings)
	if role != "B" {
		wantReason = strings.ReplaceAll(strings.ReplaceAll(wantReason, "\rfailed", "\nfailed"), "\r…", "\n…")
	}
	h.assert("refusal-retains-only-the-approved-conversion", "identifier-runtime", nil, reason == wantReason, map[string]string{"reason": reason, "want": wantReason})
	if err := runtimeAwaitHorizon(t.Context(), h.database.Pool, runtimeHorizonBound, r4EventLogResetPoll); err != nil {
		t.Fatal(err)
	}
	if err := runtimeAwaitPublished(t.Context(), h.database.Pool, runtimePublishBound, r4EventLogResetPoll); err != nil {
		t.Fatal(err)
	}
	if err := h.process.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("stop the server: %v", err)
	}
	h.process.WaitExit(t, "SIGTERM")
	h.captureRefusal(name, s)
}

// TestMergeBotRuntimeIdleHoldsKeepTheCIIntakeIdle takes the CI intake's hold as the intake takes it
// (duty.TryHold with intakeHoldTTL, intakeHoldRenew and intakeHoldMargin, delivery/held_durable.go:58-60
// and ci_event_intake.go:183-185 at 298a7f84) on a database no Dispatch process serves: with no idle
// hold placed the take gets the hold, and once a compared run's idle holds are placed
// (placeIdleHolds) it gets nothing, so the intake binds no durable and writes no position.
func TestMergeBotRuntimeIdleHoldsKeepTheCIIntakeIdle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	take := func() *duty.Hold {
		t.Helper()
		hold, err := duty.TryHold(ctx, database.Pool, "delivery-intake-"+bus.DispatchCIDurable, uuid.New(),
			duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second})
		if err != nil {
			t.Fatalf("take the CI intake's hold: %v", err)
		}
		return hold
	}
	hold := take()
	if hold == nil {
		t.Fatal("with no idle hold placed, the CI intake's take must get its hold")
	}
	if err := hold.Release(ctx); err != nil {
		t.Fatalf("release the CI intake's hold: %v", err)
	}
	if err := placeIdleHolds(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	if hold := take(); hold != nil {
		_ = hold.Release(ctx)
		t.Errorf("the CI intake took delivery-intake-%s over a compared run's idle holds %v: the intake would bind and write ci_event_positions", bus.DispatchCIDurable, runtimeIdleHolds)
	}
}

// TestMergeBotRuntimeHorizonWaitNamesTheEventsItLacks holds the end of a compared run's wait for
// the event horizon (runtimeAwaitHorizon) to its bound, on a database no Dispatch process serves,
// so that no wake moves the horizon: a persisted horizon short of the log fails the wait naming
// the horizon and each event it lacks, and one at the newest event ends the wait at once.
func TestMergeBotRuntimeHorizonWaitNamesTheEventsItLacks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	var first, last int64
	if err := database.Pool.QueryRow(ctx, `
		with project as (insert into projects (key, name, default_assignee) values ('RTHZ', 'RTHZ', 'alice') returning key),
		written as (
			insert into events (project_key, seq, type, actor, payload, notify)
			select key, n, 'project.updated', '{"kind":"system","id":"runtime-horizon"}', '{}', false from project, generate_series(1, 3) n
			returning id)
		select min(id), max(id) from written`).Scan(&first, &last); err != nil {
		t.Fatalf("seed three events: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into event_horizon (id, safe, safe_at) select 1, id, created_at from events where id = $1`, first); err != nil {
		t.Fatalf("seed the persisted horizon at the first event: %v", err)
	}
	err := runtimeAwaitHorizon(ctx, database.Pool, 300*time.Millisecond, 50*time.Millisecond)
	want := fmt.Sprintf("the event horizon did not cover the run's events within 300ms: event_horizon stands at safe %d, short of events %d (project.updated), %d (project.updated)", first, first+1, last)
	if err == nil || err.Error() != want {
		t.Errorf("a horizon no reader moves must fail the wait at its bound naming the horizon and each event it lacks:\n got %v\nwant %s", err, want)
	}
	if _, err := database.Pool.Exec(ctx, `update event_horizon set safe = e.id, safe_at = e.created_at from events e where e.id = $1`, last); err != nil {
		t.Fatalf("move the persisted horizon to the newest event: %v", err)
	}
	if err := runtimeAwaitHorizon(ctx, database.Pool, time.Minute, 50*time.Millisecond); err != nil {
		t.Errorf("a horizon at the newest event must end the wait at once, got %v", err)
	}
}

// TestMergeBotRuntimePublishWaitNamesTheEventsItLacks holds the end of a compared run's wait for the
// outbox (runtimeAwaitPublished) to its bound, on a database no Dispatch process serves, so that no
// outbox publishes: events with no published_at fail the wait naming each, one backing off with
// the time it backs off until, and once each holds one the wait ends at once.
func TestMergeBotRuntimePublishWaitNamesTheEventsItLacks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	var first, last int64
	if err := database.Pool.QueryRow(ctx, `
		with project as (insert into projects (key, name, default_assignee) values ('RTPB', 'RTPB', 'alice') returning key),
		written as (
			insert into events (project_key, seq, type, actor, payload, notify)
			select key, n, 'merge_bot.group_recorded', '{"kind":"system","id":"runtime-publish"}', '{}', false from project, generate_series(1, 2) n
			returning id)
		select min(id), max(id) from written`).Scan(&first, &last); err != nil {
		t.Fatalf("seed two events: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = '2026-12-23T10:00:00Z' where id = $1`, last); err != nil {
		t.Fatalf("back the last event off: %v", err)
	}
	err := runtimeAwaitPublished(ctx, database.Pool, 300*time.Millisecond, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("the outbox has not published events %d (merge_bot.group_recorded), %d (merge_bot.group_recorded, backing off until ", first, last)) {
		t.Errorf("events with no published_at must fail the wait at its bound naming each: %v", err)
	} else {
		t.Logf("must-fail control unpublished events: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update events set published_at = now() where id between $1 and $2`, first, last); err != nil {
		t.Fatalf("publish the events: %v", err)
	}
	if err := runtimeAwaitPublished(ctx, database.Pool, time.Minute, 50*time.Millisecond); err != nil {
		t.Errorf("a log the outbox published whole must end the wait at once, got %v", err)
	}
}

// runtimeLandTestedHeads lands a passed three-member staging with no merge queue: one squash merge
// a member, in the staging's order, each pinned to its tested head and sent after the bot read
// main and then posted merge-bot success on that head under the journal row that confirms the
// merge; each merge's commit is one commit on the one before, the first on the staging's base; and
// main then holds the tested tree.
func runtimeLandTestedHeads(t *testing.T) {
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "land"})
	staging := h.awaitStaging("the staging to pass", func(s mergebot.Staging) bool { return s.Verdict == mergebot.StagingPassed })
	landed := h.awaitLanded(staging)
	h.assert("tested-heads-merged", "c-writer", []string{"skip-merge"}, len(landed) == len(h.pulls) && len(staging.Members) == len(h.pulls), landed)
	parent := staging.BaseSHA
	for i, merge := range landed {
		if merge.Number != h.pulls[i].Number || merge.Head != h.pulls[i].Head {
			t.Fatalf("merge %d = %+v, want pull %+v", i, merge, h.pulls[i])
		}
		parents := h.origin.Git(t, h.bare, "show", "-s", "--format=%P", merge.Commit)
		h.assert(fmt.Sprintf("merge-%d-is-one-commit-on-the-last", merge.Number), "c-tree", nil, parents == parent, map[string]string{"commit": merge.Commit, "parents": parents, "want": parent})
		parent = merge.Commit
	}
	type post struct {
		external  string
		afterRead bool
	}
	posts, mainRead, merges := map[string]post{}, false, []runtimeHTTP{}
	for _, call := range h.recorder.all() {
		path := strings.SplitN(call.URL, "?", 2)[0]
		switch {
		case call.Method == http.MethodGet && path == runtimeRepoPath+"/git/ref/heads/main":
			mainRead = true
		case call.Method == http.MethodPost && path == runtimeRepoPath+"/check-runs":
			var check runtimeCheck
			if json.Unmarshal([]byte(call.Body), &check) == nil && check.Name == "merge-bot" && check.Conclusion == "success" && call.Status == http.StatusCreated {
				posts[check.Head] = post{external: check.ExternalID, afterRead: mainRead}
			}
		case call.Method == http.MethodPut && runtimeMergePath.MatchString(path):
			merges = append(merges, call)
			var body struct {
				MergeMethod string `json:"merge_method"`
				SHA         string `json:"sha"`
			}
			i := slices.IndexFunc(landed, func(m runtimeLanded) bool { return path == fmt.Sprintf("%s/pulls/%d/merge", runtimeRepoPath, m.Number) })
			pinned := i >= 0 && json.Unmarshal([]byte(call.Body), &body) == nil && body.MergeMethod == "squash" && body.SHA == landed[i].Head && call.Status == http.StatusOK
			h.assert(fmt.Sprintf("merge-request-%d-is-a-squash-pinned-to-its-tested-head", len(merges)), "c-writer", nil, pinned, call)
			p, found := posts[landed[i].Head]
			h.assert(fmt.Sprintf("merge-request-%d-follows-a-main-read-and-its-journalled-success", len(merges)), "c-writer", nil,
				found && p.afterRead && p.external == fmt.Sprintf("merge-bot-merge-%d", landed[i].Journal), map[string]any{"post": p, "found": found, "merge": landed[i]})
			mainRead = false
		}
	}
	h.assert("one-merge-request-a-member", "c-writer", []string{"skip-merge"}, len(merges) == len(h.pulls), merges)
	head := h.origin.Git(t, h.bare, "rev-parse", "refs/heads/main")
	tree := h.origin.Git(t, h.bare, "rev-parse", "refs/heads/main^{tree}")
	h.assert("main-holds-the-tested-tree", "c-tree", nil, head == landed[len(landed)-1].Commit && tree == staging.Tree, map[string]string{"main": head, "tree": tree, "tested": staging.Tree})
}

// runtimeLandOpenGatesOnly runs the real process while the ruleset does not require Legion
// verification: a Legion pull request whose issue published a closed gate is not grouped, staged or
// merged beside a head the gate does not hold. #2 is on its issue's Legion branch, the pull request
// whose gate the bot reads.
func runtimeLandOpenGatesOnly(t *testing.T) {
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "gate-block", Members: 2, Gates: map[int]bool{1: true, 2: false}, LegionBranches: map[int]bool{2: true}})
	var group mergebot.Group
	testwait.Until(t, "both heads to be judged", func() (withOutput[string], bool) {
		g, found, err := mergebotstore.New(h.database.Pool).LastGroup(t.Context(), runtimeRepo)
		group = g
		return readWith(fmt.Sprintf("%+v %v", g, err), h.process.Output), err == nil && found && len(g.Members)+len(g.LeftOut) == 2
	})
	held := len(group.LeftOut) == 1 && group.LeftOut[0].Number == 2 && group.LeftOut[0].Reason == mergebot.LeftOutDesignGateNotOpen
	h.assert("closed-gate-left-out", "c-staging-runtime", []string{"gate-admits-closed"}, held && len(group.Members) == 1 && group.Members[0].Number == 1, group)
	var staging mergebot.Staging
	testwait.Until(t, "a staging to pass", func() (withOutput[string], bool) {
		rows := h.stagings()
		for _, row := range rows {
			if row.Verdict == mergebot.StagingPassed {
				staging = row
				return readWith(fmt.Sprintf("%+v", rows), h.process.Output), true
			}
		}
		return readWith(fmt.Sprintf("%+v", rows), h.process.Output), false
	})
	landed := h.awaitLanded(staging)
	h.mu.Lock()
	closed := h.pulls[1]
	h.mu.Unlock()
	asked := []runtimeHTTP{}
	for _, call := range h.recorder.all() {
		if call.Method == http.MethodPut && strings.HasPrefix(call.URL, runtimeRepoPath+"/pulls/2/merge") {
			asked = append(asked, call)
		}
	}
	h.assert("open-gate-lands-alone", "c-staging-runtime", nil, len(landed) == 1 && landed[0].Number == 1 && landed[0].Head == h.pulls[0].Head && !closed.Merged && len(asked) == 0,
		map[string]any{"landed": landed, "merge_requests_for_2": asked})
}

// runtimeLanded is a member's merge as a landing made it: the stand-in squashed the pull request
// at Head onto main as Commit, and the bot's journal row Journal confirms that commit.
type runtimeLanded struct {
	Number       int
	Head, Commit string
	Journal      int64
}

// awaitLanded waits until a passed land staging landed: every member merged at its tested head,
// the bot's journal confirms each merge with the commit the stand-in made, and the staging ended
// landed (FinishLanding), which the bot records only once main stands at the last merge with the
// tested tree. It answers the merges in the staging's order.
func (h *mergeBotRuntime) awaitLanded(staging mergebot.Staging) []runtimeLanded {
	h.t.Helper()
	var landed []runtimeLanded
	testwait.Until(h.t, "every tested head to merge and the landing to end landed", func() (withOutput[string], bool) {
		landed = nil
		h.mu.Lock()
		pulls := slices.Clone(h.pulls)
		h.mu.Unlock()
		var ended bool
		err := h.database.Pool.QueryRow(h.t.Context(), `select ended_at is not null and discarded_at is null and landing_failure='' from merge_bot_stagings where repo=$1 and id=$2`, runtimeRepo, staging.ID).Scan(&ended)
		for _, m := range staging.Members {
			var journal int64
			var commit string
			read := h.database.Pool.QueryRow(h.t.Context(), `select a.id,l->>'commit' from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
				where a.repo=$1 and a.staging=$2 and (l->>'number')::integer=$3 and l->>'head'=$4 and a.confirmed_at is not null`, runtimeRepo, staging.ID, m.Number, m.Head).Scan(&journal, &commit)
			i := slices.IndexFunc(pulls, func(p runtimePull) bool { return p.Number == m.Number })
			if read == nil && i >= 0 && pulls[i].Merged && pulls[i].Head == m.Head && pulls[i].MergeCommit == commit {
				landed = append(landed, runtimeLanded{Number: m.Number, Head: m.Head, Commit: commit, Journal: journal})
			}
		}
		return readWith(fmt.Sprintf("landed=%+v ended=%t error=%v", landed, ended, err), h.process.Output), err == nil && ended && len(landed) == len(staging.Members)
	})
	return landed
}

// runtimeGroup's cases are siblings, not one inside another, so that each runs one Dispatch
// process of its own and they run beside each other.
func runtimeGroup(t *testing.T) {
	t.Run("three-members", func(t *testing.T) {
		if !runtimeSelect(t, "group", "three-members") {
			t.Skipf("control %s plants no fault in this case", *mergeBotRuntimeControl)
		}
		t.Parallel()
		h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "group"})
		s := h.awaitStaging("the three-member staging to end", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
		h.assert("member-count", "c-group", []string{"skip-member"}, len(s.Commits) == 3, s.Commits)
		oracle := h.origin.Clone(t)
		h.origin.Git(t, oracle, "checkout", "--quiet", "--detach", h.base)
		parent := h.base
		for i, p := range h.pulls {
			command := exec.Command("git", "diff", "--binary", h.base, p.Head)
			command.Dir = h.work
			command.Env = h.origin.Environment()
			patch, err := command.Output()
			if err != nil {
				t.Fatal(err)
			}
			apply := exec.Command("git", "apply", "--index", "--3way", "--binary", "-")
			apply.Dir = oracle
			apply.Env = h.origin.Environment()
			apply.Stdin = bytes.NewReader(patch)
			out, err := apply.CombinedOutput()
			if err != nil {
				t.Fatalf("oracle apply: %v %s", err, out)
			}
			want := h.origin.Git(t, oracle, "write-tree")
			got := h.origin.Git(t, h.bare, "rev-parse", s.Commits[i]+"^{tree}")
			h.assert(fmt.Sprintf("tree-C%d", i+1), "c-group", []string{"swap-members"}, got == want, map[string]string{"got": got, "oracle": want})
			h.assert(fmt.Sprintf("parent-C%d", i+1), "c-group", nil, h.origin.Git(t, h.bare, "show", "-s", "--format=%P", s.Commits[i]) == parent, s.Commits[i])
			parent = s.Commits[i]
		}
		ref := h.origin.Git(t, h.bare, "rev-parse", "refs/heads/"+s.Pushes[0].Ref)
		h.assert("origin-ref-is-staging-sha", "c-group", nil, ref == s.SHA, ref)
		report := h.cli("merge-bot-staging", "--repo", runtimeRepo, "--day", s.StartedAt.UTC().Format(time.DateOnly))
		h.assert("cli-shows-staging", "c-group", nil, strings.Contains(report, s.ID.String()) && strings.Contains(report, "passed"), report)
	})
	// A stacked pair: the upper layer is held to the ruleset's checks as a main-based head is, and
	// the chain stages whole.
	if runtimeSelect(t, "group", "stacked-pair") {
		t.Run("stacked-pair", func(t *testing.T) {
			t.Parallel()
			h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "stacked", Members: 2, Stacked: true})
			var got mergebot.Group
			testwait.Until(t, "both stacked heads to be judged", func() (withOutput[string], bool) {
				group, found, err := mergebotstore.New(h.database.Pool).LastGroup(t.Context(), runtimeRepo)
				got = group
				return readWith(fmt.Sprintf("%+v %v", group, err), h.process.Output), err == nil && found && len(group.Members)+len(group.LeftOut) == 2
			})
			ok := len(got.Members) == 2 && got.Members[0].Number == 1 && got.Members[1].Number == 2 && got.Members[1].Lower == 1
			h.assert("stacked-head-is-a-member", "c-staging-runtime", []string{"stack-unlinked"}, ok, got)
			s := h.awaitStaging("stacked pair to stage", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
			h.assert("stacked-pair-staged", "c-staging-runtime", []string{"stack-unlinked"}, len(s.Members) == 2 && s.Members[1].Lower == 1, s.Members)
		})
	}
}

func runtimeStaging(t *testing.T) {
	if !runtimeSelect(t, "staging", "held-unit") {
		return
	}
	t.Run("held-unit", func(t *testing.T) {
		t.Parallel()
		h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "held-unit", Failure: "missing", Members: 1})
		mainBefore := h.origin.Git(t, h.bare, "rev-parse", "refs/heads/main")
		first := h.awaitStaging("one unit to end unknown", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
		h.assert("one-unit-ends-unknown", "c-staging-runtime", nil,
			first.Verdict == mergebot.StagingUnknown && len(first.Members) == 1 && first.Members[0].Number == 1, first)

		h.mu.Lock()
		h.visible = 2
		p := h.pulls[1]
		h.mu.Unlock()
		h.publishPull(p)
		h.publishApproval(p)
		testwait.Until(t, "the other unit to be recorded ready", func() (withOutput[string], bool) {
			group, found, err := mergebotstore.New(h.database.Pool).LastGroup(t.Context(), runtimeRepo)
			ready := found && slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == p.Number && m.Head == p.Head })
			return readWith(fmt.Sprintf("%+v %v", group, err), h.process.Output), err == nil && ready
		})

		// Three newer claims establish two complete decision opportunities after both units were
		// ready, without a timed sleep.
		h.awaitStagingClaims(3)

		rows := h.stagings()
		heldAgain, otherProceeded, sameBase := false, false, first.BaseSHA == h.base
		for _, s := range rows {
			if s.ID == first.ID {
				continue
			}
			sameBase = sameBase && s.BaseSHA == first.BaseSHA
			heldAgain = heldAgain || slices.ContainsFunc(s.Members, func(m mergebot.Member) bool { return m.Number == 1 && m.Head == first.Members[0].Head })
			if len(s.Members) == 1 && s.Members[0].Number == p.Number && s.Members[0].Head == p.Head && s.SHA != "" && len(s.Pushes) > 0 && !s.Pushes[0].SentAt.IsZero() {
				otherProceeded = true
			}
		}
		h.assert("held-unit-is-omitted", "c-staging-runtime", []string{"hold-ignored"}, !heldAgain, rows)
		h.assert("other-ready-unit-proceeds", "c-staging-runtime", []string{"hold-ignored"}, otherProceeded, rows)
		mainAfter := h.origin.Git(t, h.bare, "rev-parse", "refs/heads/main")
		h.assert("held-unit-main-unchanged", "c-staging-runtime", nil, sameBase && mainBefore == mainAfter, map[string]any{"before": mainBefore, "after": mainAfter, "same_base": sameBase})
	})
}

// checkStaging runs merge-bot-check staging on the push run of ci.yaml that a passed staging bound,
// staging, as the stand-in serves it: the run, its jobs, and synthetic-pass's bazel-bep evidence
// bound to that run.
func (h *mergeBotRuntime) checkStaging(s mergebot.Staging) {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.root, "packages/envoy/cmd/merge-bot-check/testdata/staging/synthetic-pass.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(b, &record); err != nil {
		h.t.Fatal(err)
	}
	record["repo"] = runtimeRepo
	record["expected_sha"] = s.SHA
	h.mu.Lock()
	run, found := h.runs[s.Pushes[0].Run]
	record["run"], record["jobs"] = h.runJSON(run, true), h.jobs(run)
	h.mu.Unlock()
	if !found {
		h.t.Fatalf("no scripted run %d for the checker", s.Pushes[0].Run)
	}
	record["latest_attempt"] = run.Attempt
	for _, raw := range record["caches"].(map[string]any) {
		identity := raw.(map[string]any)["identity"].(map[string]any)
		identity["run_id"], identity["head_sha"] = run.ID, run.SHA
	}
	fixture := filepath.Join(h.trace, "staging-check.json")
	runtimeWrite(h.t, fixture, runtimeJSON(h.t, record))
	checker, declared := runtimeDeclaredBinary(h.t, "DISPATCH_MERGE_BOT_RUNTIME_CHECKER", "")
	if !declared {
		checker = cmdtest.BuildCommand(h.t, cmdtest.Command{Name: "merge-bot-check-runtime", Dir: "../merge-bot-check"})
	}
	code, out := h.command("merge-bot-check", exec.Command(checker, "staging", "--repo", runtimeRepo, "--github-api", h.githubURL, "--from-file", fixture))
	h.assert("required-job-set-and-cache", "c-staging-runtime", nil, code == 0 && strings.Contains(out, "PASS: staging"), out)
}

func runtimeRed(t *testing.T) {
	cases := []struct {
		scenario runtimeScenario
		verdict  mergebot.StagingVerdict
	}{
		// The failed target's own inputs name one responsible member, with no keyed retry.
		{runtimeScenario{Name: "one", Failure: "one"}, mergebot.StagingLeaves},
		{runtimeScenario{Name: "two", Failure: "two"}, mergebot.StagingSplits},
		{runtimeScenario{Name: "unrelated", Failure: "unrelated"}, mergebot.StagingLands},
		{runtimeScenario{Name: "missing", Failure: "missing"}, mergebot.StagingSplits},
		{runtimeScenario{Name: "incomplete", Failure: "incomplete"}, mergebot.StagingSplits},
		{runtimeScenario{Name: "stale", Failure: "stale"}, mergebot.StagingSplits},
		{runtimeScenario{Name: "attempt-one", Failure: "one", ReRun: true}, mergebot.StagingLeaves},
	}
	for _, c := range cases {
		if !runtimeSelect(t, "red", c.scenario.Name) {
			continue
		}
		t.Run(c.scenario.Name, func(t *testing.T) {
			t.Parallel()
			h := startMergeBotRuntime(t, "stage", c.scenario)
			s := h.awaitStaging("red staging to end", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
			h.assert("red-verdict", "c-red", runtimeCaseControls("red", c.scenario.Name), s.Verdict == c.verdict, map[string]any{"want": c.verdict, "got": s.Verdict})
			h.assert("no-keyed-retry", "c-red", nil, len(s.Pushes) == 1 && !s.Pushes[0].HasRetry, s.Pushes)
			left, err := mergebotstore.New(h.database.Pool).DayStagingLeft(t.Context(), runtimeRepo, s.StartedAt)
			if err != nil {
				t.Fatal(err)
			}
			if c.verdict == mergebot.StagingLeaves {
				matching := []int{}
				for _, l := range left {
					if l.Staging == s.ID {
						matching = append(matching, l.Number)
					}
				}
				h.assert("one-responsible-member", "c-red", []string{"always-split"}, slices.Equal(matching, []int{1}), matching)
			}
			if c.verdict == mergebot.StagingSplits {
				h.assert("split-halves", "c-red", []string{"never-split"}, len(s.Halves) == 2 && slices.Equal(s.Halves[0], []int{1}) && slices.Equal(s.Halves[1], []int{2, 3}), s.Halves)
			}
			if c.scenario.ReRun {
				h.assert("immutable-attempt-one", "c-red", nil, h.sawStagedJob(s, mergebot.CIOKCheck, "failure"), s.Pushes)
			}
		})
	}
}
func runtimeCaseControls(sub, scenario string) []string {
	names := []string{}
	for name, c := range runtimeControls {
		if c.Subtest == sub && (c.Case == scenario || c.Case == "") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func runtimeTell(t *testing.T) {
	h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "tell", Failure: "one"})
	s := h.awaitStaging("leaving staging to end", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
	// Ending the staging records the departure, not its comment. Wait for the
	// comment link on the issue, then follow it to read the full body.
	commentLink := regexp.MustCompile(`dispatch://ACME-1/comment/[0-9a-f-]+`)
	var issue, link string
	assertComment := func() {
		h.assert("comment-is-on-the-issue", "c-tell", []string{"missing-comment"}, link != "", issue)
	}
	// A missing comment must also leave a failed assertion in the trace.
	defer func() {
		if link == "" && issue != "" {
			assertComment()
		}
	}()
	testwait.Until(t, "comment-is-on-the-issue (c-tell)", func() (string, bool) {
		issue = h.cli("read", "--issue", "ACME-1")
		link = commentLink.FindString(issue)
		return issue, link != ""
	})
	assertComment()
	out := h.cli("read", "--ref", link)
	h.assert("comment-has-reason-run-test", "c-tell", []string{"missing-comment", "missing-run", "missing-test"}, strings.Contains(out, "Reason: the failed test reads a file") && strings.Contains(out, fmt.Sprintf("https://github.com/%s/actions/runs/%d", runtimeRepo, s.Pushes[0].Run)) && strings.Contains(out, "//pkg:x_test"), out)
	var count int
	if err := h.database.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key='ACME-1' and author->>'id'='merge-bot'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	h.assert("exactly-one-real-comment", "c-tell", nil, count == 1, count)
}

// runtimeNextPollCases are the recovery cases whose next-poll-recovery check bounds the bot's own
// timestamps with a wall-clock span: TestMergeBotStagingRuntimeRecoveryOnTheNextPoll runs them, one
// after the other, and TestMergeBotStagingRuntime's recovery family runs the others.
var runtimeNextPollCases = []string{"cancel", "fail-fast"}

// runtimeNextPollControl is whether the -control flag plants its fault in a case of
// runtimeNextPollCases.
func runtimeNextPollControl(t *testing.T) bool {
	t.Helper()
	return *mergeBotRuntimeControl != "" && slices.ContainsFunc(runtimeNextPollCases, func(name string) bool { return runtimeSelect(t, "recovery", name) })
}

// TestMergeBotStagingRuntimeRecoveryOnTheNextPoll is TestMergeBotStagingRuntime's recovery cases that
// hold a wall-clock bound (runtimeNextPollCases), run alone.
//
//nolint:paralleltest // next-poll-recovery holds the bot's next push within 15 s of the cancelled push's send, a wall-clock bound on the product's own timestamps that the parallel tests' load could make a correct bot miss.
func TestMergeBotStagingRuntimeRecoveryOnTheNextPoll(t *testing.T) {
	if *mergeBotRuntimeControl != "" && !runtimeNextPollControl(t) {
		t.Skipf("control %s plants no fault in the cases this test runs (%v)", *mergeBotRuntimeControl, runtimeNextPollCases)
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" { // CI's target starts the server: a skip there tests nothing
			t.Fatal(storetest.DatabaseURLEnv + " must be set for whole-process staging proof")
		}
		t.Skip(storetest.DatabaseURLEnv + " must be set for whole-process staging proof")
	}
	for _, name := range runtimeNextPollCases {
		if runtimeSelect(t, "recovery", name) {
			t.Run(name, func(t *testing.T) { runtimeRecoveryCase(t, name) })
		}
	}
}

func runtimeRecovery(t *testing.T) {
	for _, name := range []string{"scratch"} {
		if !runtimeSelect(t, "recovery", name) {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runtimeRecoveryCase(t, name)
		})
	}
}

func runtimeRecoveryCase(t *testing.T, name string) {
	h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: name, Cancel: name == "cancel", FailFast: name == "fail-fast", Scratch: name == "scratch", ReRun: name == "fail-fast"})
	if name == "scratch" {
		// The push run lists on another branch than the push's ref, so it is not the push's run: the
		// start grace ends, and the same commit is pushed again.
		s := h.awaitStaging("scratch run to be rejected through the start grace", func(s mergebot.Staging) bool {
			return len(s.Pushes) >= 2 || !s.EndedAt.IsZero()
		})
		h.assert("outside-ref-is-not-admitted", "c-recovery", []string{"admit-scratch"}, len(s.Pushes) >= 2 && s.Pushes[1].Reason == mergebot.PushOutsideCancel && s.Cancels["start"] >= 1 && s.Verdict == "", s)
		return
	}
	s := h.awaitStaging("third cancellation or a fourth push", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() || len(s.Pushes) > 3 })
	h.assert("third-cancel-stops", "c-recovery", []string{"fourth-retry", "reset-attempt"}, s.Verdict == mergebot.StagingCancelledThrice && len(s.Pushes) == 3, s)
	h.assert("cancel-keeps-all-members", "c-recovery", []string{"drop-member"}, len(s.Members) == 3, s.Members)
	for _, p := range s.Pushes {
		got := h.origin.Git(t, h.bare, "rev-parse", "refs/heads/"+p.Ref)
		h.assert(fmt.Sprintf("cancel-push-%d-same-sha", p.N), "c-recovery", []string{"drop-member"}, got == s.SHA, got)
		jobReads := 0
		for _, request := range h.recorder.all() {
			if strings.HasPrefix(request.URL, fmt.Sprintf("%s/actions/runs/%d/attempts/1/jobs?", runtimeRepoPath, p.Run)) {
				jobReads++
			}
		}
		h.assert(fmt.Sprintf("cancel-is-restarted-in-its-observing-step-%d", p.N), "c-recovery", nil, jobReads == 1, jobReads)
	}
	h.assert("next-poll-recovery", "c-recovery", nil, s.Pushes[1].IntendedAt.Sub(s.Pushes[0].SentAt) < 15*time.Second, s.Pushes)
	h.assert("each-cancelled-or-failed-work-counts-thrice", "c-recovery", nil, s.Cancels["test-x86_64 (2)"] == 3 && s.Cancels["test-browser (1)"] == 3, s.Cancels)
	left, err := mergebotstore.New(h.database.Pool).DayStagingLeft(t.Context(), runtimeRepo, s.StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	matched := 0
	for _, l := range left {
		if l.Staging == s.ID {
			matched++
			h.assert("third-cancel-names-work", "c-recovery", []string{"missing-cause"}, l.Reason == mergebot.LeftCancelledThrice && l.Run == s.Pushes[2].Run && strings.Contains(l.Test, "test-browser (1)") && strings.Contains(l.Test, "test-x86_64 (2)"), l)
		}
	}
	h.assert("third-cancel-tells-all", "c-recovery", nil, matched == 3, matched)
}

func runtimeRefs(t *testing.T) {
	h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "refs"})
	s := h.awaitStaging("two-level ref's run to be admitted", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
	rule := regexp.MustCompile(`^automation/merge-bot/[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)
	for _, p := range s.Pushes {
		h.assert("two-level-ref-admitted", "c-recovery", []string{"push-trigger-one-level"}, rule.MatchString(p.Ref) && p.Run > 0, p)
	}
}

func runtimeInactive(t *testing.T) {
	for _, mode := range []string{"off", "print"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			// Its staging claim, aged one second at start, comes due within a
			// two-second staging interval, so a bot that would stage gets its chance before the
			// writes are counted below (control inactive-print-stager).
			h := startMergeBotRuntime(t, mode, runtimeScenario{Name: "inactive-" + mode, Failure: "one"})
			request, err := http.NewRequest(http.MethodPost, h.githubURL+runtimeRepoPath+"/check-runs", strings.NewReader(`{"name":"visibility-control","head_sha":"control","status":"completed","conclusion":"success"}`))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer not_a_secret_runtime_visibility")
			response, err := dispatchTestClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			visible := false
			for _, r := range h.recorder.all() {
				visible = visible || r.Bearer == "Bearer not_a_secret_runtime_visibility" && r.Status == 201
			}
			h.assert("recorder-sees-test-write", "c-staging-runtime", nil, visible, visible)
			// A completed window pass is the opportunity for a write, not an arbitrary sleep.
			testwait.Until(t, "the configured window to evaluate", func() (withOutput[string], bool) {
				out := h.process.Output.String()
				return readWith(out, h.process.Output), strings.Contains(out, "merge window pass") && strings.Contains(out, "heads=3")
			})
			if mode == "print" {
				var recorded string
				testwait.Until(t, "the print bot to process its ready group", func() (withOutput[string], bool) {
					group, found, err := mergebotstore.New(h.database.Pool).LastGroup(t.Context(), runtimeRepo)
					recorded = group.ID.String()
					return readWith(fmt.Sprintf("%+v %v", group, err), h.process.Output), err == nil && found && len(group.Members) == 3
				})
				if *mergeBotRuntimeControl == "inactive-held-step" {
					testwait.Until(t, "the recorded group to remain in a held step", func() (string, bool) {
						out := h.process.Output.String()
						return out, strings.Contains(out, "runtime held after group record")
					})
					t.Log("runtime held after group record")
				}
				// The step that recorded the group, with its outcome and staging work, must have
				// returned before writes are counted. A completion line counts only after that group's
				// own record line, so an earlier step's completion the test reads late does not.
				testwait.Until(t, "the step that recorded the group to complete", func() (withOutput[bool], bool) {
					done := inactiveStepDone(h.process.Output.String(), recorded)
					return readWith(done, h.process.Output), done
				})
				// A stage or land bot advances staging only in a step whose staging claim is due, and
				// the claim is due again one staging interval after it was taken. Two whole intervals
				// of later steps, the last begun after they elapsed, give such a step every chance to
				// write before the writes are counted.
				recordedAt, counted := time.Now(), inactiveStepsAfter(h.process.Output.String(), recorded)
				testwait.Until(t, "two staging intervals of later bot steps", func() (withOutput[int], bool) {
					steps := inactiveStepsAfter(h.process.Output.String(), recorded)
					if time.Since(recordedAt) < 2*runtimeFastStagingInterval {
						counted = steps
					}
					return readWith(steps, h.process.Output), time.Since(recordedAt) >= 2*runtimeFastStagingInterval && steps > counted
				})
			}
			if *mergeBotRuntimeControl == "inactive-journalled-merge" {
				var entries int
				if err := h.database.Pool.QueryRow(t.Context(), `select count(*) from runtime_merge_journal`).Scan(&entries); err != nil {
					t.Fatal(err)
				}
				h.assert("planted-merge-is-journalled", "c-staging-runtime", nil, entries == 1, entries)
			}
			writes := []runtimeHTTP{}
			for _, r := range h.recorder.all() {
				if r.Bearer == "Bearer not_a_secret_runtime_visibility" {
					continue
				}
				newCheck := false
				if r.Method == http.MethodPost && strings.HasSuffix(strings.SplitN(r.URL, "?", 2)[0], "/check-runs") {
					var posted struct {
						Name string `json:"name"`
					}
					err := json.Unmarshal([]byte(r.Body), &posted)
					newCheck = err != nil || posted.Name != "merge-window"
				}
				if newCheck || r.Method == http.MethodPut && runtimeMergePath.MatchString(strings.SplitN(r.URL, "?", 2)[0]) {
					writes = append(writes, r)
				}
			}
			for _, r := range h.workerRecorder.all() {
				if strings.HasPrefix(r.URL, "/v1/staging") {
					writes = append(writes, r)
				}
			}
			h.assert("inactive-sends-zero-writes", "c-staging-runtime", runtimeCaseControls("inactive", ""), len(writes) == 0, writes)
		})
	}
}
