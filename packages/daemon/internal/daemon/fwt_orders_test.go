package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Scratch test of INFRA-8609, not for merge: the fresh session of a worker whose claim holds the word of its ended wait.
// It plays named orders on the rig of fjt_orders_test.go, with the whole daemon.

type fwtCase struct {
	set    string
	kind   string
	events string
	live   string // "": no process stands behind worker 1; "took": its own session takes the word; "turn": it is in the turn of the word
	repeat int
}

func fwtCases() []fwtCase {
	var cases []fwtCase
	add := func(set, live string, repeat int, kind string, orders ...string) {
		for _, events := range orders {
			cases = append(cases, fwtCase{set: set, kind: kind, events: events, live: live, repeat: repeat})
		}
	}
	// 1. The orders that were red, and their near neighbours.
	add("red", "", 3, "B1", "FA-S-RF", "FA-E-RF")
	add("red", "", 3, "T", "T-S-RF", "T-S-CF")
	add("near", "", 1, "B1", "FA-S-CF", "T-S-RF")
	add("near", "", 1, "B2", "FA-FB-S-RF")
	add("near", "", 1, "T", "T-E-RF", "T-E-CF")
	add("near", "", 1, "F", "T-S-RF", "T-S-CF", "T-E-RF")
	// 2. A restart of the daemon between each two events; the word already with the live agent before the stop.
	add("restart", "", 2, "B1", "FA-Z-S-Z-RF", "FA-Z-E-Z-RF")
	add("restart", "", 2, "T", "T-Z-S-Z-RF", "T-Z-S-Z-CF")
	for _, live := range []string{"took", "turn"} {
		add("live", live, 1, "B1", "FA-S-RF", "FA-E-RF")
		add("live", live, 1, "T", "T-S-RF", "T-S-CF")
	}
	add("live", "took", 1, "T", "T-Z-S-Z-RF")
	add("live", "took", 1, "B1", "FA-Z-E-Z-RF")
	// 3. A real task is pending when the fresh session comes.
	add("real", "", 2, "H", "N-S-RF", "N-S-CF", "N-E-RF")
	add("real", "", 1, "T", "N-S-RF", "T-N-S-RF", "T-S-N-RF")
	add("real", "", 1, "B1", "N-S-RF", "FA-N-S-RF", "FA-S-N-RF")
	add("real", "", 1, "H", "S-N-RF", "N-S-Z-RF")
	return cases
}

func TestFWTOrders(t *testing.T) {
	for _, c := range fwtCases() {
		for n := 1; n <= c.repeat; n++ {
			name := fmt.Sprintf("%s.%s:%s", c.set, c.kind, c.events)
			if c.live != "" {
				name = fmt.Sprintf("%s.%s.%s:%s", c.set, c.live, c.kind, c.events)
			}
			name += fmt.Sprintf(".r%d", n)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				runFWT(t, c, name)
			})
		}
	}
}

type fwtMark struct {
	event    string
	launches int
	pending  string
	task     string
}

func fwtPending(p *supervise.Delivery) string {
	switch {
	case p == nil:
		return "none"
	case p.WaitID != "":
		return "word"
	case supervise.HoldsWork(p):
		return "real"
	}
	return "news"
}

func runFWT(t *testing.T, c fwtCase, name string) {
	r := newFJTRig(t, fjtKinds[c.kind], name, nil)
	if c.live != "" {
		r.fwtLive(c.live)
	}
	var marks []fwtMark
	heardOld := false
	events := strings.Split(c.events, "-")
	for _, e := range events {
		if !r.model.allowed(e) {
			t.Fatalf("UNKNOWN: the model allows no %s after %s", e, strings.Join(r.trail, "-"))
		}
		if e == fjtRF || e == fjtCF {
			p := r.claim(r.workers[0].Token).Pending
			mark := fwtMark{event: e, launches: r.launches(), pending: fwtPending(p)}
			if p != nil {
				mark.task = p.Task
			}
			marks = append(marks, mark)
			t.Logf("FWT: at %s after %s the claim holds %s: %.400q", e, strings.Join(r.trail, "-"), mark.pending, mark.task)
		}
		r.step(e)
		if c.live != "" && !heardOld && r.model.end == "msg" && r.model.down == "" {
			r.fwtAwaitOld(c.live)
			heardOld = true
		}
	}
	if c.live != "" && !heardOld {
		t.Fatalf("UNKNOWN: the order %s did not end the wait of the live worker", c.events)
	}
	r.closing()
	r.fwtJudge(marks, slices.Contains(events, fjtN))
	t.Logf("FWT: GREEN %s | %s", name, strings.Join(r.trail, "-"))
}

