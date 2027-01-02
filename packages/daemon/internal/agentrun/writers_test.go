package agentrun_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func (v *viewer) messages() (lines []string) {
	v.r.t.Helper()
	var part legionacp.SessionHistoryResult[json.RawMessage]
	v.call(&part, legionacp.MethodSessionHistory, map[string]any{"sessionId": v.r.opened, "from": 1, "to": v.last})
	for _, params := range part.Updates {
		var line struct {
			Update struct {
				Kind    string `json:"sessionUpdate"`
				Content struct {
					Text string `json:"text"`
				} `json:"content"`
				Meta struct {
					Delivery string `json:"dev.theorem.legion/deliveryId"`
					Actor    string `json:"dev.theorem.legion/actingFor"`
				} `json:"_meta"`
			} `json:"update"`
			Meta struct {
				At int64 `json:"dev.theorem.legion/at"`
			} `json:"_meta"`
		}
		if err := json.Unmarshal(params, &line); err != nil {
			v.r.t.Fatal(err)
		}
		if update := line.Update; update.Kind == "user_message_chunk" {
			lines = append(lines, message(update.Meta.Delivery, update.Content.Text, update.Meta.Actor, line.Meta.At))
		}
	}
	return lines
}

type joins struct{ agentrun.Program }

func (joins) Joins() bool { return true }

func (r *rig) joinsTexts() {
	wrap := r.wrap
	r.agent.Joins = true
	r.wrap = func(program agentrun.Program) agentrun.Program {
		if wrap != nil {
			program = wrap(program)
		}
		return joins{program}
	}
}

func message(delivery, text, writer string, at int64) string {
	return fmt.Sprintf("%q: %s by %q at %d", delivery, text, writer, at)
}

func wantWriter(t *testing.T, r *rig, delivery, want string) {
	t.Helper()
	lines := r.view("watch").messages()
	for _, line := range lines {
		if strings.HasPrefix(line, fmt.Sprintf("%q: ", delivery)) {
			if !strings.Contains(line, fmt.Sprintf(" by %q at ", want)) {
				t.Errorf("a client sees %s, want it by %q", line, want)
			}
			return
		}
	}
	t.Errorf("no line of a client is %s: %q", delivery, lines)
}

func TestTwoEqualMessagesThatAreReadTogetherKeepTheirWritersOverARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.ShowSteered(<-turn.Steers(), <-turn.Steers())
			turn.Say("Done.")
			return agentruntest.Outcome{}
		}
		a, b := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		began := time.Now().UnixMilli()
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		went := time.Now().UnixMilli()
		a.steer("m-2", "Yes.", legionacp.OutcomeInjected)
		b.steer("m-3", "Yes.", legionacp.OutcomeInjected)
		pass(time.Minute)
		r.dies()
		wantLines(t, r.view("watch").messages(), message("m-1", "Do it.", "", began),
			message("m-2", "Yes.\n", ana, went), message("m-3", "Yes.", ben, went))
	})
}

