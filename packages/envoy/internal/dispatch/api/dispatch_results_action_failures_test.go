package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testtmp"
)

func (s *resultsActionSuite) masksBothURLsOfAFailedWrite(t *testing.T) {
	rig, _ := s.newRig(t)
	normalized := "http://" + testport.Refused(t)
	raw := normalized + "///"
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun),
		s.inputsOf(raw, actionsProject, map[string]string{"outcomes": legPassCheck + "=success"}), true)
	if code, ran := run.codes["report"]; !ran || code != 1 {
		t.Fatalf("report ran=%t exit=%d, want a failed write\n%s%s", ran, code, run.stdout["report"], run.stderr["report"])
	}
	errors := run.annotations("::error")
	if len(errors) != 1 || !strings.Contains(errors[0], normalized) {
		t.Fatalf("the failed write did not print its normalized URL in one error annotation: %q", errors)
	}
	masks := run.leadingMasks()
	for _, value := range []string{raw, normalized} {
		if !slices.Contains(masks, value) {
			t.Errorf("the action did not mask the URL variant %q before the failed write", value)
		}
	}
	rig.holds(t, 0)
}

// Only a job some check names needs the config: once spec-check lists a check of the job, a
// config that is empty, is no JSON object or lacks a field the run's event needs fails the step
// with an error that names what is wrong and quotes no value of the config, before ci-report's
// build, Bun's install, the join or any write.
func (s *resultsActionSuite) failsAConfigThatLacksWhatTheRunNeeds(t *testing.T) {
	rig, served := s.newRig(t)
	noClient := s.configOf(served, actionsProject)
	delete(noClient["tailnet"].(map[string]any)["merge_group"].(map[string]any), "client_id")
	for _, row := range []struct{ name, config, want string }{
		{"no client id of the run's event", s.configInput(noClient), "the input config has no tailnet.merge_group.client_id, or it is empty or no string"},
		{"an empty config", "", "the input config is empty: the calling job passes no DISPATCH_RESULTS secret"},
		{"a config that is no JSON", `{"url": "` + served, "the input config does not read as JSON"},
		{"a config that is no JSON object", `["` + served + `"]`, "the input config is no JSON object"},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := map[string]string{"config": row.config, "report": s.report}
			run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), inputs, true)
			want := "::error title=Dispatch results not written::" + row.want
			if run.codes["plan"] != 1 || !slices.Equal(run.annotations("::error"), []string{want}) {
				t.Fatalf("plan exited %d with the errors %q, want 1 and the one %q\n%s%s", run.codes["plan"], run.annotations("::error"), want, run.stdout["plan"], run.stderr["plan"])
			}
			if run.outputs["join"] != "" || run.joined != nil || run.setUpBun || len(run.installed) != 0 || !slices.Equal(run.built, []string{"spec-check"}) || run.tokens != 1 {
				t.Errorf("the run has the outputs %v, joined %v, set up Bun %v, installed %q, built %q and asked for %d tokens; want no output, no join, no Bun, no install, spec-check alone built and the plan's one token",
					run.outputs, run.joined, run.setUpBun, run.installed, run.built, run.tokens)
			}
			if _, ran := run.codes["report"]; ran {
				t.Errorf("step report ran:\n%s%s", run.stdout["report"], run.stderr["report"])
			}
			// A config that is no JSON has no part the action can mask, and the runner masks the
			// secret whole: no line holds that text.
			private := configStrings(row.config)
			if private == nil && row.config != "" {
				private = []string{row.config}
			}
			for line := range strings.Lines(run.stdout["plan"] + run.stderr["plan"]) {
				if strings.HasPrefix(line, "::add-mask::") {
					continue
				}
				for _, value := range private {
					if strings.Contains(line, value) {
						t.Errorf("step plan printed the config's value %q outside its mask: %q", value, line)
					}
				}
			}
			rig.holds(t, 0)
		})
	}
}

