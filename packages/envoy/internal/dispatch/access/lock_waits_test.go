//go:build testhooks

package access

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each lock an access write takes waits for its holder past the role's default statement_timeout
// and gives its transaction back the bound in force before (store.ExecLockWait, and
// advisorystore/lockwait.go for the registry's takes): another write of the same group, channel
// list or owner holds it through its whole transaction, and an owner write holds the person it
// names for share (OwnerAllowed) through its own, which a change of that person's kind and an
// invited person's passkey sign-in (PrepareInvitedMember) wait behind
// (storetest.RequireLockWaitsPastTheRolesDefault). A first passkey sign-in of a new person holds
// the row it created through its own transaction too, whose link lock waits past the default, and
// a second sign-in of that person waits behind it. An enrollment holds its link's row from its
// settlement (store.LockPasskeyLink) through the person's sessions' lock, which waits past the
// default, and a removal that withdraws the person's unused links (withdrawUnlistedLinks) waits
// behind it. An invited person's passkey sign-in holds their row for update from its settlement
// through its link's and sessions' lock waits, and an owner write that names them (OwnerAllowed)
// waits behind it. A session's tie waits so for both its locks: behind a change that holds its
// person's sessions exclusive, as accessrule.RecordReachedProjects does, and behind another proof
// of the same session. The session owners' lock that accessrule.RecordReachedProjects takes is
// held to the same in its own package.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheAccessWritesLocksWaitPastTheRolesDefault(t *testing.T) {
	const login = "waits@example.test"
	database := storetest.Open(t)
	const member, newPerson = "member@example.test", "new-invitee@example.test"
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'full')`, member); err != nil {
		t.Fatalf("seed the full member whose row the owner write holds: %v", err)
	}
	const unlisted = "unlisted-invitee@example.test"
	unlistedLink := sha256.Sum256([]byte("the link of a person no project names"))
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, _, err := store.MakeLinkTx(t.Context(), tx, unlistedLink, unlisted, "owner@example.test")
		return err
	}); err != nil {
		t.Fatalf("make the unused link of a person no project names: %v", err)
	}
	group := func(ctx context.Context, tx pgx.Tx) error { return LockGroupName(ctx, tx, "operators") }
	owner := func(ctx context.Context, tx pgx.Tx) error { return roomForAGroup(ctx, tx, "owner@example.test") }
	ownerWrite := func(ctx context.Context, tx pgx.Tx) error {
		_, err := OwnerAllowed(ctx, tx, member)
		return err
	}
	memberKind := func(ctx context.Context, tx pgx.Tx) error {
		_, err := SetMemberKind(ctx, tx, member, model.MemberFull)
		return err
	}
	invitedMember := func(ctx context.Context, tx pgx.Tx) error {
		_, err := PrepareInvitedMember(ctx, tx, member, nil)
		return err
	}
	newInvitedMember := func(ctx context.Context, tx pgx.Tx) error {
		_, err := PrepareInvitedMember(ctx, tx, newPerson, nil)
		return err
	}
	enrollingLink := func(ctx context.Context, tx pgx.Tx) error { return store.LockPasskeyLink(ctx, tx, unlistedLink) }
	withdrawal := func(ctx context.Context, tx pgx.Tx) error { return withdrawUnlistedLinks(ctx, tx, unlisted) }
	personChange := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext($1), hashtext($2))", advisorystore.SessionOwnerName, login)
		return err
	}
	otherProof := func(ctx context.Context, tx pgx.Tx) error {
		return lockSessionTie(ctx, tx, "ses_waits", "another@example.test")
	}
	tie := func(ctx context.Context, tx pgx.Tx) error { return lockSessionTie(ctx, tx, "ses_waits", login) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a group's name (LockGroupName)", Hold: group, Wait: group},
		{Name: "the Slack channels (lockSlackChannels)", Hold: lockSlackChannels, Wait: lockSlackChannels},
		{Name: "an owner's groups (roomForAGroup)", Hold: owner, Wait: owner},
		{Name: "a member's row behind an owner write (SetMemberKind)", Hold: ownerWrite, Wait: memberKind},
		{Name: "an invited person's row behind an owner write (PrepareInvitedMember)", Hold: ownerWrite, Wait: invitedMember},
		{Name: "a new invited person's row behind another first sign-in of theirs (PrepareInvitedMember)", Hold: newInvitedMember, Wait: newInvitedMember},
		{Name: "an unlisted person's unused link behind its enrollment (withdrawUnlistedLinks)", Hold: enrollingLink, Wait: withdrawal},
		{Name: "a person's row behind their passkey sign-in (OwnerAllowed)", Hold: invitedMember, Wait: ownerWrite},
		{Name: "a session's tie behind its person's change (lockSessionTie)", Hold: personChange, Wait: tie},
		{Name: "a session's tie behind another proof of it (lockSessionTie)", Hold: otherProof, Wait: tie},
	})
}

// TestAChangeOfKindNeverWritesARowItDidNotLock: a person's first sign-in commits their row after
// SetMemberKind found none to lock and before its next statement. The change answers that nobody
// has signed in, as it did where one statement locked and read the row, and writes nothing.
func TestAChangeOfKindNeverWritesARowItDidNotLock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	storetest.TurnRowSecurityOn(t, database)
	const member = "first-sign-in@example.test"
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := SetMemberKind(t.Context(), &signInBeforeTheRead{Tx: tx, signIn: func() {
			if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'full')`, member); err != nil {
				t.Errorf("commit the person's first sign-in: %v", err)
			}
		}}, member, model.MemberRestricted)
		return err
	})
	if !errors.Is(err, ErrMemberNotFound) {
		t.Errorf("the change of a person whose row it did not lock answered %v, want ErrMemberNotFound", err)
	}
	var restricted bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from people where email = $1 and member_kind = 'restricted')`, member).Scan(&restricted); err != nil {
		t.Fatalf("read the person's kind: %v", err)
	}
	if restricted {
		t.Error("the change made the person restricted without their row's lock, want nothing written")
	}
}

// TestATransferNeverGivesAProjectToARowItDidNotLock: newbie's first sign-in commits their full row
// after the transfer's OwnerAllowed found no row to lock and before its read of their kind. The
// transfer refuses them as an owner (ErrOwnerNotAllowed), as it did where one statement locked and
// read the row, and PRIV keeps its owner: a change of newbie's kind that took the row meanwhile would
// read no project of theirs and could make them restricted before the transfer committed.
func TestATransferNeverGivesAProjectToARowItDidNotLock(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	err := inTx(t, database, func(tx pgx.Tx) error {
		_, _, err := SetOwner(t.Context(), &signInBeforeTheRead{Tx: tx, signIn: func() {
			if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'full')`, newbie); err != nil {
				t.Errorf("commit the person's first sign-in: %v", err)
			}
		}}, events.NewBroker(), "PRIV", newbie, model.Actor{Kind: "user", ID: olga})
		return err
	})
	if !errors.Is(err, ErrOwnerNotAllowed) {
		t.Errorf("the transfer to a person whose row it did not lock answered %v, want ErrOwnerNotAllowed", err)
	}
	if _, _, owner := ownerChanges(t, database, "PRIV"); owner != olga {
		t.Errorf("PRIV's owner is %q after the transfer to a person whose row it did not lock, want %q as before", owner, olga)
	}
}

