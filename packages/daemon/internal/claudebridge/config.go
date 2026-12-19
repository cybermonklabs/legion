// Package claudebridge is `legion claude-bridge`: the process `legion worker-shim` runs in Oh My
// Pi's place for a phase worker whose role runs on Claude Code (`worker_backends`). It speaks Oh My
// Pi's RPC frames to the shim on its stdin and stdout and Claude Code's stream-json to the
// `claude -p` it runs, so the daemon's worker stream, the shim and supervision stay as they are:
//
//   - a `prompt` becomes a user message and starts a turn (`agent_start`); a prompt that arrives
//     during a turn is acknowledged and then refused the way Oh My Pi refuses it ("Agent is already
//     processing"), which the daemon takes back uncharged and sends again at the turn's end;
//   - `get_state` and `negotiate_protocol` are the bridge's own to answer;
//   - every other request that names an id, `abort` among them, is answered with a refusal naming
//     the frame type the bridge does not support;
//   - each user message's `result` ends one step of the turn, and the turn ends (`agent_end`) once
//     no Envoy delivery waits or a stop is pending, with a `prompt_result` behind the `agent_end`
//     of a turn a `prompt` started, which is what names the prompt that turn ran;
//   - a turn Claude Code starts by itself, when a background task it had left running finishes, is
//     a turn of the daemon's too: the `system` `init` line Claude Code writes at the start of every
//     turn starts a turn (`agent_start`) between turns only outside startup hold and a command's
//     init allowance (`systemInit`), and that turn's one `result` is `agent_end`. Claude Code's
//     background tasks are on under either runtime (`claudelaunch.Environment`), so a role may
//     leave work running past a turn's end and read its result in the turn it starts.
//   - a turn the provider failed ends with an error in that `prompt_result`, and a turn that
//     ended any other way with none (bridge.go's result). Supervise resends the task only for
//     an error that can clear, and fails the claim on one that cannot. A turn with no error is
//     one the daemon may retire the task on.
//
// The bridge is transport: the phase-stall machine — a worker whose turn ends with its phase still
// open is reminded — runs in the pane's `legion` MCP server
// (packages/claude-envoy/src/legion-phase-hook.ts), driven by Claude Code's own hooks.
//
// A fresh session (`--session-id`) is seeded with a local `/rename` before anything else: Claude
// Code writes no transcript until its first input, and the Legion claim (packages/claude-envoy)
// registers that transcript's path, which `--resume` takes on a relaunch. Envoy deliveries arrive
// as user turns over the inbox socket the bridge opens and names to Claude Code, and so to its MCP
// servers, as LEGION_CLAUDE_INBOX (inbox.go), since Claude Code's print mode delivers no channel
// notification.
// A resumed session starts with a transcript-neutral `initialize`; both starts hold prompts and
// deliveries until ready.
//
// A new inbox client supplies the native user UUID. At the first delivery that carries a UUID, the
// bridge reads this session's native transcript from each project directory under the Claude
// config directory, a link to one included. It keeps the user UUIDs of the first read that
// succeeds and adds each UUID Claude Code echoes after. The read runs apart from the bridge's
// loop, so the daemon, a stop and Claude Code's output are served while it lasts; until a read
// succeeds, each delivery with a UUID, and each delivery behind one, waits in its place in the
// queue, each with a UUID for 30 s from its arrival at most (unreadBound), whether reads fail or
// one never ends. A failed native read acknowledges none of them and decides none but a later
// delivery of a UUID already refused at that bound, as below, which it refuses the same way; the
// bridge reads again a second later on its clock (rereadDelay). At that bound a person's Send, a
// line that names its Dispatch message, gets ok:false and code:"transcript_unread" with a reason
// that says the bridge never wrote it, which proves no write, and the bridge never writes it
// afterwards; any other line gets ok:false with the reason alone, and the bridge keeps it, owed
// no other answer: the first read that succeeds takes it where its row is, sending no answer,
// and writes it once where none is. Until then a later delivery of its UUID waits in the queue
// too, and is refused the same way, unwritten, once a read fails or its own bound passes. A
// delivery with no UUID behind it goes on, while one with a UUID waits on within its own bound.
// An existing user row is acknowledged without another turn; an unwritten UUID is still
// delivered. Claude Code preserves the input UUID in its native user row and replayed user frame.
//
// Claude Code writes some user messages to its transcript without echoing them: those that hold
// `<local-command-stdout>` or `<bash-stdout>`. So a step that ends without the echo of a delivery
// with a UUID leaves it unanswered, and the bridge reads the transcript again, each file on from
// where the last read of it ended, so the read costs what was written since. The first read that
// starts after the step's end and succeeds answers the delivery taken where the loaded snapshot
// records its user row, which that read, a read before it or an echo since put there. Where it
// records none, it decides only a delivery Claude Code dropped from its queue unrun for good: not
// taken, as the evidence rule decides one a hook dropped or a prompt_check result named. A
// frame Claude Code reports lifecycle states of waits for the evidence rule (evidence.go), and any
// other is undecided: held, never written to this Claude Code again, and decided by later evidence
// or the next start's recovery, since a read that finds no row may have passed a write still to
// come (answerUnechoed). A read that fails adds nothing to the snapshot and takes nothing from it:
// it answers taken a delivery the snapshot records and leaves every other waiting, and the bridge
// reads again a second later on its clock (rereadDelay). Where no read has decided the delivery
// 30 s after its step ended
// (unreadBound), whether reads failed or the read under way has not ended, the delivery is refused
// with the reason (answerUnechoed, expireUnechoed). A person's Send, a line that names its Dispatch
// message, gets ok:false and code:"transcript_unread", which says whether Claude Code wrote it is
// unknown and proves no write. Any other line, one that names no Dispatch message such as an
// agent's message or a card, gets ok:false with the reason alone, as one that waited past its
// bound for the first read that succeeds is refused. The bridge keeps it, owed no other answer,
// reading on a second apart: the first read that started after its step's end and succeeds finds
// its row, and it is never written again, or finds none, and the bridge writes it once. Until a
// read that started after the refused delivery's step ended succeeds, a later delivery of its UUID
// is refused the same way and never written, since a read that started before may have passed the
// row Claude Code wrote; after that, the snapshot decides it as it decides any delivery. A
// redelivery of its UUID that comes while it waits gets the same answer and is not written to
// Claude Code a second time. A step a stop ended is such a step too, its bound starting at that
// step's end: a delivery the snapshot records is taken, never withdrawn, and the stop settles once
// a read that succeeds ends. Where a read fails first, the stop withdraws at once the person's
// deliveries it captured from the queue, which were never written, and keeps the step's for a read
// that succeeds or its bound, after which they wait in unechoed with the bound their step's end
// started. A stop that waits for the first read that succeeds withdraws nothing it captured at a
// read that fails, since an earlier process may have written it.
//
// The inbox serves newline-delimited JSON. A delivery line has no kind.
// LEGION_CLAUDE_INBOX_STOP advertises Stop only when it names the same socket as
// LEGION_CLAUDE_INBOX. Use a separate connection for a watch or a stop.
//
//   - {"id":"<request-id>","kind":"turns"} opens a watch. The bridge reports the request id
//     and running state at subscription and at each turn's start and end. A running report
//     includes the turn id in the turn field.
//   - {"id":"<request-id>","kind":"stop","turn":"<turn-id>","wait_ms":<ms>} stops only the named
//     turn. wait_ms is how long the client waits for the reply; the stop's bound is that wait
//     less 500 ms, or three seconds where the line has no wait_ms, as no line of claude-envoy
//     7.3.0 to 10.0.6 has one. A wait_ms of 500 or less, or above 60000, is refused.
//     A reply with ok:true has outcome stopped, nothing, or not_taken. A stopped reply
//     includes withdrawn, a possibly empty list of Dispatch message ids, not inbox ids.
//     A stale or idle request returns nothing. If the stop does not settle within its bound,
//     the bridge returns not_taken. A stop whose turn ends while a delivery it may
//     withdraw still waits for the transcript's first read settles once a read that succeeds
//     ends, as does one whose step ended a delivery with a uuid unechoed. If its bound passes
//     first, a stop that stopped its turn (its turn ended interrupted, or it withdraws a
//     delivery it took out before its interrupt) returns stopped, naming what it has
//     withdrawn, whether reads fail or one never ends, and each delivery a read has yet to decide
//     waits for one: taken where it finds its row, and otherwise withdrawn with its own reply.
//     Any other such stop returns not_taken and leaves its queue as it was, and the step's
//     deliveries then wait for a read with the 30 s bound their step's end started. Where a
//     failed read had it withdraw what it captured, it returns stopped, naming those deliveries,
//     when Claude Code exits first too. A refusal returns ok:false and error.
//   - Each untaken delivery that the stop withdraws gets its own reply with ok:false
//     and code:"withdrawn". A delivery the stop did not withdraw keeps its usual reply.
//   - Where no result ends the turn within the stop's bound, whether or not Claude Code
//     answered the stop's interrupt, the reply is not_taken, naming nothing: the stop did not
//     take, and the deliveries it held back go back to where they waited, in their order.
//
// A delivery line may name a legacy_uuid beside its uuid: the native UUID a client that predates
// attempt rows gives the same message's line. Such an exact line carries an attempt's own uuid,
// and names a legacy_uuid only where it differs from that uuid; a legacy_uuid with no uuid, or
// equal to it, is refused. LEGION_CLAUDE_INBOX_ATTEMPT_ROWS advertises that the bridge reads it
// only when it names the same socket as LEGION_CLAUDE_INBOX. The bridge writes an exact line with
// its uuid alone, and answers it by that uuid, as it answers any line. Where neither the
// transcript nor a line the bridge holds has that uuid, and the transcript or an echo records the
// legacy UUID, Claude Code took a line of the message: the exact line, a person's Send or a card,
// is not written, its take is recorded as resting on that row, and it is answered as any take is:
// ok:true, or for a person's Send marked take_receipts, ok:true once a sync of the transcript
// covers the legacy UUID's row and until then code:"take_unrecorded", each with a settled line
// of the exact line once the sync covers it, and code:"transcript_unread" where none can. The
// first-start rule refuses a card that nothing else links to a row where a restored user row, or
// the queued_command attachment of an input that came mid-turn, holds the card's message body as
// the line rule reads both (comparableLines in packages/contracts: pictures' markdown out, each
// line trimmed, blank lines dropped), written no earlier than 2 s before the card's envelope time,
// a row no journal record names; and so a person's Send's exact line that gives published_at, the
// RFC 3339 time of its frame's envelope as the card writes it, where a row of the line's own words
// was written no earlier than 2 s before that time; a Send's line without published_at is never
// refused so. Its rows are those of a run of a bridge that kept no journal: every restored row
// where the journal holds no transcript_read record, as after an upgrade from a bridge that kept
// none or a first start that ended before its first read of the transcript. Each start records how
// far that read went (transcript_read), so a start whose journal holds that record matches no new
// row, neither text typed into an earlier journal-keeping run's pane nor a row of a journal-less
// run after it, as at a roll forward after a rollback, and its owed frames go out as at any
// restart. The start that first loads such rows records those no record names (restored_rows) in
// the same batch, and they stay the rule's rows at every later start while the transcript holds
// them, since Envoy's stream can bring a frame of that bridge's for 72 hours; a compaction drops
// that record once it is older than 72 hours and 2 s, when no frame such a row could match can
// come. Such a row may be the Send's, or another input of the
// same words, text typed into the pane from 2 s before the message was published on among them,
// which the rule cannot tell apart: so the card or line is never written, nor answered taken,
// whatever the count of cards and Sends of those words and of their rows. It gets ok:false and
// code:"transcript_unread" with a reason that says whether Claude Code took it cannot be told,
// and its refusal is recorded, so each later line of its uuid or legacy_uuid is answered so from
// the journal, also after a restart. Where a line of the
// legacy UUID was written to Claude Code in this bridge's life with no
// row or echo of it recorded, or waits to be written, the exact line is not written and is
// answered ok:false with code:"legacy_unknown" and the reason: which attempt was written is
// unknown, and the answer proves no write. Otherwise the
// exact line claims its legacy UUID for the bridge's life. A line of a claimed UUID that names no
// legacy_uuid, an older client's, is then answered ok:false with code:"superseded" and never
// written, unless the transcript records its own row, which answers it taken, or a line of its own
// uuid already waits, which it joins or is refused beside. So is such a line that comes while an
// exact line naming its UUID waits for the transcript's first read, and one that waits unsent in
// the queue when an exact line claims its UUID. An exact line refused at its 30 s bound before a
// read succeeds claims nothing, though. Where it names no Dispatch
// message, the first read that succeeds then decides an older client's line of its legacy
// UUID queued meanwhile as though the exact line had never come. Where it is a person's Send,
// its legacy UUID stays refused with it for the bridge's life: an older client's line of it,
// queued meanwhile or later, is answered taken where the transcript records its own row, and
// otherwise gets ok:false and code:"transcript_unread", as that Send did, and is never written.
// Claims last the bridge's life; across a restart the transcript decides. An attempt's
// uuid is the message's legacy UUID with its low 31 bits XORed with the attempt's number, every
// other bit kept, so a line that names no legacy_uuid, where the transcript records a row equal to
// its uuid in all but those 31 bits, another attempt's row of the same message, is superseded too.
// Such a match needs a legacy side: two attempts' exact UUIDs, which match each other, never stop
// one another, and each exact line is decided by its own uuid and by its legacy UUID itself. A
// match is evidence of one message, never proof of a write: a UUIDv4 message id keeps 91 random
// bits outside the low 31. An ID that is not a UUID in its text form is matched by equality alone.
//
// The shim's abort request is still refused.
package claudebridge

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
)

