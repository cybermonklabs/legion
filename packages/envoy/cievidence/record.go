package cievidence

import (
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"
)

// Head is one head of a pull request: its repository's owner and name, and the head commit's SHA.
// The record of a head, its revisions and its read request are each keyed by it.
type Head struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
	SHA   string `json:"sha"`
}

func (h Head) String() string { return h.Owner + "/" + h.Repo + "@" + h.SHA }

// problem names what keeps h from being a head GitHub can name, "" for none. Each part is one
// or more ASCII letters, digits, '-', '_' and '.', the characters of GitHub's owners, repository
// names and SHAs, on which Segment is lossless.
func (h Head) problem() string {
	for _, part := range []struct{ name, value string }{{"owner", h.Owner}, {"repository", h.Repo}, {"head SHA", h.SHA}} {
		if part.value == "" {
			return "its head names no " + part.name
		}
		for _, r := range part.value {
			if (r < 'a' || 'z' < r) && (r < 'A' || 'Z' < r) && (r < '0' || '9' < r) && r != '-' && r != '_' && r != '.' {
				return fmt.Sprintf("its head's %s %q holds %q, which no GitHub name holds", part.name, part.value, r)
			}
		}
	}
	return ""
}

// Record is the CI evidence of one head: each check run GitHub holds for it, keyed within the
// record by its check-run id (with its App id), and each commit status context's newest status.
type Record struct {
	Head      Head       `json:"head"`
	CheckRuns []CheckRun `json:"check_runs"`
	Statuses  []Status   `json:"statuses"`
}

// RunStatus is the status GitHub gives a check run.
type RunStatus string

const (
	RunQueued     RunStatus = "queued"
	RunInProgress RunStatus = "in_progress"
	RunCompleted  RunStatus = "completed"
	RunWaiting    RunStatus = "waiting"
	RunRequested  RunStatus = "requested"
	RunPending    RunStatus = "pending"
)

// rank orders a check run's statuses by its source (CompareRun): every status before the run
// starts, then in progress, then completed. A status GitHub does not document ranks as one before
// the start.
func (s RunStatus) rank() int {
	switch s {
	case RunInProgress:
		return 1
	case RunCompleted:
		return 2
	default:
		return 0
	}
}

func (s RunStatus) known() bool {
	switch s {
	case RunQueued, RunInProgress, RunCompleted, RunWaiting, RunRequested, RunPending:
		return true
	}
	return false
}

// CheckRun is one check run of a head, as the record holds it: GitHub's fields of the run and the
// record's own facts of it (Unresolved, Held, Read, Seq).
type CheckRun struct {
	ID    int64 `json:"id"`
	AppID int64 `json:"app_id"`
	// AppSlug is the slug of the GitHub App that created the run.
	AppSlug    string     `json:"app_slug"`
	Name       string     `json:"name"`
	Status     RunStatus  `json:"status"`
	Conclusion Conclusion `json:"conclusion,omitempty"`
	// StartedAt and CompletedAt are GitHub's times of the run; CompletedAt is zero until it
	// completes.
	StartedAt   time.Time `json:"started_at,omitzero"`
	CompletedAt time.Time `json:"completed_at,omitzero"`
	// URL is the run's page on GitHub (its html_url).
	URL          string `json:"url"`
	CheckSuiteID int64  `json:"check_suite_id"`
	// WorkflowEvent is the event of the workflow run of the run's suite, "" for a suite that has
	// none.
	WorkflowEvent string `json:"workflow_event,omitempty"`
	// Output is the run's output title and summary, cut together to OutputRunes (CutOutput).
	Output Output `json:"output"`
	// Unresolved says that two completed observations of the run differ and no read answer has
	// settled them (CompareRun): an unresolved run never passes.
	Unresolved bool `json:"unresolved,omitempty"`
	// Held says the record knows the run by its id, name, status, conclusion, URL and the times
	// and App id it holds, but not by its other fields: a run the build before this contract wrote
	// with no App slug, output, suite or workflow event. A zero field of a held run is unknown, not
	// GitHub's empty value, and a held time matches any (CompareRun). A read answer gives it every
	// field; until then no revision carries it, and its head's record is not complete.
	Held bool `json:"held,omitempty"`
	// Read is the read answer the record took this state of the run from, nil for an observation
	// a webhook or a writer's own read gave.
	Read *ReadPoint `json:"read,omitempty"`
	// Seq is the record sequence of the version that took this state of the run, 0 for a run the
	// record has not taken yet. A read answer settles each completed state taken at or before its
	// boundary (CompareRun).
	Seq uint64 `json:"seq,omitempty"`
	// Epoch is the epoch Seq counts in, where a store numbers its versions by a stream's
	// sequence: the stream's created time in microseconds since the Unix epoch, which a stream
	// created again moves on as it numbers its messages from 1 again. A position is the pair,
	// epoch first (CompareRun); 0 where the store numbers versions in one epoch alone.
	Epoch int64 `json:"epoch,omitempty"`
}

