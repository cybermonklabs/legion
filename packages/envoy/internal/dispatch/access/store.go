package access

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/principal"
)

// The refusals of the reads and writes below. Each is wrapped with what it names, so a caller
// matches it with errors.Is and shows its text.
var (
	ErrProjectNotFound = errors.New("no project has this key")
	ErrGroupNotFound   = errors.New("no group has this name")
	ErrOwnerNotAllowed = errors.New("an owner is a full member who has signed in")
	ErrPrincipalInput  = errors.New("a person is named by their email, and a group by its name")
	ErrVisibilityInput = errors.New("a project is public or private")
	ErrListFull        = fmt.Errorf("an access list names at most %d people and groups", MaxPrincipals)
)

// MaxPrincipals is how many people and groups an access list names at most.
const MaxPrincipals = 500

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

const memberKindQuery = `select member_kind from people where email = $1`

// MemberKind is the member kind of the person login names, MemberNone when no people row holds
// them. Its error names the read that failed and never the login: every caller knows whom it
// asked, and a caller that logs the error would otherwise write a person's email
// (TestNoAccessErrorNamesAPerson).
func MemberKind(ctx context.Context, q store.Queryer, login string) (model.MemberKind, error) {
	var kind string
	err := q.QueryRow(ctx, memberKindQuery, model.CanonicalLogin(login)).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.MemberNone, nil
	}
	if err != nil {
		return model.MemberNone, fmt.Errorf("read a person's member kind: %w", err)
	}
	return model.MemberKind(kind), nil
}

// The lock order every access write takes, so no two of them wait on each other in a cycle: the
// machine-login approval lock of the person a removal takes off the list
// (store.LockMachineLoginApprovals), then a group's name (LockGroupName), then the project's owner
// lock (store.LockOwner), then the rows a write appends events on. A removal of a person takes that
// person's approval lock before any of the others, since it may wait there for an approve the
// secrets broker has not answered, and so holds no project's lock while it does; an approval of the
// person's takes that lock alone, so no cycle forms through it. It takes it only where a read that
// takes no lock finds that the removal owes the revocation of the person's machine logins
// (RemovalOwes), since the person's approve does not wait for the lock and is refused while
// another holds it; a removal that finds it owes only under the project's lock takes it then
// without waiting (store.RecordMachineLoginRevocation). A write of a group (PutGroup and DeleteGroup,
// which only test builds hold) takes the name and then the projects its delete sweeps; a write of a
// project's list that names a group takes the same name before the project (LockForAccessWrite), so a delete of that group and
// the write are ordered by the name: the delete waits for the write and then sweeps its row, or the
// write, seeing the delete committed, finds no group. Each advisory lock this package takes itself
// lifts the session's default statement_timeout while keeping any bound the transaction set of its
// own, unless that bound equals the default the connection recorded (each through its row of
// advisorystore), since its holder may rightly hold it past the role's default, and the statements
// after it run under the bound in force before.

// LockGroupName takes, for the rest of tx, the lock that orders every write of group name.
func LockGroupName(ctx context.Context, tx pgx.Tx, name string) error {
	if _, err := advisorystore.LockAccessGroupName(name).Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock group %s: %w", name, err)
	}
	return nil
}

