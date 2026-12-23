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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
)

// envName is a name a shell accepts as a variable, which is also a valid Kubernetes Secret key.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// IsEnvName reports whether name is one a shell accepts as an environment variable's.
func IsEnvName(name string) bool { return envName.MatchString(name) }

// SecretsDir is `<state_dir>/secrets`, where secret files live under a state directory. Under a
// daemon's state directory the daemon prunes it (internal/daemon/secrets.go): a claim's files go
// when the claim is written with no process, and at boot every regular file that no claim with a
// process owns goes, except the Dispatch token file; subdirectories are never pruned, except a
// claim's `-gh` directory (GHConfigDir), which goes with the claim's files. A claim owns the names
// ClaimOwns lists for its token and no other, and a file the daemon holds across claims is a
// subdirectory (config.ProviderEnvDir) or is kept by name in boot's prune. In a Sandbox pod it is
// on the worker container's memory-backed state volume, which goes with the pod.
func SecretsDir(stateDir string) string { return filepath.Join(stateDir, "secrets") }

// SecretFilePath is the secret file name in SecretsDir: `<state_dir>/secrets/<name>`.
func SecretFilePath(stateDir, name string) string { return filepath.Join(SecretsDir(stateDir), name) }

// ControllerCredential is the daemon's one function a runtime calls for the project controller's
// own gh bundle (appauth.ControllerCredential), which answers by default owner where a role's
// credential (appauth.RoleCredential) answers by repository: a controller works no repository,
// so a bundle asked for by one would take its default from the first owner the project serves,
// sorted, and a project that gained an owner sorting before it would move a running controller's
// default away from the directory its launch fixed as GH_CONFIG_DIR. A refresh asks it for the
// owner the controller's launch recorded; a launch asks for none, taking the first owner, which
// is the default it then records.
type ControllerCredential func(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error)

// ErrNoGitHubOwner is the refusal of a role's credential (appauth.RoleCredential, which a runtime
// reaches through a walk's memo, appauth.Bundles) or of a ControllerCredential when the App is
// installed on no account and the call names no repository, so the bundle has no GitHub owner to
// mint a lease for (appauth's mintBundle). A controller then runs with gh acting as nobody, its gh
// directory empty.
var ErrNoGitHubOwner = errors.New("the App is installed on no account, so there is no GitHub owner to mint a lease for")

// GHConfigDir is the tmux pane's bundle root (LEGION_GH_OWNERS_DIR): `<state_dir>/secrets/<claim>-gh`
// (claim.GHDirSuffix), the directory holding the claim's gh bundle (ghconfig.WriteBundle), named
// for its claim token so the daemon prunes it with the claim's other secret files (ClaimOwns). Its
// default owner's directory (ghconfig.Dir) is the pane's GH_CONFIG_DIR. A pod has no use for it:
// there the files are a Secret volume the manifest mounts.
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

// agentSecretsDirName follows a claim's token and a "-" in the name of its AgentSecretsDir.
const agentSecretsDirName = "agent_secrets"

// IsClaimDir reports whether name, a directory of SecretsDir, is named as a claim's directory is:
// its gh directory (GHConfigDir) or its agent-secrets directory (AgentSecretsDir). Every other
// directory there is the daemon's own, such as the provider-env directory, and outlives every
// claim.
func IsClaimDir(name string) bool {
	return strings.HasSuffix(name, claim.GHDirSuffix) || strings.HasSuffix(name, "-"+agentSecretsDirName)
}

// RolePromptFile follows a claim's token and a "-" in the name of the daemon's copy of the prompt of
// the claim's role, where an owner's plan defines the role (internal/daemon's planRolePromptName).
const RolePromptFile = "role-prompt.md"

// ClaimFile names a file a launch owns in SecretsDir, after its claim's token.
func ClaimFile(token claim.Token, name string) string {
	return string(token) + "-" + name
}

// claimFiles are the names a launch writes for its claim in SecretsDir after the claim's token and
// a "-": the file of each launch secret, named for it lowercased (LaunchSecrets, the tmux runtime's
// secretFiles), the claim's system prompt and its live-trial sidecar, and the daemon's copy of
// its role's prompt (RolePromptFile). The list also covers the boot token file and the gh
// directory (GHConfigDir). Boot pruning uses this list to keep the files of live claims.
// Each suffix holds a "." or a "_", which no claim token holds, so no token followed by "-"
// and one of these suffixes is another claim's token.
var claimFiles = func() []string {
	names := []string{SystemPromptFile, SystemPromptFile + SystemPromptArmsSuffix, RolePromptFile}
	for _, secret := range LaunchSecrets {
		names = append(names, strings.ToLower(secret))
	}
	return names
}()

