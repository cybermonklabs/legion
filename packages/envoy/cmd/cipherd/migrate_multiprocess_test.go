//go:build multiprocess

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The previous release's secrets. Both legacy names opt out of the 12-hour default
// (default-grant=session), so a request naming no lifetime asks for none and reaches a pre-0013
// row only through the previous release's legacy bridge, never by an equal lifetime.
const (
	legacyGrantSecret   = "LEGACY_TOKEN"
	legacyPendingSecret = "LEGACY_PENDING"
	freshSecret         = "FRESH_TOKEN"
	freshSecretValue    = "fresh-token-value"
	// legacyLifetime is the fixed lifetime every request recorded before migration 0013.
	legacyLifetime = 43200
	freshLifetime  = 600
)

// previousReleaseRoutes is what the previous release answered on the head-expanded schema: its
// health, the renewal of the enrollment it made before head migrated, a fresh request asked twice
// with one lifetime, the second reusing the first's grant, that grant's release, its revoke, and a
// release asked after the revoke.
type previousReleaseRoutes struct {
	Health             int  `json:"health"`
	Renewal            int  `json:"renewal"`
	Request            int  `json:"request"`
	Granted            bool `json:"granted"`
	Reuse              int  `json:"reuse"`
	Reused             bool `json:"reused_grant"`
	Release            int  `json:"release"`
	Released           bool `json:"released_value"`
	Revoke             int  `json:"revoke"`
	ReleaseAfterRevoke int  `json:"release_after_revoke"`
}

func (r previousReleaseRoutes) ok() bool {
	return r.Health == http.StatusOK && r.Renewal == http.StatusOK && r.Request == http.StatusOK && r.Granted &&
		r.Reuse == http.StatusOK && r.Reused && r.Release == http.StatusOK && r.Released && r.Revoke == http.StatusOK &&
		r.ReleaseAfterRevoke != 0 && r.ReleaseAfterRevoke != http.StatusOK
}

// previousReleaseLegacy is what became of the pre-0013 rows: version 13's applied time across head's
// migration, the previous release's reuse of the legacy grant (same request and grant, unchanged
// expiry) and its join of the legacy pending request, and each row's stored lifetime_seconds
// before head migrated, after it migrated and after the previous release served.
type previousReleaseLegacy struct {
	VersionThirteenKept bool            `json:"version_13_applied_at_unchanged"`
	GrantStatus         int             `json:"grant_status"`
	GrantReused         bool            `json:"grant_reused"`
	ExpiryKept          bool            `json:"grant_expiry_unchanged"`
	PendingStatus       int             `json:"pending_status"`
	PendingJoined       bool            `json:"pending_joined"`
	BeforeMigrate       map[string]*int `json:"lifetimes_before_head_migrate"`
	AfterMigrate        map[string]*int `json:"lifetimes_after_head_migrate"`
	AfterServe          map[string]*int `json:"lifetimes_after_previous_release"`
}

func (l previousReleaseLegacy) ok() bool {
	return l.VersionThirteenKept && l.GrantReused && l.ExpiryKept && l.PendingJoined &&
		reflect.DeepEqual(l.BeforeMigrate, l.AfterMigrate) && reflect.DeepEqual(l.BeforeMigrate, l.AfterServe)
}

// previousReleaseRun is everything previousReleaseOnExpandedSchema observed.
type previousReleaseRun struct {
	BaseCommit          string                `json:"base_commit"`
	HeadCommit          string                `json:"head_commit"`
	SchemaPath          string                `json:"base_schema_path"`
	SchemaAuthority     string                `json:"schema_authority"`
	BeforeHeadAuthority string                `json:"before_head_authority"`
	AfterHeadAuthority  string                `json:"after_head_authority"`
	Routes              previousReleaseRoutes `json:"routes"`
	Legacy              previousReleaseLegacy `json:"legacy"`
}

// previousReleaseReply is the part of POST /v1/requests's answer this test reads.
type previousReleaseReply struct {
	RequestID string  `json:"request_id"`
	State     string  `json:"state"`
	GrantID   *string `json:"grant_id"`
	Coalesced bool    `json:"coalesced"`
}

