//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

type deployedLock struct {
	name, flow, file, statement, expression string
}

// Every row names the actual HTTP/boot/helper flow, not just a call of the new
// lock helper. The literal statements are checked against the archived source.
var deployedLocks = []deployedLock{
	{"migrate", "head's explicit migrate command; the baseline's real migrating serving boot, or its explicit command once serving runs no migrations", "internal/cipher/store/store.go", "select pg_advisory_xact_lock($1)", "$1::bigint"},
	{"serving", "first serving beat after an outage", "internal/cipher/enroll/serving.go", "select pg_advisory_xact_lock($1)", "$1::bigint"},
	{"launcher-key", "POST /v1/launcher-credentials/token", "internal/cipher/oauthstore/store.go", "select pg_advisory_xact_lock(hashtextextended('launcher-key ' || $1, 0))", "hashtextextended('launcher-key ' || $1, 0)"},
	{"pending-names", "POST /v1/requests requiring a person", "internal/cipher/requests/machine_state.go", "select pg_advisory_xact_lock(hashtextextended($1, 0))", "hashtextextended($1, 0)"},
	{"session", "POST /v1/enrollments adopting a carried session", "internal/cipher/store/session_lock.go", "select pg_advisory_xact_lock(hashtextextended($1, 0))", "hashtextextended($1, 0)"},
	{"person-subject", "signed-in approval-page POST /approve decision", "internal/cipher/store/person_subject.go", "select pg_advisory_xact_lock(hashtextextended('person-subject:' || $1, 0))", "hashtextextended('person-subject:' || $1, 0)"},
	{"project-standing", "request for a project Dispatch answers missing", "internal/cipher/store/project_standing.go", "select pg_advisory_xact_lock(hashtextextended($1, 0))", "hashtextextended($1, 0)"},
	{"storetest-template", "release's real storetest.URL bootstrap on postgres with no matching template", "internal/cipher/store/storetest/storetest.go", "select pg_advisory_lock(hashtext($1))", "hashtext($1)"},
	{"onepassword-budget", "release's real onepassword.NewBudget Spend on the request count, per-release test executable", "internal/cipher/secretstore/onepassword/budget.go", "select pg_advisory_xact_lock($1)", "$1::bigint"},
	{"mixed-migration", "merge-base serving boot over pending 0061/0062 against head envoy-broker migrate of pending 0061", "internal/cipher/store/store.go", "select pg_try_advisory_lock($1)", "$1::bigint"},
}

