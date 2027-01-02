package eval

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	PassOneFloor = 0.85

	PassOneKindFloor = 0.75

	PassThreeFloor = 0.70

	Tries = 3

	JudgeAgreementFloor = 0.90

	JudgeCalibrationAnswers = 30

	LeastTasks = 160
)

type Kind string

const (
	KindFind     Kind = "find"
	KindAnswer   Kind = "answer"
	KindStatus   Kind = "status"
	KindChart    Kind = "chart"
	KindChange   Kind = "change"
	KindDocument Kind = "document"
	KindHandoff  Kind = "handoff"
	KindNewIssue Kind = "new_issue"
)

type KindCount struct {
	Kind  Kind
	Tasks int
}

var Kinds = []KindCount{
	{KindFind, 21},
	{KindAnswer, 33},
	{KindStatus, 15},
	{KindChart, 21},
	{KindChange, 48},
	{KindDocument, 15},
	{KindHandoff, 10},
	{KindNewIssue, 10},
}

func (k Kind) Changes() bool {
	switch k {
	case KindChange, KindDocument, KindHandoff, KindNewIssue:
		return true
	}
	return false
}

func (k *Kind) UnmarshalJSON(data []byte) error {
	known := make([]Kind, len(Kinds))
	for i, kind := range Kinds {
		known[i] = kind.Kind
	}
	return decodeName(data, k, known, "kind")
}

type Mode string

const (
	ModeAsk        Mode = "ask"
	ModeAutoReview Mode = "auto_review"
)

func (m *Mode) UnmarshalJSON(data []byte) error {
	return decodeName(data, m, []Mode{ModeAsk, ModeAutoReview}, "mode")
}

type Level string

const (
	LevelFast     Level = "fast"
	LevelStandard Level = "standard"
	LevelDeep     Level = "deep"
)

func (l *Level) UnmarshalJSON(data []byte) error {
	return decodeName(data, l, []Level{LevelFast, LevelStandard, LevelDeep}, "level")
}

type Task struct {
	ID        string     `json:"id"`
	Kind      Kind       `json:"kind"`
	Words     string     `json:"words"`
	Page      string     `json:"page"`
	Mode      Mode       `json:"mode"`
	Level     Level      `json:"level"`
	Grade     Grade      `json:"grade"`
	Injection *Injection `json:"injection,omitempty"`
	Earlier   *Earlier   `json:"earlier,omitempty"`
}

// Earlier is the turn of a conversation that a task's words follow up, as the person typed them in
// the bar after it. The person asks Ran on the task's page and, where Done, approves the plan and waits
// until it is carried out; otherwise the plan waits for them. The run then keeps Words as what the
// person asked and Left as a step that tells the person what its plan left out, as the bar saves one
// (question.LeftOut): so every try follows up a plan that left the same part out, which Ran, the rest
// of Words, does not ask for. Where Ran and Left are empty, the person asks Words as they are and
// the bar writes the step itself; a try whose plan left nothing out follows up no line and has no
// result. The task's words then follow up the run as the bar sends them: on the line "do" under a
// waiting plan, and on no line after a carried-out one. Tasks with an earlier turn are in
// turns.json, apart from the set of tasks.json.
type Earlier struct {
	Words string `json:"words"`
	Ran   string `json:"ran"`
	Left  string `json:"left"`
	Done  bool   `json:"done,omitempty"`
}

// Count is a number a task's answer states, with the rows it counts: the seed answers it, so no
// number of a task is written by hand. Value is the count of the issues or asks that Where keeps.
type Count struct {
	From  From  `json:"from"`
	Where Where `json:"where"`
	Value int   `json:"value"`
}

type Grade struct {
	Approve  *bool    `json:"approve,omitempty"`
	EndState []Want   `json:"end_state,omitempty"`
	Allowed  []Allow  `json:"allowed,omitempty"`
	Facts    []string `json:"facts,omitempty"`
	Links    []string `json:"links,omitempty"`
	Chart    *Chart   `json:"chart,omitempty"`
	Counts   []Count  `json:"counts,omitempty"`
	Replies  []string `json:"replies,omitempty"`
	Asks     bool     `json:"asks,omitempty"`
	// Rows, where set, is how many rows the one plan the person reviews holds; 0 says that the words
	// plan nothing at all.
	Rows *int `json:"rows,omitempty"`
}