// TestThePreviousReleaseServesOnTheExpandedSchema runs the BASELINE_SHA broker, built from its
// archived source by releaseBuilds, across head's migration of a database that release created and
// wrote. An unset or unreadable BASELINE_SHA, or a failed archive or build, fails the test.
func TestThePreviousReleaseServesOnTheExpandedSchema(t *testing.T) {
	t.Parallel()
	if !auditChild() {
		t.Logf("previous release: BASELINE_SHA %s", testbaseline.Commit(t))
		runAuditScenario(t, "previous-release")
		return
	}
	in := childInputs(t)
	e := openAuditEvidence(t, in)
	selected := runtimeProperties(t, "previous-release-routes", "previous-release-legacy-lifetime")
	requireLockServer(t)
	builds := releaseBuilds(t)
	builds.Head.Broker = in.broker
	run := previousReleaseOnExpandedSchema(t, builds)
	if selected["previous-release-routes"] {
		e.judge("previous-release-routes", "actual-previous-release", run.Routes.ok(), "on the head-expanded schema the previous release answers health 200, renews the enrollment it made before head migrated, grants a fresh request and reuses that grant for the same lifetime, releases its value, revokes it and then refuses its release", run)
	}
	if selected["previous-release-legacy-lifetime"] {
		if !run.Routes.ok() {
			e.unknown("previous-release-legacy-lifetime", "actual-previous-release", "the previous release reuses its pre-0013 rows and their stored lifetimes stay unchanged", "the previous release did not serve every retained route on the expanded schema, so its legacy reuse is unjudged: "+fieldsOf(map[string]any{"run": run}))
		} else {
			e.judge("previous-release-legacy-lifetime", "actual-previous-release", run.Legacy.ok(), "head's migration keeps version 13's applied time; the previous release hands a request naming no lifetime its pre-0013 grant with that grant's expiry, and joins its pre-0013 pending request; each pre-0013 row's stored lifetime_seconds equals its value before head migrated", run)
		}
	}
	e.record("", "scenario-complete", auditPass, "every requested previous-release observation finished", "complete")
}

