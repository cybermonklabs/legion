//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

type dependencyLockPairing int

const (
	earlierDependencyPairing dependencyLockPairing = iota + 1
	treeLockPairing
)

// dependencyLockPairingOf chooses the test case from the previous build's
// registered dependency protocol, never its tag, commit, job name or environment.
// Protocol 0 requires the earlier locks; protocol 1 exercises tree locks.
func dependencyLockPairingOf(protocol int) (dependencyLockPairing, error) {
	switch protocol {
	case 0:
		return earlierDependencyPairing, nil
	case store.DependencyLockProtocol:
		return treeLockPairing, nil
	default:
		return 0, fmt.Errorf("the previous build registers dependency lock protocol %d; the rows cover only 0 and %d", protocol, store.DependencyLockProtocol)
	}
}

// dependencyGateRowSkip skips only the protocol-0 arrival cases beside protocol 1:
// a tree build's arrival takes no earlier-protocol gate, while the ring race still
// exercises the protocol-1 pairing.
func dependencyGateRowSkip(pairing dependencyLockPairing) string {
	if pairing == treeLockPairing {
		return "The previous build takes tree locks. Its arrival never takes the earlier protocol's gate; TestTwoBuildsCommitOneOfTwoWritesThatCloseARing covers this pairing."
	}
	return ""
}

func TestTheDependencyLockRowsDecideTheirCaseByThePreviousBuildsProtocol(t *testing.T) {
	for _, row := range []struct {
		protocol int
		pairing  dependencyLockPairing
		skip     bool
	}{
		{0, earlierDependencyPairing, false},
		{store.DependencyLockProtocol, treeLockPairing, true},
	} {
		pairing, err := dependencyLockPairingOf(row.protocol)
		if err != nil || pairing != row.pairing {
			t.Errorf("protocol %d gives pairing %d, error %v; want pairing %d", row.protocol, pairing, err, row.pairing)
		}
		reason := dependencyGateRowSkip(pairing)
		if (reason != "") != row.skip || (row.skip && !strings.Contains(reason, "TestTwoBuildsCommitOneOfTwoWritesThatCloseARing")) {
			t.Errorf("protocol %d gives skip reason %q; want skip=%t and a covering test named if skipped", row.protocol, reason, row.skip)
		}
	}
	if pairing, err := dependencyLockPairingOf(store.DependencyLockProtocol + 1); err == nil {
		t.Errorf("unknown dependency protocol gives pairing %d; want an error", pairing)
	}
}

// forEachDependencyBuild runs the dependency races beside both the previous
// release and the pinned protocol-0 release. Cases cover crossing dependency
// writes and reparents, a reparent that moves a root, the depth cap, and the
// publish/registration arrival gate. Each case reads the registered protocol;
// the pin supplies another build, not another way to decide the protocol.
func forEachDependencyBuild(t *testing.T, run func(*testing.T, *twoBuilds)) {
	t.Helper()
	t.Run("previous release", func(t *testing.T) { run(t, newTwoBuilds(t)) })
	t.Run("pinned earlier dependency release", func(t *testing.T) { run(t, newEarlierDependencyBuilds(t)) })
}

func dependencyPairing(t *testing.T, builds *twoBuilds, protocol int) dependencyLockPairing {
	t.Helper()
	pairing, err := dependencyLockPairingOf(protocol)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the %s registers dependency lock protocol %d", builds.previousName(), protocol)
	return pairing
}

func skipEarlierDependencyRow(t *testing.T, builds *twoBuilds) {
	t.Helper()
	pairing := dependencyPairing(t, builds, previousBuildDependencyLockProtocol(t, builds.build))
	if reason := dependencyGateRowSkip(pairing); reason != "" {
		t.Skip(reason)
	}
}

func startDependencyRace(t *testing.T, builds *twoBuilds) dependencyLockPairing {
	t.Helper()
	previous := builds.startNamed(t, true, previousApplication)
	pairing := dependencyPairing(t, builds, registeredDependencyLockProtocol(t, builds.database, previous, builds.previousName(), builds.build.commit))
	builds.startNamed(t, false, currentApplication)
	return pairing
}

const earlierDependencyModeLine = "an earlier dependency-lock build is live or arriving: the dependency writes it locks take its locks too, and priority_members recomputes take their key exclusively"

var (
	dependencyEventInsert       = regexp.MustCompile(`insert into events\b`)
	dependencyAdvisoryStatement = regexp.MustCompile(`pg_advisory_xact_lock`)
)

