package agentrun_test

import (
	"cmp"
	"encoding/json"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// The random test of round 1 with different words cannot see what happens to messages with the same words. Here each
// message ends in a tag of its own, "Yes. #m-7#", and the program that the launcher sees reads two texts that differ
// in the tag alone as the same words. So the launcher sees equal messages, and the file says which one a row is.
const question = "Do you still want this?\n"

type alike struct {
	agentrun.Program
	config string
	known  *tags
}

type tags struct {
	mu    sync.Mutex
	texts []string
}

func (k *tags) add(text string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.texts = append(k.texts, text)
}

func (k *tags) same(text string) (same []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	words, _, _ := strings.Cut(text, "#")
	for _, other := range k.texts {
		if strings.HasPrefix(other, words+"#") {
			same = append(same, other)
		}
	}
	return same
}

func (p alike) Shows(conversation string, sought agentrun.Sought) ([]agentrun.Place, error) {
	last := len(sought.Blocks) - 1
	if sought.ID != "" || last < 0 || sought.Blocks[last].Text == nil || !strings.HasSuffix(sought.Blocks[last].Text.Text, "#") {
		return p.Program.Shows(conversation, sought)
	}
	var places []agentrun.Place
	blocks := sought.Blocks
	for _, text := range p.known.same(blocks[last].Text.Text) {
		sought.Blocks = append(slices.Clone(blocks[:last]), acp.TextBlock(text))
		more, err := p.Program.Shows(conversation, sought)
		if err != nil {
			return nil, err
		}
		places = append(places, more...)
	}
	data, _ := os.ReadFile(filepath.Join(p.config, "projects", "-scripted", conversation+".jsonl"))
	order := map[string]int{}
	for i, line := range strings.Split(string(data), "\n") {
		var row struct {
			ID string `json:"uuid"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.ID != "" {
			order[row.ID] = i
		}
	}
	slices.SortStableFunc(places, func(a, b agentrun.Place) int {
		return cmp.Or(cmp.Compare(order[a.Row], order[b.Row]), cmp.Compare(a.Block, b.Block))
	})
	return places, nil
}

type letter struct {
	id, text, actor string
	double          bool
	state           string // "", injected, ran, dropped, saved
	asked           string
	prompting       bool
	turns           int
	kept            bool
	later           time.Time
	since           time.Time
	stopped         bool // a turn was stopped, and no state came yet
	repeated        bool
	held            bool
	noted           bool
}

func (l *letter) tag() string { return "#" + l.id + "#" }

type mailman struct {
	t       *testing.T
	r       *rig
	v       *viewer
	read    int
	lines   int
	turns   int
	seen    int
	all     []*letter
	log     []string
	bad     []string
	reverse bool
}

func (c *mailman) note(format string, args ...any) {
	c.log = append(c.log, time.Now().Format("04:05.000 ")+fmt.Sprintf(format, args...))
}

func (c *mailman) wrong(kind, format string, args ...any) {
	text := kind + ": " + fmt.Sprintf(format, args...)
	c.note("WRONG %s", text)
	c.bad = append(c.bad, text)
	if len(c.bad) <= 2 {
		c.dump()
	}
}

// dump writes the conversation, the writers and the messages of the journal into the log.
func (c *mailman) dump() {
	data, _ := os.ReadFile(filepath.Join(c.r.agent.ConfigDir, "projects", "-scripted", c.r.opened+".jsonl"))
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, `"user"`) || strings.Contains(line, "queued_command") {
			c.log = append(c.log, fmt.Sprintf("    ROW %.700s", line))
		}
	}
	data, _ = os.ReadFile(filepath.Join(c.r.dir, "writers.jsonl"))
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			c.log = append(c.log, "    CLAIM "+line)
		}
	}
	var saved struct {
		Messages map[string]json.RawMessage `json:"messages"`
	}
	data, _ = os.ReadFile(filepath.Join(c.r.settings.Journal, "state.json"))
	_ = json.Unmarshal(data, &saved)
	for id, entry := range saved.Messages {
		c.log = append(c.log, fmt.Sprintf("    JOURNAL %s %s", id, entry))
	}
}

func (c *mailman) shown(text string) int {
	data, _ := os.ReadFile(filepath.Join(c.r.agent.ConfigDir, "projects", "-scripted", c.r.opened+".jsonl"))
	return strings.Count(string(data), text)
}

func (c *mailman) join() {
	select {
	case err := <-c.r.ended:
		c.wrong("END", "the run ended at its start: %v", err)
	default:
	}
	c.v = c.r.view("write")
	c.read, c.lines = 0, 0
	for _, m := range c.all {
		if m.state != "saved" {
			m.state, m.asked, m.kept, m.stopped, m.prompting, m.later = "", "", false, false, false, time.Time{}
		}
	}
}

func words(text string) string {
	w, _, _ := strings.Cut(strings.TrimPrefix(text, slash), "#")
	return w
}

// slash begins each message of a client in the seeds after the first 400.
const slash = "/srv/app is down. "

func (c *mailman) tick() {
	synctest.Wait()
	v := c.v
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return
	}
	for _, text := range c.r.prompts()[c.seen:] {
		c.seen++
		c.note("the program got the prompt %.60q", text)
	}
	for _, line := range v.lines[c.lines:] {
		c.lines++
		begins, ends := strings.HasPrefix(line, "begins "), strings.HasPrefix(line, "ends ")
		if !begins && !ends {
			continue
		}
		c.turns++
		c.note("%s", line)
		for _, m := range c.all {
			switch {
			case begins:
				if m.held && strings.HasSuffix(line, " for "+strconv.Quote(m.id)) {
					c.wrong("HOLD", "%s started a turn while a stop holds it", m.id)
				}
				if m.stopped && !m.repeated && (m.state == "injected" || m.state == "ran") {
					c.note("no state of %s after a stop, so it goes again once", m.id)
					m.state, m.stopped, m.repeated = "", false, true
				}
			case strings.HasSuffix(line, "with cancelled"):
				m.held = m.state == "injected" && c.shown(m.tag()) == 0
				m.stopped, m.repeated = m.state == "injected" || m.state == "ran", false
			case strings.HasSuffix(line, "with end_turn"):
				m.held = false
			}
		}
	}
	saved, rows := map[string]int{}, map[string]int{}
	for _, m := range c.all {
		rows[words(m.text)] = c.shown(words(m.text) + "#")
		if m.state == "saved" {
			saved[words(m.text)]++
		}
	}
	for _, line := range v.states[c.read:] {
		c.read++
		for _, m := range c.all {
			class := words(m.text)
			switch line {
			case m.id + " is saved":
				if m.state != "saved" {
					saved[class]++
					c.note("%s is saved", m.id)
				}
				m.state, m.asked, m.held, m.kept, m.stopped = "saved", "", false, false, false
				if saved[class] > rows[class] {
					c.wrong("SAVED", "%s is saved, and of the %d saved ones with its words the conversation has %d", m.id, saved[class], rows[class])
				}
			case m.id + " is dropped":
				c.note("%s is dropped", m.id)
				if m.state == "saved" {
					c.wrong("DROPPED", "%s is dropped after it was saved", m.id)
					continue
				}
				if c.shown(m.tag()) > 0 && rows[class] > saved[class] {
					c.wrong("DROPPED", "%s is dropped, and the conversation has it", m.id)
				}
				m.state, m.stopped, m.kept, m.turns = "dropped", false, true, c.turns
			case "answer " + m.asked:
				answer := string(v.answers[m.asked])
				c.note("%s got the answer %s", m.id, answer)
				m.asked = ""
				switch {
				case m.state == "saved":
				case strings.Contains(answer, "injected"):
					m.state, m.since, m.held, m.kept, m.noted = "injected", time.Now(), false, false, false
				case strings.Contains(answer, "noRunningTurn"):
					m.state, m.prompting, m.kept = "", true, false
				case strings.Contains(answer, "promptRequired"):
					m.state, m.kept, m.turns = "", true, c.turns
				default:
					if m.state == "" {
						m.state, m.since, m.noted = "ran", time.Now(), false
					}
				}
			}
		}
	}
	order := slices.Clone(c.all)
	if c.reverse {
		slices.Reverse(order)
	}
	for _, m := range order {
		if m.asked != "" && v.refused[m.asked] != nil {
			refusal := v.refused[m.asked]
			c.note("%s got the error %v %s", m.id, refusal, refusal.Data)
			m.asked = ""
			switch data := string(refusal.Data); {
			case strings.Contains(data, `"stopped"`):
				m.kept, m.turns = true, c.turns
			case strings.Contains(data, "session_busy"):
			default:
				m.later = time.Now().Add(20 * time.Second)
			}
		}
		if m.state == "injected" || m.state == "ran" {
			if time.Since(m.since) > 10*time.Minute && !m.noted {
				m.noted = true
				c.wrong("NOSTATE", "%s was %s ten minutes ago, and has no state", m.id, m.state)
				m.state = ""
			}
		}
		if m.asked != "" || m.state != "" && m.state != "dropped" || m.kept && m.turns == c.turns || time.Now().Before(m.later) {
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
		params := written(v, m.id, m.text, map[string]any{legionacp.KeyActingFor: m.actor})
		if m.double {
			params["prompt"] = []acp.ContentBlock{acp.TextBlock(question), acp.TextBlock(m.text)}
		}
		request := map[string]any{"jsonrpc": "2.0", "id": v.asked, "method": method, "params": params}
		v.mu.Unlock()
		quietly(v, request)
		time.Sleep(time.Millisecond) // No two messages go in at the same instant, as on a real clock.
		v.mu.Lock()
	}
}

func fuzz3(t *testing.T, seed uint64, ops int) (bad []string, log []string, writerless int) {
	synctest.Test(t, func(t *testing.T) {
		source := rand.New(rand.NewPCG(seed, 11))
		var lock sync.Mutex
		roll := func(n int) int { lock.Lock(); defer lock.Unlock(); return source.IntN(n) }
		ms := func(n int) time.Duration { return time.Duration(roll(n)) * time.Millisecond }
		r, s := scripted(t)
		s.silent = seed%2 == 1
		known := &tags{}
		r.wrap = func(program agentrun.Program) agentrun.Program {
			return jobs{alike{program, r.agent.ConfigDir, known}, s, new([]agentrun.Job)}
		}
		r.agent.Steering, r.agent.Unshown = true, true
		r.settings.NewTries = roll(4)
		r.daemon.refusal = replaced
		calm := true
		reports := 0
		r.agent.Refuse = func(string) *acp.RequestError {
			if !calm && roll(10) == 0 {
				return agentruntest.Overloaded().Error
			}
			return nil
		}
		show := func(turn *agentruntest.Turn, queue []string) {
			var parts []string
			for _, text := range queue {
				parts = append(parts, strings.Split(text, "\n\n#split#")...)
			}
			if len(parts) > 0 {
				turn.ShowSteered(parts[0], parts[1:]...)
			}
		}
		split := func(text string) string {
			return strings.Replace(text, question+"\n", strings.TrimSuffix(question, "\n")+"\n\n#split#", 1)
		}
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			time.Sleep(ms(200))
			select {
			case <-turn.Done():
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
			default:
			}
			if !calm && roll(15) == 0 {
				return agentruntest.Overloaded() // Without a row.
			}
			s.unseen.Store(false)
			turn.Show()
			end := time.After(time.Duration(1+roll(12)) * time.Second)
			var queue []string
			request := time.After(ms(3000))
			for {
				select {
				case text := <-turn.Steers():
					queue = append(queue, split(text))
				case <-request:
					request = time.After(ms(3000))
					if len(queue) > 1 && roll(2) == 0 {
						show(turn, queue)
					} else {
						for _, text := range queue {
							show(turn, []string{text})
							time.Sleep(time.Millisecond)
						}
					}
					queue = nil
				case <-turn.Done():
					return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
				case <-end:
					if !calm && roll(8) == 0 {
						lock.Lock()
						reports++
						lock.Unlock()
						r.save(report())
					}
					if s.silent && len(queue) > 0 && roll(3) == 0 { // At the very end, as Codex.
						s.unseen.Store(true)
						for _, text := range queue {
							show(turn, []string{text})
							time.Sleep(time.Millisecond)
						}
					}
					switch {
					case !calm && roll(6) == 0:
						return agentruntest.Overloaded()
					case !calm && !s.silent && roll(14) == 0:
						return agentruntest.Outcome{Stop: acp.StopReasonRefusal}
					}
					return agentruntest.Outcome{}
				}
			}
		}
		r.launch()
		c := &mailman{t: t, r: r, reverse: seed%4 > 1}
		c.note("seed %d silent %v new tries %d", seed, s.silent, r.settings.NewTries)
		r.turn("d-first", "Start.").next()
		pass(time.Minute)
		calm = false
		c.join()
		results := 0
		for op := range ops {
			for range 1 + roll(8) {
				pass(ms(1500))
				c.tick()
			}
			c.tick()
			switch what := roll(24); {
			case what < 10:
				for range 1 + roll(3) {
					id := fmt.Sprintf("m-%d", len(c.all))
					m := &letter{id: id, text: strings.Repeat(slash, int(min(seed/2400, 1))) + []string{"Yes. ", "Continue. "}[roll(2)] + "#" + id + "#", actor: []string{ana, ben, "agent:leg-9"}[roll(3)], double: roll(5) == 0}
					known.add(m.text)
					c.all = append(c.all, m)
					if roll(2) == 0 {
						pass(ms(300))
						c.tick()
					}
				}
			case what < 13:
				if turn := r.running(); turn != "" {
					c.note("a person stops %s", turn)
					quietly(c.v, map[string]any{"jsonrpc": "2.0", "method": acp.AgentMethodSessionCancel, "params": map[string]any{
						"sessionId": r.opened, "_meta": map[string]any{legionacp.KeyTurn: turn}}})
				}
			case what < 14:
				c.note("the program dies")
				r.daemon.dispatchAway(false)
				s.unread.Store(false)
				_ = c.v.conn.Close()
				r.crash()
				r.launch()
				c.join()
			case what < 16:
				c.note("the launcher dies")
				s.unread.Store(false)
				_ = c.v.conn.Close()
				r.diesNow()
				c.join()
			case what < 18:
				text := fmt.Sprintf("Continue. #d-%d#", op)
				known.add(text)
				r.turn(fmt.Sprintf("d-%d", op), text)
			case what < 20:
				results++
				c.note("job %d ends", results)
				r.jobEnds(fmt.Sprintf("job:%d", results), fmt.Sprintf("[result %d.]", results))
			case what < 22:
				c.note("nobody can read the conversation for a while")
				s.unread.Store(true)
				time.AfterFunc(ms(6000)*longer(seed), func() { s.unread.Store(false) })
			default:
				away := roll(2) == 0
				c.note("Dispatch is away: %v", away)
				r.daemon.dispatchAway(away)
			}
		}
		calm = true
		r.daemon.dispatchAway(false)
		pass(10 * time.Second)
		s.unread.Store(false)
		c.note("from now on nothing goes wrong")
		for range 400 {
			pass(5 * time.Second)
			c.tick()
			if roll(20) == 0 {
				r.turn(fmt.Sprintf("last-%d", roll(1e9)), "Go on.")
			}
		}
		clients := map[string]int{}
		doubles, daemons := 0, c.shown("Continue. #d-")
		for _, m := range c.all {
			clients[words(m.text)]++
			if m.double {
				doubles++
			}
			if m.state != "saved" {
				c.wrong("UNSAVED", "%s is not saved at the end: %q", m.id, m.state)
			}
		}
		if n := c.shown("Yes. #"); n != clients["Yes. "] {
			c.wrong("COUNT", "%d messages say Yes., and the conversation has %d", clients["Yes. "], n)
		}
		if n := c.shown("Continue. #") - daemons; n < clients["Continue. "]-daemons || n > clients["Continue. "]+daemons {
			c.wrong("COUNT", "%d messages say Continue., and the conversation has %d beside %d of the daemon", clients["Continue. "], n, daemons)
		}
		if n := c.shown("Do you still want this?"); n != doubles {
			c.wrong("COUNT", "%d messages have the question, and the conversation has it %d times", doubles, n)
		}
		for job := range results {
			if n := c.shown(fmt.Sprintf("[result %d.]", job+1)); n > 1 {
				c.wrong("RESULT", "the conversation has the result %d %d times", job+1, n)
			}
		}
		if n := c.shown("A report that you saved was refused"); n != reports {
			c.wrong("REPORT", "%d reports were refused, and the agent heard of it %d times", reports, n)
		}
		_ = c.v.conn.Close()
		r.diesNow()
		for _, line := range r.view("watch").messages() {
			for _, m := range c.all {
				if strings.Contains(line, m.text) && !strings.Contains(line, " by "+strconv.Quote(m.actor)) {
					if strings.Contains(line, ` by "" `) {
						writerless++
						c.note("%s has no writer after the restart: %s", m.id, line)
					} else {
						c.wrong("WRITER", "%s was written by %s, and the line is %s", m.id, m.actor, line)
					}
				}
			}
			if strings.Contains(line, "Continue. #d-") && !strings.Contains(line, ` by "" `) {
				c.wrong("WRITER", "the daemon sent it, and the line is %s", line)
			}
		}
		bad, log = c.bad, c.log
	})
	return slices.Clone(bad), log, writerless
}

func TestFuzz3EqualWords(t *testing.T) {
	const from, count, ops = 2000, 600, 25
	kinds, seeds, printed, writerless := map[string]int{}, map[string][]int{}, map[string]int{}, 0
	wrong := 0
	for seed := from; seed < from+count; seed++ {
		bad, log, none := fuzz3(t, uint64(seed), ops)
		writerless += none
		if len(bad) == 0 {
			continue
		}
		wrong++
		show := false
		for _, text := range bad {
			kind, _, _ := strings.Cut(text, ":")
			kinds[kind]++
			if !slices.Contains(seeds[kind], seed) {
				seeds[kind] = append(seeds[kind], seed)
				if printed[kind] < 3 {
					printed[kind]++
					show = true
				}
			}
		}
		t.Logf("SEED %d: %s", seed, strings.Join(bad, "; "))
		if show {
			t.Logf("LOG OF SEED %d\n%s\nEND OF LOG", seed, strings.Join(log, "\n"))
		}
	}
	t.Logf("TOTAL3 %d seeds, %d wrong, by kind %v, %d messages without a writer after the restart", count, wrong, kinds, writerless)
	for kind, list := range seeds {
		t.Logf("SEEDS3 %s: %d seeds %v", kind, len(list), list)
	}
	if wrong > 0 {
		t.Fail()
	}
}

// longer makes the times in which nobody can read ten times as long for the seeds after the first 400.
func longer(seed uint64) time.Duration {
	if seed >= 2400 {
		return 10
	}
	return 1
}
