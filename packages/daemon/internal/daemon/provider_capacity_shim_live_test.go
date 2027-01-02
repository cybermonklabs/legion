package daemon

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProviderCapacityHoldStartsFromWorkerShimTurnOutcomesWithoutACPRoles(t *testing.T) {
	const interval = 7500 * time.Millisecond
	legion := buildLegion(t)
	r := newPacingLive(t, time.Now().Add(-5*time.Minute).Truncate(time.Minute))
	r.cfg.AdmissionCap, r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 4, 8, 1
	if len(r.cfg.ACPRoles) != 0 {
		t.Fatalf("the rig names acp_roles %v; this test needs none", r.cfg.ACPRoles)
	}
	r.o.githubAPI = admissionIssuesGitHub(t)
	keys := []string{r.key(1), r.key(2), r.key(3), r.key(4)}
	blocker := r.key(99)
	r.board.place(blocker, "in_progress", "", false)
	for i, key := range keys {
		r.board.show(key, "todo")
		if i == 3 {
			r.board.block(key, []string{blocker})
		}
	}
	record := &built{}
	r.o.runtime = fakeRuntime(r.rt, record).runtime
	r.boot()
	awaitCapacityLiveAdmissions(t, r, 3, 2)
	for i := range 2 {
		r.clock.advanceTo(r.origin.Add(time.Duration(i) * interval))
		testwait.Eventually(t, fmt.Sprintf("%d runtime starts", i+1), func() bool { return len(r.rt.launches()) == i+1 })
	}
	launches := r.rt.launches()
	first := connectCapacityShim(t, r, record, launches[0].claim, 0)
	second := connectCapacityShim(t, r, record, launches[1].claim, 1)
	prompt := testwait.Receive(t, "the first prompt of "+string(first.token), first.prompts)

	noHold := func(after string) {
		t.Helper()
		if hold := readCapacityLiveHold(t, r); hold != nil {
			t.Fatalf("after %s, provider capacity holds: %+v", after, hold)
		}
	}
	first.report(r, 1, 429)
	noHold("one refusal")
	first.report(r, 1, 429)
	noHold("one refusal reported twice")
	first.endPrompt(prompt, 1, 429)
	testwait.Eventually(t, "the daemon to read the refused prompt result of "+string(first.token), func() bool {
		for _, line := range capacityLiveLines(t, r, "supervise: the turn this task's prompt ran ended in a provider error; the task is kept and sent again") {
			if line["delivery"] == prompt.DeliveryID {
				return true
			}
		}
		return false
	})
	noHold("the prompt result of the turn already reported")
	second.report(r, 1, 529)
	noHold("one refusal from each of two claims")

	second.report(r, 2, 429)
	at := r.clock.Now()
	until := at.Add(2 * time.Minute)
	hold := testwait.Until(t, fmt.Sprintf("HOLD-START: three worker-shim refusals from two claims to start a hold until %s", until),
		func() (*capacityLiveHold, bool) {
			hold := readCapacityLiveHold(t, r)
			return hold, hold != nil
		})
	if !hold.Until.Equal(until) || hold.HeldWakes != 1 {
		t.Fatalf("hold = %+v; want the deadline %s and the one paced start that waits", hold, until)
	}
	want := []capacityLiveRefusal{
		{Claim: string(first.token), Status: 429, At: at},
		{Claim: string(second.token), Status: 529, At: at},
		{Claim: string(second.token), Status: 429, At: at},
	}
	if !sameCapacityLiveCause(hold.Cause, want) {
		t.Fatalf("hold cause = %+v, want %+v", hold.Cause, want)
	}
	testwait.Eventually(t, "one logged beginning of the hold", func() bool {
		return len(capacityLiveLines(t, r, capacityHoldBeganLine)) == 1
	})
	unblockCapacityLiveIssues(t, r, blocker, keys[3:])
	testwait.Eventually(t, "the unblocked root held back by provider capacity", func() bool {
		hold := readCapacityLiveHold(t, r)
		return hold != nil && hold.HeldAdmissions == 1
	})
	checkCapacityLiveStateCommand(t, r, legion, until, 1, 1, want)
	r.clock.advanceTo(r.origin.Add(2 * interval))
	if starts := len(r.rt.launches()); starts != 2 {
		t.Fatalf("at the third start's paced time during the hold, %d starts; want two", starts)
	}

	r.d.stop()
	ended := capacityLiveLines(t, r, capacityHoldEndedLine)
	if len(ended) != 1 || ended[0]["cause"] != "daemon stopped" || !capacityLiveTime(t, ended[0]["until"]).Equal(until) {
		t.Fatalf("the daemon stopped during the hold until %s and logged %v, want one end with cause \"daemon stopped\" naming that deadline", until, ended)
	}
	rebindHeldPorts(t, &r.cfg)
	r.mu.Lock()
	r.sup = nil
	r.mu.Unlock()
	r.boot()
	if starts := capacityLiveLines(t, r, capacityHoldNoneAtStartLine); len(starts) != 2 {
		t.Fatalf("two daemon starts logged %d lines %q, want one for each start", len(starts), capacityHoldNoneAtStartLine)
	}
	noHold("the daemon restarted during the hold")
	if out := capacityLiveStateCommand(t, r, legion, "--json"); strings.Contains(out, `"capacityHold"`) {
		t.Fatalf("after the restart, legion state --json printed %q, want no capacityHold", out)
	}
	if out := capacityLiveStateCommand(t, r, legion); strings.Contains(out, "provider capacity hold") {
		t.Fatalf("after the restart, legion state printed %q, want no provider capacity hold line", out)
	}
	third := r.token(keys[2], claim.RoleArchitect)
	testwait.Eventually(t, "the start of "+string(third)+" that the hold kept back, once the restart ended the hold", func() bool {
		return slices.ContainsFunc(r.rt.launches(), func(l waveLaunch) bool { return l.claim == third && !l.resumed })
	})
	noHold("the restart released the held start")
}

