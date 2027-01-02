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
// newest checkpoint its turn's closing reply and one more turn (a checkpoint covers only what a
// reply's request held, so it ends at the result the closing reply read). Every checkpoint has
// the same summary, and the core state it holds covers the same number of turns, so sessions of
// any size resume from a checkpoint and tail of the same size.
// With --compressible-prefix, only the payloads before the newest checkpoint use repeated
// bytes. The logical size and the checkpoint format are unchanged.
//
// It writes the log's events through the log's own writes, under a lease it takes, with the
// core's Step deciding each write from the events before it, so the core state of each checkpoint
// is the one a driver would have saved. With --copy it stores the events before the last turn as
// the rows those writes would store, with COPY in one transaction, and writes the last turn and the
// release through the log (sink.go; sink_test.go compares the two). Unlike a driver's, its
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

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func main() {
	var o options
	flag.StringVar(&o.dsnFile, "dsn-file", "", "the file holding the DSN of the harness's log database")
	flag.StringVar(&o.owner, "owner", "", "the required session owner, in kind:id form (e.g. person:owner@example.com)")
	mib := flag.Int("mib", 20, "MiB of history to write: event bodies, raw provider output and tool output chunks")
	flag.StringVar(&o.agent, "agent", "worker", "the agent definition the session runs")
	flag.StringVar(&o.existing, "existing-session", "", "fill an idle fixture root already created by an ACP client")
	every := flag.Int("checkpoint-mib", 2, "write a soft checkpoint after each this many MiB of history")
	flag.Uint64Var(&o.seed, "seed", 1, "the seed of the text and bytes written")
	flag.BoolVar(&o.compressiblePrefix, "compressible-prefix", false, "use repeated bytes before the newest checkpoint; keep a random tail")
	flag.BoolVar(&o.copy, "copy", false, "store the history before the last turn with COPY in one transaction, as the log's writes store it")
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
	dsnFile, owner, agent, existing string
	workspace                       *event.WorkspaceRef
	target, every                   int64
	seed                            uint64
	compressiblePrefix              bool
	copy                            bool
}

