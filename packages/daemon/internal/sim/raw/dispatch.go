package raw

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Actor is who Dispatch names as having made a change: a person (user), a session, the daemon's
// own session or Dispatch itself (system), by its kind and id.
type Actor struct {
	Kind string
	ID   string
}

// Priority is an issue's Dispatch priority as the reader keeps it: P0, the most urgent, to P3, or
// NoPriority. Dispatch serves it as an integer from 0 for P0 to 3 for P3, or null for none.
type Priority uint8

// The four priorities Dispatch has, and none.
const (
	NoPriority Priority = iota
	P0
	P1
	P2
	P3
)

// String is the priority as Dispatch names it, P0 to P3, and "" for none.
func (p Priority) String() string {
	if p < P0 || p > P3 {
		return ""
	}
	return fmt.Sprintf("P%d", p-P0)
}

// decodePriority reads raw, a priority as Dispatch writes it in JSON: an integer from 0 to 3, or
// null for none. A level Dispatch never writes, outside 0 to 3, is none, as the daemon reads it; a
// value that is no integer and no null is refused.
func decodePriority(raw json.RawMessage) (Priority, error) {
	var level *int
	if err := json.Unmarshal(raw, &level); err != nil {
		return NoPriority, fmt.Errorf("the priority %s is no integer and no null", raw)
	}
	if level == nil || *level < 0 || *level > 3 {
		return NoPriority, nil
	}
	return P0 + Priority(*level), nil
}

// SessionClaim is the claim a session of Legion's runs, as the title Legion gives the session names
// it (`Legion <role> · <KEY>`): the claim's issue and role.
type SessionClaim struct {
	Issue string
	Role  Role
}

// legionTitle is the title of a Legion role's session, `Legion <role> · <issue or project>`.
var legionTitle = regexp.MustCompile(`^Legion ([a-z][a-z0-9-]*) · (.+)$`)

// sessionClaimOf is the claim a session's title names, nil for a title that names none: the
// controller's, which names its project, and the title of a session outside Legion.
func sessionClaimOf(title string) *SessionClaim {
	match := legionTitle.FindStringSubmatch(title)
	if match == nil || match[1] == string(RoleController) || match[1] == "sub-owner" || !issueKey.MatchString(match[2]) {
		return nil
	}
	return &SessionClaim{Issue: match[2], Role: Role(match[1])}
}

// DispatchEvent is one event of an issue's Dispatch event log as the reader keeps it
// (ParseDispatchEvent): the envelope every event carries, and the part of its payload the reader
// takes, in the one field its type fills. An event of a type the reader does not take carries its
// envelope alone.
type DispatchEvent struct {
	// ID is the event's id, which no other event of Dispatch has; Seq is its place in its issue's
	// log.
	ID  int64
	Seq int64
	// Key is the event's issue_key, and Project its project.
	Key     string
	Project string
	// Type is the event's type: issue.created, issue.updated, artifact.approved, ….
	Type  string
	Actor Actor
	// ActorClaim is the claim the actor's session runs, as its title names it: nil for an actor
	// that is no session or carries no title, and for a title that names no claim of an issue.
	ActorClaim *SessionClaim
	// At is the event's created_at.
	At time.Time
	// Issue is the issue as an issue.created, issue.updated or issue.closed event shows it.
	Issue *DispatchIssueState
	// Verdict is an artifact.approved or artifact.changes_requested event's verdict.
	Verdict *DispatchVerdict
	// Ask is the ask an ask.opened, ask.answered, ask.resolved or ask.asked_of event opens,
	// answers, resolves or hands to a person.
	Ask *DispatchAsk
	// Handoff is a handoff.recorded event's handoff.
	Handoff *DispatchHandoff
	// Claim is the issue's Dispatch claim the event shows, `<kind>:<id>` ("" for nobody), where it
	// shows one (ClaimShown): an issue event's, and an issue.claimed or issue.released event's. A
	// claim that names no actor, and an issue.claimed that names none, show no claim.
	Claim      string
	ClaimShown bool
	// Attribution is an issue.pull_request_attribution_changed event's move of a pull request.
	Attribution *DispatchAttribution
}