func TestAMergeBaseAndAHeadBrokerExcludeEachOtherOnEveryLockClass(t *testing.T) {
	t.Parallel()
	if !auditChild() {
		runAuditScenario(t, "locks")
		return
	}
	in := childInputs(t)
	e := openAuditEvidence(t, in)
	selected := runtimeProperties(t, "cross-release-lock-exclusion", "advisory-try-hold-bounded")
	requireLockServer(t)
	module := filepath.Join(in.source, "packages/envoy")
	if selected["advisory-try-hold-bounded"] {
		// Each cause starts with the ": " that testing writes after an assertion's file:line, so
		// it matches only the contended assertions; "uncontended TryHold = ..." cannot match.
		status, observed := runtimeTargetTests(t, module, "./internal/cipher/store/advisory", []string{"TestTryHoldNeverWaitsAndReleasesWhatItTook"}, map[string][]string{"TestTryHoldNeverWaitsAndReleasesWhatItTook": {": contended TryHold = release:", ": contended TryHold took "}}, nil)
		if status == auditUnknown {
			e.unknown("advisory-try-hold-bounded", "real-postgres-target", "nonblocking contention returns nil,false,nil", fieldsOf(observed))
		} else {
			e.judge("advisory-try-hold-bounded", "real-postgres-target", status == auditPass, "nonblocking contention returns nil,false,nil; acquisition visible on caller PID, explicit release and repeated-release error", observed)
		}
	}
	if !selected["cross-release-lock-exclusion"] {
		e.record("", "scenario-complete", auditPass, "all requested observations finished", "complete")
		return
	}
	builds := lockReleases{releasePair: releaseBuilds(t), evidence: e}
	builds.Head.Broker = in.broker
	builds.Head.Module = module
	builds.Base.Bootstrap = buildStoretestBootstrap(t, builds.Base)
	builds.Head.Bootstrap = buildStoretestBootstrap(t, builds.Head)
	builds.Base.Budget = buildBudgetSpend(t, builds.Base)
	builds.Head.Budget = buildBudgetSpend(t, builds.Head)
	complete := true
	seen := map[string]bool{}
	for _, site := range deployedLocks {
		if seen[site.name] {
			t.Fatalf("duplicate cross-release row %s", site.name)
		}
		seen[site.name] = true
		site.expression = legacyLockSQL(t, builds.Base.Module, site)
		for _, build := range []releaseBuild{builds.Head, builds.Base} {
			if !t.Run(site.name+"/"+build.Name, func(t *testing.T) {
				t.Logf("flow: %s; running %s %s, holder computed by the other release", site.flow, build.Name, build.Commit)
				switch site.name {
				case "storetest-template":
					excludeStoretestBootstrap(t, builds, build, site)
				case "onepassword-budget":
					excludeBudgetSpend(t, builds, build, site)
				case "mixed-migration":
					excludeMixedMigration(t, builds, build, site)
				default:
					excludeProductionLock(t, builds, build, site)
				}
			}) {
				complete = false
			}
		}
	}
	for _, class := range advisory.Classes() {
		if class.Name != "migration-runner" && !seen[class.Name] {
			t.Errorf("no real cross-release flow for %s", class.Name)
		}
	}
	if len(seen) != 10 {
		t.Fatalf("cross-release table covers %d classes, want all ten", len(seen))
	}
	if !complete {
		e.unknown("cross-release-lock-exclusion", "ten-class-table", "every actual release flow completes", "one flow failed before its lock comparison completed")
		return
	}
	e.record("", "scenario-complete", auditPass, "all ten classes exercised in both real releases", "complete")
}

// lockReleases is the release pair this test compares, with the evidence each class's
// exclusion is recorded in.
type lockReleases struct {
	releasePair
	evidence *auditEvidence
}

func requireLockServer(t *testing.T) string {
	t.Helper()
	raw := os.Getenv(storetest.DatabaseURLEnv)
	if raw == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL is required; cross-release proof cannot skip")
	}
	return raw
}

func legacyLockSQL(t *testing.T, module string, site deployedLock) string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(module, site.file), nil, 0)
	if err == nil {
		found := false
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatal(err)
			}
			found = found || text == site.statement
			return true
		})
		if found {
			return site.expression
		}
	}
	// The next release's merge base includes this producer. Read that release's
	// actual registry, rather than requiring SQL at a site that now calls it.
	registry, err := parser.ParseFile(token.NewFileSet(), filepath.Join(module, "internal/cipher/store/advisory/advisory.go"), nil, 0)
	if err != nil {
		t.Fatalf("%s: cannot read the archived lock site or its canonical registry: %v", site.name, err)
	}
	expression, matches := "", 0
	ast.Inspect(registry, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) != 4 {
			return true
		}
		callee, ok := call.Fun.(*ast.Ident)
		if !ok || callee.Name != "class" {
			return true
		}
		name, nameOK := call.Args[0].(*ast.BasicLit)
		sql, sqlOK := call.Args[2].(*ast.BasicLit)
		if !nameOK || !sqlOK || name.Kind != token.STRING || sql.Kind != token.STRING {
			return true
		}
		className, nameErr := strconv.Unquote(name.Value)
		value, valueErr := strconv.Unquote(sql.Value)
		if nameErr == nil && valueErr == nil && className == site.name {
			expression = value
			matches++
		}
		return true
	})
	if matches != 1 || expression == "" {
		t.Fatalf("%s: archived registry has %d matching class expressions; no compatibility row may skip", site.name, matches)
	}
	return expression
}