func TestEachMessageKeepsItsWriterOverARestart(t *testing.T) {
	for name, tc := range map[string]struct {
		later    time.Duration
		lost     bool
		starts   int
		together bool
		joins    bool
	}{
		"soon after":                      {time.Second, false, 1, false, false},
		"after eight days":                {8 * 24 * time.Hour, false, 1, false, false},
		"after two starts":                {time.Second, false, 2, false, false},
		"without the saved file":          {time.Second, true, 1, false, false},
		"read together":                   {time.Second, false, 1, true, false},
		"under new IDs":                   {time.Second, false, 1, false, true},
		"under new IDs, after eight days": {8 * 24 * time.Hour, false, 1, false, true},
		"under new IDs, after two starts": {time.Second, false, 2, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const other = "agent:leg-9-implementer"
				r := newRig(t)
				r.wrap, r.agent.Steering, r.agent.Unshown = answersAtOnce, true, true
				if tc.joins {
					r.joinsTexts()
				}
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						first, second := <-turn.Steers(), <-turn.Steers()
						time.Sleep(time.Minute)
						if tc.together {
							turn.ShowSteered(first, "By nobody.", second)
						} else {
							turn.ShowSteered(first)
							turn.ShowSteered(second)
						}
					}
					turn.Say("Done.")
					return agentruntest.Outcome{}
				}
				var want []string
				saved := func(delivery, text, writer string, at time.Time) {
					if tc.lost {
						delivery, writer = "", ""
					}
					want = append(want, message(delivery, text, writer, at.UnixMilli()))
				}
				a, b, many := r.viewAs(ana, "write"), r.viewAs(ben, "write"), r.view("write")
				began := a.prompt("m-1", "Do it.")
				saved("m-1", "Do it.", ana, time.Now())
				bothRead := time.Now().Add(2*time.Second + time.Minute)
				pass(time.Second)
				b.steer("m-2", "Use main.", legionacp.OutcomeInjected)
				if tc.together {
					saved("", "Use main.\n", "", bothRead)
					saved("", "By nobody.\n", "", bothRead)
				} else {
					saved("m-2", "Use main.", ben, bothRead)
				}
				pass(time.Second)
				a.steer("m-3", "Use Go.", legionacp.OutcomeInjected)
				saved("m-3", "Use Go.", ana, bothRead)
				pass(2 * time.Minute)
				a.ended(began, `{"stopReason":"end_turn"}`)
				many.asked++
				many.send(map[string]any{"id": many.asked, "method": acp.AgentMethodSessionPrompt, "params": written(many, "m-4", "Use main.", map[string]any{legionacp.KeyActingFor: other})})
				saved("m-4", "Use main.", other, time.Now())
				pass(time.Second)
				r.turn("m-5", "From before.").next()
				saved("m-5", "From before.", "", time.Now())
				pass(tc.later)
				if tc.lost {
					if err := os.Remove(filepath.Join(r.dir, "writers.jsonl")); err != nil {
						t.Fatal(err)
					}
				}
				for range tc.starts {
					r.dies()
				}
				wantLines(t, r.view("watch").messages(), want...)
			})
		})
	}
}

func TestEachMessageHasItsWriterAfterARestartAlsoWhenTheEndOfItsTurnCouldNotSaveIt(t *testing.T) {
	t.Parallel()
	for name, unread := range map[string]bool{"the conversation cannot be read": true, "the writer cannot be written": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := limited(t, begins(func(turn *agentruntest.Turn) { turn.Use("Bash", "make", nil) }))
				file := filepath.Join(r.dir, "writers.jsonl")
				var fails atomic.Bool
				fails.Store(true)
				if unread {
					r.wrap = func(program agentrun.Program) agentrun.Program { return unreadable{program, &fails} }
				} else if err := os.Mkdir(file, 0o700); err != nil {
					t.Fatal(err)
				}
				r.launch()
				r.turn("m1", "Do it.").within(time.Second)
				turn := r.running()
				pass(time.Hour + time.Minute)
				r.viewAs(ana, "write").prompt("m2", "Then this.")
				pass(time.Minute)
				wantPrompts(t, r, "Do it.", wasCancelled, "Then this.")
				r.wrap = nil
				if !unread {
					if err := os.Remove(file); err != nil {
						t.Fatal(err)
					}
				}
				r.dies()
				wantWriter(t, r, "cancelled-call/"+turn, legionacp.ActorLegion)
				wantWriter(t, r, "m2", ana)
			})
		})
	}
}

func TestAResultThatWentIntoATurnIsSavedAndFromLegionAfterARestart(t *testing.T) {
	t.Parallel()
	for name, joins := range map[string]bool{"under its ID": false, "under a new ID": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				r.agent.Steering = true
				if joins {
					r.joinsTexts()
				}
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					<-turn.Steers()
					turn.Say("Done.")
					return agentruntest.Outcome{}
				}
				v := r.view("watch")
				asked := time.Now().UnixMilli()
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				ended := time.Now().UnixMilli()
				r.jobEnds("job:call_1", result)
				pass(time.Minute)
				v.saw("m-1: Do it., by ", "m-1 is saved", "job:call_1: "+result+", by legion", "job:call_1 is saved")
				r.dies()
				wantLines(t, r.view("watch").messages(),
					message("m-1", "Do it.", "", asked), message("job:call_1", result, legionacp.ActorLegion, ended))
			})
		})
	}
}

