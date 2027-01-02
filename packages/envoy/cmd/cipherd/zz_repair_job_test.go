//go:build unix

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	jobProgramArg   = "job-program="
	jobNoDigestArg  = "job-without-digest"
	jobEndsWithin   = 8 * time.Minute
	jobPauseSeconds = "5"
)

var (
	jobHex   = regexp.MustCompile(`[0-9a-f]{64}`)
	jobEntry = regexp.MustCompile(`\{"stack".*?\}`)
)

type damagedEntry struct {
	Stack      string `json:"stack"`
	Session    string `json:"session"`
	Path       string `json:"path"`
	LinkSHA256 string `json:"linkSha256"`
}

type damagedList struct {
	Stack       string         `json:"stack"`
	MakeListFor []string       `json:"makeListFor"`
	Sessions    []damagedEntry `json:"sessions"`
	ServedRoles string         `json:"servedRoles"`
	Run         int            `json:"run"`
	EndedJobs   []string       `json:"endedJobs"`
}

type linkAsk struct {
	session, stood, link string
	status               int
}

type jobRelay struct {
	r        *repairs
	url      string
	lock     sync.Mutex
	asks     []*linkAsk
	drops    int
	atDrop   func()
	hold     chan struct{}
	arrived  chan struct{}
	finished chan struct{}
}

type jobRig struct {
	*repairs
	dir, admin string
	noDigest   bool
	lock       sync.Mutex
	links      map[string]bool
	wrong      map[string]bool
	processes  []*jobProcess
}

type jobProcess struct {
	rig         *jobRig
	name        string
	c           *exec.Cmd
	out, called string
	over        chan struct{}
	began       time.Time
	took        time.Duration
}

func digestOf(link string) string {
	sum := sha256.Sum256([]byte(link))
	return hex.EncodeToString(sum[:])
}

