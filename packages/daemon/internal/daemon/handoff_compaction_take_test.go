package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func shortenedTakeHandoff(id string) shimwire.Response {
	return shimwire.Response{ID: id, Command: handoffType, Success: true, Data: json.RawMessage(`{}`)}
}

type bucketOmpRequest struct {
	sh *shim
	id string
}

// The peer's handoff outlives its connection to the daemon. As in Oh My Pi, an outstanding
// handoff makes a GetState wait behind it, even if a restarted daemon made the new request.
type bucketOmpPeer struct {
	mu              sync.Mutex
	answer          func(string) shimwire.Response
	types, shortens []string
	handoff         *bucketOmpRequest
	states          []bucketOmpRequest
}

func (p *bucketOmpPeer) serve(w *bucketWorker, sh *shim) {
	for {
		line, err := sh.lines.ReadBytes('\n')
		if err != nil {
			return
		}
		var head struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if json.Unmarshal(line, &head) != nil {
			continue
		}
		p.mu.Lock()
		p.types = append(p.types, head.Type)
		var reply shimwire.Frame
		switch head.Type {
		case shimwire.TypeNegotiateProtocol:
			reply = shimwire.Response{ID: head.ID, Command: head.Type, Success: true}
		case shimwire.TypeGetState:
			if p.handoff != nil {
				p.states = append(p.states, bucketOmpRequest{sh, head.ID})
			} else {
				w.mu.Lock()
				reply = bucketStateReply(head.ID, w.streaming)
				w.mu.Unlock()
			}
		case handoffType, compactType:
			p.shortens = append(p.shortens, string(line))
			switch {
			case head.Type == compactType:
				reply = shimwire.Response{ID: head.ID, Command: head.Type, Error: handoffPeerRefusal}
			case p.answer != nil:
				reply = p.answer(head.ID)
			default:
				p.handoff = &bucketOmpRequest{sh, head.ID}
			}
		}
		p.mu.Unlock()
		if reply != nil {
			_ = sh.writer.WriteFrame(reply)
		}
	}
}

func bucketStateReply(id string, streaming bool) shimwire.Response {
	data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
	return shimwire.Response{ID: id, Command: shimwire.TypeGetState, Success: true, Data: data}
}

func (p *bucketOmpPeer) endHandoff(streaming bool) {
	p.mu.Lock()
	handoff, states := p.handoff, p.states
	p.handoff, p.states = nil, nil
	p.mu.Unlock()
	if handoff != nil {
		_ = handoff.sh.writer.WriteFrame(shortenedTakeHandoff(handoff.id))
	}
	for _, state := range states {
		_ = state.sh.writer.WriteFrame(bucketStateReply(state.id, streaming))
	}
}

func (p *bucketOmpPeer) held() (bool, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.handoff != nil, len(p.states)
}

func (p *bucketOmpPeer) wantOneHandoff(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if slices.Contains(p.types, compactType) || slices.Contains(p.types, "prompt") {
		t.Errorf("the daemon wrote a compact or prompt: %q", p.types)
	}
	if len(p.shortens) != 1 {
		t.Fatalf("the daemon sent %d requests to shorten the session: %q", len(p.shortens), p.shortens)
	}
	var asked struct{ Type, ID, CustomInstructions string }
	if err := json.Unmarshal([]byte(p.shortens[0]), &asked); err != nil {
		t.Fatal(err)
	}
	if asked.Type != handoffType || asked.ID == "" || !strings.HasPrefix(asked.CustomInstructions, "Write the summary as text.") {
		t.Fatalf("want a handoff with instructions, got %q", p.shortens[0])
	}
}

