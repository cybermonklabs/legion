package supervise

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// RuntimeObservation is a process fact from the runtime's sweep. The claim is its locator's.
type RuntimeObservation struct{ Observation runtime.Observation }

// StreamHello is the shim connecting with this claim's boot token, resolved to its generation.
type StreamHello struct {
	Claim        claim.Token
	Generation   uint64
	AgentSecrets *AgentSecretsIdentity
}

// StreamTurnStart is the agent's turn starting. Oh My Pi's own agent_start carries no delivery id;
// only the shim's replay of one, answering a repeated prompt, does.
type StreamTurnStart struct {
	Claim      claim.Token
	DeliveryID string
}

// StreamTurnEnd is the agent's turn ending.
type StreamTurnEnd struct{ Claim claim.Token }

// ProjectReleaseCleared asks a claim to reconsider a send held by a project release that failed
// to start. The send rechecks the current holds.
type ProjectReleaseCleared struct{ Claim claim.Token }

// StreamToolStep is one tool call of the agent's turn beginning or ending, as the stream read
// the frame (stream.ToolStep): the only fact on the wire that says an agent mid-turn is still
// moving. It is what the claim's step record is built from (toolStepped), and it is no part of
// the machine's state: the record it writes goes through the store's own narrow call, never
// through a claim write.
//
// ArgsBytes is the length of the call's arguments as the start frame carried them and ArgsHash
// their fingerprint, both measured where the frame was read (stream.ToolStep), and both zero for
// an end, which carries no arguments. Their text reaches no queue of the daemon's and no record
// of it: it routinely holds a credential, and the record reaches every surface an operator reads
// (StepRecord). CallID is what pairs an end with its start, and the only thing that does; a
// frame that carries none is a step with no call to name (the Claude Code bridge writes one).
//
// ConnSequence is the registration sequence of the connection the frame arrived on
// (runtime.Conn.Sequence), as StreamLateRefusal carries it. A frame that arrived on a connection
// the claim has since replaced is evidence of what the agent was doing and none at all of what
// it is doing now, so it records its call and does not move the claim's last-step time.
type StreamToolStep struct {
	Claim        claim.Token
	Tool         string
	CallID       string
	ArgsBytes    int
	ArgsHash     string
	End          bool
	ConnSequence uint64
}

// StreamAnswered is the agent's model answering, as the stream read the frame (stream.Answered):
// Model is `<provider>/<model>`, or the model alone when the frame named no provider, or empty for
// an answer whose model no store can keep (stream.Answered). It is what the claim's last answer is
// built from (answered, LastAnswer), and it is no part of the claim the store holds: a record of a
// step reads it from memory, and a restarted daemon knows no model until the agent answers again.
// Generation is the launch whose connection read the frame (stream.Answered).
type StreamAnswered struct {
	Claim      claim.Token
	Model      string
	Generation uint64
}

// StreamPromptResult is Oh My Pi saying how one prompt's work ended (shimwire.PromptResult): the
// one frame that names the prompt a turn belonged to, where agent_start and agent_end name none.
// It arrives on the heels of the agent_end of the turn the prompt ran, so a turn that ends with
// the prompt's result still to come is a turn the prompt did not run: a background result's own,
// which is what wakes a settled session with background work on.
//
// AgentInvoked is false for a prompt that ran no turn at all — one a slash command or an
// extension answered locally — which is the definitive form of what the wait for the turn
// (TimerTurn) otherwise only times out on.
//
// Error is Oh My Pi's message for the failure, and Retryable, HTTPStatus, Provider, Model and Code
// the rest of its error object: Oh My Pi's own word for a failure that may succeed on a later try,
// the status of the provider request that failed (zero when it had none, as a content-filter
// refusal does), the provider and the model that request went to, and Oh My Pi's class of the
// failure (shimwire.PromptError.Code; empty when it gives none). The message is prose of the
// provider's and is never parsed; HTTPStatus and Code decide what such a failure means
// (providerErrored, classifyProviderError); Retryable and the provider are logged, and the model
// is named in the notice at providerErrorRunTold.
//
// Outcome is what the stream minted for a prompt that ran no turn (stream.PromptResult):
// runtime.OutcomeAgentBusy where the result's code said the agent is in a turn of its own, else
// runtime.OutcomeNoTurnRun. A result whose prompt ran a turn carries none: whether that turn ended
// in the provider's error is read from AgentInvoked and Error (providerErrored).
//
// TurnSequence is the sequence of the turn report that names the prompt's turn, 0 where none does
// (stream.PromptResult): the order of that turn's evidence against the claim's other reports
// (promptResulted, providerErrored).
//
// Generation is the launch the connection that read the result was registered for, as its hello
// names it; a result that names none (0) is read as the claim's own launch's. A task keeps its id
// across a death of its process, so a result of the dead process's prompt names the id the
// relaunched process is sent, and only the launch tells the two apart (fence).
type StreamPromptResult struct {
	Claim        claim.Token
	DeliveryID   string
	AgentInvoked bool
	Status       string
	Error        string
	Retryable    bool
	HTTPStatus   int
	Provider     string
	Model        string
	Code         string
	Outcome      runtime.Outcome
	TurnSequence uint64
	Generation   uint64
}

// StreamClosed is the claim's connection closing. It says nothing about the process by itself.
type StreamClosed struct{ Claim claim.Token }

// StreamLateRefusal is Oh My Pi refusing a prompt after it acknowledged it: a failed response for
// the same request, following the successful one; or refusing a prompt whose send's wait ran out
// before any answer came (Unanswered). Outcome is what the stream minted from the
// refusal's code (stream.PromptRefusalOutcome): runtime.OutcomeAgentBusy for the agent's answer
// that it is in a turn of its own, runtime.OutcomePromptRefused for any other code, and
// runtime.OutcomeUnrecognised for none. Error is the refusal's words, for the log and nothing else.
type StreamLateRefusal struct {
	Claim        claim.Token
	DeliveryID   string
	Error        string
	Outcome      runtime.Outcome
	Replayed     bool
	Unanswered   bool
	ConnSequence uint64
	Request      string
}

// PromptAcked is a send's prompt acknowledged, posted by the send's own goroutine. What that prompt
// carried to the agent of news of the approved design is the copy of the shim's record of the
// pending id (creditNews), read where the acknowledgement is decided (acked): the fence passes
// only an acknowledgement of the pending id (fenceOutcome), and the shim answers every prompt of
// that id after the first from its record.
// Its send is the attempt that posted it: a task keeps its delivery id across its sends, so only
// the attempt tells a forgotten send's outcome from a newer one's (fenceOutcome).
// Request is the request id the prompt went out under (runtime.Conn.Prompt), which a late refusal
// of this prompt names (Machine.prompts).
type PromptAcked struct {
	Claim      claim.Token
	Generation uint64
	DeliveryID string
	Request    string
	send       *sending
}

// PromptRefused is a send's prompt refused, or lost to the transport, posted by the send's own
// goroutine. Request and send are as on PromptAcked.
type PromptRefused struct {
	Claim      claim.Token
	Generation uint64
	DeliveryID string
	Request    string
	Err        error
	send       *sending
}

// TimerKind names the waits a machine times.
type TimerKind string

const (
	// TimerBoot is the boot observation interval: an unregistered process is probed.
	TimerBoot TimerKind = "boot"
	// TimerRegistration is the registration deadline, which runs until the agent is ready: a live
	// process whose agent never registered, or registered and never said it was ready, is retired.
	TimerRegistration TimerKind = "registration"
	// TimerTurn is the wait for the turn an outstanding prompt, acknowledged or held, should start.
	TimerTurn TimerKind = "turn"
	// TimerProbe is the re-probe of an uncertain process.
	TimerProbe TimerKind = "probe"
	// TimerSuspend is the held suspension's timer (holdSuspension): the stop timeout of its wait for
	// the agent's turn, and the retry of a stop that failed.
	TimerSuspend TimerKind = "suspend"
	// TimerRelaunch is the retry of a relaunch left waiting with no process (relaunchLater): one whose
	// lifecycle check failed with no cleanup reserved, a launch whose write failed, or a request's
	// revive the window after a refused claim write held back (reviveAfterWindow). The claim waits
	// launching with no process until it fires.
	TimerRelaunch TimerKind = "relaunch"
	// TimerWake is the let-out of the place the wake pacing holds a launch in (reserveWake,
	// bindWake): the pacer's release of that place fires it, and the launch runs when it does
	// (wakeNow). A claim with no process of its own waits launching with none until then; one whose
	// process still runs waits exactly as the wake found it.
	TimerWake TimerKind = "wake"
	// TimerPromptRetry is the wait before a task a provider error took back is sent to the same
	// session again (promptRetryDelay), armed on that task's own delivery id.
	TimerPromptRetry TimerKind = "prompt_retry"
	// TimerPause is the gate's own stop of a claim whose launch it held while the project is paused
	// (pauseGate, pauseStopDue): armed at once by the decision that held the launch, so the stop is
	// the claim's next decision, and again at the probe interval when that stop fails. A claim with
	// no process of its own waits launching until it fires; one whose process runs waits as the
	// gate found it.
	TimerPause TimerKind = "pause"
	// TimerPodStart is the grant of its issue pod's start to a launch parked at the pod's gate
	// (askPod): no wait of the clock's, but the gate's grant, posted to the machine as a timer's
	// firing is (podHold.notify, fire). The launch asks the runtime for its process when it fires
	// (podStartDue). The claim waits launching with no process until then, and whatever drops the
	// parked launch's wake takes its start out of the gate at the end of that decision, naming
	// that end, and disarms it (endPodPark).
	TimerPodStart TimerKind = "pod_start"
	// TimerReread is the next try of the read of the claim's row after a refused claim write
	// whose read failed or found no row (settleRefusal): until a read lands, the machine decides
	// nothing, and this timer tries the read at each probe interval (awaitRead). It is decided
	// before the table is read (handle), so its rows are named ignores: a read that lands builds
	// the machine again and disarms it with every other timer.
	TimerReread TimerKind = "reread"
	// TimerWindowEnd is the end of the window after a refused claim write
	// (Machine.writesWaitUntil), armed at the end of a decision in that window that left a claim
	// write owed (armWindowEnd). What that decision does outside the machine and its durable report
	// wait on the owed write (owedClaimWrite.after, owedClaimWrite.reports), and a decision that
	// let the claim's process go is followed by no other event of the claim's. Its decision is the
	// repair at the head of every decision (repair) and nothing more (handle), so its rows are
	// named ignores.
	TimerWindowEnd TimerKind = "window_end"
	// TimerRestoredResult is the bound of a confirmation in doubt that no send or prompt of this
	// machine's own can settle (Machine.restoredDoubt): a confirmation the machine was built over
	// from the store with no result of its prompt recorded, one the question a restart leaves made
	// on the agent's word (confirmByQuestion), or one a turn took for a prompt whose frame was
	// written and never answered (turnByUnansweredPrompt). It is armed on that delivery's id at the
	// end of a decision that leaves the claim ready or idle with a shim connected
	// (armRestoredResult), due the later of Timeouts.RPC after the first such decision and the end
	// of the write window (Machine.writesWaitUntil), and a turn that starts counts it again from
	// that turn's end (startTurn). Its firing waits no longer for the task's own result: the task is
	// taken back and goes out again (restoredResultDue, ResentInDoubtLine).
	TimerRestoredResult TimerKind = "restored_result"
)

// Timer is a timer the machine armed, firing.
type Timer struct {
	Claim      claim.Token
	Kind       TimerKind
	Generation uint64
	Seq        uint64
	DeliveryID string
}

// StalePlugin is a re-adopted claim found still speaking a plugin contract this daemon does not,
// posted once at boot for every restored claim in that state (refreshStalePlugins in
// internal/daemon), before any of them is relaunched, and again at every orphan sweep for a claim
// still live whose contract still differs: the sweep is the one periodic pass that already reads
// every claim, so a relaunch the tree lifecycle or the store refuses — which leaves the claim
// live, its contract unchanged, and nothing else re-tried — rides that same pass rather than a
// timer of its own; without the sweep's re-post the claim would stay stale for the rest of the
// daemon's life. Trigger says which pass posted it — "boot" or "sweep" — for the log line the
// relaunch writes; a claim still launching is left to its own registration, which decides the
// comparison the moment it arrives.
type StalePlugin struct {
	Claim   claim.Token
	Trigger string
	Credit  *RefreshCredit
}

// RecordedDeath is a restored claim whose stored record says the end of the process it records is
// decided: the daemon before this one judged that process gone and decided its end
// (Claim.DeathCharged) — charged its death, or found its pod ended from outside it and charged
// nothing (endedFromOutside) — and the relaunch that end raised lived in that daemon's memory
// alone, a wake the pacing parked, so a restart lost it. The boot raises it once for every such
// claim, charged as the end was (relaunchRecordedDeath), beside the unfinished launches it
// relaunches (internal/daemon's launchUnfinished), so that relaunch enters the restart's own wave
// rather than waiting for the runtime to report the death again (dispatch://INFRA-5472). That
// report needs the pod's launcher to reconnect when the pod lives on — a roles container that
// restarted — which is a probe interval after boot, by which time the boot's wave holds the
// pacing and a relaunch raised then goes in behind all of it. Generation is the claim's
// generation as the boot read it, so a claim a launch has moved on since is decided nothing
// (relaunchRecordedDeath).
//
// Place is the place the boot took for that relaunch in the wake pacing, as RequestSpawn.Place is
// for an unfinished launch: the boot places both in one pass, the relaunch of a charged death in
// the pacing's first queue and that of an end from outside the pod in the second (WakeQueue,
// dispatch://INFRA-5682 R2), and each queue's places in the order their claims' work was owed.
// nil is a replay the gate joins a place for itself. A place the replay does not take up is given
// up as its decision ends (Machine.handle).
type RecordedDeath struct {
	Claim      claim.Token
	Generation uint64
	Place      *wakepace.Place
}

// StallBackstop is the daemon's stall backstop reaching this claim: the orphan sweep found it in
// a turn whose recorded last step (StepRecord) is older than its role's backstop bound, and the
// daemon ends that turn itself (internal/daemon's backstopStalledTurns, INFRA-1274's R5). The
// sweep posts it at every tick that finds the claim still stalled, so a stop the runtime refuses
// is tried again without a timer of its own, exactly as StalePlugin is re-posted.
//
// Bound is the role's bound (config.Config.StallBackstopFor), which the machine measures the
// claim's own record against before it acts: the sweep read the claims before this decision is
// taken, and a claim whose record moved in between is one whose agent is moving. Deadline is the
// moment the daemon decided it would wait no longer — that record's last step plus Bound — which
// is already past when the sweep posts. The request carries it rather than waiting for the turn
// to end, as a suspension held for a turn does (holdSuspension): the turn this exists for is one
// that never ends. Step is the record the sweep read, the store's own: the machine judges the
// moment from its own two sources (backstopStalledTurn) and reports this record to the daemon
// when it acts, because the claim a machine holds carries the record as it stood when that
// machine was built and the owner's notice must name the call the agent is actually in.
type StallBackstop struct {
	Claim    claim.Token
	Bound    time.Duration
	Deadline time.Time
	Step     StepRecord
}

// ReviewHeadMoved is a review role's process launched for a head other than the one Deps.ReviewHead
// answers now: the task pull request head of the step its agent runs, or the issue pull request's
// head where its agent runs no step. Its launch's spec records that head
// (runtime.SpawnSpec.ReviewHead), which stays unchanged while the process runs. The machine posts
// it to itself (raiseReviewRelaunch) where a send to the review role,
// a message the daemon holds for it (ReviewHeadHolds) or the end of its turn (reviewTurnEnded)
// finds the two heads apart, and the row replaces the process at that head as a stale plugin's is
// replaced, on the same session: the launch's spec is built again, reading the record's head.
// Generation is the launch it was raised over, Head the record's head it read, and Turn whether it
// was raised at the end of a turn that process ran, whose next process is told of it whatever that
// turn left running (endReviewTurn).
type ReviewHeadMoved struct {
	Claim      claim.Token
	Generation uint64
	Head       string
	Turn       bool
}

// TurnPastBound is the controller keeper's word that the project controller's turn has been open
// longer than its bound (`controller_turn_bound_minutes`, internal/daemon's controllerKeeper,
// dispatch://INFRA-2045 R2): the daemon ends that launch as its stall backstop ends a stalled turn
// (replaceProcess), whether or not steps still arrive in the turn, since a turn that kept making
// steps for hours and never ended is what the stall backstop, which measures silence, cannot see.
// The keeper posts it at every look that finds the turn still open past the bound, so a stop the
// runtime refuses is tried again without a timer of its own, as StallBackstop is re-posted.
//
// Bound is the bound the turn passed, and TurnStart the start of the turn the keeper read
// (Claim.LastTurnStart): the machine acts only on that same turn, still open and still past the
// bound when the decision runs (turnPastBound), because a turn that ended and a new one that began
// since the keeper's read are the controller working.
type TurnPastBound struct {
	Claim     claim.Token
	Bound     time.Duration
	TurnStart time.Time
}

