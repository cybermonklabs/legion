package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

const SystemPromptFile = "system-prompt.md"

const (
	SystemPromptArmsSuffix   = ".arms.json"
	SystemPromptArmsVariable = "LEGION_SYSTEM_PROMPT_ARMS_FILE"
)

type promptArm struct {
	Experiment string `json:"experiment"`
	Arm        string `json:"arm"`
	Text       string `json:"text"`
}

type promptArmManifest struct {
	Claim      claim.Token `json:"claim"`
	Generation uint64      `json:"generation"`
	Issue      string      `json:"issue"`
	Arms       []promptArm `json:"arms"`
}

func ComposePrompt(parts PromptParts) (string, error) {
	prompt, _, err := composePrompt(&parts, false)
	return prompt, err
}

func ComposeLaunchPrompt(spec *SpawnSpec) (prompt, armsFile string, err error) {
	prompt, arms, err := composePrompt(&spec.Prompt, Of(spec.Backend) == BackendOmp)
	if err != nil || len(arms) == 0 {
		return prompt, "", err
	}
	data, err := json.Marshal(promptArmManifest{
		Claim: spec.Claim, Generation: spec.Generation, Issue: spec.Issue, Arms: arms,
	})
	return prompt, string(data), err
}

func composePrompt(parts *PromptParts, separateTrial bool) (string, []promptArm, error) {
	var role strings.Builder
	for _, path := range parts.RolePromptPaths {
		text, err := os.ReadFile(path)
		if err != nil {
			return "", nil, fmt.Errorf("prompt file: %w", err)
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
				return "", nil, err
			}
		}
	}
	var arms []promptArm
	for _, instruction := range parts.VariantInstructions {
		if separateTrial && instruction.LiveTrial {
			var passage string
			if instruction.Path != "" {
				text, err := os.ReadFile(instruction.Path)
				if err != nil {
					return "", nil, fmt.Errorf("prompt file: %w", err)
				}
				passage = strings.TrimRight(string(text), "\n")
			}
			arms = append(arms, promptArm{instruction.Experiment, instruction.Arm, passage})
		} else if instruction.Path != "" {
			if err := appendFile(instruction.Path); err != nil {
				return "", nil, err
			}
		}
	}
	return strings.Join(fragments, "\n\n"), arms, nil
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
