package credentialtest

import (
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

func TestCredentialFilesUnreadableOnOneHost(t *testing.T) {
	runHarness(t, []File{{
		Source: os.Getenv("LEGION_HARNESS_CREDENTIAL_FIXTURES"), GuestPath: "/credential-fixtures.json",
		Env: "LEGION_HARNESS_CREDENTIAL_FIXTURES", Mode: 0o644,
	}})
}

func runHarness(t *testing.T, files []File, env ...string) {
	t.Helper()
	for _, binary := range []struct{ env, path string }{
		{"LEGION_HARNESS_E2E_LEGION", "/legion"},
		{"LEGION_HARNESS_E2E_TOOLWRAP", "/legion-toolwrap"},
		{"LEGION_HARNESS_E2E_MOCKMODEL", "/mockmodel"},
	} {
		files = append(files, File{Source: os.Getenv(binary.env), GuestPath: binary.path, Env: binary.env, Mode: 0o755})
	}
	files = append(files, File{
		Source: os.Getenv("LEGION_HARNESS_E2E_SCENARIO"), GuestPath: GuestDir + "/testdata/scenario.yaml", Mode: 0o644,
	})
	Run(t, os.Getenv("LEGION_TEST_CREDENTIAL_GUEST"), files, append(env, postgres+"="+os.Getenv(postgres))...)
}

func TestToolIdentity(t *testing.T) { runExecutorCredential(t) }

func TestHookCredential(t *testing.T) {
	runExecutorCredential(t,
		"LEGION_TEST_HOOK_CREDENTIAL_FILE_READABLE="+os.Getenv("LEGION_TEST_HOOK_CREDENTIAL_FILE_READABLE"))
}

func runExecutorCredential(t *testing.T, env ...string) {
	t.Helper()
	Run(t, os.Getenv("LEGION_TEST_CREDENTIAL_GUEST"), []File{{
		Source: os.Getenv("LEGION_TEST_TOOLWRAP"), GuestPath: "/legion-toolwrap", Env: "LEGION_TEST_TOOLWRAP", Mode: 0o755,
	}}, append(env, postgres+"="+os.Getenv(postgres))...)
}
