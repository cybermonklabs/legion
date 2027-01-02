package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Scratch test of INFRA-8609, not for merge: an architect whose claim holds the word of a person's wait, in a fresh session.

type fwtPeopleKey struct {
	board *liveDispatch
	issue string
}

// fwtPeople holds the people of an issue that the rig's board answers in its workflow read; the board answers none else.
var fwtPeople sync.Map

func fwtAsksOf(b *liveDispatch, key string) any {
	if held, ok := fwtPeople.Load(fwtPeopleKey{b, key}); ok {
		return held.(*dispatch.WorkflowPeople).Asks
	}
	return []any{}
}

func fwtWaitsOf(b *liveDispatch, key string) any {
	if held, ok := fwtPeople.Load(fwtPeopleKey{b, key}); ok {
		return held.(*dispatch.WorkflowPeople).Waits
	}
	return []any{}
}

const fwtPersonWord = "Your wait wait-1 on"

func TestFWTArchitect(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stop  bool
		door  string
		board bool // Dispatch shows the wait as answered; else the word is no longer current
	}{
		{name: "stopped.RF", stop: true, door: fjtRF, board: true},
		{name: "stopped.CF", stop: true, door: fjtCF, board: true},
		{name: "idle.RF", door: fjtRF, board: true},
		{name: "idle.CF", door: fjtCF, board: true},
		{name: "control.not-current.stopped.RF", stop: true, door: fjtRF},
	} {
		for n := 1; n <= 2; n++ {
			name := fmt.Sprintf("%s.r%d", tc.name, n)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				runFWTArchitect(t, name, tc.stop, tc.door, tc.board)
			})
		}
	}
}

type fwtHeard struct {
	mu    sync.Mutex
	texts []string
}

func (h *fwtHeard) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.texts...)
}

