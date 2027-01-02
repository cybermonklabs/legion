package issues

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var (
	_ routing.JSONBodyValidator = (*PatchIssueV2Input)(nil)
	_ routing.JSONFaultNamer    = (*PatchIssueV2Input)(nil)
)

type ChangeInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body PatchIssueV2Input
}

type ChangeAnswer struct{ Body IssuePatchAnswer }

type PatchIssueV2Input struct {
	core.UpdateIssueInput `dispatch:"private"`
	DesignGates           *[]IssueDesignGateInput `json:"design_gates,omitempty" nullable:"true"`
	DesignGatesOpen       json.RawMessage         `json:"design_gates_open,omitempty"`
	IncludeChildren       *bool                   `json:"include_children,omitempty"`
	UnlinkChildren        *bool                   `json:"unlink_children,omitempty"`
	DryRun                *bool                   `json:"dry_run,omitempty"`
	IncludeParent         *bool                   `json:"include_parent,omitempty"`
	State                 *string                 `json:"state,omitempty" closedset:"issue_status" doc:"The state to set. done with request_id and expected_revision asks for a close that Dispatch verifies, or for a cancellation."`
	Reason                *string                 `json:"reason,omitempty" doc:"Why the state changes, posted as a message of the issue with the change."`
	CancelReason          *string                 `json:"cancel_reason,omitempty" doc:"Asks a close to cancel the unfinished work, and says why."`
	RequestID             *string                 `json:"request_id,omitempty" doc:"The UUID of a close. A repeat of it is the same close."`
	ExpectedRevision      *int64                  `json:"expected_revision,omitempty" doc:"The issue's last_seq that a close was decided at."`
	WriteID               *string                 `json:"write_id,omitempty" doc:"A UUID that the event of this status write carries."`
	CheckIn               json.RawMessage         `json:"check_in,omitempty"`
	Milestones            json.RawMessage         `json:"milestones,omitempty"`
}

func (input *PatchIssueV2Input) dependencyMembers() core.IssueDependencyMembers {
	return core.IssueDependencyMembers{Needs: input.Needs, BlockedBy: input.BlockedBy}
}

func (input *PatchIssueV2Input) ValidateJSONBody(body []byte) error {
	var err error
	input.Waits, err = core.DecodeIssueWaits(input.dependencyMembers(), body)
	return err
}

func (input *PatchIssueV2Input) FirstJSONFault(body []byte, decodeErr error) error {
	return core.FirstDependencyFault(input.dependencyMembers(), body, decodeErr)
}

// UndecodedMembers are the objects that the members hold which the body keeps undecoded.
func (PatchIssueV2Input) UndecodedMembers() []any { return []any{CheckInInput{}, MilestoneInput{}} }

// TransformSchema states the members that the body keeps undecoded.
func (PatchIssueV2Input) TransformSchema(r huma.Registry, schema *huma.Schema) *huma.Schema {
	least, most := 0.0, 3.0
	maps.Copy(schema.Properties, map[string]*huma.Schema{
		"assignee":          {Type: huma.TypeString, Nullable: true, Format: "email", Description: "the lowercase email of a person who has signed in to Dispatch"},
		"blocked_by":        keys(),
		"check_in":          orNull[CheckInInput](r),
		"components":        orNull[issuekit.IssueComponentsInput](r),
		"design_gates_open": {Type: huma.TypeBoolean, Nullable: true},
		"due_date":          day(),
		"milestones":        {Type: huma.TypeObject, AdditionalProperties: orNull[MilestoneInput](r)},
		"needs":             keys(),
		"parent":            {Type: huma.TypeString, Nullable: true, Description: "an issue key, such as CORE-123"},
		"priority":          {Type: huma.TypeInteger, Nullable: true, Minimum: &least, Maximum: &most, Description: issuekit.PriorityText},
		"repo":              {Type: huma.TypeString, Nullable: true, Description: `a GitHub repository as "owner/name"`},
	})
	return schema
}

func keys() *huma.Schema {
	return &huma.Schema{Type: huma.TypeArray, Nullable: true, Items: &huma.Schema{Type: huma.TypeString}}
}

func day() *huma.Schema {
	return &huma.Schema{
		Type: huma.TypeString, Nullable: true, Format: "date", Pattern: "^[0-9]{4}-[0-9]{2}-[0-9]{2}$",
		Description: `a calendar day as "YYYY-MM-DD" (0001-01-01 to 9999-12-31)`,
	}
}

