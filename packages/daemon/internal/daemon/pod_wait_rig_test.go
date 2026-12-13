package daemon

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const podWaitRigRole = claim.Role("checker")

func (r *idleWakeRig) roleToken(issue idleRigIssue, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue.key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *idleWakeRig) startChecker(issue idleRigIssue) {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, issue.key, record.SuperviseRequest{
		Op: "start", Tree: issue.key, Role: podWaitRigRole, Generation: 1, Task: "Check " + issue.key + ".",
	}, time.Now().UTC()))
}

func (r *idleWakeRig) startWaitsForPod(issue idleRigIssue) []string {
	r.t.Helper()
	var roles []string
	for _, start := range r.api.state().Issues[issue.key].StartWaitsForPod {
		roles = append(roles, string(start.Role))
	}
	return roles
}

func (r *idleWakeRig) claimOf(issue idleRigIssue, role claim.Role) bool {
	r.t.Helper()
	token := r.roleToken(issue, role)
	return slices.ContainsFunc(r.api.claims(), func(c api.OperatorClaim) bool { return string(c.Token) == string(token) })
}
