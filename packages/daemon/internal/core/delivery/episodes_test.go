package delivery

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

type episode struct {
	kind    string
	subject string
	number  int64
}

// unopenedEnds runs every table case through run and returns how many close and moot effects it
// read and those that name an episode no open of the same case named before them, nor a record the
// case's start state already held: the composed step refuses such an end.
func unopenedEnds(run stepper) (int, []string) {
	ends := 0
	var bad []string
	for _, tb := range tables() {
		for _, c := range tb.cases() {
			opened := map[episode]bool{}
			for _, o := range c.start.Owed {
				opened[episode{o.Kind, o.Subject, o.Episode}] = true
			}
			s := c.start
			for _, st := range c.steps {
				var effects []Effect
				s, effects = run(Defaults(), s, st.event)
				for _, e := range effects {
					var named episode
					switch e.Kind {
					case EffectOpen:
						opened[episode{e.Open.Kind, e.Open.Subject, e.Open.Episode}] = true
						continue
					case EffectClose:
						named = episode{e.Close.Kind, e.Close.Subject, e.Close.Episode}
					case EffectMoot:
						named = episode{e.Moot.Kind, e.Moot.Subject, e.Moot.Episode}
					default:
						continue
					}
					ends++
					if !opened[named] {
						bad = append(bad, fmt.Sprintf("%s/%s: %s of %+v", tb.name, c.name, e.Kind, named))
					}
				}
			}
		}
	}
	return ends, bad
}

func TestEveryEndNamesAnOpenedEpisode(t *testing.T) {
	t.Parallel()
	ends, bad := unopenedEnds(Step)
	if ends == 0 {
		t.Fatal("the tables' events made Step emit no close or moot at all, so this check read nothing")
	}
	for _, b := range bad {
		t.Errorf("an end names an episode never opened: %s", b)
	}
	shifted := func(l Limits, s State, e Event) (State, []Effect) {
		got, effects := Step(l, s, e)
		for i := range effects {
			effects[i].Close.Episode += 1000
			effects[i].Moot.Episode += 1000
		}
		return got, effects
	}
	if _, planted := unopenedEnds(shifted); len(planted) == 0 {
		t.Error("the check finds nothing in a Step whose closes and moots name episodes it never opened")
	}
}

// sharedWithdrawals are the words the shared leaf lets a Moot name.
var sharedWithdrawals = []core.Withdrawal{core.TaskStopped, core.EntrySuperseded, core.TaskWithdrawn, core.NoLongerWanted,
	core.Backlog, core.ProjectPause, core.RunEnd, core.NothingToTell}

// foreignMoots runs every table case through run and returns how many moot effects it read and
// those whose By is none of the shared leaf's words: the composed step cannot end such an entry.
func foreignMoots(run stepper) (int, []string) {
	moots := 0
	var bad []string
	for _, tb := range tables() {
		for _, c := range tb.cases() {
			s := c.start
			for _, st := range c.steps {
				var effects []Effect
				s, effects = run(limits(), s, st.event)
				for _, e := range effects {
					if e.Kind != EffectMoot {
						continue
					}
					moots++
					if !slices.Contains(sharedWithdrawals, e.Moot.By) {
						bad = append(bad, fmt.Sprintf("%s/%s: moot of %s %s by %q", tb.name, c.name, e.Moot.Kind, e.Moot.Subject, e.Moot.By))
					}
				}
			}
		}
	}
	return moots, bad
}

func TestEveryMootNamesASharedWithdrawal(t *testing.T) {
	t.Parallel()
	moots, bad := foreignMoots(Step)
	if moots == 0 {
		t.Fatal("the tables' events made Step emit no moot at all, so this check read nothing")
	}
	t.Logf("%d moots read", moots)
	for _, b := range bad {
		t.Errorf("a moot names a word the shared leaf does not: %s", b)
	}
	reworded := func(l Limits, s State, e Event) (State, []Effect) {
		got, effects := Step(l, s, e)
		for i := range effects {
			effects[i].Moot.By = "superseded"
		}
		return got, effects
	}
	if _, planted := foreignMoots(reworded); len(planted) == 0 {
		t.Error("the check finds nothing in a Step whose moots name a word outside the shared set")
	}
}

// invalidCloses checks the close effects produced by all table sequences, including the notice
// carriage paths. Notice carriage is reported to the composed step rather than closed here.
func invalidCloses(run stepper) (closes, carries int, bad []string) {
	for _, tb := range tables() {
		for _, c := range tb.cases() {
			s := c.start
			for _, st := range c.steps {
				var effects []Effect
				s, effects = run(limits(), s, st.event)
				for _, e := range effects {
					switch e.Kind {
					case EffectNoticeCarried:
						carries++
					case EffectClose:
						closes++
						if e.Close.Kind == KindNotice || !core.ValidOutcome(e.Close.Kind, e.Close.Outcome) {
							bad = append(bad, fmt.Sprintf("%s/%s: close %q outcome %q", tb.name, c.name, e.Close.Kind, e.Close.Outcome))
						}
					}
				}
			}
		}
	}
	return closes, carries, bad
}

func TestEveryCloseHasAValidOutcomeAndNoNoticeClose(t *testing.T) {
	t.Parallel()
	closes, carries, bad := invalidCloses(Step)
	if closes == 0 || carries == 0 {
		t.Fatalf("tables emitted %d closes and %d carries; both paths must be exercised", closes, carries)
	}
	for _, b := range bad {
		t.Error(b)
	}
	noticeClose := func(l Limits, s State, e Event) (State, []Effect) {
		next, effects := Step(l, s, e)
		for _, effect := range effects {
			if effect.Kind == EffectNoticeCarried {
				effects = append(effects, Effect{Kind: EffectClose, Close: core.Close{
					Kind: KindNotice, Subject: effect.NoticeCarried.Notice, Episode: 1, Outcome: core.Started,
				}})
				break
			}
		}
		return next, effects
	}
	if _, _, planted := invalidCloses(noticeClose); len(planted) == 0 {
		t.Error("close check did not catch a planted notice close")
	}
	invalidOutcome := func(l Limits, s State, e Event) (State, []Effect) {
		next, effects := Step(l, s, e)
		for i := range effects {
			if effects[i].Kind == EffectClose {
				effects[i].Close.Outcome = core.Outcome("invalid")
			}
		}
		return next, effects
	}
	if _, _, planted := invalidCloses(invalidOutcome); len(planted) == 0 {
		t.Error("close check did not catch a planted invalid outcome")
	}
	invalidKind := func(l Limits, s State, e Event) (State, []Effect) {
		next, effects := Step(l, s, e)
		for i := range effects {
			if effects[i].Kind == EffectClose {
				effects[i].Close.Kind = "invalid"
			}
		}
		return next, effects
	}
	if _, _, planted := invalidCloses(invalidKind); len(planted) == 0 {
		t.Error("close check did not catch a planted invalid kind")
	}
}
