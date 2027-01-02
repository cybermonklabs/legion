package record

type SlotGiven struct {
	Issue string `json:"issue"`
	Kind  string `json:"kind"`
}

const GivenApprovalRestore = "approval_restore"

type SlotTaken struct {
	Issue  string          `json:"issue"`
	Reason SlotTakenReason `json:"reason"`
}

type SlotPassed struct {
	Issue  string           `json:"issue"`
	Kind   string           `json:"kind"`
	Place  int              `json:"place"`
	Reason SlotPassedReason `json:"reason"`
}

type SlotTakenReason string

const (
	TakenPastReview     SlotTakenReason = "past_review"
	TakenLinkWait       SlotTakenReason = "link_wait"
	TakenChildrenWait   SlotTakenReason = "children_wait"
	TakenDeclaredWait   SlotTakenReason = "declared_wait"
	TakenOutOfWork      SlotTakenReason = "out_of_work"
	TakenTreeLingers    SlotTakenReason = "tree_lingers"
	TakenRootReadmitted SlotTakenReason = "root_readmitted"
)

type SlotPassedReason string

const (
	PassedCap              SlotPassedReason = "cap"
	PassedWaits            SlotPassedReason = "waits"
	PassedDeclaredWait     SlotPassedReason = "declared_wait"
	PassedHeldKey          SlotPassedReason = "held_key"
	PassedProviderCapacity SlotPassedReason = "provider_capacity"
	PassedTreeCleanup      SlotPassedReason = "tree_cleanup"
	PassedOperatorTree     SlotPassedReason = "operator_tree"
	PassedNotResumable     SlotPassedReason = "not_resumable"
	PassedSignal           SlotPassedReason = "signal"
	PassedTick             SlotPassedReason = "tick"
	PassedP0Bound          SlotPassedReason = "p0_bound"
)
