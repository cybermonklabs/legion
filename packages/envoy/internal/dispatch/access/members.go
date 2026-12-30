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
	ErrMemberKindInput = errors.New("a member is full or restricted")
	ErrMemberNotFound  = errors.New("nobody has signed in with this email")
	ErrMemberOwns      = errors.New("a restricted member owns no project and no group")
)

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
}

func (e *MemberOwns) Unwrap() error { return ErrMemberOwns }

func (e *MemberOwns) Error() string { return e.Message(nil) }

// Message is the refusal in words a caller reads, naming each project sees answers true for and
// counting the rest, so it names no project the caller may not see; a nil sees names every one.
// Groups are named in full: a group belongs to no project.
func (e *MemberOwns) Message(sees func(project string) bool) string {
	var owned []string
	shown := slices.DeleteFunc(slices.Clone(e.Projects), func(key string) bool { return sees != nil && !sees(key) })
	if len(shown) > 0 {
		owned = append(owned, "the projects "+strings.Join(shown, ", "))
	}
	switch hidden := len(e.Projects) - len(shown); {
	case hidden == 1:
		owned = append(owned, "1 project you do not see")
	case hidden > 1:
		owned = append(owned, fmt.Sprintf("%d projects you do not see", hidden))
	}
	if len(e.Groups) > 0 {
		owned = append(owned, "the groups "+strings.Join(e.Groups, ", "))
	}
	return "a restricted member owns no project and no group, and this person owns " + strings.Join(owned, " and ") +
		": give each to another full member first"
}

// SetMemberKind makes the person email a full or a restricted member, and answers them as the
// member routes do. A person no people row holds, one who has never signed in, is ErrMemberNotFound:
// a person's first sign-in makes their row. A person who is that kind already is answered as they
// are, and nothing is written.
//
// A change to restricted is refused with store.ErrRowSecurityNotReady while a request can still run
// without the row policies. It takes store.LockRestriction first. Then it takes, in the lock order every
// access write takes (the comment above LockGroupName), the person's machine-login approval lock, then the
// owner lock of each project they see as a full member (lockProjectsSeenAsFull), then the row of the row
// security switch (SetVisibility says why after them), then their people row. It is refused with a
// *MemberOwns, writing nothing, while they own a project or a group, read after the row's lock so a
// transfer to them that committed meanwhile is read (OwnerAllowed holds that row for share). Each
// project they no longer see once restricted stays, on every session tied to them, a project it
// reached (recordReachedProjects), and where they lost one, the revocation of their machine
// logins is owed (store.RecordMachineLoginRevocation), as a removal from an access list owes it.
// It reads the person's projects under store.OwnerManagesProjectAccess, so one that tx's viewer does
// not see counts too.
// Every change announces itself (store.AnnounceAccessChange), so each open socket resolves what its
// caller sees again. Its errors name the read or the write that failed and never the person
// (TestNoAccessErrorNamesAPerson).
func SetMemberKind(ctx context.Context, tx pgx.Tx, email string, kind model.MemberKind) (model.Member, error) {
	login, err := PersonPrincipal(email)
	if err != nil {
		return model.Member{}, err
	}
	if !slices.Contains(model.MemberKinds, kind) {
		return model.Member{}, fmt.Errorf("%w, not %q", ErrMemberKindInput, kind)
	}
	var seen []string
	if kind == model.MemberRestricted {
		if err := store.LockRestriction(ctx, tx); err != nil {
			return model.Member{}, err
		}
		if err := store.LockMachineLoginApprovals(ctx, tx, login); err != nil {
			return model.Member{}, err
		}
		if err := store.AsOwner(ctx, tx, store.OwnerManagesProjectAccess, func(tx pgx.Tx) error {
			var err error
			seen, err = lockProjectsSeenAsFull(ctx, tx, login)
			return err
		}); err != nil {
			return model.Member{}, err
		}
		if err := store.RequireRowSecurity(ctx, tx); err != nil {
			return model.Member{}, err
		}
	}
	var previous string
	err = tx.QueryRow(ctx, `select member_kind from people where email = $1 for update`, login).Scan(&previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Member{}, ErrMemberNotFound
	}
	if err != nil {
		return model.Member{}, fmt.Errorf("lock a member's row: %w", err)
	}
	answer := model.Member{Email: login, MemberKind: string(kind)}
	if model.MemberKind(previous) == kind {
		return answer, nil
	}
	if kind == model.MemberRestricted {
		var owned MemberOwns
		if err := store.AsOwner(ctx, tx, store.OwnerManagesProjectAccess, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				select array(select key from projects where owner = $1 order by key collate "C"),
					array(select name from access_groups where owner = $1 order by name collate "C")
			`, login).Scan(&owned.Projects, &owned.Groups)
		}); err != nil {
			return model.Member{}, fmt.Errorf("read the projects and groups a member owns: %w", err)
		}
		if len(owned.Projects) > 0 || len(owned.Groups) > 0 {
			return model.Member{}, &owned
		}
	}
	if _, err := tx.Exec(ctx, `update people set member_kind = $2 where email = $1`, login, string(kind)); err != nil {
		return model.Member{}, fmt.Errorf("write a member's kind: %w", err)
	}
	if len(seen) > 0 {
		var lost bool
		if err := store.AsOwner(ctx, tx, store.OwnerManagesProjectAccess, func(tx pgx.Tx) error {
			if err := recordReachedProjects(ctx, tx, seen, []string{login}); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `
				select exists (select 1 from projects p where p.key = any($2) and not coalesce(`+
				accessrule.PersonSeesProjectSQL("$1", "'restricted'", "p")+`, false))
			`, login, seen).Scan(&lost); err != nil {
				return fmt.Errorf("read whether a member made restricted lost a project: %w", err)
			}
			return nil
		}); err != nil {
			return model.Member{}, err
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
