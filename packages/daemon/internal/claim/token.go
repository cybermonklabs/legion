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
// (packages/contracts/src/dispatch-tools-constants.ts): a capital letter, then one to nine capitals or
// digits. IsProjectKey is the one test of it, and a refusal that names the rule quotes this.
// TestTheProjectKeyPatternIsTheContractsOwn holds it to the contract's own.
const ProjectKeyPattern = `^[A-Z][A-Z0-9]{1,9}$`

var (
	// issueKey is a Dispatch issue key, the one shape an issue has (DISPATCH_KEY_PATTERN in
	// packages/contracts/src/legion-roles.ts).
	issueKey = regexp.MustCompile(`^([A-Z][A-Z0-9]*)-([0-9]+)$`)
	// projectKey is ProjectKeyPattern compiled.
	projectKey = regexp.MustCompile(ProjectKeyPattern)
	// projectToken is a project as a token spells it (PROJECT_TOKEN in
	// packages/contracts/src/legion-roles.ts).
	projectToken = regexp.MustCompile(`^[a-z0-9]+$`)
	// roleName is the role grammar (IsRoleName), and an agent's name (AgentToken).
	roleName = regexp.MustCompile(`^` + roleGrammar + `$`)
	// agentToken is the token of a claim of an issue, the shape AgentToken builds and the split of
	// Envoy's legionclaim (CutClaimToken): the issue's part, `legion-<project>-<issue project,
	// lowercased>-<number>`, then "-" and the agent's name. Neither a project token nor an issue
	// key's two parts hold a "-", so the issue's part is the token's first four fields, and the
	// agent's name is the rest, which can hold dashes of its own (`code-checker`, `implementer-2`).
	agentToken = regexp.MustCompile(`^(legion-[a-z0-9]+-[a-z][a-z0-9]*-[0-9]+)-(` + roleGrammar + `)$`)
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

// ProjectOfKey is the Dispatch project key names: its part before its first `-` (`LEGION` of
// `LEGION-208`), the whole key where it has none, as a key of a project itself is.
func ProjectOfKey(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

// KeyOfProject reports whether an outbox row keyed key belongs to project: the key's project
// (ProjectOfKey) — the whole key where it has no `-`, as a row keyed by a project itself is (a
// pause's stop of a claim of another project's issue, a controller notice, the gated-steps
// publish) — is project, compared without regard to case, so that project may be the Dispatch key
// (`LEGION`) or the claim token's project (`legion`, which ProjectToken lowercases one to one from
// every key a Dispatch project has).
//
// It is the one rule every write of an outbox row by key takes (internal/daemon's projectRecords
// and workflowRuntime.enqueueRoleHolders; internal/store's queuesRoleHolders, EnqueueRoleHolders
// and insertOutboxRow), and the rule the outbox's run reads from the other side (record's
// dueRowsSQL, whose generated `outbox.project` is the same part). A row keyed otherwise is
// run only by the daemon whose project its key names, against that daemon's own claims, so a daemon
// that writes it writes into another project's work.
//
// It is also the one rule for whether an issue's Dispatch parent is of another project than the
// issue, which puts the issue at the top of a tree of its own: the walks up a parent chain
// (internal/daemon's chainOf, internal/api's treeChain) end before such a parent, and a person's
// handover takes such an issue as it takes a root (internal/intake's
// DispatchIssue.LabelledTriageRoot and DispatchArtifact.MayQueueHandover).
// internal/workflow's Engine.ofAnotherProject asks it of a key against the daemon's own project.
func KeyOfProject(project, key string) bool {
	return strings.EqualFold(ProjectOfKey(key), project)
}

// ErrKeyOfAnotherProject is the refusal of a write of an outbox row whose key is not of the
// writer's project (KeyOfProject), by a write whose caller names the row by the id it answers:
// internal/daemon's projectRecords.EnqueueID and internal/store's insertOutboxRow. An id of no row
// would name nothing — the decisions a start claims, the stop a pause released, a release's mark —
// so the write fails instead, and the caller's transaction rolls back.
var ErrKeyOfAnotherProject = errors.New("the outbox row is keyed by another project's issue, whose rows only that project's daemon runs")

// IsRoleName reports whether name is of the role grammar, `^[a-z][a-z0-9-]{0,31}$`: the grammar
// IsRole reads, and config's roleWordShape, which reads each role's name the settings give, and
// the grammar of Envoy's legionclaim (packages/envoy/internal/legionclaim/legionclaim.go,
// RolePattern), which Dispatch's step record takes too, for a role's name and a role's type. A
// plan's step parser (plan.ParseSteps) reads a step's role by its own word, plan's nameWord, which
// has no bound; plan.Validate refuses a step whose role neither the deployment nor a role block of
// the plan defines, and a role block whose name or type is not of this grammar, so no step of a
// role longer than 32 characters is taken. Each of Legion's six is of the grammar, and so are the
// controller's name and the sub-owner's.
func IsRoleName(name string) bool { return roleName.MatchString(name) }

// PodNames are names of the role grammar that an issue pod uses for itself. No role or agent
// of an issue may take them, since a slot of that name would be mistaken for them:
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
// IsRole reads this list for roles and, through isAgentName, for agent tokens. plan.IsLegionName
// holds it among Legion's names, so config's legionNames refuses them under `roles` as it refuses
// Legion's own names, and lists them in its key table, and plan.Validate refuses a role a plan
// defines of one of them. isStepRole in packages/contracts/src/legion-roles.ts holds the same list
// (POD_NAMES). Envoy's legionclaim.IsRole and Dispatch's step write keep the bare grammar: since
// the loader and plan.Validate refuse each of these names, neither a deployment nor a plan defines
// one, so no claim, no plan step (register_plan judges a step against the roles the deployment and
// the plan define, plan.RolesOf) and no session of such a role exists for them to read.
var PodNames = []Role{"launcher", "legion-testpg", "panic", "runtime", "testpg", "workload-identity", "session-writer"}

// IsRole reports whether a claim of an issue can be on role: a name of the role grammar
// (IsRoleName) but the controller's, the sub-owner's (RoleSubOwner) and the names an issue pod uses
// for itself (PodNames). The controller's claim holds no issue, and no pod's role list holds the
// sub-owner, which writes the parts of a task in Dispatch, so NewToken builds a token of neither.
// Envoy's legionclaim.IsRole reads the same grammar and refuses the controller alone, so it takes
// the sub-owner and PodNames, which this refuses. IsRole is the grammar and those exceptions: it
// takes Legion's six (IsBuiltin) and every other name of the grammar (IsDeploymentRole),
// `acceptance`, the name of Legion's own step of acceptance, which the architect works, among them.
// Which of those names a deployment defines is its settings' to say, and which the plan of a
// claim's issue defines is that plan's; neither defines a role of the controller's or the
// sub-owner's name.
func IsRole(role Role) bool {
	return role != RoleController && role != RoleSubOwner && !slices.Contains(PodNames, role) && IsRoleName(string(role))
}

// IsBuiltin reports whether role is one of Legion's six (Roles).
func IsBuiltin(role Role) bool { return slices.Contains(Roles, role) }

// IsDeploymentRole reports whether role is a role a claim of an issue can be on (IsRole) and none
// of Legion's six: the shape of a role a deployment defines or a role the plan of the claim's
// issue defines, which the name alone does not tell apart. Whether the deployment defines it is
// the deployment's to say (plan.Deployment.Defines), and whether the issue's plan does is that
// plan's (plan.RolesOf).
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

// NewToken is the token of the agent named for role on issue, AgentToken(project, issue,
// Agent(role)): `legion-<project>-<issue project, lowercased>-<number>-<role>`, byte for byte the
// shipped roleToken in packages/contracts/src/legion-roles.ts. It refuses a name that is no
// role (IsRole), which its callers read as "no claim of this role". project is already a
// ProjectToken.
func NewToken(project, issue string, role Role) (Token, error) {
	if !IsRole(role) {
		return "", fmt.Errorf("claim token: %q is not a role", role)
	}
	return AgentToken(project, issue, Agent(role))
}

// NamedForRole is the claim a row names beside role: empty for the role's own token, and
// token otherwise. project is already a ProjectToken.
func (t Token) NamedForRole(project, issue string, role Role) (Token, error) {
	own, err := NewToken(project, issue, role)
	if err != nil || t == own {
		return "", err
	}
	return t, nil
}

// ResolveSlot is the claim and pod slot a supervise row of role on issue acts on: named, else
// the role's own claim (NewToken). A named claim must belong to project, already a ProjectToken.
// The row's writer and decoder check a named claim's issue. The idle view, waiting-start record
// and outbox share this rule, so none takes an invalid named claim as the role's own.
func ResolveSlot(project, issue string, role Role, named Token) (Token, Agent, error) {
	if named == "" {
		token, err := NewToken(project, issue, role)
		if err != nil {
			return "", "", err
		}
		return token, Agent(role), nil
	}
	prefix, slot, ok := named.Cut()
	if claimProject, _ := splitClaimPrefix(prefix); !ok || claimProject != project {
		return "", "", fmt.Errorf("the claim %s an outbox row names is not of the daemon's project %s", named, project)
	}
	return named, slot, nil
}

// AgentToken is the claim token of agent on issue: `legion-<project>-<issue project,
// lowercased>-<number>-<agent>`. The token is the Envoy role the agent claims, so it has Envoy's
// role-token shape, and a peer that derives it from the issue and the name in either language
// reaches the same agent. It refuses names outside the role grammar and the names reserved
// for the controller, the sub-owner and the pod itself (PodNames). project is already a ProjectToken.
func AgentToken(project, issue string, agent Agent) (Token, error) {
	if !projectToken.MatchString(project) {
		return "", fmt.Errorf("claim token: project %q is not a project token", project)
	}
	match := issueKey.FindStringSubmatch(issue)
	if match == nil {
		return "", fmt.Errorf("claim token: %q is not an issue key", issue)
	}
	if !isAgentName(agent) {
		return "", fmt.Errorf("claim token: %q is not an agent name", agent)
	}
	return Token(fmt.Sprintf("legion-%s-%s-%s-%s", project, strings.ToLower(match[1]), match[2], agent)), nil
}

// Cut splits a claim's token (agentToken) into the issue's part, `legion-<project>-<issue>`, which
// every claim of the issue shares, and the name of the agent it ends in: everything after the
// fourth "-", which can hold dashes of its own (`implementer-2`). ok is false for a token of any
// other shape, such as the controller's, and for one ending in a reserved name: the controller,
// the sub-owner or a name the pod uses for itself (PodNames).
func (t Token) Cut() (issue string, agent Agent, ok bool) {
	match := agentToken.FindStringSubmatch(string(t))
	if match == nil || !isAgentName(Agent(match[2])) {
		return string(t), "", false
	}
	return match[1], Agent(match[2]), true
}

// IssueKey is the Dispatch key of the issue t's claim is on, read back from the issue's part of t
// (Cut): its issue project upper-cased, since a key's project is upper-case letters and digits,
// which AgentToken lowercases one to one, then the number. It is how a reader that holds a claim's
// token alone, such as the tmux runtime's refresh of a pane it adopted, names the issue whose plan
// can define the claim's role. ok is false where Cut's is.
func (t Token) IssueKey() (string, bool) {
	issue, _, ok := t.Cut()
	if !ok {
		return "", false
	}
	_, key := splitClaimPrefix(issue)
	return strings.ToUpper(key), true
}

// isAgentName reports whether name can name an agent of an issue. It uses the role grammar
// and excludes the same reserved names as IsRole.
func isAgentName(name Agent) bool {
	return IsRole(Role(name))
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
	project, _ = splitClaimPrefix(issue)
	return project, true
}

// splitClaimPrefix cuts prefix, the issue's part of a claim's token (Cut),
// `legion-<project>-<issue project, lowercased>-<number>`, into the project token it was built
// from, its part after `legion-` up to the next "-", and the issue's key as AgentToken lowercased
// it, everything after that "-". It is the one split of that part: Project, IssueKey and
// ResolveSlot read it.
func splitClaimPrefix(prefix string) (project, key string) {
	project, key, _ = strings.Cut(strings.TrimPrefix(prefix, "legion-"), "-")
	return project, key
}

// Issue is the key of the issue t is a claim of: its issue part after the project token,
// upper-cased (`legion-acme-acme-204-reviewer` is a claim of ACME-204), the key AgentToken built
// t from, since a token spells the issue's project lowercased. ok is false for a token that is no
// claim of an issue's agent (Cut). Whether the key is an issue of the token's own project is the
// caller's to ask (KeyOfProject).
func (t Token) Issue() (string, bool) {
	issue, _, ok := t.Cut()
	if !ok {
		return "", false
	}
	_, key, _ := strings.Cut(strings.TrimPrefix(issue, "legion-"), "-")
	return strings.ToUpper(key), true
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

// DisplayName is how a person reads t's claim while it is on role: the role alone where t names
// the agent named for role or no agent of an issue, else "role (agent)" with the agent t ends in
// (Cut), so two agents of one role read apart (`implementer (implementer-2)`).
func (t Token) DisplayName(role Role) string {
	if _, agent, ok := t.Cut(); ok && string(agent) != string(role) {
		return fmt.Sprintf("%s (%s)", role, agent)
	}
	return string(role)
}

// ControllerToken is the project controller's role token, `legion-<project>-controller`
// (controllerToken in packages/contracts/src/legion-roles.ts). project is already a ProjectToken.
func ControllerToken(project string) Token { return Token("legion-" + project + "-controller") }

// IsController says whether t is the project controller's token, ControllerToken(p) for a project
// token p.
func (t Token) IsController() bool {
	project, prefixed := strings.CutPrefix(string(t), "legion-")
	project, suffixed := strings.CutSuffix(project, "-"+string(RoleController))
	return prefixed && suffixed && projectToken.MatchString(project)
}
