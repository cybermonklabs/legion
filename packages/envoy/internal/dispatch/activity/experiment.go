package activity

import (
	"context"
	"time"
)

// ExperimentLabelPrefix starts every experiment label: the label experiment:<id> marks an issue of
// the experiment id.
const ExperimentLabelPrefix = "experiment:"

// IncludeNumbers is the value of include that adds each experiment row's numbers.
const IncludeNumbers = "numbers"

// IncludeSessions is the value of include that asks for each experiment's sessions, which no
// reader serves.
const IncludeSessions = "sessions"

// LabelNotFound is the refusal of a label that no issue of the project that the viewer reads
// carries. The route answers 404 NOT_FOUND naming the label.
type LabelNotFound struct{ Label string }

func (e *LabelNotFound) Error() string {
	return "no issue of the project that the viewer reads carries the label " + e.Label
}

// ExperimentPage is the part of a Page that by=experiment adds: Cut, the clock every figure of the
// answer is read through, and Comparison, the comparison of two selections that the request names,
// or null when it names none.
type ExperimentPage struct {
	Cut        time.Time   `json:"cut"`
	Comparison *Comparison `json:"comparison"`
}

// ExperimentRow is the part of an IssueRow that by=experiment adds: the experiment's ID, its label,
// the number of issues of the project that carry the label, and, with include=numbers, its numbers
// in the window.
type ExperimentRow struct {
	ID      string             `json:"id"`
	Label   string             `json:"label"`
	Issues  int                `json:"issues"`
	Numbers *ExperimentNumbers `json:"numbers,omitempty"`
}

// ExperimentNumbers are what an experiment delivered in the window, what it cost, and how its agent
// time splits. A figure that is not known is null beside the Unknown that says why, never 0.
// DataTo is the time through which the store's span rows hold every span that arrived; a figure
// of the store counts nothing later, and ReadShort says so when that time is before the window's
// end or unknown. Parts are the framework's groups of the span states, and the
// three waits no record gives are always null. Roles come first by work, then by role; Tools by
// time, then by class; Hours hold each UTC hour of the window with agent time or a model call;
// Grades hold each reading of the experiment's own record in the window, oldest first, empty and
// beside GradesUnknown when the record is not known. Coverage names the sessions the store's
// figures count: listed_sessions, the sessions the store lists as public.
type ExperimentNumbers struct {
	Coverage         string           `json:"coverage" enum:"listed_sessions"`
	Sessions         *SessionCounts   `json:"sessions"`
	SessionsUnknown  *Unknown         `json:"sessions_unknown"`
	FirstSeen        *time.Time       `json:"first_seen"`
	LastSeen         *time.Time       `json:"last_seen"`
	DataTo           *time.Time       `json:"data_to"`
	DataToUnknown    *Unknown         `json:"data_to_unknown"`
	ReadShort        *Unknown         `json:"read_short"`
	Delivered        Delivered        `json:"delivered"`
	Cost             Cost             `json:"cost"`
	OpenMs           *int64           `json:"open_ms"`
	OpenMsUnknown    *Unknown         `json:"open_ms_unknown"`
	States           map[string]int64 `json:"states"`
	Parts            Parts            `json:"parts"`
	PartsUnknown     []PartUnknown    `json:"parts_unknown" nullable:"false"`
	Roles            []RoleNumbers    `json:"roles" nullable:"false"`
	Tools            []ToolNumbers    `json:"tools" nullable:"false"`
	ToolsUnknown     *Unknown         `json:"tools_unknown"`
	ToolsWorkUnknown *Unknown         `json:"tools_work_unknown"`
	Hours            []HourNumbers    `json:"hours" nullable:"false"`
	Grades           []GradeNumbers   `json:"grades" nullable:"false"`
	GradesUnknown    *Unknown         `json:"grades_unknown"`
}

// SessionCounts counts the sessions with agent time or a model call in the window: Named the root
// sessions and Subagents the sessions another session started. While the store does not place
// every session in the window as a root session or the subagent of another, both are null beside
// SubagentsUnknown.
type SessionCounts struct {
	Total            int      `json:"total"`
	Named            *int     `json:"named"`
	Subagents        *int     `json:"subagents"`
	SubagentsUnknown *Unknown `json:"subagents_unknown"`
}