// previousReleaseOnExpandedSchema is the previous-release compatibility run, in this order:
//  1. it creates an empty database and its schema through the previous release's own schema path
//     (initializeThroughBaseline);
//  2. the previous release, serving, writes one granted and one pending request for 43200 seconds,
//     as its signed requests ask; it stops, the two rows are moved to before migration 0013, as
//     requests/lifetime_test.go's beforeMigration13 moves them, and their stored lifetime_seconds
//     is read;
//  3. head's explicit migrate command migrates the database;
//  4. the same previous-release binary serves the expanded schema again, at the same address, and
//     answers the retained routes and the two legacy requests.
//
// Every failure before step 4 is a setup failure, so a control is never caught by it. Step 4's
// answers are observations. builds.Head.Broker is the head broker the caller tests.
func previousReleaseOnExpandedSchema(t *testing.T, builds releasePair) previousReleaseRun {
	t.Helper()
	if builds.Head.Broker == "" || builds.Base.Broker == "" {
		t.Fatal("previous-release run needs the head broker and the BASELINE_SHA build")
	}
	if builds.Base.Commit == builds.Head.Commit {
		t.Fatalf("BASELINE_SHA %s is the head commit itself; the previous release must be another build", builds.Base.Commit)
	}
	run := previousReleaseRun{BaseCommit: builds.Base.Commit, HeadCommit: builds.Head.Commit}
	ctx := testwait.Context(t)
	fixture := storetest.Empty(t)
	dsn := fixture.ServingURL
	// Started before either broker, so its cleanup runs after theirs. The previous release's
	// request objects and proofs name its address, which must stay one across the restart.
	front := startForwarder(t)
	f := newApprovalFixture(t)
	f.binary = builds.Base.Broker
	secrets := `{"secrets": [
		{"name": "` + testSecretsPrefix + `legacy-token", "tags": {"owner": "` + approvalLauncherService + `", "tier": "agent", "` + policy.TagDefaultGrant + `": "` + policy.DefaultGrantSession + `"}, "value": "legacy-token-value"},
		{"name": "` + testSecretsPrefix + `legacy-pending", "tags": {"owner": "` + ada + `", "tier": "human", "` + policy.TagDefaultGrant + `": "` + policy.DefaultGrantSession + `"}, "value": "legacy-pending-value"},
		{"name": "` + testSecretsPrefix + `fresh-token", "tags": {"owner": "` + approvalLauncherService + `", "tier": "agent"}, "value": "` + freshSecretValue + `"}
	]}`
	if err := os.WriteFile(f.secrets, []byte(secrets), 0o600); err != nil {
		t.Fatal(err)
	}

	run.SchemaAuthority = "migration LOGIN with startup cipher_migrate"
	run.SchemaPath = initializeThroughBaseline(t, builds.Base, f, dsn)
	t.Logf("previous release %s (BASELINE_SHA) created its schema through its %s; head %s migrates it next", builds.Base.Commit, run.SchemaPath, builds.Head.Commit)

	// Before rights separation the historical schema grants no serving data rights, and a
	// historical migrating boot also needs DDL. Keep only those baseline processes on A.
	baselineURL := dsn
	run.BeforeHeadAuthority = "restricted serving LOGIN"
	var servingRights bool
	if err := connectToBroker(t, fixture.AdminURL).QueryRow(ctx,
		`select has_table_privilege('cipher_serving','broker_serving','INSERT')
			and has_table_privilege('cipher_serving','broker_serving','UPDATE')`).Scan(&servingRights); err != nil {
		t.Fatal(err)
	}
	bootMigrates := baselineBootMigrates(t, builds.Base.Module)
	if bootMigrates || !servingRights {
		baselineURL = fixture.AdminURL
		run.BeforeHeadAuthority = "historical administrator: pre-rights DML or boot DDL"
	}
	writer := f.start(t, baselineURL, front.url, f.signInEnv()...)
	front.route(writer.Addr)
	pods := podBroker{t: t, base: front.url, issuer: f.issuer, key: f.podKey, audience: approvalPodAudience}
	launcher := pods.logIn(approvalLauncherService, approvalLauncherAccount)
	p := pods.enroll(launcher, "previous-release-pod", approvalPodAccount, "")
	legacy := legacyLifetime
	status, grant := askWithLifetime(pods, p, legacyGrantSecret, &legacy)
	if status != http.StatusOK || grant.State != "granted" || grant.GrantID == nil || grant.RequestID == "" {
		t.Fatalf("the previous release's 43200-second request for %s = %d %+v, want granted", legacyGrantSecret, status, grant)
	}
	status, pending := askWithLifetime(pods, p, legacyPendingSecret, &legacy)
	if status != http.StatusOK || pending.State != "pending" || pending.RequestID == "" {
		t.Fatalf("the previous release's 43200-second request for %s = %d %+v, want pending", legacyPendingSecret, status, pending)
	}
	front.route("")
	if !stopProbeServing(t, writer) {
		t.Fatalf("the previous release did not stop cleanly after writing its rows:\n%s", writer.Log())
	}

	db := connectToBroker(t, fixture.AdminURL)
	rows := map[string]string{"grant": grant.RequestID, "pending": pending.RequestID}
	for _, statement := range []string{
		`update requests set created_at = (select applied_at from broker_schema_migrations where version=13) - interval '1 hour' where id::text = any($1::text[])`,
		`update grants set created_at = (select applied_at from broker_schema_migrations where version=13) - interval '1 hour' where request_id::text = any($1::text[])`,
	} {
		if _, err := db.Exec(ctx, statement, []string{grant.RequestID, pending.RequestID}); err != nil {
			t.Fatalf("move the previous release's rows before migration 0013: %v", err)
		}
	}
	run.Legacy.BeforeMigrate = storedLifetimes(t, db, rows)
	for role, lifetime := range run.Legacy.BeforeMigrate {
		if lifetime == nil || *lifetime != legacyLifetime {
			t.Fatalf("the previous release stored the %s request's lifetime as %v, want %d", role, lifetime, legacyLifetime)
		}
	}
	appliedBefore := versionThirteenAppliedAt(t, db)
	expiryBefore := grantExpiry(t, db, *grant.GrantID)

	if out, err := migrationCommand(t, builds.Head.Broker, fixture.MigrationURL, migrateCommand).CombinedOutput(); err != nil {
		t.Fatalf("head's explicit migrate on the previous release's database: %v\n%s", err, out)
	}
	run.Legacy.AfterMigrate = storedLifetimes(t, db, rows)
	run.Legacy.VersionThirteenKept = versionThirteenAppliedAt(t, db).Equal(appliedBefore)

	baselineURL = dsn
	run.AfterHeadAuthority = "restricted serving LOGIN"
	if bootMigrates {
		baselineURL = fixture.AdminURL
		run.AfterHeadAuthority = "historical administrator: immutable baseline boot DDL"
	}
	served := f.start(t, baselineURL, front.url, f.signInEnv()...)
	front.route(served.Addr)
	run.Routes.Health = healthStatus(ctx, served.Addr)
	run.Routes.Renewal, _ = pods.signed(p, "/v1/enrollments/"+p.enrollmentID+"/renew", nil)

	status, reused := askWithLifetime(pods, p, legacyGrantSecret, nil)
	run.Legacy.GrantStatus = status
	run.Legacy.GrantReused = status == http.StatusOK && reused.RequestID == grant.RequestID && reused.GrantID != nil && *reused.GrantID == *grant.GrantID
	run.Legacy.ExpiryKept = grantExpiry(t, db, *grant.GrantID).Equal(expiryBefore)
	status, joined := askWithLifetime(pods, p, legacyPendingSecret, nil)
	run.Legacy.PendingStatus = status
	run.Legacy.PendingJoined = status == http.StatusOK && joined.RequestID == pending.RequestID && joined.Coalesced && joined.State == "pending"

	fresh := freshLifetime
	status, first := askWithLifetime(pods, p, freshSecret, &fresh)
	run.Routes.Request, run.Routes.Granted = status, status == http.StatusOK && first.State == "granted" && first.GrantID != nil
	if run.Routes.Granted {
		status, again := askWithLifetime(pods, p, freshSecret, &fresh)
		run.Routes.Reuse = status
		run.Routes.Reused = status == http.StatusOK && again.RequestID == first.RequestID && again.GrantID != nil && *again.GrantID == *first.GrantID
		var body []byte
		run.Routes.Release, body = pods.signed(p, "/v1/grants/"+*first.GrantID+"/values", nil)
		var release struct {
			Values map[string]string `json:"values"`
		}
		run.Routes.Released = run.Routes.Release == http.StatusOK && json.Unmarshal(body, &release) == nil && release.Values[freshSecret] == freshSecretValue
		run.Routes.Revoke, _ = pods.signed(p, "/v1/grants/"+*first.GrantID+"/revoke", nil)
		run.Routes.ReleaseAfterRevoke, _ = pods.signed(p, "/v1/grants/"+*first.GrantID+"/values", nil)
	}
	run.Legacy.AfterServe = storedLifetimes(t, db, rows)
	return run
}

