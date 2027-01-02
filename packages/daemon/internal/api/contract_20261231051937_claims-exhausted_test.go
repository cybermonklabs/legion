package api

// exhaustedServedAt is what a caller at contract is served for an exhausted claim, written out
// here rather than read from claimStateAt, so the test does not grade the code with itself.
func exhaustedServedAt(contract int) (word, stored string) {
	switch {
	case contract >= entryNumber(claimsExhaustedContract):
		return "exhausted", "exhausted"
	case contract >= entryNumber(claimWordsContract):
		return "failed to start", "failed"
	}
	return "failed", "failed"
}
