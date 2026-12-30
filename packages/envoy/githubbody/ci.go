package githubbody

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"
	"time"
)

// Member is one member of a GitHub body as GitHub sent it: absent (Set false), null (Set and
// Null), or a value. Err is why a value did not decode as a T; the reader decides whether that
// fails its message or reads the member as absent. A member that is an object of Members records
// its own members' errors, not its own.
type Member[T any] struct {
	Set, Null bool
	Value     T
	Err       error
}

func (m *Member[T]) UnmarshalJSON(raw []byte) error {
	*m = Member[T]{Set: true}
	if string(raw) == "null" {
		m.Null = true
		return nil
	}
	m.Err = UnmarshalCI(raw, &m.Value)
	return nil
}

func (Member[T]) memberOf() reflect.Type { return reflect.TypeFor[T]() }

// UnmarshalCI reads a copy or a repair answer with the exact member names the projection keeps.
// The last occurrence of a repeated name wins, as it did in the map-based reader.
func UnmarshalCI(raw []byte, shape any) error {
	return jsonv2.Unmarshal(raw, shape, json.DefaultOptionsV1(), jsonv2.MatchCaseInsensitiveNames(false))
}

// OutputText is a check run output's title or summary. A copy keeps at most its first
// cievidence.OutputRunes characters that are not U+0000, which is all the intake keeps of it
// (cievidence.CutOutput after it drops U+0000).
type OutputText string

// The CI copy shapes: each holds exactly the fields Dispatch's copy intake (package cievents)
// reads of its kind's webhook body, and is what the intake decodes. The listener stores a copy that
// no session follows as its shape's projection (ProjectCICopy) where the stream has room for it, and
// GitHub's whole body where it has not; so a projection holds no field the intake does not read,
// and leaves out no field it reads. Action is the copy subject's token, which
// the intake reads again when it replays a parked copy.

// CheckRunEvent is a check_run delivery's copy.
type CheckRunEvent struct {
	Action     Member[string]       `json:"action"`
	Repository Member[CIRepository] `json:"repository"`
	CheckRun   Member[CheckRun]     `json:"check_run"`
}

// CheckRun is a check run as a delivery or GitHub's read of the run holds it.
type CheckRun struct {
	ID          Member[int64]          `json:"id"`
	HeadSHA     Member[string]         `json:"head_sha"`
	Name        Member[string]         `json:"name"`
	Status      Member[string]         `json:"status"`
	Conclusion  Member[string]         `json:"conclusion"`
	StartedAt   Member[time.Time]      `json:"started_at"`
	CompletedAt Member[time.Time]      `json:"completed_at"`
	HTMLURL     Member[string]         `json:"html_url"`
	App         Member[CIApp]          `json:"app"`
	CheckSuite  Member[CheckRunSuite]  `json:"check_suite"`
	Output      Member[CheckRunOutput] `json:"output"`
}

// CheckRunSuite is the check suite a check run names.
type CheckRunSuite struct {
	ID        Member[int64]     `json:"id"`
	CreatedAt Member[time.Time] `json:"created_at"`
}

// CheckRunOutput is a check run's output.
type CheckRunOutput struct {
	Title   Member[OutputText] `json:"title"`
	Summary Member[OutputText] `json:"summary"`
}

// CheckSuiteEvent is a check_suite delivery's copy.
type CheckSuiteEvent struct {
	Action     Member[string]       `json:"action"`
	Repository Member[CIRepository] `json:"repository"`
	CheckSuite Member[CheckSuite]   `json:"check_suite"`
}

// CheckSuite is a check suite as a delivery or GitHub's read of the suite holds it. Its pull
// requests are read only for whether there is one.
type CheckSuite struct {
	ID                   Member[int64]      `json:"id"`
	HeadSHA              Member[string]     `json:"head_sha"`
	CreatedAt            Member[time.Time]  `json:"created_at"`
	UpdatedAt            Member[time.Time]  `json:"updated_at"`
	Status               Member[string]     `json:"status"`
	Conclusion           Member[string]     `json:"conclusion"`
	HeadBranch           Member[string]     `json:"head_branch"`
	LatestCheckRunsCount Member[int64]      `json:"latest_check_runs_count"`
	App                  Member[CIApp]      `json:"app"`
	PullRequests         Member[[]struct{}] `json:"pull_requests"`
}

// WorkflowJobEvent is a workflow_job delivery's copy.
type WorkflowJobEvent struct {
	Action      Member[string]          `json:"action"`
	Repository  Member[NamedRepository] `json:"repository"`
	WorkflowJob Member[WorkflowJob]     `json:"workflow_job"`
}

// WorkflowJob is an Actions job as a delivery or GitHub's read of the job holds it.
type WorkflowJob struct {
	ID          Member[int64]     `json:"id"`
	RunID       Member[int64]     `json:"run_id"`
	RunAttempt  Member[int64]     `json:"run_attempt"`
	HeadSHA     Member[string]    `json:"head_sha"`
	Status      Member[string]    `json:"status"`
	Conclusion  Member[string]    `json:"conclusion"`
	StartedAt   Member[time.Time] `json:"started_at"`
	CompletedAt Member[time.Time] `json:"completed_at"`
}

