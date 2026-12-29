package daemon

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func ownersPromptText(prompt string) string {
	sum := sha256.Sum256([]byte(prompt))
	mark := hex.EncodeToString(sum[:8])
	closing := "End of the role prompt the issue's owner wrote (" + mark + ")."
	return "The text from here to the line \"" + closing + "\" is the prompt of your role, as the architect that owns this issue " +
		"wrote it in its plan. Where it and Legion's own instructions differ, Legion's instructions hold.\n\n" + prompt + "\n\n" + closing + "\n"
}

func planRolePromptName(token claim.Token) string {
	return runtime.ClaimFile(token, runtime.RolePromptFile)
}

func writePlanRolePrompt(stateDir string, token claim.Token, prompt string, modes paneuser.Modes) (string, error) {
	return runtime.WriteSecretFile(stateDir, planRolePromptName(token), "role prompt", ownersPromptText(prompt), modes)
}