func run(ctx context.Context, o options) (_ uuid.UUID, retErr error) {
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
	log, err := sessionlog.Open(ctx, strings.TrimSpace(string(raw)), sessionlog.Config{Lease: time.Hour})
	if err != nil {
		return uuid.Nil, err
	}
	defer log.Close()
	if _, err := log.Migrate(ctx); err != nil {
		return uuid.Nil, err
	}
	fixture := event.WorkspaceRef{ExecutorID: "historyfixture-" + uuid.NewString(), Dir: os.TempDir()}
	if o.workspace != nil {
		fixture.Dir = o.workspace.Dir
	}
	var sid uuid.UUID
	if o.existing == "" {
		sid, err = log.Create(ctx, owner, sessionlog.SessionSpec{Agent: o.agent, Workspace: &fixture})
	} else {
		sid, err = uuid.Parse(o.existing)
	}
	if err != nil {
		return uuid.Nil, err
	}
	executor := sessionlog.Executor{ID: fixture.ExecutorID, URL: "http://127.0.0.1:1", Token: uuid.NewString()}
	incarnation, err := log.RegisterExecutor(ctx, executor)
	if err != nil {
		return uuid.Nil, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := log.RemoveExecutor(cleanup, fixture.ExecutorID); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("remove seed registration: %w", err))
		}
	}()
	renewed := time.Now()
	keepRegistered := func() error {
		if time.Since(renewed) < sessionlog.ExecutorLease/2 {
			return nil
		}
		renewed = time.Now()
		return log.RenewExecutor(ctx, fixture.ExecutorID, incarnation)
	}
	epoch, err := log.Acquire(ctx, sid, "historyfixture")
	if err != nil {
		return uuid.Nil, err
	}
	var restoreWorkspace = o.workspace
	var switched bool
	defer func() {
		if switched {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if _, _, err := log.AppendInput(ctx, sid, owner, newEvent(event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{
				DeliveryID: fixture.ExecutorID + "-restore", Workspace: restoreWorkspace, Reason: event.WorkspacePause,
			}), sessionlog.AppendOpts{IfIdle: true}); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("restore fixture workspace: %w", err))
			}
		}
	}()
	released := false
	defer func() {
		if !released {
			_ = log.Release(context.WithoutCancel(ctx), sid, epoch)
		}
	}()
	state, _ := core.Step(core.State{}, core.Opened{})
	if o.existing != "" {
		if o.workspace != nil {
			return uuid.Nil, errors.New("--existing-session uses the fixture session's existing workspace")
		}
		head, err := log.Head(ctx, sid)
		if err != nil {
			return uuid.Nil, err
		}
		if head.Owner != owner || head.OpenTurn != 0 || len(head.PendingInputs) != 0 || len(head.OpenCalls) != 0 ||
			head.CompactPending || head.ClosePending || head.State != sessionlog.StateOpen || head.Spec.Parent != nil || head.Spec.Agent != o.agent {
			return uuid.Nil, errors.New("--existing-session requires an idle root of the fixture owner and agent")
		}
		restoreWorkspace = head.Spec.Workspace
		if restoreWorkspace != nil {
			fixture.Dir = restoreWorkspace.Dir
		}
		if head.HeadSeq != 0 {
			events, err := log.Range(ctx, sid, head.HeadSeq, head.HeadSeq)
			if err != nil {
				return uuid.Nil, err
			}
			if len(events) != 1 || events[0].Kind != event.KindTurnEnded {
				return uuid.Nil, errors.New("--existing-session requires the last event to end its turn")
			}
			end, err := event.Decode[event.TurnEnded](events[0].Body)
			if err != nil {
				return uuid.Nil, err
			}
			// Add synthetic completed exchanges without changing the client's prior exchange
			// or editing its local store.
			state.Seq, state.Floor, state.Turn = head.HeadSeq, head.HeadSeq, int64(end.Turn)
		}
		seq, _, err := log.AppendInput(ctx, sid, owner, newEvent(event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{
			DeliveryID: fixture.ExecutorID, Workspace: &fixture, Reason: event.WorkspacePause,
		}), sessionlog.AppendOpts{IfIdle: true})
		if err != nil {
			return uuid.Nil, err
		}
		switched = true
		state.Seq = seq
	}
	w := &writer{ctx: ctx, sid: sid, owner: owner, epoch: epoch, state: state, rng: rand.New(rand.NewPCG(o.seed, o.seed^0x9e3779b97f4a7c15))}
	through := logSink{ctx: ctx, log: log, sid: sid, owner: owner, epoch: epoch}
	w.sink = through
	var copied *copySink
	if o.copy {
		head, err := log.Head(ctx, sid)
		if err != nil {
			return uuid.Nil, err
		}
		if copied, err = newCopySink(ctx, strings.TrimSpace(string(raw)), sid, owner, head.HeadSeq, head.CheckpointSeq); err != nil {
			return uuid.Nil, err
		}
		defer func() { retErr = errors.Join(retErr, copied.close()) }()
		copied.executorID, copied.incarnation = fixture.ExecutorID, incarnation
		w.sink = copied
	}
	w.start = event.ToolStarted{
		ExecutorID: fixture.ExecutorID, WorkspaceDir: fixture.Dir, ExecutorIncarnation: incarnation.String(),
	}
	w.fillPools()
	if o.compressiblePrefix {
		for _, pool := range [][]byte{w.text, w.raw} {
			for filled := 64; filled < len(pool); {
				filled += copy(pool[filled:], pool[:filled])
			}
		}
	}
	started := time.Now()
	var sinceCheckpoint int64
	checkpoints := 0
	for w.bytes < o.target {
		if copied == nil {
			if err := keepRegistered(); err != nil {
				return uuid.Nil, err
			}
		}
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
	if copied != nil {
		if err := copied.commit(); err != nil {
			return uuid.Nil, err
		}
		w.sink = through
		// The COPY kept its own private route live without a second transaction.
		if err := keepRegistered(); errors.Is(err, sessionlog.ErrNoExecutor) {
			incarnation, err = log.RegisterExecutor(ctx, executor)
			if err != nil {
				return uuid.Nil, err
			}
			w.start.ExecutorIncarnation = incarnation.String()
		} else if err != nil {
			return uuid.Nil, err
		}
	}
	if o.compressiblePrefix {
		w.rng = rand.New(rand.NewPCG(o.seed, o.seed^0x9e3779b97f4a7c15))
		w.fillPools()
	}
	if err := keepRegistered(); err != nil {
		return uuid.Nil, err
	}
	if err := w.turn(); err != nil {
		return uuid.Nil, err
	}
	restore := newEvent(event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{
		DeliveryID: fixture.ExecutorID + "-restore", Workspace: restoreWorkspace, Reason: event.WorkspacePause,
	})
	head, _, err := log.AppendInput(ctx, sid, owner, restore, sessionlog.AppendOpts{IfIdle: true})
	if err != nil {
		return uuid.Nil, err
	}
	switched = false
	w.count([]event.Event{restore})
	if err := log.Release(ctx, sid, epoch); err != nil {
		return uuid.Nil, err
	}
	released = true
	fmt.Fprintf(os.Stderr, "historyfixture: session %s: %d bytes of events to seq %d in %d turns, %d checkpoints, the newest covering to seq %d, in %s\n",
		sid, w.bytes, head, w.state.Turn, checkpoints, w.state.Floor, time.Since(started).Round(time.Millisecond))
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
)

var summary = "Summary of the session so far: the work read each part of the build log in turn, " +
	"ran its checks, and recorded what each part showed. " + strings.Repeat("The parts read so far agree with the plan. ", 90)

type writer struct {
	ctx   context.Context
	sink  sink
	sid   uuid.UUID
	owner event.Actor
	epoch int64
	rng   *rand.Rand
	state core.State
	read  core.State
	bytes int64
	text  []byte
	raw   []byte
	start event.ToolStarted
}

