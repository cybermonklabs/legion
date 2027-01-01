package runtime

import "fmt"

type GatewayClass struct {
	Recorded         bool
	High             bool
	Seq              int64
	OwnPriority      string
	ResolvedKnown    bool
	ResolvedPriority string
	PriorityFrom     string
}

// HighFor is the gateway class rule that the Sandbox mark and the caller record share: high for the
// project's controller, else high when the store's record of the issue is high (Issue.StartsNow's
// rule, which the store's read applies to the issue's own or resolved priority).
func (g GatewayClass) HighFor(controller bool) bool { return controller || g.Recorded && g.High }

func (g GatewayClass) Cause() string {
	if !g.Recorded {
		return "no record"
	}
	if g.ResolvedKnown {
		if g.ResolvedPriority == "" {
			return "no priority"
		}
		if g.PriorityFrom != "" {
			return fmt.Sprintf("%s from %s", g.ResolvedPriority, g.PriorityFrom)
		}
		return "own " + g.ResolvedPriority
	}
	if g.OwnPriority == "" {
		return "no priority"
	}
	return "own " + g.OwnPriority
}
