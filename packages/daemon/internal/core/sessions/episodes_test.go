package sessions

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
// read and those that name an episode no open of the same case named before them, nor a wait the
// case's start state already held open: the composed step refuses such an end.
func unopenedEnds(run stepFunc) (int, []string) {
	ends := 0
	var bad []string
	for _, tb := range tables() {
		for _, c := range tb.cases {
			opened := map[episode]bool{}
			for _, w := range c.start.Waits {
				if w.Episode != 0 {
					opened[episode{KindWait, w.Agent + "/" + w.ID, w.Episode}] = true
				}
			}
			s := c.start
			for _, st := range c.steps {
				var effects []Effect
				s, effects = run(c.limits, s, st.event)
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

// withdrawals are the shared leaf's words for a moot, the only ones the composed step ends an entry
// by.
var withdrawals = []core.Withdrawal{core.TaskStopped, core.EntrySuperseded, core.TaskWithdrawn, core.NoLongerWanted,
	core.Backlog, core.ProjectPause, core.RunEnd, core.NothingToTell}

// foreignWithdrawals runs every table case through run and returns how many moot effects it read and
// those whose By is not one of withdrawals.
func foreignWithdrawals(run stepFunc) (int, []string) {
	moots := 0
	var bad []string
	for _, tb := range tables() {
		for _, c := range tb.cases {
			s := c.start
			for _, st := range c.steps {
				var effects []Effect
				s, effects = run(c.limits, s, st.event)
				for _, e := range effects {
					if e.Kind != EffectMoot {
						continue
					}
					moots++
					if !slices.Contains(withdrawals, e.Moot.By) {
						bad = append(bad, fmt.Sprintf("%s/%s: moot by %q", tb.name, c.name, e.Moot.By))
					}
				}
			}
		}
	}
	return moots, bad
}

func TestEveryMootNamesASharedWithdrawal(t *testing.T) {
	t.Parallel()
	moots, bad := foreignWithdrawals(Step)
	if moots == 0 {
		t.Fatal("the tables' events made Step emit no moot at all, so this check read nothing")
	}
	for _, b := range bad {
		t.Errorf("a moot names no shared withdrawal: %s", b)
	}
	foreign := func(l Limits, s State, e Event) (State, []Effect) {
		got, effects := Step(l, s, e)
		for i := range effects {
			if effects[i].Kind == EffectMoot {
				effects[i].Moot.By = "not wanted"
			}
		}
		return got, effects
	}
	if _, planted := foreignWithdrawals(foreign); len(planted) == 0 {
		t.Error("the check finds nothing in a Step whose moots carry a word outside the shared set")
	}
}
