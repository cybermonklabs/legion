//go:build delivery_upgrade_control && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/webhooktest"
)

const (
	upgradeOrigin       = "http://dispatch.test"
	upgradeProject      = "ROLL"
	upgradeRepo         = "example/rollback"
	upgradeRepositoryID = int64(570123)
	upgradeHead         = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	upgradeOtherHead    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	upgradeBase         = "cccccccccccccccccccccccccccccccccccccccc"
	upgradeMerge        = "dddddddddddddddddddddddddddddddddddddddd"
	upgradeIntake       = "_issue_blocker_deliveries_ordered_bases.up.sql"
	upgradeLaunch       = "_signed_launch_observation.up.sql"
)

type deliveryUpgradeRig struct {
	t              *testing.T
	old, candidate string
	dsn, nats      string
	pg             *pgx.Conn
	env            map[string]string
	broker         *ciphertokentest.StubBroker
}

func newDeliveryUpgradeRig(t *testing.T) *deliveryUpgradeRig {
	t.Helper()
	release, candidate := os.Getenv("DISPATCH_UPGRADE_OLD_BUILD"), os.Getenv("DISPATCH_UPGRADE_CANDIDATE_BINARY")
	if !filepath.IsAbs(release) || !filepath.IsAbs(candidate) {
		t.Fatal("delivery_upgrade_control_test must declare the old release and candidate executable")
	}
	old := filepath.Join(release, "envoy-dispatch")
	dsn := storetest.Empty(t)
	bootstrapEnv := migrateEnv(t, dsn)
	bootstrapEnv["DISPATCH_NATS_DISABLED"], bootstrapEnv["GOMAXPROCS"] = "1", "2"
	migrate := dispatchCommand(t, old, bootstrapEnv, "migrate")
	if output, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("bootstrap with the old release: %v\n%s", err, output)
	}
	pauseKeyFillBeforeFirstStart(t, old, dsn, bootstrapEnv)
	pg, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Close(context.WithoutCancel(t.Context())) })
	_, nats := testnats.Start(t)
	broker := ciphertokentest.NewStubBroker(t)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/repos/" + upgradeRepo + "/installation":
			_, _ = fmt.Fprint(w, `{"id":8591,"permissions":{"metadata":"read","contents":"read","pull_requests":"read"}}`)
		case "/app/installations/8591/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":%q,"expires_at":%q}`, uuid.NewString(), time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/repos/" + upgradeRepo:
			_, _ = fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, upgradeRepositoryID, upgradeRepo)
		case "/repos/" + upgradeRepo + "/git/ref/heads/main":
			_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, upgradeBase)
		default:
			if strings.HasSuffix(req.URL.Path, "/commits") || req.URL.Path == "/app/hook/deliveries" {
				_, _ = fmt.Fprint(w, `[]`)
				return
			}
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(github.Close)
	env := githubAppEnv(t, github.URL)
	maps.Copy(env, map[string]string{
		"DISPATCH_SERVER_URL":                       upgradeOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "upgrade-broker-account", uuid.NewString()),
	})
	return &deliveryUpgradeRig{t: t, old: old, candidate: candidate, dsn: dsn, nats: nats, pg: pg, broker: broker, env: env}
}

func (r *deliveryUpgradeRig) stageUnrelatedMigrations() []pgmigrate.Migration {
	r.t.Helper()
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		r.t.Fatal(err)
	}
	var rollback []pgmigrate.Migration
	for _, migration := range slices.Backward(migrations) {
		if strings.HasSuffix(migration.Name, upgradeIntake) || strings.HasSuffix(migration.Name, upgradeLaunch) {
			if migration.DownName == "" {
				r.t.Fatalf("%s has no rollback migration", migration.Name)
			}
			rollback = append(rollback, migration)
		}
	}
	database, err := store.Open(r.t.Context(), r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	defer database.Pool.Close()
	if _, err := database.MigrateLoaded(r.t.Context(), store.EmbeddedMigrations, func(version int) bool {
		return !slices.ContainsFunc(rollback, func(migration pgmigrate.Migration) bool { return migration.Version == version })
	}); err != nil {
		r.t.Fatalf("apply the candidate's unrelated migrations: %v", err)
	}
	return rollback
}

func stopUpgradeDispatch(t *testing.T, p *dispatchProcess) {
	t.Helper()
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
}

func (r *deliveryUpgradeRig) start(binary, roles string) *dispatchProcess {
	r.t.Helper()
	env := maps.Clone(r.env)
	if roles != "" {
		env["DISPATCH_ROLES"] = roles
	}
	p := startDispatchProcessWith(r.t, r.dsn, dispatchOptions{Binary: binary, NATSURL: r.nats, Env: env, SigningKey: olderBuildSigningKey})
	logOutputOnFailureEvent(r.t, filepath.Base(binary), p)
	p.waitHealthy(r.t)
	return p
}

func (r *deliveryUpgradeRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.pg.Exec(r.t.Context(), sql, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *deliveryUpgradeRig) createProject(p *dispatchProcess) {
	r.t.Helper()
	p.call(r.t, http.MethodPost, "/api/v1/projects", `{"key":"ROLL","name":"Rollback control"}`, http.StatusCreated)
	p.call(r.t, http.MethodPatch, "/api/v2/projects/ROLL", `{"default_repository":"example/rollback"}`, http.StatusOK)
}

func (r *deliveryUpgradeRig) issue(p *dispatchProcess, title string) string {
	r.t.Helper()
	body := encodedBody(r.t, map[string]any{"project": upgradeProject, "title": title, "force": true})
	return upgradeDecode[struct{ Key string }](r.t, p.call(r.t, http.MethodPost, "/api/v1/issues", body, http.StatusCreated)).Key
}

func upgradeDecode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var result T
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return result
}

func (r *deliveryUpgradeRig) actor(session, scope string) func(string, string) http.Header {
	r.t.Helper()
	caller := ciphertokentest.NewCaller(r.t)
	token := uuid.NewString()
	claims := apitest.LiveNamedToken(caller.JKT())
	claims.Session, claims.Projects = session, []string{upgradeProject}
	if scope != "" {
		claims.Scope = scope
	}
	r.broker.Says(token, claims)
	return func(method, path string) http.Header {
		return caller.Signed(r.t, method, upgradeOrigin+path, token).Header
	}
}

func (r *deliveryUpgradeRig) write(p *dispatchProcess, issue, method, suffix string, body any,
	actor func(string, string) http.Header,
) []byte {
	r.t.Helper()
	path := "/api/v2/issues/" + issue + suffix
	headers := actor(method, path)
	headers.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	answer := p.send(r.t, method, path, encodedBody(r.t, body), headers)
	if answer.status != http.StatusOK {
		r.t.Fatalf("%s %s: %s", method, path, answer)
	}
	return answer.body
}

func (r *deliveryUpgradeRig) workflow(p *dispatchProcess, issue string) report.TaskWorkflow {
	r.t.Helper()
	return upgradeDecode[report.TaskWorkflow](r.t, p.call(r.t, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", "", http.StatusOK))
}

func (r *deliveryUpgradeRig) launchTask(p *dispatchProcess, issue string, pull int, merges bool) (string, string, string) {
	r.t.Helper()
	const task = "work"
	daemon := r.actor(core.LegionDaemonSessionPrefixForTest+upgradeProject, cipheroauth.ScopeLegionStatus)
	definition := map[string]any{"id": task, "role": "implementer", "merges": merges}
	placement := report.Binding{TeamRun: uuid.NewString(), Session: "worker-" + strings.ToLower(issue), BindingID: uuid.NewString()}
	if pull != 0 {
		definition["repository"], definition["pull_request"] = upgradeRepo, pull
		placement.Repository, placement.PullRequest, placement.Revision = upgradeRepo, pull, upgradeHead
	}
	r.write(p, issue, http.MethodPut, "/plans/"+uuid.NewString(), map[string]any{
		"source": "default", "generation": 1, "tasks": []any{definition},
	}, daemon)
	revision := func() int64 {
		for _, slot := range r.workflow(p, issue).Tasks {
			if slot.ID == task && slot.ReadinessRevision > 0 {
				return slot.ReadinessRevision
			}
		}
		r.t.Fatalf("%s did not serve a readiness revision for %s", issue, task)
		return 0
	}
	grant := upgradeDecode[report.TaskGrant](r.t, r.write(p, issue, http.MethodPost, "/tasks/work/take",
		apitest.TakeTaskBody(placement.TeamRun, uuid.NewString(), revision()), daemon))
	if grant.Attempt == "" || grant.TeamRun != placement.TeamRun {
		r.t.Fatalf("take %s: %+v", issue, grant)
	}
	placement.ReadinessRevision = revision()
	confirmed := upgradeDecode[report.Confirmation](r.t, r.write(p, issue, http.MethodPut,
		"/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, placement, daemon))
	if pull != 0 && (confirmed.Placement == nil || confirmed.Placement.PullRequest != pull ||
		confirmed.Placement.RepositoryID != upgradeRepositoryID || confirmed.Placement.PullID != int64(38400+pull)) {
		r.t.Fatalf("launch %s did not retain the signed pull identity: %+v", issue, confirmed.Placement)
	}
	return grant.Attempt, placement.BindingID, placement.Session
}

type upgradePull struct {
	issue    string
	number   int
	revision string
	signed   bool
	merged   bool
	at       time.Time
}

func (r *deliveryUpgradeRig) deliver(pull upgradePull) {
	r.t.Helper()
	publisher, err := envoybustest.ConnectOwningStream([]string{r.nats}, envoybustest.WithName("rollback-control-webhooks"))
	if err != nil {
		r.t.Fatal(err)
	}
	defer publisher.Close()
	const stream, durable = testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable
	js := publisher.JS()
	wait := natsgo.Context(testwait.ReadingContext(r.t))
	testwait.Until(r.t, "Dispatch to bind the pull delivery consumer", func() (string, bool) {
		info, err := js.ConsumerInfo(stream, durable, wait)
		return fmt.Sprint(err), err == nil && info.PushBound
	})
	const owner, name = "example", "rollback"
	repository := map[string]any{"full_name": upgradeRepo, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main"}
	request := map[string]any{
		"number": pull.number, "state": "open", "title": "Control pull", "body": "Dispatch: " + pull.issue,
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", upgradeRepo, pull.number), "user": map[string]any{"login": "example-author"},
		"head":       map[string]any{"sha": pull.revision, "ref": "legion/work", "repo": repository},
		"base":       map[string]any{"sha": upgradeBase, "ref": "main", "repo": repository},
		"updated_at": pull.at.Format(time.RFC3339), "created_at": pull.at.Add(-time.Minute).Format(time.RFC3339),
	}
	if pull.signed {
		repository["id"], request["id"] = upgradeRepositoryID, 38400+pull.number
	}
	action := "opened"
	if pull.merged {
		action = "closed"
		request["state"], request["merged"] = "closed", true
		request["merge_commit_sha"], request["merged_at"] = upgradeMerge, pull.at.Format(time.RFC3339)
	}
	secret := uuid.NewString()
	appt := webhooktest.GitHubHandler(secret, "@legion", "", publisher, nil)
	data := encodedBody(r.t, map[string]any{"action": action, "number": pull.number, "repository": repository, "pull_request": request})
	apitest.PostSignedDelivery(r.t, appt, secret, "pull_request", uuid.NewString(), []byte(data), nil)
	stored, err := js.GetLastMsg(stream, contracts.GithubResourceSubject(owner, name, "pr", fmt.Sprint(pull.number)), wait)
	if err != nil {
		r.t.Fatal(err)
	}
	testwait.Until(r.t, "Dispatch to acknowledge the exact pull webhook", func() (string, bool) {
		info, err := js.ConsumerInfo(stream, durable, wait)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("ack %d, sent %d", info.AckFloor.Stream, stored.Sequence), info.AckFloor.Stream >= stored.Sequence
	})
}

func (r *deliveryUpgradeRig) readCatalog() map[string]string {
	r.t.Helper()
	rows, err := r.pg.Query(r.t.Context(), `
		select 'function ' || p.oid::regprocedure::text, pg_get_functiondef(p.oid)
		from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p')
		union all
		select 'view ' || c.oid::regclass::text, pg_get_viewdef(c.oid, false)
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('v', 'm')
		union all
		select 'trigger ' || t.tgrelid::regclass::text || '.' || t.tgname, pg_get_triggerdef(t.oid, false)
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where not t.tgisinternal and not c.relispartition and c.relnamespace = 'public'::regnamespace`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	result := map[string]string{}
	for rows.Next() {
		var object, definition string
		if err := rows.Scan(&object, &definition); err != nil {
			r.t.Fatal(err)
		}
		result[object] = definition
	}
	if err := rows.Err(); err != nil || len(result) == 0 {
		r.t.Fatalf("read catalog: %d definitions, %v", len(result), err)
	}
	return result
}

func (r *deliveryUpgradeRig) records(issue string) string {
	r.t.Helper()
	var result string
	if err := r.pg.QueryRow(r.t.Context(), `select jsonb_build_object(
		'heads', (select jsonb_agg(to_jsonb(h) - 'signed_launch_observation' - 'signed_launch_facts_order' order by h.repo, h.number)
			from pull_request_heads h where h.issue_key = $1),
		'deliveries', (select jsonb_agg(to_jsonb(d) order by d.repo, d.number)
			from delivery_pull_requests d where d.issue_key = $1),
		'launches', (select jsonb_agg(to_jsonb(l) order by l.run_id, l.launch)
			from workflow_run_launches l where l.issue_key = $1)
	)::text`, issue).Scan(&result); err != nil {
		r.t.Fatal(err)
	}
	return result
}

func (r *deliveryUpgradeRig) migrationApplied(migration pgmigrate.Migration) bool {
	r.t.Helper()
	var found bool
	if err := r.pg.QueryRow(r.t.Context(), `select exists (select from schema_migrations where version = $1)`, migration.Version).Scan(&found); err != nil {
		r.t.Fatal(err)
	}
	return found
}

func (r *deliveryUpgradeRig) down(migration pgmigrate.Migration) {
	r.t.Helper()
	body := migration.Down
	if dir := os.Getenv("DISPATCH_UPGRADE_MIGRATIONS"); dir != "" {
		data, err := os.ReadFile(filepath.Join(dir, migration.DownName))
		if err != nil {
			r.t.Fatal(err)
		}
		body = string(data)
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(body)), "begin;") {
		r.exec(body)
	} else {
		r.exec("begin;\n" + body + "\ncommit;")
	}
	r.exec(`delete from schema_migrations where version = $1`, migration.Version)
}

func (r *deliveryUpgradeRig) requireRetainedAPI(p *dispatchProcess, issue, title, attempt, session string, pull int) {
	r.t.Helper()
	path := "/api/v2/issues/" + issue
	body := p.call(r.t, http.MethodGet, path+"?exclude=artifacts", "", http.StatusOK)
	read := upgradeDecode[struct{ Key, Title string }](r.t, body)
	if read.Key != issue || read.Title != title {
		r.t.Errorf("old reader lost issue %s: %s", issue, body)
	}
	type issueEvent struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	events := upgradeDecode[struct{ Items []issueEvent }](r.t,
		p.call(r.t, http.MethodGet, path+"/events", "", http.StatusOK))
	if !slices.ContainsFunc(events.Items, func(event issueEvent) bool {
		if event.Type != "pull_request.finalized" {
			return false
		}
		final := upgradeDecode[model.PullRequestFinalizedEventPayload](r.t, event.Payload)
		return final.Repository == upgradeRepo && final.Number == pull &&
			final.Head == upgradeHead && final.Merge == upgradeMerge && final.State == "merged"
	}) {
		r.t.Errorf("old reader lost finalization for %s#%d on %s", upgradeRepo, pull, issue)
	}
	for _, held := range r.workflow(p, issue).Attempts {
		if held.ID == attempt {
			for _, launch := range held.Launches {
				if launch.Number == 1 && launch.Session == session {
					return
				}
			}
		}
	}
	r.t.Errorf("old reader lost launch 1 for session %s on attempt %s of %s", session, attempt, issue)
}

type upgradeDeliveryEffects struct {
	finalizations, exactFinalizations, reports, closes int
}

func (r *deliveryUpgradeRig) effects(t *testing.T, issue string, pull int) upgradeDeliveryEffects {
	t.Helper()
	var counts upgradeDeliveryEffects
	if err := r.pg.QueryRow(t.Context(), `select
		count(*) filter (where type = 'pull_request.finalized'),
		count(*) filter (where type = 'pull_request.finalized' and payload @> jsonb_build_object(
			'repository', $2::text, 'number', $3::int, 'head', $4::text, 'merge', $5::text, 'state', 'merged', 'protected', true)),
		(select count(*) from workflow_run_reports where issue_key = $1),
		count(*) filter (where type = 'issue.closed')
		from events where issue_key = $1`,
		issue, upgradeRepo, pull, upgradeHead, upgradeMerge).Scan(
		&counts.finalizations, &counts.exactFinalizations, &counts.reports, &counts.closes); err != nil {
		t.Fatal(err)
	}
	return counts
}

func TestDeliveryStoreRollback(t *testing.T) {
	t.Parallel()
	r := newDeliveryUpgradeRig(t)
	old := r.start(r.old, "")
	r.createProject(old)
	const oldTitle, newTitle = "Work before upgrade", "Work after upgrade"
	oldIssue := r.issue(old, oldTitle)
	oldAttempt, _, oldSession := r.launchTask(old, oldIssue, 0, false)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	r.deliver(upgradePull{issue: oldIssue, number: 41, revision: upgradeHead, signed: true, merged: true, at: at})
	r.requireRetainedAPI(old, oldIssue, oldTitle, oldAttempt, oldSession, 41)
	stopUpgradeDispatch(t, old)
	rollback := r.stageUnrelatedMigrations()
	r.exec(`select pg_advisory_lock($1)`, store.IndexRetirementLockKey)
	before := r.readCatalog()
	oldRows := r.records(oldIssue)

	candidate := r.start(r.candidate, "")
	newIssue := r.issue(candidate, newTitle)
	r.deliver(upgradePull{issue: newIssue, number: 42, revision: upgradeHead, signed: true, at: at})
	for _, migration := range rollback {
		if !r.migrationApplied(migration) {
			t.Fatalf("the candidate did not apply %s", migration.Name)
		}
	}
	hasLaunch := slices.ContainsFunc(rollback, func(migration pgmigrate.Migration) bool {
		return strings.HasSuffix(migration.Name, upgradeLaunch)
	})
	if hasLaunch {
		var witnessed bool
		if err := r.pg.QueryRow(t.Context(), `select signed_launch_observation is not null
			from pull_request_heads where repo = $1 and number = 42`, upgradeRepo).Scan(&witnessed); err != nil || !witnessed {
			t.Fatalf("the candidate did not store the signed launch observation: witnessed=%t, error=%v", witnessed, err)
		}
		if err := r.pg.QueryRow(t.Context(), `select signed_launch_observation is null
			or signed_launch_observation @> jsonb_build_array(lower($1::text), 41, $2::text)
			from pull_request_heads where repo = $1 and number = 41`, upgradeRepo, upgradeHead).Scan(&witnessed); err != nil || !witnessed {
			t.Fatalf("the candidate gave the pre-upgrade pull an observation its retained signed event does not hold: held=%t, error=%v", witnessed, err)
		}
	}
	assignedPull := 0
	if hasLaunch {
		assignedPull = 42
	}
	newAttempt, _, newSession := r.launchTask(candidate, newIssue, assignedPull, false)
	r.deliver(upgradePull{issue: newIssue, number: 42, revision: upgradeHead, signed: true, merged: true, at: at.Add(time.Second)})
	stopUpgradeDispatch(t, candidate)
	newRows := r.records(newIssue)
	stored := upgradeDecode[struct {
		Heads, Launches []json.RawMessage
	}](t, []byte(newRows))
	if len(stored.Heads) != 1 || len(stored.Launches) != 1 {
		t.Fatalf("candidate writes must retain one pull and one launch before rollback: %s", newRows)
	}
	for _, migration := range rollback {
		r.down(migration)
		t.Logf("rolled back %s", migration.DownName)
	}

	t.Run("catalog_and_rows", func(t *testing.T) {
		after := r.readCatalog()
		keys := slices.Sorted(maps.Keys(before))
		for _, key := range keys {
			if after[key] != before[key] {
				at := 0
				for at < len(before[key]) && at < len(after[key]) && before[key][at] == after[key][at] {
					at++
				}
				t.Errorf("rollback changed %s at byte %d (%d bytes before, %d after)", key, at, len(before[key]), len(after[key]))
			}
		}
		for _, key := range slices.Sorted(maps.Keys(after)) {
			if _, found := before[key]; !found {
				t.Errorf("rollback left an extra catalog definition: %s", key)
			}
		}
		for issue, want := range map[string]string{oldIssue: oldRows, newIssue: newRows} {
			if got := r.records(issue); got != want {
				t.Errorf("rollback changed retained values or NULLs for %s: before %s, after %s", issue, want, got)
			}
		}
	})
	t.Run("old_reader", func(t *testing.T) {
		read := *r
		read.t = t
		if os.Getenv("DISPATCH_UPGRADE_DROP_RETAINED_LAUNCH") == "1" {
			read.exec(`delete from workflow_run_launches where issue_key = $1 and run_id = $2`, newIssue, newAttempt)
		}
		reader := read.start(read.old, "")
		read.requireRetainedAPI(reader, oldIssue, oldTitle, oldAttempt, oldSession, 41)
		read.requireRetainedAPI(reader, newIssue, newTitle, newAttempt, newSession, 42)
		stopUpgradeDispatch(t, reader)
	})
}

func TestOldWriterAlongsideNewDeliveryReader(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	r := newDeliveryUpgradeRig(t)
	old := r.start(r.old, "")
	r.createProject(old)
	blocker := r.issue(old, "The work that must be delivered")
	good := r.issue(old, "Work that reaches the protected branch")
	waiter := r.issue(old, "Waiting for the reported work")
	goodWaiter := r.issue(old, "Waiting for the exact protected merge")
	unreported := r.issue(old, "Assigned work without a report")
	unreportedWaiter := r.issue(old, "Waiting for the assigned work")
	unfinalized := r.issue(old, "Reported work without a signed finalization")
	unfinalizedWaiter := r.issue(old, "Waiting for the signed finalization")
	for issue, source := range map[string]string{
		waiter: blocker, goodWaiter: good, unreportedWaiter: unreported, unfinalizedWaiter: unfinalized,
	} {
		old.call(t, http.MethodPatch, "/api/v1/issues/"+issue,
			encodedBody(t, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": []string{source}}), http.StatusOK)
	}
	stopUpgradeDispatch(t, old)

	producer := r.start(r.candidate, "")
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	r.deliver(upgradePull{issue: blocker, number: 51, revision: upgradeHead, signed: true, at: at})
	r.deliver(upgradePull{issue: good, number: 52, revision: upgradeHead, signed: true, at: at})
	r.deliver(upgradePull{issue: unreported, number: 54, revision: upgradeHead, signed: true, at: at})
	r.deliver(upgradePull{issue: unfinalized, number: 55, revision: upgradeHead, signed: true, at: at})
	wrongAttempt, wrongBinding, wrongSession := r.launchTask(producer, blocker, 0, true)
	goodAttempt, goodBinding, goodSession := r.launchTask(producer, good, 0, true)
	unfinalizedAttempt, unfinalizedBinding, unfinalizedSession := r.launchTask(producer, unfinalized, 0, true)
	r.launchTask(producer, unreported, 54, true)
	submit := func(p *dispatchProcess, issue, attempt, binding, session string, number int) {
		t.Helper()
		worker := r.actor(session, "")
		body := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
			Summary: "Reported the work", Verdict: "pass", Commit: upgradeHead, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: upgradeRepo, Number: number},
		}}
		receipt := upgradeDecode[report.Receipt](t, r.write(p, issue, http.MethodPut, "/runs/"+attempt+"/reports", body, worker))
		if receipt.ID == "" || receipt.Status != report.Accepted {
			t.Fatalf("the report for %s was not accepted: %+v", issue, receipt)
		}
	}
	submit(producer, good, goodAttempt, goodBinding, goodSession, 52)
	submit(producer, unfinalized, unfinalizedAttempt, unfinalizedBinding, unfinalizedSession, 55)
	r.deliver(upgradePull{issue: good, number: 52, revision: upgradeHead, signed: true, merged: true, at: at.Add(time.Second)})
	r.deliver(upgradePull{issue: unreported, number: 54, revision: upgradeOtherHead, signed: true, merged: true, at: at.Add(time.Second)})
	stopUpgradeDispatch(t, producer)

	r.exec(`create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select true $$`)
	reader := r.start(r.candidate, "api,rooms")
	previousWriter := r.start(r.old, "")
	requireWait := func(t *testing.T, stage, dependent string, want ...string) {
		t.Helper()
		got := upgradeDecode[struct {
			UnmetBlockers []string `json:"unmet_blockers"`
		}](t, reader.call(t, http.MethodGet, "/api/v2/issues/"+dependent, "", http.StatusOK)).UnmetBlockers
		if !slices.Equal(got, want) {
			t.Errorf("%s: new reader has unmet blockers %v for %s, want %v", stage, got, dependent, want)
		}
	}
	writeFromOld := func(t *testing.T, pull upgradePull) {
		t.Helper()
		writer := *r
		writer.t = t
		writer.deliver(pull)
	}
	t.Run("same_revision_after_signed_finalization", func(t *testing.T) {
		requireWait(t, "the signed exact finalization delivers", goodWaiter)
		before := r.effects(t, good, 52)
		if before.exactFinalizations != 1 || before.reports != 1 {
			t.Fatalf("expected one signed exact finalization and one accepted report, got %+v", before)
		}
		writeFromOld(t, upgradePull{issue: good, number: 52, revision: upgradeHead, merged: true, at: at.Add(2 * time.Second)})
		requireWait(t, "the old write preserves the signed finalization", goodWaiter)
		if after := r.effects(t, good, 52); after != before {
			t.Errorf("the old write changed finalizations, receipts, or closes: before %+v, after %+v", before, after)
		}
	})
	t.Run("same_revision_without_signed_finalization", func(t *testing.T) {
		requireWait(t, "before the old write", unfinalizedWaiter, unfinalized)
		before := r.effects(t, unfinalized, 55)
		if before.finalizations != 0 || before.reports != 1 {
			t.Fatalf("expected an accepted report without a finalization, got %+v", before)
		}
		writeFromOld(t, upgradePull{issue: unfinalized, number: 55, revision: upgradeHead, merged: true, at: at.Add(2 * time.Second)})
		requireWait(t, "the old write without a signed finalization does not deliver", unfinalizedWaiter, unfinalized)
		after := r.effects(t, unfinalized, 55)
		if after.reports != before.reports || after.closes != before.closes {
			t.Errorf("the old write changed receipts or closes: before %+v, after %+v", before, after)
		}
	})
	t.Run("assigned_merge_before_report", func(t *testing.T) {
		requireWait(t, "the assigned pull reached the protected branch at another revision before the worker reported", unreportedWaiter, unreported)
	})
	submit(reader, blocker, wrongAttempt, wrongBinding, wrongSession, 51)
	t.Run("different_revision_after_report", func(t *testing.T) {
		requireWait(t, "before the old write", waiter, blocker)
		writeFromOld(t, upgradePull{issue: blocker, number: 53, revision: upgradeOtherHead, merged: true, at: at})
		writeFromOld(t, upgradePull{issue: blocker, number: 51, revision: upgradeOtherHead, merged: true, at: at.Add(2 * time.Second)})
		requireWait(t, "the old write at a different revision does not deliver", waiter, blocker)
	})

	var oldOnly, savedReports bool
	if err := r.pg.QueryRow(t.Context(), `select
		exists (select from pull_request_heads where repo = $1 and number = 53 and pull_repository_id is null and pull_request_id is null),
		(select count(*) = 3 from workflow_run_reports where issue_key in ($2, $3, $4) and state in ('accepted', 'applied'))`,
		upgradeRepo, blocker, good, unfinalized).Scan(&oldOnly, &savedReports); err != nil {
		t.Fatal(err)
	}
	if !oldOnly || !savedReports {
		t.Errorf("writes from both binaries lost a row: name-only=%t reports=%t", oldOnly, savedReports)
	}
	stopUpgradeDispatch(t, previousWriter)
	stopUpgradeDispatch(t, reader)
}