// WorkflowRunEvent is a workflow_run delivery's copy.
type WorkflowRunEvent struct {
	Action      Member[string]        `json:"action"`
	Repository  Member[RunRepository] `json:"repository"`
	WorkflowRun Member[WorkflowRun]   `json:"workflow_run"`
}

// WorkflowRun is an Actions run attempt as a delivery or GitHub's read of the run holds it.
type WorkflowRun struct {
	ID           Member[int64]     `json:"id"`
	RunAttempt   Member[int64]     `json:"run_attempt"`
	HeadSHA      Member[string]    `json:"head_sha"`
	CheckSuiteID Member[int64]     `json:"check_suite_id"`
	Path         Member[string]    `json:"path"`
	Event        Member[string]    `json:"event"`
	Status       Member[string]    `json:"status"`
	Conclusion   Member[string]    `json:"conclusion"`
	HeadBranch   Member[string]    `json:"head_branch"`
	RunStartedAt Member[time.Time] `json:"run_started_at"`
	UpdatedAt    Member[time.Time] `json:"updated_at"`
}

// StatusEvent is a status delivery's copy: GitHub sends a commit status's own fields at the top of
// its body, and its state stands in a status's copy subject for an action. Its id is kept as sent,
// as the repository's is: the intake reads a status's ids as contracts.GithubStatusEventObservation
// reads a body's, of a JSON value of any type.
type StatusEvent struct {
	ID          Member[json.RawMessage]  `json:"id"`
	SHA         Member[string]           `json:"sha"`
	Context     Member[string]           `json:"context"`
	State       Member[string]           `json:"state"`
	CreatedAt   Member[string]           `json:"created_at"`
	TargetURL   Member[string]           `json:"target_url"`
	Description Member[string]           `json:"description"`
	Repository  Member[StatusRepository] `json:"repository"`
}

// RoutedEvent is the copy of a merge_group delivery and of a pull_request enqueued or dequeued
// one, which the intake does not apply: the action and the repository the copy subject and the
// session relay are named by. A session that follows such a delivery reads its whole body instead.
type RoutedEvent struct {
	Action     Member[string]          `json:"action"`
	Repository Member[NamedRepository] `json:"repository"`
}

// The repository shapes each keep the repository's owner login and name beside its full name: the
// session relay names a copy's repository from them where the body names no full name.

// CIRepository is the repository of a check run's or a check suite's delivery, and of GitHub's
// read of a check suite.
type CIRepository struct {
	ID       Member[int64]  `json:"id"`
	FullName Member[string] `json:"full_name"`
	Name     Member[string] `json:"name"`
	Owner    Member[Login]  `json:"owner"`
}

// NamedRepository is the repository of a delivery read only for its name.
type NamedRepository struct {
	FullName Member[string] `json:"full_name"`
	Name     Member[string] `json:"name"`
	Owner    Member[Login]  `json:"owner"`
}

// RunRepository is the repository of a workflow run's delivery, and of GitHub's read of the run:
// the run's head branch is compared with its default branch.
type RunRepository struct {
	FullName      Member[string] `json:"full_name"`
	DefaultBranch Member[string] `json:"default_branch"`
	Name          Member[string] `json:"name"`
	Owner         Member[Login]  `json:"owner"`
}

// StatusRepository is the repository of a status delivery: the intake, too, reads its owner and
// name where its full name names none.
type StatusRepository struct {
	ID       Member[json.RawMessage] `json:"id"`
	FullName Member[string]          `json:"full_name"`
	Name     Member[string]          `json:"name"`
	Owner    Member[Login]           `json:"owner"`
}

// Login is a GitHub account named by its login.
type Login struct {
	Login Member[string] `json:"login"`
}

// CIApp is the GitHub App of a check run or a check suite.
type CIApp struct {
	ID   Member[int64]  `json:"id"`
	Slug Member[string] `json:"slug"`
}

// ErrNoCICopyShape names an event of which GitHub's lane carries no CI copy.
var ErrNoCICopyShape = errors.New("no CI copy shape for the event")

// ProjectCICopy is the copy the listener stores of a CI delivery of event that no session
// follows, where the stream has room for it: the fields of raw, a validated webhook body, that event's shape holds, each value as
// GitHub sent it, but a check run output's text cut as OutputText says. A member counts only under
// the name its shape writes, in that letter case, as the copy subject's router reads it: a body
// that names "state" twice in two cases would otherwise store both under one name, and a reader
// of the last would read the other.
func ProjectCICopy(event string, raw []byte) (string, error) {
	shape, ok := ciCopyProjections[event]
	if !ok {
		return "", ErrNoCICopyShape
	}
	return shape.project(raw)
}

var ciCopyProjections = map[string]projection{
	"check_run":    projectionOf(reflect.TypeFor[CheckRunEvent]()).matchingExactly(),
	"check_suite":  projectionOf(reflect.TypeFor[CheckSuiteEvent]()).matchingExactly(),
	"workflow_job": projectionOf(reflect.TypeFor[WorkflowJobEvent]()).matchingExactly(),
	"workflow_run": projectionOf(reflect.TypeFor[WorkflowRunEvent]()).matchingExactly(),
	"status":       projectionOf(reflect.TypeFor[StatusEvent]()).matchingExactly(),
	"merge_group":  projectionOf(reflect.TypeFor[RoutedEvent]()).matchingExactly(),
	"pull_request": projectionOf(reflect.TypeFor[RoutedEvent]()).matchingExactly(),
}