func newJobRig(t *testing.T) *jobRig {
	t.Helper()
	packed, noDigest := "", false
	for _, arg := range os.Args[1:] {
		if text, found := strings.CutPrefix(arg, jobProgramArg); found {
			packed = text
		}
		noDigest = noDigest || arg == jobNoDigestArg
	}
	if packed == "" {
		t.Fatal("the run was given no program of the Job")
	}
	p := &jobRig{dir: t.TempDir(), noDigest: noDigest, links: map[string]bool{}, wrong: map[string]bool{}}
	raw, err := base64.StdEncoding.DecodeString(packed)
	if err != nil {
		t.Fatal(err)
	}
	unpacked, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	for files := tar.NewReader(unpacked); ; {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(files)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p.dir, filepath.Base(header.Name)), text, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("RESULT the Job's program has %s, SHA-256 %x", filepath.Base(header.Name), sha256.Sum256(text))
	}
	p.repairs = newRepairs(t)
	p.admin = filepath.Join(p.dir, "envoy-admin-with-a-note")
	leaves := ""
	if noDigest {
		leaves = `all=("$@"); set --
for ((i = 0; i < ${#all[@]}; i++)); do
  case "${all[i]}" in --at-path | --at-link-sha256) ((++i)) ;; *) set -- "$@" "${all[i]}" ;; esac
done
`
		t.Log("RESULT the command gets neither the path nor the digest of its entry: this is the control")
	}
	note := "#!/bin/bash\necho \"$3 $*\" >> \"$JOB_CALLS\"\n" + leaves + "exec " + p.repairs.admin + " \"$@\"\n"
	if err := os.WriteFile(p.admin, []byte(note), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func stands(r *repairs, id string) string {
	raw, revision := r.record(id)
	path := r.readPath(r.t, r.brokers[0], id)
	changes, _ := path["changes"].([]any)
	return fmt.Sprintf("record %d of %d bytes, path %v, link %v, %d changes", revision, len(raw), path["path"], path["link"], len(changes))
}

func awaits(t *testing.T, what string, from <-chan struct{}) {
	select {
	case <-from:
	case <-time.After(jobEndsWithin):
		t.Errorf("%s did not come within %s", what, jobEndsWithin)
	}
}

func (p *jobRig) relay() *jobRelay {
	j := &jobRelay{r: p.repairs, arrived: make(chan struct{}, 64), finished: make(chan struct{}, 64)}
	server := httptest.NewServer(http.HandlerFunc(j.carries))
	p.t.Cleanup(server.Close)
	j.url = server.URL
	return j
}

func (j *jobRelay) carries(w http.ResponseWriter, request *http.Request) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	var asked struct{ From, After string }
	_ = json.Unmarshal(body, &asked)
	var ask *linkAsk
	if request.Method == http.MethodPut && asked.From == "any" && asked.After != "" {
		session := strings.TrimSuffix(strings.TrimPrefix(request.URL.Path, "/v1/nats/sessions/"), "/path")
		ask = &linkAsk{session: session, stood: stands(j.r, session)}
		j.lock.Lock()
		j.asks = append(j.asks, ask)
		hold := j.hold
		j.lock.Unlock()
		j.arrived <- struct{}{}
		if hold != nil {
			<-hold
		}
	}
	onwards, err := http.NewRequestWithContext(context.WithoutCancel(request.Context()), request.Method, j.r.signIn+request.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	onwards.Header = request.Header.Clone()
	answer, err := http.DefaultClient.Do(onwards)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer answer.Body.Close()
	text, _ := io.ReadAll(answer.Body)
	if ask != nil {
		var got struct{ Link string }
		_ = json.Unmarshal(text, &got)
		j.lock.Lock()
		ask.status, ask.link = answer.StatusCode, got.Link
		drops := j.drops > 0 && answer.StatusCode == http.StatusOK
		if drops {
			j.drops--
		}
		atDrop := j.atDrop
		j.lock.Unlock()
		j.finished <- struct{}{}
		if drops {
			if atDrop != nil {
				atDrop()
			}
			panic(http.ErrAbortHandler)
		}
	}
	for name, values := range answer.Header {
		w.Header()[name] = values
	}
	w.WriteHeader(answer.StatusCode)
	_, _ = w.Write(text)
}

func (j *jobRelay) given(session string) (given int, all []string) {
	j.lock.Lock()
	defer j.lock.Unlock()
	for _, ask := range j.asks {
		if ask.session != session {
			continue
		}
		if ask.status == http.StatusOK {
			given++
		}
		all = append(all, fmt.Sprint(ask.status))
	}
	return given, all
}

func (p *jobRig) link(id string) string {
	link, _ := p.readPath(p.t, p.brokers[0], id)["link"].(string)
	p.lock.Lock()
	p.links[link] = true
	p.lock.Unlock()
	return link
}

func (p *jobRig) entry(a *repairAgent, path string) damagedEntry {
	return damagedEntry{"staging", a.id, path, digestOf(p.link(a.id))}
}

func (p *jobRig) starts(name, start string, relay *jobRelay, names []string, entries ...damagedEntry) *jobProcess {
	t := p.t
	dir, err := os.MkdirTemp(p.dir, "job")
	if err != nil {
		t.Error(err)
	}
	list := damagedList{Stack: "staging", MakeListFor: append([]string{}, names...), Sessions: append([]damagedEntry{}, entries...), ServedRoles: "all", Run: 1, EndedJobs: []string{}}
	text, err := json.Marshal(list)
	if err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "list.json"), text, 0o600); err != nil {
		t.Error(err)
	}
	out, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Error(err)
	}
	defer out.Close()
	run := &jobProcess{rig: p, name: name, out: out.Name(), called: filepath.Join(dir, "calls"), over: make(chan struct{}), began: time.Now()}
	run.c = exec.Command("/usr/bin/python3", "-I", "-B", filepath.Join(p.dir, "sessionrepair.py"), start, "--list="+filepath.Join(dir, "list.json"), "--servers="+p.hub, "--native-servers="+p.hub,
		"--sign-in-url="+relay.url, "--token-file="+p.token, "--envoy-admin="+p.admin, "--pause-seconds="+jobPauseSeconds)
	run.c.Env = append(os.Environ(), "JOB_CALLS="+run.called)
	run.c.Stdout, run.c.Stderr = out, out
	run.c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := run.c.Start(); err != nil {
		t.Errorf("%s does not start: %v", name, err)
		close(run.over)
		return run
	}
	go func() {
		_ = run.c.Wait()
		run.took = time.Since(run.began)
		close(run.over)
	}()
	t.Cleanup(run.killed)
	p.lock.Lock()
	p.processes = append(p.processes, run)
	p.lock.Unlock()
	return run
}

