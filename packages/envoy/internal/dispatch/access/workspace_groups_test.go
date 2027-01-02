package access

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolefront"
)

const (
	workspaceAdmins  = "workspace.access-dispatch-admin"
	workspaceReaders = "workspace.readers"
)

var workspaceFeed = model.Actor{Kind: "system", ID: "role-front-group-feed"}

type workspaceRig struct {
	t        *testing.T
	database *store.Store
	broker   *events.Broker
}

func newWorkspaceRig(t *testing.T) workspaceRig {
	t.Helper()
	return workspaceRig{t: t, database: seedAccess(t), broker: events.NewBroker()}
}

func (r workspaceRig) put(asOf, now time.Time, groups map[string][]string) (WorkspaceGroupsWritten, error) {
	r.t.Helper()
	var written WorkspaceGroupsWritten
	err := inTx(r.t, r.database, func(tx pgx.Tx) (err error) {
		written, err = PutWorkspaceGroups(context.Background(), tx, r.broker, WorkspaceGroupSet{AsOf: asOf, Groups: groups}, now, workspaceFeed)
		return err
	})
	return written, err
}

func (r workspaceRig) expire(now time.Time) WorkspaceGroupsWritten {
	r.t.Helper()
	var written WorkspaceGroupsWritten
	if err := inTx(r.t, r.database, func(tx pgx.Tx) (err error) {
		written, err = ExpireWorkspaceGroups(context.Background(), tx, r.broker, now)
		return err
	}); err != nil {
		r.t.Fatalf("expire the workspace groups at %s: %v", now, err)
	}
	return written
}

func (r workspaceRig) stored(group string) []string {
	r.t.Helper()
	var members []string
	if err := r.database.Pool.QueryRow(context.Background(),
		`select array(select person from access_group_members where group_name = $1 order by person collate "C")`, group).Scan(&members); err != nil {
		r.t.Fatalf("read the members of %s: %v", group, err)
	}
	return members
}

