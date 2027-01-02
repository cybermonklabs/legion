package intake

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

type RankOrder struct {
	Project  string
	Seq      int64
	Revision int64
	Keys     []string
	Unread   string
}

func (RankOrder) namedIssue() (string, bool) { return "", false }

// ProjectUpdated is a change of a project that gives no order. AsksReread is set where Dispatch names the order as changed
// all the same: it can then have hidden an issue from the project, or shown it one, and it does not say which.
type ProjectUpdated struct {
	Project      string
	Seq          int64
	RankRevision *int64
	AsksReread   bool
}

func (ProjectUpdated) namedIssue() (string, bool) { return "", false }

type ForeignIssue struct {
	Key          string
	Seq          int64
	RankRevision *int64
	Status       string
	Blockers     []string
}

func (ForeignIssue) namedIssue() (string, bool) { return "", false }

type RankAsk struct {
	ID                   uint64
	Project              string
	Returned, Starting   []string
	Holding              []string
	Waiting              []string
	RecheckTaskAdmission bool
}

// RankDecisionRead answers Ask with the project's committed order, with a decision over the line of Ask, or
// with the reason there is neither.
type RankDecisionRead struct {
	Ask    RankAsk
	Order  *RankOrder
	Answer *record.RankDecision
	Unread string
}

func (RankDecisionRead) namedIssue() (string, bool) { return "", false }

type RankExpired struct{ At time.Time }

func (RankExpired) namedIssue() (string, bool) { return "", false }
