//go:build unix

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type cut struct {
	what   string
	number int
	after  bool
	kills  bool
}

func (c cut) String() string {
	return fmt.Sprintf("%s %s %s %d", map[bool]string{true: "killed", false: "paused"}[c.kills], map[bool]string{true: "after", false: "before"}[c.after], c.what, c.number)
}

type cutRun struct {
	r           *repairs
	id          string
	cut         cut
	command     *exec.Cmd
	out, errout bytes.Buffer
	started     chan struct{}
	reached     chan struct{}
	goesOn      chan struct{}
	ended       chan struct{}
}

func (x *cutRun) stops() {
	<-x.started
	_ = x.command.Process.Signal(syscall.SIGSTOP)
}

func (x *cutRun) isCut() {
	if x.cut.kills {
		_ = x.command.Process.Kill()
	}
	close(x.reached)
}

func (x *cutRun) holds() (forwards bool) {
	if x.cut.kills {
		<-x.r.t.Context().Done()
		return false
	}
	select {
	case <-x.goesOn:
		return true
	case <-x.r.t.Context().Done():
		return false
	}
}

func (r *repairs) startsCut(id string, c cut, args ...string) *cutRun {
	x := &cutRun{r: r, id: id, cut: c, started: make(chan struct{}), reached: make(chan struct{}), goesOn: make(chan struct{}), ended: make(chan struct{})}
	writes := 0
	relay := testnats.StartPublishRewriteRelayOn(r.t, r.urls[0], movesRecords+id, func(data []byte) ([]byte, error) {
		if writes++; c.what != "write" || writes != c.number {
			return data, nil
		}
		x.stops()
		if !c.after {
			x.isCut()
			if !x.holds() {
				select {}
			}
			return data, nil
		}
		_, before := r.record(id)
		go func() {
			for began := time.Now(); time.Since(began) < 10*time.Second; time.Sleep(20 * time.Millisecond) {
				if _, now := r.record(id); now != before {
					break
				}
			}
			x.isCut()
		}()
		return data, nil
	})
	target, err := url.Parse(r.signIn)
	if err != nil {
		r.t.Error(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) { panic(http.ErrAbortHandler) }
	var mu sync.Mutex
	puts := 0
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPut {
			proxy.ServeHTTP(w, request)
			return
		}
		mu.Lock()
		puts++
		isIt := c.what == "request" && puts == c.number
		mu.Unlock()
		if !isIt {
			proxy.ServeHTTP(w, request)
			return
		}
		body, _ := io.ReadAll(request.Body)
		late := request.Clone(context.WithoutCancel(request.Context()))
		late.Body = io.NopCloser(bytes.NewReader(body))
		answer := httptest.NewRecorder()
		x.stops()
		if c.after {
			proxy.ServeHTTP(answer, late)
		}
		x.isCut()
		if !x.holds() {
			panic(http.ErrAbortHandler)
		}
		if !c.after {
			proxy.ServeHTTP(answer, late)
		}
		r.t.Logf("%s: the request of %s that was cut (%s) got %d %s", time.Now().UTC().Format(time.TimeOnly), id, c, answer.Code, oneLine(answer.Body.String()))
		for name, values := range answer.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}))
	r.t.Cleanup(service.Close)
	x.command = exec.CommandContext(r.t.Context(), r.admin, append(args, "--servers", relay.URL(), "--sign-in-url", service.URL, "--token-file", r.token)...)
	x.command.Stdout, x.command.Stderr = &x.out, &x.errout
	if err := x.command.Start(); err != nil {
		r.t.Error(err)
	}
	close(x.started)
	go func() { _ = x.command.Wait(); close(x.ended) }()
	return x
}

func (r *repairs) cutMoveAt(a *repairAgent, to string, c cut) *cutRun {
	return r.startsCut(a.id, c, append([]string{"session", "move", a.id}, moveTo(to)...)...)
}

func (r *repairs) cutRepairAt(a *repairAgent, c cut) *cutRun {
	return r.startsCut(a.id, c, "session", "repair", a.id, "--operator-token-file", r.operator, "--served-roles", "all")
}