type signInBeforeTheRead struct {
	pgx.Tx
	signIn func()
}

func (tx *signInBeforeTheRead) Unwrapped() pgx.Tx { return tx.Tx }

func (tx *signInBeforeTheRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.HasPrefix(sql, "select member_kind from people") {
		tx.signIn()
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

// TestAFirstEnrollmentNeverDeadlocksWithARemovalFromAList: carol, a full member listed on the
// private project PRIV with an unused passkey link, enrolls her first passkey: PrepareInvitedMember
// with the link's lock (store.LockPasskeyLink), then store.PgPasskeys.EnrollTx, in one transaction,
// as app.Invitations.SignInPasskey runs identity.Passkeys.FinishEnrollment's lock and write. After
// the enrollment reads the projects she sees as a full member and before it takes their owner
// locks, her listing moves from PRIV to the private project OTHER, whose owner lock the enrollment
// never takes. The enrollment then makes her restricted and takes her sessions' lock
// (accessrule.RecordReachedProjects). While it holds that lock, OTHER's owner takes her off OTHER's
// list as the route does (removeFromTheList), which withdraws her unused link
// (withdrawUnlistedLinks) and queues behind the enrollment. Neither answers a deadlock (SQLSTATE
// 40P01): the enrollment takes the link's row before her sessions' lock, the order the removal
// takes them in. The removal commits, and the two leave one whole outcome: the enrollment stored
// (a passkey handle in her people row, her passkey, the link used, carol restricted) or refused
// (none of those, the link withdrawn, carol still full).
func TestAFirstEnrollmentNeverDeadlocksWithARemovalFromAList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedAccess(t)
	broker := events.NewBroker()
	by := model.Actor{Kind: "user", ID: olga}
	link := sha256.Sum256([]byte("carol's first passkey link"))
	if err := inTx(t, database, func(tx pgx.Tx) error {
		_, _, err := store.MakeLinkTx(ctx, tx, link, carol, olga)
		return err
	}); err != nil {
		t.Fatalf("make carol's passkey link: %v", err)
	}
	enrolling, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the enrollment: %v", err)
	}
	defer enrolling.Rollback(context.Background())
	removing, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the removal: %v", err)
	}
	defer removing.Rollback(context.Background())
	enrollingPID, removingPID := storetest.ConnOf(enrolling).PgConn().PID(), storetest.ConnOf(removing).PgConn().PID()
	removed := make(chan error, 1)
	steps := &enrollmentSteps{Tx: enrolling,
		afterScan: func() {
			if err := inTx(t, database, func(tx pgx.Tx) error {
				if _, _, err := AddPrincipal(ctx, tx, broker, "OTHER", PrincipalPerson, carol, by); err != nil {
					return err
				}
				_, _, err := RemovePrincipal(ctx, tx, broker, "PRIV", PrincipalPerson, carol, by)
				return err
			}); err != nil {
				t.Fatalf("move carol's listing from PRIV to OTHER: %v", err)
			}
		},
		holdingSessions: func() {
			go func() { removed <- removeFromTheList(ctx, removing, broker, "OTHER", carol, by) }()
			if err, early := storetest.WaitForQueuedBehindBackend(t, database, enrollingPID, removingPID, removed); early {
				t.Fatalf("the removal answered %v before it queued behind the enrollment", err)
			}
		},
	}
	enrolled := func() error {
		listed, err := PrepareInvitedMember(ctx, steps, carol, func(ctx context.Context, tx pgx.Tx) error {
			return store.LockPasskeyLink(ctx, tx, link)
		})
		if err != nil {
			return err
		}
		if !listed {
			return errors.New("PrepareInvitedMember answered that no project names carol")
		}
		if _, err := store.NewPgPasskeys(database.Pool).EnrollTx(ctx, steps, link, carol, store.PasskeyCredential{
			ID: []byte("carol's passkey"), UserHandle: []byte("0123456789abcdef"), PublicKey: []byte("cose-public-key"),
			Transports: []string{"internal"}, Flags: 5,
		}); err != nil {
			return err
		}
		return enrolling.Commit(ctx)
	}()
	if enrolled != nil {
		_ = enrolling.Rollback(ctx)
	}
	if steps.afterScan != nil || steps.holdingSessions != nil {
		t.Fatalf("the enrollment answered %v before it reached each step (the move after its scan ran: %t; the removal while it held carol's sessions' lock ran: %t), so this test reads nothing",
			enrolled, steps.afterScan == nil, steps.holdingSessions == nil)
	}
	removal := testwait.Receive(t, "the removal to answer once the enrollment ended", removed)
	for _, answer := range []struct {
		what string
		err  error
	}{{"the enrollment", enrolled}, {"the removal", removal}} {
		if pgErr := (*pgconn.PgError)(nil); errors.As(answer.err, &pgErr) && pgErr.Code == pgerrcode.DeadlockDetected {
			t.Errorf("%s answered %v, want no deadlock: the enrollment takes the link's row before carol's sessions' lock, the order the removal takes them in", answer.what, answer.err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	if removal != nil {
		t.Fatalf("the removal answered %v, want nil", removal)
	}
	if enrolled != nil && !errors.Is(enrolled, store.ErrInvitationWithdrawn) {
		t.Fatalf("the enrollment answered %v, want nil or its link's withdrawal (store.ErrInvitationWithdrawn)", enrolled)
	}
	var accounts, passkeys int
	var used, withdrawn bool
	var kind string
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from people where email = $1 and passkey_handle is not null), (select count(*) from passkeys where email = $1),
			l.used_at is not null, l.withdrawn, (select member_kind from people where email = $1)
		from passkey_links l where l.token_sha256 = $2
	`, carol, link[:]).Scan(&accounts, &passkeys, &used, &withdrawn, &kind); err != nil {
		t.Fatalf("read what the enrollment and the removal left: %v", err)
	}
	stored := accounts == 1 && passkeys == 1 && used && !withdrawn && kind == string(model.MemberRestricted)
	refused := accounts == 0 && passkeys == 0 && !used && withdrawn && kind == string(model.MemberFull)
	if (enrolled == nil && !stored) || (enrolled != nil && !refused) {
		t.Errorf("after the enrollment answered %v and the removal nil: %d passkey handles, %d passkeys, the link used %t and withdrawn %t, carol %s; want the enrollment stored whole or refused whole",
			enrolled, accounts, passkeys, used, withdrawn, kind)
	}
	if listed, err := Listed(ctx, database.Pool, carol); err != nil || listed {
		t.Errorf("a project names carol directly: %t (%v), want none after the removal", listed, err)
	}
}

// removeFromTheList takes person off project key's access list in tx and commits it, as the route
// that deletes a person from a project's list does (api's writeProjectAccessPerson). The caller
// rolls tx back where it answers an error.
func removeFromTheList(ctx context.Context, tx pgx.Tx, broker *events.Broker, key, person string, by model.Actor) error {
	owes, err := RemovalOwes(ctx, tx, key, person)
	if err != nil {
		return err
	}
	if _, _, err := RemovePrincipal(ctx, tx, broker, key, PrincipalPerson, person, by); err != nil {
		return err
	}
	if owes {
		if err := store.RecordMachineLoginRevocation(ctx, tx, person); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// enrollmentSteps runs a first enrollment's transaction with two steps of the test's own between
// its statements: afterScan once, before the first batch after its read of the projects the person
// sees as a full member (lockProjectsSeenAsFull's scan, before their owner locks), and
// holdingSessions once, before its read of whether the person lost a project (writeLockedMemberKind),
// which follows the person's sessions' lock (accessrule.RecordReachedProjects). Unwrapped answers the
// store's transaction it wraps, so the store's lock watcher reads that transaction's connection (its
// pgxConnOf); without it, the read calls the wrapped transaction's Conn, which the store refuses.
type enrollmentSteps struct {
	pgx.Tx
	scanned                    bool
	afterScan, holdingSessions func()
}

func (tx *enrollmentSteps) Unwrapped() pgx.Tx { return tx.Tx }

func (tx *enrollmentSteps) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.HasPrefix(sql, "select p.key from projects p where coalesce(") {
		tx.scanned = true
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *enrollmentSteps) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	if step := tx.afterScan; tx.scanned && step != nil {
		tx.afterScan = nil
		step()
	}
	return tx.Tx.SendBatch(ctx, b)
}

func (tx *enrollmentSteps) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if step := tx.holdingSessions; step != nil && strings.Contains(sql, "where p.key = any($2) and not coalesce(") {
		tx.holdingSessions = nil
		step()
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}
