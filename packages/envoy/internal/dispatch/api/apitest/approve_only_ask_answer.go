//go:build testhooks

package apitest

// ApproveOnlyAsks are the asks of one issue that an approve-only token's tests answer: a question,
// and an approval request of Document, the issue's primary document.
type ApproveOnlyAsks struct {
	Question, Approval, Document string
}
