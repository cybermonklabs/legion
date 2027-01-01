// Package question answers a person's question in a command-bar run.
//
// Code and typed judgments choose what to read, and every read goes through the person's own
// routes, so an answer can hold nothing the person may not see. Each number of a table, a chart or
// a count comes from the server's chain of steps (going.Chain) run on what was read. The chat model
// writes only the words of the answer, from the items it is given, and links each item it uses by a
// reference the server resolves. An answer that says Dispatch holds nothing is written only after
// the reads, and it links the closest items.
package question

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

// Run is what an answer needs of the run it answers in. Every method acts as the run's person.
type Run interface {
	// Get reads path, a route that a run may read, saves the answer as a step of the run, and shows
	// label as that step. A read the server refuses or cannot answer, such as an unknown path, an
	// answer too large or a fault of the server, is a step as well, and answers Unread; only what
	// ends the whole run, such as a lost grant or a spent budget, is an error.
	Get(ctx context.Context, label, path string) (Read, error)
	// GetEach reads each of paths side by side, as Get reads one, and saves and shows each read as
	// a step, labelled by the label at the same place in labels, in the order of paths. Its reads
	// are in that order too.
	GetEach(ctx context.Context, labels, paths []string) ([]Read, error)
	// Hold makes the reads that follow read at once and save and show nothing until Release. A
	// held read's Step is 0.
	Hold()
	// Release saves and shows the held reads, in the order they were read, when keep is true, and
	// drops them when it is false.
	Release(ctx context.Context, keep bool) error
	// Decide asks the typed decision model a batch of questions about state.
	Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error)
	// Write asks the chat model for words, and calls onText with each piece as it is written.
	Write(ctx context.Context, system, input string, onText func(string) error) (string, error)
	// Draw runs a block's chain on the run's saved reads, in the server, and shows the block.
	Draw(ctx context.Context, block going.RunBlock) (going.BlockData, error)
	// Outside makes one read outside Dispatch as the run's person: a GitHub read, a web page or a
	// web search. It saves the answer as a step of the run and shows label as that step, without
	// the text it read. A read the server does not make, such as a search on a server with no
	// search service, answers OutsideUnread.
	Outside(ctx context.Context, label string, read OutsideRead) (Read, error)
	// Show sends one frame of the run's stream.
	Show(ctx context.Context, frame string, data any) error
	// CallsLeft says how many more model calls, typed decisions and calls of the chat model
	// alike, the run's level lets it make, and false when the run knows no such bound.
	CallsLeft() (int, bool)
}

// Read is what one route answered, and the step of the run that saved it. Unread, where it is not
// empty, says in a person's words why the read gave no answer the answer can use: Dispatch refused
// it, does not serve it, or could not answer it now. The answer goes on without it and says so.
// Cut says that the server cut the answer at the bytes it reads, so that Body is its first part.
type Read struct {
	Step   int
	Status int
	Body   []byte
	Unread string
	Cut    bool
}

// Request is the question, the page it was asked on, and the earlier turns of its conversation
// that the person may still read, the oldest first. ThenPlan says a plan of the changes the same
// words ask for comes after the answer. Shown says this run has already shown words or blocks for
// the same question, as a run that starts again has, so the answer takes them back first.
// Reads chooses the reads of the Dispatch API the answer makes beside its own, nil for none, and
// Level is the run's level, which bounds how many of them it makes. Settle, when it is set, judges
// what the words ask for in the answer's first typed decision, while the first reads run, before
// anything is shown. Looked holds the answers of that first decision from an earlier answer of
// the same words in the same run, one that its Settle ended so that a plan came first: an answer
// without Settle takes them and does not ask that decision again when they answer each of its
// questions. PlanAsks is the question that the plan after the answer asks the person before it
// can plan the change, when it asks one, and Plan what that plan changes: its summary and each of
// its calls.
type Request struct {
	Words    string
	Issue    string
	Project  string
	Path     string
	Earlier  []Turn
	Now      time.Time
	ThenPlan bool
	Shown    bool
	Reads    Reads
	Level    string
	Settle   *Settle
	Looked   map[string]agentloop.Decision
	PlanAsks string
	Plan     string
}

// Settle is the judgment of what the words ask for, of a run that settles its own line. Its
// Questions are asked in the same typed decision as the answer's first questions, which read the
// words alone as well, against the answer's state with State's fields beside it. Read reads their
// answers, which miss each question that the decision left unanswered or did not ask.
type Settle struct {
	State     map[string]any
	Questions map[string]agentloop.Question
	Read      func(ctx context.Context, found map[string]agentloop.Decision) (Settled, error)
}

// Settled is what a run that settles its own line found the words ask for. Answers says that the
// words ask something that the run answers, and ThenPlan that a plan of the changes they ask for
// follows the answer.
type Settled struct {
	Answers  bool
	ThenPlan bool
}

// ErrUnasked is the end of an answer whose Settle found that the words ask for a change and nothing
// to answer. The answer showed and saved nothing.
var ErrUnasked = errors.New("question: the words ask for a change and no answer")

// Turn is an earlier question of the conversation and the answer it got. Withheld says the answer
// used a read the person may no longer make, so it is not given.
type Turn struct {
	Words    string `json:"words"`
	Answer   string `json:"answer,omitempty"`
	Withheld bool   `json:"withheld,omitempty"`
}

// Outcome is the answer given: its words with each link resolved, the items it links, and the
// blocks drawn beside it.
type Outcome struct {
	Answer string
	Items  []Item
	Blocks []going.BlockData
}

