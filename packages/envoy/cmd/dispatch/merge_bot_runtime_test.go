package main

import (
	"bytes"
	"encoding/json"
	"errors"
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
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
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
	"skip-member":                 {"group", "", "worker", []runtimeMutation{{runtimeWorker, "for _, member := range req.Members {\n\t\tvar options []string", "for index, member := range req.Members {\n\t\tif index == 1 { continue }\n\t\tvar options []string"}}},
	"swap-members":                {"group", "", "worker", []runtimeMutation{{runtimeWorker, "tip := req.Base", "req.Members[0], req.Members[1] = req.Members[1], req.Members[0]\n\ttip := req.Base"}}},
	"always-split":                {"red", "one", "server", []runtimeMutation{{runtimeBot + "cause.go", "if len(leave) > 0 {", "if len(leave) > 0 { return CauseSplits, nil }; if len(leave) > 0 {"}}},
	"never-split":                 {"red", "two", "server", []runtimeMutation{{runtimeBot + "cause.go", "if several || !c.Complete {", "if several { return CauseLands, nil }; if several || !c.Complete {"}}},
	"hold-unrelated":              {"red", "unrelated", "server", []runtimeMutation{{runtimeBot + "cause.go", "return CauseLands, nil", "return CauseSplits, nil"}}},
	"hold-ignored":                {"staging", "held-unit", "server", []runtimeMutation{{runtimeBot + "staging_selection.go", "out.Members = EligibleAfterStagingHolds(kept, group.BaseSHA, holds)", "out.Members = kept"}}},
	"retry-without-record":        {"red", "one", "server", []runtimeMutation{{runtimeBot + "staging_judge.go", "if err != nil || !ok {", "if false && (err != nil || !ok) {"}}},
	"retry-other-key":             {"red", "wrong-key", "server", []runtimeMutation{{runtimeBot + "retry_provenance.go", "spawn.Key == pair.Key && (!spawn.CacheHit || allowCache)", "!spawn.CacheHit || allowCache"}}},
	"retry-cache-hit":             {"red", "cache-hit", "server", []runtimeMutation{{runtimeBot + "retry_provenance.go", "spawn.Key == pair.Key && (!spawn.CacheHit || allowCache)", "spawn.Key == pair.Key"}}},
	"stale-metadata":              {"red", "stale", "server", []runtimeMutation{{runtimeBot + "cause.go", "if member.Truncated {", "if false && member.Truncated {"}}},
	"missing-metadata":            {"red", "missing", "server", []runtimeMutation{{runtimeBot + "cause.go", "if c.Unknown != \"\" {", "if false && c.Unknown != \"\" {"}, {runtimeBot + "cause_projection.go", "if cause.Unknown != \"\" {", "if false && cause.Unknown != \"\" {"}}},
	"incomplete-work":             {"red", "incomplete", "server", []runtimeMutation{{runtimeBot + "cause.go", "if several || !c.Complete {", "if several {"}}},
	"different-tree":              {"tree", "different", "server", []runtimeMutation{{runtimeBot + "tree_check.go", "if exact.Tree != \"\" && tree == exact.Tree {", "if exact.Tree != \"\" && tree != \"\" {"}}},
	"earlier-success":             {"tree", "earlier", "server", []runtimeMutation{{runtimeBot + "tree_check.go", "p.Conclusion, p.Title = \"failure\", \"an earlier part of a tested group: the last merge group lands it\"", "p.Conclusion, p.Title = \"success\", \"an earlier part of a tested group: the last merge group lands it\""}}},
	"earlier-ci":                  {"tree", "earlier", "server", []runtimeMutation{{runtimeBot + "tree_check.go", "c.Verdict, c.Staging = TreeEarlierPart, prefix.ID", "c.Verdict, c.Staging = TreeRunsCI, prefix.ID"}}},
	"skip-queue":                  {"land", "land", "server", []runtimeMutation{{runtimeBot + "landing.go", `if len(queue) > len(s.Members) {`, `if len(queue) >= 0 { return nil }; if len(queue) > len(s.Members) {`}}},
	"gate-admits-closed":          {"land", "gate-block", "server", []runtimeMutation{{runtimeBot + "staging_readiness.go", "return published && openPresent && open != nil && *open", "return published && openPresent && open != nil && *open || true"}}},
	"repeat-push":                 {"tree", "restart", "server", []runtimeMutation{{runtimeBot + "tree_check.go", "if found {\n\t\t\t\tto.CIRun, to.State = run.ID, TreeCIRunning", "if found {\n\t\t\t\tif c.CISends == 1 {\n\t\t\t\t\tc.CISends++\n\t\t\t\t\t_ = b.pushTreeCI(ctx, c, workflows)\n\t\t\t\t}\n\t\t\t\tto.CIRun, to.State = run.ID, TreeCIRunning"}}},
	"suffix-is-head":              {"tree", "same", "server", []runtimeMutation{{runtimeBot + "tree_check.go", "staged[j] = Member{Number: m.Number, Head: m.Head}", "staged[j] = Member{Number: m.Number, Head: c.HeadRef[len(c.HeadRef)-40:]}"}}},
	"missing-comment":             {"tell", "", "server", []runtimeMutation{{runtimeBot + "staging.go", "if b.Teller != nil {", "if false && b.Teller != nil {"}}},
	"missing-run":                 {"tell", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/api/merge_bot_tell.go", "Run: https://github.com/%s/actions/runs/%d\\nFailed test:\\n", "Evidence: %s %d\\nFailed test:\\n"}}},
	"missing-test":                {"tell", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/api/merge_bot_tell.go", "evidence := left.Test", "evidence := \"\""}}},
	"fourth-retry":                {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "CancelLimit               = 3", "CancelLimit               = 4"}}},
	"missing-cause":               {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "stagingLefts(s, numbers, LeftCancelledThrice, push.Run, strings.Join(works, \", \"))", "stagingLefts(s, numbers, LeftCancelledThrice, push.Run, \"\")"}}},
	"reset-attempt":               {"recovery", "fail-fast", "server", []runtimeMutation{{runtimeBot + "staging.go", "if count < CancelLimit {", "if count >= 0 {"}}},
	"admit-scratch":               {"recovery", "scratch", "server", []runtimeMutation{{runtimeBot + "staging.go", "if run.Branch == push.Ref && (push.Run == 0", "if run.Branch != \"\" && (push.Run == 0"}}},
	"drop-member":                 {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "req.Push = true\n\t\treq.Ref = push.Ref", "if push.N > 1 { req.Members = req.Members[:len(req.Members)-1] }\n\t\treq.Push = true\n\t\treq.Ref = push.Ref"}}},
	"late-recovery":               {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "return b.intendStagingPush(ctx, s, push.N, push.Run, reason, push.Retry)", "if push.N == 1 {\n\t\tselect {\n\t\tcase <-time.After(2 * b.intervals().StagingRunGrace):\n\t\tcase <-ctx.Done():\n\t\t\treturn false, ctx.Err()\n\t\t}\n\t}\n\treturn b.intendStagingPush(ctx, s, push.N, push.Run, reason, push.Retry)"}}},
	"cancel-is-pass":              {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "return b.cancelStaging(ctx, s, push, recovery.Works, PushOutsideCancel)", "return b.Stagings.EndStaging(ctx, s.Repo, s.ID, push.N, push.Run, StagingPassed, nil, nil, b.Modes[s.Repo])"}}},
	"inactive-journalled-enqueue": runtimeInactiveFault("enqueue", true),
	"inactive-enqueue":            runtimeInactiveFault("enqueue", false),
	"inactive-dequeue":            runtimeInactiveFault("dequeue", false),
	"inactive-check":              runtimeInactiveFault("check", false),
	"inactive-push":               runtimeInactiveFault("push", false),
	// c-person-order's planted faults, each run alone against its named TestMergeBotPersonOrderRuntime case.
	"order-ignored":          {"person-order", "next", "server", []runtimeMutation{{runtimeBot + "person_order_decision.go", "placements[o.Number] = PersonOrderPlacement{", "_ = PersonOrderPlacement{"}}},
	"order-recheck-end":      {"person-order", "next", "server", []runtimeMutation{{runtimeBot + "staging_readiness.go", "admission, err = b.personOrderAdmission(ctx, s.Repo, seen, admission)", "_, err = b.personOrderAdmission(ctx, s.Repo, seen, admission)"}}},
	"order-recheck-queue":    {"person-order", "next", "server", []runtimeMutation{{runtimeBot + "landing.go", "admission, err = b.personOrderAdmission(ctx, s.Repo, seen, admission)", "_, err = b.personOrderAdmission(ctx, s.Repo, seen, admission)"}}},
	"order-base-merge":       {"person-order", "base-merge-only", "server", []runtimeMutation{{runtimeBot + "person_order_decision.go", "return answer.Answers[0].BaseMergesOnly || answer.Answers[0].ForwardMergeOnly, nil", "return false, nil"}}},
	"order-any-change":       {"person-order", "new-change", "server", []runtimeMutation{{runtimeBot + "person_order_decision.go", "return answer.Answers[0].BaseMergesOnly || answer.Answers[0].ForwardMergeOnly, nil", "return true, nil"}}},
	"order-no-scope":         {"person-order", "no-approve-scope", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/asks/order_answers.go", "given.Act.Holds(model.ScopeApprove)", "(given.Act.Holds(model.ScopeApprove) || true)"}}},
	"order-text":             {"person-order", "answer-text", "server", []runtimeMutation{{runtimeBot + "person_order.go", `if candidate.Text != nil && *candidate.Text != "" {`, `if false && candidate.Text != nil && *candidate.Text != "" {`}}},
	"order-failed-title":     {"person-order", "failed-pr-title", "server", []runtimeMutation{{runtimeBot + "group.go", "readiness := Ready(pr, admission, in.Results[admission.Number], in.Snapshot.RequiredChecks, in.Snapshot.DefaultBranch, in.Snapshot.ApprovalCheck)", "readiness := Ready(pr, admission, in.Results[admission.Number], in.Snapshot.RequiredChecks, in.Snapshot.DefaultBranch, in.Snapshot.ApprovalCheck)\n\t\tif _, ordered := in.PersonOrders[admission.Number]; ordered {\n\t\t\treadiness = Readiness{Ready: true}\n\t\t}"}}},
	"order-cancels-inflight": {"person-order", "next-keeps-inflight-staging", "server", []runtimeMutation{{runtimeBot + "staging.go", "if len(held) > 0 {", `if len(held) > 0 || slices.ContainsFunc(group.Members, func(m Member) bool { return m.OrderLink != "" }) {`}}},
	"order-holder-stays":     {"person-order", "next", "server", []runtimeMutation{{runtimeBot + "person_order_placement.go", "ok && order.Next {", "ok && order.Next && false {"}}},
	"order-comment-unnamed":  {"person-order", "next", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/api/merge_bot_tell.go", `if left.Detail != "" {`, `if false && left.Detail != "" {`}}},
	"order-kept-hold":        {"person-order", "withdrawn", "server", []runtimeMutation{{runtimeBot + "person_order_decision.go", "if o.Decision == PersonOrderKeepHold {", "if false && o.Decision == PersonOrderKeepHold {"}}},
	"order-in-stage": {"person-order", "stage-mode", "server", []runtimeMutation{
		{runtimeBot + "person_order_decision.go", `if b.Modes.Of(repo) != ModeLand || repo != "cybermonklabs/legion" || !ok {`, `if repo != "cybermonklabs/legion" || !ok {`},
		{runtimeBot + "group.go", "if in.Mode == ModeLand {\n\t\tadmissions = liftedAdmissions(", "if true {\n\t\tadmissions = liftedAdmissions("},
		{runtimeBot + "group.go", "if in.Mode == ModeLand {\n\t\tordered = placePersonOrders(", "if true {\n\t\tordered = placePersonOrders("},
		{runtimeBot + "group.go", "if in.Mode == ModeLand {\n\t\t\tif order, ok := in.PersonOrders[admission.Number]", "if true {\n\t\t\tif order, ok := in.PersonOrders[admission.Number]"},
		{runtimeBot + "group.go", "ok && order.Head == pr.Head && in.Mode == ModeLand {", "ok && order.Head == pr.Head {"},
	}},
	"inactive-held-step": {"inactive", "", "server", []runtimeMutation{{runtimeBot + "bot.go", "inserted, err := b.Store.RecordGroup(ctx, group)", "inserted, err := b.Store.RecordGroup(ctx, group)\n\tif err == nil && inserted && len(group.Members) == 3 { slog.Info(\"runtime held after group record\"); <-ctx.Done() }"}}},
	// A completion line the test reads only after it has seen the group recorded, while the step
	// that recorded the group is still held: the order a reviewer's probe found, where an earlier
	// step's completion arrives late. The held step's own completion and record line never come.
	"inactive-late-completion": {"inactive", "", "server", []runtimeMutation{{runtimeBot + "bot.go", "inserted, err := b.Store.RecordGroup(ctx, group)", "inserted, err := b.Store.RecordGroup(ctx, group)\n\tif err == nil && inserted && len(group.Members) == 3 { time.Sleep(3 * time.Second); slog.Info(\"runtime inactive bot step completed\"); <-ctx.Done() }"}}},
	"exact-hides-prefix":       {"tree", "two-candidates", "server", []runtimeMutation{{runtimeBot + "tree_check.go", `if c.Verdict != TreeTestedTree && hasPrefix {`, `if c.Verdict != TreeTestedTree && hasPrefix && !hasExact {`}}},
	// The workflow at the head stops naming the bot's branches in its push trigger: GitHub starts no
	// run on the bot's push, so the stand-in must start none either.
	"workflow-drops-push-trigger": {"push-ci", "success", "workflow", []runtimeMutation{{".github/workflows/ci.yaml", "    branches: ['automation/merge-bot/**']", "    branches: ['automation/merge-bot-renamed/**']"}}},
	// A bot that stages in print mode sends the seeded intended push through the staging worker.
	"inactive-print-stager": {"inactive", "", "server", []runtimeMutation{
		{runtimeBot + "bot.go", "if (mode == ModeStage || finishesLanding(mode)) && b.Stagings != nil {\n\t\t\tclaimed, err := b.Stagings.ClaimStagingStep(", "if (mode == ModeStage || finishesLanding(mode) || mode == ModePrint) && b.Stagings != nil {\n\t\t\tclaimed, err := b.Stagings.ClaimStagingStep("},
		{runtimeBot + "staging.go", "if mode := b.Modes.Of(repo); mode != ModeStage && !finishesLanding(mode) {", "if mode := b.Modes.Of(repo); mode != ModeStage && !finishesLanding(mode) && mode != ModePrint {"},
	}},
	"attempt-start-moved": {"red", "attempt-one", "server", []runtimeMutation{{runtimeBot + "mergebotgithub/staging_reads.go", "owner, name, run, attempt)", "owner, name, run, 2)"}}},
	"recovery-stops-ci":   {"recovery", "merge-group-ci", "server", []runtimeMutation{{runtimeBot + "tree_check.go", "if err := b.pushTreeCI(ctx, c, workflows); err != nil {", "if err := error(nil); err != nil {"}}},
}

func runtimeInactiveFault(action string, journalled bool) runtimeControl {
	path, body := "/graphql", `{"query":"mutation{enqueuePullRequest(input:{pullRequestId:\"PR\"}){clientMutationId}}"}`
	if action == "dequeue" {
		body = `{"query":"mutation{dequeuePullRequest(input:{pullRequestId:\"PR\"}){clientMutationId}}"}`
	}
	if action == "check" {
		path, body = runtimeRepoPath+"/check-runs", `{"name":"merge-bot","head_sha":"${HEAD}","status":"completed","conclusion":"success"}`
	}
	base := "boot.GitHubAPIBase"
	if action == "push" {
		base = "boot.MergeWindowWorkerURL"
		path, body = "/v1/staging", `{"repo":"`+runtimeRepo+`","token":"ghs_runtime_push","base":"${BASE}","members":[{"number":1,"head":"${HEAD}"}],"push":true,"ref":"automation/merge-bot/019404f0-0000-7000-8000-000000000001/1","expect_sha":"${HEAD}"}`
	}
	code := ""
	if journalled {
		code = `_, _ = pool.Exec(context.Background(), "insert into runtime_queue_journal(action) values('enqueue')")` + "\n"
	}
	code += `token, _ := gitHub.RepositoryToken(context.Background(), ` + strconv.Quote(runtimeOwner) + `, ` + strconv.Quote(runtimeName) + `)` + "\n"
	code += `request, _ := http.NewRequest("POST", ` + base + "+" + strconv.Quote(path) + `, strings.NewReader(` + strconv.Quote(body) + `))` + "\n"
	code += `request.Header.Set("Authorization", "Bearer "+token)` + "\n"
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
		t.Skip(storetest.DatabaseURLEnv + " must be set for whole-process staging proof")
	}
	for _, sub := range []struct {
		name string
		run  func(*testing.T)
	}{{"group", runtimeGroup}, {"staging", runtimeStaging}, {"red", runtimeRed}, {"tree", runtimeTree}, {"land", runtimeLand}, {"tell", runtimeTell}, {"recovery", runtimeRecovery}, {"inactive", runtimeInactive}, {"refs", runtimeRefs}, {"push-ci", runtimePushCI}} {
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
			h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "push-" + tc.name, Failure: tc.failure}, true)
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
}

