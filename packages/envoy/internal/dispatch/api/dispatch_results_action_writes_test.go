package api

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testtmp"
)

// storedAt is each result stored at commit, by its check: its verdict, its job and its leg.
func (s *resultsActionSuite) storedAt(t *testing.T, rig *actionsResultsRig, commit string) map[string]string {
	t.Helper()
	stored := map[string]string{}
	for _, result := range rig.readAt(t, commit) {
		p := result.Attestation.Predicate
		stored[p.Check] = p.Verdict + " " + p.Job + " " + p.Leg
	}
	return stored
}

// wrote fails the test unless the run ended green after Bun's install and the join, with the
// tailnet pair of event, and Dispatch holds exactly want, every result of the rig, at commit.
func (s *resultsActionSuite) wrote(t *testing.T, rig *actionsResultsRig, run resultsActionRun, event, commit string, want map[string]string) {
	t.Helper()
	if run.codes["plan"] != 0 || run.codes["report"] != 0 {
		t.Fatalf("plan exited %d and report %d, want 0 and 0\nplan:\n%s%s\nreport:\n%s%s", run.codes["plan"], run.codes["report"],
			run.stdout["plan"], run.stderr["plan"], run.stdout["report"], run.stderr["report"])
	}
	if !run.setUpBun || !slices.Equal(run.installed, []string{"install"}) {
		t.Errorf("the run set up Bun %v and installed the workspace %q times, want Bun set up and one install", run.setUpBun, run.installed)
	}
	wantJoin := maps.Clone(resultsActionTailnetPairs[event])
	wantJoin["tags"], wantJoin["use-cache"], wantJoin["timeout"], wantJoin["retry"] = "tag:dispatch-results", "false", "20s", "2"
	if !maps.Equal(run.joined, wantJoin) {
		t.Errorf("the tailnet step got %v, want %v", run.joined, wantJoin)
	}
	if got := s.storedAt(t, rig, commit); !maps.Equal(got, want) {
		t.Errorf("Dispatch holds at %s\n%v\nwant\n%v", commit, got, want)
	}
	rig.holds(t, len(want))
	if errs := run.annotations("::error"); len(errs) != 0 {
		t.Errorf("the run printed the errors %q", errs)
	}
}

func (s *resultsActionSuite) legs(leg string) map[string]string {
	return map[string]string{
		legPassCheck:  "pass " + legsJob + " " + leg,
		legFailCheck:  "fail " + legsJob + " " + leg,
		legNoEndCheck: "could_not_run " + legsJob + " " + leg,
	}
}

func (s *resultsActionSuite) writesALegsReport(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wrote(t, rig, run, "merge_group", s.repo.queue, s.legs("leg 3"))
	if !slices.Equal(run.built, []string{"spec-check", "ci-report"}) {
		t.Errorf("the run built %q, want spec-check, then ci-report", run.built)
	}
}

func (s *resultsActionSuite) writesPastAFailedJoin(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true, resultsActionVariant{joinFails: true})
	if run.codes["tailnet"] != 1 {
		t.Fatalf("tailnet exited %d, want the failed join", run.codes["tailnet"])
	}
	s.wrote(t, rig, run, "merge_group", s.repo.queue, s.legs("leg 3"))
	want := "::notice title=Dispatch tailnet join failed::The Tailscale join failed; still reporting results to the configured url"
	if notices := run.annotations("::notice"); !slices.Equal(notices, []string{want}) {
		t.Errorf("the notices are %q, want the one %q", notices, want)
	}
	if run.tokens != 2 {
		t.Errorf("the action asked for %d tokens, want the plan's and the reporter's", run.tokens)
	}
}

// A write token whose exp is 100 s away, less than ci-report's bound of a call and its margin, as
// after a plan, an install and a join that took most of a token's five minutes: before each call
// ci-report asks the runner's token endpoint again, with the runner's bearer and the audience the
// step report hands it, the config's, and every result is written. The stand-in answers that same
// token again, as near its exp, so each of the three calls asks once.
func (s *resultsActionSuite) renewsAWriteTokenNearItsExp(t *testing.T) {
	rig, served := s.newRig(t)
	near := func(claims map[string]any) { claims["exp"] = time.Now().Add(100 * time.Second).Unix() }
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", append(s.queueRunOf(resultsActionLegCheckRun), near),
		s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wrote(t, rig, run, "merge_group", s.repo.queue, s.legs("leg 3"))
	if calls := len(s.legs("leg 3")); run.tokens != 2+calls {
		t.Errorf("the action asked for %d tokens, want the plan's, the report step's and one before each of the %d calls", run.tokens, calls)
	}
}

