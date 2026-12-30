package requests

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// factsHeld answers ErrProjectAccessUnavailable where facts, Dispatch's project answers read
// before a fenced transaction, have aged past projectaccess.CacheTTL by their use inside it, as
// atDecision answers facts that aged before a decision: the head compare covers the revisioned
// policy only, and a wait for the transaction's locks can age such an answer past its own bound.
// The caller rolls back and decides nothing; it asks Dispatch nothing under the lock and takes no
// policy catch-up for it.
func (m *Machine) factsHeld(facts projectFacts) error {
	if projectaccess.Stale(m.Projects, facts.asked) {
		return fmt.Errorf("%w: the project answers this decision rests on aged past %s while it waited for its fenced transaction", ErrProjectAccessUnavailable, projectaccess.CacheTTL)
	}
	return nil
}

// PolicyAgeLimit is how old the shared full-validation observation of the committed head may be
// (policyrev.Head.ValidatedAt, by Machine.Clock, the clock source Current's loads stamp it from
// in cmd/cipherd) before approvals and releases refuse POLICY_STALE: 600 seconds, two of the
// broker's five-minute refresh periods. Create, reuse and denials are exempt from it, and from it
// alone: every revision, generation, configuration and scope check still holds for them. The
// sweep's denial on a broker with BROKER_SIGNIN=off (denyUndecidable), which compares no scope, is
// exempt as a denial and holds to the revision, generation and configuration checks.
const PolicyAgeLimit = 600 * time.Second

// errPolicyBehind is a fenced operation's head read finding the committed head ahead of the set
// the operation captured at its start, or, for an approval or a release, holding no full
// validation of that head. The operation has rolled its transaction back and committed nothing;
// fenced runs it again, with no load where the answer is errRevisionBehind and this process
// already publishes the head's revision, and otherwise after its one catch-up load, except for
// the sweep's denial on a broker with BROKER_SIGNIN=off (denyUndecidable), which does not run
// through fenced, takes no load and denies nothing in that sweep. It never leaves this package:
// fenced turns it into policy.ErrPolicyStale where the operation is still behind, and
// denyUndecidable answers no error for it.
var errPolicyBehind = errors.New("the committed policy head is ahead of the set this operation captured")

// errRevisionBehind is errPolicyBehind for an operation that needs no full validation of the
// head, one that is neither an approval nor a release (fence's aged false): only the head's
// revision is ahead of the set it captured. errors.Is matches errPolicyBehind on it, so every
// caller that handles errPolicyBehind handles it too. fenced first runs such an operation again,
// with no load, where this process already publishes the head's revision
// (policy.Current.PublishesHead), as it does once a peer's reread has reached it.
var errRevisionBehind = fmt.Errorf("%w, and this operation needs only its revision", errPolicyBehind)

