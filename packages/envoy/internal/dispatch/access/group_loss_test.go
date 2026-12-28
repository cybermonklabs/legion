package access

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	erin  = "erin@other.example"
	frank = "frank@other.example"
	gina  = "gina@other.example"
)

func putGroup(broker *events.Broker, name string, members ...string) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		_, _, err := PutGroup(context.Background(), tx, broker, name, olga, members, model.Actor{Kind: "user", ID: olga})
		return err
	}
}

func deleteGroup(broker *events.Broker, name string) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		_, err := DeleteGroup(context.Background(), tx, broker, name, model.Actor{Kind: "user", ID: olga})
		return err
	}
}

func removeGroup(broker *events.Broker, project, name string) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		if _, err := LockForAccessWrite(context.Background(), tx, project, name, ""); err != nil {
			return err
		}
		_, _, err := RemovePrincipal(context.Background(), tx, broker, project, PrincipalGroup, name, model.Actor{Kind: "user", ID: olga})
		return err
	}
}

func seedSQL(t *testing.T, database *store.Store, statements string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statements); err != nil {
		t.Fatalf("seed the groups: %v", err)
	}
}

func requireOwed(t *testing.T, database *store.Store, want map[string]int64) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select email, generation from machine_login_revocations where done_at is null`)
	if err != nil {
		t.Fatalf("read the owed revocations: %v", err)
	}
	got := map[string]int64{}
	var email string
	var generation int64
	if _, err := pgx.ForEachRow(rows, []any{&email, &generation}, func() error {
		got[email] = generation
		return nil
	}); err != nil {
		t.Fatalf("read the owed revocations: %v", err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("the owed revocations by person and generation are %v, want %v", got, want)
	}
}

func TestALossThroughAGroupOwesTheRevocationOfTheMachineLogins(t *testing.T) {
	broker := events.NewBroker()
	bobAlone, nobody := map[string]int64{bob: 1}, map[string]int64{}
	for _, test := range []struct {
		name, seed string
		write      func(pgx.Tx) error
		want       map[string]int64
	}{
		{"the group loses its members", "", putGroup(broker, "crew"), bobAlone},
		{"the project's list loses the group", "", removeGroup(broker, "OTHER", "crew"), bobAlone},
		{"the group is deleted", "", deleteGroup(broker, "crew"), bobAlone},
		{"the group keeps them", "", putGroup(broker, "crew", dave, bob), nobody},
		{"a list that does not name the group", "", removeGroup(broker, "PRIV", "crew"), nobody},
		{"a group that no list names", `delete from project_access where principal_kind = 'group'`, putGroup(broker, "crew"), nobody},
		{"a second project that only the group gave them", `
			insert into project_access (project_key, principal_kind, principal, added_by)
				values ('PRIV', 'group', 'crew', '{"kind":"user","id":"olga@example.com"}')
		`, putGroup(broker, "crew"), map[string]int64{bob: 1, erin: 1, frank: 1, gina: 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := seedAccess(t)
			seedSQL(t, database, `
				insert into people (email, member_kind) values
					('erin@other.example', 'restricted'), ('frank@other.example', 'restricted'), ('gina@other.example', 'restricted');
				insert into access_groups (name, owner) values ('team', 'olga@example.com');
				insert into access_group_members (group_name, person) values
					('crew', 'erin@other.example'), ('crew', 'frank@other.example'), ('crew', 'gina@other.example'),
					('crew', 'newbie@example.com'), ('team', 'frank@other.example');
				insert into project_access (project_key, principal_kind, principal, added_by) values
					('OTHER', 'person', 'erin@other.example', '{"kind":"user","id":"olga@example.com"}'),
					('OTHER', 'group', 'team', '{"kind":"user","id":"olga@example.com"}');
				update projects set owner = 'gina@other.example' where key = 'OTHER';
			`)
			seedSQL(t, database, test.seed)
			committed(t, database, test.write)
			requireOwed(t, database, test.want)
		})
	}
}

func TestAMemberMadeRestrictedKeepsTheProjectsOfTheirGroups(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name, seed string
		sees       []string
		owed       map[string]int64
	}{
		{"and loses a public project", "", []string{"OTHER"}, map[string]int64{dave: 1}},
		{"and loses nothing where a group gives them each project they saw", `
			insert into project_access (project_key, principal_kind, principal, added_by)
				values ('PUB', 'group', 'crew', '{"kind":"user","id":"olga@example.com"}')
		`, []string{"OTHER", "PUB"}, map[string]int64{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := seedAccess(t)
			seedSQL(t, database, test.seed)
			committed(t, database, func(tx pgx.Tx) error {
				_, err := SetMemberKind(ctx, tx, dave, model.MemberRestricted)
				return err
			})
			viewer, err := Resolve(ctx, database.Pool, cookie(dave))
			if err != nil || !viewer.Restricted || !slices.Equal(viewer.Sees, test.sees) {
				t.Errorf("dave made restricted reads as %+v, %v, want a restricted member who sees %v", viewer, err, test.sees)
			}
			requireOwed(t, database, test.owed)
		})
	}
}

func openTx(t *testing.T, database *store.Store) (pgx.Tx, uint32) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	return tx, tx.Conn().PgConn().PID()
}

func startWrite(tx pgx.Tx, write func(pgx.Tx) error) <-chan error {
	done := make(chan error, 1)
	go func() {
		defer tx.Rollback(context.Background())
		if err := write(tx); err != nil {
			done <- err
			return
		}
		done <- tx.Commit(context.Background())
	}()
	return done
}

func startQueued(t *testing.T, database *store.Store, holder pgx.Tx, what string, write func(pgx.Tx) error) <-chan error {
	t.Helper()
	tx, pid := openTx(t, database)
	done := startWrite(tx, write)
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
		t.Fatalf("%s answered %v before it queued behind the held lock", what, err)
	}
	return done
}

func requireFree(t *testing.T, database *store.Store, what string, lock func(pgx.Tx) error) {
	t.Helper()
	if err := inTx(t, database, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `set local lock_timeout = '10s'`); err != nil {
			return err
		}
		return lock(tx)
	}); err != nil {
		t.Errorf("another write of %s while a group write waits for an approval: %v, want its locks free", what, err)
	}
}

func lockForWrite(project, group string) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		if err := LockGroupName(context.Background(), tx, group); err != nil {
			return err
		}
		return lockProject(context.Background(), tx, project)
	}
}

const twoGroupsOfTheSamePeople = `
	delete from project_access where principal = 'bob@other.example';
	insert into people (email, member_kind) values ('erin@other.example', 'restricted');
	insert into access_groups (name, owner) values ('team', 'olga@example.com');
	insert into access_group_members (group_name, person) values
		('crew', 'erin@other.example'), ('team', 'erin@other.example'), ('team', 'bob@other.example');
	insert into project_access (project_key, principal_kind, principal, added_by) values
		('PRIV', 'group', 'team', '{"kind":"user","id":"olga@example.com"}');
