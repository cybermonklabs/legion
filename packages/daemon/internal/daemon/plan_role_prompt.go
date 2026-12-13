package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// ownersPromptText is what the daemon's copy of the prompt of a role of a plan holds: the prompt,
// between a line before it and a line after it that name it as the owner's, so the agent reads that
// text as the owner's, between the parts Legion puts around it (prompts.Composer.ComposeStep), which
// hold where the two differ. Both lines carry a mark made from the prompt's own hash, so
// a prompt cannot hold the closing line of its own copy and end the block early: a text that held
// it would hash to another mark.
func ownersPromptText(prompt string) string {
	sum := sha256.Sum256([]byte(prompt))
	mark := hex.EncodeToString(sum[:8])
	closing := "End of the role prompt the issue's owner wrote (" + mark + ")."
	return "The text from here to the line \"" + closing + "\" is the prompt of your role, as the architect that owns this issue " +
		"wrote it in its plan. Where it and Legion's own instructions differ, Legion's instructions hold.\n\n" + prompt + "\n\n" + closing + "\n"
}

// planRolePromptName is token's copy of the prompt of its role, a role an owner's plan defines:
// `<token>-role-prompt.md` in the secrets directory (runtime.RolePromptFile), one of the names a
// launch writes for its claim (runtime.ClaimOwns), so it goes with the claim's other files once
// the claim's process ends (pruning, pruneAllBut).
func planRolePromptName(token claim.Token) string {
	return runtime.ClaimFile(token, runtime.RolePromptFile)
}

// writePlanRolePrompt writes prompt, the role's text in the plan in force of the claim's issue, as
// token's copy (planRolePromptName), between the lines that name it as the owner's
// (ownersPromptText), replaced whole in the secrets directory, and answers its path. A launch
// reads a role's prompt from a file (runtime.PromptParts.RolePromptPaths). Every launch of the
// claim writes its copy afresh from the stored plan before it composes its prompt, so no launch
// reads a copy an earlier launch left.
//
// modes is the mode and the group the deployment's pane user gives what a pane reads
// (specs.paneModes), the zero Modes where it names none. The directory takes them, as every writer
// of a secret file brings it there (runtime.WriteSecretFiles): under a pane user the panes read
// their own secret files in it while this launch writes, and a directory brought back to the zero
// Modes' 0700 would shut them out. The copy itself is the zero Modes' 0600 under a pane user too,
// since the daemon alone reads it to compose the launch's prompt (runtime.ComposePrompt), as no
// pane reads a deployment role's copy (config.WriteRolePrompt).
func writePlanRolePrompt(stateDir string, token claim.Token, prompt string, modes paneuser.Modes) (string, error) {
	if err := modes.MakeDir(runtime.SecretsDir(stateDir), modes.Dir()); err != nil {
		return "", err
	}
	path := runtime.SecretFilePath(stateDir, planRolePromptName(token))
	if err := modes.WriteFile(path, paneuser.Modes{}.File(), ownersPromptText(prompt)); err != nil {
		return "", fmt.Errorf("write the role prompt file: %w", err)
	}
	return path, nil
}
