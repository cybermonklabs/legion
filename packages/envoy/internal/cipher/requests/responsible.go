// responsible.go finds the person a request for a shared human-tier secret is listed for: the
// person responsible for the agent that made it. Anyone signed in still decides such a request
// (record.MayDecide); this only chooses whose Dispatch Inbox lists it (PendingForApprover), so a
// person who has nothing to do with the agent is not asked.
package requests

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// Assignees answers the person a Dispatch issue is assigned to, "" for an issue nobody is. The
// broker's model judge's read of Dispatch is the one in production (judge.Dispatch.Assignee),
// which cmd/cipherd wires where BROKER_JUDGE_DISPATCH_URL is set; it is declared here, where it is
// used, since the judge imports this package.
type Assignees interface {
	Assignee(ctx context.Context, issueKey string) (string, error)
}

// assigneeBound is how long Create waits for Dispatch to name a Legion pod's issue's assignee. A
// read that has not answered by then names nobody, and the request is listed for everyone, so a
// slow or absent Dispatch delays a request by this much at most and hides it from no one.
const assigneeBound = 3 * time.Second

// AssigneeUnreadMessage opens the WARN claimAssignee logs when it could not read the assignee of
// a Legion pod's issue: the read failed, ran past assigneeBound, or the pod's own requester could
// not be read first. The request is then listed for everyone, as when the issue has no assignee,
// and this line is what tells the two apart. Its text changes only with the operate guide that
// documents it.
const AssigneeUnreadMessage = "broker: the assignee of a Legion pod's issue could not be read; its request is listed for everyone"

// issueKeyOfClaim is the Dispatch issue key a pod's claim (enrollments.claim) names, such as
// ACME-7 for legion-acme-acme-7-planner, and "" for a claim that is no Legion claim token of an
// issue: a token split as the daemon's claim.Token.Cut splits it, whose agent's name is any name
// of the role grammar but controller (legionclaim.CutClaimToken, Envoy's one split of a claim
// token, which depends on nothing but the standard library).
func issueKeyOfClaim(claim string) string {
	_, issue, _, ok := legionclaim.CutClaimToken(claim)
	if !ok {
		return ""
	}
	return issue
}

// responsiblePerson is whose Inbox lists a request req's enrollment e made for a shared
// human-tier secret, as a canonical login, in this order: the person the session acts for,
// req.Operator (a person's sign-in, the person who approved its machine login, or, for a person's
// pod, the person its login carried while BROKER_POD_OPERATORS still maps the pod's account to
// that person, which requester reads at each request); for a fleet machine's own session, the
// person its account's entry names (BROKER_VM_EXCHANGE_ACCOUNTS, Exchange.MappedProjects); for a
// pod, assignee, the person its claim's issue is assigned to. "" when none names a person, and
// then the request is listed for everyone signed in, so no request waits where nobody sees it. A
// person's pod has no claim. So after the setting drops its account, or maps it to another
// person, a request it makes is everyone's. Create calls this once, as it makes the request, and
// stores the answer, so a request made before such a change keeps the Inbox it was listed in: in
// credential_requests.notify for a whole request, and in request_secrets.key_notify on each shared
// key of a per-key request, whose record waits on record.AggregateApprover (broker:per-key).
func (m *Machine) responsiblePerson(e enrollmentRow, req policy.Requester, assignee string) string {
	person := req.Operator
	if person == "" {
		switch e.Kind {
		case "session":
			if e.Subject != nil {
				if read := m.Subjects.ReadSubject(*e.Subject); read.Kind == identity.SubjectMachine {
					person, _, _ = m.Exchange.MappedProjects(read.Principal)
				}
			}
		case "pod":
			person = assignee
		}
	}
	login := record.CanonicalLogin(person)
	if login == record.AnyoneApprover {
		return ""
	}
	return login
}

// claimAssignee is the assignee of the issue a pod's claim names, read before Create's
// transaction so no network call holds a row lock. It reads Dispatch only for a pod whose claim
// names an issue and whose request the policy, read now, would leave pending with a name waiting
// on record.AnyoneApprover: a whole request's approver, or a shared key's of a per-key request,
// whose record waits on record.AggregateApprover. Any failure, a Dispatch that answers nothing
// within assigneeBound, and an issue nobody is assigned to give "". A decision inside the
// transaction that differs from this read can only leave the request listed for everyone, never
// for nobody.
//
// A failure and a read past the bound each log one AssigneeUnreadMessage WARN, naming the issue,
// the enrollment, the error and whether the bound was reached, so a broker whose Dispatch token is
// refused, or whose Dispatch is slow, is seen to list every Legion pod's request for everyone. An
// issue nobody is assigned to logs nothing: that is an answer. No error here names a token: the
// Dispatch read's errors name the status and the issue, and a token file's the file. facts are
// what Create read of the names' projects, which the policy read needs for a tagged name.
func (m *Machine) claimAssignee(ctx context.Context, e enrollmentRow, set *policy.Set, names []string, reason string, facts projectFacts) string {
	if e.Kind != "pod" || m.Assignees == nil {
		return ""
	}
	key := issueKeyOfClaim(e.Claim)
	if key == "" {
		return ""
	}
	unread := func(err error, boundReached bool) string {
		m.logger().Warn(AssigneeUnreadMessage, "issue", key, "enrollment", e.ID, "error", err.Error(), "bound_reached", boundReached)
		return ""
	}
	requester, err := m.requester(ctx, m.Store.Pool, e, facts)
	if err != nil {
		return unread(fmt.Errorf("read the pod's requester: %w", err), false)
	}
	if decided, err := m.evaluate(set, names, requester, reason); err != nil || decided.state != "pending" || !slices.ContainsFunc(decided.decisions, func(d SecretDecision) bool {
		return d.Decision == policy.Approval && d.approver == record.AnyoneApprover
	}) {
		return ""
	}
	bounded, cancel := m.clock().WithTimeout(ctx, assigneeBound)
	defer cancel()
	// The read runs on its own goroutine so the bound holds even for a reader that does not
	// watch its context; its answer, if it comes later, goes into the buffered channel and is
	// dropped. A panic in it is the read's error, as a failed read's is (panicText): net/http
	// recovers a panic only on a handler's own goroutine, so one here would end the broker.
	type answer struct {
		assignee string
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		var a answer
		defer func() {
			if p := recover(); p != nil {
				a = answer{err: fmt.Errorf("the assignee read panicked: %s", panicText(p))}
			}
			answered <- a
		}()
		a.assignee, a.err = m.Assignees.Assignee(bounded, key)
	}()
	select {
	case a := <-answered:
		if a.err != nil {
			return unread(a.err, false)
		}
		return a.assignee
	case <-bounded.Done():
		// The bound, and not the caller, ended the read when the caller's own context is
		// still live.
		return unread(bounded.Err(), ctx.Err() == nil)
	}
}