// ClaimOwns reports whether name, an entry of SecretsDir that is a directory where dir is true, is
// one a launch writes for the claim token: the token itself and token, "-" and a name of
// claimFiles, each a file, and the claim's gh directory (GHConfigDir) and agent-secrets directory
// (AgentSecretsDir), each a directory. A name is
// matched whole, never by a prefix, since one claim's token can extend another's with a "-": a
// role of an owner's plan can be named `reviewer-security` beside Legion's `reviewer`, a second
// agent of a role is named `implementer-2`, and the project controller's token
// `legion-<project>-controller` begins the token of every claim of an issue whose Dispatch
// project is CONTROLLER. A token can end in `-gh`, so the file of its boot token can bear the name
// of the gh directory of the token before it; that name is owned as a directory alone.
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

// SessionStart identifies a launch without passing work content or a credential.
type SessionStart struct {
	Issue, Role, RequestID, AttemptID, SessionID string
	RunEpoch                                     int64
	Mode                                         string
	ModeEpoch                                    int64
	RuntimeHandle                                string
	Architect                                    bool
	AgentKey                                     string
}

var (
	ErrRoleUnavailable  = errors.New("role_unavailable")
	ErrStaleHandle      = errors.New("stale_handle")
	ErrCheckoutMismatch = errors.New("checkout_mismatch")
)

// ValidateSpawnSpec is the refusal every runtime makes before anything touches its disk, its
// server, or its cluster: a spec it could not honour exactly. runtimeOwned is the runtime's own
// set of the variables it sets in the agent's environment itself — each runtime ties it by a test
// to the environment it builds — so a spec that sets one, in Env or as a secret's `<NAME>_FILE`
// pointer, is refused rather than one silently winning. Above all, nothing reaches the agent as a
// plain value that is shaped like a credential: a secret travels in Secrets, and reaches the
// process as a file. A runtime adds its own refusals after this one.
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

// validateClaimShape is a workflow claim's launch: on an issue of a tree, with a role, under the
// token of one agent of that issue.
func validateClaimShape(spec SpawnSpec, refuse func(string, ...any) error) error {
	for _, field := range []struct{ name, value string }{
		{"project", spec.Project}, {"tree", spec.Tree}, {"issue", spec.Issue},
		{"role", string(spec.Role)}, {"boot token", spec.BootToken},
	} {
		if field.value == "" {
			return refuse("no %s", field.name)
		}
	}
	// Each runtime builds the workspace's path from the issue, so the issue is the one shape a
	// Dispatch key has, never a path.
	for _, key := range []struct{ name, value string }{{"tree", spec.Tree}, {"issue", spec.Issue}} {
		if !claim.IsIssueKey(key.value) {
			return refuse("%s %q is not an issue key", key.name, key.value)
		}
	}
	if !claim.IsRole(spec.Role) {
		return refuse("%q is not a role", spec.Role)
	}
	// The token is what every runtime names the claim's workspace, Secret and pod after: the token
	// of one agent of the spec's issue (claim.AgentToken), whose name need not be the spec's role,
	// since an agent runs the steps of each role its key names. A spec whose token is another
	// issue's would run this issue's work under that claim's name, on its workspace and beside its
	// credentials. A token that names no agent of an issue (claim.Token.Cut) is refused.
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
	// Each runtime provisions the issue's workspace at the repository's default branch, by name.
	if !spec.Repository.IsZero() && spec.DefaultBranch == "" {
		return refuse("no default branch for repository %s", spec.Repository)
	}
	return nil
}

// validateControllerShape is the project controller's launch (`controller: daemon`): no issue, no
// tree, no repository and no workspace — the controller works Dispatch, never a checkout — under
// the project's controller token, which every runtime names its Secret and pod after. It is in no
// experiment and is told no variant instructions either: an experiment's unit is a tree or an
// issue of one, and the controller runs in neither. It stamps no issue key into a commit either:
// it works no repository and no issue.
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