// startupApplication reads the application_name a backend's connection started with. An issue
// write's transaction renames itself under the test hooks (api.IssuePatchApplicationName), and
// in the same-tree run both builds' writes carry that name, so a pause that must hold one build's
// write alone reads the startup name, which a transaction-local name leaves as it was. A trigger's
// WHEN clause takes no subquery, so the trigger functions read it.
const startupApplication = `(select reset_val from pg_catalog.pg_settings where name = 'application_name')`

// Both builds append the issue's event after their walks and row writes. The trigger parks
// only the named build at that point. The negative control arms both builds on separate keys.
func pauseDependencyCommits(t *testing.T, database *store.Store, application string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	key := int64(4815162350)
	if application == currentApplication {
		key++
	}
	for _, statement := range []string{
		`create or replace function dispatch_test_hold_dependency_event() returns trigger language plpgsql as $$
		begin
			if ` + startupApplication + ` = tg_argv[1] then
				perform pg_advisory_xact_lock_shared(tg_argv[0]::bigint);
			end if;
			return new;
		end;
		$$`,
		fmt.Sprintf(`create trigger %s before insert on events for each row
			when (new.type = 'issue.updated')
			execute function dispatch_test_hold_dependency_event('%d', '%s')`,
			pgx.Identifier{"hold_dependency_event_" + application}.Sanitize(), key, application),
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("pause the dependency commits of %s: %v", application, err)
		}
	}
	return holdInTransaction(t, database, `select pg_advisory_xact_lock($1)`, key)
}

type dependencyEdit struct {
	issue, target string
	reparent      bool
}

func blockedByEdit(issue, target string) dependencyEdit {
	return dependencyEdit{issue: issue, target: target}
}
func reparentEdit(issue, target string) dependencyEdit {
	return dependencyEdit{issue: issue, target: target, reparent: true}
}

func (e dependencyEdit) request(process *dispatchProcess) crossBuildWrite {
	body := fmt.Sprintf(`{"blocked_by":[%q]}`, e.target)
	if e.reparent {
		body = fmt.Sprintf(`{"parent":%q}`, e.target)
	}
	return crossBuildWrite{process: process, method: http.MethodPatch, path: "/api/v1/issues/" + e.issue, body: body}
}

func (e dependencyEdit) commit(t *testing.T, process *dispatchProcess) {
	t.Helper()
	write := e.request(process)
	process.call(t, write.method, write.path, write.body, http.StatusOK)
}

// Read the committed graph, not the response's projection of a transaction's own writes.
func (e dependencyEdit) requireStored(t *testing.T, database *store.Store, stored bool) {
	t.Helper()
	query := `select exists (select 1 from issue_links where issue_key = $1 and target_key = $2 and kind = 'blocked_by')`
	if e.reparent {
		query = `select exists (select 1 from issues where key = $1 and parent_key = $2)`
	}
	var got bool
	if err := database.Pool.QueryRow(context.Background(), query, e.issue, e.target).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != stored {
		t.Errorf("edge %+v stored=%t, want %t", e, got, stored)
	}
}

func newDependencyProjects(t *testing.T, process *dispatchProcess, count int) []string {
	t.Helper()
	projects := make([]string, count)
	for i := range projects {
		projects[i] = uniqueProjectKey(t, "DEP")
		process.createProject(t, projects[i], "Dependency locks")
	}
	return projects
}

func newDependencyIssue(t *testing.T, process *dispatchProcess, project, title string) string {
	t.Helper()
	key, _ := process.createIssueIn(t, project, title, "A spec.\n")
	return key
}

const deploymentDependencyLock = `pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`

// The queued wait must be a dependency lock held by the first writer, not a later row or owner
// lock. A build beside protocol 0 must still hold no tree lock while it waits on the earlier ones.
func requireDependencyLockWait(t *testing.T, database *store.Store, waiter, blocker uint32, pairing dependencyLockPairing, want dependencyRaceWant) {
	t.Helper()
	var tree, project, deployment, hasTree bool
	err := database.Pool.QueryRow(context.Background(), `
		select classid::bigint = $3 and ($4 = '' or objid::bigint = (hashtext($4)::bigint & 4294967295)),
		       classid::bigint = (hashtext('dispatch-issue-dependencies')::bigint & 4294967295),
		       classid::bigint = (hashtext('dispatch-issue-dependencies-deployment')::bigint & 4294967295) and objid = 0,
		       exists (select 1 from pg_locks held where held.pid = $1 and held.granted
		               and held.locktype = 'advisory' and held.objsubid = 2 and held.classid::bigint = $3)
		from pg_locks where pid = $1 and not granted and locktype = 'advisory' and objsubid = 2
		  and $2::integer = any(pg_blocking_pids(pid))`, waiter, blocker, int64(advisorystore.DependencyTreeLockNamespace), want.treeRoot).Scan(&tree, &project, &deployment, &hasTree)
	if err != nil {
		t.Fatalf("read dependency lock backend %d waits for behind %d: %v", waiter, blocker, err)
	}
	if pairing == earlierDependencyPairing {
		if hasTree || !(deployment || (want.projectLockOK && project)) {
			t.Fatalf("backend %d beside the earlier build waits on deployment=%t project=%t, holds tree=%t; want an earlier dependency lock before any tree lock (project allowed: %t)", waiter, deployment, project, hasTree, want.projectLockOK)
		}
	} else if !tree {
		t.Fatalf("backend %d beside this tree's protocol did not wait on the expected tree lock (root %q; empty means any)", waiter, want.treeRoot)
	}
}

