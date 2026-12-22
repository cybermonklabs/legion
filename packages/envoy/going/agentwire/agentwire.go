// Package agentwire defines agent/v1, the private protocol shared by the Dispatch server
// and envoy-dispatch agent. The server executes Dispatch reads and writes as the run's person.
// Each call uses a separate connection, so a claim or renew can wait without blocking other
// calls. Closing a connection cancels the wait.
package agentwire

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

// Version names this contract in every request; the server refuses a request of any other.
const Version = "agent/v1"

// SecretSize is the size of the shared secret used by local Unix protocol fixtures.
const SecretSize = 32

const (
	CallHello  = "hello"
	CallClaim  = "claim"
	CallChat   = "chat"
	CallRenew  = "renew"
	CallStep   = "step"
	CallFrames = "frames"
	CallCall   = "call"
	CallEnd    = "end"
)

// Read tools on the leased worker protocol.
const (
	ReadRoster       = "read_roster"
	ReadProgress     = "read_progress"
	ReadArchitecture = "read_architecture"
)

const (
	// KindRoute is one read or write of Dispatch: a tool by its name and its arguments, run
	// through the server's route table as the run's person. A write runs only as a row of the
	// run's plan that the person approved, or that Auto-review let through (CallRequest.Row).
	KindRoute = "route"
	// KindReadType describes an installed type, not its records. CallRequest.Arguments
	// names one type as {"type":"…"}; an unknown type returns only the installed type names.
	KindReadType = "read_type"
	// KindIssueCandidates reads a current issue or its direct children using dispatch_read.
	// KindPeopleCandidates reads directory matches with {"query":"…","limit":50}.
	// Both are private worker calls made under the run's live person grant.
	KindIssueCandidates  = "issue_candidates"
	KindPeopleCandidates = "people_candidates"
	// KindGitHub is a read of a repository through the server's GitHub App.
	KindGitHub = "github"
	// KindWeb is a read of a public web address.
	KindWeb = "web"
	// KindPlan proposes the run's plan (CallRequest.Proposal): the server checks each change
	// against its tool spec and keeps the plan, whose rows wait for the person. It answers the
	// plan as the server keeps it (PlanAnswer).
	KindPlan = "plan"
	// KindReview is the answer of Auto-review's model call on the run's latest plan
	// (CallRequest.Asked): the rows the person's words ask for. The server lets through those of
	// them its mode policy lets through, and answers the rows to run now (ReviewAnswer).
	KindReview = "review"
	// KindBlock asks the server to draw a block of the run (CallRequest.Block, going.RunBlock)
	// from the run's saved tool results: the server runs the block's chain over their rows and
	// answers the block it drew (going.BlockData), or refuses it BLOCK_REFUSED, saying why.
	KindBlock = "block"
	// KindLine asks the server which line on top the decision model Jev reads the run's words
	// as, with the page the run was started on (LineAnswer). It sets no other field of the
	// request and records nothing, so its step and call are 0. The agent makes it as a turn of
	// the run's words starts, beside the turn's first model call, for a run whose line is Ask or
	// none (ClaimedRun.Line): a turn of such a run that Jev reads as Ask needs no check of its
	// reply in prose for a plan it left out.
	KindLine     = "line"
	KindDecision = "decision"
)

// The lines on top of the command bar a run may be started from (ClaimedRun.Line), as
// going_runs.line holds them, and the line a line call answers (LineAnswer.Line): Ask for words
// that ask for no change, Do for any other action, and File for a new issue's create.
const (
	LineAsk  = "ask"
	LineDo   = "do"
	LineFile = "file"
)

// Lines is every line a run stores (going_runs.line), the set the run route checks a line against
// and the column's check holds.
var Lines = []string{LineAsk, LineDo, LineFile}

// LineAnswer is a line call's answer: the line on top Jev's choice of action gives the run's
// words, "" where Jev gave none - the server names no decision model, or the decision call failed,
// timed out or named no action it was offered, which the server logs.
type LineAnswer struct {
	Line string `json:"line"`
}

// PlanProposal is the worker's draft: what it does, in one or two sentences, and
// its changes in the order they run.
type PlanProposal struct {
	Summary string       `json:"summary"`
	Changes []PlanChange `json:"changes"`
}

