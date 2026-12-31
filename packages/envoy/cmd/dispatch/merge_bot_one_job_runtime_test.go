package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// oneJobCountsUnchanged and oneJobCountsRise are the Bazel out-of-memory counts a one-job run
// reports: unchanged across the run, and with the cgroup's count risen by one.
const (
	oneJobCountsUnchanged = `{"vmstat":{"before":4,"after":4},"cgroup":{"before":1,"after":1},"control":"ran"}`
	oneJobCountsRise      = `{"vmstat":{"before":4,"after":4},"cgroup":{"before":1,"after":2},"control":"ran"}`
)

// oneJobLandRow is one land-mode staging whose single CI job fails as failure says, and the
// verdict, departure and run cause the bot must record for it.
type oneJobLandRow struct {
	name, failure, counts, label, cause string
	pulls                               int
	want                                mergebot.StagingVerdict
}

// TestMergeBotOneJobLandRead holds the rows whose failed job is a test, or whose artifact is
// missing. TestMergeBotOneJobBuildLandRead holds the rows whose failed job is a build. Each row
// starts a server of its own, so the rows are split in two cases to keep each case under its time
// cap on a build pod with 3 CPUs.
func TestMergeBotOneJobLandRead(t *testing.T) {
	t.Parallel()
	runOneJobLandRows(t, []oneJobLandRow{
		{"matching_label_without_inputs", "one", oneJobCountsUnchanged, runtimeBEPFailedLabel, "splits", 3, mergebot.StagingSplits},
		{"unrelated_package", "unrelated", oneJobCountsUnchanged, "//outsider:failed_test", "splits", 3, mergebot.StagingSplits},
		{"multiple_members_without_counts", "one", "", runtimeBEPFailedLabel, "unknown", 3, mergebot.StagingSplits},
		{"missing_artifact", "missing", "", "", "unknown", 3, mergebot.StagingSplits},
		{"singleton_with_label", "one", oneJobCountsUnchanged, runtimeBEPFailedLabel, "splits", 1, mergebot.StagingLeaves},
		{"singleton_test_killed", "test-killed", oneJobCountsUnchanged, runtimeBEPFailedLabel, "unknown", 1, mergebot.StagingUnknown},
		{"singleton_test_oom_count_rose", "one", oneJobCountsRise, runtimeBEPFailedLabel, "unknown", 1, mergebot.StagingUnknown},
		{"singleton_test_without_oom_counts", "one", "", runtimeBEPFailedLabel, "unknown", 1, mergebot.StagingUnknown},
		{"singleton_without_artifact", "missing", "", "", "unknown", 1, mergebot.StagingUnknown},
	})
}

func TestMergeBotOneJobBuildLandRead(t *testing.T) {
	t.Parallel()
	runOneJobLandRows(t, []oneJobLandRow{
		{"singleton_failed_build", "failed-build", oneJobCountsUnchanged, runtimeBEPFailedLabel, "splits", 1, mergebot.StagingLeaves},
		{"singleton_mixed_build_and_killed_test", "failed-build-test-killed", oneJobCountsUnchanged, runtimeBEPFailedLabel + " " + runtimeBEPMixedTestLabel, "unknown", 1, mergebot.StagingUnknown},
		{"singleton_mixed_build_and_killed_test_without_summary", "failed-build-test-killed-no-summary", oneJobCountsUnchanged, runtimeBEPFailedLabel + " " + runtimeBEPMixedTestLabel, "unknown", 1, mergebot.StagingUnknown},
		{"singleton_build_killed", "build-killed", oneJobCountsUnchanged, runtimeBEPFailedLabel, "unknown", 1, mergebot.StagingUnknown},
		{"singleton_build_oom_count_rose", "failed-build", oneJobCountsRise, runtimeBEPFailedLabel, "unknown", 1, mergebot.StagingUnknown},
		{"singleton_build_without_oom_counts", "failed-build", "", runtimeBEPFailedLabel, "unknown", 1, mergebot.StagingUnknown},
		{"singleton_build_without_failure_detail", "build-no-detail", oneJobCountsUnchanged, runtimeBEPFailedLabel, "unknown", 1, mergebot.StagingUnknown},
		{"singleton_without_command_identity", "unstamped", oneJobCountsUnchanged, runtimeBEPFailedLabel, "unknown", 1, mergebot.StagingUnknown},
	})
}

