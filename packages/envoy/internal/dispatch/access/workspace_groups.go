package access

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/rolefront"
)

// WorkspaceGroupPrefix begins the name of each group that Dispatch keeps from the group set that the
// role front's feed reads from Google Workspace (PutWorkspaceGroups). PutGroup and DeleteGroup
// refuse such a name.
const WorkspaceGroupPrefix = "workspace."

// WorkspaceGroupOwner is the owner of every workspace group. It names nobody, since no person writes
// such a group: access_groups requires an owner, and none of its readers asks who owns a group.
const WorkspaceGroupOwner = "workspace"

// WorkspaceGroupSetMaxAge is how old the Workspace read of the group set that Dispatch holds may be
// before the set gives no member: past it, WorkspaceGroupMembers answers ErrGroupSetStale and
// ExpireWorkspaceGroups empties every workspace group.
const WorkspaceGroupSetMaxAge = 15 * time.Minute

// ErrGroupSetStale is the answer to a read of a workspace group's members while Dispatch holds no
// group set that Google Workspace was read for within WorkspaceGroupSetMaxAge.
var ErrGroupSetStale = errors.New("Dispatch holds no group set that Google Workspace was read for in the last 15 minutes")

// ErrGroupAddressInput refuses a group address that names no workspace group: another domain than
// the role front's, or a local part that makes no group name (WorkspaceGroupName).
var ErrGroupAddressInput = errors.New("a group of the set is an address of the role front's domain whose local part makes a group name")

// GroupSetOutdatedError refuses a group set whose Workspace read is not after that of the set
// Dispatch holds: Held is when that one was read.
type GroupSetOutdatedError struct {
	Held time.Time
	Told time.Time
}

func (e *GroupSetOutdatedError) Error() string {
	return fmt.Sprintf("Dispatch holds a group set read at %s, which this one, read at %s, is not newer than; nothing was written",
		e.Held.UTC().Format(time.RFC3339Nano), e.Told.UTC().Format(time.RFC3339Nano))
}

// IsWorkspaceGroup reports whether name is the name of a workspace group (WorkspaceGroupPrefix).
func IsWorkspaceGroup(name string) bool { return strings.HasPrefix(name, WorkspaceGroupPrefix) }

// WorkspaceGroupName is the name Dispatch keeps the group address under: WorkspaceGroupPrefix and the
// address's local part, one name for each address. It refuses, as ErrGroupAddressInput, an address
// whose domain is not domain, and one whose name is no group name (ValidGroupName). The address is
// read in its stored form (model.CanonicalLogin).
func WorkspaceGroupName(address, domain string) (string, error) {
	local, addressDomain, found := strings.Cut(model.CanonicalLogin(address), "@")
	switch {
	case !found || domain == "" || addressDomain != model.CanonicalLogin(domain):
		return "", fmt.Errorf("%w: %q is no address of the domain %s", ErrGroupAddressInput, address, domain)
	case local == "" || !ValidGroupName(WorkspaceGroupPrefix+local):
		return "", fmt.Errorf("%w: %q makes no group name: %s and the local part are at most 63 lowercase letters, digits, dots, underscores and dashes",
			ErrGroupAddressInput, address, WorkspaceGroupPrefix)
	}
	return WorkspaceGroupPrefix + local, nil
}

// WorkspaceGroupSet is a group set as Dispatch keeps it: when Google Workspace was read for it, and
// the members of each group by the name WorkspaceGroupName gives it, in their stored form
// (PersonPrincipal). PutWorkspaceGroups keeps AsOf to the microsecond, as Postgres keeps a time, and
// compares it and answers it so.
type WorkspaceGroupSet struct {
	AsOf   time.Time
	Groups map[string][]string
}

// WorkspaceGroupsWritten is what PutWorkspaceGroups or ExpireWorkspaceGroups changed: the groups
// whose members it wrote, in name order, and the access_group.changed event of each.
type WorkspaceGroupsWritten struct {
	AsOf    time.Time
	Changed []string
	Events  []model.Event
}

const workspaceGroupSetLockName = "workspace-group-set:"