func runFWTArchitect(t *testing.T, name string, stop bool, door string, board bool) {
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	arch := r.running(issue, claim.RoleArchitect, supervise.StateIdle)
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle), arch)
	r.boot()
	people, wake := answeredPersonWait(issue, arch.Session)
	if board {
		key := fwtPeopleKey{r.board, issue}
		fwtPeople.Store(key, people)
		t.Cleanup(func() { fwtPeople.Delete(key) })
	}
	text := fmt.Sprintf("Your wait wait-1 on dispatch://%s/ask/ask-1 revision 1 ended by answer. Read the ask. "+
		"Call legion acknowledge_wait with wait_id=wait-1 and answer_event_id=7002. Continue the work.", issue)
	start := record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect,
		Generation: readIssue(t, r.pool, issue).GenerationOf("start", claim.RoleArchitect), WaitID: wake, Task: text}
	row, err := record.NewOutboxRow(issue, start, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		// As the daemon's read of the issue marks it, so that no later read queues the word again.
		if _, err := r.records.MarkProcessed(ctx, tx, personWaitWritten, issue+"/"+wake); err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("UNKNOWN: queue the word of the person's wait: %v", err)
	}
	if !testwait.Holds(20*time.Second, 200*time.Millisecond, func() bool {
		r.makeDue(record.OutboxKindSupervise, issue)
		p := r.claim(arch.Token).Pending
		return p != nil && p.WaitID == wake
	}) {
		t.Fatalf("UNKNOWN: the architect does not hold the word of the person's wait: %+v", r.claim(arch.Token).Pending)
	}
	if stop {
		status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(arch.Token)+"/stop", nil, true)
		if status != http.StatusOK && status != http.StatusAccepted {
			t.Fatalf("UNKNOWN: the stop answered %d: %s", status, body)
		}
		r.eventually("the stop of the architect", func() bool {
			held := r.claim(arch.Token)
			return held.State == supervise.StateQueued && held.StopHolds()
		})
	}
	held := r.claim(arch.Token)
	t.Logf("FWT: before the %s the architect is %s, stop %t, session %q, and holds %s %q", door, held.State, held.StopHolds(), held.Session,
		fwtPending(held.Pending), wake)
	var status int
	var raw []byte
	if door == fjtCF {
		gs, gb := r.d.request(http.MethodPost, "/legion/v1/grants", map[string]any{}, true)
		var grant api.GrantResponse
		if err := json.Unmarshal(gb, &grant); err != nil || gs != http.StatusOK || grant.GrantID == "" {
			t.Fatalf("UNKNOWN: the controller's grant = %d %s (%v)", gs, gb, err)
		}
		status, raw = r.d.request(http.MethodPost, "/legion/v1/claims/fresh-session",
			api.ClaimRequest{GrantID: grant.GrantID, Issue: issue, Role: string(claim.RoleArchitect)}, false)
	} else {
		status, raw = r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(arch.Token)+"/retry",
			api.RetryRequest{FreshSession: true}, true)
	}
	t.Logf("FWT: the %s answered %d: %.600s", door, status, raw)
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("RED arch-answer: the %s of the architect answered %d: %.600s", door, status, raw)
	}
	launched := testwait.Holds(30*time.Second, 200*time.Millisecond, func() bool {
		r.makeDue(record.OutboxKindSupervise, issue)
		r.clock.advance(100 * time.Millisecond)
		return len(r.rt.launchesOf(arch.Token)) > 0
	})
	if !launched {
		t.Fatalf("RED arch-launch: the architect was not launched after the %s | %+v", door, r.claim(arch.Token))
	}
	spec := lastLaunch(t, r.rt.Runtime, arch.Token)
	if spec.ResumeSession != "" || spec.ResumeSessionID != "" || spec.ResumeSessionFile != "" {
		t.Fatalf("RED arch-session: the architect was launched to resume %q %q %q, want a new session", spec.ResumeSession, spec.ResumeSessionID, spec.ResumeSessionFile)
	}
	heard := &fwtHeard{}
	agent := r.dialShim(spec.BootToken)
	r.awaitState(arch.Token, supervise.StateShimConnected, "the architect's shim said hello")
	const session = "ses-fwt-arch-fresh"
	rs, rb := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: spec.BootToken,
		SessionID: session, OmpSessionFile: "/sessions/fwt-arch-fresh.jsonl", AgentID: session, PluginContract: api.DaemonAPIVersion()}, false)
	if rs != http.StatusOK {
		t.Fatalf("UNKNOWN: the architect's register = %d: %s", rs, rb)
	}
	var registration claim.RegisterResponse
	if err := json.Unmarshal(rb, &registration); err != nil {
		t.Fatalf("UNKNOWN: decode the registration %s: %v", rb, err)
	}
	if s, b := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: arch.Token, SessionID: session,
		Secret: registration.Secret, Generation: spec.Generation}, false); s != http.StatusNoContent {
		t.Fatalf("UNKNOWN: the architect's ready = %d: %s", s, b)
	}
	go fwtServeAll(agent, heard)
	fwtQuiet(r, issue, heard)
	fwtTick(r)
	fwtQuiet(r, issue, heard)
	texts := heard.all()
	words := 0
	for _, text := range texts {
		words += strings.Count(text, fwtPersonWord)
	}
	launches := len(r.rt.launchesOf(arch.Token))
	t.Logf("FWT: the architect's new session was prompted %d times, the person's word %d times, launches %d: %q", len(texts), words, launches, texts)
	want := 1
	if !board {
		want = 0
	}
	if launches != 1 {
		t.Fatalf("RED arch-launch: the architect was launched %d times, want once", launches)
	}
	if words != want {
		t.Fatalf("RED arch-word: the architect's new session heard the person's word %d times, want %d | holds %+v", words, want, r.claim(arch.Token).Pending)
	}
	t.Logf("FWT: GREEN %s", name)
}

// fwtTick applies a controller tick, so the daemon looks again.
func fwtTick(r *pauseDaemonRig) {
	r.t.Helper()
	r.mu.Lock()
	apply := r.apply
	r.mu.Unlock()
	if _, err := apply(r.ctx, "api", fmt.Sprintf("fwt-tick-%d", time.Now().UnixNano()), intake.ControllerTick{}); err != nil {
		r.t.Logf("FWT: the tick answered %v", err)
	}
}

func fwtQuiet(r *pauseDaemonRig, issue string, heard *fwtHeard) {
	last := len(heard.all())
	for still := 0; still < 4; {
		r.makeDue(record.OutboxKindSupervise, issue)
		r.makeDue(record.OutboxKindWaitDue, issue)
		time.Sleep(700 * time.Millisecond)
		if now := len(heard.all()); now != last {
			last, still = now, 0
			continue
		}
		still++
	}
}

func fwtServeAll(agent *shim, heard *fwtHeard) {
	var line []byte
	for {
		part, err := agent.lines.ReadBytes('\n')
		line = append(line, part...)
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		line = nil
		if err != nil {
			continue
		}
		var reply []shimwire.Frame
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			reply = append(reply, shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			streaming := false
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			reply = append(reply, shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Prompt:
			heard.mu.Lock()
			heard.texts = append(heard.texts, f.Message)
			heard.mu.Unlock()
			reply = append(reply, shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true}, shimwire.AgentStart{},
				shimwire.AgentEnd{}, shimwire.PromptResult{ID: f.ID, AgentInvoked: true})
		}
		for _, out := range reply {
			if agent.writer.WriteFrame(out) != nil {
				return
			}
		}
	}
}