// withOtherReleaseLock holds the merge-base SQL against head, and the head's
// named constructor against the base. Both directions must show the real flow
// waiting behind this exact holder, in this database, before the lock is freed:
// a real advisory waiter, or, where the deployed statement is a nonblocking try,
// the flow's backend retrying while idle, with no transaction, snapshot or lock wait.
// login, when not "", is the only login whose backends count as that waiter: a
// server-wide key can have waiters of other processes on the server.
//
// flow runs on the test goroutine, since the real flows fail t on their own errors.
// The observer that watches for the waiter and then frees the lock runs on a
// goroutine of its own with its own connection, and fails nothing: it answers what
// it saw, and the test goroutine judges that.
func withOtherReleaseLock(t *testing.T, builds lockReleases, build releaseBuild, site deployedLock, dsn, login string, key advisory.Key, args []any, flow func()) {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	// The observer may still be freeing the lock on holder when a Fatal in flow ends this
	// function; the close waits for it.
	var holderMu sync.Mutex
	defer func() {
		holderMu.Lock()
		defer holderMu.Unlock()
		_ = holder.Close(context.Background())
	}()
	var release func(context.Context) error
	if build.Name == builds.Head.Name {
		var number int64
		if !strings.Contains(site.expression, "$1") {
			args = nil
		}
		if err := holder.QueryRow(ctx, "select ("+site.expression+")::bigint", args...).Scan(&number); err != nil {
			t.Fatal(err)
		}
		if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", number); err != nil {
			t.Fatal(err)
		}
		release = func(ctx context.Context) error {
			var held bool
			if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", number).Scan(&held); err != nil {
				return err
			}
			if !held {
				return fmt.Errorf("legacy holder lost %s", site.name)
			}
			return nil
		}
	} else {
		release, err = advisory.Hold(ctx, holder, key)
		if err != nil {
			t.Fatal(err)
		}
	}
	holderPID := int32(holder.PgConn().PID())
	retries := strings.Contains(site.statement, "pg_try_advisory_lock")
	tries := map[int32]time.Time{}
	type lockObservation struct {
		waited, completedWhileHeld bool
		waiters                    []int32
		err                        error
	}
	flowDone := make(chan struct{})
	observed := make(chan lockObservation, 1)
	go func() {
		var o lockObservation
		defer func() { observed <- o }()
		// Free the lock whatever was seen, so the flow on the test goroutine always ends: a failed
		// unlock closes the holder's session, which frees it too.
		defer func() {
			holderMu.Lock()
			defer holderMu.Unlock()
			if err := release(ctx); err != nil {
				o.err = errors.Join(o.err, err)
				_ = holder.Close(context.Background())
			}
		}()
		observer, err := pgx.Connect(ctx, dsn)
		if err != nil {
			o.err = err
			return
		}
		defer observer.Close(context.Background())
		o.waited = testwait.Holds(testwait.UntilGiveUp(t), testwait.Poll, func() bool {
			select {
			case <-flowDone:
				o.completedWhileHeld = true
				return true
			default:
			}
			if retries {
				var pid int32
				var started time.Time
				err := observer.QueryRow(ctx, `select a.pid, a.query_start from pg_stat_activity a
					where a.datname=current_database() and a.pid<>pg_backend_pid() and a.pid<>$1 and a.state='idle'
					and a.query in ('select pg_try_advisory_lock(8330002)', 'select pg_try_advisory_lock($1)')
					and a.xact_start is null and a.backend_xid is null and a.backend_xmin is null
					and not exists(select from pg_locks l where l.pid=a.pid and not l.granted)
					and ($2='' or a.usename=$2)
					order by a.query_start desc limit 1`, holderPID, login).Scan(&pid, &started)
				if errors.Is(err, pgx.ErrNoRows) {
					return false
				}
				if err != nil {
					o.err = err
					return true
				}
				first, seen := tries[pid]
				if !seen {
					tries[pid] = started
				}
				return seen && started.After(first)
			}
			if err := observer.QueryRow(ctx, `select coalesce(array_agg(distinct w.pid), '{}') from pg_locks w join pg_locks h
				on h.locktype=w.locktype and h.database=w.database and h.classid=w.classid and h.objid=w.objid and h.objsubid=w.objsubid
				where h.locktype='advisory' and h.pid=$1 and h.granted and not w.granted and $1=any(pg_blocking_pids(w.pid))
				and ($2='' or exists(select from pg_stat_activity a where a.pid=w.pid and a.usename=$2))`, holderPID, login).Scan(&o.waiters); err != nil {
				o.err = err
				return true
			}
			return len(o.waiters) > 0
		}) && !o.completedWhileHeld && o.err == nil
	}()
	// A Fatal in flow still closes flowDone, so the observer stops and frees the lock.
	func() {
		defer close(flowDone)
		flow()
	}()
	o := testwait.Receive(t, site.flow+" to finish after release", observed)
	if o.err != nil {
		t.Fatalf("%s advisory exclusion observation: %v", site.name, o.err)
	}
	if o.completedWhileHeld {
		runtimeAssertion(t, builds.evidence, "cross-release-lock-exclusion", false, "the real flow waits on the other release's key", map[string]any{"class": site.name, "release": build.Name, "flow": site.flow, "completed_while_held": true})
		return
	}
	if !o.waited {
		t.Fatalf("%s real flow was never seen waiting on the other release's advisory key before the give-up", site.name)
	}
	runtimeAssertion(t, builds.evidence, "cross-release-lock-exclusion", true, "real flow waits behind the other release and completes after release", map[string]any{"class": site.name, "release": build.Name, "flow": site.flow})
}

