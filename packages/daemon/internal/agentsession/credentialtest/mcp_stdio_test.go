package credentialtest

import (
	"os"
	"testing"
)

func TestStdioCredential(t *testing.T) {
	leaves := []string{"control:_no_tool_user", "the_tool_user", "ambient_capabilities_stay_with_the_host"}
	Run(t, os.Getenv("LEGION_TEST_CREDENTIAL_GUEST"), leaves, []File{{
		Source: os.Getenv("LEGION_MCPTESTSERVER"), GuestPath: "/mcptestserver",
		Env: "LEGION_MCPTESTSERVER", Mode: 0o755,
	}})
}
