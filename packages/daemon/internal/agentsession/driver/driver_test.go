package driver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/compact"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type observeForkWorktree struct {
	executor.Commander
	calls chan executor.Worktree
	dir   string
}

func (e observeForkWorktree) Worktree(_ context.Context, w executor.Worktree) (string, error) {
	e.calls <- w
	return e.dir, nil
}

func TestResumeForkWorktreeUsesSourceWorkspace(t *testing.T) {
	r := newRig(t, rigOptions{lease: 3 * time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("answer"), nil }
	ctx := testwait.Context(t)
	_, stop := r.start("source", nil)
	source := r.session(sessionlog.SessionSpec{Agent: "coder", Workspace: r.ws})
	r.send(source, "open", "source question")
	point := r.await(source, "the source turn to end", turnEnded(1)).Seq
	stop()
	at, err := reqctx.WindowAt(ctx, r.log, source, point, reqctx.AtOptions{})
	if err != nil {
		t.Fatal(err)
	}
	open, err := reqctx.ForkCheckpoint(at, event.ForkRef{Session: source, Seq: point}, "", false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	newFork := func() uuid.UUID {
		id := uuid.New()
		if _, err := r.log.CreateFork(ctx, id, testOwner, sessionlog.SessionSpec{
			Agent: "coder", WorktreePending: true, Fork: &sessionlog.ForkPoint{Session: source, Seq: point},
		}, open); err != nil {
			t.Fatal(err)
		}
		return id
	}
	closed, pending := newFork(), newFork()
	close := mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "close"})
	if _, _, err := r.log.AppendInput(ctx, closed, testOwner, close, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	ex := observeForkWorktree{Commander: r.exec, calls: make(chan executor.Worktree, 2), dir: sessionlog.ForkWorktreeDir(r.ws.Dir, pending)}
	r.start("forks", func(cfg *Config) {
		cfg.CurrentExecutor = func(_ context.Context, id string) (executor.Commander, error) {
			if id != r.ws.ExecutorID {
				return nil, sessionlog.ErrNoExecutor
			}
			return ex, nil
		}
	})
	ready := r.await(pending, "the fork's worktree decision", kind(event.KindWorkspaceSet))
	ended := decode[event.SessionEnded](t, r.await(closed, "the closed fork to end", kind(event.KindSessionEnded)))
	want := executor.Worktree{Session: source, CallID: "fork:" + pending.String(), Base: r.ws.Dir, Fork: true}
	if ended.Code != event.CodeClosed || len(ex.calls) != 1 || <-ex.calls != want {
		t.Fatalf("wrong worktree requests or close result, want only %+v and a closed fork; got %+v", want, ended)
	}
	set := decode[event.WorkspaceSet](t, ready)
	if ready.Epoch <= 0 || set.Reason != event.WorkspaceForkWorktree || set.Workspace == nil ||
		set.Workspace.Dir != ex.dir || set.Workspace.ExecutorID != r.ws.ExecutorID {
		t.Fatalf("worktree decision %+v at epoch %d", set, ready.Epoch)
	}
}

func TestHistoryThroughFork(t *testing.T) {
	r := newRig(t, rigOptions{lease: time.Minute})
	ctx := testwait.Context(t)
	r.agent("coder", "You code.")
	digest, err := r.log.PutAgentDefinition(ctx, "coder", r.agents["coder"])
	if err != nil {
		t.Fatal(err)
	}
	source := r.session(sessionlog.SessionSpec{Agent: "coder", AgentDigest: digest, AgentOrigin: "/driver-test/coder.md"})
	doc := mustEvent(t, event.KindDocRevision, event.AuthorDriver, event.DocRevision{Doc: event.DocNotes, Text: "history"})
	leased := func(sid uuid.UUID, do func(epoch int64) error) {
		t.Helper()
		epoch, err := r.log.Acquire(ctx, sid, "history-fixture")
		if err != nil {
			t.Fatal(err)
		}
		if err := do(epoch); err != nil {
			t.Fatal(err)
		}
		if err := r.log.Release(ctx, sid, epoch); err != nil {
			t.Fatal(err)
		}
	}
	write := func(sid uuid.UUID, events ...event.Event) {
		t.Helper()
		leased(sid, func(epoch int64) error {
			_, err := r.log.Write(ctx, sid, epoch, events...)
			return err
		})
	}
	call := func(sid uuid.UUID, id, output string, prefix, tail []event.Event) {
		t.Helper()
		plan := mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: id, Turn: 1, Name: "bash", Placement: event.PlacementDriver})
		result := mustEvent(t, event.KindToolResult, event.AuthorDriver, event.ToolResult{
			CallID: id, Status: event.StatusOK, OutputRef: &event.OutputRef{From: 0, To: 1},
		})
		leased(sid, func(epoch int64) error {
			if _, err := r.log.Write(ctx, sid, epoch, append(prefix, plan)...); err != nil {
				return err
			}
			if err := r.log.WriteChunks(ctx, sid, epoch, id, 0, [][]byte{[]byte(output)}); err != nil {
				return err
			}
			_, err := r.log.Write(ctx, sid, epoch, append([]event.Event{result}, tail...)...)
			return err
		})
	}
	rewind := func(sid uuid.UUID, head, to int64, tail ...event.Event) {
		t.Helper()
		req := mustEvent(t, event.KindRewindRequested, event.AuthorGateway, event.RewindRequested{HeadSeq: head, ToSeq: to})
		seq, dup, err := r.log.AppendInput(ctx, sid, testOwner, req, sessionlog.AppendOpts{})
		if err != nil || dup || seq != head+1 {
			t.Fatalf("request rewind: seq=%d dup=%t err=%v", seq, dup, err)
		}
		checkpoint := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
			Method: event.MethodRewind, CoversToSeq: seq, Rewind: &event.RewindRef{ToSeq: to, RequestSeq: seq},
		})
		write(sid, append([]event.Event{checkpoint}, tail...)...)
	}
	forkAt := func(parent uuid.UUID, point int64) uuid.UUID {
		t.Helper()
		id := uuid.New()
		ref := &event.ForkRef{Session: parent, Seq: point}
		checkpoint := mustEvent(t, event.KindCheckpoint, event.AuthorGateway, event.Checkpoint{
			Method: event.MethodFork, CoversToSeq: point, Fork: ref,
		})
		if _, err := r.log.CreateFork(ctx, id, testOwner, sessionlog.SessionSpec{Fork: &sessionlog.ForkPoint{
			Session: parent, Seq: point,
		}}, checkpoint); err != nil {
			t.Fatal(err)
		}
		return id
	}
	call(source, "same-call", "inherited output", []event.Event{doc}, []event.Event{doc, doc}) // inherited result at 3
	rewind(source, 5, 3, doc)                                                                  // request 6, checkpoint 7, new line resumes at 8
	fork := forkAt(source, 8)                                                                  // checkpoint 9
	call(fork, "fork-call", "fork output", nil, []event.Event{doc})                            // fork's own result at 11
	nested := forkAt(fork, 11)                                                                 // its own checkpoint at 12
	rewind(source, 8, 5)                                                                       // restore 4 and 5 in the source, not in either fork
	call(source, "late-call", "output beyond fork point", nil, nil)                            // late result at 12

	reg, err := tools.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	chunks := func(t *testing.T, s *session, input, want string) {
		t.Helper()
		res, err := reg.RunDriver(ctx, s, tools.Env{}, func() error { return nil }, "chunk-call", tools.History, json.RawMessage(input))
		if want == "" {
			var refused *refusal
			if !errors.As(err, &refused) && (err != nil || !res.IsError) {
				t.Errorf("history chunks %s = %+v, %v; want a refusal", input, res, err)
			}
		} else if err != nil || res.IsError || len(res.Content) != 1 || res.Content[0].Text != want {
			t.Errorf("history chunks %s = %+v, %v; want %q", input, res, err, want)
		}
	}
	root := &session{d: &Driver{cfg: Config{Log: r.log}}, id: source}
	chunks(t, root, `{"call_id":"late-call","from_chunk":0,"to_chunk":1}`, "output beyond fork point")
	chunks(t, root, `{"call_id":"no-such-call","from_chunk":0,"to_chunk":1}`, "")
	chunks(t, root, `{"call_id":"late-call","from_chunk":1,"to_chunk":2}`, "")

	read := func(t *testing.T, sid uuid.UUID, owners []uuid.UUID, abandoned []int64) *session {
		t.Helper()
		head, err := r.log.Head(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		s := &session{d: &Driver{cfg: Config{Log: r.log}}, id: sid, head: head}
		events, err := s.Range(ctx, 1, int64(len(owners)))
		if err != nil || len(events) != len(owners) {
			t.Fatalf("history: got %d events, %v; want %d", len(events), err, len(owners))
		}
		for i, ev := range events {
			if ev.Seq != int64(i+1) || ev.Session != owners[i] {
				t.Fatalf("event %d = seq %d from %s; want seq %d from %s", i, ev.Seq, ev.Session, i+1, owners[i])
			}
		}
		got, err := s.Abandoned(ctx, 1, int64(len(owners))+2)
		if err != nil || !slices.Equal(got, abandoned) {
			t.Errorf("abandoned events = %v, %v; want %v", got, err, abandoned)
		}
		chunks(t, s, `{"call_id":"same-call","from_chunk":0,"to_chunk":1}`, "inherited output")
		chunks(t, s, `{"call_id":"fork-call","from_chunk":0,"to_chunk":1}`, "fork output")
		chunks(t, s, `{"call_id":"late-call","from_chunk":0,"to_chunk":1}`, "")
		return s
	}
	owners := []uuid.UUID{source, source, source, source, source, source, source, source, fork, fork, fork, fork}
	t.Run("fork", func(t *testing.T) {
		s := read(t, fork, owners, []int64{4, 5, 6})
		events, err := s.Range(ctx, 8, 9)
		if err != nil || len(events) != 2 || events[0].Seq != 8 || events[0].Session != source || events[1].Seq != 9 || events[1].Session != fork {
			t.Errorf("history from the fork point: %d events, %v; want seq 8 from the source, then seq 9 from the fork", len(events), err)
		}
	})
	t.Run("nested", func(t *testing.T) {
		prefix := append(slices.Clone(owners[:11]), nested)
		s := read(t, nested, prefix, []int64{4, 5, 6})
		res, err := reg.RunDriver(ctx, s, tools.Env{}, func() error { return nil }, "history-call", tools.History, json.RawMessage(`{"from_seq":6,"to_seq":11}`))
		if err != nil || res.IsError || len(res.Content) != 1 {
			t.Fatalf("history tool: %+v, %v", res, err)
		}
		text := res.Content[0].Text
		abandonedLine := regexp.MustCompile(`(?m)^seq 6 rewind_requested [^\n]* \[abandoned\]$`)
		marked := regexp.MustCompile(`(?m)^seq .* \[abandoned\]$`)
		if len(marked.FindAllString(text, -1)) != 1 || !abandonedLine.MatchString(text) ||
			!strings.Contains(text, "seq 10 tool_planned") || !strings.Contains(text, "seq 11 tool_result") ||
			strings.Contains(text, "seq 5 ") || strings.Contains(text, "seq 12 ") {
			t.Errorf("history tool from 6 to 11 = %q; want one abandoned event and the bounded inherited range", text)
		}
	})
	t.Run("reused call", func(t *testing.T) {
		reused := forkAt(fork, 12)
		plan := mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
			CallID: "same-call", Turn: 1, Name: "bash", Placement: event.PlacementDriver,
		})
		write(reused, plan)
		head, err := r.log.Head(ctx, reused)
		if err != nil {
			t.Fatal(err)
		}
		s := &session{d: &Driver{cfg: Config{Log: r.log}}, id: reused, head: head}
		chunks(t, s, `{"call_id":"same-call","from_chunk":0,"to_chunk":1}`, "")
	})
	t.Run("forks below and at an inherited plan", func(t *testing.T) {
		for _, tc := range []struct {
			point int64
			want  string
		}{{1, ""}, {2, "inherited output"}} {
			t.Run(fmt.Sprintf("seq_%d", tc.point), func(t *testing.T) {
				id := forkAt(fork, tc.point)
				head, err := r.log.Head(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				s := &session{d: &Driver{cfg: Config{Log: r.log}}, id: id, head: head}
				chunks(t, s, `{"call_id":"same-call","from_chunk":0,"to_chunk":1}`, tc.want)
			})
		}
	})
	t.Run("rewound fork", func(t *testing.T) {
		rewind(fork, 12, 2) // cut inherited events too; checkpoint 14 is not abandoned
		s := read(t, fork, append(owners, fork, fork), []int64{3, 4, 5, 6, 8, 10, 11, 12, 13})
		if got, err := s.Abandoned(ctx, 1, 12); err != nil || !slices.Equal(got, []int64{3, 4, 5, 6, 8, 10, 11, 12}) {
			t.Errorf("abandoned events in a page that ends before the rewind = %v, %v; want [3 4 5 6 8 10 11 12]", got, err)
		}
	})
}

func TestLiveToolStartDoesNotCopyTheCallWindow(t *testing.T) {
	calls := make([]core.Call, 1000)
	for i := range calls {
		calls[i] = core.Call{ID: core.CallID(fmt.Sprintf("earlier-%d", i)), Status: core.Done}
	}
	last := len(calls) - 1
	calls[last] = core.Call{ID: "current", Status: core.Planned}
	s := &session{d: &Driver{}, state: core.State{Calls: calls}}
	var start core.Event = core.ToolStarted{Seq: 10, Call: "current"}
	if allocs := testing.AllocsPerRun(20, func() {
		s.state.Calls[last].Status = core.Planned
		s.apply(start)
	}); allocs != 0 {
		t.Errorf("applying a start to the live core allocated %g times per call; want none", allocs)
	}
	if got := s.state.Calls[last].Status; got != core.Started {
		t.Fatalf("the current call is %v after its start; want Started", got)
	}
	if got := s.state.Calls[last-1].Status; got != core.Done {
		t.Fatalf("an earlier call became %v; want Done", got)
	}
}

func TestLiveCoreMatchesReplayAndKeepsObservedStates(t *testing.T) {
	var observed []core.State
	var encoded [][]byte
	hooked := &session{d: &Driver{cfg: Config{Stepped: func(_ uuid.UUID, s core.State, _ core.Event) {
		observed = append(observed, s)
		encoded = append(encoded, core.EncodeState(s))
	}}}}
	live := &session{d: &Driver{}}
	var replay core.State
	events := []core.Event{
		core.Input{Seq: 1, Wake: true},
		core.TurnStarted{Seq: 2, Turn: 1},
		core.Reply{Seq: 3, Turn: 1, Step: 1, Calls: []core.ToolCall{{ID: "a"}, {ID: "b"}}},
		core.ToolPlanned{Seq: 4, Call: "a"},
		core.ToolPlanned{Seq: 5, Call: "b"},
		core.ToolStarted{Seq: 6, Call: "a"},
		core.Recovered{Live: []core.CallID{"a"}},
		core.ToolResult{Seq: 7, Call: "a"},
		core.ToolStarted{Seq: 8, Call: "b"},
		core.ToolResult{Seq: 9, Call: "b"},
		core.ToolStarted{Seq: 6, Call: "a"},
		core.Checkpoint{Seq: 10, CoversTo: 9},
		core.Reply{Seq: 11, Turn: 1, Step: 2, Calls: []core.ToolCall{{ID: "c"}}},
		core.ToolPlanned{Seq: 12, Call: "c"},
		core.CancelRequested{Seq: 13},
		core.CancelApplied{Seq: 14, Turn: 1},
	}
	for _, event := range events {
		var want []core.Effect
		replay, want = core.Step(replay, event)
		for _, s := range []*session{live, hooked} {
			got := s.apply(event)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(s.state, replay) {
				t.Fatalf("after %T: effects %+v, state %+v; want effects %+v, state %+v", event, got, s.state, want, replay)
			}
		}
	}
	if len(observed) != len(events) {
		t.Fatalf("observer saw %d states; want %d", len(observed), len(events))
	}
	for i, s := range observed {
		if !bytes.Equal(core.EncodeState(s), encoded[i]) {
			t.Fatalf("the driver changed the state retained by its observer at event %d", i)
		}
	}
}

func BenchmarkToolTurnCore(b *testing.B) {
	const calls = 999
	events := make([]core.Event, 0, 2+4*calls)
	events = append(events, core.Input{Seq: 1, Wake: true}, core.TurnStarted{Seq: 2, Turn: 1})
	for i := range calls {
		id := core.CallID(fmt.Sprintf("call-%d", i))
		seq := int64(3 + 4*i)
		events = append(events,
			core.Reply{Seq: seq, Turn: 1, Step: int64(i + 1), Calls: []core.ToolCall{{ID: id}}},
			core.ToolPlanned{Seq: seq + 1, Call: id},
			core.ToolStarted{Seq: seq + 2, Call: id},
			core.ToolResult{Seq: seq + 3, Call: id},
		)
	}
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{"shared", Config{Stepped: func(uuid.UUID, core.State, core.Event) {}}},
		{"owned", Config{}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			s := &session{d: &Driver{cfg: tc.cfg}}
			for b.Loop() {
				s.state = core.State{}
				for _, e := range events {
					s.apply(e)
				}
			}
			if s.state.Step != calls+1 || len(s.state.Calls) != calls {
				b.Fatalf("the core reached step %d with %d calls; want %d steps and %d calls", s.state.Step, len(s.state.Calls), calls+1, calls)
			}
		})
	}
}

type replyPlanLog struct {
	sessionlog.Log
	batch func(context.Context, uuid.UUID, int64, []event.Event) ([]int64, error)
}

func (l replyPlanLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if len(evs) == 2 && evs[0].Kind == event.KindModelReply && evs[1].Kind == event.KindToolPlanned {
		return l.batch(ctx, sid, epoch, evs)
	}
	return l.Log.Write(ctx, sid, epoch, evs...)
}

func TestAReplyAndItsFirstToolPlanCommitTogether(t *testing.T) {
	for _, when := range []string{"no cancel", "before", "after"} {
		t.Run(when, func(t *testing.T) {
			r := newRig(t, rigOptions{lease: time.Minute})
			r.agent("coder", "You code.")
			r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
				if len(req.results()) != 0 {
					return say("finished"), nil
				}
				return calls(toolCall{"call", "bash", `{"command":"echo finished"}`}), nil
			}
			sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
			cancel := mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel"})
			var batches atomic.Int32
			r.start("driver", func(c *Config) {
				c.Log = replyPlanLog{Log: r.log, batch: func(ctx context.Context, sid uuid.UUID, epoch int64, evs []event.Event) ([]int64, error) {
					batches.Add(1)
					appendCancel := func() error {
						_, _, err := r.log.AppendInput(ctx, sid, testOwner, cancel, sessionlog.AppendOpts{})
						return err
					}
					if when == "before" {
						if err := appendCancel(); err != nil {
							return nil, err
						}
					}
					seqs, err := r.log.Write(ctx, sid, epoch, evs...)
					if err == nil && when == "before" {
						t.Error("the reply and plan committed after the observed head advanced")
					}
					if err == nil && when == "after" {
						err = appendCancel()
					}
					return seqs, err
				}}
			})
			r.send(sid, "d1", "go")
			end := r.await(sid, "turn to end", turnEnded(1))
			if got := batches.Load(); got != 1 {
				t.Fatalf("the driver attempted %d reply-and-plan writes, want one", got)
			}
			var reply, plan int64
			var starts, results int
			for _, ev := range r.events(sid) {
				switch ev.Kind {
				case event.KindModelReply:
					if reply == 0 {
						reply = ev.Seq
					}
				case event.KindToolPlanned:
					plan = ev.Seq
				case event.KindToolStarted:
					starts++
				case event.KindToolResult:
					results++
				}
			}
			code := decode[event.TurnEnded](t, end).Code
			if when == "before" {
				if code != event.CodeCancelled || plan != 0 || starts != 0 || results != 0 {
					t.Fatalf("cancel before the write: code %s, plan %d, starts/results %d/%d", code, plan, starts, results)
				}
				return
			}
			if reply == 0 || plan != reply+1 {
				t.Fatalf("reply and plan are not consecutive: %d, %d", reply, plan)
			}
			if when == "after" && (code != event.CodeCancelled || starts != 0 || results != 0) {
				t.Fatalf("cancel after the write: code %s, starts/results %d/%d", code, starts, results)
			}
			if when == "no cancel" && (code != event.CodeDone || starts != 1 || results != 1) {
				t.Fatalf("without cancel: code %s, starts/results %d/%d", code, starts, results)
			}
		})
	}
}

type wakeTestLog struct {
	sessionlog.Log
	empty, acquires atomic.Int32
	wakes           <-chan sessionlog.Notice
	beforeRelease   func(context.Context)
	mu              sync.Mutex
	acquired        []string
}

func (l *wakeTestLog) AcquireLease(ctx context.Context, sid uuid.UUID, owner string, alone bool) (sessionlog.Taken, error) {
	l.acquires.Add(1)
	taken, err := l.Log.AcquireLease(ctx, sid, owner, alone)
	l.mu.Lock()
	l.acquired = append(l.acquired, fmt.Sprintf("%s epoch %d (%v) at %s", sid, taken.Epoch, err, time.Now().Format("15:04:05.000000")))
	l.mu.Unlock()
	return taken, err
}

func (l *wakeTestLog) Release(ctx context.Context, sid uuid.UUID, epoch int64) error {
	if l.beforeRelease != nil {
		l.beforeRelease(ctx)
	}
	return l.Log.Release(ctx, sid, epoch)
}

func (l *wakeTestLog) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	evs, err := l.Log.Range(ctx, sid, from, to)
	if err == nil && len(evs) == 0 {
		l.empty.Add(1)
	}
	return evs, err
}

func (l *wakeTestLog) Wake(ctx context.Context) (<-chan sessionlog.Notice, error) {
	if l.wakes != nil {
		return l.wakes, nil
	}
	return l.Log.Wake(ctx)
}

type immediateResults struct {
	executor.Commander
	log  sessionlog.Log
	left int
	from int64
}

func (e *immediateResults) Run(ctx context.Context, run executor.Run) error {
	if err := e.Commander.Run(ctx, run); err != nil || e.left == 0 {
		return err
	}
	e.left--
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		evs, err := e.log.Range(ctx, run.Session, e.from, 1<<63-1)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			e.from = ev.Seq + 1
			if ev.Kind == event.KindToolResult {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func TestTheDriverReadsNoEmptyRangeForItsOwnCommits(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	const joined = "an input between tool start and result"
	gate := filepath.Join(r.ws.Dir, "joined")
	t.Cleanup(func() { _ = os.WriteFile(gate, nil, 0o600) })
	args, err := json.Marshal(map[string]string{"command": fmt.Sprintf("until test -f %q; do sleep 0.02; done", gate)})
	if err != nil {
		t.Fatal(err)
	}
	next := make(chan string, 1)
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		step := len(req.results()) + 1
		switch step {
		case 10:
			return calls(toolCall{"c10", "bash", string(args)}), nil
		case 11:
			next <- req.userText()
		case 31:
			return say("done"), nil
		}
		return calls(toolCall{fmt.Sprintf("c%d", step), "bash", `{"command":"true"}`}), nil
	}
	l := &wakeTestLog{Log: r.log}
	fed := make(chan int64, 32)
	stepTen := make(chan int64, 1)
	d, _ := r.start("driver", func(c *Config) {
		c.Log = l
		ex := &immediateResults{Commander: r.exec, log: r.log, left: 9, from: 1}
		c.Executor = func(context.Context, string) (executor.Commander, error) { return ex, nil }
		c.Stepped = func(_ uuid.UUID, _ core.State, e core.Event) {
			switch v := e.(type) {
			case core.Input:
				fed <- v.Seq
			case core.ToolStarted:
				if strings.HasSuffix(string(v.Call), "_c10") {
					stepTen <- v.Seq
				}
			}
		}
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "start", "go")
	testwait.Receive(t, "the starting input to be fed", fed)
	started := testwait.ReceiveWithin(t, 20*time.Second, "step ten's tool_started", "the driver must feed the start before the input commits", stepTen)
	seq := r.send(sid, "join", joined)
	if seq != started+1 {
		t.Fatalf("joined input seq %d; want exactly one past the tool start at %d", seq, started)
	}
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	select {
	case got := <-fed:
		if got != seq {
			t.Fatalf("fed input seq %d; want %d", got, seq)
		}
	case <-deadline.C:
		t.Fatal("the driver did not feed the new input while step ten's tool was running")
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-next:
		if !strings.Contains(got, joined) {
			t.Fatalf("the next request does not carry the input: %q", got)
		}
	case <-deadline.C:
		t.Fatal("the next request did not arrive within two seconds of the input")
	}
	if got := decode[event.TurnEnded](t, r.await(sid, "the turn to end", turnEnded(1))).Code; got != event.CodeDone {
		t.Fatalf("turn ended %s; want done", got)
	}
	testwait.Eventually(t, "the driver to let the session go", func() bool { return d.Held() == 0 })
	if n := l.empty.Load(); n > 3 {
		t.Fatalf("%d empty ranges over a 30-step turn; want at most 3", n)
	}
}

func TestACancelDuringAModelFallbackStopsTheCall(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/fail", "fake/hold")
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	type cancelCommit struct {
		seq int64
		err error
	}
	committed := make(chan cancelCommit, 1)
	fallback, stopped := make(chan struct{}), make(chan struct{})
	wakes := make(chan sessionlog.Notice, 2)
	cancel := mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel"})
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		switch req.model {
		case "fail":
			seq, _, err := r.log.AppendInput(ctx, sid, testOwner, cancel, sessionlog.AppendOpts{})
			committed <- cancelCommit{seq, err}
			return failed("first route failed"), nil
		case "hold":
			close(fallback)
			select {
			case <-ctx.Done():
				close(stopped)
				return agentloop.CallResult{}, ctx.Err()
			case <-time.After(30 * time.Second):
				return say("too late"), nil
			}
		default:
			return agentloop.CallResult{}, fmt.Errorf("unexpected model %s", req.model)
		}
	}
	r.start("driver", func(c *Config) { c.Log = &wakeTestLog{Log: r.log, wakes: wakes} })
	wakes <- sessionlog.Notice{Session: sid, Seq: r.send(sid, "start", "think")}
	commit := testwait.Receive(t, "the cancel to commit", committed)
	if commit.err != nil {
		t.Fatal(commit.err)
	}
	testwait.Receive(t, "the fallback request to start", fallback)
	wakes <- sessionlog.Notice{Session: sid, Seq: commit.seq}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("the fallback model's context did not end within two seconds of the cancel")
	}
	if got := decode[event.TurnEnded](t, r.await(sid, "the turn to end", turnEnded(1))).Code; got != event.CodeCancelled {
		t.Fatalf("turn ended %s; want cancelled", got)
	}
}

func TestHungExecutorDoesNotBlockTheLoop(t *testing.T) {
	const timeout = time.Second
	for _, tc := range []struct {
		name      string
		reconcile int32
	}{
		{"renewal", 2},
		{"afterFailedRun", 2},
		{"resume", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, rigOptions{deferRegistration: true})
			r.agent("coder", "You code.")
			r.model.script = func(ctx context.Context, _ request) (agentloop.CallResult, error) {
				if tc.name == "resume" {
					<-ctx.Done()
					return agentloop.CallResult{}, ctx.Err()
				}
				return calls(toolCall{"call", "bash", `{"command":"sleep 300"}`}), nil
			}
			real, err := executor.Handler(r.exec, "token")
			if err != nil {
				t.Fatal(err)
			}
			hung := make(chan executor.Reconcile, 1)
			disconnected := make(chan struct{})
			var reconciles atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/run" && tc.name == "afterFailedRun" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if req.URL.Path == "/reconcile" && reconciles.Add(1) == tc.reconcile {
					body, err := io.ReadAll(req.Body)
					var rec executor.Reconcile
					if err == nil {
						err = json.Unmarshal(body, &rec)
					}
					if err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					hung <- rec
					<-req.Context().Done()
					close(disconnected)
					return
				}
				real.ServeHTTP(w, req)
			}))
			t.Cleanup(server.Close)
			reg := sessionlog.Executor{ID: r.ws.ExecutorID, URL: server.URL, Token: "token"}
			r.registerExecutor(reg.URL, reg.Token)
			var sid uuid.UUID
			if tc.name == "renewal" {
				_, sid, _, _ = startCallAcrossRenewals(t, r, false, func(c *Config) {
					dir := NewExecutorDirectory(r.log, timeout)
					c.Executor, c.CurrentExecutor = dir.Cached, dir.Current
				})
				registerForRenewalTest(t, r, reg)
			} else {
				dir := NewExecutorDirectory(r.log, timeout)
				r.start("driver", func(c *Config) {
					c.Executor, c.CurrentExecutor = dir.Cached, dir.Current
				})
				sid = r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
				r.send(sid, "start", "go")
			}
			rec := testwait.ReceiveWithin(t, 10*time.Second, "the executor to receive the "+tc.name+" reconciliation", "the request did not reach the fixture", hung)
			if rec.Session != sid || (len(rec.Calls) == 0) != (tc.name == "resume") {
				t.Fatalf("wrong reconciliation hit the fixture: %+v", rec)
			}
			deadline := time.Now().Add(timeout + time.Second)
			cancel := mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel"})
			if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, cancel, sessionlog.AppendOpts{}); err != nil {
				t.Fatal(err)
			}
			testwait.ReceiveWithin(t, time.Until(deadline), "the HTTP client to leave the unanswered request", "a hung executor blocked the session loop", disconnected)
			if !testwait.Holds(time.Until(deadline), testwait.Poll, func() bool {
				for _, ev := range r.events(sid) {
					if turnEnded(1)(ev) {
						if got := decode[event.TurnEnded](t, ev).Code; got != event.CodeCancelled {
							t.Fatalf("turn ended %s; want cancelled", got)
						}
						return true
					}
				}
				return false
			}) || time.Now().After(deadline) {
				t.Fatal("a hung executor blocked the session loop: the turn did not cancel within the client timeout plus one second")
			}
		})
	}
}

type countedReconcile struct {
	executor.Commander
	open atomic.Int32
}

func (c *countedReconcile) Reconcile(ctx context.Context, r executor.Reconcile) (executor.Reconciliation, error) {
	if len(r.Calls) != 0 {
		c.open.Add(1)
	}
	return c.Commander.Reconcile(ctx, r)
}

type unreachableExecutor struct {
	runs atomic.Int32
}

func (e *unreachableExecutor) Run(context.Context, executor.Run) error {
	e.runs.Add(1)
	return fmt.Errorf("run: %w", executor.ErrUnreachable)
}

func (*unreachableExecutor) Kill(context.Context, executor.Kill) error {
	return fmt.Errorf("kill: %w", executor.ErrUnreachable)
}

func (*unreachableExecutor) Reconcile(context.Context, executor.Reconcile) (executor.Reconciliation, error) {
	return executor.Reconciliation{}, fmt.Errorf("reconcile: %w", executor.ErrUnreachable)
}

func (*unreachableExecutor) ListTools(context.Context, executor.ListTools) ([]mcpclient.ServerTools, error) {
	return nil, executor.ErrUnreachable
}

func (*unreachableExecutor) Worktree(context.Context, executor.Worktree) (string, error) {
	return "", fmt.Errorf("worktree: %w", executor.ErrUnreachable)
}

