// dispatch_results_action_test.go runs .github/actions/dispatch-results, the action a CI job
// reports its results of the checks of .dispatch/spec with, against this package's results route
// and a test Postgres.
// Each run: step of the action, read from its action.yml, runs under bash as a runner runs a
// composite step, in a checkout of a scratch repository whose .github/workflows/ci-job-envoy-go.yaml
// has the real file's shape: a matrix job named by an expression, and jobs with no matrix whose
// names end in parentheses, `envoy-go (alone)` among the fixture's, two of them of one name. Its
// leg's check run is `envoy-go / envoy-go (leg 3)`. A stand-in of GitHub serves the
// runner's token endpoint, which answers tokens oidctest's issuer signs with the claims of the
// run, and the check runs of the API, which Dispatch's own stand-in holds too; Bun's setup and the
// tailnet join, the two `uses:` steps, are recorded and not run, and the workspace's install is
// recorded by a stand-in of bun; spec-check and ci-report are this tree's, and the dispatch
// command is this tree's, run under Bun.
package api

//ci:reads .github/actions/dispatch-results/action.yml resultsActionPath joins ../../../../../.github/actions/dispatch-results/action.yml, which TestTheResultsActionWritesTheChecksOfItsCheckRunsJob reads and whose run: steps it runs
//ci:reads .github/actions/dispatch-results/plan.sh the plan step runs it as $GITHUB_ACTION_PATH/plan.sh, with GITHUB_ACTION_PATH the directory of resultsActionPath
//ci:reads .github/actions/dispatch-results/report.sh the report step runs it as $GITHUB_ACTION_PATH/report.sh, with GITHUB_ACTION_PATH the directory of resultsActionPath
//ci:reads .github/actions/dispatch-results/userspace.sh the report step of a join-tailnet userspace run runs it as $GITHUB_ACTION_PATH/userspace.sh around report.sh
//ci:reads .github/scripts/build-envoy-command.sh plan.sh runs it as $GITHUB_ACTION_PATH/../../scripts/build-envoy-command.sh to build spec-check and ci-report for TestTheResultsActionWritesTheChecksOfItsCheckRunsJob
//ci:reads packages/envoy/internal/dispatch/specreport/testdata/report.jsonl resultsActionReport, the go test -json report TestTheResultsActionWritesTheChecksOfItsCheckRunsJob gives the action as its input report
//ci:reads packages/envoy-client/bin/dispatch.ts resultsActionFakeBun runs `bun ../../../../envoy-client/bin/dispatch.ts`, this tree's dispatch command, for TestTheResultsActionWritesTheChecksOfItsCheckRunsJob
//ci:reads-set envoy_client_dep packages/envoy-client/bin/dispatch.ts, which TestTheResultsActionWritesTheChecksOfItsCheckRunsJob runs under Bun, imports src/dispatch-cli.ts
//ci:reads .github/workflows/ci.yaml resultsActionWorkflows reads it under ../../../../../.github/workflows, the file whose jobs' secrets TestTheResultsActionWritesTheChecksOfItsCheckRunsJob holds
//ci:reads .github/workflows/ci-job-*.yaml resultsActionWorkflows reads each under ../../../../../.github/workflows, the called files whose steps that call the action TestTheResultsActionWritesTheChecksOfItsCheckRunsJob holds to their secret, their if:, their continue-on-error, their timeout-minutes and their place as their job's last step, and whose jobs it maps each go check's job to
//ci:reads .dispatch/spec/*.yaml resultsActionSpecDir joins ../../../../../.dispatch/spec, whose checks with the runner go TestTheResultsActionWritesTheChecksOfItsCheckRunsJob holds to a job that has a step of the action and passes no -v
//ci:builds packages/envoy ./cmd/spec-check ./cmd/ci-report TestTheResultsActionWritesTheChecksOfItsCheckRunsJob builds both commands, whose binaries the action's steps run

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testexec"
)

// resultsActionSuite holds what the cases of TestTheResultsActionWritesTheChecksOfItsCheckRunsJob
// share: the action, the commands a run puts on PATH or runs, the input report and the scratch
// repository.
type resultsActionSuite struct {
	action                                                                 resultsAction
	bun, dispatchEntry, report, actionPath, specCheck, ciReport, sh, fakes string
	repo                                                                   resultsActionRepo
}