func excludeProductionLock(t *testing.T, builds lockReleases, build releaseBuild, site deployedLock) {
	t.Helper()
	ctx := testwait.Context(t)
	dsn := storetest.URL(t)
	db := connectToBroker(t, storetest.AdminURL(t, dsn))
	f := newApprovalFixture(t)
	f.binary = build.Broker
	var extra []string
	if site.name == "project-standing" {
		stand := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull})
		token := filepath.Join(t.TempDir(), "project-account-token")
		if err := os.WriteFile(token, []byte(stand.Token), 0o600); err != nil {
			t.Fatal(err)
		}
		extra = []string{"BROKER_PROJECT_ACCESS_URL=" + stand.URL, "BROKER_PROJECT_ACCESS_TOKEN_FILE=" + token}
		// policy.TagProject, which the loader reads: a secret it tags reaches the request machine's
		// project check, whose answer that Dispatch holds no such project the broker keeps under the
		// project-standing lock (store.KeepProjectStanding). Any other tag leaves the secret
		// untagged, so the request asks Dispatch nothing and takes no lock.
		content := `{"secrets":[{"name":"` + testSecretsPrefix + `ada-deploy-key","tags":{"owner":"` + ada + `","tier":"human","` + policy.TagProject + `":"MISSING"},"value":"` + approvalSecretValue + `"}]}`
		if err := os.WriteFile(f.secrets, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	servingURL := dsn
	if build.Name == builds.Base.Name && baselineBootMigrates(t, build.Module) {
		servingURL = storetest.AdminURL(t, dsn)
		site.flow += " (historical administrator: immutable baseline boot DDL)"
	}
	t.Logf("%s serving authority: restricted=%t; historical boot authority is not restricted-role compatibility proof", build.Name, servingURL == dsn)
	start := func() *brokerProcess {
		return f.start(t, servingURL, "http://127.0.0.1:0", append(f.signInEnv(), extra...)...)
	}
	if site.name == "migrate" {
		excludeMigrationLock(t, builds, build, site, dsn, f)
		return
	}
	if site.name == "serving" {
		if _, err := db.Exec(ctx, `delete from broker_serving; insert into broker_serving(process,last_serving_at,not_serving_after) values ('00000000-0000-4000-8000-000000000001', clock_timestamp()-interval '2 minutes', interval '15 seconds')`); err != nil {
			t.Fatal(err)
		}
		withOtherReleaseLock(t, builds, build, site, storetest.AdminURL(t, dsn), "", advisory.Serving(), []any{int64(8330019)}, func() {
			process := start()
			process.AwaitRecord(t, "broker: gave back the time no broker was serving to every lease still running when the last broker served", nil)
		})
		return
	}
	process := start()
	base := "http://" + process.Addr
	pods := podBroker{t: t, base: base, issuer: f.issuer, key: f.podKey, audience: approvalPodAudience}
	if site.name == "launcher-key" {
		key := proofKey(t)
		thumbprint, err := proof.Thumbprint(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		request, err := record.Sign(key, base, []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: "registry-launcher", Service: approvalLauncherService}}, "", "", nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		body := map[string]any{"token": f.issuer.Mint(t, f.podKey, f.issuer.Claims(approvalLauncherAccount, approvalPodAudience)), "request": request}
		withOtherReleaseLock(t, builds, build, site, storetest.AdminURL(t, dsn), "", advisory.LauncherKey(thumbprint), []any{thumbprint}, func() {
			status, reply := pods.post("/v1/launcher-credentials/token", nil, body)
			if status != http.StatusOK {
				t.Fatalf("launcher login = %d %s", status, reply)
			}
		})
		return
	}
	launcher := pods.logIn(approvalLauncherService, approvalLauncherAccount)
	if site.name == "session" {
		const name = "registry-carried-session"
		old := pods.enroll(launcher, "registry-old-pod", approvalPodAccount, name)
		var carry string
		if err := db.QueryRow(ctx, "select carry_principal from enrollments where id=$1", old.enrollmentID).Scan(&carry); err != nil || carry == "" {
			t.Fatalf("old session carry %q, %v", carry, err)
		}
		data, _ := json.Marshal([]string{"session", name, carry})
		withOtherReleaseLock(t, builds, build, site, storetest.AdminURL(t, dsn), "", advisory.Session(name, carry), []any{string(data)}, func() { pods.enroll(launcher, "registry-new-pod", approvalPodAccount, name) })
		return
	}
	pod := pods.enroll(launcher, "registry-pod", approvalPodAccount, "")
	switch site.name {
	case "pending-names":
		data, _ := json.Marshal([]string{pod.enrollmentID, approvalSecretName})
		withOtherReleaseLock(t, builds, build, site, storetest.AdminURL(t, dsn), "", advisory.PendingNames(pod.enrollmentID, approvalSecretName), []any{string(data)}, func() {
			if reply := pods.ask(pod, approvalSecretName); reply.State != "pending" {
				t.Fatalf("request = %+v, want pending", reply)
			}
		})
	case "person-subject":
		pending := pods.ask(pod, approvalSecretName)
		if pending.RecordID == nil {
			t.Fatal("approval setup made no record")
		}
		browser := ciphertest.NewBrowser(t, base, nil, f.issuer)
		browser.SignIn(t, *pending.RecordID, ciphertest.Person(ada))
		form := ciphertest.DecisionForm(t, browser.Page(t, *pending.RecordID).Body, *pending.RecordID)
		if form == nil {
			t.Fatal("approval setup offered no decision form")
		}
		withOtherReleaseLock(t, builds, build, site, storetest.AdminURL(t, dsn), "", advisory.PersonSubject(ada), []any{ada}, func() {
			response := browser.FromPage(t, "/approve", ciphertest.Decision(form, "approve"))
			if response.Status != http.StatusSeeOther || strings.Contains(response.Header.Get("Location"), "refused=") {
				t.Fatalf("approval decision = %d %s", response.Status, response.Body)
			}
		})
	case "project-standing":
		withOtherReleaseLock(t, builds, build, site, storetest.AdminURL(t, dsn), "", advisory.ProjectStandingMissing(), []any{"project-standing:missing"}, func() {
			if reply := pods.ask(pod, approvalSecretName); reply.State != "denied" {
				t.Fatalf("request for a secret of a project Dispatch answers missing = %+v, want denied", reply)
			}
		})
	default:
		t.Fatalf("missing executable production flow for %s", site.name)
	}
}

