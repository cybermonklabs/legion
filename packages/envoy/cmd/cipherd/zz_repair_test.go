//go:build unix

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	repairMailEvery = time.Second
	repairStream    = "KV_" + native.TransfersBucket
	gapLetter       = "some messages can have been lost or left behind"
)

type repairs struct {
	*full
	operator string
	wait     sync.WaitGroup
	stop     chan struct{}
}

type repairAgent struct {
	*fullAgent
	r     *repairs
	ends  chan struct{}
	since time.Time
	side  string
}

func (r *repairs) run(name string, args ...string) batchRun {
	return r.runAt(r.signIn, r.operator, name, args...)
}

func (r *repairs) runAt(signIn, operator, name string, args ...string) batchRun {
	c := exec.CommandContext(r.t.Context(), r.admin, append(append([]string{"session", "repair"}, args...), "--servers", r.hub, "--sign-in-url", signIn, "--token-file", r.token, "--operator-token-file", operator, "--served-roles", "all")...)
	var out, errout bytes.Buffer
	c.Stdout, c.Stderr = &out, &errout
	began := time.Now()
	_ = c.Run()
	run := batchRun{out.String(), errout.String(), c.ProcessState.ExitCode(), time.Since(began)}
	r.t.Logf("RESULT %s: repair %s: exit %d after %s: %s", name, strings.Join(args, " "), run.code, run.took.Round(time.Millisecond), oneLine(run.out))
	r.t.Logf("%s: progress:\n%s", name, run.errout)
	return run
}

func oneLine(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "\n", " | ") }

func (r *repairs) wants(name string, run batchRun, code int, has ...string) {
	r.t.Helper()
	for _, text := range has {
		if !strings.Contains(run.out, text) {
			r.t.Errorf("%s: the output lacks %q:\n%s", name, text, run.out)
		}
	}
	if run.code != code {
		r.t.Errorf("%s: exit %d, want %d:\n%s%s", name, run.code, code, run.errout, run.out)
	}
}

func (r *repairs) record(id string) (raw []byte, revision uint64) {
	stored, err := r.js.GetLastMsg(repairStream, movesRecords+id)
	if err != nil {
		return nil, 0
	}
	return stored.Data, stored.Sequence
}

func (r *repairs) put(id string, raw []byte) {
	if _, err := r.js.Publish(movesRecords+id, raw); err != nil {
		r.t.Errorf("put the record of %s: %v", id, err)
	}
}

func (r *repairs) damage(id, how string) {
	switch how {
	case "damaged":
		r.put(id, []byte(`{"v":1,"state":"clo`))
	case "missing":
		if err := r.js.PurgeStream(repairStream, &nats.StreamPurgeRequest{Subject: movesRecords + id}); err != nil {
			r.t.Errorf("remove the record of %s: %v", id, err)
		}
		if raw, _ := r.record(id); raw != nil {
			r.t.Errorf("the record of %s is still there", id)
		}
	case "unknown":
		raw, err := native.EncodeTransfer(native.Transfer{State: native.TransferUnknown, SessionID: id})
		if err != nil {
			r.t.Error(err)
			return
		}
		r.put(id, raw)
	}
}

func (r *repairs) state(id string) string {
	raw, revision := r.record(id)
	path := r.readPath(r.t, r.brokers[0], id)
	return fmt.Sprintf("record %d of %d bytes, path %v, link %v, changes %v", revision, len(raw), path["path"], path["link"], path["changes"])
}

func (r *repairs) checks(name, id string, code int, has ...string) {
	before := r.state(id)
	run := r.run(name+", dry run", id, "--check")
	r.wants(name+", dry run", run, code, has...)
	if after := r.state(id); after != before {
		r.t.Errorf("%s: the dry run wrote:\n%s\n%s", name, before, after)
	}
}

func (r *repairs) inOrder(name, id string) {
	before := r.state(id)
	r.wants(name+", again", r.run(name+", again", id), 0, "in order: ", "Nothing was written.")
	if after := r.state(id); after != before {
		r.t.Errorf("%s: the second run wrote:\n%s\n%s", name, before, after)
	}
}