func rotatingDirectory(t *testing.T, c executor.Commander) (*executor.Directory, *atomic.Bool, *atomic.Int32) {
	t.Helper()
	one, err := executor.Handler(c, "one")
	if err != nil {
		t.Fatal(err)
	}
	two, err := executor.Handler(c, "two")
	if err != nil {
		t.Fatal(err)
	}
	var rotated atomic.Bool
	var refused atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rotated.Load() {
			if r.Header.Get("Authorization") == "Bearer one" {
				refused.Add(1)
			}
			two.ServeHTTP(w, r)
			return
		}
		one.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	d := executor.NewDirectory(func(_ context.Context, id string) (sessionlog.Executor, error) {
		if id != "driver-test" {
			return sessionlog.Executor{}, sessionlog.ErrNoExecutor
		}
		token := "one"
		if rotated.Load() {
			token = "two"
		}
		return sessionlog.Executor{ID: id, URL: server.URL, Token: token}, nil
	}, server.Client())
	return d, &rotated, &refused
}

func TestAfterARefusedRunTheDriverReconcilesWithTheCurrentExecutor(t *testing.T) {
	for _, name := range []string{"unreachable", "token"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigOptions{})
			r.agent("coder", "You code.")
			current := &countedReconcile{Commander: r.exec}
			unreachable := &unreachableExecutor{}
			dir, rotated, refused := rotatingDirectory(t, current)
			r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
				if len(req.results()) != 0 {
					return say("after the missing tool"), nil
				}
				rotated.Store(true)
				return calls(toolCall{"call", "bash", `{"command":"echo never run"}`}), nil
			}
			r.start("driver", func(c *Config) {
				if name == "token" {
					c.Executor, c.CurrentExecutor = dir.Cached, dir.Current
				} else {
					c.Executor = func(context.Context, string) (executor.Commander, error) { return unreachable, nil }
					c.CurrentExecutor = func(context.Context, string) (executor.Commander, error) { return current, nil }
				}
			})
			sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
			r.send(sid, "start", "go")
			var result event.ToolResult
			testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the refused call to end", func() bool {
				for _, ev := range r.events(sid) {
					if ev.Kind == event.KindToolResult {
						result = decode[event.ToolResult](t, ev)
						return true
					}
				}
				return false
			})
			if result.Status != event.StatusMayHaveRun || current.open.Load() != 1 {
				t.Fatalf("result %s, current executor reconciled %d open calls; want may_have_run, one reconcile", result.Status, current.open.Load())
			}
			if got := decode[event.TurnEnded](t, r.await(sid, "the turn to end", turnEnded(1))).Code; got != event.CodeDone {
				t.Fatalf("turn ended %s; want done", got)
			}
			if n := unreachable.runs.Load() + refused.Load(); n != 1 || slices.Contains(kinds(r.events(sid)), event.KindToolStarted) {
				t.Fatalf("got %d refused runs, events %v; want one refusal and no tool start", n, kinds(r.events(sid)))
			}
		})
	}
}

type incarnationReads struct {
	sessionlog.Log
	count            atomic.Int32
	hideRegistration bool
}

func (l *incarnationReads) ExecutorIncarnations(ctx context.Context, ids []string) (map[string]uuid.UUID, error) {
	got, err := l.Log.ExecutorIncarnations(ctx, ids)
	if err == nil {
		l.count.Add(1)
	}
	if l.hideRegistration {
		return nil, err
	}
	return got, err
}

type observedRunReply struct {
	executor.Commander
	reply chan<- error
}

func (o observedRunReply) Run(ctx context.Context, run executor.Run) error {
	err := o.Commander.Run(ctx, run)
	select {
	case o.reply <- err:
	default:
	}
	return err
}

func startCallAcrossRenewals(t *testing.T, r *rig, hideRegistration bool, endpoints func(*Config)) (*Driver, uuid.UUID, event.Event, *incarnationReads) {
	t.Helper()
	r.agent("coder", "You code.")
	wait, _ := holdTool(t, r.ws.Dir)
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) > 0 {
			return say("after the tool"), nil
		}
		return calls(toolCall{"call", "bash", fmt.Sprintf(`{"command":"%s"}`, wait)}), nil
	}
	reads := &incarnationReads{Log: r.log, hideRegistration: hideRegistration}
	runReply := make(chan error, 1)
	d, _ := r.start("driver", func(c *Config) {
		c.Renew = 100 * time.Millisecond
		c.Log = reads
		endpoints(c)
		resolve := c.Executor
		c.Executor = func(ctx context.Context, id string) (executor.Commander, error) {
			ex, err := resolve(ctx, id)
			if err != nil {
				return nil, err
			}
			return observedRunReply{Commander: ex, reply: runReply}, nil
		}
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "start", "go")
	started := r.await(sid, "the tool to start", kind(event.KindToolStarted))
	if err := testwait.Receive(t, "the executor's Run reply", runReply); err != nil {
		t.Fatalf("the call must start before testing renewal recovery: %v", err)
	}
	call := decode[event.ToolStarted](t, started).CallID
	path := filepath.Join(r.execDir, sid.String(), call+".json")
	rec := testwait.Until(t, "the record to say running", func() (toolwrap.Record, bool) {
		var rec toolwrap.Record
		data, err := os.ReadFile(path)
		return rec, err == nil && json.Unmarshal(data, &rec) == nil && rec.State == toolwrap.StateRunning
	})
	t.Cleanup(func() {
		if !toolwrap.GroupGone(rec.PGID) {
			_ = syscall.Kill(rec.Supervisor, syscall.SIGKILL)
			_ = syscall.Kill(-rec.PGID, syscall.SIGKILL)
		}
	})
	return d, sid, started, reads
}

func registerForRenewalTest(t *testing.T, r *rig, reg sessionlog.Executor) {
	t.Helper()
	if _, err := r.log.RegisterExecutor(testwait.Context(t), reg); err != nil {
		t.Fatal(err)
	}
}

func restartWithoutRecord(t *testing.T, r *rig, sid uuid.UUID, started event.Event) {
	t.Helper()
	if err := r.exec.Close(); err != nil {
		t.Fatal(err)
	}
	start := decode[event.ToolStarted](t, started)
	path := filepath.Join(r.execDir, sid.String(), start.CallID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec toolwrap.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(rec.Supervisor, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r.openExecutor()
}

func waitForMayHaveRun(t *testing.T, r *rig, sid uuid.UUID, started event.Event) {
	t.Helper()
	call := decode[event.ToolStarted](t, started).CallID
	testwait.WithinPolling(t, 2*time.Second, 20*time.Millisecond, "the call to end on the same lease", func() bool {
		for _, ev := range r.events(sid) {
			if ev.Kind != event.KindToolResult {
				continue
			}
			got := decode[event.ToolResult](t, ev)
			if got.CallID != call || got.Status != event.StatusMayHaveRun || ev.Author != event.AuthorDriver || ev.Epoch != started.Epoch {
				t.Fatalf("result %+v by %s at epoch %d; want may_have_run for %s by the driver at epoch %d", got, ev.Author, ev.Epoch, call, started.Epoch)
			}
			return true
		}
		return false
	})
}

func TestARenewalReconcilesCallsOfARestartedExecutor(t *testing.T) {
	r := newRig(t, rigOptions{})
	current := &countedReconcile{Commander: r.exec}
	var replacement atomic.Pointer[countedReconcile]
	_, sid, started, reads := startCallAcrossRenewals(t, r, false, func(c *Config) {
		c.CurrentExecutor = func(context.Context, string) (executor.Commander, error) {
			if next := replacement.Load(); next != nil {
				return next, nil
			}
			return current, nil
		}
	})
	testwait.WithinPolling(t, 2*time.Second, 20*time.Millisecond, "three registry reads including resume", func() bool {
		return reads.count.Load() >= 3
	})
	if n := current.open.Load(); n != 0 {
		t.Fatalf("Reconcile called %d times for the running call before the incarnation changed", n)
	}
	restartWithoutRecord(t, r, sid, started)
	next := &countedReconcile{Commander: r.exec}
	replacement.Store(next)
	r.registerExecutor("http://127.0.0.1:1", "token")
	waitForMayHaveRun(t, r, sid, started)
	if n := next.open.Load(); n != 1 {
		t.Fatalf("Reconcile called %d times after the incarnation changed; want once", n)
	}
}

func TestARestartAtTheSameAddressIsReconciledOnce(t *testing.T) {
	r := newRig(t, rigOptions{deferRegistration: true})
	current := &countedReconcile{Commander: r.exec}
	const token = "token"
	handler, err := executor.Handler(current, token)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	reg := sessionlog.Executor{ID: r.ws.ExecutorID, URL: server.URL, Token: token}
	r.registerExecutor(reg.URL, reg.Token)
	dir := executor.NewDirectory(r.log.ResolveExecutor, server.Client())
	_, sid, _, reads := startCallAcrossRenewals(t, r, false, func(c *Config) {
		c.Executor, c.CurrentExecutor = dir.Cached, dir.Current
	})
	registerForRenewalTest(t, r, reg)
	testwait.WithinPolling(t, 2*time.Second, 20*time.Millisecond, "the first Reconcile at the unchanged address", func() bool {
		return current.open.Load() > 0
	})
	first := reads.count.Load()
	if testwait.Holds(2*time.Second, 20*time.Millisecond, func() bool { return current.open.Load() > 1 }) {
		t.Fatalf("reconciled the same live call %d times for one change", current.open.Load())
	}
	if reads.count.Load() <= first || slices.Contains(kinds(r.events(sid)), event.KindToolResult) {
		t.Fatal("want further registry reads while the tool still runs")
	}
}

func TestARenewalSettlesCallsOfARemovedExecutor(t *testing.T) {
	r := newRig(t, rigOptions{})
	var absent atomic.Int32
	_, sid, started, _ := startCallAcrossRenewals(t, r, false, func(c *Config) {
		c.CurrentExecutor = func(ctx context.Context, id string) (executor.Commander, error) {
			_, err := r.log.ResolveExecutor(ctx, id)
			if errors.Is(err, sessionlog.ErrNoExecutor) {
				absent.Add(1)
			}
			return r.exec, err
		}
	})
	if err := r.log.RemoveExecutor(testwait.Context(t), r.ws.ExecutorID); err != nil {
		t.Fatal(err)
	}
	waitForMayHaveRun(t, r, sid, started)
	if absent.Load() != 1 {
		t.Fatalf("looked up the absent executor %d times; want once", absent.Load())
	}
}

type failOpenReconcile struct {
	executor.Commander
	reads     *incarnationReads
	attempts  atomic.Int32
	renewedAt [3]atomic.Int32
}

func (c *failOpenReconcile) Reconcile(ctx context.Context, req executor.Reconcile) (executor.Reconciliation, error) {
	if len(req.Calls) > 0 {
		n := c.attempts.Add(1)
		if n <= int32(len(c.renewedAt)) {
			c.renewedAt[n-1].Store(c.reads.count.Load())
		}
		if n <= 2 {
			return executor.Reconciliation{}, executor.ErrUnreachable
		}
	}
	return c.Commander.Reconcile(ctx, req)
}

func TestAFailedReconcileIsTriedAgainAtTheNextRenewal(t *testing.T) {
	r := newRig(t, rigOptions{})
	var replacement atomic.Pointer[failOpenReconcile]
	original := r.exec
	_, sid, started, reads := startCallAcrossRenewals(t, r, false, func(c *Config) {
		c.CurrentExecutor = func(context.Context, string) (executor.Commander, error) {
			if next := replacement.Load(); next != nil {
				return next, nil
			}
			return original, nil
		}
	})
	restartWithoutRecord(t, r, sid, started)
	next := &failOpenReconcile{Commander: r.exec, reads: reads}
	replacement.Store(next)
	r.registerExecutor("http://127.0.0.1:1", "token")
	waitForMayHaveRun(t, r, sid, started)
	if n := next.attempts.Load(); n != 3 {
		t.Fatalf("attempted to reconcile the open call %d times: want two failures and a third attempt that settled the call", n)
	}
	first, second, third := next.renewedAt[0].Load(), next.renewedAt[1].Load(), next.renewedAt[2].Load()
	if first == 0 || second != first+1 || third != second+1 {
		t.Fatalf("attempts followed registry reads %d, %d, %d; want three consecutive renewal reads", first, second, third)
	}
}

func TestAnUnregisteredExecutorIsNotReconciledOnEveryRenewal(t *testing.T) {
	r := newRig(t, rigOptions{})
	current := &countedReconcile{Commander: r.exec}
	_, sid, _, reads := startCallAcrossRenewals(t, r, true, func(c *Config) {
		c.CurrentExecutor = func(context.Context, string) (executor.Commander, error) { return current, nil }
	})
	testwait.WithinPolling(t, 2*time.Second, 20*time.Millisecond, "three registry reads including resume", func() bool {
		return reads.count.Load() >= 3
	})
	if n := current.open.Load(); n != 0 {
		t.Fatalf("renewals reconciled the running call %d times for the unregistered executor; want zero", n)
	}
	if slices.Contains(kinds(r.events(sid)), event.KindToolResult) {
		t.Fatal("the call ended before the renewal check")
	}
}

type refusedSettlement struct {
	sessionlog.Log
	fired atomic.Bool
}

func (l *refusedSettlement) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	for _, ev := range evs {
		if ev.Kind == event.KindToolResult && l.fired.CompareAndSwap(false, true) {
			return nil, errors.New("injected failure to write the missing call's result")
		}
	}
	return l.Log.Write(ctx, sid, epoch, evs...)
}

func TestARenewalSettlementErrorStopsTheSession(t *testing.T) {
	r := newRig(t, rigOptions{})
	fault := &refusedSettlement{}
	d, sid, started, _ := startCallAcrossRenewals(t, r, false, func(c *Config) {
		fault.Log, c.Log = c.Log, fault
		c.CurrentExecutor = func(ctx context.Context, id string) (executor.Commander, error) {
			_, err := r.log.ResolveExecutor(ctx, id)
			return r.exec, err
		}
	})
	if err := r.log.RemoveExecutor(testwait.Context(t), r.ws.ExecutorID); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 2*time.Second, 20*time.Millisecond, "the session to stop after the failed settlement", func() bool {
		return fault.fired.Load() && d.Held() == 0
	})
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindToolResult && ev.Epoch == started.Epoch {
			t.Fatalf("the failed settlement was retried under the same lease (seq %d, epoch %d)", ev.Seq, ev.Epoch)
		}
	}
}

type refusingReconcile struct {
	executor.Commander
	reached chan<- executor.Reconcile
	release <-chan struct{}
}

func (e refusingReconcile) Reconcile(ctx context.Context, req executor.Reconcile) (executor.Reconciliation, error) {
	select {
	case e.reached <- req:
	case <-ctx.Done():
		return executor.Reconciliation{}, ctx.Err()
	}
	select {
	case <-e.release:
	case <-ctx.Done():
		return executor.Reconciliation{}, ctx.Err()
	}
	return executor.Reconciliation{}, errors.New("executor rejected reconciliation")
}

func TestARejectedAcquireReconcileCannotBlockTheTurn(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("done"), nil }
	clk := clocktest.New(time.Now())
	reached, release := make(chan executor.Reconcile, 1), make(chan struct{})
	d, _ := r.start("driver", func(c *Config) {
		c.Clock = clk
		c.CurrentExecutor = func(context.Context, string) (executor.Commander, error) {
			return refusingReconcile{Commander: r.exec, reached: reached, release: release}, nil
		}
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Workspace: r.ws})
	r.send(sid, "start", "go")
	deadline := time.Now().Add(2 * time.Second)
	req := testwait.ReceiveWithin(t, time.Until(deadline), "acquire reconciliation", "the refusal fixture was not reached", reached)
	if req.Session != sid || req.Epoch == 0 || len(req.Calls) != 0 {
		t.Fatalf("acquire reconciliation was %+v, want session %s with a live epoch and no open calls", req, sid)
	}
	var held *lease
	d.renewer.mu.Lock()
	for l := range d.renewer.held {
		if l.sid == sid && l.epoch == req.Epoch {
			held = l
			break
		}
	}
	d.renewer.mu.Unlock()
	if held == nil {
		t.Fatal("acquire reconciliation named a lease the driver does not hold")
	}
	// Cross the original Stop while reconciliation is blocked, but only after a renewal lands.
	// CPU and database scheduling must not spend the synthetic driver deadline.
	for _, step := range []time.Duration{d.cfg.Renew, d.cfg.Stop - d.cfg.Renew} {
		next := clk.Now().Add(d.cfg.Renew)
		testwait.WithinPolling(t, time.Until(deadline), testwait.Poll, "the next renewal timer to arm", func() bool {
			return slices.ContainsFunc(clk.Armed(), next.Equal)
		})
		at := clk.Now().Add(step)
		clk.Advance(step)
		// Observe the committed renewal without taking the session loop's notification.
		testwait.WithinPolling(t, time.Until(deadline), testwait.Poll, "a renewal to land while acquire reconciliation is blocked", func() bool {
			d.renewer.mu.Lock()
			defer d.renewer.mu.Unlock()
			_, active := d.renewer.held[held]
			return active && held.last.Equal(at)
		})
	}
	close(release)
	testwait.WithinPolling(t, time.Until(deadline), 20*time.Millisecond, "the turn to finish despite the refusal", func() bool {
		for _, ev := range r.events(sid) {
			if turnEnded(1)(ev) {
				code := decode[event.TurnEnded](t, ev).Code
				if code != event.CodeDone || ev.Epoch != req.Epoch {
					t.Fatalf("turn ended %s at epoch %d; want done after the refusal under epoch %d", code, ev.Epoch, req.Epoch)
				}
				return true
			}
		}
		return false
	})
}

type failedKill struct {
	executor.Commander
	calls atomic.Int32
}

func (e *failedKill) Kill(context.Context, executor.Kill) error {
	e.calls.Add(1)
	return errors.New("the executor could not signal the process group")
}

func TestAnUnconfirmedKillIsRetriedAndEndsTheTurn(t *testing.T) {
	for _, closeSession := range []bool{false, true} {
		t.Run(fmt.Sprintf("close=%v", closeSession), func(t *testing.T) {
			r := newRig(t, rigOptions{})
			broken := &failedKill{Commander: r.exec}
			_, sid, started, _ := startCallAcrossRenewals(t, r, true, func(c *Config) {
				c.Executor = func(context.Context, string) (executor.Commander, error) { return broken, nil }
			})
			ev := mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel"})
			if closeSession {
				ev = mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "close"})
			}
			if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, ev, sessionlog.AppendOpts{}); err != nil {
				t.Fatal(err)
			}
			waitForMayHaveRun(t, r, sid, started)
			if got := broken.calls.Load(); got != 2 {
				t.Fatalf("Kill attempted %d times, want two", got)
			}
			r.await(sid, "the cancelled turn to end", turnEnded(1))
			if closeSession {
				r.await(sid, "the closed session to end", kind(event.KindSessionEnded))
			}
		})
	}
}

func TestAnExpiredExecutorSettlesItsStartedCalls(t *testing.T) {
	r := newRig(t, rigOptions{})
	_, sid, started, _ := startCallAcrossRenewals(t, r, false, func(c *Config) {
		c.CurrentExecutor = func(ctx context.Context, id string) (executor.Commander, error) {
			_, err := r.log.ResolveExecutor(ctx, id)
			return r.exec, err
		}
	})
	ctx := testwait.Context(t)
	conn, err := pgxpool.New(ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(ctx, `update executors set expires_at = '-infinity' where id = $1`, r.ws.ExecutorID); err != nil {
		t.Fatal(err)
	}
	waitForMayHaveRun(t, r, sid, started)
	r.await(sid, "the turn to end after the expired call", turnEnded(1))
}

func TestACancelAfterATokenChangeKillsTheTool(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	dir, rotated, refused := rotatingDirectory(t, r.exec)
	wait, _ := holdTool(t, r.ws.Dir)
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) {
		return calls(toolCall{"call", "bash", fmt.Sprintf(`{"command":"%s"}`, wait)}), nil
	}
	r.start("driver", func(c *Config) { c.Executor, c.CurrentExecutor = dir.Cached, dir.Current })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "start", "go")
	start := r.await(sid, "the tool to start", kind(event.KindToolStarted))
	pgid := decode[event.ToolStarted](t, start).PGID
	if pgid <= 0 {
		t.Fatalf("tool_started named invalid process group %d", pgid)
	}
	t.Cleanup(func() {
		if !toolwrap.GroupGone(pgid) {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
	})
	rotated.Store(true)
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway,
		event.CancelRequested{DeliveryID: "cancel"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, fmt.Sprintf("cancelled tool process group %d to exit", pgid), func() bool {
		return toolwrap.GroupGone(pgid)
	})
	end := r.await(sid, "the turn to end", turnEnded(1))
	if got := decode[event.TurnEnded](t, end).Code; got != event.CodeCancelled || end.Epoch != start.Epoch || refused.Load() != 1 {
		t.Fatalf("turn ended %s at epoch %d (started %d), %d refused commands; want cancelled at original epoch, one refusal", got, end.Epoch, start.Epoch, refused.Load())
	}
}

// A driver that let a session go serves no notice of a commit its loop had fed: not one that comes
// while the loop leaves, nor one that comes after it left, as a loop reads its own writes back
// before their notices arrive. The test hands the driver each notice itself, once and in commit
// order, as Postgres sends them. Control: a driver that serves every notice of a session it no
// longer holds acquires the second session again for its own commits.
func TestNoReacquireAfterTheDriverLetsASessionGo(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("done"), nil }
	releasing, released := make(chan struct{}), make(chan struct{})
	allowRelease := sync.OnceFunc(func() { close(released) })
	defer allowRelease()
	wakes := make(chan sessionlog.Notice)
	l := &wakeTestLog{Log: r.log, wakes: wakes, beforeRelease: func(ctx context.Context) {
		select {
		case <-releasing:
		default:
			close(releasing)
		}
		select {
		case <-released:
		case <-ctx.Done():
		}
	}}
	d, _ := r.start("driver", func(c *Config) { c.Log = l })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	input := r.send(sid, "start", "go")
	wakes <- sessionlog.Notice{Session: sid, Seq: input}
	r.await(sid, "the turn to end", turnEnded(1))
	testwait.Receive(t, "the driver to start releasing the lease", releasing)
	for seq := input + 1; seq <= r.head(sid).HeadSeq; seq++ {
		wakes <- sessionlog.Notice{Session: sid, Seq: seq, Owner: d.cfg.Owner}
	}
	allowRelease()
	testwait.Eventually(t, "the driver to let the session go", func() bool { return d.Held() == 0 })
	other := r.session(sessionlog.SessionSpec{Agent: "coder"})
	input = r.send(other, "start", "go")
	wakes <- sessionlog.Notice{Session: other, Seq: input}
	r.await(other, "the second session's turn to end", turnEnded(1))
	testwait.Eventually(t, "the driver to let both sessions go", func() bool { return d.Held() == 0 })
	for seq := input + 1; seq <= r.head(other).HeadSeq; seq++ {
		wakes <- sessionlog.Notice{Session: other, Seq: seq, Owner: d.cfg.Owner}
	}
	wakes <- sessionlog.Notice{Session: uuid.New(), Seq: 1, Owner: "another driver"}
	d.Wait()
	if n := l.acquires.Load(); n != 2 {
		l.mu.Lock()
		defer l.mu.Unlock()
		t.Fatalf("the driver acquired %d times for two sessions (first %s, second %s); want one each: %q", n, sid, other, l.acquired)
	}
}

// A driver takes a woken session, runs its turn's bash call through the executor and ends the
// turn, all under one lease, whose renewals outlast a tool that runs longer than the lease; with
// nothing left to do, it then releases the lease and forgets the session. Release is the one write
// that clears the lease's owner (an expired lease keeps it), so an empty owner proves it. The test
// Controls: a driver that does not renew loses the lease while the tool runs, and the turn ends
// under a second epoch; one that does not release leaves the owner set, and the test fails.
func TestATurnRunsAToolAndTheDriverLetsTheSessionGo(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if res := req.results(); len(res) > 0 {
			return say("the tool said " + res[0].text), nil
		}
		return calls(toolCall{"call_1", "bash", `{"command":"sleep 1.5; printf hello"}`}), nil
	}
	d, _ := r.start("driver-a", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "say hello")
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeDone || b.Model != "m1" {
		t.Fatalf("turn 1 ended %+v, want done by m1", b)
	}
	evs := r.events(sid)
	want := []event.Kind{event.KindInput, event.KindCheckpoint, event.KindTurnStarted, event.KindModelReply, event.KindToolPlanned,
		event.KindToolStarted, event.KindToolResult, event.KindModelReply, event.KindTurnEnded}
	if got := kinds(evs); !slices.Equal(got, want) {
		t.Fatalf("the log holds %v, want %v", got, want)
	}
	for _, ev := range evs {
		if ev.Author != event.AuthorGateway && ev.Epoch != end.Epoch {
			t.Errorf("seq %d (%s by %s) has epoch %d, want the one lease's %d", ev.Seq, ev.Kind, ev.Author, ev.Epoch, end.Epoch)
		}
	}
	if res := decode[event.ToolResult](t, evs[6]); res.Status != event.StatusOK || res.Result.Content[0].Text != "hello" {
		t.Fatalf("the result is %+v, want ok with hello", res)
	}
	seen := r.model.seen()
	if len(seen) != 2 || len(seen[1].results()) != 1 || seen[1].results()[0].text != "hello" {
		t.Fatalf("the model was asked %d times, the second with results %+v; want 2, the second with hello", len(seen), seen[len(seen)-1].results())
	}
	testwait.Eventually(t, "the driver to release the session and forget it", func() bool {
		return d.Held() == 0 && r.head(sid).LeaseOwner == ""
	})
}

func TestADriverDecodesOnlyNewEventsBetweenModelCalls(t *testing.T) {
	const toolSteps = 10
	counts := make(chan int64, toolSteps+1)
	r := newRig(t, rigOptions{lease: 10 * time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		select {
		case counts <- reqctx.DecodeCount():
		default:
			return agentloop.CallResult{}, errors.New("too many model calls")
		}
		n := len(req.results())
		if n >= toolSteps {
			return say("done"), nil
		}
		return calls(toolCall{fmt.Sprintf("note_%d", n), "notes", `{"text":"continue"}`}), nil
	}
	_, stop := r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"notes"}})
	r.send(sid, "decode-turn", "make ten notes")
	end := decode[event.TurnEnded](t, r.await(sid, "the turn to end", turnEnded(1)))
	stop()
	if end.Code != event.CodeDone || len(counts) != toolSteps+1 {
		t.Fatalf("turn ended %s after %d model calls; want %s after %d", end.Code, len(counts), event.CodeDone, toolSteps+1)
	}
	last := <-counts
	for step := 1; step <= toolSteps; step++ {
		next := <-counts
		if got := next - last; got != 2 {
			t.Errorf("step %d decoded %d bodies between model calls; want one reply and one result", step, got)
		}
		last = next
	}
}

func holdTool(t *testing.T, dir string) (string, func()) {
	t.Helper()
	const gate = ".test-release"
	release := sync.OnceValue(func() error {
		return os.WriteFile(filepath.Join(dir, gate), nil, 0o600)
	})
	t.Cleanup(func() { _ = release() })
	return "until [ -f " + gate + " ]; do sleep 0.05; done", func() {
		t.Helper()
		if err := release(); err != nil {
			t.Fatalf("release the held tool: %v", err)
		}
	}
}

func (r *rig) expireLease(sid uuid.UUID, epoch int64) {
	r.t.Helper()
	ctx := testwait.Context(r.t)
	pool, err := pgxpool.New(ctx, r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	defer pool.Close()
	tag, err := pool.Exec(ctx, `update sessions set lease_expires_at = clock_timestamp()
		where id = $1 and lease_epoch = $2 and lease_expires_at > clock_timestamp()`, sid, epoch)
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("expire the live lease %s/%d: updated %d rows, %v", sid, epoch, tag.RowsAffected(), err)
	}
}

// Hold the first driver at tool_started, expire its lease, and let the next driver recover the
// still-live call. Once the tool finishes, let the old driver try to continue before the new
// driver writes its reply: the old write must be fenced and the tool must not run again.
func TestAPausedDriverWritesNothingAndTheNextDriverAttachesItsTool(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Hour})
	r.agent("coder", "You code.")
	wait, finishTool := holdTool(t, r.ws.Dir)
	runs := filepath.Join(r.ws.Dir, "runs")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if res := req.results(); len(res) > 0 {
			return say("the tool said " + res[0].text), nil
		}
		return calls(toolCall{"call_1", "bash", fmt.Sprintf(`{"command":"echo run >> runs; %s; printf finished"}`, wait)}), nil
	}
	held, resume := make(chan struct{}), make(chan struct{})
	resumeOld := sync.OnceFunc(func() { close(resume) })
	defer resumeOld()
	fenced := make(chan struct{})
	markFenced := sync.OnceFunc(func() { close(fenced) })
	pause := sync.OnceFunc(func() { close(held); <-resume })
	_, stopOld := r.start("paused", func(c *Config) {
		pausedClock(c)
		c.Stepped = func(_ uuid.UUID, _ core.State, e core.Event) {
			switch e.(type) {
			case core.ToolStarted:
				pause()
			case core.LeaseLost:
				markFenced()
			}
		}
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "run it")
	started := r.await(sid, "the tool to start", kind(event.KindToolStarted))
	call := decode[event.ToolStarted](t, started).CallID
	testwait.Receive(t, "the first driver to pause at tool_started", held)
	testwait.Eventually(t, "the held tool to write its run marker", func() bool {
		data, err := os.ReadFile(runs)
		return err == nil && string(data) == "run\n"
	})
	r.expireLease(sid, started.Epoch)

	recovered := make(chan core.Recovered, 1)
	continueNext := make(chan struct{})
	resumeNext := sync.OnceFunc(func() { close(continueNext) })
	defer resumeNext()
	observed := &observedRuns{Commander: r.exec}
	r.start("next", func(c *Config) {
		c.Executor = func(context.Context, string) (executor.Commander, error) { return observed, nil }
		c.Stepped = func(_ uuid.UUID, _ core.State, e core.Event) {
			switch e := e.(type) {
			case core.Recovered:
				select {
				case recovered <- e:
				default:
				}
			case core.ToolResult:
				<-continueNext
			}
		}
	})
	takeover := testwait.Receive(t, "the next driver to reconcile the live call", recovered)
	if !slices.Equal(takeover.Live, []core.CallID{core.CallID(call)}) || len(takeover.Exited)+len(takeover.Missing) != 0 {
		t.Fatalf("the next driver recovered %+v, want only %s as live", takeover, call)
	}
	head := r.head(sid)
	if head.LeaseOwner != "next" || head.Epoch != started.Epoch+1 {
		t.Fatalf("lease owner and epoch = %q/%d, want next/%d", head.LeaseOwner, head.Epoch, started.Epoch+1)
	}
	finishTool()
	r.await(sid, "the live tool's result to commit", kind(event.KindToolResult))
	resumeOld()
	testwait.Receive(t, "the old driver to observe its lost lease", fenced)
	stopOld()
	resumeNext()
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	if n := observed.runs.Load(); n != 0 {
		t.Errorf("the next driver sent %d Run commands, want none", n)
	}
	evs := r.events(sid)
	var results []event.ToolResult
	for _, ev := range evs {
		switch {
		case ev.Kind == event.KindToolStarted && ev.Seq != started.Seq:
			t.Errorf("a second tool_started at seq %d", ev.Seq)
		case ev.Kind == event.KindToolResult:
			results = append(results, decode[event.ToolResult](t, ev))
			if ev.Author != event.AuthorExecutor {
				t.Errorf("the result was written by %s, want the executor", ev.Author)
			}
		}
		if ev.Author == event.AuthorDriver && ev.Epoch == started.Epoch && ev.Seq > started.Seq {
			t.Errorf("the paused driver wrote seq %d (%s) after tool_started at seq %d", ev.Seq, ev.Kind, started.Seq)
		}
	}
	if len(results) != 1 || results[0].CallID != call || results[0].Status != event.StatusOK ||
		len(results[0].Result.Content) != 1 || results[0].Result.Content[0].Text != "finished" {
		t.Fatalf("the results are %+v, want one ok result with %s's output", results, call)
	}
	if code := decode[event.TurnEnded](t, end).Code; end.Epoch != head.Epoch || code != event.CodeDone {
		t.Fatalf("turn 1 ended %s at epoch %d, want done at the next driver's epoch %d", code, end.Epoch, head.Epoch)
	}
	data, err := os.ReadFile(runs)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "run\n"); n != 1 {
		t.Fatalf("the tool ran %d times, want once", n)
	}
}

