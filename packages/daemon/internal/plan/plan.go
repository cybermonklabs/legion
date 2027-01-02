package plan

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

var planRecordNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-plan-record"))

func PlanID(issue string, generation uint64) string {
	return uuid.NewSHA1(planRecordNamespace, []byte(fmt.Sprintf("%s/%d", issue, generation))).String()
}

type Type string

const (
	TypeDesign         Type = "design"
	TypePlanning       Type = "planning"
	TypeImplementation Type = "implementation"
	TypeTesting        Type = "testing"
	TypeReview         Type = "review"
)

func BuiltinTypes() []Type {
	return []Type{TypeDesign, TypePlanning, TypeImplementation, TypeTesting, TypeReview}
}

// ServesAs is the built-in role whose program, way to get a task and skills an agent of this type takes.
// It is empty for a type that the deployment defines.
func (t Type) ServesAs() claim.Role {
	switch t {
	case TypeDesign:
		return claim.RoleArchitect
	case TypePlanning:
		return claim.RolePlanner
	case TypeImplementation:
		return claim.RoleImplementer
	case TypeTesting:
		return claim.RoleTester
	case TypeReview:
		return claim.RoleReviewer
	}
	return ""
}

type Step struct {
	Role, Key string
	Together  bool
}

func (s Step) String() string {
	if s.Key == "" {
		return s.Role
	}
	return s.Role + ":" + s.Key
}

type Agent struct {
	Key   string
	Task  string
	Place int
}

type AgentID string

func (a Agent) ID() AgentID {
	if a.Key != "" {
		return AgentID("key:" + a.Key)
	}
	return AgentID("step:" + strconv.Itoa(a.Place) + ":" + a.Task)
}

func (id AgentID) Key() (string, bool) {
	key, ok := strings.CutPrefix(string(id), "key:")
	return key, ok && key != ""
}

func StoredAgentName(key string, stored claim.Agent) claim.Agent {
	if (Agent{Key: key}).Owner() {
		return ""
	}
	return stored
}

func AgentOf(task string, place int, s Step) Agent {
	if s.Key != "" {
		return Agent{Key: s.Key}
	}
	return Agent{Task: task, Place: place}
}

func (a Agent) Owner() bool { return a.Key == "owner" }

const DefaultTask = "default"

type Task struct {
	ID, BlockID   string
	Authored      *AuthoredTask
	Needs         []string
	ElementNeeds  []string
	Unresolved    []string
	OutsideIssue  []string
	PartOf, Owner string
	ParentRef     string
	IssueRef      string
	MissingParent string
	Merges        bool
	DoesNotMerge  bool
	Steps         []Step
	Text          string
}

func (t Task) NamesSteps() bool { return len(t.Steps) > 0 }

func Sinks(tasks []Task) []string {
	needed := neededIDs(tasks)
	var sinks []string
	for _, task := range tasks {
		if !needed[task.ID] {
			sinks = append(sinks, task.ID)
		}
	}
	slices.Sort(sinks)
	return sinks
}

func neededIDs(tasks []Task) map[string]bool {
	needed := map[string]bool{}
	for _, task := range tasks {
		for _, id := range task.Needs {
			needed[id] = true
		}
	}
	return needed
}

type RoleDef struct {
	Name    string
	Type    Type
	Phase   phase.Phase
	Model   string
	Backend string
}

type PlanRole struct {
	Name   string
	Type   Type
	Model  string
	Prompt string
}

const planRoleBackend = "omp"

type Plan struct {
	ArtifactID string
	Version    int
	Tasks      []Task
	Elements   []Element
	Roles      []PlanRole
}

type AuthoredTask struct {
	Role        string
	Agent       string
	Model       string
	Attests     []string
	Workspace   *string
	Merge       *bool
	MergeOf     string
	Check       string
	PullRequest string
}

func (p Plan) TaskForm() bool {
	for _, task := range p.Tasks {
		if task.Authored != nil {
			return true
		}
	}
	return false
}

