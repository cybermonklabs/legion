package intake

import (
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type RankOrder struct {
	Project  string
	Seq      int64
	Revision int64
	Keys     []string
}

func (RankOrder) namedIssue() (string, bool) { return "", false }

type ProjectUpdated struct {
	Project      string
	Seq          int64
	RankRevision *int64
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

type RankDecisionRead struct {
	Ask    RankAsk
	Answer *record.RankDecision
	Unread string
}

func (RankDecisionRead) namedIssue() (string, bool) { return "", false }

type RankExpired struct{ At time.Time }

func (RankExpired) namedIssue() (string, bool) { return "", false }