// TestTheResultsActionWritesTheChecksOfItsCheckRunsJob is c-r-action: the action, run from a job of
// the shape of ci-job-envoy-go.yaml's legs with its settings in the one input config, masks each
// string value of config first, reads its check run's name for the check_run_id of a token of
// GitHub's default audience, maps it with spec-check through checkrunjob.JobOf, and writes through
// Dispatch's real results route, with a token of the config's audience, one
// result for each check whose job is envoy-go / envoy-go, with the verdict R4 gives, from a go
// test -json report, from the files a pattern matches and from outcomes;
// from envoy-go (alone) it writes that job's check and none of envoy-go / envoy-go; a check of
// another job gets no result; with no check of the job, whatever its config holds, with no spec
// files at the check run's commit, where it builds nothing, with no file the report names, or on
// a run R5 does not admit, a pull request review's run and a run of another workflow file among
// them, it never reaches Bun's install or the join and writes nothing; a check run that two
// jobs of its file can make maps to no job, and its notice names that refusal; once a check names
// the job, a config that is empty, is no JSON object or lacks a field the run needs fails naming
// it and no value; a write token near its exp is renewed for the config's audience before each
// call; a write the route refuses, a call that stored no result, or a test that two report files
// of the leg hold, is an error annotation that names the check and why, and fails the step; each
// run that read its token prints one notice of the run the token names, after the token's mask;
// the secret
// DISPATCH_RESULTS reaches each job of ci.yaml that calls the action from ci.yaml's job that calls
// its file, and no other secret but the remote cache's does; each step of the action in those
// files runs unless the run was cancelled, never fails its job, has a timeout-minutes of its own
// that covers the writes of the job's checks, and is its job's last step; and each check of the
// repository's .dispatch/spec that a program runs, whose runner is go or models, names a job that
// carries that step and passes its Go tests no -v or -test.v in its run: lines, a part skipped,
// naming why, where .dispatch/spec holds no such check.
func TestTheResultsActionWritesTheChecksOfItsCheckRunsJob(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(resultsActionPath)
	if err != nil {
		t.Fatal(err)
	}
	var action resultsAction
	if err := yaml.Unmarshal(text, &action); err != nil {
		t.Fatal(err)
	}
	steps := action.Runs.Steps
	ids := make([]string, len(steps))
	for i, step := range steps {
		ids[i] = step.ID
	}
	if action.Runs.Using != "composite" || !slices.Equal(ids, []string{"plan", "bun", "install", "tailnet", "report"}) {
		t.Fatalf("the action is not the composite steps plan, bun, install, tailnet and report: %+v", action.Runs)
	}
	// Inputs reach a script as environment variables, never as text of its run:.
	for _, step := range steps {
		if strings.Contains(step.Run, "${{") {
			t.Errorf("step %s's run: holds an expression:\n%s", step.ID, step.Run)
		}
	}
	// Only a job some spec check names installs Bun and the workspace, for the dispatch command;
	// only a run whose event has a tailnet identity joins; and the step report runs for a job with
	// anything to write.
	if setup := steps[1]; setup.Uses != resultsActionSetupBun || setup.If != resultsActionBunDue {
		t.Fatalf("step bun is %+v, want %s under the if: %s", setup, resultsActionSetupBun, resultsActionBunDue)
	}
	if install := steps[2]; install.Uses != "" || install.If != resultsActionSpecDue {
		t.Fatalf("step install is %+v, want a run: under the if: %s", install, resultsActionSpecDue)
	}
	if tailnet := steps[3]; !strings.HasPrefix(tailnet.Uses, resultsActionTailnet+"@") || tailnet.If != resultsActionTailnetDue || tailnet.With["tags"] != "tag:dispatch-results" || !tailnet.ContinueOnError {
		t.Fatalf("step tailnet is %+v, want best-effort %s with tag:dispatch-results, under the if: %s", tailnet, resultsActionTailnet, resultsActionTailnetDue)
	}
	if report := steps[4]; report.Uses != "" || report.If != resultsActionJoin {
		t.Fatalf("step report is %+v, want a run: under the if: %s", report, resultsActionJoin)
	}

	t.Run("the secret DISPATCH_RESULTS reaches each step of the action from ci.yaml's jobs, and each step runs unless cancelled, continues on error and is its job's last", resultsActionCallerWorkflows)

	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("this test runs the dispatch command under bun, which is not on PATH: %v", err)
	}
	dispatchEntry, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "envoy-client", "bin", "dispatch.ts"))
	if err != nil {
		t.Fatal(err)
	}
	report, err := filepath.Abs(resultsActionReport)
	if err != nil {
		t.Fatal(err)
	}
	// actionPath is the runner's GITHUB_ACTION_PATH of a step of the action: the directory
	// holding action.yml and the scripts its plan and report steps run.
	actionPath, err := filepath.Abs(filepath.Dir(resultsActionPath))
	if err != nil {
		t.Fatal(err)
	}
	module := filepath.Join("..", "..", "..")
	specCheck := cmdtest.BuildCommand(t, cmdtest.Command{Name: "spec-check", Dir: module, Target: "./cmd/spec-check"})
	ciReport := cmdtest.BuildCommand(t, cmdtest.Command{Name: "ci-report", Dir: module, Target: "./cmd/ci-report"})
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatalf("a run's stand-in dispatch command runs under sh, which is not on PATH: %v", err)
	}
	fakes := t.TempDir()
	for name, content := range map[string]string{"go": resultsActionFakeGo, "bun": resultsActionFakeBun} {
		if err := testexec.WriteFile(filepath.Join(fakes, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	repo := newResultsActionRepo(t, "sha1")
	s := &resultsActionSuite{action: action, bun: bun, dispatchEntry: dispatchEntry, report: report, actionPath: actionPath, specCheck: specCheck, ciReport: ciReport, sh: sh, fakes: fakes, repo: repo}

	t.Run("a report from the leg envoy-go / envoy-go (leg 3) writes each check of envoy-go / envoy-go with its test's verdict", s.writesALegsReport)
	t.Run("64-digit workflow and check run commits write at the check run head", s.writesAtSHA256CheckRunHead)
	t.Run("invalid workflow and check run commit IDs are refused before any write", s.refusesInvalidCommitIDs)
	t.Run("the merge bot's staging push writes each check of its leg at the pushed commit, joining the tailnet with the push identity", s.writesAStagingPushsReport)
	t.Run("a staging push whose config names no push identity writes without the tailnet and says so as an error", s.writesAStagingPushWithNoIdentityLoudly)
	t.Run("ci.yaml's own step of the action in test-arm64, run from its leg test-arm64 (2) with the inputs ci.yaml gives it, writes each check of test-arm64, which the results route serves", s.writesACILegsReport)
	t.Run("ci.yaml's own step of the action in test-arm64, run from a leg the runner gives no token, writes nothing, and the results route serves none", s.stopsACILegWithNoToken)
	t.Run("a failed Tailscale join still posts each result to the configured url and prints a notice", s.writesPastAFailedJoin)
	t.Run("a container job's userspace join skips the host join, and a failed one still posts each result and prints its notice", s.writesPastAFailedUserspaceJoin)
	t.Run("a failed Bun setup writes no spec check, says so in one error and fails the step, and still sends each Bazel report", s.sendsBazelReportsPastAFailedBunSetup)
	t.Run("selected Bazel invocations use the check run as their unit", s.reportsSelectedInvocationsUnderTheCheckRun)
	t.Run("a spec-check refusal still sends every Bazel report and fails the action", s.sendsBazelReportsPastASpecCheckRefusal)
	t.Run("a spec build failure is annotated and does not stop Bazel reports", s.annotatesAFailedSpecBuild)
	t.Run("a spec report overrun still sends every Bazel report and fails the action", s.sendsBazelReportsPastASpecReportOverrun)
	t.Run("a malformed spec report still sends every Bazel report and fails the action", s.sendsBazelReportsPastMalformedSpecOutput)
	t.Run("a write token near its exp is renewed for the config's audience before each call, and each result is written", s.renewsAWriteTokenNearItsExp)
	t.Run("a failed write masks both the raw url and the normalized url its error prints", s.masksBothURLsOfAFailedWrite)
	t.Run("outcomes from the same leg write each listed check of envoy-go / envoy-go with the verdict its outcome gives", s.writesALegsOutcomes)
	t.Run("the job envoy-go (alone) writes its own check and none of envoy-go / envoy-go", s.writesTheAloneJobsCheck)
	t.Run("a pull request's leg writes at its check run's head_sha, from the spec files there", s.writesAPullRequestsLegAtItsHead)
	t.Run("a pull request into another branch asks GitHub for nothing, writes nothing and never reaches the join", s.stopsAPullRequestIntoAnotherBranch)
	t.Run("unadmitted pull requests with a token still write nothing", s.stopsUnadmittedPullRequestsWithAToken)
	t.Run("a pull request review's run asks GitHub for nothing, writes nothing and never reaches the join", s.stopsAPullRequestReviewRun)
	t.Run("a commit with no spec files builds nothing, writes nothing and never reaches the join", s.stopsACommitWithNoSpecFiles)
	t.Run("a job no check names writes nothing and never reaches the join", s.stopsAJobNoCheckNames)
	t.Run("a job no check names writes nothing and never reaches the join, whatever its config holds", s.stopsAJobNoCheckNamesWhateverItsConfig)
	t.Run("a check run two jobs of its file can make writes nothing, never reaches the join, and its notice names the refusal", s.stopsACheckRunTwoJobsCanMake)
	t.Run("a push of another branch than the merge bot's staging branches asks GitHub for nothing, writes nothing and never reaches the join", s.stopsAPushRun)
	t.Run("a run of another workflow file writes nothing and never reaches the join", s.stopsARunOfAnotherWorkflowFile)
	t.Run("a job the runner gives no token, as a fork's pull request, writes nothing and never reaches the join", s.stopsAJobWithNoToken)
	t.Run("each file a report pattern matches is a report of the job", s.writesEachFileAPatternMatches)
	t.Run("a report pattern that matches no file warns, and writes and joins nothing", s.warnsOfAPatternThatMatchesNoFile)
	t.Run("a config that lacks what the run needs fails once a check names the job, naming the field, and writes and joins nothing", s.failsAConfigThatLacksWhatTheRunNeeds)
	t.Run("a write the route refuses is an error annotation that names the check and the answer, after every write", s.annotatesEachRefusedWrite)
	t.Run("a call that stored no result is an error annotation that names the check and why, after every write", s.annotatesEachCallThatStoredNoResult)
	t.Run("a test that two report files of the leg hold writes no result and fails the step, naming both files", s.failsATestInTwoReports)
}
