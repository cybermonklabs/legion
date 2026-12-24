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
