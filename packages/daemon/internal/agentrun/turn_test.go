package agentrun_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
	"github.com/google/uuid"
)

func TestMessageIsStartedOnlyWhenTheConversationShowsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		show := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Until(show)
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		answer := r.turn("m1", "Do it.")
		pass(20 * time.Second)
		answer.silent()
		close(show)
		wantStarted(t, answer.next(), r.running())
		wantPrompts(t, r, "Do it.")
	})
}

func TestRepeatOfTheRunningMessageWaitsWithIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		show := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Until(show)
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		first := r.turn("m1", "Do it.")
		repeat := r.turn("m1", "Do it.")
		repeat.silent()
		close(show)
		wantStarted(t, first.next(), r.running())
		wantStarted(t, repeat.next(), r.running())
		wantPrompts(t, r, "Do it.")
	})
}

func TestStartedMessageKeepsItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		answer := r.turn("m1", "Do it.").next()
		pass(time.Second)
		turn := r.daemon.ends()[0].Turn
		wantStarted(t, answer, turn)
		wantStarted(t, r.turn("m1", "Do it.").next(), turn)
		wantPrompts(t, r, "Do it.")
	})
}

func TestMessageDuringAnotherTurnGetsBusyAndLaterAPointer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		after time.Duration
	}{
		"in the millisecond in which the turn started": {},
		"later in the turn":                            {after: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					turn.Until(finish)
					return agentruntest.Outcome{}
				}
				r.launch()
				began := time.Now()
				r.turn("m1", "Do it.")
				second := r.turn("m2", "And this.")
				if passed := time.Since(began); passed != 0 {
					t.Fatalf("m2 came %s after the turn began, so this test shows nothing about the same millisecond", passed)
				}
				busy, ok := second.next().(launcherwire.TurnBusy)
				if !ok || busy.Turn != r.running() {
					t.Fatalf("got the answer %+v, want busy with the turn %s", busy, r.running())
				}
				pass(tc.after)
				r.agent.Put(r.opened, "And this.")
				close(finish)
				pass(time.Second)

				if _, started := r.turn("m2", "And this.").next().(launcherwire.TurnStarted); !started {
					t.Fatal("the message of a finished turn got no turn of its own")
				}
				if prompts := r.prompts(); len(prompts) != 2 || !strings.Contains(prompts[1], "already in this conversation") {
					t.Fatalf("the conversation holds the text of m2, and the program got the prompts %q, want one for m2 that points to it and does not write it again", prompts)
				}
			})
		})
	}
}

func TestMessageThatWasBusyAndIsNotShownComesWithItsText(t *testing.T) {
	t.Parallel()
	for name, older := range map[string]bool{"and nothing else has it": false, "and a message had it a millisecond before the turn": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						turn.Until(finish)
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				want := []string{"Do it.", "And this."}
				if older {
					r.turn("m0", "And this.").next()
					pass(time.Millisecond)
					want = append([]string{"And this."}, want...)
				}
				r.turn("m1", "Do it.").next()
				r.turn("m2", "And this.").next()
				close(finish)
				pass(time.Second)
				r.turn("m2", "And this.").next()
				wantPrompts(t, r, want...)
			})
		})
	}
}

func TestMessageThatThePluginSawGetsAPointer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		ask(r, launcherwire.TurnRequest{
			ID: uuid.NewString(), Conversation: r.opened, Message: "m1",
			Blocks: []acp.ContentBlock{acp.TextBlock("Do it.")}, Existing: &launcherwire.ExistingMessage{Row: "r1"},
		}, launcherwire.DecodeTurnAnswer).next()
		wantPrompts(t, r, "already in this conversation")
		if strings.Contains(r.prompts()[0], "Do it.") {
			t.Fatalf("the prompt repeats the text of the message: %q", r.prompts()[0])
		}
	})
}

