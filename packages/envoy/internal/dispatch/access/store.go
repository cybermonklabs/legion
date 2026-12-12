package access

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/principal"
)

// The refusals of the reads and writes below. Each is wrapped with what it names, so a caller
// matches it with errors.Is and shows its text.
var (
	ErrProjectNotFound    = errors.New("no project has this key")
	ErrGroupNotFound      = errors.New("no group has this name")
	ErrOwnerNotAllowed    = errors.New("an owner is a full member who has signed in")
	ErrMemberOwns         = errors.New("a limited member cannot own projects or groups")
	ErrPrincipalInput     = errors.New("a person is named by their email, and a group by its name")
	ErrVisibilityInput    = errors.New("a project is public or private")
	ErrListFull           = fmt.Errorf("an access list names at most %d people and groups", MaxPrincipals)
	ErrGroupFull          = fmt.Errorf("a group holds at most %d members", MaxGroupMembers)
	ErrSlackChannelInput  = errors.New("a Slack channel is named by its id, such as C0123456789")
	ErrSlackChannelsFull  = fmt.Errorf("a project names at most %d Slack channels", MaxSlackChannels)
	ErrGroupsPerOwnerFull = fmt.Errorf("an owner holds at most %d groups", model.MaxGroupsPerOwner)
	ErrSlackChannelShared = errors.New("a Slack channel belongs to one closing or private project")
	ErrNotRegistered      = errors.New("no admin's registration stands for this person")
)

// The bounds of an access list and of a group.
const (
	MaxPrincipals   = 500
	MaxGroupMembers = 1000
)

// The two kinds of principal an access list names.
const (
	PrincipalPerson = "person"
	PrincipalGroup  = "group"
)

// groupName is the form of a group's name, which access_groups' own check repeats.
var groupName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidGroupName reports whether name is the name of a group: lowercase letters, digits, dots,
// underscores and dashes, starting with a letter or digit, at most 63 long.
func ValidGroupName(name string) bool { return groupName.MatchString(name) }

// PersonPrincipal is the stored form of a person an access list or a group names: the email as
// typed, in its stored form (model.CanonicalLogin), refused as ErrPrincipalInput when it is not a
// person's email as Dispatch stores one (principal.CheckPersonLogin): no email, a control or bidi
// character, or a capital beyond A-Z, which names nobody who could sign in.
func PersonPrincipal(email string) (string, error) {
	login := model.CanonicalLogin(email)
	if err := principal.CheckPersonLogin(login); err != nil {
		return "", fmt.Errorf("%w: %w", ErrPrincipalInput, err)
	}
	return login, nil
}

// GroupPrincipal trims a group's name and refuses an invalid name as ErrPrincipalInput.
func GroupPrincipal(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !ValidGroupName(name) {
		return "", fmt.Errorf("%w: %q is no group name", ErrPrincipalInput, name)
	}
	return name, nil
}

// MemberOwns describes the projects and groups that prevent a member from becoming limited.
type MemberOwns struct {
	Projects []string
	Groups   []string
}

func (e *MemberOwns) Unwrap() error { return ErrMemberOwns }

func (e *MemberOwns) Error() string { return e.Message(nil, true) }

// Message describes the conflict without naming projects or groups the caller cannot list.
// A nil sees function names every project.
func (e *MemberOwns) Message(sees func(string) bool, listsGroups bool) string {
	var projects []string
	for _, key := range e.Projects {
		if sees == nil || sees(key) {
			projects = append(projects, key)
		}
	}
	var owned []string
	if len(projects) > 0 {
		owned = append(owned, "projects: "+strings.Join(projects, ", "))
	}
	if hidden := len(e.Projects) - len(projects); hidden > 0 {
		noun := "projects"
		if hidden == 1 {
			noun = "project"
		}
		owned = append(owned, fmt.Sprintf("%d %s you cannot see", hidden, noun))
	}
	if len(e.Groups) > 0 {
		switch {
		case listsGroups:
			owned = append(owned, "groups: "+strings.Join(e.Groups, ", "))
		case len(e.Groups) == 1:
			owned = append(owned, "1 group you cannot list")
		default:
			owned = append(owned, fmt.Sprintf("%d groups you cannot list", len(e.Groups)))
		}
	}
	return "Cannot make this member limited. They own " + strings.Join(owned, " and ") +
		". Give these projects or groups to another full member first."
}

// SetMemberKind registers an email or changes its membership. Every call records the registration
// (people.registered_at, kept where one stands), which invites the person to sign in from outside
// the Workspace under Google sign-in with a domain (Invited): a new row, a change of kind, a call
// naming the kind the row holds, and a call on a signed-in row. It reports whether it wrote a row:
// a call that finds the kind the same and the registration standing writes nothing. Registering an
// already-limited owner at that kind keeps their ownership; changing a full owner to limited is
// refused. The transaction must see all projects, not only the acting admin's. A change of a
// person's kind, and a new person registered limited, writes limited-members to bucket before the
// transaction commits.
func SetMemberKind(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, email string, kind model.MemberKind) (model.Member, bool, error) {
	login, err := PersonPrincipal(email)
	if err != nil {
		return model.Member{}, false, err
	}
	if kind != model.MemberFull && kind != model.MemberRestricted {
		return model.Member{}, false, ErrMemberKindInput
	}
	var publicProjects []string
	if kind == model.MemberRestricted {
		if publicProjects, err = lockForDowngrade(ctx, tx, login); err != nil {
			return model.Member{}, false, err
		}
	}
	answer := model.Member{Email: login, MemberKind: MemberKindLabel(kind)}
	inserted, err := tx.Exec(ctx, `
		insert into people (email, member_kind, signed_in_at, registered_at) values ($1, $2, null, now())
		on conflict (email) do nothing
	`, login, kind)
	if err != nil {
		return model.Member{}, false, fmt.Errorf("register a member: %w", err)
	}
	if inserted.RowsAffected() == 0 {
		var previous model.MemberKind
		var registered bool
		if err := tx.QueryRow(ctx, `select member_kind, registered_at is not null, `+store.PersonSignedInFilterSQL+`,
			(select count(*) from passkeys where email = $1)
			from people where email = $1 for update`, login).Scan(&previous, &registered, &answer.SignedIn, &answer.Passkeys); err != nil {
			return model.Member{}, false, fmt.Errorf("lock a member's row: %w", err)
		}
		if kind == model.MemberRestricted && previous != kind {
			if err := refuseOwner(ctx, tx, login); err != nil {
				return model.Member{}, false, err
			}
		}
		if previous == kind && registered {
			return answer, false, nil
		}
		if _, err := tx.Exec(ctx, `update people set member_kind = $2, registered_at = coalesce(registered_at, now()) where email = $1`, login, kind); err != nil {
			return model.Member{}, false, fmt.Errorf("register a member: %w", err)
		}
		if previous == kind {
			// The registration alone is new, which changes what no one sees.
			return answer, true, nil
		}
		if err := kindChanged(ctx, tx, bucket, login, kind, publicProjects); err != nil {
			return model.Member{}, false, err
		}
	} else if kind == model.MemberRestricted {
		if err := bucket.rewrite(ctx, tx, bucketChange{limited: true}); err != nil {
			return model.Member{}, false, err
		}
	}
	if err := store.AnnounceAccessChange(ctx, tx); err != nil {
		return model.Member{}, false, err
	}
	return answer, true, nil
}

