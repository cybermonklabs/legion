package assistantruns

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// The values of kind.
const (
	KindQuestion = "question"
	KindRun      = "run"
)

// The values of a change's state.
const (
	StateStopped   = "stopped"
	StateWithdrawn = "withdrawn"
)

// The values of a withdrawal's reason.
const (
	ReasonStopped    = "stopped"
	ReasonSuperseded = "superseded"
)

type CreateInput struct {
	routing.Chain
	Body NewAssistantRun
}

type ReadInput struct {
	routing.Chain
	ID          string `path:"id"`
	LastEventID string `header:"Last-Event-ID" doc:"The id of the last frame that the reader holds: the stream gives those after it."`
}

type ChangeInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body AssistantRunChange
}

type ReviewPlanInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body AssistantPlanReview
}

// ReverseInput states a body so that the chain keeps one that was sent, which the operation refuses.
type ReverseInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body *AssistantNoBody
}

type Answer struct{ Body AssistantRun }

type PlanAnswer struct{ Body AssistantPlan }

type ReversalAnswer struct{ Body AssistantReversal }

type NewAssistantRun struct {
	Kind      string            `json:"kind" required:"true" enum:"question,run" doc:"question for an answer in seconds, run for work that can take minutes and propose changes."`
	Words     string            `json:"words" required:"true" doc:"What the caller asks. The space around it is not kept."`
	Context   *AssistantContext `json:"context" ornull:"true" doc:"The page that the caller asks from. An answer to a question reads its issue alone."`
	Project   string            `json:"project" doc:"For a question, the key of the project that it is asked of. Without it, the question is of every project."`
	NewIssue  bool              `json:"new_issue" doc:"For a run, that it files one new issue. Such a run works at the level fast."`
	Level     string            `json:"level" enum:"fast,standard,deep" doc:"For a run, how much it may work. Without it, standard."`
	Mode      string            `json:"mode" enum:"ask,auto_review" doc:"For a run, who reviews its plan: ask for its person, auto_review for the assistant where a change is small. Without it, ask."`
	Line      string            `json:"line" enum:"ask,do,file" doc:"For a run, the line of the command bar that started it."`
	Continues string            `json:"continues" doc:"For a run, the id of the newest run of the conversation that it goes on with, which has ended."`
}

type AssistantContext struct {
	Path    string `json:"path" doc:"The path of the page, at most 2000 characters."`
	Project string `json:"project" doc:"The key of the page's project."`
	Issue   string `json:"issue" doc:"The key of the page's issue."`
	Block   string `json:"block" doc:"The id of the block that the caller is at, at most 200 characters."`
}

type AssistantRunChange struct {
	State  string `json:"state" required:"true" enum:"stopped,withdrawn" doc:"stopped for a run, withdrawn for a question."`
	Reason string `json:"reason" enum:"stopped,superseded" doc:"Why a question is withdrawn: stopped, which is the reason where none is given, or superseded by a newer question."`
}

type AssistantRun struct {
	Kind      string                   `json:"kind" enum:"question,run"`
	ID        string                   `json:"id"`
	Words     string                   `json:"words"`
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty" doc:"With Dispatch-Trees: 1, the words as the tree that a reader is shown."`
	CreatedAt time.Time                `json:"created_at"`
	Question  *AssistantQuestion       `json:"question" ornull:"true" doc:"null for a run."`
	Run       *AssistantWork           `json:"run" ornull:"true" doc:"null for a question."`
}

type AssistantQuestion struct {
	Author      model.Actor `json:"author"`
	Project     string      `json:"project" doc:"Empty for a question of every project."`
	EndsAt      time.Time   `json:"ends_at" doc:"By when the answer has ended."`
	WithdrawnAt *time.Time  `json:"withdrawn_at" doc:"When its asker withdrew it."`
}