// LockForAccessWrite takes, in the order above, the locks a write of project key's access takes:
// the approval lock of removed, the person the write takes off the list (empty for any other
// write), where a read that takes no lock finds the removal owes the revocation of their machine
// logins (RemovalOwes), then the group's name when the write names a group (empty when it names
// none), then the project's owner lock, the advisory lock every writer of a project takes
// (store.LockOwner), and never a row lock on projects. It
// answers the project's owner as tx reads it in the statement after that lock, nil for a project
// with none, and ErrProjectNotFound for an unknown key. AddPrincipal and RemovePrincipal of a
// group are sound only after it. The record of a removal's machine-login revocation
// (store.RecordMachineLoginRevocation) takes removed's approval lock itself, at once where this
// took it, so the removal decides by its own reads under the project's lock whether it owes.
func LockForAccessWrite(ctx context.Context, tx pgx.Tx, key, group, removed string) (*string, error) {
	if removed != "" {
		owes, err := RemovalOwes(ctx, tx, key, removed)
		if err != nil {
			return nil, err
		}
		if owes {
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

// RemovalOwes reports whether a removal of the person login from project key's list owes the
// revocation of their machine logins, as q reads it: the list names them and they are a restricted
// member. It is the one rule for it: LockForAccessWrite reads it with no lock to decide whether to
// take the person's approval lock first, and the removal route (api's project_access.go) reads it
// again under the project's lock, before it takes them off, to decide whether to record the debt.
// Its error names the project and never the person (TestNoAccessErrorNamesAPerson).
func RemovalOwes(ctx context.Context, q store.Queryer, key, login string) (bool, error) {
	var owes bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from project_access where project_key = $1 and principal_kind = $2 and principal = $3)
			and exists (select 1 from people where email = $3 and member_kind = $4)
	`, key, PrincipalPerson, model.CanonicalLogin(login), string(model.MemberRestricted)).Scan(&owes); err != nil {
		return false, fmt.Errorf("read whether a removal from project %s owes a machine-login revocation: %w", key, err)
	}
	return owes, nil
}

// ReadOwner answers project key's owner as q reads it, nil for a project with none, and
// ErrProjectNotFound for an unknown key, taking no lock. LockForAccessWrite reads it again under
// the project's owner lock, and only that read decides a write; a write route (api's
// project_access.go) reads it first to refuse a caller who does not own the project before it
// takes any lock, so a refused write holds up no other.
func ReadOwner(ctx context.Context, q store.Queryer, key string) (*string, error) {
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

// lockProject takes project key's owner lock for the rest of tx; taking it again in tx returns at
// once. The read it guards is a statement of its own after it (store.LockOwner). Its failure is
// the store's, which names the project ("lock project <key>: …"), so it is not wrapped again.
func lockProject(ctx context.Context, tx pgx.Tx, key string) error {
	return store.LockOwner(ctx, tx, store.ProjectOwner(key))
}

// ReadProject answers who may see project key and who changes that, as viewer reads it: viewer is
// the visibility argument every read binds (refs.VisibilityArg), and a project it does not see
// answers ErrProjectNotFound, exactly as a key no project holds.
func ReadProject(ctx context.Context, q store.Queryer, key string, viewer any) (model.ProjectAccess, error) {
	return readProject(ctx, q, key, `p.key = $1 and `+ProjectClause("p.key", "$2"), key, viewer)
}

// readProjectWritten is ReadProject for an access write's own answer: it runs inside the write,
// after the owner's check under the project's lock, and answers what the write left whoever may
// see the project now, so a writer who gave the project away is still told what they wrote.
func readProjectWritten(ctx context.Context, q store.Queryer, key string) (model.ProjectAccess, error) {
	return readProject(ctx, q, key, `p.key = $1`, key)
}

// readProject reads the access of the one project where names, with args, or ErrProjectNotFound.
func readProject(ctx context.Context, q store.Queryer, key, where string, args ...any) (model.ProjectAccess, error) {
	var access model.ProjectAccess
	err := q.QueryRow(ctx, `
		select p.key, coalesce(p.owner, ''), p.visibility,
			array(select principal from project_access where project_key = p.key and principal_kind = 'person' order by principal collate "C"),
			array(select principal from project_access where project_key = p.key and principal_kind = 'group' order by principal collate "C"),
			p.slack_channels, p.slack_channels_changed_at,
			array(select listed.principal from project_access listed
				where listed.project_key = p.key and listed.principal_kind = 'person'
					and not exists (select 1 from people where email = listed.principal)
				order by listed.principal collate "C")
		from projects p
		where `+where, args...).Scan(&access.Project, &access.Owner, &access.Visibility, &access.People, &access.Groups,
		&access.SlackChannels, &access.SlackChannelsChangedAt, &access.NotSignedIn)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.ProjectAccess{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	if err != nil {
		return model.ProjectAccess{}, fmt.Errorf("read the access of project %s: %w", key, err)
	}
	return access, nil
}

// OwnerAllowed answers owner's stored form, the canonical login, when owner may own a project or a
// group: a full member who has signed in. Anyone else - a restricted member, or a login nobody has
// signed in with - is ErrOwnerNotAllowed. Every write that names an owner holds it to this: a
// transfer (SetOwner), a group's write (PutGroup, in test builds alone), and a project's create,
// whose default assignee the insert trigger stores as its owner (projects_owner_from_default; createProject). It
// takes the person's row for share, held until tx ends, so a change of their kind (SetMemberKind,
// which takes the row for update and then reads what they own) waits for the write that makes them
// an owner and refuses them, or commits first and is read here. It takes that row as a lock wait
// (store.ExecLockWaitTag): a passkey sign-in (PrepareInvitedMember) holds it for update through its
// own link's and sessions' lock waits, which wait past the role's default statement_timeout. A
// login whose row the lock found none of is refused before the read, as where one statement locked
// and read the row: a first sign-in that commits the row between the two would be read without its
// lock, and a change of their kind could then make them restricted before this write commits. The
// access migration's fill stored a default assignee as owner without it, so the access routes,
// which read the owner, hold what they read to it too: a stored owner who is not a full member does
// not act as one (api's project_access.go).
func OwnerAllowed(ctx context.Context, tx pgx.Tx, owner string) (string, error) {
	locked, err := store.ExecLockWaitTag(ctx, tx, `select 1 from people where email = $1 for share`, model.CanonicalLogin(owner))
	if err != nil {
		return "", fmt.Errorf("lock a person's row: %w", err)
	}
	if locked.RowsAffected() == 0 {
		return "", errOwnerNotAllowed
	}
	return ownerAllowed(ctx, tx, owner, memberKindQuery)
}

// OwnerAllowedRead answers what OwnerAllowed answers, reading the person's row without the lock, so a
// capability check can ask it on its read-only transaction.
func OwnerAllowedRead(ctx context.Context, q store.Queryer, owner string) (string, error) {
	return ownerAllowed(ctx, q, owner, memberKindQuery)
}

func ownerAllowed(ctx context.Context, q store.Queryer, owner, statement string) (string, error) {
	login := model.CanonicalLogin(owner)
	var kind string
	err := q.QueryRow(ctx, statement, login).Scan(&kind)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read a person's member kind: %w", err)
	}
	if model.MemberKind(kind) != model.MemberFull {
		return "", errOwnerNotAllowed
	}
	return login, nil
}

// SetOwner gives project key to owner, a full member who has signed in, at any time, whoever owned
// it before. It appends project.access_changed in tx, whose principal is the person the project was
// taken from, when that is another: a reader that held the project's rows through its ownership
// alone learns from it that it no longer reads them. Where that person no longer sees the project,
// they lose it (loseProjects). A project its owner already owns is answered as it is, and nothing is
// written: no event, no record, no note.
func SetOwner(ctx context.Context, tx pgx.Tx, ev *events.Broker, key, owner string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	// The project's owner lock comes before the new owner's people row, the order SetMemberKind
	// takes them in, and the previous owner is read under it, the lock updateProject takes before
	// the row, so it is the owner the write replaces.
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
	if previous != "" {
		if err := withdrawUnlistedLinks(ctx, tx, previous); err != nil {
			return model.ProjectAccess{}, model.Event{}, err
		}
		if err := loseProjects(ctx, tx, []string{key}, []string{previous}); err != nil {
			return model.ProjectAccess{}, model.Event{}, err
		}
	}
	return access, event, nil
}

// GiveOwnerless gives project key to owner, as SetOwner does, when the project still has no owner
// under its owner lock, and writes nothing where it has one by then, or no longer exists. It is the
// boot's fill (projectowners.EnsureProjectOwners): a project the access migration left with no owner goes to
// DISPATCH_PROJECT_OWNER_FALLBACK's full member, with the same project.access_changed event and
// project_access_changes record an operator's `envoy-dispatch project-owner` writes. It answers
// that event, the zero event where it wrote nothing, for the caller to record once tx commits.
func GiveOwnerless(ctx context.Context, tx pgx.Tx, ev *events.Broker, key, owner string, by model.Actor) (model.Event, error) {
	if err := lockProject(ctx, tx, key); err != nil {
		return model.Event{}, err
	}
	var owned bool
	err := tx.QueryRow(ctx, `select owner is not null from projects where key = $1`, key).Scan(&owned)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && owned {
		return model.Event{}, nil
	}
	if err != nil {
		return model.Event{}, fmt.Errorf("read whether project %s has an owner: %w", key, err)
	}
	_, event, err := SetOwner(ctx, tx, ev, key, owner, by)
	return event, err
}

// errOwnerNotAllowed is the refusal of a person as an owner: one who is no full member who has
// signed in. It names nobody, since an access route sends its text to the caller
// (api's writeAccessError), and the caller named the person.
var errOwnerNotAllowed = fmt.Errorf("%w: the new owner is not one", ErrOwnerNotAllowed)

// SetVisibility makes project key public or private, a person's switch, and records it as one: a
// row newer than each other one of the project, committed or cancelled, so the pass over the
// private-projects bucket (privateprojects.Writer) can tell the switch from a database that went
// back. A revision has to stand for one switch. So no row changes its state, and where the clock is
// not ahead of the newest row, the next revision is a random step above it: a database that was
// restored can have given the very next number to another switch before. It appends
// project.access_changed in tx. A project that has the visibility already gets no event, since
// nobody loses it, and no switch where its newest one says the same: committed for a private
// project, cancelled or none for a public one. So a write of public cancels a switch that is
// preparing.
// Who may switch it is the caller's to decide first: the project's owner or an administrator
// (api's project_access.go). A switch from public to private records the project as one each
// session whose stored listener list names it reached, at the transaction's commit, through the
// projects table's trigger (record_project_made_private), so a switch made by an SQL statement
// alone records them too; it does not withdraw what sessions read while the project was public. The
// note of it for the secrets broker comes from writeVisibility, so an SQL statement alone writes none.
func SetVisibility(ctx context.Context, tx pgx.Tx, ev *events.Broker, key, visibility string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	if !slices.Contains(model.ProjectVisibilities, visibility) {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w, not %q", ErrVisibilityInput, visibility)
	}
	access, event, err := writeVisibility(ctx, tx, ev, key, visibility, by)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	state := switchCancelled
	if visibility == model.ProjectPrivate {
		state = switchCommitted
	}
	if event.ID == 0 {
		projects, err := readPrivacy(ctx, tx, map[string]int64{key: 0}, `named.key is not null`)
		if err != nil {
			return model.ProjectAccess{}, model.Event{}, err
		}
		if says := projects[key]; says.Explained() && says.NewestState != switchPreparing {
			return access, event, nil
		}
	}
	if err := addSwitch(ctx, tx, key, state, by); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return access, event, nil
}

// writeVisibility also writes a note for the secrets broker where the project turns private.
func writeVisibility(ctx context.Context, tx pgx.Tx, ev *events.Broker, key, visibility string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	if err := lockProject(ctx, tx, key); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	access, err := readProjectWritten(ctx, tx, key)
	if err != nil || access.Visibility == visibility {
		return access, model.Event{}, err
	}
	if visibility == model.ProjectPrivate {
		if err := noteTurnedPrivate(ctx, tx, key); err != nil {
			return model.ProjectAccess{}, model.Event{}, err
		}
	}
	if err := updateProject(ctx, tx, key, `update projects set visibility = $2 where key = $1`, visibility); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return appendProjectChange(ctx, tx, ev, key, model.AccessVisibilityChanged, "", by)
}

// lockSlackChannels takes, for the rest of tx, the one lock every write of a project's Slack
// channels takes before it reads any project's list, so two writes naming one channel for two
// private projects cannot both read the other's list as it was and both commit. It comes after the
// project's owner lock (lockProject, which LockForAccessWrite also takes) in the order every access
// write takes its locks, and a project's row is written only under that project's owner lock.
func lockSlackChannels(ctx context.Context, tx pgx.Tx) error {
	if _, err := advisorystore.LockSlackChannels().Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock the Slack channels: %w", err)
	}
	return nil
}

// SharedSlackChannel answers the first of channels, by id, that a private project other than key
// lists, and that project, the first by key when several do; "" for both when none does.
func SharedSlackChannel(ctx context.Context, q store.Queryer, key string, channels []string) (channel, other string, err error) {
	err = q.QueryRow(ctx, `
		select key, c from projects, unnest(slack_channels) c
		where visibility = 'private' and key <> $1 and c = any($2)
		order by c, key limit 1
	`, key, channels).Scan(&other, &channel)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("read the private projects listing the Slack channels of project %s: %w", key, err)
	}
	return channel, other, nil
}

// Restricts answers whether anything is hidden from anyone: a project is private or a person is a
// restricted member.
func Restricts(ctx context.Context, q store.Queryer) (bool, error) {
	var restricts bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from projects where visibility is distinct from 'public')
			or exists (select 1 from people where member_kind = 'restricted')
	`).Scan(&restricts); err != nil {
		return false, fmt.Errorf("read whether any project or person is restricted: %w", err)
	}
	return restricts, nil
}

// updateProject writes one column of project key's row after the project's owner lock, the order
// store.LockOwner's contract names: the lock and then the row. Written first, the row would be held
// while the append waits for the lock, and a holder of the lock that writes the row next, as an
// issue create does, would wait for it in turn (TestAProjectWriteTakesTheOwnerLockBeforeTheRow).
// A caller that holds the lock already, the routes after LockForAccessWrite, takes it again at once.
func updateProject(ctx context.Context, tx pgx.Tx, key, statement string, value any) error {
	if err := lockProject(ctx, tx, key); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, statement, key, value)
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
		name := strings.TrimSpace(principal)
		if !ValidGroupName(name) {
			return "", fmt.Errorf("%w: %q is no group name", ErrPrincipalInput, name)
		}
		return name, nil
	}
	return "", fmt.Errorf("%w: a principal is a person or a group, not %q", ErrPrincipalInput, kind)
}

