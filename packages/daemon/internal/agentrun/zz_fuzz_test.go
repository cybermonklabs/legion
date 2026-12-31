package agentrun_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// diesNow is the death of the launcher at this instant: the journal, the file of the writers and the
// conversation are what they were, whatever the end of the runner did to them.
func (r *rig) diesNow() {
	r.t.Helper()
	synctest.Wait()
	keep := func(from, to string) {
		if err := os.RemoveAll(to); err != nil {
			r.t.Fatal(err)
		}
		info, err := os.Stat(from)
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		if info.IsDir() {
			err = os.CopyFS(to, os.DirFS(from))
		} else {
			var data []byte
			if data, err = os.ReadFile(from); err == nil {
				err = os.WriteFile(to, data, 0o600)
			}
		}
		if err != nil {
			r.t.Fatal(err)
		}
	}
	pairs := []string{r.settings.Journal, filepath.Join(r.dir, "writers.jsonl"), filepath.Join(r.agent.ConfigDir, "projects"), r.settings.Saved}
	for _, path := range pairs {
		keep(path, path+".kept")
	}
	told := r.daemon.ends()
	if err := r.end(); err != nil {
		r.t.Fatal(err)
	}
	r.daemon.set(func(d *daemon) { d.got = told })
	for _, path := range pairs {
		if err := os.RemoveAll(path); err != nil {
			r.t.Fatal(err)
		}
		if err := os.Rename(path+".kept", path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			r.t.Fatal(err)
		}
	}
	r.launch()
}

type sent struct {
	id, text, actor string
	state           string // "", injected, ran, saved
	asked           string
	prompting       bool
	turns           int // the count of begins and ends when it was told to keep the message
	kept            bool
	since           time.Time
	held            bool
	nostate         int
}

type courier struct {
	t      *testing.T
	r      *rig
	v      *viewer
	read   int
	lines  int
	turns  int
	all    []*sent
	log    []string
	bad    []string
	seen   int
	silent bool
	ends   int
}

func (c *courier) note(format string, args ...any) {
	c.log = append(c.log, time.Now().Format("04:05.000 ")+fmt.Sprintf(format, args...))
	if dir := os.Getenv("FUZZ_LOGS"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, "current.log"), []byte(strings.Join(c.log, "\n")), 0o600)
	}
}

func (c *courier) wrong(format string, args ...any) {
	c.note("WRONG: "+format, args...)
	c.bad = append(c.bad, fmt.Sprintf(format, args...))
}

func (c *courier) shown(text string) int {
	data, _ := os.ReadFile(filepath.Join(c.r.agent.ConfigDir, "projects", "-scripted", c.r.opened+".jsonl"))
	return strings.Count(string(data), text)
}

func (c *courier) join() {
	select {
	case err := <-c.r.ended:
		c.note("THE RUN ENDED AT ITS START: %v", err)
	default:
	}
	c.v = c.r.view("write")
	c.read, c.lines = 0, 0
	for _, m := range c.all {
		if m.state != "saved" {
			m.state, m.asked, m.kept = "", "", false
		}
	}
}