type AssistantWork struct {
	Conversation string         `json:"conversation"`
	Continues    *string        `json:"continues"`
	Level        string         `json:"level" enum:"fast,standard,deep"`
	Mode         string         `json:"mode" enum:"ask,auto_review"`
	Line         *string        `json:"line" enum:"ask,do,file"`
	State        string         `json:"state" enum:"queued,working,waiting,done,stopped,failed"`
	StopReason   *string        `json:"stop_reason"`
	Issues       []string       `json:"issues"`
	Used         AssistantUsed  `json:"used"`
	FirstStepAt  *time.Time     `json:"first_step_at"`
	FirstTextAt  *time.Time     `json:"first_text_at"`
	FinishedAt   *time.Time     `json:"finished_at"`
	Plan         *AssistantPlan `json:"plan" ornull:"true" doc:"The newest plan that the run proposed, or null for none that the caller may see."`
	Undoable     bool           `json:"undoable" doc:"Whether the run changed something that PUT /api/v2/assistant-runs/{id}/reversal can undo."`
}

type AssistantUsed struct {
	Calls     int   `json:"calls"`
	WorkingMS int64 `json:"working_ms"`
	Tokens    int   `json:"tokens"`
	ModelMS   int64 `json:"model_ms,omitempty"`
	PaceMS    int64 `json:"pace_ms,omitempty"`
	ToolMS    int64 `json:"tool_ms,omitempty"`
	QueuedMS  int64 `json:"queued_ms,omitempty"`
}

type AssistantPlanReview struct {
	Decision string              `json:"decision" required:"true" enum:"approve,reject"`
	Plan     int                 `json:"plan" required:"true" doc:"The plan that was displayed."`
	Version  string              `json:"version" required:"true" doc:"The version of the plan that was displayed."`
	Rows     []AssistantPlanTick `json:"rows" doc:"With approve, each row that was reviewed, at most 50."`
}

type AssistantPlanTick struct {
	Row    int                        `json:"row" required:"true"`
	Tick   *bool                      `json:"tick" required:"true" nullable:"false" doc:"Whether the row is to be carried out."`
	Values map[string]json.RawMessage `json:"values,omitempty" doc:"The values that the reviewer changed, by field."`
}

type AssistantPlan struct {
	Run     string             `json:"run"`
	Plan    int                `json:"plan" doc:"The plan's number in its run."`
	Mode    string             `json:"mode" enum:"ask,auto_review"`
	State   string             `json:"state" enum:"waiting,approved,done,rejected"`
	Summary string             `json:"summary"`
	Rows    []AssistantPlanRow `json:"rows"`
	Version string             `json:"version"`
	Titles  map[string]string  `json:"titles,omitempty" doc:"The title of each issue that the plan names, by its key."`
}

type AssistantPlanRow struct {
	Row       int                  `json:"row"`
	Tool      string               `json:"tool"`
	Class     string               `json:"class" enum:"field,link,claim,create_plain,document"`
	State     string               `json:"state" enum:"waiting,approved,done,failed,skipped"`
	Arguments json.RawMessage      `json:"arguments"`
	Needs     []int                `json:"needs" doc:"The rows that this one needs, each by its place, which counts from 0."`
	Created   string               `json:"created,omitempty" doc:"The key of the issue that the row filed."`
	Reason    string               `json:"reason,omitempty" doc:"Why the row failed or was skipped."`
	Item      string               `json:"item"`
	Issue     string               `json:"issue,omitempty"`
	Fields    []string             `json:"fields,omitempty"`
	Before    json.RawMessage      `json:"before"`
	After     json.RawMessage      `json:"after"`
	Claim     *AssistantPlanHolder `json:"claim,omitempty" ornull:"true"`
}

type AssistantPlanHolder struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type AssistantNoBody struct{}

type AssistantReversal struct {
	Run   string                  `json:"run"`
	Lines []AssistantReversalLine `json:"lines" doc:"Each row that the run carried out, the newest first."`
}

type AssistantReversalLine struct {
	Plan   int                      `json:"plan"`
	Row    int                      `json:"row"`
	Fields []AssistantReversalField `json:"fields"`
}

type AssistantReversalField struct {
	Field   string                   `json:"field"`
	OK      bool                     `json:"ok" doc:"Whether the field was put back."`
	By      *AssistantReversalWriter `json:"by,omitempty" ornull:"true" doc:"Who wrote the field since."`
	Message string                   `json:"message"`
}

type AssistantReversalWriter struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