// PodUpdateOpen opens, or keeps open, an update round over this claim: the process holding it is
// about to be replaced, and the role is asked first to do the steps of its update message
// (UpdateTask) and answer ready_for_update. Round is the round's identity and kind in one string
// (Claim.UpdateRound), Reasons the drift the daemon read of the pod it runs in, and Repository
// the repository that pod was built from, whatever drift opened the round, the zero Repository
// where the pod named none (Claim.UpdateRepository).
//
// The daemon's sweep posts it to every claim of the round at every tick while the round is open,
// so the action is idempotent: the first post of a round records the round, its reasons, its
// repository and its clock, and each later post of the same round changes nothing. The round's
// terms are fixed when it opens, so the ask a role reads and the record an operator reads name
// the same reasons. The machine asks the role nothing: the sweep enqueues the round's ask to the
// role's own Envoy topic (record.UpdateAsk), and the outbox marks it on the claim once it reached
// a session (Machine.PublishUpdateAsk).
//
// Restate is the one exception to the fixed terms: the daemon's first reading since its boot of a
// round an older daemon opened, which goes on over drift that breaks the pod, writes the reasons
// of the round the claim records again (internal/daemon's restateRoundReasons, dispatch://INFRA-4754
// R1), so they carry the marker of a drift that breaks (runtime.BreakingDrift). It moves nothing
// else, the repository included, and opens nothing on a claim that records another round or none.
type PodUpdateOpen struct {
	Claim      claim.Token
	Round      string
	Reasons    string
	Repository ghrepo.Repository
	Restate    bool
}

// UpdateTask is the text a pod's update round asks each role with. round is the round, which the
// role answers with. reasons is what the daemon found, as Claim.UpdateReasons holds it. endsAt is
// the moment the round ends at the latest: the round's recorded opening (Claim.UpdateOpenedAt)
// plus pod_update_grace_minutes. The sweep (internal/daemon) builds the text from the round's
// record, so the text names one moment for every role of the round, and the text rides
// record.UpdateAsk to the role's own Envoy topic. That message can arrive in the middle of a
// turn, so the text tells the role to act now rather than after the turn.
//
// The text names the round's own id, and the role passes it back in its answer
// (PodUpdateSignalled): an answer counts only for the round whose ask the role read, so the id
// in the role's hand is what says which round it is answering. A role that reads this ask while
// a later round has already replaced it names the round it read, and is refused rather than
// counted for the round it never saw (podUpdateSignalled).
//
// An answer from every role brings the round's end forward only while no role reports background
// work: before endsAt the round ends once every role it asks has answered, no role is in a turn,
// and no role with a process in the round's pod has an activity report that names a subagent or a
// background job that runs, or no report since its last turn started. internal/daemon's
// roundEnd.holding is the one statement of that rule. No answer, no turn and no background work
// holds the pod past endsAt, so the text names that moment and what goes with the pod then: the
// turn in progress, each subagent, each background job and each named service that still runs,
// each commit and each file the role did not push, the pod's test database and its caches. A
// named service is in no activity report, so it holds nothing and goes with the pod.
//
// So the text gives five steps, in this order (dispatch://INFRA-4203 R2): push, let each subagent
// and each background job the role started finish or stop it and push what it made, put code and
// scripts on the issue's branch and every other file it wants to keep on the issue in Dispatch
// (text to be found by search as a Markdown document), with a file larger than 25 MiB, the most
// Dispatch takes for any file, in the storage the deployment names, linked from Dispatch, answer,
// and end the turn. The push comes first, so a job that outlives endsAt never keeps a role from
// pushing its own commits. The answer comes after the work, so a role that follows the steps
// answers with nothing of its own running. A role whose work finishes after its answer pushes what
// that work made and answers again with the same round, which podUpdateSignalled records in place
// of the first answer. One round sends the same preservation instructions to every role.
//
// The step to answer is the one step a role can be unable to do: the op list its `legion` tool
// holds is a closed enum compiled into its plugin, and a plugin below PodUpdateContract has no
// ready_for_update in it. Such a role is told to do the first three steps all the same, because
// its round ends at endsAt whatever it does.
//
// Only the role's own push keeps its work: the daemon saves nothing of the disk before the pod
// goes, so the text says that work not pushed before the pod goes is lost. The daemon reads the
// workspace before it replaces the pod, and a read that finds work that no branch or tag on
// origin holds, or that fails, ends the round with no replacement and keeps the pod (R7 of
// #5285, internal/daemon's roundKeeps), so the text says that a round can end with
// no replacement and the pod then stays, and says that the pod goes whatever runs in it only of a
// replacement the daemon makes. That keep has one exception, and the text names it where it holds
// (GPT-6.1 Sol's non-blocking point on #5285 at 0259f8af): a round over a drift that breaks the
// pod (runtime.Breaks: its recorded reasons open on runtime.BreakingDrift, which a reason of a
// kind runtime.DriftDeclarations declares breaks carries, the pod's service account, its exchange
// identity where a launch is refused and its repository among them) replaces the pod
// whatever the read finds and tells the issue's architect what it took, so its ask promises no
// keep. A pod whose disk is a kept volume that the issue's next pod mounts is no exception: R7
// keeps it as it keeps any other pod, so the text says that the keep holds there too.
//
// The text is built in pieces, and reasons goes in a piece of its own. A reason is the JSON the
// daemon read of a pod (internal/runtime/sandbox's shapeValue), so a reason can hold a quote
// character. A value put between two constant pieces that both hold that same quote reads as the
// end of a quoted word of the text around it (CodeQL go/unsafe-quoting). The sentence that holds
// reasons has no quote character in it, and the sentences on each side of it are pieces of their
// own.
//
// Another agent reads it, so it follows ASD-STE100: one instruction per sentence, active voice,
// and no word that has a second reading.
func UpdateTask(round, reasons string, endsAt time.Time) string {
	ends := endsAt.UTC().Format(time.RFC3339)
	read := "When the round ends, the daemon reads the workspace on the pod's disk before it replaces the pod. " +
		"If the read finds work that no branch or tag on origin holds, or the read fails, the daemon does not replace the pod: " +
		"the round ends with no replacement, the pod and its disk stay, and every role keeps working in the pod on its old image and settings. " +
		"This is also true when the pod's disk is a volume that the next pod of this issue mounts. " +
		"If the read finds no such work, the daemon replaces the pod. It deletes the pod and the disk, unless the disk is a volume that the next pod of this issue mounts."
	held := "The daemon holds your next task until your process runs again, or until the round ends with no replacement."
	if runtime.Breaks(reasons) {
		read = "This round is over a change that stops each role from working in this pod. So when the round ends, the daemon replaces the pod whatever the workspace holds. " +
			"Before it replaces the pod, the daemon reads the workspace on the pod's disk. If the read finds work that no branch or tag on origin holds, or the read fails, the daemon tells the issue's architect what the read found. " +
			"The daemon deletes the pod and the disk, unless the disk is a volume that the next pod of this issue mounts."
		held = "The daemon holds your next task until your process runs again."
	}
	return "The daemon must replace the pod that runs this issue's roles. " +
		fmt.Sprintf("The reasons are: %s.", reasons) +
		fmt.Sprintf(`

The round is %[1]s. The round ends at %[2]s (UTC). %[3]s The disk holds your workspace. Only your own push keeps your work. Work that you do not push before the pod goes is lost.

If every role answers, the round can end before that moment. It then ends once each role's last report names no subagent and no background job that runs, and no role is in a turn. Your plugin sends that report at the end of each turn. If a role does not answer, the round still ends at %[2]s. A turn in progress does not delay that moment. A subagent or a background job that runs does not delay it either: when the daemon replaces the pod, the pod goes, whatever runs in it.

This message can arrive while you are in a turn. Do these five steps, in this order:

1. Push every commit that you want to keep to this issue's branch.
2. Let each subagent and each background job that you started finish. Stop one that cannot finish before %[2]s. Then commit and push what it made.
3. Put code and scripts on this issue's branch. Attach every other file that you want to keep to this issue in Dispatch. Put text that someone must find by search in a Markdown document, because search reads no other file. Put a file larger than 25 MiB in the storage that the deployment names, because Dispatch keeps no file of that size. Then link it from Dispatch.
4. Call the `+"`legion`"+` tool with op: "ready_for_update" and round: "%[1]s".
5. End your turn.

If a subagent or a background job finishes after you answer, commit and push what it made. Then call `+"`ready_for_update`"+` again with round: "%[1]s" before you end that turn.

A service that you started with a name is not in the report. It does not delay the round, and it goes with the pod.

If your `+"`legion`"+` tool has no "ready_for_update" operation, do steps 1, 2 and 3 now. Then end your turn. The round ends at %[2]s whatever you do.

These things go with the pod when the daemon replaces it:

- The turn that is in progress.
- Each subagent, each background job and each named service that still runs.
- Each commit and each file that you did not push.
- The pod's test database.
- The pod's caches.

The daemon starts your process again on the new pod, in this same session. %[4]s Do not start new work now.`, round, ends, read, held)
}

// PodUpdateEnded is the update round over for this claim: every update_* field goes, the task the
// round held back is released, and nothing is relaunched for it. A pod's round: the pod it was
// opened over is gone — replaced by the round itself, replaced under it, or gone for a failure of
// its own — and each role comes back on its own session through the displaced path; or the round
// kept the pod, because the read of its workspace found work that no branch or tag on origin
// holds or could not be made (R7 of #5285, internal/daemon's keepPodForRound),
// and each role works on in that pod; or the round was found open at the daemon's boot over drift
// the pod's roles keep working under, and each role goes on in the pod it is in with the task the
// round held (internal/daemon's endRoundOverDrainingDrift); or the project release leaves the pod,
// with its disk, for an operator and takes every claim of the pod out of its round, a claim of its
// stop set there only after it asks an operator's hold of that claim, so the task the round held
// goes to no role the release is stopping (internal/daemon's projectReleaser.hold). A plugin
// round an earlier daemon left on the claim: no daemon on this release opens one, since the
// stale-plugin lane relaunches a stale process rather than asking its worker anything
// (refreshPlugin), and a claim found in one is taken out of it and left to that lane. A claim in
// no round at all is decided nothing by this event.
type PodUpdateEnded struct {
	Claim claim.Token
	Round string
}

// RoundHoldReleased follows an acknowledged durable release. A delayed event cannot release
// another operation's preparation, including one on the same incarnation.
type RoundHoldReleased struct {
	Claim claim.Token
	Hold  PodReplacementHold
}

// PodUpdateSignalled is the worker's answer to the round's ask (api's claims/ready-for-update):
// it has pushed everything it wants kept, and the process holding this claim may now be replaced.
// Round is the round the worker answers for, which the ask it read named (UpdateTask): an answer
// counts only for the round the claim stands in, and one naming any other round is refused
// (podUpdateSignalled). Head is the commit it reports as the head of its issue branch at origin,
// "" when the branch is not there — a planner step that runs before the branch's first push — and
// is the worker's word, which nothing verifies. Generation and Session are the claim it says it
// holds, as every agent request carries them.
type PodUpdateSignalled struct {
	Claim      claim.Token
	Generation uint64
	Session    string
	Round      string
	Head       string
}

// RequestSpawn launches a queued claim.
type RequestSpawn struct {
	Claim       claim.Token
	Exempt      bool
	Start       StartWork
	Readmission Readmission
	Unfinished  bool
	Place       *wakepace.Place
}

// RequestRegister is the agent's registration, already authenticated by its boot token: the
// session it became, the transcript it persists, and the hash of the secret it is being issued.
// The machine persists all three before Handle returns.
type RequestRegister struct {
	Claim          claim.Token
	Generation     uint64
	Session        string
	SessionFile    string
	CapabilityHash []byte
	PluginContract int
}

// RequestReady is the agent saying it can be prompted.
type RequestReady struct {
	Claim      claim.Token
	Generation uint64
	Session    string
}

// RequestSuspend stops the claim's process and keeps its session. Reason is why, for the line the
// suspension logs; By is who asks, which the suspended claim records (Claim.SuspendedBy) and every
// suspension must name. For a daemon suspension, Deadline, when set, stops a hold at that moment
// when its turn has not ended (holdSuspension); without one, the hold waits for the turn's end. A
// suspension that holds (By.Holds: the operator's or the controller's) always uses the stop
// timeout from its arrival, whatever Deadline says.
//
// NeverHold is a suspension that may not be held: one a caller posts only because it read the
// claim in no turn, and whose refusal it reports to its own caller as nothing having happened. A
// claim whose state moved under it — into a turn (holdSuspension), or into a launch that has not
// registered (holdSuspendUntilReady) — refuses it with a *RefusedError naming that state, and
// records nothing: no hold, no timer, no write. Without it the hold would stop the agent at the
// turn's end, behind an answer that told the caller its request did nothing (api's freshSession).
// Every other suspension leaves it false and is held as above: the outbox retries its rows until
// the claim answers nil, and `legion claims suspend` waits the hold out.
//
// Pause is the project pause this suspension stops the claim for (store.Pause.ID, decision 4 of
// dispatch://INFRA-3759's plan), 0 for a suspension of no pause. It is set by the daemon's
// `pause_stop` row and by the gate's own stop of a launch it held (pauseStopDue), only with By
// SuspendedByReleased — any other source with a pause, or a negative id, is refused
// (suspendRequest). A suspension that carries one ends in the pause's stop transaction rather than
// the plain claim write (Deps.PauseStopped, suspendedFor), and a hold of one is the pause's: kept
// across a start while its pause is open (StartedBy), and dropped at the start of the claim's next
// decision once that pause has ended (dropEndedPauseHold), the resume's event (ResumePause) among
// them. A request of the operator or the controller that takes a pause's hold over clears its
// Pause (holdSuspension).
//
// Asked means a person's or the controller's route originated this suspension: directly, or as
// part of a request they made. It is set by the operator's suspendEvent and the controller's
// suspendAgent. A suspension the daemon decides is not asked, whatever source it names: a boot's
// session-conflict suspension sends SuspendedByOperator and is the daemon's own. An asked
// suspension's claim write is the one the window after a refused write does not hold back
// (withheld): the asker is told the end was made or why it was not, and no answer of theirs
// waits on a probe interval. False, the default, is the safe side: a caller that never set it is
// paced as every decision of the daemon's own is.
type RequestSuspend struct {
	Claim          claim.Token
	Reason         string
	By             SuspendSource
	Deadline       time.Time
	NeverHold      bool
	Pause          int64
	Asked          bool
	StepSuspend    bool
	sessionNotHeld bool
}

// SuspendSessionNotHeld is the operator's suspension of claim token for reason, sent by one that
// read that the claim records a session name it does not hold (RequestSuspend.sessionNotHeld):
// the boot's suspension of such a claim (internal/daemon's suspendSessionConflicts), its one
// caller.
func SuspendSessionNotHeld(token claim.Token, reason string) RequestSuspend {
	return RequestSuspend{Claim: token, Reason: reason, By: SuspendedByOperator, sessionNotHeld: true}
}

// RequestResume starts a suspended agent again in the session its claim records. By is who asks,
// and every resume names it (askedBy): SuspendedByOperator for the operator, through its own
// resume and its fresh session (api's resumeEvent, freshSession), whose resume lifts every
// suspension, whoever placed it; and SuspendedByController for the project's controller, through
// its own `legion` tool (api's resumeAgent), whose resume lifts every suspension but the
// operator's own and is refused that one (Claim.HeldAgainst: ErrOperatorHolds), since the
// controller does not undo a decision of the operator's. The wake pacing reads it too: the
// operator's resume is one a person waits on and is let through unpaced, and the controller's
// takes its turn in it (exemptWake).
type RequestResume struct {
	Claim claim.Token
	By    SuspendSource
}

// ResumePause is the daemon's word, posted to every machine of its project once a resume of the
// project has committed (decision 22 of dispatch://INFRA-3759's plan), that pause Pause is over.
// The daemon clears its flag (Deps.Paused) before it posts this, so the decision drops a
// suspension the machine holds for that pause before its row runs, as every decision drops the
// hold of a pause that has ended (dropEndedPauseHold): a role in a turn runs on and a launch held
// until its agent is ready goes ahead. The row takes a launch the pause's gate held for that pause
// into the wake pacing — a reservation from the limiter, then its timer — or, where a later pause
// holds the project by then, stops the claim for that one (pauseStopDue); and it sends the task
// the claim holds where it may now go (sendPending), so the daemon's resume needs nothing else to
// hand a role its held task.
// It touches nothing of any other pause: a hold or a held launch a later pause took over carries
// that pause's id, so an event that arrives after the next pause began finds nothing of its own.
// Pause is the ended pause's id (store.Pause.ID), never 0, which is refused.
type ResumePause struct {
	Claim claim.Token
	Pause int64
}

// RequestRuleResume is the daemon's own resume, by rule: it relaunches a suspended claim's session
// unless an operator or the controller suspended its agent (Claim.RuleMayResume): that suspension
// holds until a resume lifts it. The daemon asks it of a claim that owns its issue's current phase
// (the outbox's start of that phase, the boot's included), of every claim the project release
// stopped (the outbox's start the next boot writes for each, workflow's booted) and of its own
// controller. It resumes nothing that is not suspended — a failed claim's launch budget is spent,
// and only the workflow's retry relaunches it — so it is asked again as often as the rule meets
// the claim without ever relaunching one that is running. Reason is the rule, for the line it logs.
type RequestRuleResume struct {
	Claim       claim.Token
	Reason      string
	Start       StartWork
	Readmission Readmission
}