func runtimeLandTestedHeads(t *testing.T) {
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "land"}, false)
	staging := h.awaitStaging("the staging to pass", func(s mergebot.Staging) bool { return s.Verdict == mergebot.StagingPassed })
	queued := h.awaitLanded(staging)
	h.assert("tested-heads-confirmed", "c-writer", []string{"skip-queue"}, len(queued) == len(h.pulls) && len(staging.Members) == len(h.pulls), queued)
	for i, entry := range queued {
		if entry.Number != h.pulls[i].Number || entry.Head != h.pulls[i].Head {
			t.Fatalf("queue[%d]=%+v, want pull %+v", i, entry, h.pulls[i])
		}
	}
	requests := 0
	for _, call := range h.recorder.all() {
		if call.Method == "POST" && call.URL == "/graphql" && strings.Contains(call.Body, "enqueuePullRequest") {
			requests++
			if !strings.Contains(call.Body, "expectedHeadOid") || call.Status != http.StatusOK {
				t.Fatalf("queue mutation was not bound to its tested head: %+v", call)
			}
		}
	}
	if requests != len(h.pulls) {
		t.Fatalf("enqueue requests = %d, want exactly %d", requests, len(h.pulls))
	}
	groups := h.makeMergeGroups(false)
	h.publishMergeGroups(groups)
	last := groups[len(groups)-1]
	check := h.awaitCheck(last.Group, func(c runtimeCheck) bool { return c.Status == "completed" })
	h.assert("landed-group-passes-at-tested-tree", "c-tree", nil, check.Conclusion == "success", check)
}