// DispatchIssueState is an issue as an issue event shows it once the event applied.
type DispatchIssueState struct {
	// Changed is the names of the fields the event changed, in Dispatch's order.
	Changed []string
	Status  string
	// BlockedBy is the keys of the issues the issue waits on, in Dispatch's order.
	BlockedBy []string
	// Parent is the key of the issue's Dispatch parent; "" for an issue under none.
	Parent string
	// Rank is Dispatch's fractional key of the issue, compared as bytes.
	Rank   string
	Labels []string
	// LabelsMissing distinguishes an older event without labels from a saved
	// empty list, which proves that admission's legion label was absent.
	LabelsMissing bool
	Priority      Priority
	// Resolved is the priority Dispatch resolved for the issue (resolved_priority): its own, else
	// that of the nearest issue above it on its parent chain that has one. ShowsResolved says the
	// event carries it: an event of a Dispatch release before resolved_priority carries none, and
	// the reader then rebuilds it from the parent chains. ResolvedFrom is the issue it comes from
	// (priority_from), "" for none.
	Resolved      Priority
	ShowsResolved bool
	ResolvedFrom  string
	// WriteID is the marked status write's UUID on its own event, not an actor guess.
	WriteID string
}

// DispatchVerdict is a verdict on a version of an issue's document: its artifact, the document's
// name, the version, and the reason a changes request gives ("" for an approval).
type DispatchVerdict struct {
	Artifact string
	Name     string
	Version  int
	Reason   string
}

// DispatchAsk is the ask an ask event is of, as the event leaves it: its id, its kind (question,
// approval), its state, the artifact of the document an approval asks about ("" for a question),
// and the person the ask waits on (asked_of), "" where it names none: an ask.asked_of event names
// the person an ask is handed to.
type DispatchAsk struct {
	ID       string
	Kind     string
	State    string
	Artifact string
	AskedOf  string
}

// DispatchHandoff is a handoff a role recorded on its issue: its id, the phase it hands over and
// the version of that phase's handoff.
type DispatchHandoff struct {
	ID      string
	Phase   string
	Version int
}

// DispatchAttribution is an issue.pull_request_attribution_changed event's move of a pull request:
// its repository and number, the issue it left and the issue it reached ("" for none), and the
// source that decided it.
type DispatchAttribution struct {
	Repo     string
	Number   int
	From, To string
	Source   string
}

// askApproval is the kind of an ask that asks a person to approve a document.
const askApproval = "approval"

