package runtime

import (
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const SystemPromptFile = "system-prompt.md"

func ComposePrompt(parts PromptParts) (string, error) {
	return composePrompt(&parts)
}

func ComposeLaunchPrompt(spec *SpawnSpec) (string, error) {
	return composePrompt(&spec.Prompt)
}

func composePrompt(parts *PromptParts) (string, error) {
	var role strings.Builder
	for _, path := range parts.RolePromptPaths {
		text, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("prompt file: %w", err)
		}
		role.Write(text)
	}
	fragments := []string{strings.TrimRight(role.String(), "\n")}
	if strings.TrimSpace(parts.RepositoryRole) != "" {
		fragments = append(fragments, RepositoryRolePreamble+"\n\n"+strings.TrimRight(parts.RepositoryRole, "\n"))
	}
	if parts.Addressing != "" {
		fragments = append(fragments, parts.Addressing)
	}
	appendFile := func(path string) error {
		text, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("prompt file: %w", err)
		}
		fragments = append(fragments, strings.TrimRight(string(text), "\n"))
		return nil
	}
	for _, path := range [...]string{parts.PlanGuidancePath, parts.DeploymentInstructionsPath} {
		if path != "" {
			if err := appendFile(path); err != nil {
				return "", err
			}
		}
	}
	for _, instruction := range parts.VariantInstructions {
		if instruction.Path != "" {
			if err := appendFile(instruction.Path); err != nil {
				return "", err
			}
		}
	}
	return strings.Join(fragments, "\n\n"), nil
}

const RepositoryRolePreamble = "## Your repository's guidance for this role\n\n" +
	"The text below is your repository's guidance for this role, and for that repository's work it applies over the text above, " +
	"except where it would change your task, your handoff or your `legion` operations. " +
	"A direction to use a merge queue applies only while the base branch has that queue."

type PromptTooLarge struct {
	Role  claim.Role
	Bytes int
	Frame int
}

func (e *PromptTooLarge) Error() string {
	return fmt.Sprintf("the %s's system prompt is %d bytes, and the start frame that carries it to its pod's launcher would be %d bytes, larger than the %d bytes a launcher reads in one frame",
		e.Role, e.Bytes, e.Frame, shimwire.MaxFrameBytes)
}

func WriteSystemPrompt(stateDir, owner, text string, modes paneuser.Modes) (string, error) {
	return WriteSecretFile(stateDir, ClaimFile(claim.Token(owner), SystemPromptFile), "system prompt", text, modes)
}