func (r *repairs) agent(name string) *repairAgent {
	a := &repairAgent{fullAgent: r.agentsOf(name, 1)[0], r: r, ends: make(chan struct{}), side: "legacy"}
	r.every(&r.wait, r.stop, repairMailEvery, 0, func(k int) {
		topic := contracts.LegacyAgentSubject(a.id)
		if k%2 == 1 {
			topic = a.batchSession.follows
		}
		r.sends("agent", topic, "", a.fullAgent)
	})
	r.every(&r.wait, r.stop, 2*time.Minute, time.Minute, func(int) { a.mints() })
	r.wait.Go(func() {
		for k := 0; ; k++ {
			select {
			case <-r.stop:
				return
			case <-time.After(2 * time.Second):
			}
			r.renewToken(a.jobAgent, k)
			a.jobAgent.mu.Lock()
			told := a.told
			a.jobAgent.mu.Unlock()
			switch {
			case told == "native" && a.side != "native":
				if err := a.startsNative(); err != nil {
					r.t.Errorf("%s does not start on native: %v", a.id, err)
					continue
				}
				a.turns("native")
			case told == "legacy":
				if a.side == "native" {
					a.stops()
				}
				a.away.Store(false)
				status, text := r.beat(a.jobAgent)
				a.hears(fmt.Sprintf("its registration: %d %s", status, jobReason(status, text)))
				if status == http.StatusOK && a.side != "legacy" {
					a.turns("legacy")
				}
			case told != "native":
				a.hears("a token names " + told)
			}
		}
	})
	return a
}

func (a *repairAgent) turns(side string) {
	a.lock.Lock()
	a.side = side
	a.lock.Unlock()
	a.r.t.Logf("%s: the program of %s is on %s", time.Now().UTC().Format(time.TimeOnly), a.id, side)
}

func (a *repairAgent) isOn(t *testing.T, side string) {
	t.Helper()
	testwait.WithinPolling(t, 2*time.Minute, 200*time.Millisecond, a.id+" to be on "+side, func() bool {
		a.lock.Lock()
		defer a.lock.Unlock()
		return a.side == side
	})
}

func (r *repairs) moves(name string, a *repairAgent, to string) {
	run := r.command(a.id, moveTo(to)...)
	r.t.Logf("RESULT %s: move %s --to %s: exit %d after %s: %s", name, a.id, to, run.code, run.took.Round(time.Millisecond), oneLine(run.out))
	if run.code != 0 {
		r.t.Errorf("%s: the move of %s to %s ended with %d:\n%s%s", name, a.id, to, run.code, run.errout, run.out)
	}
}

func (r *repairs) consumersOf(a *repairAgent) (names []string) {
	for info := range r.js.Consumers(bus.Stream) {
		if info.Config.Durable != "" && slices.Contains(info.Config.FilterSubjects, a.batchSession.follows) {
			names = append(names, info.Name)
		}
	}
	return names
}

func (a *repairAgent) count(since time.Time) (mail, gaps, letters int) {
	a.lock.Lock()
	for _, g := range a.got {
		if g.at.After(since) {
			mail++
		}
	}
	for _, e := range a.line {
		if e.at.After(since) && strings.HasPrefix(e.what, "the gap is") {
			gaps++
			a.r.t.Logf("%s: %s: %s", a.id, e.at.UTC().Format("15:04:05.000"), e.what)
		}
	}
	a.lock.Unlock()
	a.batchSession.mu.Lock()
	defer a.batchSession.mu.Unlock()
	for _, h := range a.heard {
		if h.at.After(since) {
			mail++
		}
	}
	for _, text := range a.texts {
		if text.at.After(since) {
			if strings.Contains(text.text, gapLetter) {
				letters++
			}
			a.r.t.Logf("%s: %s: on the old side: %.600s", a.id, text.at.UTC().Format("15:04:05.000"), oneLine(text.text))
		}
	}
	return mail, gaps, letters
}

type repairTotals struct{ sent, never, both, twiceOld, twiceNew int }

