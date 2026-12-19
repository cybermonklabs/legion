//go:build twobuild

package main

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

// The release holding L and not N, the synthetic pair's release holding neither, and the head each
// boot on the two histories that skip L: before-l, history (b), where L was pending over seeded
// rows, and from-empty, history (c), where the head migrated the empty database. The fixture is an
// explicit run's selection, real or synthetic, or, in an ordinary run, the synthetic pair over the
// base DISPATCH_MIGRATION_BASE names (twobuild_supersede_builds_test.go); either way the old
// releases are the base's own code and readers, and a real pair's release holding L is the base
// itself, with no release without L. Each history's database is prepared by the fixture's
// migration-only programs before any release boots on it, as the store's three-way test and the
// supersede-fixture command prepare theirs (pgmigratetest.PrepareSupersedeWitness), and each
// release that boots is observed while it serves (SupersedeWitness.Observe): its /healthz commit,
// the base's for an old release, for the release holding L the case's probes, the skip's rows, the
// synthetic marker's absence, and every schema_migrations row, applied_at included, as the head
// left it. A failed check stops no boot, so a broken skip still reaches the release holding L; the
// verdict (Finalize), after the head's last boot, fails the history naming each. Over before-l the
// release holding L boots first and the head last; over from-empty the head first, then the old
// releases, then the head again (supersedeBootOrder).
//
// In an ordinary run the previous release also migrates the empty database first, the skip then
// runs over that, and the previous release and the head boot again. This extra row always
// migrates the prefix through the version before L with the candidate's own program, reader and
// real migrations. The recorded migration texts are the previous release's, which the base's
// reader may refuse after an edit or a rename the statement rule allows. The fixture histories
// keep the base's program. If a shared
// real migration version has different forward text in the two trees, even after a rename, an
// ordinary run skips history (c) alone, naming the candidate's files: the base's reader may refuse
// the head's text for a cause no supersede has. An explicit run fails that history instead
// (SupersedeFixture.History). With no base named (migrationBase: DISPATCH_MIGRATION_BASE, else a
// release dispatch's TWO_BUILDS_PREVIOUS, else CI's LEGION_BASE_SHA) an ordinary run skips outside
// CI and fails in CI; the previous-release row also skips when DISPATCH_PREVIOUS_BUILD
// is unset.
func TestTheReleaseBeforeBootsOnBothSupersededHistories(t *testing.T) {
	page := lanePage(t)
	scenario := supersedeScenarioOf(t, page)
	f := scenario.fixture
	_, nats := multiprocessNATS(t)
	for _, history := range []string{pgmigratetest.SupersedeBeforeL, pgmigratetest.SupersedeFromEmpty} {
		kind := fmt.Sprintf("the %s pair %s, history %s", f.Pair, f.Superseding.Name, history)
		t.Run(f.Pair+" "+history, func(t *testing.T) {
			// Unlike history (b), a fresh head database records the head's real forward texts, which
			// the unchanged base reader may refuse after an edit or rename under a replaces line.
			if history == pgmigratetest.SupersedeFromEmpty && scenario.selection == nil && len(f.SharedDifferences) > 0 {
				t.Skipf("%s: this tree's real forward migration files %v have different text at versions shared with the base %s: a fresh head database records this tree's texts of them, which the unchanged base reader may refuse",
					kind, f.SharedDifferences, f.Base.Commit)
			}
			url, conn := supersedeRowsDatabase(t, kind)
			run, err := prepareSupersedeRun(t, f, history, kind, scenario.drivers, url, conn)
			if err != nil {
				t.Fatal(err)
			}
			defer run.unfinished(t)
			booted := map[string]bool{}
			for _, release := range supersedeBootOrder(history, f.Pair == pgmigratetest.SupersedeSynthetic) {
				build := scenario.releases[release]
				if booted[release] {
					build.name += ", booted again after the old releases"
				}
				booted[release] = true
				supersedeRowsBoot(t, kind, url, nats, build, func(p *dispatchProcess) { run.observe(t, release, p) })
			}
			if err := run.finalize(t); err != nil {
				t.Error(err)
			}
		})
	}
	if scenario.selection != nil {
		t.Logf("the previous-release row is an ordinary run's: an explicit run's previous build is the fixture's landed build, which the histories above boot")
		return
	}
	// The previous release migrates the empty database first, as laneDatabase has it do: a
	// database this tree migrated from empty records this tree's text of each migration edited
	// under a replaces line since that release, which the previous release refuses.
	t.Run("previous release upgrades through a skip and rolls back cleanly", func(t *testing.T) {
		previous := openPreviousBuild(t)
		const kind = "the synthetic pair, history before-l, after the previous release migrated the database from empty"
		url, conn := supersedeRowsDatabase(t, kind)
		release := supersedeRelease{
			name:   "the previous release " + previous.commit + ", migrating the empty database",
			binary: previous.path("envoy-dispatch"), webDist: previous.path("web"), commit: previous.commit,
		}
		supersedeRowsBoot(t, kind, url, nats, release, nil)
		// The candidate's own program, reader and real migrations always prepare this row's prefix:
		// the previous release migrated the empty database, so its recorded texts are that release's,
		// which the base's reader may refuse after a permitted edit or rename. The fixture histories
		// keep the base's program.
		drivers := scenario.drivers
		drivers.candidatePrefix = true
		run, err := prepareSupersedeRun(t, f, pgmigratetest.SupersedeBeforeL, kind, drivers, url, conn)
		if err != nil {
			t.Fatal(err)
		}
		defer run.unfinished(t)
		release.name = "the previous release " + previous.commit + ", holding neither L nor N"
		supersedeRowsBoot(t, kind, url, nats, release, nil)
		head := scenario.releases[pgmigratetest.SupersedeHead]
		head.name += ", rebooted after the previous release"
		// The head's observation holds the skip's rows and every schema_migrations row to the
		// preparation's, over the previous release's boot and its own.
		supersedeRowsBoot(t, kind, url, nats, head, func(p *dispatchProcess) { run.observe(t, pgmigratetest.SupersedeHead, p) })
		run.requireNoFailedCheck(t)
	})
}

