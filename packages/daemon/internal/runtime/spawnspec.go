package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func IsEnvName(name string) bool { return envName.MatchString(name) }

func SecretsDir(stateDir string) string { return filepath.Join(stateDir, "secrets") }

func SecretFilePath(stateDir, name string) string { return filepath.Join(SecretsDir(stateDir), name) }

type ControllerCredential func(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error)

var ErrNoGitHubOwner = errors.New("the App is installed on no account, so there is no GitHub owner to mint a lease for")

// CredentialRefused is a launch whose GitHub token GitHub refused for a role of it: the App's
// installation on the owner is missing or suspended, or grants nothing the token asks for
// (appauth's LaunchFailure). Its message is Err's. Nothing was started, and every later try meets
// the same answer until a person changes the installation, so the caller charges no launch failure
// and holds the launch with the refusal on the claim (supervise's credentialHeld).
type CredentialRefused struct{ Err error }

func (e *CredentialRefused) Error() string { return e.Err.Error() }
func (e *CredentialRefused) Unwrap() error { return e.Err }

// CredentialWaits is a launch whose GitHub token could not be minted for a reason a later try may
// not meet: no answer, an outage, a rate limit, a grant that waits on a person, or a failure of the
// App's token_command that does not say which (appauth's LaunchFailure). Its message is Err's.
// RetryAfter is the wait GitHub's rate limit asked for, zero where it asked none. The caller
// charges no launch failure and tries again after its backoff, or after RetryAfter where that is
// longer (supervise's credentialWaits).
type CredentialWaits struct {
	Err        error
	RetryAfter time.Duration
}

func (e *CredentialWaits) Error() string { return e.Err.Error() }
func (e *CredentialWaits) Unwrap() error { return e.Err }

func GHConfigDir(stateDir string, token claim.Token) string {
	return SecretFilePath(stateDir, string(token)+claim.GHDirSuffix)
}

// AgentSecretsDir is a tmux pane's own agent-secrets directory under dispatch_token_broker, its
// AGENT_SECRETS_KEY_DIR: `<state_dir>/secrets/<claim>-agent_secrets`, holding the key.pem of the
// key the pane's `dispatch` proves its trades at the secrets broker with, which each launch makes
// afresh, and the record of the launch's registration of that key. It is named for its claim token
// so the daemon prunes it with the claim's other secret files (ClaimOwns); its name holds a "_",
// which no claim token holds, so it is never another claim's boot token file.
func AgentSecretsDir(stateDir string, token claim.Token) string {
	return SecretFilePath(stateDir, ClaimFile(token, agentSecretsDirName))
}

const agentSecretsDirName = "agent_secrets"

// IsClaimDir reports whether name, a directory of SecretsDir, is named as a claim's directory is:
// its gh directory (GHConfigDir) or its agent-secrets directory (AgentSecretsDir). Every other
// directory there is the daemon's own, such as the provider-env directory, and outlives every
// claim.
func IsClaimDir(name string) bool {
	return strings.HasSuffix(name, claim.GHDirSuffix) || strings.HasSuffix(name, "-"+agentSecretsDirName)
}

const RolePromptFile = "role-prompt.md"

func ClaimFile(token claim.Token, name string) string {
	return string(token) + "-" + name
}

var claimFiles = func() []string {
	names := []string{SystemPromptFile, SystemPromptFile + SystemPromptArmsSuffix, RolePromptFile}
	for _, secret := range LaunchSecrets {
		names = append(names, strings.ToLower(secret))
	}
	return names
}()

// claimFiles, each a file, and the claim's gh directory (GHConfigDir) and agent-secrets directory
// (AgentSecretsDir), each a directory. A name is
func ClaimOwns(token claim.Token, name string, dir bool) bool {
	rest, ok := strings.CutPrefix(name, string(token))
	switch {
	case !ok:
		return false
	case dir:
		return rest == claim.GHDirSuffix || rest == "-"+agentSecretsDirName
	case rest == "":
		return true
	}
	file, ok := strings.CutPrefix(rest, "-")
	return ok && slices.Contains(claimFiles, file)
}