// RemoveRegistration removes an admin's registration of email: it is what an admin's DELETE of a
// member writes. A row no sign-in stamped goes. A signed-in row stays, with no registration and the
// member kind named by kind, the one a sign-in gives with no registration, written as SetMemberKind
// writes a change of kind. It takes its locks in the order every access write takes them, as
// SetMemberKind's restricting write does (lockForDowngrade), then email's row for update, and
// decides from the locked row: no row, or a row with no registration, is ErrNotRegistered. When
// what it leaves is no full member, a deleted row or a limited one, and email owns a project or a
// group, it refuses with a *MemberOwns, which matches ErrMemberOwns. Every refusal changes nothing.
// Each change of who is limited writes limited-members to bucket before the transaction commits.
// The transaction must see all projects, not only the acting admin's.
func RemoveRegistration(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, email string, kind model.MemberKind) error {
	login, err := PersonPrincipal(email)
	if err != nil {
		return err
	}
	if kind != model.MemberFull && kind != model.MemberRestricted {
		return ErrMemberKindInput
	}
	publicProjects, err := lockForDowngrade(ctx, tx, login)
	if err != nil {
		return err
	}
	var previous model.MemberKind
	var registered, signedIn bool
	err = tx.QueryRow(ctx, `select member_kind, registered_at is not null, `+store.PersonSignedInFilterSQL+` from people where email = $1 for update`, login).Scan(&previous, &registered, &signedIn)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotRegistered
	}
	if err != nil {
		return fmt.Errorf("lock a member's row: %w", err)
	}
	if !registered {
		return ErrNotRegistered
	}
	if !signedIn || kind == model.MemberRestricted {
		if err := refuseOwner(ctx, tx, login); err != nil {
			return err
		}
	}
	if !signedIn {
		if _, err := tx.Exec(ctx, `delete from people where email = $1`, login); err != nil {
			return fmt.Errorf("delete a registered member no sign-in stamped: %w", err)
		}
		if previous == model.MemberRestricted {
			if err := bucket.rewrite(ctx, tx, bucketChange{limited: true}); err != nil {
				return err
			}
		}
		return store.AnnounceAccessChange(ctx, tx)
	}
	if _, err := tx.Exec(ctx, `update people set member_kind = $2, registered_at = null where email = $1`, login, kind); err != nil {
		return fmt.Errorf("remove a member's registration: %w", err)
	}
	if previous == kind {
		// The registration alone went, which changes what no one sees.
		return nil
	}
	if err := kindChanged(ctx, tx, bucket, login, kind, publicProjects); err != nil {
		return err
	}
	return store.AnnounceAccessChange(ctx, tx)
}

// lockForDowngrade takes the locks a write that may make login a limited member takes before
// login's people row, in the order every access write takes them: login's machine-login approval
// lock, then the owner locks of the public projects and the projects login owns
// (lockDowngradeProjects). It answers the public projects, which the downgrade can take away.
func lockForDowngrade(ctx context.Context, tx pgx.Tx, login string) ([]string, error) {
	if err := store.LockMachineLoginApprovals(ctx, tx, login); err != nil {
		return nil, err
	}
	return lockDowngradeProjects(ctx, tx, login)
}

// refuseOwner answers a *MemberOwns naming the projects and groups login owns, nil when it owns
// none, read after login's row lock in a fresh snapshot: a grant may have committed while the
// write waited, one for a project outside its lock set included.
func refuseOwner(ctx context.Context, tx pgx.Tx, login string) error {
	var owned MemberOwns
	if err := tx.QueryRow(ctx, `
		select array(select key from projects where owner = $1 order by key),
			array(select name from access_groups where owner = $1 order by name)
	`, login).Scan(&owned.Projects, &owned.Groups); err != nil {
		return fmt.Errorf("read a member's projects and groups: %w", err)
	}
	if len(owned.Projects) > 0 || len(owned.Groups) > 0 {
		return &owned
	}
	return nil
}

// kindChanged writes what a change of login's member kind to kind changes beside the row, which the
// caller wrote under its row lock, taken after lockForDowngrade's locks where kind is the limited
// one. One of the two kinds is the limited one, so every change of a kind changes limited-members,
// which it writes to bucket before recordDowngradeLosses, whose store.RecordReachedProjects takes
// the last advisory lock of the write. A change to limited records each of public, the public
// projects the caller locked, that login no longer sees.
func kindChanged(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, login string, kind model.MemberKind, public []string) error {
	if err := bucket.rewrite(ctx, tx, bucketChange{limited: true}); err != nil {
		return err
	}
	if kind != model.MemberRestricted {
		return nil
	}
	return recordDowngradeLosses(ctx, tx, login, kind, public)
}

// recordDowngradeLosses records projects the member no longer sees and revokes machine logins
// if the downgrade took any project away.
func recordDowngradeLosses(ctx context.Context, tx pgx.Tx, login string, kind model.MemberKind, public []string) error {
	if len(public) == 0 {
		return nil
	}
	// This also takes the session-owner lock. A group removal that got that lock
	// first committed before we read its membership; one that gets it later
	// sees the new kind when recording its own effects.
	if err := store.RecordReachedProjects(ctx, tx, public, []string{login}); err != nil {
		return err
	}
	var lost bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from projects p where p.key = any($2)
		and not coalesce(`+store.PersonSeesProjectSQL("$1", "$3", "p")+`, false))`, login, public, kind).Scan(&lost); err != nil {
		return fmt.Errorf("read whether a limited member lost a project: %w", err)
	}
	if lost {
		return store.RecordMachineLoginRevocation(ctx, tx, login)
	}
	return nil
}

// lockDowngradeProjects takes the owner locks of public projects and projects the member owns.
// The later ownership check uses the people row lock, not this list, to serialize with grants.
// The returned public projects are the locked projects the downgrade can take away.
func lockDowngradeProjects(ctx context.Context, tx pgx.Tx, login string) ([]string, error) {
	rows, err := tx.Query(ctx, `select key from projects where visibility = 'public' or owner = $1`, login)
	if err != nil {
		return nil, fmt.Errorf("read projects to lock before a member kind change: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read projects to lock before a member kind change: %w", err)
	}
	if len(keys) == 0 {
		return nil, nil
	}
	owners := make([]store.Owner, len(keys))
	for i, key := range keys {
		owners[i] = store.ProjectOwner(key)
	}
	var public []string
	if err := store.LockOwnersAndRead(ctx, tx, owners, `
		select array(select key from projects where key = any($1) and visibility = 'public')
	`, []any{keys}, &public); err != nil {
		return nil, err
	}
	return public, nil
}

// The lock order every access write takes, so no two of them wait on each other in a cycle: the
// machine-login approval lock of the person a removal takes off the list
// (store.LockMachineLoginApprovals), then a group's name (LockGroupName), then the project's owner
// lock (store.LockOwner), then the people rows. Grants take the prospective owner's row for share.
// Removals take the people who lose their last grant for share, even if they are full members.
// A downgrade takes no group lock and locks its member's row for update, and so do an invited
// sign-in (PrepareInvitedMember) and the removal of a registration (RemoveRegistration), which take
// its locks (lockForDowngrade) whether or not the locked row then changes a kind. Each either
// commits before a grant or removal checks the kind, or waits for that write to commit. A removal
// waits on approval locks before taking group or project locks, so an approval waiting on the
// broker holds up no project write.
// It waits only for people that a preliminary read identifies as owing a revocation. The write
// reads again under the project lock. If it finds another person owes a revocation, it takes that
// person's approval lock without waiting (store.RecordMachineLoginRevocation) or refuses the write.
// A group write locks the group name before locking the projects whose lists it changes.
// Project list writes that name a group take those locks in the same order.
// A write that writes the bucket envoy_private_projects takes the bucket's lock (bucketLockSQL)
// after all of these and before store.RecordReachedProjects' locks, the last any of them takes.

// LockGroupName takes, for the rest of tx, the lock that orders every write of group name.
func LockGroupName(ctx context.Context, tx pgx.Tx, name string) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('access_group:' || $1, 0))`, name); err != nil {
		return fmt.Errorf("lock group %s: %w", name, err)
	}
	return nil
}

// LockForAccessWrite takes, in the order above, the locks a write of project key's access takes:
// the approval lock of removed, the person the write takes off the list (empty for any other
// write), where a read that takes no lock finds the removal owes the revocation of their machine
// logins (removalPeople), then the group's name when the write names a group (empty when it names
// none), then the project's owner lock, the advisory lock every writer of a project takes
// (store.LockOwner), and never a row lock on projects (TestNoForUpdateOnOwnerTables). It answers
// the project's owner as tx reads it in the statement after that lock, nil for a project with
// none, and ErrProjectNotFound for an unknown key. AddPrincipal and RemovePrincipal of a group are
// sound only after it. The record of a removal's machine-login revocation
// (store.RecordMachineLoginRevocation) takes removed's approval lock itself, at once where this
// took it, so the removal decides by its own reads under the project's lock whether it owes.
func LockForAccessWrite(ctx context.Context, tx pgx.Tx, key, group, removed string) (*string, error) {
	if removed != "" {
		people, err := removalPeople(ctx, tx, key, PrincipalPerson, removed, nil, false)
		if err != nil {
			return nil, err
		}
		if len(people) != 0 {
			if err := store.LockMachineLoginApprovals(ctx, tx, removed); err != nil {
				return nil, err
			}
		}
	}
	if group != "" {
		if err := LockGroupName(ctx, tx, group); err != nil {
			return nil, err
		}
	}
	if err := lockProject(ctx, tx, key); err != nil {
		return nil, err
	}
	return ReadOwner(ctx, tx, key)
}