// PutWorkspaceGroups makes set the members of the workspace groups, as by told it at now. It refuses,
// as *GroupSetOutdatedError, a set whose AsOf is not after that of the set Dispatch holds, and then
// writes nothing. Each group of set gets exactly its members; each workspace group that set does not
// name keeps its name, so the access lists that name it stay, and loses every member. A set read more
// than WorkspaceGroupSetMaxAge before now gives no member either: its AsOf is stored, and every group
// is emptied, as ExpireWorkspaceGroups would empty it. It writes only the groups whose members change,
// appends access_group.changed for each, announces the change of access once when one changed, and
// each member it takes out of a group loses projects they no longer see once all groups reflect set
// (loseProjects).
//
// It takes the transaction's advisory lock for the whole set first, using a key that cannot name a
// group. It then takes the name lock of every group it may write, in name order (LockGroupName).
func PutWorkspaceGroups(ctx context.Context, tx pgx.Tx, ev *events.Broker, set WorkspaceGroupSet, now time.Time, by model.Actor) (WorkspaceGroupsWritten, error) {
	if err := LockGroupName(ctx, tx, workspaceGroupSetLockName); err != nil {
		return WorkspaceGroupsWritten{}, err
	}
	asOf := set.AsOf.Truncate(time.Microsecond)
	var stored time.Time
	err := tx.QueryRow(ctx, `
		insert into workspace_group_set as held (as_of, told_at, told_by) values ($1, $2, $3)
		on conflict (one) do update set as_of = excluded.as_of, told_at = excluded.told_at, told_by = excluded.told_by
		where held.as_of < excluded.as_of
		returning as_of
	`, asOf, now, by.Recorded().ID).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		var held time.Time
		if err := tx.QueryRow(ctx, `select as_of from workspace_group_set`).Scan(&held); err != nil {
			return WorkspaceGroupsWritten{}, fmt.Errorf("read the group set held: %w", err)
		}
		return WorkspaceGroupsWritten{}, &GroupSetOutdatedError{Held: held, Told: asOf}
	}
	if err != nil {
		return WorkspaceGroupsWritten{}, fmt.Errorf("store the group set's read time: %w", err)
	}
	want := set.Groups
	if now.Sub(stored) > WorkspaceGroupSetMaxAge {
		want = nil
	}
	written, err := fillWorkspaceGroups(ctx, tx, ev, want, by)
	written.AsOf = stored
	return written, err
}

// ExpireWorkspaceGroups empties every workspace group that has a member while the group set Dispatch
// holds was read more than WorkspaceGroupSetMaxAge before now, or no set is held, as the server's
// own actor. It takes the same advisory lock as PutWorkspaceGroups before reading the set. It
// changes nothing while the set is younger.
func ExpireWorkspaceGroups(ctx context.Context, tx pgx.Tx, ev *events.Broker, now time.Time) (WorkspaceGroupsWritten, error) {
	if err := LockGroupName(ctx, tx, workspaceGroupSetLockName); err != nil {
		return WorkspaceGroupsWritten{}, err
	}
	var asOf time.Time
	switch err := tx.QueryRow(ctx, `select as_of from workspace_group_set`).Scan(&asOf); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return WorkspaceGroupsWritten{}, fmt.Errorf("read the group set held: %w", err)
	case now.Sub(asOf) <= WorkspaceGroupSetMaxAge:
		return WorkspaceGroupsWritten{AsOf: asOf}, nil
	}
	var anyMember bool
	if err := tx.QueryRow(ctx, `select exists (select from access_group_members where starts_with(group_name, $1))`, WorkspaceGroupPrefix).Scan(&anyMember); err != nil {
		return WorkspaceGroupsWritten{}, fmt.Errorf("read whether a workspace group has a member: %w", err)
	}
	if !anyMember {
		return WorkspaceGroupsWritten{AsOf: asOf}, nil
	}
	written, err := fillWorkspaceGroups(ctx, tx, ev, nil, workspaceGroupExpiry)
	written.AsOf = asOf
	return written, err
}

var workspaceGroupExpiry = model.Actor{Kind: "system", ID: "dispatch-workspace-group-expiry"}

// WorkspaceGroupMembers answers the members of workspace group name, in their stored form and order,
// none where no such group is held, or ErrGroupSetStale while the set Dispatch holds was read more
// than WorkspaceGroupSetMaxAge before now, or no set is held. It reads the age itself, so its answer
// does not wait for ExpireWorkspaceGroups.
func WorkspaceGroupMembers(ctx context.Context, q store.Queryer, name string, now time.Time) ([]string, error) {
	var asOf time.Time
	var members []string
	err := q.QueryRow(ctx, `
		select held.as_of, array(select person from access_group_members where group_name = $1 order by person collate "C")
		from workspace_group_set held
	`, name).Scan(&asOf, &members)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrGroupSetStale
	case err != nil:
		return nil, fmt.Errorf("read the members of group %s: %w", name, err)
	case now.Sub(asOf) > WorkspaceGroupSetMaxAge:
		return nil, fmt.Errorf("%w: it was read at %s", ErrGroupSetStale, asOf.UTC().Format(time.RFC3339))
	}
	return members, nil
}

// AdminRole is the role of the role front whose group's members administer this Dispatch under
// DISPATCH_ROLE_FRONT=enforce, in place of DISPATCH_ADMINS.
const AdminRole = "admin"