// MessageMarked is the daemon's word that a wake for a waiting Envoy message reached this claim:
// the listener's report of a message for the claim's role or session, or a start row whose wake
// carried one (dispatch://INFRA-5682 R1). At is the mark the daemon's write answered, which need
// not stand. The claim takes the mark the store holds when the event reaches it, and At where that
// read fails (Claim.MessageMarkAt, markMessage), since a write since, such as the claim's
// retirement, may have ended At; and a wake of the claim waiting in the pacing's second queue
// moves to the first, so a role whose message Envoy keeps an hour is not woken behind a restart's
// backlog. It writes nothing to the store: the daemon persists the mark before it posts this, and
// posts it before the start it belongs to, so the launch that start raises joins the first queue.
// Every state takes it and none moves, since the mark decides nothing else; a retired claim takes
// no mark from it, as the store's mark takes none.
type MessageMarked struct {
	Claim claim.Token
	At    time.Time
}

// SignOffMarked is the daemon's word that the merger's start the move into merging owes after the
// owner's sign-off reached this claim: the outbox runs a start row that carries the sign-off's mark
// (record.SuperviseRequest.AfterSignOff). Row, At and Entry are the mark the store holds once the
// daemon has written it there, At zero where that row's mark has ended (Claim.SignOffMarkRow,
// markSignOff); whether it stands is the machine's to read. It writes nothing to the store, and
// the daemon posts it before the start it belongs to asks for a launch, so the launch that start
// raises joins the first queue, and a wake already waiting moves there by the mark alone.
type SignOffMarked struct {
	Claim claim.Token
	Row   int64
	At    time.Time
	Entry int64
}

// RequestStop ends one claim. The tree's root claim is not one it can end: a root ends only with
// its tree, so any other stop of it is refused, and suspending it is how its process is stopped.
// By is who asks, and every stop names it (askedBy): SuspendedByOperator for the operator's own
// stop, the stop of a tree's other agents its close makes (api's stopEvent, closeTree), and the
// stop of a controller an earlier boot launched on a daemon that leaves the controller to its
// operator (the daemon's stopLaunchedController); and SuspendedByController for the project's
// controller, through its own `legion` tool (api's stopAgent). The controller's is refused for an
// agent the operator's suspension holds, held or landed (Claim.HeldAgainst), since a stop retires
// the agent and a retry then relaunches it, which would get past that hold.
//
// Asked means a person's or the controller's route originated this stop: directly, or as part of
// a request they made. It is set by the operator's stopEvent and the controller's stopAgent, and
// by the operator's close for its stops of the tree's other claims (api's closeTree), which are
// part of the close the operator asked for. A stop the daemon decides is not asked: the boot's
// stop of a controller an earlier boot launched (stopLaunchedController) is the daemon's own, and
// nothing asks a boot's decision again. Of the stops, only an asked one makes a claim write the
// window after a refused write does not hold back (withheld); the operator's close, its own
// event, is asked the same way. False, the default, is the safe side, as RequestSuspend's is.
//
// A close is its own event rather than a flag here, and there are two of them, because who decided
// the close is what says whether TreeClosable is asked. A flag has an unsafe default, and the
// caller that never thought about it gets that default; these two make a new caller name which
// close it is making, and the table holds a row for each.
type RequestStop struct {
	Claim claim.Token
	By    SuspendSource
	Asked bool
}

// RequestTreeClose is the workflow closing a tree: every claim of a tree whose linger expired,
// the root's included. It is the workflow's own decision and is not put to TreeClosable — the
// workflow still holds the issue record of the tree it is closing, which is the very record
// TreeClosable refuses on, so asking would refuse exactly the closes it is entitled to make.
type RequestTreeClose struct {
	Claim       claim.Token
	IfUnstarted bool
}

// RequestSpawnRetire is the operator spawn's retire of a claim it stored but did not launch,
// because the step it made the claim for moved. It reaches only a queued claim with no locator.
type RequestSpawnRetire struct{ Claim claim.Token }

// RequestIssueClose is the workflow closing a child issue as done (workflow's leave): the claim
// ends as a tree close ends it, keeping its whole session - the id, which the volume reaping reads
// as its evidence, and the resume path. It is not a lost workspace: nothing is recovered, and the
// issue's next run, should a person set it todo again, resumes that session on a pod and a disk of
// its own, or a new one once Machine.forgetSession has dropped it, or that a start for another
// agent leaves behind (revive). That start asks for no new session itself. Like the tree's close
// it is the workflow's own decision and is not put to
// TreeClosable.
type RequestIssueClose struct{ Claim claim.Token }

// RequestOperatorClose is the operator closing a tree through the API, through its root claim; the
// tree's other claims are stopped, not closed (api.closeTree). It is put to TreeClosable: an
// operator may close a tree no workflow issue backs, and a tree one does back closes when its
// linger expires, never by hand.
type RequestOperatorClose struct{ Claim claim.Token }

// RequestRetry relaunches a failed or retired claim with fresh budgets. It has two callers: the
// outbox's start of a failed or retired claim (the daemon's outbox), which every start the workflow
// or admission queues for such a claim goes through, and the daemon's controller keeper.
//
// FreshSession asks for a new session in place of the recorded one. It is a field rather than an
// event of its own, as the closes are, because both answers are the same decision made by the same
// caller — the claim runs again — and neither skips a check the other makes: it says only which
// session the retry starts. A retry that asks for none resumes the recorded session, whatever the
// claim's run of refused turns.
//
// Readmission is the person's re-admission whose start retries the claim: the outbox sets it from
// the start row's own mark (record.SuperviseRequest.Readmission), which the promotion's start of
// the root's architect, every start of its return of the tree's members, the starts of the
// re-admitted issue's first phase and the starts a person's todo on a held root writes, the held
// phase's retry among them, carry. The claim takes it once it is admitted, which starts the
// hour of the claim's failed launches over where the claim has not taken that re-admission
// (takeReadmission), and it reaches a claim already held for its failed
// launches too (retryHeldLaunch). The outbox's next attempt of the same row carries it again and
// resets nothing, and every other retry of the workflow's, and the controller keeper's, leaves the
// hour.
//
// OneAttemptLeft is a production check look's retry of its checking role: the half-open trial of a
// role that keeps failing, which gets one attempt of each budget its failure spent rather than a
// fresh budget (Budgets.OneAttemptLeft), so a role that cannot start is launched once a look and
// not a whole budget's worth of times. A failure that spent no budget runs again as any retry does.
type RequestRetry struct {
	Claim          claim.Token
	FreshSession   bool
	Readmission    Readmission
	OneAttemptLeft bool
	Start          StartWork
}

// RequestAskedRetry is a caller relaunching an agent through the API: the retry RequestRetry
// makes, fresh budgets and the session that retry relaunches, for an architect and for a phase
// worker (askedRetry). It is its own event, as the closes are, so the table answers each
// caller's retry its own way. FreshSession is `legion claims retry --fresh-session`, as
// RequestRetry takes it.
//
// By is who asks, and every retry names it (askedBy): SuspendedByOperator for the operator's own
// retry and its fresh session's (api's retryClaim), and SuspendedByController for the retry and
// the fresh session of the controller through the agent door (api's retryAgent,
// claimFreshSession). The wake pacing reads it: the operator's retry is one a person waits on and
// is let through unpaced, and the controller's takes its turn (exemptWake).
//
// It reaches a retired claim as well as a failed one. `legion claims stop` retires a claim, and
// while the operator's retry refused that state an operator who stopped a worker could start it
// again only by editing the claims store with the daemon stopped; that is the recovery
// dispatch://INFRA-956 R3 asked to be made of `legion` commands alone. The claim's tree lifecycle
// still decides whether the relaunch runs at all: a tree whose cleanup is reserved refuses the
// launch (revive, Store.AdmitClaim), as it refuses the workflow's own retry of a retired claim.
type RequestAskedRetry struct {
	Claim        claim.Token
	FreshSession bool
	By           SuspendSource
}

// RequestForgetSession drops the named recorded session of a claim that runs nothing — queued,
// suspended, failed, or retired — so that whatever launches it next spawns a fresh agent instead
// of resuming those turns: the operator's own `legion claims forget-session`, and `legion claims
// retry --fresh-session` of a phase worker that failed or that an operator stopped, whose session
// is the operator's to leave behind (api's forgetSession and retryClaim). Session is the session
// the operator means, and a claim recording another is refused, so a decision that changed the
// claim since it was read cannot clear a session nobody asked about.
//
// By is who asks, and every forget names it (askedBy): SuspendedByOperator for the operator's own
// forget and its fresh session's, and SuspendedByController for the fresh session of the
// controller (api's claimFreshSession). The fresh session forgets the session in order to start
// the agent in a new one, and between its own suspension and this forget the operator's
// suspension can take the agent over (suspendedAgain). So the forget is refused, with the session
// kept, for an agent whose resume its caller may not run (Claim.HeldAgainst): dropped, the session
// would be gone from the claim of an agent that caller could then not start again, under a hold it
// cannot lift.
//
// It launches nothing, which is what makes it its own event rather than another retry: a phase
// worker is relaunched by the workflow's start of its phase, so the two halves of that retry have
// different owners — which session the claim starts on is the operator's to say, and when it
// starts is the workflow's.
type RequestForgetSession struct {
	Claim   claim.Token
	Session string
	By      SuspendSource
}

// RequestDeliver gives the claim a task. ID is a durable outbox delivery id when an outbox row
// drives the request; an empty ID asks the machine to mint an ordinary operator delivery id.
//
// Phase is the issue phase the task is for, and says when the task stops being the work to do: a
// task of a phase the issue has left is dropped rather than sent, and a suspension, which ends
// that phase, retires it. The workflow names it; an operator's own delivery names none, is never
// dropped for its issue's phase, and waits out a suspension to be sent on the resume.
type RequestDeliver struct {
	Claim                claim.Token
	Task                 string
	ID                   string
	Branch               string
	Phase                phase.Phase
	Generation           uint64
	Entry                int64
	Role                 claim.Role
	PhaseAssignment      bool
	PhaseAssignmentEntry int64
	ResendEntry          bool
	RoundNamed           bool
	CheckLook            CheckLook
	LookID               string
	RetroRun             RetroRun
	PlanTask             string
	WaitID               string
	Row                  int64
	Kept                 []byte
	Resume               []byte
	News                 []byte
	NewsOnly             bool
	StartAt              StartAt
	ResumesNothing       bool
	Agent                plan.AgentID
}

// RequestExit is the agent reporting its own end.
type RequestExit struct {
	Claim      claim.Token
	Generation uint64
	Session    string
	Reason     string
}

// RequestTurnOutcome is the outcome of one turn, reported by the producer that ended it: the
// pi-legion agent_end hook for an Oh My Pi session, the Claude bridge for a Claude Code one, each
// over the claim's own HTTP route. Sequence is that producer's own count of the turns it has
// ended at Generation, from 1, and the pair is the key the claim keeps the report under
// (recordTurnOutcome). HTTPStatus is the status the provider refused the turn with, 0 where the
// producer could not read one, and Unprompted says the turn ran no prompt the daemon sent
// (claim.TurnOutcomeRequest), which is the one kind of turn a report is judged for (turnOutcome).
// Code is the class the producer gave the refusal, codeCyberPolicy or nothing (the route takes any
// other word as none), which judges such a turn beside its status (unpromptedTurnEnded).
//
// Neither is fenced. A report naming a generation the claim has left is not stale: it is a turn of
// that generation, which belongs in its own place in the order the run is derived in, and the
// secret the route authenticates is the current registration's either way.
type RequestTurnOutcome struct {
	Claim      claim.Token
	Generation uint64
	Sequence   uint64
	Refused    bool
	Message    string
	HTTPStatus int
	Unprompted bool
	Code       string
}

// RequestCompact takes the claim for a compaction of its Oh My Pi session, which is what a claim
// whose provider keeps refusing its session needs before anything is started again
// (Machine.Compact). It carries no instructions: the ask itself is the caller's, made with no
// lock held, and this is only the moment the claim becomes busy.
type RequestCompact struct{ Claim claim.Token }

// CompactEnded is the compaction over, posted by whoever asked for it (Machine.Compact).
// Generation is the generation the claim was taken at, and an end that names one the claim no
// longer holds the compaction of is answered ErrCompactProcessGone rather than reaching a row
// (Machine.fence, ownsCompaction). Compacted is whether Oh My Pi compacted the session: false
// for a compaction it refused or skipped and for a wait that ran out, each of which gives the
// claim back and sends the owed task again all the same, and only true puts the claim's run of
// provider-error turns back to zero.
type CompactEnded struct {
	Claim      claim.Token
	Generation uint64
	Compacted  bool
}

func (RuntimeObservation) isEvent()    {}
func (StreamHello) isEvent()           {}
func (StreamTurnStart) isEvent()       {}
func (StreamTurnEnd) isEvent()         {}
func (ProjectReleaseCleared) isEvent() {}
func (StreamToolStep) isEvent()        {}
func (StreamAnswered) isEvent()        {}
func (StreamPromptResult) isEvent()    {}
func (StreamClosed) isEvent()          {}
func (StreamLateRefusal) isEvent()     {}
func (PromptAcked) isEvent()           {}
func (PromptRefused) isEvent()         {}
func (Timer) isEvent()                 {}
func (StalePlugin) isEvent()           {}
func (RecordedDeath) isEvent()         {}
func (StallBackstop) isEvent()         {}
func (ReviewHeadMoved) isEvent()       {}
func (TurnPastBound) isEvent()         {}
func (PodUpdateOpen) isEvent()         {}
func (PodUpdateEnded) isEvent()        {}
func (RoundHoldReleased) isEvent()     {}
func (PodUpdateSignalled) isEvent()    {}
func (RequestSpawn) isEvent()          {}
func (RequestRegister) isEvent()       {}
func (RequestReady) isEvent()          {}
func (RequestSuspend) isEvent()        {}
func (RequestResume) isEvent()         {}
func (RequestRuleResume) isEvent()     {}
func (RequestStop) isEvent()           {}
func (RequestTreeClose) isEvent()      {}
func (RequestSpawnRetire) isEvent()    {}
func (RequestIssueClose) isEvent()     {}
func (RequestOperatorClose) isEvent()  {}
func (RequestRetry) isEvent()          {}
func (RequestAskedRetry) isEvent()     {}
func (RequestForgetSession) isEvent()  {}
func (RequestDeliver) isEvent()        {}
func (RequestExit) isEvent()           {}
func (RequestTurnOutcome) isEvent()    {}
func (RequestCompact) isEvent()        {}
func (CompactEnded) isEvent()          {}
func (ResumePause) isEvent()           {}
func (MessageMarked) isEvent()         {}
func (SignOffMarked) isEvent()         {}
func (PodSessionTaken) isEvent()       {}

type eventKind string

const (
	onObservation           eventKind = "runtime_observation"
	onHello                 eventKind = "stream_hello"
	onTurnStart             eventKind = "stream_turn_start"
	onTurnEnd               eventKind = "stream_turn_end"
	onProjectReleaseCleared eventKind = "project_release_cleared"
	onToolStep              eventKind = "stream_tool_step"
	onAnswered              eventKind = "stream_answered"
	onPromptResult          eventKind = "stream_prompt_result"
	onClosed                eventKind = "stream_closed"
	onLateRefusal           eventKind = "stream_late_refusal"
	onAcked                 eventKind = "prompt_acked"
	onRefused               eventKind = "prompt_refused"
	onBootTimer             eventKind = timerPrefix + eventKind(TimerBoot)
	onDeadline              eventKind = timerPrefix + eventKind(TimerRegistration)
	onTurnTimer             eventKind = timerPrefix + eventKind(TimerTurn)
	onProbeTimer            eventKind = timerPrefix + eventKind(TimerProbe)
	onSuspendTimer          eventKind = timerPrefix + eventKind(TimerSuspend)
	onRelaunchTimer         eventKind = timerPrefix + eventKind(TimerRelaunch)
	onWakeTimer             eventKind = timerPrefix + eventKind(TimerWake)
	onPromptRetryTimer      eventKind = timerPrefix + eventKind(TimerPromptRetry)
	onPauseTimer            eventKind = timerPrefix + eventKind(TimerPause)
	onPodStartTimer         eventKind = timerPrefix + eventKind(TimerPodStart)
	onRereadTimer           eventKind = timerPrefix + eventKind(TimerReread)
	onWindowEndTimer        eventKind = timerPrefix + eventKind(TimerWindowEnd)
	onRestoredResultTimer   eventKind = timerPrefix + eventKind(TimerRestoredResult)

	onSpawn         eventKind = "request_spawn"
	onRegister      eventKind = "request_register"
	onReady         eventKind = "request_ready"
	onSuspend       eventKind = "request_suspend"
	onResume        eventKind = "request_resume"
	onRuleResume    eventKind = "request_rule_resume"
	onStop          eventKind = "request_stop"
	onTreeClose     eventKind = "request_tree_close"
	onSpawnRetire   eventKind = "request_spawn_retire"
	onIssueClose    eventKind = "request_issue_close"
	onOperatorClose eventKind = "request_operator_close"
	onRetry         eventKind = "request_retry"
	onAskedRetry    eventKind = "request_asked_retry"
	onForgetSession eventKind = "request_forget_session"
	onDeliver       eventKind = "request_deliver"
	onExit          eventKind = "request_exit"
	onTurnOutcome   eventKind = "request_turn_outcome"
	onCompact       eventKind = "request_compact"

	onCompactEnded eventKind = "compact_ended"

	onStalePlugin   eventKind = "stale_plugin"
	onRecordedDeath eventKind = "recorded_death"
	onStallBackstop eventKind = "stall_backstop"
	onReviewHead    eventKind = "review_head_moved"
	onTurnPastBound eventKind = "turn_past_bound"

	onPodUpdateOpen      eventKind = "pod_update_open"
	onPodUpdateEnded     eventKind = "pod_update_ended"
	onRoundHoldReleased  eventKind = "round_hold_released"
	onPodUpdateSignalled eventKind = "pod_update_signalled"

	onResumePause eventKind = "resume_pause"

	onMessageMarked   eventKind = "message_marked"
	onSignOffMarked   eventKind = "sign_off_marked"
	onPodSessionTaken eventKind = "pod_session_taken"

	timerPrefix eventKind = "timer:"
)

