package agentwire

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

// RunNewIssue is the kind of a run that files the words of the bar as a new issue.
const RunNewIssue = "new_issue"

const Version = "agent/v1"

const SecretSize = 32

const (
	CallHello  = "hello"
	CallClaim  = "claim"
	CallRenew  = "renew"
	CallStep   = "step"
	CallFrames = "frames"
	CallCall   = "call"
	CallEnd    = "end"
)

// ToolDispatch is the one tool of a command-bar run: each read and each write of the run is a
// call of it, {method, path, query, body}, and a saved step and a plan row name it alike.
const ToolDispatch = "dispatch"

const (
	KindRoute = "route"
	// KindReadType describes an installed kind of record, not its records. CallRequest.Arguments
	// names one type as {"type":"…"}; a type the server does not hold answers the names it holds.
	KindReadType = "read_type"
	// KindGitHub is one GET of the GitHub API: CallRequest.Path is the whole API path, under
	// /repos/{owner}/{repo} of a repository a project names, and CallRequest.Query its query.
	KindGitHub = "github"
	KindWeb    = "web"
	// KindWebSearch searches the web for CallRequest.Query, through the provider the server is
	// configured with; a server configured with none says it has no web search.
	KindWebSearch = "web_search"
	KindPlan      = "plan"
	KindReview    = "review"
	KindBlock     = "block"
	// KindLine records CallRequest.Line, ask or do, as the line that a run with no line, or with the
	// line ask, settled on.
	KindLine     = "line"
	KindDecision = "decision"
	// KindGrant asks the server whether the person's grant still holds. A grant call with Prose set
	// also starts one prose call: the server charges it to the run's model calls and answers the
	// bound of the run's level in Bound.
	KindGrant = "grant"
)

const (
	LineAsk  = "ask"
	LineDo   = "do"
	LineFile = "file"
)

var Lines = []string{LineAsk, LineDo, LineFile}

type LineAnswer struct {
	Line string `json:"line"`
}

// PlanProposal is a plan the agent asks the server to keep. Filed says that it is the one new
// issue of the File line, planned after the agent's own reading of the words did not find a
// change that needs a plan. The server approves such a plan at once only in a run of the kind
// RunNewIssue, and only when it is the run's first plan and exactly one plain create; every other
// plan waits.
type PlanProposal struct {
	Summary string       `json:"summary"`
	Changes []PlanChange `json:"changes"`
	Filed   bool         `json:"filed,omitempty"`
}

type PlanChange struct {
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Needs     []int           `json:"needs,omitempty"`
}

// PlanAnswer is the plan the server kept. Run holds the rows Auto-review approved, which the agent
// writes now; RowsWait says that other rows wait for the person, so that the plan waits for them
// once the rows of Run are written.
type PlanAnswer struct {
	Plan     int           `json:"plan"`
	Rows     []PlanRowRead `json:"rows"`
	Run      []PlanRun     `json:"run,omitempty"`
	RowsWait bool          `json:"rows_wait,omitempty"`
}