func (a *repairAgent) totals() (n repairTotals, examples []string) {
	a.batchSession.mu.Lock()
	old := map[int][]time.Time{}
	for _, h := range a.heard {
		old[h.n] = append(old[h.n], h.at)
	}
	a.batchSession.mu.Unlock()
	a.lock.Lock()
	defer a.lock.Unlock()
	got, byNumber := map[uint64][]time.Time{}, map[int][]time.Time{}
	for _, g := range a.got {
		if g.n > 0 {
			byNumber[g.n] = append(byNumber[g.n], g.at)
		} else {
			got[g.seq] = append(got[g.seq], g.at)
		}
	}
	times := func(all []time.Time) string {
		var said []string
		for _, at := range all {
			said = append(said, at.UTC().Format("15:04:05.000"))
		}
		return strings.Join(said, " ")
	}
	for _, m := range a.sent {
		n.sent++
		o, g := old[m.n], byNumber[m.n]
		if len(g) == 0 && m.seq != 0 {
			g = got[m.seq]
		}
		switch {
		case len(o)+len(g) == 1:
			continue
		case len(o)+len(g) == 0:
			n.never++
		case len(o) > 0 && len(g) > 0:
			n.both++
		case len(o) > 1:
			n.twiceOld++
		default:
			n.twiceNew++
		}
		if len(examples) < 16 {
			examples = append(examples, fmt.Sprintf("        message %d on %s, sent %s: old side at [%s], new side at [%s]", m.seq, m.topic, m.at.UTC().Format("15:04:05.000"), times(o), times(g)))
		}
	}
	return n, examples
}

func (r *repairs) missing(agents []*repairAgent) (missing int) {
	for _, a := range agents {
		n, _ := a.totals()
		missing += n.never
	}
	return missing
}