func kindOf(ev Event) eventKind {
	switch ev := ev.(type) {
	case RuntimeObservation:
		return onObservation
	case StreamHello:
		return onHello
	case StreamTurnStart:
		return onTurnStart
	case StreamTurnEnd:
		return onTurnEnd
	case ProjectReleaseCleared:
		return onProjectReleaseCleared
	case StreamToolStep:
		return onToolStep
	case StreamAnswered:
		return onAnswered
	case StreamPromptResult:
		return onPromptResult
	case StreamClosed:
		return onClosed
	case StreamLateRefusal:
		return onLateRefusal
	case PromptAcked:
		return onAcked
	case PromptRefused:
		return onRefused
	case Timer:
		return timerPrefix + eventKind(ev.Kind)
	case StalePlugin:
		return onStalePlugin
	case RecordedDeath:
		return onRecordedDeath
	case StallBackstop:
		return onStallBackstop
	case ReviewHeadMoved:
		return onReviewHead
	case TurnPastBound:
		return onTurnPastBound
	case PodUpdateOpen:
		return onPodUpdateOpen
	case PodUpdateEnded:
		return onPodUpdateEnded
	case RoundHoldReleased:
		return onRoundHoldReleased
	case PodUpdateSignalled:
		return onPodUpdateSignalled
	case RequestSpawn:
		return onSpawn
	case RequestRegister:
		return onRegister
	case RequestReady:
		return onReady
	case RequestSuspend:
		return onSuspend
	case RequestResume:
		return onResume
	case RequestRuleResume:
		return onRuleResume
	case RequestStop:
		return onStop
	case RequestTreeClose:
		return onTreeClose
	case RequestSpawnRetire:
		return onSpawnRetire
	case RequestIssueClose:
		return onIssueClose
	case RequestOperatorClose:
		return onOperatorClose
	case RequestRetry:
		return onRetry
	case RequestAskedRetry:
		return onAskedRetry
	case RequestForgetSession:
		return onForgetSession
	case RequestDeliver:
		return onDeliver
	case RequestExit:
		return onExit
	case RequestTurnOutcome:
		return onTurnOutcome
	case RequestCompact:
		return onCompact
	case CompactEnded:
		return onCompactEnded
	case ResumePause:
		return onResumePause
	case MessageMarked:
		return onMessageMarked
	case SignOffMarked:
		return onSignOffMarked
	case PodSessionTaken:
		return onPodSessionTaken
	}
	return ""
}

func requestName(ev Event) (string, bool) {
	switch ev.(type) {
	case RequestSpawn:
		return "spawn", true
	case RequestRegister:
		return "register", true
	case RequestReady:
		return "ready", true
	case RequestSuspend:
		return "suspend", true
	case RequestResume, RequestRuleResume:
		return "resume", true
	case RequestStop:
		return "stop", true
	case RequestTreeClose, RequestOperatorClose, RequestIssueClose:
		return "close", true
	case RequestSpawnRetire:
		return "retire unlaunched spawn", true
	case RequestRetry, RequestAskedRetry:
		return "retry", true
	case RequestForgetSession:
		return "forget-session", true
	case RequestDeliver:
		return "deliver", true
	case RequestExit:
		return "exit", true
	case RequestTurnOutcome:
		return "turn outcome", true
	case RequestCompact:
		return "compact", true
	case PodUpdateSignalled:
		return "ready_for_update", true
	}
	return "", false
}

type key struct {
	state ClaimState
	kind  eventKind
}

type rule struct {
	name   string
	to     []ClaimState
	act    func(m *Machine, ctx context.Context, ev Event) error
	ignore string
}

var (
	live         = []ClaimState{StateLaunching, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle}
	booting      = []ClaimState{StateLaunching, StateShimConnected}
	prompted     = []ClaimState{StateReady, StateIdle}
	processless  = []ClaimState{StateQueued, StateLaunchUncertain, StateSuspended, StateFailed, StateRetired}
	unready      = []ClaimState{StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected, StateRegistered}
	gone         = []ClaimState{StateSuspended, StateFailed, StateRetired}
	runsNothing  = append([]ClaimState{StateQueued}, gone...)
	unregistered = []ClaimState{StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected}
)

// LiveStates are the states of a claim whose process is up or coming up: launched, and not
// suspended, failed or retired. It is a copy, so no caller changes the table's own set.
func LiveStates() []ClaimState {
	return slices.Clone(live)
}

// RunsNothingStates are the states of a claim with no process of its own (runsNothing). It is a
// copy, so no caller changes the table's own set.
func RunsNothingStates() []ClaimState {
	return slices.Clone(runsNothing)
}

// GoneStates are the states of a claim whose process has been let go (gone). It is a copy, so no
// caller changes the table's own set.
func GoneStates() []ClaimState {
	return slices.Clone(gone)
}

// UnreadyStates are the states of a claim whose start is under way and has not reached its agent's
// ready (unready: queued, launch_uncertain, launching, shim_connected, registered). It is a copy,
// so no caller changes the table's own set.
func UnreadyStates() []ClaimState {
	return slices.Clone(unready)
}

// IsGone is whether state is one of GoneStates: a claim in it has had its process let go.
func IsGone(state ClaimState) bool { return slices.Contains(gone, state) }

// IsStarting is whether state is one of UnreadyStates: a start of the claim is under way and its
// agent has not said it is ready.
func IsStarting(state ClaimState) bool { return slices.Contains(unready, state) }

// FailedOrRetired is whether state is failed or retired: gone, and started again by a retry alone.
func FailedOrRetired(state ClaimState) bool { return state == StateFailed || state == StateRetired }

// Unregistered is whether state is one of unregistered: the claim's launch has no registered
// agent, so the session it will run is not known yet.
func Unregistered(state ClaimState) bool { return slices.Contains(unregistered, state) }

// TakesCompaction is whether the machine takes a compaction of a claim in this state, read off
// the table's own onCompact rows rather than from a second list of them: the api's refusals
// name the states a compaction reaches, and this is what their test holds those words to
// (api's compactOp, the onCompact rows below). An ignore is no take, so a state the table
// names a reason for reads false here, as does a state the table does not cover at all.
func TakesCompaction(state ClaimState) bool {
	r, ok := table[key{state, onCompact}]
	return ok && r.act != nil
}

const (
	noProcess     = "no process of this claim is running"
	noSend        = "no prompt is sent in this state"
	failedClaim   = "the claim failed; what happens to it next is not the supervisor's decision"
	retiredClaim  = "the claim is retired"
	notRegistered = "the agent has not registered"
)

var table map[key]rule

func init() { table = build(fillTable) }