// PlanChange is one change of a proposal: a write tool of Dispatch, its arguments, and the
// indexes, from 0, of the earlier changes it needs.
type PlanChange struct {
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Needs     []int           `json:"needs,omitempty"`
}

// PlanAnswer is a plan call's answer: the plan's number within the run, each of its rows, and the
// rows the server approved with the plan, which run at once (Run): the one create of a new-issue
// run (RunNewIssue), which the Enter that started the run approved. Every other plan's rows wait
// for the person, or for Auto-review, and Run holds none.
type PlanAnswer struct {
	Plan int           `json:"plan"`
	Rows []PlanRowRead `json:"rows"`
	Run  []PlanRun     `json:"run,omitempty"`
}

// PlanRowRead is one row of a plan as Auto-review's model reads it: its number (the change's
// index), the tool and its arguments, the item it changes, that item's fields and its value now,
// and the reasons it waits for the person in every mode, none for a row Auto-review may let
// through.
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

// PlanRun is one row of a plan to run: the row, the tool and the arguments it runs with (the
// person's edits included), and the step whose call already ran it, 0 for none: a row whose call
// an earlier owner of the run made is made again under that step's key, which answers what it
// landed and sends nothing twice.
type PlanRun struct {
	PlanRow
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Step      int             `json:"step,omitempty"`
}

// PersonStep is the body of a step of kind StepPerson, which the server saves when the person
// answers a plan: the plan, and either the rows the person approved (Approved, each with the
// arguments it runs with) and those they left out (Unticked), or the words they asked a new plan
// with (Revise) and the rows of the plan those words revise (Rows).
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
)

// The kinds of step (StepRequest.Kind): one model call with its reply, one tool call with its
// result, Auto-review's model call on a plan, and the person's answer to a plan, which the server
// saves itself (PersonStep). A web read's address may be one a tool result of the run names, and
// the server reads those in the run's tool steps.
const (
	StepModel  = "model"
	StepTool   = "tool"
	StepReview = "review"
	StepPerson = "person"
)

// CallBodyLimit is the most of an answer's body a call carries: the server's writer stops there
// and marks the answer cut (CallAnswer.Cut).
const CallBodyLimit = 1 << 20

// The size limit of each call's request and answer frame, in bytes. A request past its limit is
// refused TOO_LARGE before the server reads it, and an answer past its limit is refused by the
// client the same way.
const (
	helloRequestLimit = 4 << 10
	helloAnswerLimit  = 4 << 10
	claimRequestLimit = 4 << 10
	// A claim answers a run's history: its last WholeTurns model turns whole, each with all its
	// tool results, at most 2 MiB, and a one-line note of each older step, beside the run's words
	// and context.
	claimAnswerLimit  = 3 << 20
	renewRequestLimit = 64 << 10
	renewAnswerLimit  = 64 << 10
	// A step holds one model reply, at most 512 KiB, or one tool call with the part of its result
	// the model read and, for a read the model read only the first bytes of, its whole answer, at
	// most CallBodyLimit, beside the frames it shows.
	stepRequestLimit   = 2 << 20
	stepAnswerLimit    = 4 << 10
	framesRequestLimit = stepRequestLimit
	framesAnswerLimit  = stepAnswerLimit
	// A call's arguments are what the model wrote, at most a reply's 512 KiB.
	callRequestLimit = 1 << 20
	// A call answers at most CallBodyLimit bytes of body, which JSON carries as base64.
	callAnswerLimit = 2 << 20
	endRequestLimit = 64 << 10
	endAnswerLimit  = 4 << 10
)

// MaxRequestLimit is the largest request frame of any call, which the server reads a request
// frame within before it knows the call it names.
const MaxRequestLimit = stepRequestLimit

