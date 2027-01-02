//go:build testhooks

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
)

// PrincipalGroup is the kind of principal that an access list stores for a group.
const PrincipalGroup = "group"

// ErrGroupNotFound is the refusal of a name that no group has.
var ErrGroupNotFound = errors.New("no group has this name")

// groupName is the form of a group's name, which access_groups' own check repeats.
var groupName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidGroupName reports whether name is the name of a group: lowercase letters, digits, dots,
// underscores and dashes, starting with a letter or digit, at most 63 long.
func ValidGroupName(name string) bool { return groupName.MatchString(name) }

// MaxGroupMembers is how many people a group holds at most.
const MaxGroupMembers = 1000

// The refusals of PutGroup.
var (
	ErrGroupFull          = fmt.Errorf("a group holds at most %d members", MaxGroupMembers)
	ErrGroupsPerOwnerFull = fmt.Errorf("an owner holds at most %d groups", model.MaxGroupsPerOwner)
)

const groupMembersSQL = `array(select person from access_group_members where group_name = g.name order by person collate "C"),
			array(select member.person from access_group_members member
				where member.group_name = g.name and not exists (select 1 from people where email = member.person)
				order by member.person collate "C")`

// ReadGroup answers one group, ErrGroupNotFound when no row holds its name.
func ReadGroup(ctx context.Context, q store.Queryer, name string) (model.AccessGroup, error) {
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

// LockGroupName takes, for the rest of tx, the lock that orders every write of group name.
func LockGroupName(ctx context.Context, tx pgx.Tx, name string) error {
	if _, err := advisorystore.TakeOf(&advisorystore.AccessGroupName, advisorystore.Exclusive, advisorystore.Transaction, name).Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock group %s: %w", name, err)
	}
	return nil
}

// PutGroup makes group name, or writes it again: its owner, a full member, and exactly members. It
// appends access_group.changed in tx. Who may write the group is the caller's to decide first. A
// write that makes the group, or gives it to another owner, is refused with ErrGroupsPerOwnerFull
// when that owner holds model.MaxGroupsPerOwner groups already (roomForAGroup); a write that keeps
// the owner is not. Each member it takes out of the group who no longer sees a project whose list
// names the group loses that project (loseProjects).
func PutGroup(ctx context.Context, tx pgx.Tx, ev *events.Broker, name, owner string, members []string, by model.Actor) (model.AccessGroup, model.Event, error) {
	if !ValidGroupName(name) {
		return model.AccessGroup{}, model.Event{}, fmt.Errorf("%w: %q is no group name", ErrPrincipalInput, name)
	}
	if err := LockGroupName(ctx, tx, name); err != nil {
		return model.AccessGroup{}, model.Event{}, err
	}
	ownerLogin, err := OwnerAllowed(ctx, tx, owner)
	if err != nil {
		return model.AccessGroup{}, model.Event{}, err
	}
	people := make([]string, 0, len(members))
	for _, member := range members {
		login, err := PersonPrincipal(member)
		if err != nil {
			return model.AccessGroup{}, model.Event{}, err
		}
		people = append(people, login)
	}
	slices.Sort(people)
	people = slices.Compact(people)
	if len(people) > MaxGroupMembers {
		return model.AccessGroup{}, model.Event{}, fmt.Errorf("%w: %d given", ErrGroupFull, len(people))
	}
	var held string
	switch err := tx.QueryRow(ctx, `select owner from access_groups where name = $1`, name).Scan(&held); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return model.AccessGroup{}, model.Event{}, fmt.Errorf("read the owner of group %s: %w", name, err)
	}
	if held != ownerLogin {
		if err := roomForAGroup(ctx, tx, ownerLogin); err != nil {
			return model.AccessGroup{}, model.Event{}, err
		}
	}
	var created bool
	if err := tx.QueryRow(ctx, `
		insert into access_groups (name, owner) values ($1, $2)
		on conflict (name) do update set owner = excluded.owner
		returning xmax = 0
	`, name, ownerLogin).Scan(&created); err != nil {
		return model.AccessGroup{}, model.Event{}, fmt.Errorf("write group %s: %w", name, err)
	}
	var gone, listing []string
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
		return model.AccessGroup{}, model.Event{}, fmt.Errorf("write the members of group %s: %w", name, err)
	}
	group, err := ReadGroup(ctx, tx, name)
	if err != nil {
		return model.AccessGroup{}, model.Event{}, err
	}
	change := model.AccessGroupUpdated
	if created {
		change = model.AccessGroupCreated
	}
	event, err := ev.Append(ctx, tx, groupChangeEvent(name, change, by))
	if err != nil {
		return model.AccessGroup{}, model.Event{}, fmt.Errorf("append access_group.changed: %w", err)
	}
	if err := store.AnnounceAccessChange(ctx, tx); err != nil {
		return model.AccessGroup{}, model.Event{}, err
	}
	slices.Sort(listing)
	if err := loseProjects(ctx, tx, listing, gone); err != nil {
		return model.AccessGroup{}, model.Event{}, err
	}
	return group, event, nil
}