// removalPeople reads the limited members who lose at least one project when this grant is
// removed. An empty project means every project listing the grant. For a group, kept lists the
// members who stay in it. A project owner or a person with another grant keeps access.
//
// A preliminary read needs no locks. The write repeats the read with lockPeople after taking
// the project locks. Materialize the locked rows before filtering by kind, so a full member
// who could be downgraded is locked too.
func removalPeople(ctx context.Context, q Querier, project, kind, name string, kept []string, lockPeople bool) ([]string, error) {
	lock := ""
	if lockPeople {
		lock = ` for share of people`
	}
	rows, err := q.Query(ctx, `
		with listed as (
			select project_key, principal from project_access
			where principal_kind = $2 and principal = $3
				and ($1 = '' or project_key = $1)
		), removed as (
			select project_key, principal as email from listed where $2 = 'person'
			union all
			select listed.project_key, member.person from listed
			join access_group_members member on member.group_name = listed.principal
			where $2 = 'group' and ($4::text[] is null or member.person <> all($4))
		), leaving as materialized (
			select people.email, people.member_kind from people
			where people.email in (
				select removed.email from removed
				join projects p on p.key = removed.project_key
				where p.owner is distinct from removed.email
					and not exists (
						select 1 from project_access other
						where other.project_key = p.key
							and (other.principal_kind, other.principal) <> ($2, $3)
							and (
								(other.principal_kind = 'person' and other.principal = removed.email)
								or (other.principal_kind = 'group' and exists (
									select 1 from access_group_members member
									where member.group_name = other.principal and member.person = removed.email
								))
							)
					)
			)
			order by people.email collate "C"`+lock+`
		)
		select email from leaving where member_kind = $5 order by email collate "C"
	`, project, kind, name, kept, model.MemberRestricted)
	if err == nil {
		var people []string
		people, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err == nil {
			return people, nil
		}
	}
	location := "project " + project
	if project == "" {
		location = "every project that lists it"
	}
	if kind == PrincipalGroup {
		return nil, fmt.Errorf("read machine-login revocations for removal of a grant through group %s on %s: %w", name, location, err)
	}
	// A person grant's name is an email, so do not include it.
	return nil, fmt.Errorf("read machine-login revocations for removal of a person grant on %s: %w", location, err)
}

// LockGroupRemovalApprovals takes approval locks in login order before the group-name lock.
// The caller must first check ownership. A group-wide removal must pass a transaction that
// can read hidden projects, because another owner's private list can name the group.
func LockGroupRemovalApprovals(ctx context.Context, tx pgx.Tx, name, project string, kept []string) error {
	if kept != nil {
		var err error
		kept, err = canonicalGroupMembers(kept)
		if err != nil {
			// Let PutGroup report invalid input after its ownership checks.
			return nil
		}
	}
	people, err := removalPeople(ctx, tx, project, PrincipalGroup, name, kept, false)
	if err != nil {
		return err
	}
	for _, person := range people {
		if err := store.LockMachineLoginApprovals(ctx, tx, person); err != nil {
			return err
		}
	}
	return nil
}

// recordRemovalRevocations records one person-wide debt per limited member who lost a project.
// If the preliminary read missed someone, the record takes their approval lock without waiting.
func recordRemovalRevocations(ctx context.Context, tx pgx.Tx, people []string) error {
	for _, person := range people {
		if err := store.RecordMachineLoginRevocation(ctx, tx, person); err != nil {
			return err
		}
	}
	return nil
}

// ReadOwner answers project key's owner as q reads it, nil for a project with none, and
// ErrProjectNotFound for an unknown key, taking no lock. LockForAccessWrite reads it again under
// the project's owner lock. Write routes read it first to refuse non-owners without taking a lock.
func ReadOwner(ctx context.Context, q Querier, key string) (*string, error) {
	var owner *string
	err := q.QueryRow(ctx, `select owner from projects where key = $1`, key).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	if err != nil {
		return nil, fmt.Errorf("read the owner of project %s: %w", key, err)
	}
	return owner, nil
}

// ReadGroupOwner reads a group's owner without taking a lock. A missing group is ErrGroupNotFound.
func ReadGroupOwner(ctx context.Context, q Querier, name string) (string, error) {
	var owner string
	err := q.QueryRow(ctx, `select owner from access_groups where name = $1`, name).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: %s", ErrGroupNotFound, name)
	}
	if err != nil {
		return "", fmt.Errorf("read the owner of group %s: %w", name, err)
	}
	return owner, nil
}

// lockProject takes project key's owner lock for the rest of tx; taking it again in tx returns at
// once. The read it guards is a statement of its own after it (store.LockOwner). Its failure is
// the store's, which names the project ("lock project <key>: …"), so it is not wrapped again.
func lockProject(ctx context.Context, tx pgx.Tx, key string) error {
	return store.LockOwner(ctx, tx, store.ProjectOwner(key))
}

// ReadProject answers who may see project key and who changes that, as viewer reads it: viewer is
// the visibility argument every read binds (refs.VisibilityArg), and a project it does not see
// answers ErrProjectNotFound, exactly as a key no project holds.
func ReadProject(ctx context.Context, q Querier, key string, viewer any) (model.ProjectAccess, error) {
	return readProject(ctx, q, key, `p.key = $1 and `+ProjectClause("p.key", "$2"), key, viewer)
}

// ReadVisibleProject reads the access list on the request pool. Row security makes a hidden
// project indistinguishable from a missing one.
func ReadVisibleProject(ctx context.Context, pool *store.Pool, key string) (model.ProjectAccess, error) {
	if !pool.IsRequest() {
		return model.ProjectAccess{}, errors.New("read visible project access: a request pool is required")
	}
	return readProjectWritten(ctx, pool, key)
}

// readProjectWritten is ReadProject for an access write's own answer: it runs inside the write,
// after the owner's check under the project's lock, and answers what the write left whoever may
// see the project now, so a writer who gave the project away is still told what they wrote.
func readProjectWritten(ctx context.Context, q Querier, key string) (model.ProjectAccess, error) {
	return readProject(ctx, q, key, `p.key = $1`, key)
}