// Config is one bridge's resolved inputs. Run spawns Argv once and bridges until it exits.
type Config struct {
	// Argv is the `claude` invocation, which names its session with exactly one of --session-id
	// (a fresh session) and --resume.
	Argv []string
	// Env is the environment Claude Code runs under; Run adds InboxVariable, InboxStopVariable and
	// InboxAttemptRowsVariable.
	Env []string
	// SessionID is the session Argv names; Seed is whether it is fresh and so seeded with Title.
	SessionID string
	Seed      bool
	Title     string
	// DaemonURL, BootTokenFile and Generation are what the bridge reports each turn's outcome
	// with (turnoutcome.go): the daemon's API, the launch's own boot token file, and the launch
	// generation, as the pane is told them (LEGION_DAEMON_URL, LEGION_BOOT_TOKEN_FILE,
	// LEGION_GENERATION). A bridge run outside a pane has none of them and reports nothing.
	DaemonURL     string
	BootTokenFile string
	Generation    uint64
	// Stdin carries the daemon's frames from the shim, Stdout the frames back to it. Log receives
	// the bridge's own lines and Claude Code's stderr: what the pane shows.
	Stdin  io.Reader
	Stdout io.Writer
	Log    io.Writer
	// Clock is what every timer of the bridge runs on: start and turn stop, process shutdown,
	// and the turn report. Nil is the wall clock. A test gives a clock of its own so it can
	// read a bound by moving the clock, not by how long a loaded machine took.
	// No other wall-clock wait is in the bridge (TestTheBridgeWaitsOnlyOnItsClock).
	Clock Clock
	// JournalSink is the launcher's store of the bridge's journal, beside its local file
	// (journal.go); nil keeps the journal in the local file alone.
	JournalSink JournalSink
	// SaveGate is whether the pod's disk dies with the pod (claudelaunch.SaveGateVariable): a
	// transcript row then counts as durable only once the launcher's committed save covers it
	// (transcriptRows), so no settled line goes out for a row a restart would not restore.
	SaveGate bool
	// Held reports to Dispatch the person's Sends the bridge holds (heldwire.go); nil reports
	// nothing. Run closes it once it returns.
	Held HeldReporter

	// journalFile, where set, is what the journal writes through: a test's file whose syncs it
	// holds, fails or undoes (journalFile).
	journalFile func(name string, flag int, perm os.FileMode) (journalFile, error)
	// pipeRead, where set, wraps the raw connection the bridge reads Claude Code's stdout
	// through, so a test can hold the bridge before and after it reads a line (claudeOutput).
	pipeRead func(syscall.RawConn) syscall.RawConn
	// outputLines lets a test observe payload memory and spool cleanup without sampling the
	// unrelated heap allocations of the journal, shim or test server.
	outputLines *nativeLines
	// readProc, where set, reads a file of /proc in place of os.ReadFile, so a test can fail
	// the read of a process's identity (processLives).
	readProc func(path string) ([]byte, error)
	// rewriteEvery, where set, is the journal's rewriteEvery (JournalOptions), so a test can
	// have the journal rewrite itself between two of its records.
	rewriteEvery int
	// journalReady, where set, is given the journal once it is the bridge's (journalOpenEnded), so
	// a test can rewrite it at a moment of its own (Journal.Rewrite), apart from the count of
	// appends the journal's own rewrites wait for.
	journalReady func(*Journal)
	// syncTranscript, where set, fsyncs a file or a directory of the native transcript in place
	// of File.Sync, so a test can keep what a power loss would keep, hold the sync, or fail it
	// (transcriptRows).
	syncTranscript func(*os.File) error
	// recordingSyncFailure, where set, runs before the record of each failed fsync of the
	// transcript is appended, so a test can hold that record back (transcriptRows.record).
	recordingSyncFailure func()
	// answeringStop, where set, runs as the bridge comes to answer a stop and before it answers, so
	// a test can hold the answer back and end the bridge between the stop's cancel and its answer
	// (answerStop).
	answeringStop func()
}

