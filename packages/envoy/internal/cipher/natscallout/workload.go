package natscallout

import (
	"context"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/natslayout"
)

// WorkloadSessionUser opens the CONNECT user of a workload session (internal/workloadsession):
// workload-session:<session>. Its auth_token is the workload's token for the auth service's
// audience, and its sig the connection proof a broker-token session sends
// (ciphertoken.VerifyConnectionProof), signed with the key the session's assignment names.
const WorkloadSessionUser = "workload-session:"

// The refusals of a workload session's connection.
const (
	labelWorkloadTokenInvalid     = "workload_token_invalid"
	labelWorkloadAccountNotListed = "workload_account_not_listed"
	labelWorkloadSessionNotNamed  = "workload_session_not_named"
	labelWorkloadIssuerUnread     = "workload_issuer_unread"
	labelAssignmentMissing        = "assignment_missing"
	labelAssignmentMismatch       = "assignment_mismatch"
	labelAssignmentFencing        = "assignment_fencing"
	labelAssignmentUnread         = "assignment_unread"
)

// recordAssignment is the label kind of the assignment a session's connection was admitted under
// (ends.KindAssignment): the move that replaces it ends the connection.
const recordAssignment = "assignment"

// decideWorkload decides a workload session's connection from the auth service's own record: the
// session its user names, the token, the account, the assignment and its force
// (ciphertoken.Sessions.Introspect), and then, as a broker token's session is decided, the proof
// against the key the assignment names (decideAnswer). It asks the broker nothing.
func decideWorkload(ctx context.Context, deps Deps, req Request, layout natslayout.Layout) (Decision, error) {
	if deps.Workloads == nil {
		return Decision{}, refuse(labelNoCredential, "no credential this hub admits: the auth service lists no workload issuer")
	}
	session := strings.TrimPrefix(req.User, WorkloadSessionUser)
	sent := deps.clock().Now()
	answer, err := deps.Workloads.Introspect(ctx, req.Token, session)
	if err != nil {
		if ctx.Err() != nil {
			return Decision{}, budgetRefusal("the workload session's sign-in")
		}
		return Decision{}, workloadRefusal(err)
	}
	return decideAnswer(ctx, deps, req, layout, answer, sent)
}

// admitsAssignment holds a session's answer to the record of its session once more, as the last
// step before the decision answers, and labels the connection with the assignment it is admitted
// under. A move recorded since the session's sign-in began refuses it here; one recorded after this
// read ends it by that label (ends.Store.WriteAssignment), as a connection cut waits for a sign-in
// that was judged before it (closer's settle).
func admitsAssignment(ctx context.Context, deps Deps, valid answerDeadline, decision Decision) (Decision, error) {
	if deps.Workloads == nil {
		return decision, nil
	}
	assignment, err := deps.Workloads.Admits(ctx, valid.answer)
	if err != nil {
		if ctx.Err() != nil {
			return Decision{}, budgetRefusal("the read of the session's assignment")
		}
		return Decision{}, workloadRefusal(err)
	}
	if assignment != "" {
		labels, err := deps.labels(record{recordAssignment, assignment})
		if err != nil {
			return Decision{}, err
		}
		decision.Labels = append(decision.Labels, labels...)
	}
	if refused := valid.refusal(deps.clock().Now()); refused != nil {
		return Decision{}, refused
	}
	return decision, nil
}

// workloadRefusal is the refusal of a workload session for err, one of ciphertoken's refusals of a
// workload token's request.
func workloadRefusal(err error) *Refusal {
	switch {
	case errors.Is(err, ciphertoken.ErrWorkloadToken):
		return refuse(labelWorkloadTokenInvalid, "workload token invalid: it does not verify against a listed issuer at this service's audience").because(err)
	case errors.Is(err, ciphertoken.ErrWorkloadAccount):
		return refuse(labelWorkloadAccountNotListed, "workload account not listed").because(err)
	case errors.Is(err, ciphertoken.ErrWorkloadSession):
		return refuse(labelWorkloadSessionNotNamed, "workload session not named: the user is "+WorkloadSessionUser+"<session>")
	case errors.Is(err, ciphertoken.ErrWorkloadIssuerDown):
		return refuse(labelWorkloadIssuerUnread, "workload issuer unread: its keys could not be read").because(err)
	case errors.Is(err, ciphertoken.ErrAssignmentMissing):
		return refuse(labelAssignmentMissing, "assignment missing: the session has no assignment that stands")
	case errors.Is(err, ciphertoken.ErrAssignmentMismatch):
		return refuse(labelAssignmentMismatch, "assignment mismatch: the session's assignment names another runtime, workload, key or principal")
	case errors.Is(err, ciphertoken.ErrAssignmentFencing):
		return refuse(labelAssignmentFencing, "assignment fencing: the session's move is recorded, and the old assignment's refusal is not yet in force").because(err)
	case errors.Is(err, ciphertoken.ErrAssignmentsUnread):
		return refuse(labelAssignmentUnread, "assignment unread: the record of the sessions' assignments could not be read").because(err)
	}
	return refuse(labelBrokerUnreachable, "the workload session's sign-in failed").because(err)
}