func (c *courier) tick() {
	synctest.Wait()
	v := c.v
	v.mu.Lock()
	closed := v.closed
	v.mu.Unlock()
	if closed {
		err := c.r.over()
		c.note("THE RUN ENDED BY ITSELF: %v", err)
		c.ends++
		c.r.launch()
		c.join()
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, text := range c.r.prompts()[c.seen:] {
		c.seen++
		c.note("the program got the prompt %.60q", text)
	}
	for _, line := range v.lines[c.lines:] {
		c.lines++
		for _, m := range c.all {
			if m.held && strings.HasPrefix(line, "begins ") && strings.HasSuffix(line, " for "+strconv.Quote(m.id)) {
				c.wrong("%s started a turn while a stop holds it", m.id)
			}
		}
		if strings.HasPrefix(line, "begins ") || strings.HasPrefix(line, "ends ") {
			c.turns++
			c.note("%s", line)
		}
		if strings.HasPrefix(line, "ends ") && strings.HasSuffix(line, "with cancelled") {
			for _, m := range c.all {
				m.held = m.state == "injected" && c.shown(m.text) == 0
				if m.held {
					c.note("the stop holds %s", m.id)
				}
			}
		}
		if strings.HasPrefix(line, "ends ") && strings.HasSuffix(line, "with end_turn") {
			for _, m := range c.all {
				m.held = false
			}
		}
	}
	for _, line := range v.states[c.read:] {
		c.read++
		for _, m := range c.all {
			switch line {
			case m.id + " is saved":
				if m.state != "saved" {
					c.note("%s is saved", m.id)
				}
				if m.state, m.asked, m.held = "saved", "", false; c.shown(m.text) == 0 {
					c.wrong("%s is saved, and the conversation does not hold it", m.id)
				}
			case m.id + " is dropped":
				c.note("%s is dropped", m.id)
				if m.state == "saved" {
					c.wrong("%s is dropped after it was saved", m.id)
				} else if c.shown(m.text) > 0 {
					c.wrong("%s is dropped, and the conversation holds it", m.id)
				}
				if m.state != "saved" {
					m.state = ""
				}
			case "answer " + m.asked:
				answer := string(v.answers[m.asked])
				c.note("%s got the answer %s", m.id, answer)
				m.asked = ""
				switch {
				case strings.Contains(answer, "injected"):
					m.state, m.since, m.held = "injected", time.Now(), false
				case strings.Contains(answer, "noRunningTurn"):
					m.prompting = true
				case strings.Contains(answer, "promptRequired"):
					m.kept, m.turns = true, c.turns
				default:
					if m.state != "" {
						continue
					}
					m.state, m.since = "ran", time.Now()
				}
			}
		}
	}
	for _, m := range c.all {
		if m.asked != "" && v.refused[m.asked] != nil {
			refusal := v.refused[m.asked]
			c.note("%s got the error %v %s", m.id, refusal, refusal.Data)
			m.asked = ""
			if strings.Contains(string(refusal.Data), `"stopped"`) {
				m.kept, m.turns = true, c.turns
			}
		}
		if m.asked != "" || m.state == "saved" {
			continue
		}
		if m.state != "" {
			if time.Since(m.since) > 10*time.Minute {
				m.nostate++
				c.note("%s was %s ten minutes ago, and has no state", m.id, m.state)
				m.state = ""
			}
			continue
		}
		if m.kept && m.turns == c.turns {
			continue
		}
		m.kept = false
		v.asked++
		m.asked = strconv.Itoa(v.asked)
		method := legionacp.MethodSteering
		if m.prompting {
			method, m.prompting = acp.AgentMethodSessionPrompt, false
		}
		c.note("%s goes as %s", m.id, method)
		v.mu.Unlock()
		quietly(v, map[string]any{"jsonrpc": "2.0", "id": v.asked, "method": method, "params": written(v, m.id, m.text, map[string]any{legionacp.KeyActingFor: m.actor})})
		v.mu.Lock()
	}
}

func quietly(v *viewer, request map[string]any) {
	data, err := json.Marshal(request)
	if err != nil {
		v.r.t.Fatal(err)
	}
	_, _ = v.conn.Write(append(data, '\n'))
}

func fuzz(t *testing.T, seed uint64, ops int) (bad []string, log []string, nostate int) {
	synctest.Test(t, func(t *testing.T) {
		source := rand.New(rand.NewPCG(seed, 7))
		var lock sync.Mutex
		roll := func(n int) int { lock.Lock(); defer lock.Unlock(); return source.IntN(n) }
		ms := func(n int) time.Duration { return time.Duration(roll(n)) * time.Millisecond }
		r, s := scripted(t)
		s.silent = seed%2 == 1
		r.agent.Steering, r.agent.Unshown = true, true
		r.settings.NewTries = roll(3)
		calm := false
		r.agent.Refuse = func(string) *acp.RequestError {
			if !calm && roll(8) == 0 {
				return agentruntest.Overloaded().Error
			}
			return nil
		}
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			time.Sleep(ms(200))
			select {
			case <-turn.Done():
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
			default:
			}
			turn.Show()
			end := time.After(time.Duration(1+roll(15)) * time.Second)
			var queue []string
			request := time.After(ms(3000))
			for {
				select {
				case text := <-turn.Steers():
					queue = append(queue, text)
				case <-request:
					request = time.After(ms(3000))
					if len(queue) > 1 && roll(2) == 0 {
						turn.ShowSteered(queue[0], queue[1:]...)
					} else {
						for _, text := range queue {
							turn.ShowSteered(text)
							time.Sleep(time.Millisecond)
						}
					}
					queue = nil
				case <-turn.Done():
					return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
				case <-end:
					if !calm && roll(6) == 0 {
						return agentruntest.Overloaded()
					}
					if !calm && !s.silent && roll(12) == 0 {
						return agentruntest.Outcome{Stop: acp.StopReasonRefusal}
					}
					return agentruntest.Outcome{}
				}
			}
		}
		r.launch()
		c := &courier{t: t, r: r, silent: s.silent}
		c.note("seed %d silent %v new tries %d", seed, s.silent, r.settings.NewTries)
		calm = true
		r.turn("d-first", "Start.").next()
		pass(time.Minute)
		calm = false
		c.join()
		jobs := 0
		for op := range ops {
			for range 1 + roll(12) {
				pass(ms(1500))
				c.tick()
			}
			c.tick()
			switch what := roll(20); {
			case what < 8:
				id := fmt.Sprintf("m-%d", len(c.all))
				c.all = append(c.all, &sent{id: id, text: fmt.Sprintf("[text of %s.]", id), actor: []string{ana, ben, "agent:leg-9", "legion"}[roll(4)]})
			case what < 12:
				if turn := r.running(); turn != "" {
					c.note("a person stops %s", turn)
					quietly(c.v, map[string]any{"jsonrpc": "2.0", "method": acp.AgentMethodSessionCancel, "params": map[string]any{
						"sessionId": r.opened, "_meta": map[string]any{legionacp.KeyTurn: turn}}})
				}
			case what < 13:
				c.note("the program dies")
				_ = c.v.conn.Close()
				r.crash()
				r.launch()
				c.join()
			case what < 15:
				c.note("the launcher dies")
				_ = c.v.conn.Close()
				r.diesNow()
				c.join()
			case what < 17:
				r.turn(fmt.Sprintf("d-%d", op), fmt.Sprintf("[order %d.]", op))
			case what < 19:
				jobs++
				c.note("job %d ends", jobs)
				r.jobEnds(fmt.Sprintf("job:%d", jobs), fmt.Sprintf("[result %d.]", jobs))
			default:
				if !s.silent {
					go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
						select {
						case <-time.After(ms(4000)):
						case <-turn.Done():
							return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
						}
						return agentruntest.Outcome{}
					})
				}
			}
		}
		calm = true
		c.note("from now on nothing goes wrong")
		for range 400 {
			pass(5 * time.Second)
			c.tick()
			if roll(20) == 0 {
				r.turn(fmt.Sprintf("last-%d", roll(1e9)), "Go on.")
			}
		}
		for _, m := range c.all {
			if n := c.shown(m.text); n != 1 {
				c.wrong("the conversation holds %s %d times", m.id, n)
			}
			if m.state != "saved" {
				c.wrong("%s is not saved at the end: %q", m.id, m.state)
			}
			nostate += m.nostate
		}
		for job := range jobs {
			if n := c.shown(fmt.Sprintf("[result %d.]", job+1)); n > 1 {
				c.wrong("the conversation holds the result %d %d times", job+1, n)
			}
		}
		_ = c.v.conn.Close()
		r.diesNow()
		watch := r.view("watch")
		for _, line := range watch.messages() {
			for _, m := range c.all {
				if strings.Contains(line, m.text) && !strings.Contains(line, " by "+strconv.Quote(m.actor)) {
					if strings.Contains(line, ` by "" `) {
						c.note("%s has no writer after the restart: %s", m.id, line)
						nostate += 1000
					} else {
						c.wrong("%s was written by %s, and the line is %s", m.id, m.actor, line)
					}
				}
			}
		}
		bad, log = c.bad, c.log
		nostate += 1000000 * c.ends
	})
	return slices.Clone(bad), log, nostate
}

