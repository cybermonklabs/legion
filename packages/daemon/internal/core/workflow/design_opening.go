package workflow

// DesignOpening returns the gate standing and whether this event opens it for the first time.
// Approval is a Dispatch fact. A published standing is not an input to task eligibility.
func DesignOpening(priorOpen, workStarted, approvalRequired, approvedForFirstOpening bool) (open, firstOpen bool) {
	firstOpen = !priorOpen && workStarted && (!approvalRequired || approvedForFirstOpening)
	return priorOpen || firstOpen, firstOpen
}