func (run *jobProcess) killed() {
	_ = syscall.Kill(-run.c.Process.Pid, syscall.SIGKILL)
	<-run.over
}

func (run *jobProcess) text() string {
	text, _ := os.ReadFile(run.out)
	return string(text)
}

func (run *jobProcess) ends(code int, has ...string) string {
	t := run.rig.t
	select {
	case <-run.over:
	case <-time.After(jobEndsWithin):
		t.Errorf("%s: the Job has not ended after %s", run.name, jobEndsWithin)
		run.killed()
	}
	text := run.text()
	t.Logf("RESULT %s: the Job ended with %d after %s:\n%s", run.name, run.c.ProcessState.ExitCode(), run.took.Round(time.Millisecond), text)
	if got := run.c.ProcessState.ExitCode(); got != code {
		t.Errorf("%s: the Job ended with %d, want %d", run.name, got, code)
	}
	for _, part := range has {
		if !strings.Contains(text, part) {
			t.Errorf("%s: the Job's output lacks %q", run.name, part)
		}
	}
	return text
}

func (run *jobProcess) calls(id string) (said []string, repairs int) {
	text, _ := os.ReadFile(run.called)
	for line := range strings.Lines(string(text)) {
		session, args, _ := strings.Cut(strings.TrimSpace(line), " ")
		if session != id {
			continue
		}
		if strings.HasSuffix(args, " --check") {
			said = append(said, "check")
		} else {
			said = append(said, "repair")
			repairs++
		}
	}
	return said, repairs
}

func (run *jobProcess) callsAre(id string, want ...string) {
	said, _ := run.calls(id)
	run.rig.t.Logf("RESULT %s: it called the command for %s: %s", run.name, id, strings.Join(said, ", "))
	if !slices.Equal(said, want) {
		run.rig.t.Errorf("%s: it called the command for %s with %v, want %v", run.name, id, said, want)
	}
}

func (run *jobProcess) repairsOnce(id string) {
	said, repairs := run.calls(id)
	run.rig.t.Logf("RESULT %s: it called the command for %s: %s", run.name, id, strings.Join(said, ", "))
	if repairs > 1 || len(said) > 0 && said[0] != "check" {
		run.rig.t.Errorf("%s: it called the command for %s with %v, want a check first and at most one repair", run.name, id, said)
	}
}

func (p *jobRig) makesList(name string, others int, agents ...*repairAgent) map[string]damagedEntry {
	var names []string
	for _, a := range agents {
		names = append(names, a.id)
	}
	text := p.starts(name, "make-list", p.relay(), names).ends(0, fmt.Sprintf("DONE: all %d agents have an entry", len(names)))
	if others >= 0 && !strings.Contains(text, fmt.Sprintf("NOT ON THE LIST: %d sessions", others)) {
		p.t.Errorf("%s: it does not name %d sessions that are not on the list", name, others)
	}
	entries := map[string]damagedEntry{}
	for _, found := range jobEntry.FindAllString(text, -1) {
		var entry damagedEntry
		if err := json.Unmarshal([]byte(found), &entry); err != nil {
			p.t.Errorf("%s: %v in %s", name, err, found)
		}
		entries[entry.Session] = entry
	}
	for _, a := range agents {
		path, _ := p.readPath(p.t, p.brokers[0], a.id)["path"].(string)
		if want := p.entry(a, path); entries[a.id] != want {
			p.t.Errorf("%s: the entry of %s is %+v, want %+v", name, a.id, entries[a.id], want)
		}
	}
	return entries
}