// RoleGroupDomain is the domain of the role front's group addresses (DISPATCH_ROLE_GROUP), the one
// domain whose groups the group set gives; "" while front is off.
func RoleGroupDomain(front rolefront.Front) string {
	_, domain, _ := strings.Cut(front.Group(AdminRole), "@")
	return domain
}

// Admins answers the administrators of this Dispatch at now: listed (DISPATCH_ADMINS) while front
// is off, and under DISPATCH_ROLE_FRONT=enforce the members of the workspace group of the role
// AdminRole, or ErrGroupSetStale while no group set read within WorkspaceGroupSetMaxAge is held.
func Admins(ctx context.Context, q store.Queryer, front rolefront.Front, listed []string, now time.Time) ([]string, error) {
	if !front.Enforced() {
		return listed, nil
	}
	name, err := WorkspaceGroupName(front.Group(AdminRole), RoleGroupDomain(front))
	if err != nil {
		return nil, err
	}
	return WorkspaceGroupMembers(ctx, q, name, now)
}

func fillWorkspaceGroups(ctx context.Context, tx pgx.Tx, ev *events.Broker, want map[string][]string, by model.Actor) (WorkspaceGroupsWritten, error) {
	rows, err := tx.Query(ctx, `select name from access_groups where starts_with(name, $1)`, WorkspaceGroupPrefix)
	if err != nil {
		return WorkspaceGroupsWritten{}, fmt.Errorf("read the workspace groups: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return WorkspaceGroupsWritten{}, fmt.Errorf("read the workspace groups: %w", err)
	}
	names := slices.AppendSeq(held, maps.Keys(want))
	slices.Sort(names)
	names = slices.Compact(names)
	for _, name := range names {
		if err := LockGroupName(ctx, tx, name); err != nil {
			return WorkspaceGroupsWritten{}, err
		}
	}
	current := make(map[string][]string, len(held))
	rows, err = tx.Query(ctx, `
		select g.name, array(select person from access_group_members where group_name = g.name order by person collate "C")
		from access_groups g where g.name = any($1)
	`, names)
	if err != nil {
		return WorkspaceGroupsWritten{}, fmt.Errorf("read the members of the workspace groups: %w", err)
	}
	var name string
	var members []string
	if _, err := pgx.ForEachRow(rows, []any{&name, &members}, func() error {
		current[name] = slices.Clone(members)
		return nil
	}); err != nil {
		return WorkspaceGroupsWritten{}, fmt.Errorf("read the members of the workspace groups: %w", err)
	}
	var written WorkspaceGroupsWritten
	type lossCheck struct {
		projects []string
		people   []string
	}
	var lossChecks []lossCheck
	for _, name := range names {
		people := sortedPeople(want[name])
		had, exists := current[name]
		if exists && slices.Equal(had, people) {
			continue
		}
		change := model.AccessGroupUpdated
		if !exists {
			if _, err := tx.Exec(ctx, `insert into access_groups (name, owner) values ($1, $2)`, name, WorkspaceGroupOwner); err != nil {
				return WorkspaceGroupsWritten{}, fmt.Errorf("make group %s: %w", name, err)
			}
			change = model.AccessGroupCreated
		}
		gone, listing, err := writeGroupMembers(ctx, tx, name, people)
		if err != nil {
			return WorkspaceGroupsWritten{}, err
		}
		event, err := ev.Append(ctx, tx, groupChangeEvent(name, change, by))
		if err != nil {
			return WorkspaceGroupsWritten{}, fmt.Errorf("append access_group.changed: %w", err)
		}
		if err := loseProjects(ctx, tx, listing, gone); err != nil {
			return WorkspaceGroupsWritten{}, err
		}
		written.Changed = append(written.Changed, name)
		written.Events = append(written.Events, event)
	}
	for _, check := range lossChecks {
		if err := loseProjects(ctx, tx, check.projects, check.people); err != nil {
			return WorkspaceGroupsWritten{}, err
		}
	}
	if len(written.Changed) == 0 {
		return written, nil
	}
	return written, store.AnnounceAccessChange(ctx, tx)
}

func sortedPeople(people []string) []string {
	sorted := append(make([]string, 0, len(people)), people...)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}

func writeGroupMembers(ctx context.Context, tx pgx.Tx, name string, people []string) (gone, listing []string, err error) {
	if err := tx.QueryRow(ctx, `
		with gone as (
			delete from access_group_members where group_name = $1 and person <> all($2)
			returning person
		), kept as (
			insert into access_group_members (group_name, person)
			select $1, person from unnest($2::text[]) as person
			on conflict do nothing
		)
		select array(select gone.person from gone),
			array(select project_key from project_access where principal_kind = 'group' and principal = $1)
	`, name, people).Scan(&gone, &listing); err != nil {
		return nil, nil, fmt.Errorf("write the members of group %s: %w", name, err)
	}
	slices.Sort(listing)
	return gone, listing, nil
}