type Deployment struct {
	Roles            map[string]RoleDef
	Models           []string
	ModelsShown      []string
	PodVolumes       []string
	PodSlots         bool
	GHDirBesideFiles bool
	DefaultSteps     bool
	Unread           []string
}

type Source int

const (
	SourceNone Source = iota
	SourceLegion
	SourcePlan
)

func SourceOf(name string, planned bool) Source {
	switch {
	case IsLegionName(name):
		return SourceLegion
	case planned:
		return SourcePlan
	}
	return SourceNone
}

func RoleOf(name string, planned *PlanRole, d Deployment) (RoleDef, Source) {
	def, deployed := d.Roles[name]
	source := SourceOf(name, planned != nil)
	switch source {
	case SourceLegion:
		if !deployed {
			def = RoleDef{Name: name}
		}
	case SourcePlan:
		def = RoleDef{Name: name, Type: planned.Type, Model: planned.Model, Backend: planRoleBackend}
	}
	return def, source
}

func RolesOf(p Plan, d Deployment) map[string]RoleDef {
	planned := rolesByName(p)
	roles := make(map[string]RoleDef, len(d.Roles)+len(planned))
	maps.Copy(roles, d.Roles)
	for name, role := range planned {
		roles[name], _ = RoleOf(name, &role, d)
	}
	return roles
}

func (d Deployment) CommitsInPhase(role claim.Role, planned *PlanRole) bool {
	if role == claim.RoleController {
		return false
	}
	if SourceOf(string(role), planned != nil) == SourcePlan {
		return planned.Type != TypeReview
	}
	if def, ok := d.Roles[string(role)]; ok {
		return def.Type != TypeReview
	}
	return role != claim.RoleReviewer
}

func (d Deployment) ReviewsRecordedHead(role claim.Role, planned *PlanRole) bool {
	return ReviewWorker(role, d.CommitsInPhase(role, planned))
}

func ReviewWorker(role claim.Role, commits bool) bool {
	return role != claim.RoleArchitect && role != claim.RoleController && !commits
}

type RoleCommits func(ctx context.Context, issue string, role claim.Role) (bool, error)

func (d Deployment) CommitsOf(read func(ctx context.Context, issue string, role claim.Role) (PlanRole, bool, error)) RoleCommits {
	return func(ctx context.Context, issue string, role claim.Role) (bool, error) {
		var planned *PlanRole
		if read != nil {
			defined, found, err := read(ctx, issue, role)
			if err != nil {
				return false, err
			}
			if found {
				planned = &defined
			}
		}
		return d.CommitsInPhase(role, planned), nil
	}
}

func (c RoleCommits) InPhase(ctx context.Context, issue string, role claim.Role) (bool, error) {
	if c == nil {
		return Deployment{}.CommitsInPhase(role, nil), nil
	}
	return c(ctx, issue, role)
}

func (c RoleCommits) ReviewsRecordedHead(ctx context.Context, issue string, role claim.Role) (bool, error) {
	commits, err := c.InPhase(ctx, issue, role)
	if err != nil {
		return false, err
	}
	return ReviewWorker(role, commits), nil
}

type Refusal struct{ Task, Reason string }

type Element struct {
	ID, Of, Under string
	IssueRef      string
	Names         []string
}

func BuiltinRoles() map[string]RoleDef {
	roles := make(map[string]RoleDef, len(builtinRoles))
	for _, role := range builtinRoles {
		roles[role.Name] = role
	}
	return roles
}

func BuiltinRoleNames() []string {
	names := make([]string, 0, len(builtinRoles))
	for _, role := range builtinRoles {
		names = append(names, role.Name)
	}
	slices.Sort(names)
	return names
}

func BuiltinRolesInOrder() []RoleDef {
	return append(make([]RoleDef, 0, len(builtinRoles)), builtinRoles...)
}