// TestTheGroupSetGivesItsMembersForFifteenMinutes is DOORS's clock rule for the set the role
// front's feed sends, measured from the start of the Workspace read (as_of): 14 minutes after it
// the members stand, 16 minutes after it they are refused and the expiry empties every workspace
// group, a fresh set gives them again, and a set read earlier than the held one is refused and
// writes nothing. Control: WorkspaceGroupMembers without its age check admits at 16 minutes.
func TestTheGroupSetGivesItsMembersForFifteenMinutes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newWorkspaceRig(t)
	read := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	members := func(now time.Time) ([]string, error) {
		return WorkspaceGroupMembers(ctx, r.database.Pool, workspaceAdmins, now)
	}
	if got, err := members(read); !errors.Is(err, ErrGroupSetStale) {
		t.Fatalf("before any set the admin group reads %v, %v; want ErrGroupSetStale", got, err)
	}
	set := map[string][]string{workspaceAdmins: {alice}, workspaceReaders: {carol, dave}}
	written, err := r.put(read, read.Add(time.Minute), set)
	if err != nil || !slices.Equal(written.Changed, []string{workspaceAdmins, workspaceReaders}) || len(written.Events) != 2 || !written.AsOf.Equal(read) {
		t.Fatalf("the first set wrote %+v, %v; want both groups made, with an event each, held as of %s", written, err, read)
	}
	if got, err := members(read.Add(14 * time.Minute)); err != nil || !slices.Equal(got, []string{alice}) {
		t.Fatalf("14 minutes after the read the admin group reads %v, %v; want alice", got, err)
	}
	if got, err := members(read.Add(16 * time.Minute)); !errors.Is(err, ErrGroupSetStale) {
		t.Fatalf("16 minutes after the read the admin group reads %v, %v; want ErrGroupSetStale", got, err)
	}
	if expired := r.expire(read.Add(14 * time.Minute)); len(expired.Changed) != 0 || !slices.Equal(r.stored(workspaceReaders), []string{carol, dave}) {
		t.Fatalf("the expiry at 14 minutes emptied %v; want nothing emptied", expired.Changed)
	}
	expired := r.expire(read.Add(16 * time.Minute))
	if !slices.Equal(expired.Changed, []string{workspaceAdmins, workspaceReaders}) || len(r.stored(workspaceAdmins)) != 0 || len(r.stored(workspaceReaders)) != 0 {
		t.Fatalf("the expiry at 16 minutes emptied %v, leaving %v and %v; want both groups empty", expired.Changed, r.stored(workspaceAdmins), r.stored(workspaceReaders))
	}
	if again := r.expire(read.Add(17 * time.Minute)); len(again.Changed) != 0 {
		t.Fatalf("a second expiry emptied %v again; want nothing, the groups are empty", again.Changed)
	}
	fresh := read.Add(16 * time.Minute)
	if written, err := r.put(fresh, fresh.Add(time.Second), set); err != nil || len(written.Changed) != 2 {
		t.Fatalf("a fresh set wrote %+v, %v; want both groups filled again", written, err)
	}
	if got, err := members(fresh.Add(time.Minute)); err != nil || !slices.Equal(got, []string{alice}) {
		t.Fatalf("after a fresh set the admin group reads %v, %v; want alice", got, err)
	}
	for _, older := range []time.Time{read.Add(15 * time.Minute), fresh} {
		_, err := r.put(older, fresh.Add(2*time.Second), map[string][]string{workspaceAdmins: {carol}})
		var outdated *GroupSetOutdatedError
		if !errors.As(err, &outdated) || !outdated.Held.Equal(fresh) {
			t.Fatalf("a set read at %s, not after the held %s, answered %v; want GroupSetOutdatedError naming the held read", older, fresh, err)
		}
	}
	if got, err := members(fresh.Add(time.Minute)); err != nil || !slices.Equal(got, []string{alice}) {
		t.Fatalf("after the refused sets the admin group reads %v, %v; want alice, as the held set gave", got, err)
	}
	late := fresh.Add(time.Second)
	if written, err := r.put(late, late.Add(16*time.Minute), set); err != nil || len(written.Changed) != 2 || len(r.stored(workspaceAdmins)) != 0 {
		t.Fatalf("a set newer than the held one but read 16 minutes ago wrote %+v, %v, leaving %v; want every group emptied", written, err, r.stored(workspaceAdmins))
	}
}

// TestWorkspaceGroupExpiryWaitsForTheFirstSet holds the first PUT open until expiry queues behind
// it. Expiry then sees the fresh set and leaves its members. Without the set lock, expiry returns
// while the first PUT is still open.
func TestWorkspaceGroupExpiryWaitsForTheFirstSet(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newWorkspaceRig(t)
	read := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	put, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the first PUT: %v", err)
	}
	defer put.Rollback(context.Background())
	set := WorkspaceGroupSet{AsOf: read, Groups: map[string][]string{workspaceReaders: {carol}}}
	if _, err := PutWorkspaceGroups(ctx, put, r.broker, set, read, workspaceFeed); err != nil {
		t.Fatalf("write the first set: %v", err)
	}

	expiry, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin expiry: %v", err)
	}
	expiryPID := store.ConnForTest(expiry).PgConn().PID()
	type outcome struct {
		written WorkspaceGroupsWritten
		err     error
	}
	expired := make(chan outcome, 1)
	go func() {
		defer expiry.Rollback(context.Background())
		written, err := ExpireWorkspaceGroups(ctx, expiry, r.broker, read.Add(time.Minute))
		if err == nil {
			err = expiry.Commit(ctx)
		}
		expired <- outcome{written, err}
	}()
	if got, early := storetest.WaitForQueuedBehind(t, put, expiryPID, expired); early {
		t.Fatalf("expiry returned before the first PUT committed: %+v, %v", got.written, got.err)
	}
	if err := put.Commit(ctx); err != nil {
		t.Fatalf("commit the first PUT: %v", err)
	}
	got := testwait.Receive(t, "expiry after the first PUT committed", expired)
	if got.err != nil || !got.written.AsOf.Equal(read) || len(got.written.Changed) != 0 || len(got.written.Events) != 0 {
		t.Fatalf("expiry returned %+v, %v; want the first set held at %s and no changes", got.written, got.err, read)
	}
	if members := r.stored(workspaceReaders); !slices.Equal(members, []string{carol}) {
		t.Fatalf("the workspace readers hold %v after expiry, want [%s]", members, carol)
	}
}

