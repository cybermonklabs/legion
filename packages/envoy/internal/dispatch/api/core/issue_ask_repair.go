package core

type IssueAskRepair struct {
	Withdrawn    int
	Restored     int
	LeftResolved int
}

func (r IssueAskRepair) Changed() bool {
	return r.Withdrawn > 0 || r.Restored > 0 || r.LeftResolved > 0
}

func (r IssueAskRepair) LogArgs() []any {
	return []any{"withdrawn", r.Withdrawn, "restored", r.Restored, "left_resolved", r.LeftResolved}
}

func (r *IssueAskRepair) Add(other IssueAskRepair) {
	r.Withdrawn += other.Withdrawn
	r.Restored += other.Restored
	r.LeftResolved += other.LeftResolved
}
