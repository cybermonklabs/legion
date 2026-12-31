package intake

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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

func DefectNotFound(issue, id string) *Refusal {
	return &Refusal{Status: http.StatusNotFound, Code: "DEFECT_NOT_FOUND", Message: fmt.Sprintf(
		"%s holds no defect %s; read its defects in legion state's closeWait or in close-wait.md. This withdrawal changed nothing.", issue, id)}
}