func (p *jobRig) oneLink(name string, a *repairAgent, before string, relays ...*jobRelay) {
	given, all := 0, []string(nil)
	for _, relay := range relays {
		some, statuses := relay.given(a.id)
		given, all = given+some, append(all, statuses...)
	}
	now := p.link(a.id)
	p.t.Logf("RESULT %s: of its requests for a new link, %d got one; the answers were %v; its link has changed: %v", name, given, all, now != before)
	if given != 1 || now == before {
		p.t.Errorf("%s: %d new links were given, want 1, and the link has changed: %v", name, given, now != before)
	}
}

func (p *jobRig) goesOnWithANewList(name string, a *repairAgent) {
	before := p.link(a.id)
	relay := p.relay()
	entry := p.makesList(name+", the new list", -1, a)[a.id]
	run := p.starts(name+", the Job from the new list", "repair", relay, nil, entry)
	text := run.ends(0, "DONE: all 1 agents are in order")
	if strings.Contains(text, a.id+": in order") {
		p.t.Logf("RESULT %s: it was in order already", name)
		return
	}
	p.oneLink(name+", with the new list", a, before, relay)
}

func (p *jobRig) takesToken(a *repairAgent) string {
	token, path, err := p.tokenOf(p.t, a.batchSession, 0)
	if err != nil {
		p.t.Errorf("no token of %s: %v", a.id, err)
	}
	p.t.Logf("RESULT the earlier token of %s, for the path %s: %s", a.id, path, p.letsIn(a, token))
	return token
}

func (p *jobRig) letsIn(a *repairAgent, token string) string {
	conn, err := a.signIn(token)
	if err != nil {
		return "refused: " + err.Error()
	}
	conn.Close()
	return "let in"
}

func (p *jobRig) noLinkIn(all []*repairAgent) {
	for _, a := range all {
		p.link(a.id)
	}
	digests := map[string]bool{}
	for link := range p.links {
		digests[digestOf(link)] = true
	}
	looked, found := 0, 0
	for _, run := range p.processes {
		calls, _ := os.ReadFile(run.called)
		for _, text := range []string{run.text(), string(calls)} {
			looked += len(text)
			for _, word := range jobHex.FindAllString(text, -1) {
				found++
				if p.links[word] || !digests[word] && !p.wrong[word] {
					p.t.Errorf("%s: its output or its calls hold a link, or a word that looks like one", run.name)
				}
			}
		}
	}
	p.t.Logf("RESULT no link stands in the output of %d Jobs and in what they called: %d bytes, %d words of 64 hex digits, each the SHA-256 of one of %d links or a planted one", len(p.processes), looked, found, len(p.links))
	if found == 0 {
		p.t.Error("the outputs hold no digest, so this search finds nothing")
	}
}

func (a *repairAgent) heardTimes(word string) int {
	a.lock.Lock()
	defer a.lock.Unlock()
	return a.words[word]
}

