//go:build testhooks

package main

import (
	"bytes"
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
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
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
const runtimeResultsCI = "packages/envoy/internal/dispatch/api/core/results_ci.go"
const runtimeCISelection = "packages/envoy/internal/dispatch/cievents/selection.go"

var runtimeHoldsIgnoredInSelection = []runtimeMutation{{runtimeBot + "staging_selection.go", "eligible, blocked := splitByStagingHolds(kept, group.BaseSHA, holds, true)", "eligible, blocked := splitByStagingHolds(kept, group.BaseSHA, nil, true)"}}

var runtimeControls = map[string]runtimeControl{
	"skip-member":               {"group", "three-members", "worker", []runtimeMutation{{runtimeWorker, "for _, member := range req.Members {\n\t\tvar options []string", "for index, member := range req.Members {\n\t\tif index == 1 { continue }\n\t\tvar options []string"}}},
	"swap-members":              {"group", "three-members", "worker", []runtimeMutation{{runtimeWorker, "tip := req.Base", "req.Members[0], req.Members[1] = req.Members[1], req.Members[0]\n\ttip := req.Base"}}},
	"stack-unlinked":            {"group", "stacked-pair", "server", []runtimeMutation{{runtimeBot + "group.go", "m.Lower = run[len(run)-2]", "m.Lower = 0"}}},
	"always-split":              {"red", "one", "server", []runtimeMutation{{runtimeBot + "cause.go", "if len(leave) > 0 {", "if len(leave) > 0 { return CauseSplits, nil }; if len(leave) > 0 {"}}},
	"never-split":               {"red", "two", "server", []runtimeMutation{{runtimeBot + "cause.go", "if several || !c.Complete {", "if several { return CauseLands, nil }; if several || !c.Complete {"}}},
	"hold-unrelated":            {"red", "unrelated", "server", []runtimeMutation{{runtimeBot + "cause.go", "return CauseLands, nil", "return CauseSplits, nil"}}},
	"hold-ignored":              {"staging", "held-unit", "server", runtimeHoldsIgnoredInSelection},
	"hold-ignored-everywhere":   {"staging", "held-unit", "server", slices.Concat(runtimeHoldsIgnoredInSelection, []runtimeMutation{{runtimeBot + "mergebotstore/staging.go", "if len(mergebot.EligibleAfterStagingHolds(staging.Members, staging.BaseSHA, holds)) != len(staging.Members) {", "if false && len(mergebot.EligibleAfterStagingHolds(staging.Members, staging.BaseSHA, holds)) != len(staging.Members) {"}})},
	"stale-metadata":            {"red", "stale", "server", []runtimeMutation{{runtimeBot + "cause.go", "if member.Truncated {", "if false && member.Truncated {"}}},
	"missing-metadata":          {"red", "missing", "server", []runtimeMutation{{runtimeBot + "cause.go", "if c.Unknown != \"\" {", "if false && c.Unknown != \"\" {"}, {runtimeBot + "cause_projection.go", "if cause.Unknown != \"\" {", "if false && cause.Unknown != \"\" {"}}},
	"incomplete-work":           {"red", "incomplete", "server", []runtimeMutation{{runtimeBot + "cause.go", "if several || !c.Complete {", "if several {"}}},
	"skip-merge":                {"land", "land", "server", []runtimeMutation{{runtimeBot + "landing.go", "commit, err := l.writes.SquashMerge(", "if len(unit) > 0 {\n\t\treturn false, \"\", nil\n\t}\n\tcommit, err := l.writes.SquashMerge("}}},
	"gate-admits-closed":        {"land", "gate-block", "server", []runtimeMutation{{runtimeBot + "staging_readiness.go", "return published && openPresent && open != nil && *open", "return published && openPresent && open != nil && *open || true"}}},
	"missing-comment":           {"tell", "", "server", []runtimeMutation{{runtimeBot + "staging.go", "if b.Teller != nil {", "if false && b.Teller != nil {"}}},
	"missing-run":               {"tell", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/api/delivery/merge_bot_tell.go", "Run: https://github.com/%s/actions/runs/%d\\nFailed test:\\n", "Evidence: %s %d\\nFailed test:\\n"}}},
	"missing-test":              {"tell", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/api/delivery/merge_bot_tell.go", "evidence := left.Test", "evidence := \"\""}}},
	"fourth-retry":              {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "CancelLimit               = 3", "CancelLimit               = 4"}}},
	"missing-cause":             {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "stagingLefts(s, numbers, LeftCancelledThrice, push.Run, strings.Join(works, \", \"), named)", "stagingLefts(s, numbers, LeftCancelledThrice, push.Run, \"\", named)"}}},
	"reset-attempt":             {"recovery", "fail-fast", "server", []runtimeMutation{{runtimeBot + "staging.go", "if noResultRuns(s, push.N) >= CancelLimit {", "if noResultRuns(s, 0) >= CancelLimit {"}}},
	"admit-scratch":             {"recovery", "scratch", "server", []runtimeMutation{{runtimeBot + "staging.go", "if run.Branch == push.Ref && (push.Run == 0", "if run.Branch != \"\" && (push.Run == 0"}}},
	"drop-member":               {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "req.Push = true\n\t\treq.Ref = push.Ref", "if push.N > 1 { req.Members = req.Members[:len(req.Members)-1] }\n\t\treq.Push = true\n\t\treq.Ref = push.Ref"}}},
	"late-recovery":             {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "return b.intendStagingPush(ctx, s, push.N, push.Run, reason)", "if push.N == 1 {\n\t\tselect {\n\t\tcase <-time.After(2 * b.intervals().StagingRunGrace):\n\t\tcase <-ctx.Done():\n\t\t\treturn false, ctx.Err()\n\t\t}\n\t}\n\treturn b.intendStagingPush(ctx, s, push.N, push.Run, reason)"}}},
	"cancel-is-pass":            {"recovery", "cancel", "server", []runtimeMutation{{runtimeBot + "staging.go", "return b.cancelStaging(ctx, s, push, recovery.Works, nil, PushOutsideCancel)", "return b.Stagings.EndStaging(ctx, s.Repo, s.ID, push.N, push.Run, StagingPassed, nil, nil, b.Modes[s.Repo])"}}},
	"inactive-journalled-merge": runtimeInactiveFault("merge", true),
	"inactive-merge":            runtimeInactiveFault("merge", false),
	"inactive-stack-merge":      runtimeInactiveFault("stack-merge", false),
	"inactive-check":            runtimeInactiveFault("check", false),
	"inactive-push":             runtimeInactiveFault("push", false),
	"inactive-held-step":        {"inactive", "", "server", []runtimeMutation{{runtimeBot + "bot.go", "inserted, err := b.Store.RecordGroup(ctx, group)", "inserted, err := b.Store.RecordGroup(ctx, group)\n\tif err == nil && inserted && len(group.Members) == 3 { slog.Info(\"runtime held after group record\"); <-ctx.Done() }"}}},
	"inactive-late-completion":  {"inactive", "", "server", []runtimeMutation{{runtimeBot + "bot.go", "inserted, err := b.Store.RecordGroup(ctx, group)", "inserted, err := b.Store.RecordGroup(ctx, group)\n\tif err == nil && inserted && len(group.Members) == 3 { time.Sleep(3 * time.Second); slog.Info(\"runtime inactive bot step completed\"); <-ctx.Done() }"}}},
	"wrong-staging-run-verdict": {"push-ci", "failure", "server", []runtimeMutation{{runtimeBot + "staging.go", "return b.endStaging(ctx, s, push.N, push.Run, StagingSplits, nil, halves)", "return b.endStaging(ctx, s, push.N, push.Run, StagingPassed, nil, halves)"}}},
	"inactive-print-stager": {"inactive", "", "server", []runtimeMutation{
		{runtimeBot + "bot.go", "if (mode == ModeStage || finishesLanding(mode)) && b.Stagings != nil {\n\t\t\tclaimed, err := b.Stagings.ClaimStagingStep(", "if (mode == ModeStage || finishesLanding(mode) || mode == ModePrint) && b.Stagings != nil {\n\t\t\tclaimed, err := b.Stagings.ClaimStagingStep("},
		{runtimeBot + "staging.go", "if mode := b.Modes.Of(repo); mode != ModeStage && !finishesLanding(mode) {", "if mode := b.Modes.Of(repo); mode != ModeStage && !finishesLanding(mode) && mode != ModePrint {"},
		{"packages/envoy/cmd/dispatch/merge_bot_broker.go", "\tcase mergebot.ModeStage:\n\t\treturn mergeBotStageProfiles", "\tcase mergebot.ModeStage, mergebot.ModePrint:\n\t\treturn mergeBotStageProfiles"},
	}},
	"wrong-staging-ref": {"refs", "", "server", []runtimeMutation{{runtimeBot + "staging.go", `conflicts.StagingRef(conflicts.GitHubStagingRefs, s.ID.String(), after+1)`, `conflicts.StagingRef(conflicts.GitHubStagingRefs, s.ID.String(), after+2)`}}},
	"results-any-app": {"results", "records", "server", []runtimeMutation{{runtimeResultsCI, "if name, ok := wanted[run.Name]; ok {",
		"if name, ok := wanted[run.Name]; ok {\n\t\t\tapps := map[string]int64{}\n\t\t\tmaps.Copy(apps, ciMap.Apps)\n\t\t\tapps[name] = run.AppID\n\t\t\tciMap.Apps = apps"}}},
	"results-no-map": {"results", "records", "server", []runtimeMutation{{runtimeResultsCI, "CiSelectRecorded(recorded, ciMaps[refs.RepoKey(head.Repo)], asked",
		"CiSelectRecorded(recorded, cichecks.Map{AppID: ciMaps[refs.RepoKey(head.Repo)].AppID}, asked"}}},
	"results-gap-read-failed-at-head": {"results", "records", "server", []runtimeMutation{{runtimeResultsCI,
		"at.undecided = ciCaseRecordUndecided\n\t\tif note := CiRecordNote(", "at.undecided = CiCaseReadFailed\n\t\tif note := CiRecordNote("}}},
	"results-record-twice": {"results", "records", "server", []runtimeMutation{{runtimeResultsCI, "reads, recordErr = ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)",
		"_, _ = ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)\n\t\t\treads, recordErr = ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)"}}},
	"results-lists-github": {"results", "records", "server", []runtimeMutation{{runtimeResultsCI, "gate.noteRecords(owner, repo, numbers, head.HeadSHA)",
		"gate.noteRecords(owner, repo, numbers, head.HeadSHA)\n\t\t\tif token, tokenErr := s.Deps.GitHub.RepositoryToken(ctx, owner, repo); tokenErr == nil {\n\t\t\t\t_, _ = s.Deps.GitHub.CommitCheckRuns(ctx, token, owner, repo, head.HeadSHA, 1, nil)\n\t\t\t}"}}},
	"results-no-undecided-line": {"results", "records", "server", []runtimeMutation{{runtimeResultsCI,
		"logCannotDecide := func(head delivery.NewestHead, name string, fallback bool, selected cichecks.Answer, pulls []int, gap string) {",
		"logCannotDecide := func(head delivery.NewestHead, name string, fallback bool, selected cichecks.Answer, pulls []int, gap string) {\n\t\treturn"}}},
	"results-listing-uncounted": {"results", "", "server", []runtimeMutation{{runtimeResultsCI, "reads, recordErr = ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)",
		"_, _ = ReadCIRecords(context.Background(), s.Deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)\n\t\t\treads, recordErr = ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)"}}},
	"results-no-attempts-line": {"results", "records", "server", []runtimeMutation{{runtimeResultsCI,
		"case answer.Case == cichecks.CaseAmbiguous && answer.AttemptsUnrecorded:\n\t\treturn \"earlier attempts not recorded\", true",
		"case false && answer.Case == cichecks.CaseAmbiguous && answer.AttemptsUnrecorded:\n\t\treturn \"earlier attempts not recorded\", true"}}},
	"results-any-app-event": {"results", "event", "server", []runtimeMutation{{runtimeResultsCI,
		"at.answers, at.read.byID = CiSelect(recorded, s.Deps.DispatchChecks, ciMaps[refs.RepoKey(head.Repo)], asked, ciOpenCurrent(head, attributed), head)",
		"ciMap := ciMaps[refs.RepoKey(head.Repo)]\n\t\tapps := map[string]int64{}\n\t\tmaps.Copy(apps, ciMap.Apps)\n\t\tfor _, run := range recorded.Runs {\n\t\t\tapps[run.Name] = run.AppID\n\t\t}\n\t\tciMap.Apps = apps\n\t\tat.answers, at.read.byID = CiSelect(recorded, s.Deps.DispatchChecks, ciMap, asked, ciOpenCurrent(head, attributed), head)"}}},
	"results-no-map-event": {"results", "event", "server", []runtimeMutation{{runtimeResultsCI, "CiSelect(recorded, s.Deps.DispatchChecks, ciMaps[refs.RepoKey(head.Repo)], asked",
		"CiSelect(recorded, s.Deps.DispatchChecks, cichecks.Map{AppID: ciMaps[refs.RepoKey(head.Repo)].AppID}, asked"}}},
	"results-gap-read-failed": {"results", "event", "server", []runtimeMutation{{runtimeResultsCI,
		"at.undecided = ciCaseRecordUndecided\n\t\t\ts.logEventRecordCannotDecide(issueKey, head, at.answers)",
		"at.undecided = ciCaseRecordUndecided\n\t\t\tif issueKey == \"ACME-2\" {\n\t\t\t\tat.undecided = CiCaseReadFailed\n\t\t\t}\n\t\t\ts.logEventRecordCannotDecide(issueKey, head, at.answers)"}}},
	"results-gap-read-failed-at-head-event": {"results", "event", "server", []runtimeMutation{{runtimeResultsCI,
		"at.undecided = ciCaseRecordUndecided\n\t\t\ts.logEventRecordCannotDecide(issueKey, head, at.answers)",
		"at.undecided = ciCaseRecordUndecided\n\t\t\tif issueKey == \"ACME-1\" {\n\t\t\t\tat.undecided = CiCaseReadFailed\n\t\t\t}\n\t\t\ts.logEventRecordCannotDecide(issueKey, head, at.answers)"}}},
	"results-lists-github-event":    runtimeListingControl("gate != nil"),
	"results-ordinary-lists-github": runtimeListingControl("gate == nil"),
	"results-no-undecided-line-event": {"results", "event", "server", []runtimeMutation{{runtimeResultsCI,
		"func (s *Server) logEventRecordCannotDecide(issueKey string, head delivery.NewestHead, answers map[string]cichecks.Answer) {",
		"func (s *Server) logEventRecordCannotDecide(issueKey string, head delivery.NewestHead, answers map[string]cichecks.Answer) {\n\treturn"}}},
	"results-no-row-absent": {"results", "event", "server", []runtimeMutation{{runtimeCISelection,
		`return "the record holds no row of the head, since no GitHub delivery, repair or backfill answer of its CI has reached Dispatch", true`,
		`return "", false`}}},
	"results-no-attempts-line-event": {"results", "event", "server", []runtimeMutation{{runtimeResultsCI,
		"case answer.Case == cichecks.CaseAmbiguous && answer.AttemptsUnrecorded:\n\t\treturn \"earlier attempts not recorded\", true",
		"case false && answer.Case == cichecks.CaseAmbiguous && answer.AttemptsUnrecorded:\n\t\treturn \"earlier attempts not recorded\", true"}}},
	"results-warm-record-no-digest": {"results", "warm-record", "server", []runtimeMutation{{runtimeBot + "bot_view.go",
		"facts.Records[pr.Number] = version", "_ = version"}}},
	"agent-pass-for-red-group": {"group-ci-and-results", "", "server", []runtimeMutation{
		{runtimeBot + "ready.go", "type IssueResults struct {", "type IssueResults struct {\n\tCurrentAgentPass bool"},
		{"packages/envoy/internal/dispatch/api/delivery/gate_results.go", "results, unread := gateResultsOf(atHead, applicable, known, ciOKAbsent, repo)", `results, unread := gateResultsOf(atHead, applicable, known, ciOKAbsent, repo)
	for _, check := range atHead {
		if check.BlockID != "` + runtimeGroupCheck + `" || check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
			continue
		}
		results.CurrentAgentPass = slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
			return result.Session != "" && result.CommitSHA == head && result.Verdict == "pass" && core.StandingCommit(result) == model.CommitAtBasis
		})
	}`},
		{runtimeBot + "staging.go", "cause := Cause{Complete: true}\n\tif state == RunRed {", `if state == RunRed && len(s.Members) == 1 {
		seen := b.latest[s.Repo]
		member := s.Members[0]
		for _, pr := range seen.snapshot.PullRequests {
			if pr.Number == member.Number && pr.Head == member.Head {
				results, err := b.readIssue(ctx, s.Repo, seen.snapshot.EventCIEvidence, pr, member.Head, s.BaseSHA)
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
	"green-group-for-agent-result": {"group-ci-and-results", "", "server", []runtimeMutation{
		{"packages/envoy/internal/dispatch/api/core/results_ci.go", `"github.com/sjawhar/envoy/internal/dispatch/delivery"`, `"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"`},
		{"packages/envoy/internal/dispatch/api/core/results_ci.go", "var proved []provedCI", `if gate == nil && reader.at != NoCommitNamed && len(checks) == 1 && checks[0].BlockID == "` + runtimeGroupCheck + `" && len(checks[0].Results) == 0 {
		staged, found, err := mergebotstore.New(s.Deps.Store.Pool).LastAuthoritativeStaging(ctx, "` + runtimeRepo + `")
		if err != nil {
			return nil, err
		}
		if found && staged.Verdict == mergebot.StagingPassed && len(staged.Members) == 1 &&
			len(staged.Pushes) == 1 && staged.Pushes[0].Run > 0 && staged.SHA != "" {
			member := staged.Members[0]
			if member.Rank.IssueKey == issueKey {
				jobs, err := mergebotgithub.New(s.Deps.GitHub).RunJobs(ctx, staged.Repo, staged.Pushes[0].Run)
				if err != nil {
					return nil, err
				}
				verdict := contracts.CIVerdictJob(
					slices.ContainsFunc(jobs, func(job mergebot.RunJob) bool { return job.Name == contracts.CIOKJob }),
					len(jobs) == 1 && jobs[0].Name == contracts.CIJob,
				)
				for _, job := range jobs {
					if verdict == "" || job.Name != verdict || job.HeadSHA != staged.SHA || job.CheckRunID <= 0 ||
						job.Status != CiRunCompleted || job.Conclusion != "success" {
						continue
					}
					check := &checks[0]
					head := delivery.NewestHead{Repo: staged.Repo, Number: member.Number, HeadSHA: reader.at}
					words, err := s.ReadLineWords(ctx, s.Deps.Store.Pool)
					if err != nil {
						return nil, err
					}
					ci, result := ciAnswerOf(*check, job.Name, head, &CiRun{id: job.CheckRunID, name: job.Name, status: job.Status,
						conclusion: job.Conclusion, completedAt: job.CompletedAt, app: ciApp{id: 15368, slug: "github-actions"}}, false, words)
					if result != nil {
						check.CI = ci
						check.Results = append(check.Results, *result)
						return map[string]map[ciHeadKey]*model.CheckCI{check.BlockID: {ciHeadKeyOf(head.Repo, head.HeadSHA): ci}}, nil
					}
				}
			}
		}
	}
	var proved []provedCI`},
	}},
	"unnamed-check-nowhere":  {"results-branches", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/checkapply/checkapply.go", "if !doc.named.Matches(repo, branch) {", "if false {"}}},
	"named-check-everywhere": {"results-branches", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/checkapply/checkapply.go", "if c.branches.Matches(repo, branch) {", "if true {"}}},
	"passing-pull-left-out": {"results-branches", "", "server", []runtimeMutation{{runtimeBot + "ready.go", "\tif s.DefaultBranch == \"\" {\n\t\treturn notRead(LeftOutFactDefaultBranch)\n\t}\n",
		"\tif s.DefaultBranch == \"\" {\n\t\treturn notRead(LeftOutFactDefaultBranch)\n\t}\n\tif pr.Number == 1 || pr.Number == 5 {\n\t\treturn notPassed(\"go-checks\", s.HeadCheckPriority.VerdictJob)\n\t}\n"}}},
	"first-group-results-failing":          runtimeGroupResultsFault("results", "records", false),
	"first-group-results-failing-event":    runtimeGroupResultsFault("results", "event", false),
	"first-group-results-failing-branches": runtimeGroupResultsFault("results-branches", "", false),
	"later-group-results-failing":          runtimeGroupResultsFault("results", "records", true),
	"later-group-results-failing-event":    runtimeGroupResultsFault("results", "event", true),
	"later-group-results-failing-branches": runtimeGroupResultsFault("results-branches", "", true),
}

var runtimeMergePath = regexp.MustCompile(`/pulls/[0-9]+/merge(-async)?$`)

func runtimeGroupResultsFault(subtest, scenario string, later bool) runtimeControl {
	failing := "!runtimeRowHeld"
	if later {
		failing = "runtimeRowHeld"
	}
	return runtimeControl{subtest, scenario, "server", []runtimeMutation{
		{runtimeBot + "mergebotstore/store.go", "func (s *Store) RecordGroup(", "var runtimeRowHeld bool\n\nfunc (s *Store) RecordGroup("},
		{runtimeBot + "mergebotstore/store.go", "\tvar latest int64\n\tif err := tx.QueryRow(ctx, `select judgement from merge_bot_judgements where repo = $1 for update`",
			"\tvar free int\n\tif err := tx.QueryRow(ctx, `select count(*) from (select from merge_bot_judgements where repo = $1 for update skip locked) as free`, g.Repo).Scan(&free); err != nil {\n\t\treturn false, err\n\t}\n\tif free == 0 {\n\t\truntimeRowHeld = true\n\t}\n\tif " + failing + " {\n\t\tfor _, m := range g.Members {\n\t\t\tg.LeftOut = append(g.LeftOut, mergebot.LeftOut{Number: m.Number, Head: m.Head, Reason: mergebot.LeftOutIssueResultsNotPassed})\n\t\t}\n\t\tg.Members = nil\n\t}\n\tvar latest int64\n\tif err := tx.QueryRow(ctx, `select judgement from merge_bot_judgements where repo = $1 for update`"},
	}}
}

func runtimeListingControl(condition string) runtimeControl {
	return runtimeControl{"results", "event", "server", []runtimeMutation{{runtimeResultsCI, "recorded := records[0]",
		"if owner, name, split := strings.Cut(head.Repo, \"/\"); split && " + condition + " {\n\t\t\tif token, tokenErr := s.Deps.GitHub.RepositoryToken(ctx, owner, name); tokenErr == nil {\n\t\t\t\t_, _ = s.Deps.GitHub.CommitCheckRuns(ctx, token, owner, name, head.HeadSHA, 1, nil)\n\t\t\t}\n\t\t}\n\t\trecorded := records[0]"}}}
}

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
	code += `request.Header.Set("Authorization", "Bearer "+token)` + "\n"
	code += `response, _ := http.DefaultClient.Do(request); if response != nil { response.Body.Close() }` + "\n"
	return runtimeControl{"inactive", "", "server", []runtimeMutation{
		{"packages/envoy/cmd/dispatch/merge_bot.go", `"log/slog"`, "\"log/slog\"\n\"net/http\"\n\"strings\""},
		{"packages/envoy/cmd/dispatch/merge_bot.go", "gate := apiMoveDelivery.NewGateReader(deps, worker)", code + "gate := apiMoveDelivery.NewGateReader(deps, worker)"},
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
		if os.Getenv("GITHUB_ACTIONS") == "true" {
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

func TestMergeBotOperatorStaging(t *testing.T) {
	t.Parallel()
	requireGroupProofDatabase(t)

	const workflow = "group-checks.yml"
	const aggregateJob = "Approve group"
	const testJob = "Check widgets"
	const soleJob = "Test group"
	const verdictStep = "Decide group result"
	const legStep = "Compare widget targets"
	const buildStep = "Exercise the group"
	const unchangedOOM = `{"vmstat":{"before":4,"after":4},"cgroup":{"before":1,"after":1},"control":"ran"}`

	aggregate := []runtimeStagingJob{{Name: aggregateJob, Step: verdictStep}, {Name: testJob, Step: legStep}}
	sole := []runtimeStagingJob{{Name: soleJob, Step: buildStep}}
	failedAggregate := slices.Clone(aggregate)
	failedAggregate[1].FailsFirstPush = true
	failedSole := slices.Clone(sole)
	failedSole[0].FailsFirstPush = true

	for _, tc := range []struct {
		name, setting, wrongValue string
		jobs                      []runtimeStagingJob
		oneJob, failed            bool
		want                      mergebot.StagingVerdict
		cause, label              string
	}{
		{name: "aggregate", jobs: aggregate, want: mergebot.StagingPassed},
		{name: "wrong_workflow", jobs: aggregate, setting: stagingWorkflow, wrongValue: "ci.yaml"},
		{name: "wrong_aggregate_job", jobs: aggregate, setting: stagingVerdict, wrongValue: "ci-ok"},
		{name: "sole_job", jobs: sole, oneJob: true, want: mergebot.StagingPassed},
		{name: "wrong_sole_job", jobs: sole, oneJob: true, setting: stagingSingle, wrongValue: "ci"},
		{name: "failed_targets_step", jobs: failedAggregate, failed: true, want: mergebot.StagingLeaves, cause: "leaves", label: "//pkg:x_test"},
		{name: "wrong_failed_targets_step", jobs: failedAggregate, failed: true, setting: stagingFailedTargetsStep, wrongValue: "Judge this leg", want: mergebot.StagingSplits, cause: "unknown"},
		{name: "build_step", jobs: failedSole, oneJob: true, failed: true, want: mergebot.StagingLeaves, cause: "splits", label: runtimeBEPFailedLabel},
		{name: "wrong_build_step", jobs: failedSole, oneJob: true, failed: true, setting: stagingBuildStep, wrongValue: "Build and test", want: mergebot.StagingUnknown, cause: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{
				stagingWorkflow: workflow, stagingVerdict: aggregateJob, stagingSingle: "",
				stagingExempt: "", stagingFailedTargetsStep: legStep, stagingBuildStep: buildStep, stagingMemoryCheckStep: "",
				stagingSetupSteps: "[]", stagingSingleSetupSteps: "[]",
			}
			pulls := 2
			if tc.oneJob {
				pulls = 1
				env[stagingVerdict], env[stagingSingle] = "", soleJob
			}
			if tc.setting != "" {
				env[tc.setting] = tc.wrongValue
			}
			scenario := runtimeScenario{
				Name: tc.name, Pulls: pulls, OneCIJob: tc.oneJob, StagingWorkflow: workflow, StagingJobs: tc.jobs, StagingEnv: env,
			}
			observedJob := tc.jobs[0]
			if tc.failed {
				scenario.Failure, scenario.BazelOOM = "one", unchangedOOM
				failed := slices.IndexFunc(tc.jobs, func(job runtimeStagingJob) bool { return job.FailsFirstPush })
				if failed < 0 {
					t.Fatal("failure case has no failing job in the fixture")
				}
				observedJob = tc.jobs[failed]
			}
			h := startMergeBotRuntime(t, mergebot.ModeStage, scenario)
			wrongWorkflow := tc.setting == stagingWorkflow
			s := h.awaitStaging("a staging decision or the completed attempt for the wrong job", func(s mergebot.Staging) bool {
				if !s.EndedAt.IsZero() || len(s.Pushes) > 1 {
					return true
				}
				return tc.want == "" && !wrongWorkflow && len(s.Pushes) == 1 &&
					s.Pushes[0].Run > 0 && !s.Pushes[0].CompletedAt.IsZero() && h.sawOperatorJob(s, observedJob)
			})
			if !wrongWorkflow && tc.want == "" && s.EndedAt.IsZero() && len(s.Pushes) == 1 {
				h.awaitStagingClaims(1)
				s = h.awaitStaging("the same staging after the decision step", func(next mergebot.Staging) bool { return next.ID == s.ID })
			}

			const check = "c-staging-runtime"
			h.assert("configured-operator-push", check, nil, s.SHA != "" && len(s.Members) == pulls && len(s.Pushes) > 0 &&
				s.Pushes[0].N == 1 && s.Pushes[0].Reason == mergebot.PushFirst && !s.Pushes[0].SentAt.IsZero(), s)
			p := s.Pushes[0]
			got := h.origin.Git(t, h.bare, "rev-parse", "refs/heads/"+p.Ref)
			h.assert("configured-operator-ref", check, nil, got == s.SHA, got)

			h.mu.Lock()
			var run runtimeRun
			for _, candidate := range h.runs {
				if candidate.Event == "push" && candidate.Branch == p.Ref && candidate.SHA == s.SHA {
					run = candidate
					break
				}
			}
			h.mu.Unlock()
			h.assert("configured-operator-run-exists", check, nil, run.ID > 0 && run.Attempt == 1 && run.Status == "completed", run)
			if wrongWorkflow {
				h.assert("wrong-workflow-cannot-bind-the-existing-run", check, nil, h.sawOperatorRun(s, env[stagingWorkflow], 0) &&
					p.Run == 0 && p.CompletedAt.IsZero() && s.Verdict == "" && s.EndedAt.IsZero() &&
					len(s.Pushes) == 2 && s.Pushes[1].Reason == mergebot.PushOutsideCancel && s.Cancels["start"] == 1, s)
				return
			}
			h.assert("configured-workflow-binds-its-completed-push", check, nil, h.sawOperatorRun(s, workflow, run.ID) &&
				p.Run == run.ID && !p.CompletedAt.IsZero() && h.sawOperatorJob(s, observedJob), s)
			h.assert("configured-job-and-step-determine-the-verdict", check, nil, len(s.Pushes) == 1 && !p.HasRetry &&
				s.Verdict == tc.want && s.EndedAt.IsZero() == (tc.want == ""), s)
			if tc.failed {
				h.checkOperatorRunCause(s, tc.cause, tc.label)
			}
		})
	}
}

func (h *mergeBotRuntime) checkOperatorRunCause(s mergebot.Staging, wantCause, wantLabel string) {
	h.t.Helper()
	causes, err := mergebotstore.New(h.database.Pool).RunCausesBetween(h.t.Context(), runtimeRepo, s.StartedAt, s.EndedAt.Add(time.Microsecond))
	if err != nil {
		h.t.Fatal(err)
	}
	run := s.Pushes[0].Run
	h.assert("operator-run-cause-uses-only-the-configured-step", "c-staging-runtime", nil, slices.ContainsFunc(causes, func(c mergebot.RunCause) bool {
		return c.Run == run && c.Attempt == 1 && c.GroupSHA == s.SHA && c.Verdict == wantCause &&
			slices.Equal(c.Tests, strings.Fields(wantLabel))
	}), causes)
	h.assert("operator-failure-artifact-was-listed", "c-staging-runtime", nil, slices.ContainsFunc(h.recorder.all(), func(call runtimeHTTP) bool {
		path, _, _ := strings.Cut(call.URL, "?")
		if path != fmt.Sprintf("%s/actions/runs/%d/artifacts", runtimeRepoPath, run) || call.Method != http.MethodGet || call.Status != http.StatusOK {
			return false
		}
		var listing struct {
			Artifacts []struct{ ID int64 } `json:"artifacts"`
		}
		return json.Unmarshal([]byte(call.Answer), &listing) == nil && len(listing.Artifacts) == 1 && listing.Artifacts[0].ID > 0
	}), causes)
}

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
			h.assert("push-ci-verdict", "c-staging-runtime", []string{"wrong-staging-run-verdict"}, s.Verdict == tc.verdict, s.Verdict)
			h.assert("pushed-staging-ref", "c-staging-runtime", nil, h.origin.Git(t, h.bare, "rev-parse", "refs/heads/"+s.Pushes[0].Ref) == s.SHA, s.Pushes)
			if s.Verdict == mergebot.StagingPassed {
				h.checkStaging(s)
			}
			h.mu.Lock()
			run, bound := h.runs[s.Pushes[0].Run]
			h.mu.Unlock()
			h.assert("bound-run-is-its-branchs-push-run", "c-staging-runtime", nil,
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
						foundJob = foundJob || job.Name == contracts.CIOKJob && job.Status == "completed" && job.Conclusion == tc.conclusion
					}
				}
			}
			h.assert("started-run-aggregate", "c-staging-runtime", nil, foundJob, tc.conclusion)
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

type runtimeLanded struct {
	Number       int
	Head, Commit string
	Journal      int64
}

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
		h.assert("held-unit-is-omitted", "c-staging-runtime", []string{"hold-ignored-everywhere"}, !heldAgain, rows)
		h.assert("other-ready-unit-proceeds", "c-staging-runtime", []string{"hold-ignored"}, otherProceeded, rows)
		mainAfter := h.origin.Git(t, h.bare, "rev-parse", "refs/heads/main")
		h.assert("held-unit-main-unchanged", "c-staging-runtime", nil, sameBase && mainBefore == mainAfter, map[string]any{"before": mainBefore, "after": mainAfter, "same_base": sameBase})
	})
}

func (h *mergeBotRuntime) checkStaging(s mergebot.Staging) {
	h.t.Helper()
	b, err := os.ReadFile(runtimeFixture(h.t, "packages/envoy/cmd/merge-bot-check/testdata/staging/synthetic-pass.json"))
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
	record["run"], record["jobs"] = h.runJSON(run, true), h.jobs(run, 1)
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
				h.assert("immutable-attempt-one", "c-red", nil, h.sawStagedJob(s, contracts.CIOKJob, "failure"), s.Pushes)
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
	commentLink := regexp.MustCompile(`dispatch://ACME-1/comment/[0-9a-f-]+`)
	var issue, link string
	assertComment := func() {
		h.assert("comment-is-on-the-issue", "c-tell", []string{"missing-comment"}, link != "", issue)
	}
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

var runtimeNextPollCases = []string{"cancel", "fail-fast"}

func runtimeNextPollControl(t *testing.T) bool {
	t.Helper()
	return *mergeBotRuntimeControl != "" && slices.ContainsFunc(runtimeNextPollCases, func(name string) bool { return runtimeSelect(t, "recovery", name) })
}

//nolint:paralleltest // next-poll-recovery holds the bot's next push within 15 s of the cancelled push's send, a wall-clock bound on the product's own timestamps that the parallel tests' load could make a correct bot miss.
func TestMergeBotStagingRuntimeRecoveryOnTheNextPoll(t *testing.T) {
	if *mergeBotRuntimeControl != "" && !runtimeNextPollControl(t) {
		t.Skipf("control %s plants no fault in the cases this test runs (%v)", *mergeBotRuntimeControl, runtimeNextPollCases)
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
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
	if len(s.Pushes) == 0 {
		t.Fatal("staging ended without a push")
	}
	for _, p := range s.Pushes {
		want := fmt.Sprintf("automation/merge-bot/%s/%d", s.ID, p.N)
		h.assert("two-level-ref-admitted", "c-recovery", []string{"wrong-staging-ref"}, p.Ref == want && p.Run > 0, p)
	}
}

func runtimeInactive(t *testing.T) {
	for _, mode := range []string{"off", "print"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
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
			testwait.Until(t, "the configured window to evaluate", func() (withOutput[string], bool) {
				pass := logLine("dispatch: merge window pass", "heads", "3")
				return readWith("no line of "+pass.String()+" yet", h.process.Output), h.process.loggedLine(pass)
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
				testwait.Until(t, "the step that recorded the group to complete", func() (withOutput[bool], bool) {
					done := inactiveStepDone(h.process.Output.String(), recorded)
					return readWith(done, h.process.Output), done
				})
				interval := mergebot.FastIntervals().Staging
				waitForSteps := 2 * interval
				recordedAt, counted := time.Now(), inactiveStepsAfter(h.process.Output.String(), recorded)
				testwait.Until(t, "two staging intervals of later bot steps", func() (withOutput[int], bool) {
					steps := inactiveStepsAfter(h.process.Output.String(), recorded)
					if time.Since(recordedAt) < waitForSteps {
						counted = steps
					}
					return readWith(steps, h.process.Output), time.Since(recordedAt) >= waitForSteps && steps > counted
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
