//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The release that closes tables to the request role first has the database name another role for the build before
// (roleStepVersion), then waits for the transactions that began under the old name (roleWaitVersion). search_records is
// the first table that it closes.
const (
	roleStepVersion    = 20261225163010
	roleWaitVersion    = 20261225163011
	firstClosedVersion = 20261225192310
	firstClosedTable   = "search_records"
)

const roleProject = "ROLE"

func newRoleBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	builds := newTwoBuildsOnThePreviousSchema(t)
	if migrateRead[bool](t, builds.database, `select exists (select from schema_migrations where version = $1)`, roleStepVersion) {
		t.Skipf("the %s holds migration %d already, so this release is not the one that takes its rights", builds.previousName(), roleStepVersion)
	}
	if !migrateRead[bool](t, builds.database, `select exists (select from pg_policies where schemaname = 'public')`) {
		t.Skipf("the %s serves each request as the tables' owner, whom no right and no policy of this release refuses", builds.previousName())
	}
	return builds
}

var sqlState = regexp.MustCompile(`SQLSTATE ([0-9A-Z]{5})`)

// refusedStatements are the lines of log that name a statement which the database refused. Not among them is a lost race,
// a lock that did not come in time or a statement that was cancelled: the server tries those again.
func refusedStatements(log string) []string {
	var refused []string
	for line := range strings.Lines(log) {
		if slices.ContainsFunc(sqlState.FindAllStringSubmatch(line, -1), func(state []string) bool {
			return !slices.Contains([]string{"40", "55", "57"}, state[1][:2])
		}) {
			refused = append(refused, strings.TrimSpace(line))
		}
	}
	return refused
}

type roleRoll struct {
	builds         *twoBuilds
	issue          string
	rounds, logged int
}

func startRoleRoll(t *testing.T, builds *twoBuilds) *roleRoll {
	t.Helper()
	previous := builds.startPrevious(t, nil)
	previous.createProject(t, roleProject, "Written while the release rolls out")
	issue, _ := previous.createIssueIn(t, roleProject, "The issue of round 0", "The lighthouse stands.")
	return &roleRoll{builds: builds, issue: issue}
}

func (r *roleRoll) apply(t *testing.T, versions ...int) {
	t.Helper()
	if _, err := r.builds.database.MigrateVersions(testwait.Context(t), nil, versions); err != nil {
		t.Fatalf("apply the migrations %v beside the %s: %v", versions, r.builds.previousName(), err)
	}
}

func (r *roleRoll) pending(t *testing.T) []pgmigrate.Migration {
	t.Helper()
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := pgmigrate.ReadRecorded(testwait.Context(t), r.builds.database.Pool, "schema_migrations")
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(set, func(migration pgmigrate.Migration) bool {
		return slices.ContainsFunc(recorded, func(row pgmigrate.Recorded) bool { return row.Version == migration.Version })
	})
}

// round signs a new person in to the build before and has them write, read, change and search. It answers one line for each
// answer that is no success, for a search that leaves no record, and for each refused statement in the build's log.
func (r *roleRoll) round(t *testing.T, when string) []string {
	t.Helper()
	p, name := r.builds.previous(), r.builds.previousName()
	r.rounds++
	login := fmt.Sprintf("round-%d@example.com", r.rounds)
	var faults []string
	send := func(method, route, path, body string, header http.Header, status int) httpAnswer {
		t.Helper()
		answer := p.send(t, method, path, body, header)
		if answer.status != status {
			faults = append(faults, fmt.Sprintf("%s, the %s answers %s %s with %s, want %d", when, name, method, route, answer, status))
		}
		return answer
	}
	issue := "/api/v1/issues/" + r.issue
	send(http.MethodPost, "/api/v1/issues/{key}/comments under an Idempotency-Key", issue+"/comments",
		jsonBody(t, map[string]string{"body": "Said " + when + "."}), asKeyed(login, fmt.Sprintf("round-%d", r.rounds)), http.StatusCreated)
	send(http.MethodGet, "/api/v1/issues/{key}", issue, "", asUser(login), http.StatusOK)
	send(http.MethodPatch, "/api/v1/issues/{key}", issue,
		jsonBody(t, map[string]string{"title": fmt.Sprintf("The issue of round %d", r.rounds)}), asUser(login), http.StatusOK)
	found := send(http.MethodGet, "/api/v1/search", "/api/v1/search?"+url.Values{"q": {"lighthouse"}, "project": {roleProject}}.Encode(), "",
		asUser(login), http.StatusOK)

	news := func() string {
		log := p.Output.String()
		return log[min(r.logged, len(log)):]
	}
	var search struct {
		ID string `json:"search_id"`
	}
	if err := json.Unmarshal(found.body, &search); err == nil && search.ID != "" {
		if stored := testwait.Until(t, "the record of a search, or its refusal in the log", func() (bool, bool) {
			stored := migrateRead[bool](t, r.builds.database, `select exists (select from search_records where id = $1::uuid)`, search.ID)
			return stored, stored || len(refusedStatements(news())) > 0
		}); !stored {
			faults = append(faults, fmt.Sprintf("%s, a search through the %s leaves no record", when, name))
		}
	}
	log := news()
	r.logged += len(log)
	for _, line := range refusedStatements(log) {
		faults = append(faults, fmt.Sprintf("%s, the log of the %s names a refused statement: %s", when, name, line))
	}
	return faults
}