// R4: success gives pass, failure fail, and cancelled could_not_run; a listed check of another
// job, envoy-go (alone)'s, gets no result.
func (s *resultsActionSuite) writesALegsOutcomes(t *testing.T) {
	rig, served := s.newRig(t)
	outcomes := legPassCheck + "=success\n" + legFailCheck + "=failure\n" + legNoEndCheck + "=cancelled\n" + aloneCheck + "=success\n"
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"outcomes": outcomes}), true)
	s.wrote(t, rig, run, "merge_group", s.repo.queue, s.legs("leg 3"))
}

// A job's name that ends in parentheses of its own is no leg: its check run is its job, and a
// function that read the parentheses as a leg would write the checks of envoy-go / envoy-go.
func (s *resultsActionSuite) writesTheAloneJobsCheck(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionAloneCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wrote(t, rig, run, "merge_group", s.repo.queue, map[string]string{aloneCheck: "pass " + aloneJob + " "})
}

// A pull request's run checks out the merge commit, one commit deep, and its check run names
// the pull request's head: the action fetches the head, plans from its spec files, which lack
// the check its base added, and writes at it.
func (s *resultsActionSuite) writesAPullRequestsLegAtItsHead(t *testing.T) {
	rig, served := s.newRig(t)
	checkout := s.repo.checkout(t, "pull")
	run := s.runAction(t, rig, checkout, "pull_request", s.pullRunInto(resultsActionDefaultBranch), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wrote(t, rig, run, "pull_request", s.repo.head, s.legs("leg 3"))
	if read := rig.readAt(t, s.repo.merged); len(read) != 0 {
		t.Errorf("Dispatch holds %d results at the merge commit, want none", len(read))
	}
}

// A pull request review's run of large-pr-lanes.yaml runs ci.yaml's slow jobs under
// approval: its leg's check run is `approval / envoy-go / envoy-go (leg 3)`, and the action
// reads large-pr-lanes.yaml at the token's workflow_sha as spec-check's and ci-report's
// --caller-workflow, so the leg maps to envoy-go / envoy-go, picks the tailnet entry of its
// event, and writes at its check run's head_sha; the route takes its token, which names no
// base_ref, by its merge commit's first parent, a commit of the default branch.
func (s *resultsActionSuite) writesAReviewsLeg(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "pull"), "pull_request_review", s.reviewRun(), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wrote(t, rig, run, "pull_request_review", s.repo.head, s.legs("leg 3"))
	if read := rig.readAt(t, s.repo.merged); len(read) != 0 {
		t.Errorf("Dispatch holds %d results at the merge commit, want none", len(read))
	}
}

// A Go test job writes several go test -json files, and the step gives report a pattern of
// them: each file it matches is a report of its own, so the probe's report cut in two files
// writes what the whole report writes.
func (s *resultsActionSuite) writesEachFileAPatternMatches(t *testing.T) {
	rig, served := s.newRig(t)
	whole, err := os.ReadFile(s.report)
	if err != nil {
		t.Fatal(err)
	}
	var claims, rest strings.Builder
	for event := range strings.Lines(string(whole)) {
		var e struct{ Package string }
		if err := json.Unmarshal([]byte(event), &e); err != nil {
			t.Fatalf("the probe's report holds a line that is no event: %q (%v)", event, err)
		}
		if e.Package == "example.com/acme/probe/claims" {
			claims.WriteString(event)
		} else {
			rest.WriteString(event)
		}
	}
	events := filepath.Join(testtmp.Without(t, "", resultsActionPatternChars), "go-test-events")
	if err := os.MkdirAll(filepath.Join(events, "cpu"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"claims.jsonl": claims.String(), "rest.jsonl": rest.String(), "cpu/samples.jsonl": "not a go test report\n"} {
		if err := os.WriteFile(filepath.Join(events, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": filepath.Join(events, "*.jsonl")}), true)
	s.wrote(t, rig, run, "merge_group", s.repo.queue, s.legs("leg 3"))
}
