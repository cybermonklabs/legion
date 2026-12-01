package claim

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// ProjectKeyPattern is a Dispatch project key, the contract's PROJECT_KEY_PATTERN
// (packages/contracts/src/dispatch-tools-constants.ts): a capital letter, then one to nine capitals or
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
	// notAlphanumeric is everything ProjectToken drops.
	notAlphanumeric = regexp.MustCompile(`[^a-z0-9]`)
	// roleName is the role grammar (IsRoleName).
	roleName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	// roleToken is the token of a claim on an issue's role, the shape NewToken builds and the
	// pattern of Envoy's legionrole (its tokenPattern): the issue's part, `legion-<project>-<issue
	// project, lowercased>-<number>`, then "-" and the role. Neither a project token nor an issue
	// key's two parts hold a "-", so the issue's part is the token's first four fields, and the
	// role is the rest, which may hold a "-" of its own (`code-checker`).
	roleToken = regexp.MustCompile(`^(legion-[a-z0-9]+-[a-z][a-z0-9]*-[0-9]+)-(.+)$`)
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

// IsRoleName reports whether name is of the role grammar, `^[a-z][a-z0-9-]{0,31}$`: the grammar
// IsRole reads, and config's roleWordShape, which reads each role's name the settings give, and
// the grammar of Envoy's legionrole (packages/envoy/internal/legionrole/legionrole.go, Grammar),
// which Dispatch's step record takes too. A plan's step parser (plan.ParseSteps) reads a step's
// role by its own word, plan's nameWord, which has no bound; plan.Validate refuses a step whose
// role neither the deployment nor a role block of the plan defines, and plan.Supported refuses
// every role block in this release, so no step of a role longer than 32 characters is taken.
// Each of Legion's six is of the grammar, and so are the controller's name and the sub-owner's.
func IsRoleName(name string) bool { return roleName.MatchString(name) }

// PodNames are the names of the role grammar that an issue pod uses for itself, which no role a
// deployment defines may take, since a role of that name would be mistaken for them:
//   - `launcher`, `legion-testpg`, `panic` and `runtime` begin lines of the pod's one log that no
//     role wrote: the launcher's own lines (`launcher: `), the test database program's
//     (`legion-testpg: `, the launcher's testPGProgram) and the Go runtime's crash lines of the
//     launcher, PID 1 (`panic: `, `runtime: `). The pod's log puts each role's line behind
//     `<role>: `, and a death report takes every line without a role's prefix as the launcher's own
//     (internal/runtime/sandbox's containerLines), so a role of one of these names would empty the
//     lines that say why the container ended.
//   - `testpg`, `workload-identity` and `session-writer` are directories of the pod's roles
//     directory beside each role's own (launcher.TestPGDirName, WorkloadIdentityDirName and
//     SessionWriterDirName; a role's own is `<roles dir>/<role>`, sandbox's roleDir), so a role of
//     one of these names would be given the pod's test database, its metadata token or its
//     session writer token as its own directory.
//
// Two sites read this list: IsRole, so no token, no `Legion-Role` trailer and no probe flag of
// such a name is taken, and config's legionNames, which `roles` refuses as it refuses Legion's own
// names and its key table lists. isStepRole in packages/contracts/src/legion-roles.ts holds the
// same list (POD_NAMES). Envoy's legionrole.IsRole and Dispatch's step write keep the bare grammar:
// since the loader refuses each of these names, no deployment defines one, so no claim, no plan
// step (register_plan judges a step against the roles the deployment defines, plan.Deployment) and
// no session of such a role exists for them to read.
var PodNames = []Role{"launcher", "legion-testpg", "panic", "runtime", "testpg", "workload-identity", "session-writer"}

// IsRole reports whether a claim of an issue can be on role: a name of the role grammar
// (IsRoleName) but the controller's, the sub-owner's (RoleSubOwner) and the names an issue pod uses
// for itself (PodNames). The controller's claim holds no issue, and no pod's role list holds the
// sub-owner, which writes the parts of a task in Dispatch, so NewToken builds a token of neither.
// Envoy's legionrole.IsRole reads the same grammar and refuses the controller alone, so it takes
// the sub-owner and PodNames, which this refuses. IsRole is the grammar and those exceptions: it
// takes Legion's six (IsBuiltin) and every other name of the grammar (IsDeploymentRole),
// `acceptance`, the name of Legion's own step of acceptance, which the architect works, among them.
// Which of those names a deployment defines is its settings' to say.
func IsRole(role Role) bool {
	return role != RoleController && role != RoleSubOwner && !slices.Contains(PodNames, role) && IsRoleName(string(role))
}