// Delivered is what the experiment delivered: the pull requests of the experiment that merged in
// the window, the last of those merges, and the grader's counts. The merges come only from the
// store's merge facts, which no reader reads yet, so they are null beside the reason not_read.
// Points and Functions are the change of each count over the window, from its reading at From to
// its reading at To, beside the count at To, the total of the release and a note that says what
// the change does not check; RecordReadAt is when the grade source read the record.
type Delivered struct {
	MergedPulls         *int       `json:"merged_pulls"`
	MergedPullsUnknown  *Unknown   `json:"merged_pulls_unknown"`
	LastMergedAt        *time.Time `json:"last_merged_at"`
	Points              *int       `json:"points"`
	PointsUnknown       *Unknown   `json:"points_unknown"`
	PointsNote          *string    `json:"points_note"`
	PointsEnd           *int       `json:"points_end"`
	PointsTotal         *int       `json:"points_total"`
	PointsFrom          *time.Time `json:"points_from"`
	PointsTo            *time.Time `json:"points_to"`
	Functions           *int       `json:"functions"`
	FunctionsUnknown    *Unknown   `json:"functions_unknown"`
	FunctionsNote       *string    `json:"functions_note"`
	FunctionsEnd        *int       `json:"functions_end"`
	FunctionsLinked     *int       `json:"functions_linked"`
	FunctionsUnmeasured *int       `json:"functions_unmeasured"`
	FunctionsTotal      *int       `json:"functions_total"`
	FunctionsFrom       *time.Time `json:"functions_from"`
	FunctionsTo         *time.Time `json:"functions_to"`
	RecordReadAt        *time.Time `json:"record_read_at"`
}

// ExperimentGrade is one reading of an experiment's own record: one push, at its time. Scored is
// true when the reading holds the grade's score, Score; Points and PointsTotal are the point
// theorems CI's grade proved and the release's boot points. NotGraded is the recorder's mark that
// CI did not grade the push, and NotGradedWhy the run's tag that says why. Judged is true when the
// reading holds the grader's function verdicts: Proved, Linked and Unmeasured functions, of
// FunctionsTotal. Each count is nil when the reading holds none.
type ExperimentGrade struct {
	At             time.Time
	Scored         bool
	Score          float64
	Points         *int
	PointsTotal    *int
	NotGraded      bool
	NotGradedWhy   string
	Judged         bool
	Proved         *int
	Linked         *int
	Unmeasured     *int
	FunctionsTotal *int
}

// ExperimentRecord is an experiment's own record as the grade source read it at ReadAt, its
// readings oldest first.
type ExperimentRecord struct {
	ReadAt   time.Time
	Readings []ExperimentGrade
}

// GradeStore gives an experiment's own record from the grade source of the deployment.
type GradeStore interface {
	ExperimentGrades(ctx context.Context, experiment string) (ExperimentRecord, error)
}

// GradeNumbers is one reading of the experiment's own record in the window, each value as
// recorded and null when the reading holds none: the point theorems CI's grade proved of the
// release's boot points, and the functions the grader judges proved or linked, with the linked,
// the unmeasured and the release's functions. Functions is null when the reading holds no
// function verdicts, or counts 0 while some functions are unmeasured.
type GradeNumbers struct {
	At                  time.Time `json:"at"`
	Points              *int      `json:"points"`
	PointsTotal         *int      `json:"points_total"`
	Functions           *int      `json:"functions"`
	FunctionsLinked     *int      `json:"functions_linked"`
	FunctionsUnmeasured *int      `json:"functions_unmeasured"`
	FunctionsTotal      *int      `json:"functions_total"`
}

// Cost is what the model calls that started in the window cost: USD sums their prices, and
// Unpriced counts the calls with no price; with any such call USD is null beside the reason.
type Cost struct {
	USD          *float64 `json:"usd"`
	USDUnknown   *Unknown `json:"usd_unknown"`
	ModelCalls   *int     `json:"model_calls"`
	Unpriced     *int     `json:"unpriced"`
	CallsUnknown *Unknown `json:"calls_unknown"`
}

