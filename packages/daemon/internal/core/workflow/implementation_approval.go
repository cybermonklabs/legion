package workflow

import (
	"cmp"
	"iter"
	"slices"
)

// DesignReview is one verdict of the document's trusted review history, in Dispatch order.
type DesignReview struct {
	Version        int
	Ask            string
	Approved       bool
	Reviewer       string
	CarriesVersion int
}

// ApprovedDesignVersions selects the latest trusted verdict per version and returns approvals
// newest first, giving a paired request priority. A draft does not replace a version's verdict.
func ApprovedDesignVersions(history []DesignReview, exact int, pairedAsk string) []DesignReview {
	if exact > 0 {
		for i, review := range history {
			if review.Version == exact {
				if review.Approved {
					return []DesignReview{withCarriedApprovalAsk(review, history[i+1:])}
				}
				break
			}
		}
		return nil
	}
	seen := make(map[int]bool, len(history))
	var approved []DesignReview
	for i, review := range history {
		if review.Version <= 0 || seen[review.Version] {
			continue
		}
		seen[review.Version] = true
		if review.Approved {
			approved = append(approved, withCarriedApprovalAsk(review, history[i+1:]))
		}
	}
	slices.SortFunc(approved, func(a, b DesignReview) int {
		if pairedAsk != "" && (a.Ask == pairedAsk) != (b.Ask == pairedAsk) {
			if a.Ask == pairedAsk {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.Version, a.Version)
	})
	return approved
}

func withCarriedApprovalAsk(review DesignReview, earlier []DesignReview) DesignReview {
	if review.Ask != "" || review.Reviewer == "" || review.CarriesVersion <= 0 || review.CarriesVersion >= review.Version {
		return review
	}
	// Dispatch names the person's original approved version even across several carries.
	for _, source := range earlier {
		if source.Version == review.CarriesVersion {
			if source.Approved && source.CarriesVersion == 0 && source.Reviewer == review.Reviewer {
				review.Ask = source.Ask
			}
			break
		}
	}
	return review
}

// VerificationTarget is one check's declared target. A target outside this scope still makes
// the Verification document scoped; it does not verify a requirement in this scope.
type VerificationTarget struct {
	Block   string
	Version int
	Matches bool
}

// VerificationCovers requires a scoped Verification document to cover every cited requirement.
// A paired approval of another spec version only applies through explicit pins to this one.
func VerificationCovers(blocks []string, version int, otherPair bool, targets iter.Seq[VerificationTarget]) bool {
	if len(blocks) == 0 {
		return !otherPair
	}
	missing := make(map[string]struct{}, len(blocks))
	for _, block := range blocks {
		missing[block] = struct{}{}
	}
	scoped := false
	for target := range targets {
		scoped = true
		if target.Matches && (target.Version == version || (target.Version == 0 && !otherPair)) {
			delete(missing, target.Block)
			if len(missing) == 0 {
				return true
			}
		}
	}
	return !scoped && !otherPair
}
