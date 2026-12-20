package cievidence

import (
	"time"
	"unicode/utf8"
)

// Head is one head of a pull request: its repository's owner and name, and the head commit's SHA.
// The record of a head is keyed by it.
type Head struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
	SHA   string `json:"sha"`
}

func (h Head) String() string { return h.Owner + "/" + h.Repo + "@" + h.SHA }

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
	// field; until then its head's record is not complete.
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

// OutputRunes is how many characters of a check run's output title and summary, taken together,
// the record keeps. The results read's observed text takes its bound from it
// (ciObservedOutputRunes), so the record holds what the results read shows.
const OutputRunes = 2000

// Output is a check run's output title and summary.
type Output struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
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
	CreatorLogin string      `json:"creator_login"`
	CreatorID    int64       `json:"creator_id"`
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