// fence reads the policy head for share in tx (store.SharePolicyHead): the first read of Create's
// transaction and of each one beginFenced begins, the sweep's denial on a broker with
// BROKER_SIGNIN=off (denyUndecidable) among them, and in a decision's transaction the read between
// its state read and its scope compare. It holds the operation to set, the one set it captured at
// its start: the head's revision, profile generation, profile-file digest and configuration digest
// must be the set's (Set.Head). The share lock holds until tx ends, so no revision commits under
// the operation's writes, and a commit waits for them. aged is an approval or a release, which
// also needs the head's shared full-validation observation (PolicyAgeLimit).
//
// It answers nil when the operation may go on, errPolicyBehind when one catch-up load can bring
// this process to the head (a newer revision of this process's own generation, file and
// configuration, or no full validation of the head), errRevisionBehind in place of
// errPolicyBehind when the operation is not aged and only the revision differs, and
// policy.ErrPolicyStale when none can: a set of no committed revision (an unbound Current), a head
// of a higher profile generation or of this generation with another file or configuration digest,
// which this process's immutable profile file and configuration never reach, and an observation
// PolicyAgeLimit old or older, which refuses without a load.
func (m *Machine) fence(ctx context.Context, tx pgx.Tx, set *policy.Set, aged bool) error {
	head, err := store.SharePolicyHead(ctx, tx)
	if err != nil {
		return err
	}
	if err := m.fenceGroups(ctx, tx); err != nil {
		return err
	}
	captured := set.Head
	switch {
	case captured.Revision == 0:
		return fmt.Errorf("%w: this process decides under no committed policy revision", policy.ErrPolicyStale)
	case !head.Admits(captured.ProfileGeneration, captured.ProfileFileDigest, captured.ConfigurationDigest):
		return fmt.Errorf("%w: the committed head is profile generation %d (file %s, configuration %s), which this process, at generation %d (file %s, configuration %s), cannot reach",
			policy.ErrPolicyStale, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest,
			captured.ProfileGeneration, captured.ProfileFileDigest, captured.ConfigurationDigest)
	case head.Revision != captured.Revision && !aged:
		return errRevisionBehind
	case head.Revision != captured.Revision:
		return errPolicyBehind
	case !aged:
		return nil
	case head.ValidatedRevision != head.Revision:
		return errPolicyBehind
	}
	if age := m.clock().Now().Sub(head.ValidatedAt); age >= PolicyAgeLimit {
		return fmt.Errorf("%w: the last full validation of policy revision %d began %s ago, and an approval or a release needs one younger than %s",
			policy.ErrPolicyStale, head.Revision, age.Truncate(time.Second), PolicyAgeLimit)
	}
	return nil
}

// fenced runs op, one fenced operation: op captures the live set at its start (Current.Get),
// decides under it alone, and fences that set in each transaction that writes (fence), answering
// errPolicyBehind once that transaction has rolled back. Where the fence answered
// errRevisionBehind and this process already publishes the head's revision
// (policy.Current.PublishesHead), fenced runs op once more under the published set, loading
// nothing and spending no catch-up budget. Where op is still behind, fenced takes the operation's
// one catch-up load (policy.Current.CatchUp), holding no transaction, and runs op once more under
// the set that load published. An operation still behind after it, or one whose catch-up could not
// bring the process to the head, answers policy.ErrPolicyStale: 503 POLICY_STALE, and nothing of it
// committed. ctx carries the operation's catch-up budget (policy.OneCatchUp), which a miss-path
// reread inside op spends as well, so one operation runs one catch-up load in all: an operation
// whose reread caught up refuses rather than load again. Before op it brings the group members to
// the store's committed revision and pins that revision (pinGroups), so every fenced operation,
// the airlock connection read among them, reads a membership change from the first operation after
// it committed, on every process, and decides on one revision of them: where another committed
// while op ran (errGroupsMoved), nothing of op committed and fenced runs it once more, pinned to
// the revision it then catches up to; moved again, it answers policy.ErrPolicyStale.
func fenced[T any](ctx context.Context, m *Machine, op func(context.Context) (T, error)) (T, error) {
	ctx = policy.OneCatchUp(ctx)
	got, err := fencedPinned(ctx, m, op)
	if errors.Is(err, errGroupsMoved) {
		got, err = fencedPinned(ctx, m, op)
	}
	if errors.Is(err, errGroupsMoved) {
		var zero T
		return zero, fmt.Errorf("%w: %v, on the operation's second run as on its first", policy.ErrPolicyStale, err)
	}
	return got, err
}