func TestFuzzMessages(t *testing.T) {
	from, count, ops := 5000, 250, 25
	for name, value := range map[string]*int{"FUZZ_FROM": &from, "FUZZ_COUNT": &count, "FUZZ_OPS": &ops} {
		if text := os.Getenv(name); text != "" {
			*value, _ = strconv.Atoi(text)
		}
	}
	wrong, quiet, writerless, ended := 0, 0, 0, 0
	for seed := from; seed < from+count; seed++ {
		bad, log, nostate := fuzz(t, uint64(seed), ops)
		quiet += nostate % 1000
		writerless += nostate / 1000 % 1000
		ended += nostate / 1000000
		if len(bad) > 0 {
			wrong++
			t.Logf("SEED %d: %s", seed, strings.Join(bad, "; "))
			t.Logf("LOG OF SEED %d\n%s\nEND OF LOG", seed, strings.Join(log, "\n"))
		}
		if dir := os.Getenv("FUZZ_LOGS"); dir != "" && (len(bad) > 0 || nostate > 0) {
			_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("seed-%d.log", seed)), []byte(strings.Join(append(log, bad...), "\n")), 0o600)
		}
	}
	t.Logf("TOTAL %d seeds, %d wrong, %d times no state for ten minutes, %d messages without a writer after the restart, %d runs ended by themselves", count, wrong, quiet, writerless, ended)
	if wrong > 0 {
		t.Fail()
	}
}
