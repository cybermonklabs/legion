package record

import (
	"fmt"
	"slices"
)

// CorePoint is one point of an obligation a composed core keeps (the composed step's ask_point:
// the work, alert or outage point of an obligation it opened), carried whole on the outbox,
// so no table of the core holds it. The workflow core's composed runner queues it in the apply that
// asks it, due at the point's runner time (the row's next_at), on the issue it is a point of. Its
// lane (LaneCorePoint) runs it then and hands it to the core's runner, which applies the point's
// event under the key point:<project>:<id> (internal/corerun's Runner.DeliverPoint): the row's
// lease stops two daemons running it at once, and that key stops a second run, after a lease that
// lapsed mid-apply, from applying it twice. A row whose obligation has ended runs to nothing.
//
// Core is the core that asked it ("workflow"), Project the Dispatch project whose obligation table
// holds the obligation, ID the id of the ask_point effect, the point's identity in that project,
// Due the point's runner time in Unix milliseconds, which the event carries as its source time,
// Obligation the obligation it is a point of, and Point which point it is: "work", "alert" or
// "outage".
type CorePoint struct {
	Core       string        `json:"core"`
	Project    string        `json:"project"`
	ID         int64         `json:"id"`
	Due        int64         `json:"due"`
	Obligation ObligationRef `json:"obligation"`
	Point      string        `json:"point"`
}

func (CorePoint) OutboxKind() OutboxKind { return OutboxKindCorePoint }

// corePoints is every point a core_point row carries, which CorePoint.validate and the predicate
// of readable rows (enumeratedFields) both read.
var corePoints = []string{"work", "alert", "outage"}

// validate is the row's own check, which validateOutboxPayload runs: the core, the project, a
// positive identity, a due time, the whole obligation, and one of the three points.
func (p CorePoint) validate() error {
	if p.Core == "" || p.Project == "" || p.ID <= 0 || p.Due < 0 {
		return fmt.Errorf("a core point requires its core, its project, a positive id and a due time at or after 0")
	}
	if err := p.Obligation.validate(); err != nil {
		return err
	}
	if !slices.Contains(corePoints, p.Point) {
		return fmt.Errorf("a core point's point is %q, want work, alert or outage", p.Point)
	}
	return nil
}
