package claim

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/listenerwire"
)

const roleGrammar = `[a-z][a-z0-9-]{0,31}`

const ProjectKeyPattern = `^[A-Z][A-Z0-9]{1,9}$`

var (
	issueKey     = regexp.MustCompile(`^([A-Z][A-Z0-9]*)-([0-9]+)$`)
	projectKey   = regexp.MustCompile(ProjectKeyPattern)
	projectToken = regexp.MustCompile(`^[a-z0-9]+$`)
	roleName     = regexp.MustCompile(`^` + roleGrammar + `$`)
	agentToken   = regexp.MustCompile(`^(legion-[a-z0-9]+-[a-z][a-z0-9]*-[0-9]+)-(` + roleGrammar + `)$`)
)

var Roles = []Role{RoleArchitect, RolePlanner, RoleImplementer, RoleTester, RoleReviewer, RoleMerger}

// RolesByCommand are the roles whose agents can read their task with a dispatch command and report it
// with one: their text and the end of their task's text name only commands. The launcher runs the
// program of no other role.
// The controller has no task: it reads the board of its project itself.
var RolesByCommand = []Role{RoleArchitect, RolePlanner, RoleImplementer, RoleTester, RoleReviewer, RoleMerger, RoleController}

func ProjectToken(project string) (string, error) {
	return listenerwire.LegionProjectToken(project)
}

func IsIssueKey(key string) bool { return issueKey.MatchString(key) }

func IsProjectKey(key string) bool { return projectKey.MatchString(key) }

func ProjectOfKey(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

func KeyOfProject(project, key string) bool {
	return strings.EqualFold(ProjectOfKey(key), project)
}

var ErrKeyOfAnotherProject = errors.New("the outbox row is keyed by another project's issue, whose rows only that project's daemon runs")

func IsRoleName(name string) bool { return roleName.MatchString(name) }

var PodNames = []Role{"launcher", "legion-testpg", "panic", "runtime", "testpg", "workload-identity", "session-writer"}

func IsRole(role Role) bool {
	return role != RoleController && role != RoleSubOwner && !slices.Contains(PodNames, role) && IsRoleName(string(role))
}

func IsBuiltin(role Role) bool { return slices.Contains(Roles, role) }

func ByCommand(role Role) bool { return slices.Contains(RolesByCommand, role) }

func IsPlanRoleName(role Role) bool { return IsRole(role) && !IsBuiltin(role) }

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

func NewToken(project, issue string, role Role) (Token, error) {
	if !IsRole(role) {
		return "", fmt.Errorf("claim token: %q is not a role", role)
	}
	return AgentToken(project, issue, Agent(role))
}

func (t Token) NamedForRole(project, issue string, role Role) (Token, error) {
	own, err := NewToken(project, issue, role)
	if err != nil || t == own {
		return "", err
	}
	return t, nil
}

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

func (t Token) Cut() (issue string, agent Agent, ok bool) {
	match := agentToken.FindStringSubmatch(string(t))
	if match == nil || !isAgentName(Agent(match[2])) {
		return string(t), "", false
	}
	return match[1], Agent(match[2]), true
}

func (t Token) IssueKey() (string, bool) {
	issue, _, ok := t.Cut()
	if !ok {
		return "", false
	}
	_, key := splitClaimPrefix(issue)
	return strings.ToUpper(key), true
}

func isAgentName(name Agent) bool {
	return IsRole(Role(name))
}

func (t Token) Project() (project string, ok bool) {
	issue, _, ok := t.Cut()
	if !ok {
		return "", false
	}
	project, _ = splitClaimPrefix(issue)
	return project, true
}

func splitClaimPrefix(prefix string) (project, key string) {
	project, key, _ = strings.Cut(strings.TrimPrefix(prefix, "legion-"), "-")
	return project, key
}

func (t Token) Issue() (string, bool) {
	issue, _, ok := t.Cut()
	if !ok {
		return "", false
	}
	_, key, _ := strings.Cut(strings.TrimPrefix(issue, "legion-"), "-")
	return strings.ToUpper(key), true
}

func (t Token) Slot() (Agent, bool) {
	if t.IsController() {
		return Agent(RoleController), true
	}
	_, agent, ok := t.Cut()
	return agent, ok
}

func (t Token) DisplayName(role Role) string {
	if _, agent, ok := t.Cut(); ok && string(agent) != string(role) {
		return fmt.Sprintf("%s (%s)", role, agent)
	}
	return string(role)
}

func ControllerToken(project string) Token { return Token("legion-" + project + "-controller") }

// ProjectPrefix is the start of the token of each agent and of the controller of project.
// The token of no other project's agent or controller starts with it, since a project token holds no "-".
func ProjectPrefix(project string) (string, error) {
	token, err := ProjectToken(project)
	if err != nil {
		return "", err
	}
	return "legion-" + token + "-", nil
}

func (t Token) IsController() bool {
	project, prefixed := strings.CutPrefix(string(t), "legion-")
	project, suffixed := strings.CutSuffix(project, "-"+string(RoleController))
	return prefixed && suffixed && projectToken.MatchString(project)
}