// IsBuiltin reports whether role is one of Legion's six (Roles).
func IsBuiltin(role Role) bool { return slices.Contains(Roles, role) }

// IsDeploymentRole reports whether role is a role a claim of an issue can be on (IsRole) and none
// of Legion's six: the shape of a role a deployment defines. Whether the deployment defines it is
// the deployment's to say (plan.Deployment.Defines).
func IsDeploymentRole(role Role) bool { return IsRole(role) && !IsBuiltin(role) }

// InRoleOrder is roles in the one order Legion lists the roles of an issue: each of Legion's six
// that roles holds, in the order of Roles, then each other role it holds, a role the deployment
// defines, by name; each once, whatever order or repeats roles gives. The sandbox runtime's issue
// pods (its issue roles), each launch's LEGION_ROLE_IDENTITIES (internal/daemon's
// specs.roleIdentities) and `legion jj`'s push step (setAuthors) read it.
func InRoleOrder(roles []Role) []Role {
	ordered := make([]Role, 0, len(roles))
	for _, role := range Roles {
		if slices.Contains(roles, role) {
			ordered = append(ordered, role)
		}
	}
	builtin := len(ordered)
	for _, role := range roles {
		if !IsBuiltin(role) {
			ordered = append(ordered, role)
		}
	}
	slices.Sort(ordered[builtin:])
	return slices.Compact(ordered)
}

// NewToken is the token of the claim on issue's role: `legion-<project>-<issue project,
// lowercased>-<number>-<role>`, byte for byte the shipped roleToken
// (packages/contracts/src/legion-roles.ts:48-55). The token is the Envoy role the agent claims, so
// it has Envoy's role-token shape, and a peer that derives it from the issue and role in either
// language reaches the same agent. project is already a ProjectToken.
func NewToken(project, issue string, role Role) (Token, error) {
	if !projectToken.MatchString(project) {
		return "", fmt.Errorf("claim token: project %q is not a project token", project)
	}
	match := issueKey.FindStringSubmatch(issue)
	if match == nil {
		return "", fmt.Errorf("claim token: %q is not an issue key", issue)
	}
	if !IsRole(role) {
		return "", fmt.Errorf("claim token: %q is not a role", role)
	}
	return Token(fmt.Sprintf("legion-%s-%s-%s-%s", project, strings.ToLower(match[1]), match[2], role)), nil
}

// Cut splits a role claim's token, `legion-<project>-<issue project>-<number>-<role>` (roleToken),
// into the issue's part, `legion-<project>-<issue>`, which every role claim of the issue shares,
// and the role after it, which may hold a "-" of its own (`code-checker`). ok is false for a token
// of any other shape, and for one whose role is no role (IsRole), such as the controller's.
func (t Token) Cut() (issue string, role Role, ok bool) {
	match := roleToken.FindStringSubmatch(string(t))
	if match == nil || !IsRole(Role(match[2])) {
		return string(t), "", false
	}
	return match[1], Role(match[2]), true
}

// ControllerToken is the project controller's role token, `legion-<project>-controller`
// (legion-roles.ts:66-69). project is already a ProjectToken.
func ControllerToken(project string) Token { return Token("legion-" + project + "-controller") }

// Role is the role t names: the role it ends in (Cut), or RoleController for the project
// controller's token (ControllerToken); ok is false for a token that is neither.
func (t Token) Role() (role Role, ok bool) {
	if _, role, ok := t.Cut(); ok {
		return role, true
	}
	project, prefixed := strings.CutPrefix(string(t), "legion-")
	project, suffixed := strings.CutSuffix(project, "-"+string(RoleController))
	if prefixed && suffixed && projectToken.MatchString(project) {
		return RoleController, true
	}
	return "", false
}
