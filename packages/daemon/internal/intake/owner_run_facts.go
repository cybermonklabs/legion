package intake

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// OwnerRunCompleted is a sub-owner's report on its current owner run.
// The workflow checks the run, caller and joined head in its transaction.
type OwnerRunCompleted struct {
	OwnerRunID  string
	JoinAttempt int64
	Caller      claim.Token
	Issue       string
	Generation  uint64
	Verdict     string
	Summary     string
	Commit      string
}

func (f OwnerRunCompleted) namedIssue() (string, bool) { return f.Issue, true }

// OwnerJoined reports the result of joining an owner run's part heads.
type OwnerJoined struct {
	Join record.OwnerJoin
}

func (f OwnerJoined) namedIssue() (string, bool) { return f.Join.Issue, true }

// OwnerMergePrepared reports one prepared merge in an owner join.
type OwnerMergePrepared struct {
	Prepare  record.OwnerMergePrepare
	Head     string
	NoChange bool
	Conflict bool
}

func (f OwnerMergePrepared) namedIssue() (string, bool) { return f.Prepare.Join.Issue, true }

// OwnerPullRequestReady reports the pull request of a prepared owner merge.
type OwnerPullRequestReady struct {
	Prepare  record.OwnerMergePrepare
	Head     string
	Number   int
	NoChange bool
}

func (f OwnerPullRequestReady) namedIssue() (string, bool) { return f.Prepare.Join.Issue, true }