// TestTheEarlierBuildWritesAfterEachMigrationOfTheRelease: servers of the build before go on while a release applies its
// migrations, so each state in between has to take their writes too. A search is stored after its answer, and a failure
// to store it stands in the log alone.
func TestTheEarlierBuildWritesAfterEachMigrationOfTheRelease(t *testing.T) {
	t.Parallel()
	builds := newRoleBuilds(t)
	dispatchSlots.reserve(t, 1)
	roll := startRoleRoll(t, builds)
	if faults := roll.round(t, "on its own schema"); len(faults) > 0 {
		t.Fatal(strings.Join(faults, "\n"))
	}
	pending := roll.pending(t)
	faulty := 0
	for _, migration := range pending {
		roll.apply(t, migration.Version)
		if faults := roll.round(t, "after "+migration.Name); len(faults) > 0 {
			t.Error(strings.Join(faults, "\n"))
			if faulty++; faulty == 5 {
				t.Fatal("the rounds after the later migrations are left out")
			}
		}
	}
	t.Logf("the %s served a round after each of %d migrations", builds.previousName(), len(pending))
	stop(t, builds.previous())

	t.Run("control: with "+firstClosedTable+" closed before the role step, a search leaves no record", func(t *testing.T) {
		roll := startRoleRoll(t, newRoleBuilds(t))
		at := slices.IndexFunc(pending, func(migration pgmigrate.Migration) bool { return migration.Version == firstClosedVersion })
		if at < 0 {
			t.Fatalf("migration %d is not pending on the schema of the %s", firstClosedVersion, builds.previousName())
		}
		roll.apply(t, firstClosedVersion)
		faults := roll.round(t, "after "+pending[at].Name)
		if want := "after " + pending[at].Name + ", a search"; !slices.ContainsFunc(faults, func(fault string) bool { return strings.HasPrefix(fault, want) }) {
			t.Errorf("the round answers %q, want a line that begins with %q", faults, want)
		}
	})
}

const heldOpen = "Held open while the function is replaced."

// holdOpenFunction holds the transaction of a comment open until the test gives its lock back, then writes to
// firstClosedTable in that transaction, under the role that the transaction began with.
const holdOpenFunction = `
	create schema if not exists twobuild_harness;
	grant usage on schema twobuild_harness to dispatch_app;
	create table twobuild_harness.held_open (role text not null);
	grant insert on twobuild_harness.held_open to dispatch_app;
	create function twobuild_harness.hold_open() returns trigger language plpgsql as $$
	begin
		perform pg_advisory_xact_lock(163010, 163011);
		insert into twobuild_harness.held_open values (current_user);
		insert into public.` + firstClosedTable + ` (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only,
			page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
		values (gen_random_uuid(), now(), '/api/v1/search', 'user', 'alice', 'held', 'held', false, '{}', false, 20, 0, false, '', '{}', '{}', '[]', 0, 'ok', '1');
		return null;
	end $$;
	create trigger twobuild_hold_open after insert on public.comments
		for each row when (new.body = '` + heldOpen + `') execute function twobuild_harness.hold_open();`