func fillTable(t *builder) {
	t.row(onObservation, "judge the process; alive and ready or idle, send what is waiting; working after an unanswered ask or a turn the agent reported, ask whether the turn is over", observe,
		[]ClaimState{StateLaunching, StateFailed, StateWorking, StateReady, StateIdle}, live...)
	t.ignore(onObservation, noProcess, processless...)

	t.row(onHello, "the shim connected", helloed, []ClaimState{StateShimConnected}, StateLaunching)
	t.row(onHello, "the shim reconnected before ready: hand it the enrollment if it lacks one", enrolledOnly, nil, StateShimConnected, StateRegistered)
	t.row(onHello, "the shim reconnected: send what is pending", reconnected, []ClaimState{StateWorking}, prompted...)
	t.row(onHello, "the shim reconnected mid-turn: after a restart, ask whether the turn is still running",
		reconnectedMidTurn, []ClaimState{StateIdle, StateWorking}, StateWorking)
	t.ignore(onHello, "no launch has minted a boot token", StateQueued)
	t.ignore(onHello, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onHello, noProcess, gone...)

	t.row(onClosed, "the connection closed: probe the process", closed, []ClaimState{StateLaunching, StateFailed, StateReady, StateIdle}, live...)
	t.ignore(onClosed, noProcess, processless...)

	t.row(onAcked, "the prompt was acknowledged: wait for its turn, or, for a task a turn has already confirmed, only record the prompt (takeAck)", acked, nil, prompted...)
	t.row(onAcked, "a turn already confirmed the delivery: the prompt is still outstanding until its result (under a compaction, the plain acknowledgement)", ackedInTurn, nil, StateWorking)
	t.ignore(onAcked, noSend, unready...)
	t.ignore(onAcked, noSend, gone...)

	t.row(onRefused, "the prompt was refused (charged, unless the agent is in a turn of its own, which records the claim working) or lost (not charged): re-queue it", refused,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, StateReady, StateIdle, StateWorking)
	t.ignore(onRefused, noSend, unready...)
	t.ignore(onRefused, noSend, gone...)

	t.row(onLateRefusal, "the agent refused an acknowledged prompt (in a turn of its own, which records the claim working)", lateRefused,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, StateReady, StateIdle, StateWorking)
	t.row(onLateRefusal, "a prompt was refused while no process can be prompted: the mark it set goes",
		refusedUnprompted, nil, slices.Concat(unready, gone)...)

	t.row(onTurnStart, "a turn started", turnStarted, []ClaimState{StateWorking}, prompted...)
	t.row(onTurnStart, "a turn is already in flight; the start of a turn the agent reported is decided as any start is, and a turn under a compaction is recorded for its end", turnStartedWhileBusy, nil, StateWorking)
	t.ignore(onTurnStart, "the agent is not ready, so no delivery is in flight", unready...)
	t.ignore(onTurnStart, noProcess, gone...)

	t.row(onTurnEnd, "the turn ended", turnEnded, []ClaimState{StateIdle, StateWorking, StateLaunching, StateFailed}, StateWorking)
	t.row(onTurnEnd, "a turn the daemon never saw begin ended: send the task it holds", blindTurnEnded,
		[]ClaimState{StateReady, StateIdle, StateWorking}, prompted...)
	t.ignore(onTurnEnd, "the agent is not ready, so no turn of a delivery is in flight", unready...)
	t.ignore(onTurnEnd, noProcess, gone...)

	t.row(onProjectReleaseCleared, "the project release mark cleared: reconsider a pending send",
		projectReleaseCleared, []ClaimState{StateWorking}, prompted...)
	t.ignore(onProjectReleaseCleared, "a turn still runs", StateWorking)
	t.ignore(onProjectReleaseCleared, noSend, unready...)
	t.ignore(onProjectReleaseCleared, noSend, gone...)

	t.row(onToolStep, "the agent stepped: record the call its stream reports", toolStepped, nil, live...)
	t.ignore(onToolStep, noProcess, processless...)

	t.row(onAnswered, "the agent's model answered: keep which model it was", answered, nil, live...)
	t.ignore(onAnswered, noProcess, processless...)

	t.row(onPromptResult, "the prompt's work ended: that names the turn it ran, and ends its delivery (busy, it records the claim working)", promptResulted,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, StateReady, StateIdle, StateWorking)
	t.ignore(onPromptResult, noSend, unready...)
	t.ignore(onPromptResult, noSend, gone...)

	t.row(onBootTimer, "the boot interval: probe the unregistered process", bootInterval,
		[]ClaimState{StateLaunching, StateFailed}, booting...)
	t.ignore(onBootTimer, "the agent registered, so its process is no longer probed each interval", StateRegistered, StateReady, StateWorking, StateIdle)
	t.ignore(onBootTimer, "no boot is being watched", processless...)

	t.row(onDeadline, "the registration deadline: the agent never registered, or never said it was ready", registrationDeadline,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended}, StateLaunching, StateShimConnected, StateRegistered)
	t.ignore(onDeadline, "the agent is ready, so the boot watch is over", StateReady, StateWorking, StateIdle)
	t.ignore(onDeadline, "no boot is being watched", processless...)

	t.row(onTurnTimer, "an outstanding prompt started no turn", noTurn, []ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, prompted...)
	t.ignore(onTurnTimer, "the turn started", StateWorking)
	t.ignore(onTurnTimer, noSend, unready...)
	t.ignore(onTurnTimer, noSend, gone...)

	t.row(onPromptRetryTimer, "the wait after a provider error is over: the task goes to the same session again", promptRetryDue,
		[]ClaimState{StateWorking}, StateReady, StateIdle, StateWorking)
	t.ignore(onPromptRetryTimer, noSend, unready...)
	t.ignore(onPromptRetryTimer, noSend, gone...)

	t.row(onProbeTimer, "probe the uncertain process again", reprobe, []ClaimState{StateLaunching, StateFailed, StateReady, StateIdle}, live...)
	t.ignore(onProbeTimer, noProcess, processless...)

	t.row(onSuspendTimer, "the held suspension's deadline stops the turn, or its stop is tried again", suspendAtTimeout,
		[]ClaimState{StateSuspended}, StateWorking, StateIdle, StateReady, StateLaunching, StateShimConnected, StateRegistered)
	t.ignore(onSuspendTimer, "no suspension is held", StateQueued, StateLaunchUncertain, StateSuspended, StateRetired, StateFailed)

	t.row(onRelaunchTimer, "the waiting relaunch is tried again, or a suspension held meanwhile ends it", relaunchAgain,
		[]ClaimState{StateFailed, StateSuspended, StateQueued, StateRetired}, StateLaunching)
	t.ignore(onRelaunchTimer, "no relaunch is waiting", StateQueued, StateLaunchUncertain, StateShimConnected, StateRegistered,
		StateReady, StateWorking, StateIdle, StateSuspended, StateFailed, StateRetired)

	t.row(onWakeTimer, "the wake the pacing held runs its launch now, or a suspension held meanwhile ends it instead", wakeNow,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended}, live...)
	t.ignore(onWakeTimer, "no wake is waiting: a paced wake of a claim with no process is written launching before it waits, and a suspension, a failure, a retirement and an undecided pane each leave the claim without one",
		processless...)

	t.row(onPauseTimer, "the gate held this claim's launch while the project is paused: stop the claim for the pause, or let the launch out if the pause is over", pauseStopDue,
		[]ClaimState{StateSuspended, StateLaunching, StateFailed}, live...)
	t.ignore(onPauseTimer, "no launch is held by the pause's gate: a claim with no process it holds is written launching, and a suspension, a failure, a retirement and an undecided pane each leave the claim without one",
		processless...)

	t.row(onPodStartTimer, "the issue pod's gate granted this claim's parked launch its start: ask the runtime for its process now", podStartDue,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended}, StateLaunching)
	t.ignore(onPodStartTimer, "no launch waits at the issue pod's gate: a parked launch keeps its claim launching, and every decision that moves the claim out of launching lets that launch go with its park",
		StateQueued, StateLaunchUncertain, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle,
		StateSuspended, StateFailed, StateRetired)

	t.ignore(onRereadTimer, "no read of the claim is owed: a read after a refused claim write that landed built the machine again over the row, which leaves this timer disarmed",
		slices.Concat(live, processless)...)

	t.ignore(onWindowEndTimer, "the window's end is decided by the repair at the head of its decision, which makes the claim write the window held, and by nothing else",
		slices.Concat(live, processless)...)

	t.row(onRestoredResultTimer, "no result came within the bound for a task whose confirmation is in doubt: ask the agent about a prompt still outstanding, or take the task back to go out again", restoredResultDue,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, prompted...)
	t.ignore(onRestoredResultTimer, "the claim is in a turn or a compaction: a turn that starts counts the bound again from its own end (startTurn), and the end of a compaction arms it again, due at once where it has passed (armRestoredResult)",
		StateWorking)
	t.ignore(onRestoredResultTimer, "the bound is armed only over a ready or idle claim, and nothing takes such a claim to one of these states without letting its process go, which disarms every timer (letGo)",
		unready...)
	t.ignore(onRestoredResultTimer, "the claim's process was let go, which disarmed the bound with every timer (letGo)", gone...)

	t.row(onStalePlugin, "the process speaks another plugin contract: relaunch it onto the current one", refreshStalePlugin,
		[]ClaimState{StateLaunching, StateFailed}, StateRegistered, StateReady, StateWorking, StateIdle)
	t.ignore(onStalePlugin, "a claim still launching is left to its registration, which decides it the moment it arrives",
		StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected, StateSuspended, StateFailed, StateRetired)

	t.row(onRecordedDeath, "the record says the process's end is decided: raise again the relaunch the end raised", relaunchRecordedDeath,
		[]ClaimState{StateLaunching, StateFailed}, live...)
	t.ignore(onRecordedDeath, "no process is recorded, so no death of one is", processless...)

	t.row(onStallBackstop, "the agent stopped stepping mid-turn: end the turn, keep the task owed, and bring the session back", backstopStall,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended}, StateWorking)
	t.ignore(onStallBackstop, "the claim is in no turn, so its record names no turn to end",
		StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected, StateRegistered, StateReady, StateIdle)
	t.ignore(onStallBackstop, noProcess, gone...)

	t.row(onReviewHead, "the reviewer's process reads another head than its record's: start it again at the record's head", relaunchAtReviewHead,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended}, prompted...)
	t.ignore(onReviewHead, "the claim is in a turn; the end of that turn asks again", StateWorking)
	t.ignore(onReviewHead, "a launch is under way or none is made, and the launch that starts its process reads the record's head itself", unready...)
	t.ignore(onReviewHead, noProcess, gone...)

	t.row(onTurnPastBound, "the turn stayed open past its bound: end the launch, keep the task owed, and bring the session back", turnPastBound,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended}, StateWorking)
	t.ignore(onTurnPastBound, "the claim is in no turn, so no turn of it is open past the bound",
		StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected, StateRegistered, StateReady, StateIdle)
	t.ignore(onTurnPastBound, noProcess, gone...)

	inRound := []ClaimState{StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected,
		StateRegistered, StateReady, StateWorking, StateIdle, StateSuspended}
	t.row(onPodUpdateOpen, "record the update round, and send the task the old round's answer held; the sweep publishes the round's ask", openPodUpdate,
		[]ClaimState{StateWorking}, inRound...)
	t.ignore(onPodUpdateOpen, "the claim failed; what happens to it next is not the supervisor's decision, and no process of it would read the ask", StateFailed)
	t.ignore(onPodUpdateOpen, "the claim is retired; nothing of it runs on the pod being replaced", StateRetired)

	t.row(onPodUpdateEnded, "the update round is over: clear it, and relaunch the process or release the task it held", endPodUpdate,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, append(slices.Clone(inRound), StateFailed)...)
	t.ignore(onPodUpdateEnded, "the claim is retired; its update round ended with it", StateRetired)
	t.row(onRoundHoldReleased, "the update round's replacement took nothing: release its hold, retire a task whose turn ended under it, and send the task that waits", roundHoldReleased,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, slices.Concat(live, processless)...)

	answering := []ClaimState{StateRegistered, StateReady, StateWorking, StateIdle, StateSuspended}
	t.row(onPodUpdateSignalled, "the worker signalled that its work is pushed and its process may be replaced", podUpdateSignalled,
		nil, answering...)
	t.ignore(onPodUpdateSignalled, "a claim with no registered agent cannot have signalled", unregistered...)
	t.ignore(onPodUpdateSignalled, "the claim failed; the process that would have signalled is gone", StateFailed)
	t.ignore(onPodUpdateSignalled, "the claim is retired; its update round ended with it", StateRetired)

	t.row(onSpawn, "launch", spawn, []ClaimState{StateLaunching, StateFailed, StateSuspended}, StateQueued)
	t.ignore(onSpawn, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onSpawn, "the claim is already launched", live...)
	t.ignore(onSpawn, "a suspended claim is resumed, not spawned", StateSuspended)
	t.ignore(onSpawn, failedClaim, StateFailed)
	t.ignore(onSpawn, retiredClaim, StateRetired)

	t.row(onRegister, "the agent registered", register, []ClaimState{StateRegistered, StateLaunching, StateFailed}, booting...)
	t.row(onRegister, "the recorded session registered again", reregister, []ClaimState{StateLaunching, StateFailed, StateWorking},
		StateRegistered, StateReady, StateWorking, StateIdle)
	t.ignore(onRegister, "no launch has minted a boot token", StateQueued)
	t.ignore(onRegister, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onRegister, "the claim is suspended and its process stopped", StateSuspended)
	t.ignore(onRegister, failedClaim, StateFailed)
	t.ignore(onRegister, retiredClaim, StateRetired)

	t.row(onReady, "the agent is ready", ready, []ClaimState{StateReady, StateWorking, StateSuspended}, StateRegistered)
	t.row(onReady, "the agent said ready again", reready, []ClaimState{StateWorking}, StateReady, StateIdle, StateWorking)
	t.ignore(onReady, notRegistered, booting...)
	t.ignore(onReady, "no launch has minted a boot token", StateQueued)
	t.ignore(onReady, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onReady, "the claim is suspended and its process stopped", StateSuspended)
	t.ignore(onReady, failedClaim, StateFailed)
	t.ignore(onReady, retiredClaim, StateRetired)

	t.row(onSuspend, "suspend: stop the process, keep the session", suspend, []ClaimState{StateSuspended},
		StateRegistered, StateReady, StateIdle)
	t.row(onSuspend, "a suspension of a claim in a turn is held for that turn's end, since stopping the agent now would cut its turn off, unless no process stands behind the claim: that one is suspended here",
		holdSuspension, []ClaimState{StateSuspended}, StateWorking)
	t.row(onSuspend, "a suspension of a launch stops the start, and is otherwise held until the agent is ready, unless its paced wake, or its wait out of the hour of its failed launches, waits over no process: that one is suspended here", holdSuspendUntilReady,
		[]ClaimState{StateSuspended}, StateLaunching, StateShimConnected)
	t.row(onSuspend, "already suspended: an operator's suspend takes the suspension over", suspendedAgain, nil, StateSuspended)
	t.ignore(onSuspend, notRegistered,
		StateQueued, StateLaunchUncertain)
	t.ignore(onSuspend, failedClaim, StateFailed)
	t.ignore(onSuspend, retiredClaim, StateRetired)

	t.row(onResume, "resume the same session", resume, []ClaimState{StateLaunching, StateFailed}, StateSuspended)
	t.ignore(onResume, "the claim is not suspended", live...)
	t.ignore(onResume, "an agent whose claim is queued is spawned, not resumed", StateQueued)
	t.ignore(onResume, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onResume, failedClaim, StateFailed)
	t.ignore(onResume, retiredClaim, StateRetired)

	t.row(onRuleResume, "resume by rule, unless a suspension that holds is over it: the same session, or a new one for a step's agent whose session the claim does not hold", resumeByRule,
		[]ClaimState{StateLaunching, StateFailed}, StateSuspended)
	t.row(onRuleResume, "the claim runs: nothing to resume", nothingToDo, nil, live...)
	t.row(onRuleResume, "a queued claim is spawned by its start, not resumed", nothingToDo, nil, StateQueued)
	t.row(onRuleResume, "the previous launch's pane is still uncertain: the boot's reconciliation decides it", nothingToDo, nil, StateLaunchUncertain)
	t.row(onRuleResume, "a failed claim spent its launch budget or was refused in a way no try changes: only the workflow's retry relaunches it", nothingToDo, nil, StateFailed)
	t.row(onRuleResume, "the claim is retired", nothingToDo, nil, StateRetired)

	stoppable := []ClaimState{StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected, StateRegistered,
		StateReady, StateWorking, StateIdle, StateSuspended, StateFailed}
	t.row(onStop, "release the claim and retire it; the tree's root only at the tree's close", stop, []ClaimState{StateRetired}, stoppable...)
	t.row(onStop, "already retired", nothingToDo, nil, StateRetired)

	t.row(onTreeClose, "the workflow's close of the tree: release the claim and retire it", treeClose, []ClaimState{StateRetired}, stoppable...)
	t.row(onTreeClose, "already retired", nothingToDo, nil, StateRetired)

	t.row(onSpawnRetire, "release and retire the claim the operator's spawn stored but did not launch", spawnRetire, []ClaimState{StateRetired}, StateQueued)
	t.ignore(onSpawnRetire, "only a queued claim without a locator can be retired by its spawn",
		StateLaunchUncertain, StateLaunching, StateShimConnected, StateRegistered, StateReady,
		StateWorking, StateIdle, StateSuspended, StateFailed, StateRetired)

	t.row(onIssueClose, "the workflow's close of the issue as done: release the claim and retire it, its session kept for a reopen", issueClose,
		[]ClaimState{StateRetired}, stoppable...)
	t.row(onIssueClose, "already retired, with its session kept for a reopen", nothingToDo, nil, StateRetired)

	t.row(onOperatorClose, "the operator's close of the tree, if no workflow issue backs it", operatorClose, []ClaimState{StateRetired}, stoppable...)
	t.row(onOperatorClose, "the tree is already closed", operatorCloseRetired, nil, StateRetired)

	t.row(onRetry, "retry: fresh budgets, and the same session relaunched unless the retry asked for a new one, is for a step's agent whose session the claim does not hold, or no store holds it", retry, []ClaimState{StateLaunching, StateFailed, StateSuspended}, StateFailed, StateRetired)
	t.ignore(onRetry, "an agent whose claim is queued is spawned, not retried", StateQueued)
	t.ignore(onRetry, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onRetry, "the claim has not failed", live...)
	t.ignore(onRetry, "a suspended agent is resumed, not retried", StateSuspended)

	t.row(onAskedRetry, "the retry the operator or the controller asks of an architect or a phase worker, failed or stopped: fresh budgets, and the same session relaunched unless the retry asked for a new one or no store holds it", askedRetry,
		[]ClaimState{StateLaunching, StateFailed}, StateFailed, StateRetired)
	t.ignore(onAskedRetry, "an agent whose claim is queued is spawned, not retried", StateQueued)
	t.ignore(onAskedRetry, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onAskedRetry, "the claim has not failed", live...)
	t.ignore(onAskedRetry, "a suspended agent is resumed, not retried", StateSuspended)

	t.row(onForgetSession, "drop the session so the next launch is fresh", forgetSession, nil,
		StateQueued, StateSuspended, StateFailed, StateRetired)
	t.ignore(onForgetSession, "the claim has a live process or launch", StateLaunchUncertain, StateLaunching,
		StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle)

	t.row(onDeliver, "queue the task; it goes when the claim is next ready or idle", deliverLater, nil,
		StateQueued, StateLaunching, StateShimConnected, StateRegistered, StateWorking)
	t.ignore(onDeliver, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.row(onDeliver, "queue the task and send it", deliverNow, []ClaimState{StateWorking}, prompted...)
	t.row(onDeliver, "queue the task and resume the claim for it", deliverResuming,
		[]ClaimState{StateLaunching, StateFailed}, StateSuspended)
	t.ignore(onDeliver, failedClaim, StateFailed)
	t.ignore(onDeliver, retiredClaim, StateRetired)

	t.row(onExit, "the agent reported its exit: release a worker's claim, suspend the tree's root", exit,
		[]ClaimState{StateRetired, StateSuspended}, StateRegistered, StateReady, StateWorking, StateIdle)
	t.row(onExit, "the exit of a process the daemon already ended", nothingToDo, nil, gone...)
	t.ignore(onExit, notRegistered, StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected)

	t.row(onTurnOutcome, "record the turn's outcome, and judge a turn that ran no prompt of the daemon's from it: a refusal that cannot clear fails the claim",
		turnOutcome, []ClaimState{StateFailed}, live...)
	t.ignore(onTurnOutcome, "no launch has minted a boot token", StateQueued)
	t.ignore(onTurnOutcome, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onTurnOutcome, "the claim is suspended and its process stopped", StateSuspended)
	t.ignore(onTurnOutcome, failedClaim, StateFailed)
	t.ignore(onTurnOutcome, retiredClaim, StateRetired)

	t.row(onCompact, "take the claim for a compaction of its session", compactStart, []ClaimState{StateWorking}, prompted...)
	t.ignore(onCompact, "the claim is busy: a turn is running, or its session is already being compacted", StateWorking)
	t.ignore(onCompact, "the agent is not ready, so it has no session to compact", unready...)
	t.ignore(onCompact, "no process of this claim is running, so it has no session to compact", gone...)

	t.row(onCompactEnded, "the compaction is over: reset the run of provider errors it cleared, and send the owed task", compactEnded,
		[]ClaimState{StateReady, StateIdle, StateWorking, StateLaunching, StateFailed}, StateWorking)
	t.ignore(onCompactEnded, "the claim is not in a compaction: the process it ran on was let go first", prompted...)
	t.ignore(onCompactEnded, "the agent is not ready, so the compaction's process is gone", unready...)
	t.ignore(onCompactEnded, "no process of this claim is running, so the compaction's own is gone", gone...)

	t.row(onResumePause, "the project's pause is over: drop that pause's held suspension, let out the launch its gate held, and send the task that waits", resumePause,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, slices.Concat(live, processless)...)

	t.row(onMessageMarked, "a wake for a waiting message marks the claim: its paced wake goes to the message queue", messageMarked,
		nil, slices.Concat(live, processless)...)

	t.row(onPodSessionTaken, "record the current process's taken pod-session registration", podSessionTaken,
		nil, slices.Concat(live, processless)...)

	t.row(onSignOffMarked, "the merger's start after the owner's sign-off marks the claim: its paced wake goes to the first queue", signOffMarked,
		nil, slices.Concat(live, processless)...)
}

type builder struct{ rules map[key]rule }

func build(fill func(*builder)) map[key]rule {
	b := &builder{rules: map[key]rule{}}
	fill(b)
	return b.rules
}

func (b *builder) put(k key, r rule) {
	if _, taken := b.rules[k]; taken {
		panic(fmt.Sprintf("supervise: two rules for %s in %s", k.kind, k.state))
	}
	b.rules[k] = r
}

func (b *builder) row(kind eventKind, name string, act func(*Machine, context.Context, Event) error, to []ClaimState, states ...ClaimState) {
	for _, state := range states {
		b.put(key{state, kind}, rule{name: name, to: to, act: act})
	}
}

func (b *builder) ignore(kind eventKind, reason string, states ...ClaimState) {
	for _, state := range states {
		b.put(key{state, kind}, rule{ignore: reason})
	}
}

func observe(m *Machine, ctx context.Context, ev Event) error {
	return m.judge(ctx, ev.(RuntimeObservation).Observation, func(ctx context.Context) error {
		if err := m.ensureEnrolled(ctx); err != nil {
			return err
		}
		if m.claim.State == StateWorking {
			return m.askTurnOver(ctx, ev)
		}
		return m.sendPending(ctx)
	}, TimerProbe, m.deps.Timeouts.Probe)
}

func helloed(m *Machine, ctx context.Context, _ Event) error {
	m.claim.State = StateShimConnected
	m.armRegistration()
	if err := m.persist(ctx); err != nil {
		return err
	}
	return m.ensureEnrolled(ctx)
}

func enrolledOnly(m *Machine, ctx context.Context, _ Event) error { return m.ensureEnrolled(ctx) }

