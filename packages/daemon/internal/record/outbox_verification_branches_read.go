package record

// VerificationBranchesRead reads the issue's newest person-approved Verification version after a plan takes effect.
type VerificationBranchesRead struct{}

func (VerificationBranchesRead) OutboxKind() OutboxKind { return OutboxKindVerificationBranchesRead }