func newRepairs(t *testing.T) *repairs {
	r := &repairs{full: newFull(t, pathBuild("7s"), loginConnectionsInProduction, projectaccess.MemberFull, fullOldMail), stop: make(chan struct{})}
	r.operator = filepath.Join(t.TempDir(), "operator")
	if err := os.WriteFile(r.operator, []byte(r.operatorToken(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *repairs) judgesAll(agents []*repairAgent, mayComeAgain ...*repairAgent) {
	t := r.t
	for _, a := range agents {
		n, examples := a.totals()
		t.Logf("RESULT mail of %s, now on %s: %d sent, %d never came, %d came on both sides, %d twice on the old side, %d twice on the new", a.id, a.side, n.sent, n.never, n.both, n.twiceOld, n.twiceNew)
		if len(examples) > 0 {
			t.Logf("%s:\n%s", a.id, strings.Join(examples, "\n"))
		}
		if n.never > 0 || n.both+n.twiceOld+n.twiceNew > 0 && !slices.Contains(mayComeAgain, a) {
			t.Errorf("%s: mail is lost or came twice: %+v", a.id, n)
		}
		a.lock.Lock()
		t.Logf("%s heard %s", a.id, batchCounts(a.words))
		a.lock.Unlock()
	}
}

func TestZRepairs(t *testing.T) {
	r := newRepairs(t)
	fanoutBegan := time.Now()
	named := map[string]*repairAgent{}
	var all []*repairAgent
	make1 := func(name string) *repairAgent {
		a := r.agent(name)
		named[name], all = a, append(all, a)
		return a
	}
	onNative := []string{"damaged", "missing", "unknown", "racing", "silent", "denied", "later", "allone", "alltwo", "allbeside", "aside", "backstands", "backgone", "backmissing"}
	for _, name := range append(slices.Clone(onNative), "never", "neverunknown") {
		make1(name)
	}
	cuts := []time.Duration{300 * time.Millisecond, 1500 * time.Millisecond, 3 * time.Second, 5 * time.Second, 7 * time.Second, 9 * time.Second}
	for k := range cuts {
		make1(fmt.Sprintf("killed%d", k))
		make1(fmt.Sprintf("paused%d", k))
		make1(fmt.Sprintf("backpaused%d", k))
		onNative = append(onNative, fmt.Sprintf("backpaused%d", k))
	}
	testwait.Pause(time.Until(fanoutBegan.Add(75 * time.Second)))

	r.enters("1 over to native")
	r.together(onNative, func(name string) { r.moves("the first move", named[name], "native"); named[name].isOn(t, "native") })
	testwait.Pause(10 * time.Second)
	r.enters("2 some go back")
	r.together([]string{"backstands", "backgone", "backmissing"}, func(name string) { r.moves("the way back", named[name], "legacy"); named[name].isOn(t, "legacy") })
	testwait.Pause(15 * time.Second)

	r.enters("3 the repairs")
	var acts sync.WaitGroup
	act := func(name string, do func(a *repairAgent)) { acts.Go(func() { do(named[name]) }) }
	for _, how := range []string{"damaged", "missing", "unknown"} {
		act(how, func(a *repairAgent) {
			began := time.Now()
			r.damage(a.id, how)
			testwait.Pause(15 * time.Second)
			waited, _, _ := a.count(began)
			t.Logf("RESULT %s: in the 15 s after the damage, %d messages came", how, waited)
			r.checks(how, a.id, 0, "would repair: native serves "+a.id+", change 1. It goes on where it was. Nothing was written.")
			repaired := time.Now()
			r.wants(how, r.run(how, a.id), 0, "repaired: native serves "+a.id+", change 1. It goes on where it was.\n")
			r.inOrder(how, a.id)
			testwait.Pause(40 * time.Second)
			mail, gaps, _ := a.count(repaired)
			t.Logf("RESULT %s: in the 40 s after the repair, %d messages came and %d gaps", how, mail, gaps)
			if gaps > 0 {
				t.Errorf("%s: the agent hears of %d gaps after the repair", how, gaps)
			}
			r.moves(how+", back after its repair", a, "legacy")
			a.isOn(t, "legacy")
			testwait.Pause(15 * time.Second)
			r.moves(how+", over again", a, "native")
			a.isOn(t, "native")
		})
	}
	act("racing", func(a *repairAgent) {
		r.damage(a.id, "damaged")
		var two sync.WaitGroup
		runs := make([]batchRun, 4)
		for k := range runs {
			two.Go(func() { runs[k] = r.run(fmt.Sprintf("racing, run %d", k), a.id) })
		}
		two.Wait()
		for k, run := range runs {
			if run.code != 0 || !strings.Contains(run.out, "native serves "+a.id+", change 1") {
				t.Errorf("racing: run %d ended with %d:\n%s%s", k, run.code, run.errout, run.out)
			}
		}
		r.inOrder("racing", a.id)
	})
	act("silent", func(a *repairAgent) {
		r.damage(a.id, "damaged")
		mute := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
			select {
			case <-request.Context().Done():
			case <-r.stop:
			}
		}))
		t.Cleanup(mute.Close)
		before := r.state(a.id)
		run := r.runAt(mute.URL, r.operator, "a silent sign-in service", a.id)
		r.wants("a silent sign-in service", run, 1, "refused: ", "Nothing was written.", "sign_in_unread: the sign-in service does not answer")
		if run.took < 3*time.Minute || run.took > 4*time.Minute {
			t.Errorf("with a silent sign-in service the command ended after %s", run.took)
		}
		if after := r.state(a.id); after != before {
			t.Errorf("with a silent sign-in service the command wrote:\n%s\n%s", before, after)
		}
		r.wants("the sign-in service answers again", r.run("the sign-in service answers again", a.id), 0, "repaired: native serves "+a.id+", change 1. It goes on where it was.\n")
	})
	act("denied", func(a *repairAgent) {
		r.damage(a.id, "damaged")
		before := r.state(a.id)
		r.wants("the mover's token as the operator's", r.runAt(r.signIn, r.token, "the mover's token as the operator's", a.id), 1, "not_operator: ", "Nothing was written.")
		if after := r.state(a.id); after != before {
			t.Errorf("without the operator's token the command wrote:\n%s\n%s", before, after)
		}
		r.wants("denied", r.run("with the operator's token", a.id), 0, "repaired: native serves "+a.id+", change 1. It goes on where it was.\n")
	})
	for _, name := range []string{"never", "neverunknown"} {
		act(name, func(a *repairAgent) {
			how := map[string]string{"never": "damaged", "neverunknown": "unknown"}[name]
			began := time.Now()
			r.damage(a.id, how)
			testwait.Pause(15 * time.Second)
			waited, _, _ := a.count(began)
			t.Logf("RESULT %s: in the 15 s after the damage, %d messages came", name, waited)
			r.checks(name, a.id, 0, "would repair: legacy serves "+a.id+". It goes on where it was. Nothing was written.")
			repaired := time.Now()
			r.wants(name, r.run(name, a.id), 0, "repaired: legacy serves "+a.id+". It goes on where it was.\n")
			r.inOrder(name, a.id)
			testwait.Pause(15 * time.Second)
			if _, gaps, letters := a.count(repaired); gaps+letters > 0 {
				t.Errorf("%s: after the repair the agent hears of %d gaps and %d letters", name, gaps, letters)
			}
			r.moves(name+", after its repair", a, "native")
			a.isOn(t, "native")
		})
	}
	for _, name := range []string{"backstands", "backmissing"} {
		act(name, func(a *repairAgent) {
			before := r.consumersOf(a)
			began := time.Now()
			r.damage(a.id, map[string]string{"backstands": "damaged", "backmissing": "missing"}[name])
			testwait.Pause(15 * time.Second)
			waited, _, _ := a.count(began)
			t.Logf("RESULT %s: in the 15 s after the damage, %d messages came", name, waited)
			r.checks(name, a.id, 0, "would repair: legacy serves "+a.id+", change 2. It goes on where it was.")
			repaired := time.Now()
			r.wants(name, r.run(name, a.id), 0, "repaired: legacy serves "+a.id+", change 2. It goes on where it was.\n", "messages may be missing since ", "and the agent is told")
			r.inOrder(name, a.id)
			testwait.Pause(40 * time.Second)
			mail, _, letters := a.count(repaired)
			t.Logf("RESULT %s: in the 40 s after the repair, %d messages came, and %d letters of a gap; its consumers were %v and are %v", name, mail, letters, before, r.consumersOf(a))
			if letters != 1 {
				t.Errorf("%s: %d letters of a gap, want 1", name, letters)
			}
			r.moves(name+", over again after its repair", a, "native")
			a.isOn(t, "native")
		})
	}
	act("backgone", func(a *repairAgent) {
		r.damage(a.id, "damaged")
		testwait.Pause(3 * time.Second)
		for _, name := range r.consumersOf(a) {
			if err := r.js.DeleteConsumer(bus.Stream, name); err != nil {
				t.Error(err)
			}
		}
		gone := time.Now()
		testwait.Pause(15 * time.Second)
		waited, _, _ := a.count(gone)
		t.Logf("RESULT backgone: in the 15 s after its consumer went, %d messages came, and it has the consumers %v", waited, r.consumersOf(a))
		r.checks("backgone", a.id, 0, "would repair: ")
		repaired := time.Now()
		r.wants("backgone", r.run("backgone", a.id), 0, "repaired: legacy serves "+a.id+" after ", ", change 2")
		r.inOrder("backgone", a.id)
		testwait.Pause(30 * time.Second)
		mail, _, letters := a.count(repaired)
		t.Logf("RESULT backgone: in the 30 s after the repair, %d messages came, and %d letters of a gap", mail, letters)
		if letters != 1 {
			t.Errorf("backgone: %d letters of a gap, want 1, since its lost record can have held one", letters)
		}
	})
	for k, cut := range cuts {
		act(fmt.Sprintf("killed%d", k), func(a *repairAgent) { r.cutMove(a, "native", cut, false) })
		act(fmt.Sprintf("paused%d", k), func(a *repairAgent) { r.cutMove(a, "native", cut, true) })
		act(fmt.Sprintf("backpaused%d", k), func(a *repairAgent) { r.cutMove(a, "legacy", cut, true) })
	}
	acts.Wait()

	r.enters("4 the repair of all")
	later, kept := named["later"], []byte(nil)
	kept, _ = r.record(later.id)
	r.put(later.id, []byte(`{"v":9}`))
	for _, name := range []string{"allone", "alltwo", "allbeside", "aside"} {
		r.damage(named[name].id, map[string]string{"allone": "damaged", "alltwo": "unknown", "allbeside": "missing", "aside": "damaged"}[name])
	}
	r.wants("the dry run for all", r.run("the dry run for all", "--all", "--check"), 1, "would repair: ", "Nothing was written.", later.id+": refused: later_version")
	var beside sync.WaitGroup
	beside.Go(func() {
		r.wants("beside the run for all", r.run("beside the run for all", named["allbeside"].id), 0, "native serves "+named["allbeside"].id)
	})
	r.wants("the run for all", r.run("the run for all", "--all", "--without", named["aside"].id), 1, "repaired: ", later.id+": refused: later_version", "set aside "+named["aside"].id)
	beside.Wait()
	for _, name := range []string{"allone", "alltwo", "allbeside"} {
		r.inOrder(name, named[name].id)
	}
	if raw, _ := r.record(named["aside"].id); string(raw) != `{"v":1,"state":"clo` {
		t.Errorf("without a restore the command wrote the record of a session set aside: %s", raw)
	}
	r.put(later.id, kept)
	r.wants("the session that was set aside", r.run("the session that was set aside", named["aside"].id), 0, "repaired: native serves "+named["aside"].id+", change 1. It goes on where it was.\n")
	r.wants("the last run for all", r.run("the last run for all", "--all"), 0, "repaired: 0 records. Nothing is left.\n")

	r.ends(all, named["backgone"])
}