type dependencyRaceWant struct {
	refusal       string
	projectLockOK bool
	treeRoot      string
}

func raceDependencyEdits(t *testing.T, builds *twoBuilds, pairing dependencyLockPairing, first, second dependencyEdit, want dependencyRaceWant) {
	t.Helper()
	pause := pauseDependencyCommits(t, builds.database, previousApplication)
	firstAnswer := first.request(builds.previous()).send()
	firstPID, _ := queuedBackend(t, builds.database, pause, previousWriters, dependencyEventInsert, 20*time.Second)
	secondAnswer := second.request(builds.current()).send()
	secondPID, statement := queuedBackend(t, builds.database, pause, currentWriters, dependencyAdvisoryStatement, 20*time.Second, firstPID)
	t.Logf("this build's PATCH waits in %q behind the previous build's paused PATCH", statement)
	requireDependencyLockWait(t, builds.database, secondPID, firstPID, pairing, want)
	release(t, pause)

	if answer := testwait.Receive(t, "the previous build's PATCH after its pause was released", firstAnswer); answer.status != http.StatusOK {
		t.Errorf("the previous build's PATCH answered %s; want 200", answer)
	}
	if answer := testwait.Receive(t, "this build's PATCH after the previous build's pause was released", secondAnswer); answer.status != http.StatusConflict || answer.code() != want.refusal {
		t.Errorf("this build's PATCH answered %s; want 409 %s", answer, want.refusal)
	}
	first.requireStored(t, builds.database, true)
	second.requireStored(t, builds.database, false)
	if pairing == earlierDependencyPairing {
		builds.current().WaitForOutput(t, earlierDependencyModeLine)
	}
}

// B→C, D→E and E→A already stand. The two proposed edges A→B and C→D name no common
// project, so the earlier project locks alone cannot keep the full ring from committing.
func disjointDependencyRing(t *testing.T, process *dispatchProcess) (first, second dependencyEdit, committed []dependencyEdit) {
	t.Helper()
	p := newDependencyProjects(t, process, 3)
	a := newDependencyIssue(t, process, p[0], "A")
	b := newDependencyIssue(t, process, p[0], "B")
	c := newDependencyIssue(t, process, p[1], "C")
	d := newDependencyIssue(t, process, p[1], "D")
	e := newDependencyIssue(t, process, p[2], "E")
	committed = []dependencyEdit{blockedByEdit(b, c), blockedByEdit(d, e), blockedByEdit(e, a)}
	for _, edge := range committed {
		edge.commit(t, process)
	}
	return blockedByEdit(a, b), blockedByEdit(c, d), committed
}

func TestTwoBuildsCommitOneOfTwoWritesThatCloseARing(t *testing.T) {
	t.Run("direct ring", func(t *testing.T) {
		forEachDependencyBuild(t, func(t *testing.T, builds *twoBuilds) {
			pairing := startDependencyRace(t, builds)
			p := newDependencyProjects(t, builds.previous(), 2)
			a := newDependencyIssue(t, builds.previous(), p[0], "A")
			b := newDependencyIssue(t, builds.previous(), p[1], "B")
			raceDependencyEdits(t, builds, pairing, blockedByEdit(a, b), blockedByEdit(b, a), dependencyRaceWant{refusal: "DEPENDENCY_CYCLE", projectLockOK: true})
		})
	})
	t.Run("ring across three projects", func(t *testing.T) {
		forEachDependencyBuild(t, func(t *testing.T, builds *twoBuilds) {
			pairing := startDependencyRace(t, builds)
			first, second, committed := disjointDependencyRing(t, builds.previous())
			raceDependencyEdits(t, builds, pairing, first, second, dependencyRaceWant{refusal: "DEPENDENCY_CYCLE"})
			for _, edge := range committed {
				edge.requireStored(t, builds.database, true)
			}
		})
	})
}

