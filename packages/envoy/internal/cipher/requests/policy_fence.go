package requests

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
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
// broker's five-minute refresh periods, and the bound an activation holds its candidate to. Create,
// reuse and denials are exempt from it, and from it alone: every revision, generation,
// configuration and scope check still holds for them. The sweep's denial on a broker with
// BROKER_SIGNIN=off (denyUndecidable), which compares no scope, is exempt as a denial and holds to
// the revision, generation and configuration checks.
//
// The one validation that old they do not refuse is the one an activation stamped, of the
// candidate's own load, on a process that has switched to it and loaded nothing since
// (policy.Current.SwitchedSince): they take their catch-up load instead, which renews it.
const PolicyAgeLimit = policyrev.ValidationLimit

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

// errPreparedAhead is a fenced operation's head read finding a committed head the set it captured
// never reaches, of a higher profile generation or of another profile file or configuration, on a
// process that is ready to serve that head: it holds a complete load of that generation, profile
// file and configuration prepared (policy.Current.Prepared), or it has published that load since
// this operation captured its set (adopted). An activation leaves every process it did not commit
// on there, until each one's first operation after it. The operation has rolled its transaction
// back and committed nothing; fenced publishes the prepared load
// (policy.Current.SelectPrepared) and runs the operation again under it. It wraps
// policy.ErrPolicyStale, so a reader that does not run through fenced, the sweep's denial on a
// broker with BROKER_SIGNIN=off (denyUndecidable), answers it as it answers any head this process
// cannot reach.
var errPreparedAhead = fmt.Errorf("%w, and this process is ready to serve the committed head", policy.ErrPolicyStale)

// preparedAhead is errPreparedAhead with the head the fence read, which fenced hands to
// SelectPrepared once the transaction that read it has ended.
type preparedAhead struct{ head policyrev.Head }

func (p preparedAhead) Error() string {
	return fmt.Sprintf("%s: revision %d, profile generation %d (file %s, configuration %s)", errPreparedAhead,
		p.head.Revision, p.head.ProfileGeneration, p.head.ProfileFileDigest, p.head.ConfigurationDigest)
}

func (p preparedAhead) Unwrap() error { return errPreparedAhead }

// adopted reports whether the set this process publishes now is of head's profile generation,
// profile file and configuration. Of the operations an activation finds in flight, one publishes
// the prepared load and the process then holds none; the others find it published here, and
// decide under it rather than refuse for want of a candidate that has already been taken up.
func (m *Machine) adopted(head policyrev.Head) bool {
	live := m.Policy.Get().Head
	return head.Exactly(live.ProfileGeneration, live.ProfileFileDigest, live.ConfigurationDigest)
}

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
// errPolicyBehind when the operation is not aged and only the revision differs, errPreparedAhead
// when no load of this process reaches the head and the process is ready to serve it, holding it
// prepared or publishing it already (adopted), and policy.ErrPolicyStale when none of those hold:
// a set of no committed revision (an unbound Current), a head of a higher profile generation or
// of this generation with another file or configuration digest, which this process's immutable
// profile file and configuration never reach and which it is not ready to serve, and an
// observation PolicyAgeLimit old or older, which refuses without a load, unless it came with this
// process's switch: that one is errPolicyBehind.
func (m *Machine) fence(ctx context.Context, tx pgx.Tx, set *policy.Set, aged bool) error {
	head, err := m.fenceGeneration(ctx, tx, set)
	switch {
	case err != nil:
		return err
	case head.Revision != set.Head.Revision && !aged:
		return errRevisionBehind
	case head.Revision != set.Head.Revision:
		return errPolicyBehind
	case !aged:
		return nil
	case head.ValidatedRevision != head.Revision:
		return errPolicyBehind
	}
	if age := m.clock().Now().Sub(head.ValidatedAt); age >= PolicyAgeLimit {
		if m.Policy.SwitchedSince(head.ValidatedAt) {
			return errPolicyBehind
		}
		return fmt.Errorf("%w: the last full validation of policy revision %d began %s ago, and an approval or a release needs one younger than %s",
			policy.ErrPolicyStale, head.Revision, age.Truncate(time.Second), PolicyAgeLimit)
	}
	return nil
}

