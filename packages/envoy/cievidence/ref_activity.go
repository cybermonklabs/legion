package cievidence

import (
	"time"

	"github.com/sjawhar/envoy/commitid"
)

// RefActivity is GitHub's observation of a move of a repository ref.
type RefActivity struct {
	Ref       string    `json:"ref"`
	Before    string    `json:"before"`
	After     string    `json:"after"`
	Timestamp time.Time `json:"timestamp"`
}

// Confirms tests the newest activity against an independent read of the exact
// ref. A caller must not search back for an older move that left the same SHA:
// a force push can bring a branch back to that SHA with a different clock.
// The empty head means the ref read reported it absent, not that it failed.
func (a RefActivity) Confirms(branch, head string) bool {
	return a.Ref == "refs/heads/"+branch && !a.Timestamp.IsZero() && commitid.Valid(a.After) &&
		((head == "" && commitid.Zero(a.After)) || (head != "" && a.After == head))
}