// Parts is agent time in milliseconds by the framework's group of the span states.
type Parts struct {
	Work              *int64 `json:"work"`
	Waiting           *int64 `json:"waiting"`
	Stalled           *int64 `json:"stalled"`
	Interrupted       *int64 `json:"interrupted"`
	OutsideClassifier *int64 `json:"outside_classifier"`
	Unknown           *int64 `json:"unknown"`
	CIWait            *int64 `json:"ci_wait"`
	MergeQueueWait    *int64 `json:"merge_queue_wait"`
	PersonWait        *int64 `json:"person_wait"`
}

// PartUnknown says why one part is null.
type PartUnknown struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// RoleNumbers are the numbers of the sessions of one role: the issue worker's role, else the agent
// name; empty when the store names neither.
type RoleNumbers struct {
	Role             string           `json:"role"`
	Sessions         int              `json:"sessions"`
	Named            *int             `json:"named"`
	Subagents        *int             `json:"subagents"`
	SubagentsUnknown *Unknown         `json:"subagents_unknown"`
	OpenMs           int64            `json:"open_ms"`
	States           map[string]int64 `json:"states"`
	Parts            Parts            `json:"parts"`
	USD              *float64         `json:"usd"`
	USDUnknown       *Unknown         `json:"usd_unknown"`
	ModelCalls       int              `json:"model_calls"`
	Unpriced         int              `json:"unpriced"`
}

// ToolNumbers is the time inside the tool calls of one class in the window and the calls of it that
// started in the window. WorkMs is always null: the session hours give no tool work by class.
type ToolNumbers struct {
	Class  string `json:"class"`
	Ms     int64  `json:"ms"`
	Starts int    `json:"starts"`
	WorkMs *int64 `json:"work_ms"`
}

// HourNumbers are the numbers of one UTC hour of the window, clipped to the window.
type HourNumbers struct {
	Hour          time.Time        `json:"hour"`
	OpenMs        *int64           `json:"open_ms"`
	States        map[string]int64 `json:"states"`
	USD           *float64         `json:"usd"`
	USDUnknown    *Unknown         `json:"usd_unknown"`
	ModelCalls    *int             `json:"model_calls"`
	Unpriced      *int             `json:"unpriced"`
	Merges        *int             `json:"merges"`
	MergesUnknown *Unknown         `json:"merges_unknown"`
	Sessions      *int             `json:"sessions"`
}

// Comparison compares two selections as the framework's comparison says: Form is two_selections
// (two experiments over one window, the first the baseline) or before_after (one experiment
// before and after ChangeAt, the middle of the window). Each measure's verdict is real only above
// a calibrated threshold, and no calibration record gives one today.
type Comparison struct {
	Form       string           `json:"form" enum:"two_selections,before_after"`
	ChangeAt   *time.Time       `json:"change_at"`
	Method     ComparisonMethod `json:"method"`
	Selections []Selection      `json:"selections" nullable:"false"`
	Measures   []Measure        `json:"measures" nullable:"false"`
}

// ComparisonMethod is the method of a Comparison: the periods each selection is cut into, the
// smallest agent time open in hours a measure needs, and the rule of a real difference.
type ComparisonMethod struct {
	Periods           int            `json:"periods"`
	SmallestOpenHours map[string]int `json:"smallest_open_hours" nullable:"false"`
	Rule              string         `json:"rule"`
}

// Selection is one side of a Comparison: the experiment, its figures over its window, and the
// same figures in each of its periods.
type Selection struct {
	Experiment string `json:"experiment"`
	SelectionFigures
	Periods []SelectionFigures `json:"periods" nullable:"false"`
}

