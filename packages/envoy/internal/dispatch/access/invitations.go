package access

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Invitations is the sign-in of a person an invitation admits, a verified Google email outside the
// Workspace that a project's access list names, directly or through a group, or that an admin
// registered (Invited), and the hourly check of such a sign-in. It reads and writes in
// transactions of pool, the server's system pool, which runs as the login that owns every table: a
// person signing in has no viewer yet, and project_access has row security on the request pool. A
// sign-in that changes who is limited writes limited-members to bucket before it commits
// (WriteWithBucket). people records the sign-in, its sealed refresh token and the end of another
// account's sessions, as it records a Workspace sign-in.
type Invitations struct {
	pool   Beginner
	bucket *Bucket
	people *store.PgPeopleStore
	// invited reads whether an invitation stands: Invited, which a test replaces with a read that
	// fails.
	invited func(ctx context.Context, q Querier, email string) (bool, error)
}

// NewInvitations is the invited sign-in over pool, the system pool, bucket, the server's bucket
// envoy_private_projects (NoBucket where it serves no bus), and people, the server's people store.
func NewInvitations(pool Beginner, bucket *Bucket, people *store.PgPeopleStore) *Invitations {
	return &Invitations{pool: pool, bucket: bucket, people: people, invited: Invited}
}

// unreadable is a failed read of the invitations: no refusal, since nothing was decided.
func unreadable(err error) error {
	return fmt.Errorf("%w: %w", identity.ErrInvitationsUnreadable, err)
}

// Invited reports whether an invitation stands for email (Invited), read in a transaction of the
// pool: the callback's read before it admits a sign-in. A read that fails answers an error that
// wraps identity.ErrInvitationsUnreadable and the read's own.
func (i *Invitations) Invited(ctx context.Context, email string) (bool, error) {
	var invited bool
	if err := pgx.BeginFunc(ctx, i.pool, func(tx pgx.Tx) error {
		var err error
		invited, err = i.invited(ctx, tx, email)
		return err
	}); err != nil {
		return false, unreadable(err)
	}
	return invited, nil
}

// SignIn records the sign-in of email, the canonical address an invitation admitted, under the
// Google account subject with refreshToken in one transaction of the pool (signIn). An invitation
// withdrawn since the callback's read refuses it with identity.ErrNotInvited, and a bucket that
// refuses its write fails it; either way nothing changes, including an earlier plaintext token and
// its confirmation. Only after commit does it retire a replaced plaintext token and log any ended
// sessions (store.PgPeopleStore.SignInCommitted), with no transaction or row lock held.
func (i *Invitations) SignIn(ctx context.Context, email, subject, refreshToken string) error {
	login := model.CanonicalLogin(email)
	var effects store.SignInEffects
	if err := WriteWithBucket(ctx, i.pool.Begin, i.bucket, func(tx pgx.Tx, write *BucketWrite) error {
		var err error
		effects, err = i.signIn(ctx, tx, write, login, subject, refreshToken)
		return err
	}); err != nil {
		return err
	}
	i.people.SignInCommitted(ctx, login, effects)
	return nil
}

