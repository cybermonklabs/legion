package api

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/checkrunjob"
	"github.com/sjawhar/envoy/internal/testtmp"
)

// stoppedInPlan fails the test unless the run ended green in step plan, never reached Bun's
// install, the join or the step report, and Dispatch holds nothing, and answers each annotation
// the run printed.
func (s *resultsActionSuite) stoppedInPlan(t *testing.T, rig *actionsResultsRig, run resultsActionRun) []string {
	t.Helper()
	if run.codes["plan"] != 0 || run.outputs["join"] != "" || run.joined != nil {
		t.Fatalf("plan exited %d with the outputs %v, and the join got %v; want 0, no join and no output\n%s%s", run.codes["plan"], run.outputs, run.joined, run.stdout["plan"], run.stderr["plan"])
	}
	if run.setUpBun || len(run.installed) != 0 {
		t.Errorf("the run set up Bun %v and installed the workspace %q times, want neither", run.setUpBun, run.installed)
	}
	if _, ran := run.codes["report"]; ran {
		t.Errorf("step report ran:\n%s%s", run.stdout["report"], run.stderr["report"])
	}
	rig.holds(t, 0)
	return slices.Concat(run.annotations("::notice"), run.annotations("::warning"), run.annotations("::error"))
}

// stopped is stoppedInPlan of a run whose one annotation is of kind `::notice` or `::warning`,
// with text.
func (s *resultsActionSuite) stopped(t *testing.T, rig *actionsResultsRig, run resultsActionRun, kind, text string) {
	t.Helper()
	got := s.stoppedInPlan(t, rig, run)
	if want := kind + " title=No Dispatch results::" + text; !slices.Equal(got, []string{want}) {
		t.Errorf("the annotations are %q, want the one %q", got, want)
	}
}

func (s *resultsActionSuite) wroteNothing(t *testing.T, rig *actionsResultsRig, run resultsActionRun, notice string) {
	t.Helper()
	s.stopped(t, rig, run, "::notice", notice)
}

// R5 takes a pull request's run only where its base is the default branch: a run of a pull
// request into another branch tests its head merged into code the default branch does not
// hold, so the action stops before it asks GitHub for a token or reads config.
func (s *resultsActionSuite) stopsAPullRequestIntoAnotherBranch(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "pull"), "pull_request", s.pullRunInto("feature"), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wroteNothing(t, rig, run, "this pull request's base is feature, and Dispatch takes the results of a pull request into "+resultsActionDefaultBranch+", the repository's default branch, alone, so nothing is written")
	if len(run.built) != 0 || run.tokens != 0 {
		t.Errorf("the run built %q and asked for %d tokens, want neither", run.built, run.tokens)
	}
}

func (s *resultsActionSuite) stopsUnadmittedPullRequestsWithAToken(t *testing.T) {
	for _, tc := range []struct {
		name    string
		variant resultsActionVariant
	}{
		{name: "fork", variant: resultsActionVariant{fork: true}},
		{name: "draft", variant: resultsActionVariant{draft: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, served := s.newRig(t)
			run := s.runAction(t, rig, s.repo.checkout(t, "pull"), "pull_request", s.pullRunInto(resultsActionDefaultBranch),
				s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true, tc.variant)
			s.stoppedInPlan(t, rig, run)
			if len(run.built) != 0 || run.tokens != 0 {
				t.Errorf("the run built %q and asked for %d tokens, want neither", run.built, run.tokens)
			}
		})
	}
}

// R5 takes no result of a pull request review's run: the action stops on that event before it
// asks GitHub for a token or reads config.
func (s *resultsActionSuite) stopsAPullRequestReviewRun(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "pull"), "pull_request_review", s.pullRunInto(resultsActionDefaultBranch), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wroteNothing(t, rig, run, "this run's event is pull_request_review, and Dispatch takes the results of a pull_request, merge_group or schedule run, or a push of the merge bot's staging branches, alone, so nothing is written")
	if len(run.built) != 0 || run.tokens != 0 {
		t.Errorf("the run built %q and asked for %d tokens, want neither", run.built, run.tokens)
	}
}

// A commit with no .dispatch/spec holds no check, so the action stops with the notice that no
// check names the job before it builds spec-check.
func (s *resultsActionSuite) stopsACommitWithNoSpecFiles(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "bare"), "merge_group", s.bareRun(), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wroteNothing(t, rig, run, "no check of .dispatch/spec at "+s.repo.bare+" names the job of the check run envoy-go / envoy-go (leg 3), so nothing is written")
	if len(run.built) != 0 {
		t.Errorf("the run built %q, want nothing", run.built)
	}
}

func (s *resultsActionSuite) stopsAJobNoCheckNames(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionNatsliveCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wroteNothing(t, rig, run, "no check of .dispatch/spec at "+s.repo.queue+" names the job of the check run envoy-go / envoy-go (natslive), so nothing is written")
	if !slices.Equal(run.built, []string{"spec-check"}) {
		t.Errorf("the run built %q, want spec-check alone", run.built)
	}
}

