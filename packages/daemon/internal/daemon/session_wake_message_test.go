package daemon

import (
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type idleRigRoleAnswer struct {
	Kept        bool   `json:"kept"`
	KeptReason  string `json:"kept_reason"`
	KeptUntil   int64  `json:"kept_until"`
	Reason      string `json:"reason"`
	Holder      string `json:"holder"`
	HolderState string `json:"holder_state"`
}

func (r *idleWakeRig) session(issue idleRigIssue) string {
	r.t.Helper()
	seen := r.agents.role(issue.key, string(issue.role))
	if seen.Session == "" {
		r.t.Fatalf("%s's role process has registered no session", issue.key)
	}
	return seen.Session
}

func (r *idleWakeRig) startArchitect(issue idleRigIssue) idleRigIssue {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, issue.key,
		record.SuperviseRequest{Op: "start", Tree: issue.key, Role: claim.RoleArchitect, Generation: 1}, time.Now()))
	architect := issue
	architect.role = claim.RoleArchitect
	r.awaitResumed(architect, 1)
	return architect
}

func (r *idleWakeRig) awaitNoLiveRoleHolder(role string) {
	r.t.Helper()
	lookup := notify.New(r.listener.url, "")
	var last string
	idleRigEventually(r.t, "the listener reading no live holder of role "+role, func() bool {
		holder, err := lookup.RoleHolder(r.t.Context(), role)
		last = fmt.Sprintf("holder %q, state %q, error %v", holder.Session, holder.State, err)
		return err == nil && (holder.Session == "" || holder.State != notify.StateLive)
	})
	r.t.Logf("the listener reads no live holder of role %s (%s)", role, last)
}