func TestZRepairJob(t *testing.T) {
	p := newJobRig(t)
	r := p.repairs
	fanoutBegan := time.Now()
	named := map[string]*repairAgent{}
	var all []*repairAgent
	names := []string{"damaged", "missing", "healthy", "waiting", "back", "oldlink", "otherpath", "lost", "lostkilled", "underway", "late", "bystander"}
	for _, name := range names {
		named[name] = r.agent(name)
		all = append(all, named[name])
	}
	testwait.Pause(time.Until(fanoutBegan.Add(75 * time.Second)))
	r.enters("1 over to native")
	r.together(names, func(name string) { r.moves("the first move", named[name], "native"); named[name].isOn(t, "native") })
	testwait.Pause(10 * time.Second)
	r.moves("the way back", named["back"], "legacy")
	named["back"].isOn(t, "legacy")
	testwait.Pause(15 * time.Second)

	r.enters("2 the damage")
	bystander, healthy, waiting := named["bystander"], named["healthy"], named["waiting"]
	bystanderStood, healthyStood, signedIn := stands(r, bystander.id), stands(r, healthy.id), bystander.heardTimes("signed in at the hub")
	quiet := time.Now()
	waiting.asleep.Store(true)
	testwait.Pause(5 * time.Second)
	waiting.stopNative()
	waiting.turns("nowhere")
	testwait.Pause(10 * time.Second)
	hurt := time.Now()
	for _, name := range names {
		switch name {
		case "healthy", "bystander":
		case "missing":
			r.damage(named[name].id, "missing")
		default:
			r.damage(named[name].id, "damaged")
		}
	}
	testwait.Pause(15 * time.Second)
	for _, name := range []string{"damaged", "missing", "lost", "healthy", "bystander"} {
		mail, _, _ := named[name].count(hurt)
		t.Logf("RESULT in the 15 s after the damage, %d messages came to %s", mail, named[name].id)
	}

	r.enters("3 the list")
	entries := p.makesList("the run that only reads", 1, all[:len(all)-1]...)
	stood := map[string]string{}
	links := map[string]string{}
	for _, name := range names {
		stood[name], links[name] = stands(r, named[name].id), p.link(named[name].id)
	}

	r.enters("4 the Jobs")
	var acts sync.WaitGroup
	act := func(name string, do func(name string, a *repairAgent, entry damagedEntry)) {
		acts.Go(func() { do(name, named[name], entries[named[name].id]) })
	}
	good := []string{"damaged", "missing", "waiting", "healthy", "back"}
	acts.Go(func() {
		var list []damagedEntry
		tokens := map[string]string{}
		for _, name := range good {
			list = append(list, entries[named[name].id])
			if name != "back" {
				tokens[name] = p.takesToken(named[name])
			}
		}
		relay, began := p.relay(), time.Now()
		run := p.starts("the good list", "repair", relay, nil, list...)
		run.ends(0, "DONE: all 5 agents are in order",
			"ses_damaged_0: repaired: native serves ses_damaged_0, change 1. It goes on where it was.",
			"ses_missing_0: repaired: native serves ses_missing_0, change 1. It goes on where it was.",
			"ses_waiting_0: repaired: native serves ses_waiting_0, change 1. It goes on where it was.",
			"ses_back_0: repaired: legacy serves ses_back_0, change 2",
			"ses_healthy_0: in order: ")
		for name, token := range tokens {
			answer := p.letsIn(named[name], token)
			t.Logf("RESULT after the Job, the earlier token of %s is %s", named[name].id, answer)
			if (answer == "let in") != (name == "healthy") {
				t.Errorf("after the Job, the earlier token of %s is %s", named[name].id, answer)
			}
		}
		for _, name := range good {
			a := named[name]
			if name == "healthy" {
				run.callsAre(a.id, "check")
				continue
			}
			run.callsAre(a.id, "check", "repair")
			p.oneLink(name, a, links[name], relay)
			r.inOrder(name, a.id)
			for _, ask := range relay.asks {
				if ask.session == a.id && ask.stood != stood[name] {
					t.Errorf("%s: the check before the repair wrote:\n%s\n%s", name, stood[name], ask.stood)
				}
			}
		}
		waiting.asleep.Store(false)
		waiting.isOn(t, "native")
		testwait.Pause(40 * time.Second)
		for _, name := range good {
			mail, gaps, letters := named[name].count(began)
			t.Logf("RESULT since the good list's Job began, %s got %d messages, %d gaps and %d letters", named[name].id, mail, gaps, letters)
			if gaps > 0 || mail == 0 || letters > 0 && name != "back" {
				t.Errorf("%s got %d messages, %d gaps and %d letters", named[name].id, mail, gaps, letters)
			}
		}
	})
	acts.Go(func() {
		old, other := entries[named["oldlink"].id], entries[named["otherpath"].id]
		old.LinkSHA256, other.Path = digestOf("an earlier link"), "legacy"
		p.lock.Lock()
		p.wrong[old.LinkSHA256] = true
		p.lock.Unlock()
		relay := p.relay()
		run := p.starts("the list that is out of date", "repair", relay, nil, old, other)
		run.ends(1, "STOPPED: 2 of 2 agents are not repaired", "NOT REPAIRED ses_oldlink_0: ", "NOT REPAIRED ses_otherpath_0: ", "not_as_listed: ", "Nothing was written.")
		for _, name := range []string{"oldlink", "otherpath"} {
			run.callsAre(named[name].id, "check")
			if now := stands(r, named[name].id); now != stood[name] {
				t.Errorf("%s: a list that is out of date wrote:\n%s\n%s", name, stood[name], now)
			}
		}
		p.goesOnWithANewList("oldlink", named["oldlink"])
		p.goesOnWithANewList("otherpath", named["otherpath"])
	})
	act("lost", func(name string, a *repairAgent, entry damagedEntry) {
		relay := p.relay()
		relay.drops = 1
		first := p.starts("lost, the first Job", "repair", relay, nil, entry)
		first.ends(1, "NOT REPAIRED "+a.id)
		first.repairsOnce(a.id)
		p.oneLink("lost, after the first Job", a, links[name], relay)
		between := p.link(a.id)
		second := p.starts("lost, the Job made anew from the same list", "repair", relay, nil, entry)
		second.ends(1, "NOT REPAIRED "+a.id)
		second.repairsOnce(a.id)
		p.oneLink("lost, after the Job made anew", a, links[name], relay)
		if p.link(a.id) != between {
			t.Error("lost: the Job made anew changed the link again")
		}
		p.goesOnWithANewList("lost", a)
	})
	act("lostkilled", func(name string, a *repairAgent, entry damagedEntry) {
		relay := p.relay()
		relay.drops = 1
		var first *jobProcess
		started := make(chan struct{})
		relay.atDrop = func() { <-started; first.killed() }
		first = p.starts("lostkilled, the first Job", "repair", relay, nil, entry)
		close(started)
		awaits(t, "the end of the first Job", first.over)
		t.Logf("RESULT lostkilled: the first Job was killed when its answer was on its way, after %s:\n%s", first.took.Round(time.Millisecond), first.text())
		between := p.link(a.id)
		second := p.starts("lostkilled, the Job made anew from the same list", "repair", relay, nil, entry)
		second.ends(1, "NOT REPAIRED "+a.id)
		second.repairsOnce(a.id)
		p.oneLink("lostkilled, after the Job made anew", a, links[name], relay)
		if p.link(a.id) != between {
			t.Error("lostkilled: the Job made anew changed the link again")
		}
		p.goesOnWithANewList("lostkilled", a)
	})
	act("underway", func(name string, a *repairAgent, entry damagedEntry) {
		relays := []*jobRelay{p.relay(), p.relay()}
		hold := make(chan struct{})
		var runs []*jobProcess
		for k, relay := range relays {
			relay.hold = hold
			runs = append(runs, p.starts(fmt.Sprintf("underway, Job %d of the same list", k+1), "repair", relay, nil, entry))
			awaits(t, "the request of a Job", relay.arrived)
		}
		if p.link(a.id) != links[name] {
			t.Error("underway: the link has changed before a request went on")
		}
		close(hold)
		for _, run := range runs {
			<-run.over
			t.Logf("RESULT %s: it ended with %d after %s:\n%s", run.name, run.c.ProcessState.ExitCode(), run.took.Round(time.Millisecond), run.text())
			run.repairsOnce(a.id)
		}
		p.oneLink("underway", a, links[name], relays...)
		p.goesOnWithANewList("underway", a)
	})
	act("late", func(name string, a *repairAgent, entry damagedEntry) {
		slow, direct := p.relay(), p.relay()
		slow.hold = make(chan struct{})
		first := p.starts("late, the first Job", "repair", slow, nil, entry)
		awaits(t, "the request of the first Job", slow.arrived)
		first.killed()
		t.Logf("RESULT late: the first Job was killed while its request was under way:\n%s", first.text())
		second := p.starts("late, the Job made anew from the same list", "repair", direct, nil, entry)
		second.ends(0, "DONE: all 1 agents are in order", "repaired: native serves "+a.id)
		second.repairsOnce(a.id)
		between := stands(r, a.id)
		close(slow.hold)
		awaits(t, "the answer to the first Job's request", slow.finished)
		p.oneLink("late, after the first request got through", a, links[name], slow, direct)
		if now := stands(r, a.id); now != between {
			t.Errorf("late: the first Job's request wrote:\n%s\n%s", between, now)
		}
		r.inOrder("late", a.id)
	})
	acts.Wait()

	r.enters("5 after the Jobs")
	testwait.Pause(40 * time.Second)
	mail, gaps, letters := bystander.count(quiet)
	again := bystander.heardTimes("signed in at the hub") - signedIn
	t.Logf("RESULT the bystander got %d messages, %d gaps and %d letters, and signed in %d times more", mail, gaps, letters, again)
	if gaps+letters+again > 0 || mail == 0 {
		t.Error("the bystander has noticed the Jobs")
	}
	for name, before := range map[string]string{"bystander": bystanderStood, "healthy": healthyStood} {
		if now := stands(r, named[name].id); now != before {
			t.Errorf("the Jobs wrote for %s:\n%s\n%s", name, before, now)
		}
	}
	p.noLinkIn(all)
	r.ends(all)
}