// heldOpenFaults replaces the function while a transaction of the build before is open, applies the other migrations of
// after up to the one that closes firstClosedTable, and lets the transaction end once it was open for some seconds more.
func heldOpenFaults(t *testing.T, builds *twoBuilds, after ...int) []string {
	t.Helper()
	const open = 3 * time.Second
	ctx := testwait.Context(t)
	database, name := builds.database, builds.previousName()
	roll := startRoleRoll(t, builds)
	migrateSQL(t, database, holdOpenFunction)
	holder, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	const letGo = `select pg_advisory_unlock_all()`
	if _, err := holder.Exec(ctx, `select pg_advisory_lock(163010, 163011)`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = holder.Exec(ctx, letGo) }()

	logged := len(builds.previous().Output.String())
	comment := builds.previous().requestInBackground(http.MethodPost, "/api/v1/issues/"+roll.issue+"/comments",
		jsonBody(t, map[string]string{"body": heldOpen}), asUser(dispatchTestLogin))
	testwait.Eventually(t, "the earlier build's transaction to be held open", func() bool {
		return migrateRead[bool](t, database, `select exists (select from pg_locks
			where locktype = 'advisory' and classid = 163010 and objid = 163011 and not granted)`)
	})
	migrated := make(chan error, 1)
	go func() {
		_, err := database.MigrateVersions(ctx, nil, append([]int{roleStepVersion, firstClosedVersion}, after...))
		migrated <- err
	}()
	recorded := func(version int) bool {
		return migrateRead[bool](t, database, `select exists (select from schema_migrations where version = $1)`, version)
	}
	testwait.Eventually(t, "the function to be replaced", func() bool {
		if replaced := recorded(roleStepVersion); replaced || len(migrated) == 0 {
			return replaced
		}
		t.Fatalf("the release ended before it replaced the function: %v", <-migrated)
		return false
	})
	for replaced := time.Now(); time.Since(replaced) < open && !recorded(firstClosedVersion); {
		time.Sleep(50 * time.Millisecond)
	}
	var faults []string
	if recorded(firstClosedVersion) {
		faults = append(faults, fmt.Sprintf("%s is closed while a transaction of the %s is open that began before", firstClosedTable, name))
	}
	if _, err := holder.Exec(ctx, letGo); err != nil {
		t.Fatal(err)
	}
	if answer := comment.await(t, time.Minute, "the write that was held open", builds.previous()); answer.status != http.StatusCreated {
		faults = append(faults, fmt.Sprintf("the %s answers the write that was held open with %s, want 201", name, answer))
	}
	if err := testwait.Receive(t, "the release to go on once the transaction ended", migrated); err != nil {
		t.Fatalf("apply the migrations beside the open transaction: %v", err)
	}
	for _, line := range refusedStatements(builds.previous().Output.String()[logged:]) {
		faults = append(faults, fmt.Sprintf("the log of the %s names a refused statement: %s", name, line))
	}
	return faults
}

// TestNoTableIsClosedBeforeTheEarlierBuildsOpenTransactionEnds: a transaction keeps the role that it began with, so one
// that was open when the function was replaced goes on as dispatch_app and must still find each table open.
func TestNoTableIsClosedBeforeTheEarlierBuildsOpenTransactionEnds(t *testing.T) {
	t.Parallel()
	builds := newRoleBuilds(t)
	dispatchSlots.reserve(t, 1)
	if faults := heldOpenFaults(t, builds, roleWaitVersion); len(faults) > 0 {
		t.Error(strings.Join(faults, "\n"))
	} else if roles := queryRows(t, builds, "read the role of the held transaction", `select role from twobuild_harness.held_open`); !slices.Equal(roles, []string{store.RequestRole}) {
		t.Errorf("the transaction that was held open worked as %q, want %s: it shows nothing of a role that the release takes rights from", roles, store.RequestRole)
	}
	stop(t, builds.previous())

	t.Run("control: without the wait the database refuses the open transaction", func(t *testing.T) {
		faults := heldOpenFaults(t, newRoleBuilds(t))
		if !slices.ContainsFunc(faults, func(fault string) bool {
			return strings.Contains(fault, "SQLSTATE 42501") && strings.Contains(fault, firstClosedTable)
		}) {
			t.Errorf("the held transaction ends with %q, want a refusal with SQLSTATE 42501 that names %s", faults, firstClosedTable)
		}
	})
}
