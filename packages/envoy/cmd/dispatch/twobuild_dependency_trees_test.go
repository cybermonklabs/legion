//go:build twobuild && testhooks

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	createStagedSetting   = "DISPATCH_TEST_CREATE_STAGED"
	daemonOrigin          = "http://dispatch.test"
	headWriterApplication = "dispatch-head-writer"
)

var (
	eventInsertStatement = regexp.MustCompile(`insert into events\b`)
	commitStatement      = regexp.MustCompile(`(?i)^commit$`)
)

func installWritePauses(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "the pause of one application's writes", `
		create function dispatch_test_pause_write() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock_shared(hashtext('dispatch-test-pause-write'),
				hashtext((select split_part(reset_val, ' ', 1) from pg_catalog.pg_settings where name = 'application_name')));
			return new;
		end $$`)
	apitest.SeedExec(t, database, "the pause before a graph write's event", fmt.Sprintf(`
		create trigger dispatch_test_pause_event before insert on events for each row
		when (new.type in ('issue.created', 'issue.updated', '%s')) execute function dispatch_test_pause_write()`, model.PlanRecordedEventType))
}

func pauseWritesOf(t *testing.T, database *store.Store, applications ...string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	pause, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pause.Rollback(ctx) })
	for _, application := range applications {
		if _, err := pause.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-test-pause-write'), hashtext($1))`, application); err != nil {
			t.Fatalf("pause the writes of %s: %v", application, err)
		}
	}
	return pause
}

func endPause(t *testing.T, pause pgx.Tx) {
	t.Helper()
	if err := pause.Rollback(context.Background()); err != nil {
		t.Fatalf("let the paused write go: %v", err)
	}
}

type graphWrite struct {
	method, path, body string
	header             http.Header
	stored             string
	names              []any
}

func (w graphWrite) sendTo(process *dispatchProcess) <-chan httpAnswer {
	return crossBuildWrite{process, w.method, w.path, w.body}.sendAs(w.header)
}

func (w graphWrite) commit(t *testing.T, process *dispatchProcess) {
	t.Helper()
	if answer := process.send(t, w.method, w.path, w.body, w.header); answer.status/100 != 2 {
		t.Fatalf("%s %s %s answered %s", w.method, w.path, w.body, answer)
	}
}

func (w graphWrite) requireStored(t *testing.T, database *store.Store, want bool) {
	t.Helper()
	var stored bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (`+w.stored+`)`, w.names...).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != want {
		t.Errorf("the edge of %s %s %s is stored=%t, want %t", w.method, w.path, w.body, stored, want)
	}
}

func blockedBy(t *testing.T, issue, blocker string) graphWrite {
	t.Helper()
	return graphWrite{
		method: http.MethodPatch, path: "/api/v1/issues/" + issue, header: asUser(dispatchTestLogin),
		body:   jsonBody(t, map[string]any{"blocked_by": []string{blocker}}),
		stored: `select from issue_links where issue_key = $1 and target_key = $2 and kind = 'blocked_by'`, names: []any{issue, blocker},
	}
}

func movedUnder(t *testing.T, issue, parent string) graphWrite {
	t.Helper()
	return graphWrite{
		method: http.MethodPatch, path: "/api/v1/issues/" + issue, header: asUser(dispatchTestLogin),
		body:   jsonBody(t, map[string]any{"parent": parent}),
		stored: `select from issues where key = $1 and parent_key = $2`, names: []any{issue, parent},
	}
}

type graphRefusal struct {
	status int
	code   string
}

var (
	linkRefusal  = graphRefusal{http.StatusConflict, "DEPENDENCY_CYCLE"}
	depthRefusal = graphRefusal{http.StatusConflict, "PARENT_INPUT"}
	planRefusal  = graphRefusal{http.StatusBadRequest, "PLAN_INPUT"}
)

type secondWrite struct {
	Awaited, Passed string
}

func readSecondWrite(t *testing.T, database *store.Store, first uint32, writers []string) secondWrite {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		with dependency(classid, name) as (
			values (x'54524545'::int::oid, 'a tree''s lock')
		), locks as (
			select l.*, dependency.name, writer.query from pg_locks l join pg_stat_activity writer on writer.pid = l.pid
			left join dependency on l.locktype = 'advisory' and l.objsubid = 2 and l.classid = dependency.classid
			where l.pid <> $1 and writer.datname = current_database() and split_part(writer.application_name, ' ', 1) = any($2)
		)
		select coalesce((select waiting.name from locks waiting
				join pg_locks held on held.locktype = waiting.locktype and held.database = waiting.database
					and held.classid = waiting.classid and held.objid = waiting.objid and held.objsubid = waiting.objsubid
				where not waiting.granted and waiting.name is not null and held.pid = $1 and held.granted limit 1), ''),
			coalesce((select waiting.locktype || ' lock in ' || left(regexp_replace(waiting.query, '\s+', ' ', 'g'), 80) from locks waiting
				where not waiting.granted and waiting.name is null
					and exists (select from locks held where held.pid = waiting.pid and held.granted and held.name is not null) limit 1), '')`,
		first, writers)
	if err != nil {
		t.Fatal(err)
	}
	read, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[secondWrite])
	if err != nil {
		t.Fatalf("read what the write beside backend %d waits for: %v", first, err)
	}
	return read
}