// A cost limit reached by the compaction run for a model call stops that call: the driver sees
// LimitReached while its cancel_applied is still unwritten, and makes no model call in that gap,
// so the turn ends cost_limit with no model_reply at all. Control: a driver that does not read
// the core's state again after compacting calls the model and writes a model_reply after the
// limit, before cancel_applied.
func TestNoModelCallStartsBetweenTheCostLimitAndItsCancel(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft]\n---\nYou code.\n")
	var asked atomic.Int32
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		asked.Add(1)
		if req.system == "You code." {
			return say("the model should not have been called"), nil
		}
		res := say("SUMMARY")
		res.Step.Usage = agentloop.Usage{Input: 10, Output: 10, CostUSD: 2, Metered: true}
		return res, nil
	}
	_, stop := r.start("first", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "d1", "first")
	r.await(sid, "turn 1 to end", turnEnded(1))
	stop()
	asked.Store(0)
	r.start("second", func(c *Config) { c.CompactAt = 1; c.CostLimit = 1.5 })
	r.send(sid, "d2", "second")
	end := r.await(sid, "turn 2 to end", turnEnded(2))
	r.awaitRelease(sid)
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeCostLimit {
		t.Fatalf("turn 2 ended %s with usage $%.2f, want cost_limit; log %v", b.Code, b.Usage.CostUSD, kinds(r.events(sid)))
	}
	var applied int64
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindCancelApplied:
			applied = ev.Seq
			if b := decode[event.CancelApplied](t, ev); b.Code != event.CodeCostLimit {
				t.Errorf("seq %d: cancel_applied code %s, want cost_limit", ev.Seq, b.Code)
			}
		case event.KindModelReply:
			if b := decode[event.ModelReply](t, ev); b.Turn == 2 {
				t.Errorf("seq %d: turn 2 holds a model_reply (step %d), though the limit was reached before its call", ev.Seq, b.Step)
			}
		}
	}
	if applied == 0 || applied > end.Seq || asked.Load() != 1 {
		t.Fatalf("cancel_applied at seq %d, turn 2 ended at %d, the model was asked %d times; want a cancel_applied before the end and the summary call alone",
			applied, end.Seq, asked.Load())
	}
}

type notStarting struct{ log *sessionlog.PG }

const notStartedNote = "the tool did not run: its executor ended before it released the tool"

func (n notStarting) Run(ctx context.Context, run executor.Run) error {
	ev, err := event.New(event.KindToolResult, event.AuthorExecutor, event.ToolResult{
		CallID: run.Call, Status: event.StatusNotStarted, Result: event.TextResult(notStartedNote, true)})
	if err != nil {
		return err
	}
	_, err = n.log.AppendResult(ctx, run.Session, ev)
	return err
}

func (notStarting) Kill(context.Context, executor.Kill) error { return nil }

func (notStarting) Reconcile(context.Context, executor.Reconcile) (executor.Reconciliation, error) {
	return executor.Reconciliation{}, nil
}

func (notStarting) ListTools(context.Context, executor.ListTools) ([]mcpclient.ServerTools, error) {
	return nil, errors.New("notStarting has no MCP servers")
}

func (notStarting) Worktree(context.Context, executor.Worktree) (string, error) {
	return "", errors.New("this fixture has no workspace provider")
}

// A call its executor killed while it was starting ends not_started: the core closes the call, the
// model reads that the tool did not run, and the turn ends. Control: a driver that cannot read a
// not_started result stops the session, and the turn never ends.
func TestANotStartedCallEndsItsTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if res := req.results(); len(res) > 0 {
			return say("the tool said " + res[0].text), nil
		}
		return calls(toolCall{"call_1", "bash", `{"command":"printf never"}`}), nil
	}
	r.start("driver", func(c *Config) {
		c.Executor = func(context.Context, string) (executor.Commander, error) { return notStarting{r.log}, nil }
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "run it")
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeDone {
		t.Fatalf("turn 1 ended %s, want done", b.Code)
	}
	var results []event.ToolResult
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindToolStarted:
			t.Errorf("seq %d: a tool_started for a call that never ran", ev.Seq)
		case event.KindToolResult:
			results = append(results, decode[event.ToolResult](t, ev))
		}
	}
	if len(results) != 1 || results[0].Status != event.StatusNotStarted {
		t.Fatalf("the results are %+v, want one not_started", results)
	}
	seen := r.model.seen()
	last := seen[len(seen)-1].results()
	if len(last) != 1 || !last[0].isError || last[0].text != notStartedNote {
		t.Fatalf("the model read the call's result as %+v, want the note that the tool did not run", last)
	}
}

// A Reconcile that races the call's result (the executor deletes the record once the result is in
// the log) answers missing for a call that finished. The driver's may_have_run write then answers
// the real result's seq, and the driver feeds that result: the log holds one ok result, and the
// next request carries the tool's real output. The test fails unless Reconcile really answered
// missing. Control: a driver that feeds its own may_have_run shows the model the may-have-run
// text, and the test fails.
func TestAReconcileRacingTheResultFeedsTheRealResult(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Hour})
	r.agent("coder", "You code.")
	wait, finishTool := holdTool(t, r.ws.Dir)
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if res := req.results(); len(res) > 0 {
			return say("the tool said " + res[0].text), nil
		}
		return calls(toolCall{"call_1", "bash", fmt.Sprintf(`{"command":"%s; printf finished"}`, wait)}), nil
	}
	_, stopA := r.start("a", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "run it")
	started := r.await(sid, "the tool to start", kind(event.KindToolStarted))
	call := decode[event.ToolStarted](t, started).CallID
	stopA()
	held, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var once sync.Once
	var mu sync.Mutex
	var missing []core.CallID
	r.start("b", func(c *Config) {
		c.Stepped = func(_ uuid.UUID, _ core.State, e core.Event) {
			switch e := e.(type) {
			case core.ToolStarted:
				once.Do(func() { close(held); <-release })
			case core.Recovered:
				mu.Lock()
				missing = append(missing, e.Missing...)
				mu.Unlock()
			}
		}
	})
	testwait.Receive(t, "b to feed tool_started on resume", held)
	finishTool()
	r.await(sid, "the tool's result", kind(event.KindToolResult))
	record := filepath.Join(r.execDir, sid.String(), call+".json")
	testwait.Eventually(t, "the executor to delete the record", func() bool {
		_, err := os.Stat(record)
		return os.IsNotExist(err)
	})
	unblock()
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	mu.Lock()
	raced := slices.Contains(missing, core.CallID(call))
	mu.Unlock()
	if !raced {
		t.Fatalf("Reconcile did not answer missing for %s (missing %v): the race was not exercised", call, missing)
	}
	var results []event.ToolResult
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindToolResult {
			b := decode[event.ToolResult](t, ev)
			if ev.Author != event.AuthorExecutor || b.Status != event.StatusOK {
				t.Errorf("seq %d: result %s by %s, want ok by the executor", ev.Seq, b.Status, ev.Author)
			}
			results = append(results, b)
		}
	}
	if b := decode[event.TurnEnded](t, end); len(results) != 1 || b.Code != event.CodeDone {
		t.Fatalf("the log holds %d results and turn 1 ended %s, want one ok result and done", len(results), b.Code)
	}
	seen := r.model.seen()
	last := seen[len(seen)-1].results()
	if len(last) != 1 || last[0].text != "finished" || last[0].isError {
		t.Fatalf("the model read the call's result as %+v, want the tool's real output", last)
	}
}

// A call whose executor record is gone after a crash, with its toolwrap and its process, is shown
// to the model as one that may have run. The new driver must not even send Run: the log's
// duplicate-start fence would hide an attempted retry from the count of tool_started events.
// Control: a driver that sends Run for a missing call fails the observed command count.
func TestALostRecordShowsTheCallAsMayHaveRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Hour})
	r.agent("coder", "You code.")
	wait, _ := holdTool(t, r.ws.Dir)
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if res := req.results(); len(res) > 0 {
			return say("noted that it may have run"), nil
		}
		return calls(toolCall{"call_1", "bash", fmt.Sprintf(`{"command":"%s"}`, wait)}), nil
	}
	r.start("paused", pausedClock)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "run it")
	started := r.await(sid, "the tool to start", kind(event.KindToolStarted))
	call := decode[event.ToolStarted](t, started).CallID
	path := filepath.Join(r.execDir, sid.String(), call+".json")
	rec := testwait.Until(t, "the record to say running", func() (toolwrap.Record, bool) {
		var rec toolwrap.Record
		data, err := os.ReadFile(path)
		return rec, err == nil && json.Unmarshal(data, &rec) == nil && rec.State == toolwrap.StateRunning
	})
	if err := r.exec.Close(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(rec.Supervisor, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the toolwrap supervisor to exit", func() bool {
		start, alive := toolwrap.StartTime(rec.Supervisor)
		return !alive || start != rec.SupervisorStart
	})
	if err := syscall.Kill(-rec.PGID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r.openExecutor()
	r.registerExecutor("http://127.0.0.1:1", "token")
	r.expireLease(sid, started.Epoch)
	observed := &observedRuns{Commander: r.exec}
	r.start("next", func(c *Config) {
		resolve := c.Executor
		c.Executor = func(ctx context.Context, id string) (executor.Commander, error) {
			ex, err := resolve(ctx, id)
			if err != nil || ex != observed.Commander {
				return ex, err
			}
			return observed, nil
		}
	})
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	if n := observed.runs.Load(); n != 0 {
		t.Errorf("the next driver sent %d Run commands after finding the record missing", n)
	}
	var result event.Event
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindToolResult:
			result = ev
		case event.KindToolStarted:
			if ev.Seq != started.Seq {
				t.Errorf("the call started again at seq %d", ev.Seq)
			}
		}
	}
	b := decode[event.ToolResult](t, result)
	if b.Status != event.StatusMayHaveRun || result.Author != event.AuthorDriver || result.Epoch != end.Epoch || end.Epoch <= started.Epoch {
		t.Fatalf("the result is %+v by %s at epoch %d (turn ended at %d, started at %d), want may_have_run by the next driver",
			b, result.Author, result.Epoch, end.Epoch, started.Epoch)
	}
	seen := r.model.seen()
	last := seen[len(seen)-1].results()
	if len(last) != 1 || !last[0].isError || last[0].text != mayHaveRunText {
		t.Fatalf("the model read the call's result as %+v, want the may-have-run text as an error", last)
	}
}

type observedRuns struct {
	executor.Commander
	runs atomic.Int32
}

func (o *observedRuns) Run(ctx context.Context, run executor.Run) error {
	o.runs.Add(1)
	return o.Commander.Run(ctx, run)
}

// A turn whose first model fails falls back to the next and ends done; a turn whose every model
// fails ends provider_error. A driver that resumes the session afterwards replays both as ended:
// the next input starts turn 3, and nobody calls a model for turn 2 again. Control: a driver that
// treats every failed attempt in the log as one that ends nothing replays turn 2 as still calling
// its model, calls it again, and the test fails.
func TestAFailedTurnStaysEndedWhenAnotherDriverResumes(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.", "fake/m1", "fake/m2")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		switch {
		case req.lastUser() == "first" && req.model == "m2":
			return say("fell back"), nil
		case req.lastUser() == "third":
			return say("back again"), nil
		}
		return failed(req.model + " is down"), nil
	}
	live := &liveRecord{}
	_, stop := r.start("first", nil, WithLiveSink(live))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "d1", "first")
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); b.Code != event.CodeDone || b.Model != "m2" {
		t.Fatalf("turn 1 ended %+v, want done by m2", b)
	}
	r.send(sid, "d2", "second")
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 2 to end", turnEnded(2))); b.Code != event.CodeProviderError {
		t.Fatalf("turn 2 ended %+v, want provider_error", b)
	}
	stop()
	live.mu.Lock()
	if len(live.failed) == 0 || !strings.HasPrefix(live.failed[0], "turn 1 step 1: fake/m1 failed") {
		t.Errorf("the attempt failures were %q, want first that turn 1's first model failed", live.failed)
	}
	var committed []event.Kind
	for _, ev := range live.committed {
		committed = append(committed, ev.Kind)
	}
	live.mu.Unlock()
	var written []event.Kind
	for _, ev := range r.events(sid) {
		if ev.Author == event.AuthorDriver {
			written = append(written, ev.Kind)
		}
	}
	if !slices.Equal(committed, written) {
		t.Errorf("the live sink was handed %v, want each event the driver wrote, %v", committed, written)
	}
	before := len(r.model.seen())
	r.start("second", nil)
	r.send(sid, "d3", "third")
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 3 to end", turnEnded(3))); b.Code != event.CodeDone {
		t.Fatalf("turn 3 ended %+v, want done", b)
	}
	if after := r.model.seen()[before:]; len(after) != 1 || after[0].lastUser() != "third" {
		t.Fatalf("the resumed driver made %d model calls, want the one for turn 3", len(after))
	}
	replies := map[int][]event.ModelReply{}
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindModelReply {
			b := decode[event.ModelReply](t, ev)
			replies[b.Turn] = append(replies[b.Turn], b)
		}
	}
	if len(replies[1]) != 2 || replies[1][0].Fault == nil || replies[1][1].Fault != nil || len(replies[2]) != 2 || len(replies[3]) != 1 {
		t.Fatalf("the replies per turn are %d, %d and %d, want 2 (one failed), 2 and 1", len(replies[1]), len(replies[2]), len(replies[3]))
	}
}

type failingReadBack struct {
	*sessionlog.PG
	armed, failed atomic.Bool
}

func (l *failingReadBack) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	seqs, err := l.PG.Write(ctx, sid, epoch, evs...)
	for _, ev := range evs {
		if err == nil && ev.Kind == event.KindTurnEnded {
			l.armed.Store(true)
		}
	}
	return seqs, err
}

func (l *failingReadBack) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	if l.armed.Load() && l.failed.CompareAndSwap(false, true) {
		return nil, errors.New("the database read dropped")
	}
	return l.PG.Range(ctx, sid, from, to)
}

// An event whose read-back fails still reaches the live sink before the driver lets the session
// go: the turn_ended is committed, the loop's read of it fails and stops the session, and the
// driver hands the event over on its way out. Control: a driver that hands the sink only what it
// reads back never hands this turn_ended over, since a later lease hands over only its own.
func TestAnEventWhoseReadBackFailedStillReachesTheLiveSink(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("hello"), nil }
	live := &liveRecord{}
	flaky := &failingReadBack{PG: r.log}
	r.start("driver", func(c *Config) { c.Log = flaky }, WithLiveSink(live))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "d1", "hi")
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	testwait.Eventually(t, "the turn_ended to reach the live sink", func() bool {
		live.mu.Lock()
		defer live.mu.Unlock()
		for _, ev := range live.committed {
			if ev.Seq == end.Seq && ev.Kind == event.KindTurnEnded {
				return true
			}
		}
		return false
	})
	if !flaky.failed.Load() {
		t.Fatal("no read of the turn_ended failed: the test proves nothing")
	}
}

// A cancel request read while a model call runs stops the call: the driver records no reply, writes
// cancel_applied and ends the turn cancelled. Control: a driver that does not read the log during a
// model call waits for the model's late reply and ends the turn done.
func TestACancelStopsTheModelCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	stopped := make(chan struct{})
	r.model.script = func(ctx context.Context, _ request) (agentloop.CallResult, error) {
		select {
		case <-ctx.Done():
			close(stopped)
			return agentloop.CallResult{}, ctx.Err()
		case <-time.After(10 * time.Second):
			return say("too late"), nil
		}
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "d1", "think hard")
	testwait.Eventually(t, "the model call to start", func() bool { return len(r.model.seen()) == 1 })
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel-1"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeCancelled {
		t.Fatalf("turn 1 ended %+v, want cancelled", b)
	}
	testwait.Receive(t, "the model call's context to end", stopped)
	got := kinds(r.events(sid))
	if slices.Contains(got, event.KindModelReply) || !slices.Contains(got, event.KindCancelApplied) {
		t.Fatalf("the log holds %v, want a cancel_applied and no model_reply", got)
	}
}

func TestCancelledModelAttemptContributesToTurnSpend(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	started := make(chan struct{})
	r.model.script = func(ctx context.Context, _ request) (agentloop.CallResult, error) {
		close(started)
		<-ctx.Done()
		return agentloop.CallResult{Step: agentloop.Step{Usage: agentloop.Usage{Input: 41, Output: 9, CostUSD: 0.25, Metered: true}}}, ctx.Err()
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "begin", "finish this turn")
	testwait.Receive(t, "the model call to start", started)
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "stop"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	end := decode[event.TurnEnded](t, r.await(sid, "turn to end", turnEnded(1)))
	if end.Code != event.CodeCancelled || end.Model != "" || end.Usage.CostUSD != 0.25 || end.Usage.Input != 41 || end.Usage.Output != 9 {
		t.Fatalf("turn ended %+v, want cancelled with the usage and no model", end)
	}
	attempts := 0
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindModelReply {
			attempts++
			a := decode[event.ModelReply](t, ev)
			if a.Fault == nil || len(a.Items) != 0 || a.Usage != end.Usage {
				t.Fatalf("cancelled attempt %+v, want a fault with its usage and no items", a)
			}
		}
	}
	if attempts != 1 {
		t.Fatalf("model attempt count %d, want 1", attempts)
	}
}

func TestReplyFreeTurnHasNoModel(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/m1")
	started := make(chan struct{})
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "hold the reply" {
			close(started)
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		}
		return say("first reply"), nil
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "first", "answer first")
	first := decode[event.TurnEnded](t, r.await(sid, "the first turn to end", turnEnded(1)))
	if first.Code != event.CodeDone || first.Model != "m1" {
		t.Fatalf("the first turn ended %+v, want done with m1", first)
	}
	r.send(sid, "second", "hold the reply")
	testwait.Receive(t, "the second model call to start", started)
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel-second"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	second := decode[event.TurnEnded](t, r.await(sid, "the second turn to end", turnEnded(2)))
	if second.Code != event.CodeCancelled {
		t.Fatalf("the second turn ended %+v, want cancelled", second)
	}
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindModelReply && decode[event.ModelReply](t, ev).Turn == 2 {
			t.Fatalf("the second turn committed a reply at %d", ev.Seq)
		}
	}
	if second.Model != "" {
		t.Fatalf("a reply-free turn named a model: %q", second.Model)
	}
}

func TestFaultedAttemptDoesNotNameTheTurnModel(t *testing.T) {
	var f facts
	f = f.add(replayEvent{Event: mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1})}, nil)
	f = f.add(replayEvent{Event: mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, ServedModel: "never answered", Fault: &event.Fault{}, Usage: event.Usage{Input: 3}})}, nil)
	if f.turn.Model != "" || f.turn.Usage.Input != 3 {
		t.Fatalf("turn facts %+v; want no model and the failed attempt's usage", f.turn)
	}
	f = f.add(replayEvent{Event: mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, ServedModel: "answered"})}, nil)
	f = f.add(replayEvent{Event: mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, ServedModel: "failed", Fault: &event.Fault{}})}, nil)
	if f.turn.Model != "answered" {
		t.Fatalf("turn facts %+v; the failed attempt replaced the model that answered", f.turn)
	}
}

func TestSDKRefusalGivesTheModelAnotherStep(t *testing.T) {
	var s session
	const args = `{"command":"ls"}`
	items := []event.Item{
		{Type: event.ItemFunctionCall, CallID: "call", Name: "bash", Arguments: args},
		{Type: event.ItemFunctionCallOutput, CallID: "call", Status: "incomplete"},
	}
	for i := 1; i <= 3; i++ {
		ev := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: i, Items: items})
		s.facts.open, s.facts.turn.Turn = true, 1
		got, err := s.translate(replayEvent{Event: ev}, s.facts.turn.Refusal)
		if err != nil {
			t.Fatal(err)
		}
		reply := got.(core.Reply)
		wantFault := core.FaultNone
		if i == 3 {
			wantFault = core.FaultRefusedLoop
		}
		if reply.Final || len(reply.Calls) != 0 || reply.Fault != wantFault {
			t.Fatalf("attempt %d: %+v; want no calls, not final and %v", i, reply, wantFault)
		}
		s.facts = s.facts.add(replayEvent{Event: ev}, nil)
	}
}

func TestFailedAttemptStopsFallbackAtTheTurnCostLimit(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/paid", "fake/fallback")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.model == "paid" {
			return agentloop.CallResult{Fault: agentloop.FaultRefusal, Step: agentloop.Step{
				Usage: agentloop.Usage{Input: 5, CostUSD: 1, Metered: true},
			}}, nil
		}
		return say("fallback should not run"), nil
	}
	r.start("driver", func(c *Config) { c.CostLimit = 0.5 })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "p1", "do it")
	end := decode[event.TurnEnded](t, r.await(sid, "cost limit to end turn", turnEnded(1)))
	if end.Code != event.CodeCostLimit || end.Model != "" || end.Usage.CostUSD != 1 || len(r.model.seen()) != 1 {
		t.Fatalf("turn ended %+v after %d requests; want one paid failure and a cost-limit stop", end, len(r.model.seen()))
	}
	if !slices.Contains(kinds(r.events(sid)), event.KindCancelApplied) {
		t.Fatal("cost stop did not commit cancel_applied")
	}
}

func TestPolicyKeepsRoutesAndPromptTogetherAcrossTakeover(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "Original prompt.", "fake/m1")
	r.model.script = func(_ context.Context, _ request) (agentloop.CallResult, error) {
		return say("done"), nil
	}
	_, stop := r.start("first", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "one", "first turn")
	r.await(sid, "first turn to end", turnEnded(1))
	stop()
	r.agent("coder", "New prompt.", "fake/m2")
	r.start("second", nil)
	r.send(sid, "two", "after takeover")
	r.await(sid, "second turn to end", turnEnded(2))
	got := r.model.seen()
	if len(got) != 2 || got[1].system != "Original prompt." || got[1].model != "m1" {
		t.Fatalf("requests %+v; takeover should keep the original window's prompt and route together", got)
	}
}

func TestWorkspaceAttachKeepsTheToolsArrayAndChangesAvailability(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) == 0 || (req.lastUser() == "after attach" && len(req.results()) == 1) {
			return calls(toolCall{"bash-call", "bash", `{"command":"echo still-authorized"}`}), nil
		}
		return say("done"), nil
	}
	r.start("driver", func(c *Config) {
		p := c.Deployment.Providers["fake"]
		p.Models = map[string]agentdef.ModelEntry{"m1": {ToolChanges: true}}
		c.Deployment.Providers["fake"] = p
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash", "history"}})
	r.send(sid, "before", "before attach")
	r.await(sid, "the workspace-free turn to end", turnEnded(1))
	before := decode[event.ToolResult](t, r.await(sid, "the unavailable workspace refusal", kind(event.KindToolResult)))
	if !before.Refused || before.Status != event.StatusError {
		t.Fatalf("workspace-free tool result %+v; want a refusal", before)
	}
	attach := mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway,
		event.WorkspaceSet{DeliveryID: "attach", Workspace: r.ws})
	if _, _, err := r.log.AppendInput(t.Context(), sid, testOwner, attach, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	r.send(sid, "after", "after attach")
	r.await(sid, "the attached turn to end", turnEnded(2))
	requests := r.model.seen()
	if len(requests) != 4 {
		t.Fatalf("got %d requests; want an attempt and a result in each turn", len(requests))
	}
	for i, req := range requests {
		if !slices.Equal(req.tools, []string{"bash", "history"}) {
			t.Fatalf("request %d rewrote its tool array: %v", i, req.tools)
		}
	}
	first, last := requests[0].toolChanges, requests[2].toolChanges
	if len(first) != 1 || !slices.Equal(first[0].Allowed, []string{"history"}) ||
		len(last) != 2 || !slices.Equal(last[1].Allowed, []string{"bash", "history"}) {
		t.Fatalf("tool changes before=%+v and after=%+v; want withdrawal and re-addition", first, last)
	}
	if before := requests[1].results(); len(before) != 1 || !before[0].isError || !strings.Contains(before[0].text, "No workspace is attached") {
		t.Fatalf("workspace-free call returned %+v; want refusal before execution", before)
	}
	if after := requests[3].results(); len(after) != 2 || after[1].isError || !strings.Contains(after[1].text, "still-authorized") {
		t.Fatalf("attached call returned %+v; want the authorized Bash command's result", after)
	}
}

func TestTurnStopsAtTheModelStepLimitWithoutACharge(t *testing.T) {
	const limit = 4
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	var calls atomic.Int32
	r.model.script = func(_ context.Context, _ request) (agentloop.CallResult, error) {
		if calls.Add(1) > limit {
			return say("the step limit did not stop me"), nil
		}
		return agentloop.CallResult{FinishRaw: "pause_turn"}, nil
	}
	r.start("driver", func(cfg *Config) { cfg.MaxModelSteps = limit })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "step-limit", "continue as long as allowed")
	end := decode[event.TurnEnded](t, r.await(sid, "the turn to hit its model-step limit", turnEnded(1)))
	if end.Code != event.CodeStepLimit || end.Model != "m1" || calls.Load() != limit {
		t.Fatalf("end %+v after %d model calls; want step_limit after %d calls", end, calls.Load(), limit)
	}
}

func TestPartialOutputEndsTurnWithoutLosingTheReply(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/m1", "fake/fallback")
	r.model.script = func(_ context.Context, _ request) (agentloop.CallResult, error) {
		return agentloop.CallResult{Fault: agentloop.FaultLength, FinishRaw: "max_tokens", Step: agentloop.Step{
			Blocks: []agentloop.Block{
				{Kind: agentloop.TextBlock, Text: "the partial answer"},
				{Kind: agentloop.ToolCallBlock, ToolCallID: "unfinished", Name: "bash", Input: []byte(`{"command":"false"}`)},
			},
		}}, nil
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	seq := r.send(sid, "cut", "give me a long answer")
	end := decode[event.TurnEnded](t, r.await(sid, "the output limit to end the turn", turnEnded(1)))
	if end.Code != event.CodeOutputLimit || end.Model != "m1" || !slices.Equal(end.InputSeqs, []int64{seq}) || len(r.model.seen()) != 1 {
		t.Fatalf("end %+v after %d requests; want the one partial answer", end, len(r.model.seen()))
	}
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindModelReply:
			reply := decode[event.ModelReply](t, ev)
			if reply.Fault != nil || len(reply.Items) != 1 || text(reply.Items) != "the partial answer" {
				t.Fatalf("recorded reply %+v; want only the partial answer", reply)
			}
		case event.KindToolStarted, event.KindToolPlanned:
			t.Fatalf("cut reply scheduled a tool: %+v", ev)
		}
	}
}

func TestChildNoticeSurvivesCoveredRepliesAndSessionEnd(t *testing.T) {
	r := newRig(t, rigOptions{})
	d, _ := r.start("driver", nil)
	f := facts{child: true}
	f = f.add(replayEvent{Event: mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1})}, nil)
	f = f.add(replayEvent{Event: mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, ServedModel: "m1", Items: []event.Item{event.Text(event.RoleAssistant, "the child found it")},
		Usage: event.Usage{Input: 10, Output: 5},
	})}, nil)
	cp := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Turn: &f.turn, Totals: f.totals})
	state := core.State{Parent: "parent", Session: core.SessionEnding, Turn: 1}
	s := session{d: d, state: state, facts: factsOf(decode[event.Checkpoint](t, cp), state),
		head: sessionlog.Head{CreatedAt: d.cfg.Clock.Now()}}
	end := s.sessionEnded(core.CodeDone)
	if text(end.FinalMessage) != "the child found it" || end.Summary.Model != "m1" || end.Summary.Tokens != 15 {
		t.Fatalf("child end after compacted reply: %+v", end)
	}
	f = s.facts.add(replayEvent{Event: mustEvent(t, event.KindSessionEnded, event.AuthorDriver, end)}, nil)
	state.Session = core.SessionPublishing
	cp = mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Turn: &f.turn, Totals: f.totals, ChildEnd: f.childEnd})
	s.facts = factsOf(decode[event.Checkpoint](t, cp), state)
	if got := s.endOfSession(); !reflect.DeepEqual(got, end) {
		t.Fatalf("publication after the checkpoint has %+v; want original notice %+v", got, end)
	}
}

// A cancel read in the same catch-up as the tool result that asks for the next model call stops
// the turn with no further model call: the queued CallModel is withdrawn by the cancel fed after
// it. Control: a driver that runs every queued effect calls the model a second time, and its reply
// lands after the turn's cancelled end.
func TestACancelReadWithAResultStartsNoModelCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Hour})
	r.agent("coder", "You code.")
	wait, finishTool := holdTool(t, r.ws.Dir)
	var turnCalls atomic.Int32
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		turnCalls.Add(1)
		if len(req.results()) > 0 {
			return say("after the tool"), nil
		}
		return calls(toolCall{"call_1", "bash", fmt.Sprintf(`{"command":"%s; printf hi"}`, wait)}), nil
	}
	held, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var once sync.Once
	r.start("driver", func(c *Config) {
		c.Stepped = func(_ uuid.UUID, _ core.State, e core.Event) {
			if _, ok := e.(core.ToolStarted); ok {
				once.Do(func() { close(held); <-release })
			}
		}
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "go")
	testwait.Receive(t, "the loop to feed tool_started", held)
	finishTool()
	r.await(sid, "the tool's result", kind(event.KindToolResult))
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway,
		event.CancelRequested{DeliveryID: "cancel-1"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	unblock()
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	r.awaitRelease(sid)
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeCancelled {
		t.Errorf("turn 1 ended %s, want cancelled", b.Code)
	}
	var after []event.Kind
	for _, ev := range r.events(sid) {
		if ev.Seq > end.Seq {
			after = append(after, ev.Kind)
		}
	}
	if n := turnCalls.Load(); n != 1 || len(after) > 0 {
		t.Fatalf("the model was called %d times (want 1), and the log holds %v after turn 1's cancelled end (want nothing)", n, after)
	}
}

// A failed compaction before a model call stops the turn with context_overflow, and the model call
// it was made for does not run. Control: a driver that calls the model after its compaction failed
// writes a model_reply after cancel_applied.
func TestAFailedCompactionStartsNoModelCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft]\n---\nYou code.\n")
	var turnCalls atomic.Int32
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system != "You code." {
			return failed("the summary model is down"), nil
		}
		turnCalls.Add(1)
		return say("answered " + req.lastUser()), nil
	}
	_, stop := r.start("first", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "d1", "one")
	r.await(sid, "turn 1 to end", turnEnded(1))
	stop()
	r.start("second", func(c *Config) { c.CompactAt = 1 })
	r.send(sid, "d2", "two")
	end := r.await(sid, "turn 2 to end", turnEnded(2))
	r.awaitRelease(sid)
	got := kinds(r.events(sid))
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeContextOverflow {
		t.Errorf("turn 2 ended %s, want context_overflow; log %v", b.Code, got)
	}
	if n := turnCalls.Load(); n != 1 {
		t.Fatalf("the turn's model was called %d times (want 1, turn 1's only); log %v", n, got)
	}
}

