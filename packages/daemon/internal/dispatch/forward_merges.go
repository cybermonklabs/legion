package dispatch

// ForwardMergeAnswer is the persisted graph verdict. The legacy Dispatch fields stay readable
// so that daemons can share the database across an upgrade or rollback.
type ForwardMergeAnswer struct {
	Read             bool     `json:"read"`
	Base             string   `json:"base"`
	From             string   `json:"from"`
	To               string   `json:"to"`
	ForwardMergeOnly bool     `json:"forward_merge_only"`
	BaseMergesOnly   *bool    `json:"base_merges_only,omitempty"`
	ConflictMerges   []string `json:"conflict_merges"`
	Reason           string   `json:"reason,omitempty"`
}

func (a ForwardMergeAnswer) Clean() bool {
	return a.Read && a.Reason == "" && a.Base != "" && a.ForwardMergeOnly && a.ConflictMerges != nil && len(a.ConflictMerges) == 0
}

// Carries distinguishes a decided negative from a legacy or unread observation. A legacy
// clean-merge result also proves that only merges of the default branch lead to the new head.
func (a ForwardMergeAnswer) Carries() (carries, decided bool) {
	switch {
	case !a.Read || a.Reason != "":
		return false, false
	case a.ForwardMergeOnly:
		return true, true
	case a.BaseMergesOnly != nil:
		return *a.BaseMergesOnly, true
	default:
		return false, false
	}
}