func sendBeside(t *testing.T, builds *twoBuilds, firstBuild *dispatchProcess, first, second graphWrite) (firstAnswer, secondAnswer httpAnswer) {
	t.Helper()
	secondBuild := builds.current()
	if firstBuild == secondBuild {
		secondBuild = builds.previous()
	}
	firstSide, secondSide := builds.sideOf(firstBuild), builds.sideOf(secondBuild)

	pause := pauseWritesOf(t, builds.database, firstSide.application, secondSide.application)
	firstSent := first.sendTo(firstBuild)
	firstPID, _ := queuedBackend(t, builds.database, pause, firstSide.writers, eventInsertStatement)
	secondSent := second.sendTo(secondBuild)
	beside := testwait.Until(t, "the "+secondSide.name+"'s write to wait for a dependency lock of the "+firstSide.name+"'s, or to pass its own", func() (secondWrite, bool) {
		read := readSecondWrite(t, builds.database, firstPID, secondSide.writers)
		return read, read != (secondWrite{}) || len(secondSent) != 0
	})
	if beside.Awaited == "" {
		t.Errorf("while the %s's write stood open, the %s's waited for no dependency lock that it holds, and went on to %s",
			firstSide.name, secondSide.name, cmp.Or(beside.Passed, "its answer"))
	}
	endPause(t, pause)

	firstAnswer = awaitAnswer(t, firstSent, "the "+firstSide.name+"'s write")
	secondAnswer = awaitAnswer(t, secondSent, "the "+secondSide.name+"'s write")
	t.Logf("the %s's write, first, answered %d %s; the %s's, second, waited for %s and answered %d %s",
		firstSide.name, firstAnswer.status, firstAnswer.code(), secondSide.name, cmp.Or(beside.Awaited, "no dependency lock"), secondAnswer.status, secondAnswer.code())
	if firstAnswer.status/100 != 2 {
		t.Errorf("the %s's write, first, answered %s; want it committed", firstSide.name, firstAnswer)
	}
	return firstAnswer, secondAnswer
}

func raceGraphWrites(t *testing.T, builds *twoBuilds, firstBuild *dispatchProcess, first, second graphWrite, refusal graphRefusal) {
	t.Helper()
	_, secondAnswer := sendBeside(t, builds, firstBuild, first, second)
	if secondAnswer.status != refusal.status || secondAnswer.code() != refusal.code {
		t.Errorf("the second write answered %s; want %d %s", secondAnswer, refusal.status, refusal.code)
	}
	first.requireStored(t, builds.database, true)
	second.requireStored(t, builds.database, false)
}

