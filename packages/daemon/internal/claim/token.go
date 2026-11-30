package claim

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// roleGrammar is the name of a role a deployment defines, at most 32 bytes: the role grammar of
// Dispatch's step record (packages/envoy/internal/dispatch/workflowstore/write.go), which each of
// Legion's six matches. An agent's name, the last part of its token, takes the same grammar, since
// an agent is named for a role.
const roleGrammar = `[a-z][a-z0-9-]{0,31}`

// ProjectKeyPattern is a Dispatch project key, the contract's PROJECT_KEY_PATTERN
// (packages/contracts/src/dispatch-tools.ts): a capital letter, then one to nine capitals or
// digits. IsProjectKey is the one test of it, and a refusal that names the rule quotes this.
// TestTheProjectKeyPatternIsTheContractsOwn holds it to the contract's own.
const ProjectKeyPattern = `^[A-Z][A-Z0-9]{1,9}$`

var (
	// issueKey is a Dispatch issue key, the one shape an issue has (legion-roles.ts:30).
	issueKey = regexp.MustCompile(`^([A-Z][A-Z0-9]*)-([0-9]+)$`)
	// projectKey is ProjectKeyPattern compiled.
	projectKey = regexp.MustCompile(ProjectKeyPattern)
	// projectToken is a project as a token spells it (legion-roles.ts:28).
	projectToken = regexp.MustCompile(`^[a-z0-9]+$`)
	// roleName is a role's name alone (IsRole), and an agent's (AgentToken).
	roleName = regexp.MustCompile(`^` + roleGrammar + `$`)
	// agentToken is a claim token of an issue cut after its fourth "-": the issue's part (group 1),
	// `legion-<project>-<issue project>-<number>`, three parts with no dash in them, of which the
	// issue project (group 2) and the number (group 3) are the issue's key as the token spells it,
	// then the agent's name (group 4), which can hold dashes of its own.
	agentToken = regexp.MustCompile(`^(legion-[^-]+-([^-]+)-([^-]+))-(` + roleGrammar + `)$`)
	// notAlphanumeric is everything ProjectToken drops.
	notAlphanumeric = regexp.MustCompile(`[^a-z0-9]`)
)

// Roles are Legion's six roles, in the order of the default steps (each task names its own). A
// claim can also be on a role the deployment defines (IsRole).
var Roles = []Role{RoleArchitect, RolePlanner, RoleImplementer, RoleTester, RoleReviewer, RoleMerger}

// ProjectToken is the project as every token, and the private tmux server, spell it: the
// operator's `project` lowercased with every character outside [a-z0-9] dropped — the shipped
// daemon's rule (`legionProjectToken`, packages/contracts/src/legion-roles.ts), so `cybermonklabs/legion`
// names the same role topics under either daemon.
func ProjectToken(project string) (string, error) {
	token := notAlphanumeric.ReplaceAllString(strings.ToLower(project), "")
	if token == "" {
		return "", fmt.Errorf("project %q must include at least one alphanumeric character", project)
	}
	return token, nil
}

// IsIssueKey reports whether key is a Dispatch issue key (`LEGION-208`).
func IsIssueKey(key string) bool { return issueKey.MatchString(key) }

// IsProjectKey reports whether key is a Dispatch project key (`LEGION`), as the contract reads one.
func IsProjectKey(key string) bool { return projectKey.MatchString(key) }