func TestTwoBuildsCommitOneOfTwoCrossingReparents(t *testing.T) {
	forEachDependencyBuild(t, func(t *testing.T, builds *twoBuilds) {
		pairing := startDependencyRace(t, builds)
		previous := builds.previous()
		projects := newDependencyProjects(t, previous, 2)
		c := newDependencyIssue(t, previous, projects[0], "C")
		p := newDependencyIssue(t, previous, projects[0], "P")
		m := newDependencyIssue(t, previous, projects[1], "M")
		n := newDependencyIssue(t, previous, projects[1], "N")
		for _, edge := range []dependencyEdit{blockedByEdit(c, n), blockedByEdit(m, p)} {
			edge.commit(t, previous)
		}
		raceDependencyEdits(t, builds, pairing, reparentEdit(c, p), reparentEdit(m, n), dependencyRaceWant{refusal: "DEPENDENCY_CYCLE"})
	})
}

// Probe the schema migrated by the previous binary alone, not the lane database:
// the lane already runs this build's migrations, even when the previous build
// shipped neither trigger. The probe needs no checkout or Git metadata.
func previousHasPriorityMembersTriggers(t *testing.T, build previousBuild) bool {
	t.Helper()
	database := soloDatabase(t, "priority members triggers "+build.dir, build.path("envoy-dispatch"))
	var hasParent, hasTuples bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from pg_catalog.pg_trigger
			where tgrelid = to_regclass('public.issues') and tgname = 'issues_priority_members_parent'),
		exists (select 1 from pg_catalog.pg_trigger
			where tgrelid = to_regclass('public.priority_tuples') and tgname = 'priority_tuples_priority_members')
	`).Scan(&hasParent, &hasTuples); err != nil {
		t.Fatalf("read priority members triggers in the previous build's schema at %s: %v", build.commit, err)
	}
	return hasParent && hasTuples
}

func pausePreviousPriorityMembersRecompute(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	// The statement trigger also fires when the previous build finds no members to insert.
	const key = int64(4815162352)
	if _, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create function dispatch_test_hold_priority_members() returns trigger language plpgsql as $$
		begin
			if `+startupApplication+` = '%s' then
				perform pg_advisory_xact_lock_shared(%d::bigint);
			end if;
			return null;
		end $$;
		create trigger dispatch_test_hold_priority_members after insert on priority_members
		for each statement execute function dispatch_test_hold_priority_members();
	`, previousApplication, key)); err != nil {
		t.Fatalf("pause the previous build inside its priority members recompute: %v", err)
	}
	return holdInTransaction(t, database, `select pg_advisory_xact_lock($1)`, key)
}

func TestTwoBuildsOrderPriorityMembersRecomputes(t *testing.T) {
	forEachDependencyBuild(t, func(t *testing.T, builds *twoBuilds) {
		if !previousHasPriorityMembersTriggers(t, builds.build) {
			t.Skipf("the %s at %s lacks the priority members trigger migrations; TestBesideAnEarlierBuildAnAncestorMovedUnderAnAdvancesPatchLeavesThePriorityMembersEqualToTheWalk covers the exclusive pairing",
				builds.previousName(), builds.build.commit)
		}
		pairing := startDependencyRace(t, builds)
		testwait.Eventually(t, "the boot fill of priority members to finish", func() bool {
			return priorityMembersFillDone(t, builds)
		})
		previous, current := builds.previous(), builds.current()
		project := newDependencyProjects(t, previous, 1)[0]
		root := newDependencyIssue(t, previous, project, "The ancestor")
		x := newDependencyIssue(t, previous, project, "The new parent")
		reparentEdit(x, root).commit(t, previous)
		y := newDependencyIssue(t, previous, project, "The issue that moves")
		priority := strings.ToLower(project) + "-ancestor"
		current.call(t, http.MethodPost, "/api/v1/priorities",
			jsonBody(t, map[string]string{"id": priority, "title": "The ancestor's priority"}), http.StatusCreated)

		pause := pausePreviousPriorityMembersRecompute(t, builds.database)
		first := reparentEdit(y, x).request(previous).send()
		previousPID, _ := queuedBackend(t, builds.database, pause, previousWriters, regexp.MustCompile(`(?i)^commit$`), 20*time.Second)
		second := crossBuildWrite{process: current, method: http.MethodPatch, path: "/api/v1/issues/" + root,
			body: fmt.Sprintf(`{"advances":[%q]}`, priority)}.send()
		requirePriorityMembersCrossBuildWait(t, builds.database, previousPID, root, pairing)
		release(t, pause)

		if answer := answerWithin(t, first, answerBound, "the previous build's reparent"); answer.status != http.StatusOK {
			t.Fatalf("the previous build's reparent answered %s; want 200", answer)
		}
		if answer := answerWithin(t, second, answerBound, "this build's advances PATCH"); answer.status != http.StatusOK {
			t.Fatalf("this build's advances PATCH answered %s; want 200", answer)
		}
		const after = "the previous build's reparent and this build's advances PATCH"
		requirePriorityMembersEqualTheWalk(t, builds, after)
		requirePriorityMemberRows(t, builds, after, []string{priority},
			member(priority, root, true, false), member(priority, x, false, true), member(priority, y, false, true))
	})
}