// readProject reads the access of the one project where names, with args, or ErrProjectNotFound.
func readProject(ctx context.Context, q Querier, key, where string, args ...any) (model.ProjectAccess, error) {
	var access model.ProjectAccess
	err := q.QueryRow(ctx, `
		select p.key, coalesce(p.owner, ''), p.visibility,
			array(select principal from project_access where project_key = p.key and principal_kind = 'person' order by principal collate "C"),
			array(select principal from project_access where project_key = p.key and principal_kind = 'group' order by principal collate "C"),
			p.slack_channels, p.slack_channels_changed_at,
			array(select listed.principal from project_access listed
				where listed.project_key = p.key and listed.principal_kind = 'person'
					and not `+store.PersonSignedInSQL("listed.principal")+`
				order by listed.principal collate "C"),
			p.closing_since
		from projects p
		where `+where, args...).Scan(&access.Project, &access.Owner, &access.Visibility, &access.People, &access.Groups,
		&access.SlackChannels, &access.SlackChannelsChangedAt, &access.NotSignedIn, &access.ClosingSince)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.ProjectAccess{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	if err != nil {
		return model.ProjectAccess{}, fmt.Errorf("read the access of project %s: %w", key, err)
	}
	access.Passkeys, err = store.CountsByEmail(ctx, q, access.People)
	if err != nil {
		return model.ProjectAccess{}, err
	}
	return access, nil
}

// OwnerAllowed returns the canonical login of a signed-in full member and holds a share lock
// on their people row until the caller's transaction ends. A grant must keep this lock until
// it commits so it cannot give ownership to a person who has become limited.
func OwnerAllowed(ctx context.Context, q Querier, owner string) (string, error) {
	login := model.CanonicalLogin(owner)
	allowed, err := store.SignedInFullMember(ctx, q, login)
	if err != nil {
		return "", fmt.Errorf("read whether a person may own a project or group: %w", err)
	}
	if !allowed {
		return "", OwnerNotAllowed(login)
	}
	return login, nil
}

// SetOwner gives project key to owner, a full member who has signed in, at any time, whoever owned
// it before. It appends project.access_changed in tx, whose principal is the person the project was
// taken from, when that is another: a reader that held the project's rows through its ownership
// alone learns from it that it no longer reads them. Where that person no longer sees the project,
// every session tied to them keeps it as a project it reached (store.RecordReachedProjects). A
// project its owner already owns is answered as it is, and nothing is written: no event, no record.
// It writes to bucket, before the transaction commits, the project's key when the project is closing
// or private, and limited-members when the old or the new owner is a limited member.
func SetOwner(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, ev *events.Broker, key, owner string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	// The previous owner is read under the project's owner lock, the lock updateProject takes
	// before the row, so it is the owner the write replaces.
	if err := lockProject(ctx, tx, key); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	login, err := OwnerAllowed(ctx, tx, owner)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	var previous string
	if err := tx.QueryRow(ctx, `select coalesce(owner, '') from projects where key = $1`, key).Scan(&previous); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("read the owner of project %s: %w", key, err)
	}
	if previous == login {
		access, err := readProjectWritten(ctx, tx, key)
		return access, model.Event{}, err
	}
	if err := updateProject(ctx, tx, key, `update projects set owner = $2 where key = $1`, login); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	access, event, err := appendProjectChange(ctx, tx, ev, key, model.AccessOwnerChanged, previous, by)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := bucket.rewrite(ctx, tx, bucketChange{projects: []string{key}, people: []string{previous, login}}); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if previous != "" {
		if err := store.RecordReachedProjects(ctx, tx, []string{key}, []string{previous}); err != nil {
			return model.ProjectAccess{}, model.Event{}, err
		}
	}
	return access, event, nil
}

// GiveOwnerless gives project key to owner, as SetOwner does, when the project still has no owner
// under its owner lock, and writes nothing where it has one by then, or no longer exists. It is the
// boot's fill (store.EnsureProjectOwners): a project the access migration left with no owner goes to
// DISPATCH_PROJECT_OWNER_FALLBACK's full member, with the same project.access_changed event and
// project_access_changes record an operator's `envoy-dispatch project-owner` writes, and the same
// writes to bucket.
func GiveOwnerless(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, ev *events.Broker, key, owner string, by model.Actor) error {
	if err := lockProject(ctx, tx, key); err != nil {
		return err
	}
	var owned bool
	err := tx.QueryRow(ctx, `select owner is not null from projects where key = $1`, key).Scan(&owned)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && owned {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read whether project %s has an owner: %w", key, err)
	}
	_, _, err = SetOwner(ctx, tx, bucket, ev, key, owner, by)
	return err
}

// OwnerNotAllowed is the refusal of login as an owner: one who is no full member who has signed in,
// or, to a caller that may not see them, a person it is answered for exactly as for such a one.
func OwnerNotAllowed(login string) error {
	return fmt.Errorf("%w: %s is not one", ErrOwnerNotAllowed, model.CanonicalLogin(login))
}

// SetVisibility makes project key public or private. It appends project.access_changed in tx.
// Either visibility clears the closing state: private completes it and public abandons it. Private
// keeps the project's private_since, the time from which its messages are stored in the private
// form (StartClosing), and takes the statement's time where it has none; public clears it.
// Whether the deployment lets a project be private at all is the caller's to decide first. A
// switch from public to private records the project as one each session whose stored listener
// list names it reached, at the transaction's commit, through the projects table's trigger
// (projectMadePrivateFunctionBody), so a switch made by an SQL statement alone records them too;
// it does not withdraw what sessions read while the project was public.
//
// It writes to bucket, before the transaction commits, the project's key on a switch to private,
// and on a switch to public of a project that was closing or private records the key, which the
// settle of the transaction deletes once it commits (WriteWithBucket).
func SetVisibility(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, ev *events.Broker, key, visibility string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	if visibility != model.ProjectPublic && visibility != model.ProjectPrivate {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w, not %q", ErrVisibilityInput, visibility)
	}
	// Whether the project was closing or private is read under its owner lock, which every write
	// of its visibility and its closing state takes first.
	if err := lockProject(ctx, tx, key); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	closed, err := ProjectClosed(ctx, tx, key)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("read whether project %s is closing or private: %w", key, err)
	}
	if err := updateProject(ctx, tx, key, `
		update projects set visibility = $2, closing_since = null, closing_seen_at = null,
			private_since = case when $2 = 'private' then coalesce(private_since, statement_timestamp()) end
		where key = $1`, visibility); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	access, event, err := appendProjectChange(ctx, tx, ev, key, model.AccessVisibilityChanged, "", by)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	change := bucketChange{projects: []string{key}}
	if visibility == model.ProjectPublic && closed {
		change = bucketChange{left: key}
	}
	if err := bucket.rewrite(ctx, tx, change); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return access, event, nil
}

// MaxSlackChannels is how many Slack channels a project names.
const MaxSlackChannels = 16

// slackChannel is the form of a Slack channel id, at most 21 characters, which the column's own
// check repeats.
var slackChannel = regexp.MustCompile(`^[CG][A-Z0-9]{8,20}$`)

// SetSlackChannels replaces the Slack channel ids project key's credentials may post to, sorted
// and with each id named once. The secrets broker reads a private project's Slack channels to
// release the Legion Slack bot token to that project's credentials for those channels alone (R14),
// so only the project's owner writes them: the caller makes that check first, under the project's
// owner lock (LockForAccessWrite). A list different from the one stored, compared sorted, sets
// slack_channels_changed_at in the same update to statement_timestamp(), that update's own start:
// it comes after the project's owner lock and the channel lock are held, so it never precedes a
// lock wait, and two writes of one project are stamped in the order they wrote. The transaction's
// now() would be its start, before those waits. The same list leaves the time.
//
// A Slack channel belongs to one closing or private project. So every call takes the project's
// owner lock, then the channel lock (lockSlackChannels), before it reads anything, and a closing or
// private project's write naming a channel another closing or private project lists is refused with
// ErrSlackChannelShared, which names that project only to a viewer who sees it
// (refuseSharedSlackChannel); a public project's write is never refused for it. by is the person
// the write records, and viewer what the request's own caller sees, as the API resolved it for the
// request, whom the refusal is written for. It appends project.access_changed in tx, and writes the
// key of a closing or private project to bucket before the transaction commits.
func SetSlackChannels(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, ev *events.Broker, key string, channels []string, by model.Actor, viewer *model.Viewer) (model.ProjectAccess, model.Event, error) {
	named := make([]string, 0, len(channels))
	for _, channel := range channels {
		id := strings.TrimSpace(channel)
		if !slackChannel.MatchString(id) {
			return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %q", ErrSlackChannelInput, id)
		}
		named = append(named, id)
	}
	slices.Sort(named)
	named = slices.Compact(named)
	if len(named) > MaxSlackChannels {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %d given", ErrSlackChannelsFull, len(named))
	}
	// The project's owner lock and then the channel lock, in the order every access write takes its
	// locks: a caller that took the first already (LockForAccessWrite) takes it again at once.
	if err := lockProject(ctx, tx, key); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := lockSlackChannels(ctx, tx); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	closed, err := ProjectClosed(ctx, tx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("read the visibility of project %s: %w", key, err)
	}
	if closed {
		if err := refuseSharedSlackChannel(ctx, tx, key, named, viewer); err != nil {
			return model.ProjectAccess{}, model.Event{}, err
		}
	}
	if err := updateProject(ctx, tx, key, `
		update projects set slack_channels = $2,
			slack_channels_changed_at = case
				when array(select stored from unnest(slack_channels) stored order by stored collate "C") = $2::text[]
					then slack_channels_changed_at
				else statement_timestamp()
			end
		where key = $1
	`, named); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	access, event, err := appendProjectChange(ctx, tx, ev, key, model.AccessSlackChannelsChanged, "", by)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := bucket.rewrite(ctx, tx, bucketChange{projects: []string{key}}); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return access, event, nil
}

