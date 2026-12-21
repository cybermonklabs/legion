package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// `envoy-dispatch native-removal-turn-off` maps the turn-off command's answers to its exit codes: a
// missing --approval and a missing DATABASE_URL are usage errors, exit 2, before anything connects;
// a refusal, beside a live process that reports the value on, prints the unmet fact and exits 1,
// deleting nothing; and once every live process reports off it deletes the turn-on record, prints
// what it deleted and recorded, and exits 0.
func TestTheNativeRemovalTurnOffCommandMapsItsAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	run := func(env map[string]string, args ...string) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(context.Background(), append([]string{"native-removal-turn-off"}, args...), envGetter(env), &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	withDatabase := map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()}
	const giver, link = "a person", "https://dispatch.example/INFRA-1/comment/answer"

	if code, printed := run(withDatabase, "--approved-by", giver); code != 2 || !strings.Contains(printed, "--approval") {
		t.Fatalf("with no --approval: exit %d, printed %q; want exit 2 naming --approval", code, printed)
	}
	if code, printed := run(map[string]string{}, "--approved-by", giver, "--approval", link); code != 2 || !strings.Contains(printed, "DATABASE_URL") {
		t.Fatalf("with no DATABASE_URL: exit %d, printed %q; want exit 2 naming DATABASE_URL", code, printed)
	}

	recorded := writeTurnOnRecord(t, database)
	if _, err := database.Pool.Exec(t.Context(), `insert into native_removal_turn_off (build_commit) values ($1)`, latchTestCommit); err != nil {
		t.Fatalf("write the turn-off record: %v", err)
	}
	instance := uuid.NewString()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, native_removal_protocol,
			native_removal_setting, heartbeat_at)
		values ($1, 'reports-on', '', '{a-key}', $2, 1, 'on', now() + interval '1 day')`, instance, store.OwnerLockProtocol); err != nil {
		t.Fatalf("register a live process reporting on: %v", err)
	}
	if code, printed := run(withDatabase, "--approved-by", giver, "--approval", link); code != 1 || !strings.Contains(printed, instance) {
		t.Fatalf("beside a live process reporting on: exit %d, printed %q; want exit 1 naming process %s", code, printed, instance)
	}
	if after := readTurnOnRecord(t, database); after == nil {
		t.Fatal("the refused turn-off deleted the turn-on record")
	}

	if _, err := database.Pool.Exec(t.Context(), `update server_processes set native_removal_setting = 'off' where instance = $1`, instance); err != nil {
		t.Fatalf("report the value off: %v", err)
	}
	code, printed := run(withDatabase, "--approved-by", giver, "--approval", link)
	if code != 0 || !strings.Contains(printed, recorded.Commit) || !strings.Contains(printed, giver) || !strings.Contains(printed, link) {
		t.Fatalf("with every live process reporting off: exit %d, printed %q; want exit 0 naming the deleted record's commit %s and the approval",
			code, printed, recorded.Commit)
	}
	if after := readTurnOnRecord(t, database); after != nil {
		t.Fatalf("after the turn-off the turn-on record reads %+v, want it gone", *after)
	}
}