func orNull[T any](r huma.Registry) *huma.Schema {
	return &huma.Schema{AnyOf: []*huma.Schema{r.Schema(reflect.TypeFor[T](), true, ""), {Type: huma.TypeNull}}}
}

type IssueDesignGateInput struct {
	// kept for one release: steps-write-admits
	Step       string `json:"step" enum:"decisions,criteria,spec" required:"true"`
	ArtifactID string `json:"artifact_id" required:"true"`
	Holds      *bool  `json:"holds"`
}

// CheckInInput is the member check_in of a PATCH of an issue: the check-in to turn on, or the
// changes of the issue's check-in.
type CheckInInput struct {
	ThreadID      *string `json:"thread_id,omitempty" description:"A comment of the issue: the check-in takes the thread that holds it. Required to turn a check-in on; a comment of another thread moves the check-in there."`
	SessionID     *string `json:"session_id,omitempty" description:"The agent session that gets the prompt. Required to turn a check-in on; a change moves the check-in to another session."`
	Prompt        *string `json:"prompt,omitempty" minLength:"1" maxLength:"4000" description:"The prompt, 1 to 4000 characters: an empty one is 400 INVALID_INPUT, a longer one 400 CAP_EXCEEDED. A check-in turned on without one takes the default prompt."`
	IntervalHours *int    `json:"interval_hours,omitempty" enum:"1,2,4,12,24" description:"Hours between reminders: 1, 2, 4, 12 or 24. A check-in turned on without one comes every 2 hours."`
	State         *string `json:"state,omitempty" enum:"active,paused" description:"active or paused. A resume starts a new interval from now."`
}

// MilestoneInput is the change of one milestone in the issue's milestones member.
type MilestoneInput struct {
	Name       *string              `json:"name,omitempty" maxLength:"200" description:"A plain-text name, required to make a milestone."`
	Order      *int                 `json:"order,omitempty"`
	Tasks      *[]string            `json:"tasks,omitempty" nullable:"false"`
	Done       *bool                `json:"done,omitempty"`
	DueDate    json.RawMessage      `json:"due_date,omitempty"`
	Issues     *[]string            `json:"issues,omitempty" nullable:"false"`
	WaitsFor   *MilestoneWaitsInput `json:"waits_for,omitempty" nullable:"false"`
	ExpectedAt json.RawMessage      `json:"expected_at,omitempty"`
	Status     json.RawMessage      `json:"status,omitempty"`
	StatusNote json.RawMessage      `json:"status_note,omitempty"`
}

// ValidateJSONBody refuses fields a milestone write does not take.
func (input *MilestoneInput) ValidateJSONBody(body []byte) error {
	if unknown := core.UndeclaredMembers(input, body); len(unknown) > 0 {
		return core.Errorf(apicode.MilestoneInput, "unknown milestone fields: %s", strings.Join(unknown, ", "))
	}
	var sent struct {
		Tasks    json.RawMessage `json:"tasks"`
		Issues   json.RawMessage `json:"issues"`
		WaitsFor json.RawMessage `json:"waits_for"`
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		return core.Errorf(apicode.MilestoneInput, "give a JSON object with fields to change")
	}
	if string(sent.Tasks) == "null" {
		return core.Errorf(apicode.MilestoneInput, "tasks must be an array of task keys. Give [] to clear the tasks")
	}
	if string(sent.Issues) == "null" {
		return core.Errorf(apicode.MilestoneInput, "issues must be an array of issue keys. Give [] to clear the issues")
	}
	if input.Issues != nil {
		if err := checkMilestoneIssueNames(*input.Issues); err != nil {
			return err
		}
	}
	return input.checkWaitInput(sent.WaitsFor)
}

func checkMilestoneIssueNames(keys []string) error {
	for i, key := range keys {
		key = strings.ToUpper(strings.TrimSpace(key))
		if key == "" || strings.ContainsRune(key, 0) {
			return core.Errorf(apicode.MilestoneInput, "give issue keys such as OPS-4")
		}
		keys[i] = key
	}
	return nil
}

