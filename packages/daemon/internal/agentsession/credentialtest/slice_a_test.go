package credentialtest

import (
	"cmp"
	"os"
	"testing"
)

const postgres = "LEGION_TEST_PG_DSN"

func TestToolUserCannotReadRunCredentials(t *testing.T) {
	runHarness(t, nil,
		"LEGION_HARNESS_E2E_READABLE_RUN_CREDENTIALS="+os.Getenv("LEGION_HARNESS_E2E_READABLE_RUN_CREDENTIALS"),
		"LEGION_HARNESS_E2E_OMIT_TOOL_USER="+os.Getenv("LEGION_HARNESS_E2E_OMIT_TOOL_USER"),
	)
}

const credentialFixtureOverride = "LEGION_HARNESS_CREDENTIAL_FIXTURES"

func credentialFixtureSource() string {
	return cmp.Or(os.Getenv(credentialFixtureOverride), os.Getenv("LEGION_HARNESS_E2E_DEFAULT_CREDENTIAL_FIXTURES"))
}

func TestCredentialFilesUnreadableOnOneHost(t *testing.T) {
	runHarness(t, []File{{
		Source: credentialFixtureSource(), GuestPath: "/credential-fixtures.json", Env: credentialFixtureOverride, Mode: 0o644,
	}})
}

func runHarness(t *testing.T, files []File, env ...string) {
	t.Helper()
	for _, binary := range []struct{ env, path string }{
		{"LEGION_HARNESS_E2E_HARNESS", "/legion-harness"},
		{"LEGION_HARNESS_E2E_TOOLREAP", "/legion-toolreap"},
		{"LEGION_HARNESS_E2E_TOOLWRAP", "/legion-toolwrap"},
		{"LEGION_HARNESS_E2E_MOCKMODEL", "/mockmodel"},
	} {
		files = append(files, File{Source: os.Getenv(binary.env), GuestPath: binary.path, Env: binary.env, Mode: 0o755})
	}
	files = append(files, File{
		Source: os.Getenv("LEGION_HARNESS_E2E_SCENARIO"), GuestPath: GuestDir + "/testdata/scenario.yaml", Mode: 0o644,
	})
	Run(t, os.Getenv("LEGION_TEST_CREDENTIAL_GUEST"), []string{"run", "split"}, files, append(env, postgres+"="+os.Getenv(postgres)))
}

func TestToolIdentity(t *testing.T) {
	leaves := []string{
		"the_tool_user",
		"control:_the_executor's_own_user",
		"file_tools_use_the_tool_identity",
		"a_held_child_refuses_capabilities/exec",
		"a_held_child_refuses_capabilities/file",
	}
	Run(t, os.Getenv("LEGION_TEST_CREDENTIAL_GUEST"), leaves, []File{{
		Source: os.Getenv("LEGION_TEST_TOOLREAP"), GuestPath: "/legion-toolreap", Env: "LEGION_TEST_TOOLREAP", Mode: 0o755,
	}, {
		Source: os.Getenv("LEGION_TEST_TOOLWRAP"), GuestPath: "/legion-toolwrap", Env: "LEGION_TEST_TOOLWRAP", Mode: 0o755,
	}}, []string{postgres + "=" + os.Getenv(postgres)})
}

// TestLostIncarnationRecovery runs the executor's recovery of a lost incarnation against a real
// delegated cgroup v2 subtree: the container's private cgroup namespace.
func TestLostIncarnationRecovery(t *testing.T) {
	t.Parallel()
	runWithCgroups(t, []string{
		"a_shared_prior_whose_reaper_is_gone_is_refused",
		"a_shared_prior_whose_reaper_answers_is_refused",
		"a_prior_of_unknown_evidence_is_refused",
		"a_prior_from_another_host_or_boot_is_refused",
		"a_delegated_prior_whose_reaper_answers_is_ended_through_it",
		"a_delegated_prior_is_recovered_and_the_session_launches_in_a_new_cgroup",
		"a_delegated_prior_is_recovered_and_the_stop_owes_its_open_call_right",
		"a_delegated_prior_whose_call_still_runs_is_adopted_and_ended",
		"a_helper_admitted_before_a_crash_is_aborted_through_its_reaper",
	})
}

// TestAStopCompletesOnTheEvidenceTheExecutorAppends runs the executor's positive shutdown against
// a real delegated cgroup v2 subtree: a stop completes on the evidence the executor appends; a
// launch right whose handoff the log refused holds the stop until the drain's evidence discharges
// it; and a consumer paused past its consume cannot fork after that drain.
func TestAStopCompletesOnTheEvidenceTheExecutorAppends(t *testing.T) {
	t.Parallel()
	runWithCgroups(t, []string{
		"a_tool_ran_and_its_stop_completes",
		"a_failed_handoff_holds_the_stop_until_end_processes_closes_it",
		"a_consumer_paused_past_its_consume_cannot_fork_after_the_drain",
	})
}

// runWithCgroups runs the guest's test of the caller's name in a container whose private cgroup
// namespace gives it a delegated cgroup v2 subtree, with the reaper, the helper and a real log.
// The guest kills and removes only cgroups it makes itself, so WithCgroups' privilege stays
// inside the disposable runner's test Docker. LEGION_REQUIRE_CGROUP2 makes a guest that finds no
// delegation fail rather than skip.
func runWithCgroups(t *testing.T, leaves []string) {
	t.Helper()
	Run(t, os.Getenv("LEGION_TEST_CREDENTIAL_GUEST"), leaves, []File{{
		Source: os.Getenv("LEGION_TEST_TOOLREAP"), GuestPath: "/legion-toolreap", Env: "LEGION_TEST_TOOLREAP", Mode: 0o755,
	}, {
		Source: os.Getenv("LEGION_TEST_TOOLWRAP"), GuestPath: "/legion-toolwrap", Env: "LEGION_TEST_TOOLWRAP", Mode: 0o755,
	}}, []string{postgres + "=" + os.Getenv(postgres), "LEGION_REQUIRE_CGROUP2=1"}, WithCgroups())
}