func TestMessageIsFoundByItsWholeContent(t *testing.T) {
	t.Parallel()
	picture := []acp.ContentBlock{acp.TextBlock("Look at this."), acp.ImageBlock("QUJD", "image/png")}
	for name, tc := range map[string]struct {
		message []acp.ContentBlock
		held    string
	}{
		"only the text of a picture":          {message: picture, held: "Look at this."},
		"its text as a part of another one":   {message: []acp.ContentBlock{acp.TextBlock("Delete it.")}, held: "Do not say: Delete it."},
		"its text with other spaces":          {message: []acp.ContentBlock{acp.TextBlock("  Delete it.")}, held: "Delete it."},
		"its two texts in one text of theirs": {message: []acp.ContentBlock{acp.TextBlock("Stop."), acp.TextBlock("Go.")}, held: "Stop.\nGo."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						turn.Until(finish)
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				give := func() launcherwire.TurnAnswer {
					return ask(r, launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: r.opened, Message: "m2", Blocks: tc.message}, launcherwire.DecodeTurnAnswer).next()
				}
				if answer, busy := give().(launcherwire.TurnBusy); !busy {
					t.Fatalf("got the answer %+v, want busy", answer)
				}
				pass(time.Second)
				r.agent.Put(r.opened, tc.held)
				close(finish)
				pass(time.Second)
				give()
				if got, want := asJSON(t, r.lastPrompt()), asJSON(t, tc.message); got != want {
					t.Fatalf("the message m2 is lost: the conversation held only %q, and the prompt for m2 was %s, want %s", tc.held, got, want)
				}
			})
		})
	}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestPointerNamesItsMessage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				turn.Until(finish)
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.turn("m2", "The second.").next()
		pass(time.Second)
		secondRow := r.agent.Put(r.opened, "The second.")
		r.turn("m3", "The third.").next()
		thirdRow := r.agent.Put(r.opened, "The third.")
		close(finish)
		pass(time.Second)
		r.turn("m2", "The second.").next()
		pass(time.Second)
		r.turn("m3", "The third.").next()
		pass(time.Second)
		wantPrompts(t, r, "Do it.", "already in this conversation", "already in this conversation")
		second, third := r.prompts()[1], r.prompts()[2]
		if !strings.Contains(second, "`m2`") || strings.Contains(second, "`m3`") || !strings.Contains(third, "`m3`") || strings.Contains(third, "`m2`") {
			t.Fatalf("two messages wait, and their prompts do not say which one each of them is for, so the agent can act on one of them twice and lose the other:\n%s\n%s", second, third)
		}
		for prompt, row := range map[string]string{second: secondRow, third: thirdRow} {
			if !strings.Contains(prompt, "One newer message came after it.") || !strings.Contains(prompt, "`"+row+"`") {
				t.Errorf("the prompt does not say where its message is, with one newer message after the row %s: %q", row, prompt)
			}
			if strings.Contains(prompt, "The second.") || strings.Contains(prompt, "The third.") {
				t.Errorf("the prompt repeats the text of a message: %q", prompt)
			}
		}
	})
}

func TestMessageForAnotherConversationIsRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		answer := ask(r, launcherwire.TurnRequest{
			ID: uuid.NewString(), Conversation: "another", Message: "m1", Blocks: []acp.ContentBlock{acp.TextBlock("Do it.")},
		}, launcherwire.DecodeTurnAnswer)
		wantRefused(t, answer.next(), launcherwire.RefusalOtherConversation)
		wantPrompts(t, r)
	})
}

func TestBlockThatTheProgramDropsBecomesAText(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		ask(r, launcherwire.TurnRequest{
			ID: uuid.NewString(), Conversation: r.opened, Message: "m1",
			Blocks: []acp.ContentBlock{acp.TextBlock("Listen."), acp.AudioBlock("UklGRg==", "audio/wav")},
		}, launcherwire.DecodeTurnAnswer).next()
		wantPrompts(t, r, "Listen.\n[The message had a sound here (audio/wav)")
	})
}

func TestTurnThatTheProgramStartsIsATurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		finish := make(chan struct{})
		go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Until(finish)
			turn.Say("The job is done.")
			return agentruntest.Outcome{CostUSD: 0.25}
		})
		synctest.Wait()
		turn := r.running()
		if turn == "" {
			t.Fatal("no turn is open while the program works")
		}
		if busy, ok := r.turn("m1", "Do it.").next().(launcherwire.TurnBusy); !ok || busy.Turn != turn {
			t.Fatalf("got the answer %+v, want busy", busy)
		}
		close(finish)
		pass(time.Second)
		ends := r.daemon.ends()
		if len(ends) != 1 || ends[0].Turn != turn || ends[0].Reason != launcherwire.EndReasonCompleted || ends[0].CostUSD != 0.25 || ends[0].Model != agentruntest.Model {
			t.Fatalf("the daemon got the ends %+v, want the completed turn %s with its model and cost", ends, turn)
		}
	})
}

func TestMessageInTheConversationComesAsAPointerAfterAStop(t *testing.T) {
	t.Parallel()
	for name, again := range map[string]bool{"asked for again during the next turn": true, "asked for again after it": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch turn.Text() {
					case "Do it.":
						return turn.Hold()
					case "Something else.":
						turn.Until(finish)
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				r.turn("m2", "And this.").next()
				pass(time.Second)
				r.agent.Put(r.opened, "And this.")
				wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
				wantRefused(t, r.turn("m2", "And this.").next(), launcherwire.RefusalStopped)
				pass(time.Second)
				r.turn("m3", "Something else.").next()
				if again {
					if answer, busy := r.turn("m2", "And this.").next().(launcherwire.TurnBusy); !busy {
						t.Fatalf("got the answer %+v, want busy", answer)
					}
				}
				close(finish)
				pass(time.Second)
				if _, started := r.turn("m2", "And this.").next().(launcherwire.TurnStarted); !started {
					t.Fatal("the message got no turn of its own after the next turn")
				}
				wantPrompts(t, r, "Do it.", "Something else.", "already in this conversation")
			})
		})
	}
}

type settles struct {
	agentrun.Program
	settle func(context.Context) error
}

func (s settles) Settle(ctx context.Context) error { return s.settle(ctx) }

func TestTheEndWaitsFiveSecondsAtMostForWhatTheProgramWrites(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.wrap = func(program agentrun.Program) agentrun.Program {
			return settles{program, func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			}}
		}
		r.launch()
		r.turn("m1", "Do it.")
		pass(4 * time.Second)
		wantReasons(t, r)
		pass(2 * time.Second)
		wantReasons(t, r, launcherwire.EndReasonCompleted)
	})
}