func (x *cutRun) isReached(name string) bool {
	select {
	case <-x.reached:
	case <-x.ended:
		select {
		case <-x.reached:
			return x.isReached(name)
		case <-time.After(15 * time.Second):
		}
		x.r.t.Logf("RESULT %s: the run ended before it was cut (%s), with %d: %s; progress %s", name, x.cut, x.command.ProcessState.ExitCode(), oneLine(x.out.String()), oneLine(x.errout.String()))
		return false
	case <-time.After(8 * time.Minute):
		x.r.t.Errorf("%s: the run was not cut (%s) within eight minutes", name, x.cut)
		return false
	}
	raw, _ := x.r.record(x.id)
	was := "no record"
	if record, err := native.DecodeTransfer(raw); err == nil {
		was = fmt.Sprintf("%s at step %q, change %+v", record.State, record.Step, record.Change)
	}
	x.r.t.Logf("RESULT %s: cut (%s) with %s; %s", name, x.cut, was, x.r.state(x.id))
	return true
}

func (x *cutRun) wakes() {
	_ = x.command.Process.Signal(syscall.SIGCONT)
	close(x.goesOn)
}

func (x *cutRun) ends(name string, bound time.Duration) bool {
	select {
	case <-x.ended:
		x.r.t.Logf("RESULT %s: the run that was cut (%s) ended with %d: %s; progress %s", name, x.cut, x.command.ProcessState.ExitCode(), oneLine(x.out.String()), oneLine(x.errout.String()))
		return true
	case <-time.After(bound):
		x.r.t.Logf("RESULT %s: the run that was cut (%s) still works after %s", name, x.cut, bound)
		return false
	}
}

func (r *repairs) repairsAfterACut(a *repairAgent, to string, c cut, how string) {
	name := fmt.Sprintf("%s: its move to %s %s, its record %s", a.id, to, c, how)
	x := r.cutMoveAt(a, to, c)
	if !x.isReached(name) {
		return
	}
	if how != "whole" {
		r.damage(a.id, how)
	}
	testwait.Pause(time.Second)
	repairBegan := time.Now()
	run := r.run(name, a.id)
	r.noteWhatItTells(name, a, repairBegan, run.out)
	if run.code != 0 {
		r.t.Errorf("%s: the repair ended with %d:\n%s%s", name, run.code, run.errout, run.out)
	}
	r.inOrder(name, a.id)
	if c.kills {
		return
	}
	stood := r.state(a.id)
	x.wakes()
	x.ends(name, 2*time.Minute)
	testwait.Pause(2 * time.Second)
	if now := r.state(a.id); now != stood {
		r.t.Errorf("%s: the earlier run changed the state after the repair:\n%s\n%s", name, stood, now)
	}
	r.inOrder(name+", after the earlier run", a.id)
}

func (r *repairs) wakesWhileARepairWorks(a *repairAgent, to string, earlier, held cut) {
	name := fmt.Sprintf("%s: its move to %s %s, and it wakes while the repair is %s", a.id, to, earlier, held)
	x := r.cutMoveAt(a, to, earlier)
	if !x.isReached(name) {
		return
	}
	r.damage(a.id, "damaged")
	y := r.cutRepairAt(a, held)
	if !y.isReached(name) {
		return
	}
	x.wakes()
	x.ends(name, 15*time.Second)
	r.t.Logf("RESULT %s: while the repair was held: %s", name, r.state(a.id))
	y.wakes()
	if !y.ends(name, 6*time.Minute) {
		r.t.Errorf("%s: the repair does not end", name)
		return
	}
	x.ends(name, 2*time.Minute)
	testwait.Pause(2 * time.Second)
	r.wants(name+", the last run", r.run(name+", the last run", a.id), 0)
	r.inOrder(name, a.id)
}

func (r *repairs) twoRepairs(a *repairAgent, held cut) {
	name := fmt.Sprintf("%s: a first repair %s, and it wakes after a second one", a.id, held)
	r.damage(a.id, "damaged")
	x := r.cutRepairAt(a, held)
	if !x.isReached(name) {
		return
	}
	r.wants(name, r.run(name, a.id), 0)
	stood := r.state(a.id)
	x.wakes()
	x.ends(name, 3*time.Minute)
	testwait.Pause(2 * time.Second)
	r.t.Logf("RESULT %s: after the second: %s; after the first: %s", name, stood, r.state(a.id))
	r.inOrder(name, a.id)
}

