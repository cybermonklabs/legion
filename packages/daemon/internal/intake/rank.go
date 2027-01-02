package intake

import "github.com/sjawhar/envoy/dispatchwire/issues"

// RankOrder is the order of a project that an event of Dispatch gives.
type RankOrder struct {
	Project  string
	Seq      int64
	Revision int64
	Keys     []string
}

func (RankOrder) namedIssue() (string, bool) { return "", false }

// OrderRead is what a read of the order of the daemon's project gave: Dispatch's answer, or in Failed why there is none.
type OrderRead struct {
	Work   issues.ProjectWork
	Failed string
}

func (OrderRead) namedIssue() (string, bool) { return "", false }

// ProjectUpdated is a change of a project that gives no order. AsksReread is set where Dispatch names the order as changed
// all the same: it can then have hidden an issue from the project, or shown it one, and it does not say which.
type ProjectUpdated struct {
	Project    string
	Seq        int64
	AsksReread bool
}

func (ProjectUpdated) namedIssue() (string, bool) { return "", false }