// excludeMigrationLock preserves each release's real migration flow. Head and no-DDL baselines
// use their explicit command; an immutable boot-migrating baseline runs its actual serving boot
// as the migration LOGIN with startup cipher_migrate, including releases with no migrate command.
// Head's prepared opener selects its owner, and head serving stays S beside the held key.
func excludeMigrationLock(t *testing.T, builds lockReleases, build releaseBuild, site deployedLock, dsn string, f approvalFixture) {
	t.Helper()
	migrationURL := storetest.MigrationURL(t, dsn)
	if build.Name == builds.Base.Name {
		migrationURL = baselineMigrationURL(t, dsn)
	}
	site.flow = build.Name + " explicit migrate command"
	flow := func() {
		if out, err := migrationCommand(t, build.Broker, migrationURL, migrateCommand).CombinedOutput(); err != nil {
			t.Fatalf("%s explicit migrate: %v\n%s", build.Name, err, out)
		}
	}
	if build.Name == builds.Base.Name && baselineBootMigrates(t, build.Module) {
		site.flow = build.Name + " migrating serving boot (migration LOGIN with startup cipher_migrate)"
		flow = func() {
			f.start(t, migrationURL, "http://127.0.0.1:0", f.signInEnv()...)
		}
	}
	t.Logf("migrate class: %s waits on the other release's key", site.flow)
	if build.Name == builds.Head.Name {
		headServesWhileMigrationHeld(t, builds, site, dsn, f)
	}
	withOtherReleaseLock(t, builds, build, site, storetest.AdminURL(t, dsn), "", advisory.Migrate(), []any{int64(8330001)}, flow)
}