// Both compaction routes preserve an accepted take, whether Oh My Pi refuses the handoff or
// parks the task behind it. A task still untaken on the provider-error ladder is offered once.
func TestTaskValueATakeAcceptedWhenTheHandoffIsAskedForIsTakenOnce(t *testing.T) {
	t.Parallel()
	for _, door := range handoffDoors() {
		t.Run(door.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range []struct {
				name   string
				ladder bool
				want   api.CompactResponse
			}{
				{"untaken task on the ladder", true, api.CompactResponse{Compacted: true}},
				{"accepted text admitted by Oh My Pi", false, api.CompactResponse{Reason: handoffRefusedInATurn}},
				{"accepted text parked behind the handoff", false, api.CompactResponse{Compacted: true}},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					r := newBucketRig(t)
					r.o.clock = &heldClock{}
					r.boot()
					w := r.spawn(handoffRowTask)
					w.peer.mu.Lock()
					w.peer.answer = func(id string) shimwire.Response {
						if row.want.Compacted {
							return shortenedTakeHandoff(id)
						}
						return shimwire.Response{ID: id, Command: handoffType, Error: row.want.Reason}
					}
					w.peer.mu.Unlock()
					admitIssue(t, r.cfg, "LEGION-1", claim.RoleArchitect, w.token)
					w.ready()
					first, text := w.take()
					if first.Number == 0 || !strings.Contains(text, handoffRowTask) {
						t.Fatalf("took %+v %q, want the numbered task", first, text)
					}
					if row.ladder {
						w.startTurn()
						w.endTurn(providerOverloaded)
						testwait.Eventually(t, "the provider error to return the take to the ladder", func() bool {
							c := storedClaim(t, r.cfg, w.token)
							return c.State == supervise.StateIdle && c.Pending != nil && c.Pending.Number == first.Number && c.Pending.ConfirmedAt.IsZero() && c.Pending.ProviderErrorRetries == 1
						})
					}
					before := len(r.writes(w.token))
					control := &handoffRow{t: t, d: r.d, token: w.token, issue: "LEGION-1"}
					if answer := control.compact(door); answer != row.want {
						t.Errorf("compaction = %+v, want %+v", answer, row.want)
					}
					w.peer.wantOneHandoff(t)
					if row.ladder {
						if again, text := w.take(); again.Number != first.Number || !strings.Contains(text, handoffRowTask) {
							t.Fatalf("took %+v %q, want the same task again", again, text)
						}
						time.Sleep(handoffQuiet)
						if causes, n := r.writes(w.token), r.accepted(w.token); len(causes) != before+1 || n != 2 {
							t.Fatalf("writes = %v, takes = %d, want one extra write and take", causes, n)
						}
						if got := r.d.claim(w.token).Session; got != w.session {
							t.Errorf("session changed to %q, want %q", got, w.session)
						}
						return
					}
					time.Sleep(handoffQuiet)
					if len(r.writes(w.token)) != before {
						t.Error("compaction rewrote an accepted value")
					}
					if c := r.d.claim(w.token); c.Pending == nil || c.Pending.ConfirmedAt == nil || c.Session != w.session {
						t.Errorf("compaction left %+v on %s, want the accepted take on %s", c.Pending, c.Session, w.session)
					}
					w.finish()
					w.wantFinished(first.Number)
					time.Sleep(handoffQuiet)
					if again, asked := w.poll(w.task().Task); asked {
						t.Errorf("worker asked again after finishing: %+v", again)
					}
					if n := r.accepted(w.token); n != 1 {
						t.Errorf("accepted %d takes, want one", n)
					}
				})
			}
		})
	}
}

const handoffTurnStart = time.Minute