func ValidateSpawnSpec(spec SpawnSpec, runtimeOwned map[string]bool) error {
	if spec.Claim == "" {
		return errors.New("spawn: no claim token")
	}
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("spawn %s: "+format, append([]any{spec.Claim}, args...)...)
	}
	if spec.Role == claim.RoleController {
		if err := validateControllerShape(spec, refuse); err != nil {
			return err
		}
	} else if err := validateClaimShape(spec, refuse); err != nil {
		return err
	}
	if len(spec.Prompt.RolePromptPaths) == 0 {
		return refuse("no role prompt")
	}
	for _, instruction := range spec.Prompt.VariantInstructions {
		if instruction.Path != "" && !filepath.IsAbs(instruction.Path) {
			return refuse("the variant instructions %q is not an absolute path", instruction.Path)
		}
	}
	backend, err := LookupBackend(spec.Backend)
	if err != nil {
		return refuse("%v", err)
	}
	if !backend.Runs(spec.Role) {
		return refuse("the %s does not run on %s (%s), which runs only %s: %s", spec.Role, Of(spec.Backend), backend.Name, backend.RunsWhat(), backend.Why)
	}
	for _, name := range slices.Sorted(maps.Keys(spec.Env)) {
		switch {
		case !IsEnvName(name):
			return refuse("Env name %q is not an environment variable name", name)
		case runtimeOwned[name]:
			return refuse("Env sets %s, which the runtime sets itself", name)
		case HoldsSecretValue(name):
			return refuse("Env carries %s, a credential-shaped name; a secret travels in Secrets, as a file", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(spec.Secrets)) {
		pointer := name + "_FILE"
		switch {
		case !IsEnvName(name):
			return refuse("secret %q is not an environment variable name", name)
		case runtimeOwned[pointer]:
			return refuse("secret %s's pointer %s is a variable the runtime sets itself", name, pointer)
		case spec.Env[pointer] != "":
			return refuse("secret %s's pointer %s is also set in Env", name, pointer)
		}
	}
	return nil
}

func validateClaimShape(spec SpawnSpec, refuse func(string, ...any) error) error {
	for _, field := range []struct{ name, value string }{
		{"project", spec.Project}, {"tree", spec.Tree}, {"issue", spec.Issue},
		{"role", string(spec.Role)}, {"boot token", spec.BootToken},
	} {
		if field.value == "" {
			return refuse("no %s", field.name)
		}
	}
	for _, key := range []struct{ name, value string }{{"tree", spec.Tree}, {"issue", spec.Issue}} {
		if !claim.IsIssueKey(key.value) {
			return refuse("%s %q is not an issue key", key.name, key.value)
		}
	}
	if !claim.IsRole(spec.Role) {
		return refuse("%q is not a role", spec.Role)
	}
	_, name, ok := spec.Claim.Cut()
	if !ok {
		return refuse("the claim token names no agent of an issue")
	}
	token, err := claim.AgentToken(spec.Project, spec.Issue, name)
	if err != nil {
		return refuse("%w", err)
	}
	if token != spec.Claim {
		return refuse("the claim token of %s/%s/%s is %s", spec.Project, spec.Issue, name, token)
	}
	if !spec.Repository.IsZero() && spec.DefaultBranch == "" {
		return refuse("no default branch for repository %s", spec.Repository)
	}
	return nil
}

func validateControllerShape(spec SpawnSpec, refuse func(string, ...any) error) error {
	for _, field := range []struct{ name, value string }{{"project", spec.Project}, {"boot token", spec.BootToken}} {
		if field.value == "" {
			return refuse("no %s", field.name)
		}
	}
	if !claim.IsController(spec.Role, spec.Issue, spec.Tree) {
		return refuse("the controller's claim is on no issue and no tree (issue %q, tree %q)", spec.Issue, spec.Tree)
	}
	if token := claim.ControllerToken(spec.Project); token != spec.Claim {
		return refuse("the controller's claim token of project %s is %s", spec.Project, token)
	}
	if !spec.Repository.IsZero() {
		return refuse("the controller works no repository (got %s)", spec.Repository)
	}
	if spec.DefaultBranch != "" {
		return refuse("the controller works no repository, so it has no default branch (got %s)", spec.DefaultBranch)
	}
	if len(spec.Variants) > 0 {
		return refuse("the controller runs in no tree, so it is in no experiment")
	}
	if len(spec.Prompt.VariantInstructions) > 0 {
		return refuse("the controller is told no variant instructions (got %s)", spec.Prompt.VariantInstructions[0].Path)
	}
	if spec.IssueTrailer != "" {
		return refuse("the controller works no repository and no issue, so it stamps nothing into a commit (got %s)", spec.IssueTrailer)
	}
	return nil
}