func requirePriorityMembersCrossBuildWait(t *testing.T, database *store.Store, previousPID uint32, root string, pairing dependencyLockPairing) {
	t.Helper()
	heldMode, waitKey := "ExclusiveLock", "the priority members key at commit"
	sameProtocol := pairing == treeLockPairing
	if sameProtocol {
		// The same-build CI lane marks both transactions, so the tree lock orders them
		// before the second recompute can acquire the common key in shared mode.
		heldMode, waitKey = "ShareLock", "the tree lock"
	}
	testwait.Eventually(t, fmt.Sprintf("this build to wait in ExclusiveLock for %s behind previous backend %d", waitKey, previousPID), func() bool {
		var held []string
		var waited bool
		err := database.Pool.QueryRow(t.Context(), `
			select array(select mode from pg_locks
				where pid = $1 and granted and locktype = 'advisory' and objsubid = 2
				  and classid = hashtext('dispatch-priority-members')::oid and objid = 0),
			exists (select 1 from pg_locks l join pg_stat_activity a on a.pid = l.pid
				where a.datname = current_database() and a.application_name = any($2)
				  and not l.granted and l.locktype = 'advisory' and l.objsubid = 2 and l.mode = 'ExclusiveLock'
				  and $1 = any(pg_blocking_pids(l.pid))
				  and (case when $3 then l.classid = $4::oid and l.objid = hashtext($5)::oid
					else l.classid = hashtext('dispatch-priority-members')::oid and l.objid = 0
					     and lower(a.query) = 'commit' end))`,
			previousPID, currentWriters, sameProtocol, uint32(advisorystore.DependencyTreeLockNamespace), root).Scan(&held, &waited)
		if err != nil {
			t.Fatalf("read priority members lock modes behind previous backend %d: %v", previousPID, err)
		}
		if len(held) != 1 || held[0] != heldMode {
			t.Fatalf("previous backend %d holds priority members lock modes %v; want only %s", previousPID, held, heldMode)
		}
		return waited
	})
	if sameProtocol {
		t.Log("the previous build held the priority members key shared; this build waited for its tree lock in exclusive mode")
	} else {
		t.Log("the previous build held the priority members key exclusive; this build's commit waited for it in exclusive mode")
	}
}

func TestAnEarlierBuildsReparentThatMovesARootClosesNoRing(t *testing.T) {
	forEachDependencyBuild(t, func(t *testing.T, builds *twoBuilds) {
		pairing := startDependencyRace(t, builds)
		previous := builds.previous()
		projects := newDependencyProjects(t, previous, 3)
		r := newDependencyIssue(t, previous, projects[0], "First root")
		w := newDependencyIssue(t, previous, projects[2], "Second root")
		// The reparent's walk also reads W's tree. Put R first in tree lock order so this
		// build reads R's old root, waits on it, and then has to recheck the moved root.
		var order int
		if err := builds.database.Pool.QueryRow(context.Background(), `select case
			when hashtext($1) < hashtext($2) then -1 when hashtext($1) > hashtext($2) then 1 else 0 end`, r, w).Scan(&order); err != nil {
			t.Fatal(err)
		}
		if order == 0 {
			t.Fatalf("the fixture's roots %s and %s share a tree lock", r, w)
		}
		if order > 0 {
			r, w = w, r
			projects[0], projects[2] = projects[2], projects[0]
		}
		rChild := newDependencyIssue(t, previous, projects[0], "R's child")
		s := newDependencyIssue(t, previous, projects[1], "S")
		sChild := newDependencyIssue(t, previous, projects[1], "S's child")
		reparentEdit(rChild, r).commit(t, previous)
		reparentEdit(sChild, s).commit(t, previous)
		blockedByEdit(s, w).commit(t, previous)
		// W waits on its blocker's done, which reaches W's start through S only after R moves.
		raceDependencyEdits(t, builds, pairing, reparentEdit(r, sChild), blockedByEdit(w, rChild), dependencyRaceWant{refusal: "DEPENDENCY_CYCLE", projectLockOK: true, treeRoot: r})
	})
}