func (w *writer) fillPools() {
	letters := []byte("abcdefghijklmnopqrstuvwxyz      .\n")
	if w.text == nil {
		w.text = make([]byte, poolSize)
		w.raw = make([]byte, poolSize)
	}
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
	for i := range evs {
		evs[i].Epoch = w.epoch
	}
	seqs, err := w.sink.write(evs...)
	if err != nil {
		return nil, err
	}
	w.count(evs)
	return seqs, nil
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
	inSeq, err := w.sink.appendInput(in)
	if err != nil {
		return err
	}
	w.count([]event.Event{in})
	start, err := effect[core.StartTurn](w.feed(core.Input{Seq: inSeq, Wake: true}), "an input")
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
	reply := w.reply(call, seqs[0], string(w.slice(w.text, replyText)), w.slice(w.raw, replyRaw),
		event.Item{Type: event.ItemFunctionCall, CallID: callID, Name: "bash", Arguments: args, Status: "completed"})
	requestSeq := seqs[0]
	if seqs, err = w.write(reply); err != nil {
		return err
	}
	plan, err := effect[core.PlanTool](w.feed(core.Reply{Seq: seqs[0], Turn: call.Turn, Step: call.Step, RequestSeq: requestSeq,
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
	started := w.start
	started.CallID, started.PID, started.PGID = callID, 1000+int(n), 1000+int(n)
	if seqs, err = w.write(newEvent(event.KindToolStarted, event.AuthorExecutor, started)); err != nil {
		return err
	}
	w.feed(core.ToolStarted{Seq: seqs[0], Call: plan.Call})

	output := w.slice(w.text, toolOutput)
	var results []event.Event
	for i := 0; i*chunkSize < len(output); i++ {
		chunk := newEvent(event.KindOutputChunk, event.AuthorExecutor, event.OutputChunk{CallID: callID, N: i})
		chunk.Raw = output[i*chunkSize : min((i+1)*chunkSize, len(output))]
		chunk.Epoch = w.epoch
		results = append(results, chunk)
	}
	exit := 0
	shown := fmt.Sprintf("%s\n[%d bytes left out]\n%s", output[:resultEdge], len(output)-2*resultEdge, output[len(output)-resultEdge:])
	result := newEvent(event.KindToolResult, event.AuthorExecutor, event.ToolResult{
		CallID: callID, Status: event.StatusOK, Result: event.TextResult(shown, false),
		OutputRef: &event.OutputRef{From: 0, To: len(results)}, ExitCode: &exit,
	})
	result.Epoch = w.epoch
	results = append(results, result)
	resultSeqs, err := w.sink.appendResult(results...)
	if err != nil {
		return err
	}
	w.count(results)
	resultSeq := resultSeqs[len(resultSeqs)-1]
	next, err := effect[core.CallModel](w.feed(core.ToolResult{Seq: resultSeq, Call: plan.Call, Status: core.ResultOK}), "the call's result")
	if err != nil {
		return err
	}
	w.read = w.state

	closing := w.reply(next, resultSeq, string(w.slice(w.text, closingText)), w.slice(w.raw, closingText))
	if seqs, err = w.write(closing); err != nil {
		return err
	}
	end, err := effect[core.EndTurn](w.feed(core.Reply{Seq: seqs[0], Turn: next.Turn, Step: next.Step, RequestSeq: resultSeq,
		Final: true}), "a final reply")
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

func (w *writer) reply(call core.CallModel, requestSeq int64, text string, raw []byte, items ...event.Item) event.Event {
	all := append([]event.Item{{Type: event.ItemMessage, Role: event.RoleAssistant, Status: "completed",
		Content: event.Parts{{Type: "output_text", Text: text}}}}, items...)
	ev := newEvent(event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: int(call.Turn), Step: int(call.Step), Provider: "mock", API: "anthropic-messages", Model: "mock-model",
		APIVersion: "2023-06-01", Items: all, Usage: event.Usage{Input: 1000, Output: len(text) / 4}, Finish: "stop",
		RequestSeq: requestSeq,
	})
	ev.Raw = raw
	return ev
}

func (w *writer) checkpoint() error {
	compact, err := effect[core.Compact](w.feed(core.ContextFull{Method: string(event.MethodSoft)}), "a full context")
	if err != nil {
		return err
	}
	if compact.CoversTo != w.read.Seq {
		return fmt.Errorf("the core covers to seq %d, not %d, the newest event a closing reply's request held", compact.CoversTo, w.read.Seq)
	}
	seqs, err := w.write(newEvent(event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodSoft, CoversToSeq: compact.CoversTo, CoreStateVersion: core.StateVersion, CoreState: core.EncodeState(w.read),
		WindowItems: []event.Item{event.Text(event.RoleDeveloper, summary)},
	}))
	if err != nil {
		return err
	}
	w.feed(core.Checkpoint{Seq: seqs[0], CoversTo: compact.CoversTo})
	return nil
}
