package agentrun_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// A message goes in at the very end of turn A, and no request to the model follows it. Then turn B fails, or a compaction
// runs. When B has failed for good, exactly one turn points to the message. When a new try of B is answered, that has read
// it. When the turn that points fails for good, nothing starts by itself, the message stays unread, and the next turn has it.
func TestZZAMessageBeforeATurnThatGivesNoAnswer(t *testing.T) {
	const (
		reads = "What came in before this message, at the very end of your turn"
		late  = 10 * time.Millisecond  // The row comes so long after the end of A, and B begins before the launcher finds it.
		early = 200 * time.Millisecond // The row comes before the end of A, and B begins so long after it.
	)
	type order struct {
		name    string
		next    string        // What B is.
		takes   time.Duration // How long B runs.
		row     time.Duration // From the end of A to the row of the message.
		wait    time.Duration // From the end of A to B, at least.
		tries   int           // The new tries of a turn.
		answers bool          // The first new try of B is answered.
		fails   bool          // The turn that points to the message fails, each time.
		stops   string        // The launcher ends after the last try of B: "before" the turn that points begins, or "in" it, or "after" it failed.
		dies    bool          // It dies, so the journal does not know of the stop.
		again   bool          // The turn after all that fails for good, and then a turn has to point to the message.
	}
	orders := []order{
		{name: "control, no turn B", row: late},
		{name: "1, B fails at once", next: "fails", row: late},
		{name: "2, B fails after 10 s", next: "fails", takes: 10 * time.Second, row: late},
		{name: "2, B fails after 60 s", next: "fails", takes: time.Minute, row: late},
		{name: "3, the row comes while a person's compaction runs", next: "/compact", takes: 10 * time.Second, row: 80 * time.Millisecond},
		{name: "3, the row comes while the daemon's compaction runs", next: "daemon", takes: 10 * time.Second, row: 80 * time.Millisecond},
		{name: "4, found before a person's compaction begins", next: "/compact", takes: 10 * time.Second, wait: early},
		{name: "4, found before the daemon's compaction begins", next: "daemon", takes: 10 * time.Second, wait: early},
		{name: "5, found before B begins, B fails at once", next: "fails", wait: early},
		{name: "5, found before B begins, B fails after 10 s", next: "fails", takes: 10 * time.Second, wait: early},
	}
	for _, found := range []order{{name: "found in B", row: late}, {name: "found before B", wait: early}} {
		orders = append(orders,
			order{name: "6, " + found.name + ", a new try of B is answered", next: "fails", row: found.row, wait: found.wait, tries: 2, answers: true},
			order{name: "6, " + found.name + ", each new try of B fails", next: "fails", row: found.row, wait: found.wait, tries: 2},
			order{name: "7, " + found.name + ", B and the turn that points fail", next: "fails", row: found.row, wait: found.wait, fails: true},
			order{name: "7, " + found.name + ", B and the turn that points fail, each with new tries", next: "fails", row: found.row, wait: found.wait, tries: 2, fails: true})
	}
	orders = append(orders, order{name: "7, no turn B, the turn that points fails", row: late, fails: true},
		order{name: "7, no turn B, the turn that points fails with new tries", row: late, tries: 2, fails: true})
	for _, found := range []order{{name: "found in B", row: late}, {name: "found before B", wait: early}} {
		for _, stop := range []order{{name: "stopped before the turn that points", stops: "before"}, {name: "stopped in the turn that points", stops: "in"},
			{name: "dead before the turn that points", stops: "before", dies: true}, {name: "dead in the turn that points", stops: "in", dies: true}} {
			orders = append(orders,
				order{name: "8, " + found.name + ", " + stop.name, next: "fails", row: found.row, wait: found.wait, tries: 2, stops: stop.stops, dies: stop.dies},
				order{name: "8, " + found.name + ", " + stop.name + ", and the turn after it fails", next: "fails", row: found.row, wait: found.wait, tries: 2,
					stops: stop.stops, dies: stop.dies, fails: true})
		}
	}
	orders = append(orders, order{name: "9, the turn that points failed for good, then a new launch", next: "fails", row: late, tries: 2, fails: true, stops: "after"},
		order{name: "9, the turn that points failed for good, then a death", next: "fails", row: late, tries: 2, fails: true, stops: "after", dies: true})
	for _, dies := range []bool{false, true} {
		how := map[bool]string{false: "stopped", true: "dead"}[dies]
		for _, stops := range []string{"before", "in"} {
			orders = append(orders, order{name: "10, no turn B, " + how + " " + stops + " the turn that points", row: late, tries: 2, stops: stops, dies: dies},
				order{name: "10, no turn B, no new tries, " + how + " " + stops + " the turn that points, and the turn after it fails", row: late, stops: stops, dies: dies, fails: true})
		}
	}
	for _, found := range []order{{name: "found in B", row: late}, {name: "found before B", wait: early}} {
		for _, hold := range []string{"a person stops", "a full context ends", "the model refuses"} {
			orders = append(orders, order{name: "11, " + found.name + ", " + hold + " B", next: hold, row: found.row, wait: found.wait, tries: 2},
				order{name: "11, " + found.name + ", " + hold + " B, and the next turn fails for good", next: hold, row: found.row, wait: found.wait, again: true})
		}
	}
	for _, order := range orders {
		t.Run(order.name, func(t *testing.T) {
			green, red, other := 0, 0, 0
			for round := range 20 {
				after := order.wait + time.Duration(3*round)*time.Millisecond // From the end of A to the prompt of B.
				synctest.Test(t, func(t *testing.T) {
					r, s := scripted(t)
					r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, order.tries
					r.launch()
					s.unseen.Store(true) // No request to the model follows the message until a turn is answered.
					var ended, shown, began, over, pointed, points, again, failed atomic.Int64
					var pointing atomic.Bool // The last turn that was no new try is the one that points.
					start := time.Now()
					now := func() int64 { return max(int64(time.Since(start)), 1) }
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Show()
						text := turn.Text()
						switch {
						case text == "Do it.":
							steered := <-turn.Steers()
							show := func() {
								turn.ShowSteered(steered)
								shown.Store(now())
							}
							if order.row == 0 {
								show()
							} else {
								time.AfterFunc(order.row, show)
							}
							ended.Store(now())
							return agentruntest.Outcome{}
						case strings.HasPrefix(text, "/compact"):
							began.Store(now())
							s.unseen.Store(false) // As in Codex, its request for the summary looks like an answer until it ends.
							turn.Compaction("in_progress")
							time.Sleep(order.takes)
							turn.Compaction("completed")
							s.unseen.Store(true)
							over.Store(now())
							return agentruntest.Outcome{}
						case text == "Go on." && order.next == "a person stops":
							began.Store(now())
							<-turn.Done()
							over.Store(now())
							return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
						case text == "Go on." && order.next == "a full context ends":
							began.Store(now())
							over.Store(now())
							return agentruntest.Outcome{Error: &acp.RequestError{Code: -32603, Message: "Internal error: Prompt is too long"}}
						case text == "Go on." && order.next == "the model refuses":
							began.Store(now())
							over.Store(now())
							return agentruntest.Outcome{Stop: acp.StopReasonRefusal}
						case text == "Once more." && order.again:
							return agentruntest.Overloaded()
						case text == "Go on.":
							began.Store(now())
							time.Sleep(order.takes)
							over.Store(now())
							failed.Add(1)
							return agentruntest.Overloaded()
						case strings.Contains(text, reads):
							pointed.CompareAndSwap(0, now())
							pointing.Store(true)
							if points.Add(1) == 1 && order.stops == "in" {
								return turn.Hold()
							}
							if order.fails {
								return agentruntest.Overloaded()
							}
						case strings.Contains(text, "529 Overloaded"):
							again.Add(1)
							if pointing.Load() && order.fails {
								return agentruntest.Overloaded()
							}
							if !pointing.Load() && !order.answers {
								over.Store(now())
								failed.Add(1)
								return agentruntest.Overloaded()
							}
						}
						s.unseen.Store(false)
						return agentruntest.Outcome{}
					}
					v := r.viewAs(ana, "write")
					isSaved := func() bool {
						v.mu.Lock()
						defer v.mu.Unlock()
						return slices.ContainsFunc(v.states, func(state string) bool { return strings.Contains(state, "m-81") && strings.Contains(state, "saved") })
					}
					r.turn("m-1", "Do it.").next()
					pass(time.Second)
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					saved := int64(0)
					if order.next != "" && order.row == 0 { // The launcher has to find the row before B begins.
						time.Sleep(after - 50*time.Millisecond)
						if isSaved() {
							saved = now()
						}
						time.Sleep(50 * time.Millisecond)
					} else if order.next != "" {
						time.Sleep(after)
					}
					switch order.next {
					case "fails":
						v.prompt("m-83", "Go on.")
					case "a full context ends", "the model refuses":
						v.prompt("m-83", "Go on.")
					case "a person stops":
						v.prompt("m-83", "Go on.")
						time.AfterFunc(500*time.Millisecond, func() {
							v.write(map[string]any{"method": acp.AgentMethodSessionCancel, "params": map[string]any{
								"sessionId": r.opened, "_meta": map[string]any{legionacp.KeyTurn: r.running()},
							}})
						})
					case "/compact":
						v.prompt("m-83", "/compact")
					case "daemon":
						r.compact()
					}
					for range 1000 {
						if saved == 0 && isSaved() {
							saved = now()
						}
						pass(time.Millisecond)
					}
					pass(order.takes + 500*time.Millisecond)
					if saved == 0 && isSaved() {
						saved = now() // Found only at the end of B.
					}
					cut, before := int64(0), 0 // The turns that point, and all prompts, before the next launch.
					if order.stops != "" {
						for range 60_000 { // To the end of the last try of B, and into the turn that points.
							if (order.next == "" || failed.Load() == int64(order.tries)+1) && (order.stops == "before" || points.Load() > 0) {
								break
							}
							pass(time.Millisecond)
						}
						pass(100 * time.Millisecond)
						if order.stops == "after" {
							pass(time.Hour)
						}
						cut, before = points.Load(), len(r.prompts())
						if order.dies {
							r.dies()
						} else {
							_ = r.end()
							r.launch()
						}
						v = r.viewAs(ana, "write")
					}
					pass(6 * time.Hour)
					rows := around(t, r, "Use main.")
					turns, unread := points.Load()-cut, unreadMark(t, r, "m-81")
					later := len(r.prompts()) - before
					v.prompt("m-84", "Once more.") // The next turn has the message.
					pass(time.Hour)
					more, still := points.Load()-cut-turns, unreadMark(t, r, "m-81")

					valid := rows == 1 && around(t, r, "Use main.") == 1 && saved > 0 && (turns == 0 || pointed.Load() > over.Load())
					switch {
					case order.next == "":
					case order.row == 0:
						valid = valid && saved < began.Load()
					default:
						valid = valid && began.Load() > 0 && began.Load() < saved
					}
					want, tries := int64(1), int64(0) // The count of failed tries in a row does not begin again with the turn that points.
					starts := 1                       // After the next launch.
					held := strings.HasPrefix(order.name, "11, ")
					wantMore := int64(0)
					if order.again {
						wantMore = 1
					}
					switch {
					case held:
						want = 0
					case order.stops == "after":
						want, tries, starts = 0, int64(order.tries), 0
					case order.answers:
						want, tries = 0, 1
					case order.next == "fails" || order.fails:
						tries = int64(order.tries)
					}
					result := "GREEN"
					switch {
					case !valid:
						result = "INVALID"
						other++
					case order.stops == "before" && cut != 0:
						result = "INVALID (the turn that points began before the launcher ended)"
						other++
					case (order.stops == "in" || order.stops == "after") && cut != 1:
						result = fmt.Sprintf("RED (turns that point before the launcher ended: %d, want 1)", cut)
						red++
					case order.stops != "" && later != starts:
						result = fmt.Sprintf("RED (turns after the next launch: %d, want %d)", later, starts)
						red++
					case order.stops != "" && turns != want:
						result = "RED (the turn after the next launch does not point to the message)"
						red++
					case again.Load() != tries:
						result = fmt.Sprintf("RED (new tries: %d, want %d)", again.Load(), tries)
						red++
					case turns != want:
						result = fmt.Sprintf("RED (turns that point: %d, want %d)", turns, want)
						red++
					case unread != (order.fails || held):
						result = fmt.Sprintf("RED (the mark is %t, want %t)", unread, order.fails || held)
						red++
					case more != wantMore || still:
						result = fmt.Sprintf("RED (after the next turn: %d more turns that point, the mark is %t)", more, still)
						red++
					default:
						green++
					}
					ms := func(at int64) string {
						if at == 0 {
							return "never"
						}
						return (time.Duration(at) - time.Duration(ended.Load())).Round(time.Millisecond).String()
					}
					fmt.Printf("ROUND %s, %d: %s, after the end of A: the row %s, B begins %s, found %s, B ends %s, the pointing turn %s; new tries %d, rows %d, prompts %.40q\n",
						order.name, round, result, ms(shown.Load()), ms(began.Load()), ms(saved), ms(over.Load()), ms(pointed.Load()), again.Load(), rows, r.prompts())
				})
			}
			fmt.Printf("ORDER %s: green %d, red %d, invalid %d of 20\n", order.name, green, red, other)
			if green != 20 {
				t.Fail()
			}
		})
	}
}

// unreadMark says whether the journal on the disk says that the model did not read the message.
func unreadMark(t *testing.T, r *rig, message string) bool {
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
	if _, known := kept.Messages[message]; !known {
		t.Fatalf("the journal does not know the message %s", message)
	}
	return kept.Messages[message].Inside
}

// around gives how many rows of the conversation hold the text.
func around(t *testing.T, r *rig, text string) (rows int) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.agent.ConfigDir, "projects", "-scripted", r.opened+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		if strings.Contains(line, `"`+text+`"`) {
			rows++
		}
	}
	return rows
}
