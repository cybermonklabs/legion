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
		{"LEGION_HARNESS_E2E_TOOLWRAP", "/legion-toolwrap"},
		{"LEGION_HARNESS_E2E_MOCKMODEL", "/mockmodel"},
	} {
		files = append(files, File{Source: os.Getenv(binary.env), GuestPath: binary.path, Env: binary.env, Mode: 0o755})
	}
	files = append(files, File{
		Source: os.Getenv("LEGION_HARNESS_E2E_SCENARIO"), GuestPath: GuestDir + "/testdata/scenario.yaml", Mode: 0o644,
	})
	Run(t, os.Getenv("LEGION_TEST_CREDENTIAL_GUEST"), []string{"run", "split"}, files, append(env, postgres+"="+os.Getenv(postgres))...)
}

func TestToolIdentity(t *testing.T) {
	runExecutorCredential(t, []string{
		"the_tool_user",
		"control:_the_executor's_own_user",
		"file_tools_use_the_tool_identity",
		"a_held_child_refuses_capabilities/exec",
		"a_held_child_refuses_capabilities/file",
	})
}

// The executor's TestHookCredential has no subtests.
func TestHookCredential(t *testing.T) {
	runExecutorCredential(t, []string{ParentOnly},
		"LEGION_TEST_HOOK_CREDENTIAL_FILE_READABLE="+os.Getenv("LEGION_TEST_HOOK_CREDENTIAL_FILE_READABLE"))
}

func runExecutorCredential(t *testing.T, leaves []string, env ...string) {
	t.Helper()
	Run(t, os.Getenv("LEGION_TEST_CREDENTIAL_GUEST"), leaves, []File{{
		Source: os.Getenv("LEGION_TEST_TOOLWRAP"), GuestPath: "/legion-toolwrap", Env: "LEGION_TEST_TOOLWRAP", Mode: 0o755,
	}}, append(env, postgres+"="+os.Getenv(postgres))...)
}