// SelectionFigures are the figures a comparison reads of a window. A figure with a reason is null
// or read short, and the reason says why.
type SelectionFigures struct {
	From             time.Time     `json:"from"`
	To               time.Time     `json:"to"`
	Points           *int          `json:"points"`
	PointsReason     *string       `json:"points_reason"`
	Functions        *int          `json:"functions"`
	FunctionsReason  *string       `json:"functions_reason"`
	Merges           *int          `json:"merges"`
	MergesReason     *string       `json:"merges_reason"`
	WorkMs           *int64        `json:"work_ms"`
	WorkMsReason     *string       `json:"work_ms_reason"`
	USD              *float64      `json:"usd"`
	USDReason        *string       `json:"usd_reason"`
	OpenMs           *int64        `json:"open_ms"`
	OpenMsReason     *string       `json:"open_ms_reason"`
	Parts            Parts         `json:"parts"`
	PartsUnknown     []PartUnknown `json:"parts_unknown" nullable:"false"`
	Tools            []ToolNumbers `json:"tools" nullable:"false"`
	ToolsWorkUnknown *Unknown      `json:"tools_work_unknown"`
	Roles            []RoleWork    `json:"roles" nullable:"false"`
}

// RoleWork is the agent work of one role in a selection, in milliseconds.
type RoleWork struct {
	Role   string `json:"role"`
	WorkMs int64  `json:"work_ms"`
}

// Measure is one measure of a Comparison: its value in the baseline and the compared selection,
// their difference, the spread of its values over the periods, and the verdict with its reason.
type Measure struct {
	Measure        string   `json:"measure"`
	Baseline       *float64 `json:"baseline"`
	BaselineReason *string  `json:"baseline_reason"`
	Compared       *float64 `json:"compared"`
	ComparedReason *string  `json:"compared_reason"`
	Difference     *float64 `json:"difference"`
	Spread         *float64 `json:"spread"`
	SpreadReason   *string  `json:"spread_reason"`
	Verdict        string   `json:"verdict" enum:"real,too_small_to_tell,not_verifiable"`
	Reason         string   `json:"reason"`
}

// ExperimentStore reads the store's hour rows of the span sessions of one experiment: the sessions
// the store ties to the experiment ID, and the sessions tied to the issues named, each an issue of
// scope's project that carries the experiment's label, each session once. It answers each hour row
// of those sessions whose hour starts in [the hour that holds window.From, window.To), and the
// times the store's span rows cover. IsReadLimit reports an error of a read the store refused for
// one of its read limits (rows, bytes, memory or time), which a read of a shorter window may pass.
type ExperimentStore interface {
	ExperimentHours(ctx context.Context, scope Scope, experiment string, issues []string, window Window) (ExperimentHours, error)
	IsReadLimit(err error) bool
}

// ExperimentHours is what an ExperimentStore answers: DataFrom, from when the store's span rows are
// complete, DataTo, through when they hold every span that arrived, each nil when the store gives
// none, ExperimentVisible when every issue of the experiment's runs stands in a public project the
// viewer sees, and the hour rows.
type ExperimentHours struct {
	DataFrom          *time.Time
	DataTo            *time.Time
	ExperimentVisible bool
	Rows              []ExperimentHour
}

// ExperimentHour is one hour row of a session: its host and ID, the role of its issue worker, the
// agent name of a subagent (empty for a root session), the session that started it (empty for a
// root session, and when the store does not know it), the root session of its tree (the session
// itself for a root session, empty when the store does not know it), the hour's start, and the
// pieces of the hour: each run of one state, each piece of a tool call, and each model call that
// started in the hour.
type ExperimentHour struct {
	Host          string
	SessionID     string
	WorkerRole    string
	AgentName     string
	ParentSession string
	RootSession   string
	Hour          time.Time
	Runs          []ExperimentRun
	Actions       []ExperimentAction
	Calls         []ExperimentCall
}

// ExperimentRun is the piece of one run of a state inside an hour: [Start, End).
type ExperimentRun struct {
	State string
	Start time.Time
	End   time.Time
}

// ExperimentAction is the piece of one tool call of a class inside an hour: [Start, End), and
// Begins when the call starts in this piece.
type ExperimentAction struct {
	Class  string
	Start  time.Time
	End    time.Time
	Begins bool
}

// ExperimentCall is one model call: when it started, its cost in US dollars when it is priced, and
// Unpriced when it has no price.
type ExperimentCall struct {
	At       time.Time
	USD      float64
	Unpriced bool
}
