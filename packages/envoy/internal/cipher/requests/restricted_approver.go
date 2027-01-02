package requests

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// restrictedPerson reports whether Dispatch calls person a restricted member
// (projectaccess.Restricted), asked on no transaction through the client a decision under set asks
// (projects): false, asking nothing, where there is none and for no person. A failure to ask is the
// *projectaccess.MemberKindUncheckable projectaccess.Restricted returns.
func (m *Machine) restrictedPerson(ctx context.Context, set *policy.Set, person string) (bool, error) {
	access := m.projects(set)
	if access == nil || person == "" {
		return false, nil
	}
	return projectaccess.Restricted(ctx, access, person)
}

// approvesSecrets reports whether login, the person a route Dispatch relays acts for, may stand as
// a secret's approver under set: false for a person Dispatch calls a restricted member, and the
// *projectaccess.MemberKindUncheckable restrictedPerson returns when that cannot be asked. The read
// runs within projectaccess.RelayedReadBound on the machine's clock (Machine.Clock), and one it
// cuts short is one Dispatch did not answer.
func (m *Machine) approvesSecrets(ctx context.Context, set *policy.Set, login string) (bool, error) {
	ctx, cancel := m.clock().WithTimeout(ctx, projectaccess.RelayedReadBound)
	defer cancel()
	restricted, err := m.restrictedPerson(ctx, set, record.CanonicalLogin(login))
	if err != nil {
		return false, err
	}
	return !restricted, nil
}

// approverStanding is what a route that may act as an approver read of its person's member kind
// before its transaction (revokeApproves, dismissApproves): whether they may stand as an approver
// of what the row is, and whether that is false because Dispatch calls them a restricted member,
// whose refusal says so in its own words. unread is why the kind could not be read. It refuses them,
// but for the revoke of the person a grant names as its approver that goes ahead while Dispatch does
// not answer (revokeApproves): they stand as its approver all the same, and the grant.revoked audit
// row says so (revokeJudged). It is part of the standing and no error beside it, since its refusal
// admits that the row exists, so it is settled (atDecision).
type approverStanding struct {
	approves, restricted bool
	unread               error
}

// approvesAsReadBy is the approverStanding of approvesSecrets' answer.
func approvesAsReadBy(approves bool) approverStanding {
	return approverStanding{approves: approves, restricted: !approves}
}

// approverRow reports whether a record of kind, waiting on approver, waits on login, canonical,
// only as one of its approvers, which no restricted member is: every secret request, whichever arm
// names login; and every machine login but login's own, whose signed request, verified for this
// broker, names no service (personal) and which waits on login. A service's login is no person's
// own, whoever it waits on: record.AnyoneApprover, or a person an older broker named its approver.
// A person's own machine login is theirs to decide as a person.
func approverRow(kind, approver, login string, personal bool) bool {
	return kind == record.KindAgentSecret || !personal || record.CanonicalLogin(approver) != login
}

// personalLogin reports whether machine login recordID is a person's machine's: its signed request,
// verified for this broker as the pending list verifies it (requestedIdentifiers), names no
// service. A record whose request does not verify here is on no list of this broker and proves no
// login a person's own, so it is no one's (approverRow). A failed read is that read's error.
func (m *Machine) personalLogin(ctx context.Context, recordID string) (bool, error) {
	var canonical string
	var createdAt time.Time
	if err := m.Store.Pool.QueryRow(ctx, `select body, created_at from credential_requests where id=$1`, recordID).Scan(&canonical, &createdAt); err != nil {
		return false, err
	}
	_, _, service, err := m.requestedIdentifiers(canonical, createdAt)
	return err == nil && service == "", nil
}

// ErrRestrictedDismissal is Dismiss's refusal of a person Dispatch calls a restricted member, of a
// record whose list holds them only as one of its approvers (approverRow): record.ErrNotApprover,
// which the API answers 403 NOT_APPROVER with these words (projectaccess.NoApprover).
var ErrRestrictedDismissal = projectaccess.NoApprover(record.ErrNotApprover, "a secret or of a service's machine login, so they dismiss only their own machine logins")

// ErrRestrictedDecider is ApplyDecision's refusal of a person Dispatch calls a restricted member,
// who decides no secret request, approving or denying, even one for a secret they own:
// record.ErrNotApprover, in these words (projectaccess.NoApprover).
var ErrRestrictedDecider = projectaccess.NoApprover(record.ErrNotApprover, "a secret, so they decide no secret request")

// errRestrictedRevoker is RevokeByApprover's refusal of a person Dispatch calls a restricted member,
// of a grant that admits them only as an approver: ErrNotApprover, which the API answers 403
// NOT_APPROVER with these words (projectaccess.NoApprover).
var errRestrictedRevoker = projectaccess.NoApprover(ErrNotApprover, "a secret, so they end a grant only as the person its session acts for")

// DecidesSecrets reports whether login, a person signed in to the broker's approval page, may be
// shown and decide secret requests there: false for a person Dispatch calls a restricted member,
// who is no approver of a secret, and the *projectaccess.MemberKindUncheckable restrictedPerson
// returns when that cannot be asked. It reads as the page's decision does (ApplyDecision): not
// asked afresh, from the client's cache while its answer is young, so the page and the decision
// it offers read one answer; the page bounds the read (projectaccess.RelayedReadBound). A machine
// with no client of Dispatch asks nothing, and answers true for everyone. Whether Dispatch is asked
// at all is the committed policy's to say (shownSet), as it is for the decision.
func (m *Machine) DecidesSecrets(ctx context.Context, login string) (bool, error) {
	restricted, err := m.restrictedPerson(ctx, m.shownSet(ctx), record.CanonicalLogin(login))
	return err == nil && !restricted, err
}

// approverKindUnreadMessage is the log line for an approver's list that leaves out every row it
// would hold the person as an approver of, because the broker could not ask Dispatch whether that
// person is a restricted member: the list fails closed for those rows of that read alone, and
// lists the rest.
const approverKindUnreadMessage = "an approver's list leaves out every row it holds the person as an approver of, a secret request, a grant or a service's machine login, since Dispatch could not say whether the person is a restricted member; they are listed again once Dispatch answers"

// listApprovesSecrets is approvesSecrets for one read of login's list, which list names
// ("pending" or "grants"): false for a restricted member, and false too, failing closed for that
// read alone, when Dispatch could not be asked, which it logs once per person per
// projectaccess.CacheTTL however often the list is read (approverKindUnreadMessage). A read whose
// caller went away is read by nobody, so it logs nothing.
func (m *Machine) listApprovesSecrets(ctx context.Context, set *policy.Set, login, list string) bool {
	approves, err := m.approvesSecrets(ctx, set, login)
	if err == nil {
		return approves
	}
	if ctx.Err() == nil && m.rowsUnansweredLogged.due("member kind "+login) {
		m.logger().Warn(approverKindUnreadMessage, "list", list, "person", login, "error", err)
	}
	return false
}