// Clock hands out the bridge's timers: After answers a channel that receives once d has passed on
// the clock. Now is the clock's time, by which the bridge dates the start of a wait it bounds and
// works out what is left of that bound.
type Clock interface {
	After(d time.Duration) <-chan time.Time
	Now() time.Time
}

// wallClock is the Clock of a bridge whose Config names none.
type wallClock struct{}

func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func (wallClock) Now() time.Time { return time.Now() }

// clock is cfg's Clock, the wall clock where it names none.
func (cfg Config) clock() Clock {
	if cfg.Clock == nil {
		return wallClock{}
	}
	return cfg.Clock
}

// Configure reads a bridge's configuration from the claude argv and the environment the runtime
// gave it: the session from argv, the seed title from LEGION_ROLE and LEGION_ISSUE, which every
// pane is told by its runtime (internal/runtime/tmux's runtimeOwned, internal/runtime/sandbox's
// mainEnvironment), and the three values a turn outcome is reported with. Every refusal names
// what is missing. A pane that names no daemon, boot token file or generation is not refused:
// the bridge runs and reports no turn, which is what a bridge run by hand does.
func Configure(argv, env []string) (Config, error) {
	if len(argv) == 0 {
		return Config{}, errors.New("no claude command to run after --")
	}
	session, fresh, err := sessionOf(argv[1:])
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Argv:          argv,
		Env:           env,
		SessionID:     session,
		Seed:          fresh,
		DaemonURL:     envValue(env, "LEGION_DAEMON_URL"),
		BootTokenFile: envValue(env, "LEGION_BOOT_TOKEN_FILE"),
		Generation:    generationOf(envValue(env, "LEGION_GENERATION")),
		SaveGate:      envValue(env, claudelaunch.SaveGateVariable) == "1",
	}
	if fresh {
		role, issue := envValue(env, "LEGION_ROLE"), envValue(env, "LEGION_ISSUE")
		if role == "" || issue == "" {
			return Config{}, errors.New("LEGION_ROLE and LEGION_ISSUE are required to title a fresh session")
		}
		cfg.Title = "Legion " + role + " · " + issue
	}
	return cfg, nil
}