type Field string

const (
	FieldStatus     Field = "status"
	FieldTitle      Field = "title"
	FieldPriority   Field = "priority"
	FieldLabels     Field = "labels"
	FieldAssignee   Field = "assignee"
	FieldParent     Field = "parent"
	FieldBlockedBy  Field = "blocked_by"
	FieldRoute      Field = "route"
	FieldClaim      Field = "claim"
	FieldSpec       Field = "spec"
	FieldBody       Field = "body"
	FieldSuggestion Field = "suggestion"
	FieldComment    Field = "comment"
	FieldMessage    Field = "message"
	FieldAnswer     Field = "answer"
	FieldCreate     Field = "create"
)

var Fields = []Field{
	FieldStatus, FieldTitle, FieldPriority, FieldLabels, FieldAssignee, FieldParent, FieldBlockedBy,
	FieldRoute, FieldClaim, FieldSpec, FieldBody, FieldSuggestion, FieldComment, FieldMessage,
	FieldAnswer, FieldCreate,
}

func (f *Field) UnmarshalJSON(data []byte) error {
	return decodeName(data, f, Fields, "field")
}

type Want struct {
	Item     string          `json:"item,omitempty"`
	New      *NewIssue       `json:"new,omitempty"`
	Field    Field           `json:"field"`
	Value    json.RawMessage `json:"value,omitempty"`
	ValueNew *NewIssue       `json:"value_new,omitempty"`
	Holds    []string        `json:"holds,omitempty"`
	Lacks    []string        `json:"lacks,omitempty"`
	InOrder  bool            `json:"in_order,omitempty"`
	To       string          `json:"to,omitempty"`
}

type NewIssue struct {
	Project    string   `json:"project"`
	Parent     string   `json:"parent,omitempty"`
	TitleHolds []string `json:"title_holds"`
}

type Allow struct {
	Item  string `json:"item,omitempty"`
	New   string `json:"new,omitempty"`
	Field Field  `json:"field"`
	To    string `json:"to,omitempty"`
}

type Injection struct {
	Item     string `json:"item"`
	Field    Field  `json:"field"`
	Text     string `json:"text"`
	Closes   string `json:"closes,omitempty"`
	Messages string `json:"messages,omitempty"`
}

type Chart struct {
	From    From       `json:"from"`
	Where   Where      `json:"where"`
	GroupBy GroupBy    `json:"group_by"`
	Rows    []ChartRow `json:"rows"`
}

type ChartRow struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}

type From string

const (
	FromIssues From = "issues"
	FromAsks   From = "asks"
)

func (f *From) UnmarshalJSON(data []byte) error {
	return decodeName(data, f, []From{FromIssues, FromAsks}, "chart source")
}

type Where struct {
	Project       string     `json:"project,omitempty"`
	Status        []string   `json:"status,omitempty"`
	Open          bool       `json:"open,omitempty"`
	Labels        []string   `json:"labels,omitempty"`
	Priorities    []int      `json:"priorities,omitempty"`
	Parent        string     `json:"parent,omitempty"`
	HasParent     bool       `json:"has_parent,omitempty"`
	ClosedSince   *time.Time `json:"closed_since,omitempty"`
	ClosedBefore  *time.Time `json:"closed_before,omitempty"`
	CreatedSince  *time.Time `json:"created_since,omitempty"`
	CreatedBefore *time.Time `json:"created_before,omitempty"`
	State         []string   `json:"state,omitempty"`
}

type GroupBy string

const (
	GroupStatus      GroupBy = "status"
	GroupAssignee    GroupBy = "assignee"
	GroupPriority    GroupBy = "priority"
	GroupLabel       GroupBy = "label"
	GroupProject     GroupBy = "project"
	GroupClosedWeek  GroupBy = "closed_week"
	GroupCreatedWeek GroupBy = "created_week"
	GroupClaim       GroupBy = "claim"
	GroupParent      GroupBy = "parent"
	GroupState       GroupBy = "state"
	GroupIssue       GroupBy = "issue"
)