// supersedeRowsBoot boots release on url and waits for it to be healthy; requires its /healthz to
// name release's commit, null for this tree's unstamped builds, so each boot is known to be the
// build its name says; reads GET /api/v1/projects through it, a read of the database's own rows;
// hands the serving process to observe, where given; and stops it as a deploy does.
func supersedeRowsBoot(t *testing.T, kind, url, nats string, release supersedeRelease, observe func(*dispatchProcess)) {
	t.Helper()
	t.Logf("%s: booting %s", kind, release.name)
	p := startDispatchProcessWith(t, url, dispatchOptions{
		NATSURL: nats, SigningKey: multiprocessSigningKey, Binary: release.binary, WebDist: release.webDist,
	})
	p.waitHealthy(t)
	var health struct {
		Commit        *string `json:"commit"`
		SchemaVersion *int64  `json:"schema_version"`
	}
	getJSON(t, p, "/healthz", &health)
	commit, want := "null", "null"
	if health.Commit != nil {
		commit = *health.Commit
	}
	if release.commit != "" {
		want = release.commit
	}
	if (health.Commit == nil) != (release.commit == "") || commit != want {
		t.Fatalf("%s: %s answers /healthz commit %s; want %s", kind, release.name, commit, want)
	}
	projects := getJSON(t, p, "/api/v1/projects", nil)
	if observe != nil {
		observe(p)
	}
	stop(t, p)
	schema := "null"
	if health.SchemaVersion != nil {
		schema = strconv.FormatInt(*health.SchemaVersion, 10)
	}
	t.Logf("%s: %s (/healthz commit %s, schema_version %s) served GET /api/v1/projects (%d bytes) and stopped",
		kind, release.name, commit, schema, len(projects))
}

// supersedeRowsDatabase is an empty database of t's own and a connection to it, which closes
// before the database is dropped, since cleanups run last in, first out.
func supersedeRowsDatabase(t *testing.T, kind string) (string, *pgx.Conn) {
	t.Helper()
	url := storetest.Empty(t)
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatalf("%s: connect to the empty database: %v", kind, err)
	}
	t.Cleanup(func() {
		if err := conn.Close(context.Background()); err != nil {
			t.Errorf("%s: close the database connection: %v", kind, err)
		}
	})
	return url, conn
}