func requireSoundGraph(t *testing.T, database *store.Store, projects []string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select key from issues where project_key = any($1) order by key`, projects)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if ring := apitest.RingAmong(t, database, keys); len(ring) != 0 {
		t.Errorf("the stored graph holds a ring of waits: %+v", ring)
	}
	var links int
	if err := database.Pool.QueryRow(t.Context(), `
		with recursive climb(parent, links) as (
			select parent_key, 0 from issues where key = any($1)
			union all
			select above.parent_key, links + 1 from climb join issues above on above.key = climb.parent where links <= $2
		) select max(links) from climb`, keys, core.ParentDepthCapForTest).Scan(&links); err != nil {
		t.Fatal(err)
	}
	if links > core.ParentDepthCapForTest {
		t.Errorf("the stored graph holds a chain of more than %d parent links", core.ParentDepthCapForTest)
	}
}

type graphFixture struct {
	t        *testing.T
	process  *dispatchProcess
	projects []string
}

func (g *graphFixture) project() string {
	g.t.Helper()
	key := uniqueProjectKey(g.t, "TREE")
	g.process.createProject(g.t, key, "Dependency trees")
	g.projects = append(g.projects, key)
	return key
}

func (g *graphFixture) issue(project, title, parent string) string {
	g.t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	var created struct {
		Key string `json:"key"`
	}
	answer := g.process.call(g.t, http.MethodPost, "/api/v1/issues", jsonBody(g.t, body), http.StatusCreated)
	if err := json.Unmarshal(answer, &created); err != nil || created.Key == "" {
		g.t.Fatalf("create %q: %v: %s", title, err, answer)
	}
	return created.Key
}

func (g *graphFixture) chain(title string, links int) (root, end string) {
	g.t.Helper()
	project := g.project()
	root = g.issue(project, title+" 0", "")
	end = root
	for link := range links {
		end = g.issue(project, fmt.Sprintf("%s %d", title, link+1), end)
	}
	return root, end
}

func linksThatNameNoCommonProject(g *graphFixture) (first, second graphWrite) {
	b, d := g.issue(g.project(), "B", ""), g.issue(g.project(), "D", "")
	a, c := g.issue(g.project(), "A, a child of D", d), g.issue(g.project(), "C, a child of B", b)
	return blockedBy(g.t, a, b), blockedBy(g.t, c, d)
}

func crossingReparents(g *graphFixture) (first, second graphWrite) {
	c, p := g.issue(g.project(), "C", ""), g.issue(g.project(), "P", "")
	m, n := g.issue(g.project(), "M", ""), g.issue(g.project(), "N", "")
	for _, stands := range []graphWrite{blockedBy(g.t, c, n), blockedBy(g.t, m, p)} {
		stands.commit(g.t, g.process)
	}
	return movedUnder(g.t, c, p), movedUnder(g.t, m, n)
}

func reparentsPastTheDepthCap(g *graphFixture) (first, second graphWrite) {
	_, topEnd := g.chain("Top", 10)
	middle, middleEnd := g.chain("Middle", 10)
	bottom, _ := g.chain("Bottom", 12)
	return movedUnder(g.t, middle, topEnd), movedUnder(g.t, bottom, middleEnd)
}

func countGraphDeadlocks(t *testing.T, builds *twoBuilds) (requireNone func()) {
	t.Helper()
	own, before := append(rollOwnApplications(t, builds.database), headWriterApplication), rollDeadlocks(t, builds.database)
	return func() {
		t.Helper()
		stop(t, builds.previous(), builds.current())
		rollAwaitProcessBackendsEnded(t, builds.database, own)
		if deadlocks := rollDeadlocks(t, builds.database) - before; deadlocks != 0 {
			t.Errorf("PostgreSQL ended %d deadlocks between the two builds", deadlocks)
		}
	}
}

func TestTwoBuildsCommitOneOfTwoWritesThatCloseARing(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	requireNoDeadlock := countGraphDeadlocks(t, builds)
	previous := builds.startNamed(t, true, previousApplication)
	current := builds.startNamed(t, false, currentApplication)
	caseBuild := map[*dispatchProcess]string{previous: "the previous build", current: "this build"}
	installWritePauses(t, builds.database)

	for _, row := range []struct {
		name    string
		plant   func(*graphFixture) (first, second graphWrite)
		refusal graphRefusal
	}{
		{"two links that name no common project", linksThatNameNoCommonProject, linkRefusal},
		{"two crossing reparents", crossingReparents, linkRefusal},
		{"two reparents that together pass the depth cap", reparentsPastTheDepthCap, depthRefusal},
	} {
		for _, first := range []*dispatchProcess{current, previous} {
			t.Run(row.name+", "+caseBuild[first]+" first", func(t *testing.T) {
				planted := &graphFixture{t: t, process: current}
				one, other := row.plant(planted)
				raceGraphWrites(t, builds, first, one, other, row.refusal)
				requireSoundGraph(t, builds.database, planted.projects)
			})
		}
	}
	served := scrapeMetrics(t, current)
	for _, timed := range []string{"wait", "hold"} {
		series := "envoy_dispatch_advisory_lock_" + timed + `_seconds_count{lock="dependency-tree"}`
		if metricSample(t, served, series) == 0 {
			t.Errorf("the /metrics of this build has no count of %s after its writes", series)
		}
	}
	requireNoDeadlock()
}

func patchingIssue(t *testing.T, issue string, body map[string]any) graphWrite {
	t.Helper()
	return graphWrite{method: http.MethodPatch, path: "/api/v1/issues/" + issue, header: asUser(dispatchTestLogin), body: jsonBody(t, body)}
}

func TestTwoBuildsThatWriteAtOnceKeepTheStoredRowsEqualToTheWalk(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	requireNoDeadlock := countGraphDeadlocks(t, builds)
	previous := builds.startNamed(t, true, previousApplication)
	current := builds.startNamed(t, false, currentApplication)
	caseBuild := map[*dispatchProcess]string{previous: "the previous build", current: "this build"}
	installWritePauses(t, builds.database)
	const served, stated = "two-builds-served", "two-builds-stated"
	for _, id := range []string{served, stated} {
		current.call(t, http.MethodPost, "/api/v2/priorities", jsonBody(t, map[string]string{"id": id, "title": "Priority " + id}), http.StatusCreated)
	}

	type tree struct{ project, root, moved, below, joined string }
	fromAnotherTree := func(change map[string]any) func(tree) (one, other graphWrite) {
		return func(tree tree) (one, other graphWrite) {
			return patchingIssue(t, tree.root, change), patchingIssue(t, tree.joined, map[string]any{"parent": tree.below})
		}
	}
	for _, row := range []struct {
		name   string
		writes func(tree) (one, other graphWrite)
	}{
		{"a move and a create below the moved issue", func(tree tree) (one, other graphWrite) {
			return patchingIssue(t, tree.moved, map[string]any{"parent": tree.joined}), graphWrite{
				method: http.MethodPost, path: "/api/v1/issues", header: asUser(dispatchTestLogin),
				body: jsonBody(t, map[string]any{"project": tree.project, "title": "Made below", "parent": tree.below, "force": true}),
			}
		}},
		{"advances and a move into the tree", fromAnotherTree(map[string]any{"advances": []string{served, stated}})},
		{"components and a move into the tree", fromAnotherTree(map[string]any{"components": map[string]any{"mode": "none", "reason": "It changes no component."}})},
		{"the repository and a move into the tree", fromAnotherTree(map[string]any{"repo": "example/widget"})},
	} {
		for _, first := range []*dispatchProcess{current, previous} {
			for _, otherFirst := range []bool{false, true} {
				name := row.name + ", " + caseBuild[first] + " first"
				if otherFirst {
					name = row.name + ", the second write first, by " + caseBuild[first]
				}
				t.Run(name, func(t *testing.T) {
					planted := &graphFixture{t: t, process: current}
					project := planted.project()
					root, joined := planted.issue(project, "Root", ""), planted.issue(project, "Joined", "")
					moved := planted.issue(project, "Moved", root)
					below := planted.issue(project, "Below", moved)
					patchingIssue(t, root, map[string]any{"advances": []string{served}}).commit(t, current)
					one, other := row.writes(tree{project: project, root: root, moved: moved, below: below, joined: joined})
					if otherFirst {
						one, other = other, one
					}
					if _, second := sendBeside(t, builds, first, one, other); second.status/100 != 2 {
						t.Errorf("the second write answered %s; want it committed", second)
					}
					requirePriorityMembersEqualTheWalk(t, builds, name)
					requireIssueResolvedEqualTheWalk(t, builds, name)
					requireSoundGraph(t, builds.database, planted.projects)
				})
			}
		}
	}
	requireNoDeadlock()
}

type projectDaemons struct {
	broker *ciphertokentest.StubBroker
	caller *ciphertokentest.Caller
}

func newProjectDaemons(t *testing.T) projectDaemons {
	t.Helper()
	return projectDaemons{broker: ciphertokentest.NewStubBroker(t), caller: ciphertokentest.NewCaller(t)}
}

func (d projectDaemons) env(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"DISPATCH_SERVER_URL":                       daemonOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                d.broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-account-token", "two-builds-account"),
	}
}

func (d projectDaemons) signs(t *testing.T, project, method, path string) http.Header {
	t.Helper()
	token := "daemon-of-" + project
	answer := apitest.LiveNamedToken(d.caller.JKT())
	answer.Session, answer.Scope, answer.Projects = core.LegionDaemonSessionPrefixForTest+project, cipheroauth.ScopeLegionStatus, []string{project}
	d.broker.Says(token, answer)
	signed := d.caller.Signed(t, method, daemonOrigin+path, token).Header
	return http.Header{"Authorization": signed.Values("Authorization"), "Dpop": signed.Values("DPoP")}
}

func (d projectDaemons) planNeeding(t *testing.T, project, issue, needed string) graphWrite {
	t.Helper()
	path := "/api/v2/issues/" + issue + "/plans/" + uuid.NewString()
	return graphWrite{
		method: http.MethodPut, path: path, header: d.signs(t, project, http.MethodPut, path),
		body: jsonBody(t, map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{
			apitest.GraphTask("work", "dispatch://"+needed),
		}}),
		stored: `select from workflow_nodes where kind = 'plan' and attributes->>'issue' = $1 and attributes @> jsonb_build_object(
			'tasks', jsonb_build_array(jsonb_build_object('qualified_needs', jsonb_build_array(jsonb_build_object('issue', $2::text)))))`,
		names: []any{issue, needed},
	}
}

func TestTwoBuildsCommitOneOfAPlanWriteAndALinkThatCloseARing(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	apitest.ActivateQualifiedNeedFixture(t, builds.database)
	requireNoDeadlock := countGraphDeadlocks(t, builds)
	daemons := newProjectDaemons(t)
	staged := map[string]string{createStagedSetting: "1"}
	previousPlans, read := listsSetting(t, builds.build.path("envoy-dispatch"), createStagedSetting)
	if !read {
		t.Fatalf("the %s does not list its settings", builds.previousName())
	}
	previousEnv := map[string]string{}
	if previousPlans {
		previousEnv = staged
	}
	previous := builds.startNamed(t, true, previousApplication, daemons.env(t), previousEnv)
	current := builds.startNamed(t, false, currentApplication, daemons.env(t), staged)
	caseBuild := map[*dispatchProcess]string{previous: "the previous build", current: "this build"}
	installWritePauses(t, builds.database)

	planners := []*dispatchProcess{current}
	if previousPlans {
		planners = append(planners, previous)
	}
	for _, planner := range planners {
		for _, first := range []*dispatchProcess{current, previous} {
			t.Run(caseBuild[planner]+"'s plan, "+caseBuild[first]+" first", func(t *testing.T) {
				planted := &graphFixture{t: t, process: current}
				project := planted.project()
				a, b := planted.issue(project, "A", ""), planted.issue(project, "B", "")
				plan, link := daemons.planNeeding(t, project, a, b), blockedBy(t, b, a)
				if first == planner {
					raceGraphWrites(t, builds, first, plan, link, linkRefusal)
				} else {
					raceGraphWrites(t, builds, first, link, plan, planRefusal)
				}
				requireSoundGraph(t, builds.database, planted.projects)
			})
		}
	}
	requireNoDeadlock()
}

func headIntoTheProtectedBase(issue string, number int, state string) delivery.PullRequestHead {
	now := time.Now().UTC()
	head := delivery.PullRequestHead{
		Repo: apitest.ProtectedDeliveryRepo, Number: number, HeadSHA: apitest.DeliveryHeadSHA(number), HeadRef: fmt.Sprintf("legion/work-%d", number),
		BaseRef: "main", State: state, IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
		VerifiedHeadRepository: apitest.ProtectedDeliveryRepo, EventAt: &now, CheckedAt: &now,
	}
	if state == "merged" {
		head.MergeCommitSHA, head.MergedAt = apitest.DeliveryHeadSHA(900000+number), &now
	}
	return apitest.WithTestPullIDs(head)
}

func requireUnmetBlockers(t *testing.T, database *store.Store, what, issue string, want ...string) {
	t.Helper()
	var unmet []string
	if err := database.Pool.QueryRow(t.Context(), `select `+store.IssueUnmetBlockersOf("$1"), issue).Scan(&unmet); err != nil {
		t.Fatalf("read the unmet blockers of %s: %v", issue, err)
	}
	if !slices.Equal(unmet, want) {
		t.Fatalf("%s, %s waits for %v, want %v", what, issue, unmet, want)
	}
}

func requireBlockedByAlone(t *testing.T, database *store.Store, what string, pid uint32, holder pgx.Tx) {
	t.Helper()
	var blockers []uint32
	if err := database.Pool.QueryRow(t.Context(), `select pg_blocking_pids($1::int)`, pid).Scan(&blockers); err != nil {
		t.Fatal(err)
	}
	if want := []uint32{store.ConnForTest(holder).PgConn().PID()}; !slices.Equal(blockers, want) {
		t.Errorf("%s waits for the backends %v, want the test's own %v alone", what, blockers, want)
	}
}

func TestAnAdmissionOfTheBuildBeforeAndADeliveryWriteCommitTogether(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	apitest.EnablePlannedBlockerDelivery(t, builds.database)
	requireNoDeadlock := countGraphDeadlocks(t, builds)
	daemons := newProjectDaemons(t)
	previous := builds.startNamed(t, true, previousApplication, daemons.env(t))
	current := builds.startNamed(t, false, currentApplication, daemons.env(t))
	installWritePauses(t, builds.database)
	apitest.SeedExec(t, builds.database, "the protected base of "+apitest.ProtectedDeliveryRepo, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.ProtectedDeliveryRepo, apitest.DeliveryHeadSHA(0))
	apitest.SeedExec(t, builds.database, "the pause before a head write's commit", `
		create constraint trigger dispatch_test_pause_head after insert or update on pull_request_heads
		deferrable initially deferred for each row execute function dispatch_test_pause_write()`)

	config := builds.database.Pool.Config().Copy()
	config.ConnConfig.RuntimeParams["application_name"] = headWriterApplication
	writer, writerPID := apitest.OneConnectionStoreOn(t, config)

	for i, order := range []struct {
		name           string
		admissionFirst bool
	}{{"the admission commits first", true}, {"the delivery write commits first", false}} {
		t.Run(order.name, func(t *testing.T) {
			planted := &graphFixture{t: t, process: current}
			project := planted.project()
			blocker, waiter := planted.issue(project, "Delivered and open", ""), planted.issue(project, "Waits for the delivery", "")
			merged, open := 40+2*i, 41+2*i
			apitest.SeedExec(t, builds.database, "the planned merge of "+blocker, `
				insert into workflow_task_slots (issue_key, task_key, task_id, merges) values ($1, 'default/work', 'work', true)`, blocker)
			apitest.SeedExec(t, builds.database, "the pull request of the planned merge", `
				insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ($1, $2, $3, 'default/work')`,
				apitest.ProtectedDeliveryRepo, merged, blocker)
			current.call(t, http.MethodPatch, "/api/v1/issues/"+waiter, `{"status":"todo","labels":["legion"]}`, http.StatusOK)
			blockedBy(t, waiter, blocker).commit(t, current)
			requireUnmetBlockers(t, builds.database, "before the merge", waiter, blocker)
			if err := delivery.UpsertPullRequestHead(t.Context(), builds.database.Pool, events.NewBroker(), headIntoTheProtectedBase(blocker, merged, "merged")); err != nil {
				t.Fatal(err)
			}
			requireUnmetBlockers(t, builds.database, "after the merge", waiter)

			var sequence int64
			if err := builds.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, waiter).Scan(&sequence); err != nil {
				t.Fatal(err)
			}
			admissionPause := pauseWritesOf(t, builds.database, previousApplication)
			path := "/api/v1/issues/" + waiter
			admission := crossBuildWrite{previous, http.MethodPatch, path,
				jsonBody(t, map[string]any{"expected_sequence": sequence, "check_admission": true, "status": "in_progress"})}.
				sendAs(daemons.signs(t, project, http.MethodPatch, path))
			admissionPID, _ := queuedBackend(t, builds.database, admissionPause, previousWriters, eventInsertStatement)

			headPause := pauseWritesOf(t, builds.database, headWriterApplication)
			headStored := make(chan error, 1)
			go func() {
				headStored <- delivery.UpsertPullRequestHead(context.Background(), writer.Pool, nil, headIntoTheProtectedBase(blocker, open, "open"))
			}()
			queuedBackend(t, builds.database, headPause, []string{headWriterApplication}, commitStatement)
			requireBlockedByAlone(t, builds.database, "the admission", admissionPID, admissionPause)
			requireBlockedByAlone(t, builds.database, "the delivery write", writerPID(), headPause)

			admits := func() {
				endPause(t, admissionPause)
				answer := awaitAnswer(t, admission, "the "+builds.previousName()+"'s admission")
				var admitted struct {
					Checked bool   `json:"admission_checked"`
					Status  string `json:"status"`
					LastSeq int64  `json:"last_seq"`
				}
				if err := json.Unmarshal(answer.body, &admitted); err != nil || answer.status/100 != 2 ||
					!admitted.Checked || admitted.Status != "in_progress" || admitted.LastSeq <= sequence {
					t.Errorf("the %s's admission of %s after sequence %d answered %s (%v); want it admitted", builds.previousName(), waiter, sequence, answer, err)
				}
			}
			stores := func() {
				endPause(t, headPause)
				if err := testwait.Receive(t, "this build's delivery write", headStored); err != nil {
					t.Errorf("this build's delivery write: %v", err)
				}
			}
			if order.admissionFirst {
				admits()
				stores()
			} else {
				stores()
				admits()
			}
			requireUnmetBlockers(t, builds.database, "after the second pull request", waiter, blocker)
		})
	}
	requireNoDeadlock()
}