func TestARefusedReportIsToldInTheNameOfLegion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		key := r.savesIn("Do it.", nil)
		r.daemon.refusal = replaced
		r.launch()
		r.turn("m-1", "Do it.").next()
		pass(time.Hour)
		told := func(delivery string) {
			t.Helper()
			lines := r.view("watch").messages()
			if len(lines) != 2 || !strings.HasPrefix(lines[1], fmt.Sprintf("%q: A report that you saved was refused.", delivery)) ||
				!strings.Contains(lines[1], fmt.Sprintf(" by %q at ", legionacp.ActorLegion)) {
				t.Fatalf("the client has the messages %q, want the one of the daemon and then the refusal %q by %q", lines, delivery, legionacp.ActorLegion)
			}
		}
		told("")
		r.dies()
		told("saved-report-refused/" + *key)
	})
}

func TestAMessageKeepsItsWriterBehindANoteOfTheLauncher(t *testing.T) {
	for name, joins := range map[string]bool{"with a block for each": false, "in one text with it": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				if joins {
					r.joinsTexts()
				}
				r.launch()
				r.stoppedTurn()
				pass(time.Minute)
				went := time.Now().UnixMilli()
				r.viewAs(ana, "write").prompt("m-2", "Go on.")
				pass(time.Minute)
				for range 2 {
					r.dies()
					wantLines(t, r.view("watch").messages()[1:],
						message("job:One", "The stop ended your background subagent One"+stopped, "legion", went), message("m-2", "Go on.", ana, went))
				}
			})
		})
	}
}

func TestAMessageOfNoKnownWriterKeepsTheTimeThatTheProgramGivesIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.joinsTexts()
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			time.Sleep(time.Second)
			return turn.Reply("Done.")
		}
		r.viewAs(ana, "write").prompt("m-1", "Do it.")
		pass(time.Second)
		shown := time.Now().UnixMilli()
		pass(time.Minute)
		if err := os.Remove(filepath.Join(r.dir, "writers.jsonl")); err != nil {
			t.Fatal(err)
		}
		r.dies()
		wantLines(t, r.view("watch").messages(), message("", "Do it.", "", shown))
	})
}

func (v *viewer) promptsWith(message string, blocks ...acp.ContentBlock) {
	v.r.t.Helper()
	params := written(v, message, "", nil)
	params["prompt"] = blocks
	v.asked++
	v.send(map[string]any{"id": v.asked, "method": acp.AgentMethodSessionPrompt, "params": params})
}

func TestEachKindOfMessageKeepsItsWriterInOneText(t *testing.T) {
	picture := acp.ImageBlock("AA==", "image/png")
	plan := acp.ResourceBlock(acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: "file:///plan.md", Text: "The plan."}})
	for name, tc := range map[string]struct {
		blocks []acp.ContentBlock
		want   []string
	}{
		"a picture":                 {[]acp.ContentBlock{picture}, []string{""}},
		"a picture behind a text":   {[]acp.ContentBlock{acp.TextBlock("Look."), picture}, []string{"Look.", ""}},
		"a file between two texts":  {[]acp.ContentBlock{acp.TextBlock("Read this."), plan, acp.TextBlock("Then go on.")}, []string{"Read this.\n\nThe plan.\n\nThen go on."}},
		"white space at both ends":  {[]acp.ContentBlock{acp.TextBlock("\n Do it. \n")}, []string{"Do it."}},
		"an empty line in the text": {[]acp.ContentBlock{acp.TextBlock("Do it.\n\nThen stop.")}, []string{"Do it.\n\nThen stop."}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.joinsTexts()
				r.launch()
				went := time.Now().UnixMilli()
				r.viewAs(ana, "write").promptsWith("m-1", tc.blocks...)
				pass(time.Minute)
				r.dies()
				var want []string
				for _, text := range tc.want {
					want = append(want, message("m-1", text, ana, went))
				}
				wantLines(t, r.view("watch").messages(), want...)
			})
		})
	}
}

