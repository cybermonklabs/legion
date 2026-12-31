package agentrun_test

import (
	"encoding/json"
	"fmt"
	"maps"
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

const zzReads = "What came in before this message, at the very end of your turn"

// zzItem is a message of a person or the end of a job. The script of the program writes its row, and it knows each
// request to the model: an item is answered when a request that began after its row was answered.
type zzItem struct {
	id, text string
	inside   bool // Its row came from a turn that ran.
	row      bool
	answered bool
	pointed  bool // A turn that points came for it, and no death ended that one.
}

type zzModel struct {
	mu      sync.Mutex
	rng     *rand.Rand
	start   time.Time
	log     []string
	bad     []string
	items   map[string]*zzItem // By the text.
	tries   int
	fails   int    // In a row.
	last    string // How the last turn ended that was no compaction, or a stopped compaction.
	turn    string // The kind of the turn that runs.
	points  bool   // That turn, or the one that it tries again, points to the unread items.
	lives   int
	calm    bool
	counted map[string]int
}

func (m *zzModel) note(format string, args ...any) {
	m.log = append(m.log, fmt.Sprintf("%9.3f ", time.Since(m.start).Seconds())+fmt.Sprintf(format, args...))
}

func (m *zzModel) wrong(kind, format string, args ...any) {
	m.bad = append(m.bad, kind)
	m.note("WRONG "+kind+": "+format, args...)
}

func (m *zzModel) unread() (items []*zzItem) {
	for _, text := range slices.Sorted(maps.Keys(m.items)) {
		if item := m.items[text]; item.row && item.inside && !item.answered {
			items = append(items, item)
		}
	}
	return items
}

func (m *zzModel) begins(text string) (kind string) {
	unread := m.unread()
	switch {
	case strings.HasPrefix(text, "/compact"):
		kind = "compaction"
		if len(unread) > 0 {
			m.counted["compactions over an unread item"]++
		}
	case strings.Contains(text, zzReads):
		kind = "points"
		m.counted["turns that point"]++
		switch {
		case len(unread) == 0:
			m.wrong("NEEDLESS", "a turn points to unread items, and there is none")
		case !slices.ContainsFunc(unread, func(item *zzItem) bool { return !item.pointed }):
			m.wrong("TWO", "a second turn points to the same items")
		}
		if m.last == "stopped" {
			m.wrong("HELD", "a turn points to unread items after a person's stop")
		}
		if m.last == "failed" && m.fails <= m.tries {
			m.wrong("EARLY", "a turn points to unread items, and the turn before it has a new try left")
		}
		for _, item := range unread {
			item.pointed = true
		}
		m.points = true
	case strings.Contains(text, "529 Overloaded"):
		kind = "new try"
	default:
		kind = "work"
		m.points = false
	}
	if kind == "new try" && len(unread) > 0 {
		m.counted["new tries over an unread item"]++
	}
	m.turn = kind
	m.note("begins %s: %.50q, unread %d", kind, text, len(unread))
	return kind
}

func (m *zzModel) ends(how string) {
	if m.turn == "" {
		return
	}
	held := how == "stopped" || how == "refused" || how == "too long"
	if m.turn != "compaction" || held {
		if m.last = how; held {
			m.last = "stopped"
			if len(m.unread()) > 0 {
				m.counted["held over an unread item: "+how]++
			}
		}
		switch how {
		case "completed":
			m.fails = 0
		case "failed":
			m.fails++
			if len(m.unread()) > 0 && m.fails > m.tries {
				m.counted["failed for good over an unread item"]++
			}
		}
	}
	m.note("ends %s, %s, failed %d in a row, unread %d", m.turn, how, m.fails, len(m.unread()))
	m.turn = ""
}

func (m *zzModel) shows(text string, inside bool) {
	item := m.items[text]
	if item == nil {
		return
	}
	item.row, item.inside = true, inside
	m.note("the row of %s, inside %t", item.id, inside)
}

// play is the program's script. It writes a row only before a request, or after the last one of the turn.
func (m *zzModel) play(turn *agentruntest.Turn) agentruntest.Outcome {
	roll := func(n int) int { return m.rng.IntN(n) }
	m.mu.Lock()
	defer m.mu.Unlock()
	life := m.lives
	kind := m.begins(turn.Text())
	var waits []string
	// request waits for the answer, and takes what comes in. Without an answer the turn was stopped, or the program died.
	request := func(takes time.Duration) (answered bool) {
		m.mu.Unlock()
		defer m.mu.Lock()
		for over := time.After(takes); ; {
			select {
			case text := <-turn.Steers():
				waits = append(waits, text)
			case <-over:
				return true
			case <-turn.Done():
				return false
			}
		}
	}
	stopped := func() agentruntest.Outcome {
		out := agentruntest.Outcome{Stop: acp.StopReasonCancelled}
		if life != m.lives {
			return out
		}
		if roll(2) == 0 {
			for _, text := range waits {
				turn.ShowSteered(text)
				m.shows(text, true)
			}
		}
		m.ends("stopped")
		return out
	}
	if kind == "compaction" {
		turn.Compaction("in_progress")
		fails := !m.calm && roll(5) == 0
		if !request([]time.Duration{time.Millisecond, time.Second, 8 * time.Second, 70 * time.Second}[roll(4)]) {
			return stopped()
		}
		for _, text := range waits { // After the compaction, and no request has it.
			turn.ShowSteered(text)
			m.shows(text, true)
		}
		if fails {
			turn.Compaction("failed")
			m.ends("failed")
			return agentruntest.Overloaded()
		}
		turn.Compaction("completed")
		m.ends("completed")
		return agentruntest.Outcome{}
	}
	if !m.calm && roll(8) == 0 { // It fails before its row.
		m.ends("failed")
		return agentruntest.Overloaded()
	}
	turn.Show()
	m.shows(turn.Text(), false)
	left := 1 + roll(3)
	for {
		held := m.unread()
		if !request(time.Duration(roll(5000)) * time.Millisecond) {
			return stopped()
		}
		if fails := !m.calm && roll(5) < 2; fails {
			out, how := agentruntest.Overloaded(), "failed"
			switch roll(12) {
			case 0:
				out, how = agentruntest.Outcome{Stop: acp.StopReasonRefusal}, "refused"
			case 1:
				out, how = agentruntest.Outcome{Error: &acp.RequestError{Code: -32603, Message: "Internal error: Prompt is too long"}}, "too long"
			}
			for _, text := range waits {
				out.Late = append(out.Late, text)
				m.shows(text, true)
			}
			m.ends(how)
			return out
		}
		for _, item := range held {
			item.answered = true
			m.note("the model answered a request that had %s", item.id)
		}
		if left--; left == 0 {
			break
		}
		turn.ShowAnswer()
		for _, text := range waits {
			turn.ShowSteered(text)
			m.shows(text, true)
		}
		waits = nil
	}
	out := agentruntest.Outcome{}
	for _, text := range waits { // At the very end, or a moment after it. The row of a job's end comes with the end.
		if item := m.items[text]; item != nil && !strings.HasPrefix(item.id, "job:") && roll(2) == 0 {
			time.AfterFunc(time.Duration(10+roll(80))*time.Millisecond, func() {
				m.mu.Lock()
				defer m.mu.Unlock()
				if life == m.lives {
					turn.ShowSteered(text)
					m.shows(text, true)
				}
			})
			continue
		}
		out.Late = append(out.Late, text)
		m.shows(text, true)
	}
	m.ends("completed")
	return out
}

// marks gives the items of which the journal on the disk says that the model did not read them.
func (m *zzModel) marks(t *testing.T, r *rig) map[string]bool {
	t.Helper()
	var kept struct {
		Messages map[string]struct{ Inside bool }
	}
	data, err := os.ReadFile(filepath.Join(r.settings.Journal, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &kept); err != nil {
		t.Fatal(err)
	}
	marks := make(map[string]bool)
	for id, message := range kept.Messages {
		marks[id] = message.Inside
	}
	return marks
}

func number(name string, or int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return or
}

func TestZZRandom(t *testing.T) {
	var mu sync.Mutex
	kinds, counted, seeds := make(map[string]int), make(map[string]int), make(map[string][]int)
	from, count, shown := number("ZZ_FROM", 1), number("ZZ_COUNT", 200), 0
	t.Cleanup(func() {
		fmt.Printf("TOTAL random orders: %d runs, wrong by kind %v, seen %v\n", count, kinds, counted)
		for kind, all := range seeds {
			slices.Sort(all)
			fmt.Printf("RUNS %s: %d %v\n", kind, len(all), all[:min(len(all), 30)])
		}
	})
	for seed := from; seed < from+count; seed++ {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := &zzModel{rng: rand.New(rand.NewPCG(uint64(seed), 1)), start: time.Now(), items: make(map[string]*zzItem), counted: make(map[string]int)}
				zzRun(t, m)
				mu.Lock()
				defer mu.Unlock()
				for what, n := range m.counted {
					counted[what] += n
				}
				once := slices.Clone(m.bad)
				slices.Sort(once)
				for _, kind := range slices.Compact(once) {
					kinds[kind]++
					seeds[kind] = append(seeds[kind], seed)
				}
				if len(m.bad) > 0 {
					t.Fail()
					if shown++; shown <= 12 {
						fmt.Printf("LOG OF %d, new tries %d\n%s\nEND OF LOG\n", seed, m.tries, strings.Join(m.log, "\n"))
					}
				}
			})
		})
	}
}