func newDependencyChain(t *testing.T, process *dispatchProcess, project, title string, depth int) (root, deepest string) {
	t.Helper()
	root = newDependencyIssue(t, process, project, title)
	deepest = root
	for i := 1; i <= depth; i++ {
		created := process.call(t, http.MethodPost, "/api/v1/issues",
			fmt.Sprintf(`{"project":%q,"title":%q,"parent":%q,"spec":"A spec.\n","force":true}`, project, fmt.Sprintf("%s at depth %d", title, i), deepest), http.StatusCreated)
		var issue struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
			t.Fatalf("create the issue at depth %d: %v: %s", i, err, created)
		}
		deepest = issue.Key
	}
	return root, deepest
}

func TestTwoBuildsCommitOneOfTwoReparentsThatTogetherPassTheDepthCap(t *testing.T) {
	forEachDependencyBuild(t, func(t *testing.T, builds *twoBuilds) {
		pairing := startDependencyRace(t, builds)
		previous := builds.previous()
		p := newDependencyProjects(t, previous, 3)
		_, tEnd := newDependencyChain(t, previous, p[0], "T", 10)
		mRoot, mEnd := newDependencyChain(t, previous, p[1], "M", 10)
		bRoot, _ := newDependencyChain(t, previous, p[2], "B", 12)
		// The two joins together make 34 links, above the 32-link cap.
		raceDependencyEdits(t, builds, pairing, reparentEdit(mRoot, tEnd), reparentEdit(bRoot, mEnd), dependencyRaceWant{refusal: "PARENT_INPUT", projectLockOK: true, treeRoot: mRoot})
	})
}

func TestEachProcessRecordsItsDependencyLockProtocol(t *testing.T) {
	forEachDependencyBuild(t, func(t *testing.T, builds *twoBuilds) {
		want := previousBuildDependencyLockProtocol(t, builds.build)
		dependencyPairing(t, builds, want)
		previous := builds.startNamed(t, true, previousApplication)
		current := builds.startNamed(t, false, currentApplication)
		if got := registeredDependencyLockProtocol(t, builds.database, previous, builds.previousName(), builds.build.commit); got != want {
			t.Errorf("the %s registered dependency lock protocol %d, want %d as when it boots alone", builds.previousName(), got, want)
		}
		if got := registeredDependencyLockProtocol(t, builds.database, current, builds.currentName(), ""); got != store.DependencyLockProtocol {
			t.Errorf("this build registered dependency lock protocol %d, want %d", got, store.DependencyLockProtocol)
		}
	})
}

// An earlier arrival waits exclusively on the gate held by the parked writer, not on an
// unrelated boot lock. pg_locks identifies the gate even though the insert calls it in a trigger.
func dependencyGateWaiter(t *testing.T, database *store.Store, blocker uint32) (string, bool) {
	t.Helper()
	var query string
	err := database.Pool.QueryRow(context.Background(), `
		select activity.query from pg_stat_activity activity join pg_locks lock on lock.pid = activity.pid
		where activity.datname = current_database() and activity.application_name = $1
		  and lock.locktype = 'advisory' and not lock.granted and lock.mode = 'ExclusiveLock'
		  and lock.classid::bigint = $2 and lock.objid::bigint = $3 and lock.objsubid = 2
		  and exists (select 1 from pg_locks held where held.pid = $4 and held.locktype = 'advisory'
		              and held.classid = lock.classid and held.objid = lock.objid and held.objsubid = 2
		              and held.granted and held.mode = 'ShareLock')
		  and $4::integer = any(pg_blocking_pids(activity.pid))`,
		previousApplication, int64(advisorystore.DependencyLockGateNamespace), int64(advisorystore.DependencyLockGateKey), blocker).Scan(&query)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatalf("read the backend waiting for the dependency gate: %v", err)
	}
	return query, true
}

func startDependencyArrival(t *testing.T, builds *twoBuilds, dist string) *dispatchProcess {
	t.Helper()
	options := builds.options(nil)
	options.Binary, options.WebDist = builds.build.path("envoy-dispatch"), dist
	builds.a = startDispatchProcessWith(t, builds.databaseURL(t)+"&application_name="+previousApplication, options)
	return builds.a
}

