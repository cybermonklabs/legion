// Command historyfixture writes a harness session with a long history into a harness log, for
// tests and trials of resume, memory and step cost:
//
//	go run ./packages/daemon/internal/agentsession/e2e/historyfixture --dsn-file F --owner ACTOR --mib N [--executor-id ID --dir D]
//
// It prints the new session's id on standard output and what it wrote on standard error. Its
// history is --mib MiB of what the log holds of it: event bodies, raw provider output and tool
// output chunks. The session is a root of the agent --agent, owned by --owner, idle with no
// lease, and with the workspace D on executor ID when --executor-id names one: closed turns of
// a bash call and its output, a soft checkpoint each --checkpoint-mib of history, and after the
// newest checkpoint one more turn. Every checkpoint has the same summary, and the core state it
// holds covers the same number of turns, so sessions of any size resume from a checkpoint and
// tail of the same size.
// With --compressible-prefix, only the payloads before the newest checkpoint use repeated
// bytes. The logical size and the checkpoint format are unchanged.
//
// It creates the session and takes its lease through the log, then copies the historical events
// and output chunks in bounded batches within one transaction with a lease-fenced head update.
// The core's Step decides the event order and each checkpoint's state. Unlike a driver's, its
// checkpoints carry no window head and the session opens with no open checkpoint, so a driver
// that resumes it builds its requests' head from the agent definition as it is then.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
	core "github.com/cybermonklabs/legion/packages/daemon/internal/core/agentsession"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
)

func main() {
	var o options
	flag.StringVar(&o.dsnFile, "dsn-file", "", "the file holding the DSN of the harness's log database")
	flag.StringVar(&o.owner, "owner", "", "the required session owner, in kind:id form (e.g. person:owner@example.com)")
	mib := flag.Int("mib", 20, "MiB of history to write: event bodies, raw provider output and tool output chunks")
	flag.StringVar(&o.agent, "agent", "worker", "the agent definition the session runs")
	every := flag.Int("checkpoint-mib", 2, "write a soft checkpoint after each this many MiB of history")
	flag.Uint64Var(&o.seed, "seed", 1, "the seed of the text and bytes written")
	flag.BoolVar(&o.compressiblePrefix, "compressible-prefix", false, "use repeated bytes before the newest checkpoint; keep a random tail")
	executorID := flag.String("executor-id", "", "the executor of the session's workspace; with none the session has no workspace")
	dir := flag.String("dir", "", "the session's workspace directory on --executor-id")
	flag.Parse()
	o.target, o.every = int64(*mib)<<20, int64(*every)<<20
	if *executorID != "" {
		o.workspace = &event.WorkspaceRef{ExecutorID: *executorID, Dir: *dir}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	sid, err := run(ctx, o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "historyfixture:", err)
		os.Exit(1)
	}
	fmt.Println(sid)
}

type options struct {
	dsnFile, owner, agent string
	workspace             *event.WorkspaceRef
	target, every         int64
	seed                  uint64
	compressiblePrefix    bool
}