// baselineMigrationURL supplies the startup owner only to a historical command which predates
// the prepared opener. Head commands always receive storetest.MigrationURL unchanged.
func baselineMigrationURL(t *testing.T, dsn string) string {
	t.Helper()
	raw := storetest.MigrationURL(t, dsn)
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal("test migration URL does not parse")
	}
	return testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "role=cipher_migrate")
}

// headServesWhileMigrationHeld holds the merge base's migration key, as that release's boot or
// explicit command holds it, and requires head's real serving startup on the migrated database dsn
// to listen and answer health while the key stays held: head serving takes no migration lock.
func headServesWhileMigrationHeld(t *testing.T, builds lockReleases, site deployedLock, dsn string, f approvalFixture) {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := pgx.Connect(ctx, storetest.AdminURL(t, dsn))
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	args := []any{int64(8330001)}
	if !strings.Contains(site.expression, "$1") {
		args = nil
	}
	var number int64
	if err := holder.QueryRow(ctx, "select ("+site.expression+")::bigint", args...).Scan(&number); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", number); err != nil {
		t.Fatal(err)
	}
	head := startBroker(t, brokerOptions{Binary: builds.Head.Broker, NoWaitForListening: true, Env: append(f.baseEnv(dsn, "http://127.0.0.1:0"), f.signInEnv()...)})
	holderPID := int32(holder.PgConn().PID())
	waited := false
	listened := testwait.Until(t, "head serving to listen, exit or wait on the merge base's held migration key", func() (bool, bool) {
		if addr, boot, ok := listeningIn(head.Log()); ok {
			head.Addr, head.Boot = addr, boot
			return true, true
		}
		select {
		case <-head.Exited:
			return false, true
		default:
		}
		if err := holder.QueryRow(ctx, `select exists(select from pg_locks where locktype='advisory' and not granted and $1=any(pg_blocking_pids(pid)))`, holderPID).Scan(&waited); err != nil {
			t.Fatal(err)
		}
		return false, waited
	})
	health := 0
	if listened {
		health = healthStatus(ctx, head.Addr)
	}
	var held bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", number).Scan(&held); err != nil {
		t.Fatal(err)
	}
	stopProbeServing(t, head)
	runtimeAssertion(t, builds.evidence, "cross-release-lock-exclusion", listened && health == http.StatusOK && held && !waited,
		"head serving listens and answers health while the merge base's migration key stays held: it takes no migration lock",
		map[string]any{"class": site.name, "release": builds.Head.Name, "flow": "head serving startup", "listened_while_held": listened, "health": health, "key_held_throughout": held, "waited_on_key": waited})
}

// baselineBootMigrates identifies a historical serving build which still needs DDL authority.
// Those compatibility-only processes use an explicit administrator fixture, never head's
// serving LOGIN. Their behavior is not restricted-role or no-DDL compatibility evidence.
func baselineBootMigrates(t *testing.T, module string) bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(module, "cmd/cipherd/main.go"), nil, 0)
	if err != nil {
		t.Fatalf("read the archived release's serving main: %v", err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "main" || fn.Body == nil {
			continue
		}
		migrates := false
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Migrate" {
					migrates = true
				}
			}
			return !migrates
		})
		return migrates
	}
	t.Fatal("the archived release's cmd/cipherd/main.go declares no func main")
	return false
}

