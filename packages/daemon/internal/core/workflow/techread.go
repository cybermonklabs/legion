package workflow

import "cmp"

func reviewedHead(row Row, entry Run, r Report) Row {
	if entry.Role != r.Role || !entry.ReviewType || !entry.Given || r.Entry != entry.Entry {
		return row
	}
	if !isHead(r.Commit) {
		return row
	}
	row.Reviews = putReviewRead(row.Reviews, ReviewRead{Claim: entry.Claim, Head: r.Commit, Entry: entry.Entry})
	row.ReviewedHead = r.Commit
	return row
}

// isHead says whether commit is a whole commit id as GitHub names a head, in a SHA-1 or a SHA-256
// repository. It is envoy's commitid.Valid, which this package does not import;
// TestIsHeadIsTheCommitIDRule holds the two to one answer.
func isHead(commit string) bool {
	if len(commit) != 40 && len(commit) != 64 {
		return false
	}
	for _, c := range []byte(commit) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func putReviewRead(reviews []ReviewRead, read ReviewRead) []ReviewRead {
	return put(reviews, read, func(x, y ReviewRead) int { return cmp.Compare(x.Claim, y.Claim) })
}