// KeyOfProject reports whether an outbox row keyed key belongs to project: the key's part before
// its first `-` — the whole key where it has none, as a row keyed by a project itself is (a pause's
// stop of a claim of another project's issue, a controller notice, the gated-steps publish) — is
// project, compared without regard to case, so that project may be the Dispatch key (`LEGION`) or
// the claim token's project (`legion`, which ProjectToken lowercases one to one from every key a
// Dispatch project has).
//
// It is the one rule every write of an outbox row by key takes (internal/daemon's projectRecords
// and workflowRuntime.enqueueRoleHolders; internal/store's queuesRoleHolders, EnqueueRoleHolders
// and insertOutboxRow), and the rule the outbox's run reads from the other side (record's
// dueRowsSQL, whose `split_part(outbox.issue, '-', 1)` is the same part). A row keyed otherwise is
// run only by the daemon whose project its key names, against that daemon's own claims, so a daemon
// that writes it writes into another project's work.
func KeyOfProject(project, key string) bool {
	keyProject, _, _ := strings.Cut(key, "-")
	return strings.EqualFold(keyProject, project)
}

// ErrKeyOfAnotherProject is the refusal of a write of an outbox row whose key is not of the
// writer's project (KeyOfProject), by a write whose caller names the row by the id it answers:
// internal/daemon's projectRecords.EnqueueID and internal/store's insertOutboxRow. An id of no row
// would name nothing — the decisions a start claims, the stop a pause released, a release's mark —
// so the write fails instead, and the caller's transaction rolls back.
var ErrKeyOfAnotherProject = errors.New("the outbox row is keyed by another project's issue, whose rows only that project's daemon runs")

// IsRole reports whether a claim can be on role: one of Legion's six, a role the deployment
// defines or a role the plan of the claim's issue defines, a name of `^[a-z][a-z0-9-]{0,31}$`. The
// controller and the sub-owner (RoleSubOwner) are none: the controller's claim holds no issue, and
// no pod's role list holds the sub-owner, which writes the parts of a task in Dispatch. So
// NewToken builds a token of neither, and neither the deployment's settings nor a plan define a
// role of either name.
func IsRole(role Role) bool {
	return role != RoleController && role != RoleSubOwner && roleName.MatchString(string(role))
}

// IsRoleName reports whether name is of the role grammar, `^[a-z][a-z0-9-]{0,31}$`, the one form
// Dispatch's step record takes for a role's name and a role's type. The controller's name is of it,
// and is no role of a claim (IsRole).
func IsRoleName(name string) bool { return roleName.MatchString(name) }

// IsBuiltin reports whether role is one of Legion's six (Roles), and no role of the deployment.
func IsBuiltin(role Role) bool { return slices.Contains(Roles, role) }

// RoleRank is role's place in Roles; a role outside them, a role of the deployment, goes after
// every one of them.
func RoleRank(role Role) int {
	if i := slices.Index(Roles, role); i >= 0 {
		return i
	}
	return len(Roles)
}

// IsDeploymentRole reports whether role is a valid issue claim role outside Legion's six: a role
// the deployment defines or a role the plan of the claim's issue defines, which the name alone
// does not tell apart. To check whether that role is configured, consult the deployment and the
// issue's plan.
func IsDeploymentRole(role Role) bool { return IsRole(role) && !IsBuiltin(role) }

// NewToken is the token of the agent named for role on issue, AgentToken(project, issue,
// Agent(role)): `legion-<project>-<issue project, lowercased>-<number>-<role>`, byte for byte the
// shipped roleToken (packages/contracts/src/legion-roles.ts:48-55). It refuses a name that is no
// role (IsRole), which its callers read as "no claim of this role". project is already a
// ProjectToken.
func NewToken(project, issue string, role Role) (Token, error) {
	if !IsRole(role) {
		return "", fmt.Errorf("claim token: %q is not a role", role)
	}
	return AgentToken(project, issue, Agent(role))
}