func awaitDependencyArrival(t *testing.T, builds *twoBuilds, blocker uint32, statement string) {
	t.Helper()
	testwait.Eventually(t, "the previous build to wait for the dependency gate in "+statement, func() bool {
		query, waiting := dependencyGateWaiter(t, builds.database, blocker)
		if waiting {
			if !strings.Contains(query, statement) {
				t.Fatalf("the previous build waits for the dependency gate in %q, want %q", query, statement)
			}
			return true
		}
		select {
		case <-builds.previous().Exited:
			t.Fatalf("the %s exited before waiting for the dependency gate:\n%s", builds.previousName(), builds.previous().Output.String())
		default:
		}
		return false
	})
}

func requireDependencyOK(t *testing.T, answered <-chan httpAnswer, what string) {
	t.Helper()
	if answer := testwait.Receive(t, what, answered); answer.status != http.StatusOK {
		t.Fatalf("%s answered %s; want 200", what, answer)
	}
}

func TestThePreviousBuildsBootWaitsForADependencyWriteInFlight(t *testing.T) {
	forEachDependencyBuild(t, func(t *testing.T, builds *twoBuilds) {
		skipEarlierDependencyRow(t, builds)
		current := builds.startNamed(t, false, currentApplication)
		project := newDependencyProjects(t, current, 1)[0]
		a := newDependencyIssue(t, current, project, "A")
		b := newDependencyIssue(t, current, project, "B")
		c := newDependencyIssue(t, current, project, "C")
		pause := pauseDependencyCommits(t, builds.database, currentApplication)
		patched := blockedByEdit(a, b).request(current).send()
		patchPID, _ := queuedBackend(t, builds.database, pause, currentWriters, dependencyEventInsert, 20*time.Second)

		// Let the publish commit after the first PATCH, but prevent registration from stamping
		// its own mark before the second PATCH tests the dashboard's mark on its own.
		previous := startDependencyArrival(t, builds, builds.build.path("web"))
		awaitDependencyArrival(t, builds, patchPID, "insert into dashboard_builds")
		registry := holdInTransaction(t, builds.database, `lock table server_processes in share mode`)
		release(t, pause)
		requireDependencyOK(t, patched, "this build's PATCH that held the dependency gate")
		ctx := context.Background()
		testwait.Eventually(t, "the previous build's dashboard publish to commit", func() bool {
			var published bool
			if err := builds.database.Pool.QueryRow(ctx, `select exists (
				select 1 from dashboard_builds where commit = $1 and entry <> $2 and dependency_lock_protocol = 0
			)`, builds.build.commit, lanePageEntry).Scan(&published); err != nil {
				t.Fatal(err)
			}
			return published
		})
		var registered, marked bool
		if err := builds.database.Pool.QueryRow(ctx, `select
			exists (select 1 from server_processes where dependency_lock_protocol = 0),
			exists (select 1 from dependency_lock_earlier_mark where seen_at > now() - interval '1 hour')`).Scan(&registered, &marked); err != nil {
			t.Fatal(err)
		}
		if registered || !marked {
			t.Fatalf("after dashboard publish, earlier process registered=%t and arrival marked=%t; want only the mark", registered, marked)
		}
		deployment := holdInTransaction(t, builds.database, `select `+deploymentDependencyLock)
		next := blockedByEdit(b, c).request(current).send()
		pid, _ := queuedBackend(t, builds.database, deployment, currentWriters, regexp.MustCompile(regexp.QuoteMeta(deploymentDependencyLock)), 20*time.Second)
		requireDependencyLockWait(t, builds.database, pid, deployment.Conn().PgConn().PID(), earlierDependencyPairing, dependencyRaceWant{})
		release(t, deployment)
		release(t, registry)
		requireDependencyOK(t, next, "this build's PATCH that read the arrival mark")
		current.WaitForOutput(t, earlierDependencyModeLine)
		previous.waitHealthy(t)
		if protocol := registeredDependencyLockProtocol(t, builds.database, previous, builds.previousName(), builds.build.commit); protocol != 0 {
			t.Errorf("the previous build registered dependency lock protocol %d, want 0", protocol)
		}
	})
}

