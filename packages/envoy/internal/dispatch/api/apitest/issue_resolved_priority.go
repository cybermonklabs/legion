//go:build testhooks

package apitest

type ResolvedWant struct {
	Key           string
	Own, Resolved *int
	From          string
}

const (
	ArchitectOfA    = "ses-architect-of-a"
	ArchitectOfM0   = "ses-architect-of-m0"
	ImplementerOfM0 = "ses-implementer-of-m0"
	ArchitectOfB    = "ses-architect-of-b"
	ClaimantOfM0    = "ses-claimant-of-m0"
)
