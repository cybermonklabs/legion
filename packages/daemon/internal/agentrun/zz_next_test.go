package agentrun_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// A message goes in at the very end of turn A, and its row comes 10 ms later. A person's prompt starts turn B before
// the launcher's next look. B gives no answer and fails, and no new try is left. One turn has to point to the message.
func TestZZAMessageBeforeATurnThatGivesNoAnswer(t *testing.T) {
	const reads = "What came in before this message, at the very end of your turn"
	for _, order := range []struct {
		name  string
		next  bool
		takes time.Duration
	}{
		{"control, no turn B", false, 0},
		{"1, B fails at once", true, 0},
		{"2, B fails after 10 s", true, 10 * time.Second},
		{"2, B fails after 60 s", true, time.Minute},
	} {
		t.Run(order.name, func(t *testing.T) {
			green, red, other := 0, 0, 0
			for round := range 20 {
				after := time.Duration(3*round) * time.Millisecond // From the end of A to the prompt of B.
				synctest.Test(t, func(t *testing.T) {
					r, s := scripted(t)
					r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
					r.launch()
					s.unseen.Store(true) // No request to the model follows the message until the turn that points to it.
					var ended, began, over, pointed atomic.Int64
					start := time.Now()
					now := func() int64 { return max(int64(time.Since(start)), 1) }
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Show()
						switch text := turn.Text(); {
						case text == "Do it.":
							steered := <-turn.Steers()
							time.AfterFunc(10*time.Millisecond, func() { turn.ShowSteered(steered) })
							ended.Store(now())
						case text == "Go on.":
							began.Store(now())
							time.Sleep(order.takes)
							over.Store(now())
							return agentruntest.Overloaded()
						case strings.Contains(text, reads):
							pointed.Store(now())
							s.unseen.Store(false)
						}
						return agentruntest.Outcome{}
					}
					v := r.viewAs(ana, "write")
					r.turn("m-1", "Do it.").next()
					pass(time.Second)
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					if order.next {
						time.Sleep(after)
						v.prompt("m-83", "Go on.")
					}
					saved := int64(0)
					for range 1000 {
						v.mu.Lock()
						if saved == 0 && slices.ContainsFunc(v.states, func(state string) bool { return strings.Contains(state, "m-81") && strings.Contains(state, "saved") }) {
							saved = now()
						}
						v.mu.Unlock()
						pass(time.Millisecond)
					}
					pass(order.takes + 500*time.Millisecond)
					rows, answers := around(t, r, "Use main.") // A turn that points to the message comes later.
					early := pointed.Load()
					pass(time.Hour)
					last, _ := around(t, r, "Use main.")
					points := 0
					prompts := r.prompts()
					for _, text := range prompts {
						if strings.Contains(text, reads) {
							points++
						}
					}
					want := 2
					if order.next {
						want = 3
					}
					valid := rows == 1 && last == 1 && answers == 0 && early == 0 && saved > 0 && len(prompts) == want-1+points &&
						(!order.next || began.Load() > 0 && began.Load() < saved) && (points == 0 || pointed.Load() > over.Load())
					result := "GREEN"
					switch {
					case !valid:
						result = "INVALID"
						other++
					case points == 1:
						green++
					default:
						result = "RED"
						red++
					}
					ms := func(at int64) string {
						if at == 0 {
							return "never"
						}
						return (time.Duration(at) - time.Duration(ended.Load())).Round(time.Millisecond).String()
					}
					fmt.Printf("ROUND %s, %d: %s, after the end of A: B begins %s, found %s, B ends %s, the pointing turn %s; turns that point %d, rows %d then %d, answers after it %d, prompts %.40q\n",
						order.name, round, result, ms(began.Load()), ms(saved), ms(over.Load()), ms(pointed.Load()), points, rows, last, answers, prompts)
				})
			}
			fmt.Printf("ORDER %s: green %d, red %d, invalid %d of 20\n", order.name, green, red, other)
			if green != 20 {
				t.Fail()
			}
		})
	}
}

// around gives how many rows of the conversation hold the text, and how many answers of the model come after the last.
func around(t *testing.T, r *rig, text string) (rows, answers int) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.agent.ConfigDir, "projects", "-scripted", r.opened+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		switch {
		case strings.Contains(line, `"`+text+`"`):
			rows, answers = rows+1, 0
		case strings.Contains(line, `"type":"assistant"`):
			answers++
		}
	}
	return rows, answers
}