// A cancel read after a call's Run was queued, and before the Run was carried out, starts no tool:
// the call never runs, and the turn's cancel_applied closes it. Control: a driver that runs every
// queued RunTool starts the tool after the cancel, and its tool_started follows the cancel.
func TestACancelReadBeforeAQueuedRunStartsNoTool(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	marker := filepath.Join(t.TempDir(), "ran")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) > 0 {
			return say("after"), nil
		}
		return calls(
			toolCall{"c1", "bash", fmt.Sprintf(`{"command":"echo c1 >> %s"}`, marker)},
			toolCall{"c2", "bash", fmt.Sprintf(`{"command":"echo c2 >> %s"}`, marker)},
		), nil
	}
	held, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var once sync.Once
	r.start("driver", func(c *Config) {
		c.Stepped = func(_ uuid.UUID, _ core.State, e core.Event) {
			if _, ok := e.(core.ToolPlanned); ok {
				once.Do(func() { close(held); <-release })
			}
		}
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "go")
	testwait.Receive(t, "the loop to feed the first tool_planned", held)
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway,
		event.CancelRequested{DeliveryID: "cancel-1"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	unblock()
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	r.awaitRelease(sid)
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeCancelled {
		t.Errorf("turn 1 ended %s, want cancelled", b.Code)
	}
	var started []string
	cancelSeq := int64(0)
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindCancelRequested:
			cancelSeq = ev.Seq
		case event.KindToolStarted:
			started = append(started, fmt.Sprintf("%s@%d", decode[event.ToolStarted](t, ev).CallID, ev.Seq))
		}
	}
	data, _ := os.ReadFile(marker)
	if len(started) > 0 || len(data) > 0 {
		t.Fatalf("after the cancel at seq %d the driver started %v and the tools wrote %q; want no start", cancelSeq, started, data)
	}
}

// A turn whose replies cost $1 each reaches a $3.50 limit at its fourth reply although the driver
// compacts before every model call: the turn's spend and the session's totals live in the driver's
// sums and in each checkpoint, not in the window a checkpoint cuts. The newest checkpoint carries
// the spend of every reply it covers (the two whose request the third reply answered), which a
// resume starts from. Control: a driver that sums the window only ends the turn done after every
// reply, with $1 of usage.
func TestTheCostLimitHoldsAcrossACompaction(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [shake, soft]\n---\nYou code.\n")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system != "You code." {
			return say("The coder started."), nil
		}
		res := calls(toolCall{"c", "bash", `{"command":"head -c 2000 /dev/zero | tr '\\0' x"}`})
		if len(req.results()) >= 6 {
			res = say("done")
		}
		res.Step.Usage.CostUSD = 1
		return res, nil
	}
	r.start("driver", func(c *Config) { c.CompactAt = 1; c.CostLimit = 3.5 })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "go")
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	evs := r.events(sid)
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeCostLimit || b.Usage.CostUSD != 4 {
		t.Fatalf("turn 1 ended %s with usage $%.2f, want cost_limit at $4; log %v", b.Code, b.Usage.CostUSD, kinds(evs))
	}
	var newest event.Checkpoint
	for _, ev := range evs {
		if ev.Kind == event.KindCheckpoint {
			if cp := decode[event.Checkpoint](t, ev); cp.Method != event.MethodOpen {
				newest = cp
			}
		}
	}
	var covered float64
	for _, ev := range evs {
		if ev.Kind == event.KindModelReply && ev.Seq <= newest.CoversToSeq {
			covered += decode[event.ModelReply](t, ev).Usage.CostUSD
		}
	}
	if newest.Turn == nil || newest.Turn.Turn != 1 || newest.Turn.Usage.CostUSD != covered || newest.Totals.CostUSD != covered || covered < 2 {
		t.Fatalf("the newest checkpoint carries turn %+v and totals %+v, want turn 1 and totals at the $%.0f its covered replies cost (at least $2)",
			newest.Turn, newest.Totals, covered)
	}
}

func TestATurnResumesWithItsCheckpointSpendAndFiles(t *testing.T) {
	t.Parallel()
	t.Run("budget", func(t *testing.T) { testTurnResumesWithCheckpoint(t, false) })
	t.Run("cancel", func(t *testing.T) { testTurnResumesWithCheckpoint(t, true) })
}

func testTurnResumesWithCheckpoint(t *testing.T, cancelAfterResume bool) {
	r := newRig(t, rigOptions{lease: time.Minute})
	const prompt, file = "You code.", "before-restart.txt"
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft]\n---\n" + prompt + "\n")
	interrupted := make(chan struct{})
	resumed, cancelled := make(chan struct{}), make(chan struct{})
	var replies, summaries atomic.Int32
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.system != prompt {
			res := say("Wrote before-restart.txt.")
			if summaries.Add(1) == 1 {
				res.Step.Usage = agentloop.Usage{Input: 5, Output: 3, CostUSD: 0.5, Metered: true}
			}
			return res, nil
		}
		switch replies.Add(1) {
		case 1:
			res := calls(toolCall{"write", "write", `{"path":"before-restart.txt","content":"saved before restart"}`})
			res.Step.Usage = agentloop.Usage{Input: 11, Output: 7, CostUSD: 1, Metered: true}
			return res, nil
		case 2:
			close(interrupted)
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		case 3:
			if cancelAfterResume {
				close(resumed)
				<-ctx.Done()
				close(cancelled)
				return agentloop.CallResult{}, ctx.Err()
			}
			res := calls(toolCall{"over-budget", "write", `{"path":"over-budget.txt","content":"ran past the limit"}`})
			res.Step.Usage = agentloop.Usage{Input: 13, Output: 2, CostUSD: 1, Metered: true}
			return res, nil
		default:
			return say("continued past the limit"), nil
		}
	}
	_, stopFirst := r.start("first", func(c *Config) { c.CompactAt = 1; c.CostLimit = 2.25 })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"write"}, Workspace: r.ws})
	r.send(sid, "write", "save a file")
	testwait.Receive(t, "the first driver's second model request", interrupted)
	stopFirst()

	ctx := testwait.Context(t)
	write := r.await(sid, "the first write's result", kind(event.KindToolResult))
	if result := decode[event.ToolResult](t, write); result.Status != event.StatusOK || write.Author != event.AuthorExecutor {
		t.Fatalf("the first write answered %+v by %s, want an executor success", result, write.Author)
	}
	if data, err := os.ReadFile(filepath.Join(r.ws.Dir, file)); err != nil || string(data) != "saved before restart" {
		t.Fatalf("the workspace file holds %q (%v), want saved before restart", data, err)
	}
	snap, err := r.log.Load(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Head.OpenTurn != 1 || snap.Head.LeaseOwner != "" || snap.Checkpoint == nil {
		t.Fatalf("after stopping the first driver: open turn %d, owner %q, checkpoint %v; want an unleased open turn with a checkpoint",
			snap.Head.OpenTurn, snap.Head.LeaseOwner, snap.Checkpoint != nil)
	}
	cp := decode[event.Checkpoint](t, *snap.Checkpoint)
	if cp.Method != event.MethodSoft || cp.CoversToSeq >= write.Seq || snap.Checkpoint.Epoch != snap.Head.Epoch ||
		!slices.ContainsFunc(snap.Tail, kind(event.KindModelReply)) || !slices.ContainsFunc(snap.Tail, kind(event.KindToolResult)) {
		t.Fatalf("checkpoint %s through %d at epoch %d, replay tail %v; want lease %d's checkpoint below the write's result at seq %d, which no request had shown, and the reply and the result in the tail",
			cp.Method, cp.CoversToSeq, snap.Checkpoint.Epoch, kinds(snap.Tail), snap.Head.Epoch, write.Seq)
	}

	r.start("second", func(c *Config) { c.CostLimit = 2.25 })
	if cancelAfterResume {
		testwait.Receive(t, "the second driver's model request", resumed)
		if _, _, err := r.log.AppendInput(ctx, sid, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway,
			event.CancelRequested{DeliveryID: "cancel-after-restart"}), sessionlog.AppendOpts{}); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the resumed model call's context to end", cancelled)
		end := r.await(sid, "the resumed turn to end", turnEnded(1))
		wantUsage := event.Usage{Input: 16, Output: 10, CostUSD: 1.5, Metered: true}
		if b := decode[event.TurnEnded](t, end); b.Code != event.CodeCancelled || b.Model != "m1" || b.Usage != wantUsage || end.Epoch <= snap.Head.Epoch {
			t.Fatalf("the resumed turn ended %s with model %q and usage %+v at epoch %d; want cancelled with the first reply's model m1 and usage %+v after epoch %d",
				b.Code, b.Model, b.Usage, end.Epoch, wantUsage, snap.Head.Epoch)
		}
		if slices.ContainsFunc(r.events(sid), func(ev event.Event) bool {
			return ev.Seq > snap.Checkpoint.Seq && ev.Kind == event.KindModelReply
		}) {
			t.Fatal("the resumed turn recorded a model reply after the checkpoint")
		}
		return
	}

	end := r.await(sid, "the resumed turn to end", turnEnded(1))
	wantUsage := event.Usage{Input: 29, Output: 12, CostUSD: 2.5, Metered: true}
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeCostLimit || b.Usage != wantUsage || end.Epoch <= snap.Head.Epoch {
		t.Fatalf("the resumed turn ended %s with usage %+v at epoch %d; want cost_limit with %+v after epoch %d",
			b.Code, b.Usage, end.Epoch, wantUsage, snap.Head.Epoch)
	}

	if _, _, err := r.log.AppendInput(ctx, sid, testOwner, mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "compact-after-restart", Method: event.MethodSoft}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	next := r.await(sid, "the second driver's checkpoint", func(ev event.Event) bool {
		return ev.Kind == event.KindCheckpoint && ev.Seq > end.Seq
	})
	if totals := decode[event.Checkpoint](t, next).Totals; totals.CostUSD != 1.5 || totals.Tokens != 26 {
		t.Errorf("the next checkpoint has totals %+v, want $1.50 and 26 tokens", totals)
	}
	if _, _, err := r.log.AppendInput(ctx, sid, testOwner, mustEvent(t, event.KindCloseRequested, event.AuthorGateway,
		event.CloseRequested{DeliveryID: "close-after-restart"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	closed := decode[event.SessionEnded](t, r.await(sid, "the session to close", kind(event.KindSessionEnded)))
	if closed.Code != event.CodeClosed || closed.Summary.Tokens != 41 || !slices.Equal(closed.Summary.ChangedFiles, []string{file}) {
		t.Fatalf("the session ended %s with summary %+v; want closed, 41 tokens and only %s", closed.Code, closed.Summary, file)
	}
}

// A reply the context window cut is the size trigger's backstop: the session compacts with no
// client request and calls the step again, once, and the cut attempt ends nothing. When the
// retry fits, the turn ends done; when the retry is cut too, the turn ends context_overflow.
// Control: a driver that ends the turn at the first cut ends both turns with context_overflow
// and writes no checkpoint between the cut and the turn's end.
func TestAContextWindowCutCompactsAndRetriesTheStep(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [shake, soft]\n---\nYou code.\n")
	var asked sync.Map
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		n, _ := asked.LoadOrStore(req.lastUser(), new(atomic.Int32))
		count := n.(*atomic.Int32).Add(1)
		if req.lastUser() == "always too large" || req.lastUser() == "too large once" && count == 1 {
			return agentloop.CallResult{Fault: agentloop.FaultLength, FinishRaw: "model_context_window_exceeded"}, nil
		}
		return say("answered " + req.lastUser()), nil
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "d1", "first")
	r.await(sid, "turn 1 to end", turnEnded(1))
	for turn, c := range []struct {
		input string
		code  event.TurnCode
	}{{"too large once", event.CodeDone}, {"always too large", event.CodeContextOverflow}} {
		r.send(sid, fmt.Sprintf("d%d", turn+2), c.input)
		end := r.await(sid, fmt.Sprintf("turn %d to end", turn+2), turnEnded(turn+2))
		if b := decode[event.TurnEnded](t, end); b.Code != c.code {
			t.Fatalf("turn %d (%q) ended %s, want %s", turn+2, c.input, b.Code, c.code)
		}
		var cut, checkpoint int64
		for _, ev := range r.events(sid) {
			switch {
			case ev.Kind == event.KindModelReply && cut == 0:
				if b := decode[event.ModelReply](t, ev); b.Turn == turn+2 && b.Fault != nil {
					cut = ev.Seq
				}
			case ev.Kind == event.KindCheckpoint && cut != 0 && checkpoint == 0 && ev.Seq < end.Seq:
				checkpoint = ev.Seq
			}
		}
		n, _ := asked.Load(c.input)
		if cut == 0 || checkpoint == 0 || n.(*atomic.Int32).Load() != 2 {
			t.Fatalf("turn %d: cut at seq %d, checkpoint at %d before the end at %d, %d calls; want a cut, then a checkpoint, then one retry",
				turn+2, cut, checkpoint, end.Seq, n.(*atomic.Int32).Load())
		}
	}
}

// A method that falls through is recorded on the checkpoint the next method writes: a soft
// compaction whose summary model fails leaves `attempts` [soft, with its reason], and shake writes
// the checkpoint, clearing the turn's large output. Control: a driver that drops the attempts
// writes a checkpoint with none.
func TestACheckpointRecordsTheMethodsThatFellThrough(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft, shake]\n---\nYou code.\n")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system != "You code." {
			return failed("the summary model is down"), nil
		}
		if len(req.results()) == 0 {
			return calls(toolCall{"c", "bash", `{"command":"head -c 3000 /dev/zero | tr '\\0' x"}`}), nil
		}
		return say("answered"), nil
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "first")
	r.await(sid, "turn 1 to end", turnEnded(1))
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "c1"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	ev := r.await(sid, "the checkpoint", func(ev event.Event) bool {
		return ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method != event.MethodOpen
	})
	cp := decode[event.Checkpoint](t, ev)
	if cp.Method != event.MethodShake || len(cp.Attempts) != 2 || cp.Attempts[0].Method != event.MethodSoft ||
		cp.Attempts[0].Outcome != "failed" || !strings.Contains(cp.Attempts[0].Detail, "no model wrote the summary") ||
		cp.Attempts[1].Method != event.MethodShake || cp.Attempts[1].Outcome != "chosen" {
		t.Fatalf("the checkpoint is %s with attempts %+v, want shake after soft fell through on the summary model", cp.Method, cp.Attempts)
	}
}

func sizedRig(t *testing.T) *rig {
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/big, fake/small]\ncompaction: [shake]\n---\nYou code.\n")
	return r
}

func withWindows(big, small int) func(*Config) {
	return func(c *Config) {
		fake := c.Deployment.Providers["fake"]
		fake.Models = map[string]agentdef.ModelEntry{"big": {ContextWindow: big, Vision: true}, "small": {ContextWindow: small, Vision: true}}
		c.Deployment.Providers["fake"] = fake
	}
}

func withContextWindow(window int, models ...string) func(*Config) {
	return func(c *Config) {
		fake := c.Deployment.Providers["fake"]
		fake.Models = map[string]agentdef.ModelEntry{}
		for _, m := range models {
			fake.Models[m] = agentdef.ModelEntry{ContextWindow: window}
		}
		c.Deployment.Providers["fake"] = fake
	}
}

// A route whose context window cannot hold the request is skipped, with no request sent to it, and
// when every route is too small the session compacts and calls the step again. Big reads a
// 4000-character tool output and makes a second call, whose 1200-character output takes the next
// request past both windows; the compaction clears the 4000-character output, which big has read,
// and small answers the compacted request. That request still shows the newest output, which no
// request had shown yet, whole: a compaction never hides an output the model has not read. When a
// smaller result fits the fallback, a provider error on big lets small answer without compaction:
// a provider error is no sizing signal. Control: a driver that skips nothing sends small the
// over-size request.
func TestARouteTooSmallForTheRequestIsSkippedAndTheStepCompacts(t *testing.T) {
	t.Parallel()
	r := sizedRig(t)
	var mu sync.Mutex
	var smallSaw [][]int
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		results := req.results()
		if req.model == "small" {
			var lengths []int
			for _, res := range results {
				lengths = append(lengths, len(res.text))
			}
			mu.Lock()
			smallSaw = append(smallSaw, lengths)
			mu.Unlock()
			return say("small answered"), nil
		}
		large := req.lastUser() == "a large output"
		if len(results) > 1 || (len(results) == 1 && !large) {
			return failed("big is down"), nil
		}
		size := 300
		if large {
			size = []int{4000, 1200}[len(results)]
		}
		res := calls(toolCall{fmt.Sprintf("c%d", len(results)), "bash", fmt.Sprintf(`{"command":"head -c %d /dev/zero | tr '\\0' x"}`, size)})
		res.Step.Usage = agentloop.Usage{Input: 50 + 1000*len(results), Output: 20, Metered: true}
		return res, nil
	}
	r.start("driver", withWindows(1300, 900))
	for _, c := range []struct {
		input     string
		compacted bool
		newest    int
	}{{"a large output", true, 1200}, {"a small output", false, 300}} {
		mu.Lock()
		smallSaw = nil
		mu.Unlock()
		sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
		r.send(sid, "d1", c.input)
		if b := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); b.Code != event.CodeDone {
			t.Fatalf("%s: turn 1 ended %s, want done", c.input, b.Code)
		}
		var skipped, compacted bool
		for _, ev := range r.events(sid) {
			switch ev.Kind {
			case event.KindModelReply:
				if f := decode[event.ModelReply](t, ev).Fault; f != nil && strings.Contains(f.Detail, "larger than this model's context window") {
					skipped = true
				}
			case event.KindCheckpoint:
				compacted = compacted || decode[event.Checkpoint](t, ev).Method != event.MethodOpen
			}
		}
		mu.Lock()
		saw := slices.Clone(smallSaw)
		mu.Unlock()
		if skipped != c.compacted || compacted != c.compacted || len(saw) != 1 || slices.ContainsFunc(saw[0], func(n int) bool { return n >= 4000 }) ||
			!slices.Contains(saw[0], c.newest) {
			t.Fatalf("%s: small skipped %v, compacted %v, small saw results of %v characters; want skipped and compacted %v, and one request to small with the newest %d-character result whole and no 4000-character one",
				c.input, skipped, compacted, saw, c.compacted, c.newest)
		}
	}
}

func noisePNG(t *testing.T, size int) string {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	for i := range img.Pix {
		img.Pix[i] = byte(i*7919 + i/3*104729)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestMeteredSizeCountsInputCommittedDuringTheCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/small", "fake/big")
	started, release := make(chan struct{}), make(chan struct{})
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "first" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return agentloop.CallResult{}, ctx.Err()
			}
			reply := say("first answer")
			reply.Step.Usage = agentloop.Usage{Input: 100, Output: 10, Metered: true}
			return reply, nil
		}
		return say(req.model + " answered"), nil
	}
	r.start("driver", func(c *Config) {
		withWindows(4000, 500)(c)
		c.CompactAt = 0
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"notes"}})
	r.send(sid, "first", "first")
	select {
	case <-started:
	case <-testwait.Context(t).Done():
		t.Fatal("the first model request did not start")
	}
	gap := r.send(sid, "during-model-call", strings.Repeat("large text ", 200))
	close(release)
	end := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1)))
	reply := r.await(sid, "the metered reply", func(ev event.Event) bool {
		return ev.Kind == event.KindModelReply && decode[event.ModelReply](t, ev).Usage.Metered
	})
	if metered := decode[event.ModelReply](t, reply); metered.RequestSeq >= gap || gap >= reply.Seq {
		t.Fatalf("expected request_seq < input seq < metered reply seq; got %d, %d, %d", metered.RequestSeq, gap, reply.Seq)
	}
	if end.Code != event.CodeDone {
		t.Fatalf("the turn taking the late input ended %s, want done", end.Code)
	}
	calls := r.model.seen()
	if len(calls) != 2 {
		t.Fatalf("made %d model calls, want two", len(calls))
	}
	if calls[1].model != "big" {
		t.Errorf("the metering-gap request went to %q, want big", calls[1].model)
	}
}

func TestNonVisionToolImageUsesTheMarkerSize(t *testing.T) {
	raw := strings.Repeat("AAAA", 1<<18)
	n := (imageEstimate{}).imageTokens(raw, "")
	if n <= 0 || n > 100 {
		t.Fatalf("tool image marker estimated at %d tokens, want 1–100", n)
	}
}

// The request size is the newest reply's reported input and output, plus what the window gained
// after it as a request carries it: an image by the API's image rule, not its base64, and no
// thinking signature. So a fallback whose window holds the real request is kept although the
// window's bytes are many times its size. Control: the whole-window byte estimate skips small,
// and the turn does not end done.
func TestTheRequestSizeCountsWhatTheRequestCarries(t *testing.T) {
	t.Parallel()
	r := sizedRig(t)
	var smallAsked atomic.Int32
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		switch {
		case req.model == "small":
			smallAsked.Add(1)
			return say("small answered"), nil
		case req.lastUser() == "first":
			res := agentloop.CallResult{Step: agentloop.Step{Finish: "stop", Blocks: []agentloop.Block{
				{Kind: agentloop.ThinkingBlock, Text: "pondering", Signature: strings.Repeat("s", 8000)},
				{Kind: agentloop.TextBlock, Text: "big answered"},
			}, Usage: agentloop.Usage{Input: 50, Output: 20, Metered: true}}}
			return res, nil
		}
		return failed("big is down"), nil
	}
	r.start("driver", withWindows(100000, 1000))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"notes"}})
	r.send(sid, "d1", "first")
	r.await(sid, "turn 1 to end", turnEnded(1))
	look := mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{DeliveryID: "d2", Source: event.SourceACP, Wake: true,
		Items: []event.Item{{Type: event.ItemMessage, Role: event.RoleUser, Content: event.Parts{
			{Type: "input_text", Text: "look"}, {Type: "input_image", ImageURL: noisePNG(t, 64)},
		}}}})
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, look, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	end := r.await(sid, "turn 2 to end", turnEnded(2))
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeDone || smallAsked.Load() != 1 {
		t.Fatalf("turn 2 ended %s with small asked %d times; want done by small, asked once", b.Code, smallAsked.Load())
	}
	for _, ev := range r.events(sid) {
		switch {
		case ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method != event.MethodOpen:
			t.Fatalf("the session compacted at seq %d: small was skipped first, though the request fits its window", ev.Seq)
		case ev.Kind == event.KindModelReply:
			if f := decode[event.ModelReply](t, ev).Fault; f != nil && strings.Contains(f.Detail, "larger than this model's context window") {
				t.Fatalf("seq %d skipped a route as too small: %s", ev.Seq, f.Detail)
			}
		}
	}
}

func TestTheRequestSizeCountsAfterItems(t *testing.T) {
	t.Parallel()
	route := modelcall.Route{}
	target := reqctx.RouteTarget(route)
	s := &session{window: reqctx.Window{Checkpoint: &event.Checkpoint{}}}
	before, err := s.window.Build(event.WindowHead{}, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.window = reqctx.Window{Checkpoint: &event.Checkpoint{
		AfterItems: []event.Item{event.Text(event.RoleUser, strings.Repeat("a", 4000))},
	}}
	after, err := s.window.Build(event.WindowHead{}, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.requestTokensFor(after, route) - s.requestTokensFor(before, route); got < 1000 {
		t.Fatalf("the request grew by %d tokens; want at least 1000 tokens from the checkpoint's after_items", got)
	}
}

// A session whose next request passes 85% of its model's context window compacts before the model
// call, with no client request, when the driver keeps the default compaction size: shake has no
// output to clear, so soft summarizes turn 1. Control: a driver whose default size ignores the
// context window writes no checkpoint before turn 2's reply.
func TestASessionNearItsContextWindowCompactsByItself(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [shake, soft]\n---\nYou code.\n")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		return say("answered"), nil
	}
	r.start("driver", func(c *Config) {
		c.CompactAt = CompactAtWindow
		fake := c.Deployment.Providers["fake"]
		fake.Models = map[string]agentdef.ModelEntry{"m1": {ContextWindow: 500}}
		c.Deployment.Providers["fake"] = fake
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"notes"}})
	r.send(sid, "d1", "first")
	r.await(sid, "turn 1 to end", turnEnded(1))
	r.send(sid, "d2", strings.Repeat("a long input ", 110))
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 2 to end", turnEnded(2))); b.Code != event.CodeDone {
		t.Fatalf("turn 2 ended %s, want done", b.Code)
	}
	var compacted, replied bool
	for _, ev := range r.events(sid) {
		switch {
		case ev.Kind == event.KindCompactRequested:
			t.Fatalf("the log holds a compact_requested at seq %d: the test asks for none", ev.Seq)
		case ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method != event.MethodOpen && !replied:
			compacted = true
		case ev.Kind == event.KindModelReply && decode[event.ModelReply](t, ev).Turn == 2:
			replied = true
		}
	}
	if !compacted {
		t.Fatalf("no checkpoint came before turn 2's model reply; log %v", kinds(r.events(sid)))
	}
	if n := len(r.model.seen()); n != 3 {
		t.Fatalf("the model was asked %d times, want 3: turn 1, the summary and turn 2", n)
	}
}

func TestRemoteCheckpointFitsWithoutCompactingAgain(t *testing.T) {
	t.Parallel()
	t.Run("native opening fits", func(t *testing.T) {
		checkRemoteCheckpointSize(t, "m1", 300, false)
	})
	t.Run("readable fallback requires compaction", func(t *testing.T) {
		checkRemoteCheckpointSize(t, "m2", 2000, true)
	})
}

func checkRemoteCheckpointSize(t *testing.T, modelID string, contextWindow int, wantCompaction bool) {
	t.Helper()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	// Shake keeps the readable opening while avoiding a separate model call for a summary.
	r.agents["coder"] = []byte(fmt.Sprintf("---\nname: coder\nmodel: fake/%s\ncompaction: [shake]\n---\nYou code.\n", modelID))
	r.model.script = func(_ context.Context, _ request) (agentloop.CallResult, error) {
		return say("answered"), nil
	}
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	ctx := testwait.Context(t)
	epoch, err := r.log.Acquire(ctx, sid, "seed-checkpoint")
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method:      event.MethodRemote,
		Provider:    &event.ProviderRef{Provider: "fake", API: string(agentloop.OpenAIResponses), ModelID: "m1"},
		WindowItems: []event.Item{event.Text(event.RoleUser, strings.Repeat("fallback", 256))},
		WindowHead:  &event.WindowHead{SystemPrompt: "You code."},
		AfterItems:  []event.Item{event.Text(event.RoleUser, "copied tail")},
	})
	checkpoint.Raw = []byte(`{"type":"compaction","id":"cmp_1","encrypted_content":"opaque"}`)
	if _, err := r.log.Write(ctx, sid, epoch, checkpoint); err != nil {
		t.Fatal(err)
	}
	if err := r.log.Release(ctx, sid, epoch); err != nil {
		t.Fatal(err)
	}
	r.start("driver", func(c *Config) {
		c.CompactAt = 200
		fake := c.Deployment.Providers["fake"]
		fake.Models = map[string]agentdef.ModelEntry{modelID: {ContextWindow: contextWindow}}
		c.Deployment.Providers["fake"] = fake
	})
	r.send(sid, "wake", "continue")
	ended := decode[event.TurnEnded](t, r.await(sid, "the resumed turn to end", turnEnded(1)))
	compacted := false
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindCompactionFailed {
			t.Errorf("compaction failed at seq %d: %s", ev.Seq, ev.Body)
		}
		if ev.Kind == event.KindCheckpoint && ev.Seq > 1 {
			compacted = true
			if cp := decode[event.Checkpoint](t, ev); cp.Method != event.MethodShake {
				t.Errorf("checkpoint at seq %d used %s; want shake", ev.Seq, cp.Method)
			}
		}
		if ev.Kind == event.KindModelReply && decode[event.ModelReply](t, ev).Fault != nil {
			t.Errorf("the first route was not called successfully: %s", ev.Body)
		}
	}
	if compacted != wantCompaction {
		t.Errorf("compaction = %v; want %v", compacted, wantCompaction)
	}
	asked := r.model.seen()
	if ended.Code != event.CodeDone || len(asked) != 1 {
		t.Fatalf("turn ended %s after %d model calls; want one call and a completed turn", ended.Code, len(asked))
	}
	req := asked[0]
	if wantCompaction {
		if req.model != modelID || !strings.Contains(req.userText(), "fallback") {
			t.Fatalf("the fallback model did not receive the readable opening: %+v", req)
		}
		return
	}
	if req.model != modelID || len(req.msgs) != 3 || len(req.msgs[0].Blocks) != 1 ||
		req.msgs[0].Blocks[0].Kind != agentloop.CompactionBlock || !strings.Contains(req.userText(), "copied tail") {
		t.Fatalf("the resumed model did not get the native checkpoint and its copied tail: %+v", req)
	}
}

func TestOpenAILowDetailItemCountsTheImageSent(t *testing.T) {
	t.Parallel()
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, image.NewGray(image.Rect(0, 0, 768, 1024))); err != nil {
		t.Fatal(err)
	}
	item := event.Item{Type: event.ItemMessage, Role: event.RoleUser, Content: event.Parts{
		{Type: "input_image", ImageURL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngData.Bytes()), Detail: "low"},
	}}
	if got := (imageEstimate{kind: agentloop.OpenAIResponses, vision: true}).itemTokens([]event.Item{item}); got != 765 {
		t.Fatalf("the sent 768×1024 OpenAI image estimates %d tokens; want 765", got)
	}
}

func TestBuildErrorAfterCheckpointEndsTheTurn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		compactAt int
		fallback  bool
		firstBad  bool
	}{
		{"automatic compaction off", 0, false, false},
		{"automatic compaction on", 200, false, false},
		{"unbuildable fallback", 200, true, false},
		{"unbuildable first with valid fallback", 200, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, rigOptions{lease: 2 * time.Second})
			routes := []string{"fake/m1"}
			nativeModel, wantCalls := "m1", 0
			if c.fallback {
				routes = append(routes, "fake/m2")
				nativeModel, wantCalls = "m2", 1
			}
			wantCode := event.CodeProviderError
			if c.firstBad {
				nativeModel, wantCode = "m1", event.CodeDone
			}
			r.agent("coder", "You code.", routes...)
			r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
				if c.firstBad && req.model == "m2" {
					return say("eligible fallback answered"), nil
				}
				return failed("first provider unavailable"), nil
			}
			sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
			ctx := testwait.Context(t)
			epoch, err := r.log.Acquire(ctx, sid, "seed-checkpoint")
			if err != nil {
				t.Fatal(err)
			}
			checkpoint := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
				Method:      event.MethodRemote,
				Provider:    &event.ProviderRef{Provider: "fake", API: string(agentloop.OpenAIResponses), ModelID: nativeModel},
				WindowItems: []event.Item{event.Text(event.RoleUser, "fallback")},
				WindowHead:  &event.WindowHead{SystemPrompt: "You code."},
			})
			checkpoint.Raw = []byte(`{"type":"not-a-compaction"}`)
			if _, err := r.log.Write(ctx, sid, epoch, checkpoint); err != nil {
				t.Fatal(err)
			}
			if err := r.log.Release(ctx, sid, epoch); err != nil {
				t.Fatal(err)
			}
			r.start("driver", func(cfg *Config) {
				cfg.CompactAt = c.compactAt
				if c.firstBad {
					fake := cfg.Deployment.Providers["fake"]
					fake.Models = map[string]agentdef.ModelEntry{"m1": {ContextWindow: 1}, "m2": {ContextWindow: 300}}
					cfg.Deployment.Providers["fake"] = fake
				}
			})
			r.send(sid, "wake", "continue")
			ended := decode[event.TurnEnded](t, r.await(sid, "the resumed turn to end", turnEnded(1)))
			calls := r.model.seen()
			if ended.Code != wantCode || len(calls) != wantCalls {
				t.Fatalf("turn ended %s after %d model calls; want %s after %d calls", ended.Code, len(calls), wantCode, wantCalls)
			}
			if c.firstBad && (calls[0].model != "m2" || !strings.Contains(calls[0].userText(), "fallback")) {
				t.Fatalf("the usable fallback did not receive the readable request: %+v", calls[0])
			}
			reply := decode[event.ModelReply](t, r.await(sid, "the build failure to be recorded", func(ev event.Event) bool {
				return ev.Kind == event.KindModelReply && decode[event.ModelReply](t, ev).Model == nativeModel
			}))
			if reply.Fault == nil || !strings.Contains(reply.Fault.Detail, "not-a-compaction") {
				t.Fatalf("model_reply did not record the invalid checkpoint: %+v", reply.Fault)
			}
		})
	}
}