func excludeStoretestBootstrap(t *testing.T, builds lockReleases, build releaseBuild, site deployedLock) {
	t.Helper()
	ctx := testwait.Context(t)
	server, err := url.Parse(requireLockServer(t))
	if err != nil {
		t.Fatal("BROKER_TEST_DATABASE_URL does not parse")
	}
	adminDSN := testdb.DatabaseURL(*server, "postgres")
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	role, err := testdb.NewDatabaseName("broker_registry")
	if err != nil {
		t.Fatal(err)
	}
	identifier := pgx.Identifier{role}.Sanitize()
	if _, err := admin.Exec(ctx, "create role "+identifier+" login createdb createrole password 'registry-probe-password'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// t's own context ends with t, before its cleanups run; the drop takes a detached one.
		cleanup, cancel := context.WithTimeout(context.Background(), pgmigrate.LockTimeout)
		defer cancel()
		conn, err := pgx.Connect(cleanup, adminDSN)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close(cleanup)
		rows, err := conn.Query(cleanup, "select datname from pg_database where datdba=(select oid from pg_roles where rolname=$1)", role)
		if err != nil {
			t.Error(err)
			return
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Error(err)
			return
		}
		for _, name := range names {
			if _, err := conn.Exec(cleanup, "drop database "+pgx.Identifier{name}.Sanitize()+" with (force)"); err != nil {
				t.Error(err)
			}
		}
		if _, err := conn.Exec(cleanup, "drop role "+identifier); err != nil {
			t.Error(err)
		}
	})
	// This login administers fixture databases and creates their separate M/S logins.
	// It must be able to grant both fixed roles without changing those roles' own memberships.
	if _, err := admin.Exec(ctx, "grant cipher_migrate, cipher_serving to "+identifier+" with admin true"); err != nil {
		t.Fatal(err)
	}
	var templates int
	if err := admin.QueryRow(ctx, "select count(*) from pg_database where datdba=(select oid from pg_roles where rolname=$1)", role).Scan(&templates); err != nil || templates != 0 {
		t.Fatalf("fresh bootstrap role already owns %d databases, %v", templates, err)
	}
	server.User = url.UserPassword(role, "registry-probe-password")
	probeDSN := testdb.DatabaseURL(*server, "postgres", "user="+url.QueryEscape(role), "password=registry-probe-password")
	// The template key is server-wide. Only this probe login is this flow's waiter.
	withOtherReleaseLock(t, builds, build, site, adminDSN, role, advisory.StoretestTemplate(), []any{"envoy broker storetest template"}, func() {
		cmd := exec.CommandContext(ctx, build.Bootstrap, "-test.v", "-test.run=^TestStoretestBootstrap$", "-test.timeout=3m")
		cmd.Env = append(os.Environ(), "BROKER_TEST_DATABASE_URL="+probeDSN)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestStoretestBootstrap") {
			t.Fatalf("%s real bootstrap: %v\n%s", build.Name, err, out)
		}
	})
}

// excludeBudgetSpend runs build's own budget executable (buildBudgetSpend) on a fresh database of
// its own while the other release holds the request count's key: its one Spend must wait behind
// that holder and pay once the holder lets go. The merge base's executable migrates the database
// with its release's Store.Migrate, as the historical administrator; head's serving runs no
// migration, so head's explicit migrate command migrates it first and head's executable spends as
// the serving LOGIN.
func excludeBudgetSpend(t *testing.T, builds lockReleases, build releaseBuild, site deployedLock) {
	t.Helper()
	ctx := testwait.Context(t)
	fixture := storetest.Empty(t)
	dsn := fixture.AdminURL
	if build.Name == builds.Head.Name {
		if out, err := migrationCommand(t, build.Broker, fixture.MigrationURL, migrateCommand).CombinedOutput(); err != nil {
			t.Fatalf("head migrate: %v\n%s", err, out)
		}
		dsn = fixture.ServingURL
	}
	withOtherReleaseLock(t, builds, build, site, fixture.AdminURL, "", advisory.OnePasswordBudget(), []any{int64(8330042)}, func() {
		cmd := exec.CommandContext(ctx, build.Budget, "-test.v", "-test.run=^TestBudgetSpend$", "-test.timeout=3m")
		cmd.Env = append(os.Environ(), "BROKER_TEST_DATABASE_URL="+dsn)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestBudgetSpend") {
			t.Fatalf("%s real budget spend: %v\n%s", build.Name, err, out)
		}
	})
}