func sameCapacityLiveCause(got, want []capacityLiveRefusal) bool {
	byClaimAndStatus := func(a, b capacityLiveRefusal) int {
		return cmp.Or(cmp.Compare(a.Claim, b.Claim), cmp.Compare(a.Status, b.Status), a.At.Compare(b.At))
	}
	got, want = slices.Clone(got), slices.Clone(want)
	slices.SortFunc(got, byClaimAndStatus)
	slices.SortFunc(want, byClaimAndStatus)
	return slices.EqualFunc(got, want, func(a, b capacityLiveRefusal) bool {
		return a.Claim == b.Claim && a.Status == b.Status && a.At.Equal(b.At)
	})
}

func capacityLiveStateCommand(t *testing.T, r *pacingLive, legion string, flags ...string) string {
	t.Helper()
	args := slices.Concat([]string{"state", "--operator-token-file", r.cfg.OperatorTokenFile, "--port", strconv.Itoa(r.cfg.Port)}, flags)
	ran := legionRun(legion, args...)
	if ran.err != nil || ran.code != 0 {
		t.Fatalf("legion %s exited %d (%v), printing %q and %q", strings.Join(args, " "), ran.code, ran.err, ran.stdout, ran.stderr)
	}
	return ran.stdout
}

func checkCapacityLiveStateCommand(t *testing.T, r *pacingLive, legion string, until time.Time, wakes, admissions int, cause []capacityLiveRefusal) {
	t.Helper()
	out := capacityLiveStateCommand(t, r, legion, "--json")
	var state struct {
		Hold *capacityLiveHold `json:"capacityHold"`
	}
	if err := json.Unmarshal([]byte(out), &state); err != nil {
		t.Fatalf("legion state --json printed %q: %v", out, err)
	}
	if hold := state.Hold; hold == nil || !hold.Until.Equal(until) || hold.HeldWakes != wakes || hold.HeldAdmissions != admissions ||
		!sameCapacityLiveCause(hold.Cause, cause) {
		t.Fatalf("legion state --json shows the hold %+v; want the deadline %s, %d held wakes, %d held admissions and the cause %+v",
			state.Hold, until, wakes, admissions, cause)
	}
	plain := capacityLiveStateCommand(t, r, legion)
	want := []string{fmt.Sprintf("provider capacity hold until %s: %d wakes and %d admissions held", until.UTC().Format(time.RFC3339), wakes, admissions)}
	for _, refusal := range cause {
		want = append(want, fmt.Sprintf("  %s received HTTP %d at %s", refusal.Claim, refusal.Status, refusal.At.UTC().Format(time.RFC3339)))
	}
	lines := strings.Split(plain, "\n")
	for _, line := range want {
		if !slices.Contains(lines, line) {
			t.Fatalf("legion state printed %q, want the line %q", plain, line)
		}
	}
}

type capacityShim struct {
	t          *testing.T
	token      claim.Token
	session    string
	secret     string
	generation uint64
	sh         *shim
	write      sync.Mutex
	streaming  atomic.Bool
	prompts    chan shimwire.Prompt
}

func connectCapacityShim(t *testing.T, r *pacingLive, record *built, token claim.Token, i int) *capacityShim {
	t.Helper()
	launch := lastLaunch(t, r.rt.fake(), token)
	record.mu.Lock()
	address := record.address
	record.mu.Unlock()
	session := fmt.Sprintf("ses_capacity_shim_%d", i+1)
	r.notices.holds(string(token), session)
	w := &capacityShim{t: t, token: token, session: session, generation: launch.Generation,
		sh: dialShim(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	w.secret = registered.Secret
	w.sh.serve(w.serve)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: w.secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	return w
}

func (w *capacityShim) serve() {
	for {
		line, err := w.sh.lines.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			w.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			streaming := w.streaming.Load()
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			w.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Prompt:
			w.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
			w.streaming.Store(true)
			w.send(shimwire.AgentStart{DeliveryID: f.DeliveryID})
			select {
			case w.prompts <- f:
			default:
			}
		}
	}
}

func (w *capacityShim) send(frame shimwire.Frame) error {
	w.write.Lock()
	defer w.write.Unlock()
	return w.sh.writer.WriteFrame(frame)
}

func (w *capacityShim) report(r *pacingLive, sequence uint64, status int) {
	w.t.Helper()
	code, body := r.d.request(http.MethodPost, "/legion/v1/claims/turn-outcome", claim.TurnOutcomeRequest{
		AgentCaller: claim.AgentCaller{ClaimToken: w.token, SessionID: w.session, Secret: w.secret},
		Generation:  w.generation, Sequence: sequence, Outcome: claim.TurnRefused,
		Message: fmt.Sprintf("the provider answered HTTP %d", status), HTTPStatus: status,
	}, false)
	if code != http.StatusOK {
		w.t.Fatalf("turn outcome %d of %s = %d %s, want 200", sequence, w.token, code, body)
	}
}

func (w *capacityShim) endPrompt(prompt shimwire.Prompt, sequence uint64, status int) {
	w.t.Helper()
	w.streaming.Store(false)
	for _, frame := range []shimwire.Frame{
		shimwire.AgentEnd{},
		shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true, TurnSequence: sequence, Error: &shimwire.PromptError{
			Message: fmt.Sprintf("the provider answered HTTP %d", status), HTTPStatus: status, Retryable: true}},
	} {
		if err := w.send(frame); err != nil {
			w.t.Fatalf("send %s for %s: %v", frame.FrameType(), w.token, err)
		}
	}
}
