//go:build testhooks

package access

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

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

// PutGroup makes group name, or writes it again: its owner, a full member, and exactly members. It
// appends access_group.changed in tx. Who may write the group is the caller's to decide first. A
// write that makes the group, or gives it to another owner, is refused with ErrGroupsPerOwnerFull
// when that owner holds model.MaxGroupsPerOwner groups already (roomForAGroup); a write that keeps
// the owner is not. Each member it takes out of the group who no longer sees a project whose list
// names the group leaves that project on every session tied to them as a project it reached
// (accessrule.RecordReachedProjects).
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
	leaving, err := admittedGroupMembers(ctx, tx, name)
	if err != nil {
		return model.AccessGroup{}, model.Event{}, err
	}
	leaving = slices.DeleteFunc(leaving, func(person string) bool { return slices.Contains(people, person) })
	if err := accessrule.LockSessionOwners(ctx, tx, leaving); err != nil {
		return model.AccessGroup{}, model.Event{}, err
	}
	if err := NoteChange(ctx, tx); err != nil {
		return model.AccessGroup{}, model.Event{}, err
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
	if err := accessrule.RecordReachedProjects(ctx, tx, listing, gone); err != nil {
		return model.AccessGroup{}, model.Event{}, err
	}
	return group, event, nil
}

func roomForAGroup(ctx context.Context, tx pgx.Tx, owner string) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('dispatch-group-owner'), hashtext($1))`, owner); err != nil {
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
// (store.LockOwners) before it deletes, so the record of each change it writes beside the
// event (recordProjectChanges: the project's owner and visibility) carries every write the lock
// ordered first. AddPrincipal takes the group's name before it lists the group, so no project joins
// them meanwhile, but one that a statement by hand adds, whose lock the delete takes when it finds it.
// It appends one project.access_changed for each project, in key order, and then
// access_group.changed, all in tx. Who may delete the group is the caller's to decide first. Each
// member the group admitted to those projects who no longer sees one leaves it on every session
// tied to them as a project it reached (accessrule.RecordReachedProjects); the members are read
// before the delete, which takes them with the group.
func DeleteGroup(ctx context.Context, tx pgx.Tx, ev *events.Broker, name string, by model.Actor) ([]model.Event, error) {
	if err := LockGroupName(ctx, tx, name); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select project_key from project_access where principal_kind = 'group' and principal = $1`, name)
	if err != nil {
		return nil, fmt.Errorf("read the projects that list group %s: %w", name, err)
	}
	listing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects that list group %s: %w", name, err)
	}
	if err := lockProjectsListing(ctx, tx, name, listing); err != nil {
		return nil, err
	}
	admitted, err := admittedGroupMembers(ctx, tx, name)
	if err != nil {
		return nil, err
	}
	if err := accessrule.LockSessionOwners(ctx, tx, admitted); err != nil {
		return nil, err
	}
	if err := NoteChange(ctx, tx); err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `delete from access_groups where name = $1`, name)
	if err != nil {
		return nil, fmt.Errorf("delete group %s: %w", name, err)
	}
	if tag.RowsAffected() == 0 {
		return nil, fmt.Errorf("%w: %s", ErrGroupNotFound, name)
	}
	rows, err = tx.Query(ctx, `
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
	if err := lockProjectsListing(ctx, tx, name, projects); err != nil {
		return nil, err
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
	if err := accessrule.RecordReachedProjects(ctx, tx, projects, admitted); err != nil {
		return nil, err
	}
	return appended, nil
}

func lockProjectsListing(ctx context.Context, tx pgx.Tx, group string, projects []string) error {
	owners := make([]store.Owner, len(projects))
	for index, project := range projects {
		owners[index] = store.ProjectOwner(project)
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return fmt.Errorf("lock the projects that list group %s: %w", group, err)
	}
	return nil
}
