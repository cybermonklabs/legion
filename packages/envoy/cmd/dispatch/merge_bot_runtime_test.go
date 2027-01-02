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

	"github.com/jackc/pgx/v5"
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
const runtimeResultsCI = "packages/envoy/internal/dispatch/api/core/checkkit/results_ci.go"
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
	"missing-run":               {"tell", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/api/delivery/merge_bot_tell.go", "body += mergeBotTellRunLine(left)\n\t\t}\n\t\tbody += \"Failed test:\\n\"", "body += \"Run unavailable\\n\"\n\t\t}\n\t\tbody += \"Failed test:\\n\""}}},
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
	"migration-number-unchecked": {"land", "migration-number", "server", []runtimeMutation{
		{runtimeBot + "landing.go", "if stop, err := l.landingNumbers(ctx, unit, mainAt, seen.snapshot.DefaultBranch, workflows); err != nil || stop {", "if stop, err := false, error(nil); err != nil || stop {"},
	}},
	"inactive-print-stager": {"inactive", "", "server", []runtimeMutation{
		{runtimeBot + "bot.go", "if (mode == ModeStage || finishesLanding(mode)) && b.Stagings != nil {\n\t\t\tclaimed, err := b.claimStagingStep(", "if (mode == ModeStage || finishesLanding(mode) || mode == ModePrint) && b.Stagings != nil {\n\t\t\tclaimed, err := b.claimStagingStep("},
		{runtimeBot + "staging.go", "if mode := b.Modes.Of(repo); mode != ModeStage && !finishesLanding(mode) {", "if mode := b.Modes.Of(repo); mode != ModeStage && !finishesLanding(mode) && mode != ModePrint {"},
		{"packages/envoy/cmd/dispatch/merge_bot_broker.go", "\tcase mergebot.ModeStage:\n\t\treturn mergeBotStageProfiles", "\tcase mergebot.ModeStage, mergebot.ModePrint:\n\t\treturn mergeBotStageProfiles"},
	}},
	"wrong-staging-ref": {"refs", "", "server", []runtimeMutation{{runtimeBot + "staging_refs.go", "return conflicts.GitHubStagingRefs", "return conflicts.BuildStagingRefs"}}},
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
		"at.answers, at.read.ByID = CiSelect(recorded, s.Deps.DispatchChecks, ciMaps[refs.RepoKey(head.Repo)], asked, ciOpenCurrent(head, attributed), head)",
		"ciMap := ciMaps[refs.RepoKey(head.Repo)]\n\t\tapps := map[string]int64{}\n\t\tmaps.Copy(apps, ciMap.Apps)\n\t\tfor _, run := range recorded.Runs {\n\t\t\tapps[run.Name] = run.AppID\n\t\t}\n\t\tciMap.Apps = apps\n\t\tat.answers, at.read.ByID = CiSelect(recorded, s.Deps.DispatchChecks, ciMap, asked, ciOpenCurrent(head, attributed), head)"}}},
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
			return result.Session != "" && result.CommitSHA == head && result.Verdict == "pass" && checkkit.StandingCommit(result) == model.CommitAtBasis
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
		{"packages/envoy/internal/dispatch/api/core/checkkit/results_ci.go", `"github.com/sjawhar/envoy/internal/dispatch/delivery"`, `"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"`},
		{"packages/envoy/internal/dispatch/api/core/checkkit/results_ci.go", "var proved []provedCI", `if gate == nil && reader.at != NoCommitNamed && len(checks) == 1 && checks[0].BlockID == "` + runtimeGroupCheck + `" && len(checks[0].Results) == 0 {
		var staged mergebot.Staging
		found := false
		for _, day := range []time.Time{time.Now().UTC(), time.Now().UTC().AddDate(0, 0, -1)} {
			ended, err := mergebotstore.New(s.Deps.Store.Pool).DayEndedStagings(ctx, "` + runtimeRepo + `", day)
			if err != nil {
				return nil, err
			}
			for i := len(ended) - 1; i >= 0 && !found; i-- {
				if len(ended[i].Pushes) > 0 && ended[i].Pushes[0].Run > 0 {
					staged, found = ended[i], true
				}
			}
			if found {
				break
			}
		}
		if found && staged.Verdict == mergebot.StagingPassed && len(staged.Members) == 1 &&
			len(staged.Pushes) == 1 && staged.Pushes[0].Run > 0 && staged.SHA != "" {
			member := staged.Members[0]
			if member.Rank.IssueKey == issueKey {
				jobs, err := mergebotgithub.New(s.Deps.GitHub).RunJobs(ctx, staged.Repo, staged.Pushes[0].Run)
				if err != nil {
					return nil, err
				}
				verdict := mergebot.VerdictJobName(
					slices.ContainsFunc(jobs, func(job mergebot.RunJob) bool { return job.Name == mergebot.CIOKCheck }),
					len(jobs) == 1 && jobs[0].Name == mergebot.CICheck,
				)
				for _, job := range jobs {
					if verdict == "" || job.Name != verdict || job.HeadSHA != staged.SHA || job.CheckRunID <= 0 ||
						job.Status != CiRunCompleted || job.Conclusion != "success" {
						continue
					}
					check := &checks[0]
					head := delivery.NewestHead{Repo: staged.Repo, Number: member.Number, HeadSHA: reader.at}
					ci, result := ciAnswerOf(*check, job.Name, head, &core.CiRun{Id: job.CheckRunID, Name: job.Name, Status: job.Status,
						Conclusion: job.Conclusion, CompletedAt: job.CompletedAt, App: core.CiApp{Id: 15368, Slug: "github-actions"}}, false)
					if result != nil {
						check.CI = ci
						check.Results = append(check.Results, *result)
						return map[string]map[CiHeadKey]*model.CheckCI{check.BlockID: {ciHeadKeyOf(head.Repo, head.HeadSHA): ci}}, nil
					}
				}
			}
		}
	}
	var proved []provedCI`},
	}},
	"unnamed-check-nowhere":  {"results-branches", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/checkapply/checkapply.go", "if !doc.named.Matches(repo, branch) {", "if false {"}}},
	"named-check-everywhere": {"results-branches", "", "server", []runtimeMutation{{"packages/envoy/internal/dispatch/checkapply/checkapply.go", "if c.branches.Matches(repo, branch) {", "if true {"}}},
	"passing-pull-left-out": {"results-branches", "", "server", []runtimeMutation{{runtimeBot + "ready.go", "\tif defaultBranch == \"\" {\n\t\treturn notRead(LeftOutFactDefaultBranch)\n\t}\n",
		"\tif defaultBranch == \"\" {\n\t\treturn notRead(LeftOutFactDefaultBranch)\n\t}\n\tif pr.Number == 1 || pr.Number == 5 {\n\t\treturn notPassed(\"go-checks\")\n\t}\n"}}},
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
		{runtimeBot + "mergebotstore/store.go", "\tvar latest int64\n\tif err := tx.QueryRow(ctx, `select judgement from merge_bot_marks where repo = $1 and kind = 'judgement' for update`",
			"\tvar free int\n\tif err := tx.QueryRow(ctx, `select count(*) from (select from merge_bot_marks where repo = $1 and kind = 'judgement' for update skip locked) as free`, g.Repo).Scan(&free); err != nil {\n\t\treturn false, err\n\t}\n\tif free == 0 {\n\t\truntimeRowHeld = true\n\t}\n\tif " + failing + " {\n\t\tfor _, m := range g.Members {\n\t\t\tg.LeftOut = append(g.LeftOut, mergebot.LeftOut{Number: m.Number, Head: m.Head, Reason: mergebot.LeftOutIssueResultsNotPassed})\n\t\t}\n\t\tg.Members = nil\n\t}\n\tvar latest int64\n\tif err := tx.QueryRow(ctx, `select judgement from merge_bot_marks where repo = $1 and kind = 'judgement' for update`"},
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
		{"packages/envoy/cmd/dispatch/merge_bot.go", "gate := apidelivery.NewGateReader(deps, worker)", code + "gate := apidelivery.NewGateReader(deps, worker)"},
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

func runtimePushCI(t *testing.T) {
	for _, tc := range []struct {
		name, failure, conclusion string
		verdict                   mergebot.StagingVerdict
		completedReadAgo          time.Duration
	}{
		{"success", "", "success", mergebot.StagingPassed, 0},
		{"failure", "two", "failure", mergebot.StagingSplits, 0},
		{"completed-read-20m-old", "", "success", mergebot.StagingPassed, 20 * time.Minute},
	} {
		if !runtimeSelect(t, "push-ci", tc.name) {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "push-" + tc.name, Failure: tc.failure, CompletedReadAgo: tc.completedReadAgo})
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
						foundJob = foundJob || job.Name == mergebot.CIOKCheck && job.Status == "completed" && job.Conclusion == tc.conclusion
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
	for _, tc := range runtimeMigrationCases {
		if runtimeSelect(t, "land", tc.name) {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				runtimeLandMigrationNumber(t, tc)
			})
		}
	}
}

func runtimeLandTestedHeads(t *testing.T) {
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "land", BuildService: true})
	h.releaseWholeGroup()
	staging := h.acceptBuildPassForLanding()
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
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "gate-block", BuildService: true, Members: 2, Gates: map[int]bool{1: true, 2: false}, LegionBranches: map[int]bool{2: true}})
	group := h.releaseStaging("both heads to be judged", func(g mergebot.Group) bool { return runtimeGroupDecided(g, 2) })
	held := len(group.LeftOut) == 1 && group.LeftOut[0].Number == 2 && group.LeftOut[0].Reason == mergebot.LeftOutDesignGateNotOpen
	h.assert("closed-gate-left-out", "c-staging-runtime", []string{"gate-admits-closed"}, held && len(group.Members) == 1 && group.Members[0].Number == 1, group)
	staging := h.acceptBuildPassForLanding()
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