func (r *repairs) together(names []string, do func(name string)) {
	var wait sync.WaitGroup
	for _, name := range names {
		wait.Go(func() { do(name) })
	}
	wait.Wait()
}

func (r *repairs) cutMove(a *repairAgent, to string, after time.Duration, pauses bool) {
	t := r.t
	name := fmt.Sprintf("%s, cut %s into its move to %s", a.id, after, to)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, r.admin, append([]string{"session", "move", a.id, "--servers", r.hub, "--sign-in-url", r.signIn, "--token-file", r.token}, moveTo(to)...)...)
	var out, errout bytes.Buffer
	c.Stdout, c.Stderr = &out, &errout
	if err := c.Start(); err != nil {
		t.Error(err)
		return
	}
	testwait.Pause(after)
	if pauses {
		_ = c.Process.Signal(syscall.SIGSTOP)
		testwait.Pause(300 * time.Millisecond)
	} else {
		_ = c.Process.Kill()
		_ = c.Wait()
	}
	raw, _ := r.record(a.id)
	was := "no record"
	if record, err := native.DecodeTransfer(raw); err == nil {
		was = fmt.Sprintf("%s at step %q, change %+v", record.State, record.Step, record.Change)
	}
	t.Logf("RESULT %s: it was cut with %s; path %v; its progress: %s", name, was, r.readPath(t, r.brokers[0], a.id)["path"], oneLine(errout.String()))
	r.damage(a.id, "damaged")
	testwait.Pause(2 * time.Second)
	run := r.run(name, a.id)
	r.wants(name, run, 0, "repaired: ")
	r.inOrder(name, a.id)
	if pauses {
		path := r.state(a.id)
		_ = c.Process.Signal(syscall.SIGCONT)
		_ = c.Wait()
		t.Logf("RESULT %s: the earlier run went on and ended with %d: %s; progress %s", name, c.ProcessState.ExitCode(), oneLine(out.String()), oneLine(errout.String()))
		t.Logf("RESULT %s: before it went on: %s; after: %s", name, path, r.state(a.id))
		r.wants(name+", after the earlier run", r.run(name+", after the earlier run", a.id), 0)
	}
}