// fwtLive connects a process of worker 1's own session before any event, so that the word of its wait reaches it.
func (r *fjtRig) fwtLive(mode string) {
	r.t.Helper()
	agent := r.dialShim(pauseRigBootToken(r.workers[0].Token))
	r.shim = agent
	if mode == "turn" {
		go r.fwtServeTurn(agent, r.session)
		return
	}
	go r.serve(agent, r.session, 0)
}

// fwtServeTurn plays a process that starts the turn of each prompt and does not end it.
func (r *fjtRig) fwtServeTurn(agent *shim, session string) {
	var line []byte
	inTurn := false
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
			streaming := inTurn
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			reply = append(reply, shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Prompt:
			r.heardMu.Lock()
			r.heard = append(r.heard, fjtPrompt{session: session, text: f.Message, launch: 0})
			r.heardMu.Unlock()
			inTurn = true
			reply = append(reply, shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true}, shimwire.AgentStart{})
		}
		for _, out := range reply {
			if agent.writer.WriteFrame(out) != nil {
				return
			}
		}
	}
}

func (r *fjtRig) fwtOldHeard() int {
	r.heardMu.Lock()
	defer r.heardMu.Unlock()
	n := 0
	for _, p := range r.heard {
		if p.launch == 0 && fjtOldWait(p.text) {
			n++
		}
	}
	return n
}

// fwtAwaitOld waits until the live session of worker 1 heard the end of its wait, and, in mode took, ended that turn.
func (r *fjtRig) fwtAwaitOld(mode string) {
	r.t.Helper()
	w := r.workers[0]
	if !testwait.Holds(20*time.Second, 200*time.Millisecond, func() bool {
		r.settle()
		return r.fwtOldHeard() > 0
	}) {
		r.t.Fatalf("UNKNOWN: the live session of worker 1 did not hear the end of its wait | %s", r.snap())
	}
	if mode == "took" {
		testwait.Holds(10*time.Second, 200*time.Millisecond, func() bool {
			p := r.claim(w.Token).Pending
			return p == nil || p.WaitID == ""
		})
	} else {
		time.Sleep(time.Second)
	}
	held := r.claim(w.Token)
	r.t.Logf("FWT: the live session heard the word %d times; worker 1 is %s and holds %s before the next event", r.fwtOldHeard(), held.State, fwtPending(held.Pending))
	if mode == "took" && fwtPending(held.Pending) == "word" {
		r.t.Fatalf("UNKNOWN: the live session took the word, and the claim still holds it | %s", r.snap())
	}
	if mode == "turn" && fwtPending(held.Pending) != "word" {
		r.t.Logf("FWT: NOTE: in the turn of the word the claim holds %s", fwtPending(held.Pending))
	}
}

func (r *fjtRig) fwtCounts(launch int) (task, restart, news, word int) {
	r.heardMu.Lock()
	defer r.heardMu.Unlock()
	for _, p := range r.heard {
		if p.launch != launch {
			continue
		}
		task += strings.Count(p.text, "Implement "+r.workers[0].Issue+".")
		restart += strings.Count(p.text, "retried this phase's worker")
		news += strings.Count(p.text, fjtNewWork)
		if fjtOldWait(p.text) {
			word++
		}
	}
	return task, restart, news, word
}

// fwtJudge reads the launch that followed each fresh retry.
func (r *fjtRig) fwtJudge(marks []fwtMark, hasNews bool) {
	r.t.Helper()
	for _, mark := range marks {
		n := mark.launches + 1
		if r.launches() < n {
			r.red("fwt-launch", "no launch came after the %s", mark.event)
		}
		task, restart, news, word := r.fwtCounts(n)
		r.t.Logf("FWT: launch %d after %s, which found %s: task %d, restart %d, new work %d, old word %d: %q", n, mark.event, mark.pending,
			task, restart, news, word, r.texts(n))
		switch {
		case word != 0:
			r.red("fwt-word", "the fresh launch %d heard the word of the old wait %d times", n, word)
		case mark.pending == "word" && task != 1:
			r.red("fwt-word", "the fresh launch %d after the word of the old wait was given its task %d times, want once", n, task)
		case mark.pending == "real" && strings.Contains(mark.task, fjtNewWork) && news != 1:
			r.red("fwt-real", "the fresh launch %d was given the pending new work %d times, want once", n, news)
		case mark.pending == "real" && restart != 0:
			r.red("fwt-real", "the fresh launch %d held a real task and its phase was restarted too (%d)", n, restart)
		case mark.pending == "real" && task > 1:
			r.red("fwt-real", "the fresh launch %d held a real task and was given the phase's task %d times", n, task)
		}
	}
	if hasNews {
		total := 0
		r.heardMu.Lock()
		for _, p := range r.heard {
			total += strings.Count(p.text, fjtNewWork)
		}
		r.heardMu.Unlock()
		if total != 1 {
			r.red("fwt-news", "the new work was given %d times in the whole order, want once", total)
		}
	}
}