// runOneJobLandRows runs each row as a parallel subtest of t with a land-mode runtime of its own,
// and checks the first group verdict, the departure it records and the run's cause.
func runOneJobLandRows(t *testing.T, rows []oneJobLandRow) {
	t.Helper()
	if *mergeBotRuntimeControl != "" {
		t.Skip("this test does not plant a runtime control")
	}
	requireGroupProofDatabase(t)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startMergeBotRuntime(t, "land", runtimeScenario{
				Name: row.name, Failure: row.failure, OneCIJob: true, Pulls: row.pulls, BazelOOM: row.counts,
			})
			s := h.awaitStaging("the first group verdict", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
			left, err := mergebotstore.New(h.database.Pool).DayStagingLeft(t.Context(), runtimeRepo, s.StartedAt)
			if err != nil {
				t.Fatal(err)
			}
			left = slices.DeleteFunc(left, func(l mergebot.StagingLeftTold) bool { return l.Staging != s.ID })
			if s.Verdict != row.want || len(s.Pushes) != 1 || s.Pushes[0].HasRetry {
				t.Fatalf("staging %+v: want %s and no keyed retry", s, row.want)
			}
			if row.want == mergebot.StagingLeaves {
				if len(left) != 1 || left[0].Number != 1 || left[0].Head != s.Members[0].Head ||
					left[0].Reason != mergebot.LeftFailedAlone || left[0].Run != s.Pushes[0].Run || left[0].Test != row.label {
					t.Fatalf("singleton departure = %+v, want failed alone with %s from run %d", left, row.label, s.Pushes[0].Run)
				}
			} else if len(left) != 0 {
				t.Fatalf("failure without input files attributed a member: %+v", left)
			}
			causes, err := mergebotstore.New(h.database.Pool).RunCausesBetween(t.Context(), runtimeRepo, s.StartedAt, s.EndedAt.Add(time.Microsecond))
			if err != nil {
				t.Fatal(err)
			}
			labels := strings.Fields(row.label)
			if !slices.ContainsFunc(causes, func(c mergebot.RunCause) bool {
				return c.Run == s.Pushes[0].Run && c.Attempt == 1 && c.GroupSHA == s.SHA &&
					c.Verdict == row.cause && len(c.Named) == 0 && slices.Equal(c.Tests, labels)
			}) {
				t.Fatalf("run %d causes %+v: want %s with tests %v and no attributed member", s.Pushes[0].Run, causes, row.cause, labels)
			}
		})
	}
}

const (
	runtimeGroupCheck      = "group-code-check"
	runtimeGroupCheckRun   = "bazel test //acme/widgets:widgets_test"
	runtimeGroupCheckProof = "v-merge-group-check"
)

func TestMergeGroupCIAndDispatchResultsAreIndependent(t *testing.T) {
	t.Parallel()
	requireGroupProofDatabase(t)
	for _, job := range []string{mergebot.CICheck, mergebot.CIOKCheck} {
		for _, row := range []struct {
			red  bool
			name string
		}{
			{true, job + "-red-with-agent-pass"},
			{false, job + "-green-without-agent-result"},
		} {
			if !runtimeSelect(t, "group-ci-and-results", row.name) {
				continue
			}
			switch *mergeBotRuntimeControl {
			case "agent-pass-for-red-group":
				if !row.red {
					continue
				}
			case "green-group-for-agent-result":
				if row.red {
					continue
				}
			}
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				proveGroupCIAndDispatch(t, row.name, job, row.red)
			})
		}
	}
}

func requireGroupProofDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		if *mergeBotRuntimeControl != "" || os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(storetest.DatabaseURLEnv + " must be set for whole-process merge group proof")
		}
		t.Skip(storetest.DatabaseURLEnv + " must be set for whole-process merge group proof")
	}
}