// runtimeLandOpenGatesOnly runs the real process while the ruleset does not require Legion
// verification: only a head whose issue published an open gate is grouped, staged and entered.
func runtimeLandOpenGatesOnly(t *testing.T) {
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "gate-block", Members: 2, Gates: map[int]bool{1: true, 2: false}}, true)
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
	queued := h.awaitLanded(staging)
	h.assert("open-gate-lands-alone", "c-staging-runtime", nil, len(queued) == 1 && queued[0].Number == 1 && queued[0].Head == h.pulls[0].Head, queued)
}

// awaitLanded waits until every member of a passed land staging is in the
// fake queue at its tested head and its enqueue is confirmed in the journal.
func (h *mergeBotRuntime) awaitLanded(staging mergebot.Staging) []runtimeQueueEntry {
	h.t.Helper()
	var queued []runtimeQueueEntry
	testwait.Until(h.t, "every tested head to be journalled in GitHub's queue", func() (withOutput[string], bool) {
		h.mu.Lock()
		queued = slices.Clone(h.queue)
		h.mu.Unlock()
		var confirmed int
		err := h.database.Pool.QueryRow(h.t.Context(), `select count(*) from merge_bot_queue_actions where repo=$1 and staging=$2 and action='enqueue' and confirmed_at is not null`, runtimeRepo, staging.ID).Scan(&confirmed)
		return readWith(fmt.Sprintf("queue=%+v confirmed=%d error=%v", queued, confirmed, err), h.process.Output), err == nil && len(queued) == len(staging.Members) && confirmed == len(staging.Members)
	})
	return queued
}