// A restarted daemon keeps the accepted take over a held handoff until the handoff's own
// deadline, not the shorter reconnect, RPC or turn-start bounds.
func TestTaskValueARestartDuringACompactionKeepsTheAcceptedTakeAndHoldsItsTurn(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"start replayed before the answer", "streaming answer without a start", "start after the short second wait", "no answer before the handoff deadline"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newBucketRig(t)
			r.cfg.WorkerRPCTimeout, r.cfg.WorkerTurnStartTimeout = time.Second, handoffTurnStart
			r.o.clock = &heldClock{}
			r.boot()
			w := r.spawn("Say hello.")
			w.ready()
			taken, _ := w.take()
			d := r.d
			go func() {
				request, err := http.NewRequest(http.MethodPost, d.base+"/legion/v1/operator/claims/"+string(w.token)+"/compact", nil)
				if err != nil {
					return
				}
				request.Header.Set("Authorization", "Bearer "+testOperatorToken)
				if response, err := d.client.Do(request); err == nil {
					_ = response.Body.Close()
				}
			}()
			testwait.Eventually(t, "the handoff to hold the accepted take", func() bool {
				held, _ := w.peer.held()
				c := storedClaim(t, r.cfg, w.token)
				return held && c.State == supervise.StateWorking && c.TaskTakeState == supervise.TakeAccepted && c.Pending != nil &&
					c.Pending.Number == taken.Number && !c.Pending.ConfirmedAt.IsZero() && !c.Pending.TurnStarted
			})
			resumes := len(r.rt.CallsOf("Resume"))
			d.stop()
			if c := storedClaim(t, r.cfg, w.token); c.State != supervise.StateWorking || c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || c.Pending.TurnStarted {
				t.Errorf("stop left %s holding %+v, want the working claim's accepted take without a started turn", c.State, c.Pending)
			}
			clock := &heldClock{}
			clock.advance(0)
			boot := clock.Now()
			r.o.clock = clock
			r.restart()
			w.connect()
			testwait.Eventually(t, "one state request held behind the handoff", func() bool { _, n := w.peer.held(); return n == 1 })
			advance := func(d time.Duration) {
				armed := clock.Now()
				clock.advance(d)
				now := clock.Now()
				clock.run(func(timer *heldTimer) bool {
					if !timer.moment.IsZero() {
						return !timer.moment.After(now)
					}
					return !armed.Add(timer.after).After(now)
				})
			}
			wantKept := func(when string) {
				t.Helper()
				c := r.d.claim(w.token)
				if n := len(r.rt.CallsOf("Resume")); n != resumes {
					t.Fatalf("%s: relaunched %d times, want none", when, n-resumes)
				}
				if c.Generation != w.generation || c.Budgets != (api.BudgetsView{}) || c.Pending == nil || c.Pending.ConfirmedAt == nil {
					t.Fatalf("%s: claim at generation %d, budgets %+v, pending %+v; want its accepted take kept, nothing charged", when, c.Generation, c.Budgets, c.Pending)
				}
				if causes, n := r.writes(w.token), r.accepted(w.token); len(causes) != 0 || n != 0 {
					t.Fatalf("%s: wrote for %v and accepted %d takes, want neither", when, causes, n)
				}
			}
			wantAnswered := func(streaming bool) {
				t.Helper()
				testwait.Eventually(t, "the reconnected shim's answer", func() bool {
					for _, line := range r.lines("supervise: the agent said whether it is in a turn after its shim reconnected; the bounds on the worker run again from here", w.token) {
						if line["streaming"] == streaming {
							return true
						}
					}
					return false
				})
			}
			time.Sleep(2 * r.cfg.WorkerRPCTimeout)
			advance(r.cfg.WorkerBootTimeout*time.Duration(r.cfg.WorkerBootRegistrationDeadlineIntervals) + time.Second)
			time.Sleep(bucketSettle)
			wantKept("past the ordinary reconnect and RPC deadlines")
			if _, n := w.peer.held(); n != 1 {
				t.Fatalf("held %d GetState requests, want one", n)
			}
			switch kind {
			case "start replayed before the answer":
				w.startTurn()
				w.peer.endHandoff(true)
				w.endTurn(claim.TurnOutcomeRequest{Outcome: claim.TurnClean})
			case "streaming answer without a start":
				w.running, w.accepted = w.accepted, 0
				w.setStreaming(true)
				w.peer.endHandoff(true)
				wantAnswered(true)
				if c := storedClaim(t, r.cfg, w.token); c.State != supervise.StateWorking || c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || c.Pending.TurnStarted {
					t.Fatalf("streaming answer left %s holding %+v, want a working claim whose take has not started", c.State, c.Pending)
				}
				w.endTurn(claim.TurnOutcomeRequest{Outcome: claim.TurnClean})
			case "start after the short second wait":
				w.peer.endHandoff(false)
				wantAnswered(false)
				testwait.Eventually(t, "the non-streaming answer to leave the claim idle", func() bool { return r.d.claim(w.token).State == string(supervise.StateIdle) })
				advance(handoffTurnStart + time.Second)
				time.Sleep(bucketSettle)
				wantKept("past the ordinary turn-start wait")
				w.finish()
			case "no answer before the handoff deadline":
				advance(boot.Add(runtime.CompactTimeout).Sub(clock.Now()) + time.Second)
				testwait.Eventually(t, "the handoff deadline to relaunch the worker", func() bool { return len(r.rt.CallsOf("Resume")) == resumes+1 })
				if c := r.d.claim(w.token); c.Budgets != (api.BudgetsView{}) {
					t.Errorf("the handoff deadline charged %+v, want nothing", c.Budgets)
				}
				return
			}
			w.wantFinished(taken.Number)
			time.Sleep(bucketSettle)
			if n := len(r.rt.CallsOf("Resume")); n != resumes {
				t.Errorf("relaunched %d times, want none", n-resumes)
			}
			if c := r.d.claim(w.token); c.Generation != w.generation || c.Budgets != (api.BudgetsView{}) {
				t.Errorf("finished at generation %d with budgets %+v, want generation %d and nothing charged", c.Generation, c.Budgets, w.generation)
			}
			if causes, n := r.writes(w.token), r.accepted(w.token); len(causes) != 0 || n != 0 {
				t.Errorf("after restart wrote for %v and accepted %d takes, want neither", causes, n)
			}
		})
	}
}