// AgentToken is the claim token of agent on issue: `legion-<project>-<issue project,
// lowercased>-<number>-<agent>`. The token is the Envoy role the agent claims, so it has Envoy's
// role-token shape, and a peer that derives it from the issue and the name in either language
// reaches the same agent. It refuses a name outside the role grammar (roleName), and the
// controller's name, which names no agent of an issue. project is already a ProjectToken.
func AgentToken(project, issue string, agent Agent) (Token, error) {
	if !projectToken.MatchString(project) {
		return "", fmt.Errorf("claim token: project %q is not a project token", project)
	}
	match := issueKey.FindStringSubmatch(issue)
	if match == nil {
		return "", fmt.Errorf("claim token: %q is not an issue key", issue)
	}
	if !roleName.MatchString(string(agent)) || agent == Agent(RoleController) {
		return "", fmt.Errorf("claim token: %q is not an agent name", agent)
	}
	return Token(fmt.Sprintf("legion-%s-%s-%s-%s", project, strings.ToLower(match[1]), match[2], agent)), nil
}

// Cut splits a claim's token into the issue's part, `legion-<project>-<issue>`, which every claim
// of the issue shares, and the name of the agent it ends in: everything after the fourth "-",
// which can hold dashes of its own (`implementer-2`). ok is false for a token with no issue's part
// or no agent's name, such as the controller's, and for one that ends in the controller's name,
// which no agent of an issue has (AgentToken).
func (t Token) Cut() (issue string, agent Agent, ok bool) {
	match := t.agentMatch()
	if match == nil {
		return string(t), "", false
	}
	return match[1], Agent(match[4]), true
}

// IssueKey is the Dispatch key of the issue t's claim is on, read back from the issue project and
// the number agentToken matched in t: the project upper-cased, since a key's project is upper-case
// letters and digits, which AgentToken lowercases one to one, then the number. ok is false where
// Cut's is.
func (t Token) IssueKey() (string, bool) {
	match := t.agentMatch()
	if match == nil {
		return "", false
	}
	return strings.ToUpper(match[2]) + "-" + match[3], true
}

// IsArchitect says whether t is the claim of an issue's architect: a claim of an issue's agent
// (Cut) whose agent is the architect, the one agent of an issue the role architect names.
func (t Token) IsArchitect() bool {
	_, agent, ok := t.Cut()
	return ok && agent == Agent(RoleArchitect)
}

// agentMatch is t's match of agentToken, its groups by their numbers there, and nil for a token
// that does not match or that ends in the controller's name, the tokens Cut and IssueKey refuse.
func (t Token) agentMatch() []string {
	match := agentToken.FindStringSubmatch(string(t))
	if match == nil || match[4] == string(RoleController) {
		return nil
	}
	return match
}

// Project is the project token t was built from (ProjectToken), its part after `legion-` and
// before the issue's, so a reader holding one claim of an issue can build the token of another
// claim of it with NewToken or AgentToken, which check what they build. ok is false for a token
// that is no claim of an issue's agent (Cut).
func (t Token) Project() (project string, ok bool) {
	issue, _, ok := t.Cut()
	if !ok {
		return "", false
	}
	project, _, _ = strings.Cut(strings.TrimPrefix(issue, "legion-"), "-")
	return project, true
}

// Slot is the slot of its pod that the process of t's claim runs in: the name of the agent a claim
// of an issue ends in (Cut), which can be no role (`implementer-2`), and the controller's name for
// the controller's token, whose pod has that one slot. It is the one rule of a slot, and it reads
// no role: a claim's role is the role of the step its agent runs now, which changes as the agent
// re-roles, and its slot does not. ok is false for a token that is neither, which has no slot.
func (t Token) Slot() (Agent, bool) {
	if t.IsController() {
		return Agent(RoleController), true
	}
	_, agent, ok := t.Cut()
	return agent, ok
}

// ControllerToken is the project controller's role token, `legion-<project>-controller`
// (legion-roles.ts:66-69). project is already a ProjectToken.
func ControllerToken(project string) Token { return Token("legion-" + project + "-controller") }

// IsController says whether t is the project controller's token, ControllerToken(p) for a project
// token p.
func (t Token) IsController() bool {
	project, prefixed := strings.CutPrefix(string(t), "legion-")
	project, suffixed := strings.CutSuffix(project, "-"+string(RoleController))
	return prefixed && suffixed && projectToken.MatchString(project)
}