// A wake input that joins a model call which a cost limit stops before any reply saw it starts
// exactly one next turn, as that turn's starting input: the limit is reached by the compaction run
// for the call it joined. turn_ended lists the turn's starting input only. Nothing here waits on
// timing: the turn's tool holds until the joined input is committed, and the compaction that
// costs more than the limit is the second one, the one run for the call that input joined.
// Control: a core that consumes the joined input on a cost limit starts no second turn, and the
// test fails.
func TestAnInputACostLimitLeftUnseenStartsOneNextTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft]\n---\nYou code.\n")
	joinedIn := filepath.Join(t.TempDir(), "joined")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system != "You code." {
			res := say("SUMMARY")
			res.Step.Usage.CostUSD = 2
			return res, nil
		}
		if len(req.results()) == 0 {
			return calls(toolCall{"c", "bash", fmt.Sprintf(`{"command":"until [ -f %s ]; do sleep 0.05; done; printf x"}`, joinedIn)}), nil
		}
		return say("done"), nil
	}
	r.start("driver", func(c *Config) { c.CompactAt = 1; c.CostLimit = 1.5 })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	first := r.send(sid, "d1", "go")
	r.await(sid, "the tool to start", kind(event.KindToolStarted))
	joined := r.send(sid, "d2", "and this too")
	if err := os.WriteFile(joinedIn, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); b.Code != event.CodeCostLimit || !slices.Equal(b.InputSeqs, []int64{first}) {
		t.Fatalf("turn 1 ended %s with inputs %v, want cost_limit with only its starting input %d; log %v",
			b.Code, b.InputSeqs, first, kinds(r.events(sid)))
	}
	r.await(sid, "turn 2 to end", turnEnded(2))
	r.awaitRelease(sid)
	var starts [][]int64
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindTurnStarted {
			starts = append(starts, decode[event.TurnStarted](t, ev).InputSeqs)
		}
	}
	if len(starts) != 2 || !slices.Equal(starts[1], []int64{joined}) {
		t.Fatalf("the turns started with inputs %v, want two, the second with the joined input %d alone", starts, joined)
	}
}

type fenceDriverWrite struct {
	sessionlog.Log
	t     *testing.T
	kind  event.Kind
	taken chan int64
}

func (l fenceDriverWrite) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if len(evs) != 1 || evs[0].Kind != l.kind {
		return l.Log.Write(ctx, sid, epoch, evs...)
	}
	if err := l.Log.Release(ctx, sid, epoch); err != nil {
		return nil, err
	}
	next, err := l.Log.AcquireLease(ctx, sid, "held until the first driver stops", true)
	if err != nil {
		return nil, err
	}
	seqs, err := l.Log.Write(ctx, sid, epoch, evs...)
	if !errors.Is(err, sessionlog.ErrFenced) {
		l.t.Errorf("%s write at epoch %d: got %v, want ErrFenced", evs[0].Kind, epoch, err)
	}
	l.taken <- next.Epoch
	return seqs, err
}

type fencedSessionClose struct {
	fenceDriverWrite
	executorID string
}

func (l fencedSessionClose) ToolExecutors(context.Context, uuid.UUID) ([]string, error) {
	return []string{l.executorID}, nil
}

func TestARefusedSessionEndDoesNotSendAStop(t *testing.T) {
	r := newRig(t, rigOptions{lease: time.Minute})
	r.agent("coder", "You code.")
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Workspace: r.ws})
	taken := make(chan int64, 1)
	calls := &failedKill{Commander: r.exec}
	r.start("driver", func(c *Config) {
		c.Log = fencedSessionClose{
			fenceDriverWrite: fenceDriverWrite{Log: r.log, t: t, kind: event.KindSessionEnded, taken: taken},
			executorID:       r.ws.ExecutorID,
		}
		c.CurrentExecutor = func(context.Context, string) (executor.Commander, error) { return calls, nil }
	})
	ctx := testwait.Context(t)
	close := mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "fenced-close"})
	if _, _, err := r.log.AppendInput(ctx, sid, testOwner, close, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "Postgres to refuse the old driver's session end", taken)
	if got := calls.calls.Load(); got != 0 {
		t.Fatalf("a refused session end sent %d executor stops; want none", got)
	}
}

// A new driver stops a turn whose recorded spend reached the limit before a lease was lost.
// It writes the missing cancel_applied once (or retains the one already committed), starts no
// tool or model call for the old turn, and leaves a joined input that no reply saw for the next
// turn. Control: omitting the resume check starts work on the old turn; checking during tail
// replay queues a second cancellation when the first one already committed.
func TestAResumedDriverStopsATurnLeftOverItsCostLimit(t *testing.T) {
	t.Parallel()
	for _, loss := range []string{"reply", "compaction", "after_cancel"} {
		t.Run(loss, func(t *testing.T) {
			r := newRig(t, rigOptions{lease: time.Minute})
			const prompt = "You code."
			r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft]\n---\n" + prompt + "\n")
			unblock := filepath.Join(t.TempDir(), "joined")
			var callsBeforeFence atomic.Int32
			r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
				if req.system != prompt {
					res := say("SUMMARY")
					if loss == "compaction" {
						res.Step.Usage.CostUSD = 1
					}
					return res, nil
				}
				if callsBeforeFence.Add(1) == 1 {
					res := calls(toolCall{"first", "bash", fmt.Sprintf(`{"command":"until [ -f %s ]; do sleep 0.05; done; printf x"}`, unblock)})
					res.Step.Usage.CostUSD = 1
					return res, nil
				}
				res := calls(toolCall{"over", "bash", `{"command":"printf ran-after-the-limit"}`})
				res.Step.Usage.CostUSD = 1
				return res, nil
			}

			const limit = 2
			taken := make(chan int64, 1)
			_, stop := r.start("first", func(c *Config) {
				c.CompactAt, c.CostLimit = 1, limit
				pausedClock(c)
				fenced := event.KindCancelApplied
				if loss == "after_cancel" {
					fenced = event.KindTurnEnded
				}
				c.Log = fenceDriverWrite{Log: r.log, t: t, kind: fenced, taken: taken}
			})
			sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
			first := r.send(sid, "first", "start the turn")
			start := r.await(sid, "the first tool to start", kind(event.KindToolStarted))
			wantInputs := []int64{first}
			var joined int64
			if loss == "compaction" {
				joined = r.send(sid, "joined", "answer this too")
			}
			if err := os.WriteFile(unblock, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			takeover := testwait.Receive(t, "the first driver's write to be fenced", taken)
			stop()
			before := r.events(sid)
			var committed int
			for _, ev := range before {
				switch ev.Kind {
				case event.KindCancelApplied:
					committed++
				case event.KindToolPlanned:
					if b := decode[event.ToolPlanned](t, ev); b.CallID == "t1s2_over" {
						t.Errorf("the first driver planned the over-limit tool before losing its lease")
					}
				}
			}
			wantCommitted := 0
			if loss == "after_cancel" {
				wantCommitted = 1
			}
			if head := r.head(sid); head.OpenTurn != 1 || committed != wantCommitted {
				t.Fatalf("before resume: open turn %d and %d cancellations, want turn 1 and %d; log %v",
					head.OpenTurn, committed, wantCommitted, kinds(before))
			}
			if loss != "compaction" {
				cp := decode[event.Checkpoint](t, r.await(sid, "a checkpoint with the first reply's spend", func(ev event.Event) bool {
					return ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method == event.MethodSoft
				}))
				if cp.Turn == nil || cp.Turn.Turn != 1 || cp.Turn.Usage.CostUSD != 0 {
					t.Fatalf("checkpoint's turn: %+v, want turn 1 at $0, with the first reply's $1 after the checkpoint", cp.Turn)
				}
			}
			if err := r.log.Release(testwait.Context(t), sid, takeover); err != nil {
				t.Fatal(err)
			}

			var ended atomic.Bool
			var callsBeforeEnd atomic.Int32
			r.start("second", func(c *Config) {
				c.CostLimit = limit
				c.Model = func(context.Context, agentloop.CallRequest) (agentloop.CallResult, error) {
					if !ended.Load() {
						callsBeforeEnd.Add(1)
					}
					return say("done"), nil
				}
				c.Stepped = func(_ uuid.UUID, _ core.State, e core.Event) {
					if end, ok := e.(core.TurnEnded); ok && end.Turn == 1 {
						ended.Store(true)
					}
				}
			})
			end := r.await(sid, "the resumed turn to end", turnEnded(1))
			evs := r.events(sid)
			if got := callsBeforeEnd.Load(); got != 0 {
				t.Errorf("resumed over-limit turn made %d model calls, want none", got)
			}
			var cancellations int
			cancelEpoch := end.Epoch
			if loss == "after_cancel" {
				cancelEpoch = start.Epoch
			}
			for _, ev := range evs {
				switch ev.Kind {
				case event.KindCancelApplied:
					cancellations++
					b := decode[event.CancelApplied](t, ev)
					if b.Turn != 1 || b.Code != event.CodeCostLimit || ev.Epoch != cancelEpoch || ev.Seq >= end.Seq {
						t.Errorf("unexpected cancellation at seq %d, epoch %d: %+v", ev.Seq, ev.Epoch, b)
					}
				case event.KindToolPlanned:
					if ev.Epoch >= end.Epoch {
						t.Errorf("resumed over-limit turn planned a tool at seq %d", ev.Seq)
					}
				case event.KindToolStarted:
					if ev.Seq != start.Seq {
						t.Errorf("resumed over-limit turn started a tool at seq %d", ev.Seq)
					}
				}
			}
			b := decode[event.TurnEnded](t, end)
			if cancellations != 1 || end.Epoch <= takeover || b.Code != event.CodeCostLimit || b.Usage.CostUSD != limit ||
				!slices.Equal(b.InputSeqs, wantInputs) {
				t.Fatalf("resumed turn ended %s with %d cancellations, epoch %d, $%.2f and inputs %v; want cost_limit, 1 cancellation, epoch >%d, $%d and inputs %v",
					b.Code, cancellations, end.Epoch, b.Usage.CostUSD, b.InputSeqs, takeover, limit, wantInputs)
			}
			if joined != 0 {
				second := r.await(sid, "the joined input to start a new turn", func(ev event.Event) bool {
					return ev.Kind == event.KindTurnStarted && decode[event.TurnStarted](t, ev).Turn == 2
				})
				if got := decode[event.TurnStarted](t, second).InputSeqs; !slices.Equal(got, []int64{joined}) {
					t.Fatalf("turn 2 started with inputs %v, want the joined input %d alone", got, joined)
				}
			}
		})
	}
}

// A model reply that reaches the cost limit stops a pending retry or tool before either can start,
// and its cancellation is recorded before a queued compaction can call the model. A final
// answer from a fallback route still ends done. Controls: omit the check after an overflow,
// queue the cancellation last, or judge each intermediate route reply as it is read.
func TestTheLiveCostLimitPrecedesMoreWork(t *testing.T) {
	t.Parallel()
	const limit = 2
	t.Run("overflow_retry", func(t *testing.T) {
		r := newRig(t, rigOptions{lease: time.Minute})
		r.agent("coder", "You code.")
		var asked atomic.Int32
		r.model.script = func(_ context.Context, _ request) (agentloop.CallResult, error) {
			if asked.Add(1) == 1 {
				res := agentloop.CallResult{Fault: agentloop.FaultLength, FinishRaw: "model_context_window_exceeded"}
				res.Step.Usage = agentloop.Usage{Input: 10, Output: 10, CostUSD: limit, Metered: true}
				return res, nil
			}
			return say("ran past the limit"), nil
		}
		r.start("driver", func(c *Config) { c.CostLimit = limit })
		sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
		r.send(sid, "go", "go")
		end := decode[event.TurnEnded](t, r.await(sid, "the overflow turn to end", turnEnded(1)))
		if n := asked.Load(); n != 1 || end.Code != event.CodeCostLimit || end.Usage.CostUSD != limit {
			t.Fatalf("the model was asked %d times; the turn ended %s at $%.2f, want one call and cost_limit at $%d",
				n, end.Code, end.Usage.CostUSD, limit)
		}
	})
	t.Run("queued_compaction", func(t *testing.T) {
		r := newRig(t, rigOptions{lease: time.Minute})
		const prompt = "You code."
		r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft]\n---\n" + prompt + "\n")
		inCall, release := make(chan struct{}), make(chan struct{})
		var replies, summaries atomic.Int32
		sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
		r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
			if req.system != prompt {
				summaries.Add(1)
				evs, err := r.log.Range(ctx, sid, 1, math.MaxInt64)
				if err != nil {
					return agentloop.CallResult{}, err
				}
				if !slices.ContainsFunc(evs, kind(event.KindCancelApplied)) {
					return agentloop.CallResult{}, errors.New("summary started before cancel_applied committed")
				}
				return say("SUMMARY"), nil
			}
			switch replies.Add(1) {
			case 1:
				res := calls(toolCall{"first", "bash", `{"command":"printf x"}`})
				res.Step.Usage.CostUSD = 1
				return res, nil
			case 2:
				close(inCall)
				select {
				case <-release:
				case <-ctx.Done():
					return agentloop.CallResult{}, ctx.Err()
				}
				res := calls(toolCall{"over", "bash", `{"command":"printf ran-after-the-limit"}`})
				res.Step.Usage.CostUSD = 1
				return res, nil
			default:
				return say("done"), nil
			}
		}
		r.start("driver", func(c *Config) { c.CostLimit = limit })
		r.send(sid, "go", "go")
		testwait.Receive(t, "the second model request", inCall)
		if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
			event.CompactRequested{DeliveryID: "compact-during-call", Method: event.MethodSoft}), sessionlog.AppendOpts{}); err != nil {
			t.Fatal(err)
		}
		close(release)
		end := r.await(sid, "the over-limit turn to end", turnEnded(1))
		checkpoint := r.await(sid, "a soft checkpoint answering the compact_requested", func(ev event.Event) bool {
			return ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method == event.MethodSoft
		}).Seq
		var cancels []int64
		for _, ev := range r.events(sid) {
			if ev.Kind == event.KindCancelApplied {
				cancels = append(cancels, ev.Seq)
			}
		}
		if checkpoint == 0 || summaries.Load() != 1 {
			t.Fatalf("want one summary and its checkpoint after cancel_applied, got %d summaries; log %v",
				summaries.Load(), kinds(r.events(sid)))
		}
		if len(cancels) != 0 && checkpoint < cancels[0] {
			t.Errorf("the soft checkpoint at seq %d committed before cancel_applied at seq %d", checkpoint, cancels[0])
		}
		if b := decode[event.TurnEnded](t, end); b.Code != event.CodeCostLimit || len(cancels) != 1 {
			t.Fatalf("the turn ended %s with cancellations at %v, want cost_limit and one cancellation", b.Code, cancels)
		}
	})
	t.Run("fallback_answers_below_limit", func(t *testing.T) {
		r := newRig(t, rigOptions{lease: time.Minute})
		r.agent("coder", "You code.", "fake/m1", "fake/m2")
		r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
			if req.model == "m1" {
				res := agentloop.CallResult{Fault: agentloop.FaultRefusal, FinishRaw: "refusal"}
				res.Step.Usage = agentloop.Usage{Input: 10, Output: 10, CostUSD: limit - 1, Metered: true}
				return res, nil
			}
			return say("answered by the fallback"), nil
		}
		r.start("driver", func(c *Config) { c.CostLimit = limit })
		sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
		r.send(sid, "go", "go")
		end := decode[event.TurnEnded](t, r.await(sid, "the fallback answer to end the turn", turnEnded(1)))
		got := kinds(r.events(sid))
		if end.Code != event.CodeDone || end.Model != "m2" || end.Usage.CostUSD != limit-1 || slices.Contains(got, event.KindCancelApplied) {
			t.Fatalf("the turn ended %s on %s at $%.2f; log %v; want done on m2 at $%d without cancel_applied",
				end.Code, end.Model, end.Usage.CostUSD, got, limit-1)
		}
	})
}

// A model that gives every call the same id still has each call run once: the driver gives each a
// session-unique id before it writes the reply. Control: a driver that keeps the model's ids takes
// turn 2's call for turn 1's, plans nothing, and ends turn 2 with no tool run.
func TestARepeatedModelCallIDRunsEachCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "one" && len(req.results()) == 0 || req.lastUser() == "two" && len(req.results()) == 1 {
			return calls(toolCall{"call_1", "bash", fmt.Sprintf(`{"command":"printf %s"}`, req.lastUser())}), nil
		}
		return say("ran " + req.lastUser()), nil
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "one")
	r.await(sid, "turn 1 to end", turnEnded(1))
	r.send(sid, "d2", "two")
	r.await(sid, "turn 2 to end", turnEnded(2))
	var ids, outputs []string
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindToolPlanned:
			ids = append(ids, decode[event.ToolPlanned](t, ev).CallID)
		case event.KindToolResult:
			outputs = append(outputs, decode[event.ToolResult](t, ev).Result.Content[0].Text)
		}
	}
	if !slices.Equal(ids, []string{"t1s1_call_1", "t2s1_call_1"}) || !slices.Equal(outputs, []string{"one", "two"}) {
		t.Fatalf("the calls planned are %v with outputs %v, want t1s1_call_1 and t2s1_call_1 printing one and two", ids, outputs)
	}
}

var startedSubagent = regexp.MustCompile(`Started the subagent ([0-9a-f-]{36})`)

// A task call gives the child only tools the parent holds, and the recursion limit one below the
// parent's. A call that asks for a tool the parent lacks is refused and makes no child. The child
// is offered only its tools and cannot call another, and its end reaches the parent's log once, as
// an input that wakes the parent, after the child's log marks it published. Control: a driver that
// gives the child a tool its parent lacks fails the test.
func TestChildAuthority(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system == "You work." {
			if len(req.results()) == 0 {
				return calls(toolCall{"w1", "bash", `{"command":"echo the child ran bash"}`}), nil
			}
			return say("the worker is done"), nil
		}
		if strings.Contains(req.userText(), "ended with code") {
			return say("all done"), nil
		}
		switch len(req.results()) {
		case 0:
			return calls(toolCall{"c1", "task", `{"agent":"worker","task":"look around","tools":["read","write"]}`}), nil
		case 1:
			return calls(toolCall{"c2", "task", `{"agent":"worker","task":"look around","tools":["read"]}`}), nil
		}
		return say("waiting for the worker"), nil
	}
	r.start("driver", nil)
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"bash", "read", "task"}, Depth: 2, Workspace: r.ws})
	r.send(parent, "d1", "go")
	childEnd := r.await(parent, "the child's end to reach the parent", func(ev event.Event) bool {
		return ev.Kind == event.KindInput && decode[event.Input](t, ev).Source == event.SourceChildEnd
	})
	r.await(parent, "the parent's turn that took the child's end to end", func(ev event.Event) bool {
		return ev.Kind == event.KindTurnEnded && slices.Contains(decode[event.TurnEnded](t, ev).InputSeqs, childEnd.Seq)
	})
	results := map[string]event.ToolResult{}
	for _, ev := range r.events(parent) {
		if ev.Kind == event.KindToolResult {
			b := decode[event.ToolResult](t, ev)
			results[b.CallID] = b
		}
		if ev.Kind == event.KindToolStarted && decode[event.ToolStarted](t, ev).CallID == "t1s1_c1" {
			t.Error("the refused task committed tool_started before checking its requested authority")
		}
		if ev.Kind == event.KindInput && ev.Seq != childEnd.Seq && decode[event.Input](t, ev).Source == event.SourceChildEnd {
			t.Errorf("a second child end at seq %d", ev.Seq)
		}
	}
	refused, granted := results["t1s1_c1"], results["t1s2_c2"]
	if refused.Status != event.StatusError || !strings.Contains(refused.Result.Content[0].Text, `"write"`) {
		t.Fatalf("the call asking for write got %+v, want an error naming write", refused)
	}
	m := startedSubagent.FindStringSubmatch(granted.Result.Content[0].Text)
	if granted.Status != event.StatusOK || m == nil {
		t.Fatalf("the call asking for read got %+v, want the child's id", granted)
	}
	child := uuid.MustParse(m[1])
	head := r.head(child)
	if head.Spec.Parent == nil || *head.Spec.Parent != parent || head.Spec.Root != r.head(parent).Spec.Root ||
		head.Spec.Depth != 1 || !slices.Equal(head.Spec.Tools, []string{"read"}) || head.Spec.Key != "t1s2_c2" {
		t.Fatalf("the child's row is %+v, want parent %s, the parent's root, depth 1, tools [read], key t1s2_c2", head.Spec, parent)
	}
	if head.Owner != r.head(parent).Owner || !slices.Equal(head.Ancestors, []uuid.UUID{parent}) {
		t.Fatalf("child owner and ancestors: %s, %v; want the parent's owner and [%s]", head.Owner, head.Ancestors, parent)
	}
	task := r.await(child, "the parent's task input", func(ev event.Event) bool {
		return ev.Kind == event.KindInput && decode[event.Input](t, ev).Source == event.SourceParent
	})
	if want := event.SessionActor(parent); task.Actor != want {
		t.Errorf("the task input's actor is %s, want %s", task.Actor, want)
	}
	if want := event.SessionActor(child); childEnd.Actor != want {
		t.Errorf("the child-end input's actor is %s, want %s", childEnd.Actor, want)
	}
	if de := decode[event.Input](t, childEnd); de.DeliveryID != event.ChildEndDeliveryID(child) || !de.Wake {
		t.Fatalf("the child's end is %+v, want delivery %s that wakes", de, event.ChildEndDeliveryID(child))
	}
	for _, req := range r.model.seen() {
		if req.system == "You work." && !slices.Equal(req.tools, []string{"read"}) {
			t.Fatalf("the child was offered %v, want [read]", req.tools)
		}
	}
	var childKinds []event.Kind
	for _, ev := range r.events(child) {
		childKinds = append(childKinds, ev.Kind)
		switch ev.Kind {
		case event.KindToolResult:
			if b := decode[event.ToolResult](t, ev); b.Status != event.StatusError || !strings.Contains(b.Result.Content[0].Text, `no tool "bash"`) {
				t.Errorf("the child's bash call got %+v, want an error: it holds no bash", b)
			}
		case event.KindSessionEnded:
			if b := decode[event.SessionEnded](t, ev); b.Code != event.CodeDone || text(b.FinalMessage) != "the worker is done" {
				t.Errorf("the child ended %+v, want done with its last reply", b)
			}
		case event.KindChildEndPublished:
			if b := decode[event.ChildEndPublished](t, ev); b.Parent != parent || b.DeliveryID != event.ChildEndDeliveryID(child) {
				t.Errorf("the child marked %+v published, want parent %s", b, parent)
			}
		}
	}
	if slices.Contains(childKinds, event.KindToolStarted) || !slices.Contains(childKinds, event.KindChildEndPublished) {
		t.Fatalf("the child's log holds %v, want no tool_started and a child_end_published", childKinds)
	}
}

func TestFullTreeRefusesBothChildrenWithoutWaitingForASlot(t *testing.T) {
	r := newRig(t, rigOptions{maxActiveDescendants: 2})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.")
	r.agent("leaf", "You are a leaf.")
	try, finish := make(chan struct{}), make(chan struct{})
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		switch req.system {
		case "You lead.":
			if len(req.results()) == 0 {
				return calls(
					toolCall{"left", "task", `{"agent":"worker","task":"left"}`},
					toolCall{"right", "task", `{"agent":"worker","task":"right"}`},
				), nil
			}
			return say("waiting for the workers' results"), nil
		case "You work.":
			if len(req.results()) == 0 {
				select {
				case <-try:
					return calls(toolCall{"nested", "task", `{"agent":"leaf","task":"nested"}`}), nil
				case <-ctx.Done():
					return agentloop.CallResult{}, ctx.Err()
				}
			}
			select {
			case <-finish:
				return say("done without a grandchild"), nil
			case <-ctx.Done():
				return agentloop.CallResult{}, ctx.Err()
			}
		default:
			return say("unexpected grandchild"), nil
		}
	}
	r.start("driver", nil)
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"task"}, Depth: 2})
	r.send(parent, "begin", "start two workers")
	r.await(parent, "the parent's first turn to finish", turnEnded(1))
	children, err := r.log.Children(testwait.Context(t), parent)
	if err != nil || len(children) != 2 {
		t.Fatalf("children = %v, %v; want two workers", children, err)
	}
	close(try)
	for _, child := range children {
		ev := r.await(child, "the nested task to return while both slots remain occupied", kind(event.KindToolResult))
		result := decode[event.ToolResult](t, ev)
		if result.Status != event.StatusError || len(result.Result.Content) != 1 ||
			!strings.Contains(result.Result.Content[0].Text, "limit 2") ||
			!strings.Contains(result.Result.Content[0].Text, "2 descendants have work") ||
			!strings.Contains(result.Result.Content[0].Text, "A slot frees when a descendant has no work") {
			t.Fatalf("worker %s got %+v; want the full-tree refusal, current count and how to free a slot", child, result)
		}
	}
	close(finish)
	for _, child := range children {
		r.await(parent, "the worker's completion to reach the parent", func(ev event.Event) bool {
			return ev.Kind == event.KindInput && decode[event.Input](t, ev).DeliveryID == event.ChildEndDeliveryID(child)
		})
	}
}

