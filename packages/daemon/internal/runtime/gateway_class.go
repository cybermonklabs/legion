package runtime

import "fmt"

// GatewayClass is what the daemon's record says of one issue's gateway class, read for the
// Sandbox runtime's launch, mark write and boot scan (D3 of dispatch://INFRA-7650).
//
// Recorded is false when this project holds no record of the issue (an operator's spawn, or a key
// another project records): High is then false and Seq is 0, below every recorded issue's counter,
// which starts at 1.
//
// High is whether the issue resolves to P0, matching record.Issue.StartsNow: ResolvedPriority
// where ResolvedKnown is true (with "" — a present null — resolving to no priority, so not high),
// and OwnPriority otherwise.
//
// OwnPriority, ResolvedKnown, ResolvedPriority and PriorityFrom carry the cause R5's log line
// names (Cause): the issue's own priority ("P0" to "P3", or "" for none), whether Dispatch sent
// resolved_priority, the resolved priority ("P0" to "P3", or "" for a present null or none) and
// the issue key it is inherited from ("" where the priority is the issue's own or none).
type GatewayClass struct {
	Recorded         bool
	High             bool
	Seq              int64
	OwnPriority      string
	ResolvedKnown    bool
	ResolvedPriority string
	PriorityFrom     string
}

// Cause formats why the record gives this gateway class, for R5's log lines:
//   - "no record" when Recorded is false;
//   - "<priority> from <issue>" when ResolvedKnown is true, ResolvedPriority is set and
//     PriorityFrom is set (for example, "P0 from LEGION-12");
//   - "own <priority>" when ResolvedKnown is true, ResolvedPriority is set and PriorityFrom is
//     empty, or when ResolvedKnown is false and OwnPriority is set (for example, "own P0");
//   - "no priority" when Recorded is true and the effective priority is empty (either a present
//     resolved null, or resolved unknown with no own priority).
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