// lockSlackChannels takes, for the rest of tx, the one lock every write of a project's Slack
// channels takes before it reads any project's list, so two writes naming one channel for two
// private projects cannot both read the other's list as it was and both commit. It comes after the
// project's owner lock (lockProject, which LockForAccessWrite also takes) in the order every access
// write takes its locks, and a project's row is written only under that project's owner lock.
func lockSlackChannels(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-slack-channel'), 0)`); err != nil {
		return fmt.Errorf("lock the Slack channels: %w", err)
	}
	return nil
}

// refuseSharedSlackChannel answers ErrSlackChannelShared when a closing or private project other
// than key lists one of channels, and nil when none does. Sound only under lockSlackChannels. It
// reads the projects as the owner (store.AsOwner): a request's transaction runs as dispatch_app
// under its caller's viewer, whose row security hides each private project that viewer does not
// see, and a channel such a project lists is just as taken. The refusal names that project only
// when viewer sees it (Sees, or All), the viewer the request resolved before its transaction
// opened, so nothing is resolved here and no person's own sight stands in for the credential's: an
// agent credential that lists no project sees only public ones, so it never reads a private
// project's name here, whoever its person is. A nil viewer names nothing.
func refuseSharedSlackChannel(ctx context.Context, tx pgx.Tx, key string, channels []string, viewer *model.Viewer) error {
	var channel, other string
	if err := store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
		var err error
		channel, other, err = SharedSlackChannel(ctx, tx, key, channels)
		return err
	}); err != nil || channel == "" {
		return err
	}
	refusal := slackChannelShared{channel: channel}
	if viewer != nil && viewer.SeesProject(other) {
		refusal.other = other
	}
	return refusal
}

// slackChannelShared is ErrSlackChannelShared for one channel: naming other, the closing or private
// project that lists it, or, with other empty, no project, as a caller who does not see it reads it.
type slackChannelShared struct{ channel, other string }

func (refusal slackChannelShared) Error() string {
	if refusal.other == "" {
		return refusal.channel + " is listed by a closing or private project you cannot see"
	}
	return refusal.channel + " is listed by " + refusal.other + ", a closing or private project; " + ErrSlackChannelShared.Error()
}

func (slackChannelShared) Unwrap() error { return ErrSlackChannelShared }

// SharedSlackChannel answers the first of channels, by id, that a closing or private project other
// than key lists (ClosedToDeveloperBoxesSQL), and that project, the first by key when several do;
// "" for both when none does. A closing project counts as private, since its key is in the bucket
// envoy_private_projects, whose values name each channel once. It reads the projects q reads, so
// q must read every project: refuseSharedSlackChannel runs it as the owner.
func SharedSlackChannel(ctx context.Context, q Querier, key string, channels []string) (channel, other string, err error) {
	err = q.QueryRow(ctx, `
		select p.key, c from projects p, unnest(p.slack_channels) c
		where `+ClosedToDeveloperBoxesSQL("p")+` and p.key <> $1 and c = any($2)
		order by c, p.key limit 1
	`, key, channels).Scan(&other, &channel)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("read the private projects listing the Slack channels of project %s: %w", key, err)
	}
	return channel, other, nil
}

// AnyProjectPrivate answers whether any project is private, read live through q: whether a verdict
// of SessionSeesProjectClause can depend on a listener list anywhere, since a list decides only
// which private projects a session is shown, which the API asks before a write whose session it
// judges in its transaction (api's refreshBeforeSightInTransaction).
func AnyProjectPrivate(ctx context.Context, q Querier) (bool, error) {
	var private bool
	if err := q.QueryRow(ctx, `select exists (select 1 from projects where visibility = 'private')`).Scan(&private); err != nil {
		return false, fmt.Errorf("read whether any project is private: %w", err)
	}
	return private, nil
}