func roomForAGroup(ctx context.Context, tx pgx.Tx, owner string) error {
	if _, err := advisorystore.TakeOf(&advisorystore.GroupOwner, advisorystore.Exclusive, advisorystore.Transaction, owner).Exec(ctx, tx); err != nil {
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
	return model.AccessGroupChanged.New(model.Event{}, by.Recorded(), model.AccessGroupEventPayload{Name: name, Change: change})
}

// DeleteGroup deletes group name and takes it off every access list that named it, so a later
// group of the same name inherits no project. It takes the owner lock of each such project
// (store.LockOwners) before it appends there, so the record of each change it writes beside the
// event (recordProjectChanges: the project's owner and visibility) carries every write the lock
// ordered first, and appends one project.access_changed for each project, in key order, and then
// access_group.changed, all in tx. Who may delete the group is the caller's to decide first. Each
// member the group admitted to those projects who no longer sees one loses it (loseProjects); the
// members are read before the delete, which takes them with the group.
func DeleteGroup(ctx context.Context, tx pgx.Tx, ev *events.Broker, name string, by model.Actor) ([]model.Event, error) {
	if err := LockGroupName(ctx, tx, name); err != nil {
		return nil, err
	}
	var admitted []string
	if err := tx.QueryRow(ctx, `select `+admittedGroupMembersSQL("$1"), name).Scan(&admitted); err != nil {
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
	owners := make([]store.Owner, len(projects))
	for index, project := range projects {
		owners[index] = store.ProjectOwner(project)
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return nil, fmt.Errorf("lock the projects that listed group %s: %w", name, err)
	}
	visibilities := make(map[string]string, len(projects))
	rows, err = tx.Query(ctx, `select key, visibility from projects where key = any($1)`, projects)
	if err != nil {
		return nil, fmt.Errorf("read the visibility of the projects that listed group %s: %w", name, err)
	}
	var key, visibility string
	if _, err := pgx.ForEachRow(rows, []any{&key, &visibility}, func() error {
		visibilities[key] = visibility
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the visibility of the projects that listed group %s: %w", name, err)
	}
	changes := make([]model.Event, 0, len(projects)+1)
	for _, project := range projects {
		changes = append(changes, projectChangeEvent(project, model.AccessGroupRemoved, visibilities[project], by))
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
	if err := loseProjects(ctx, tx, projects, admitted); err != nil {
		return nil, err
	}
	return appended, nil
}

// AddPrincipal names a person, as AddPerson does, or a group that exists on project key's access list.
func AddPrincipal(ctx context.Context, tx pgx.Tx, ev *events.Broker, key, kind, principal string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	if kind == PrincipalPerson {
		return AddPerson(ctx, tx, ev, key, principal, by)
	}
	name, err := groupPrincipal(kind, principal)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	by = by.Recorded()
	if err := lockProject(ctx, tx, key); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	var project, group, already, inserted bool
	var size int
	if err := tx.QueryRow(ctx, `
		with target as (
			select key from projects where key = $1
		), named_group as (
			select 1 from access_groups where name = $3
		), size as (
			select count(*) as rows from project_access where project_key = $1
		), already as (
			select 1 from project_access where project_key = $1 and principal_kind = $2 and principal = $3
		), inserted as (
			insert into project_access (project_key, principal_kind, principal, added_by)
			select $1, $2, $3, $4
			where exists (select 1 from target)
				and exists (select 1 from named_group)
				and not exists (select 1 from already)
				and (select rows from size) < $5
			returning 1
		)
		select exists (select 1 from target), exists (select 1 from named_group),
			exists (select 1 from already), exists (select 1 from inserted), (select rows from size)
	`, key, PrincipalGroup, name, by, MaxPrincipals).Scan(&project, &group, &already, &inserted, &size); err != nil {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("list a group on project %s: %w", key, err)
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
	return appendProjectChange(ctx, tx, ev, key, model.AccessGroupAdded, name, by)
}

// RemovePrincipal takes a person, as RemovePerson does, or a group off project key's access list. Each
// person the list admitted through the group who no longer sees the project loses it (loseProjects).
func RemovePrincipal(ctx context.Context, tx pgx.Tx, ev *events.Broker, key, kind, principal string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	if kind == PrincipalPerson {
		return RemovePerson(ctx, tx, ev, key, principal, by)
	}
	name, err := groupPrincipal(kind, principal)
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
			case when exists (select 1 from removed) then `+admittedGroupMembersSQL("$3")+` else '{}'::text[] end
	`, key, PrincipalGroup, name).Scan(&project, &listed, &admitted); err != nil {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("take a group off project %s: %w", key, err)
	}
	if !project {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	var removed string
	if listed {
		removed = name
	}
	access, event, err := appendProjectChange(ctx, tx, ev, key, model.AccessGroupRemoved, removed, by)
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := loseProjects(ctx, tx, []string{key}, admitted); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return access, event, nil
}

func groupPrincipal(kind, principal string) (string, error) {
	if kind != PrincipalGroup {
		return "", fmt.Errorf("%w: a principal is a person or a group, not %q", ErrPrincipalInput, kind)
	}
	name := strings.TrimSpace(principal)
	if !ValidGroupName(name) {
		return "", fmt.Errorf("%w: %q is no group name", ErrPrincipalInput, name)
	}
	return name, nil
}