func TestZRepairJobWhileRestoring(t *testing.T) {
	p := newJobRig(t)
	r := p.repairs
	fanoutBegan := time.Now()
	a, bystander := r.agent("restored"), r.agent("bystander")
	testwait.Pause(time.Until(fanoutBegan.Add(75 * time.Second)))
	for _, each := range []*repairAgent{a, bystander} {
		r.moves("before the restore", each, "native")
		each.isOn(t, "native")
	}
	testwait.Pause(10 * time.Second)
	entry, link := p.entry(a, "native"), p.link(a.id)
	r.damage(a.id, "damaged")
	r.restarts(restores)
	before := stands(r, a.id)
	relay := p.relay()
	run := p.starts("while the sign-in service is restored", "repair", relay, nil, entry)
	testwait.Pause(45 * time.Second)
	select {
	case <-run.over:
		t.Error("the Job ended while the sign-in service was restored")
	default:
	}
	_, repairs := run.calls(a.id)
	t.Logf("RESULT while the sign-in service is restored, the Job says:\n%s", run.text())
	if now := stands(r, a.id); now != before || repairs > 1 {
		t.Errorf("while the sign-in service is restored, the Job repairs %d times and the state goes from\n%s to\n%s", repairs, before, now)
	}
	if given, all := relay.given(a.id); given > 0 {
		t.Errorf("while the sign-in service is restored, a new link was given: %v", all)
	}
	r.restarts()
	run.ends(0, "DONE: all 1 agents are in order")
	run.repairsOnce(a.id)
	p.oneLink("after the restore", a, link, relay)
	r.inOrder("after the restore", a.id)
	testwait.Pause(40 * time.Second)
	p.noLinkIn([]*repairAgent{a, bystander})
	r.ends([]*repairAgent{a, bystander})
}