func TestThePreviousBuildsRegistrationWaitsForTheDependencyGateNoLongerThanItsBound(t *testing.T) {
	forEachDependencyBuild(t, func(t *testing.T, builds *twoBuilds) {
		skipEarlierDependencyRow(t, builds)
		current := builds.startNamed(t, false, currentApplication)
		project := newDependencyProjects(t, current, 1)[0]
		a := newDependencyIssue(t, current, project, "A")
		b := newDependencyIssue(t, current, project, "B")
		ctx := context.Background()
		var instance string
		if err := builds.database.Pool.QueryRow(ctx, `select instance::text from server_processes where dependency_lock_protocol = $1`, store.DependencyLockProtocol).Scan(&instance); err != nil {
			t.Fatalf("read this build's registration: %v", err)
		}

		pause := pauseDependencyCommits(t, builds.database, currentApplication)
		patched := blockedByEdit(a, b).request(current).send()
		patchPID, _ := queuedBackend(t, builds.database, pause, currentWriters, dependencyEventInsert, 20*time.Second)
		stopWatch := watchHeartbeat(t, builds.database, instance)
		noDashboard := t.TempDir()
		previous := startDependencyArrival(t, builds, noDashboard)
		awaitDependencyArrival(t, builds, patchPID, "insert into server_processes")
		waiting := time.Now()
		select {
		case <-previous.Exited:
			t.Logf("the previous build exited %s after its registration was seen waiting", time.Since(waiting).Round(time.Millisecond))
			if output := previous.Output.String(); !strings.Contains(output, `msg="dispatch: register this server process"`) || !strings.Contains(output, "SQLSTATE 55P03") {
				t.Fatalf("the previous build exited without logging its dependency gate lock timeout (55P03):\n%s", output)
			}
		case <-time.After(registrationGateHold):
			t.Fatalf("the previous build did not exit within %s of waiting for the gate; its registration is bounded at %s:\n%s", registrationGateHold, registrationGateBound, previous.Output.String())
		}
		if rest := registrationGateHold - time.Since(waiting); rest > 0 {
			time.Sleep(rest)
		}
		release(t, pause)
		requireDependencyOK(t, patched, "this build's PATCH after the refused registration")
		watch := stopWatch()
		t.Logf("this build's heartbeat gaps: %v; row at its oldest: %s", watch.gaps(), watch.oldest.Round(time.Millisecond))
		if watch.err != nil || watch.gone || len(watch.beats) == 0 || watch.oldest >= processes.LiveWindow {
			t.Errorf("this build's registration did not stay live: error=%v gone=%t beats=%d oldest=%s, want below %s", watch.err, watch.gone, len(watch.beats), watch.oldest, processes.LiveWindow)
		}
		var earlier int
		if err := builds.database.Pool.QueryRow(ctx, `select count(*) from server_processes where dependency_lock_protocol = 0`).Scan(&earlier); err != nil {
			t.Fatal(err)
		}
		if earlier != 0 {
			t.Fatalf("%d earlier processes registered after the refused arrival; want none", earlier)
		}
		previous = startDependencyArrival(t, builds, noDashboard)
		previous.waitHealthy(t)
		if protocol := registeredDependencyLockProtocol(t, builds.database, previous, builds.previousName(), builds.build.commit); protocol != 0 {
			t.Errorf("the restarted build registered dependency lock protocol %d, want 0", protocol)
		}
	})
}

func TestABuildThatSeesNoEarlierProcessClosesTheRing(t *testing.T) {
	forEachDependencyBuild(t, func(t *testing.T, builds *twoBuilds) {
		if pairing := startDependencyRace(t, builds); pairing != earlierDependencyPairing {
			t.Skip("Both builds take tree locks. Hiding the previous process cannot make their locks disjoint.")
		}
		first, second, committed := disjointDependencyRing(t, builds.previous())
		ctx := context.Background()
		updated, err := builds.database.Pool.Exec(ctx, `
			update server_processes set dependency_lock_protocol = $1 where commit = $2 and dependency_lock_protocol = 0`,
			store.DependencyLockProtocol, builds.build.commit)
		if err != nil || updated.RowsAffected() != 1 {
			t.Fatalf("hide the earlier process from the dependency fleet: updated %d rows: %v", updated.RowsAffected(), err)
		}
		if _, err := builds.database.Pool.Exec(ctx, `delete from dependency_lock_earlier_mark`); err != nil {
			t.Fatal(err)
		}
		firstPause := pauseDependencyCommits(t, builds.database, previousApplication)
		secondPause := pauseDependencyCommits(t, builds.database, currentApplication)
		firstAnswer := first.request(builds.previous()).send()
		firstPID, _ := queuedBackend(t, builds.database, firstPause, previousWriters, dependencyEventInsert, 20*time.Second)
		secondAnswer := second.request(builds.current()).send()
		queuedBackend(t, builds.database, secondPause, currentWriters, dependencyEventInsert, 20*time.Second, firstPID)
		// Both walks finished before either write committed. Release the pauses before reading
		// the answers, so neither build's HTTP reply is part of the barrier.
		release(t, firstPause)
		release(t, secondPause)
		requireDependencyOK(t, firstAnswer, "the previous build's PATCH in the negative control")
		requireDependencyOK(t, secondAnswer, "this build's PATCH in the negative control")
		for _, edge := range append(committed, first, second) {
			edge.requireStored(t, builds.database, true)
		}
	})
}