func run(ctx context.Context, o options) (uuid.UUID, error) {
	if o.dsnFile == "" {
		return uuid.Nil, errors.New("--dsn-file names no file")
	}
	if o.owner == "" {
		return uuid.Nil, errors.New("--owner is required")
	}
	owner, err := event.ParseActor(o.owner)
	if err != nil {
		return uuid.Nil, fmt.Errorf("--owner: %w", err)
	}
	if owner.IsUnrecorded() {
		return uuid.Nil, fmt.Errorf("--owner %q is reserved for migrated records", o.owner)
	}
	if o.target <= 0 || o.every <= 0 {
		return uuid.Nil, errors.New("--mib and --checkpoint-mib must be positive")
	}
	raw, err := os.ReadFile(o.dsnFile)
	if err != nil {
		return uuid.Nil, err
	}
	dsn := strings.TrimSpace(string(raw))
	log, err := sessionlog.Open(ctx, dsn, sessionlog.Config{Lease: time.Hour})
	if err != nil {
		return uuid.Nil, err
	}
	defer log.Close()
	if _, err := log.Migrate(ctx); err != nil {
		return uuid.Nil, err
	}
	config, err := pg.PoolConfig(dsn)
	if err != nil {
		return uuid.Nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, config.ConnConfig)
	if err != nil {
		return uuid.Nil, err
	}
	defer conn.Close(ctx)
	sid, err := log.Create(ctx, owner, sessionlog.SessionSpec{Agent: o.agent, Workspace: o.workspace})
	if err != nil {
		return uuid.Nil, err
	}
	epoch, err := log.Acquire(ctx, sid, "historyfixture")
	if err != nil {
		return uuid.Nil, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback(ctx)
	var head int64
	err = tx.QueryRow(ctx, `select head_seq from sessions
		where id=$1 and lease_epoch=$2 and lease_expires_at > clock_timestamp()
		for no key update`, sid, epoch).Scan(&head)
	if err != nil {
		return uuid.Nil, fmt.Errorf("lock fixture head: %w", err)
	}
	if head != 0 {
		return uuid.Nil, fmt.Errorf("fixture starts at seq %d, not an empty log", head)
	}
	w := &writer{ctx: ctx, tx: tx, sid: sid, owner: owner, epoch: epoch, rng: rand.New(rand.NewPCG(o.seed, o.seed^0x9e3779b97f4a7c15))}
	w.fillPools()
	if o.compressiblePrefix {
		for _, pool := range [][]byte{w.text, w.raw} {
			for filled := 64; filled < len(pool); {
				filled += copy(pool[filled:], pool[:filled])
			}
		}
	}
	w.state, _ = core.Step(core.State{}, core.Opened{})
	started := time.Now()
	var sinceCheckpoint int64
	checkpoints := 0
	for w.bytes < o.target {
		before := w.bytes
		if err := w.turn(); err != nil {
			return uuid.Nil, err
		}
		sinceCheckpoint += w.bytes - before
		if sinceCheckpoint >= o.every || w.bytes >= o.target {
			if err := w.checkpoint(); err != nil {
				return uuid.Nil, err
			}
			checkpoints++
			sinceCheckpoint = 0
		}
	}
	if o.compressiblePrefix {
		w.rng = rand.New(rand.NewPCG(o.seed, o.seed^0x9e3779b97f4a7c15))
		w.fillPools()
	}
	if err := w.turn(); err != nil {
		return uuid.Nil, err
	}
	if err := w.finish(); err != nil {
		return uuid.Nil, err
	}
	if err := log.Release(ctx, sid, epoch); err != nil {
		return uuid.Nil, err
	}
	fmt.Fprintf(os.Stderr, "historyfixture: session %s: %d bytes of events to seq %d in %d turns, %d checkpoints, the newest covering to seq %d, in %s\n",
		sid, w.bytes, w.state.Seq, w.state.Turn, checkpoints, w.state.Floor, time.Since(started).Round(time.Millisecond))
	return sid, nil
}

const (
	replyText   = 48 << 10
	replyRaw    = 48 << 10
	toolOutput  = 128 << 10
	chunkSize   = 64 << 10
	resultEdge  = 16 << 10
	closingText = 16 << 10
	poolSize    = 1 << 20
	batchSize   = 1 << 20
)

var summary = "Summary of the session so far: the work read each part of the build log in turn, " +
	"ran its checks, and recorded what each part showed. " + strings.Repeat("The parts read so far agree with the plan. ", 90)

type writer struct {
	ctx           context.Context
	tx            pgx.Tx
	sid           uuid.UUID
	owner         event.Actor
	epoch         int64
	rng           *rand.Rand
	state         core.State
	bytes         int64
	text          []byte
	raw           []byte
	seq           int64
	checkpointSeq int64
	events        [][]any
	chunks        [][]any
	batchBytes    int
}

func (w *writer) fillPools() {
	letters := []byte("abcdefghijklmnopqrstuvwxyz      .\n")
	w.text = make([]byte, poolSize)
	w.raw = make([]byte, poolSize)
	for i := range w.text {
		w.text[i] = letters[w.rng.IntN(len(letters))]
		w.raw[i] = byte(w.rng.Uint32())
	}
}

func (w *writer) slice(pool []byte, n int) []byte {
	at := w.rng.IntN(len(pool) - n)
	return pool[at : at+n]
}

func (w *writer) feed(e core.Event) []core.Effect {
	var effects []core.Effect
	w.state, effects = core.Step(w.state, e)
	return effects
}

func effect[T core.Effect](effects []core.Effect, after string) (T, error) {
	for _, e := range effects {
		if t, ok := e.(T); ok {
			return t, nil
		}
	}
	var zero T
	return zero, fmt.Errorf("after %s the core asked for %#v, not a %T", after, effects, zero)
}

func (w *writer) count(evs []event.Event) {
	for _, ev := range evs {
		w.bytes += int64(len(ev.Body) + len(ev.Raw))
	}
}

func (w *writer) write(evs ...event.Event) ([]int64, error) {
	seqs := make([]int64, len(evs))
	for i, ev := range evs {
		size := len(ev.Body) + len(ev.Raw) + len(w.owner.Kind) + len(w.owner.ID) + 257
		if w.batchBytes+size > batchSize {
			if err := w.flush(); err != nil {
				return nil, err
			}
		}
		if ev.Kind == event.KindOutputChunk {
			chunk, err := event.Decode[event.OutputChunk](ev.Body)
			if err != nil {
				return nil, err
			}
			w.chunks = append(w.chunks, []any{w.sid, chunk.CallID, chunk.N, ev.Raw})
		} else {
			epoch := w.epoch
			var actor, via any
			if ev.Kind == event.KindInput {
				epoch = 0
				actor = w.owner.String()
				if w.owner.Via != "" {
					via = w.owner.Via
				}
			}
			w.seq++
			seqs[i] = w.seq
			w.events = append(w.events, []any{w.sid, w.seq, string(ev.Kind), string(ev.Author), epoch, ev.Body, ev.Raw, actor, via})
			if ev.Kind == event.KindCheckpoint {
				w.checkpointSeq = w.seq
			}
		}
		w.batchBytes += size
	}
	w.count(evs)
	return seqs, nil
}

func (w *writer) flush() error {
	if len(w.events) > 0 {
		n, err := w.tx.CopyFrom(w.ctx, pgx.Identifier{"events"},
			[]string{"session_id", "seq", "kind", "author", "epoch", "body", "raw", "actor", "actor_via"}, pgx.CopyFromRows(w.events))
		if err != nil {
			return fmt.Errorf("copy fixture events: %w", err)
		}
		if n != int64(len(w.events)) {
			return fmt.Errorf("copied %d of %d fixture events", n, len(w.events))
		}
		clear(w.events)
		w.events = w.events[:0]
	}
	if len(w.chunks) > 0 {
		n, err := w.tx.CopyFrom(w.ctx, pgx.Identifier{"output_chunks"},
			[]string{"session_id", "call_id", "n", "bytes"}, pgx.CopyFromRows(w.chunks))
		if err != nil {
			return fmt.Errorf("copy fixture output chunks: %w", err)
		}
		if n != int64(len(w.chunks)) {
			return fmt.Errorf("copied %d of %d fixture output chunks", n, len(w.chunks))
		}
		clear(w.chunks)
		w.chunks = w.chunks[:0]
	}
	w.batchBytes = 0
	return nil
}

func (w *writer) finish() error {
	if w.state.Seq != w.seq || w.state.Phase != core.Idle || w.state.Session != core.SessionOpen ||
		len(w.state.Started)+len(w.state.Taken)+len(w.state.Joined)+len(w.state.Waiting) != 0 || w.state.Compacting {
		return errors.New("fixture did not finish idle with no pending input or compaction")
	}
	for _, call := range w.state.Calls {
		if call.Status != core.Done {
			return fmt.Errorf("fixture finished with open call %s", call.ID)
		}
	}
	if err := w.flush(); err != nil {
		return err
	}
	res, err := w.tx.Exec(w.ctx, `update sessions set head_seq=$3, checkpoint_seq=$4
		where id=$1 and lease_epoch=$2 and lease_expires_at > clock_timestamp() and head_seq=0`,
		w.sid, w.epoch, w.seq, w.checkpointSeq)
	if err != nil {
		return fmt.Errorf("save fixture head: %w", err)
	}
	if res.RowsAffected() != 1 {
		return fmt.Errorf("save fixture head: %w", sessionlog.ErrFenced)
	}
	if err := w.tx.Commit(w.ctx); err != nil {
		return fmt.Errorf("commit fixture: %w", err)
	}
	return nil
}

func newEvent(kind event.Kind, author event.Author, body any) event.Event {
	ev, err := event.New(kind, author, body)
	if err != nil {
		panic(fmt.Sprintf("historyfixture: %s body: %v", kind, err))
	}
	return ev
}

func (w *writer) turn() error {
	n := w.state.Turn + 1
	in := newEvent(event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: fmt.Sprintf("historyfixture-%d", n), Source: event.SourceACP, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, fmt.Sprintf("Read part %d of the build log and say what it shows.", n))},
	})
	inSeqs, err := w.write(in)
	if err != nil {
		return err
	}
	start, err := effect[core.StartTurn](w.feed(core.Input{Seq: inSeqs[0], Wake: true}), "an input")
	if err != nil {
		return err
	}
	seqs, err := w.write(newEvent(event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: int(start.Turn), InputSeqs: start.Inputs}))
	if err != nil {
		return err
	}
	call, err := effect[core.CallModel](w.feed(core.TurnStarted{Seq: seqs[0], Turn: start.Turn}), "turn_started")
	if err != nil {
		return err
	}

	callID := fmt.Sprintf("t%ds%d_toolu_1", call.Turn, call.Step)
	args := fmt.Sprintf(`{"command":"cat build-part-%d.log"}`, n)
	reply := w.reply(call, string(w.slice(w.text, replyText)), w.slice(w.raw, replyRaw),
		event.Item{Type: event.ItemFunctionCall, CallID: callID, Name: "bash", Arguments: args, Status: "completed"})
	if seqs, err = w.write(reply); err != nil {
		return err
	}
	plan, err := effect[core.PlanTool](w.feed(core.Reply{Seq: seqs[0], Turn: call.Turn, Step: call.Step,
		Calls: []core.ToolCall{{ID: core.CallID(callID), Placement: core.PlaceExecutor}}, Final: true}), "a reply with a call")
	if err != nil {
		return err
	}
	if seqs, err = w.write(newEvent(event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
		Turn: int(call.Turn), CallID: string(plan.Call), Name: "bash", Args: json.RawMessage(args),
		Placement: event.PlacementExecutor, DeadlineMS: 300_000,
	})); err != nil {
		return err
	}
	if _, err := effect[core.RunTool](w.feed(core.ToolPlanned{Seq: seqs[0], Call: plan.Call}), "tool_planned"); err != nil {
		return err
	}
	if seqs, err = w.write(newEvent(event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{
		CallID: callID, ExecutorID: "historyfixture", PID: 1000 + int(n), PGID: 1000 + int(n),
	})); err != nil {
		return err
	}
	w.feed(core.ToolStarted{Seq: seqs[0], Call: plan.Call})

	output := w.slice(w.text, toolOutput)
	var results []event.Event
	for i := 0; i*chunkSize < len(output); i++ {
		chunk := newEvent(event.KindOutputChunk, event.AuthorExecutor, event.OutputChunk{CallID: callID, N: i})
		chunk.Raw = output[i*chunkSize : min((i+1)*chunkSize, len(output))]
		results = append(results, chunk)
	}
	exit := 0
	shown := fmt.Sprintf("%s\n[%d bytes left out]\n%s", output[:resultEdge], len(output)-2*resultEdge, output[len(output)-resultEdge:])
	result := newEvent(event.KindToolResult, event.AuthorExecutor, event.ToolResult{
		CallID: callID, Status: event.StatusOK, Result: event.TextResult(shown, false),
		OutputRef: &event.OutputRef{From: 0, To: len(results)}, ExitCode: &exit,
	})
	results = append(results, result)
	resultSeqs, err := w.write(results...)
	if err != nil {
		return err
	}
	next, err := effect[core.CallModel](w.feed(core.ToolResult{Seq: resultSeqs[len(resultSeqs)-1], Call: plan.Call, Status: core.ResultOK}), "the call's result")
	if err != nil {
		return err
	}

	closing := w.reply(next, string(w.slice(w.text, closingText)), w.slice(w.raw, closingText))
	if seqs, err = w.write(closing); err != nil {
		return err
	}
	end, err := effect[core.EndTurn](w.feed(core.Reply{Seq: seqs[0], Turn: next.Turn, Step: next.Step, Final: true}), "a final reply")
	if err != nil {
		return err
	}
	if seqs, err = w.write(newEvent(event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{
		Turn: int(next.Turn), Code: event.CodeDone, Model: "mock-model", InputSeqs: end.Inputs,
	})); err != nil {
		return err
	}
	w.feed(core.TurnEnded{Seq: seqs[0], Turn: next.Turn, Code: core.CodeDone})
	return nil
}