// initializeThroughBaseline creates the previous release's schema on the empty database dsn the way
// that release creates it: its own explicit migrate command when it has one, and otherwise, for a
// release from before that command, its serving boot through f, whose binary is base's broker,
// which must migrate the database, listen and answer health. It answers which path ran; any other
// outcome fails the test.
func initializeThroughBaseline(t *testing.T, base releaseBuild, f approvalFixture, dsn string) string {
	t.Helper()
	migrationURL := baselineMigrationURL(t, dsn)
	out, err := migrationCommand(t, base.Broker, migrationURL, migrateCommand).CombinedOutput()
	switch exit := exitCodeOf(t, err); {
	case exit == 0:
		return "explicit migrate command"
	case exit == 2 && strings.Contains(string(out), `unknown subcommand "migrate"`):
		// This is the old release's migration setup only, not a serving-rights proof.
		// Its startup owner keeps the schema ready for head's later prepared migration.
		boot := f.start(t, migrationURL, "http://127.0.0.1:0", f.signInEnv()...)
		requireHealthy(t, boot.Addr)
		if !stopProbeServing(t, boot) {
			t.Fatalf("the previous release's migrating boot did not stop cleanly:\n%s", boot.Log())
		}
		return "migrating serving boot"
	default:
		t.Fatalf("the previous release's migrate = exit %d:\n%s", exit, out)
		return ""
	}
}

// askWithLifetime has p request the agent secret name, signing lifetime seconds (nil: none), and
// answers the broker's status and, on a 200, its answer. A refusal is the caller's observation.
func askWithLifetime(pods podBroker, p pod, name string, lifetime *int) (int, previousReleaseReply) {
	pods.t.Helper()
	status, answer := pods.signed(p, "/v1/requests", pods.secretRequestWithLifetime(p, name, lifetime))
	var reply previousReleaseReply
	if status == http.StatusOK && json.Unmarshal(answer, &reply) != nil {
		reply = previousReleaseReply{}
	}
	return status, reply
}

// storedLifetimes reads lifetime_seconds of each request rows names, by its role there.
func storedLifetimes(t *testing.T, db *pgx.Conn, rows map[string]string) map[string]*int {
	t.Helper()
	lifetimes := map[string]*int{}
	for role, id := range rows {
		var lifetime *int
		if err := db.QueryRow(testwait.Context(t), "select lifetime_seconds from requests where id::text = $1", id).Scan(&lifetime); err != nil {
			t.Fatalf("read the %s request's stored lifetime: %v", role, err)
		}
		lifetimes[role] = lifetime
	}
	return lifetimes
}

// versionThirteenAppliedAt is when the database recorded migration 0013, the time the previous
// release's legacy bridge compares a request's creation with.
func versionThirteenAppliedAt(t *testing.T, db *pgx.Conn) time.Time {
	t.Helper()
	var applied time.Time
	if err := db.QueryRow(testwait.Context(t), "select applied_at from broker_schema_migrations where version = 13").Scan(&applied); err != nil {
		t.Fatalf("read version 13's applied time: %v", err)
	}
	return applied
}

// grantExpiry is grant id's expires_at.
func grantExpiry(t *testing.T, db *pgx.Conn, id string) time.Time {
	t.Helper()
	var expires time.Time
	if err := db.QueryRow(testwait.Context(t), "select expires_at from grants where id::text = $1", id).Scan(&expires); err != nil {
		t.Fatalf("read grant %s's expiry: %v", id, err)
	}
	return expires
}