type addressRelay struct {
	url string
	to  atomic.Value
}

type addressRelays []*addressRelay

func newRelays(t *testing.T, count int) addressRelays {
	t.Helper()
	relays := make(addressRelays, count)
	for i := range relays {
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		relay := &addressRelay{url: "http://" + listener.Addr().String()}
		relays[i] = relay
		go func() {
			for {
				client, err := listener.Accept()
				if err != nil {
					return
				}
				go relay.carries(client)
			}
		}()
	}
	return relays
}

func (r *addressRelay) carries(client net.Conn) {
	defer client.Close()
	to, _ := r.to.Load().(string)
	server, err := net.Dial("tcp", to)
	if err != nil {
		return
	}
	defer server.Close()
	go func() {
		defer server.Close()
		defer client.Close()
		_, _ = io.Copy(server, client)
	}()
	_, _ = io.Copy(client, server)
}

func (r addressRelays) starts(t *testing.T, s *pathStand, settings []string) {
	t.Helper()
	each := make([][]string, len(r))
	for i, relay := range r {
		each[i] = append(slices.Clone(settings), "BROKER_PUBLIC_URL="+relay.url)
	}
	s.start(t, each...)
	for i, relay := range r {
		relay.to.Store(s.brokers[i].Addr)
	}
}

func (r *repairs) restarts(also ...string) {
	r.relays.starts(r.t, r.pathStand, slices.Concat(r.deployed, also))
}