// fenceGeneration is the part of fence that holds the operation to set's profile generation,
// profile file and configuration alone: it reads the head for share in tx and answers it, or
// errPreparedAhead or policy.ErrPolicyStale as fence does (fenceHeld).
func (m *Machine) fenceGeneration(ctx context.Context, tx pgx.Tx, set *policy.Set) (policyrev.Head, error) {
	head, err := store.SharePolicyHead(ctx, tx)
	if err != nil {
		return policyrev.Head{}, err
	}
	captured := set.Head
	switch {
	case captured.Revision == 0:
		return policyrev.Head{}, fmt.Errorf("%w: this process decides under no committed policy revision", policy.ErrPolicyStale)
	case !head.Admits(captured.ProfileGeneration, captured.ProfileFileDigest, captured.ConfigurationDigest):
		// Prepared is read first: a selection that ends between the two reads is seen by the second.
		if m.Policy.Prepared(head) || m.adopted(head) {
			return policyrev.Head{}, preparedAhead{head: head}
		}
		return policyrev.Head{}, fmt.Errorf("%w: the committed head is profile generation %d (file %s, configuration %s), which this process, at generation %d (file %s, configuration %s), cannot reach",
			policy.ErrPolicyStale, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest,
			captured.ProfileGeneration, captured.ProfileFileDigest, captured.ConfigurationDigest)
	}
	return head, nil
}

// fenced runs op, one fenced operation: op captures one set at its start (reachedSet, proxySet or heldSet),
// decides under it alone, and fences that set in each transaction that writes (fence), answering
// errPolicyBehind once that transaction has rolled back. fenced runs it by withCatchUp, which
// brings an operation behind a newer revision, or a head of no full validation, to the head. ctx
// carries the operation's catch-up budget (policy.OneCatchUp), which a miss-path reread inside op
// spends as well, so one operation runs one catch-up load in all under one policy: an operation
// whose reread caught up refuses rather than load again. An operation still behind the head answers
// policy.ErrPolicyStale: 503 POLICY_STALE, and nothing of it committed.
//
// Where op answered errPreparedAhead, a profile generation activated under the operation and this
// process is ready to serve it: fenced publishes the load it holds prepared
// (policy.Current.SelectPrepared), holding no transaction. The selection is no catch-up: a catch-up
// loads this process's own profile file and configuration again, which never reach such a head,
// while the selection replaces both with the ones the process prepared before the activation
// committed, and it spends none of the budget. A process that no longer holds the prepared load and
// does not publish it either (adopted) answers policy.ErrPolicyStale.
//
// An operation this process switched policy under, there or through any other operation, starts
// again under the policy it switched to, whatever had stopped it (policy.Current.AcrossSwitches):
// it can be behind there too, and has a catch-up load of its own under that policy. So an
// activation refuses no operation of a process that is ready for it, and op runs at most three
// times under each policy: once, once more with no load, and once after the catch-up load.
//
// A refusal op makes before its first fence, a lifetime over a max-grant or a page that signs
// nobody in, meets no head, so fenced asks for it (refusedAtHead): one the old policy made is no
// answer, and op runs again under the new one. An operation that succeeds asks nothing more.
func fenced[T any](ctx context.Context, m *Machine, op func(context.Context) (T, error)) (T, error) {
	if m.Policy == nil {
		return op(ctx)
	}
	ctx = policy.OneCatchUp(ctx)
	var got T
	err := m.Policy.AcrossSwitches(func() (err error) {
		before := m.Policy.Get()
		got, err = withCatchUp(ctx, m, op)
		var ahead preparedAhead
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, policy.ErrPolicyStale):
			return m.refusedAtHead(ctx, before, err)
		case !errors.As(err, &ahead):
			return err
		}
		switch _, selectErr := m.Policy.SelectPrepared(ctx, ahead.head); {
		case selectErr != nil && ctx.Err() != nil:
			return ctx.Err()
		case selectErr != nil:
			return fmt.Errorf("%w: publishing the policy this process holds prepared: %w", policy.ErrPolicyStale, selectErr)
		}
		return err
	})
	return got, err
}

// errRefusedByPassed is refusedAtHead's answer for a refusal the policy this process served before
// made. It never leaves this package: the process has switched by then, so AcrossSwitches runs the
// operation again.
var errRefusedByPassed = fmt.Errorf("%w: the policy this process served before refused the operation", policy.ErrPolicyStale)

// refusedAtHead is refusal, what a try of a fenced operation answered that began while this process
// published before, once it is known to be the committed policy's: it reads the head, and switches
// this process where the head has moved to the policy it holds prepared
// (policy.Current.AtHeadGeneration). Where the process then publishes another policy than before,
// it answers errRefusedByPassed, and the operation runs again. Where the head has moved to a policy
// this process cannot publish, the refusal is nobody's answer any more, and it answers
// policy.ErrPolicyStale. A head that cannot be read leaves the refusal, and so does a context that
// has ended.
//
// Running the operation again after a refusal is what its caller's next try would do, and what the
// refused try did before it allows that. A token it minted is given back (giveBack), or is its
// scope's and stays for the next release. A grant it ended, and a request signed for another broker
// it cancelled, it ended under a fence that held the head then: the next try finds each ended and
// ends nothing twice. A token of an enrollment's reread or check bucket is spent once more for each
// policy the operation meets. The one answer that is no refusal is a decision whose COMMIT was lost
// (ErrCommitUncertain): its caller has to learn what became of that decision, and a second try
// would answer that somebody else had made it.
func (m *Machine) refusedAtHead(ctx context.Context, before *policy.Set, refusal error) error {
	if ctx.Err() != nil || errors.Is(refusal, ErrCommitUncertain) {
		return refusal
	}
	set, err := m.Policy.AtHeadGeneration(ctx)
	switch {
	case err == nil && set.SharesInputs(before):
		return refusal
	case err == nil:
		return errRefusedByPassed
	}
	if holds, readErr := m.Policy.HoldsGeneration(ctx, before.Head); readErr != nil || holds {
		return refusal
	}
	return err
}

