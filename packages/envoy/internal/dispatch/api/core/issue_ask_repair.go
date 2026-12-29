package core

type IssueAskRepair struct {
	Withdrawn int
	Restored  int
	// kept for one release: roll-window-attributes
	Swept        int
	LeftResolved int
}

func (r IssueAskRepair) Changed() bool {
	// kept for one release: roll-window-attributes
	if r.Swept > 0 {
		return true
	}
	return r.Withdrawn > 0 || r.Restored > 0 || r.LeftResolved > 0
}

func (r IssueAskRepair) LogArgs() []any {
	args := []any{"withdrawn", r.Withdrawn, "restored", r.Restored}
	// kept for one release: roll-window-attributes
	args = append(args, "swept", r.Swept)
	return append(args, "left_resolved", r.LeftResolved)
}

func (r *IssueAskRepair) Add(other IssueAskRepair) {
	r.Withdrawn += other.Withdrawn
	r.Restored += other.Restored
	// kept for one release: roll-window-attributes
	r.Swept += other.Swept
	r.LeftResolved += other.LeftResolved
}