func zzRun(t *testing.T, m *zzModel) {
	r, _ := scripted(t)
	m.tries = m.rng.IntN(4)
	r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, m.tries
	r.agent.Play = m.play
	roll := func(n int) int {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.rng.IntN(n)
	}
	r.launch()
	v := r.viewAs(ana, "write")
	asked := make(map[string]*zzItem) // The messages that went as a steering message and have no answer yet.
	n := 0
	item := func(prefix, form string) *zzItem {
		n++
		it := &zzItem{id: fmt.Sprint(prefix, n), text: fmt.Sprintf(form, n)}
		m.mu.Lock()
		m.items[it.text] = it
		m.mu.Unlock()
		return it
	}
	tick := func(d time.Duration) {
		pass(d)
		v.mu.Lock()
		answers := maps.Clone(v.answers)
		v.mu.Unlock()
		for id, it := range asked {
			answer, given := answers[id]
			if !given {
				continue
			}
			delete(asked, id)
			var got legionacp.SteeringResult
			if err := json.Unmarshal(answer, &got); err != nil {
				t.Fatal(err)
			}
			if got.Outcome != legionacp.OutcomeInjected && got.Reason != legionacp.ReasonStopped {
				v.prompt(it.id, it.text)
			}
		}
	}
	dies := func() {
		m.mu.Lock()
		how := m.rng.IntN(3)
		m.lives++
		if m.turn != "" {
			m.ends("died")
			if m.points {
				for _, it := range m.unread() {
					it.pointed = false
				}
			}
		}
		if len(m.unread()) > 0 {
			m.counted["deaths and stops of the launcher over an unread item"]++
		}
		m.note("%s", []string{"the launcher dies", "the program dies", "the launcher is stopped"}[how])
		m.mu.Unlock()
		switch how {
		case 0:
			r.dies()
		case 1:
			r.crash()
			r.launch()
		case 2:
			_ = r.end()
			r.launch()
		}
		clear(asked)
		v = r.viewAs(ana, "write")
	}
	first := item("m-", "M%d.")
	v.prompt(first.id, first.text)
	for range 10 + roll(16) {
		tick(time.Duration(roll(2500)) * time.Millisecond)
		switch what := roll(20); {
		case what < 11:
			for range 1 + roll(2) {
				it := item("m-", "M%d.")
				asked[v.asks(it.id, it.text)] = it
				tick(time.Duration(roll(300)) * time.Millisecond)
			}
		case what < 13:
			it := item("job:", "The end of the job %d.")
			r.jobEnds(it.id, it.text)
		case what < 14:
			if turn := r.running(); turn != "" {
				v.stop(turn)
			}
		case what < 16:
			dies()
		case what < 17:
			v.prompt(item("c-", "Compaction %d.").id, "/compact")
		case what < 18:
			r.compact()
		default:
			tick(time.Duration(roll(15000)) * time.Millisecond)
		}
	}
	m.mu.Lock()
	m.calm = true
	m.note("from now on nothing goes wrong")
	m.mu.Unlock()
	for range 40 {
		tick(5 * time.Second)
	}
	tick(6 * time.Hour)
	marks := m.marks(t, r)
	m.mu.Lock()
	for _, it := range m.unread() {
		switch {
		case m.last == "stopped":
			m.counted["unread at the end after a person's stop"]++
		case it.pointed:
			m.counted["unread at the end after its turn failed for good"]++
		default:
			m.wrong("NONE", "%s is in the conversation, the model did not read it, and no turn came", it.id)
		}
	}
	for _, it := range m.items {
		if it.row && it.inside && marks[it.id] == it.answered {
			m.wrong("MARK", "the journal says of %s that it is unread: %t, and the model answered it: %t", it.id, marks[it.id], it.answered)
		}
		if it.row && it.inside {
			m.counted["items that went into a turn"]++
		}
	}
	m.mu.Unlock()
	v.prompt("m-last", "Once more.")
	tick(6 * time.Hour)
	marks = m.marks(t, r)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if marks[it.id] {
			m.wrong("MARK", "the journal says of %s that it is unread after the next turn", it.id)
		}
		if rows := around(t, r, it.text); rows > 1 {
			m.wrong("ROWS", "%s has %d rows in the conversation", it.id, rows)
		}
	}
	if left := m.unread(); len(left) > 0 {
		m.wrong("LEFT", "%d items are unread after the next turn", len(left))
	}
}