// PrivateProjects answers every private project's Slack channels and when they last changed, by
// key, read live: the list a later slice serves to the secrets broker. It is [] when no project is
// private, never nil, since a reader takes anything but an array for the answer being down.
func PrivateProjects(ctx context.Context, q Querier) ([]model.PrivateProjectChannels, error) {
	rows, err := q.Query(ctx, `
		select key, slack_channels, slack_channels_changed_at from projects where visibility = 'private' order by key
	`)
	if err != nil {
		return nil, fmt.Errorf("list the private projects: %w", err)
	}
	projects, err := pgx.AppendRows(make([]model.PrivateProjectChannels, 0), rows, func(row pgx.CollectableRow) (model.PrivateProjectChannels, error) {
		var project model.PrivateProjectChannels
		err := row.Scan(&project.Project, &project.SlackChannels, &project.SlackChannelsChangedAt)
		return project, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the private projects: %w", err)
	}
	return projects, nil
}

// updateProject writes project key's row after the project's owner lock, the order
// store.LockOwner's contract names: the lock and then the row. Written first, the row would be held
// while the append waits for the lock, and a holder of the lock that writes the row next, as an
// issue create does, would wait for it in turn (TestAProjectWriteTakesTheOwnerLockBeforeTheRow).
// A caller that holds the lock already, the routes after LockForAccessWrite, takes it again at once.
func updateProject(ctx context.Context, tx pgx.Tx, key, statement string, values ...any) error {
	if err := lockProject(ctx, tx, key); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, statement, append([]any{key}, values...)...)
	if err != nil {
		return fmt.Errorf("write project %s: %w", key, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	return nil
}

// principalOf checks one principal and answers its stored form: a person's lowercase email, or a
// group's name.
func principalOf(kind, principal string) (string, error) {
	switch kind {
	case PrincipalPerson:
		return PersonPrincipal(principal)
	case PrincipalGroup:
		return GroupPrincipal(principal)
	}
	return "", fmt.Errorf("%w: a principal is a person or a group, not %q", ErrPrincipalInput, kind)
}

// AddPrincipal names a person or a group on project key's access list; a principal the list
// names already stays as it was. A group must exist. It appends project.access_changed in tx, and
// writes to bucket before the transaction commits what listChange names.
func AddPrincipal(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, ev *events.Broker, key, kind, principal string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	name, err := principalOf(kind, principal)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	by = by.Recorded()
	if err := lockProject(ctx, tx, key); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	// One statement, after the project's lock, reads the project, the group and the list's size,
	// and writes the row only when all three allow it, so the answer says which refused.
	var project, group, listed bool
	var size int
	if err := tx.QueryRow(ctx, `
		with target as (
			select key from projects where key = $1
		), named_group as (
			select 1 from access_groups where $2 = 'group' and name = $3
		), size as (
			select count(*) as rows from project_access where project_key = $1
		), already as (
			select 1 from project_access where project_key = $1 and principal_kind = $2 and principal = $3
		), inserted as (
			insert into project_access (project_key, principal_kind, principal, added_by)
			select $1, $2, $3, $4
			where exists (select 1 from target)
				and ($2 = 'person' or exists (select 1 from named_group))
				and not exists (select 1 from already)
				and (select rows from size) < $5
			returning 1
		)
		select exists (select 1 from target), $2 = 'person' or exists (select 1 from named_group),
			exists (select 1 from already) or exists (select 1 from inserted), (select rows from size)
	`, key, kind, name, by, MaxPrincipals).Scan(&project, &group, &listed, &size); err != nil {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("list a %s on project %s: %w", kind, key, err)
	}
	switch {
	case !project:
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	case !group:
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %s", ErrGroupNotFound, name)
	case !listed:
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: project %s names %d already", ErrListFull, key, size)
	}
	change := model.AccessPersonAdded
	if kind == PrincipalGroup {
		change = model.AccessGroupAdded
	}
	access, event, err := appendProjectChange(ctx, tx, ev, key, change, name, by)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := bucket.rewrite(ctx, tx, listChange(key, kind, name)); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return access, event, nil
}

// listChange is what a change of project key's access list naming name, a principal of kind,
// changes in the bucket: the project's key, where it is closing or private, and
// limited-members, where name is a limited member or a group that has one.
func listChange(key, kind, name string) bucketChange {
	if kind == PrincipalGroup {
		return bucketChange{projects: []string{key}, groups: []string{name}}
	}
	return bucketChange{projects: []string{key}, people: []string{name}}
}

// RemovePrincipal takes a person or a group off project key's access list; one the list does not
// name leaves it as it was. It appends project.access_changed in tx, and writes to bucket before the
// transaction commits what listChange names. Each person the list admitted through the principal -
// the person, or every member of a group, limited members among them
// (store.PersonSeesProjectSQL's group arm) - who no longer sees the project leaves it on every
// session tied to them as a project it reached (store.RecordReachedProjects).
// It also records revocations for limited members who lose access.
// The caller must take group and preliminary approval locks with LockForAccessWrite and
// LockGroupRemovalApprovals as applicable.
func RemovePrincipal(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, ev *events.Broker, key, kind, principal string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	name, err := principalOf(kind, principal)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := lockProject(ctx, tx, key); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	revocations, err := removalPeople(ctx, tx, key, kind, name, nil, true)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	var project bool
	var admitted []string
	if err := tx.QueryRow(ctx, `
		with target as (
			select key from projects where key = $1
		), removed as (
			delete from project_access
			where project_key = $1 and principal_kind = $2 and principal = $3 and exists (select 1 from target)
			returning 1
		)
		select exists (select 1 from target),
			case when not exists (select 1 from removed) then '{}'::text[]
				when $2 = 'person' then array[$3::text]
				else `+groupMembersAdmittedSQL("$3")+` end
	`, key, kind, name).Scan(&project, &admitted); err != nil {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("take a %s off project %s: %w", kind, key, err)
	}
	if !project {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	change := model.AccessPersonRemoved
	if kind == PrincipalGroup {
		change = model.AccessGroupRemoved
	}
	access, event, err := appendProjectChange(ctx, tx, ev, key, change, name, by)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := recordRemovalRevocations(ctx, tx, revocations); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := bucket.rewrite(ctx, tx, listChange(key, kind, name)); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := store.RecordReachedProjects(ctx, tx, []string{key}, admitted); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return access, event, nil
}

// groupMembersAdmittedSQL is the members of the group nameExpr names, every one of whom it admits
// to a project its list names, a limited member as a full one (store.PersonSeesProjectSQL's group
// arm), as a text[].
func groupMembersAdmittedSQL(nameExpr string) string {
	return `array(select member.person from access_group_members member where member.group_name = ` + nameExpr + `)`
}

// RecordListedReach records, in a statement of its own, each private project of projects, the list
// of a broker-issued token that proved session, as one the session reached
// (session_reached_projects): the session reads under that list from the request that presented
// it on, so what its transcript holds stays bounded by it, as route_roster's trigger keeps a
// private project a listener record lists, and nothing removes it. A public project, and a key no
// project holds, record nothing; a pair a row holds already is not written again. A statement that
// writes a pair announces it on events.SessionAccessChannel.
func RecordListedReach(ctx context.Context, q Querier, session string, projects []string) error {
	if session == "" || len(projects) == 0 {
		return nil
	}
	var written int
	if err := q.QueryRow(ctx, `
		with written as (
			insert into session_reached_projects (session_id, project_key)
			select distinct $1::text, listed.key from projects listed
			where listed.key = any($2::text[]) and listed.visibility = 'private'
				and not exists (
					select 1 from session_reached_projects recorded
					where recorded.session_id = $1::text and recorded.project_key = listed.key)
			returning 1
		)
		select count(*), (select `+events.AnnounceSessionAccess+` from written limit 1) from written
	`, session, projects).Scan(&written, nil); err != nil {
		return fmt.Errorf("record the private projects a session's token lists: %w", err)
	}
	return nil
}

// projectMadePrivateFunctionBody is the body of record_project_made_private(), the function of
// the projects table's trigger projects_made_private_reached (migration
// 20261121173500_project_private_reached, its function replaced by
// 20261121200500_project_private_listed and 20261201053000_project_private_announced), which runs
// at the commit of a transaction that switched a project from public to private, by SetVisibility
// or by an SQL statement alone.
//
// A switch to private hides what is written in the project from the switch on; it does not
// withdraw what sessions read while the project was public, which every full member could read
// then, as a restricted viewer is relayed only his own sessions. So it records nothing against a
// session for the people tied to it: every person who sees the project by its owner, its list or a
// group its list names sees it after the switch as before, and only the full members who saw it
// because it was public lose it, whose sessions read no more of it than they did. What it records
// is the project, in session_reached_projects, which the content rule reads as a project the
// session acted in (SessionContentClause), for every session whose stored listener list names it
// (route_roster_session_projects), whoever proved it: such a session's credential still reads the
// project after the switch, so its transcript carries the project's private content from the
// switch on, as route_roster's trigger keeps a private project a list names.
//
// It also notifies store.AccessChangedChannel, so every way of switching a project to private is
// heard, an SQL statement alone included, and each Dispatch process forgets its reach memory
// (api.Background.ForgetSessionReach): a session whose token listed the project while it was
// public records it as reached from its next token.
//
// It takes no lock of its own. It runs as its owner (security definer), since it writes pairs of
// sessions the writer does not see, with search_path pinned to pg_catalog, public, and names every
// table by its schema, as session_content_visible does (plan D5). The migration holds this text:
// TestTheMadePrivateTriggerIsTheBodyGoRenders fails while the function a migrated database holds
// differs from it.
func projectMadePrivateFunctionBody() string {
	return `
begin
	insert into public.session_reached_projects (session_id, project_key)
	select distinct held.session, new.key
	from public.route_roster_session_projects listener
	cross join lateral jsonb_each(listener.projects) as held (session, projects)
	where listener.id = true and held.session <> ''
		and jsonb_typeof(held.projects) = 'array' and held.projects ? new.key
		and not exists (
			select 1 from public.session_reached_projects recorded
			where recorded.session_id = held.session and recorded.project_key = new.key);
	perform pg_notify('` + store.AccessChangedChannel + `', '');
	return null;
end
`
}

// TieSession records, in a transaction (q's, or one of its own on a pool), that session acts for
// the person login, the canonical login (model.CanonicalLogin) of a broker-issued token that proved
// the session (session_owners): the tie the live agent view reads (SessionContentClause). It reads
// and writes as the owner (store.AsOwnerIn): a request writes it for its own session, and the
// session's ties to other people are rows its viewer need not see. A pair a row holds already is
// not written again; a statement that writes one announces it on events.SessionAccessChannel. It
// takes login's store.SessionOwnerLock shared for the transaction, so it is ordered with a change
// that takes a project from that person (store.RecordReachedProjects).
func TieSession(ctx context.Context, q Querier, session, login string) error {
	return store.AsOwnerIn(ctx, q, func(q store.Queryer) error {
		var written int
		if err := q.QueryRow(ctx, `
			with locked as (
				select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text))
			), written as (
				insert into session_owners (session_id, login)
				select $1, $2 from locked
				where not exists (
					select 1 from session_owners recorded where recorded.session_id = $1 and recorded.login = $2)
				returning 1
			)
			select count(*), (select `+events.AnnounceSessionAccess+` from written limit 1) from written
		`, session, login, store.SessionOwnerLock).Scan(&written, nil); err != nil {
			return fmt.Errorf("tie a session to its person: %w", err)
		}
		return nil
	})
}

// RecordTokenProjects records projects, the project list of a broker-issued token that proved
// session, as that session's (session_token_projects), with expires, the instant that token stops
// being live, beside it, in a statement of its own. The token that expires last decides the list:
// where the row holds a list already, this replaces the list and its expiry only when expires is
// later than the expiry recorded with it, and changes nothing when expires is the same or
// earlier, so writes that arrive in any order leave the list of the latest-expiring token. A nil
// or empty list is recorded as one that names nothing, never as no list. Which tokens record a
// list is the API's (recordSessionToken), and how it is read is SessionSeesProjectClause's. The
// statement runs as q runs it: the API writes it on the system store, which no viewer narrows.
func RecordTokenProjects(ctx context.Context, q Querier, session string, projects []string, expires time.Time) error {
	if err := q.QueryRow(ctx, `
		with written as (
			insert into session_token_projects (session_id, projects, token_expires_at) values ($1, coalesce($2::text[], '{}'), $3)
			on conflict (session_id) do update
				set projects = excluded.projects, token_expires_at = excluded.token_expires_at, recorded_at = now()
				where session_token_projects.token_expires_at < excluded.token_expires_at
			returning 1
		)
		select count(*) from written
	`, session, projects, expires).Scan(nil); err != nil {
		return fmt.Errorf("record the project list of a session's token: %w", err)
	}
	return nil
}

// NamesPerson reports whether project key's access list names the person email, read in tx: a
// removal asks it before RemovePrincipal to tell a removal that took a person off the list from one
// that left it as it was. An email that names nobody is ErrPrincipalInput, as RemovePrincipal
// answers it.
func NamesPerson(ctx context.Context, tx pgx.Tx, key, email string) (bool, error) {
	name, err := principalOf(PrincipalPerson, email)
	if err != nil {
		return false, err
	}
	var named bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from project_access where project_key = $1 and principal_kind = $2 and principal = $3)
	`, key, PrincipalPerson, name).Scan(&named); err != nil {
		return false, fmt.Errorf("read whether project %s names %s: %w", key, name, err)
	}
	return named, nil
}

// appendProjectChange appends the event naming change on project key, records beside it what the
// change named (recordProjectChanges), and reads the project's access as tx left it, which the
// write answers. principal is the person or group a list change added or removed, the person an
// owner change took the project from (empty when it had none), and empty for any other change.
func appendProjectChange(ctx context.Context, tx pgx.Tx, ev *events.Broker, key, change, principal string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	access, err := readProjectWritten(ctx, tx, key)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	event, err := ev.Append(ctx, tx, projectChangeEvent(key, change, by))
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("append project.access_changed: %w", err)
	}
	if err := recordProjectChanges(ctx, tx, []int64{event.ID}, principal); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := store.AnnounceAccessChange(ctx, tx); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return access, event, nil
}

// projectChangeEvent is the project.access_changed of one write of project key's access: the
// project and the change alone (model.ProjectAccessEventPayload).
func projectChangeEvent(key, change string, by model.Actor) model.Event {
	return model.Event{
		ProjectKey: &key, Type: "project.access_changed", Actor: by.Recorded(),
		Payload: model.ProjectAccessEventPayload{Project: key, Change: change},
	}
}

// recordProjectChanges writes, in tx, the server's own record of each project.access_changed of
// eventIDs (project_access_changes): principal, which the change named, and the owner and visibility
// of the event's project as tx left them. The payload names none of these, since every reader of the
// project's events reads it; a live resume, which a later slice adds, is to read this record to tell
// whether a change in its gap moved what its caller sees, and no route serves it.
func recordProjectChanges(ctx context.Context, tx pgx.Tx, eventIDs []int64, principal string) error {
	if _, err := tx.Exec(ctx, `
		insert into project_access_changes (event_id, principal, owner, visibility)
		select e.id, $2, coalesce(p.owner, ''), p.visibility
		from events e join projects p on p.key = e.project_key
		where e.id = any($1)
	`, eventIDs, principal); err != nil {
		return fmt.Errorf("record the access changes %v: %w", eventIDs, err)
	}
	return nil
}

// groupMembersSQL selects group g's members and the members nobody has signed in as yet, each
// sorted.
var groupMembersSQL = `array(select person from access_group_members where group_name = g.name order by person collate "C"),
			array(select member.person from access_group_members member
				where member.group_name = g.name and not ` + store.PersonSignedInSQL("member.person") + `
				order by member.person collate "C")`

// ReadGroup answers one group, ErrGroupNotFound when no row holds its name.
func ReadGroup(ctx context.Context, q Querier, name string) (model.AccessGroup, error) {
	var group model.AccessGroup
	err := q.QueryRow(ctx, `
		select g.name, g.owner, `+groupMembersSQL+`
		from access_groups g
		where g.name = $1
	`, name).Scan(&group.Name, &group.Owner, &group.Members, &group.NotSignedIn)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.AccessGroup{}, fmt.Errorf("%w: %s", ErrGroupNotFound, name)
	}
	if err != nil {
		return model.AccessGroup{}, fmt.Errorf("read group %s: %w", name, err)
	}
	return group, nil
}

// ListGroups reads one page by name and counts all groups in the same snapshot.
func ListGroups(ctx context.Context, q Querier, limit, offset int) ([]model.AccessGroup, int, error) {
	rows, err := q.Query(ctx, `
		select g.name, coalesce(g.owner, ''), `+groupMembersSQL+`, tally.total
		from (select count(*) as total from access_groups) tally
		left join (
			select g.name, g.owner from access_groups g order by g.name collate "C" limit $1 offset $2
		) g on true
		order by g.name collate "C"
	`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list groups: %w", err)
	}
	defer rows.Close()
	var groups []model.AccessGroup
	var total int
	for rows.Next() {
		var name *string
		var group model.AccessGroup
		if err := rows.Scan(&name, &group.Owner, &group.Members, &group.NotSignedIn, &total); err != nil {
			return nil, 0, fmt.Errorf("scan group page: %w", err)
		}
		if name != nil {
			group.Name = *name
			groups = append(groups, group)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list groups: %w", err)
	}
	return groups, total, nil
}

// lockGroupProjects reads the lists that name the group under its name lock, then takes their
// project locks. Even additions take these locks: a grant through this group can change
// whether a concurrent removal through a different group takes away the person's last grant.
func lockGroupProjects(ctx context.Context, tx pgx.Tx, name string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		select project_key from project_access where principal_kind = 'group' and principal = $1
	`, name)
	if err != nil {
		return nil, fmt.Errorf("read the projects that list group %s: %w", name, err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects that list group %s: %w", name, err)
	}
	owners := make([]store.Owner, len(projects))
	for i, project := range projects {
		owners[i] = store.ProjectOwner(project)
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return nil, fmt.Errorf("lock the projects that list group %s: %w", name, err)
	}
	return projects, nil
}

func canonicalGroupMembers(members []string) ([]string, error) {
	people := make([]string, 0, len(members))
	for _, member := range members {
		login, err := PersonPrincipal(member)
		if err != nil {
			return nil, err
		}
		people = append(people, login)
	}
	slices.Sort(people)
	people = slices.Compact(people)
	if len(people) > MaxGroupMembers {
		return nil, fmt.Errorf("%w: %d given", ErrGroupFull, len(people))
	}
	return people, nil
}

// PutGroup makes group name, or writes it again: its owner, a full member, and exactly members,
// each a person, a limited member as a full one: a group admits each of its members as a direct
// listing does (store.PersonSeesProjectSQL). If its members change, it appends one
// project.access_changed for each project whose list names the group, in key order, and then
// access_group.changed, all in tx. Otherwise it appends only access_group.changed. Who may write
// the group is the caller's to decide first. A write that makes the group, or gives it to another
// owner, is refused with ErrGroupsPerOwnerFull when that owner holds model.MaxGroupsPerOwner groups
// already (roomForAGroup); a write that keeps the owner is not. Each member it takes out of the
// group who no longer sees a project whose list names the group leaves that project on every
// session tied to them as a project it reached (store.RecordReachedProjects). It writes to bucket,
// before the transaction commits, the key of each closing or private project whose list names the
// group, and limited-members where a member before or after the write is a limited member.
// A limited member who loses a project also gets a machine-login revocation.
func PutGroup(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, ev *events.Broker, name, owner string, members []string, by model.Actor) (model.AccessGroup, []model.Event, error) {
	if !ValidGroupName(name) {
		return model.AccessGroup{}, nil, fmt.Errorf("%w: %q is no group name", ErrPrincipalInput, name)
	}
	if err := LockGroupName(ctx, tx, name); err != nil {
		return model.AccessGroup{}, nil, err
	}
	people, memberErr := canonicalGroupMembers(members)
	var listing []string
	if memberErr == nil {
		var err error
		listing, err = lockGroupProjects(ctx, tx, name)
		if err != nil {
			return model.AccessGroup{}, nil, err
		}
	}
	ownerLogin, err := OwnerAllowed(ctx, tx, owner)
	if err != nil {
		return model.AccessGroup{}, nil, err
	}
	if memberErr != nil {
		return model.AccessGroup{}, nil, memberErr
	}
	held, err := ReadGroupOwner(ctx, tx, name)
	if err != nil && !errors.Is(err, ErrGroupNotFound) {
		return model.AccessGroup{}, nil, err
	}
	if held != ownerLogin {
		if err := roomForAGroup(ctx, tx, ownerLogin); err != nil {
			return model.AccessGroup{}, nil, err
		}
	}
	var revocations []string
	if len(listing) != 0 {
		revocations, err = removalPeople(ctx, tx, "", PrincipalGroup, name, people, true)
		if err != nil {
			return model.AccessGroup{}, nil, err
		}
	}
	var created bool
	if err := tx.QueryRow(ctx, `
		insert into access_groups (name, owner) values ($1, $2)
		on conflict (name) do update set owner = excluded.owner
		returning xmax = 0
	`, name, ownerLogin).Scan(&created); err != nil {
		return model.AccessGroup{}, nil, fmt.Errorf("write group %s: %w", name, err)
	}
	// Detect membership changes and keep the removed members for the session reach record.
	var gone, added []string
	if err := tx.QueryRow(ctx, `
		with gone as (
			delete from access_group_members where group_name = $1 and person <> all($2)
			returning person
		), added as (
			insert into access_group_members (group_name, person)
			select $1, person from unnest($2::text[]) as person
			on conflict do nothing
			returning person
		)
		select array(select gone.person from gone), array(select added.person from added)
	`, name, people).Scan(&gone, &added); err != nil {
		return model.AccessGroup{}, nil, fmt.Errorf("write the members of group %s: %w", name, err)
	}
	group, err := ReadGroup(ctx, tx, name)
	if err != nil {
		return model.AccessGroup{}, nil, err
	}
	change := model.AccessGroupUpdated
	if created {
		change = model.AccessGroupCreated
	}
	var projects []string
	if len(gone) > 0 || len(added) > 0 {
		projects = listing
		slices.Sort(projects)
	}
	appended := make([]model.Event, len(projects)+1)
	projectEventIDs := make([]int64, len(projects))
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for index, project := range projects {
			event := projectChangeEvent(project, model.AccessGroupMembersChanged, by)
			if err := ev.QueueAppend(batch, event, func(written model.Event) {
				appended[index] = written
				projectEventIDs[index] = written.ID
			}); err != nil {
				return err
			}
		}
		return ev.QueueAppend(batch, groupChangeEvent(name, change, by), func(written model.Event) {
			appended[len(projects)] = written
		})
	}); err != nil {
		return model.AccessGroup{}, nil, fmt.Errorf("append the events of group %s's write: %w", name, err)
	}
	if len(projectEventIDs) > 0 {
		if err := recordProjectChanges(ctx, tx, projectEventIDs, name); err != nil {
			return model.AccessGroup{}, nil, err
		}
	}
	if err := store.AnnounceAccessChange(ctx, tx); err != nil {
		return model.AccessGroup{}, nil, err
	}
	if err := recordRemovalRevocations(ctx, tx, revocations); err != nil {
		return model.AccessGroup{}, nil, err
	}
	if err := bucket.rewrite(ctx, tx, bucketChange{projects: listing, people: append(gone, people...)}); err != nil {
		return model.AccessGroup{}, nil, err
	}
	if err := store.RecordReachedProjects(ctx, tx, listing, gone); err != nil {
		return model.AccessGroup{}, nil, err
	}
	return group, appended, nil
}