func reconnected(m *Machine, ctx context.Context, _ Event) error {
	if m.send != nil {
		m.helloDuringSend = true
	}
	if err := m.ensureEnrolled(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func reconnectedMidTurn(m *Machine, ctx context.Context, ev Event) error {
	if err := m.ensureEnrolled(ctx); err != nil {
		return err
	}
	if !m.askFirst {
		return nil
	}
	return m.askTurnOver(ctx, ev)
}

const unansweredAsksWarn = 3

func (m *Machine) askTurnOver(ctx context.Context, ev Event) error {
	reconcile := !m.askFirst && !m.busyTurn
	if reconcile {
		p := m.claim.Pending
		if p == nil || p.Phase == "" || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() ||
			m.compacting != nil || m.awaitsResult() {
			return nil
		}
		if _, open := m.claim.OpenTurn(); !m.turnStartRead && !open {
			return nil
		}
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		return nil
	}
	streaming, answered := m.streaming(ctx, conn)
	if !answered {
		if m.askFirst || m.busyTurn {
			m.unansweredAsks++
			level := slog.LevelInfo
			if m.unansweredAsks >= unansweredAsksWarn {
				level = slog.LevelWarn
			}
			unanswered := "supervise: the agent did not say whether the turn an earlier daemon saw start is over; the claim stays working and the next sweep asks again"
			if m.busyTurn {
				unanswered = "supervise: the agent did not say whether the turn it reported is over; the claim stays working and the next sweep asks again"
			}
			m.log.Log(ctx, level, unanswered, "unanswered", m.unansweredAsks)
		}
		return nil
	}
	m.unansweredAsks = 0
	if streaming {
		m.askFirst = false
		return nil
	}
	if reconcile {
		p := m.claim.Pending
		m.log.Info("supervise: the agent is in no prompt; a turn that held an unread phase task is over",
			"delivery", p.ID, "phase", string(p.Phase))
	} else {
		over := "supervise: the turn an earlier daemon saw start is over"
		if m.busyTurn {
			over = "supervise: the agent is in no prompt; the turn it reported is over"
		}
		if m.awaitsResult() {
			m.log.Info(over, "outstanding", m.outstanding)
		} else {
			m.log.Info(over)
		}
	}
	m.forgetOutstanding()
	return turnEnded(m, ctx, ev)
}

func closed(m *Machine, ctx context.Context, _ Event) error {
	return m.probe(ctx, nothing, TimerProbe, m.deps.Timeouts.Probe)
}

func reprobe(m *Machine, ctx context.Context, _ Event) error {
	return m.probe(ctx, nothing, TimerProbe, m.deps.Timeouts.Probe)
}

func acked(m *Machine, ctx context.Context, ev Event) error {
	again := m.waitedOutOf(m.claim.Pending.ID) && m.acknowledgedPrompt()
	p := m.takeAck(ev)
	if !p.ConfirmedAt.IsZero() {
		_, err := m.recordSessionAgent(ctx, p)
		return err
	}
	if again {
		if conn, ok := m.deps.Conns.Conn(m.claim.Token); ok {
			if streaming, _ := m.streaming(ctx, conn); streaming {
				return m.recordAgentTurn(ctx, waitedOutTurnLog)
			}
		}
	}
	m.markRead(p)
	m.copyTurnNews(p)
	if !m.processGone {
		m.arm(TimerTurn, m.deps.Timeouts.RPC, p.ID)
	}
	if recorded, err := m.recordSessionAgent(ctx, p); recorded || err != nil {
		return err
	}
	return m.putPending(ctx)
}

func (m *Machine) recordSessionAgent(ctx context.Context, p *Delivery) (recorded bool, err error) {
	if m.claim.SessionAgent != "" || p.Agent == "" {
		return false, nil
	}
	m.claim.SessionAgent = p.Agent
	return true, m.saved(m.claimWriteFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx)))
}

func (m *Machine) takeAck(ev Event) *Delivery {
	m.helloDuringSend, m.heldSend, m.unansweredPrompt = false, "", unansweredSend{}
	p := m.claim.Pending
	m.awaitResult(p.ID)
	if a, ok := ev.(PromptAcked); ok {
		m.notePrompt(p.ID, a.Request, true)
	}
	return p
}

func ackedInTurn(m *Machine, ctx context.Context, ev Event) error {
	if m.compacting != nil && m.claim.Pending.ConfirmedAt.IsZero() {
		return acked(m, ctx, ev)
	}
	p := m.takeAck(ev)
	_, err := m.recordSessionAgent(ctx, p)
	return err
}

func refused(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(PromptRefused)
	held := m.heldSend == r.DeliveryID && errors.Is(r.Err, runtime.ErrPromptUnanswered)
	m.heldSend = ""
	if held {
		m.keepHeldPrompt(r)
		return nil
	}
	resend := m.helloDuringSend
	m.helloDuringSend = false
	p := m.claim.Pending
	unanswered := p.ID == r.DeliveryID && errors.Is(r.Err, runtime.ErrPromptUnanswered)
	earlier := p.ID == r.DeliveryID && !unanswered && m.unansweredPrompt.delivery == p.ID &&
		!agentAnswered(sendOutcome(r.Err))
	kept := (unanswered || earlier) && !p.ConfirmedAt.IsZero() && !m.awaitsResult()
	if unanswered {
		m.unansweredPrompt = unansweredSend{delivery: r.DeliveryID, request: r.Request}
	}
	untold, cleared, handshakeMoved := false, false, false
	switch {
	case kept:
		m.doubtConfirmation(p.ID, doubtEventUnanswered)
	case !m.awaitsResult():
		cleared, handshakeMoved = m.takeBackConfirmation(p)
		untold = m.untellBy(p.ID)
		m.disownTurn()
	}
	outcome := m.agentRefusalOutcome(ctx, sendOutcome(r.Err))
	if agentAnswered(outcome) {
		if m.unansweredPrompt.delivery == r.DeliveryID {
			m.unansweredPrompt = unansweredSend{}
		}
	}
	level, msg := slog.LevelWarn, "supervise: the agent refused the prompt"
	args := []any{"delivery", r.DeliveryID}
	switch outcome {
	case runtime.OutcomeAgentBusy:
		msg = "supervise: the agent refused the prompt; it is in a turn of its own, whose end sends the task again"
		if m.awaitsResult() {
			level, msg = slog.LevelInfo, "supervise: the agent refused the prompt; it is busy with the turn of an earlier prompt of this task, whose result settles the task"
			args = append(args, "outstanding", m.outstanding)
		}
	case runtime.OutcomeTransportLost:
		msg = "supervise: the prompt was lost to the transport; the delivery waits"
	default:
		args = append(args, "outcome", string(outcome))
	}
	p.SendFailures++
	p.LastSendFailureAt = m.deps.Clock.Now()
	p.LastSendError = m.logFarSideError(ctx, level, msg, r.Err, args...)
	var err error
	if untold || handshakeMoved {
		err = m.saved(m.writeFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx)))
	} else {
		err = m.putPending(ctx)
	}
	if err != nil {
		m.carryTakeBack(cleared)
		m.log.Warn("supervise: the failed send was not recorded on the delivery; settle writes it again and the charge goes on",
			"delivery", r.DeliveryID, "error", err)
	}
	if err := m.chargePrompt(ctx, outcome); err != nil {
		return err
	}
	if outcome == runtime.OutcomeAgentBusy {
		return m.recordBusyTurn(ctx)
	}
	if resend && outcome == runtime.OutcomeTransportLost {
		return m.sendPending(ctx)
	}
	return nil
}

func refusedElsewhere(m *Machine, ctx context.Context, r StreamLateRefusal) (bool, error) {
	p := m.claim.Pending
	switch {
	case r.Unanswered:
		return true, m.unansweredRefused(ctx, r)
	case m.answersAnotherSend(r):
		m.log.Info("supervise: a late refusal names another send of the task than the one acknowledged last; that send's mark and wait stand",
			"delivery", r.DeliveryID, "request", r.Request, "outcome", string(r.Outcome), "error", r.Error)
		if m.waitedOut.request == r.Request {
			m.waitedOut = waitedOut{}
		}
		return true, nil
	case m.takesBackConfirmed(r):
		m.log.Warn("supervise: a replayed refusal names the prompt a foreign turn confirmed; the task goes back unread",
			"delivery", r.DeliveryID, "outcome", string(r.Outcome), "error", r.Error)
		m.answered(r.DeliveryID)
		err := m.takeBackPending(ctx, taskUnread)
		m.disownTurn()
		return true, err
	case m.waitedOutOf(r.DeliveryID):
		return true, m.waitedOutAnswer(ctx, r.DeliveryID, taskUnread, m.agentRefusalOutcome(ctx, r.Outcome), "refused: "+r.Error)
	case m.answersAnEarlierSend(r):
		m.log.Warn("supervise: a refused prompt had marked the task as read; the mark is cleared",
			"delivery", r.DeliveryID, "replayed", r.Replayed, "outcome", string(r.Outcome), "error", r.Error)
		if _, awaiting := m.timers[TimerTurn]; awaiting && r.DeliveryID == p.ID && m.agentRefusalOutcome(ctx, r.Outcome) == runtime.OutcomeAgentBusy {
			m.answeredBusy = p.ID
		}
		return true, m.markUnread(ctx)
	}
	return false, nil
}

func (m *Machine) unansweredRefused(ctx context.Context, r StreamLateRefusal) error {
	mark := m.unansweredPrompt
	if mark.delivery == r.DeliveryID && (r.Request == "" || mark.request == "" || r.Request == mark.request) {
		m.unansweredPrompt = unansweredSend{}
	}
	p := m.claim.Pending
	doubted := p != nil && p.ID == r.DeliveryID && m.send == nil && !m.awaitsResult() &&
		m.restoredDoubtStands() && m.restoredDoubt.event == doubtEventUnanswered
	if !doubted {
		m.log.Info("supervise: the agent refused a prompt after its send's wait ran out; no turn is taken for it",
			"delivery", r.DeliveryID, "request", r.Request, "outcome", string(r.Outcome), "error", r.Error)
		return nil
	}
	m.log.Warn("supervise: the agent refused a prompt after its send's wait ran out; the turn taken for it was not its own, and the task goes back unread",
		"delivery", r.DeliveryID, "request", r.Request, "outcome", string(r.Outcome), "error", r.Error)
	m.answered(r.DeliveryID)
	err := m.takeBackPending(ctx, taskUnread)
	m.disownTurn()
	return err
}

func (m *Machine) takesBackConfirmed(r StreamLateRefusal) bool {
	p := m.claim.Pending
	return r.Replayed && p != nil && r.DeliveryID == p.ID && !p.ConfirmedAt.IsZero() &&
		m.send == nil && m.sentThrough < r.ConnSequence
}

func (m *Machine) answersAnEarlierSend(r StreamLateRefusal) bool {
	return r.Replayed || r.ConnSequence != 0 && r.ConnSequence < m.sentThrough
}

type sentPrompts struct {
	delivery string
	read     map[string]bool
	acked    string
}

func (m *Machine) notePrompt(delivery, request string, acked bool) {
	if request == "" || pendingID(m.claim.Pending) != delivery {
		return
	}
	if m.prompts.delivery != delivery {
		m.prompts = sentPrompts{delivery: delivery, read: map[string]bool{}}
	}
	m.prompts.read[request] = true
	if acked {
		m.prompts.acked = request
	}
}

func (m *Machine) readSend(r StreamLateRefusal) bool {
	return r.Request != "" && m.prompts.delivery == r.DeliveryID && m.prompts.read[r.Request]
}

func (m *Machine) answersAnotherSend(r StreamLateRefusal) bool {
	p := m.prompts
	if r.Request == "" || p.delivery != r.DeliveryID || p.acked == "" || r.Request == p.acked {
		return false
	}
	return p.read[r.Request] || m.send == nil
}

func restoredPrompts(p *Delivery) sentPrompts {
	if p == nil || p.MarkedBy == "" || p.MarkedBy == p.ID {
		return sentPrompts{}
	}
	return sentPrompts{delivery: p.ID, read: map[string]bool{p.MarkedBy: true}, acked: p.MarkedBy}
}

func refusedUnprompted(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(StreamLateRefusal)
	if done, err := refusedElsewhere(m, ctx, r); done {
		return err
	}
	m.log.Warn("supervise: a prompt was refused while no process can be prompted; the task goes back unread",
		"delivery", r.DeliveryID, "state", string(m.claim.State), "outcome", string(r.Outcome), "error", r.Error)
	m.answered(r.DeliveryID)
	return m.takeBackPending(ctx, taskUnread)
}

func lateRefused(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(StreamLateRefusal)
	earlier := r.Unanswered || m.answersAnEarlierSend(r) || m.readSend(r)
	if send := m.send; send != nil && send.id == r.DeliveryID && !earlier {
		send.resulted = true
	}
	if done, err := refusedElsewhere(m, ctx, r); done {
		return err
	}
	m.answered(r.DeliveryID)
	outcome := m.agentRefusalOutcome(ctx, r.Outcome)
	if outcome != runtime.OutcomeAgentBusy {
		m.log.Warn("supervise: the agent refused an acknowledged prompt and is in no turn",
			"delivery", r.DeliveryID, "outcome", string(outcome), "error", r.Error)
		return m.promptFailed(ctx, outcome, taskUnread)
	}
	m.log.Warn("supervise: the agent refused an acknowledged prompt; it is in a turn of its own",
		"delivery", r.DeliveryID, "error", r.Error)
	return errors.Join(m.promptFailed(ctx, outcome, taskUnread), m.recordBusyTurn(ctx))
}

func (m *Machine) recordBusyTurn(ctx context.Context) error {
	return m.recordAgentTurn(ctx, "supervise: the agent's busy answer records the claim working; its task waits for the end of the turn the agent is in")
}

func (m *Machine) recordAgentTurn(ctx context.Context, line string) error {
	if state := m.claim.State; state != StateReady && state != StateIdle {
		return nil
	}
	m.claim.State = StateWorking
	m.busyTurn = true
	m.log.Info(line, "delivery", pendingID(m.claim.Pending), "outstanding", m.outstanding)
	m.startTurn("")
	if err := m.durableWrite(ctx, StateWorking, m.persist); err != nil {
		return err
	}
	return m.putStep(ctx, StepRecord{TurnStartedAt: m.deps.Clock.Now()})
}

func turnStarted(m *Machine, ctx context.Context, ev Event) error {
	m.lostCompaction = nil
	m.claim.State = StateWorking
	return m.beginTurn(ctx, ev.(StreamTurnStart), m.startTurn)
}

func (m *Machine) beginTurn(ctx context.Context, start StreamTurnStart, dateStart func(delivery string)) error {
	p := m.claim.Pending
	news, basis := m.turnAnswers(ctx)
	own := p != nil && p.ConfirmedAt.IsZero() && (start.DeliveryID == p.ID || (start.DeliveryID == "" && basis != turnNone))
	persist, task := m.persist, ""
	if own {
		confirm := m.confirmCarrying
		if start.DeliveryID == "" {
			switch basis {
			case turnByQuestion:
				confirm = m.confirmByQuestion
			case turnByUnansweredPrompt:
				confirm = func(ctx context.Context, news []byte) error {
					return m.confirmInDoubt(ctx, news, doubtEventUnanswered)
				}
			}
		}
		if basis != turnBySend {
			m.unansweredPrompt = unansweredSend{}
		}
		persist, task = func(ctx context.Context) error { return confirm(ctx, news) }, p.ID
	}
	dateStart(task)
	err := m.durableWrite(ctx, StateWorking, persist)
	if err != nil {
		return err
	}
	return m.putStep(ctx, StepRecord{TurnStartedAt: m.deps.Clock.Now()})
}

func toolStepped(m *Machine, ctx context.Context, ev Event) error {
	s := ev.(StreamToolStep)
	now := m.deps.Clock.Now()
	step := StepRecord{At: now}
	if m.staleStep(s) {
		step.At = time.Time{}
	}
	switch {
	case s.CallID == "":
	case s.End:
		open, held := m.takeOpenCall(s.CallID)
		if !held {
			m.log.Info("supervise: a tool call ended whose start this daemon never read; its arguments are unmeasured",
				"tool", s.Tool, "call", s.CallID)
		}
		step.Tool, step.CallID = s.Tool, s.CallID
		step.ArgsBytes, step.ArgsHash, step.StartedAt = open.argsBytes, open.argsHash, open.startedAt
		step.EndedAt = now
	default:
		open := openCall{argsBytes: s.ArgsBytes, argsHash: s.ArgsHash, startedAt: now}
		m.holdOpenCall(s.CallID, open)
		step.Tool, step.CallID = s.Tool, s.CallID
		step.ArgsBytes, step.ArgsHash, step.StartedAt = open.argsBytes, open.argsHash, open.startedAt
	}
	return m.putStep(ctx, step)
}

func (m *Machine) staleStep(s StreamToolStep) bool {
	conn, connected := m.deps.Conns.Conn(m.claim.Token)
	return !connected || s.ConnSequence < conn.Sequence()
}

func turnStartedWhileBusy(m *Machine, ctx context.Context, ev Event) error {
	m.lostCompaction = nil
	if m.busyTurn {
		m.busyTurn = false
		return m.beginTurn(ctx, ev.(StreamTurnStart), m.busyTurnBegun)
	}
	if _, open := m.claim.OpenTurn(); m.compacting == nil && open {
		if m.turnStartRead && ev.(StreamTurnStart).DeliveryID == "" {
			m.logRunInOpenTurn()
		}
		m.turnStartRead = true
		return nil
	}
	if m.compacting != nil {
		if m.compacting.inTurn && m.turnStartRead && ev.(StreamTurnStart).DeliveryID == "" {
			m.logTurn(turnEndedLine, m.turnsDelivery, "endRead", false)
		}
		m.compacting.inTurn, m.compacting.back = true, StateIdle
	} else {
		m.askFirst = false
	}
	m.log.Info("supervise: a turn started while this claim works for a compaction; the claim is left working for it",
		"generation", m.claim.Generation, "compactionKnown", m.compacting != nil)
	return m.beginTurn(ctx, ev.(StreamTurnStart), m.startTurn)
}

func (m *Machine) logRunInOpenTurn() {
	m.logTurn(turnEndedLine, m.turnsDelivery, "endRead", false)
	m.turnsDelivery = ""
	m.logTurn(turnStartedLine, "", "inOpenTurn", true)
}

func (m *Machine) busyTurnBegun(delivery string) {
	m.clearTurnUndo()
	m.claim.LastTurnStart = m.deps.Clock.Now()
	if delivery != "" {
		m.turnsDelivery = delivery
	}
	m.turnStartRead = true
	m.logTurn("supervise: the turn the agent reported has begun", delivery)
}

