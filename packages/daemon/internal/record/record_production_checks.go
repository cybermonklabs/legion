package record

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/jackc/pgx/v5"
)

type ProductionCheck struct {
	Issue            string
	Project          string
	Tree             string
	Repo             string
	Number           int
	MergeSHA         string
	OpenedAt         time.Time
	BoundAt          time.Time
	Role             claim.Role
	Looks            int
	LookOpen         bool
	LookWakeAt       *time.Time
	LastWakeKind     string
	LastWakeDetail   string
	LastWakeAt       *time.Time
	WakeAt           *time.Time
	Last             bool
	ClosedAt         *time.Time
	Outcome          CheckOutcome
	FailedLooks      int
	RetryNotBefore   *time.Time
	RelookSeq        int64
	ResultFloor      int64
	Generation       uint64
	Task             string
	LookID           string
	LookIDLook       int
	LookIDOpenedAt   time.Time
	OpenedGeneration uint64
	OwedCloses       []OwedClose
}

type OwedClose struct {
	ClosedAt   time.Time    `json:"closedAt"`
	Outcome    CheckOutcome `json:"outcome"`
	Generation uint64       `json:"generation"`
	MergeSHA   string       `json:"merge,omitempty"`
	Entered    time.Time    `json:"entered"`
}

func (c ProductionCheck) Open() bool { return c.ClosedAt == nil }

func (c ProductionCheck) OfMerge(merge Merge) bool {
	if c.MergeSHA != "" && merge.SHA != "" {
		return sameCommit(c.MergeSHA, merge.SHA)
	}
	return c.MergeSHA == merge.SHA && c.Number == merge.Number
}

func (c ProductionCheck) CountsFor(generation uint64, merge Merge) bool {
	return c.Generation != 0 && c.Generation == generation && c.OfMerge(merge)
}

func (c ProductionCheck) Reassesses(issue Issue) bool {
	return len(c.ReassessmentReasons(issue)) > 0
}

func (c ProductionCheck) CanRunIn(issue Issue) bool {
	if generation := CheckGeneration(c); generation != 0 && generation != issue.Generation || c.ReplacedAssessment(issue) {
		return false
	}
	return !RunsAgain(issue) || c.Reassesses(issue) ||
		c.Task != "" && c.Generation != 0 && c.Generation == issue.Generation && c.RelookSeq == 0
}

func (c ProductionCheck) ReassessmentReasons(issue Issue) []WaitReason {
	if !OnNextChange(issue) || c.Issue != issue.Key || !issue.nextChangeFollows(issue.Merge.Repo, issue.Merge.Number) ||
		c.Number != issue.Merge.Number || !strings.EqualFold(c.Repo, issue.Merge.Repo) ||
		!c.CountsFor(issue.Generation, issue.Merge) || !sameCommit(c.MergeSHA, issue.Merge.SHA) {
		return nil
	}
	change, err := DecodeWaitChange(issue.CloseWait, issue.NextChange)
	if err != nil || change == nil {
		return nil
	}
	reasons := change.Reasons[:0]
	for _, reason := range change.Reasons {
		if reason.ID > 0 && reason.Kind == DefectKindProduction && sameCommit(reason.Head, c.MergeSHA) {
			reasons = append(reasons, reason)
		}
	}
	return reasons
}

func (c ProductionCheck) ReplacedAssessment(issue Issue) bool {
	return c.Issue == issue.Key && replacedAssessment(c, issue.Generation, issue.Merge, issue.NextChangeFollows, issue.NextChangeFollowsRepo)
}

func replacedAssessment(c ProductionCheck, generation uint64, merge Merge, follows int, followsRepo string) bool {
	followed := func(repo string, number int) bool {
		return follows != 0 && number == follows && strings.EqualFold(repo, followsRepo)
	}
	return c.Generation != 0 && c.Generation == generation && c.RelookSeq > 0 && followed(c.Repo, c.Number) &&
		merge.Number != 0 && !followed(merge.Repo, merge.Number)
}

func (issue Issue) nextChangeFollows(repo string, number int) bool {
	return issue.NextChangeFollows != 0 && number == issue.NextChangeFollows && strings.EqualFold(repo, issue.NextChangeFollowsRepo)
}

func (c ProductionCheck) ID() string { return strconv.FormatInt(c.OpenedAt.UnixMicro(), 10) }

func (c ProductionCheck) NamedBy(openedAt time.Time) bool {
	if openedAt.IsZero() {
		return c.Generation == 0
	}
	return openedAt.Equal(c.OpenedAt)
}

func (c ProductionCheck) CurrentLookID() string {
	if c.LookID == "" || c.LookIDLook != c.Looks || !c.LookIDOpenedAt.Equal(c.OpenedAt) {
		return ""
	}
	return c.LookID
}

type CheckOutcome string

const (
	CheckRecorded CheckOutcome = "recorded"
	CheckDefect   CheckOutcome = "defect"
	CheckNotRun   CheckOutcome = "not_run"
)

// LookHolds reports whether a look of a production check holds. None does: the daemon starts and
// runs no production look. Only a release before SAMI-1 opened a check, queued a look's start or
// gave a claim a look's task, and each such check closes as not run at the boot, whatever bound it
// stored.
func LookHolds(*Issue, *ProductionCheck, claim.Role, supervise.CheckLook, string) bool {
	return false
}

func (c *ProductionCheck) IsReportRole(role claim.Role) bool {
	return c != nil && c.Role == role
}

// WhyLookDoesNotHold says why a look does not hold (LookHolds).
func WhyLookDoesNotHold(issue *Issue, check *ProductionCheck, _ claim.Role, _ supervise.CheckLook, _ string) string {
	switch {
	case issue == nil:
		return "the issue is not recorded"
	case check == nil:
		return "the issue has no production check"
	case !check.Open():
		return fmt.Sprintf("the check closed as %s", check.Outcome)
	default:
		return "the daemon runs no production look; a release before SAMI-1 opened the check"
	}
}

// ReadLookHolds answers LookHolds for a stored look: no look holds.
func ReadLookHolds(context.Context, Store, pgx.Tx, string, claim.Role, supervise.CheckLook, string) (bool, error) {
	return false, nil
}
