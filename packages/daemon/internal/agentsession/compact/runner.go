package compact

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

type Runner struct{ Methods map[Name]Method }

// Run selects one result without writing to the log. A lease that ends during a method
// stops the order; the driver decides whether it can still commit an outcome.
func (r Runner) Run(ctx context.Context, in Input, order []Name) (name Name, res Result, tried []event.Attempt, ok bool) {
	tried = make([]event.Attempt, 0, len(order))
	best := -1
	// Compute floor(4*threshold/5) without overflowing a token count.
	headroom := in.Threshold - in.Threshold/5
	if in.Threshold%5 > 0 {
		headroom--
	}
	for _, method := range order {
		if ctx.Err() != nil {
			break
		}
		a := event.Attempt{Method: event.Method(method)}
		m := r.Methods[method]
		if m == nil {
			a.Outcome, a.Detail = "unavailable", "this driver has no implementation for the method"
		} else if available, why := m.Available(in); !available {
			a.Outcome, a.Detail = "unavailable", why
		} else {
			candidate, err := m.Run(ctx, in)
			a.Usage = candidate.Usage
			if err != nil {
				a.Outcome, a.Detail = "failed", err.Error()
			} else {
				a.TokensAfter = candidate.TokensAfter
				if in.Threshold <= 0 || a.TokensAfter <= headroom {
					a.Outcome = "chosen"
					return method, candidate, append(tried, a), true
				}
				a.Outcome = "too_little"
				if method == Name(event.MethodShake) {
					in.Readable = candidate.WindowItems
				}
				if best < 0 || candidate.TokensAfter < res.TokensAfter {
					best, name, res = len(tried), method, candidate
				}
			}
		}
		tried = append(tried, a)
	}
	if best < 0 || ctx.Err() != nil {
		return "", Result{}, tried, false
	}
	tried[best].Outcome, tried[best].Detail = "chosen", "above headroom"
	return name, res, tried, true
}