type PlanRowRead struct {
	Row       int             `json:"row"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Item      string          `json:"item,omitempty"`
	Fields    []string        `json:"fields,omitempty"`
	Now       json.RawMessage `json:"now,omitempty"`
	Waits     []string        `json:"waits,omitempty"`
}

type ReviewAnswer struct {
	Run     []PlanRun `json:"run"`
	Waiting int       `json:"waiting"`
}

type PlanRow struct {
	Plan int `json:"plan"`
	Row  int `json:"row"`
}

type PlanRun struct {
	PlanRow
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Step      int             `json:"step,omitempty"`
}

type PersonStep struct {
	Plan     int       `json:"plan"`
	Approved []PlanRun `json:"approved,omitempty"`
	Unticked []int     `json:"unticked,omitempty"`
	Revise   string    `json:"revise,omitempty"`
	Rows     []PlanRun `json:"rows,omitempty"`
}

const (
	StateDone    = "done"
	StateWaiting = "waiting"
	StateStopped = "stopped"
	StateFailed  = "failed"
	// StateUnfinished gives a run back to the queue with its work not done, as a crash does.
	StateUnfinished = "unfinished"
)

const (
	StepModel  = "model"
	StepTool   = "tool"
	StepReview = "review"
	StepPerson = "person"
)

const CallBodyLimit = 1 << 20

const (
	helloRequestLimit  = 4 << 10
	helloAnswerLimit   = 4 << 10
	claimRequestLimit  = 4 << 10
	claimAnswerLimit   = 3 << 20
	renewRequestLimit  = 64 << 10
	renewAnswerLimit   = 64 << 10
	stepRequestLimit   = 2 << 20
	stepAnswerLimit    = 4 << 10
	framesRequestLimit = stepRequestLimit
	framesAnswerLimit  = stepAnswerLimit
	callRequestLimit   = 1 << 20
	callAnswerLimit    = 2 << 20
	endRequestLimit    = 64 << 10
	endAnswerLimit     = 4 << 10
)

const MaxRequestLimit = stepRequestLimit

func RequestLimit(call string) int {
	switch call {
	case CallHello:
		return helloRequestLimit
	case CallClaim:
		return claimRequestLimit
	case CallRenew:
		return renewRequestLimit
	case CallStep:
		return stepRequestLimit
	case CallFrames:
		return framesRequestLimit
	case CallCall:
		return callRequestLimit
	case CallEnd:
		return endRequestLimit
	}
	return 0
}

func AnswerLimit(call string) int {
	switch call {
	case CallClaim:
		return claimAnswerLimit
	case CallRenew:
		return renewAnswerLimit
	case CallStep:
		return stepAnswerLimit
	case CallFrames:
		return framesAnswerLimit
	case CallCall:
		return callAnswerLimit
	case CallEnd:
		return endAnswerLimit
	}
	return helloAnswerLimit
}

// RequestFits is whether request, sent as call, makes a frame within the call's RequestLimit: the
// frame Client sends for it, under this build's Version and a secret of SecretSize bytes.
func RequestFits(call string, request any) (bool, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return false, err
	}
	frame, err := json.Marshal(Request{Version: Version, Secret: make([]byte, SecretSize), Call: call, Body: body})
	if err != nil {
		return false, err
	}
	return len(frame) <= RequestLimit(call), nil
}

type Request struct {
	Version string          `json:"version"`
	Secret  []byte          `json:"secret"`
	Call    string          `json:"call"`
	Body    json.RawMessage `json:"body"`
}

type Answer struct {
	Error *Error          `json:"error,omitempty"`
	Body  json.RawMessage `json:"body,omitempty"`
}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Reason  string `json:"reason,omitempty"`
}

func (e *Error) Error() string {
	return e.Code + ": " + e.Message
}

// RefusalLogFields names the refusal's code for a log line that holds no refusal's words.
func (e *Error) RefusalLogFields() []any { return []any{"refusal_code", e.Code} }

type HelloRequest struct {
	Instance string `json:"instance"`
}

type HelloAnswer struct {
	Freed int `json:"freed"`
}

type ClaimRequest struct {
	Instance string `json:"instance"`
}

type ClaimAnswer struct {
	Run *ClaimedRun `json:"run"`
}

// Budget is what ONE period of work spent, which the server adds to the run's budget_used. A
// worker reports it when the period ends the run and when it parks the run for its person.
type Budget struct {
	Calls     int   `json:"calls"`
	WorkingMS int64 `json:"working_ms"`
	ModelMS   int64 `json:"model_ms"`
	PaceMS    int64 `json:"pace_ms"`
	ToolMS    int64 `json:"tool_ms"`
	Tokens    int   `json:"tokens"`
}

type ClaimedRun struct {
	ID           string          `json:"id"`
	Conversation string          `json:"conversation"`
	Continues    string          `json:"continues,omitempty"`
	Words        string          `json:"words"`
	Context      json.RawMessage `json:"context,omitempty"`
	Kind         string          `json:"kind,omitempty"`
	Line         string          `json:"line,omitempty"`
	Decider      bool            `json:"decider,omitempty"`
	Level        string          `json:"level"`
	Mode         string          `json:"mode"`
	Shape        int             `json:"shape"`
	BudgetUsed   Budget          `json:"budget_used"`
	CallLimit    int             `json:"call_limit,omitempty"`
	LeaseToken   string          `json:"lease_token"`
	LeaseEndsAt  time.Time       `json:"lease_ends_at"`
	History      []SavedStep     `json:"history"`
	Rows         []PlanRun       `json:"rows,omitempty"`
	Turns        []Turn          `json:"turns"`
	Person       string          `json:"person"`
	Replied      bool            `json:"replied,omitempty"`
	Answered     bool            `json:"answered,omitempty"`
	Shown        bool            `json:"shown,omitempty"`
	Plan         string          `json:"plan,omitempty"`
	Page         *RunPage        `json:"page,omitempty"`
	Earlier      []EarlierTurn   `json:"earlier,omitempty"`
	// LineAnswers are the answers of the first line's typed decision that the command bar's line
	// route read for the run's words on its page, by question, where the server still holds them:
	// the run takes them as its own first line and asks that decision no more.
	LineAnswers map[string]agentloop.Decision `json:"line_answers,omitempty"`
	// LastClaim says that this claim of a run's approved changes is its last: a change not
	// written now ends the run, so each change gets its own share of the turn and a final try.
	LastClaim bool `json:"last_claim,omitempty"`
	// RowsWait says that rows of the run's plan other than Rows wait for the person: once Rows are
	// written, the run waits for them.
	RowsWait bool `json:"rows_wait,omitempty"`
	// Carry is the plan that this run carries on from the run it continues: the changes its person
	// approved there that did not run. The run proposes it as its plan, with no model call.
	Carry *PlanProposal `json:"carry,omitempty"`
}

// RunPage is the page the person had open when they asked: its path, the issue and project it
// resolves to, the block selected on it and the agent session it shows, which the planner reads as
// what words such as "this block" and "this agent" name. Issues are the issues ticked in a list on
// the page. Selection is the text the person selected in a document, and Blocks the references of
// the blocks it touches, in document order, with Block the first of them.
type RunPage struct {
	Path      string   `json:"path,omitempty"`
	Issue     string   `json:"issue,omitempty"`
	Project   string   `json:"project,omitempty"`
	Block     string   `json:"block,omitempty"`
	Blocks    []string `json:"blocks,omitempty"`
	Selection string   `json:"selection,omitempty"`
	Issues    []string `json:"issues,omitempty"`
	Session   string   `json:"session,omitempty"`
}

// EarlierTurn is one run this run continues: the words asked, what the bar replied, whether the
// person approved its plan and did not undo it all, whether the person dropped it, whether its
// reply is withheld because the person can no longer see what it was made from, whether it
// read GitHub or the web, so that its reply holds words from outside Dispatch, and whether the bar
// took its words as a question and answered it, so that it asked for no change.
type EarlierTurn struct {
	Words    string `json:"words"`
	Reply    string `json:"reply,omitempty"`
	Done     bool   `json:"done,omitempty"`
	Dropped  bool   `json:"dropped,omitempty"`
	Withheld bool   `json:"withheld,omitempty"`
	Outside  bool   `json:"outside,omitempty"`
	Question bool   `json:"question,omitempty"`
}

// PlanWaiting and PlanMade are the states a claim reports for a run that already has a plan:
// one that waits for its person, and one that no longer does.
const (
	PlanWaiting = "waiting"
	PlanMade    = "made"
)

const EarlierTurns = 8

type Turn struct {
	Run   string   `json:"run"`
	Words string   `json:"words"`
	Notes []string `json:"notes"`
}

type SavedStep struct {
	Step int             `json:"step"`
	Kind string          `json:"kind"`
	Body json.RawMessage `json:"body,omitempty"`
	Note string          `json:"note"`
}

const WholeTurns = 8

func WholeFrom(history []SavedStep) int {
	models := 0
	for at := len(history) - 1; at >= 0; at-- {
		if history[at].Kind != StepModel {
			continue
		}
		if models++; models == WholeTurns {
			return history[at].Step
		}
	}
	return 0
}

type Lease struct {
	Run        string `json:"run"`
	LeaseToken string `json:"lease_token"`
}

type Health struct {
	Goroutines       int    `json:"goroutines"`
	HeapLiveBytes    uint64 `json:"heap_live_bytes"`
	TotalBytes       uint64 `json:"total_bytes"`
	MemoryLimitBytes uint64 `json:"memory_limit_bytes"`
	Working          int    `json:"working"`
	StuckGoroutines  int    `json:"stuck_goroutines"`
}

type RenewRequest struct {
	Instance string  `json:"instance"`
	Leases   []Lease `json:"leases"`
	Given    []Lease `json:"given,omitempty"`
	Health   Health  `json:"health"`
}

type RenewAnswer struct {
	Renewed []RenewedLease `json:"renewed"`
	Stopped []string       `json:"stopped"`
	Lost    []string       `json:"lost"`
	Refused []RefusedRun   `json:"refused,omitempty"`
}

// RefusedRun is a run the server will no longer serve: the person may no longer see something the
// run read. The agent ends the run with Error.
type RefusedRun struct {
	Run   string `json:"run"`
	Error *Error `json:"error"`
}

type RenewedLease struct {
	Run    string    `json:"run"`
	EndsAt time.Time `json:"ends_at"`
}

type Frame struct {
	Name string          `json:"name"`
	Data json.RawMessage `json:"data"`
}

type StepRequest struct {
	Run        string          `json:"run"`
	LeaseToken string          `json:"lease_token"`
	Step       int             `json:"step"`
	Kind       string          `json:"kind"`
	Body       json.RawMessage `json:"body"`
	Whole      json.RawMessage `json:"whole,omitempty"`
	Note       string          `json:"note"`
	Frames     []Frame         `json:"frames"`
}

type StepAnswer struct {
	Sequence int64 `json:"sequence"`
}

type FramesRequest struct {
	Run        string  `json:"run"`
	LeaseToken string  `json:"lease_token"`
	Frames     []Frame `json:"frames"`
}

type FramesAnswer struct {
	Sequence int64 `json:"sequence"`
}

type CallRequest struct {
	Run        string           `json:"run"`
	LeaseToken string           `json:"lease_token"`
	Step       int              `json:"step"`
	Call       int              `json:"call"`
	Kind       string           `json:"kind"`
	Tool       string           `json:"tool,omitempty"`
	Arguments  json.RawMessage  `json:"arguments,omitempty"`
	Row        *PlanRow         `json:"row,omitempty"`
	Proposal   *PlanProposal    `json:"proposal,omitempty"`
	Asked      []int            `json:"asked,omitempty"`
	Path       string           `json:"path,omitempty"`
	Query      string           `json:"query,omitempty"`
	URL        string           `json:"url,omitempty"`
	Block      json.RawMessage  `json:"block,omitempty"`
	Decision   *DecisionRequest `json:"decision,omitempty"`
	Line       string           `json:"line,omitempty"`
	Last       bool             `json:"last,omitempty"`
	Named      *Error           `json:"named,omitempty"`
	Prose      bool             `json:"prose,omitempty"`
	// Untried marks the Last call of an approved change that a run's last try reached after its
	// time ran out. The server keeps the change as failed for that reason and does not try it.
	Untried bool `json:"untried,omitempty"`
	// WithinMS bounds a call of an approved change: the server ends it within so many
	// milliseconds. The write of a Last call ends early enough in that time for the server to
	// store its outcome, and the server keeps the change as failed when the call itself failed.
	WithinMS int64 `json:"within_ms,omitempty"`
	// Projects are the keys of listed projects that the words a model is given next name. The
	// server counts each that it listed for the run as read.
	Projects []string `json:"projects,omitempty"`
}

type DecisionRequest struct {
	State     json.RawMessage               `json:"state"`
	Questions map[string]agentloop.Question `json:"questions"`
}

// DecisionAnswer carries what the typed decision cost as well as its answers: CallsUsed is the
// run's count of model calls after this one, and Tokens what the provider reported this call
// spent, so a worker adds it to the tokens it reports when the run's period ends.
type DecisionAnswer struct {
	Answers   map[string]agentloop.Decision `json:"answers,omitempty"`
	Fault     agentloop.Fault               `json:"fault,omitempty"`
	CallsUsed int                           `json:"calls_used"`
	Tokens    int                           `json:"tokens,omitempty"`
}

type CallAnswer struct {
	Status      int             `json:"status"`
	Body        []byte          `json:"body"`
	Cut         bool            `json:"cut"`
	ContentType string          `json:"content_type,omitempty"`
	ETag        string          `json:"etag,omitempty"`
	Replayed    bool            `json:"replayed"`
	Decision    *DecisionAnswer `json:"decision,omitempty"`
	Unsaved     bool            `json:"unsaved,omitempty"`
	Bound       *ProseBound     `json:"bound,omitempty"`
}

// ProseBound is what one prose call may spend under its run's level: the most output tokens it
// writes and the reasoning effort it asks for.
type ProseBound struct {
	OutputTokens int    `json:"output_tokens"`
	Effort       string `json:"effort"`
}

type EndRequest struct {
	Run        string   `json:"run"`
	LeaseToken string   `json:"lease_token"`
	State      string   `json:"state"`
	Reason     string   `json:"reason,omitempty"`
	Used       Budget   `json:"used"`
	Offers     []string `json:"offers,omitempty"`
}

const OfferContinue = "continue"

const OfferUndo = "undo"

const FrameEnd = "end"

type EndFrame struct {
	State  string   `json:"state"`
	Reason string   `json:"reason,omitempty"`
	Offers []string `json:"offers"`
	Issue  string   `json:"issue,omitempty"`
}

type EndAnswer struct{}