// problem names what keeps run from being a check run a revision carries, "" for none.
func (run CheckRun) problem() string {
	switch {
	case run.ID <= 0:
		return fmt.Sprintf("a check run has the id %d", run.ID)
	case run.Held:
		return fmt.Sprintf("check run %d is held: the record lacks its fields", run.ID)
	case run.AppID <= 0:
		return fmt.Sprintf("check run %d has the App id %d", run.ID, run.AppID)
	case run.AppSlug == "":
		return fmt.Sprintf("check run %d names no App slug", run.ID)
	case run.Name == "":
		return fmt.Sprintf("check run %d has no name", run.ID)
	case !run.Status.known():
		return fmt.Sprintf("check run %d has the status %q, which GitHub does not give", run.ID, run.Status)
	case run.URL == "":
		return fmt.Sprintf("check run %d has no URL", run.ID)
	case run.CheckSuiteID <= 0:
		return fmt.Sprintf("check run %d has the check-suite id %d", run.ID, run.CheckSuiteID)
	case run.Output.runes() > OutputRunes:
		return fmt.Sprintf("check run %d's output title and summary hold %d characters, above %d", run.ID, run.Output.runes(), OutputRunes)
	case run.Read != nil && run.Read.ReadAt.IsZero():
		return fmt.Sprintf("check run %d is a read answer's with no read time", run.ID)
	}
	return ""
}

// OutputRunes is how many characters of a check run's output title and summary, taken together,
// the record keeps. The results read's observed text takes its bound from it
// (ciObservedOutputRunes), so a revision holds what the results read shows.
const OutputRunes = 2000

// Output is a check run's output title and summary.
type Output struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

func (o Output) runes() int {
	return utf8.RuneCountInString(o.Title) + utf8.RuneCountInString(o.Summary)
}

// CutOutput is a run's output title and summary cut to OutputRunes characters together, never
// bytes: the title's first characters, then the summary's, up to the bound. A byte that is no
// UTF-8 counts as one character and is written U+FFFD, as its JSON text carries it.
func CutOutput(title, summary string) Output {
	title, left := headRunes(title, OutputRunes)
	summary, _ = headRunes(summary, left)
	return Output{Title: title, Summary: summary}
}

// headRunes is value cut to its first limit characters, and how many of limit it left unused.
func headRunes(value string, limit int) (string, int) {
	count := 0
	for i := range value {
		if count == limit {
			value = value[:i]
			break
		}
		count++
	}
	if !utf8.ValidString(value) {
		value = string([]rune(value))
	}
	return value, limit - count
}

// StatusState is the state of a commit status.
type StatusState string

const (
	StateError   StatusState = "error"
	StateFailure StatusState = "failure"
	StatePending StatusState = "pending"
	StateSuccess StatusState = "success"
)

func (s StatusState) known() bool {
	switch s {
	case StateError, StateFailure, StatePending, StateSuccess:
		return true
	}
	return false
}

// Status is one commit status of a head, keyed within the record by its context: the newest
// status of that context in any state, pending included (CompareStatus).
type Status struct {
	// ID is GitHub's id of the status.
	ID           int64       `json:"id"`
	Context      string      `json:"context"`
	State        StatusState `json:"state"`
	CreatedAt    time.Time   `json:"created_at"`
	TargetURL    string      `json:"target_url"`
	Description  string      `json:"description"`
	// Released revisions require a creator. Event-fed statuses do not carry one.
	CreatorLogin string `json:"creator_login,omitempty"`
	CreatorID    int64  `json:"creator_id,omitempty"`
}