// RequestLimit is the size limit of call's request frame, 0 for no call of this contract.
func RequestLimit(call string) int {
	switch call {
	case CallHello, CallChat:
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

// AnswerLimit is the size limit of call's answer frame. A call no other limit names answers an
// error alone, which the hello's limit holds.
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

type Request struct {
	Version string          `json:"version"`
	Secret  []byte          `json:"secret"` // Projected identity token over TLS; shared secret in Unix fixtures.
	Call    string          `json:"call"`
	Body    json.RawMessage `json:"body"`
}

// Answer is the frame of every answer: the call's own answer shape, or the error that refused it.
type Answer struct {
	Error *Error          `json:"error,omitempty"`
	Body  json.RawMessage `json:"body,omitempty"`
}

const (
	// CodeUnauthorized is a request without a valid worker credential.
	CodeUnauthorized = "UNAUTHORIZED"
	// CodeVersion is a request of another contract than Version.
	CodeVersion = "VERSION_UNSUPPORTED"
	// CodeBadRequest is a request that does not decode as its call's shape, or names no call of
	// this contract.
	CodeBadRequest = "BAD_REQUEST"
	CodeTooLarge   = "TOO_LARGE"
	// CodeStaleLease is a step, frames, call, end or renew whose lease token is not the run's
	// own, or whose run no longer works: another owner claimed it, or it was stopped. Nothing of
	// it was written.
	CodeStaleLease = "STALE_LEASE"
	// CodeUnknownTool is a route call naming no tool of the server's table.
	CodeUnknownTool = "UNKNOWN_TOOL"
	// CodeWriteNotApproved is a route call of a write tool that names no row of the run's plan
	// that the person approved, or Auto-review let through, with that tool and those arguments.
	CodeWriteNotApproved = "WRITE_NOT_APPROVED"
	// CodeRowWaits is a route call of an approved row whose item changed after the person saw
	// it, or that needs a row that waits: the row waits for the person's approval again, and
	// nothing of it was sent.
	CodeRowWaits = "ROW_WAITS"
	// CodeRowSkipped is a route call of an approved row that needs a row that failed or was
	// skipped: it is skipped, and nothing of it was sent.
	CodeRowSkipped = "ROW_SKIPPED"
	// CodeCallRefused is a route call the tool's own schema or translation refuses before any
	// request is sent.
	CodeCallRefused = "CALL_REFUSED"
	// CodeCallChanged is a second try of a call key whose recorded requests are not the requests
	// this try sends.
	CodeCallChanged = "CALL_CHANGED"
	// CodeCallUnknown is a second try of a call key whose first try still ran when the wait for
	// it ended: whether it landed is unknown.
	CodeCallUnknown = "CALL_UNKNOWN"
	// CodeCallPanicked is a call whose route panicked; the server recovered it and serves on.
	CodeCallPanicked = "CALL_PANICKED"
	CodeCallFailed   = "CALL_FAILED"
	CodeCallBudget   = "CALL_BUDGET"
	CodeTimeBudget   = "TIME_BUDGET"
	// CodeBlockRefused is a block call whose block the server does not draw: a spec that holds a
	// number or does not fit going.RunBlock, or saved results that are not whole or hold no rows
	// its chain reads. The message says why, and what to read or write instead.
	CodeBlockRefused = "BLOCK_REFUSED"
	// CodeGrantEnded is a call of a run whose grant no longer names its person; Reason says why
	// (a sign-out, an expired sign-in, a revoked token, a lost membership), and the run stops.
	CodeGrantEnded = "GRANT_ENDED"
	// CodeSignInUnavailable is a call whose person's membership the sign-in issuer could not
	// confirm now; the call can be made again.
	CodeSignInUnavailable = "SIGN_IN_UNAVAILABLE"
	// CodeRepositoryUnmapped is a GitHub read of a repository that is the default repository of
	// no project the run's person can read.
	CodeRepositoryUnmapped = "GITHUB_REPOSITORY_UNMAPPED"
	// CodeGitHubUnavailable is a GitHub read the server cannot make: no GitHub App, or GitHub
	// refused or failed.
	CodeGitHubUnavailable = "GITHUB_UNAVAILABLE"
	// CodeAddressUnseen is a web read of an address that is in none of the person's words and no
	// tool result of the run.
	CodeAddressUnseen = "WEB_ADDRESS_UNSEEN"
	// CodeAddressRefused is a web read whose address, or an address a redirect led to, resolves
	// to no public address: a loopback, private, link-local or metadata address.
	CodeAddressRefused = "WEB_ADDRESS_REFUSED"
	// CodeWebFailed is a web read that failed for another reason, named in the message.
	CodeWebFailed = "WEB_READ_FAILED"
	CodeInternal  = "INTERNAL"
)

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Reason is why a run's grant ended (CodeGrantEnded), empty for every other code.
	Reason string `json:"reason,omitempty"`
}

func (e *Error) Error() string {
	return e.Code + ": " + e.Message
}

// HelloRequest is the agent saying it started, under Instance, an id it made at its start.
type HelloRequest struct {
	Instance string `json:"instance"`
}

// HelloAnswer is how many leases of the server's earlier agent instances the hello freed.
type HelloAnswer struct {
	Freed int `json:"freed"`
}

// ChatAnswer contains only the worker's scoped gateway credential.
type ChatAnswer struct {
	Token string `json:"token"`
}

type ClaimRequest struct {
	Instance string `json:"instance"`
}

// ClaimAnswer is the run the claim took, nil where none was ready within the claim's wait; the
// agent then asks again.
type ClaimAnswer struct {
	Run *ClaimedRun `json:"run"`
}

// Budget is what a run spent of its level's budget: its model calls, its working time in
// milliseconds, and its output tokens. Time the run waits for its person counts against none.
// ModelMS, PaceMS and ToolMS say where the time went, and bound nothing: the milliseconds its
// model calls took, each from its request to its last token; of those, the milliseconds the
// agent's pacer held its calls' HTTP attempts before they were made; and those its tool calls
// took, each from its start to its end. An end adds each to the run's budget_used, and an agent
// that sends none of them adds 0.
type Budget struct {
	Calls     int   `json:"calls"`
	WorkingMS int64 `json:"working_ms"`
	ModelMS   int64 `json:"model_ms"`
	PaceMS    int64 `json:"pace_ms"`
	ToolMS    int64 `json:"tool_ms"`
	Tokens    int   `json:"tokens"`
}

type ClaimedRun struct {
	ID           string `json:"id"`
	Conversation string `json:"conversation"`
	Continues    string `json:"continues,omitempty"`
	Words        string `json:"words"`
	// Context may carry only page data resolved under the run's current grant.
	Context json.RawMessage `json:"context,omitempty"`
	// ActingLogin is present only on private Do claims of a live signed-in person.
	ActingLogin string `json:"acting_login,omitempty"`
	// Kind is RunNewIssue for a run of the line File as a new issue, and "" for a run of the
	// person's words.
	Kind string `json:"kind,omitempty"`
	// Line is the line on top the run was started from (LineAsk, LineDo or LineFile), "" for a
	// run not started from the line: a follow-up typed in the box, the side panel's box, a
	// Continue. An Ask may be Jev's answer or the line the bar reads before Jev answers, so the
	// agent asks Jev again for a run of Ask or of none (KindLine), where the server names a
	// decision model to ask (Decider).
	Line string `json:"line,omitempty"`
	// Decider is whether the server names a decision model, so a line call can draw Jev's
	// answer: with none, the agent makes no line call, and Jev answers nothing.
	Decider    bool   `json:"decider,omitempty"`
	Level      string `json:"level"`
	Mode       string `json:"mode"`
	Shape      int    `json:"shape"`
	BudgetUsed Budget `json:"budget_used"`
	// CallLimit and BudgetUsed.Calls are the server's limit and spent-call count for the run.
	CallLimit   int       `json:"call_limit,omitempty"`
	LeaseToken  string    `json:"lease_token"`
	LeaseEndsAt time.Time `json:"lease_ends_at"`
	// History is the run's saved steps in order: the steps of its last WholeTurns model turns
	// whole (WholeFrom), each as the model was told it, without the whole answer of a read that
	// the server keeps apart from the step's body, and each older one as its note alone, with no
	// body.
	History []SavedStep `json:"history"`
	// Rows are the rows of the run's plan that the person approved, or Auto-review let through,
	// and that no saved step of the run answers yet, in order: the agent runs each before the
	// run's next model call.
	Rows []PlanRun `json:"rows,omitempty"`
	// HasPlan keeps a recovered Do run on its existing review or execution path.
	HasPlan bool `json:"has_plan,omitempty"`
	// Turns are the runs of the conversation before this one, oldest first, the last
	// EarlierTurns of them: what the person asked in each and the note of each of its steps.
	Turns []Turn `json:"turns"`
}

// EarlierTurns is how many of a conversation's runs before a run its claim answers.
const EarlierTurns = 8

// RunNewIssue is the kind of run the command bar's line File as a new issue starts
// (ClaimedRun.Kind): a Fast run whose one task is to file the person's words as one new issue,
// whose plan is that issue's create alone, which the Enter that started the run approved, so it
// runs without waiting for the person (PlanAnswer.Run).
const RunNewIssue = "new_issue"

// RunKinds is every kind a run stores (going_runs.kind), the set the run route checks a kind
// against and the column's check holds: RunNewIssue for a run of the line File as a new issue, and
// none for a run of the person's words (ClaimedRun.Kind).
var RunKinds = []string{RunNewIssue}

// Turn is one earlier run of a conversation, as a follow-up is given it: its words and the notes
// of its steps, in order.
type Turn struct {
	Run   string   `json:"run"`
	Words string   `json:"words"`
	Notes []string `json:"notes"`
	// Issue is the source whose current visibility permits these notes.
	Issue string `json:"issue,omitempty"`
}

type SavedStep struct {
	Step int             `json:"step"`
	Kind string          `json:"kind"`
	Body json.RawMessage `json:"body,omitempty"`
	Note string          `json:"note"`
}

// WholeTurns is how many of a run's last model turns its history gives whole, each with all its
// tool results (WholeFrom); each older step goes as its note. A model turn is one model call, a
// StepModel step, and every step after it until the next model call: its tool results, and a
// person's answer or a plan's rows after them. A turn is counted, not a step, so a turn that fans
// out to many tool calls does not push the turns before it out.
const WholeTurns = 8

// WholeFrom is the number of the first step of history, in the order of its numbers, that its
// last WholeTurns model turns hold: the WholeTurns-th newest model step's, and 0, which holds
// every step, where history holds fewer model steps than that.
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

// Health is the agent's own figures, which each renew carries: its Go runtime's goroutines, live
// heap, total memory and memory limit (RuntimeHealth), the runs its loops work on now, and the
// goroutines its watchdog counts stuck. Each is one number, so the renew's request limit holds it
// whatever the agent works on.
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
	Health   Health  `json:"health"`
}