// Project ACME's default repository is not the run's, so the route refuses each write: every
// check of the job still gets its write, each refusal is one error annotation with the check
// and Dispatch's answer, and the step fails after them.
func (s *resultsActionSuite) annotatesEachRefusedWrite(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, specResultsProject, map[string]string{"report": s.report}), true)
	if run.codes["plan"] != 0 || run.codes["report"] != 1 {
		t.Fatalf("plan exited %d and report %d, want 0 and 1\n%s%s", run.codes["plan"], run.codes["report"], run.stdout["report"], run.stderr["report"])
	}
	answer := "REPOSITORY_NOT_THE_PROJECTS: " + actionsRepository + ", the repository of this token's run, is not the default repository of project " + specResultsProject
	var want []string
	for _, check := range []string{legPassCheck, legFailCheck, legNoEndCheck} {
		want = append(want, resultsActionWriteFailed+"check "+check+": "+answer)
	}
	if got := run.annotations("::error"); !slices.Equal(got, want) {
		t.Errorf("the errors are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	rig.holds(t, 0)
}

// A call of the dispatch command that exits 0 and prints no stored result stores nothing, as a
// refused call does: ci-report's line of each such check says stored false, and the step makes
// one error annotation of each, with the check and the line's why, and fails after them.
func (s *resultsActionSuite) annotatesEachCallThatStoredNoResult(t *testing.T) {
	rig, served := s.newRig(t)
	silent := filepath.Join(t.TempDir(), "dispatch.sh")
	if err := os.WriteFile(silent, []byte("exit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true,
		resultsActionVariant{dispatch: silent})
	if run.codes["plan"] != 0 || run.codes["report"] != 1 {
		t.Fatalf("plan exited %d and report %d, want 0 and 1\n%s%s", run.codes["plan"], run.codes["report"], run.stdout["report"], run.stderr["report"])
	}
	var checks, want []string
	for line := range strings.Lines(run.stdout["report"]) {
		var l struct {
			Check  string
			Exit   *int
			Stored *bool
			Why    string
		}
		if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &l) != nil {
			continue
		}
		checks = append(checks, l.Check)
		if l.Exit == nil || *l.Exit != 0 || l.Stored == nil || *l.Stored {
			t.Errorf("ci-report's line of check %s says exit %v and stored %v, want exit 0 and stored false: %s", l.Check, l.Exit, l.Stored, line)
			continue
		}
		want = append(want, resultsActionWriteFailed+"check "+commandText(l.Check)+": "+commandText(l.Why))
	}
	if wantChecks := []string{legPassCheck, legFailCheck, legNoEndCheck}; !slices.Equal(slices.Sorted(slices.Values(checks)), slices.Sorted(slices.Values(wantChecks))) {
		t.Errorf("ci-report printed lines of the checks %q, want one of each of %q", checks, wantChecks)
	}
	if got := run.annotations("::error"); !slices.Equal(got, want) {
		t.Errorf("the errors are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	rig.holds(t, 0)
}

// Two report files of the leg, named as two targets' files are, each hold one run of every test of
// envoy-go / envoy-go's checks: Dispatch keys a result by job and leg alone, so ci-report writes
// no result of them, and its line of each such check has stored false and names both files. The
// step makes one error annotation of each, with the check and the line's why, and fails.
func (s *resultsActionSuite) failsATestInTwoReports(t *testing.T) {
	rig, served := s.newRig(t)
	report, err := os.ReadFile(s.report)
	if err != nil {
		t.Fatal(err)
	}
	events := filepath.Join(testtmp.Without(t, "", resultsActionPatternChars), "go-test-events")
	if err := os.MkdirAll(events, 0o755); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(events, "bazel-legs-1-example.com-acme-probe-claims-claims_test-1-0-1.jsonl")
	b := filepath.Join(events, "forced-order-probe.claims.claims_order_test-AbCdEf.jsonl")
	for _, path := range []string{a, b} {
		if err := os.WriteFile(path, report, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	patterns := filepath.Join(events, "bazel-*.jsonl") + "\n" + filepath.Join(events, "forced-order-*.jsonl")
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": patterns}), true)
	if run.codes["plan"] != 0 || run.codes["report"] != 1 {
		t.Fatalf("plan exited %d and report %d, want 0 and 1\n%s%s", run.codes["plan"], run.codes["report"], run.stdout["report"], run.stderr["report"])
	}
	var want []string
	for _, check := range []struct{ id, test string }{
		{legPassCheck, claimStaysTest},
		{legFailCheck, "example.com/acme/probe/claims TestTheOwnerStaysAfterARestart"},
		{legNoEndCheck, "example.com/acme/probe/slow TestTheSlowReadEnds"},
	} {
		why := fmt.Sprintf("the test %s ran in 2 reports of this job's leg, %s, %s; Dispatch keys a result by job and leg and not by the target, run, shard or attempt a file holds, so no result is written", check.test, filepath.Base(a), filepath.Base(b))
		want = append(want, resultsActionWriteFailed+"check "+check.id+": "+commandText(why))
	}
	if got := run.annotations("::error"); !slices.Equal(got, want) {
		t.Errorf("the errors are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	rig.holds(t, 0)
}