func TestATextThatTheProgramChangedHasNoWriter(t *testing.T) {
	picture := acp.ImageBlock("AA==", "image/png")
	skill := acp.TextBlock("/skill:plain-words this text")
	for name, tc := range map[string]struct {
		noted  bool
		blocks []acp.ContentBlock
		kept   []acp.ContentBlock
		want   []string
	}{
		"a command":                  {false, []acp.ContentBlock{skill}, []acp.ContentBlock{acp.TextBlock("Write plainly.")}, []string{"Write plainly."}},
		"a command with a picture":   {false, []acp.ContentBlock{skill, picture}, []acp.ContentBlock{acp.TextBlock("Write plainly."), picture}, []string{"Write plainly.", ""}},
		"a message":                  {false, []acp.ContentBlock{acp.TextBlock("Use the key abc.")}, []acp.ContentBlock{acp.TextBlock("Use the key ***.")}, []string{"Use the key ***."}},
		"a message behind a note":    {true, []acp.ContentBlock{acp.TextBlock("Do it.")}, []acp.ContentBlock{acp.TextBlock("Other words.")}, []string{"Other words."}},
		"a text with the note alone": {true, []acp.ContentBlock{acp.TextBlock("Do it.")}, nil, []string{commandReport}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.joinsTexts()
				r.host.shell = prints("ok\n", nil)
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Prompt = tc.kept
					if tc.kept == nil {
						turn.Prompt = []acp.ContentBlock{acp.TextBlock(commandReport)}
					}
					return turn.Reply("Done.")
				}
				writer := r.viewAs(ana, "write")
				if tc.noted {
					writer.asksShell("m-1", "true")
				}
				went := time.Now().UnixMilli()
				writer.promptsWith("m-2", tc.blocks...)
				pass(time.Minute)
				r.dies()
				var want []string
				for _, text := range tc.want {
					want = append(want, message("", text, "", went))
				}
				wantLines(t, r.view("watch").messages(), want...)
			})
		})
	}
}

const commandReport = "This shell command was run in your directory, by a person. Nothing is asked of you: this is the command and what it printed." +
	"\n\n!true\n\n```\nok\n```"

func TestAMessageWhoseTextIsNotSavedHasNoWriter(t *testing.T) {
	for name, fails := range map[string]bool{"the file cannot be written": true, "an earlier release sent it": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.joinsTexts()
				r.host.shell = prints("ok\n", nil)
				file := filepath.Join(r.dir, "writers.jsonl")
				if fails {
					if err := os.Mkdir(file, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if !strings.Contains(turn.Text(), "Do it.") {
						return turn.Reply("OK")
					}
					turn.Show()
					return turn.Hold()
				}
				writer := r.viewAs(ana, "write")
				writer.asksShell("m-1", "true")
				went := time.Now().UnixMilli()
				writer.prompt("m-2", "Do it.")
				synctest.Wait()
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					r.dies()
					wantLines(t, r.view("watch").messages()[:1], message("", commandReport+"\n\nDo it.", "", went))
				}
			})
		})
	}
}

func TestADamagedLengthOfANoteNamesNobody(t *testing.T) {
	for name, length := range map[string]string{"too long": "100000", "below nothing": "-1"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.joinsTexts()
				r.host.shell = prints("ok\n", nil)
				r.launch()
				writer := r.viewAs(ana, "write")
				writer.asksShell("m-1", "true")
				went := time.Now().UnixMilli()
				writer.prompt("m-2", "Do it.")
				pass(time.Minute)
				file := filepath.Join(r.dir, "writers.jsonl")
				saved, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				damaged := strings.Replace(string(saved), fmt.Sprintf(`"ahead":%d`, len(commandReport)), `"ahead":`+length, 1)
				if damaged == string(saved) {
					t.Fatalf("the file has no length of the note:\n%s", saved)
				}
				if err := os.WriteFile(file, []byte(damaged), 0o600); err != nil {
					t.Fatal(err)
				}
				r.dies()
				wantLines(t, r.view("watch").messages(), message("", commandReport+"\n\nDo it.", "", went))
			})
		})
	}
}