// The step plan checks the config only once a check names the job, so a job no check names
// stops with its notice whatever the config holds: a run whose caller passes no
// DISPATCH_RESULTS fails no job that has nothing to write.
func (s *resultsActionSuite) stopsAJobNoCheckNamesWhateverItsConfig(t *testing.T) {
	rig, served := s.newRig(t)
	for _, row := range []struct{ name, config string }{
		{"an empty config", ""},
		{"a config that is no JSON", `{"url": "` + served},
		{"a config that is no JSON object", `["` + served + `"]`},
		{"a config with no field", "{}"},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionNatsliveCheckRun), map[string]string{"config": row.config, "report": s.report}, true)
			s.wroteNothing(t, rig, run, "no check of .dispatch/spec at "+s.repo.queue+" names the job of the check run envoy-go / envoy-go (natslive), so nothing is written")
			if !slices.Equal(run.built, []string{"spec-check"}) || run.tokens != 1 {
				t.Errorf("the run built %q and asked for %d tokens, want spec-check alone and the plan's one token", run.built, run.tokens)
			}
		})
	}
}

// Two jobs of the file are named envoy-go (twin), so its check run maps to no job
// (checkrunjob.JobOf) and spec-check lists no check of it, though a check names envoy-go /
// envoy-go (twin): the notice names that refusal, not a job that no check names.
func (s *resultsActionSuite) stopsACheckRunTwoJobsCanMake(t *testing.T) {
	_, refusal := checkrunjob.JobOf(twinJob, checkrunjob.ReadJobs([]byte(resultsActionWorkflow)))
	var twoJobs *checkrunjob.TwoJobsError
	if !errors.As(refusal, &twoJobs) {
		t.Fatalf("checkrunjob.JobOf(%q) answers %v, want a *checkrunjob.TwoJobsError", twinJob, refusal)
	}
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionTwinCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	got := s.stoppedInPlan(t, rig, run)
	if len(got) != 1 || !strings.HasPrefix(got[0], "::notice title=No Dispatch results::") || !strings.Contains(got[0], commandText(refusal.Error())) {
		t.Errorf("the annotations are %q, want one notice that names the refusal %q", got, refusal)
	}
	if !slices.Equal(run.built, []string{"spec-check"}) {
		t.Errorf("the run built %q, want spec-check alone", run.built)
	}
}

// R5 admits a push of the merge bot's staging branches alone: a push of any other branch stops
// before the step asks GitHub for a token or reads config.
func (s *resultsActionSuite) stopsAPushRun(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "push", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wroteNothing(t, rig, run, "this run is a push of "+actionsQueueRef+", and Dispatch takes the results of a push of the merge bot's staging branches, refs/heads/automation/merge-bot/*, alone, so nothing is written")
	if len(run.built) != 0 || run.tokens != 0 {
		t.Errorf("the run built %q and asked for %d tokens, want neither", run.built, run.tokens)
	}
}

// R5 admits a merge_group run of ci.yaml alone: a run of another workflow file that calls the
// job's file stops once the step reads its token's workflow_ref, before any build, install or
// join.
func (s *resultsActionSuite) stopsARunOfAnotherWorkflowFile(t *testing.T) {
	rig, served := s.newRig(t)
	entered := actionsRepository + "/.github/workflows/release.yaml@" + actionsQueueRef
	claims := append(s.queueRunOf(resultsActionLegCheckRun), func(claims map[string]any) { claims["workflow_ref"] = entered })
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", claims, s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wroteNothing(t, rig, run, "this run entered through "+entered+", and Dispatch takes the results of a merge_group run of "+actionsRepository+"/"+actionsCIWorkflowPath+"@"+actionsQueueRef+" alone, so nothing is written")
	if len(run.built) != 0 || run.tokens != 1 {
		t.Errorf("the run built %q and asked for %d tokens, want nothing built and the plan's one token", run.built, run.tokens)
	}
}

func (s *resultsActionSuite) stopsAJobWithNoToken(t *testing.T) {
	rig, served := s.newRig(t)
	claims := s.pullRunInto(resultsActionDefaultBranch)
	run := s.runAction(t, rig, s.repo.checkout(t, "pull"), "pull_request", claims, s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), false)
	s.wroteNothing(t, rig, run, "the runner gives this job no GitHub OIDC token (a fork's pull request, or a job without id-token: write), so nothing is written")
}

// A job that wrote no report has no result to write: the step warns, naming the pattern, and
// stops before it asks GitHub for the token.
func (s *resultsActionSuite) warnsOfAPatternThatMatchesNoFile(t *testing.T) {
	rig, served := s.newRig(t)
	pattern := filepath.Join(testtmp.Without(t, "", resultsActionPatternChars), "go-test-events", "*.jsonl")
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": pattern}), true)
	s.stopped(t, rig, run, "::warning", "no file matches the input report ("+pattern+"), so this job wrote no go test report and no spec check result is written")
	if len(run.built) != 0 || run.tokens != 0 {
		t.Errorf("the run built %q and asked for %d tokens, want neither", run.built, run.tokens)
	}
}
