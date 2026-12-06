package texts

import "strings"

// This file holds the records of the parts that a start puts before a task (supervise's
// Delivery.message joins them in front of the task with InFront, or with InFrontOfWords in front of
// a task no record drew, an operator's or one an earlier release queued, each a task of its own
// kind).

// RelaunchNoteRecord is what the last let-go of a claim's process ended, in front of a task or
// alone (supervise's RelaunchNote).
type RelaunchNoteRecord struct {
	TaskHead
	RelaunchFacts
}

// CutTurnNoteRecord is the note in front of a task that a let-go took back from a turn its process
// could not finish (supervise's CutTurnNote). dispatch://INFRA-3353's R2 keeps the note word
// for word, so the note is its Kept sentence and its cause is no field of its own: the sentence
// names it. Death, TestDatabaseCounted and LargeFiles are the claim's record's, as a relaunch note
// states them (RelaunchFacts), where that record is of a death the daemon tells in plain words
// (LargeFiles for either disk eviction: dispatch://INFRA-1117 R9, kept by dispatch://INFRA-3686 R8).
type CutTurnNoteRecord struct {
	TaskHead
	Death               string `json:"death,omitempty"`
	TestDatabaseCounted bool   `json:"test_database_counted,omitempty"`
	LargeFiles          string `json:"large_files,omitempty"`
	// Cause is why the process ended, in the claim's record's words (supervise.EndedWork.Cause),
	// empty where the record names no cause.
	Cause string `json:"-"`
}

// Kept is the cut-turn note, word for word as dispatch://INFRA-3353's R2 keeps it.
func (r CutTurnNoteRecord) Kept() []string {
	because := "Your process ended, and the daemon recorded no cause for it."
	if r.Cause != "" {
		because = "Your process ended because " + r.Cause + "."
	}
	return []string{strings.Join([]string{
		"Your previous turn on this task was interrupted.",
		because,
		"Your tool calls in flight were never answered.",
		"The daemon has no report of the background work of that turn.",
		"So the subagents and background jobs of that turn are gone.",
		"Every other subagent and background job that you started in that process is gone too.",
		"No result of that work will come to you.",
		"Your transcript does not say so.",
		"Before you do any of that work again, check what it already did.",
		"Then continue the task.",
	}, " ")}
}

// AbandonedSessionNoteRecord is the note in front of the first prompt of the session that
// replaced a session the claim abandoned (supervise's AbandonedSessionNote): the session left behind,
// why, in the words the claim recorded, and the issue's branch, which outlives the session (no
// branch for the controller, which works no checkout). OfAnotherAgent is a session that was
// another agent's than the one the claim records now, of an earlier step (supervise's
// AbandonedSession.OfAnotherAgent): the agent it is told to is new on its step, and nothing of that
// session is its own. An earlier release said so in a sentence of its own; what that agent does
// on it is its role prompt's. The controller is never told it.
type AbandonedSessionNoteRecord struct {
	TaskHead
	Session        string `json:"session"`
	OfAnotherAgent bool   `json:"of_another_agent,omitempty"`
	Why            string `json:"why"`
	Branch         string `json:"branch,omitempty"`
}

// OutOfMemoryReason is the reason Kubernetes gives for a container it ended because the pod ran
// out of memory.
const OutOfMemoryReason = "OOMKilled"

// ToolsGuide is the part of the worker skill that says what work an issue pod does not run and
// where such work goes: the guide an out-of-memory note points its reader to
// (OutOfMemoryNoteRecord.ReadBeforeHeavyWork).
const ToolsGuide = "skill://legion-worker/references/tools.md"