func TestZRestoreForAll(t *testing.T) {
	r := newRepairs(t)
	fanoutBegan := time.Now()
	named := map[string]*repairAgent{}
	var all []*repairAgent
	before := []string{"before0", "before1", "before2", "backbefore", "backafter", "openback"}
	after := []string{"after0", "after1", "after2", "damagedafter", "missingafter", "backagain"}
	for _, name := range slices.Concat(before, after, []string{"open", "never0", "never1"}) {
		named[name] = r.agent(name)
		all = append(all, named[name])
	}
	testwait.Pause(time.Until(fanoutBegan.Add(75 * time.Second)))
	over := func(name string) { r.moves("before the restore", named[name], "native"); named[name].isOn(t, "native") }
	back := func(name string) { r.moves("before the restore", named[name], "legacy"); named[name].isOn(t, "legacy") }
	r.enters("1 moves before the backup")
	r.together(before, over)
	r.together([]string{"backbefore"}, back)
	r.copyPathTables(t, false)
	r.enters("2 moves after the backup")
	r.together(after, over)
	r.together([]string{"backafter", "backagain"}, back)
	r.cutsOpen(named["open"], "native", 6*time.Second)
	r.cutsOpen(named["openback"], "legacy", 6*time.Second)
	named["openask"] = r.agent("openask")
	all = append(all, named["openask"])
	testwait.Pause(5 * time.Second)
	r.opens(named["openask"])
	testwait.Pause(10 * time.Second)

	r.enters("3 the sign-in service is restored, and nobody may sign in")
	began := time.Now()
	r.restarts(restores)
	r.copyPathTables(t, true)
	r.damage(named["damagedafter"].id, "damaged")
	r.damage(named["missingafter"].id, "missing")
	for _, a := range all {
		t.Logf("RESULT after the restore %s: %s", a.id, r.state(a.id))
	}
	for name, places := range map[string]int{"before0": 1, "backbefore": 2, "backafter": 1, "after0": 0, "backagain": 0, "openback": 1, "open": 0} {
		changes, _ := r.readPath(t, r.brokers[0], named[name].id)["changes"].([]any)
		if len(changes) != places {
			t.Fatalf("the restore left %s with %d changes, want %d: it tests nothing", name, len(changes), places)
		}
	}
	states := map[string]string{}
	for _, a := range all {
		states[a.id] = r.state(a.id)
	}
	r.wants("the dry run", r.run("the dry run", "--all", "--check"), 0, "would set ", "Nothing was written.")
	for _, a := range all {
		if now := r.state(a.id); now != states[a.id] {
			t.Errorf("the dry run wrote: %s\n%s", states[a.id], now)
		}
	}
	first := r.run("the run that gives the paths", "--all")
	r.wants("the run that gives the paths", first, 75, "None left.")
	want := map[string]string{
		"before0": "native 1", "before1": "native 1", "before2": "native 1", "backbefore": "legacy 2", "backafter": "legacy 2",
		"after0": "native 1", "after1": "native 1", "after2": "native 1", "damagedafter": "native 1", "missingafter": "native 1", "backagain": "legacy 2",
	}
	for name, wanted := range want {
		path := r.readPath(t, r.brokers[0], named[name].id)
		changes, _ := path["changes"].([]any)
		place := 0.0
		if len(changes) > 0 {
			newest, _ := changes[len(changes)-1].(map[string]any)
			place, _ = newest["place"].(float64)
		}
		if got := fmt.Sprintf("%v %d", path["path"], int(place)); got != wanted {
			t.Errorf("after the run %s has the path and the number %q, want %q: %v", name, got, wanted, path)
		}
	}
	r.enters("4 sessions may sign in again")
	r.restarts()
	t.Logf("RESULT nobody could sign in for %s", time.Since(began).Round(time.Second))
	last := r.run("the run that repairs the records", "--all")
	r.wants("the run that repairs the records", last, 0, "Nothing is left.")
	t.Logf("RESULT the open move that had changed nothing: %s; record %s", r.state(named["openask"].id), r.raw(named["openask"].id))
	r.wants("the same again", r.run("the same again", "--all"), 0, "repaired: 0 records. Nothing is left.")
	testwait.Pause(40 * time.Second)
	for name, wanted := range want {
		named[name].isOn(t, strings.Fields(wanted)[0])
		r.inOrder(name, named[name].id)
	}
	r.ends(all)
}