// TestAGroupTheSetNoLongerNamesKeepsItsNameAndLosesItsMembers: a workspace group missing from a
// newer set stays, with no member, so the access lists that name it keep the entry; a member taken
// out loses the project the group gave (access_losses); a set that changes nothing appends nothing.
func TestAGroupTheSetNoLongerNamesKeepsItsNameAndLosesItsMembers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newWorkspaceRig(t)
	read := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	if _, err := r.put(read, read, map[string][]string{workspaceReaders: {carol}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.database.Pool.Exec(ctx, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('OTHER', 'group', $1, '{"kind":"user","id":"olga@example.com"}')`, workspaceReaders); err != nil {
		t.Fatalf("name the group on OTHER's list: %v", err)
	}
	if written, err := r.put(read.Add(time.Minute), read.Add(time.Minute), map[string][]string{workspaceReaders: {carol}}); err != nil || len(written.Changed) != 0 || len(written.Events) != 0 {
		t.Fatalf("an equal set wrote %+v, %v; want nothing written", written, err)
	}
	if written, err := r.put(read.Add(2*time.Minute), read.Add(2*time.Minute), map[string][]string{}); err != nil || !slices.Equal(written.Changed, []string{workspaceReaders}) {
		t.Fatalf("a set without the group wrote %+v, %v; want the group emptied", written, err)
	}
	var kept, lost bool
	if err := r.database.Pool.QueryRow(ctx, `select exists (select from access_groups where name = $1),
		exists (select from access_losses where person = $2 and project = 'OTHER')`, workspaceReaders, carol).Scan(&kept, &lost); err != nil {
		t.Fatal(err)
	}
	if !kept || len(r.stored(workspaceReaders)) != 0 || !lost {
		t.Fatalf("after the set dropped the group: group kept %v, members %v, carol's loss of OTHER noted %v; want kept, none, noted", kept, r.stored(workspaceReaders), lost)
	}
}

// TestMovingBetweenWorkspaceGroupsKeepsProjectAccess moves a person between two groups on the
// same private project's list. Recording losses as each group changes would record a loss during
// the move. The next set drops the person from both groups and must record the loss.
func TestMovingBetweenWorkspaceGroupsKeepsProjectAccess(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newWorkspaceRig(t)
	read := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	if _, err := r.put(read, read, map[string][]string{workspaceAdmins: {carol}, workspaceReaders: nil}); err != nil {
		t.Fatalf("put the first set: %v", err)
	}
	if _, err := r.database.Pool.Exec(ctx, `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('OTHER', 'group', $1, '{"kind":"user","id":"olga@example.com"}'),
		       ('OTHER', 'group', $2, '{"kind":"user","id":"olga@example.com"}')
	`, workspaceAdmins, workspaceReaders); err != nil {
		t.Fatalf("name both groups on OTHER's list: %v", err)
	}
	for _, step := range []struct {
		name      string
		read      time.Time
		groups    map[string][]string
		wantNotes int
	}{
		{"move to the readers", read.Add(time.Minute), map[string][]string{workspaceReaders: {carol}}, 0},
		{"leave both groups", read.Add(2 * time.Minute), nil, 1},
	} {
		if _, err := r.put(step.read, step.read, step.groups); err != nil {
			t.Fatalf("%s: put the next set: %v", step.name, err)
		}
		if admins, readers := r.stored(workspaceAdmins), r.stored(workspaceReaders); len(admins) != 0 || !slices.Equal(readers, step.groups[workspaceReaders]) {
			t.Fatalf("%s: the admin group holds %v and the readers hold %v, want no admins and readers %v", step.name, admins, readers, step.groups[workspaceReaders])
		}
		var notes int
		if err := r.database.Pool.QueryRow(ctx, `
			select count(*) from access_losses where person = $1 and project = 'OTHER'
		`, carol).Scan(&notes); err != nil {
			t.Fatalf("%s: read %s's losses of OTHER: %v", step.name, carol, err)
		}
		if notes != step.wantNotes {
			t.Errorf("%s: found %d loss notes for %s on OTHER, want %d", step.name, notes, carol, step.wantNotes)
		}
	}
}

// TestWorkspaceGroupNameIsOneNameForEachAddressOfTheDomain is DOORS's name mapping: workspace. and
// the local part of an address of the role front's domain, refused for another domain and for a
// local part that makes no group name.
func TestWorkspaceGroupNameIsOneNameForEachAddressOfTheDomain(t *testing.T) {
	t.Parallel()
	const domain = "example.com"
	for _, c := range []struct{ address, want string }{
		{"access-dispatch-admin@example.com", "workspace.access-dispatch-admin"},
		{" Eng.Team@Example.COM ", "workspace.eng.team"},
		{strings.Repeat("a", 53) + "@example.com", "workspace." + strings.Repeat("a", 53)},
		{strings.Repeat("a", 54) + "@example.com", ""},
		{"eng@other.example", ""},
		{"eng@sub.example.com", ""},
		{"example.com", ""},
		{"a+b@example.com", ""},
		{"\u00e9quipe@example.com", ""},
		{"@example.com", "workspace."},
	} {
		got, err := WorkspaceGroupName(c.address, domain)
		switch {
		case c.want == "workspace.":
			if err == nil {
				t.Errorf("%q maps to %q, want a refusal: workspace. alone is no group's name", c.address, got)
			}
		case c.want == "" && (err == nil || !errors.Is(err, ErrGroupAddressInput)):
			t.Errorf("%q maps to %q, %v; want ErrGroupAddressInput", c.address, got, err)
		case c.want != "" && (err != nil || got != c.want):
			t.Errorf("%q maps to %q, %v; want %q", c.address, got, err, c.want)
		}
	}
}

// TestTheAdministratorsAreTheAdminGroupOfAFreshSet: with the role front off, the administrators are
// DISPATCH_ADMINS; under enforce they are the members of the admin role's group while the set is at
// most 15 minutes old, DISPATCH_ADMINS decides nothing, and a missing or old set is
// ErrGroupSetStale, which every caller reads as no administrator. Control: Admins that answers the
// listed administrators under enforce fails the missing-set case.
func TestTheAdministratorsAreTheAdminGroupOfAFreshSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newWorkspaceRig(t)
	read := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	listed := []string{olga}
	if got, err := Admins(ctx, r.database.Pool, rolefront.Front{}, listed, read); err != nil || !slices.Equal(got, listed) {
		t.Fatalf("with the front off the administrators are %v, %v; want DISPATCH_ADMINS, %v", got, err, listed)
	}
	front, err := rolefront.Enforce("access-dispatch-{role}@example.com", "wp-")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Admins(ctx, r.database.Pool, front, listed, read); !errors.Is(err, ErrGroupSetStale) {
		t.Fatalf("under enforce with no set the administrators are %v, %v; want ErrGroupSetStale", got, err)
	}
	if _, err := r.put(read, read, map[string][]string{workspaceAdmins: {alice}}); err != nil {
		t.Fatal(err)
	}
	if got, err := Admins(ctx, r.database.Pool, front, listed, read.Add(14*time.Minute)); err != nil || !slices.Equal(got, []string{alice}) {
		t.Fatalf("under enforce 14 minutes after the read the administrators are %v, %v; want the admin group, alice", got, err)
	}
	if got, err := Admins(ctx, r.database.Pool, front, listed, read.Add(16*time.Minute)); !errors.Is(err, ErrGroupSetStale) {
		t.Fatalf("under enforce 16 minutes after the read the administrators are %v, %v; want ErrGroupSetStale", got, err)
	}
}