const runtimeMigrations = "db/migrations"

type runtimeMigrationCase struct {
	name         string
	pulls        int
	compare      bool
	merged, left []int
}

var runtimeMigrationCases = []runtimeMigrationCase{
	{name: "migration-number", pulls: 2, compare: true, merged: []int{1}, left: []int{2}},
	{name: "migration-number-unset", pulls: 2, compare: false, merged: []int{1, 2}},
	{name: "migration-number-middle", pulls: 3, compare: true, merged: []int{1, 3}, left: []int{2}},
}

func runtimeMigration(number int) string {
	return fmt.Sprintf("%s/20270102020000_%s.up.sql", runtimeMigrations, []string{"one", "two"}[number-1])
}

func runtimeLandMigrationNumber(t *testing.T, tc runtimeMigrationCase) {
	scenario := runtimeScenario{Name: tc.name, BuildService: true, Pulls: tc.pulls, Adds: map[int]map[string]string{
		1: {runtimeMigration(1): "create table one ();\n"},
		2: {runtimeMigration(2): "create table two ();\n"},
	}}
	if tc.compare {
		scenario.Migrations = `{"` + runtimeRepo + `": {"dir": "` + runtimeMigrations + `", "number": "^\\d{14}_"}}`
	}
	h := startMergeBotRuntime(t, "land", scenario)
	unchecked := []string{}
	if tc.compare {
		unchecked = []string{"migration-number-unchecked"}
	}
	check := func(name string, controls []string, ok bool, observed any) {
		t.Helper()
		h.expect(name, "c-migration-number", controls, ok, observed)
		t.Logf("assertion %s: passed=%t observed=%+v", name, ok, observed)
	}
	migrationsAt := func(treeish string) []string {
		out, err := h.bareGit("ls-tree", "-r", "--name-only", treeish)
		if err != nil {
			return []string{"error: " + err.Error()}
		}
		found := []string{}
		for path := range strings.SplitSeq(out, "\n") {
			if strings.HasPrefix(path, runtimeMigrations+"/") {
				found = append(found, path)
			}
		}
		return found
	}
	h.releaseWholeGroup()
	staging := h.acceptBuildPassForLanding()
	tested := migrationsAt(staging.SHA)
	check("staging-tests-both-migrations-of-one-number", nil, len(staging.Members) == tc.pulls && slices.Equal(tested, []string{runtimeMigration(1), runtimeMigration(2)}),
		map[string]any{"members": staging.Members, "staging": staging.SHA, "migrations": tested})

	ctx := testwait.ReadingContext(t)
	var ended, discarded bool
	var failure string
	var readErr error
	settled := testwait.Holds(testwait.Bounded(t, time.Minute, testwait.Margin()), testwait.Poll, func() bool {
		readErr = h.database.Pool.QueryRow(ctx, `select ended_at is not null, discarded_at is not null, landing_failure from merge_bot_stagings where repo=$1 and id=$2`,
			runtimeRepo, staging.ID).Scan(&ended, &discarded, &failure)
		return readErr == nil && (ended || discarded || failure != "")
	})
	check("landing-ends-landed", nil, settled && ended && !discarded && failure == "",
		map[string]any{"settled": settled, "ended": ended, "discarded": discarded, "landing_failure": failure, "error": readErr})

	h.mu.Lock()
	pulls := slices.Clone(h.pulls)
	h.mu.Unlock()
	merged := []int{}
	for _, p := range pulls {
		if p.Merged {
			merged = append(merged, p.Number)
		}
	}
	check("merged-members", unchecked, slices.Equal(merged, tc.merged), map[string]any{"merged": merged, "want": tc.merged})

	asked := []int{}
	for _, call := range h.recorder.all() {
		path := strings.SplitN(call.URL, "?", 2)[0]
		for _, p := range pulls {
			if call.Method == http.MethodPut && path == fmt.Sprintf("%s/pulls/%d/merge", runtimeRepoPath, p.Number) {
				asked = append(asked, p.Number)
			}
		}
	}
	check("merge-requests-of-the-merged-alone", unchecked, slices.Equal(asked, tc.merged), map[string]any{"merge_requests": asked, "want": tc.merged})

	type departure struct {
		Number             int
		Head, Reason, Test string
	}
	departures := []departure{}
	rows, err := h.database.Pool.Query(ctx, `select number, head, reason, test from merge_bot_staging_left where repo=$1 and staging=$2 order by number`, runtimeRepo, staging.ID)
	if err == nil {
		var d departure
		_, err = pgx.ForEachRow(rows, []any{&d.Number, &d.Head, &d.Reason, &d.Test}, func() error {
			departures = append(departures, d)
			return nil
		})
	}
	left := err == nil && len(departures) == len(tc.left)
	for i, number := range tc.left {
		if !left {
			break
		}
		d := departures[i]
		left = d.Number == number && d.Head == pulls[number-1].Head && d.Reason == mergebot.LeftConflict &&
			strings.Contains(d.Test, runtimeMigration(number)) && strings.Contains(d.Test, runtimeMigration(1)) && strings.Contains(d.Test, "take a new number")
	}
	check("clashing-member-leaves-as-a-conflict-naming-both-files", unchecked, left, map[string]any{"departures": departures, "error": err, "want_left": tc.left})

	want := []string{runtimeMigration(1)}
	if !tc.compare {
		want = append(want, runtimeMigration(2))
	}
	onMain := migrationsAt("refs/heads/main")
	check("main-holds-the-migrations-of-the-merged", unchecked, slices.Equal(onMain, want), map[string]any{"main": onMain, "want": want})

	type numberClash struct {
		Number             int
		Added, Held, Value string
	}
	comparisons, clashed := []string{}, false
	for _, call := range h.workerRecorder.all() {
		if call.Method != http.MethodPost || strings.SplitN(call.URL, "?", 2)[0] != "/v1/staging" {
			continue
		}
		var request struct {
			Base    string
			Push    bool
			Members []struct{ Number int }
			Numbers *struct{ Dir, Pattern string }
		}
		var answer struct {
			Numbers *struct {
				Compared int
				Clash    *numberClash
			}
		}
		if json.Unmarshal([]byte(call.Body), &request) != nil || request.Numbers == nil {
			continue
		}
		_ = json.Unmarshal([]byte(call.Answer), &answer)
		numbers := []int{}
		for _, m := range request.Members {
			numbers = append(numbers, m.Number)
		}
		line := fmt.Sprintf("status=%d base=%s members=%v push=%t numbers=%+v", call.Status, request.Base, numbers, request.Push, *request.Numbers)
		if answer.Numbers != nil {
			line += fmt.Sprintf(" compared=%d", answer.Numbers.Compared)
			if c := answer.Numbers.Clash; c != nil {
				line += fmt.Sprintf(" clash=%+v", *c)
				clashed = clashed || !request.Push && request.Numbers.Dir == runtimeMigrations && request.Numbers.Pattern == `^\d{14}_` &&
					slices.Equal(numbers, []int{2}) && *c == numberClash{Number: 2, Added: runtimeMigration(2), Held: runtimeMigration(1), Value: "20270102020000_"}
			}
		}
		comparisons = append(comparisons, line)
	}
	if tc.compare {
		check("worker-finds-the-clash-of-2-with-main", unchecked, clashed, comparisons)
	} else {
		check("worker-asked-no-comparison", nil, len(comparisons) == 0, comparisons)
	}
}