// Frames of the run's stream that an answer sends.
const (
	FrameStep    = "call"
	FrameText    = "text"
	FrameReplace = "replace"
	FrameBlock   = "block"
	FrameReply   = "reply"
)

// StepData is a step frame: one read or one computation, as it happens. A read shows one frame
// with State StepRunning when it starts (StartedStep), and one with State StepDone and the same
// Step and Call when it ends (EndedStep). A read held until the judgment that keeps it shows only its end. The end of a
// search that answered has Count, the number of its results, and Noun, the name of one of them;
// the end of a read that did not answer has Failed, which says so in a person's words.
type StepData struct {
	Label  string `json:"label"`
	Step   int    `json:"step,omitempty"`
	Call   int    `json:"call,omitempty"`
	State  string `json:"state,omitempty"`
	Count  *int   `json:"count,omitempty"`
	Noun   string `json:"noun,omitempty"`
	Failed string `json:"failed,omitempty"`
}

// The states of a read's step frame.
const (
	StepRunning = "running"
	StepDone    = "done"
)

// stepVerb is a verb that opens the label of a step: its base, as in "could not read", its past,
// which opens the label of a step that ended, and its running form, which opens the label of the
// step while it runs.
type stepVerb struct{ base, past, running string }

// stepVerbs are the verbs that may open the label of a step, a closed set: each label opens with
// the past of one of them, or with "Left out:", which is no step that runs.
var stepVerbs = []stepVerb{
	{"read", "Read", "Reading"}, {"search", "Searched", "Searching"}, {"count", "Counted", "Counting"},
	{"list", "Listed", "Listing"}, {"page", "Paged", "Paging"}, {"relay", "Relayed", "Relaying"},
	{"check", "Checked", "Checking"}, {"write", "Wrote", "Writing"}, {"take", "Took", "Taking"},
	{"find", "Found", "Finding"},
}

// pastOf answers the past of the verb base, which opens the label of a step that did it, and
// false where base is no verb of stepVerbs.
func pastOf(base string) (string, bool) {
	for _, verb := range stepVerbs {
		if verb.base == base {
			return verb.past, true
		}
	}
	return "", false
}

func labelVerb(label string) (stepVerb, string, bool) {
	past, rest, _ := strings.Cut(label, " ")
	for _, verb := range stepVerbs {
		if verb.past == past {
			return verb, rest, true
		}
	}
	return stepVerb{}, "", false
}

// RunningLabel answers label, the words of a step that ended, in the words of the same step while
// it runs: its first word, a verb in the past tense, in its running form ("Read DEMO-15" runs as
// "Reading DEMO-15"). It answers label and false where label opens with no verb of stepVerbs.
func RunningLabel(label string) (string, bool) {
	verb, rest, known := labelVerb(label)
	switch {
	case !known:
		return label, false
	case rest == "":
		return verb.running, true
	}
	return verb.running + " " + rest, true
}

func couldNot(label string) string {
	if verb, rest, known := labelVerb(label); known && rest != "" {
		return "could not " + verb.base + " " + rest
	}
	return "could not finish “" + label + "”"
}

// StartedStep is the frame of the start of a read labelled label, as step and call. It shows the
// read in the present tense (RunningLabel) until the frame of its end (EndedStep) shows label.
func StartedStep(label string, step, call int) StepData {
	running, _ := RunningLabel(label)
	return StepData{Label: running, Step: step, Call: call, State: StepRunning}
}

// EndedStep is the frame of the end of a read labelled label, as step and call, that answered
// read. A read that did not answer says why, in the words the answer is told, after its label's
// verb; a search that answered counts the items of its answer as hits.
func EndedStep(label string, step, call int, read Read) StepData {
	data := StepData{Label: label, Step: step, Call: call, State: StepDone}
	if why := unreadWhy(read); why != "" {
		failed := couldNot(label)
		data.Failed = strings.ToUpper(failed[:1]) + failed[1:] + ": " + why
		return data
	}
	var hits struct {
		Items []json.RawMessage `json:"items"`
	}
	if strings.HasPrefix(label, "Searched ") && json.Unmarshal(read.Body, &hits) == nil && hits.Items != nil {
		count := len(hits.Items)
		data.Count, data.Noun = &count, "hit"
	}
	return data
}

// TextData is a piece of the answer as the model writes it.
type TextData struct {
	Text string `json:"text"`
}

// ReplaceData is a replace frame: it takes back the words shown for this answer. Blocks is true
// when it takes back the blocks shown for it as well, which a run that starts again does.
type ReplaceData struct {
	Blocks bool `json:"blocks,omitempty"`
}

// ReplyData is the whole answer, with each link resolved, and the items it links. Then is "plan"
// when a plan of the changes the same words ask for comes after it in the run.
type ReplyData struct {
	Text  string `json:"text"`
	Items []Item `json:"items"`
	Then  string `json:"then,omitempty"`
}

// ThenPlan is ReplyData's Then for an answer that a plan follows.
const ThenPlan = "plan"

// ErrNoWords is a writer that answered nothing.
var ErrNoWords = errors.New("question: the model wrote no answer")

// Answer reads what the question needs and writes the answer, streaming it into the run.
func Answer(ctx context.Context, run Run, request Request) (Outcome, error) {
	a := newAnswer(run, request)
	if err := a.gather(ctx); err != nil {
		return Outcome{}, err
	}
	return a.write(ctx)
}
