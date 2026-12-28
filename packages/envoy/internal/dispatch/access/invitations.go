package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// InvitationReadError leaves the caller unable to decide whether admission still stands.
type InvitationReadError struct{ Err error }

func (e *InvitationReadError) Error() string { return e.Err.Error() }
func (e *InvitationReadError) Unwrap() error { return e.Err }

// A person can be invited before they have a people row. Only a group's members count,
// even when the group's name is itself an email address.
func passkeyInvitedSQL(person string) string {
	return fragment("passkeyInvitedSQL", `(`+PersonDirectlyListedSQL(person)+` or exists (
		select 1 from access_group_members member
		join project_access entry on entry.principal_kind = 'group' and entry.principal = member.group_name
		where member.person = `+person+` offset 0))`)
}

// PasskeyInvited reports whether a project names the person as owner, directly or through a group.
func PasskeyInvited(ctx context.Context, q store.Queryer, email string) (bool, error) {
	var invited bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select `+passkeyInvitedSQL("$1"), model.CanonicalLogin(email)).Scan(&invited)
	})
	if err != nil {
		return false, fmt.Errorf("read the person's passkey invitation: %w", err)
	}
	return invited, nil
}

// A new listing must not revive a link from an earlier invitation. Keep its refusal distinct
// from an unknown token, including for a ceremony that started before the withdrawal.
func withdrawUnlistedLinks(ctx context.Context, tx pgx.Tx, emails ...string) error {
	if len(emails) == 0 {
		return nil
	}
	if err := store.LockPasskeyLinks(ctx, tx, emails...); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update passkey_links links set withdrawn = true
		where links.email = any($1) and used_at is null and not withdrawn
		and not `+passkeyInvitedSQL("links.email"), emails); err != nil {
		return fmt.Errorf("withdraw unused enrollment links: %w", err)
	}
	return nil
}

// PrepareInvitedMember rechecks the invitation and settles the first passkey sign-in under the
// person row's lock. The caller must roll back when listing is absent. Later sign-ins keep the kind.
func PrepareInvitedMember(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	login := model.CanonicalLogin(email)
	var hasAccount bool
	if err := tx.QueryRow(ctx, passkeyAccountExistsSQL, login).Scan(&hasAccount); err != nil {
		return false, fmt.Errorf("read whether the passkey account exists: %w", err)
	}
	var isNew bool
	if !hasAccount {
		if err := store.RequireRowSecurity(ctx, tx); err != nil {
			return false, err
		}
		if err := tx.QueryRow(ctx, passkeyAccountExistsSQL, login).Scan(&hasAccount); err != nil {
			return false, fmt.Errorf("recheck whether the passkey account exists: %w", err)
		}
		if !hasAccount {
			inserted, err := tx.Exec(ctx, `insert into people (email, member_kind) values ($1, $2)
				on conflict (email) do nothing`, login, model.MemberRestricted)
			if err != nil {
				return false, fmt.Errorf("record an invited person: %w", err)
			}
			isNew = inserted.RowsAffected() != 0
			if !isNew {
				listed, err := PasskeyInvited(ctx, tx, login)
				if err != nil {
					return false, &InvitationReadError{Err: err}
				}
				if !listed {
					return false, nil
				}
				if _, err := SetMemberKind(ctx, tx, login, model.MemberRestricted); err != nil {
					return false, err
				}
			}
		}
	}
	var lockedLogin string
	if err := tx.QueryRow(ctx, `select email from people where email = $1 for update`, login).Scan(&lockedLogin); err != nil {
		return false, fmt.Errorf("lock an invited person: %w", err)
	}
	listed, err := PasskeyInvited(ctx, tx, lockedLogin)
	if err != nil {
		return false, &InvitationReadError{Err: err}
	}
	if !listed {
		return false, nil
	}
	if isNew {
		return true, store.AnnounceAccessChange(ctx, tx)
	}
	return true, nil
}

const passkeyAccountExistsSQL = `select exists (select 1 from passkey_accounts where email = $1)`