func (w *writer) reply(call core.CallModel, text string, raw []byte, items ...event.Item) event.Event {
	all := append([]event.Item{{Type: event.ItemMessage, Role: event.RoleAssistant, Status: "completed",
		Content: event.Parts{{Type: "output_text", Text: text}}}}, items...)
	ev := newEvent(event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: int(call.Turn), Step: int(call.Step), Provider: "mock", API: "anthropic-messages", Model: "mock-model",
		APIVersion: "2023-06-01", Items: all, Usage: event.Usage{Input: 1000, Output: len(text) / 4}, Finish: "stop",
	})
	ev.Raw = raw
	return ev
}

func (w *writer) checkpoint() error {
	before := w.state
	compact, err := effect[core.Compact](w.feed(core.ContextFull{Method: string(event.MethodSoft)}), "a full context")
	if err != nil {
		return err
	}
	if compact.CoversTo != before.Seq {
		return fmt.Errorf("the core covers to seq %d, not the newest event %d, which ends a turn", compact.CoversTo, before.Seq)
	}
	seqs, err := w.write(newEvent(event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodSoft, CoversToSeq: compact.CoversTo, CoreState: core.EncodeState(before),
		WindowItems: []event.Item{event.Text(event.RoleDeveloper, summary)},
	}))
	if err != nil {
		return err
	}
	w.feed(core.Checkpoint{Seq: seqs[0], CoversTo: compact.CoversTo})
	return nil
}