// fencedPinned is one run of fenced's operation, on the group members' revision pinGroups pins.
func fencedPinned[T any](ctx context.Context, m *Machine, op func(context.Context) (T, error)) (T, error) {
	ctx, err := m.pinGroups(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	got, err := op(ctx)
	if errors.Is(err, errRevisionBehind) {
		if published, readErr := m.Policy.PublishesHead(ctx); readErr == nil && published {
			got, err = op(ctx)
		}
	}
	if !errors.Is(err, errPolicyBehind) {
		return got, err
	}
	var zero T
	if err := m.Policy.CatchUp(ctx); err != nil {
		return zero, err
	}
	got, err = op(ctx)
	if errors.Is(err, errPolicyBehind) {
		return zero, fmt.Errorf("%w: after this process caught up, the committed policy head had moved again or held no full validation, as after a catch-up load whose List the store answered from its last result", policy.ErrPolicyStale)
	}
	return got, err
}

// GroupMembers is the broker's group members as the machine reads them (groups.Directory): who is
// a member (record.Directory); CatchUp, which brings this process's snapshot to the store's
// committed revision; Version, which names that snapshot and whether it is fresh now; and Held,
// which says when the sync that told the broker the set read it, for a refusal's words.
type GroupMembers interface {
	record.Directory
	CatchUp(ctx context.Context) error
	Revision() int64
	ShareHead(ctx context.Context, tx pgx.Tx) (int64, error)
	Version() string
	Held() string
}

// errGroupsMoved is fence's answer where the group members' committed revision is not the one the
// operation pinned at its start (pinGroups): a membership change committed while it ran.
var errGroupsMoved = errors.New("the group members changed while the operation ran")

// groupsPin is the context key of the group members' revision an operation pinned.
type groupsPin struct{}

// pinGroups brings this process's group members to the store's committed revision (catchUpGroups)
// and pins that revision in ctx, for fence to hold the operation's writes to.
func (m *Machine) pinGroups(ctx context.Context) (context.Context, error) {
	if m.Groups == nil {
		return ctx, nil
	}
	if err := m.Groups.CatchUp(ctx); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, groupsPin{}, m.Groups.Revision()), nil
}

// fenceGroups holds tx to the revision ctx pinned (pinGroups): it takes the group members' head
// for share, so no membership change commits until tx ends, and answers errGroupsMoved where one
// committed after the pin. An operation that pinned none is held to none.
func (m *Machine) fenceGroups(ctx context.Context, tx pgx.Tx) error {
	pinned, ok := ctx.Value(groupsPin{}).(int64)
	if !ok || m.Groups == nil {
		return nil
	}
	head, err := m.Groups.ShareHead(ctx, tx)
	if err != nil {
		return err
	}
	if head != pinned {
		return fmt.Errorf("%w: it read revision %d and revision %d committed", errGroupsMoved, pinned, head)
	}
	return nil
}

// catchUpGroups brings this process's group members to the store's committed revision
// (GroupMembers.CatchUp) before an operation reads them, so a membership change written on any
// process holds from the next operation on this one, whether or not its notification has arrived:
// each fenced operation (pinGroups), and an approver's own lists, revokes and dismissals.
func (m *Machine) catchUpGroups(ctx context.Context) error {
	if m.Groups == nil {
		return nil
	}
	return m.Groups.CatchUp(ctx)
}

// fencedTx is a transaction whose first read took the policy head for share and held the
// operation's captured set to it (beginFenced): the one kind of transaction a policy-driven grant
// end is written in (endGrant), so no grant end compiles outside a fence. It keeps the Machine
// that began it and each end it wrote, whose grant-log line commit writes once the transaction has
// committed.
type fencedTx struct {
	pgx.Tx
	m     *Machine
	ended []fencedEnd
}

// fencedEnd is one grant end a fencedTx wrote: the grant.revoked row's grant, its enrollment and
// request, and its detail.
type fencedEnd struct {
	enrollmentID, requestID, grantID string
	detail                           auditDetail
}

// beginFenced begins a READ COMMITTED transaction, whatever the pool's default, and fences it
// against set (fence), answering the fence's refusal, with the transaction rolled back, when set
// is not the head's. The fence's share lock waits for a revision's commit, which updates the head
// row; READ COMMITTED reads the head that commit left, where REPEATABLE READ would fail the lock
// with SQLSTATE 40001. The transaction's later locks read the same way.
func (m *Machine) beginFenced(ctx context.Context, set *policy.Set, aged bool) (*fencedTx, error) {
	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, err
	}
	if err := m.fence(ctx, tx, set, aged); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return &fencedTx{Tx: tx, m: m}, nil
}

