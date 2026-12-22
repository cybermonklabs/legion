package credentialtest

import (
	"os"
	"testing"
)

func TestDriverHostStdioCredential(t *testing.T) { runMCPCredential(t) }

func TestMCPServersCannotReadCredentials(t *testing.T) { runMCPCredential(t) }

func TestMCPCredentialFaults(t *testing.T) { runMCPCredential(t) }

func runMCPCredential(t *testing.T) {
	t.Helper()
	runHarness(t, []File{
		{
			Source: os.Getenv("LEGION_HARNESS_E2E_MCPSERVER"), GuestPath: "/mcptestserver",
			Env: "LEGION_HARNESS_E2E_MCPSERVER", Mode: 0o755,
		},
		{
			Source:    os.Getenv("LEGION_HARNESS_CREDENTIAL_FIXTURES"),
			GuestPath: GuestDir + "/testdata/credential-fixtures.json", Mode: 0o644,
		},
	})
}
