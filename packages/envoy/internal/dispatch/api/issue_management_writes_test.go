package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type managementProject struct {
	name    string
	serving testServerOptions
}

var (
	listedProject = managementProject{name: "a project the parent-status rule lists, with issue-create enforcement off",
		serving: testServerOptions{parentStatusRuleProjects: []string{brokerTestProject}, issueCreateScope: false}}
	unlistedProject = managementProject{name: "a project the parent-status rule does not list, with issue-create enforcement off",
		serving: testServerOptions{issueCreateScope: false}}
	managementProjects = []managementProject{listedProject, unlistedProject}
)

type managementWriter struct {
	name    string
	as      legionCredential
	allowed bool
}

func unprovenArchitect(rig *legionStatusRig) managementWriter {
	return managementWriter{name: "an unproven session naming the architect on the shared token",
		as: legionCredential{send: rig.bearer("agent-token", map[string]any{"kind": "session", "id": childStatusArchitect})}}
}

const (
	implementerOfTheRoot       = "ses-implementer-of-the-root"
	taskHolderOfTheChild       = "ses-task-holder-of-the-child"
	architectOfAnotherTree     = "ses-architect-of-another-tree"
	controllerOfAnotherProject = "the controller of another project"
)

func managementWriters(t *testing.T, rig *legionStatusRig) []managementWriter {
	t.Helper()
	return baseWriters(t, rig, false)
}

func baseWriters(t *testing.T, rig *legionStatusRig, managingArchitect bool) []managementWriter {
	t.Helper()
	return []managementWriter{
		unprovenArchitect(rig),
		{name: "the proven managing architect", as: rig.provenSession(t, childStatusArchitect), allowed: managingArchitect},
		{name: "a person", as: rig.credential(t, "a personal token holding person"), allowed: true},
		{name: "the project's controller", as: rig.provenSession(t, childStatusController), allowed: true},
	}
}

func treeWriters(t *testing.T, rig *legionStatusRig, managingArchitect bool) []managementWriter {
	t.Helper()
	return append(baseWriters(t, rig, managingArchitect),
		managementWriter{name: "the proven architect of another tree", as: rig.provenSession(t, architectOfAnotherTree)},
		managementWriter{name: "a proven implementer published on the root, no architect", as: rig.provenSession(t, implementerOfTheRoot)},
		managementWriter{name: "the proven holder of the child's task, by claim and works_step alone", as: rig.provenSession(t, taskHolderOfTheChild)},
		managementWriter{name: controllerOfAnotherProject, as: rig.brokerCredential(t, controllerOfAnotherProject, func(answer *ciphertoken.Introspection) {
			answer.Session = childStatusController
			answer.Projects = []string{legionOtherProject}
		})},
	)
}

type managedTree struct {
	root, child, sibling, other string
}

func (tree managedTree) keys() []string {
	return slices.DeleteFunc([]string{tree.root, tree.child, tree.sibling, tree.other}, func(key string) bool { return key == "" })
}

type treeShape struct {
	child           string
	whole           bool
	sharedArchitect bool
}

var (
	rootOnly               = treeShape{}
	workingChild           = treeShape{child: "in_progress"}
	closedChild            = treeShape{child: "done"}
	wholeTree              = treeShape{child: "in_progress", whole: true}
	twoTreesOfOneArchitect = treeShape{child: "in_progress", whole: true, sharedArchitect: true}
)

type loadHold struct {
	holding atomic.Pointer[string]
	reached chan struct{}
	let     func()
}