// commit commits f and then logs the grant-log line of each grant end f wrote, as the grant.revoked
// row it stands for; an end whose commit failed is not logged.
func (f *fencedTx) commit(ctx context.Context) error {
	if err := f.Tx.Commit(ctx); err != nil {
		return err
	}
	for _, end := range f.ended {
		f.m.logGrantRow("grant.revoked", GrantEndedActor, enrollmentRow{ID: end.enrollmentID}, end.requestID, end.grantID, rawJSON(end.detail))
	}
	return nil
}

// finish ends a fenced check whose answer is err: it commits f where the check passed (err nil) or
// ended a grant, so the end and its audit row commit under the fence while the operation answers
// ErrGrantNotLive, and leaves f to its caller's rollback otherwise. A commit that fails is the
// answer then, since the end it held did not commit.
func (f *fencedTx) finish(ctx context.Context, err error) error {
	if err != nil && len(f.ended) == 0 {
		return err
	}
	if commitErr := f.commit(ctx); commitErr != nil {
		return commitErr
	}
	return err
}

// GrantEndedActor is what a grant the broker itself ended at release records as having ended it,
// as revoked_by and as its grant.revoked audit row's actor.
const GrantEndedActor = "broker:release-recheck"

// endGrant ends grantID for good in tx, the caller's fenced transaction, revoking it and writing a
// grant.revoked audit row naming GrantEndedActor and why (reason's text), then answers reason, an
// ErrGrantNotLive; the grant-log line follows tx's commit (fencedTx.commit). A release ends a grant
// this way when what it was granted cannot come back: its frozen source is not the one served now
// (a type change), its lifetime is longer than the secret's max-grant now, or the name's profile
// is not the one the request recorded; Create's reuse of a live grant ends one for that last
// reason too, rather than hand back a grant whose release would end it (reuseLiveGrant). A secret
// the policy merely stops serving (no value, a malformed tag) pauses its grants instead, which
// release again once it is served. A grant another writer revoked first is left as it is, with no
// second audit row. Every such end is the policy's, so it is written only under the fence of the
// set that decided it: a process behind the committed head ends nothing, and a stale-policy refusal
// rolls tx back with the end and its audit row.
func (m *Machine) endGrant(ctx context.Context, tx *fencedTx, grantID string, reason error) error {
	var enrollmentID, requestID string
	err := tx.QueryRow(ctx, `update grants set revoked_at=now(), revoked_by=$2 where id=$1 and revoked_at is null returning enrollment_id, request_id`, grantID, GrantEndedActor).
		Scan(&enrollmentID, &requestID)
	if errors.Is(err, pgx.ErrNoRows) {
		return reason
	}
	if err != nil {
		return err
	}
	rowDetail := auditDetail{"reason": reason.Error()}
	if err := audit(ctx, tx.Tx, "grant.revoked", enrollmentID, requestID, &grantID, GrantEndedActor, rowDetail); err != nil {
		return err
	}
	tx.ended = append(tx.ended, fencedEnd{enrollmentID: enrollmentID, requestID: requestID, grantID: grantID, detail: rowDetail})
	return reason
}

// endFenced is endGrant in a fenced transaction of its own over set, committed at once, for a
// caller that holds none (AirlockConnection's ends): errPolicyBehind or policy.ErrPolicyStale where
// set is not the head's, writing nothing, and otherwise endGrant's answer once the end committed.
// facts are the Dispatch answers the end rests on, read before the transaction, the zero facts for
// an end that rests on none: past their bound at the end (factsHeld) it writes nothing and answers
// ErrProjectAccessUnavailable.
func (m *Machine) endFenced(ctx context.Context, set *policy.Set, facts projectFacts, grantID string, reason error) error {
	tx, err := m.beginFenced(ctx, set, false)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := m.factsHeld(facts); err != nil {
		return err
	}
	return tx.finish(ctx, m.endGrant(ctx, tx, grantID, reason))
}
