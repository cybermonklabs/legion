package daemon

import (
	"fmt"
	"strings"
	"testing"
)

func TestT8526TheCloseGuardAfterAMissedReopening(t *testing.T) {
	t.Parallel()
	for _, start := range []string{"free", "own"} {
		for _, c := range []struct{ codes, mode string }{
			{"C.C.V.T.Is.Ts", "DDDxxL"}, {"C.C.V.T.Is.Ts", "DDDxxr"}, {"C.C.V.T.Is.Ts", "DDDDDD"},
			{"C.C.V.T.Is", "DDDxL"}, {"C.C.V.T", "DDDL"}, {"C.C.V.T", "DDDD"}, {"C.C.V.Ts", "DDDL"}, {"C.C.V.T.I.T", "DDDxxL"},
		} {
			t.Run(start+" "+c.codes+" "+c.mode, func(t *testing.T) {
				t.Parallel()
				at := genBegins(start)
				codes := strings.Split(c.codes, ".")
				steps, ok := genRuns(at, codes)
				if !ok {
					t.Fatal("the history cannot happen")
				}
				g := newGenRig(t, at)
				say := func(point string) {
					snapshot, err := g.served.WorkflowSnapshot(t.Context(), xpRoot)
					if err != nil {
						t.Fatal(err)
					}
					held, err := g.w.reopenedRootCloseWaits(t.Context(), snapshot)
					people := "none"
					if snapshot.People != nil {
						people = fmt.Sprintf("%v", snapshot.People.Status.Value)
						if move := snapshot.People.Status.Changed; move != nil {
							people += fmt.Sprintf(" at %v by %v, a person %t", move.Sequence, move.Actor.ID, move.Actor.Person())
						}
					}
					record := "none"
					if r := readIssue(t, g.pool, xpRoot); r != nil {
						record = fmt.Sprintf("%v/%v generation %d readmitted %d read to %d closed on checks %t", r.Phase, r.Status, r.Generation, r.ReadmittedSeq, r.LastDispatchSeq, r.ClosedOnChecksAt != nil)
					}
					t.Logf("T8526GUARD|%s|%s|%s|%s|held %t|error %v|board %s at %d open %t label %t parent %t|status by %s|record %s", start, c.codes, c.mode, point, held, err,
						snapshot.Status, snapshot.Revision, snapshot.Open, snapshot.Labeled, snapshot.Parent != nil, people, record)
				}
				for i, step := range steps {
					if last := i == len(steps)-1; last && c.mode[i] == 'L' {
						g.store(step)
						say("stored, not read")
						g.list(false)
						say("listed")
						g.admit()
						say("admitted")
						continue
					}
					g.play(c.mode[i], step)
					if c.mode[i] != 'x' {
						say("after " + codes[i])
					}
				}
				end := genFinish(g)
				say("end")
				t.Logf("T8526GUARD|%s|%s|%s|ends|%+v", start, c.codes, c.mode, end)
			})
		}
	}
}
