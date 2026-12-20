package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A point of an obligation the project's table holds no more is not delivered: the owed task's
// work point, handed to the runner after the task was delivered (a lane already running the
// point's row, which the delivery's delete leaves to that run), answers false, applies no event,
// spends no key and tells nobody (composedCore.PointEvent). The same point handed while the
// obligation is open applies once and tells the owner. The outbox's core_point kind has no
// validator (internal/daemon's descriptors), so this answer is the one guard against a stale point.
func TestAPointOfAnEndedObligationIsNotDelivered(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		ended     bool
		delivered bool
		owner     int
	}{
		{name: "of an open obligation", delivered: true, owner: 1},
		{name: "of an ended obligation", ended: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, report := planned(t)
			id, _ := opened(r, report)
			work := r.holding(id).point(t, composed.PointWork)
			point, err := workflowcore.PointOf(issueKey, record.CorePoint{Core: workflowcore.Name, Project: rigProject, ID: int64(work.ID),
				Due: int64(work.Due), Obligation: refOf(id), Point: string(composed.PointWork)})
			if err != nil {
				t.Fatal(err)
			}
			if c.ended {
				r.apply("delivered", workflow.NewDelivered(0, core.EffectID(id.Episode)))
				if h := r.holding(id); h.open {
					t.Fatalf("after its task was delivered the obligation %+v is still open", id)
				}
			}
			r.clock.Set(wall(work.Due + limits.Runner))
			delivered, err := r.runner().DeliverPoint(t.Context(), point)
			if err != nil || delivered != c.delivered {
				t.Fatalf("DeliverPoint of the work point = %v, %v; want %v, nil", delivered, err, c.delivered)
			}
			spent := r.count(`select count(*) from core_events where core = $1 and subject = $2 and key = $3`, workflowcore.Name, issueKey, work.key())
			if want := map[bool]int{true: 1, false: 0}[c.delivered]; spent != want {
				t.Fatalf("the work point's key %s is spent %d times; want %d", work.key(), spent, want)
			}
			if queued := r.acts(id); queued != (acts{owner: c.owner}) {
				t.Fatalf("the acts queued are %+v; want the owner told %d times", queued, c.owner)
			}
		})
	}
}