// signIn is SignIn's transaction, tx. It takes its locks in the order every access write takes
// them, as SetMemberKind's restricting write does: login's machine-login approval lock and the
// owner locks of the public projects and the projects login owns (lockForDowngrade), taken on
// every invited sign-in since only the locked row decides whether the kind changes; then login's
// people row for update, inserted limited and never signed in where there is none; then the
// bucket's lock where the write changes who is limited, and recordDowngradeLosses' locks.
//
// Under the row lock it reads the invitation again, so one withdrawn since the callback's read
// refuses the sign-in with identity.ErrNotInvited, which rolls everything back. The locked row
// decides the kind. A registered row keeps its kind. A full row with no registration becomes
// limited as an admin's downgrade makes it (the public projects it no longer sees recorded, its
// machine logins revoked where it lost one), with no registration set and without the admin's
// MEMBER_OWNS refusal: a limited member may own a project, and sees what they own. A new row is
// limited. Each change of who is limited writes limited-members to the bucket. Last it records the
// sign-in as one an invitation admitted (store.PgPeopleStore.SignInSubjectIn), confirmed at
// tx's now(), its start, which comes before the invitation read. It returns the effects SignIn
// applies only after commit.
func (i *Invitations) signIn(ctx context.Context, tx pgx.Tx, write *BucketWrite, login, subject, refreshToken string) (effects store.SignInEffects, err error) {
	public, err := lockForDowngrade(ctx, tx, login)
	if err != nil {
		return effects, err
	}
	inserted, err := tx.Exec(ctx, `
		insert into people (email, member_kind, signed_in_at) values ($1, $2, null)
		on conflict (email) do nothing
	`, login, model.MemberRestricted)
	if err != nil {
		return effects, fmt.Errorf("record an invited person: %w", err)
	}
	var kind model.MemberKind
	var registered bool
	if err := tx.QueryRow(ctx, `select member_kind, registered_at is not null from people where email = $1 for update`, login).Scan(&kind, &registered); err != nil {
		return effects, fmt.Errorf("lock an invited person's row: %w", err)
	}
	invited, err := i.invited(ctx, tx, login)
	if err != nil {
		return effects, unreadable(err)
	}
	if !invited {
		return effects, identity.ErrNotInvited
	}
	switch {
	case inserted.RowsAffected() == 1:
		if err := write.rewrite(ctx, tx, bucketChange{limited: true}); err != nil {
			return effects, err
		}
		if err := store.AnnounceAccessChange(ctx, tx); err != nil {
			return effects, err
		}
	case !registered && kind == model.MemberFull:
		if _, err := tx.Exec(ctx, `update people set member_kind = $2 where email = $1`, login, model.MemberRestricted); err != nil {
			return effects, fmt.Errorf("write an invited person's member kind: %w", err)
		}
		if err := kindChanged(ctx, tx, write, login, model.MemberRestricted, public); err != nil {
			return effects, err
		}
		if err := store.AnnounceAccessChange(ctx, tx); err != nil {
			return effects, err
		}
	}
	return i.people.SignInSubjectIn(ctx, tx, login, subject, refreshToken, true)
}

// Confirm is the hourly check's write for a sign-in an invitation admitted, in one transaction of
// the pool. It locks email's row and changes nothing, answering false, when the row no longer
// records the sign-in checked names, the membership the check read (its subject, signed_in_at and
// invited_sign_in: store.PgPeopleStore.LockCheckedSignIn), or when subject, the account Google's
// refresh named, is not checked's. Else it reads the invitation in that transaction. A read that
// fails changes nothing and answers an error that wraps identity.ErrInvitationsUnreadable and the
// read's own. With none standing it ends the sign-in there (store.PgPeopleStore.EndSubjectIn: the
// session generation rises and the refresh token goes) and answers identity.ErrNotInvited. With one
// standing it records refreshToken confirmed at the transaction's now(), its start, which comes
// before the read, and answers true: the hour of the confirmation runs from no later than the read
// that found the invitation.
func (i *Invitations) Confirm(ctx context.Context, email string, checked auth.PersonMembership, subject, refreshToken string) (bool, error) {
	if subject != checked.Subject {
		return false, nil
	}
	login := model.CanonicalLogin(email)
	var confirmed, ended bool
	err := pgx.BeginFunc(ctx, i.pool, func(tx pgx.Tx) error {
		held, err := i.people.LockCheckedSignIn(ctx, tx, login, checked)
		if err != nil || !held {
			return err
		}
		invited, err := i.invited(ctx, tx, login)
		if err != nil {
			return unreadable(err)
		}
		if !invited {
			ended, err = i.people.EndSubjectIn(ctx, tx, login, checked)
			return err
		}
		confirmed, err = i.people.ConfirmSubjectIn(ctx, tx, login, checked, refreshToken)
		return err
	})
	if err != nil {
		return false, err
	}
	if ended {
		slog.Warn("dispatch: sign-in ended: no invitation admits the person any more", "email", login)
		return false, identity.ErrNotInvited
	}
	return confirmed, nil
}