// RenewAnswer is what became of each lease the renew named: renewed, with its new end; its run
// stopped by its person, which the agent cancels at once; or lost, to another owner or to a run
// that no longer works, which the agent gives up.
type RenewAnswer struct {
	Renewed []RenewedLease `json:"renewed"`
	Stopped []string       `json:"stopped"`
	Lost    []string       `json:"lost"`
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
	// Whole is the whole answer of a read that a tool step keeps for a block, as the read
	// answered it, which the server saves in the step's column whole beside Body, the step as the
	// model was told it; nil for every other step.
	Whole  json.RawMessage `json:"whole,omitempty"`
	Note   string          `json:"note"`
	Frames []Frame         `json:"frames"`
}

// StepAnswer is the sequence of the last frame the run's events hold once the step is saved.
type StepAnswer struct {
	Sequence int64 `json:"sequence"`
}

// FramesRequest appends Frames to a run's events, in order, and saves no step: the frame of a
// tool call as the call starts, which the person's bar shows while the call runs. The frames of
// a step travel with its StepRequest.
type FramesRequest struct {
	Run        string  `json:"run"`
	LeaseToken string  `json:"lease_token"`
	Frames     []Frame `json:"frames"`
}

// FramesAnswer is the sequence of the last frame the run's events hold once the frames are
// appended.
type FramesAnswer struct {
	Sequence int64 `json:"sequence"`
}