func turnEnded(m *Machine, ctx context.Context, _ Event) error {
	m.clearTurnUndo()
	m.endTurn()
	m.claim.LastTurnEnd = m.deps.Clock.Now()
	m.claim.Budgets.Deaths = 0
	m.claim.SessionRun.Ends, m.claim.SessionRun.Endings, m.claim.SessionRun.TurnFinished = 0, nil, true
	if m.compacting != nil {
		m.log.Info("supervise: a turn ended while this claim's session is being compacted; the claim stays working until the compaction ends")
		m.compacting.inTurn, m.compacting.back = false, StateIdle
		return nil
	}
	m.askFirst, m.busyTurn = false, false
	m.lostCompaction = nil
	if m.held != nil && !m.stopWaitsForResult() {
		if err := m.suspendHeldAtEnd(ctx, StateIdle); err != nil {
			if m.held == nil {
				return err
			}
			m.claim.State = StateIdle
			return errors.Join(err, m.persist(ctx))
		}
		return nil
	}
	m.claim.State = StateIdle
	if err := m.persist(ctx); err != nil {
		return err
	}
	if err := m.settle(ctx); err != nil {
		return err
	}
	if m.resultPending() {
		return nil
	}
	return m.afterTurn(ctx)
}

func (m *Machine) afterTurn(ctx context.Context) error {
	if held := m.staleRelaunch; held != nil {
		m.staleRelaunch = nil
		if err := m.refreshPlugin(ctx, *held, nil); err != nil {
			return err
		}
	}
	if held := m.turnRepoint; held != nil {
		m.turnRepoint = nil
		if loc := m.claim.Locator; loc != nil && loc.Incarnation == held.Locator.Incarnation && m.claim.State != StateWorking && HoldsCapability(m.claim.State) {
			if err := m.repoint(ctx, *held); err != nil {
				return err
			}
		}
	}
	m.reviewTurnEnded(ctx)
	return m.sendPending(ctx)
}

func blindTurnEnded(m *Machine, ctx context.Context, _ Event) error {
	m.reviewTurnEnded(ctx)
	p := m.claim.Pending
	if p == nil || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
		return nil
	}
	m.log.Info("supervise: a turn this daemon never saw begin has ended; the task it holds unread is sent now",
		"delivery", p.ID, "phase", string(p.Phase), "generation", p.Generation)
	return m.sendPending(ctx)
}

func projectReleaseCleared(m *Machine, ctx context.Context, _ Event) error { return m.sendPending(ctx) }

func promptResulted(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(StreamPromptResult)
	if send := m.send; send != nil && send.id == r.DeliveryID {
		send.resulted = true
	}
	if m.unansweredPrompt.delivery == r.DeliveryID {
		m.unansweredPrompt = unansweredSend{}
	}
	if !r.AgentInvoked {
		m.completedTask = ""
		outcome := m.agentRefusalOutcome(ctx, r.Outcome)
		if m.waitedOutOf(r.DeliveryID) {
			why := "acknowledged, and Oh My Pi ran no turn for it"
			if r.Error != "" {
				why += ": " + r.Error
			}
			return m.waitedOutAnswer(ctx, r.DeliveryID, outcome != runtime.OutcomeAgentBusy, outcome, why)
		}
		m.answered(r.DeliveryID)
		if outcome != runtime.OutcomeAgentBusy {
			m.log.Warn("supervise: acknowledged, and Oh My Pi ran no turn for the prompt",
				"delivery", r.DeliveryID, "outcome", string(outcome), "error", r.Error)
			return m.promptFailed(ctx, outcome, taskRead)
		}
		m.log.Warn("supervise: Oh My Pi ran no turn for the prompt; it is in a turn of its own, whose end sends the task again",
			"delivery", r.DeliveryID, "error", r.Error)
		return errors.Join(m.promptFailed(ctx, outcome, taskUnread), m.recordBusyTurn(ctx))
	}
	ran, acknowledged := m.promptNews(r.DeliveryID)
	m.forgetOutstanding()
	m.waitedOut = waitedOut{}
	if _, err := m.recordSessionAgent(ctx, m.claim.Pending); err != nil {
		return err
	}
	m.completedTask = ""
	if r.Status == shimwire.PromptStatusCompleted && r.Error == "" {
		m.completedTask = m.claim.Pending.ID
	}
	if r.Error != "" {
		if err := m.providerErrored(ctx, r); err != nil {
			return err
		}
		return m.stopAtResult(ctx)
	}
	m.ranTask = m.claim.Pending.ID
	again := m.claim.EndedWork.SentAgain == m.ranTask
	if again {
		m.claim.EndedWork.SentAgain = ""
	}
	ended := false
	if !m.refusedTurnAfter(r.TurnSequence) {
		ended = m.providerErrorRunOver("supervise: a turn of this task ended with no provider error; the run of provider errors is over",
			"delivery", r.DeliveryID)
	}
	if ended || again {
		if err := m.persist(ctx); err != nil {
			return err
		}
	}
	if p := m.claim.Pending; p.ConfirmedAt.IsZero() {
		m.log.Info("supervise: the task's prompt ran a turn the daemon never matched to it; confirming it from the result",
			"delivery", r.DeliveryID)
		if !acknowledged {
			ran = m.acknowledgedNews(p)
		}
		if err := m.confirmCarrying(ctx, ran); err != nil {
			return err
		}
	}
	var unsaved error
	if p := m.claim.Pending; !p.Ran {
		p.Ran = true
		if unsaved = m.markDeliveryRan(ctx); unsaved != nil && m.refusal != nil {
			return unsaved
		}
	}
	var err error
	switch {
	case m.claim.State == StateWorking:
		err = m.sendPending(ctx)
	case m.pauseHoldAtResult():
		err = m.suspendHeld(ctx)
	default:
		if err = m.settle(ctx); err == nil {
			err = m.afterTurn(ctx)
		}
	}
	return errors.Join(unsaved, err)
}

type waitedOut struct {
	id         string
	generation uint64
	request    string
}

func (m *Machine) waitedOutOf(id string) bool {
	w := m.waitedOut
	return w.id != "" && w.id == id && w.generation == m.claim.Generation && pendingID(m.claim.Pending) == id
}

func (m *Machine) waitedOutAnswer(ctx context.Context, id string, read bool, o runtime.Outcome, why string) error {
	m.answered(id)
	m.waitedOut = waitedOut{}
	m.disarm(TimerTurn)
	p := m.claim.Pending
	busy := o == runtime.OutcomeAgentBusy
	record := busy && p.ConfirmedAt.IsZero()
	if !p.ConfirmedAt.IsZero() && !m.sendUnanswered() {
		m.log.Warn("supervise: a prompt whose wait for its turn ran out was answered with no turn, so the turn taken for it was another's; the task goes back to waiting",
			"delivery", id, "pending", p.ID, "outcome", string(o), "why", why)
		err := m.takeBackPending(ctx, read)
		m.disownTurn()
		if err != nil {
			return err
		}
		if m.claim.State == StateIdle {
			return m.afterTurn(ctx)
		}
		if busy {
			return m.recordBusyTurn(ctx)
		}
		return nil
	}
	m.log.Info("supervise: a prompt whose wait for its turn ran out was answered with no turn; it was charged when the wait ran out, so nothing more is charged",
		"delivery", id, "outcome", string(o), "why", why)
	if read {
		return nil
	}
	if record {
		return errors.Join(m.markUnread(ctx), m.recordBusyTurn(ctx))
	}
	return m.markUnread(ctx)
}

func (m *Machine) resultPending() bool {
	p := m.claim.Pending
	if p == nil {
		return false
	}
	if m.sendUnanswered() && m.send.id == p.ID {
		return true
	}
	if !m.awaitsResult() && !m.restoredDoubtStands() {
		return false
	}
	switch m.claim.State {
	case StateReady, StateIdle, StateWorking:
		return true
	}
	return false
}

func (m *Machine) sendUnanswered() bool {
	return m.send != nil && !m.send.resulted
}

const restoredDoubtTurnLog = "supervise: the agent is in a prompt at the bound of a task whose confirmation is in doubt; the claim is recorded working for that prompt's turn, and the bound counts again from its end"

const waitedOutTurnLog = "supervise: the shim answered the send from its record of the task's prompt, whose wait for its turn ran out; the agent holds that prompt, and the claim is recorded working for its turn"

func (m *Machine) restoredResultWaits() bool {
	if m.rereadOwed != "" || !m.restoredDoubtStands() {
		return false
	}
	if state := m.claim.State; state != StateReady && state != StateIdle {
		return false
	}
	if m.sendUnanswered() && m.send.id == m.claim.Pending.ID {
		return false
	}
	_, connected := m.deps.Conns.Conn(m.claim.Token)
	return connected
}

func (m *Machine) armRestoredResult() {
	if !m.restoredResultWaits() {
		return
	}
	id := m.claim.Pending.ID
	if a, armed := m.timers[TimerRestoredResult]; armed && a.deliveryID == id {
		return
	}
	doubt := &m.restoredDoubt
	if doubt.due.IsZero() {
		doubt.due = m.deps.Clock.Now().Add(m.deps.Timeouts.RPC)
		if until, waits := m.writesWait(); waits && until.After(doubt.due) {
			doubt.due = until
		}
	}
	m.armAt(TimerRestoredResult, doubt.due, id)
}

func restoredResultDue(m *Machine, ctx context.Context, _ Event) error {
	if !m.restoredResultWaits() {
		return nil
	}
	if m.acknowledgedPrompt() {
		conn, _ := m.deps.Conns.Conn(m.claim.Token)
		if streaming, _ := m.streaming(ctx, conn); streaming {
			return m.recordAgentTurn(ctx, restoredDoubtTurnLog)
		}
	}
	m.forgetOutstanding()
	doubt, event := m.claim.Pending.ID, m.restoredDoubt.event
	err := m.takeBackPending(ctx, taskRead)
	m.log.Info(ResentInDoubtLine, "delivery", doubt, "event", event)
	if err != nil {
		return err
	}
	return m.afterTurn(ctx)
}

func bootInterval(m *Machine, ctx context.Context, _ Event) error {
	return m.probe(ctx, func(context.Context) error {
		m.arm(TimerBoot, m.deps.Timeouts.Boot, "")
		return nil
	}, TimerBoot, m.deps.Timeouts.Boot)
}

func registrationDeadline(m *Machine, ctx context.Context, _ Event) error {
	if m.held != nil && m.held.By.Holds() {
		return m.suspendHeld(ctx)
	}
	never := "never registered"
	if m.claim.State == StateRegistered {
		never = "registered and never said it was ready"
	}
	return m.probe(ctx, func(ctx context.Context) error {
		if err := m.checkLaunch(ctx); err != nil {
			m.arm(TimerRegistration, m.deps.Timeouts.Probe, "")
			return fmt.Errorf("retire %s, whose agent %s: %w", m.claim.Token, never, err)
		}
		incarnation := m.claim.Locator.Incarnation
		o := m.endOutcome(runtime.OutcomeNeverRegistered, "the registration deadline")
		fails := m.relaunchSpends(o)
		if !fails {
			if err := m.suspendProcess(ctx, endNeverReady(never)); err != nil {
				m.arm(TimerRegistration, m.deps.Timeouts.Probe, "")
				return fmt.Errorf("retire %s, whose agent %s: suspend: %w", m.claim.Token, never, err)
			}
		}
		args := []any{"incarnation", incarnation}
		if Charges(o) {
			args = append(args, "launchFailure", m.claim.Budgets.LaunchFailures+1, "limit", m.deps.Limits.LaunchFailures)
		}
		m.log.Warn("supervise: the agent "+never+"; retired its process", args...)
		if Charges(o) {
			m.sessionEnded("its agent " + never)
		}
		if fails {
			m.recordEnd(ctx, endNeverReady(never), "", false, false, false)
			_, err := m.chargeRelaunch(ctx, o)
			return err
		}
		return m.relaunchAfterFailure(ctx, o, noEnd, nil)
	}, TimerRegistration, m.deps.Timeouts.Probe)
}

func noTurn(m *Machine, ctx context.Context, _ Event) error {
	if id, held := m.heldPrompt(); held {
		m.answeredBusy = ""
		m.answered(id)
		m.log.Warn("supervise: the prompt the handoff held started no turn; its task goes again under its id once nothing holds it, charged nothing",
			"delivery", id)
		return m.sendPending(ctx)
	}
	outcome, read := runtime.OutcomeNoTurnStarted, taskRead
	if p := m.claim.Pending; p != nil && m.answeredBusy == p.ID {
		outcome, read = runtime.OutcomeAgentBusy, taskUnread
	}
	m.log.Warn("supervise: acknowledged, and no turn started within the wait", "wait", m.deps.Timeouts.RPC,
		"delivery", pendingID(m.claim.Pending), "outcome", string(outcome))
	w := waitedOut{id: pendingID(m.claim.Pending), generation: m.claim.Generation}
	if m.prompts.delivery == w.id {
		w.request = m.prompts.acked
	}
	m.waitedOut = w
	return m.promptFailed(ctx, outcome, read)
}

func spawn(m *Machine, ctx context.Context, ev Event) error {
	spawn, start := ev.(RequestSpawn), m.claim.Start
	if !spawn.Unfinished {
		start = spawn.Start
		if err := m.startHolds(ctx, start); err != nil {
			return err
		}
	}
	return m.revive(ctx, "spawn", exemptWake(ev), true, spawn.Place, start, "", m.takingReadmission(spawn.Readmission))
}

func register(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(RequestRegister)
	if err := checkSessionNames(r.Session, r.SessionFile, m.paneDataDirs()); err != nil {
		return err
	}
	if err := m.holdRecorded(ctx, r.Session, r.SessionFile); err != nil {
		return err
	}
	m.claim.Session, m.claim.SessionFile = r.Session, r.SessionFile
	m.claim.SessionRun.Profile = cmp.Or(m.claim.LaunchProfile, m.claim.SessionRun.Profile, runtime.LegacyRoleProfile)
	m.registeredPods.add(locatorPod(m.claim.Locator))
	m.claim.AgentResumeGeneration = 0
	m.claim.CapabilityHash = bytes.Clone(r.CapabilityHash)
	m.claim.PluginContract = r.PluginContract
	if r.PluginContract == m.deps.PluginContract {
		m.claim.PluginRelaunchFor = 0
	}
	m.claim.State = StateRegistered
	m.disarm(TimerBoot)
	m.armRegistration()
	if err := m.persist(ctx); err != nil {
		return err
	}
	m.registered(ctx)
	if err := m.staleRegistration(ctx, r.PluginContract); err != nil {
		return err
	}
	return m.ensureEnrolled(ctx)
}

func reregister(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(RequestRegister)
	if err := checkSessionNames(r.Session, r.SessionFile, m.paneDataDirs()); err != nil {
		return err
	}
	if err := m.holdRecorded(ctx, r.Session, r.SessionFile); err != nil {
		return err
	}
	m.claim.SessionFile = r.SessionFile
	m.claim.CapabilityHash = bytes.Clone(r.CapabilityHash)
	m.claim.PluginContract = r.PluginContract
	if r.PluginContract == m.deps.PluginContract {
		m.claim.PluginRelaunchFor = 0
	}
	if err := m.persist(ctx); err != nil {
		return err
	}
	m.registered(ctx)
	return m.staleRegistration(ctx, r.PluginContract)
}

func ready(m *Machine, ctx context.Context, _ Event) error {
	m.keptPlace = wakepace.KeptPlace{}
	m.claim.WakePlace = nil
	m.claim.State = StateReady
	m.lostCause = ""
	m.claim.LastReady = m.deps.Clock.Now()
	if a := &m.claim.Abandoned; m.claim.Role == claim.RoleController && a.Tells() && !a.ReadyNamed {
		a.ReadyNamed = true
		m.log.Info(freshSessionReadyLine, "oldSession", a.Session, "newSession", m.claim.Session, "reason", a.Why)
	}
	m.claim.Budgets.LaunchFailures, m.claim.PendingCause = 0, ""
	m.clearLaunchFailures()
	m.claim.LastStartFailure, m.claim.LastStartFailureAt = "", time.Time{}
	if !m.launchMet() {
		m.claim.StartOwedSince, m.claim.StartOwedGeneration = time.Time{}, 0
	}
	m.disarm(TimerRegistration)
	if m.held != nil {
		return m.suspendHeld(ctx)
	}
	return finishReady(m, ctx)
}