// roomForAGroup answers nil when owner may hold one more group, and ErrGroupsPerOwnerFull when they
// hold model.MaxGroupsPerOwner already. It first takes, for the rest of tx, the owner's lock, so two
// writes that each give owner a group are ordered and the second counts the first's once it
// commits; the count is a statement of its own after that lock, so it reads what committed while
// the lock was waited for. Every write takes a group's name lock (LockGroupName) and then one owner
// lock, so no two writes wait on each other in a cycle. Its errors name no person: an error can
// reach a log line (TestNoAccessErrorNamesAPerson).
func roomForAGroup(ctx context.Context, tx pgx.Tx, owner string) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-group-owner'), hashtext($1))`, owner); err != nil {
		return fmt.Errorf("lock the groups of the owner: %w", err)
	}
	var held int
	if err := tx.QueryRow(ctx, `select count(*) from access_groups where owner = $1`, owner).Scan(&held); err != nil {
		return fmt.Errorf("count the groups of the owner: %w", err)
	}
	if held >= model.MaxGroupsPerOwner {
		return fmt.Errorf("%w: the owner holds %d", ErrGroupsPerOwnerFull, held)
	}
	return nil
}

func groupChangeEvent(name, change string, by model.Actor) model.Event {
	return model.Event{
		Type: "access_group.changed", Actor: by.Recorded(),
		Payload: model.AccessGroupEventPayload{Name: name, Change: change},
	}
}

