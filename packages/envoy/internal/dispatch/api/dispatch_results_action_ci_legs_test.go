package api

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The legs of the repository's own ci.yaml carry the action: test-arm64's leg 2 runs the step of
// the action that ci.yaml writes in that job, with the inputs ci.yaml gives it, from a checkout
// whose ci.yaml is the repository's and whose spec files name test-arm64, and its spec report,
// the probe's report as the leg's evidence step leaves one in the step's report pattern.

// resultsActionCILegCheckRun is the check run of leg 2 of ci.yaml's test-arm64.
const resultsActionCILegCheckRun = 146600000042

// resultsActionCILegJob is the job the checks of resultsActionCISpec name.
const resultsActionCILegJob = "test-arm64"

// resultsActionCISpec is .dispatch/spec/probes.yaml of the scratch repository of ci.yaml's legs:
// three checks of test-arm64, whose tests pass, fail and could not run in resultsActionReport.
var resultsActionCISpec = `---
type: requirement
id: the-probe-tests-hold
kind: behavior
text:
  - The probe tests pass on each commit.
` + resultsActionCheck(legPassCheck, resultsActionCILegJob, claimStaysTest) +
	resultsActionCheck(legFailCheck, resultsActionCILegJob, "example.com/acme/probe/claims TestTheOwnerStaysAfterARestart") +
	resultsActionCheck(legNoEndCheck, resultsActionCILegJob, "example.com/acme/probe/slow TestTheSlowReadEnds")

// resultsActionCILegStep is the step of the action in job of the repository's ci.yaml, and the
// file's text.
func resultsActionCILegStep(t *testing.T, job string) (resultsActionWorkflowStep, []byte) {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(resultsActionWorkflows, "ci.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Jobs map[string]struct {
			Steps []resultsActionWorkflowStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(text, &file); err != nil {
		t.Fatalf("ci.yaml: %v", err)
	}
	for _, step := range file.Jobs[job].Steps {
		if step.Uses == "./.github/actions/dispatch-results" {
			return step, text
		}
	}
	t.Fatalf("ci.yaml's job %s has no step of the action, so no leg of it writes a result", job)
	return resultsActionWorkflowStep{}, nil
}

// ciLegRepo is the scratch repository of ci.yaml's legs: one commit, on the branch queue, of
// resultsActionCISpec and the repository's ci.yaml, ciText.
func ciLegRepo(t *testing.T, ciText []byte) resultsActionRepo {
	t.Helper()
	origin := t.TempDir()
	resultsActionGit(t, origin, "init", "-q")
	for path, content := range map[string][]byte{".dispatch/spec/probes.yaml": []byte(resultsActionCISpec), actionsCIWorkflowPath: ciText} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(origin, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(origin, path), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	resultsActionGit(t, origin, "add", "-A")
	resultsActionGit(t, origin, "commit", "-q", "-m", "the probe checks of ci.yaml's legs")
	repo := resultsActionRepo{origin: origin, queue: resultsActionGit(t, origin, "rev-parse", "HEAD")}
	resultsActionGit(t, origin, "branch", "queue")
	return repo
}

// ciLegRun runs job's step of the action from ci.yaml as leg 2 of a merge queue's run of ci.yaml
// runs it, with or without the job's token, and answers the rig, the run and the commit.
func (s *resultsActionSuite) ciLegRun(t *testing.T, job string, withToken bool) (*actionsResultsRig, resultsActionRun, string) {
	t.Helper()
	step, ciText := resultsActionCILegStep(t, job)
	if step.With["config"] != "${{ secrets.DISPATCH_RESULTS }}" {
		t.Fatalf("ci.yaml's job %s's step of the action takes the config %q, want ${{ secrets.DISPATCH_RESULTS }}", job, step.With["config"])
	}
	repo := ciLegRepo(t, ciText)
	rig := newActionsResultsRig(t)
	rig.github.mu.Lock()
	rig.github.checkRuns[resultsActionCILegCheckRun] = specCheckRunAnswer{name: job + " (2)", headSHA: repo.queue}
	rig.github.files[repo.queue] = map[string]string{"probes.yaml": resultsActionCISpec}
	rig.github.workflows[repo.queue] = map[string]string{actionsCIWorkflowPath: string(ciText)}
	rig.github.mu.Unlock()
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	served := server.URL
	// The runner gives the step the report pattern with ${{ runner.temp }} read; the leg's evidence
	// step left the probe's report there, as the spec report of one label.
	runnerTemp := t.TempDir()
	pattern := strings.ReplaceAll(step.With["report"], "${{ runner.temp }}", runnerTemp)
	if pattern == step.With["report"] || strings.Contains(pattern, "${{") {
		t.Fatalf("ci.yaml's job %s's step of the action takes the report %q, want a pattern under ${{ runner.temp }}", job, step.With["report"])
	}
	report, err := os.ReadFile(s.report)
	if err != nil {
		t.Fatal(err)
	}
	file := strings.Replace(pattern, "*", "example.probe_test", 1)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, report, 0o644); err != nil {
		t.Fatal(err)
	}
	claims := []func(map[string]any){eventRun("merge_group", actionsQueueRef, repo.queue, resultsActionCILegCheckRun)}
	run := s.runAction(t, rig, repo.checkout(t, "queue"), "merge_group", claims, s.inputsOf(served, actionsProject, map[string]string{"report": pattern}), withToken)
	return rig, run, repo.queue
}

func (s *resultsActionSuite) writesACILegsReport(t *testing.T) {
	rig, run, commit := s.ciLegRun(t, resultsActionCILegJob, true)
	s.wrote(t, rig, run, "merge_group", commit, map[string]string{
		legPassCheck:  "pass " + resultsActionCILegJob + " 2",
		legFailCheck:  "fail " + resultsActionCILegJob + " 2",
		legNoEndCheck: "could_not_run " + resultsActionCILegJob + " 2",
	})
}

func (s *resultsActionSuite) stopsACILegWithNoToken(t *testing.T) {
	rig, run, commit := s.ciLegRun(t, resultsActionCILegJob, false)
	s.wroteNothing(t, rig, run, "the runner gives this job no GitHub OIDC token (a fork's pull request, or a job without id-token: write), so nothing is written")
	if served := rig.readAt(t, commit); len(served) != 0 {
		t.Errorf("GET results at %s answers %d results, want none: %+v", commit, len(served), served)
	}
}
