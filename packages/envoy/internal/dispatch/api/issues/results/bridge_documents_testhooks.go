//go:build testhooks

package results

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ApprovedCheckIndexSQLForTest = approvedCheckIndexSQL

func IndexedCheckApprovalCandidateForTest(v *indexedCheck) int { return v.approvalCandidate }