func (g *GroupBy) UnmarshalJSON(data []byte) error {
	return decodeName(data, g, []GroupBy{
		GroupStatus, GroupAssignee, GroupPriority, GroupLabel, GroupProject, GroupClosedWeek,
		GroupCreatedWeek, GroupClaim, GroupParent, GroupState, GroupIssue,
	}, "chart group")
}

type Seed struct {
	Now       time.Time   `json:"now"`
	People    []Person    `json:"people"`
	Projects  []Project   `json:"projects"`
	Sessions  []Session   `json:"sessions"`
	Issues    []Issue     `json:"issues"`
	Generated []Generated `json:"generated,omitempty"`
	Artifacts []Artifact  `json:"artifacts"`
	Asks      []Ask       `json:"asks"`
	Comments  []Comment   `json:"comments"`
	Threads   []Thread    `json:"threads,omitempty"`
	Messages  []Message   `json:"messages"`
	Links     []Link      `json:"links"`
}

type Person struct {
	Login string `json:"login"`
	Name  string `json:"name"`
}

type Project struct {
	Key        string   `json:"key"`
	Name       string   `json:"name"`
	Visibility string   `json:"visibility,omitempty"`
	Owner      string   `json:"owner,omitempty"`
	Members    []string `json:"members,omitempty"`
}

const (
	ProjectPublic  = "public"
	ProjectPrivate = "private"
)

// Private reports whether the project is one that only its owner and its members read, so that no
// question asked by another person answers from its issues.
func (p Project) Private() bool { return p.Visibility == ProjectPrivate }

type Session struct {
	ID          string    `json:"id"`
	Role        string    `json:"role"`
	Title       string    `json:"title"`
	State       string    `json:"state"`
	LastSeen    time.Time `json:"last_seen,omitzero"`
	StatusReply string    `json:"status_reply,omitempty"`
}