// OutOfMemoryNoteRecord is the note in front of a task whose turn ended when its pod ran out of
// memory (NewOutOfMemoryNote): the reason Kubernetes ended the container that runs every
// role of the issue, and the guide to read before running heavy work again (ReadBeforeHeavyWork,
// ToolsGuide). dispatch://INFRA-1229's R2 has the role get, with its task, a note that its pod ran
// out of memory and a pointer to that guide, as an earlier release's note said ("read
// skill://legion-worker/references/tools.md before you run such work again"), and R8 of
// dispatch://INFRA-3686 keeps the pointer as a field. The note names no reason where the relaunch
// note in front of it already says the pod ran out of memory, in its cause's plain sentence that
// names the `roles` container's memory limit (death: memory_limit; supervise's OutOfMemoryNote),
// so the task says it once (dispatch://INFRA-1117 R9).
type OutOfMemoryNoteRecord struct {
	TaskHead
	Reason              string `json:"reason,omitempty"`
	ReadBeforeHeavyWork string `json:"read_before_heavy_work"`
}

// NewOutOfMemoryNote is the out-of-memory note of issue, which has no other input.
func NewOutOfMemoryNote(issue string) OutOfMemoryNoteRecord {
	return OutOfMemoryNoteRecord{TaskHead: TaskHead{Kind: OutOfMemoryNote, Issue: issue}, Reason: OutOfMemoryReason, ReadBeforeHeavyWork: ToolsGuide}
}

// ProviderErrorNoteRecord is the note in front of a task that a provider error took back
// (supervise's ProviderErrorNote): the HTTP status the provider answered, absent where it
// answered none, and Oh My Pi's class of the error where it is one the daemon names (Code:
// cost_cap, the session's cost cap, which a person raises; cyber_policy, OpenAI's refusal of the
// session's content, after which the task goes again to the same session, whose next run Oh My
// Pi serves on the next model of its chain that is not cooling; no_route, no model the session
// may use can serve its turn, so the run sent no request, which clears when the usage that held
// the models back resets or a person raises the effort cap).
type ProviderErrorNoteRecord struct {
	TaskHead
	HTTPStatus int    `json:"http_status,omitempty"`
	Code       string `json:"code,omitempty"`
}

// SentAgainNoteRecord is the note in front of a task that a death the daemon judged of the
// claim's process took back, sent again to that same process after a read found it running
// (supervise's SentAgainNote): the daemon read the process as ended (ReadAs) and it runs on
// (Process), so the task comes again with nothing of a cause or a turn cut off. An earlier release's sentence
// said so ("This task is sent to you again because the daemon wrongly read your process as
// ended; your process did not end"); what the agent does on it, carry on from where its
// conversation stands, is its role prompt's.
type SentAgainNoteRecord struct {
	TaskHead
	ReadAs  string `json:"read_as"`
	Process string `json:"process"`
}

// BranchStartNoteRecord is the note in front of a task of a next change whose send started the
// working copy every role of the issue shares at the issue's branch (supervise's BranchStartNote,
// Delivery.StartAt): the branch, and, where the start moved the working copy, the commit it moved
// from and the commit it moved to, the head of the branch after the merge (MovedFrom, MovedTo);
// and, where the base on origin holds commits the branch does not hold, that base (Base, with
// BaseAhead). What the worker does about a base ahead, before its task, is its prompt's
// (go/worker-common.md). A start that moved nothing and found the branch level with its base puts
// no note in front of the task.
type BranchStartNoteRecord struct {
	TaskHead
	Branch    string `json:"branch"`
	MovedFrom string `json:"moved_from,omitempty"`
	MovedTo   string `json:"moved_to,omitempty"`
	Base      string `json:"base,omitempty"`
	BaseAhead bool   `json:"base_ahead,omitempty"`
}

// The words of a sent-again note: the daemon read the process as ended (SentAgainNoteRecord.ReadAs),
// and the process runs on (SentAgainNoteRecord.Process).
const (
	ReadAsEnded    = "ended"
	ProcessRunning = "running"
)

// NewSentAgainNote is the sent-again note of issue, which has no other input.
func NewSentAgainNote(issue string) SentAgainNoteRecord {
	return SentAgainNoteRecord{TaskHead: TaskHead{Kind: SentAgainNote, Issue: issue}, ReadAs: ReadAsEnded, Process: ProcessRunning}
}