`

func TestSeveralPeoplesApprovalLocksAreTakenInOneOrder(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	lock := func(people ...string) func(pgx.Tx) error {
		return func(tx pgx.Tx) error { return store.LockMachineLoginApprovals(ctx, tx, people...) }
	}
	approval, _ := openTx(t, database)
	defer approval.Rollback(ctx)
	if _, err := store.HoldMachineLoginApprovals(ctx, approval, bob); err != nil {
		t.Fatalf("hold bob's approval lock: %v", err)
	}
	first := startQueued(t, database, approval, "the locks of bob and erin", lock(bob, erin))
	second := startQueued(t, database, approval, "the locks of erin and bob", lock(erin, bob))
	if err := approval.Rollback(ctx); err != nil {
		t.Fatalf("let bob's approval lock go: %v", err)
	}
	for what, done := range map[string]<-chan error{"the locks of bob and erin": first, "the locks of erin and bob": second} {
		if err := testwait.Receive(t, what+" to be taken", done); err != nil {
			t.Errorf("%s: %v, want them taken: two writes that name the same people in opposite order wait in no cycle", what, err)
		}
	}
}

func TestTwoGroupWritesOverTheSamePeopleWaitForAnApprovalHoldingNoOtherLock(t *testing.T) {
	ctx := context.Background()
	broker := events.NewBroker()
	for _, test := range []struct {
		name          string
		first, second func(pgx.Tx) error
	}{
		{"both take them out", putGroup(broker, "crew", dave), putGroup(broker, "team")},
		{"a delete, and a removal from a list", deleteGroup(broker, "crew"), removeGroup(broker, "PRIV", "team")},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := seedAccess(t)
			seedSQL(t, database, twoGroupsOfTheSamePeople)
			approval, _ := openTx(t, database)
			defer approval.Rollback(ctx)
			if _, err := store.HoldMachineLoginApprovals(ctx, approval, bob); err != nil {
				t.Fatalf("hold bob's approval lock: %v", err)
			}
			first := startQueued(t, database, approval, "the write of crew", test.first)
			second := startQueued(t, database, approval, "the write of team", test.second)
			requireFree(t, database, "crew and OTHER", lockForWrite("OTHER", "crew"))
			requireFree(t, database, "team and PRIV", lockForWrite("PRIV", "team"))
			if err := approval.Rollback(ctx); err != nil {
				t.Fatalf("let bob's approval lock go: %v", err)
			}
			for what, done := range map[string]<-chan error{"the write of crew": first, "the write of team": second} {
				if err := testwait.Receive(t, what+" to finish once the approval did", done); err != nil {
					t.Errorf("%s: %v, want it written", what, err)
				}
			}
			requireOwed(t, database, map[string]int64{bob: 2, erin: 2})
		})
	}
}

func TestAGroupWriteAndARemovalByNameWaitForEachOtherInNoCycle(t *testing.T) {
	ctx := context.Background()
	broker := events.NewBroker()
	removal := func(tx pgx.Tx) error {
		if _, err := LockForAccessWrite(ctx, tx, "PRIV", "", bob); err != nil {
			return err
		}
		owes, err := RemovalOwes(ctx, tx, "PRIV", bob)
		if err != nil || !owes {
			return errors.Join(err, errors.New("the removal of bob from PRIV owes nothing"))
		}
		if _, _, err := RemovePrincipal(ctx, tx, broker, "PRIV", PrincipalPerson, bob, model.Actor{Kind: "user", ID: olga}); err != nil {
			return err
		}
		return store.RecordMachineLoginRevocation(ctx, tx, bob)
	}
	for _, test := range []struct {
		name          string
		first, second func(pgx.Tx) error
		what          string
		free          func(pgx.Tx) error
	}{
		{"the removal first", removal, putGroup(broker, "crew", dave), "crew", lockForWrite("OTHER", "crew")},
		{"the group write first", putGroup(broker, "crew", dave), removal, "PRIV", func(tx pgx.Tx) error { return lockProject(ctx, tx, "PRIV") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := seedAccess(t)
			open, _ := openTx(t, database)
			defer open.Rollback(ctx)
			if err := test.first(open); err != nil {
				t.Fatalf("the first write: %v", err)
			}
			second := startQueued(t, database, open, "the second write", test.second)
			requireFree(t, database, test.what, test.free)
			if err := open.Commit(ctx); err != nil {
				t.Fatalf("commit the first write: %v", err)
			}
			if err := testwait.Receive(t, "the second write to finish once the first committed", second); err != nil {
				t.Fatalf("the second write: %v, want it written", err)
			}
			requireOwed(t, database, map[string]int64{bob: 2})
		})
	}
}

func TestTwoGroupWritesThatEachTakeOneOfTwoWaysInOweTheRevocation(t *testing.T) {
	ctx := context.Background()
	broker := events.NewBroker()
	race := func(t *testing.T, inFlight bool) (*store.Store, error) {
		t.Helper()
		database := seedAccess(t)
		seedSQL(t, database, `
			insert into access_groups (name, owner) values ('team', 'olga@example.com');
			insert into access_group_members (group_name, person) values ('team', 'bob@other.example');
			insert into project_access (project_key, principal_kind, principal, added_by)
				values ('OTHER', 'group', 'team', '{"kind":"user","id":"olga@example.com"}');
		`)
		open, _ := openTx(t, database)
		defer open.Rollback(ctx)
		if err := putGroup(broker, "crew", dave)(open); err != nil {
			t.Fatalf("take bob out of crew: %v", err)
		}
		second := startQueued(t, database, open, "the write of team", putGroup(broker, "team"))
		if inFlight {
			approval, _ := openTx(t, database)
			defer approval.Rollback(ctx)
			if _, err := store.HoldMachineLoginApprovals(ctx, approval, bob); err != nil {
				t.Fatalf("hold bob's approval lock while neither write has found a loss: %v", err)
			}
		}
		if err := open.Commit(ctx); err != nil {
			t.Fatalf("commit the write of crew: %v", err)
		}
		return database, testwait.Receive(t, "the write of team to finish once the write of crew committed", second)
	}
	t.Run("the one that commits last records it", func(t *testing.T) {
		database, err := race(t, false)
		if err != nil {
			t.Fatalf("take bob out of team: %v", err)
		}
		requireOwed(t, database, map[string]int64{bob: 1})
	})
	t.Run("or is refused while an approval is in flight", func(t *testing.T) {
		database, err := race(t, true)
		if !errors.Is(err, store.ErrMachineLoginApprovalInFlight) {
			t.Errorf("take bob out of team while an approval of his is in flight: %v, want ErrMachineLoginApprovalInFlight", err)
		}
		if team, err := ReadGroup(ctx, database.Pool, "team"); err != nil || !slices.Equal(team.Members, []string{bob}) {
			t.Errorf("team after the refused write = %+v, %v, want bob still in it", team, err)
		}
		requireOwed(t, database, map[string]int64{})
	})
}