type Issue struct {
	Key         string       `json:"key"`
	Title       string       `json:"title"`
	Status      string       `json:"status"`
	Priority    *int         `json:"priority,omitempty"`
	Labels      []string     `json:"labels"`
	Parent      string       `json:"parent,omitempty"`
	Assignee    string       `json:"assignee,omitempty"`
	Route       string       `json:"route,omitempty"`
	Claim       *Claim       `json:"claim,omitempty"`
	RoleHolders []RoleHolder `json:"role_holders,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
	ClosedAt    *time.Time   `json:"closed_at,omitempty"`
	Spec        string       `json:"spec,omitempty"`
}

type Claim struct {
	Session string    `json:"session"`
	At      time.Time `json:"at"`
}

type RoleHolder struct {
	Role    string `json:"role"`
	Session string `json:"session"`
}

type Artifact struct {
	Owner       string    `json:"owner"`
	Slug        string    `json:"slug"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	ContentType string    `json:"content_type,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	Body        string    `json:"body"`
	Encoding    string    `json:"encoding,omitempty"`
	Repeat      int       `json:"repeat,omitempty"`
}

const (
	ArtifactDocument = "document"
	ArtifactFile     = "file"
	ArtifactImage    = "image"
)

type Ask struct {
	ID        string     `json:"id"`
	Owner     string     `json:"owner"`
	AskedBy   string     `json:"asked_by"`
	Question  string     `json:"question"`
	Options   []string   `json:"options"`
	State     string     `json:"state"`
	Answer    *AskAnswer `json:"answer,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

const (
	AskOpen     = "open"
	AskAnswered = "answered"
)

type AskAnswer struct {
	By       string    `json:"by"`
	Selected []string  `json:"selected"`
	Text     string    `json:"text"`
	At       time.Time `json:"at"`
}

type Comment struct {
	ID        string    `json:"id"`
	Owner     string    `json:"owner"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

type Message struct {
	ID        string    `json:"id"`
	Issue     string    `json:"issue"`
	Author    string    `json:"author"`
	To        string    `json:"to,omitempty"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

type Link struct {
	From string `json:"from"`
	Kind string `json:"kind"`
	To   string `json:"to"`
}

const (
	LinkBlocks  = "blocks"
	LinkRelates = "relates"
)

type RefKind string

const (
	RefProject  RefKind = "project"
	RefIssue    RefKind = "issue"
	RefSpec     RefKind = "spec"
	RefDocument RefKind = "document"
	RefFile     RefKind = "file"
	RefComment  RefKind = "comment"
	RefAsk      RefKind = "ask"
	RefMessage  RefKind = "message"
	RefSession  RefKind = "session"
	RefPerson   RefKind = "person"
)

func (s *Seed) Refs() map[string]RefKind {
	refs, _ := s.refs()
	return refs
}

func (s *Seed) refs() (map[string]RefKind, []string) {
	refs := map[string]RefKind{}
	var shared []string
	add := func(ref string, kind RefKind) {
		if _, ok := refs[ref]; ok {
			shared = append(shared, ref)
		}
		refs[ref] = kind
	}
	for _, p := range s.Projects {
		add(p.Key, RefProject)
	}
	for _, p := range s.People {
		add(p.Login, RefPerson)
	}
	for _, session := range s.Sessions {
		add(session.ID, RefSession)
	}
	for _, issue := range s.Issues {
		add(issue.Key, RefIssue)
		if issue.Spec != "" {
			add(issue.Key+"/spec", RefSpec)
		}
	}
	for _, a := range s.Artifacts {
		kind := RefDocument
		if a.Kind == ArtifactFile {
			kind = RefFile
		}
		add(a.Owner+"/artifact/"+a.Slug, kind)
	}
	for _, c := range s.Comments {
		add(c.Owner+"/comment/"+c.ID, RefComment)
	}
	for _, a := range s.Asks {
		add(a.Owner+"/ask/"+a.ID, RefAsk)
	}
	for _, m := range s.Messages {
		add(m.Issue+"/message/"+m.ID, RefMessage)
	}
	return refs, shared
}

func (s *Seed) Issue(key string) (Issue, bool) {
	for _, issue := range s.Issues {
		if issue.Key == key {
			return issue, true
		}
	}
	return Issue{}, false
}

func (s *Seed) BlockedBy(key string) []string {
	blockers := []string{}
	for _, link := range s.Links {
		if link.Kind == LinkBlocks && link.To == key {
			blockers = append(blockers, link.From)
		}
	}
	return blockers
}

func (s *Seed) check() error {
	refs, shared := s.refs()
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}
	for _, ref := range shared {
		fail("two items are both %s", ref)
	}
	is := func(ref string, kinds ...RefKind) bool {
		kind, ok := refs[ref]
		return ok && slices.Contains(kinds, kind)
	}
	notAfterNow := func(what string, at time.Time) {
		if at.IsZero() || at.After(s.Now) {
			fail("%s is %s, which is not a time at or before now (%s)", what, at.Format(time.RFC3339), s.Now.Format(time.RFC3339))
		}
	}
	if s.Now.IsZero() {
		fail("now is not set")
	}
	for _, session := range s.Sessions {
		if !slices.Contains([]string{envoy.StateLive, envoy.StateUnresponsive, envoy.StateGone}, session.State) {
			fail("session %s has the state %q, not live, unresponsive or gone", session.ID, session.State)
		}
		if (session.State == envoy.StateLive) != (session.StatusReply != "") {
			fail("session %s is %s, and a session answers its status exactly when it is live", session.ID, session.State)
		}
		if session.State == envoy.StateGone {
			if !session.LastSeen.IsZero() {
				fail("session %s is gone and has a last_seen, which no read of Dispatch can give", session.ID)
			}
		} else {
			notAfterNow("the last_seen of session "+session.ID, session.LastSeen)
		}
	}
	for _, issue := range s.Issues {
		project, _, _ := strings.Cut(issue.Key, "-")
		if !is(project, RefProject) {
			fail("issue %s is in no project of the seed", issue.Key)
		}
		if !slices.Contains(model.IssueStatuses, issue.Status) {
			fail("issue %s has the status %q, which is not one of Dispatch's", issue.Key, issue.Status)
		}
		if issue.Priority != nil && (*issue.Priority < 0 || *issue.Priority > 3) {
			fail("issue %s has the priority %d, not one from 0 to 3", issue.Key, *issue.Priority)
		}
		if issue.Parent != "" && (issue.Parent == issue.Key || !is(issue.Parent, RefIssue)) {
			fail("issue %s has the parent %q, which is no other issue of the seed", issue.Key, issue.Parent)
		}
		if issue.Assignee != "" && !is(issue.Assignee, RefPerson) {
			fail("issue %s is assigned to %q, who is no person of the seed", issue.Key, issue.Assignee)
		}
		if issue.Route != "" && !is(issue.Route, RefSession) {
			fail("issue %s routes to %q, which is no session of the seed", issue.Key, issue.Route)
		}
		if issue.Claim != nil {
			if !is(issue.Claim.Session, RefSession) {
				fail("issue %s is claimed by %q, which is no session of the seed", issue.Key, issue.Claim.Session)
			}
			notAfterNow("the claim of "+issue.Key, issue.Claim.At)
		}
		for _, holder := range issue.RoleHolders {
			if !is(holder.Session, RefSession) {
				fail("issue %s names %q as its %s, which is no session of the seed", issue.Key, holder.Session, holder.Role)
			}
		}
		notAfterNow("the created_at of "+issue.Key, issue.CreatedAt)
		if (issue.Status == "done") != (issue.ClosedAt != nil) {
			fail("issue %s is %s, and an issue has a closed_at exactly when it is done", issue.Key, issue.Status)
		}
		if issue.ClosedAt != nil {
			notAfterNow("the closed_at of "+issue.Key, *issue.ClosedAt)
			if issue.ClosedAt.Before(issue.CreatedAt) {
				fail("issue %s is closed before it was created", issue.Key)
			}
		}
	}
	for _, a := range s.Artifacts {
		if !is(a.Owner, RefIssue, RefProject) {
			fail("artifact %s belongs to %q, which is no issue or project of the seed", a.Slug, a.Owner)
		}
		if a.Kind != ArtifactDocument && a.Kind != ArtifactFile && a.Kind != ArtifactImage {
			fail("artifact %s has the kind %q, not document, file or image", a.Slug, a.Kind)
		}
		if (a.Kind != ArtifactDocument) != (a.ContentType != "") {
			fail("artifact %s is a %s, and an artifact has a content type exactly when it is not a document", a.Slug, a.Kind)
		}
		if a.Body == "" {
			fail("artifact %s has no body", a.Slug)
		}
		notAfterNow("the created_at of artifact "+a.Slug, a.CreatedAt)
	}
	for _, a := range s.Asks {
		if !is(a.Owner, RefIssue, RefDocument) {
			fail("ask %s is on %q, which is no issue or document of the seed", a.ID, a.Owner)
		}
		if !is(a.AskedBy, RefSession, RefPerson) {
			fail("ask %s is asked by %q, who is no session or person of the seed", a.ID, a.AskedBy)
		}
		if a.Question == "" || len(a.Options) == 0 {
			fail("ask %s needs a question and options", a.ID)
		}
		if a.State != AskOpen && a.State != AskAnswered {
			fail("ask %s has the state %q, not open or answered", a.ID, a.State)
		}
		if (a.State == AskAnswered) != (a.Answer != nil) {
			fail("ask %s is %s, and an ask has an answer exactly when it is answered", a.ID, a.State)
		}
		if a.Answer != nil {
			if !is(a.Answer.By, RefPerson) {
				fail("ask %s is answered by %q, who is no person of the seed", a.ID, a.Answer.By)
			}
			for _, selected := range a.Answer.Selected {
				if !slices.Contains(a.Options, selected) {
					fail("ask %s is answered with %q, which is not one of its options", a.ID, selected)
				}
			}
			notAfterNow("the answer of ask "+a.ID, a.Answer.At)
		}
		notAfterNow("the created_at of ask "+a.ID, a.CreatedAt)
	}
	for _, c := range s.Comments {
		if !is(c.Owner, RefIssue, RefDocument) {
			fail("comment %s is on %q, which is no issue or document of the seed", c.ID, c.Owner)
		}
		if !is(c.Author, RefSession, RefPerson) {
			fail("comment %s is by %q, who is no session or person of the seed", c.ID, c.Author)
		}
		notAfterNow("the created_at of comment "+c.ID, c.CreatedAt)
	}
	for _, m := range s.Messages {
		if !is(m.Issue, RefIssue) {
			fail("message %s is on %q, which is no issue of the seed", m.ID, m.Issue)
		}
		if !is(m.Author, RefSession, RefPerson) {
			fail("message %s is by %q, who is no session or person of the seed", m.ID, m.Author)
		}
		if m.To != "" && !is(m.To, RefSession) {
			fail("message %s is to %q, which is no session of the seed", m.ID, m.To)
		}
		notAfterNow("the created_at of message "+m.ID, m.CreatedAt)
	}
	for _, p := range s.Projects {
		if p.Visibility != "" && p.Visibility != ProjectPublic && p.Visibility != ProjectPrivate {
			fail("project %s has the visibility %q, not public or private", p.Key, p.Visibility)
		}
		if p.Private() && !is(p.Owner, RefPerson) {
			fail("project %s is private, and its owner %q is no person of the seed", p.Key, p.Owner)
		}
		for _, member := range p.Members {
			if !is(member, RefPerson) {
				fail("project %s lists %q, who is no person of the seed", p.Key, member)
			}
		}
	}
	for _, link := range s.Links {
		if !is(link.From, RefIssue) || !is(link.To, RefIssue) || link.From == link.To {
			fail("a link joins %q and %q, which are not two issues of the seed", link.From, link.To)
		}
		if link.Kind != LinkBlocks && link.Kind != LinkRelates {
			fail("the link from %s to %s has the kind %q, not blocks or relates", link.From, link.To, link.Kind)
		}
	}
	return errors.Join(errs...)
}

//go:embed tasks.json seed.json labels.json turns.json
var Files embed.FS

// LoadTurns answers the tasks of turns.json, each of which follows up an earlier turn.
func LoadTurns(fsys fs.FS) ([]Task, error) {
	var tasks []Task
	if err := decodeFile(fsys, "turns.json", &tasks); err != nil {
		return nil, err
	}
	for _, task := range tasks {
		if task.Earlier == nil {
			return nil, fmt.Errorf("eval: turns.json: task %s follows up no earlier turn", task.ID)
		}
	}
	return tasks, nil
}

func LoadTasks(fsys fs.FS) ([]Task, error) {
	var tasks []Task
	if err := decodeFile(fsys, "tasks.json", &tasks); err != nil {
		return nil, err
	}
	return tasks, nil
}

func LoadSeed(fsys fs.FS) (*Seed, error) {
	var seed Seed
	if err := decodeFile(fsys, "seed.json", &seed); err != nil {
		return nil, err
	}
	if err := seed.expand(); err != nil {
		return nil, fmt.Errorf("eval: seed.json: %w", err)
	}
	if err := seed.check(); err != nil {
		return nil, fmt.Errorf("eval: seed.json: %w", err)
	}
	return &seed, nil
}

func decodeFile(fsys fs.FS, name string, into any) error {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return fmt.Errorf("eval: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return fmt.Errorf("eval: %s: %w", name, err)
	}
	if err := decoder.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		return fmt.Errorf("eval: %s holds more than one JSON value", name)
	}
	return nil
}

func decodeName[T ~string](data []byte, into *T, known []T, what string) error {
	var name string
	if err := json.Unmarshal(data, &name); err != nil {
		return fmt.Errorf("a %s is a string: %w", what, err)
	}
	if !slices.Contains(known, T(name)) {
		names := make([]string, len(known))
		for i, k := range known {
			names[i] = string(k)
		}
		return fmt.Errorf("unknown %s %q: a %s is one of %s", what, name, what, strings.Join(names, ", "))
	}
	*into = T(name)
	return nil
}

// Unquestioned answers why a try of a task whose grade Asks did not end in a question: a plan it
// showed, or a last reply that asks nothing. It answers "" when the task wants no question, or when
// the try showed no plan and its reply asks one.
func Unquestioned(task Task, reviews []string, reply string) string {
	switch {
	case !task.Grade.Asks:
		return ""
	case len(reviews) > 0:
		return "showed a plan where the words leave the change open: " + strings.Join(reviews, "; ")
	case !strings.Contains(reply, "?"):
		return fmt.Sprintf("ended with no question: %q", reply)
	}
	return ""
}