func (input *MilestoneInput) checkWaitInput(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	if input.WaitsFor == nil || input.WaitsFor.Milestones == nil || input.WaitsFor.Issues == nil {
		return core.Errorf(apicode.MilestoneInput, "waits_for must give both arrays, milestones and issues")
	}
	if unknown := core.UndeclaredMembers(input.WaitsFor, raw); len(unknown) > 0 {
		return core.Errorf(apicode.MilestoneInput, "unknown waits_for fields: %s", strings.Join(unknown, ", "))
	}
	if err := checkMilestoneIssueNames(input.WaitsFor.Issues); err != nil {
		return err
	}
	var sent struct {
		Asks json.RawMessage `json:"asks"`
	}
	if err := json.Unmarshal(raw, &sent); err != nil {
		return core.Errorf(apicode.MilestoneInput, "waits_for must be an object")
	}
	if string(sent.Asks) == "null" {
		return core.Errorf(apicode.MilestoneInput, "waits_for asks must be an array of ask IDs. Give [] to clear it")
	}
	for i, id := range input.WaitsFor.Asks {
		canonical, valid := access.CanonicalID(id)
		if !valid {
			return askroutes.NoAsk(id)
		}
		input.WaitsFor.Asks[i] = canonical
	}
	for _, wait := range []struct {
		kind string
		ids  []string
	}{
		{"issue", input.WaitsFor.Issues},
		{"milestone", input.WaitsFor.Milestones},
		{"ask", input.WaitsFor.Asks},
	} {
		seen := make(map[string]bool, len(wait.ids))
		for _, id := range wait.ids {
			if id == "" {
				return core.Errorf(apicode.MilestoneInput, "waits_for must give a %s ID", wait.kind)
			}
			if seen[id] {
				return core.Errorf(apicode.MilestoneInput, "waits_for %s %q occurs more than once", wait.kind, id)
			}
			seen[id] = true
		}
	}
	return nil
}

// TransformSchema states the members that the body keeps undecoded.
func (MilestoneInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["due_date"] = day()
	note := 200
	schema.Properties["expected_at"] = &huma.Schema{Type: huma.TypeString, Nullable: true, Format: "date-time", Description: "an RFC3339 timestamp"}
	schema.Properties["status"] = &huma.Schema{AnyOf: []*huma.Schema{{
		Type: huma.TypeString, Enum: []any{"not_started", "under_way", "blocked"},
		Description: "The explicit milestone status. Give null to clear it.",
	}, {Type: huma.TypeNull}}}
	schema.Properties["status_note"] = &huma.Schema{
		Type: huma.TypeString, MaxLength: &note,
		Description: "The reason required for blocked. Omit when clearing the status, marking the milestone done, or setting any other status.",
	}
	return schema
}

// IssuePatchAnswer is the issue after a change of it, and how it closed where the change asked for that.
type IssuePatchAnswer struct {
	issuekit.IssueChange `dispatch:"private"`
	Close                *IssueCloseState `json:"close,omitempty"`
}

// StatusChangeAnswer is the issue and every issue that a change of its state moved, and how it closed where the
// change asked for that.
type StatusChangeAnswer struct {
	core.StatusChangeAnswer `dispatch:"private"`
	Close                   *IssueCloseState `json:"close,omitempty"`
}

type IssueCloseState struct {
	Issue          string                       `json:"issue"`
	Revision       int64                        `json:"revision" minimum:"0"`
	State          string                       `json:"state" enum:"open,closed"`
	Blockers       []issuekit.IssueCloseBlocker `json:"blockers" nullable:"false"`
	Disposition    *string                      `json:"disposition" enum:"verified,ordinary,cancelled"`
	CloseRequestID *string                      `json:"close_request_id" format:"uuid"`
	CloseSequence  int64                        `json:"close_sequence,omitempty" minimum:"1"`
	FoldedInto     string                       `json:"folded_into,omitempty"`
	Reason         string                       `json:"reason,omitempty"`
	ReasonComment  *string                      `json:"reason_comment" doc:"The id of the comment that holds the reason given with a change of the state, or null."`
	Request        *core.IssueCloseRecord       `json:"request"`

	Verification *issuekit.IssueCloseVerification `json:"verification,omitempty"`
}