// generationOf is LEGION_GENERATION as the launch generation a report names, and 0 for a pane
// that names none or names one that is not a launch's number: a launch is generation 1 or later,
// and 0 turns the reporting off rather than reporting turns of a generation no launch has.
func generationOf(value string) uint64 {
	generation, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0
	}
	return generation
}

// sessionOf is the session args name: --session-id's (fresh) or --resume's, each as `--flag value`
// or `--flag=value`. Naming neither, both, or one twice is refused: the bridge must know whether to
// seed, and which session's state it keeps.
func sessionOf(args []string) (id string, fresh bool, err error) {
	found := 0
	for i := 0; i < len(args); i++ {
		for _, flag := range []string{"--session-id", "--resume"} {
			value, ok := "", false
			if args[i] == flag && i+1 < len(args) {
				value, ok = args[i+1], true
				i++
			} else if v, cut := strings.CutPrefix(args[i], flag+"="); cut {
				value, ok = v, true
			}
			if !ok {
				continue
			}
			if value == "" {
				return "", false, fmt.Errorf("%s names no session", flag)
			}
			found++
			id, fresh = value, flag == "--session-id"
			break
		}
	}
	if found != 1 {
		return "", false, errors.New("the claude command must name its session with exactly one --session-id or --resume")
	}
	return id, fresh, nil
}

// envValue is name's value in env, the last assignment winning; "" when env assigns none.
func envValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value
		}
	}
	return ""
}
