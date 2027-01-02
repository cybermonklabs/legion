package main

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/rolefront"
)

const workspaceAdminGroup = "workspace.access-dispatch-admin"

func putWorkspaceSet(t *testing.T, database *store.Store, asOf time.Time, admins ...string) {
	t.Helper()
	ctx := context.Background()
	set := access.WorkspaceGroupSet{AsOf: asOf, Groups: map[string][]string{workspaceAdminGroup: admins}}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := access.PutWorkspaceGroups(ctx, tx, events.NewBroker(), set, time.Now(), model.Actor{Kind: "system", ID: "role-front-group-feed"})
		return err
	}); err != nil {
		t.Fatalf("put the group set read at %s: %v", asOf, err)
	}
}

// TestTheRestoreWriterHasNoAdministratorWhileTheGroupSetIsStale: the writer of the private
// projects gives a project the database lost to the first administrator that restoreAdmins
// answers. With the role front off that is DISPATCH_ADMINS; under enforce it is the admin group of
// a group set read in the last 15 minutes, and no one while the set is missing or older, whatever
// DISPATCH_ADMINS lists. Control: restoreAdmins that answers DISPATCH_ADMINS on ErrGroupSetStale
// fails the missing and the old set.
func TestTheRestoreWriterHasNoAdministratorWhileTheGroupSetIsStale(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	front, err := rolefront.Enforce("access-dispatch-{role}@example.com", "wp-")
	if err != nil {
		t.Fatal(err)
	}
	listed := []string{"olga@example.com"}
	off := &startupState{database: database, boot: bootConfig{Admins: listed}}
	enforce := &startupState{database: database, boot: bootConfig{Admins: listed, RoleFront: front}}
	if got := off.restoreAdmins(ctx, database.Pool); !slices.Equal(got, listed) {
		t.Fatalf("off: the restore writer's administrators are %v, want DISPATCH_ADMINS %v", got, listed)
	}
	if got := enforce.restoreAdmins(ctx, database.Pool); got != nil {
		t.Fatalf("enforce with no group set: the restore writer's administrators are %v, want none", got)
	}
	putWorkspaceSet(t, database, time.Now().Add(-16*time.Minute), "carol@example.com")
	if got := enforce.restoreAdmins(ctx, database.Pool); got != nil {
		t.Fatalf("enforce with a set read 16 minutes ago: the restore writer's administrators are %v, want none", got)
	}
	putWorkspaceSet(t, database, time.Now(), "carol@example.com")
	if got := enforce.restoreAdmins(ctx, database.Pool); !slices.Equal(got, []string{"carol@example.com"}) {
		t.Fatalf("enforce with a fresh set: the restore writer's administrators are %v, want the admin group, carol", got)
	}
}

// TestTheExpiryEmptiesTheWorkspaceGroupsOfAnOldSetAndSaysSo: the expiry job leaves a set read 14
// minutes ago alone, and empties every workspace group of a set read 16 minutes ago in one
// transaction with one warning that names the count, the read time and the age.
//
//nolint:paralleltest // It reads the default logger, which logtest.SetDefault replaces.
func TestTheExpiryEmptiesTheWorkspaceGroupsOfAnOldSetAndSaysSo(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	read := time.Now().Add(-14 * time.Minute)
	putWorkspaceSet(t, database, read, "carol@example.com")
	var logs bytes.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	expireWorkspaceGroups(ctx, database.Pool, events.NewBroker(), read.Add(14*time.Minute))
	members := func() []string {
		t.Helper()
		got, err := access.WorkspaceGroupMembers(ctx, database.Pool, workspaceAdminGroup, read.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := members(); !slices.Equal(got, []string{"carol@example.com"}) || logs.Len() != 0 {
		t.Fatalf("after the expiry at 14 minutes the admin group holds %v and the log reads %q; want carol and no line", got, logs.String())
	}
	expireWorkspaceGroups(ctx, database.Pool, events.NewBroker(), read.Add(16*time.Minute))
	line := logs.String()
	if got := members(); len(got) != 0 || strings.Count(line, "\n") != 1 || !strings.Contains(line, "groups=1") ||
		!strings.Contains(line, "as_of="+read.UTC().Format(time.RFC3339)) || !strings.Contains(line, "age=16m0s") {
		t.Fatalf("after the expiry at 16 minutes the admin group holds %v and the log reads %q; want none and one line naming 1 group, the read time and the age 16m0s", got, line)
	}
}

// TestTheExpiryStartsOnlyUnderEnforce: with the role front unset or off, startup starts no expiry
// of the workspace groups, so Dispatch neither reads nor writes the group store; under enforce it
// starts the job in every process role. Control: the enforced startup records the job.
func TestTheExpiryStartsOnlyUnderEnforce(t *testing.T) {
	t.Parallel()
	enforce, err := rolefront.Enforce("access-dispatch-{role}@example.com", "wp-")
	if err != nil {
		t.Fatal(err)
	}
	off, err := rolefront.Load(func(setting string) string {
		return map[string]string{"MODE": "off", "GROUP": "access-dispatch-{role}@example.com", "PREFIX": "wp-"}[setting]
	}, "MODE", "GROUP", "PREFIX")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	database := storetest.Open(t)
	name := jobs[jobWorkspaceGroupExpiry].name
	for _, row := range []struct {
		mode  string
		front rolefront.Front
		want  bool
	}{{"unset", rolefront.Front{}, false}, {"off", off, false}, {"enforce", enforce, true}} {
		state := &startupState{ctx: ctx, database: database, broker: events.NewBroker(), boot: bootConfig{RoleFront: row.front}, runner: jobRunner{roles: roles.All}}
		state.startWorkspaceGroupExpiry()
		if got := slices.Contains(state.runner.started, name); got != row.want {
			t.Errorf("front %s: startup started %q, want the %s job started %t", row.mode, state.runner.started, name, row.want)
		}
	}
}