// Neither release migrated this database, so its own builder must encounter 0061/0062: head's
// explicit migrate command as the migration LOGIN, and the merge base's serving boot as the
// historical administrator.
func excludeMixedMigration(t *testing.T, builds lockReleases, build releaseBuild, site deployedLock) {
	t.Helper()
	fixture := storetest.Empty(t)
	f := newApprovalFixture(t)
	f.binary = build.Broker
	withOtherReleaseLock(t, builds, build, site, fixture.AdminURL, "", advisory.MixedMigration(), []any{int64(8330002)}, func() {
		if build.Name == builds.Head.Name {
			if out, err := migrationCommand(t, build.Broker, fixture.MigrationURL, migrateCommand).CombinedOutput(); err != nil {
				t.Fatalf("head migrate: %v\n%s", err, out)
			}
			return
		}
		f.start(t, fixture.AdminURL, "http://127.0.0.1:0", f.signInEnv()...)
	})
	var shared int
	if err := connectToBroker(t, fixture.AdminURL).QueryRow(testwait.Context(t), "select count(*) from broker_schema_migrations where version in (61, 62)").Scan(&shared); err != nil || shared != 2 {
		t.Fatalf("%s recorded %d of the numbered concurrent indexes 0061 and 0062, %v; want both", build.Name, shared, err)
	}
}

func TestTheMergeBaseBrokerServesOnTheHeadSchema(t *testing.T) {
	t.Parallel()
	if !auditChild() {
		runAuditScenario(t, "schema")
		return
	}
	in := childInputs(t)
	e := openAuditEvidence(t, in)
	runtimeProperties(t, "merge-base-serves-head-schema")
	requireLockServer(t)
	builds := releaseBuilds(t)
	builds.Head.Broker = in.broker
	fixture := storetest.Empty(t)
	cmd := migrationCommand(t, builds.Head.Broker, fixture.MigrationURL, migrateCommand)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("head migrate: %v\n%s", err, out)
	}
	f := newApprovalFixture(t)
	f.binary = builds.Base.Broker
	servingURL, authority := fixture.ServingURL, "restricted serving LOGIN"
	if baselineBootMigrates(t, builds.Base.Module) {
		servingURL, authority = fixture.AdminURL, "historical administrator: immutable baseline boot DDL"
	}
	process := f.start(t, servingURL, "http://127.0.0.1:0", f.signInEnv()...)
	base := "http://" + process.Addr
	pods := podBroker{t: t, base: base, issuer: f.issuer, key: f.podKey, audience: approvalPodAudience}
	if status, body := mustRequest(t, process.Addr, "/healthz"); status != http.StatusOK {
		t.Fatalf("base health on head schema = %d %s", status, body)
	}
	launcher := pods.logIn(approvalLauncherService, approvalLauncherAccount)
	pod := pods.enroll(launcher, "base-on-head-schema", approvalPodAccount, "")
	if request := pods.ask(pod, approvalSecretName); request.State != "pending" || request.RecordID == nil {
		t.Fatalf("base request on head schema = %+v", request)
	}
	if status, body := pods.signed(pod, "/v1/enrollments/"+pod.enrollmentID+"/renew", nil); status != http.StatusOK {
		t.Fatalf("base renewal on head schema = %d %s", status, body)
	}
	e.record("merge-base-serves-head-schema", "actual-base-broker", auditPass, "merge-base broker serves health, enrollment, request and renewal on the head schema", map[string]any{"base_commit": builds.Base.Commit, "head_commit": builds.Head.Commit, "authority": authority})
	e.record("", "scenario-complete", auditPass, "all schema compatibility observations finished", "complete")
}