// runtimeGroup's cases are siblings, not one inside another, so that each runs one Dispatch
// process of its own and they run beside each other.
func runtimeGroup(t *testing.T) {
	t.Run("three-members", func(t *testing.T) {
		t.Parallel()
		h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "group"}, false)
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
	if *mergeBotRuntimeControl == "" {
		t.Run("stacked-pair", func(t *testing.T) {
			t.Parallel()
			h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "stacked", Members: 2, Stacked: true}, false)
			var got mergebot.Group
			testwait.Until(t, "both stacked heads to be judged", func() (withOutput[string], bool) {
				group, found, err := mergebotstore.New(h.database.Pool).LastGroup(t.Context(), runtimeRepo)
				got = group
				return readWith(fmt.Sprintf("%+v %v", group, err), h.process.Output), err == nil && found && len(group.Members)+len(group.LeftOut) == 2
			})
			ok := len(got.Members) == 2 && got.Members[0].Number == 1 && got.Members[1].Number == 2 && got.Members[1].Lower == 1
			h.assert("stacked-head-is-a-member", "c-staging-runtime", nil, ok, got)
			s := h.awaitStaging("stacked pair to stage", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
			h.assert("stacked-pair-staged", "c-staging-runtime", nil, len(s.Members) == 2 && s.Members[1].Lower == 1, s.Members)
		})
	}
}

func runtimeStaging(t *testing.T) {
	if !runtimeSelect(t, "staging", "held-unit") {
		return
	}
	t.Run("held-unit", func(t *testing.T) {
		t.Parallel()
		h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "held-unit", Failure: "missing", Members: 1}, true)
		mainBefore := h.origin.Git(t, h.bare, "rev-parse", "refs/heads/main")
		first := h.awaitStaging("one unit to end unknown", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
		h.assert("one-unit-ends-unknown", "c-staging-runtime", nil,
			first.Verdict == mergebot.StagingUnknown && len(first.Members) == 1 && first.Members[0].Number == 1, first)

		h.mu.Lock()
		h.visible = 2
		p := h.pulls[1]
		h.mu.Unlock()
		h.publishPull(p)
		h.publish("pull_request_review", map[string]any{
			"action": "submitted", "repository": map[string]any{"full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}},
			"review":       map[string]any{"id": 702, "state": "approved", "submitted_at": h.day.Add(-time.Hour), "commit_id": p.Head, "user": map[string]any{"login": "alice"}},
			"pull_request": map[string]any{"number": p.Number, "state": "open", "head": map[string]any{"sha": p.Head, "ref": "feature-2"}, "base": map[string]any{"ref": "main"}},
		})
		testwait.Until(t, "the other unit to be recorded ready", func() (withOutput[string], bool) {
			group, found, err := mergebotstore.New(h.database.Pool).LastGroup(t.Context(), runtimeRepo)
			ready := found && slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == p.Number && m.Head == p.Head })
			return readWith(fmt.Sprintf("%+v %v", group, err), h.process.Output), err == nil && ready
		})

		var claim time.Time
		if err := h.database.Pool.QueryRow(t.Context(), `select claimed_at from merge_bot_staging_claims where repo=$1`, runtimeRepo).Scan(&claim); err != nil {
			t.Fatal(err)
		}
		// Claims precede serialized steps. Three newer claims establish two complete
		// decision opportunities after both units were ready, without a timed sleep.
		for range 3 {
			after := claim
			testwait.Until(t, "the next staging decision opportunity", func() (withOutput[string], bool) {
				err := h.database.Pool.QueryRow(t.Context(), `select claimed_at from merge_bot_staging_claims where repo=$1`, runtimeRepo).Scan(&claim)
				return readWith(fmt.Sprintf("claim=%v after=%v err=%v", claim, after, err), h.process.Output), err == nil && claim.After(after)
			})
		}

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
	record["repo"] = h.repo()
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
	checker := cmdtest.BuildCommand(h.t, cmdtest.Command{Name: "merge-bot-check-runtime", Dir: "../merge-bot-check"})
	code, out := h.command("merge-bot-check", exec.Command(checker, "staging", "--repo", h.repo(), "--github-api", h.githubURL, "--from-file", fixture))
	h.assert("required-job-set-and-cache", "c-staging-runtime", nil, code == 0 && strings.Contains(out, "PASS: staging"), out)
}