// withCatchUp runs op and, where it is behind the head, runs it again, at most three times in all.
// Where the fence answered errRevisionBehind and this process already publishes the head's
// revision (policy.Current.PublishesHead), it runs op again under the published set, loading
// nothing and spending no catch-up budget. Where op is still behind, it takes the operation's one
// catch-up load (policy.Current.CatchUp), holding no transaction, and runs op once more under the
// set that load published. An operation still behind after it, or one whose catch-up could not
// bring the process to the head or found ctx's budget spent, answers policy.ErrPolicyStale.
//
// A held operation whose projects a new revision overtook (errProjectsMoved) runs again for as long as
// ctx lives: it needs no load, and to refuse it would keep somebody's access.
func withCatchUp[T any](ctx context.Context, m *Machine, op func(context.Context) (T, error)) (T, error) {
	got, err := op(ctx)
	for errors.Is(err, errProjectsMoved) {
		if ctx.Err() != nil {
			return got, ctx.Err()
		}
		got, err = op(ctx)
	}
	if errors.Is(err, errRevisionBehind) {
		if published, readErr := m.Policy.PublishesHead(ctx); readErr == nil && published {
			got, err = op(ctx)
		}
	}
	if !errors.Is(err, errPolicyBehind) {
		return got, err
	}
	var zero T
	if catchUpErr := m.Policy.CatchUp(ctx); catchUpErr != nil {
		return zero, catchUpErr
	}
	if got, err = op(ctx); errors.Is(err, errPolicyBehind) {
		return zero, fmt.Errorf("%w: after this process caught up, the committed policy head had moved again or held no full validation, as after a catch-up load whose List the store answered from its last result", policy.ErrPolicyStale)
	}
	return got, err
}

// fencedTx is a transaction whose first read took the policy head for share and held the
// operation's captured set to it (beginFenced): the one kind of transaction a policy-driven grant
// end of this package's is written in (endGrant), so none compiles outside a fence. It keeps the
// Machine that began it and the grant-log line of each end it wrote, which commit writes once the
// transaction has committed.
type fencedTx struct {
	pgx.Tx
	m     *Machine
	ended []store.GrantLogEvent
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

// errProjectsMoved is a held operation's head read finding another revision than the one its projects
// were read at. The operation has rolled its transaction back and written nothing, and withCatchUp runs it
// again, under the projects of the head as it then is. It never leaves this package.
var errProjectsMoved = errors.New("the committed policy head moved after this operation read its projects")

// beginHeld begins the transaction of a write that takes access away or takes a record off a list, a
// person's revoke or a dismissal: READ COMMITTED, as beginFenced's is, and held as fenceHeld says. A nil
// set, a Machine with no policy, is held to nothing.
func (m *Machine) beginHeld(ctx context.Context, set *policy.Set) (pgx.Tx, error) {
	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil || set == nil {
		return tx, err
	}
	if err := m.fenceHeld(ctx, tx, set); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// fenceHeld holds a write that takes access away, the denial of a person on a process that owes the head
// (policy.Current.Owes) among them, to set's profile
// generation, profile file and configuration (fenceGeneration), and to the revision whose projects set
// answers with (heldSet): who may see a row rests on them, and the head's share lock keeps them until tx
// ends. It does not hold the write to the revision this process publishes: one that had to load a newer
// revision first would wait on the secret store, and fail while that store is down.
func (m *Machine) fenceHeld(ctx context.Context, tx pgx.Tx, set *policy.Set) error {
	head, err := m.fenceGeneration(ctx, tx, set)
	if err == nil && head.Revision != set.ProjectsRevision() {
		return errProjectsMoved
	}
	return err
}

// commit commits f and then logs the grant-log line of each grant end f wrote, as the grant.revoked
// row it stands for; an end whose commit failed is not logged.
func (f *fencedTx) commit(ctx context.Context) error {
	if err := f.Tx.Commit(ctx); err != nil {
		return err
	}
	for _, line := range f.ended {
		store.LogGrantEvent(f.m.logger(), line)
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
	ended, err := store.EndGrants(ctx, tx.Tx, []string{grantID}, GrantEndedActor, auditDetail{"reason": reason.Error()})
	if err != nil {
		return err
	}
	tx.ended = append(tx.ended, ended...)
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