// ParseDispatchEvent reads one event as Dispatch's issue event log serves it
// (GET /api/v1/issues/<KEY>/events), of any project. It refuses an event that is not one JSON
// object, that lacks its id, seq, issue_key, type, actor or created_at, or whose payload lacks a
// field its type's part reads: an issue event's status, a verdict's artifact_id and version, an
// ask's id, a handoff's handoff_id, phase and version, an attribution's repo and number. An issue
// event's changed, blocked_by, parent, rank, labels, priority, resolved_priority and priority_from
// are read where it carries them, since an event retained from an older Dispatch lacks some; a
// field present with another JSON type is refused all the same. A priority outside Dispatch's
// levels is none. The claim an event shows is never refused: one that is no claim object or names
// no actor shows none. An event without its project is of the project its key begins with.
func ParseDispatchEvent(event []byte) (DispatchEvent, error) {
	var envelope struct {
		ID        *int64     `json:"id"`
		Seq       *int64     `json:"seq"`
		IssueKey  *string    `json:"issue_key"`
		Project   *string    `json:"project"`
		Type      *string    `json:"type"`
		CreatedAt *time.Time `json:"created_at"`
		Actor     *struct {
			Kind   *string `json:"kind"`
			ID     *string `json:"id"`
			Origin *struct {
				SessionTitle *string `json:"session_title"`
			} `json:"origin"`
		} `json:"actor"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(event, &envelope); err != nil {
		return DispatchEvent{}, fmt.Errorf("a Dispatch event is not one JSON object of an event's fields: %w", err)
	}
	switch {
	case envelope.ID == nil, envelope.Seq == nil, envelope.IssueKey == nil, envelope.Type == nil, envelope.CreatedAt == nil,
		envelope.Actor == nil, envelope.Actor.Kind == nil, envelope.Actor.ID == nil:
		return DispatchEvent{}, fmt.Errorf("the Dispatch event %s lacks its id, seq, issue_key, type, actor or created_at", event)
	}
	parsed := DispatchEvent{ID: *envelope.ID, Seq: *envelope.Seq, Key: *envelope.IssueKey, Type: *envelope.Type,
		Actor: Actor{Kind: *envelope.Actor.Kind, ID: *envelope.Actor.ID}, At: *envelope.CreatedAt}
	if envelope.Project != nil {
		parsed.Project = *envelope.Project
	} else {
		parsed.Project, _, _ = strings.Cut(parsed.Key, "-")
	}
	if origin := envelope.Actor.Origin; parsed.Actor.Kind == "session" && origin != nil && origin.SessionTitle != nil {
		parsed.ActorClaim = sessionClaimOf(*origin.SessionTitle)
	}
	refuse := func(err error) (DispatchEvent, error) {
		return DispatchEvent{}, fmt.Errorf("the %s event of %s at seq %d: %w", parsed.Type, parsed.Key, parsed.Seq, err)
	}
	var err error
	switch parsed.Type {
	case "issue.created", "issue.updated", "issue.closed":
		err = parsed.readIssue(envelope.Payload)
	case "issue.claimed", "issue.released":
		var payload struct {
			Claim json.RawMessage `json:"claim"`
		}
		if json.Unmarshal(envelope.Payload, &payload) == nil {
			parsed.Claim, parsed.ClaimShown = eventClaim(payload.Claim)
		}
		if parsed.Type == "issue.claimed" && parsed.Claim == "" {
			parsed.ClaimShown = false
		}
	case "artifact.approved", "artifact.changes_requested":
		err = parsed.readVerdict(envelope.Payload)
	case "ask.opened", "ask.answered", "ask.resolved", "ask.asked_of":
		err = parsed.readAsk(envelope.Payload)
	case "handoff.recorded":
		var payload struct {
			ID      *string `json:"handoff_id"`
			Phase   *string `json:"phase"`
			Version *int    `json:"version"`
		}
		if err = json.Unmarshal(envelope.Payload, &payload); err == nil {
			if payload.ID == nil || payload.Phase == nil || payload.Version == nil {
				err = errors.New("its payload has no handoff_id, phase or version")
			} else {
				parsed.Handoff = &DispatchHandoff{ID: *payload.ID, Phase: *payload.Phase, Version: *payload.Version}
			}
		}
	case "issue.pull_request_attribution_changed":
		err = parsed.readAttribution(envelope.Payload)
	}
	if err != nil {
		return refuse(err)
	}
	return parsed, nil
}

// readIssue reads an issue event's payload into e.Issue and e.Claim.
func (e *DispatchEvent) readIssue(raw json.RawMessage) error {
	var payload struct {
		Changed      []string        `json:"changed"`
		Status       *string         `json:"status"`
		BlockedBy    []string        `json:"blocked_by"`
		Parent       *string         `json:"parent"`
		Rank         *string         `json:"rank"`
		Labels       json.RawMessage `json:"labels"`
		Priority     json.RawMessage `json:"priority"`
		Resolved     json.RawMessage `json:"resolved_priority"`
		PriorityFrom *string         `json:"priority_from"`
		Claim        json.RawMessage `json:"claim"`
		WriteID      string          `json:"write_id"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	if payload.Status == nil {
		return errors.New("its payload has no status")
	}
	state := &DispatchIssueState{Changed: payload.Changed, Status: *payload.Status, BlockedBy: payload.BlockedBy,
		Parent: deref(payload.Parent), Rank: deref(payload.Rank), ResolvedFrom: deref(payload.PriorityFrom),
		LabelsMissing: payload.Labels == nil || isNull(payload.Labels)}
	state.WriteID = payload.WriteID
	if payload.Labels != nil {
		if err := json.Unmarshal(payload.Labels, &state.Labels); err != nil {
			return err
		}
	}
	var err error
	if payload.Priority != nil {
		if state.Priority, err = decodePriority(payload.Priority); err != nil {
			return err
		}
	}
	if payload.Resolved != nil {
		if state.Resolved, err = decodePriority(payload.Resolved); err != nil {
			return fmt.Errorf("its resolved_priority: %w", err)
		}
		state.ShowsResolved = true
	}
	e.Issue = state
	e.Claim, e.ClaimShown = eventClaim(payload.Claim)
	return nil
}

// readVerdict reads an artifact verdict's payload into e.Verdict.
func (e *DispatchEvent) readVerdict(raw json.RawMessage) error {
	var payload struct {
		ArtifactID *string `json:"artifact_id"`
		Name       *string `json:"name"`
		Version    *int    `json:"version"`
		Reason     *string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	if payload.ArtifactID == nil || payload.Version == nil {
		return errors.New("its payload has no artifact_id or no version")
	}
	e.Verdict = &DispatchVerdict{Artifact: *payload.ArtifactID, Name: deref(payload.Name), Version: *payload.Version, Reason: deref(payload.Reason)}
	return nil
}

// readAsk reads an ask event's payload into e.Ask.
func (e *DispatchEvent) readAsk(raw json.RawMessage) error {
	var payload struct {
		ID       *string `json:"id"`
		Kind     string  `json:"kind"`
		State    string  `json:"state"`
		AskedOf  *string `json:"asked_of"`
		Approval *struct {
			ArtifactID string `json:"artifact_id"`
		} `json:"approval"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	if payload.ID == nil {
		return errors.New("its payload has no id")
	}
	ask := &DispatchAsk{ID: *payload.ID, Kind: payload.Kind, State: payload.State, AskedOf: deref(payload.AskedOf)}
	if payload.Kind == askApproval && payload.Approval != nil {
		ask.Artifact = payload.Approval.ArtifactID
	}
	e.Ask = ask
	return nil
}

// readAttribution reads an attribution event's payload into e.Attribution.
func (e *DispatchEvent) readAttribution(raw json.RawMessage) error {
	var payload struct {
		Repo   *string `json:"repo"`
		Number *int    `json:"number"`
		From   *string `json:"from"`
		To     *string `json:"to"`
		Source string  `json:"source"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	if payload.Repo == nil || payload.Number == nil {
		return errors.New("its payload has no repo or number")
	}
	e.Attribution = &DispatchAttribution{Repo: *payload.Repo, Number: *payload.Number, From: deref(payload.From), To: deref(payload.To),
		Source: payload.Source}
	return nil
}

// eventClaim reads an event's claim, `<kind>:<id>`, "" for null, and whether the event shows it:
// an absent claim, one that is no claim object and one that names no actor show none, as the
// daemon's decoder reads them.
func eventClaim(raw json.RawMessage) (string, bool) {
	if raw == nil {
		return "", false
	}
	var claimed *struct {
		Actor struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
	}
	if err := json.Unmarshal(raw, &claimed); err != nil {
		return "", false
	}
	if claimed == nil {
		return "", true
	}
	if claimed.Actor.Kind == "" || claimed.Actor.ID == "" {
		return "", false
	}
	return claimed.Actor.Kind + ":" + claimed.Actor.ID, true
}

// deref is *s, "" for nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// SettingsEvent is one of a project's settings events of Dispatch's event log: its id, its place
// in the project's own log (Seq), its project and type (settings.<what>.updated), who made the
// change, when, and, for settings.project_default_assignee.updated, the person the project's
// default assignee becomes.
type SettingsEvent struct {
	ID, Seq         int64
	Project, Type   string
	Actor           Actor
	At              time.Time
	DefaultAssignee string
}

// defaultAssigneeEvent is the settings event that moves a project's default assignee.
const defaultAssigneeEvent = "settings.project_default_assignee.updated"

// ParseSettingsEvent reads one settings event as Dispatch's event log serves it
// (GET /api/v1/events/log). It refuses an event that is not one JSON object, that lacks its id,
// seq, project, type, actor or created_at, whose type is no settings type, and a move of the
// default assignee that names no assignee.
func ParseSettingsEvent(event []byte) (SettingsEvent, error) {
	var e struct {
		ID        *int64     `json:"id"`
		Seq       *int64     `json:"seq"`
		Project   *string    `json:"project"`
		Type      *string    `json:"type"`
		CreatedAt *time.Time `json:"created_at"`
		Actor     *struct {
			Kind *string `json:"kind"`
			ID   *string `json:"id"`
		} `json:"actor"`
		Payload struct {
			Assignee *string `json:"assignee"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(event, &e); err != nil {
		return SettingsEvent{}, fmt.Errorf("a settings event is no JSON object of an event's members: %w", err)
	}
	if e.ID == nil || e.Seq == nil || e.Project == nil || e.Type == nil || e.CreatedAt == nil || e.Actor == nil || e.Actor.Kind == nil || e.Actor.ID == nil {
		return SettingsEvent{}, fmt.Errorf("the settings event %s lacks its id, seq, project, type, actor or created_at", event)
	}
	if !strings.HasPrefix(*e.Type, "settings.") {
		return SettingsEvent{}, fmt.Errorf("the event %d is of the type %s, no settings type", *e.ID, *e.Type)
	}
	parsed := SettingsEvent{ID: *e.ID, Seq: *e.Seq, Project: *e.Project, Type: *e.Type, Actor: Actor{Kind: *e.Actor.Kind, ID: *e.Actor.ID},
		At: e.CreatedAt.UTC()}
	if parsed.Type == defaultAssigneeEvent {
		if e.Payload.Assignee == nil || *e.Payload.Assignee == "" {
			return SettingsEvent{}, fmt.Errorf("the event %d moves the project's default assignee and names no assignee", parsed.ID)
		}
		parsed.DefaultAssignee = *e.Payload.Assignee
	}
	return parsed, nil
}

// LoggedEvent is one event of a page of Dispatch's whole event log, of any project and type: its
// id, its project, its type, and the event itself, which ParseSettingsEvent reads where it is a
// settings event.
type LoggedEvent struct {
	ID      int64
	Project string
	Type    string
	Event   json.RawMessage
}

// ParseEventLogPage reads one page of Dispatch's event log (GET /api/v1/events/log?after=<id>),
// a JSON array of events in the order of their ids. A collector reads the next page after the
// last event's id. It refuses a page that is no array of events, an event without its id, project
// or type, and ids that do not ascend.
func ParseEventLogPage(page []byte) ([]LoggedEvent, error) {
	var events []json.RawMessage
	if err := json.Unmarshal(page, &events); err != nil {
		return nil, fmt.Errorf("a page of the event log is no JSON array of events: %w", err)
	}
	logged := make([]LoggedEvent, 0, len(events))
	for i, event := range events {
		var head struct {
			ID      *int64  `json:"id"`
			Project *string `json:"project"`
			Type    *string `json:"type"`
		}
		if err := json.Unmarshal(event, &head); err != nil || head.ID == nil || head.Project == nil || head.Type == nil {
			return nil, fmt.Errorf("event %d of a page of the event log has no id, project or type", i+1)
		}
		if i > 0 && *head.ID <= logged[i-1].ID {
			return nil, fmt.Errorf("event %d of a page of the event log has the id %d, not after %d", i+1, *head.ID, logged[i-1].ID)
		}
		logged = append(logged, LoggedEvent{ID: *head.ID, Project: *head.Project, Type: *head.Type, Event: event})
	}
	return logged, nil
}

// Issue is one issue as Dispatch serves it in its listing (GET /api/v1/issues?project=<P>) and
// in its detail (GET /api/v1/issues/<KEY>), which the read of an issue's ancestors takes: its key
// and project, status, parent, own priority, the priority Dispatch resolved for it and the issue
// that comes from, rank, the keys it waits on, its labels, and its times.
type Issue struct {
	Key, Project string
	Status       string
	Parent       string
	Priority     Priority
	Resolved     Priority
	ResolvedFrom string
	Rank         string
	BlockedBy    []string
	Labels       []string
	Created      time.Time
	Updated      time.Time
	// Closed is when the issue closed, zero for an open one.
	Closed time.Time
	// LastSeq is the seq of the last event of the issue's log.
	LastSeq int64
}

// issueFields is an issue as Dispatch serves it, the members the reader takes.
type issueFields struct {
	Key          *string         `json:"key"`
	Project      *string         `json:"project"`
	Status       *string         `json:"status"`
	Parent       *string         `json:"parent"`
	Priority     json.RawMessage `json:"priority"`
	Resolved     json.RawMessage `json:"resolved_priority"`
	PriorityFrom *string         `json:"priority_from"`
	Rank         *string         `json:"rank"`
	BlockedBy    []string        `json:"blocked_by"`
	Labels       []string        `json:"labels"`
	CreatedAt    *time.Time      `json:"created_at"`
	UpdatedAt    *time.Time      `json:"updated_at"`
	ClosedAt     *time.Time      `json:"closed_at"`
	LastSeq      *int64          `json:"last_seq"`
}

// issue is f as the reader keeps it, refusing an issue without its key, status, priority,
// resolved priority or created_at. The project is the key's where the issue names none, as the
// listing's issues do.
func (f issueFields) issue() (Issue, error) {
	if f.Key == nil || f.Status == nil || f.Priority == nil || f.Resolved == nil || f.CreatedAt == nil {
		return Issue{}, errors.New("an issue lacks its key, status, priority, resolved_priority or created_at")
	}
	issue := Issue{Key: *f.Key, Status: *f.Status, Parent: deref(f.Parent), ResolvedFrom: deref(f.PriorityFrom), Rank: deref(f.Rank),
		BlockedBy: f.BlockedBy, Labels: f.Labels, Created: *f.CreatedAt}
	if issue.Project = deref(f.Project); issue.Project == "" {
		issue.Project, _, _ = strings.Cut(issue.Key, "-")
	}
	var err error
	if issue.Priority, err = decodePriority(f.Priority); err != nil {
		return Issue{}, fmt.Errorf("the issue %s: %w", issue.Key, err)
	}
	if issue.Resolved, err = decodePriority(f.Resolved); err != nil {
		return Issue{}, fmt.Errorf("the issue %s's resolved_priority: %w", issue.Key, err)
	}
	if f.UpdatedAt != nil {
		issue.Updated = *f.UpdatedAt
	}
	if f.ClosedAt != nil {
		issue.Closed = *f.ClosedAt
	}
	if f.LastSeq != nil {
		issue.LastSeq = *f.LastSeq
	}
	return issue, nil
}

// ParseIssue reads one issue's detail as Dispatch serves it (GET /api/v1/issues/<KEY>). It refuses
// an answer that is no JSON object of an issue's members, and an issue that lacks its key, status,
// priority, resolved_priority or created_at.
func ParseIssue(body []byte) (Issue, error) {
	var fields issueFields
	if err := json.Unmarshal(body, &fields); err != nil {
		return Issue{}, fmt.Errorf("Dispatch's answer is no issue: %w", err)
	}
	return fields.issue()
}

// IssuePage is one page of Dispatch's listing of a project's issues: its issues, the offset and
// the limit it was read with, and the project's count of issues, which says whether a later page
// holds more.
type IssuePage struct {
	Issues        []Issue
	Offset, Limit int
	Total         int
}

// ParseIssuePage reads one page of Dispatch's listing of a project's issues
// (GET /api/v1/issues?project=<P>&limit=<n>&offset=<n>). It refuses a page that is not
// {issues, limit, offset, total}, a page of more issues than its limit, and an issue ParseIssue
// would refuse.
func ParseIssuePage(page []byte) (IssuePage, error) {
	var listing struct {
		Issues []issueFields `json:"issues"`
		Limit  *int          `json:"limit"`
		Offset *int          `json:"offset"`
		Total  *int          `json:"total"`
	}
	if err := json.Unmarshal(page, &listing); err != nil {
		return IssuePage{}, fmt.Errorf("a page of Dispatch's issues is no listing: %w", err)
	}
	if listing.Issues == nil || listing.Limit == nil || listing.Offset == nil || listing.Total == nil {
		return IssuePage{}, errors.New("a page of Dispatch's issues lacks its issues, limit, offset or total")
	}
	if len(listing.Issues) > *listing.Limit {
		return IssuePage{}, fmt.Errorf("a page of Dispatch's issues holds %d issues, past its limit %d", len(listing.Issues), *listing.Limit)
	}
	read := IssuePage{Offset: *listing.Offset, Limit: *listing.Limit, Total: *listing.Total, Issues: make([]Issue, 0, len(listing.Issues))}
	for i, fields := range listing.Issues {
		issue, err := fields.issue()
		if err != nil {
			return IssuePage{}, fmt.Errorf("issue %d of the page: %w", i+1, err)
		}
		read.Issues = append(read.Issues, issue)
	}
	return read, nil
}
