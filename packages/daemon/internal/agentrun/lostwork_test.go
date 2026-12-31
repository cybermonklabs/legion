package agentrun_test

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const backgroundEnded = "in the background ended with it"

func (r *rig) losesItsJob() {
	r.t.Helper()
	if err := r.end(); err != nil {
		r.t.Fatal(err)
	}
	r.agent.Unfinished = true
}

func TestAnAgentAtRestHearsOnceThatItsJobInTheBackgroundIsGone(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(r *rig) (made time.Time){
		"on the same disk": func(r *rig) time.Time {
			if err := r.end(); err != nil {
				r.t.Fatal(err)
			}
			return time.Time{}
		},
		"on a new disk": (*rig).losesTheDisk,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.turn("m0", "Start a job.").next()
				pass(time.Second)
				made := ends(r)
				r.agent.Unfinished = true
				r.launch()
				pass(time.Hour)
				wantPrompts(t, r, "Start a job.", backgroundEnded)
				if !made.IsZero() {
					wantNewWorkspace(t, r, made, false, true)
				}
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				r.launch()
				pass(time.Hour)
				r.turn("m1", "Go on.").next()
				pass(time.Second)
				wantPrompts(t, r, "Start a job.", backgroundEnded, "Go on.")
				if last := r.prompts()[2]; strings.Contains(last, backgroundEnded) {
					t.Errorf("the agent heard it, and the next prompt says it again: %q", last)
				}
			})
		})
	}
}

func TestAnAgentHearsThatItsJobIsGoneWhenItsLauncherDiedBeforeItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.turn("m0", "Start a job.").next()
		pass(time.Second)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		kept, err := journal.Open(r.settings.Journal, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(kept.LoseWork(r.opened), kept.Close()); err != nil {
			t.Fatal(err)
		}
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r, "Start a job.", backgroundEnded)
	})
}

func TestALostJobStartsNoSecondTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before func(r *rig)
		after  func(r *rig)
		want   []string
	}{
		"after a turn that was interrupted": {
			before: func(r *rig) {
				r.turn("m1", "Hold.").next()
				r.crash()
				r.agent.Unfinished = true
			},
			want: []string{"Start a job.", "Hold.", "was interrupted"},
		},
		"after a turn that a person stopped": {
			before: func(r *rig) {
				r.turn("m1", "Hold.").next()
				r.stopTurn(r.running()).next()
				pass(time.Second)
				r.losesItsJob()
			},
			after: func(r *rig) { r.turn("m2", "Go on.").next() },
			want:  []string{"Start a job.", "Hold.", "Go on."},
		},
		"after a turn that a person stopped, and a compaction": {
			before: func(r *rig) {
				r.turn("m1", "Hold.").next()
				r.stopTurn(r.running()).next()
				pass(time.Second)
				r.compact()
				pass(time.Second)
				r.losesItsJob()
			},
			after: func(r *rig) { r.turn("m2", "Go on.").next() },
			want:  []string{"Start a job.", "Hold.", "/compact", "Go on."},
		},
		"after a turn that the controller cancelled": {
			before: func(r *rig) {
				r.turn("m1", "Hold.").next()
				if cancelled, err := r.daemon.orders().CancelTurn(r.t.Context(), r.opened, r.running()); !cancelled || err != nil {
					r.t.Fatalf("got %v, %v, want the turn cancelled", cancelled, err)
				}
				r.losesItsJob()
			},
			want: []string{"Start a job.", "Hold.", backgroundEnded},
		},
		"when a person stops the turn that says it": {
			before: func(r *rig) {
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					return turn.Hold()
				}
				r.losesItsJob()
			},
			after: func(r *rig) {
				r.stopTurn(r.running()).next()
				pass(time.Second)
				if err := r.end(); err != nil {
					r.t.Fatal(err)
				}
				r.launch()
			},
			want: []string{"Start a job.", backgroundEnded},
		},
		"when the model fails until its limit": {
			before: func(r *rig) {
				r.agent.Refuse = func(string) *acp.RequestError { return agentruntest.Overloaded().Error }
				r.losesItsJob()
			},
			want: []string{"Start a job.", backgroundEnded, "a new try", "a new try", "a new try"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.turn("m0", "Start a job.").next()
				pass(time.Second)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if strings.HasPrefix(turn.Text(), "Hold.") {
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				tc.before(r)
				r.launch()
				pass(time.Hour)
				if tc.after != nil {
					tc.after(r)
					pass(time.Hour)
				}
				wantPrompts(t, r, tc.want...)
			})
		})
	}
}