func (r *repairs) goneAndKilled(a *repairAgent, c cut) {
	name := fmt.Sprintf("%s: gone back, its record damaged, its consumer gone, and the repair %s", a.id, c)
	r.damage(a.id, "damaged")
	testwait.Pause(3 * time.Second)
	for _, consumer := range r.consumersOf(a) {
		if err := r.js.DeleteConsumer(bus.Stream, consumer); err != nil {
			r.t.Error(err)
		}
	}
	gone := time.Now()
	testwait.Pause(10 * time.Second)
	waited, _, _ := a.count(gone)
	r.t.Logf("RESULT %s: in the 10 s after its consumer went, %d messages came", name, waited)
	if c.number > 0 {
		x := r.cutRepairAt(a, c)
		if !x.isReached(name) {
			return
		}
		r.t.Logf("RESULT %s: progress of the killed repair: %s", name, oneLine(x.errout.String()))
	}
	repaired := time.Now()
	run := r.run(name, a.id)
	r.wants(name, run, 0, "legacy serves "+a.id)
	r.t.Logf("RESULT %s: the output says that messages may be missing: %v", name, strings.Contains(run.out, "may be missing"))
	r.inOrder(name, a.id)
	testwait.Pause(45 * time.Second)
	mail, _, letters := a.count(repaired)
	r.t.Logf("RESULT %s: in the 45 s after the repair, %d messages came, and %d letters of a gap", name, mail, letters)
	if letters == 0 || mail == 0 {
		r.t.Errorf("%s: %d messages and %d letters of a gap", name, mail, letters)
	}
}

type tellsOf struct {
	name  string
	since time.Time
	out   string
}

func (r *repairs) noteWhatItTells(name string, a *repairAgent, since time.Time, out string) {
	r.tells.Store(a, tellsOf{name, since, out})
}

func (r *repairs) wasTold(all []*repairAgent) (again []*repairAgent) {
	for _, a := range all {
		stored, isThere := r.tells.Load(a)
		if !isThere {
			continue
		}
		tells := stored.(tellsOf)
		mail, gaps, letters := a.count(tells.since)
		isUnknown, isTold := strings.Contains(tells.out, "place: unknown"), strings.Contains(tells.out, "and the agent is told")
		onLegacy, staysBehind := strings.Contains(tells.out, "legacy serves"), strings.Contains(tells.out, "stays behind")
		r.t.Logf("RESULT %s: it is now on %s; the command says that its place is unknown: %t, and that it is told: %t. It heard %d messages, %d gaps and %d letters since", tells.name, a.side, isUnknown, isTold, mail, gaps, letters)
		if isUnknown {
			again = append(again, a)
		}
		if mail == 0 || onLegacy && (isTold && letters == 0 || !isTold && !staysBehind && letters > 0) || !onLegacy && (gaps > 0) != (isUnknown || isTold) {
			r.t.Errorf("%s: what the agent heard does not fit what the command said:\n%s", tells.name, tells.out)
		}
	}
	return again
}

func (r *repairs) begins(all []*repairAgent) {
	for _, a := range all {
		for began := time.Now(); ; testwait.Pause(200 * time.Millisecond) {
			a.lock.Lock()
			lists := a.words["has its first list"]
			a.lock.Unlock()
			if lists > 0 {
				break
			}
			if time.Since(began) > 3*time.Minute {
				r.t.Errorf("%s has no list on native after three minutes", a.id)
				break
			}
		}
	}
}

type secondCase struct {
	name  string
	on    string
	do    func(a *repairAgent)
	twice bool
}

func (r *repairs) plays(cases []secondCase) {
	began := time.Now()
	named := map[string]*repairAgent{}
	var all, twice []*repairAgent
	for _, c := range cases {
		if named[c.name] != nil {
			r.t.Fatalf("two cases are named %s", c.name)
		}
		named[c.name] = r.agent(c.name)
		all = append(all, named[c.name])
		if c.twice {
			twice = append(twice, named[c.name])
		}
	}
	testwait.Pause(time.Until(began.Add(75 * time.Second)))
	var over, back []string
	for _, c := range cases {
		if c.on != "legacy" {
			over = append(over, c.name)
		}
		if c.on == "back" {
			back = append(back, c.name)
		}
	}
	r.enters("1 over to native")
	r.together(over, func(name string) { r.moves("the first move", named[name], "native"); named[name].isOn(r.t, "native") })
	var begun []*repairAgent
	for _, name := range over {
		begun = append(begun, named[name])
	}
	r.begins(begun)
	testwait.Pause(10 * time.Second)
	r.enters("2 some go back")
	r.together(back, func(name string) { r.moves("the way back", named[name], "legacy"); named[name].isOn(r.t, "legacy") })
	testwait.Pause(15 * time.Second)
	r.enters("3 the cases")
	var wait sync.WaitGroup
	for _, c := range cases {
		wait.Go(func() { c.do(named[c.name]) })
	}
	wait.Wait()
	testwait.Pause(45 * time.Second)
	twice = append(twice, r.wasTold(all)...)
	r.ends(all, twice...)
}