// DeleteGroup deletes group name and takes it off every access list that named it, so a later
// group of the same name inherits no project. It takes the owner lock of each such project
// (store.LockOwners) before it appends there, so the record of each change it writes beside the
// event (recordProjectChanges: the project's owner and visibility) carries every write the lock
// ordered first, and appends one project.access_changed for each project, in key order, and then
// access_group.changed, all in tx. Who may delete the group is the caller's to decide first. Each
// member the group admitted to those projects, a limited member as a full one, who no longer sees
// one leaves it on every session tied to them as a project it reached
// (store.RecordReachedProjects); the members are read before the delete, which takes them with the
// group. It writes to bucket, before the transaction commits, the key of each closing or private
// project the group was taken off, and limited-members where one of its members is a limited
// member. A limited member who loses a project also gets a machine-login revocation.
func DeleteGroup(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, ev *events.Broker, name string, by model.Actor) ([]model.Event, error) {
	if err := LockGroupName(ctx, tx, name); err != nil {
		return nil, err
	}
	if _, err := lockGroupProjects(ctx, tx, name); err != nil {
		return nil, err
	}
	revocations, err := removalPeople(ctx, tx, "", PrincipalGroup, name, nil, true)
	if err != nil {
		return nil, err
	}
	var admitted []string
	if err := tx.QueryRow(ctx, `select `+groupMembersAdmittedSQL("$1"), name).Scan(&admitted); err != nil {
		return nil, fmt.Errorf("read the members of group %s: %w", name, err)
	}
	tag, err := tx.Exec(ctx, `delete from access_groups where name = $1`, name)
	if err != nil {
		return nil, fmt.Errorf("delete group %s: %w", name, err)
	}
	if tag.RowsAffected() == 0 {
		return nil, fmt.Errorf("%w: %s", ErrGroupNotFound, name)
	}
	rows, err := tx.Query(ctx, `
		delete from project_access where principal_kind = 'group' and principal = $1 returning project_key
	`, name)
	if err != nil {
		return nil, fmt.Errorf("take group %s off its lists: %w", name, err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("take group %s off its lists: %w", name, err)
	}
	slices.Sort(projects)
	changes := make([]model.Event, 0, len(projects)+1)
	for _, project := range projects {
		changes = append(changes, projectChangeEvent(project, model.AccessGroupRemoved, by))
	}
	changes = append(changes, groupChangeEvent(name, model.AccessGroupDeleted, by))
	appended := make([]model.Event, len(changes))
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for index, change := range changes {
			if err := ev.QueueAppend(batch, change, func(written model.Event) { appended[index] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("append the events of group %s's delete: %w", name, err)
	}
	projectEvents := make([]int64, 0, len(projects))
	for _, event := range appended[:len(projects)] {
		projectEvents = append(projectEvents, event.ID)
	}
	if err := recordProjectChanges(ctx, tx, projectEvents, name); err != nil {
		return nil, err
	}
	if err := store.AnnounceAccessChange(ctx, tx); err != nil {
		return nil, err
	}
	if err := recordRemovalRevocations(ctx, tx, revocations); err != nil {
		return nil, err
	}
	if err := bucket.rewrite(ctx, tx, bucketChange{projects: projects, people: admitted}); err != nil {
		return nil, err
	}
	if err := store.RecordReachedProjects(ctx, tx, projects, admitted); err != nil {
		return nil, err
	}
	return appended, nil
}
