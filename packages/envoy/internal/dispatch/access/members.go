package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// The refusals of a member's write.
var (
	ErrMemberKindInput     = errors.New("a member is full or restricted")
	ErrMemberNotRegistered = errors.New("no admin registered this email")
	ErrMemberOwns          = errors.New("a restricted member owns no project and no group")
)

// UnstampedSQL is true for a people row no sign-in stamped: no Google or pool sign-in moved its
// sign-in epoch or recorded an account, no passkey was enrolled or signed in, and no request was
// recorded for it. Only an admin's registration (SetMemberKind) makes such a row.
const UnstampedSQL = `(signin_epoch = 0 and sub is null and refresh_token is null and passkey_handle is null
	and passkey_signed_in_at is null and last_request_at is null)`

// ParseMemberKind reads a member kind as the member routes take it: full or restricted.
func ParseMemberKind(value string) (model.MemberKind, error) {
	kind := model.MemberKind(value)
	if !slices.Contains(model.MemberKinds, kind) {
		return model.MemberNone, fmt.Errorf("%w, not %q", ErrMemberKindInput, value)
	}
	return kind, nil
}

// ListMembers answers one page of the people Dispatch holds, in email order: at most limit of them
// after the first offset, and how many people it holds, both read in one statement.
func ListMembers(ctx context.Context, q store.Queryer, limit, offset int) ([]model.Member, int, error) {
	rows, err := q.Query(ctx, `
		select page.email, page.member_kind, tally.total
		from (select count(*) as total from people) tally
		left join (
			select email, member_kind from people order by email collate "C" limit $1 offset $2
		) page on true
		order by page.email collate "C"
	`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list the members: %w", err)
	}
	defer rows.Close()
	members := []model.Member{}
	var total int
	for rows.Next() {
		var email, kind *string
		if err := rows.Scan(&email, &kind, &total); err != nil {
			return nil, 0, fmt.Errorf("list the members: %w", err)
		}
		if email != nil {
			members = append(members, model.Member{Email: *email, MemberKind: *kind})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list the members: %w", err)
	}
	return members, total, nil
}

// MemberOwns is the refusal of making a person restricted while they own projects or groups, which
// only a full member owns (OwnerAllowed): those projects and groups, each sorted. It is
// ErrMemberOwns (errors.Is).
type MemberOwns struct {
	Projects []string
	Groups   []string
	// LoginsEnd is the refusal of removing an outsider's full registration (RemoveRegistration),
	// which ends every login of theirs.
	LoginsEnd bool
}

func (e *MemberOwns) Unwrap() error { return ErrMemberOwns }

func (e *MemberOwns) Error() string { return e.Message(nil) }

// Message is the refusal in words a caller reads, naming each project sees answers true for. It says that
// there are others in one text whatever their number, because the number of a person's hidden projects is
// hidden too; a nil sees names every one.
// Groups are named in full: a group belongs to no project.
func (e *MemberOwns) Message(sees func(project string) bool) string {
	var owned []string
	shown := slices.DeleteFunc(slices.Clone(e.Projects), func(key string) bool { return sees != nil && !sees(key) })
	if len(shown) > 0 {
		owned = append(owned, "the projects "+strings.Join(shown, ", "))
	}
	if len(shown) < len(e.Projects) {
		owned = append(owned, "one or more projects you do not see")
	}
	if len(e.Groups) > 0 {
		owned = append(owned, "the groups "+strings.Join(e.Groups, ", "))
	}
	lead := "a restricted member owns no project and no group"
	if e.LoginsEnd {
		lead = "the removal of an outside person's full registration ends every login of theirs, so they own no project and no group"
	}
	return lead + ", and this person owns " + strings.Join(owned, " and ") + ": give each to another full member first"
}

// SetMemberKind registers the person email as a full or a restricted member, and answers them as
// the member routes do. Each call records the registration (people.registered_at), also when the
// person is that kind already and also when they have signed in already; a registration stands
// until RemoveRegistration. A person no people row holds gets one, which their first sign-in
// stamps, so an admin can register an email before its person signs in.
//
// It takes the address's passkey lock first (store.LockPasskeyAddress), the lock every writer of a
// new person's row takes before it creates the row, so a write and a first sign-in of one address
// take turns there. A change to restricted is refused with store.ErrRowSecurityNotReady while a
// request can still run without the row policies. It then takes, in the lock order every access
// write takes (the comment above LockGroupName), the person's machine-login approval lock, then the
// owner lock of each project they see as a full member (lockProjectsSeenAsFull). It shares the row
// of the row security switch (store.RequireRowSecurity) only after them: that lock gives tx a
// transaction id, and the feed's horizon reads every lock of the server while an older id is open.
// Then it takes their people row, as a lock wait (store.ExecLockWaitTag): an owner write holds that
// row for share (OwnerAllowed) through its whole transaction, whose own lock waits wait past the
// role's default. It is refused with a *MemberOwns, writing nothing, while they own a project or a
// group, read after the row's lock so a transfer to them that committed meanwhile is read. Each
// project they no longer see once restricted stays on the sessions tied to them as a project that
// they reached (accessrule.RecordReachedProjects), and where they lost one, the revocation of their
// machine logins is owed (store.RecordMachineLoginRevocation), as a removal from an access list
// owes it. The secrets broker gets a note of each change to restricted (noteLimited), a new
// restricted row's included. Every change of kind announces itself (store.AnnounceAccessChange), so
// each open socket resolves what its caller sees again. Its errors name the read or the write that
// failed and never the person (TestNoAccessErrorNamesAPerson).
func SetMemberKind(ctx context.Context, tx pgx.Tx, email string, kind model.MemberKind) (model.Member, error) {
	login, err := PersonPrincipal(email)
	if err != nil {
		return model.Member{}, err
	}
	if !slices.Contains(model.MemberKinds, kind) {
		return model.Member{}, fmt.Errorf("%w, not %q", ErrMemberKindInput, kind)
	}
	if err := store.LockPasskeyAddress(ctx, tx, login); err != nil {
		return model.Member{}, err
	}
	var seen []string
	if kind == model.MemberRestricted {
		if seen, err = lockRestrictedMemberWrite(ctx, tx, login); err != nil {
			return model.Member{}, err
		}
		if err := store.RequireRowSecurity(ctx, tx); err != nil {
			return model.Member{}, err
		}
	}
	// A new row holds the full kind until writeLockedMemberKind writes the kind asked for, so a new
	// restricted member is noted and announced as a full member made restricted is.
	if _, err := tx.Exec(ctx, `insert into people (email, member_kind) values ($1, 'full') on conflict (email) do nothing`, login); err != nil {
		return model.Member{}, fmt.Errorf("register a member: %w", err)
	}
	locked, err := store.ExecLockWaitTag(ctx, tx, `select 1 from people where email = $1 for update`, login)
	if err != nil {
		return model.Member{}, fmt.Errorf("lock a member's row: %w", err)
	}
	if locked.RowsAffected() == 0 {
		return model.Member{}, fmt.Errorf("lock a member's row: %w", pgx.ErrNoRows)
	}
	var previous string
	if err := tx.QueryRow(ctx, memberKindQuery, login).Scan(&previous); err != nil {
		return model.Member{}, fmt.Errorf("read a member's kind: %w", err)
	}
	member, err := writeLockedMemberKind(ctx, tx, login, model.MemberKind(previous), kind, seen)
	if err != nil {
		return model.Member{}, err
	}
	if _, err := tx.Exec(ctx, `update people set registered_at = now() where email = $1 and registered_at is null`, login); err != nil {
		return model.Member{}, fmt.Errorf("register a member: %w", err)
	}
	return member, nil
}

// RegistrationRemoval is what RemoveRegistration left: the person as the removal left them, whose
// kind is model.MemberNone where their row went with the registration, and, where the removal ended
// every login of an outside full member (LoginsEnded), the ids of the personal tokens it revoked.
type RegistrationRemoval struct {
	Member        model.Member
	LoginsEnded   bool
	RevokedTokens []string
}

// RemoveRegistration removes an admin's registration of the person email (SetMemberKind) for the
// admin by. A person with no people row, or no registration, is ErrMemberNotRegistered, and nothing
// changes.
//
// Where the caller names the email an outsider's (outside the Workspace under Google sign-in with a
// domain) and the registration is a full member's, every login of theirs ends: each browser session
// (store.RevokeBrowserSessionsIn) with their refresh token and confirmation, as a sign-in Membership
// ends; each personal token, revoked by by; their agents' machine logins, whose revocation is owed
// (store.RecordMachineLoginRevocation); and each unused enrollment link, withdrawn. Their row stays
// full, so they become no restricted member: an invited sign-in of theirs is refused
// (PrepareInvitedMember's ErrFullMemberStays), and only a new registration lets them in again. It is
// refused with a *MemberOwns (LoginsEnd), and changes nothing, while they own a project or a group.
//
// Every other removal leaves the kind a sign-in gives a person with no registration: restricted
// for an outsider, full for a colleague. A row no sign-in stamped (UnstampedSQL) goes with the
// registration; a row a sign-in stamped stays, so what the person wrote keeps its author, and takes
// that kind as SetMemberKind writes a kind. A removal that would leave a person who is no member at
// all as the owner of a project or a group is refused with a *MemberOwns, and changes nothing. Once
// no access list invites the person (InvitedSQL), their unused enrollment links are withdrawn
// (withdrawUninvitedLinks).
//
// It takes the address's passkey lock first (store.LockPasskeyAddress), then, for an outsider, their
// machine-login approvals lock, then their people row as a lock wait (store.ExecLockWaitTag), then
// their links lock and link rows: SetMemberKind's order. It reads what they own after the row's
// lock, so a transfer to them that committed meanwhile is read.
func RemoveRegistration(ctx context.Context, tx pgx.Tx, email string, outsider bool, by string) (RegistrationRemoval, error) {
	login, err := PersonPrincipal(email)
	if err != nil {
		return RegistrationRemoval{}, err
	}
	if err := store.LockPasskeyAddress(ctx, tx, login); err != nil {
		return RegistrationRemoval{}, err
	}
	if outsider {
		if err := store.LockMachineLoginApprovals(ctx, tx, login); err != nil {
			return RegistrationRemoval{}, err
		}
	}
	locked, err := store.ExecLockWaitTag(ctx, tx, `select 1 from people where email = $1 for update`, login)
	if err != nil {
		return RegistrationRemoval{}, fmt.Errorf("lock a member's row: %w", err)
	}
	if locked.RowsAffected() == 0 {
		return RegistrationRemoval{}, ErrMemberNotRegistered
	}
	var previous string
	var registered, unstamped bool
	if err := tx.QueryRow(ctx, `select member_kind, registered_at is not null, `+UnstampedSQL+` from people where email = $1`, login).
		Scan(&previous, &registered, &unstamped); err != nil {
		return RegistrationRemoval{}, fmt.Errorf("read a member's registration: %w", err)
	}
	if !registered {
		return RegistrationRemoval{}, ErrMemberNotRegistered
	}
	if outsider && model.MemberKind(previous) == model.MemberFull {
		return endOutsiderLogins(ctx, tx, login, by)
	}
	unregistered := model.MemberFull
	if outsider {
		unregistered = model.MemberRestricted
	}
	var removal RegistrationRemoval
	if unstamped {
		if err := refuseOwner(ctx, tx, login, false); err != nil {
			return RegistrationRemoval{}, err
		}
		if _, err := tx.Exec(ctx, `delete from people where email = $1`, login); err != nil {
			return RegistrationRemoval{}, fmt.Errorf("remove a registration: %w", err)
		}
		if err := store.AnnounceAccessChange(ctx, tx); err != nil {
			return RegistrationRemoval{}, err
		}
		removal.Member = model.Member{Email: login, MemberKind: string(model.MemberNone)}
	} else {
		if removal.Member, err = writeLockedMemberKind(ctx, tx, login, model.MemberKind(previous), unregistered, nil); err != nil {
			return RegistrationRemoval{}, err
		}
		if _, err := tx.Exec(ctx, `update people set registered_at = null where email = $1`, login); err != nil {
			return RegistrationRemoval{}, fmt.Errorf("remove a registration: %w", err)
		}
	}
	if err := withdrawUninvitedLinks(ctx, tx, login); err != nil {
		return RegistrationRemoval{}, err
	}
	return removal, nil
}

// endOutsiderLogins removes the full registration of login, an outsider whose row RemoveRegistration
// locked, and ends every login of theirs; the row stays full.
func endOutsiderLogins(ctx context.Context, tx pgx.Tx, login, by string) (RegistrationRemoval, error) {
	if err := refuseOwner(ctx, tx, login, true); err != nil {
		return RegistrationRemoval{}, err
	}
	if err := store.RevokeBrowserSessionsIn(ctx, tx, login); err != nil {
		return RegistrationRemoval{}, fmt.Errorf("end the sessions of a removed registration: %w", err)
	}
	if _, err := tx.Exec(ctx, `update people set registered_at = null, refresh_token = null, confirmed_at = null where email = $1`, login); err != nil {
		return RegistrationRemoval{}, fmt.Errorf("remove a registration: %w", err)
	}
	removal := RegistrationRemoval{Member: model.Member{Email: login, MemberKind: string(model.MemberFull)}, LoginsEnded: true}
	if err := store.AsOwner(ctx, tx, store.OwnerEndsARegistrationsLogins, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			with writing as (
				update agent_tokens
				set revoked_at = now(), revoked_by = $2
				where owner = $1 and revoked_at is null
				returning id
			), reading as (
				update agent_read_tokens
				set revoked_at = now(), revoked_by = $2
				where owner = $1 and revoked_at is null
				returning id
			)
			select id::text from writing union all select id::text from reading order by 1
		`, login, by)
		if err != nil {
			return err
		}
		removal.RevokedTokens, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return RegistrationRemoval{}, fmt.Errorf("revoke the personal tokens of a removed registration: %w", err)
	}
	if err := store.RecordMachineLoginRevocation(ctx, tx, login); err != nil {
		return RegistrationRemoval{}, err
	}
	if err := store.LockPasskeyLinks(ctx, tx, login); err != nil {
		return RegistrationRemoval{}, err
	}
	unused := `email = $1 and used_at is null and not withdrawn`
	if err := store.ExecLockWait(ctx, tx, `select 1 from passkey_links where `+unused+` for update`, login); err != nil {
		return RegistrationRemoval{}, fmt.Errorf("lock unused enrollment links: %w", err)
	}
	if _, err := tx.Exec(ctx, `update passkey_links set withdrawn = true where `+unused, login); err != nil {
		return RegistrationRemoval{}, fmt.Errorf("withdraw unused enrollment links: %w", err)
	}
	return removal, store.AnnounceAccessChange(ctx, tx)
}

// refuseOwner refuses, with a *MemberOwns, a write that leaves login no member, or a member whose
// every login ended (loginsEnd), while they own a project or a group.
func refuseOwner(ctx context.Context, tx pgx.Tx, login string, loginsEnd bool) error {
	owned, err := readOwned(ctx, tx, login)
	if err != nil {
		return err
	}
	if len(owned.Projects) > 0 || len(owned.Groups) > 0 {
		owned.LoginsEnd = loginsEnd
		return &owned
	}
	return nil
}

func readOwned(ctx context.Context, tx pgx.Tx, login string) (MemberOwns, error) {
	var owned MemberOwns
	if err := tx.QueryRow(ctx, `
		select array(select key from projects where owner = $1 order by key collate "C"),
			array(select name from access_groups where owner = $1 order by name collate "C")
	`, login).Scan(&owned.Projects, &owned.Groups); err != nil {
		return MemberOwns{}, fmt.Errorf("read the projects and groups a member owns: %w", err)
	}
	return owned, nil
}

func lockRestrictedMemberWrite(ctx context.Context, tx pgx.Tx, login string) ([]string, error) {
	if err := store.LockMachineLoginApprovals(ctx, tx, login); err != nil {
		return nil, err
	}
	return lockProjectsSeenAsFull(ctx, tx, login)
}

func writeLockedMemberKind(ctx context.Context, tx pgx.Tx, login string, previous, kind model.MemberKind, seen []string) (model.Member, error) {
	answer := model.Member{Email: login, MemberKind: string(kind)}
	if previous == kind {
		return answer, nil
	}
	if kind == model.MemberRestricted {
		owned, err := readOwned(ctx, tx, login)
		if err != nil {
			return model.Member{}, err
		}
		if len(owned.Projects) > 0 || len(owned.Groups) > 0 {
			return model.Member{}, &owned
		}
	}
	if _, err := tx.Exec(ctx, `update people set member_kind = $2 where email = $1`, login, string(kind)); err != nil {
		return model.Member{}, fmt.Errorf("write a member's kind: %w", err)
	}
	if kind == model.MemberRestricted {
		if err := noteLimited(ctx, tx, login); err != nil {
			return model.Member{}, err
		}
	}
	if len(seen) > 0 {
		if err := accessrule.RecordReachedProjects(ctx, tx, seen, []string{login}); err != nil {
			return model.Member{}, err
		}
		var lost bool
		if err := tx.QueryRow(ctx, `
			select exists (select 1 from projects p where p.key = any($2) and not coalesce(`+
			accessrule.PersonSeesProjectSQL("$1", "'restricted'", "p")+`, false))
		`, login, seen).Scan(&lost); err != nil {
			return model.Member{}, fmt.Errorf("read whether a member made restricted lost a project: %w", err)
		}
		if lost {
			if err := store.RecordMachineLoginRevocation(ctx, tx, login); err != nil {
				return model.Member{}, err
			}
		}
	}
	if err := store.AnnounceAccessChange(ctx, tx); err != nil {
		return model.Member{}, err
	}
	return answer, nil
}

// lockProjectsSeenAsFull answers every project login sees as a full member
// (accessrule.PersonSeesProjectSQL), the projects a change of their kind can take from them, each held
// under its owner lock: it reads them, takes their locks (store.LockOwnersAndRead, in the order every
// writer takes several), and reads again which of them the person sees once the locks are held, so
// a change of a project's list or visibility that committed meanwhile is read.
func lockProjectsSeenAsFull(ctx context.Context, tx pgx.Tx, login string) ([]string, error) {
	seenSQL := `select p.key from projects p where coalesce(` + accessrule.PersonSeesProjectSQL("$1", "'full'", "p") + `, false)`
	rows, err := tx.Query(ctx, seenSQL, login)
	if err != nil {
		return nil, fmt.Errorf("read the projects a member sees: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects a member sees: %w", err)
	}
	if len(keys) == 0 {
		return nil, nil
	}
	owners := make([]store.Owner, len(keys))
	for i, key := range keys {
		owners[i] = store.ProjectOwner(key)
	}
	var seen []string
	if err := store.LockOwnersAndRead(ctx, tx, owners, `select array(`+seenSQL+` and p.key = any($2) order by p.key collate "C")`,
		[]any{login, keys}, &seen); err != nil {
		return nil, err
	}
	return seen, nil
}