func runtimeGroupDecided(g mergebot.Group, heads int) bool {
	decided := len(g.Members)+len(g.LeftOut) == heads
	for _, left := range g.LeftOut {
		decided = decided && runtimeDecided(left)
	}
	return decided
}

type runtimeLanded struct {
	Number       int
	Head, Commit string
	Journal      int64
}

func (h *mergeBotRuntime) awaitLanded(staging mergebot.Staging) []runtimeLanded {
	h.t.Helper()
	ctx := testwait.ReadingContext(h.t)
	var landed []runtimeLanded
	var status string
	if !testwait.Holds(testwait.Bounded(h.t, time.Minute, testwait.Margin()), testwait.Poll, func() bool {
		landed = nil
		h.mu.Lock()
		pulls := slices.Clone(h.pulls)
		h.mu.Unlock()
		var ended bool
		err := h.database.Pool.QueryRow(ctx, `select ended_at is not null and discarded_at is null and landing_failure='' from merge_bot_stagings where repo=$1 and id=$2`, runtimeRepo, staging.ID).Scan(&ended)
		for _, m := range staging.Members {
			var journal int64
			var commit string
			read := h.database.Pool.QueryRow(ctx, `select a.id,l->>'commit' from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
				where a.repo=$1 and a.staging=$2 and (l->>'number')::integer=$3 and l->>'head'=$4 and a.confirmed_at is not null`, runtimeRepo, staging.ID, m.Number, m.Head).Scan(&journal, &commit)
			i := slices.IndexFunc(pulls, func(p runtimePull) bool { return p.Number == m.Number })
			if read == nil && i >= 0 && pulls[i].Merged && pulls[i].Head == m.Head && pulls[i].MergeCommit == commit {
				landed = append(landed, runtimeLanded{Number: m.Number, Head: m.Head, Commit: commit, Journal: journal})
			}
		}
		status = fmt.Sprintf("landed=%+v ended=%t error=%v", landed, ended, err)
		return err == nil && ended && len(landed) == len(staging.Members)
	}) {
		h.t.Logf("the landing of %s did not end landed within its wait: %s", staging.ID, readWith(status, h.process.Output))
		return nil
	}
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
				return readWith(fmt.Sprintf("%+v %v", group, err), h.process.Output), err == nil && found && runtimeGroupDecided(group, 2)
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

var runtimeSplitLeg = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*) \(([1-9][0-9]*)\)$`)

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
	// The checker expects one bazel-bep-<job>-<leg> artifact from each job that ran the configured
	// work step, and GitHub's own count of the jobs. Each scripted leg runs that step before it
	// judges itself, as a real split leg does, and uploads its own Bazel invocations, built from
	// the fixture's leg evidence under IDs of its own.
	actions := record["actions"].(map[string]any)
	template := runtimeJSON(h.t, record["caches"].(map[string]any)["bazel-bep-test-x86_64-1"])
	caches := map[string]any{}
	jobs := record["jobs"].([]any)
	for _, raw := range jobs {
		job := raw.(map[string]any)
		steps := job["steps"].([]any)
		if len(steps) != 1 || steps[0].(map[string]any)["name"] != actions["failedTargetsStep"] {
			continue
		}
		leg := runtimeSplitLeg.FindStringSubmatch(job["name"].(string))
		if leg == nil {
			h.t.Fatalf("scripted leg %q has no matrix suffix", job["name"])
		}
		job["steps"] = append([]any{map[string]any{"name": actions["buildStep"], "status": "completed", "conclusion": job["conclusion"]}}, steps...)
		var evidence map[string]any
		if err := json.Unmarshal(template, &evidence); err != nil {
			h.t.Fatal(err)
		}
		for _, invocation := range evidence["invocations"].([]any) {
			invocation := invocation.(map[string]any)
			invocation["id"] = fmt.Sprintf("%s-%s-%s", invocation["id"], leg[1], leg[2])
		}
		caches["bazel-bep-"+leg[1]+"-"+leg[2]] = evidence
	}
	if len(caches) == 0 {
		h.t.Fatal("the scripted run has no leg for the checker to count")
	}
	record["jobs_total_count"], record["caches"] = len(jobs), caches
	for _, raw := range caches {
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
	h.assert("third-cancel-stops", "c-recovery", []string{"fourth-retry", "reset-attempt", "cancel-is-pass", "drop-member"}, s.Verdict == mergebot.StagingCancelledThrice && len(s.Pushes) == 3, s)
	h.assert("cancel-keeps-all-members", "c-recovery", nil, len(s.Members) == 3, s.Members)
	for _, p := range s.Pushes {
		got := h.origin.Git(t, h.bare, "rev-parse", "refs/heads/"+p.Ref)
		h.assert(fmt.Sprintf("cancel-push-%d-same-sha", p.N), "c-recovery", nil, got == s.SHA, got)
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
				intervals := mergebot.FastIntervals()
				want := 1 + int(2*intervals.Staging/intervals.Step) + 1
				testwait.Until(t, fmt.Sprintf("%d bot steps: the one that recorded the group, two staging intervals of later ones and one more", want), func() (withOutput[int], bool) {
					steps := inactiveStepsAfter(h.process.Output.String(), recorded)
					return readWith(steps, h.process.Output), steps >= want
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