func (r *repairs) cutsOf(to string) (cases []secondCase) {
	on := map[string]string{"native": "legacy", "legacy": "native"}[to]
	add := func(name string, do func(a *repairAgent)) {
		cases = append(cases, secondCase{name: to[:1] + name, on: on, do: do})
	}
	hows := []string{"damaged", "missing", "unknown", "whole"}
	for n := 1; n <= 5; n++ {
		for _, after := range []bool{false, true} {
			how := hows[(n+len(cases))%3]
			add(fmt.Sprintf("killw%d%v", n, after), func(a *repairAgent) { r.repairsAfterACut(a, to, cut{"write", n, after, true}, how) })
		}
		add(fmt.Sprintf("pausew%d", n), func(a *repairAgent) { r.repairsAfterACut(a, to, cut{"write", n, false, false}, "damaged") })
	}
	for _, after := range []bool{false, true} {
		add(fmt.Sprintf("killr1%v", after), func(a *repairAgent) { r.repairsAfterACut(a, to, cut{"request", 1, after, true}, "damaged") })
		add(fmt.Sprintf("pauser1%v", after), func(a *repairAgent) { r.repairsAfterACut(a, to, cut{"request", 1, after, false}, "damaged") })
	}
	add("whole", func(a *repairAgent) { r.repairsAfterACut(a, to, cut{"request", 1, false, true}, "whole") })
	return cases
}

func TestZCutsToNative(t *testing.T) {
	r := newRepairs(t)
	r.plays(r.cutsOf("native"))
}

func TestZCutsToLegacy(t *testing.T) {
	r := newRepairs(t)
	r.plays(r.cutsOf("legacy"))
}

func TestZWakesDuring(t *testing.T) {
	r := newRepairs(t)
	var cases []secondCase
	for _, to := range []string{"native", "legacy"} {
		on := map[string]string{"native": "legacy", "legacy": "native"}[to]
		for k, pair := range [][2]cut{
			{{"request", 1, false, false}, {"request", 1, false, false}},
			{{"request", 1, false, false}, {"request", 1, true, false}},
			{{"request", 1, true, false}, {"write", 1, false, false}},
			{{"write", 2, false, false}, {"write", 1, false, false}},
			{{"write", 3, false, false}, {"request", 1, true, false}},
			{{"write", 3, false, false}, {"write", 1, true, false}},
		} {
			cases = append(cases, secondCase{name: fmt.Sprintf("%sduring%d", to[:1], k), on: on, do: func(a *repairAgent) { r.wakesWhileARepairWorks(a, to, pair[0], pair[1]) }})
		}
	}
	for k, held := range []cut{{"request", 1, false, false}, {"request", 1, true, false}, {"write", 1, false, false}, {"write", 1, true, false}} {
		for _, on := range []string{"native", "back"} {
			cases = append(cases, secondCase{name: fmt.Sprintf("two%s%d", on, k), on: on, do: func(a *repairAgent) { r.twoRepairs(a, held) }})
		}
	}
	for k, c := range []cut{{}, {"request", 1, true, true}, {"write", 1, false, true}, {"write", 1, true, true}, {"write", 2, false, true}} {
		cases = append(cases, secondCase{name: fmt.Sprintf("gone%d", k), on: "back", twice: true, do: func(a *repairAgent) { r.goneAndKilled(a, c) }})
	}
	r.plays(cases)
}

func TestZSecondRestoreOfAnEmptyDatabase(t *testing.T) { secondRestore(t, true) }

func TestZSecondRestoreOfAnOlderDatabase(t *testing.T) { secondRestore(t, false) }