type IssueCloseRefusalBody struct {
	core.IssueCloseRecord `dispatch:"private"`
	Outcome               string `json:"outcome" enum:"refused"`
	Code                  string `json:"code" enum:"CLOSE_REVISION_STALE,CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Error                 string `json:"error"`
}

// IssueCheckInAnswer is the answer of a PATCH of an issue whose body holds check_in.
type IssueCheckInAnswer struct {
	model.Issue
	CheckIn json.RawMessage `json:"check_in" required:"true"`
}

// TransformSchema states the member that the answer holds encoded.
func (IssueCheckInAnswer) TransformSchema(r huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["check_in"] = orNull[CheckInView](r)
	return schema
}

// CheckInView is an issue's check-in that is not removed, as the member check_in gives it.
type CheckInView struct {
	ID            string            `json:"id"`
	ThreadID      string            `json:"thread_id" description:"The first comment of the thread the check-in is in."`
	Owner         string            `json:"owner" description:"The login of the person who turned the check-in on."`
	SessionID     string            `json:"session_id"`
	SessionTitle  string            `json:"session_title" description:"The newest title the session stamped; empty where it stamped none and where the reader may not see the session."`
	State         string            `json:"state" enum:"active,paused"`
	IntervalHours int               `json:"interval_hours" enum:"1,2,4,12,24"`
	Prompt        string            `json:"prompt"`
	NextDueAt     *time.Time        `json:"next_due_at" description:"Null while the check-in is paused or its issue is closed."`
	Now           time.Time         `json:"now" description:"Dispatch's check-in clock at the read: wait next_due_at - now, not a time of your own clock."`
	Mark          model.CheckInMark `json:"mark"`
}

// CheckInMemberText says what the member check_in holds, in the read of one issue, the issue lists
// and the answer of a check-in write.
const CheckInMemberText = "check_in, the issue's check-in that is not removed, null where it has none: its id, thread_id, owner, " +
	"session_id and session_title (empty where the reader may not see the session), state (active or paused), " +
	"interval_hours, prompt, next_due_at (null while it is paused or the issue is closed), mark, and now, " +
	"Dispatch's check-in clock at the read"

// MilestoneIssue is the summary of a visible issue grouped in a milestone.
type MilestoneIssue struct {
	Key      string     `json:"key"`
	Title    string     `json:"title"`
	Status   string     `json:"status" closedset:"issue_status"`
	ClosedAt *time.Time `json:"closed_at" required:"true"`
	DueDate  *string    `json:"due_date" required:"true" format:"date"`
}

// MilestoneWaitsInput replaces the milestone and visible issue waits, and visible ask waits when supplied.
type MilestoneWaitsInput struct {
	Milestones []string `json:"milestones" required:"true" nullable:"false"`
	Issues     []string `json:"issues" required:"true" nullable:"false"`
	Asks       []string `json:"asks,omitempty" nullable:"false"`
}

// MilestoneWaitsRead names the visible waits and counts the issues and asks left out.
type MilestoneWaitsRead struct {
	workflowstore.MilestoneWaits
	OmittedIssues int `json:"omitted_issues" required:"true"`
	OmittedAsks   int `json:"omitted_asks" required:"true"`
}

// MilestoneAsk describes the current state of an issue's ask that a milestone waits for.
type MilestoneAsk struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	State     string  `json:"state" closedset:"ask_state"`
	Recipient *string `json:"recipient" required:"true"`
	IssueKey  string  `json:"issue_key"`
}

// MilestoneRead includes visible issue members and the task keys no longer in the plan.
type MilestoneRead struct {
	workflowstore.Milestone
	MissingTasks  []string           `json:"missing_tasks" nullable:"false"`
	IssueDetails  []MilestoneIssue   `json:"issue_details" nullable:"false"`
	AskDetails    []MilestoneAsk     `json:"ask_details" nullable:"false"`
	OmittedIssues int                `json:"omitted_issues" required:"true"`
	WaitsFor      MilestoneWaitsRead `json:"waits_for"`
}

// MilestoneWritten is the result of one item of a milestone write.
type MilestoneWritten struct {
	MilestoneRead
	Created       *bool    `json:"created,omitempty"`
	DroppedTasks  []string `json:"dropped_tasks,omitempty" nullable:"false"`
	DroppedIssues []string `json:"dropped_issues,omitempty" nullable:"false"`
}

// IssueMilestoneAnswer holds the issue and the results of a PATCH of its milestones.
type IssueMilestoneAnswer struct {
	model.Issue
	Milestones       []MilestoneRead             `json:"milestones" nullable:"false"`
	MilestonesChange map[string]MilestoneWritten `json:"milestones_change" nullable:"false"`
}