func TestInputUsedOnlyAfterCommit(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Minute})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.", "fake/worker")
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"task", "confirm_input"}, Depth: 1})
	const task = "confirm the committed input"
	var childCalls, toolRuns atomic.Int32
	var early atomic.Bool
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		switch req.model {
		case "worker":
			childCalls.Add(1)
			children, err := r.log.Children(ctx, parent)
			if err != nil {
				return agentloop.CallResult{}, err
			}
			if len(children) != 1 {
				return agentloop.CallResult{}, fmt.Errorf("the worker request has %d child sessions, want one", len(children))
			}
			evs, err := r.log.Range(ctx, children[0], 1, 1)
			if err != nil {
				return agentloop.CallResult{}, err
			}
			if len(evs) == 0 || evs[0].Kind != event.KindInput {
				early.Store(true)
			}
			if got := req.lastUser(); got != task {
				return agentloop.CallResult{}, fmt.Errorf("the worker got %q, want %q", got, task)
			}
			return calls(toolCall{"confirm", "confirm_input", `{}`}), nil
		default:
			if req.lastUser() == "delegate the work" && len(req.results()) == 0 {
				return calls(toolCall{"child", "task", `{"agent":"worker","task":"` + task + `","tools":["confirm_input"]}`}), nil
			}
			return say("done"), nil
		}
	}
	r.start("driver", nil, WithTools(tools.Tool{
		Name: "confirm_input", Description: "Confirms the task input.",
		Schema: json.RawMessage(`{"type":"object","properties":{}}`), Placement: event.PlacementDriver, EndsTurn: true,
		Run: func(context.Context, json.RawMessage) (event.CallToolResult, error) {
			toolRuns.Add(1)
			return event.TextResult("confirmed", false), nil
		},
	}))
	ctx := testwait.Context(t)
	dsn, err := testdb.DatabaseURL(r.dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for _, stmt := range []string{
		`create function hold_task_input_commit() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(41903);
			return null;
		end;
		$$`,
		`create constraint trigger hold_task_input_commit after insert on events
			deferrable initially deferred for each row
			when (new.kind = 'input' and new.body->>'source' = 'parent')
			execute function hold_task_input_commit()`,
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			t.Fatalf("install the task input commit barrier: %v", err)
		}
	}
	if _, err := conn.Exec(ctx, "select pg_advisory_lock(41903)"); err != nil {
		t.Fatal(err)
	}
	r.send(parent, "k3-delegate", "delegate the work")
	testwait.Eventually(t, "the child's input COMMIT to wait on the advisory lock", func() bool {
		var pid int32
		err := conn.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and lower(query) = 'commit'
			and pg_backend_pid() = any(pg_blocking_pids(pid))`).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return true
	})
	if children, err := r.log.Children(ctx, parent); err != nil || len(children) != 0 {
		t.Fatalf("a child became visible before the transaction with its first task committed: %v (%v)", children, err)
	}
	if childCalls.Load() != 0 || toolRuns.Load() != 0 {
		t.Fatal("an input was used before its commit")
	}
	var unlocked bool
	if err := conn.QueryRow(ctx, "select pg_advisory_unlock(41903)").Scan(&unlocked); err != nil || !unlocked {
		t.Fatalf("release the task input commit: unlocked=%t, err=%v", unlocked, err)
	}
	testwait.Eventually(t, "the child to be visible after the task input commits", func() bool {
		children, err := r.log.Children(ctx, parent)
		return err == nil && len(children) == 1
	})
	child := onlyChild(t, r, parent)
	input := r.await(child, "the child's task input to commit", kind(event.KindInput))
	start := decode[event.TurnStarted](t, r.await(child, "the child's turn to start", kind(event.KindTurnStarted)))
	if !slices.Equal(start.InputSeqs, []int64{input.Seq}) {
		t.Fatalf("the child started with inputs %v, want only the committed task at %d", start.InputSeqs, input.Seq)
	}
	r.await(child, "the child's tool start to commit", kind(event.KindToolStarted))
	end := decode[event.TurnEnded](t, r.await(child, "the child's turn to end", turnEnded(1)))
	if early.Load() {
		t.Fatal("an input was used before its commit")
	}
	if models, runs := childCalls.Load(), toolRuns.Load(); models != 1 || runs != 1 || end.Code != event.CodeDone {
		t.Fatalf("the child made %d model requests and %d tool runs and ended %q, want one of each and done", models, runs, end.Code)
	}
}

func TestChildrenInheritASharedWorkspace(t *testing.T) {
	t.Parallel()
	const operator = "op@example.com"
	r := newRig(t, rigOptions{lease: 2 * time.Second, operators: []string{operator}})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system == "You lead." && len(req.results()) == 0 && !strings.Contains(req.userText(), "ended with code") {
			return calls(toolCall{"child", "task", `{"agent":"worker","task":"inspect the workspace"}`}), nil
		}
		return say("done"), nil
	}
	ctx := testwait.Context(t)
	owners := []event.Actor{event.Person("alice@example.com"), event.Person(operator)}
	parents := make([]uuid.UUID, len(owners))
	for i, owner := range owners {
		var err error
		parents[i], err = r.log.Create(ctx, owner, sessionlog.SessionSpec{
			Agent: "lead", Tools: []string{"task"}, Depth: 1, Workspace: r.ws,
		})
		if err != nil {
			t.Fatalf("open the overlapping workspace as %s: %v", owner, err)
		}
	}
	r.start("driver", nil)
	for i, parent := range parents {
		t.Run(owners[i].ID, func(t *testing.T) {
			r.sendAs(parent, owners[i], "task", "start a child")
			answer := r.await(parent, "the task call's result", kind(event.KindToolResult))
			result := decode[event.ToolResult](t, answer)
			if result.Status != event.StatusOK || result.Result.IsError {
				t.Fatalf("task answered %+v, want a child in the parent's shared workspace", result)
			}
			child := onlyChild(t, r, parent)
			if ws := r.head(child).Spec.Workspace; ws == nil || *ws != *r.ws {
				t.Fatalf("child workspace = %+v, want %+v", ws, r.ws)
			}
			r.await(child, "the child to start a turn in the inherited workspace", kind(event.KindTurnStarted))
		})
	}
}

// Returning ErrForbidden as an ordinary session error leaves the task started without a
// result. Recovery then reports may_have_run instead of delivering the refusal to the model.
func TestChildWorkspaceConflictIsARefusal(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) == 0 {
			return calls(toolCall{"child", "task", `{"agent":"worker","task":"inspect the workspace"}`}), nil
		}
		return say("continued after the refusal"), nil
	}
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"task"}, Depth: 1, Workspace: r.ws})

	loading, moved := make(chan struct{}), make(chan struct{})
	var pause sync.Once
	r.start("driver", func(c *Config) {
		load := c.Agents
		c.Agents = func(name string) (agentdef.Definition, error) {
			if name == "worker" {
				pause.Do(func() {
					close(loading)
					select {
					case <-moved:
					case <-t.Context().Done():
					}
				})
			}
			return load(name)
		}
	})
	r.send(parent, "task", "start a child")
	testwait.Receive(t, "the child definition load to start", loading)
	plan := r.await(parent, "the task call to be planned", kind(event.KindToolPlanned))
	ctx := testwait.Context(t)
	change := mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{
		DeliveryID: "move-parent", Reason: event.WorkspacePause,
		Workspace: &event.WorkspaceRef{ExecutorID: r.ws.ExecutorID, Dir: t.TempDir()},
	})
	moveSeq, dup, err := r.log.AppendInput(ctx, parent, testOwner, change, sessionlog.AppendOpts{})
	if err != nil || dup || moveSeq <= plan.Seq {
		t.Fatalf("move the parent's workspace after task plan at seq %d: seq %d, dup %t, err %v", plan.Seq, moveSeq, dup, err)
	}
	other, err := r.log.Create(ctx, event.Person("other@example.com"), sessionlog.SessionSpec{Agent: "lead", Workspace: r.ws})
	if err != nil {
		t.Fatalf("claim the old workspace as another owner: %v", err)
	}
	close(moved)
	start := r.await(parent, "the task call to start after validation", kind(event.KindToolStarted))
	if start.Seq <= moveSeq {
		t.Fatalf("task started at %d while its agent was still being validated; moved at %d", start.Seq, moveSeq)
	}

	want := "is in use by session " + other.String() + " of another owner"
	answer := r.await(parent, "the task call's result", kind(event.KindToolResult))
	result := decode[event.ToolResult](t, answer)
	callID := decode[event.ToolStarted](t, start).CallID
	if answer.Seq <= moveSeq || result.CallID != callID || result.Status != event.StatusError || !result.Refused ||
		!result.Result.IsError || len(result.Result.Content) != 1 || !strings.Contains(result.Result.Content[0].Text, want) {
		t.Fatalf("task %s answered %+v at seq %d, want an error containing %q after the move at seq %d", callID, result, answer.Seq, want, moveSeq)
	}
	end := r.await(parent, "the parent's turn to end after the refusal", turnEnded(1))
	if code := decode[event.TurnEnded](t, end).Code; code != event.CodeDone || answer.Epoch != start.Epoch || end.Epoch != start.Epoch {
		t.Fatalf("the parent ended %s under epochs %d, %d, %d; want done without losing the lease", code, start.Epoch, answer.Epoch, end.Epoch)
	}
	requests := r.model.seen()
	if len(requests) != 2 {
		t.Fatalf("the model received %d requests, want one before and one after the refusal", len(requests))
	}
	if results := requests[1].results(); len(results) != 1 || !results[0].isError || !strings.Contains(results[0].text, want) {
		t.Fatalf("the model received results %+v, want the workspace refusal %q", results, want)
	}
	if children, err := r.log.Children(ctx, parent); err != nil || len(children) != 0 {
		t.Fatalf("the refused task created children %v (%v), want none", children, err)
	}
}

func TestWindowDefinitionRechecksWorkspaceWhenActivated(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, _ request) (agentloop.CallResult, error) {
		return say("answered"), nil
	}
	dst := t.TempDir()
	var armed atomic.Bool
	loading, moved := make(chan struct{}), make(chan struct{})
	var pause sync.Once
	r.start("driver", func(c *Config) {
		load := c.Agents
		c.Agents = func(name string) (agentdef.Definition, error) {
			def, err := load(name)
			if armed.Load() {
				pause.Do(func() {
					close(loading)
					select {
					case <-moved:
					case <-t.Context().Done():
					}
				})
				def.Path = filepath.Join(dst, "coder.md")
			}
			return def, err
		}
	}, WithCompactionMethods(compact.NewNewWindow()))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Workspace: r.ws})
	r.send(sid, "d1", "first")
	r.await(sid, "turn 1 to end", turnEnded(1))
	armed.Store(true)
	ctx := testwait.Context(t)
	request := mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "compact", Method: event.MethodNewWindow})
	if _, _, err := r.log.AppendInput(ctx, sid, testOwner, request, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the candidate definition load", loading)
	epoch := r.head(sid).Epoch
	change := mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{
		DeliveryID: "move", Reason: event.WorkspacePause,
		Workspace: &event.WorkspaceRef{ExecutorID: r.ws.ExecutorID, Dir: dst},
	})
	if _, _, err := r.log.AppendInput(ctx, sid, testOwner, change, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	r.send(sid, "d2", "second")
	close(moved)
	checkpoint := r.await(sid, "the replacement checkpoint", func(ev event.Event) bool {
		return ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method != event.MethodOpen
	})
	if cp := decode[event.Checkpoint](t, checkpoint); checkpoint.Epoch != epoch ||
		cp.Definition == nil || cp.Definition.Origin != filepath.Join(dst, "coder.md") {
		t.Fatalf("workspace move lost or changed the replacement checkpoint: epoch=%d want=%d, definition=%+v",
			checkpoint.Epoch, epoch, cp.Definition)
	}
	r.await(sid, "turn 2 to end", turnEnded(2))
	if seen := r.model.seen(); len(seen) != 1 {
		t.Fatalf("turn 2 called the model with a definition inside the workspace: %d requests, want 1", len(seen))
	}
}

func TestCompiledInToolExecutionErrorsDoNotCountAsRefusals(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	const name, args = "fail_after_running", `{"input":"same"}`
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) < 3 {
			return calls(toolCall{"run", name, args}), nil
		}
		return say("the tool ran and returned errors"), nil
	}
	var runs atomic.Int32
	_, stop := r.start("driver", nil, WithTools(tools.Tool{
		Name: name, Description: "Returns an error after running.",
		Schema: json.RawMessage(`{"type":"object","properties":{"input":{"type":"string"}}}`), Placement: event.PlacementDriver,
		Run: func(_ context.Context, got json.RawMessage) (event.CallToolResult, error) {
			var compact bytes.Buffer
			if err := json.Compact(&compact, got); err != nil {
				return event.CallToolResult{}, err
			}
			return event.TextResult(fmt.Sprintf("execution %d got %s", runs.Add(1), compact.String()), true), nil
		},
	}))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{name}})
	r.send(sid, "run-errors", "run the same tool three times")
	end := r.await(sid, "the turn to end", turnEnded(1))
	testwait.Eventually(t, "the driver to release the finished session", func() bool {
		return r.head(sid).LeaseOwner == ""
	})
	stop()
	if code := decode[event.TurnEnded](t, end).Code; code != event.CodeDone {
		t.Fatalf("execution errors ended the turn with %s, want done", code)
	}
	if n := runs.Load(); n != 3 {
		t.Fatalf("compiled-in tool ran %d times, want 3", n)
	}
	started := make(map[string]bool)
	var results int
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindToolStarted:
			started[decode[event.ToolStarted](t, ev).CallID] = true
		case event.KindToolResult:
			results++
			b := decode[event.ToolResult](t, ev)
			want := fmt.Sprintf("execution %d got %s", results, args)
			if !started[b.CallID] || b.Status != event.StatusError || b.Refused || !b.Result.IsError ||
				len(b.Result.Content) != 1 || b.Result.Content[0].Text != want {
				t.Fatalf("stored result %d = %+v, want a started call's execution error %q, not a refusal", results, b, want)
			}
		}
	}
	if len(started) != 3 || results != 3 {
		t.Fatalf("stored %d starts and %d results, want 3 of each", len(started), results)
	}
	if requests := r.model.seen(); len(requests) != 4 || len(requests[3].results()) != 3 {
		t.Fatalf("the model got %d requests, want 4 with all 3 results in the last", len(requests))
	}
}

func TestRefusedLoopSurvivesDriverTakeover(t *testing.T) {
	t.Run("tail", func(t *testing.T) { testRefusedLoopTakeover(t, false) })
	t.Run("checkpoint", func(t *testing.T) { testRefusedLoopTakeover(t, true) })
}

func testRefusedLoopTakeover(t *testing.T, checkpoint bool) {
	t.Helper()
	r := newRig(t, rigOptions{lease: time.Minute})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [shake]\n---\nYou code.\n")
	args := fmt.Sprintf(`{"agent":"coder","task":"inspect files","tools":[%q]}`, strings.Repeat("unavailable", 200))
	interrupted := int32(3)
	if checkpoint {
		interrupted++
	}
	beforeThird := make(chan struct{})
	var requests atomic.Int32
	r.model.script = func(ctx context.Context, _ request) (agentloop.CallResult, error) {
		n := requests.Add(1)
		switch {
		case n <= 2 || n == interrupted+1:
			return calls(toolCall{"child", "task", args}), nil
		case checkpoint && n == 3:
			return agentloop.CallResult{Fault: agentloop.FaultLength, FinishRaw: "model_context_window_exceeded"}, nil
		case n == interrupted:
			close(beforeThird)
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		default:
			return say("unexpected request after the third refusal"), nil
		}
	}
	_, stopFirst := r.start("first", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"task"}, Depth: 1})
	r.send(sid, "refusals", "request a child with an unavailable tool")
	testwait.Receive(t, "the first driver's interruptible model request", beforeThird)
	first := r.head(sid)
	if first.LeaseOwner != "first" || first.OpenTurn != 1 {
		t.Fatalf("first lease belongs to %q with turn %d open, want first with turn 1 open", first.LeaseOwner, first.OpenTurn)
	}
	var before []event.Event
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindToolResult {
			before = append(before, ev)
		}
	}
	if len(before) != 2 {
		t.Fatalf("first driver wrote %d tool results before takeover, want 2", len(before))
	}
	stopFirst()
	snap, err := r.log.Load(testwait.Context(t), sid)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Checkpoint == nil {
		t.Fatal("no checkpoint to resume")
	}
	cp := decode[event.Checkpoint](t, *snap.Checkpoint)
	if checkpoint {
		if cp.Method != event.MethodShake || cp.CoversToSeq < before[0].Seq || cp.CoversToSeq >= before[1].Seq || cp.Turn == nil ||
			cp.Turn.Refusal.Count != 1 {
			t.Fatalf("checkpoint method %s covers through %d with turn %+v; want shake covering the first refusal at %d, with a streak of one, and not the second at %d",
				cp.Method, cp.CoversToSeq, cp.Turn, before[0].Seq, before[1].Seq)
		}
		var tail []int64
		for _, ev := range snap.Tail {
			if ev.Kind == event.KindToolResult {
				tail = append(tail, ev.Seq)
			}
		}
		if !slices.Equal(tail, []int64{before[1].Seq}) {
			t.Fatalf("the replay tail holds the refusals at %v; want only the second, at %d", tail, before[1].Seq)
		}
	} else if cp.CoversToSeq >= before[0].Seq {
		t.Fatalf("checkpoint covers through %d, want both refusals in the tail starting at %d", cp.CoversToSeq, before[0].Seq)
	}
	_, stopSecond := r.start("second", nil)
	end := r.await(sid, "the resumed turn to end", turnEnded(1))
	testwait.Eventually(t, "the second driver to release the finished session", func() bool {
		return r.head(sid).LeaseOwner == ""
	})
	stopSecond()
	if code := decode[event.TurnEnded](t, end).Code; code != event.CodeRefusedLoop || end.Epoch <= first.Epoch {
		t.Fatalf("turn ended with %s at epoch %d, want refused_loop at an epoch newer than %d", code, end.Epoch, first.Epoch)
	}
	var results int
	for _, ev := range r.events(sid) {
		if ev.Kind != event.KindToolResult {
			continue
		}
		results++
		wantEpoch := first.Epoch
		if results == 3 {
			wantEpoch = end.Epoch
		}
		b := decode[event.ToolResult](t, ev)
		if ev.Epoch != wantEpoch || !b.Refused || b.Status != event.StatusError || !b.Result.IsError {
			t.Fatalf("result %d = %+v at epoch %d, want a refusal at epoch %d", results, b, ev.Epoch, wantEpoch)
		}
	}
	if n := requests.Load(); results != 3 || n != interrupted+1 {
		t.Fatalf("got %d refusals and %d model requests; want 3 refusals and %d requests including the interrupted request", results, n, interrupted+1)
	}
}

func onlyChild(t *testing.T, r *rig, parent uuid.UUID) uuid.UUID {
	t.Helper()
	children, err := r.log.Children(testwait.Context(t), parent)
	if err != nil || len(children) != 1 {
		t.Fatalf("parent %s has children %v (%v), want exactly one", parent, children, err)
	}
	return children[0]
}

func TestRecursionLimit(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.")
	r.agent("grandchild", "You are the grandchild.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) == 0 && !strings.Contains(req.userText(), "ended with code") {
			switch req.system {
			case "You lead.":
				return calls(toolCall{"child", "task", `{"agent":"worker","task":"try to start a grandchild"}`}), nil
			case "You work.":
				return calls(toolCall{"grandchild", "task", `{"agent":"grandchild","task":"say hello"}`}), nil
			}
		}
		return say("done"), nil
	}
	r.start("driver", nil)
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"task"}, Depth: 1})
	r.send(parent, "task", "start a child")
	r.await(parent, "the parent's turn to end", turnEnded(1))
	child := onlyChild(t, r, parent)
	if depth := r.head(child).Spec.Depth; depth != 0 {
		t.Fatalf("child recursion limit = %d, want 0", depth)
	}
	const refusal = "this session's recursion limit allows no subagent"
	result := decode[event.ToolResult](t, r.await(child, "the driver's answer to the depth-zero child's task", kind(event.KindToolResult)))
	if result.Status != event.StatusError || !result.Result.IsError || len(result.Result.Content) == 0 ||
		!strings.Contains(result.Result.Content[0].Text, refusal) {
		t.Fatalf("the depth-zero child's task answered %+v, want a refusal explaining its recursion limit: %q", result, refusal)
	}
	end := r.await(child, "the child's turn to end", turnEnded(1))
	if got := decode[event.TurnEnded](t, end).Code; got != event.CodeDone {
		t.Errorf("the child ended %s, want done after the refused call", got)
	}
	grandchildren, err := r.log.Children(testwait.Context(t), child)
	if err != nil || len(grandchildren) != 0 {
		t.Fatalf("the depth-zero child started grandchildren %v (%v), want none", grandchildren, err)
	}
}

func TestChildWorkspaceAndEnv(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("lead", "You lead.")
	const childOnly = "LEGION_CHILD_ONLY_FIXTURE"
	r.agents["worker"] = []byte("---\nname: worker\nmodel: [fake/m1]\nenv:\n  " + childOnly + ": from-child-definition\n---\nYou work.\n")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) == 0 && !strings.Contains(req.userText(), "ended with code") {
			switch req.system {
			case "You lead.":
				return calls(toolCall{"child", "task", `{"agent":"worker","task":"print the environment"}`}), nil
			case "You work.":
				return calls(toolCall{"env", "bash", `{"command":"env"}`}), nil
			}
		}
		return say("done"), nil
	}
	r.start("driver", nil)
	const key, value = "LEGION_CHILD_FIXTURE", "from-parent"
	parent := r.session(sessionlog.SessionSpec{
		Agent: "lead", Tools: []string{"task", "bash"}, Depth: 1, Workspace: r.ws,
		Env: map[string]string{key: value},
	})
	r.send(parent, "task", "start the environment probe")
	r.await(parent, "the parent's turn to end", turnEnded(1))
	child := onlyChild(t, r, parent)
	spec := r.head(child).Spec
	if spec.Workspace == nil || *spec.Workspace != *r.ws {
		t.Fatalf("child workspace = %+v, want %+v", spec.Workspace, r.ws)
	}
	result := decode[event.ToolResult](t, r.await(child, "the child's env call to finish", kind(event.KindToolResult)))
	if result.Status != event.StatusOK || result.Result.IsError {
		t.Fatalf("the child's env call answered %+v, want success", result)
	}
	gotParentEnv := false
	for _, part := range result.Result.Content {
		for line := range strings.SplitSeq(part.Text, "\n") {
			if strings.HasPrefix(line, childOnly+"=") {
				t.Fatalf("the child's tool received the definition-only credential %s", childOnly)
			}
			gotParentEnv = gotParentEnv || line == key+"="+value
		}
	}
	if want := r.head(parent).Spec.Env; !maps.Equal(spec.Env, want) {
		t.Fatalf("child environment = %v, want %v", spec.Env, want)
	}
	if !gotParentEnv {
		t.Fatalf("the child's env output did not contain %s=%s: %+v", key, value, result.Result.Content)
	}
}

func TestChildSharesBudget(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		var reply agentloop.CallResult
		switch {
		case req.system == "You lead." && len(req.results()) == 0 && !strings.Contains(req.userText(), "ended with code"):
			reply = calls(toolCall{"child", "task", `{"agent":"worker","task":"run until your turn's cost limit"}`})
		case len(req.results()) < 2:
			reply = calls(toolCall{"note", "notes", `{"text":"continue"}`})
		default:
			reply = say("made a third model call")
		}
		reply.Step.Usage.CostUSD = 0.06
		return reply, nil
	}
	const limit, twoCalls = 0.10, 0.12
	r.start("driver", func(c *Config) { c.CostLimit = limit })
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"task", "notes"}, Depth: 1})
	r.send(parent, "task", "start a child and continue")
	parentEnd := decode[event.TurnEnded](t, r.await(parent, "the parent's turn to end", turnEnded(1)))
	if parentEnd.Code != event.CodeCostLimit || parentEnd.Usage.CostUSD != twoCalls {
		t.Fatalf("parent ended %s at $%.2f, want cost_limit after two calls costing $%.2f", parentEnd.Code, parentEnd.Usage.CostUSD, twoCalls)
	}
	child := onlyChild(t, r, parent)
	childEnd := decode[event.TurnEnded](t, r.await(child, "the child's turn to end", turnEnded(1)))
	if childEnd.Code != event.CodeCostLimit || childEnd.Usage.CostUSD != parentEnd.Usage.CostUSD {
		t.Fatalf("child ended %s at $%.2f, want cost_limit after two calls under the parent's $%.2f cap", childEnd.Code, childEnd.Usage.CostUSD, limit)
	}
}

func TestChildSpendsFromTheParentDailyBudget(t *testing.T) {
	for _, fork := range []bool{false, true} {
		t.Run(fmt.Sprintf("fork=%t", fork), func(t *testing.T) {
			r := newRig(t, rigOptions{})
			r.agent("lead", "You lead.")
			r.agent("worker", "You work.")
			ctx := testwait.Context(t)
			const key = "tree:shared"
			db, err := pgxpool.New(ctx, r.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(ctx, `insert into budget_spend values ($1, (clock_timestamp() at time zone 'UTC')::date, 49)`, key); err != nil {
				t.Fatal(err)
			}
			var childCalls atomic.Int32
			r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
				switch req.lastUser() {
				case "start":
					if len(req.results()) != 0 {
						return say("finished"), nil
					}
					args := `{"agent":"worker","task":"charge once"}`
					if fork {
						args = `{"fork":true,"task":"charge once"}`
					}
					return calls(toolCall{"task-charge", "task", args}), nil
				case "charge once":
					childCalls.Add(1)
					out := say("charged")
					out.Step.Usage.CostUSD = 1
					return out, nil
				default:
					return say("finished"), nil
				}
			}
			r.start("budget", func(c *Config) {
				r.priceSyntheticModels(&c.Deployment)
				c.Budgets = DailyBudgets{{KeyPrefix: "tree:", DailyUSD: 50}}
			})
			parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"task"}, BudgetKey: key, Depth: 1})
			r.send(parent, "start", "start")
			r.await(parent, "the task result", func(e event.Event) bool { return e.Kind == event.KindToolResult })
			child := onlyChild(t, r, parent)
			r.await(child, "the child to charge its reply", func(e event.Event) bool { return e.Kind == event.KindTurnEnded })
			if spec := r.head(child).Spec; spec.BudgetKey != key || (spec.Fork != nil) != fork {
				t.Fatalf("child key %q, fork %v; want %q, fork=%t", spec.BudgetKey, spec.Fork, key, fork)
			}
			if spent, err := r.log.Spend(ctx, key, time.Now()); err != nil || spent != 50 || childCalls.Load() != 1 {
				t.Fatalf("spent = %v, child calls = %d, error = %v; want $50 after one child call", spent, childCalls.Load(), err)
			}
			r.await(parent, "the initial parent turn to end", turnEnded(1))
			before := len(r.model.seen())
			input := r.send(parent, "limit", "this input must not call the provider")
			last := decode[event.TurnEnded](t, r.await(parent, "the budget to stop a later turn", func(e event.Event) bool {
				if e.Kind != event.KindTurnEnded {
					return false
				}
				b := decode[event.TurnEnded](t, e)
				return slices.Contains(b.InputSeqs, input)
			}))
			if last.Code != event.CodeCostLimit || last.Limit != "budget" || len(r.model.seen()) != before {
				t.Fatalf("limit=%q, requests before=%d after=%d", last.Limit, before, len(r.model.seen()))
			}
		})
	}
}

// Closing a parent while two children run ends both: the parent's end asks each to close, which
// stops the model call each waits on, and each child marks its end published although its ended
// parent refuses the end as input. Nothing is owed afterwards, so no session is taken again.
// Control: a driver that keeps retrying the end's append on ErrEnded never marks it published, and
// the test fails.
func TestClosingAParentEndsItsRunningChildren(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.")
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.system == "You work." {
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		}
		if len(req.results()) == 0 {
			return calls(toolCall{"c1", "task", `{"agent":"worker","task":"wait"}`}, toolCall{"c2", "task", `{"agent":"worker","task":"wait"}`}), nil
		}
		return say("both started"), nil
	}
	d, stop := r.start("driver", nil)
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"task"}})
	r.send(parent, "d1", "start two")
	r.await(parent, "turn 1 to end", turnEnded(1))
	testwait.Eventually(t, "both children to call their model", func() bool {
		n := 0
		for _, req := range r.model.seen() {
			if req.system == "You work." {
				n++
			}
		}
		return n == 2
	})
	if _, _, err := r.log.AppendInput(testwait.Context(t), parent, testOwner, mustEvent(t, event.KindCloseRequested, event.AuthorGateway,
		event.CloseRequested{DeliveryID: "close-1", Reason: "the test closes it"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	r.await(parent, "the parent to end", kind(event.KindSessionEnded))
	children, err := r.log.Children(testwait.Context(t), parent)
	if err != nil || len(children) != 2 {
		t.Fatalf("the parent has children %v, %v; want 2", children, err)
	}
	for _, child := range children {
		closeReq := r.await(child, "the parent's request to close the child", kind(event.KindCloseRequested))
		if want := event.SessionActor(parent); closeReq.Actor != want {
			t.Errorf("child %s close actor is %s, want %s", child, closeReq.Actor, want)
		}
		r.await(child, "child "+child.String()+" to mark its end published", kind(event.KindChildEndPublished))
		if b := decode[event.SessionEnded](t, r.await(child, "child "+child.String()+" to end", kind(event.KindSessionEnded))); b.Code != event.CodeClosed {
			t.Errorf("child %s ended %s, want closed", child, b.Code)
		}
		r.awaitRelease(child)
	}
	for _, ev := range r.events(parent) {
		if ev.Kind == event.KindInput && decode[event.Input](t, ev).Source == event.SourceChildEnd {
			t.Errorf("the ended parent took a child's end at seq %d", ev.Seq)
		}
	}
	r.awaitRelease(parent)
	testwait.Eventually(t, "the driver to let every session go", func() bool { return d.Held() == 0 })
	stop()

	pending := r.session(sessionlog.SessionSpec{Agent: "lead"})
	r.send(pending, "probe", "leave this turn pending")
	marker := r.session(sessionlog.SessionSpec{Agent: "lead"})
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	wakes, err := r.log.Wake(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := r.log.AppendInput(ctx, marker, testOwner, mustEvent(t, event.KindInput, event.AuthorGateway,
		event.Input{DeliveryID: "sweep-done", Source: event.SourceACP, Items: []event.Item{event.Text(event.RoleUser, "quiet marker")}}),
		sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	sawPending := false
	for {
		n := testwait.Receive(t, "the initial sweep followed by the quiet commit notice", wakes)
		switch {
		case n.Session == pending && n.Seq == 0:
			sawPending = true
		case n.Session == marker && n.Seq == 0:
		case n.Session == marker && n.Seq == seq:
			if !sawPending {
				t.Fatalf("the initial sweep did not find the pending session %s", pending)
			}
			return
		default:
			t.Fatalf("the wake stream yielded %v before the quiet marker; want only the pending session %s", n, pending)
		}
	}
}

// The notes tool writes a doc_revision fenced by the lease, and a soft compaction asked for by a
// client carries the latest revision and a summary into the next window: a driver that resumes the
// session from that checkpoint opens its next request with them, and with none of the covered
// exchange, and goes on with turn 2 from the checkpoint's core state. The checkpoint covers up to
// the notes call's result, which the final reply's request held; that reply and turn 1's end follow
// it. The model's window is small, so soft keeps no tail and summarizes the exchange. Workspace
// tools stay in the window's tool array, but the provider is told they are unavailable and the
// driver refuses one the model tries before a workspace is attached.
func TestTheNotesSurviveASoftCompaction(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("planner", "You plan.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system != "You plan." {
			return say("SUMMARY: the planner saved its plan"), nil
		}
		switch req.lastUser() {
		case "plan":
			if len(req.results()) == 0 {
				return calls(toolCall{"before-attach", "bash", `{"command":"echo should-not-run"}`},
					toolCall{"n1", "notes", `{"text":"the plan: A then B"}`}), nil
			}
			return say("noted"), nil
		}
		return say("continuing"), nil
	}
	withToolChanges := func(c *Config) {
		p := c.Deployment.Providers["fake"]
		p.Models = map[string]agentdef.ModelEntry{"m1": {ContextWindow: 8000, ToolChanges: true}}
		c.Deployment.Providers["fake"] = p
	}
	_, stop := r.start("first", withToolChanges)
	sid := r.session(sessionlog.SessionSpec{Agent: "planner"})
	r.send(sid, "d1", "plan")
	ended := r.await(sid, "turn 1 to end", turnEnded(1))
	first := r.model.seen()
	if len(first) != 2 || !slices.Contains(first[0].tools, "bash") || !slices.Equal(first[0].tools, first[1].tools) {
		t.Fatalf("workspace-free requests must keep the same tool array including Bash: %+v", first)
	}
	if changes := first[0].toolChanges; len(changes) != 1 || !slices.Equal(changes[0].Allowed, []string{"task", "notes", "history"}) {
		t.Fatalf("workspace-free request has tool changes %+v; want workspace tools withdrawn", changes)
	}
	if results := first[1].results(); len(results) != 2 || !results[0].isError ||
		!strings.Contains(results[0].text, "No workspace is attached") {
		t.Fatalf("workspace-free Bash call was not refused: %+v", results)
	}
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "c1", Method: event.MethodSoft}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	cpEvent := r.await(sid, "the soft checkpoint", func(ev event.Event) bool {
		return ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method == event.MethodSoft
	})
	stop()
	doc := r.await(sid, "the notes revision", kind(event.KindDocRevision))
	if b := decode[event.DocRevision](t, doc); b.Doc != event.DocNotes || b.Text != "the plan: A then B" || doc.Author != event.AuthorDriver || doc.Epoch != ended.Epoch {
		t.Fatalf("the revision is %+v by %s at epoch %d, want the notes by the driver at %d", b, doc.Author, doc.Epoch, ended.Epoch)
	}
	cp := decode[event.Checkpoint](t, cpEvent)
	read := r.await(sid, "the notes call's result", func(ev event.Event) bool {
		return ev.Kind == event.KindToolResult && decode[event.ToolResult](t, ev).CallID == "t1s1_n1"
	})
	var opening strings.Builder
	for _, item := range cp.WindowItems {
		for _, p := range item.Content {
			opening.WriteString(p.Text + "\n")
		}
	}
	if cp.CoversToSeq != read.Seq || !strings.Contains(opening.String(), "SUMMARY: the planner saved its plan") ||
		!strings.Contains(opening.String(), "the plan: A then B") {
		t.Fatalf("the checkpoint covers seq %d with %q, want the notes call's result at %d, the summary and the notes", cp.CoversToSeq, opening.String(), read.Seq)
	}
	state, err := core.Init(cp.CoreStateVersion, cp.CoreState)
	if err != nil || state.Turn != 1 || state.Phase != core.Running || state.Seq != read.Seq {
		t.Fatalf("the checkpoint's core state is %+v, %v; want turn 1 running at the result's seq %d", state, err, read.Seq)
	}
	r.start("second", withToolChanges)
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindWorkspaceSet,
		event.AuthorGateway, event.WorkspaceSet{DeliveryID: "attach-after-notes", Workspace: r.ws}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	r.send(sid, "d2", "next")
	r.await(sid, "turn 2 to end", turnEnded(2))
	seen := r.model.seen()
	last := seen[len(seen)-1]
	if !slices.Equal(last.tools, first[0].tools) || !strings.Contains(last.userText(), "A workspace is attached") {
		t.Fatalf("attachment changed the tool array or gave no notice: tools=%v, user=%q", last.tools, last.userText())
	}
	if text := last.userText(); !strings.Contains(text, "the plan: A then B") || !strings.Contains(text, "SUMMARY") || !strings.Contains(text, "next") {
		t.Fatalf("turn 2's request holds the user text %q, want the summary, the notes and the new input", text)
	}
	if len(last.results()) != 0 {
		t.Fatalf("turn 2's request holds the covered results %+v", last.results())
	}
}

type stalledRenewals struct {
	*sessionlog.PG
	epoch   int64
	failing *atomic.Bool
}

func (l stalledRenewals) Renew(ctx context.Context, held ...sessionlog.Held) ([]uuid.UUID, error) {
	if l.failing.Load() && slices.ContainsFunc(held, func(h sessionlog.Held) bool { return h.Epoch == l.epoch }) {
		return nil, errors.New("the database is out of reach")
	}
	return l.PG.Renew(ctx, held...)
}

func pausedClock(c *Config) {
	c.Clock, c.Renew, c.Stop = clocktest.New(time.Now()), 100*time.Millisecond, 500*time.Millisecond
}

// A driver whose renewals fail stops after Stop without one: it lets the session go while the tool
// still runs, writes nothing more under its epoch, and keeps the lease until it expires, so the
// turn goes on under a new epoch only after the lease's length. Control: a driver that ignores
// failed renewals goes on under the first epoch and writes the next model reply under it.
func TestADriverStopsAfterStopWithoutARenewal(t *testing.T) {
	t.Parallel()
	const lease = 3 * time.Second
	r := newRig(t, rigOptions{lease: lease})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) > 0 {
			return say("done"), nil
		}
		return calls(toolCall{"call_1", "bash", `{"command":"sleep 1.5; printf ok"}`}), nil
	}
	failing := &atomic.Bool{}
	d, _ := r.start("stalled", func(c *Config) {
		c.Log = stalledRenewals{PG: r.log, epoch: 1, failing: failing}
		c.Renew, c.Stop = 100*time.Millisecond, 400*time.Millisecond
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "go")
	started := r.await(sid, "the tool to start", kind(event.KindToolStarted))
	if started.Epoch != 1 {
		t.Fatalf("the tool started under epoch %d, want 1", started.Epoch)
	}
	failing.Store(true)
	testwait.Eventually(t, "the driver to stop", func() bool { return d.Held() == 0 })
	if slices.Contains(kinds(r.events(sid)), event.KindToolResult) {
		t.Fatal("the tool ended before the driver stopped: the test proves nothing")
	}
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	result := r.await(sid, "the tool's result", kind(event.KindToolResult))
	for _, ev := range r.events(sid) {
		if ev.Author == event.AuthorDriver && ev.Epoch == 1 && ev.Seq > result.Seq {
			t.Errorf("the stopped driver wrote seq %d (%s) under epoch 1", ev.Seq, ev.Kind)
		}
	}
	if end.Epoch < 2 || end.At.Sub(started.At) < lease-time.Second {
		t.Fatalf("turn 1 ended under epoch %d, %s after the tool started; want a new epoch after the kept lease expired",
			end.Epoch, end.At.Sub(started.At))
	}
}

func forkedChild(t *testing.T) (*rig, uuid.UUID, uuid.UUID, []agentloop.CallRequest) {
	t.Helper()
	r := newRig(t, rigOptions{lease: 3 * time.Second})
	r.agent("lead", "The same role for both sessions.")
	digest, err := r.log.PutAgentDefinition(testwait.Context(t), "lead", r.agents["lead"])
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var requests []agentloop.CallRequest
	r.start("fork-child", func(c *Config) {
		c.Agents = func(string) (agentdef.Definition, error) {
			return agentdef.Definition{}, errors.New("fork must use the parent's stored definition")
		}
		c.Model = func(_ context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
			mu.Lock()
			requests = append(requests, req)
			mu.Unlock()
			in := request{msgs: slices.Concat(req.History, req.Input)}
			switch {
			case strings.Contains(in.userText(), "child assignment") && len(in.results()) == 1:
				return calls(toolCall{"repeat", "notes", `{"text":"child note"}`}), nil
			case len(in.results()) == 0:
				return calls(toolCall{"repeat", "task", `{"fork":true,"task":"child assignment","tools":["task","notes"]}`}), nil
			default:
				return say("done"), nil
			}
		}
	})
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", AgentDigest: digest, Depth: 2, Tools: []string{"notes", "task"}})
	r.send(parent, "parent", "parent assignment")
	r.await(parent, "the parent task result", kind(event.KindToolResult))
	child := onlyChild(t, r, parent)
	r.await(child, "the fork to finish", kind(event.KindSessionEnded))
	mu.Lock()
	defer mu.Unlock()
	return r, parent, child, slices.Clone(requests)
}

func TestForkedChildFirstEvent(t *testing.T) {
	r, parent, child, _ := forkedChild(t)
	planned := r.await(parent, "the task's plan", kind(event.KindToolPlanned))
	started := r.await(parent, "the task's start", kind(event.KindToolStarted))
	parentCP := decode[event.Checkpoint](t, r.await(parent, "the parent's opening", kind(event.KindCheckpoint)))
	if child.Version() != 7 {
		t.Fatalf("fork child %s is UUID version %d, want time-ordered version 7", child, child.Version())
	}
	events := r.events(child)
	if len(events) < 2 || events[0].Kind != event.KindCheckpoint || events[1].Kind != event.KindInput {
		t.Fatalf("fork starts with %v, want checkpoint then task input", kinds(events))
	}
	first := decode[event.Checkpoint](t, events[0])
	childHead := r.head(child)
	if first.Method != event.MethodFork || first.CoversToSeq != planned.Seq || events[0].Seq != planned.Seq+1 ||
		first.Fork == nil || first.Fork.Session != parent || first.Fork.Seq != planned.Seq ||
		childHead.Spec.ParentSeq != started.Seq || childHead.Spec.AgentDigest != r.head(parent).Spec.AgentDigest {
		t.Fatalf("fork checkpoint=%+v, child spec=%+v; want source %s, plan %d, start %d", first, childHead.Spec, parent, planned.Seq, started.Seq)
	}
	sourceHead, _ := json.Marshal(parentCP.WindowHead)
	forkHead, _ := json.Marshal(first.WindowHead)
	if !bytes.Equal(sourceHead, forkHead) {
		t.Fatalf("fork head %s differs from parent's %s", forkHead, sourceHead)
	}
	actor := event.SessionActor(parent)
	if events[1].Actor != actor || decode[event.Input](t, events[1]).Source != event.SourceParent {
		t.Fatalf("fork task did not come from %s: %+v", actor, events[1])
	}
}

type taskRecoveryGate struct {
	sessionlog.Log
	parent   uuid.UUID
	boundary string
	wait     func(context.Context) error
}

func (g taskRecoveryGate) CreateForkTaskChild(ctx context.Context, id uuid.UUID, spec sessionlog.SessionSpec, cp event.Event, epoch int64, task string) (uuid.UUID, error) {
	if spec.Parent != nil && *spec.Parent == g.parent {
		switch {
		case g.boundary == "before_child" || g.boundary == "other_call_child" && strings.HasSuffix(spec.Key, "_task2"):
			return uuid.Nil, g.wait(ctx)
		case g.boundary == "before_delivery":
			// Reproduce a legacy driver that committed the fork before its task input.
			spec.ParentEpoch = epoch
			if _, err := g.Log.CreateFork(ctx, id, event.SessionActor(g.parent), spec, cp); err != nil {
				return uuid.Nil, err
			}
			return uuid.Nil, g.wait(ctx)
		}
	}
	return g.Log.CreateForkTaskChild(ctx, id, spec, cp, epoch, task)
}

func (g taskRecoveryGate) Write(ctx context.Context, id uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if (g.boundary == "before_result" || g.boundary == "child_ended") &&
		id == g.parent && len(evs) == 1 && evs[0].Kind == event.KindToolResult {
		return nil, g.wait(ctx)
	}
	return g.Log.Write(ctx, id, epoch, evs...)
}

func TestRecoverDriverTaskFromChildLog(t *testing.T) {
	for _, tc := range []struct {
		boundary string
		status   event.ResultStatus
		text     string
	}{
		{"before_child", event.StatusError, "No subagent was created"},
		{"before_delivery", event.StatusOK, "Started the subagent "},
		{"before_result", event.StatusOK, "Started the subagent "},
		{"child_ended", event.StatusOK, "Started the subagent "},
		{"other_call_child", event.StatusError, "No subagent was created"},
	} {
		t.Run(tc.boundary, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, rigOptions{lease: 2 * time.Second})
			r.agent("lead", "You lead.")
			r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
				if tc.boundary == "other_call_child" && req.lastUser() == "second parent assignment" && len(req.results()) == 1 {
					return calls(toolCall{"task2", "task", `{"fork":true,"task":"second child assignment","tools":["task"]}`}), nil
				}
				if !strings.Contains(req.userText(), "child assignment") && len(req.results()) == 0 {
					return calls(toolCall{"task1", "task", `{"fork":true,"task":"child assignment","tools":["task"]}`}), nil
				}
				return say("done"), nil
			}
			parent := r.session(sessionlog.SessionSpec{Agent: "lead", Depth: 2, Tools: []string{"task"}})
			atBoundary := make(chan struct{})
			var once sync.Once
			_, stop := r.start("first-task-driver", func(c *Config) {
				c.Log = taskRecoveryGate{Log: r.log, parent: parent, boundary: tc.boundary, wait: func(ctx context.Context) error {
					once.Do(func() { close(atBoundary) })
					<-ctx.Done()
					return ctx.Err()
				}}
			})
			r.send(parent, "parent", "parent assignment")
			callSuffix := "_task1"
			if tc.boundary == "other_call_child" {
				r.await(parent, "the first task's turn to end", turnEnded(1))
				first := onlyChild(t, r, parent)
				r.await(first, "the first child to publish its end", kind(event.KindChildEndPublished))
				childEnd := r.await(parent, "the first child's end input", func(ev event.Event) bool {
					return ev.Kind == event.KindInput && decode[event.Input](t, ev).Source == event.SourceChildEnd
				})
				r.await(parent, "the turn that took the first child's end", func(ev event.Event) bool {
					return ev.Kind == event.KindTurnEnded && slices.Contains(decode[event.TurnEnded](t, ev).InputSeqs, childEnd.Seq)
				})
				r.send(parent, "second", "second parent assignment")
				callSuffix = "_task2"
			}
			testwait.WithinPolling(t, 8*time.Second, testwait.Poll, "the task to reach "+tc.boundary, func() bool {
				select {
				case <-atBoundary:
					return true
				default:
					return false
				}
			})
			children, err := r.log.Children(testwait.Context(t), parent)
			wantChildren := 0
			if tc.boundary != "before_child" {
				wantChildren = 1
			}
			if err != nil || len(children) != wantChildren {
				t.Fatalf("at %s the log has children %v, %v; want %d", tc.boundary, children, err, wantChildren)
			}
			if tc.boundary == "child_ended" {
				r.await(children[0], "the child to publish its end before recovery", kind(event.KindChildEndPublished))
			}
			stop()
			r.start("recovered-task-driver", nil)
			ev := r.await(parent, "the recovered task's result", func(ev event.Event) bool {
				return ev.Kind == event.KindToolResult && strings.HasSuffix(decode[event.ToolResult](t, ev).CallID, callSuffix)
			})
			result := decode[event.ToolResult](t, ev)
			if tc.boundary == "other_call_child" && len(result.Result.Content) == 1 &&
				strings.Contains(result.Result.Content[0].Text, children[0].String()) {
				t.Fatalf("the second call's recovery named the first call's child %s: %+v", children[0], result)
			}
			if result.Status != tc.status || len(result.Result.Content) != 1 ||
				!strings.Contains(result.Result.Content[0].Text, tc.text) {
				t.Fatalf("recovered task = %+v; want %s containing %q", result, tc.status, tc.text)
			}
			if tc.status == event.StatusOK && !strings.Contains(result.Result.Content[0].Text, children[0].String()) {
				t.Fatalf("recovered task result does not name its child %s: %+v", children[0], result)
			}
			if tc.boundary == "before_delivery" {
				child := children[0]
				delivery := "task:" + child.String()
				inputs := 0
				for _, ev := range r.events(child) {
					if ev.Kind == event.KindInput && decode[event.Input](t, ev).DeliveryID == delivery {
						inputs++
					}
				}
				if inputs != 1 {
					t.Fatalf("recovered child %s holds %d task inputs; want one", child, inputs)
				}
				r.await(child, "the recovered child to end", kind(event.KindSessionEnded))
			}
			count := 0
			for _, ev := range r.events(parent) {
				if ev.Kind == event.KindToolStarted && decode[event.ToolStarted](t, ev).CallID == result.CallID {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("task %s started %d times, want once", result.CallID, count)
			}
			if got, err := r.log.Children(testwait.Context(t), parent); err != nil || !slices.Equal(got, children) {
				t.Fatalf("recovery changed children from %v to %v: %v", children, got, err)
			}
		})
	}
}

func TestForkRequestPrefix(t *testing.T) {
	r, _, child, requests := forkedChild(t)
	source := requests[0]
	i := slices.IndexFunc(requests, func(req agentloop.CallRequest) bool {
		return strings.Contains((request{msgs: req.Input}).userText(), "child assignment")
	})
	if i <= 0 {
		t.Fatalf("did not capture the fork's first request in %d calls", len(requests))
	}
	fork := requests[i]
	wantTools, _ := json.Marshal(source.Tools)
	gotTools, _ := json.Marshal(fork.Tools)
	if fork.System != source.System {
		t.Fatal("fork changed the system prompt")
	}
	if !bytes.Equal(gotTools, wantTools) {
		t.Fatalf("fork changed the advertised tools: %s != %s", gotTools, wantTools)
	}
	messages := slices.Concat(fork.History, fork.Input)
	prefix := slices.Concat(source.History, source.Input,
		[]agentloop.Message{{Role: agentloop.Assistant, Blocks: []agentloop.Block{{
			Kind: agentloop.ToolCallBlock, ToolCallID: "t1s1_repeat", Name: "task",
			Input: json.RawMessage(`{"fork":true,"task":"child assignment","tools":["task","notes"]}`),
		}}}})
	if len(messages) <= len(prefix) {
		t.Fatalf("fork has no appended tool output and task: %+v", messages)
	}
	got, err := json.Marshal(messages[:len(prefix)])
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(prefix)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("fork message prefix:\n%s\nwant:\n%s", got, want)
	}
	results := (request{msgs: messages}).results()
	if len(results) != 1 || !strings.Contains(results[0].text, child.String()) || results[0].call != "t1s1_repeat" {
		t.Fatalf("inherited call did not get the fork's own result: %+v", results)
	}
	b := decode[event.ToolPlanned](t, r.await(child, "the fork's repeated model call id", kind(event.KindToolPlanned)))
	if b.CallID != "t2s1_repeat" {
		t.Fatalf("fork reused its inherited call id: got %s, want t2s1_repeat", b.CallID)
	}
}

func forkRoot(t *testing.T, r *rig, source uuid.UUID, point int64, keep []string, oneTurn bool) uuid.UUID {
	t.Helper()
	ctx := testwait.Context(t)
	at, err := reqctx.WindowAt(ctx, r.log, source, point, reqctx.AtOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := reqctx.ForkCheckpoint(at, event.ForkRef{Session: source, Seq: point}, "", oneTurn, keep, nil)
	if err != nil {
		t.Fatal(err)
	}
	head := r.head(source)
	spec := head.Spec
	spec.OneTurn = oneTurn
	spec.Fork = &sessionlog.ForkPoint{Session: source, Seq: point, Keep: keep}
	id, err := r.log.CreateFork(ctx, uuid.New(), testOwner, spec, cp)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestForkKeepNone(t *testing.T) {
	t.Run("keep", func(t *testing.T) { checkForkKeepNone(t, false) })
	t.Run("inherited_marker", func(t *testing.T) { checkForkKeepNone(t, true) })
}

func checkForkKeepNone(t *testing.T, inherited bool) {
	t.Helper()
	r := newRig(t, rigOptions{lease: 3 * time.Second})
	r.agent("lead", "You lead.")
	got := make(chan agentloop.CallRequest, 1)
	r.start("keep-none", func(c *Config) {
		c.Model = func(_ context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
			in := request{msgs: slices.Concat(req.History, req.Input)}
			if strings.Contains(in.userText(), "fork question") && len(in.results()) == 0 {
				got <- req
				return calls(toolCall{"denied", "bash", `{"command":"echo must-not-run"}`}), nil
			}
			return say("done"), nil
		}
	})
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(parent, "parent", "parent question")
	point := r.await(parent, "the source turn", turnEnded(1)).Seq
	fork := forkRoot(t, r, parent, point, []string{}, false)
	if inherited {
		fork = forkRoot(t, r, fork, r.head(fork).HeadSeq, nil, false)
	}
	r.send(fork, "fork", "fork question")
	end := r.await(fork, "the fork turn", turnEnded(2))
	select {
	case req := <-got:
		changes := req.ToolChanges
		if len(req.Tools) != 1 || req.Tools[0].Name != "bash" || len(changes) != 1 ||
			changes[0].Allowed == nil || len(changes[0].Allowed) != 0 ||
			changes[0].After != len(req.History)+len(req.Input)-1 {
			t.Errorf("fork request tools=%+v changes=%+v; want advertised bash with a withdrawal after the fork question", req.Tools, changes)
		}
	default:
		t.Fatal("fork made no model request")
	}
	result := decode[event.ToolResult](t, r.await(fork, "the refused tool result", kind(event.KindToolResult)))
	if result.Status != event.StatusError || !result.Result.IsError || slices.Contains(kinds(r.events(fork)), event.KindToolStarted) ||
		decode[event.TurnEnded](t, end).Code != event.CodeDone {
		t.Fatalf("withdrawn bash was not refused before execution: %+v", result)
	}
}

func TestOneTurnFork(t *testing.T) {
	r := newRig(t, rigOptions{lease: 3 * time.Second})
	r.agent("lead", "You lead.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("answer"), nil }
	r.start("one-turn", nil)
	parent := r.session(sessionlog.SessionSpec{Agent: "lead"})
	r.send(parent, "source", "parent question")
	point := r.await(parent, "the source turn", turnEnded(1)).Seq
	fork := forkRoot(t, r, parent, point, nil, true)
	r.send(fork, "fork", "side question")
	end := decode[event.SessionEnded](t, r.await(fork, "the one-turn fork to end", kind(event.KindSessionEnded)))
	if end.Code != event.CodeDone || text(end.FinalMessage) != "answer" ||
		slices.Contains(kinds(r.events(fork)), event.KindChildEndPublished) || len(r.events(parent)) != int(point) {
		t.Fatalf("one-turn fork ended as %+v, fork log %v, source log %v", end, kinds(r.events(fork)), kinds(r.events(parent)))
	}
}

func TestOneTurnWithoutCheckpoint(t *testing.T) {
	r := newRig(t, rigOptions{lease: 3 * time.Second})
	r.agent("lead", "You lead.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("answer"), nil }
	id := r.session(sessionlog.SessionSpec{Agent: "lead", OneTurn: true})
	r.send(id, "only-turn", "one question")
	r.start("one-turn-without-checkpoint", nil)
	ev := r.await(id, "the one-turn root to end", kind(event.KindSessionEnded))
	if end := decode[event.SessionEnded](t, ev); end.Code != event.CodeDone || text(end.FinalMessage) != "answer" {
		t.Fatalf("one-turn root ended as %+v", end)
	}
}

func requestRewind(t *testing.T, r *rig, sid uuid.UUID, point int64) int64 {
	t.Helper()
	head := r.head(sid).HeadSeq
	req := mustEvent(t, event.KindRewindRequested, event.AuthorGateway, event.RewindRequested{HeadSeq: head, ToSeq: point})
	seq, dup, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, req, sessionlog.AppendOpts{})
	if err != nil || dup || seq != head+1 {
		t.Fatalf("request rewind: seq=%d dup=%t err=%v", seq, dup, err)
	}
	return seq
}

func rewindAt(t *testing.T, r *rig, sid uuid.UUID, requestSeq int64) event.Event {
	t.Helper()
	return r.await(sid, fmt.Sprintf("rewind checkpoint for %d", requestSeq), func(ev event.Event) bool {
		if ev.Kind != event.KindCheckpoint {
			return false
		}
		cp := decode[event.Checkpoint](t, ev)
		return cp.Rewind != nil && cp.Rewind.RequestSeq == requestSeq
	})
}

func TestRewindStopsTurn(t *testing.T) {
	for _, running := range []string{"tool", "model"} {
		t.Run(running, func(t *testing.T) {
			r := newRig(t, rigOptions{lease: 3 * time.Second})
			r.agent("lead", "You lead.")
			modelStarted := make(chan struct{}, 1)
			kills := make(chan executor.Kill, 1)
			r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
				if req.lastUser() != "abandoned question" {
					return say("kept answer"), nil
				}
				if running == "tool" {
					return calls(toolCall{"busy", "bash", `{"command":"exec sleep 30"}`}), nil
				}
				modelStarted <- struct{}{}
				<-ctx.Done()
				return agentloop.CallResult{}, ctx.Err()
			}
			r.start("rewind-stops", func(c *Config) {
				ex := rewindKillRecorder{Commander: r.exec, calls: kills}
				c.Executor = func(context.Context, string) (executor.Commander, error) { return ex, nil }
			})
			sid := r.session(sessionlog.SessionSpec{Agent: "lead", Workspace: r.ws})
			r.send(sid, "kept", "kept question")
			point := r.await(sid, "kept turn", turnEnded(1)).Seq
			r.send(sid, "abandoned", "abandoned question")
			if running == "tool" {
				r.await(sid, "the running process", kind(event.KindToolStarted))
			} else {
				select {
				case <-modelStarted:
				case <-testwait.Context(t).Done():
					t.Fatal("model never began")
				}
			}
			requestSeq := requestRewind(t, r, sid, point)
			checkpoint := rewindAt(t, r, sid, requestSeq)
			applied := r.await(sid, "the turn's cancel", kind(event.KindCancelApplied))
			ended := r.await(sid, "the cancelled turn ends", turnEnded(2))
			body := decode[event.Checkpoint](t, checkpoint)
			if applied.Seq <= requestSeq || ended.Seq <= applied.Seq || body.CoversToSeq < ended.Seq || checkpoint.Seq <= ended.Seq ||
				decode[event.CancelApplied](t, applied).Code != event.CodeCancelled ||
				decode[event.TurnEnded](t, ended).Code != event.CodeCancelled {
				t.Fatalf("cancel, end and cut out of order: %d, %d, %+v", applied.Seq, ended.Seq, body.Rewind)
			}
			if running == "tool" {
				select {
				case kill := <-kills:
					if kill.Session != sid || kill.Call != "t2s1_busy" {
						t.Fatalf("killed the wrong call: %+v", kill)
					}
				default:
					t.Fatal("rewind did not send Kill")
				}
			}
			r.send(sid, "after", "new question")
			r.await(sid, "the new line's turn", turnEnded(3))
			requests := r.model.seen()
			next := requests[len(requests)-1]
			if next.lastUser() != "new question" || !strings.Contains(next.userText(), "kept question") ||
				strings.Contains(next.userText(), "abandoned question") || len(next.results()) != 0 {
				t.Fatalf("new request used the abandoned line: %+v", next)
			}
		})
	}
}

type rewindKillRecorder struct {
	executor.Commander
	calls chan<- executor.Kill
}

func (r rewindKillRecorder) Kill(ctx context.Context, k executor.Kill) error {
	r.calls <- k
	return r.Commander.Kill(ctx, k)
}

func rewindFixture(t *testing.T) (*rig, uuid.UUID, int64, int64) {
	t.Helper()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) {
		res := say("recorded answer")
		res.Step.Usage.Input = 5
		res.Step.Usage.Output = 2
		return res, nil
	}
	sid := r.session(sessionlog.SessionSpec{Agent: "lead"})
	_, stop := r.start("source", nil)
	r.send(sid, "retained", "retained turn")
	point := r.await(sid, "the retained turn", turnEnded(1)).Seq
	r.send(sid, "abandoned", "abandoned turn")
	head := r.await(sid, "the abandoned turn", turnEnded(2)).Seq
	stop()
	return r, sid, point, head
}

func rewindChild(t *testing.T, r *rig, sid uuid.UUID, parentSeq int64, ended bool) uuid.UUID {
	t.Helper()
	child := r.session(sessionlog.SessionSpec{Parent: &sid, Agent: "worker", ParentSeq: parentSeq, Detached: true})
	if ended {
		ctx := testwait.Context(t)
		epoch, err := r.log.Acquire(ctx, child, "ended-child-fixture")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.log.Write(ctx, child, epoch,
			mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}),
			mustEvent(t, event.KindChildEndPublished, event.AuthorDriver, event.ChildEndPublished{Parent: sid, DeliveryID: event.ChildEndDeliveryID(child)})); err != nil {
			t.Fatal(err)
		}
		if err := r.log.Release(ctx, child, epoch); err != nil {
			t.Fatal(err)
		}
	}
	return child
}

func pendingInput(t *testing.T, r *rig, sid uuid.UUID, in event.Input) event.Event {
	t.Helper()
	in.Wake = true
	in.Items = []event.Item{event.Text(event.RoleUser, in.DeliveryID)}
	actor, author := testOwner, event.AuthorGateway
	if in.ChildEnd != nil {
		actor, author = event.SessionActor(in.ChildEnd.Child), event.AuthorDriver
	}
	ev := mustEvent(t, event.KindInput, author, in)
	seq, dup, err := r.log.AppendInput(testwait.Context(t), sid, actor, ev, sessionlog.AppendOpts{})
	if err != nil || dup {
		t.Fatalf("queue %s: dup=%t err=%v", in.DeliveryID, dup, err)
	}
	ev.Seq, ev.Actor = seq, actor
	return ev
}

func pendingEnd(t *testing.T, r *rig, sid, child uuid.UUID, seq int64) event.Event {
	t.Helper()
	return pendingInput(t, r, sid, event.Input{Source: event.SourceChildEnd, DeliveryID: event.ChildEndDeliveryID(child),
		ChildEnd: &event.ChildEndRef{Child: child, ParentSeq: seq}})
}

func checkReplacements(t *testing.T, r *rig, sid uuid.UUID, checkpoint event.Event, original []event.Event) []event.Event {
	t.Helper()
	rw := decode[event.Checkpoint](t, checkpoint).Rewind
	var cleared []int64
	var kept []event.Event
	for _, ev := range original {
		cleared = append(cleared, ev.Seq)
		if !decode[event.Input](t, ev).Prompt {
			kept = append(kept, ev)
		}
	}
	if !slices.Equal(rw.ClearedInputs, cleared) || len(rw.Reappended) != len(kept) {
		t.Fatalf("rewind cleared %v and re-appended %v; want to clear %v and re-append %d inputs",
			rw.ClearedInputs, rw.Reappended, cleared, len(kept))
	}
	var replacements []event.Event
	for i, ev := range kept {
		in := decode[event.Input](t, ev)
		oldID := in.OriginalDeliveryID
		if oldID == "" {
			oldID = in.DeliveryID
		}
		want := fmt.Sprintf("rewound:%d:%s", rw.RequestSeq, in.DeliveryID)
		found := 0
		for _, copy := range r.events(sid) {
			if copy.Kind != event.KindInput {
				continue
			}
			got := decode[event.Input](t, copy)
			if got.DeliveryID != want {
				continue
			}
			found++
			if copy.Seq != checkpoint.Seq+1+int64(i) || copy.Seq != rw.Reappended[i] ||
				got.OriginalDeliveryID != oldID || got.Source != in.Source || copy.Actor != ev.Actor ||
				!got.Wake || !equalChildEnd(got.ChildEnd, in.ChildEnd) {
				t.Errorf("copy of %s = %+v at %d from %s; original %+v from %s", want, got, copy.Seq, copy.Actor, in, ev.Actor)
			}
			replacements = append(replacements, copy)
		}
		if found != 1 {
			t.Fatalf("delivery %s has %d copies, want one", want, found)
		}
	}
	return replacements
}

func equalChildEnd(a, b *event.ChildEndRef) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func waitForInputTurn(t *testing.T, r *rig, sid uuid.UUID, inputs []event.Event) event.TurnEnded {
	t.Helper()
	return decode[event.TurnEnded](t, r.await(sid, "a turn to consume all replacement inputs", func(ev event.Event) bool {
		if ev.Kind != event.KindTurnEnded {
			return false
		}
		b := decode[event.TurnEnded](t, ev)
		for _, in := range inputs {
			if !slices.Contains(b.InputSeqs, in.Seq) {
				return false
			}
		}
		return b.Code == event.CodeDone
	}))
}

func TestRewindHandler(t *testing.T) {
	r, sid, point, oldHead := rewindFixture(t)
	kept := rewindChild(t, r, sid, point, false)
	closed := rewindChild(t, r, sid, oldHead, false)
	detached := rewindChild(t, r, sid, point, true)
	inputs := []event.Event{
		pendingInput(t, r, sid, event.Input{Source: event.SourceACP, Prompt: true, DeliveryID: "cancelled prompt"}),
		pendingEnd(t, r, sid, detached, point),
		pendingInput(t, r, sid, event.Input{Source: event.SourceEnvoy, DeliveryID: "pending envoy"}),
	}
	requestSeq := requestRewind(t, r, sid, point)
	r.start("rewind-handler", nil)
	checkpoint := rewindAt(t, r, sid, requestSeq)
	cp := decode[event.Checkpoint](t, checkpoint)
	if !slices.Equal(cp.Rewind.ClosedChildren, []uuid.UUID{closed}) || cp.Rewind.ToSeq != point ||
		cp.Totals.Tokens != 14 || cp.Turn == nil || cp.Turn.Turn != 2 || cp.Turn.Usage.Input != 5 {
		t.Fatalf("wrong rewind cut, child list or usage: %+v (rewind=%+v, turn=%+v)", cp, cp.Rewind, cp.Turn)
	}
	close := r.await(closed, "abandoned child to get a close", kind(event.KindCloseRequested))
	if close.At.Before(checkpoint.At) || close.Actor != event.SessionActor(sid) {
		t.Fatalf("close did not follow the committed checkpoint or came from the wrong actor: %+v", close)
	}
	if r.head(kept).HeadSeq != 0 {
		t.Fatalf("child on the retained line received events: %v", kinds(r.events(kept)))
	}
	replacements := checkReplacements(t, r, sid, checkpoint, inputs)
	waitForInputTurn(t, r, sid, replacements)
	end := r.await(sid, "closed child's ordinary end", func(ev event.Event) bool {
		return ev.Kind == event.KindInput && decode[event.Input](t, ev).DeliveryID == event.ChildEndDeliveryID(closed)
	})
	in := decode[event.Input](t, end)
	if end.Seq <= checkpoint.Seq || !in.Wake || in.OriginalDeliveryID != "" ||
		!equalChildEnd(in.ChildEnd, &event.ChildEndRef{Child: closed, ParentSeq: oldHead}) {
		t.Fatalf("ordinary child end did not retain its ancestry: %+v", in)
	}
	var seen bool
	for _, req := range r.model.seen()[2:] {
		u := req.userText()
		if strings.Contains(u, "pending envoy") {
			seen = true
			if !strings.Contains(u, "retained turn") || strings.Contains(u, "abandoned turn") ||
				strings.Contains(u, "cancelled prompt") || !strings.Contains(u, event.ChildEndDeliveryID(detached)) {
				t.Fatalf("next model request had the wrong line or inputs: %q", u)
			}
		}
	}
	if !seen {
		t.Fatal("no model request took the Envoy replacement")
	}
}

func TestRewindBetweenPlannedAndStarted(t *testing.T) {
	r := newRig(t, rigOptions{lease: 3 * time.Second})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.")
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.system == "You work." {
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		}
		if strings.Contains(req.userText(), "start a child") && len(req.results()) == 0 {
			return calls(toolCall{"child", "task", `{"agent":"worker","task":"wait","detached":true}`}), nil
		}
		return say("done"), nil
	}
	r.start("planned-started", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "lead", Depth: 1, Tools: []string{"task"}})
	r.send(sid, "parent", "start a child")
	r.await(sid, "parent turn", turnEnded(1))
	planned := r.await(sid, "parent's task plan", kind(event.KindToolPlanned))
	started := r.await(sid, "parent's task start", kind(event.KindToolStarted))
	open, err := r.log.OpenChildren(testwait.Context(t), sid)
	if err != nil || len(open) != 1 || !open[0].Detached {
		t.Fatalf("want one running detached child, got %v (%v)", open, err)
	}
	child := open[0].ID
	if got := r.head(child).Spec.ParentSeq; got != started.Seq || got <= planned.Seq {
		t.Fatalf("child parent_seq=%d; plan=%d start=%d", got, planned.Seq, started.Seq)
	}
	request := requestRewind(t, r, sid, planned.Seq)
	cp := decode[event.Checkpoint](t, rewindAt(t, r, sid, request))
	if !slices.Equal(cp.Rewind.ClosedChildren, []uuid.UUID{child}) {
		t.Fatalf("cut at task plan should close %s, not %v", child, cp.Rewind.ClosedChildren)
	}
	r.await(child, "close after rewind between plan and start", kind(event.KindCloseRequested))
}

type rewindWriteGate struct {
	sessionlog.Log
	before func(context.Context) error
	after  func(context.Context) error
}

func (g rewindWriteGate) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	for _, ev := range evs {
		if ev.Kind != event.KindCheckpoint || decodeMethod(ev) != event.MethodRewind {
			continue
		}
		if g.before != nil {
			if err := g.before(ctx); err != nil {
				return nil, err
			}
		}
		seqs, err := g.Log.Write(ctx, sid, epoch, evs...)
		if err == nil && g.after != nil {
			err = g.after(ctx)
		}
		return seqs, err
	}
	return g.Log.Write(ctx, sid, epoch, evs...)
}

func decodeMethod(ev event.Event) event.Method {
	cp, _ := event.Decode[event.Checkpoint](ev.Body)
	return cp.Method
}

func TestCloseWinsAtRewindCheckpointWrite(t *testing.T) {
	r, sid, point, oldHead := rewindFixture(t)
	child := rewindChild(t, r, sid, oldHead, false)
	pendingInput(t, r, sid, event.Input{Source: event.SourceACP, DeliveryID: "waiting at close"})
	request := requestRewind(t, r, sid, point)
	atWrite := make(chan struct{})
	proceed := make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	var once sync.Once
	d, _ := r.start("close-races-rewind", func(c *Config) {
		c.Log = rewindWriteGate{Log: r.log, before: func(ctx context.Context) error {
			once.Do(func() { close(atWrite) })
			select {
			case <-proceed:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}
	})
	t.Cleanup(release)
	testwait.WithinPolling(t, 6*time.Second, 20*time.Millisecond, "driver to reach the rewind write", func() bool {
		select {
		case <-atWrite:
			return true
		default:
			return false
		}
	})
	epoch := r.head(sid).Epoch
	closeReq := mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "close before rewind checkpoint"})
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, closeReq, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	release()
	ended := r.await(sid, "the parent to close after refusing the rewind", kind(event.KindSessionEnded))
	body := decode[event.SessionEnded](t, ended)
	if body.Code != event.CodeClosed || !slices.Equal(body.RefusedRewinds, []int64{request}) {
		t.Fatalf("close did not resolve pending rewind %d: %+v", request, body)
	}
	if ended.Epoch != epoch {
		t.Fatalf("close racing the rewind ended in lease epoch %d, want %d", ended.Epoch, epoch)
	}
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindCheckpoint && decodeMethod(ev) == event.MethodRewind {
			t.Fatalf("rewind wrote a checkpoint at %d after the close won", ev.Seq)
		}
	}
	testwait.WithinPolling(t, 6*time.Second, 20*time.Millisecond, "the driver to release the closed session", func() bool {
		return d.Held() == 0 && r.head(sid).LeaseOwner == ""
	})
	for _, ev := range r.events(child) {
		if ev.Kind == event.KindCloseRequested {
			t.Fatalf("the refused rewind sent a close to the detached child: %s", ev.Body)
		}
	}
}

func TestRewindOutboxResent(t *testing.T) {
	r, sid, point, oldHead := rewindFixture(t)
	child := rewindChild(t, r, sid, oldHead, false)
	request := requestRewind(t, r, sid, point)
	killRewindDriver(t, r, "after")
	if r.head(child).HeadSeq != 0 {
		t.Fatal("close committed before the rewind writer returned")
	}
	checkpoint := rewindAt(t, r, sid, request)
	_, stop := r.start("resends-close", nil)
	var closeEvent event.Event
	testwait.WithinPolling(t, 8*time.Second, 20*time.Millisecond, "the idle parent to resend its rewind close without a new input", func() bool {
		for _, ev := range r.events(child) {
			if ev.Kind == event.KindCloseRequested {
				closeEvent = ev
				return true
			}
		}
		return false
	})
	want := fmt.Sprintf("parent-rewound:%s:%d", sid, request)
	if closeEvent.At.Before(checkpoint.At) || closeEvent.Actor != event.SessionActor(sid) ||
		decode[event.CloseRequested](t, closeEvent).DeliveryID != want {
		t.Fatalf("resent close=%+v body=%s; want delivery %s by the parent", closeEvent, closeEvent.Body, want)
	}
	r.await(child, "child ended after the resent close", kind(event.KindChildEndPublished))
	childEnd := r.await(sid, "the ordinary child end", func(ev event.Event) bool {
		return ev.Kind == event.KindInput && decode[event.Input](t, ev).DeliveryID == event.ChildEndDeliveryID(child)
	})
	waitForInputTurn(t, r, sid, []event.Event{childEnd})
	stop()
	follow := r.send(sid, "wake-again", "resume once more")
	r.start("no-extra-close", nil)
	waitForInputTurn(t, r, sid, []event.Event{{Seq: follow}})
	req := mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "close parent"})
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, req, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	end := decode[event.SessionEnded](t, r.await(sid, "the parent to close after recovery", kind(event.KindSessionEnded)))
	if end.Summary.Tokens != 28 {
		t.Fatalf("the recovered parent recorded %d tokens; want 28 across the four calls", end.Summary.Tokens)
	}
	if n := len(slices.DeleteFunc(kinds(r.events(child)), func(k event.Kind) bool { return k != event.KindCloseRequested })); n != 1 {
		t.Fatalf("child got %d closes after two recoveries, want one", n)
	}
}

func TestRewindReappend(t *testing.T) {
	t.Run("sources", func(t *testing.T) {
		r, sid, point, oldHead := rewindFixture(t)
		kept := rewindChild(t, r, sid, point, true)
		abandoned := rewindChild(t, r, sid, oldHead, true)
		inputs := []event.Event{
			pendingInput(t, r, sid, event.Input{Source: event.SourceACP, Prompt: true, DeliveryID: "prompt"}),
			pendingInput(t, r, sid, event.Input{Source: event.SourceACP, DeliveryID: "submit task"}),
			pendingInput(t, r, sid, event.Input{Source: event.SourceEnvoy, DeliveryID: "envoy delivery"}),
			pendingInput(t, r, sid, event.Input{Source: event.SourceDispatch, DeliveryID: "dispatch delivery"}),
			pendingEnd(t, r, sid, kept, point), pendingEnd(t, r, sid, abandoned, oldHead),
		}
		request := requestRewind(t, r, sid, point)
		r.start("sources", nil)
		checkpoint := rewindAt(t, r, sid, request)
		replacements := checkReplacements(t, r, sid, checkpoint, inputs)
		waitForInputTurn(t, r, sid, replacements)
		requests := r.model.seen()
		u := requests[len(requests)-1].userText()
		if !strings.Contains(u, event.ChildEndDeliveryID(abandoned)) || strings.Contains(u, "\nprompt\n") {
			t.Fatalf("next model request missed the abandoned child's end or included the prompt: %q", u)
		}
	})
	t.Run("two_rewinds", func(t *testing.T) {
		r, sid, point, _ := rewindFixture(t)
		input := pendingInput(t, r, sid, event.Input{Source: event.SourceACP, DeliveryID: "submit task"})
		first := requestRewind(t, r, sid, point)
		second := requestRewind(t, r, sid, point)
		r.start("two-rewinds", nil)
		cp1, cp2 := rewindAt(t, r, sid, first), rewindAt(t, r, sid, second)
		copies := checkReplacements(t, r, sid, cp1, []event.Event{input})
		replacements := checkReplacements(t, r, sid, cp2, copies)
		got := waitForInputTurn(t, r, sid, replacements)
		if !slices.Equal(got.InputSeqs, []int64{replacements[0].Seq}) {
			t.Fatalf("turn got original or duplicate inputs: %+v", got)
		}
	})
	for _, boundary := range []string{"before", "after"} {
		t.Run("kill/"+boundary, func(t *testing.T) {
			r, sid, point, _ := rewindFixture(t)
			input := pendingInput(t, r, sid, event.Input{Source: event.SourceACP, DeliveryID: "submit task"})
			request := requestRewind(t, r, sid, point)
			killRewindDriver(t, r, boundary)
			if boundary == "after" {
				checkReplacements(t, r, sid, rewindAt(t, r, sid, request), []event.Event{input})
			} else if head := r.head(sid); head.HeadSeq != request || len(head.PendingRewinds) != 1 {
				t.Fatalf("a checkpoint or copy escaped before the transaction: %+v", head)
			}
			_, stop := r.start("recovers-"+boundary, nil)
			cp := rewindAt(t, r, sid, request)
			copies := checkReplacements(t, r, sid, cp, []event.Event{input})
			waitForInputTurn(t, r, sid, copies)
			stop()
			follow := r.send(sid, "follow-up", "resume a third driver")
			r.start("third-"+boundary, nil)
			waitForInputTurn(t, r, sid, []event.Event{{Seq: follow}})
			checkReplacements(t, r, sid, cp, []event.Event{input})
		})
	}
}

func TestReplyActsOnlyAfterCommit(t *testing.T) {
	r := newRig(t, rigOptions{lease: time.Minute})
	r.agent("coder", "You code.")
	marker := filepath.Join(r.ws.Dir, "reply-committed")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) > 0 {
			return say("finished"), nil
		}
		return calls(toolCall{"reply-call", "bash", `{"command":"echo ran > reply-committed"}`}), nil
	}
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	gate := newAuditWriteGate(t, r, sid, event.KindModelReply, false)
	defer gate.release()
	log := &auditDriverLog{Log: r.log, gate: gate}
	ex := &auditReplyExecutor{Commander: r.exec, log: r.log}
	r.start("reply-audit", func(c *Config) {
		c.Log = log
		c.Executor = func(context.Context, string) (executor.Commander, error) { return ex, nil }
		pausedClock(c)
	})
	r.send(sid, "reply-audit", "run the command")
	testwait.WithinPolling(t, 10*time.Second, 10*time.Millisecond, "the model reply to wait inside its commit", func() bool {
		return gate.mustBlocked(t)
	})
	if slices.Contains(kinds(r.events(sid)), event.KindModelReply) {
		t.Fatal("the held model reply is already visible to another transaction")
	}
	if testwait.Holds(350*time.Millisecond, 10*time.Millisecond, func() bool {
		return ex.early.Load() || slices.Contains(kinds(r.events(sid)), event.KindToolStarted)
	}) {
		t.Fatal("a tool started before its reply committed")
	}
	gate.release()
	end := r.await(sid, "the turn to finish after reply commit", turnEnded(1))
	if ex.early.Load() {
		t.Fatal("a tool started before its reply committed")
	}
	if got := decode[event.TurnEnded](t, end).Code; got != event.CodeDone || ex.runs.Load() != 1 {
		t.Fatalf("turn ended %s with %d executor commands, want one command and done", got, ex.runs.Load())
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "ran\n" {
		t.Fatalf("tool marker after reply commit = %q (%v), want ran", data, err)
	}
}

type auditReplyExecutor struct {
	executor.Commander
	log   sessionlog.Log
	runs  atomic.Int32
	early atomic.Bool
}

func (e *auditReplyExecutor) Run(ctx context.Context, run executor.Run) error {
	evs, err := e.log.Range(ctx, run.Session, 1, 1<<63-1)
	if err != nil {
		return err
	}
	e.runs.Add(1)
	committed := slices.ContainsFunc(evs, func(ev event.Event) bool {
		if ev.Kind != event.KindModelReply {
			return false
		}
		reply, err := event.Decode[event.ModelReply](ev.Body)
		return err == nil && reply.Fault == nil && slices.ContainsFunc(reply.Items, func(item event.Item) bool {
			return item.Type == event.ItemFunctionCall && item.CallID == run.Call
		})
	})
	if !committed {
		e.early.Store(true)
	}
	return e.Commander.Run(ctx, run)
}

func TestDriverPlacedCallWaitsForFencedStart(t *testing.T) {
	for _, leg := range []struct{ name, args string }{
		{"task", `{"agent":"coder","task":"child from unchecked start"}`},
		{"notes", `{"text":"notes from unchecked start"}`},
		{"history", `{"from_seq":1,"to_seq":1}`},
	} {
		t.Run(leg.name, func(t *testing.T) {
			r := newRig(t, rigOptions{lease: time.Minute})
			r.agent("coder", "You code.")
			r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
				if req.lastUser() != "run the driver tool" || len(req.results()) > 0 {
					return say("finished"), nil
				}
				return calls(toolCall{"driver-call", leg.name, leg.args}), nil
			}
			sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{leg.name}})
			gate := newAuditWriteGate(t, r, sid, event.KindToolStarted, true)
			defer gate.release()
			log := &auditDriverLog{Log: r.log, gate: gate, historySession: sid}
			effect := func() bool {
				switch leg.name {
				case "task":
					var child bool
					if err := gate.pool.QueryRow(gate.ctx, `select exists (select from sessions where parent_id = $1)`, sid).Scan(&child); err != nil {
						t.Fatal(err)
					}
					return child
				case "notes":
					return slices.Contains(kinds(r.events(sid)), event.KindDocRevision)
				default:
					return log.history.Load()
				}
			}
			d, _ := r.start("driver-tool-audit", func(c *Config) {
				c.Log = log
				pausedClock(c)
			})
			r.send(sid, "driver-tool-audit", "run the driver tool")
			testwait.WithinPolling(t, 10*time.Second, 10*time.Millisecond, "the fenced start to wait in COMMIT", func() bool {
				if effect() {
					t.Fatal("a driver-placed call took effect without its start record")
				}
				return gate.mustBlocked(t)
			})
			if slices.Contains(kinds(r.events(sid)), event.KindToolStarted) {
				t.Fatal("the start record is visible while its transaction is held")
			}
			gate.release()
			testwait.WithinPolling(t, 10*time.Second, 10*time.Millisecond, "the trigger's refusal to stop the session loop", func() bool {
				return log.refused.Load() && d.Held() == 0
			})
			if effect() {
				t.Fatal("a driver-placed call took effect without its start record")
			}
			if slices.Contains(kinds(r.events(sid)), event.KindToolStarted) {
				t.Fatal("the refused start committed")
			}
		})
	}
}

func TestRewindCompactionSkipDoesNotClearInFlight(t *testing.T) {
	s := &session{state: core.State{Compacting: true, Rewinds: []core.RewindReq{{Seq: 2, To: 1}}}}
	skip := mustEvent(t, event.KindCompactionFailed, event.AuthorDriver, event.CompactionFailed{Reason: core.ReasonRewinding})
	e, err := s.translate(replayEvent{Event: skip}, event.RefusalStreak{})
	if err != nil {
		t.Fatal(err)
	}
	if e != nil {
		s.state, _ = core.Step(s.state, e)
	}
	if !s.state.Compacting {
		t.Fatal("the skipped request cleared the in-flight compaction")
	}
}

const rewindProcessMarker = "LEGION_TEST_REWIND_PROCESS_MARKER"

func TestCheckpointBoundaryProcess(t *testing.T) {
	marker := os.Getenv(rewindProcessMarker)
	if marker == "" {
		t.Skip("runs only as killRewindDriver's subprocess")
	}
	ctx := testwait.Context(t)
	l, err := sessionlog.Open(ctx, os.Getenv("LEGION_TEST_REWIND_PROCESS_DSN"), sessionlog.Config{Lease: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	pause := func(ctx context.Context) error {
		if err := os.WriteFile(marker, []byte("checkpoint boundary reached"), 0600); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	g := rewindWriteGate{Log: l}
	switch os.Getenv("LEGION_TEST_REWIND_PROCESS_BOUNDARY") {
	case "before":
		g.before = pause
	case "after":
		g.after = pause
	default:
		t.Fatal("missing checkpoint boundary")
	}
	d, err := New(Config{
		Log: g, Owner: "checkpoint-crash-process", Renew: 150 * time.Millisecond, Stop: 900 * time.Millisecond,
		Agents: func(string) (agentdef.Definition, error) {
			return agentdef.Definition{}, errors.New("checkpoint crash process does not call a model")
		},
		Executor: func(context.Context, string) (executor.Commander, error) { return nil, sessionlog.ErrNoExecutor },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

func killRewindDriver(t *testing.T, r *rig, boundary string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "arrived")
	cmd := exec.Command(self, "-test.run=^TestCheckpointBoundaryProcess$", "-test.v")
	cmd.Env = append(os.Environ(), toolwrapBinEnv+"="+toolwrapBin,
		rewindProcessMarker+"="+marker, "LEGION_TEST_REWIND_PROCESS_DSN="+r.dsn,
		"LEGION_TEST_REWIND_PROCESS_BOUNDARY="+boundary)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			_ = cmd.Process.Kill()
			<-wait
			t.Logf("checkpoint process output:\n%s", output.String())
		}
	})
	testwait.WithinPolling(t, 8*time.Second, 20*time.Millisecond, "driver process to reach "+boundary+" checkpoint commit", func() bool {
		select {
		case err := <-wait:
			reaped = true
			t.Fatalf("checkpoint process exited before %s: %v\n%s", boundary, err, output.String())
		default:
		}
		_, err := os.Stat(marker)
		return err == nil
	})
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	err = <-wait
	reaped = true
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("checkpoint process did not die by SIGKILL: %v\n%s", err, output.String())
	}
}

type rewindTurnRace struct {
	sessionlog.Log
	before func()
	got    chan<- error
}

func (g rewindTurnRace) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	for _, ev := range evs {
		if ev.Kind == event.KindTurnStarted && g.before != nil {
			g.before()
			out, err := g.Log.Write(ctx, sid, epoch, evs...)
			g.got <- err
			return out, err
		}
	}
	return g.Log.Write(ctx, sid, epoch, evs...)
}

func TestRewindWinsBeforeTurnStart(t *testing.T) {
	t.Run("rewind", func(t *testing.T) { checkRewindWinsBeforeTurnStart(t, "") })
	t.Run("cancel_then_rewind", func(t *testing.T) { checkRewindWinsBeforeTurnStart(t, event.KindCancelRequested) })
	t.Run("close_then_rewind", func(t *testing.T) { checkRewindWinsBeforeTurnStart(t, event.KindCloseRequested) })
	t.Run("restart_after_cancel_and_rewind", checkRestartAfterCancelAndRewind)
}

func checkRestartAfterCancelAndRewind(t *testing.T) {
	t.Helper()
	r, sid, point, _ := rewindFixture(t)
	input := pendingInput(t, r, sid, event.Input{Source: event.SourceACP, DeliveryID: "wake before restart"})
	cancel := mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel before restart"})
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, cancel, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	request := requestRewind(t, r, sid, point)
	r.start("restart-after-cancel-rewind", nil)
	cp := rewindAt(t, r, sid, request)
	copies := checkReplacements(t, r, sid, cp, []event.Event{input})
	testwait.WithinPolling(t, 6*time.Second, 20*time.Millisecond, "the replacement input's turn to call the model and end", func() bool {
		for _, ev := range r.events(sid) {
			if ev.Seq > cp.Seq && ev.Kind == event.KindTurnEnded {
				end := decode[event.TurnEnded](t, ev)
				if end.Code == event.CodeDone && end.Turn == 4 && slices.Equal(end.InputSeqs, []int64{copies[0].Seq}) {
					return true
				}
			}
		}
		return false
	})
}

func checkRewindWinsBeforeTurnStart(t *testing.T, prior event.Kind) {
	t.Helper()
	r, sid, point, _ := rewindFixture(t)
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "wake before rewind" && len(req.results()) == 0 {
			return calls(toolCall{"note", "notes", `{"text":"after rewind"}`}), nil
		}
		return say("done"), nil
	}
	input := pendingInput(t, r, sid, event.Input{Source: event.SourceACP, DeliveryID: "wake before rewind"})
	got := make(chan error, 2)
	attempt := make(chan struct{}, 1)
	proceed := make(chan struct{})
	var once sync.Once
	release := sync.OnceFunc(func() { close(proceed) })
	r.start("rewind-races-start", func(c *Config) {
		c.Log = rewindTurnRace{Log: r.log, before: func() {
			once.Do(func() {
				attempt <- struct{}{}
				<-proceed
			})
		}, got: got}
	})
	t.Cleanup(release)
	select {
	case <-attempt:
	case <-testwait.Context(t).Done():
		t.Fatal("driver did not reach turn_started")
	}
	switch prior {
	case event.KindCancelRequested:
		cancel := mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel before rewind"})
		if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, cancel, sessionlog.AppendOpts{}); err != nil {
			t.Fatal(err)
		}
	case event.KindCloseRequested:
		closeReq := mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "close before rewind"})
		if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, closeReq, sessionlog.AppendOpts{}); err != nil {
			t.Fatal(err)
		}
		rewind := mustEvent(t, event.KindRewindRequested, event.AuthorGateway, event.RewindRequested{
			HeadSeq: r.head(sid).HeadSeq, ToSeq: point,
		})
		seq, dup, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, rewind, sessionlog.AppendOpts{})
		release()
		if !errors.Is(err, sessionlog.ErrEnded) || seq != 0 || dup {
			t.Fatalf("rewind after close was not refused: seq=%d dup=%t err=%v", seq, dup, err)
		}
		end := decode[event.SessionEnded](t, r.await(sid, "session to close after refusing a new rewind", kind(event.KindSessionEnded)))
		if end.Code != event.CodeClosed || slices.Contains(kinds(r.events(sid)), event.KindRewindRequested) {
			t.Fatalf("session did not close without a new rewind: %+v", end)
		}
		return
	}
	request := requestRewind(t, r, sid, point)
	release()
	if err := <-got; !errors.Is(err, sessionlog.ErrRewinding) {
		t.Fatalf("turn_started crossed a pending rewind: %v", err)
	}
	cp := rewindAt(t, r, sid, request)
	copies := checkReplacements(t, r, sid, cp, []event.Event{input})
	testwait.WithinPolling(t, 6*time.Second, 20*time.Millisecond, "the copied input's notes call to start", func() bool {
		return slices.Contains(kinds(r.events(sid)), event.KindToolStarted)
	})
	if end := waitForInputTurn(t, r, sid, copies); end.Turn != 4 || !slices.Equal(end.InputSeqs, []int64{copies[0].Seq}) {
		t.Fatalf("uncommitted turn consumed the original wake: %+v", end)
	}
}

type auditDriverLog struct {
	sessionlog.Log
	gate           *auditWriteGate
	historySession uuid.UUID
	history        atomic.Bool
	refused        atomic.Bool
}

func (l *auditDriverLog) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	if sid == l.historySession && from == 1 && to == 1 {
		l.history.Store(true)
	}
	return l.Log.Range(ctx, sid, from, to)
}

func (l *auditDriverLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	seqs, err := l.Log.Write(ctx, sid, epoch, evs...)
	if err != nil && strings.Contains(err.Error(), "audit trigger refused the fenced write") {
		l.refused.Store(true)
	}
	return seqs, err
}

// The mutant synchronizes its early dispatch on a real blocked commit, not a test double's append.
func (l *auditDriverLog) AwaitAuditReplyInsert(ctx context.Context) error {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if blocked, err := l.gate.blocked(ctx); blocked || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

type auditWriteGate struct {
	ctx     context.Context
	pool    *pgxpool.Pool
	pid     uint32
	release func()
}

func newAuditWriteGate(t *testing.T, r *rig, sid uuid.UUID, kind event.Kind, refuse bool) *auditWriteGate {
	t.Helper()
	ctx := testwait.Context(t)
	pool, err := pgxpool.New(ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	body := "return null;"
	if refuse {
		body = "raise exception 'audit trigger refused the fenced write';"
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		create function audit_driver_commit() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(9156002);
			%s
		end $$;
		create constraint trigger audit_driver_commit after insert on events
			deferrable initially deferred for each row
			when (new.session_id = '%s'::uuid and new.kind = '%s')
			execute function audit_driver_commit()`, body, sid, kind)); err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select pg_advisory_lock(9156002)`); err != nil {
		holder.Release()
		t.Fatal(err)
	}
	pid := holder.Conn().PgConn().PID()
	gate := &auditWriteGate{ctx: ctx, pool: pool, pid: pid}
	var once sync.Once
	gate.release = func() {
		once.Do(func() {
			defer holder.Release()
			if _, err := holder.Exec(context.WithoutCancel(ctx), `select pg_advisory_unlock(9156002)`); err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(gate.release)
	return gate
}

func (g *auditWriteGate) blocked(ctx context.Context) (bool, error) {
	var found bool
	err := g.pool.QueryRow(ctx, `select exists (select from pg_stat_activity
		where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, int32(g.pid)).Scan(&found)
	return found, err
}

