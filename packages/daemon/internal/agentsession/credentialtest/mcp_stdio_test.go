package credentialtest

import (
	"os"
	"testing"
)

func TestStdioCredential(t *testing.T) {
	Run(t, os.Getenv("LEGION_TEST_CREDENTIAL_GUEST"), []File{{
		Source: os.Getenv("LEGION_MCPTESTSERVER"), GuestPath: "/mcptestserver",
		Env: "LEGION_MCPTESTSERVER", Mode: 0o755,
	}})
}