// problem names what keeps status from being a commit status a revision carries, "" for none.
func (status Status) problem() string {
	switch {
	case status.Context == "":
		return "a commit status has no context"
	case status.ID <= 0:
		return fmt.Sprintf("the status of context %q has the id %d", status.Context, status.ID)
	case !status.State.known():
		return fmt.Sprintf("the status of context %q has the state %q, which GitHub does not give", status.Context, status.State)
	case status.CreatedAt.IsZero():
		return fmt.Sprintf("the status of context %q has no created_at", status.Context)
	case status.CreatorLogin == "" || status.CreatorID <= 0:
		return fmt.Sprintf("the status of context %q names no creator", status.Context)
	}
	return ""
}

// problem names what keeps r from being a record a revision carries, "" for none: its head, each
// check run and each status, each run id and each context once.
func (r Record) problem() string {
	if reason := r.Head.problem(); reason != "" {
		return reason
	}
	ids := make(map[int64]bool, len(r.CheckRuns))
	for _, run := range r.CheckRuns {
		if reason := run.problem(); reason != "" {
			return reason
		}
		if ids[run.ID] {
			return fmt.Sprintf("check run %d is in the record twice", run.ID)
		}
		ids[run.ID] = true
	}
	contexts := make(map[string]bool, len(r.Statuses))
	for _, status := range r.Statuses {
		if reason := status.problem(); reason != "" {
			return reason
		}
		if contexts[status.Context] {
			return fmt.Sprintf("the context %q is in the record twice", status.Context)
		}
		contexts[status.Context] = true
	}
	return ""
}

// ReadPoint is where a read answer stands: its snapshot boundary, the record sequence of the
// head's record that the reader read before its read of GitHub began (0 where the store held no
// record of the head), with the epoch that sequence counts in (CheckRun.Epoch), and the time of
// that read.
type ReadPoint struct {
	Boundary      uint64    `json:"boundary"`
	BoundaryEpoch int64     `json:"boundary_epoch,omitempty"`
	ReadAt        time.Time `json:"read_at"`
}

// ReadAnswer is GitHub's state of a head at the time of a read: each check run and status, in
// whatever state it was, queued, in progress or completed, and where the read stands (Read).
type ReadAnswer struct {
	Head      Head       `json:"head"`
	Read      ReadPoint  `json:"read"`
	CheckRuns []CheckRun `json:"check_runs"`
	Statuses  []Status   `json:"statuses"`
}

// Runs is each check run of the answer as the record takes it: carrying the answer's read point,
// which orders it against what the record holds (CompareRun). Each run has a read point of its
// own, and the answer is left as it is.
func (a ReadAnswer) Runs() []CheckRun {
	runs := make([]CheckRun, len(a.CheckRuns))
	points := make([]ReadPoint, len(a.CheckRuns))
	for i, run := range a.CheckRuns {
		points[i] = a.Read
		run.Read = &points[i]
		runs[i] = run
	}
	return runs
}

// ReadRequest asks for a whole read of a head from GitHub, at the key AskKey of BucketName: why it
// is asked and when.
type ReadRequest struct {
	Head    Head      `json:"head"`
	Reason  string    `json:"reason"`
	AskedAt time.Time `json:"asked_at"`
}

// EncodeReadRequest is request's value at its key, or why it is no read request: a head GitHub
// cannot name, no reason or no time.
func EncodeReadRequest(request ReadRequest) ([]byte, error) {
	switch reason := request.Head.problem(); {
	case reason != "":
		return nil, fmt.Errorf("cievidence: a read request: %s", reason)
	case request.Reason == "":
		return nil, fmt.Errorf("cievidence: the read request of %s names no reason", request.Head)
	case request.AskedAt.IsZero():
		return nil, fmt.Errorf("cievidence: the read request of %s has no time", request.Head)
	}
	return json.Marshal(request)
}