func (g *auditWriteGate) mustBlocked(t *testing.T) bool {
	t.Helper()
	blocked, err := g.blocked(g.ctx)
	if err != nil {
		t.Fatalf("read the commit barrier's blocked backend: %v", err)
	}
	return blocked
}

func TestRepeatingAnUnavailableWorkspaceToolStopsAsARefusedLoop(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, _ request) (agentloop.CallResult, error) {
		return calls(toolCall{"bash-call", "bash", `{"command":"ls"}`}), nil
	}
	r.start("driver", func(c *Config) { c.MaxModelSteps = 8 })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash", "history"}})
	r.send(sid, "p1", "list files")
	end := decode[event.TurnEnded](t, r.await(sid, "the refused loop to end", turnEnded(1)))
	if end.Code != event.CodeRefusedLoop || len(r.model.seen()) != 3 {
		t.Fatalf("turn ended %s after %d requests; want refused_loop after three", end.Code, len(r.model.seen()))
	}
	var refused int
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindToolStarted {
			t.Fatal("a command started without a workspace")
		}
		if ev.Kind == event.KindToolResult && decode[event.ToolResult](t, ev).Refused {
			refused++
		}
	}
	if refused != 3 {
		t.Fatalf("recorded %d refusals; want three", refused)
	}
}

