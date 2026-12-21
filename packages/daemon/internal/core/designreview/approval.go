package designreview

import (
	"cmp"
	"slices"
)

// Review is one verdict of the document's trusted review history, in Dispatch order.
type Review struct {
	Version  int
	Approved bool
}

// ApprovedVersions selects the latest trusted verdict per version and returns approvals
// newest first. A draft does not replace a version's verdict.
func ApprovedVersions(history []Review, exact int) []Review {
	if exact > 0 {
		for _, review := range history {
			if review.Version == exact {
				if review.Approved {
					return []Review{review}
				}
				break
			}
		}
		return nil
	}
	seen := make(map[int]bool, len(history))
	var approved []Review
	for _, review := range history {
		if review.Version <= 0 || seen[review.Version] {
			continue
		}
		seen[review.Version] = true
		if review.Approved {
			approved = append(approved, review)
		}
	}
	slices.SortFunc(approved, func(a, b Review) int {
		return cmp.Compare(b.Version, a.Version)
	})
	return approved
}