func proveGroupCIAndDispatch(t *testing.T, name, job string, red bool) {
	t.Helper()
	const negativeControl = "Break the code the test covers; the test fails."
	const verification = `:::check{#` + runtimeGroupCheck + ` when="before_merge" run="` + runtimeGroupCheckRun + `" negative_control="` + negativeControl + `"}` + "\n" +
		"The group's code passes its test.\n:::\n"
	scenario := runtimeScenario{Name: name, Pulls: 1, OneCIJob: job == mergebot.CICheck, Verifications: map[int]string{1: verification}}
	if red {
		scenario.Failure = "missing"
		scenario.BeforePublish = func(h *mergeBotRuntime) {
			h.cli("result", "--issue", "ACME-1", "--check", runtimeGroupCheck, "--verdict", "pass",
				"--commit", h.pulls[0].Head, "--run", runtimeGroupCheckRun, "--negative-control", negativeControl)
		}
	}
	h := startMergeBotRuntime(t, "land", scenario)
	s := h.awaitStaging("the merge train's completed decision", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
	h.mu.Lock()
	pull := h.pulls[0]
	h.mu.Unlock()
	h.assert("staging-tested-this-pull", runtimeGroupCheckProof, nil,
		len(s.Members) == 1 && s.Members[0].Number == pull.Number && s.Members[0].Head == pull.Head &&
			len(s.Pushes) == 1 && s.Pushes[0].Run > 0 && !s.Pushes[0].CompletedAt.IsZero(), s)
	conclusion := "success"
	if red {
		conclusion = "failure"
	}
	h.assert("staged-job-conclusion", runtimeGroupCheckProof, nil, h.sawStagedJob(s, job, conclusion),
		fmt.Sprintf("run %d attempt 1 at %s: want completed %s=%s", s.Pushes[0].Run, s.SHA, job, conclusion))

	at := pull.Head
	if !red {
		h.assert("green-group-merges", runtimeGroupCheckProof, nil, s.Verdict == mergebot.StagingPassed && pull.Merged && pull.MergeCommit != "",
			fmt.Sprintf("run %d %s=%s; staging=%s; merged=%t", s.Pushes[0].Run, job, conclusion, s.Verdict, pull.Merged))
		at = pull.MergeCommit
	}
	read := h.cli("results", "--issue", "ACME-1", "--at", at, "--json")
	var body struct {
		Issue  string `json:"issue"`
		Checks []struct {
			BlockID      string             `json:"block_id"`
			When         string             `json:"when"`
			Run          string             `json:"run"`
			CICheck      string             `json:"ci_check"`
			CI           json.RawMessage    `json:"ci"`
			ComparedWith []model.CheckBasis `json:"compared_with"`
			PassStands   struct {
				Answer string `json:"answer"`
				Reason string `json:"reason"`
			} `json:"pass_stands"`
			Results []struct {
				ID      string `json:"id"`
				BlockID string `json:"check_block_id"`
				Commit  string `json:"commit_sha"`
				Verdict string `json:"verdict"`
				Session string `json:"session"`
				Run     string `json:"run"`
			} `json:"results"`
		} `json:"checks"`
	}
	if err := json.Unmarshal([]byte(read), &body); err != nil {
		t.Fatalf("decode dispatch results: %v\n%s", err, read)
	}
	h.assert("named-test-backed-check-present", runtimeGroupCheckProof, nil,
		body.Issue == "ACME-1" && len(body.Checks) == 1 && body.Checks[0].BlockID == runtimeGroupCheck &&
			body.Checks[0].Run == runtimeGroupCheckRun && body.Checks[0].CICheck == "" && body.Checks[0].When == "before_merge" &&
			slices.Equal(body.Checks[0].ComparedWith, []model.CheckBasis{{Kind: model.CheckBasisNamed, Commit: at}}), read)
	check := body.Checks[0]
	if red {
		h.assert("recorded-agent-pass-stands", runtimeGroupCheckProof, nil,
			len(check.CI) == 0 && check.PassStands.Answer == "yes" && len(check.Results) == 1 &&
				check.Results[0].ID != "" && check.Results[0].BlockID == runtimeGroupCheck &&
				check.Results[0].Commit == pull.Head && check.Results[0].Verdict == "pass" && check.Results[0].Run == runtimeGroupCheckRun &&
				check.Results[0].Session == runtimeResultSession, read)
		h.assert("failed-group-does-not-merge", runtimeGroupCheckProof, []string{"agent-pass-for-red-group"},
			!pull.Merged, fmt.Sprintf("run %d %s=%s; staging=%s; merged=%t", s.Pushes[0].Run, job, conclusion, s.Verdict, pull.Merged))
		h.assert("failed-group-decision", runtimeGroupCheckProof, nil, s.Verdict == mergebot.StagingUnknown, s)
		return
	}
	h.assert("green-group-leaves-dispatch-check-unsatisfied", runtimeGroupCheckProof, []string{"green-group-for-agent-result"},
		check.PassStands.Answer == "no" && check.PassStands.Reason == "no_result", read)
	h.assert("green-group-derives-no-dispatch-result", runtimeGroupCheckProof, nil,
		len(check.CI) == 0 && check.Results != nil && len(check.Results) == 0, read)
}