func finishReady(m *Machine, ctx context.Context) error {
	if err := m.durableWrite(ctx, StateReady, m.persist); err != nil {
		return err
	}
	if err := m.queueRelaunch(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func reready(m *Machine, ctx context.Context, _ Event) error {
	if m.held != nil {
		return m.suspendHeld(ctx)
	}
	return finishReady(m, ctx)
}

func resume(m *Machine, ctx context.Context, ev Event) error {
	by := ev.(RequestResume).By
	if err := askedBy(m, "resume", by); err != nil {
		return err
	}
	if err := m.current().HeldAgainst(by); err != nil {
		return &RefusedError{State: m.claim.State, Request: "resume", Err: err}
	}
	if err := m.resumeRefusal(ctx, "resume", StartWork{}); err != nil {
		return err
	}
	return m.revive(ctx, "resume", exemptWake(ev), true, nil, StartWork{}, "", nil)
}

func (m *Machine) resumeRefusal(ctx context.Context, request string, start StartWork) error {
	if m.claim.SessionOfAnotherAgent(start.Agent) || m.claim.Session == "" {
		return nil
	}
	var err error
	if m.claim.SessionFile == "" {
		err = m.holdByID(ctx, m.claim.Session)
	} else {
		err = m.holdRecorded(ctx, m.claim.Session, m.claim.SessionFile)
	}
	var refusal claim.Refusal
	if !errors.As(err, &refusal) {
		return nil
	}
	return &RefusedError{State: m.claim.State, Request: request, Err: fmt.Errorf(
		"%s records session %s, which it does not hold (%w), so a relaunch that resumed its agent in that session would be refused at every try until the claim failed; leave that session behind first (the operator's `legion claims forget-session --claim %s --session %s`), then ask the %s again, or use the `fresh_session` of the controller's `legion` tool, which starts the agent in a new session",
		m.claim.Token, m.claim.Session, err, m.claim.Token, m.claim.Session, request)}
}

func resumeByRule(m *Machine, ctx context.Context, ev Event) error {
	resume := ev.(RequestRuleResume)
	rule := resume.Reason
	if !m.claim.RuleMayResume() {
		m.log.Info("supervise: not resumed by rule: its suspension holds until a resume lifts it", "rule", rule, "suspendedBy", m.claim.SuspendedBy)
		return nil
	}
	if err := m.startHolds(ctx, resume.Start); err != nil {
		return err
	}
	if err := m.resumeRefusal(ctx, "resume by rule", resume.Start); err != nil {
		m.log.Info("supervise: not resumed by rule: the claim records a session it does not hold", "rule", rule, "error", err)
		return nil
	}
	m.log.Info("supervise: resuming by rule", "rule", rule, "suspendedBy", m.claim.SuspendedBy)
	return m.revive(ctx, "resume by rule", exemptWake(ev), !m.claim.ProjectReleased(), nil, resume.Start, "", m.takingReadmission(resume.Readmission))
}

func retry(m *Machine, ctx context.Context, ev Event) error {
	var start StartWork
	if r, ok := ev.(RequestRetry); ok {
		start = r.Start
	}
	if err := m.startHolds(ctx, start); err != nil {
		return err
	}
	fresh, why := freshSession(ev)
	newSession := ""
	if fresh {
		newSession = cmp.Or(m.claim.Failure, why)
	} else if err := m.resumeRefusal(ctx, "retry", start); err != nil {
		return err
	}
	oneAttemptLeft := false
	if r, ok := ev.(RequestRetry); ok {
		oneAttemptLeft = r.OneAttemptLeft
	}
	leftSession, refusedRun, lastRefusal := m.claim.Session, m.claim.RefusedRun(), m.claim.LastRefusal()
	return m.revive(ctx, "retry", exemptWake(ev), true, nil, start, newSession, func() {
		if fresh {
			m.log.Info("supervise: retrying in a new session", "why", why, "session", leftSession,
				"refusedRun", refusedRun, "lastRefusal", lastRefusal)
		}
		budgets := Budgets{}
		if oneAttemptLeft {
			budgets = m.claim.Budgets.OneAttemptLeft(m.deps.Limits)
			m.log.Info("supervise: retrying with one attempt left of each budget the failure spent",
				"failed", m.claim.Budgets, "budgets", budgets, "cause", m.claim.FailureCause)
		}
		m.claim.Budgets, m.claim.PendingCause = budgets, ""
		m.claim.Failure, m.claim.FailureCause, m.claim.FailedAt = "", "", time.Time{}
		m.claim.LeakCheckCause = ""
		switch ev := ev.(type) {
		case RequestAskedRetry:
			m.clearLaunchFailures()
		case RequestRetry:
			m.takeReadmission(ev.Readmission)
		}
	})
}

func askedRetry(m *Machine, ctx context.Context, ev Event) error {
	if err := askedBy(m, "retry", ev.(RequestAskedRetry).By); err != nil {
		return err
	}
	if _, held := m.launchFailuresFull(); m.claim.Role == claim.RoleController && !held {
		return &RefusedError{State: m.claim.State, Request: "retry",
			Err: fmt.Errorf("%w; the daemon's controller keeper retries the controller", ErrRetryNotTheController)}
	}
	return retry(m, ctx, ev)
}

func stop(m *Machine, ctx context.Context, ev Event) error {
	by := ev.(RequestStop).By
	if err := askedBy(m, "stop", by); err != nil {
		return err
	}
	if err := m.current().HeldAgainst(by); err != nil {
		return &RefusedError{State: m.claim.State, Request: "stop", Err: err}
	}
	if !m.claim.treeRoot() {
		return m.end(ctx, endStopped)
	}
	closable, err := m.treeClosable(ctx)
	if err != nil {
		return fmt.Errorf("stop %s: %w", m.claim.Token, err)
	}
	return &RefusedError{State: m.claim.State, Request: "stop", Err: rootStopRefusal(m.claim.State, closable)}
}

func treeClose(m *Machine, ctx context.Context, ev Event) error {
	if ev.(RequestTreeClose).IfUnstarted && !m.claim.Unstarted() {
		m.log.Info("supervise: the close of a claim no start had run against is left: a start has run against it since",
			"claim", m.claim.Token, "state", m.claim.State)
		return nil
	}
	return m.end(ctx, noEnd)
}

func spawnRetire(m *Machine, ctx context.Context, ev Event) error {
	if m.claim.Locator != nil {
		name, _ := requestName(ev)
		return &RefusedError{State: m.claim.State, Request: name, Reason: "the claim already has a locator"}
	}
	return m.end(ctx, noEnd)
}

func issueClose(m *Machine, ctx context.Context, _ Event) error {
	return m.end(ctx, noEnd)
}

func forgetSession(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestForgetSession)
	if err := askedBy(m, "forget-session", request.By); err != nil {
		return err
	}
	if err := m.current().HeldAgainst(request.By); err != nil {
		return &RefusedError{State: m.claim.State, Request: "forget-session", Err: err}
	}
	if !m.claim.HoldsSession(request.Session) {
		return &RefusedError{Request: "forget-session", Err: fmt.Errorf(
			"%s records session %s; pass --session %s to start fresh", m.claim.Token, m.claim.Session, m.claim.Session,
		)}
	}
	reason, err := forgottenBy(request.By)
	if err != nil {
		return &RefusedError{State: m.claim.State, Request: "forget-session", Err: err}
	}
	if err := m.mayForget(ctx, "forget-session"); err != nil {
		return err
	}
	m.log.Info("supervise: forgetting the recorded session at the asker's request", "by", string(request.By),
		"session", m.claim.Session, "sessionFile", m.claim.SessionFile, "state", string(m.claim.State))
	m.forgetSession(reason)
	return m.persist(ctx)
}

func forgottenBy(by SuspendSource) (string, error) {
	switch by {
	case SuspendedByOperator:
		return "an operator cleared it with `legion claims forget-session` or `legion claims retry --fresh-session`, so this agent starts in a new session", nil
	case SuspendedByController:
		return "the project's controller asked for a fresh session of this agent, so it starts in a new session", nil
	}
	return "", fmt.Errorf("the forget names source %q, and no sentence says why a forget of that source left the session", by)
}

func askedBy(m *Machine, request string, by SuspendSource) error {
	if by.Holds() {
		return nil
	}
	return fmt.Errorf("%s %s: the request names source %q, not operator or controller", request, m.claim.Token, by)
}

func operatorClose(m *Machine, ctx context.Context, _ Event) error {
	if err := m.closeRefusal(ctx); err != nil {
		return err
	}
	return m.end(ctx, noEnd)
}

func operatorCloseRetired(m *Machine, ctx context.Context, _ Event) error {
	return m.closeRefusal(ctx)
}

func (m *Machine) closeRefusal(ctx context.Context) error {
	if !m.claim.treeRoot() {
		return &RefusedError{State: m.claim.State, Request: "close",
			Err: fmt.Errorf("%s is not its tree's root claim; stop it instead", m.claim.Token)}
	}
	closable, err := m.treeClosable(ctx)
	if err != nil {
		return fmt.Errorf("close %s: %w", m.claim.Token, err)
	}
	if !closable {
		return &RefusedError{State: m.claim.State, Request: "close",
			Err: fmt.Errorf("%s is a workflow issue's tree, which closes when its linger expires", m.claim.Tree)}
	}
	return nil
}

func (m *Machine) treeClosable(ctx context.Context) (bool, error) {
	if m.deps.TreeClosable == nil {
		return true, nil
	}
	return m.deps.TreeClosable(ctx, m.claim)
}

func (m *Machine) end(ctx context.Context, cause string) error {
	if err := m.release(ctx); err != nil {
		return err
	}
	return m.retire(ctx, cause, releaseMade)
}

func rootStopRefusal(state ClaimState, closable bool) error {
	var err error
	switch {
	case slices.Contains(processless, state):
		err = fmt.Errorf("%w; %s", ErrRootStop, noProcess)
	case slices.Contains(booting, state):
		err = fmt.Errorf("%w; suspend it to stop its process once its agent has registered", ErrRootStop)
	default:
		err = fmt.Errorf("%w; suspend it to stop its process", ErrRootStop)
	}
	if closable {
		return fmt.Errorf("%w; no workflow issue backs its tree, so legion claims close ends it", err)
	}
	return err
}

func deliverLater(m *Machine, ctx context.Context, ev Event) error {
	return m.queue(ctx, ev.(RequestDeliver))
}

func deliverNow(m *Machine, ctx context.Context, ev Event) error {
	if err := m.queue(ctx, ev.(RequestDeliver)); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func deliverResuming(m *Machine, ctx context.Context, ev Event) error {
	d := ev.(RequestDeliver)
	if d.ResumesNothing {
		return &RefusedError{State: m.claim.State, Request: "deliver", Reason: "the claim is suspended, and the daemon's own task resumes nothing: the next launch's ready sends it again"}
	}
	if d.ID != "" && !m.claim.RuleMayResume() {
		return fmt.Errorf("deliver %s to %s: %w", d.ID, m.claim.Token, m.current().RuleHoldError())
	}
	if err := m.resumeRefusal(ctx, "deliver", StartWork{}); err != nil {
		return err
	}
	if err := m.queue(ctx, d); err != nil {
		return err
	}
	return m.revive(ctx, "deliver", d.ID == "", true, nil, StartWork{}, "", nil)
}

func exit(m *Machine, ctx context.Context, ev Event) error {
	m.log.Info("supervise: the agent reported its exit", "reason", ev.(RequestExit).Reason)
	if m.claim.treeRoot() {
		return m.suspended(ctx, SuspendedByExit, nil, stopOwed)
	}
	return m.retire(ctx, noEnd, releaseOwed)
}

func openPodUpdate(m *Machine, ctx context.Context, ev Event) error {
	open := ev.(PodUpdateOpen)
	if open.Restate {
		if m.claim.UpdateRound != open.Round || m.claim.UpdateReasons == open.Reasons {
			return nil
		}
		m.log.Info("supervise: this claim's open update round goes on at the daemon's boot over drift that breaks its pod; its reasons are written again",
			"round", open.Round, "was", m.claim.UpdateReasons, "reasons", open.Reasons)
		m.claim.UpdateReasons = open.Reasons
		return m.persist(ctx)
	}
	if m.claim.UpdateRound == open.Round {
		return nil
	}
	m.log.Info("supervise: an update round is open on this claim; the sweep asks its role to do the steps of the update message (UpdateTask) and answer",
		"round", open.Round, "reasons", open.Reasons)
	if err := m.dropUpdateTask(ctx); err != nil {
		return err
	}
	opened := m.deps.Clock.Now()
	m.clearUpdate()
	m.claim.UpdateRound, m.claim.UpdateReasons, m.claim.UpdateOpenedAt = open.Round, open.Reasons, &opened
	m.claim.UpdateRepository = open.Repository
	if err := m.persist(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

const updateTaskPrefix = "update:"

func updatesRound(d *Delivery, round string) bool {
	if d == nil || round == "" {
		return false
	}
	of, ok := updateRoundOf(d.ID)
	return ok && of == round
}

func updateRoundOf(id string) (string, bool) {
	rest, ok := strings.CutPrefix(id, updateTaskPrefix)
	if !ok {
		return "", false
	}
	cut := strings.LastIndex(rest, ":")
	if cut <= 0 {
		return "", false
	}
	return rest[:cut], true
}

func (m *Machine) dropsUpdateTask() bool {
	p := m.claim.Pending
	return updatesRound(p, m.claim.UpdateRound) && p.ConfirmedAt.IsZero()
}

func (m *Machine) dropUpdateTask(ctx context.Context) error {
	if m.dropsUpdateTask() {
		m.log.Info("supervise: the update round is over for this claim; the ask an older daemon queued as a task and nothing read is taken back",
			"round", m.claim.UpdateRound, "delivery", m.claim.Pending.ID)
		if err := m.retirePending(ctx); err != nil {
			return err
		}
	}
	return m.answerAskFirstAfterDrop(ctx)
}

func endPodUpdate(m *Machine, ctx context.Context, ev Event) error {
	ended := ev.(PodUpdateEnded)
	if m.claim.UpdateRound == "" {
		m.log.Info("supervise: this claim is in no update round; the end posted for it decides nothing")
		return nil
	}
	if ended.Round != m.claim.UpdateRound {
		m.log.Info("supervise: the end posted for this claim names a round it is not in; it decides nothing",
			"ended", ended.Round, "round", m.claim.UpdateRound)
		return nil
	}
	m.log.Info("supervise: the update round is over for this claim", "round", m.claim.UpdateRound)
	return m.leaveRound(ctx)
}

func (m *Machine) leaveRound(ctx context.Context) error {
	if err := m.dropUpdateTask(ctx); err != nil {
		return err
	}
	m.clearUpdate()
	if err := m.persist(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func (m *Machine) endCurrentPluginRound(ctx context.Context) error {
	if !m.claim.InPluginRound() {
		return nil
	}
	m.log.Info("supervise: the registration speaks this daemon's plugin contract; its plugin round is over",
		"round", m.claim.UpdateRound, "pluginContract", m.claim.PluginContract)
	return m.leaveRound(ctx)
}

func (m *Machine) clearUpdate() {
	m.claim.UpdateRound, m.claim.UpdateReasons, m.claim.UpdateHead = "", "", ""
	m.claim.UpdateRepository = ghrepo.Repository{}
	m.claim.UpdateOpenedAt, m.claim.UpdateTaskedAt = nil, nil
	m.claim.UpdateSignalledAt, m.claim.UpdateToldAt = nil, nil
	m.claim.UpdateLeftRound = ""
}

func podUpdateSignalled(m *Machine, ctx context.Context, ev Event) error {
	signal := ev.(PodUpdateSignalled)
	if signal.Round != m.claim.UpdateRound {
		m.log.Warn("supervise: the worker answered an update round this claim is not in; the answer is refused",
			"answered", signal.Round, "round", m.claim.UpdateRound, "head", signal.Head)
		return foreignRoundRefusal(m.claim, signal.Round)
	}
	if m.claim.LeftPodRound(m.claim.UpdateRound) {
		m.log.Warn("supervise: this claim left its update round when the daemon started it again in another pod; the answer is refused",
			"round", m.claim.UpdateRound, "answeredWhenItLeft", m.claim.UpdateSignalledAt != nil, "head", signal.Head)
		return leftPodRoundRefusal(m.claim)
	}
	at := m.deps.Clock.Now()
	m.claim.UpdateSignalledAt = &at
	m.claim.UpdateHead = signal.Head
	m.log.Info("supervise: the worker answered the update round; its work is pushed and its process may be replaced",
		"round", m.claim.UpdateRound, "head", signal.Head)
	if p := m.claim.Pending; p != nil && p.PhaseAssignment && (p.Prompted || !p.ConfirmedAt.IsZero()) {
		m.invalidateWork(fmt.Sprintf("update:%d:%d:%s%s", p.Generation, len(signal.Round), signal.Round, p.ID))
	}
	return m.persist(ctx)
}

func foreignRoundRefusal(c Claim, answered string) error {
	in, next := fmt.Sprintf("%q", c.UpdateRound), fmt.Sprintf(
		"The daemon asks each role one time in each update round. "+
			"The daemon sends that ask as a message on the role's own topic. "+
			"Answer with the round that the newest such message names. "+
			"If no such message names round %q, the daemon has nothing to ask you now. End your turn",
		c.UpdateRound)
	if c.UpdateRound == "" {
		in, next = "no update round", "The daemon asks this claim for no answer now"
	}
	return &RefusedError{State: c.State, Request: "ready_for_update", Err: fmt.Errorf(
		"%w. It answers %q, and this claim is in %s. %s", ErrForeignUpdateRound, answered, in, next)}
}

func leftPodRoundRefusal(c Claim) error {
	return &RefusedError{State: c.State, Request: "ready_for_update", Err: fmt.Errorf(
		"%w. It answers %q. The daemon started this claim in another pod than that round's own. Do not answer %q again. The daemon asks this claim for no answer now",
		ErrLeftPodRound, c.UpdateLeftRound, c.UpdateLeftRound)}
}

func nothingToDo(*Machine, context.Context, Event) error { return nil }