func runtimeRed(t *testing.T) {
	cases := []struct {
		scenario runtimeScenario
		verdict  mergebot.StagingVerdict
		pushes   int
	}{
		// One responsible member and an empty flake record: leave without retrying.
		{runtimeScenario{Name: "one", Failure: "one"}, mergebot.StagingLeaves, 1},
		{runtimeScenario{Name: "two", Failure: "two"}, mergebot.StagingSplits, 1},
		{runtimeScenario{Name: "unrelated", Failure: "unrelated"}, mergebot.StagingLands, 1},
		{runtimeScenario{Name: "same-key", Failure: "one", Retry: true}, mergebot.StagingPassed, 2},
		{runtimeScenario{Name: "wrong-key", Failure: "one", Retry: true, WrongKey: true}, mergebot.StagingLeaves, 2},
		{runtimeScenario{Name: "cache-hit", Failure: "one", Retry: true, CacheHit: true}, mergebot.StagingLeaves, 2},
		{runtimeScenario{Name: "record-off", Failure: "one", Retry: true, NoRetrySetting: true}, mergebot.StagingLeaves, 1},
		{runtimeScenario{Name: "missing", Failure: "missing"}, mergebot.StagingSplits, 1},
		{runtimeScenario{Name: "incomplete", Failure: "incomplete"}, mergebot.StagingSplits, 1},
		{runtimeScenario{Name: "stale", Failure: "stale"}, mergebot.StagingSplits, 1},
		{runtimeScenario{Name: "attempt-one", Failure: "one", ReRun: true}, mergebot.StagingLeaves, 1},
	}
	for _, c := range cases {
		if !runtimeSelect(t, "red", c.scenario.Name) {
			continue
		}
		t.Run(c.scenario.Name, func(t *testing.T) {
			t.Parallel()
			h := startMergeBotRuntime(t, "stage", c.scenario, true)
			s := h.awaitStaging("red staging to end", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
			h.assert("red-verdict", "c-red", runtimeCaseControls("red", c.scenario.Name), s.Verdict == c.verdict, map[string]any{"want": c.verdict, "got": s.Verdict})
			h.assert("retry-count", "c-red", []string{"retry-without-record"}, len(s.Pushes) == c.pushes, s.Pushes)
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
			if c.pushes == 2 {
				h.assert("same-sha-retry", "c-red", nil, s.Pushes[1].Reason == mergebot.PushRetry && len(s.Pushes[1].Retry) == 1 && s.Pushes[1].Retry[0].Key == runtimeInputKey, s.Pushes)
			}
			if c.scenario.NoRetrySetting {
				read := false
				for _, r := range h.recorder.all() {
					read = read || strings.HasPrefix(r.URL, runtimeRepoPath+"/actions/artifacts?")
				}
				h.assert("record-off-reads-nothing", "c-red", nil, !read, read)
			}
			if c.scenario.ReRun {
				h.assert("immutable-attempt-one", "c-red", nil, s.FirstFailure.Attempt == 1 && s.FirstFailure.StartedAt.Equal(h.day.Add(2*time.Hour)), s.FirstFailure)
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
	h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "tell", Failure: "one"}, false)
	s := h.awaitStaging("leaving staging to end", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
	// The issue read shows the real comment link; following it reads the full body
	// rather than the issue's deliberately abbreviated event preview.
	issue := h.cli("read", "--issue", "ACME-1")
	link := regexp.MustCompile(`dispatch://ACME-1/comment/[0-9a-f-]+`).FindString(issue)
	h.assert("comment-is-on-the-issue", "c-tell", []string{"missing-comment"}, link != "", issue)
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
func TestMergeBotStagingRuntimeRecoveryOnTheNextPoll(t *testing.T) {
	// Not parallel: next-poll-recovery holds the bot's next push within 15 s of the cancelled push's
	// send, a wall-clock bound on the product's own timestamps that the parallel tests' load could make
	// a correct bot miss.
	if *mergeBotRuntimeControl != "" && !runtimeNextPollControl(t) {
		t.Skipf("control %s plants no fault in the cases this test runs (%v)", *mergeBotRuntimeControl, runtimeNextPollCases)
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Skip(storetest.DatabaseURLEnv + " must be set for whole-process staging proof")
	}
	for _, name := range runtimeNextPollCases {
		if runtimeSelect(t, "recovery", name) {
			t.Run(name, func(t *testing.T) { runtimeRecoveryCase(t, name) })
		}
	}
}

func runtimeRecovery(t *testing.T) {
	for _, name := range []string{"scratch", "merge-group-ci"} {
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
	if name == "merge-group-ci" {
		runtimeRecoveryGroupCI(t)
		return
	}
	h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: name, Cancel: name == "cancel", FailFast: name == "fail-fast", Scratch: name == "scratch", ReRun: name == "fail-fast"}, true)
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
	h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "refs"}, false)
	s := h.awaitStaging("two-level ref's run to be admitted", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
	rule := regexp.MustCompile(`^automation/merge-bot/[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)
	for _, p := range s.Pushes {
		h.assert("two-level-ref-admitted", "c-recovery", nil, rule.MatchString(p.Ref) && p.Run > 0, p)
	}
}

func runtimeInactive(t *testing.T) {
	for _, mode := range []string{"off", "print"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			// The fast build: its staging claim, aged one second at start, comes due within a
			// two-second staging interval, so a bot that would stage gets its chance before the
			// writes are counted below (control inactive-print-stager).
			h := startMergeBotRuntime(t, mode, runtimeScenario{Name: "inactive-" + mode, Failure: "one"}, true)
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
			if *mergeBotRuntimeControl == "inactive-journalled-enqueue" {
				var entries int
				if err := h.database.Pool.QueryRow(t.Context(), `select count(*) from runtime_queue_journal`).Scan(&entries); err != nil {
					t.Fatal(err)
				}
				h.assert("planted-enqueue-is-journalled", "c-staging-runtime", nil, entries == 1, entries)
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
				if newCheck || strings.Contains(r.Body, "enqueuePullRequest") || strings.Contains(r.Body, "dequeuePullRequest") {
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

func runtimeTree(t *testing.T) {
	// different: the final merge group's CI starts by the tree check's push of the group's head to its
	// own branch, where ci.yaml's push trigger runs it; the bot starts and cancels no run.
	for _, name := range []string{"same", "different", "earlier", "restart", "duplicates", "two-candidates"} {
		if !runtimeSelect(t, "tree", name) {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			initial, mode := 0, "land"
			if name == "two-candidates" {
				// One staging is in flight in land mode, so the older exact candidate is a
				// passed stage-mode staging; the process then restarts in land mode.
				initial, mode = 2, "stage"
			}
			different := name == "different"
			h := startMergeBotRuntime(t, mode, runtimeScenario{Name: name, HoldCI: different || name == "duplicates", Members: initial}, true)
			var s mergebot.Staging
			if name == "two-candidates" {
				h.awaitStaging("the two-member stage staging to end", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
				if err := h.process.Cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
					t.Fatalf("kill dispatch to switch to land: %v", err)
				}
				<-h.process.Exited
				h.mu.Lock()
				h.mode, h.visible = "land", 3
				h.mu.Unlock()
				h.startServer()
				p := h.pulls[2]
				h.publishPull(p)
				h.publish("pull_request_review", map[string]any{
					"action": "submitted", "repository": map[string]any{"full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}},
					"review":       map[string]any{"id": 703, "state": "approved", "submitted_at": h.day.Add(-time.Hour), "commit_id": p.Head, "user": map[string]any{"login": "alice"}},
					"pull_request": map[string]any{"number": p.Number, "state": "open", "head": map[string]any{"sha": p.Head, "ref": "feature-3"}, "base": map[string]any{"ref": "main"}},
				})
				s = h.awaitStaging("the larger tested staging", func(s mergebot.Staging) bool { return len(s.Members) == 3 && s.Verdict == mergebot.StagingPassed })
			} else {
				s = h.awaitStaging("tested staging", func(s mergebot.Staging) bool { return s.Verdict == mergebot.StagingPassed })
			}
			h.awaitLanded(s)
			groups := h.makeMergeGroups(different || name == "restart" || name == "duplicates")
			h.assert("tree-fixture-is-tested", "c-tree", nil, s.Verdict == mergebot.StagingPassed, s.Verdict)
			if name == "restart" {
				h.mu.Lock()
				h.accepted = make(chan struct{})
				h.release = make(chan struct{})
				h.mu.Unlock()
				t.Cleanup(func() {
					select {
					case <-h.release:
					default:
						close(h.release)
					}
				})
			}
			h.publishMergeGroups(groups)
			if name == "two-candidates" {
				st := mergebotstore.New(h.database.Pool)
				var snapshot mergebot.QueueRead
				testwait.Until(t, "the merge group's membership snapshot", func() (bool, bool) {
					read, found, err := st.QueueReadHolding(t.Context(), runtimeRepo, groups[1].Group)
					if err != nil {
						t.Fatal(err)
					}
					snapshot = read
					return found, found
				})
				exact, prefix, hasExact, hasPrefix, err := st.PassedStagingFor(t.Context(), runtimeRepo, s.Members[:2], snapshot.ReadAt)
				if err != nil {
					t.Fatal(err)
				}
				groupTree := h.origin.Git(t, h.bare, "rev-parse", groups[1].Group+"^{tree}")
				h.assert("exact-and-prefix-candidates-are-both-visible", "c-tree", []string{"exact-hides-prefix"}, hasExact && hasPrefix && exact.ID != prefix.ID && prefix.ID == s.ID && exact.Tree != groupTree, []mergebot.Staging{exact, prefix})
			}
			if name == "restart" {
				// The worker proxy closes accepted when the bot's push of the merge group's head reaches
				// it, an event the case waits for, bounded only by the test binary's deadline.
				testwait.Until(t, "the bot's push of the merge group's head to reach the staging worker", func() (withOutput[bool], bool) {
					select {
					case <-h.accepted:
						return readWith(true, h.process.Output), true
					default:
						return readWith(false, h.process.Output), false
					}
				})
				if err := h.process.Cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
					t.Fatalf("kill dispatch for restart: %v", err)
				}
				<-h.process.Exited
				close(h.release)
				h.startServer()
			}
			last := groups[len(groups)-1]
			target := last.Group
			if name == "earlier" {
				target = groups[0].Group
			}
			if name == "two-candidates" {
				target = groups[1].Group
			}
			if different || name == "duplicates" {
				first := h.awaitCheck(target, func(c runtimeCheck) bool {
					return c.Name == "merge-bot" && (c.Status == "in_progress" || c.Status == "completed")
				})
				h.assert("different-tree-starts-pending", "c-tree", []string{"different-tree"}, first.Status == "in_progress" && first.Conclusion == "", first)
				testwait.Until(t, "the pending check's push run", func() (int, bool) {
					h.mu.Lock()
					defer h.mu.Unlock()
					return h.treePushes, h.treePushes > 0
				})
				if name == "duplicates" {
					h.mu.Lock()
					duplicate := first
					h.nextCheck++
					duplicate.ID = h.nextCheck
					h.checks = append(h.checks, duplicate)
					// A later-listed copy of the check's own push run, on its branch: the bot keeps
					// the lowest run it bound and cancels nothing.
					extra := h.runs[h.treeRun]
					extra.ID = h.treeRun + 1000
					h.runs[extra.ID] = extra
					h.mu.Unlock()
					testwait.Until(t, "the check's own push run to be bound", func() (int64, bool) {
						var bound int64
						err := h.database.Pool.QueryRow(t.Context(), `select coalesce(ci_run,0) from merge_bot_tree_checks where repo=$1 and kind='merge_group' and head_sha=$2`, runtimeRepo, target).Scan(&bound)
						return bound, err == nil && bound != 0
					})
				}
				h.mu.Lock()
				pending := slices.Clone(h.checks)
				sends := h.treePushes
				h.ciComplete = true
				for id, r := range h.runs {
					if r.Tree {
						r.Status, r.Conclusion = "completed", "success"
						h.runs[id] = r
					}
				}
				h.mu.Unlock()
				allPending, pendingCount := true, 0
				for _, c := range pending {
					if c.Head == target && c.Name == "merge-bot" {
						pendingCount++
						allPending = allPending && c.Status == "in_progress" && c.Conclusion == ""
					}
				}
				h.assert("different-tree-is-pending-until-ci", "c-tree", []string{"different-tree"}, sends == 1 && pendingCount > 0 && allPending, pending)
			}
			check := h.awaitCheck(target, func(c runtimeCheck) bool { return c.Name == "merge-bot" && c.Status == "completed" })
			want := "success"
			if name == "earlier" || name == "two-candidates" {
				want = "failure"
			}
			h.assert("merge-group-conclusion", "c-tree", runtimeCaseControls("tree", name), check.Conclusion == want, check)
			h.mu.Lock()
			sends := h.treePushes
			h.mu.Unlock()
			wantSends := 0
			if different || name == "restart" || name == "duplicates" {
				wantSends = 1
			}
			h.assert("exact-ci-push-count", "c-tree", runtimeCaseControls("tree", name), sends == wantSends, sends)
			if different {
				var staging string
				var stagingPushes int
				if err := h.database.Pool.QueryRow(t.Context(), `select c.staging::text,
					(select coalesce(max(p.n),0) from merge_bot_staging_pushes p where p.repo=c.repo and p.staging=c.staging)
					from merge_bot_tree_checks c where c.repo=$1 and c.kind='merge_group' and c.head_sha=$2`, runtimeRepo, target).Scan(&staging, &stagingPushes); err != nil {
					t.Fatal(err)
				}
				// The merge group's head itself, pushed through the staging worker to its tested group's
				// next staging ref, where ci.yaml's push trigger starts its run.
				ref := fmt.Sprintf("automation/merge-bot/%s/%d", staging, stagingPushes+1)
				pushed := false
				for _, r := range h.workerRecorder.all() {
					var body struct {
						Base      string            `json:"base"`
						Members   []json.RawMessage `json:"members"`
						Push      bool              `json:"push"`
						Ref       string            `json:"ref"`
						ExpectSHA string            `json:"expect_sha"`
					}
					pushed = pushed || r.Method == http.MethodPost && strings.HasPrefix(r.URL, "/v1/staging") && r.Status == http.StatusOK &&
						json.Unmarshal([]byte(r.Body), &body) == nil && body.Push && len(body.Members) == 0 && body.Base == target && body.ExpectSHA == target && body.Ref == ref
				}
				h.assert("tree-ci-pushes-the-group-head", "c-tree", nil, pushed, h.workerRecorder.all())
				oracle := h.origin.Clone(t)
				h.origin.Git(t, oracle, "checkout", "--quiet", "--detach", target)
				entries := exec.CommandContext(t.Context(), "bash", filepath.Join(h.root, ".github/scripts/merge-group-entries.sh"), "--staging")
				entries.Dir = oracle
				entries.Env = append(h.origin.Environment(),
					"GITHUB_WORKSPACE="+oracle,
					"GITHUB_EVENT_NAME=push",
					"GITHUB_REF=refs/heads/"+ref,
					"GITHUB_SHA="+target,
				)
				var found, diagnostics bytes.Buffer
				entries.Stdout, entries.Stderr = &found, &diagnostics
				err := entries.Run()
				wantEntries := make([]string, 0, len(groups))
				for _, g := range groups {
					wantEntries = append(wantEntries, fmt.Sprintf("%s %d", g.Group, g.Number))
				}
				h.assert("tree-push-checks-every-group-entry", "c-tree", nil,
					err == nil && strings.TrimSpace(found.String()) == strings.Join(wantEntries, "\n"),
					map[string]any{"stdout": found.String(), "stderr": diagnostics.String(), "error": fmt.Sprint(err)})
			}
			headReads, badHeads := 0, []string{}
			for _, r := range h.recorder.all() {
				if strings.Contains(r.URL, "/pulls/") {
					headReads++
				}
				if strings.Contains(r.URL, "/pulls/0") {
					badHeads = append(badHeads, r.URL)
				}
			}
			h.assert("head-intent-names-a-real-member", "c-tree", nil, headReads >= len(h.pulls) && len(badHeads) == 0, map[string]any{"reads": headReads, "bad": badHeads})
			if name == "duplicates" {
				h.mu.Lock()
				late := check
				h.nextCheck++
				late.ID, late.Status, late.Conclusion = h.nextCheck, "in_progress", ""
				h.checks = append(h.checks, late)
				earlier := h.runs[h.treeRun]
				earlier.ID, earlier.Status, earlier.Conclusion = 799, "in_progress", ""
				h.runs[799] = earlier
				h.mu.Unlock()
				h.awaitCheck(late.Head, func(c runtimeCheck) bool {
					return c.ID == late.ID && c.Status == "completed" && c.Conclusion == "success"
				})
				var canonical int64
				if err := h.database.Pool.QueryRow(t.Context(), `select ci_run from merge_bot_tree_checks where repo=$1 and kind='merge_group' and head_sha=$2`, runtimeRepo, target).Scan(&canonical); err != nil {
					t.Fatal(err)
				}
				h.mu.Lock()
				treeRun := h.treeRun
				h.mu.Unlock()
				h.assert("canonical-run-never-changes", "c-tree", nil, canonical == treeRun, map[string]int64{"canonical": canonical, "tree_run": treeRun})
				h.mu.Lock()
				same := true
				for _, c := range h.checks {
					if c.ExternalID == check.ExternalID {
						same = same && c.Status == "completed" && c.Conclusion == "success"
					}
				}
				h.mu.Unlock()
				h.assert("all-duplicate-checks-converge", "c-tree", nil, same, check.ExternalID)
			}
		})
	}
}
func (h *mergeBotRuntime) makeMergeGroups(different bool) []runtimeQueueEntry {
	oracle := h.origin.Clone(h.t)
	h.origin.Git(h.t, oracle, "checkout", "--quiet", "--detach", h.base)
	parent := h.base
	groups := []runtimeQueueEntry{}
	for i, p := range h.pulls {
		h.origin.Git(h.t, oracle, "checkout", p.Head, "--", p.Files[0])
		h.origin.Git(h.t, oracle, "add", "-A")
		if h.scenario.Name == "two-candidates" {
			switch i {
			case 1:
				runtimeWrite(h.t, filepath.Join(oracle, "prefix-only.txt"), []byte("different earlier tree\n"))
				h.origin.Git(h.t, oracle, "add", "prefix-only.txt")
			case 2:
				h.origin.Git(h.t, oracle, "rm", "--quiet", "--force", "prefix-only.txt")
			}
		}
		if different && i == len(h.pulls)-1 {
			runtimeWrite(h.t, filepath.Join(oracle, "extra.txt"), []byte("one-file difference\n"))
			h.origin.Git(h.t, oracle, "add", "extra.txt")
		}
		tree := h.origin.Git(h.t, oracle, "write-tree")
		command := exec.Command("git", "-c", "user.name=Runtime", "-c", "user.email=runtime@example.com", "commit-tree", tree, "-p", parent, "-m", fmt.Sprintf("merge group %d (#%d)", p.Number, p.Number))
		command.Dir = oracle
		command.Env = h.origin.Environment()
		out, err := command.Output()
		if err != nil {
			h.t.Fatal(err)
		}
		sha := strings.TrimSpace(string(out))
		h.origin.Push(h.t, oracle, sha)
		groups = append(groups, runtimeQueueEntry{Number: p.Number, Head: p.Head, Group: sha})
		parent = sha
	}
	return groups
}
func (h *mergeBotRuntime) awaitCheck(head string, ready func(runtimeCheck) bool) runtimeCheck {
	var got runtimeCheck
	testwait.Until(h.t, "merge-bot check on "+head, func() (withOutput[string], bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, c := range h.checks {
			if c.Head == head && c.Name == "merge-bot" {
				got = c
				if ready(c) {
					return readWith(fmt.Sprintf("%+v", c), h.process.Output), true
				}
			}
		}
		return readWith(fmt.Sprintf("checks %+v", h.checks), h.process.Output), false
	})
	return got
}

func (h *mergeBotRuntime) publishMergeGroups(groups []runtimeQueueEntry) {
	h.mu.Lock()
	// GitHub builds merge groups on the entries already queued: each keeps its identity.
	for i, g := range groups {
		if index := slices.IndexFunc(h.queue, func(e runtimeQueueEntry) bool { return e.Number == g.Number }); index >= 0 {
			groups[i].ID, groups[i].EnqueuedAt, groups[i].ByApp = h.queue[index].ID, h.queue[index].EnqueuedAt, h.queue[index].ByApp
		} else {
			entry := newRuntimeQueueEntry(g.Number, g.Head, false)
			groups[i].ID, groups[i].EnqueuedAt = entry.ID, entry.EnqueuedAt
		}
	}
	h.queue = groups
	h.mu.Unlock()
	for _, p := range h.pulls {
		h.publishPullAction(p, "enqueued")
	}
	for i, g := range groups {
		parent := h.base
		if i > 0 {
			parent = groups[i-1].Group
		}
		h.publish("merge_group", map[string]any{
			"action":      "checks_requested",
			"repository":  map[string]any{"full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}},
			"merge_group": map[string]any{"head_sha": g.Group, "head_ref": fmt.Sprintf("refs/heads/gh-readonly-queue/main/pr-%d-%s", g.Number, parent), "base_sha": parent, "base_ref": "refs/heads/main"},
		})
	}
}

func runtimeRecoveryGroupCI(t *testing.T) {
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "merge-group-ci", Cancel: true}, true)
	s := h.awaitStaging("a pushed staging that can recover", func(s mergebot.Staging) bool { return len(s.Pushes) > 0 && !s.Pushes[0].SentAt.IsZero() })
	groups := h.makeMergeGroups(true)
	// In land mode the bot removes at once a queue entry its journal did not write, so the entries
	// these merge groups hold stand for ones the bot entered: each is its confirmed enqueue.
	for _, g := range groups {
		if _, err := h.database.Pool.Exec(t.Context(), `insert into merge_bot_queue_actions(repo,staging,number,head,action,confirmed_at) values($1,$2,$3,$4,'enqueue',now())`,
			runtimeRepo, s.ID, g.Number, g.Head); err != nil {
			t.Fatal(err)
		}
	}
	h.publishMergeGroups(groups)
	last := groups[len(groups)-1]
	// The merge group's CI run is an event the case waits for, bounded only by the test binary's
	// deadline: under recovery-stops-ci it never comes, and the wait fails there naming this assertion.
	started := testwait.Until(t, "assertion recovery-leaves-merge-group-ci-starts-alone (c-recovery): the merge group's CI run to start", func() (withOutput[bool], bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, run := range h.runs {
			if run.Tree && run.SHA == last.Group {
				return readWith(true, h.process.Output), true
			}
		}
		return readWith(false, h.process.Output), false
	})
	h.assert("recovery-leaves-merge-group-ci-starts-alone", "c-recovery", []string{"recovery-stops-ci"}, started.read, h.recorder.all())
	check := h.awaitCheck(last.Group, func(c runtimeCheck) bool { return c.Name == "merge-bot" && c.Status == "completed" })
	h.assert("merge-group-ci-still-completes", "c-recovery", nil, check.Conclusion == "success", check)
}