var builtinRoles = []RoleDef{
	{Name: "planner", Type: TypePlanning, Phase: phase.Planning, Backend: planRoleBackend},
	{Name: "implementer", Type: TypeImplementation, Phase: phase.Implementing, Backend: planRoleBackend},
	{Name: "tester", Type: TypeTesting, Phase: phase.Testing, Backend: planRoleBackend},
	{Name: "reviewer", Type: TypeReview, Phase: phase.Reviewing, Backend: planRoleBackend},
	{Name: "acceptance", Type: TypeReview, Phase: phase.Accepting, Backend: planRoleBackend},
}

func IsLegionName(name string) bool {
	return slices.Contains(legionNames, name)
}

var legionNames = LegionNames()

func LegionNames() []string {
	var names []string
	for _, role := range append(slices.Clone(claim.Roles), claim.RoleController, claim.RoleSubOwner) {
		names = append(names, string(role))
	}
	for _, def := range builtinRoles {
		if !slices.Contains(names, def.Name) {
			names = append(names, def.Name)
		}
	}
	for _, role := range claim.PodNames {
		names = append(names, string(role))
	}
	return names
}

func RunsAs(role string) phase.Phase {
	for _, builtin := range builtinRoles {
		if builtin.Name == role {
			return builtin.Phase
		}
	}
	return phase.Step
}

var nameWord = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

const JoinMark = "+"

func StepWords(word string) []string {
	return strings.Split(word, JoinMark)
}

func ParseSteps(text string) ([]Step, error) {
	words := strings.Fields(text)
	steps := make([]Step, 0, len(words)+strings.Count(text, JoinMark))
	for _, word := range words {
		for at, part := range StepWords(word) {
			role, key, keyed := strings.Cut(part, ":")
			if nameWord.MatchString(role) && (!keyed || nameWord.MatchString(key)) {
				steps = append(steps, Step{Role: role, Key: key, Together: at > 0})
				continue
			}
			if strings.Contains(word, JoinMark) {
				return nil, fmt.Errorf("the steps %q are no steps joined by %s: each is a role or a role:key, where each matches [a-z][a-z0-9-]*", quoted(word), JoinMark)
			}
			return nil, fmt.Errorf("the step %q is neither a role nor a role:key, where each matches [a-z][a-z0-9-]*", quoted(word))
		}
	}
	return steps, nil
}

var DefaultStepWords = []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}

var defaultSteps = func() []Step {
	steps, err := ParseSteps(strings.Join(DefaultStepWords, " "))
	if err != nil {
		panic("plan: the default steps are outside the plan's grammar: " + err.Error())
	}
	return steps
}()

func DefaultSteps() []Step {
	return slices.Clone(defaultSteps)
}

func StepsOf(t Task, defaults []Step) []Step {
	if t.NamesSteps() {
		return t.Steps
	}
	if t.Owner == "" {
		return defaults
	}
	return nil
}

func Line(steps []Step, merges bool) []phase.Phase {
	line := make([]phase.Phase, 0, len(steps)+2)
	for _, step := range steps {
		line = append(line, RunsAs(step.Role))
	}
	if !merges {
		return line
	}
	return append(line, phase.Retro, phase.Merging)
}

// Stored hook selectors still use the phase pairs from the legacy plan lines.
func CanMoveBack(from, to phase.Phase) bool {
	switch to {
	case phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Step:
	case phase.Retro:
		return from == phase.Merging
	default:
		return false
	}
	switch from {
	case phase.Implementing:
		return to == phase.Planning || to == phase.Implementing || to == phase.Step
	case phase.Planning, phase.Testing, phase.Reviewing, phase.Accepting:
		return from != to || phase.IsMovePair(from, to)
	case phase.Step, phase.Retro, phase.Merging:
		return true
	default:
		return false
	}
}

func MoveBackRefusal(from, to phase.Phase) string {
	if CanMoveBack(from, to) {
		return ""
	}
	return "retro and merging end every line, and every tester, reviewer and acceptance step comes after the implementer's"
}
