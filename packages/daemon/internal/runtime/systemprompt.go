package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// SystemPromptFile is the name of the file a launch's system prompt is written to, whose path is
// the one value of the agent's `--append-system-prompt` (Oh My Pi) or `--append-system-prompt-file`
// (Claude Code): a pod's launcher writes it into the generation's private directory
// (runtime/sandbox), and a tmux launch and `legion controller start` under the secrets directory
// (WriteSystemPrompt).
//
// The prompt travels as a file because one argv string is bounded: Linux refuses any single
// argument longer than 131072 bytes with its NUL (MAX_ARG_STRLEN), and a deployment's
// instructions alone can bring a root architect's prompt there. A path is a few dozen bytes
// however long the prompt grows. Every other place that passes the path refers here for why.
const SystemPromptFile = "system-prompt.md"

const (
	SystemPromptArmsSuffix   = ".arms.json"
	SystemPromptArmsVariable = "LEGION_SYSTEM_PROMPT_ARMS_FILE"
)

// A trial arm is prepared by the authenticated Oh My Pi extension, not loaded at boot.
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

// ComposePrompt is the one text a launch's agent is started with: the role prompt files
// concatenated, then the repository's role file under the daemon's own preamble
// (RepositoryRolePreamble), then the addressing sentence, then an owner's plan guidance
// (PromptParts.PlanGuidancePath), then the deployment instructions, then one text per arm the
// launch's unit was drawn into, in the order the project's file declares the experiments
// (PromptParts.VariantInstructions), separated by a blank line, each file's trailing newlines
// dropped. A repository role file that is empty or holds only white space adds nothing, as no file
// does. Every launch composes it here, in the daemon, from the daemon's own files and what the
// daemon read: both runtimes and `legion controller start` write the result to a file and hand the
// agent that file's path.
func ComposePrompt(parts PromptParts) (string, error) {
	prompt, _, err := composePrompt(&parts, false)
	return prompt, err
}

// ComposeLaunchPrompt keeps trial arms out of Oh My Pi's persistent boot prompt.
// A tmux relaunch can reuse the same path while the daemon issues a new generation for that claim.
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
	if parts.Work != "" {
		fragments = append(fragments, parts.Work)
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

// RepositoryRolePreamble is the daemon's own heading and sentence before a repository's role file
// in a composed prompt (ComposePrompt): the file comes after Legion's role text and applies over it
// for that repository's work, except where it would change how the role works with the daemon.
const RepositoryRolePreamble = "## Your repository's guidance for this role\n\n" +
	"The text below is your repository's guidance for this role, and for that repository's work it applies over the text above, " +
	"except where it would change your task, your handoff or your `legion` operations."

// PromptTooLarge is a pod's launch refused because the one start frame that carries its role's
// composed system prompt to the pod's launcher, Frame bytes long, would be longer than the
// shimwire.MaxFrameBytes a launcher reads in one frame: the one bound left on a prompt once it no
// longer rides an argument, and one the daemon must meet itself. The daemon sets no bound of its
// own on a model's context, which it cannot read; Oh My Pi answers a request too large for its
// model. Nothing of the launch was started, and every try composes the same text from the same
// files until the deployment changes them, or, for a role of the issue's plan, until a later
// version of the plan changes its prompt, so supervise charges it no launch failure and fails the
// claim at once with this sentence, which names the role, the prompt's size and the limit
// (promptRefused).
type PromptTooLarge struct {
	Role  claim.Role
	Bytes int
	Frame int
}

func (e *PromptTooLarge) Error() string {
	return fmt.Sprintf("the %s's system prompt is %d bytes, and the start frame that carries it to its pod's launcher would be %d bytes, larger than the %d bytes a launcher reads in one frame",
		e.Role, e.Bytes, e.Frame, shimwire.MaxFrameBytes)
}

// WriteSystemPrompt writes text, a composed system prompt, to `<state_dir>/secrets/<owner>-system-prompt.md`
// as every secret file under stateDir is written (WriteSecretFile: 0600 in the 0700 secrets
// directory, replaced whole, and under a pane user the group's instead), and returns that path,
// the one the caller hands the agent. A tmux
// launch names the file for its claim token, so the daemon prunes it with the claim's other files
// (SecretsDir) and every launch of the claim rewrites it once its previous process is gone;
// `legion controller start` names it for its run (controllerStart), since two runs of it may
// overlap. It is written before the command that names it runs: Oh My Pi reads a value with no
// newline as a file once, at startup, and takes one it cannot open as the prompt's text itself,
// saying nothing.
func WriteSystemPrompt(stateDir, owner, text string, modes paneuser.Modes) (string, error) {
	return WriteSecretFile(stateDir, ClaimFile(claim.Token(owner), SystemPromptFile), "system prompt", text, modes)
}