func TestZRepairJobWithoutTheRight(t *testing.T) {
	p := newJobRig(t)
	r := p.repairs
	fanoutBegan := time.Now()
	damaged, missing := r.agent("damaged"), r.agent("missing")
	all := []*repairAgent{damaged, missing}
	testwait.Pause(time.Until(fanoutBegan.Add(75 * time.Second)))
	for _, a := range all {
		r.moves("the first move", a, "native")
		a.isOn(t, "native")
	}
	testwait.Pause(10 * time.Second)
	entries := []damagedEntry{p.entry(damaged, "native"), p.entry(missing, "native")}
	r.damage(damaged.id, "damaged")
	r.damage(missing.id, "missing")
	stood := []string{stands(r, damaged.id), stands(r, missing.id)}
	run := p.starts("without the right to a new link", "repair", p.relay(), nil, entries...)
	run.ends(1, "STOPPED: 2 of 2 agents are not repaired", "NOT REPAIRED ses_damaged_0: ", "NOT REPAIRED ses_missing_0: ", "not_operator: ")
	for i, a := range all {
		if now := stands(r, a.id); now != stood[i] {
			t.Errorf("without the right the Job wrote for %s:\n%s\n%s", a.id, stood[i], now)
		}
		r.wants("the operator repairs "+a.id, r.run("the operator repairs "+a.id, a.id), 0, "repaired: native serves "+a.id)
	}
	testwait.Pause(40 * time.Second)
	r.ends(all)
}