func secondRestore(t *testing.T, empty bool) {
	r := newRepairs(t)
	if empty {
		r.copyPathTables(t, false)
	}
	began := time.Now()
	named := map[string]*repairAgent{}
	var all []*repairAgent
	make1 := func(names ...string) {
		for _, name := range names {
			named[name] = r.agent(name)
			all = append(all, named[name])
		}
	}
	over := []string{"moved", "gone", "askback", "askbackdam", "cutbackreq", "cutback2", "cutback3", "cutback4", "asidenative", "asidegone", "damaged", "missing"}
	make1(over...)
	make1("never", "askover", "cutover2", "cutover3")
	testwait.Pause(time.Until(began.Add(75 * time.Second)))
	r.enters("1 over to native")
	r.together(over, func(name string) { r.moves("the first move", named[name], "native"); named[name].isOn(t, "native") })
	if !empty {
		r.copyPathTables(t, false)
	}
	var begun []*repairAgent
	for _, name := range over {
		begun = append(begun, named[name])
	}
	r.begins(begun)
	testwait.Pause(10 * time.Second)
	r.enters("2 ways back, and moves that are cut")
	r.together([]string{"gone", "asidegone"}, func(name string) { r.moves("the way back", named[name], "legacy"); named[name].isOn(t, "legacy") })
	cuts := map[string]struct {
		to string
		at cut
	}{
		"askback": {"legacy", cut{"request", 1, false, true}}, "askbackdam": {"legacy", cut{"request", 1, false, true}}, "cutbackreq": {"legacy", cut{"request", 1, true, true}},
		"cutback2": {"legacy", cut{"write", 2, true, true}}, "cutback3": {"legacy", cut{"write", 3, true, true}}, "cutback4": {"legacy", cut{"write", 4, true, true}},
		"askover": {"native", cut{"request", 1, false, true}}, "cutover2": {"native", cut{"write", 2, true, true}}, "cutover3": {"native", cut{"write", 3, true, true}},
	}
	var names []string
	for name := range cuts {
		names = append(names, name)
	}
	slices.Sort(names)
	r.together(names, func(name string) {
		r.cutMoveAt(named[name], cuts[name].to, cuts[name].at).isReached("before the restore, " + name)
	})
	testwait.Pause(10 * time.Second)

	r.enters("3 the sign-in service is restored, and nobody may sign in")
	r.restarts(restores)
	r.copyPathTables(t, true)
	r.damage(named["damaged"].id, "damaged")
	r.damage(named["askbackdam"].id, "damaged")
	r.damage(named["missing"].id, "missing")
	for _, a := range all {
		t.Logf("RESULT after the restore %s: %s", a.id, r.state(a.id))
	}
	aside := []string{"--without", named["asidenative"].id, "--without", named["asidegone"].id}
	states := map[string]string{}
	for _, a := range all {
		states[a.id] = r.state(a.id)
	}
	r.run("the dry run", append([]string{"--all", "--check"}, aside...)...)
	for _, a := range all {
		if now := r.state(a.id); now != states[a.id] {
			t.Errorf("the dry run wrote: %s\n%s", states[a.id], now)
		}
	}
	r.wants("the run that gives the paths", r.run("the run that gives the paths", append([]string{"--all"}, aside...)...), 75, "None left.")
	for _, a := range all {
		t.Logf("RESULT after the run that gives the paths %s: %s; %s", a.id, r.state(a.id), r.raw(a.id))
	}
	signedIn := time.Now()
	r.enters("4 sessions may sign in again")
	r.restarts()
	last := r.run("the run that repairs the records", append([]string{"--all"}, aside...)...)
	t.Logf("RESULT the run that repairs the records ended with %d", last.code)
	again := r.run("the same again", append([]string{"--all"}, aside...)...)
	r.wants("the same again", again, last.code)
	testwait.Pause(60 * time.Second)
	for _, a := range all {
		mail, gaps, letters := a.count(signedIn)
		t.Logf("RESULT at the end %s: its program is on %s, told %q; %d messages, %d gaps and %d letters since sessions may sign in; its consumers %v; %s; %s", a.id, a.side, r.told(a), mail, gaps, letters, r.consumersOf(a), r.state(a.id), r.raw(a.id))
	}
	t.Logf("RESULT the way back whose request the restore lost: %s; %s", r.state(named["cutbackreq"].id), r.raw(named["cutbackreq"].id))
	for name, side := range map[string]string{"moved": "native", "gone": "legacy", "askback": "native", "askbackdam": "native", "cutback2": "legacy", "cutback3": "legacy", "cutback4": "legacy", "damaged": "native", "missing": "native", "askover": "legacy", "cutover2": "native", "cutover3": "native", "never": "legacy"} {
		if path := fmt.Sprint(r.readPath(t, r.brokers[0], named[name].id)["path"]); path != side {
			t.Errorf("%s has the path %s, want %s", name, path, side)
		}
		named[name].isOn(t, side)
		r.inOrder(name, named[name].id)
	}
	r.ends(slices.DeleteFunc(slices.Clone(all), func(a *repairAgent) bool { return strings.Contains(a.id, "aside") }))
	for _, name := range []string{"asidenative", "asidegone"} {
		n, examples := named[name].totals()
		t.Logf("RESULT mail of %s, set aside: %+v\n%s", named[name].id, n, strings.Join(examples, "\n"))
	}
}
