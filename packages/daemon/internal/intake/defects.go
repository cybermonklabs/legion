package intake

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type DefectReport struct {
	Issue string
	Role  claim.Role
	By    claim.Token
	Text  string
	Head  string
	Check string
}

func (f DefectReport) namedIssue() (string, bool) { return f.Issue, true }

type DefectWithdrawal struct {
	Issue    string
	Defect   int64
	Named    string
	Reason   string
	By       claim.Token
	Work     *dispatch.WorkflowSnapshot
	Credited []dispatch.IssuePullRequest
}

func (f DefectWithdrawal) namedIssue() (string, bool) { return f.Issue, true }

type DefectState string

const (
	DefectRecorded  DefectState = "recorded"
	DefectSame      DefectState = "same"
	DefectJoined    DefectState = "joined"
	DefectWithdrawn DefectState = "withdrawn"
)

type DefectAnswer struct {
	Defect     int64
	State      DefectState
	NextChange uint64
}

// DefectNotFound refuses a withdrawal of a defect the issue does not hold, and names the ID and kind
// of each defect it holds open, with the task and commit of a live unmerged_head reason, so an
// architect can withdraw a reason Legion recorded, which no report_defect answer named.
func DefectNotFound(issue, id string, open []record.Defect) *Refusal {
	var held []string
	for _, defect := range open {
		switch {
		case defect.Kind == record.DefectKindUnmergedHead && defect.HeadProvedAt != nil:
		case defect.Kind == record.DefectKindUnmergedHead:
			held = append(held, fmt.Sprintf("%d (unmerged_head, task %s, commit %s)", defect.ID, defect.UnmergedTask, defect.Head))
		default:
			held = append(held, fmt.Sprintf("%d (%s)", defect.ID, defect.Kind))
		}
	}
	named := fmt.Sprintf("%s holds no open defect.", issue)
	if len(held) > 0 {
		named = fmt.Sprintf("The open defects of %s are %s.", issue, strings.Join(held, ", "))
	}
	return &Refusal{Status: http.StatusNotFound, Code: "DEFECT_NOT_FOUND", Message: fmt.Sprintf(
		"%s holds no defect %s. %s This withdrawal changed nothing.", issue, id, named)}
}
