package designreview

import "iter"

// VerificationTarget is one check's declared target. A target outside this scope still makes
// the Verification document scoped; it does not verify a requirement in this scope.
type VerificationTarget struct {
	Block   string
	Version int
	Matches bool
}

// VerificationCovers requires a scoped Verification document to cover every cited requirement.
func VerificationCovers(blocks []string, version int, targets iter.Seq[VerificationTarget]) bool {
	if len(blocks) == 0 {
		return true
	}
	missing := make(map[string]struct{}, len(blocks))
	for _, block := range blocks {
		missing[block] = struct{}{}
	}
	scoped := false
	for target := range targets {
		scoped = true
		if target.Matches && (target.Version == version || target.Version == 0) {
			delete(missing, target.Block)
			if len(missing) == 0 {
				return true
			}
		}
	}
	return !scoped
}