// AddPrincipal names a person or a group on project key's access list. A group must exist. It
// appends project.access_changed in tx. A project whose list names the principal already is
// answered as it is, and nothing is written: no event, no record.
func AddPrincipal(ctx context.Context, tx pgx.Tx, ev *events.Broker, key, kind, principal string, by model.Actor) (model.ProjectAccess, model.Event, error) {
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
	var project, group, already, inserted bool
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
			exists (select 1 from already), exists (select 1 from inserted), (select rows from size)
	`, key, kind, name, by, MaxPrincipals).Scan(&project, &group, &already, &inserted, &size); err != nil {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("list a %s on project %s: %w", kind, key, err)
	}
	switch {
	case !project:
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	case !group:
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %s", ErrGroupNotFound, name)
	case already:
		access, err := readProjectWritten(ctx, tx, key)
		return access, model.Event{}, err
	case !inserted:
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: project %s names %d already", ErrListFull, key, size)
	}
	change := model.AccessPersonAdded
	if kind == PrincipalGroup {
		change = model.AccessGroupAdded
	}
	return appendProjectChange(ctx, tx, ev, key, change, name, by)
}

// RemovePrincipal takes a person or a group off project key's access list; one the list does not
// name leaves it as it was. It appends project.access_changed in tx, whose record names the
// principal only where the list did, so nobody is told of a loss that they did not have. Each person
// the list admitted through the principal who no longer sees the project loses it (loseProjects).
func RemovePrincipal(ctx context.Context, tx pgx.Tx, ev *events.Broker, key, kind, principal string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	name, err := principalOf(kind, principal)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := lockProject(ctx, tx, key); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	var project, listed bool
	var admitted []string
	if err := tx.QueryRow(ctx, `
		with target as (
			select key from projects where key = $1
		), removed as (
			delete from project_access
			where project_key = $1 and principal_kind = $2 and principal = $3 and exists (select 1 from target)
			returning 1
		)
		select exists (select 1 from target), exists (select 1 from removed),
			case when not exists (select 1 from removed) then '{}'::text[]
				when $2 = 'person' then array[$3::text]
				else `+admittedGroupMembersSQL("$3")+` end
	`, key, kind, name).Scan(&project, &listed, &admitted); err != nil {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("take a %s off project %s: %w", kind, key, err)
	}
	if !project {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	change := model.AccessPersonRemoved
	if kind == PrincipalGroup {
		change = model.AccessGroupRemoved
	} else if len(admitted) != 0 {
		if err := withdrawUnlistedLinks(ctx, tx, name); err != nil {
			return model.ProjectAccess{}, model.Event{}, err
		}
	}
	var removed string
	if listed {
		removed = name
	}
	access, event, err := appendProjectChange(ctx, tx, ev, key, change, removed, by)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := loseProjects(ctx, tx, []string{key}, admitted); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return access, event, nil
}

func admittedGroupMembersSQL(nameExpr string) string {
	return `array(select member.person from access_group_members member
		where member.group_name = ` + nameExpr + `)`
}

// SessionProof is what the broker says of a session's name beside a token that names the session
// and a person. A token keeps the person that it, or the grant it was made from, was given, also
// after the broker gives the name to another person, so the token alone does not say whose session
// it is now.
type SessionProof int

const (
	// ProofUnasked is a token whose answer can be one that Dispatch kept from before a handover of
	// the session's name.
	ProofUnasked SessionProof = iota
	// ProofHeld is a token for which the broker, asked again for this proof, named no other person
	// as the holder of the session's name.
	ProofHeld
	// ProofHeldByAnother is a token whose session's name another person holds, by the same answer.
	ProofHeldByAnother
)

// ErrSessionHolderUnasked is TieSession's answer, with nothing written, to a proof that would take
// the session from another person and is ProofUnasked. The broker is asked under none of the locks
// of TieSession, so the caller asks it and calls again.
var ErrSessionHolderUnasked = errors.New("the session is another person's, and the broker was not asked who holds its name")

// TieSession records a broker-proved session's canonical login (model.CanonicalLogin), and answers
// whether login is the session's sole newest owner after it. It preserves every past owner for
// SessionContentClause and appends a tie only when login is not the sole newest owner. A proof of
// ProofHeldByAnother makes nobody the newest of a session that has an owner: it is recorded just
// before the newest one, once. Every other new tie is strictly later than the previous one, even
// if the database clock did not advance. The person lock orders the tie with project access
// changes, and the session lock orders proofs of the same session across processes
// (lockSessionTie). A separate statement reads the newest rows after the locks are held, so it
// sees ties committed while it waited.
// A committed change announces itself on events.SessionAccessChannel.
func TieSession(ctx context.Context, pool *store.Pool, session, login string, proof SessionProof) (newest bool, err error) {
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		newest, err = TieSessionIn(ctx, tx, session, login, proof)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("tie a session to its person: %w", err)
	}
	return newest, nil
}

// TieSessionIn is TieSession in the caller's transaction tx, which must be read committed: under a
// stricter isolation the statement after the locks does not see a tie committed while they waited.
func TieSessionIn(ctx context.Context, tx pgx.Tx, session, login string, proof SessionProof) (newest bool, err error) {
	if err := lockSessionTie(ctx, tx, session, login); err != nil {
		return false, err
	}
	if err := tx.QueryRow(ctx, `
		with held as (
			select coalesce(bool_and(login = $2), false) as tied, coalesce(bool_and(login = $2), true) or $3 as newest,
				max(first_at) as at
			from (`+newestSessionOwners("$1")+`) newest
		), written as (
			insert into session_owners (session_id, login, first_at)
			select $1, $2, case when newest then greatest(clock_timestamp(), at + interval '1 microsecond')
				else at - interval '1 microsecond' end
			from held
			where not tied and (newest or $4 and not exists (
				select 1 from session_owners where session_id = $1 and login = $2))
			returning 1
		)
		select newest, (select `+events.AnnounceSessionAccess+`::text from written) from held
	`, session, login, proof == ProofHeld, proof == ProofHeldByAnother).Scan(&newest, nil); err != nil {
		return false, err
	}
	if !newest && proof == ProofUnasked {
		return false, ErrSessionHolderUnasked
	}
	return newest, nil
}

func lockSessionTie(ctx context.Context, sender advisorystore.BatchSender, session, login string) error {
	batch := &pgx.Batch{}
	var locks advisorystore.Batch
	locks.Queue(batch, advisorystore.LockSessionOwnerShared(login))
	locks.Queue(batch, advisorystore.LockSessionTie(session))
	return locks.Send(ctx, sender, batch).Close()
}

// newestSessionOwners selects the newest session_owners rows, login and first_at, of the session
// the SQL expression session names: every row of its latest first_at, so two persons tied at one
// time are both read.
func newestSessionOwners(session string) string {
	return `
	select login, first_at from public.session_owners
	where session_id = ` + session + ` order by first_at desc fetch first row with ties
`
}

// SessionOfAnotherPersonSQL is SessionOfAnotherPerson as an SQL condition over two SQL
// expressions, session and login, for a statement that judges many sessions at once (the event
// log's reads of a direct conversation's events). A null session names no session and is false.
func SessionOfAnotherPersonSQL(session, login string) string {
	return `exists (select 1 from (` + newestSessionOwners(session) + `) newest where newest.login <> ` + login + `)`
}

// SessionOfAnotherPerson reports whether any newest tie names a person other than login.
// An untied session answers false. If different people share the newest timestamp, each
// is refused until a new proof records one owner. login is canonical (model.CanonicalLogin).
func SessionOfAnotherPerson(ctx context.Context, q store.Queryer, session, login string) (bool, error) {
	var another bool
	if err := q.QueryRow(ctx, `select `+SessionOfAnotherPersonSQL("$1", "$2"), session, login).Scan(&another); err != nil {
		return false, fmt.Errorf("read whose session %q is: %w", session, err)
	}
	return another, nil
}

// SessionOfPersonSQL is SessionOfPerson as an SQL condition over two SQL expressions, session and login.
func SessionOfPersonSQL(session, login string) string {
	return `(select coalesce(bool_and(newest.login = ` + login + `), false) from (` + newestSessionOwners(session) + `) newest)`
}

// SessionOfPerson reports whether the newest ties of session all name login. An untied session
// answers false, so this is not the opposite of SessionOfAnotherPerson. login is canonical
// (model.CanonicalLogin).
func SessionOfPerson(ctx context.Context, q store.Queryer, session, login string) (bool, error) {
	defer Span(ctx)()
	var own bool
	if err := q.QueryRow(ctx, `select `+SessionOfPersonSQL("$1", "$2"), session, login).Scan(&own); err != nil {
		return false, fmt.Errorf("read whether the session %q is a person's own: %w", session, err)
	}
	return own, nil
}

// appendProjectChange appends the event naming change on project key, records beside it what the
// change named (recordProjectChanges), and reads the project's access as tx left it, which the
// write answers. principal is the person or group a list change added or took off the list, the
// person an owner change took the project from (empty when it had none), and empty for any other
// change.
func appendProjectChange(ctx context.Context, tx pgx.Tx, ev *events.Broker, key, change, principal string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	access, err := readProjectWritten(ctx, tx, key)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	event, err := ev.Append(ctx, tx, projectChangeEvent(key, change, access.Visibility, by))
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
// project, the change and the project's visibility after the write alone
// (model.ProjectAccessEventPayload), to which the broker adds the project's delivery-rank revision
// as it stores the event.
func projectChangeEvent(key, change, visibility string, by model.Actor) model.Event {
	return model.ProjectAccessChanged.New(model.Event{ProjectKey: &key}, by.Recorded(),
		model.ProjectAccessEventPayload{Project: key, Change: change, Visibility: visibility})
}

// recordProjectChanges writes, in tx, the server's own record of each project.access_changed of
// eventIDs (project_access_changes): principal, which the change named, and the owner and visibility
// of the event's project as tx left them. The payload names neither the principal nor the owner,
// since every reader of the project's events reads it; LossesSince reads this record, and no route
// serves it.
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