func TestCostStopReplaysUnansweredInputIntoTheNextTurn(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"notes"}})
	var queued atomic.Int64
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		switch len(req.results()) {
		case 0:
			if req.lastUser() == "first" {
				queued.Store(r.send(sid, "second", "second"))
				return calls(toolCall{"notes", "notes", `{"text":"keep this"}`}), nil
			}
			return say("second turn"), nil
		default:
			if req.lastUser() == "second" && len(r.model.seen()) == 2 {
				a := failed("failed after spending the limit")
				a.Step.Usage = agentloop.Usage{CostUSD: 1, Metered: true}
				return a, nil
			}
			return say("second turn"), nil
		}
	}
	d, _ := r.start("driver", func(c *Config) { c.CostLimit = 0.5 })
	first := r.send(sid, "first", "first")
	end := r.await(sid, "the cost-limited turn to end", turnEnded(1))
	turnEnd := decode[event.TurnEnded](t, end)
	if turnEnd.Code != event.CodeCostLimit || !slices.Equal(turnEnd.InputSeqs, []int64{first}) || queued.Load() == 0 {
		t.Fatalf("live turn end %+v; want cost_limit consuming only the first input", turnEnd)
	}
	next := r.await(sid, "the second turn to start", func(ev event.Event) bool {
		return ev.Kind == event.KindTurnStarted && decode[event.TurnStarted](t, ev).Turn == 2
	})
	want := decode[event.TurnStarted](t, next).InputSeqs
	if !slices.Equal(want, []int64{queued.Load()}) {
		t.Fatalf("live second turn has inputs %v; want the queued input", want)
	}
	evs := r.events(sid)
	tail := evs[:slices.IndexFunc(evs, func(ev event.Event) bool { return ev.Seq == end.Seq })+1]
	replay := session{d: d, terminal: terminalReplies(tail), planned: map[core.CallID]event.ToolPlanned{},
		replyCalls: map[core.CallID]event.Item{}, startedOn: map[core.CallID]string{}}
	var replayed []core.Effect
	for _, ev := range tail {
		replay.index(ev)
		e, err := replay.translate(replayEvent{Event: ev}, replay.facts.turn.Refusal)
		if err != nil {
			t.Fatal(err)
		}
		if e != nil {
			replay.state, replayed = core.Step(replay.state, e)
		}
		replay.facts = replay.facts.add(replayEvent{Event: ev}, replay.planned)
	}
	if len(replayed) != 1 {
		t.Fatalf("replay ended with effects %v; want a new turn for %v", replayed, want)
	}
	start, ok := replayed[0].(core.StartTurn)
	if !ok || start.Turn != 2 || !slices.Equal(start.Inputs, want) {
		t.Fatalf("replay ended with effects %v; want turn 2 for %v", replayed, want)
	}
}

func TestInputCommittedDuringSummaryJoinsTheRequestThatActuallySawIt(t *testing.T) {
	r := newRig(t, rigOptions{})
	const system = "You code."
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft]\n---\n" + system + "\n")
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"notes"}})
	var requests atomic.Int32
	var queued atomic.Int64
	var once sync.Once
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system != system {
			if requests.Load() != 0 {
				once.Do(func() { queued.Store(r.send(sid, "late", "added during summary")) })
			}
			return say("summarized"), nil
		}
		if requests.Add(1) == 1 {
			return calls(toolCall{"notes", "notes", `{"text":"keep this"}`}), nil
		}
		if req.lastUser() != "added during summary" {
			return agentloop.CallResult{}, fmt.Errorf("request did not include the input committed during summary")
		}
		return say("answered both"), nil
	}
	d, _ := r.start("driver", func(c *Config) { c.CompactAt = 1 })
	first := r.send(sid, "first", "start")
	end := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1)))
	if end.Code != event.CodeDone || requests.Load() != 2 || queued.Load() == 0 ||
		!slices.Equal(end.InputSeqs, []int64{first, queued.Load()}) {
		t.Fatalf("end %+v after %d requests, input during summary %d; want both inputs answered in two requests", end, requests.Load(), queued.Load())
	}
	testwait.Eventually(t, "the answered session to go idle", func() bool { return d.Held() == 0 })
	if slices.ContainsFunc(r.events(sid), func(ev event.Event) bool {
		return ev.Kind == event.KindTurnStarted && decode[event.TurnStarted](t, ev).Turn != 1
	}) {
		t.Fatal("an input already answered by the request started a new turn")
	}
}

// A session whose loop fails lets its lease go once the driver has handled the failure, so another
// driver (here one of a later release, for a checkpoint this one cannot read) takes it at once,
// not when the lease runs out. The lease here lasts a minute.
func TestAFailedSessionLetsItsLeaseGo(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Minute})
	r.agent("a", "role")
	sid := r.session(sessionlog.SessionSpec{Agent: "a"})
	ctx := testwait.Context(t)
	writer, err := r.log.Acquire(ctx, sid, "a-later-release")
	if err != nil {
		t.Fatal(err)
	}
	later := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodOpen, CoreStateVersion: core.StateVersion + 1, CoreState: []byte{0}, WindowHead: &event.WindowHead{},
	})
	if _, err := r.log.Write(ctx, sid, writer, later); err != nil {
		t.Fatal(err)
	}
	if err := r.log.Release(ctx, sid, writer); err != nil {
		t.Fatal(err)
	}
	_, stop := r.start("this-release", nil)
	defer stop()
	r.send(sid, "wake", "hello")
	taken := testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
		if r.head(sid).Epoch <= writer {
			return false
		}
		_, err := r.log.Acquire(ctx, sid, "another-driver")
		return err == nil
	})
	if !taken {
		t.Fatalf("10 s after this release's driver failed to resume the session, another driver still could not take its lease: %+v", r.head(sid))
	}
}