func holdIssueLoad(t *testing.T, serving *testServerOptions) *loadHold {
	t.Helper()
	release, let := heldUntilReleased(t)
	hold := &loadHold{reached: make(chan struct{}), let: let}
	reach := sync.OnceFunc(func() { close(hold.reached) })
	serving.testHooks = true
	serving.afterIssueLoad = func(ctx context.Context, key string) {
		held := hold.holding.Load()
		if held == nil || *held != key || !hold.holding.CompareAndSwap(held, nil) {
			return
		}
		reach()
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	return hold
}

func (hold *loadHold) on(key string) { hold.holding.Store(&key) }

func awaitAnswerOrQueueBehindIssuePatch(t *testing.T, rig *legionStatusRig, pid uint32, what string, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	return testwait.UntilPolling(t, 5*time.Millisecond, what+" (what was last read)", func() (*httptest.ResponseRecorder, bool) {
		select {
		case answer := <-answered:
			return answer, true
		default:
		}
		var queued bool
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select exists (
				select 1 from pg_stat_activity a
				where a.datname = current_database() and a.application_name = $2 and a.pid = any(pg_blocking_pids($1::int))
			)`, int64(pid), IssuePatchApplicationName).Scan(&queued); err != nil {
			t.Fatalf("read what blocks backend %d: %v", pid, err)
		}
		return nil, queued
	})
}

type managementSend func(t *testing.T, rig *legionStatusRig, as legionCredential, tree managedTree) *httptest.ResponseRecorder

type managementWrite struct {
	name  string
	shape treeShape
	send  managementSend
	after func(t *testing.T, read ruleRig, tree managedTree)
}

type rigCase struct {
	name string
	run  func(t *testing.T, rig *legionStatusRig)
}

func requireManagementWrites(t *testing.T, project managementProject, writers func(*testing.T, *legionStatusRig) []managementWriter, writes []managementWrite, also ...rigCase) {
	t.Helper()
	t.Run(project.name, func(t *testing.T) {
		t.Parallel()
		rig := provenSessionsRigOn(t, project.serving)
		for _, extra := range also {
			t.Run(extra.name, func(t *testing.T) { extra.run(t, rig) })
		}
		each := writers(t, rig)
		for _, write := range writes {
			for _, writer := range each {
				t.Run(write.name+"/"+writer.name, func(t *testing.T) {
					tree := rig.managedTree(t, write.shape)
					before := childStatusSnapshotOf(t, rig, tree.keys()...)
					response := write.send(t, rig, writer.as, tree)
					if !writer.allowed {
						requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
						requireChildStatusUnchanged(t, rig, before, tree.keys()...)
						return
					}
					requireTaken(t, write.name+" by "+writer.name, response, http.StatusOK)
					write.after(t, ruleRig{database: rig.database}, tree)
				})
			}
		}
	})
}

// TestWithProvenSessionsOnlyAPersonOrTheControllerTakesWorkOutOfALegionTree (R38, v-boundaries): in
// a project whose proven sessions are on, listed under the parent-status rule or not, and whatever
// the issue-create setting, an unproven session naming the managing architect on the shared token,
// the proven managing architect, the proven architect of another tree, a proven implementer
// published on the root (no architect role), the proven holder of the child's task (claim and
// works_step alone) and the controller of another project are each refused 403
// STATUS_WRITE_NOT_PERMITTED, changing no issue or event, when they clear a Legion child's parent
// on either PATCH route, unlink the open children of a Legion root through either status-change
// route, move the child under the root of another Legion tree, or move it under the root of
// another tree the same architect manages; a person and the project's proven controller make each
// write.
func TestWithProvenSessionsOnlyAPersonOrTheControllerTakesWorkOutOfALegionTree(t *testing.T) {
	t.Parallel()
	clearParent := func(version string) managementSend {
		return func(t *testing.T, _ *legionStatusRig, as legionCredential, tree managedTree) *httptest.ResponseRecorder {
			return as.send(t, http.MethodPatch, "/api/"+version+"/issues/"+tree.child, map[string]any{"parent": nil})
		}
	}
	away := func(version string) managementSend {
		return func(t *testing.T, _ *legionStatusRig, as legionCredential, tree managedTree) *httptest.ResponseRecorder {
			return as.send(t, http.MethodPatch, "/api/"+version+"/issues/"+tree.child, map[string]any{"parent": tree.other})
		}
	}
	cleared := func(t *testing.T, read ruleRig, tree managedTree) {
		t.Helper()
		read.requireIssue(t, tree.child, "in_progress", "")
		read.requireIssue(t, tree.sibling, "todo", tree.root)
	}
	unlinked := func(t *testing.T, read ruleRig, tree managedTree) {
		t.Helper()
		read.requireIssue(t, tree.child, "in_progress", "")
		read.requireIssue(t, tree.sibling, "todo", "")
		read.requireIssue(t, tree.root, "in_progress", "")
	}
	movedAway := func(t *testing.T, read ruleRig, tree managedTree) {
		t.Helper()
		read.requireIssue(t, tree.child, "in_progress", tree.other)
	}
	writes := []managementWrite{
		{name: "clear on PATCH /api/v1", shape: wholeTree, send: clearParent("v1"), after: cleared},
		{name: "clear on PATCH /api/v2", shape: wholeTree, send: clearParent("v2"), after: cleared},
		{name: "unlink_children on POST /api/v1 status-change", shape: wholeTree, after: unlinked,
			send: func(t *testing.T, _ *legionStatusRig, as legionCredential, tree managedTree) *httptest.ResponseRecorder {
				return as.send(t, http.MethodPost, legionStatusChangePath(tree.root), map[string]any{"status": "in_progress", "unlink_children": true})
			}},
		{name: "unlink_children on PATCH /api/v2", shape: wholeTree, after: unlinked,
			send: func(t *testing.T, _ *legionStatusRig, as legionCredential, tree managedTree) *httptest.ResponseRecorder {
				return as.send(t, http.MethodPatch, "/api/v2/issues/"+tree.root, map[string]any{"status": "in_progress", "unlink_children": true})
			}},
		{name: "transfer away on PATCH /api/v1", shape: wholeTree, send: away("v1"), after: movedAway},
		{name: "transfer away on PATCH /api/v2", shape: wholeTree, send: away("v2"), after: movedAway},
		{name: "transfer to another tree of the same architect on PATCH /api/v2", shape: twoTreesOfOneArchitect, send: away("v2"), after: movedAway},
	}
	projects := append(slices.Clone(managementProjects), managementProject{
		name: "a project the parent-status rule does not list, with issue-create enforcement on", serving: testServerOptions{issueCreateScope: true},
	})
	for _, project := range projects {
		requireManagementWrites(t, project, func(t *testing.T, rig *legionStatusRig) []managementWriter {
			return treeWriters(t, rig, false)
		}, writes)
	}
}

func statusManagementWrites(shape treeShape, what string, target func(managedTree) string, status string, after func(t *testing.T, read ruleRig, tree managedTree, route childStatusRoute)) []managementWrite {
	writes := make([]managementWrite, 0, len(childStatusRoutes))
	for _, route := range childStatusRoutes {
		writes = append(writes, managementWrite{
			name:  status + " of " + what + " on the " + route.name,
			shape: shape,
			send: func(t *testing.T, rig *legionStatusRig, as legionCredential, tree managedTree) *httptest.ResponseRecorder {
				return route.write(t, rig, as, target(tree), status, false)
			},
			after: func(t *testing.T, read ruleRig, tree managedTree) { after(t, read, tree, route) },
		})
	}
	return writes
}

func managedChild(tree managedTree) string { return tree.child }

func managedRoot(tree managedTree) string { return tree.root }

func childStatusRouteNamed(t *testing.T, name string) childStatusRoute {
	t.Helper()
	for _, route := range childStatusRoutes {
		if route.name == name {
			return route
		}
	}
	t.Fatalf("no status route is named %q", name)
	return childStatusRoute{}
}

// TestWithProvenSessionsOnlyAPersonOrTheControllerDefersLegionWork (R38, v-boundaries): in a project
// whose proven sessions are on, listed under the parent-status rule or not, an unproven session
// naming the managing architect on the shared token and the proven architect of the Legion root are
// each refused 403 STATUS_WRITE_NOT_PERMITTED, changing no issue or event, on every status route
// (both PATCH routes, both cascades and both marked writes) when they move a working Legion child to
// icebox or triage, or the architect's own Legion root to triage or backlog; a person and the
// project's proven controller make each move.
func TestWithProvenSessionsOnlyAPersonOrTheControllerDefersLegionWork(t *testing.T) {
	t.Parallel()
	moved := func(status string) func(*testing.T, ruleRig, managedTree, childStatusRoute) {
		return func(t *testing.T, read ruleRig, tree managedTree, _ childStatusRoute) {
			t.Helper()
			read.requireIssue(t, tree.child, status, tree.root)
			read.requireIssue(t, tree.root, "in_progress", "")
		}
	}
	rootMoved := func(status string) func(*testing.T, ruleRig, managedTree, childStatusRoute) {
		return func(t *testing.T, read ruleRig, tree managedTree, _ childStatusRoute) {
			t.Helper()
			read.requireIssue(t, tree.root, status, "")
		}
	}
	parked := func(t *testing.T, read ruleRig, tree managedTree, route childStatusRoute) {
		t.Helper()
		read.requireIssue(t, tree.root, "backlog", "")
		child := "in_progress"
		if route.cascade {
			child = "backlog"
		}
		read.requireIssue(t, tree.child, child, tree.root)
	}
	for _, project := range managementProjects {
		var writes []managementWrite
		writes = append(writes, statusManagementWrites(workingChild, "the working child", managedChild, "icebox", moved("icebox"))...)
		writes = append(writes, statusManagementWrites(workingChild, "the working child", managedChild, model.IssueStatusTriage, moved(model.IssueStatusTriage))...)
		writes = append(writes, statusManagementWrites(rootOnly, "the root", managedRoot, model.IssueStatusTriage, rootMoved(model.IssueStatusTriage))...)
		writes = append(writes, statusManagementWrites(workingChild, "the root", managedRoot, "backlog", parked)...)
		requireManagementWrites(t, project, managementWriters, writes)
	}
}

// TestWithProvenSessionsOnlyAPersonOrTheControllerMarksUnfinishedLegionWorkDone (R38, v-boundaries):
// in a project whose proven sessions are on, listed under the parent-status rule or not, an unproven
// session naming the managing architect on the shared token and the proven architect of the Legion
// root are each refused 403 STATUS_WRITE_NOT_PERMITTED, changing no issue or event, on every status
// route when they close a working Legion child or the architect's own working Legion root; a person
// and the project's proven controller close each. The daemon's own close of the working child on its
// marked write still writes.
func TestWithProvenSessionsOnlyAPersonOrTheControllerMarksUnfinishedLegionWorkDone(t *testing.T) {
	t.Parallel()
	closed := func(t *testing.T, read ruleRig, tree managedTree, _ childStatusRoute) {
		t.Helper()
		read.requireIssue(t, tree.child, "done", tree.root)
	}
	rootClosed := func(t *testing.T, read ruleRig, tree managedTree, _ childStatusRoute) {
		t.Helper()
		read.requireIssue(t, tree.root, "done", "")
	}
	for _, project := range managementProjects {
		writes := statusManagementWrites(workingChild, "the working child", managedChild, "done", closed)
		writes = append(writes, statusManagementWrites(rootOnly, "the root", managedRoot, "done", rootClosed)...)
		requireManagementWrites(t, project, managementWriters, writes, rigCase{name: "the daemon's completion", run: func(t *testing.T, rig *legionStatusRig) {
			tree := rig.managedTree(t, workingChild)
			marked := childStatusRouteNamed(t, "v2 marked write")
			requireTaken(t, "the daemon closes the working child", marked.write(t, rig, rig.credential(t, legionDaemonToken), tree.child, "done", false), http.StatusOK)
			(ruleRig{database: rig.database}).requireIssue(t, tree.child, "done", tree.root)
		}})
	}
}

// TestWithProvenSessionsOnlyAPersonOrTheControllerReopensAClosedLegionChildIntoAPark (R38): in a
// project whose proven sessions are on, listed under the parent-status rule or not, an unproven
// session naming the managing architect on the shared token and the proven managing architect are
// each refused 403 STATUS_WRITE_NOT_PERMITTED, changing no issue or event, when they move a closed
// Legion child to icebox or backlog; a person and the project's proven controller move it.
func TestWithProvenSessionsOnlyAPersonOrTheControllerReopensAClosedLegionChildIntoAPark(t *testing.T) {
	t.Parallel()
	reopened := func(status string) func(*testing.T, ruleRig, managedTree) {
		return func(t *testing.T, read ruleRig, tree managedTree) {
			t.Helper()
			read.requireIssue(t, tree.child, status, tree.root)
		}
	}
	reopen := func(version, status string) managementWrite {
		return managementWrite{name: status + " of a closed child on PATCH /api/" + version, shape: closedChild, after: reopened(status),
			send: func(t *testing.T, _ *legionStatusRig, as legionCredential, tree managedTree) *httptest.ResponseRecorder {
				return as.send(t, http.MethodPatch, "/api/"+version+"/issues/"+tree.child, map[string]any{"status": status})
			}}
	}
	for _, project := range managementProjects {
		requireManagementWrites(t, project, managementWriters, []managementWrite{reopen("v1", "backlog"), reopen("v2", "icebox")})
	}
}

// TestWithProvenSessionsTheManagingArchitectParksItsWorkingChild (R35, and R38 names no backlog): in
// a project whose proven sessions are on and that the parent-status rule does not list, the proven
// managing architect moves its working child to backlog; the same move is refused 403
// STATUS_WRITE_NOT_PERMITTED, changing no issue or event, to an unproven session naming that
// architect on the shared token, to the proven architect of another Legion tree, to a proven
// implementer published on the root (no architect role), to the proven holder of the child's task
// (task custody alone) and to the controller of another project; a person and the project's proven
// controller make it.
func TestWithProvenSessionsTheManagingArchitectParksItsWorkingChild(t *testing.T) {
	t.Parallel()
	park := managementWrite{name: "backlog of the working child on PATCH /api/v2", shape: wholeTree,
		send: func(t *testing.T, _ *legionStatusRig, as legionCredential, tree managedTree) *httptest.ResponseRecorder {
			return as.send(t, http.MethodPatch, "/api/v2/issues/"+tree.child, map[string]any{"status": "backlog"})
		},
		after: func(t *testing.T, read ruleRig, tree managedTree) {
			t.Helper()
			read.requireIssue(t, tree.child, "backlog", tree.root)
		}}
	requireManagementWrites(t, unlistedProject, func(t *testing.T, rig *legionStatusRig) []managementWriter {
		return treeWriters(t, rig, true)
	}, []managementWrite{park})
}

// TestWithProvenSessionsTheDaemonStillMakesTheControllersPark (R38: controllers keep their rights):
// the controller's and the operator's set_status reaches Dispatch as the project's daemon on PATCH
// /api/v1/issues/{key}. In a project whose proven sessions are on, the daemon's move of a working
// Legion root to icebox writes, listed under the parent-status rule or not, and so does its move to
// backlog in a project the rule does not list.
func TestWithProvenSessionsTheDaemonStillMakesTheControllersPark(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		project  managementProject
		statuses []string
	}{{listedProject, []string{"icebox"}}, {unlistedProject, []string{"icebox", "backlog"}}} {
		t.Run(row.project.name, func(t *testing.T) {
			t.Parallel()
			rig := provenSessionsRigOn(t, row.project.serving)
			for _, status := range row.statuses {
				t.Run(status, func(t *testing.T) {
					tree := rig.managedTree(t, rootOnly)
					requireTaken(t, "the daemon's "+status+" of the root", rig.credential(t, legionDaemonToken).send(t, http.MethodPatch,
						"/api/v1/issues/"+tree.root, map[string]any{"status": status}), http.StatusOK)
					(ruleRig{database: rig.database}).requireIssue(t, tree.root, status, "")
				})
			}
		})
	}
}

// TestWithProvenSessionsAManagingArchitectMovesWorkOnlyInsideItsOwnTree (R38, v-boundaries, the
// architect's exception granted only on proof): in a project whose proven sessions are on, listed
// under the parent-status rule or not, the proven managing architect moves its working child under
// another child of its own Legion root; the same move is refused 403 STATUS_WRITE_NOT_PERMITTED,
// changing no issue or event, to an unproven session naming that architect on the shared token, to
// the proven architect of another Legion tree, to a proven implementer published on the root, to the
// proven holder of the child's task and to the controller of another project; a person and the
// project's proven controller make it. The managing architect also takes an issue that is no Legion
// work under its tree.
func TestWithProvenSessionsAManagingArchitectMovesWorkOnlyInsideItsOwnTree(t *testing.T) {
	t.Parallel()
	inside := managementWrite{name: "a move under another child of the root on PATCH /api/v2", shape: wholeTree,
		send: func(t *testing.T, _ *legionStatusRig, as legionCredential, tree managedTree) *httptest.ResponseRecorder {
			return as.send(t, http.MethodPatch, "/api/v2/issues/"+tree.child, map[string]any{"parent": tree.sibling})
		},
		after: func(t *testing.T, read ruleRig, tree managedTree) {
			t.Helper()
			read.requireIssue(t, tree.child, "in_progress", tree.sibling)
		}}
	for _, project := range managementProjects {
		requireManagementWrites(t, project, func(t *testing.T, rig *legionStatusRig) []managementWriter {
			return treeWriters(t, rig, true)
		}, []managementWrite{inside}, rigCase{name: "the managing architect takes work that is no Legion work", run: func(t *testing.T, rig *legionStatusRig) {
			tree := rig.managedTree(t, wholeTree)
			outside := rig.issue(t, nil, "", "todo")
			requireTaken(t, "the architect's take of an issue that is no Legion work", rig.provenSession(t, childStatusArchitect).send(t, http.MethodPatch,
				"/api/v2/issues/"+outside, map[string]any{"parent": tree.sibling}), http.StatusOK)
			(ruleRig{database: rig.database}).requireIssue(t, outside, "todo", tree.sibling)
		}})
	}
}

// TestWithProvenSessionsAnArchitectsMoveHoldsItsTreeUntilItCommits (R38: custody at commit): in a
// project whose proven sessions are on and that the parent-status rule does not list, the managing
// architect's move of a grandchild under another child of its root is held once it has read the
// grandchild under its locks, and the daemon's publication of a new architect for the root is sent
// beside it on a backend of its own (oneConnectionHandler): that backend must queue behind the
// move's own transaction, and the publication must not answer, until the move is released. The
// move then commits on the architect's custody and the publication follows. The wait ends on the
// publication's answer, which fails the row, or on its backend queueing behind the move; no clock
// bounds it.
func TestWithProvenSessionsAnArchitectsMoveHoldsItsTreeUntilItCommits(t *testing.T) {
	t.Parallel()
	serving := unlistedProject.serving
	hold := holdIssueLoad(t, &serving)
	rig := provenSessionsRigOn(t, serving)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	middle := rig.issue(t, nil, root, "todo")
	grandchild := rig.issue(t, nil, middle, "in_progress")
	sibling := rig.issue(t, nil, root, "todo")
	architect := rig.provenSession(t, childStatusArchitect)
	publisher, pid := oneConnectionHandler(t, rig.deps)
	caller := newBrokerCaller(t)
	const daemonToken = "the-daemon-token-on-its-own-backend"
	rig.broker.Says(daemonToken, liveDaemonToken(caller.jkt))
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	hold.on(grandchild)
	moved := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		moved <- architect.send(t, http.MethodPatch, "/api/v2/issues/"+grandchild, map[string]any{"parent": sibling})
	})
	testwait.Receive(t, "the architect's move to reach its hold, once it has read the grandchild under its locks", hold.reached)
	published := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		response := httptest.NewRecorder()
		publisher.ServeHTTP(response, caller.presenting(t, http.MethodPut, "/api/v1/issues/"+root+"/role-holders",
			daemonToken, map[string]any{"holders": []issueRoleHolder{architectOf("ses-new-managing-architect")}}))
		published <- response
	})
	early := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the publication's backend to queue behind the architect's move, or the publication to answer", published)
	if early != nil {
		t.Errorf("the publication of a new architect for %s answered %d before its backend queued behind the move, while the architect's move of %s was held after its locks: the move does not hold the root it takes its authority from",
			root, early.Code, grandchild)
	}
	hold.let()
	requireTaken(t, "the architect's move inside its tree", testwait.Receive(t, "the architect's move to answer once released", moved), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, grandchild, "in_progress", sibling)
	second := early
	if second == nil {
		second = testwait.Receive(t, "the publication to answer once the move committed", published)
	}
	requireTaken(t, "the publication of the new architect", second, http.StatusOK)
}

// TestWithProvenSessionsARefusedParentChangeNamesNoParentTheCallerCannotSee (R38): a Legion child
// in a project whose proven sessions are on has its parent in a private project. A broker token
// naming only the child's project reads the child without its parent and cannot read the parent;
// its parent clear on either PATCH route is refused 403 STATUS_WRITE_NOT_PERMITTED with an answer
// that does not hold the parent's key, and the child keeps its parent.
func TestWithProvenSessionsARefusedParentChangeNamesNoParentTheCallerCannotSee(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "Private parent", nil)
	rig.makePrivate(t)
	requireTaken(t, "require proven sessions", rig.asPerson(t, http.MethodPut,
		"/api/v1/projects/"+brokerTestProject+"/proven-sessions", map[string]any{}), http.StatusOK)
	if hidden := rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil); hidden.Code == http.StatusOK {
		t.Fatalf("the scoped caller reads the private parent %s: %s", parent, hidden.Body)
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			child := rig.issue(t, brokerTestProject, "Legion child "+version, map[string]any{"parent": parent, "labels": []string{"legion"}})
			read := rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+child, nil)
			requireTaken(t, "the scoped caller reads the child", read, http.StatusOK)
			if got := decodeBody[model.Issue](t, read); got.Parent != nil {
				t.Fatalf("the scoped caller reads %s's parent %s", child, *got.Parent)
			}
			response := rig.send(t, scopedToken, http.MethodPatch, "/api/"+version+"/issues/"+child, map[string]any{"parent": nil})
			requireRefused(t, response, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
			if strings.Contains(response.Body.String(), parent) {
				t.Errorf("the refusal names the private parent %s: %s", parent, response.Body)
			}
			(ruleRig{database: rig.database}).requireIssue(t, child, model.IssueStatusTriage, parent)
		})
	}
}

// TestTurningOnProvenSessionsWaitsForAWriteJudgedWithProofOff (R38: the caller is judged at
// commit): in a project that the parent-status rule does not list and whose proven sessions are
// off, an unproven session naming the managing architect on the shared token clears a Legion
// child's parent and is held once it has read the child under its locks. A person's turn-on of
// proven sessions through the v2 project PATCH, sent on a backend of its own, must queue behind
// that transaction and not answer until the clear is released. (The turn-off test drives the v1
// route.) The clear then commits, the turn-on follows, and the same clear of
// a second child is refused 403 STATUS_WRITE_NOT_PERMITTED. The wait ends on the turn-on's answer,
// which fails the row, or on its backend queueing behind the clear; no clock bounds it.
func TestTurningOnProvenSessionsWaitsForAWriteJudgedWithProofOff(t *testing.T) {
	t.Parallel()
	serving := unlistedProject.serving
	serving.settle = time.Hour
	hold := holdIssueLoad(t, &serving)
	rig := newLegionStatusRigOn(t, serving)
	tree := rig.managedTree(t, workingChild)
	second := rig.managedTree(t, workingChild)
	shared := unprovenArchitect(rig).as
	enabler, pid := oneConnectionHandler(t, rig.deps)
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	hold.on(tree.child)
	cleared := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		cleared <- shared.send(t, http.MethodPatch, "/api/v2/issues/"+tree.child, map[string]any{"parent": nil})
	})
	testwait.Receive(t, "the clear to reach its hold, once it has read the child under its locks", hold.reached)
	enabled := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		enabled <- dispatchRequest(t, enabler, http.MethodPatch, "/api/v2/projects/"+brokerTestProject, map[string]any{"proven_sessions": true}, brokerTestPerson)
	})
	early := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the turn-on's backend to queue behind the clear, or the turn-on to answer", enabled)
	if early != nil {
		t.Errorf("the turn-on of proven sessions answered %d before its backend queued behind the held clear of %s: a write judged with proof off can commit after proof is on",
			early.Code, tree.child)
	}
	hold.let()
	requireTaken(t, "the clear judged with proof off", testwait.Receive(t, "the clear to answer once released", cleared), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, tree.child, "in_progress", "")
	turnedOn := early
	if turnedOn == nil {
		turnedOn = testwait.Receive(t, "the turn-on to answer once the clear committed", enabled)
	}
	requireTaken(t, "the turn-on of proven sessions", turnedOn, http.StatusOK)
	before := childStatusSnapshotOf(t, rig, second.keys()...)
	requireChildStatusRefusal(t, shared.send(t, http.MethodPatch, "/api/v2/issues/"+second.child, map[string]any{"parent": nil}),
		"STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
	requireChildStatusUnchanged(t, rig, before, second.keys()...)
}

// TestTurningOffProvenSessionsWaitsForAWriteJudgedWithProofOn (R38: one setting for the whole
// judgement): in a project that the parent-status rule does not list, the shared token publishes
// the managing architect on a Legion root while proven sessions are off, and a person then turns
// them on, so that holder is no longer eligible. The architect's park of its working child is held
// once it has read the child under its locks. A person's turn-off, sent on a backend of its own,
// must queue behind the park and not answer until it is released; the released park is judged with
// proof on, by the guard and by both role reads, and is refused 403 STATUS_WRITE_NOT_PERMITTED,
// changing nothing; then the turn-off answers. The wait ends on the turn-off's answer, which fails
// the row, or on its backend queueing behind the park; no clock bounds it.
func TestTurningOffProvenSessionsWaitsForAWriteJudgedWithProofOn(t *testing.T) {
	t.Parallel()
	serving := unlistedProject.serving
	serving.settle = time.Hour
	hold := holdIssueLoad(t, &serving)
	rig := newLegionStatusRigOn(t, serving)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	child := rig.issue(t, nil, root, "in_progress")
	requireTaken(t, "the shared token publishes the architect while proven sessions are off", rig.credential(t, legionSharedToken).send(t, http.MethodPut,
		"/api/v2/issues/"+root+"/role-holder-session-set", map[string]any{
			"actor": daemonSessionOf(brokerTestProject), "holders": []issueRoleHolderSetEntry{{Role: "architect", Session: childStatusArchitect}},
		}), http.StatusOK)
	provenSessions := "/api/v1/projects/" + brokerTestProject + "/proven-sessions"
	requireTaken(t, "turn proven sessions on", rig.asPerson(t, http.MethodPut, provenSessions, map[string]any{}), http.StatusOK)
	architect := rig.provenSession(t, childStatusArchitect)
	disabler, pid := oneConnectionHandler(t, rig.deps)
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	before := childStatusSnapshotOf(t, rig, root, child)
	hold.on(child)
	parked := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		parked <- architect.send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "backlog"})
	})
	testwait.Receive(t, "the park to reach its hold, once it has read the child under its locks", hold.reached)
	disabled := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		disabled <- dispatchRequest(t, disabler, http.MethodDelete, provenSessions, nil, brokerTestPerson)
	})
	early := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the turn-off's backend to queue behind the park, or the turn-off to answer", disabled)
	if early != nil {
		t.Errorf("the turn-off of proven sessions answered %d before its backend queued behind the held park of %s", early.Code, child)
	}
	hold.let()
	requireChildStatusRefusal(t, testwait.Receive(t, "the park to answer once released", parked), "STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
	requireChildStatusUnchanged(t, rig, before, root, child)
	turnedOff := early
	if turnedOff == nil {
		turnedOff = testwait.Receive(t, "the turn-off to answer once the park was refused", disabled)
	}
	requireTaken(t, "the turn-off of proven sessions", turnedOff, http.StatusOK)
}

// TestAHeldStatusWriteLeavesIssueCreatesInItsProjectFree (R38's setting lock is its own key): in a
// project that the parent-status rule does not list and whose proven sessions are off, a person's
// status write of a Legion child is held once it has read the child under its locks. A person's
// issue create in the same project, sent on a backend of its own, must answer while the write is
// held: the write's lock on the proven-sessions setting is not the project's owner lock, which the
// create takes for its number. The wait ends on the create's answer or on its backend queueing
// behind the write, which fails the row; no clock bounds it.
func TestAHeldStatusWriteLeavesIssueCreatesInItsProjectFree(t *testing.T) {
	t.Parallel()
	serving := unlistedProject.serving
	serving.settle = time.Hour
	hold := holdIssueLoad(t, &serving)
	rig := newLegionStatusRigOn(t, serving)
	tree := rig.managedTree(t, workingChild)
	creator, pid := oneConnectionHandler(t, rig.deps)
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	hold.on(tree.child)
	written := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		written <- rig.credential(t, "a personal token holding person").send(t, http.MethodPatch, "/api/v2/issues/"+tree.child, map[string]any{"status": "testing"})
	})
	testwait.Receive(t, "the status write to reach its hold, once it has read the child under its locks", hold.reached)
	created := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		created <- dispatchRequest(t, creator, http.MethodPost, "/api/v1/issues", map[string]any{"project": brokerTestProject, "title": "Created beside a held status write", "force": true}, brokerTestPerson)
	})
	answer := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the create to answer, or its backend to queue behind the held status write", created)
	if answer == nil {
		t.Errorf("the issue create queued behind the held status write of %s: a status write holds the project's owner lock", tree.child)
	} else {
		requireTaken(t, "the create beside a held status write", answer, http.StatusCreated)
	}
	hold.let()
	requireTaken(t, "the held status write", testwait.Receive(t, "the status write to answer once released", written), http.StatusOK)
	if answer == nil {
		requireTaken(t, "the create once the status write committed", testwait.Receive(t, "the create to answer", created), http.StatusCreated)
	}
}

// TestAWriteReadsTheProvenSessionsSettingBeforeItReservesAGitHubLink (R38: no write takes the
// proven-sessions setting after another lock): while a turn-on or turn-off of a project's proven
// sessions holds the setting, a PATCH that changes an issue's status and links a GitHub issue waits
// on the setting before it takes that link's reservation, so an import or a link write of the same
// GitHub number does not queue behind the setting's writer. The test holds the setting as a turn-on
// does (lockProvenSessions), sends the PATCH, and once the PATCH waits on the setting asks a third
// transaction to take the link's reservation without waiting. It first shows that the reservation
// it asks for is the one lockGitHubIssueLinks takes, so a changed reservation key cannot pass it.
// The wait ends on the PATCH waiting on the setting, or on its answer, which fails the test; no
// clock bounds it.
func TestAWriteReadsTheProvenSessionsSettingBeforeItReservesAGitHubLink(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	const project, link = "FIRST", "https://github.com/acme/widgets/issues/700"
	issue := createListedIssues(t, handler, project, 1)[0]
	github, ok := githubLinkForms(link)
	if !ok {
		t.Fatalf("githubLinkForms(%q) names no GitHub issue", link)
	}
	reservable := func() bool {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		var reserved bool
		if err := tx.QueryRow(t.Context(), `select pg_try_advisory_xact_lock(hashtextextended('external-link:' || $1, 0))`, github.lockKey).Scan(&reserved); err != nil {
			t.Fatal(err)
		}
		return reserved
	}
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := lockGitHubIssueLinks(t.Context(), holder, []string{github.lockKey}); err != nil {
		t.Fatal(err)
	}
	if reservable() {
		t.Fatalf("a transaction reserved %s while lockGitHubIssueLinks held it: the reservation this test asks for is not the server's", github.lockKey)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reservable() {
		t.Fatalf("no transaction could reserve %s while nothing held it", github.lockKey)
	}

	setting, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = setting.Rollback(context.Background()) })
	if err := lockProvenSessions(t.Context(), setting, project); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
			"status": "in_progress", "external_links": []map[string]string{{"url": link}},
		}, "alice")
	}()
	waitForLockWait(t, database, "%dispatch-proven-sessions%", answered)
	if !reservable() {
		t.Errorf("the PATCH of %s held the reservation of %s while it waited on the proven-sessions setting of %s: it reserved the GitHub link before it read the setting",
			issue, github.lockKey, project)
	}
	if err := setting.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer := awaitResponse(t, answered)
	if answer.Code != http.StatusOK {
		t.Fatalf("the PATCH of %s once the setting was released: %d %s, want 200", issue, answer.Code, answer.Body.String())
	}
	written := decodeBody[model.Issue](t, answer)
	if written.Status != "in_progress" || !slices.ContainsFunc(written.ExternalLinks, func(held model.ExternalLink) bool { return held.URL == link }) {
		t.Errorf("the PATCH of %s wrote status %q and links %v, want in_progress and %s", issue, written.Status, written.ExternalLinks, link)
	}
}

func TestParentlessRootDisplayStagesOnOrdinaryPatch(t *testing.T) {
	t.Parallel()
	const (
		rootArchitect = "ses-display-root-architect"
		rootWorker    = "ses-display-root-worker"
		manager       = "ses-display-other-tree-manager"
		unrelated     = "ses-display-unrelated-architect"
	)
	for _, project := range []struct {
		name    string
		project managementProject
	}{{"listed", listedProject}, {"unlisted", unlistedProject}} {
		t.Run(project.name, func(t *testing.T) {
			t.Parallel()
			serving := project.project.serving
			serving.settle = time.Hour
			rig := newLegionStatusRigOn(t, serving)
			architect := rig.provenSession(t, rootArchitect)
			worker := rig.provenSession(t, rootWorker)
			managerActor := rig.provenSession(t, manager)
			unrelatedActor := rig.provenSession(t, unrelated)
			daemon := rig.credential(t, legionDaemonToken)
			person := rig.credential(t, legionBrowserSignIn)
			spoof := legionCredential{send: rig.bearer("agent-token",
				map[string]any{"kind": "session", "id": rootArchitect, "proven": true})}
			architectEvent := model.Actor{Kind: "session", ID: rootArchitect, Proven: true}
			workerEvent := model.Actor{Kind: "session", ID: rootWorker, Proven: true}
			daemonEvent := model.Actor{Kind: "session", ID: "legion-daemon:" + brokerTestProject, Proven: true}

			t.Run("legacy-publication", func(t *testing.T) {
				legacyDaemon := rig.credential(t, "the shared token naming the daemon's session")
				for _, route := range childStatusRoutes[:2] {
					for _, stage := range []string{"testing", "needs_review"} {
						t.Run(route.version+"/"+stage, func(t *testing.T) {
							root := rig.issue(t, []string{"legion"}, "", "in_progress")
							holders := []issueRoleHolder{architectOf(rootArchitect)}
							// A publication that proves no daemon session is refused now (ROLE_HOLDER_NOT_PROVEN), so
							// the legacy holder is published by the daemon and then stored as such a publication left it.
							requireRefused(t, legacyDaemon.send(t, http.MethodPut, "/api/v1/issues/"+root+"/role-holders",
								map[string]any{"holders": holders}), http.StatusForbidden, "ROLE_HOLDER_NOT_PROVEN")
							rig.publishRoles(t, root, holders...)
							if tag, err := rig.database.Pool.Exec(t.Context(), `update issue_role_session_holders set daemon_proven = false
								where issue_key = $1 and session = $2`, root, rootArchitect); err != nil || tag.RowsAffected() != 1 {
								t.Fatalf("seed the legacy holder: rows=%d, err=%v", tag.RowsAffected(), err)
							}
							requireDisplayHolder(t, rig, root, rootArchitect, "architect", false)
							requireRootDisplayRefused(t, rig, root, route, architect, stage)

							rig.publishRoles(t, root, holders...)
							requireDisplayHolder(t, rig, root, rootArchitect, "architect", true)
							seq := issueLastSeq(t, rig.database, root)
							requireTaken(t, "the daemon republishes the architect's authority", route.write(t, rig, architect, root, stage, false), http.StatusOK)
							requireRootDisplayPatchRecord(t, rig, root, seq, stage, "status", stage, architectEvent)
						})
					}
				}
			})

			requireTaken(t, "require proven sessions", person.send(t, http.MethodPut,
				"/api/v1/projects/"+brokerTestProject+"/proven-sessions", map[string]any{}), http.StatusOK)
			otherTree := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, otherTree, architectOf(manager))
			requireDisplayHolder(t, rig, otherTree, manager, "architect", true)
			rig.issue(t, nil, otherTree, "triage")
			unrelatedTree := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, unrelatedTree, architectOf(unrelated))
			requireDisplayHolder(t, rig, unrelatedTree, unrelated, "architect", true)

			for _, route := range childStatusRoutes[:2] {
				t.Run(route.version, func(t *testing.T) {
					for _, stage := range []string{"testing", "needs_review"} {
						t.Run(stage, func(t *testing.T) {
							newRoot := func(t *testing.T) string {
								t.Helper()
								root := rig.issue(t, []string{"Legion"}, "", "in_progress")
								rig.publishRoles(t, root, architectOf(rootArchitect), issueRoleHolder{Role: "implementer", Session: rootWorker})
								requireDisplayHolder(t, rig, root, rootArchitect, "architect", true)
								requireDisplayHolder(t, rig, root, rootWorker, "implementer", true)
								return root
							}
							for _, caller := range []struct {
								name string
								as   legionCredential
							}{
								{"worker-on-root", worker},
								{"manager-of-another-tree", managerActor},
								{"unrelated-architect", unrelatedActor},
								{"project-daemon", daemon},
								{"person", person},
								{"shared-token-spoof", spoof},
							} {
								t.Run(caller.name, func(t *testing.T) {
									requireRootDisplayRefused(t, rig, newRoot(t), route, caller.as, stage)
								})
							}
							t.Run("root-architect", func(t *testing.T) {
								root := newRoot(t)
								seq := issueLastSeq(t, rig.database, root)
								requireTaken(t, "the root architect sets "+stage, route.write(t, rig, architect, root, stage, false), http.StatusOK)
								requireRootDisplayPatchRecord(t, rig, root, seq, stage, "status", stage, architectEvent)

								const title = "A worker edits a displayed root"
								seq = issueLastSeq(t, rig.database, root)
								requireTaken(t, "a worker can edit the title during "+stage, worker.send(t, http.MethodPatch,
									"/api/"+route.version+"/issues/"+root, map[string]any{"title": title}), http.StatusOK)
								requireRootDisplayPatchRecord(t, rig, root, seq, stage, "title", title, workerEvent)
							})
							t.Run("non-legion", func(t *testing.T) {
								issue := rig.issue(t, nil, "", "in_progress")
								seq := issueLastSeq(t, rig.database, issue)
								requireTaken(t, "a worker sets "+stage+" on a non-Legion issue", route.write(t, rig, worker, issue, stage, false), http.StatusOK)
								requireRootDisplayPatchRecord(t, rig, issue, seq, stage, "status", stage, workerEvent)
							})
						})
					}
					t.Run("in_progress", func(t *testing.T) {
						for _, transition := range []struct {
							name, from string
							as         legionCredential
							actor      model.Actor
						}{
							{"worker", "triage", worker, workerEvent},
							{"project-daemon", "todo", daemon, daemonEvent},
						} {
							t.Run(transition.name, func(t *testing.T) {
								root := rig.issue(t, []string{"legion"}, "", transition.from)
								seq := issueLastSeq(t, rig.database, root)
								requireTaken(t, "a permitted writer moves the root into progress",
									route.write(t, rig, transition.as, root, "in_progress", false), http.StatusOK)
								requireRootDisplayPatchRecord(t, rig, root, seq, "in_progress", "status", "in_progress", transition.actor)
							})
						}
					})
				})
			}
		})
	}
}

func requireDisplayHolder(t *testing.T, rig *legionStatusRig, issue, session, role string, proven bool) {
	t.Helper()
	var got string
	var proof bool
	err := rig.database.Pool.QueryRow(t.Context(), `select role, daemon_proven from issue_role_session_holders
		where issue_key = $1 and session = $2`, issue, session).Scan(&got, &proof)
	if err != nil || got != role || proof != proven {
		t.Fatalf("%s holds %q on %s with daemon proof %t, err=%v; want %q with proof %t", session, got, issue, proof, err, role, proven)
	}
}

func requireRootDisplayRefused(t *testing.T, rig *legionStatusRig, root string, route childStatusRoute, as legionCredential, stage string) {
	t.Helper()
	before := childStatusSnapshotOf(t, rig, root)
	requireChildStatusRefusal(t, route.write(t, rig, as, root, stage, false), "STATUS_WRITE_NOT_PERMITTED", "only the issue architect")
	requireChildStatusUnchanged(t, rig, before, root)
}

func requireRootDisplayPatchRecord(t *testing.T, rig *legionStatusRig, root string, seq int, status, field, value string, actor model.Actor) {
	t.Helper()
	var gotStatus, gotValue, eventType, eventStatus, eventValue, statusRole string
	var gotSeq int
	var gotActor model.Actor
	var changed bool
	err := rig.database.Pool.QueryRow(t.Context(), `
		select i.status, i.last_seq, to_jsonb(i)->>$2::text, e.type, e.payload->>'status', e.payload->>$2::text,
			e.payload->'changed' ? $2::text, e.actor->>'kind', e.actor->>'id',
			coalesce((e.actor->>'proven')::boolean, false), coalesce(e.payload->>'status_role', '')
		from issues i join events e on e.issue_key = i.key and e.seq = i.last_seq
		where i.key = $1 and i.parent_key is null
	`, root, field).Scan(&gotStatus, &gotSeq, &gotValue, &eventType, &eventStatus, &eventValue,
		&changed, &gotActor.Kind, &gotActor.ID, &gotActor.Proven, &statusRole)
	if err != nil {
		t.Fatalf("read committed root %s and its last event: %v", root, err)
	}
	if gotStatus != status || gotSeq != seq+1 || gotValue != value || eventType != "issue.updated" ||
		eventStatus != status || eventValue != value || !changed || statusRole != "" ||
		gotActor.Kind != actor.Kind || gotActor.ID != actor.ID || gotActor.Proven != actor.Proven {
		t.Fatalf("%s after %d: row %s at %d, %s=%q; event %s %s %s=%q changed=%t actor=%+v status_role=%q; want %s at %d, %s=%q by %+v",
			root, seq, gotStatus, gotSeq, field, gotValue, eventType, eventStatus, field, eventValue, changed, gotActor, statusRole,
			status, seq+1, field, value, actor)
	}
}
