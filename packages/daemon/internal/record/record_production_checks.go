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

func (c *ProductionCheck) CanRecheckHold(look int, now time.Time) bool {
	return c != nil && c.Open() && !c.Last && !c.LookOpen && c.Looks == look &&
		c.WakeAt == nil && now.Before(c.BoundAt)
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

func LookHolds(issue *Issue, check *ProductionCheck, role claim.Role, look supervise.CheckLook, lookID string) bool {
	return lookFails(issue, check, role, look, lookID) == lookHoldsNoFailure
}

func (c *ProductionCheck) IsReportRole(role claim.Role) bool {
	return c != nil && c.Role == role
}

func LookNeedsNewTask(issue *Issue, check *ProductionCheck, role claim.Role, look supervise.CheckLook, lookID string) bool {
	failure := lookFails(issue, check, role, look, lookID)
	return failure == lookWrongRole || failure == lookNoID || failure == lookOtherID
}

type lookFailure uint8

const (
	lookHoldsNoFailure lookFailure = iota
	lookNoIssue
	lookNoCheck
	lookIssueRunsAgain
	lookCheckClosed
	lookCheckReplaced
	lookNoLook
	lookNotCurrent
	lookEnded
	lookWrongRole
	lookNoID
	lookOtherID
)

func lookFails(issue *Issue, check *ProductionCheck, role claim.Role, look supervise.CheckLook, lookID string) lookFailure {
	switch {
	case issue == nil:
		return lookNoIssue
	case check == nil:
		return lookNoCheck
	case !check.CanRunIn(*issue):
		return lookIssueRunsAgain
	case !check.Open():
		return lookCheckClosed
	case !check.NamedBy(look.OpenedAt):
		return lookCheckReplaced
	case look.Look <= 0:
		return lookNoLook
	case check.Looks != look.Look:
		return lookNotCurrent
	case !check.LookOpen:
		return lookEnded
	case !check.IsReportRole(role):
		return lookWrongRole
	case lookID == "":
		return lookNoID
	case lookID != check.CurrentLookID():
		return lookOtherID
	default:
		return lookHoldsNoFailure
	}
}

func WhyLookDoesNotHold(issue *Issue, check *ProductionCheck, role claim.Role, look supervise.CheckLook, lookID string) string {
	switch lookFails(issue, check, role, look, lookID) {
	case lookNoIssue:
		return "the issue is not recorded"
	case lookNoCheck:
		return "the issue has no production check"
	case lookIssueRunsAgain:
		return fmt.Sprintf("the issue runs again (%s, %s)", issue.Phase, issue.Status)
	case lookCheckClosed:
		return fmt.Sprintf("the check closed as %s", check.Outcome)
	case lookCheckReplaced:
		return fmt.Sprintf("the check it names was replaced by the one opened %s", check.OpenedAt.UTC().Format(time.RFC3339))
	case lookNoLook:
		return "the task names no look"
	case lookNotCurrent:
		return fmt.Sprintf("the check is at look %d", check.Looks)
	case lookEnded:
		return "the look has ended"
	case lookWrongRole:
		return "the claim's role cannot report this check"
	case lookNoID:
		return "the row gives no look id: an older daemon queued it"
	case lookOtherID:
		return "the row's look id is not the id the check holds for the look"
	default:
		return ""
	}
}

func ReadLookHolds(ctx context.Context, store Store, tx pgx.Tx, key string, role claim.Role, look supervise.CheckLook, lookID string) (bool, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil {
		return false, err
	}
	check, err := store.ProductionCheckAt(ctx, tx, key, look.OpenedAt)
	if err != nil {
		return false, err
	}
	return LookHolds(issue, check, role, look, lookID), nil
}