// CallRequest is one call of a run, keyed by the run, its step and the call's number within the
// step: a second try of the same key sends again only what its first try did not land. Kind
// says which kind of call it is, and the fields of that kind are set.
type CallRequest struct {
	Run        string `json:"run"`
	LeaseToken string `json:"lease_token"`
	Step       int    `json:"step"`
	Call       int    `json:"call"`
	Kind       string `json:"kind"`
	// Tool names a route call's tool. Arguments holds the arguments for KindRoute or KindReadType.
	// Row names the plan row a write runs; it is nil for other calls.
	Tool      string          `json:"tool,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Row       *PlanRow        `json:"row,omitempty"`
	// Proposal is a plan call's proposal, and Asked a review call's rows.
	Proposal *PlanProposal `json:"proposal,omitempty"`
	// ParkPlan, when present on a private Do plan call, parks the new waiting
	// plan in the same transaction. It carries only the worker's own usage.
	ParkPlan *Budget `json:"park_plan,omitempty"`
	Asked    []int         `json:"asked,omitempty"`
	// Repository and Path are a GitHub read's: the repository as owner/name, and the path of the
	// read under the repository's API path, such as "pulls/12".
	Repository string `json:"repository,omitempty"`
	Path       string `json:"path,omitempty"`
	// URL is a web read's address.
	URL string `json:"url,omitempty"`
	// Block is a block call's spec, as the run's model wrote it (going.RunBlock).
	Block    json.RawMessage  `json:"block,omitempty"`
	Decision *DecisionRequest `json:"decision,omitempty"`
}

// DecisionRequest carries state and typed questions, but cannot name an endpoint, model or key.
type DecisionRequest struct {
	State     json.RawMessage               `json:"state"`
	Questions map[string]agentloop.Question `json:"questions"`
}

// DecisionAnswer omits provider diagnostics and connection settings.
type DecisionAnswer struct {
	Answers map[string]agentloop.Decision `json:"answers,omitempty"`
	Fault   agentloop.Fault               `json:"fault,omitempty"`
	// CallsUsed includes this batch and the call usage already stored before it.
	CallsUsed int `json:"calls_used"`
}

// CallAnswer is what a call answered: the status, at most CallBodyLimit bytes of the body and
// whether the rest was cut, its content type and ETag, and whether it was answered from the record of a
// request an earlier try of the same key landed rather than sent again (Replayed). A replayed
// answer whose route recorded none carries status 0 and no body: the request landed, and what its
// route answered was not kept.
type CallAnswer struct {
	Status      int             `json:"status"`
	Body        []byte          `json:"body"`
	Cut         bool            `json:"cut"`
	ContentType string          `json:"content_type,omitempty"`
	ETag        string          `json:"etag,omitempty"`
	Replayed    bool            `json:"replayed"`
	Decision    *DecisionAnswer `json:"decision,omitempty"`
	// CompleteChildren is attested only by a successful direct-children read
	// that did not cut the result or redact any child.
	CompleteChildren bool `json:"complete_children,omitempty"`
}

// EndRequest ends the run's turn in State, done, waiting for its person, stopped or failed, with
// Reason, adds what the turn spent to the run's budget, and names what the run's record offers
// its person next (Offers): OfferContinue for a run a bound of its level stopped.
type EndRequest struct {
	Run        string `json:"run"`
	LeaseToken string `json:"lease_token"`
	State      string `json:"state"`
	Reason     string `json:"reason,omitempty"`
	// Used.Calls counts only calls the worker made itself this turn. The server
	// already reserved decision calls in the stored run budget.
	Used   Budget   `json:"used"`
	Offers []string `json:"offers,omitempty"`
}

// OfferContinue is the offer of a run a bound of its level stopped: a follow-up run of its
// conversation, with a new budget of the same level.
const OfferContinue = "continue"

// OfferUndo is added by the server after a new-issue run files its issue (EndFrame.Issue).
// The agent only sends OfferContinue.
const OfferUndo = "undo"

const FrameEnd = "end"

// EndFrame is the data of a run's end frame: the state the run's turn ended in, why, what its
// record offers its person next, and the key of the issue a new-issue run filed, "" for none.
type EndFrame struct {
	State  string   `json:"state"`
	Reason string   `json:"reason,omitempty"`
	Offers []string `json:"offers"`
	Issue  string   `json:"issue,omitempty"`
}

type EndAnswer struct{}