func (r *repairs) cutsOpen(a *repairAgent, to string, after time.Duration) {
	c := exec.CommandContext(r.t.Context(), r.admin, append([]string{"session", "move", a.id, "--servers", r.hub, "--sign-in-url", r.signIn, "--token-file", r.token}, moveTo(to)...)...)
	var errout bytes.Buffer
	c.Stderr = &errout
	if err := c.Start(); err != nil {
		r.t.Error(err)
		return
	}
	testwait.Pause(after)
	_ = c.Process.Kill()
	_ = c.Wait()
	raw, _ := r.record(a.id)
	record, err := native.DecodeTransfer(raw)
	r.t.Logf("RESULT the move of %s to %s was killed after %s: %s at step %q, %v; %s; progress %s", a.id, to, after, record.State, record.Step, err, r.state(a.id), oneLine(errout.String()))
}

func (r *repairs) ends(all []*repairAgent, mayComeAgain ...*repairAgent) {
	r.enters("the end")
	testwait.Pause(20 * time.Second)
	close(r.stop)
	r.wait.Wait()
	for began := time.Now(); r.missing(all) > 0 && time.Since(began) < 2*time.Minute; {
		testwait.Pause(time.Second)
	}
	testwait.Pause(10 * time.Second)
	r.judgesAll(all, mayComeAgain...)
}

func TestZRestoreWithoutTheCommand(t *testing.T) {
	r := newRepairs(t)
	fanoutBegan := time.Now()
	moved, never := r.agent("moved"), r.agent("nevermoved")
	r.copyPathTables(t, false)
	testwait.Pause(time.Until(fanoutBegan.Add(75 * time.Second)))
	r.moves("before the restore", moved, "native")
	moved.isOn(t, "native")
	r.restarts(restores)
	r.copyPathTables(t, true)
	r.restarts()
	testwait.Pause(20 * time.Second)
	t.Logf("RESULT the control without the command: %s", r.state(moved.id))
	if changes, _ := r.readPath(t, r.brokers[0], moved.id)["changes"].([]any); len(changes) != 0 {
		t.Fatalf("the restore left %d changes: it tests nothing", len(changes))
	}
	t.Logf("RESULT the control without the command: %s is told %q, and %s %q", moved.id, r.told(moved), never.id, r.told(never))
	if r.told(moved) != "legacy" {
		t.Errorf("without the command the moved session is told %q", r.told(moved))
	}
	since := time.Now()
	testwait.Pause(20 * time.Second)
	got, _, _ := moved.count(since)
	t.Logf("RESULT the control without the command: in 20 s %d messages came to %s", got, moved.id)
	r.ends([]*repairAgent{never})
}

func (r *repairs) told(a *repairAgent) string {
	a.jobAgent.mu.Lock()
	defer a.jobAgent.mu.Unlock()
	return a.jobAgent.told
}

func moveTo(to string) []string {
	if to == "legacy" {
		return []string{"--to", to}
	}
	return []string{"--to", to, "--served-roles", "all"}
}

func (r *repairs) raw(id string) string {
	raw, _ := r.record(id)
	return string(raw)
}

func (r *repairs) opens(a *repairAgent) {
	path := r.readPath(r.t, r.brokers[0], a.id)
	link, _ := path["link"].(string)
	now, id := time.Now().UTC().Truncate(time.Second), fmt.Sprintf("%032x", time.Now().UnixNano())
	raw, err := native.EncodeTransfer(native.Transfer{
		State: native.TransferOpen, SessionID: a.id, TransferID: id, To: native.SideNative, OpenedAt: now, Run: id, Log: r.log,
		Step: native.TransferStepAsk, StepSince: now, PathLink: link, Request: &native.TransferRequest{To: native.SideNative, After: link},
	})
	if err != nil {
		r.t.Error(err)
		return
	}
	r.put(a.id, raw)
	r.t.Logf("RESULT %s has an open move that changed nothing: %s", a.id, r.state(a.id))
}

func (r *repairs) copyPathTables(t *testing.T, restore bool) {
	t.Helper()
	own := r.databaseURL
	defer func() { r.databaseURL = own }()
	for _, setting := range r.deployed {
		address, found := strings.CutPrefix(setting, config.NATSLoginDatabaseVariable+"=")
		if !found {
			continue
		}
		login, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		query := login.Query()
		query.Del("pool_max_conns")
		login.RawQuery = query.Encode()
		r.databaseURL = login.String()
	}
	r.pathStand.copyPathTables(t, restore)
}
