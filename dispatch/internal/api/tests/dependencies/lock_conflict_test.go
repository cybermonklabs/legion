//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

type staleReads struct {
	reads, locks     func(sql string) bool
	armed            atomic.Bool
	left             int
	read             bool
	reached, changed chan struct{}
}

func newStaleReads(t *testing.T, count int, reads, locks func(sql string) bool) *staleReads {
	stale := &staleReads{reads: reads, locks: locks, left: count, reached: make(chan struct{}, count), changed: make(chan struct{})}
	stale.armed.Store(true)
	t.Cleanup(func() { close(stale.changed) })
	return stale
}

func (s *staleReads) beforeLocks(sql string, _ []any) bool {
	switch {
	case !s.armed.Load() || s.left == 0:
	case s.reads(sql):
		s.read = true
	case s.read && s.locks(sql):
		s.read = false
		s.left--
		s.reached <- struct{}{}
		<-s.changed
	}
	return false
}

func (s *staleReads) during(t *testing.T, write *writing, changes ...func()) *httptest.ResponseRecorder {
	t.Helper()
	for _, change := range changes {
		write.reaches(t, s.reached, "the locks of what it read")
		change()
		s.changed <- struct{}{}
	}
	return write.answers(t)
}

func missesRounds(t *testing.T, trees []string, begin func(*staleReads) *writing, change func(from, to string)) *httptest.ResponseRecorder {
	t.Helper()
	stale := newStaleReads(t, len(trees)-1, func(sql string) bool { return strings.HasPrefix(sql, "savepoint") }, takesATree)
	changes := make([]func(), len(trees)-1)
	for i := range changes {
		changes[i] = func() { change(trees[i], trees[i+1]) }
	}
	return stale.during(t, begin(stale), changes...)
}

func changesWhileItWaits(t *testing.T, database *store.Store, trees []string, begin func() *writing, change func(from, to string)) *httptest.ResponseRecorder {
	t.Helper()
	holder := holdTree(t, database, trees[0])
	write := begin()
	for i, tree := range trees[1:] {
		write.waitsBehind(t, database, holder)
		change(trees[i], tree)
		released := holder
		if i < len(trees)-2 {
			holder = holdTree(t, database, tree)
		}
		released.release(t)
	}
	return write.answers(t)
}

func linking(t *testing.T, database *store.Store) func(from, to string) {
	return func(from, to string) {
		apitest.SeedExec(t, database, from+" waits on "+to, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, from, to)
	}
}

func moving(t *testing.T, database *store.Store) func(from, to string) {
	return func(from, to string) {
		apitest.SeedExec(t, database, from+" moves under "+to, `update issues set parent_key = $2 where key = $1`, from, to)
	}
}

func (roles dependencyRoles) rootsOf(trees ...string) []string {
	roles.t.Helper()
	roots := make([]string, len(trees))
	for i, tree := range trees {
		roots[i] = roles.key(tree + " root")
	}
	return roots
}

func wantConflict(t *testing.T, answer *httptest.ResponseRecorder) {
	t.Helper()
	apitest.WantStatus(t, "the write that missed each round", answer, http.StatusServiceUnavailable)
	apitest.WantCode(t, answer, "WRITE_CONFLICT")
	if after := answer.Header().Get("Retry-After"); after != "1" {
		t.Errorf("Retry-After is %q, want 1", after)
	}
}

func requireBlockers(t *testing.T, database *store.Store, issue string, want ...string) {
	t.Helper()
	var blockers []string
	if err := database.Pool.QueryRow(t.Context(), `select array(select target_key from issue_links where issue_key = $1 and kind = 'blocked_by' order by target_key)`,
		issue).Scan(&blockers); err != nil || !slices.Equal(blockers, want) {
		t.Errorf("%s waits on %v (%v), want %v", issue, blockers, err, want)
	}
}

func eventsOf(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func storedOf(t *testing.T, database *store.Store, issues string) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(t.Context(), `
		select jsonb_pretty(jsonb_build_object(
			'project', (select jsonb_build_object('last_seq', last_seq, 'next_number', next_number) from projects where key = split_part($1, '-', 1)),
			'issues', (select jsonb_agg(to_jsonb(i) order by i.key) from issues i where i.key like $1),
			'links', (select jsonb_agg(to_jsonb(l) order by l.issue_key, l.kind, l.target_key) from issue_links l where l.issue_key like $1),
			'events', (select count(*) from events where coalesce(issue_key, payload->>'issue') like $1)))`, issues).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func requireStored(t *testing.T, database *store.Store, issues, before string) {
	t.Helper()
	if now := storedOf(t, database, issues); now != before {
		t.Errorf("the refused write left of %s:\n%s\nwant:\n%s", issues, now, before)
	}
}

func requireStatusOf(t *testing.T, roles dependencyRoles, role, want string) {
	t.Helper()
	var status string
	if err := roles.rig.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, roles.key(role)).Scan(&status); err != nil || status != want {
		t.Errorf("the %s is %s (%v), want %s", role, status, err, want)
	}
}

func keyed(request *http.Request, key string) *http.Request {
	request.Header.Set("Idempotency-Key", key)
	return request
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAWriteThatMissesEachRoundRunsWhenSentAgain(t *testing.T) {
	logged := apitest.CaptureLog(t)
	rig := newDependencyRig(t)

	t.Run("a link", func(t *testing.T) {
		roles := planting("issue", "first", "second", "third", "fourth")(t, rig, "MISSES")
		roots := roles.rootsOf("first", "second", "third", "fourth")
		key := uuid.NewString()
		link := func() *http.Request {
			return keyed(patching("v1", "issue", map[string]any{"blocked_by": []string{roles.key("first")}})(roles), key)
		}
		before, stored := eventsOf(t, rig.Database, roles.key("issue")), storedOf(t, rig.Database, roles.key("issue"))
		wantConflict(t, missesRounds(t, roots,
			func(stale *staleReads) *writing { return start(t, rig.Handler, link(), stale.beforeLocks) },
			linking(t, rig.Database)))
		requireStored(t, rig.Database, roles.key("issue"), stored)
		for range 2 {
			apitest.WantStatus(t, "the same request again", rig.Serve(link()), http.StatusOK)
			if now := eventsOf(t, rig.Database, roles.key("issue")); now != before+1 {
				t.Errorf("the issue has %d events after the same request, want %d", now, before+1)
			}
		}
	})

	t.Run("a state write whose issue gets another child in each round", func(t *testing.T) {
		roles := planting("issue")(t, rig, "CHILDREN")
		late := func(n int) string { return fmt.Sprintf("%s-%d", roles.project, 90+n) }
		key := uuid.NewString()
		request := func() *http.Request { return keyed(closingUnlinked("issue")(roles), key) }
		stored := storedOf(t, rig.Database, roles.key("issue"))
		wantConflict(t, missesRounds(t, []string{roles.key("issue root"), late(1), late(2), late(3)},
			func(stale *staleReads) *writing { return start(t, rig.Handler, request(), stale.beforeLocks) },
			func(_, child string) { appears(t, rig.Database, child, roles.key("issue")) }))
		requireStored(t, rig.Database, roles.key("issue"), stored)
		apitest.WantStatus(t, "the same request again", rig.Serve(request()), http.StatusOK)
		requireStatusOf(t, roles, "issue", "done")
	})

	closes := func(dependencyRoles) string { return closedIssue }
	moves := func(roles dependencyRoles) string { return `parent_key = '` + roles.key("other root") + `'` }
	for i, late := range []struct {
		name, state, tree string
		changes           func(dependencyRoles) string
		misses            int
	}{
		{"that takes no tree, whose issue closes before its lock in two attempts", "in_progress", "issue root", closes, 2},
		{"that takes no tree, whose issue closes before its lock in each attempt", "in_progress", "issue root", closes, 3},
		{"whose issue leaves its tree before its lock in two attempts", "done", "other root", moves, 2},
		{"whose issue leaves its tree before its lock in each attempt", "done", "other root", moves, 3},
	} {
		t.Run("a state write "+late.name, func(t *testing.T) {
			roles := planting("issue", "other")(t, rig, fmt.Sprintf("LOCKS%d", i))
			issue, changed, before := roles.key("issue"), late.changes(roles), `status = 'todo', closed_at = null, parent_key = '`+roles.key("issue root")+`'`
			set := func(assignments string) {
				if _, err := rig.Database.Pool.Exec(t.Context(), `update issues set `+assignments+` where key = $1`, issue); err != nil {
					t.Errorf("set %s of %s: %v", assignments, issue, err)
				}
			}
			key := uuid.NewString()
			request := func() *http.Request {
				return keyed(putting("issue", map[string]any{"state": late.state})(roles), key)
			}
			stored, logs := storedOf(t, rig.Database, issue), len(logged.String())
			writes, trees := countedTrees(t, rig)
			missed, tookTree, isChanged := 0, false, false
			answer := start(t, rig.Handler, request(), func(sql string, args []any) bool {
				switch {
				case strings.HasPrefix(sql, "begin"):
					if tookTree = false; isChanged {
						set(before)
						isChanged = false
					}
				case takesATree(sql):
					tookTree = true
				case missed < late.misses && !isChanged && tookTree == (late.state == "done") &&
					strings.Contains(sql, "public.owner_lock('") && strings.Contains(fmt.Sprint(args), "issue:"+issue):
					set(changed)
					isChanged = true
					missed++
				}
				return false
			}).answers(t)
			if missed != late.misses {
				t.Fatalf("the write missed its trees %d times, want %d", missed, late.misses)
			}
			if nowWrites, nowTrees := countedTrees(t, rig); nowWrites != writes+1 || nowTrees != trees+1 {
				t.Errorf("the series of trees went from %d writes and %d trees to %d and %d, want one write that needed one tree", writes, trees, nowWrites, nowTrees)
			}
			if late.misses == 3 {
				wantConflict(t, answer)
				set(before)
				requireStored(t, rig.Database, issue, stored)
				wantConflictLogged(t, logged.String()[logs:], "PUT /api/v2/issues/{key}/state",
					"it changes issue trees that it did not hold, in each round", "rounds=3", "trees=["+roles.key(late.tree)+"]")
				answer = rig.Serve(request())
			}
			apitest.WantStatus(t, "the state write once its trees stay", answer, http.StatusOK)
			requireStatusOf(t, roles, "issue", late.state)
		})
	}

	t.Run("the parent of a close that closed a child", func(t *testing.T) {
		roles := planting("issue", "second", "third", "fourth", "fifth", "sixth", "seventh").then(func(roles dependencyRoles) {
			roles.elsewhere("H").plant("child", "issue")
		})(t, rig, "STEPS")
		roots := roles.rootsOf("issue", "second", "third", "fourth")
		stepped, resume := make(chan struct{}), make(chan struct{})
		(*api.ServerStatusChangeAfterStepForTest(rig.Served)) = func(_ context.Context, step int) {
			if step == 0 {
				close(stepped)
				<-resume
			}
		}
		key := uuid.NewString()
		request := func() *http.Request {
			return keyed(requesting(http.MethodPost, "v1", "issue", "/status-change", func(dependencyRoles) map[string]any {
				return map[string]any{"status": "done", "include_children": true}
			})(roles), key)
		}
		var stored string
		answer := missesRounds(t, roots, func(stale *staleReads) *writing {
			stale.armed.Store(false)
			write := start(t, rig.Handler, request(), stale.beforeLocks)
			<-stepped
			(*api.ServerStatusChangeAfterStepForTest(rig.Served)) = nil
			stored = storedOf(t, rig.Database, roles.key("issue"))
			stale.armed.Store(true)
			close(resume)
			return write
		}, moving(t, rig.Database))
		wantConflict(t, answer)
		if body := answer.Body.String(); !strings.Contains(body, roles.key("child")) || strings.Contains(body, "nothing was applied") {
			t.Errorf("the answer does not say that the change closed %s: %s", roles.key("child"), body)
		}
		requireStatusOf(t, roles, "child", "done")
		requireStatusOf(t, roles, "issue", "todo")
		requireStored(t, rig.Database, roles.key("issue"), stored)
		closed := eventsOf(t, rig.Database, roles.key("child"))
		apitest.SeedExec(t, rig.Database, "the child goes out of the caller's sight", `update projects set owner = 'carol', visibility = 'private' where key = $1`, roles.project+"H")
		unseen := missesRounds(t, roles.rootsOf("fourth", "fifth", "sixth", "seventh"),
			func(stale *staleReads) *writing { return start(t, rig.Handler, request(), stale.beforeLocks) },
			moving(t, rig.Database))
		wantConflict(t, unseen)
		said, saidUnseen := apitest.DecodeBody[core.StatusChangeRefusal](t, answer), apitest.DecodeBody[core.StatusChangeRefusal](t, unseen)
		if len(saidUnseen.Changed) != 0 || saidUnseen.Error != said.Error {
			t.Errorf("the answer shows that the change wrote an issue that the caller no longer sees:\n%s\nit said before:\n%s", unseen.Body, answer.Body)
		}
		apitest.WantStatus(t, "the same request again", rig.Serve(request()), http.StatusOK)
		requireStatusOf(t, roles, "issue", "done")
		if now := eventsOf(t, rig.Database, roles.key("child")); now != closed {
			t.Errorf("the repeat wrote %d events on the child, want none", now-closed)
		}
	})
}

func countedTrees(t *testing.T, rig *dependencyRig) (writes, trees int) {
	t.Helper()
	for line := range strings.Lines(string(api.ServerDepsForTest(rig.Served).Metrics.Text("envoy_dispatch_tree_lock_trees"))) {
		_, _ = fmt.Sscanf(line, "envoy_dispatch_tree_lock_trees_count %d", &writes)
		_, _ = fmt.Sscanf(line, "envoy_dispatch_tree_lock_trees_sum %d", &trees)
	}
	return writes, trees
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAWriteWhoseTreesChangeDuringEachWaitIsStoredAndCountsOnce(t *testing.T) {
	rig := newDependencyRig(t)
	roles := planting("issue", "first", "second", "third", "fourth")(t, rig, "WAITS")
	apitest.WantStatus(t, "the write that waited for each tree", changesWhileItWaits(t, rig.Database, roles.rootsOf("first", "second", "third", "fourth"),
		func() *writing {
			return start(t, rig.Handler, patching("v1", "issue", map[string]any{"blocked_by": []string{roles.key("first")}})(roles), nil)
		},
		linking(t, rig.Database)), http.StatusOK)
	requireBlockers(t, rig.Database, roles.key("issue"), roles.key("first"))
	requireSeries(t, rig, `envoy_dispatch_tree_lock_rounds_repeated_total 0`, `envoy_dispatch_tree_lock_conflicts_total 0`, `envoy_dispatch_tree_lock_trees_count 1`)
}

func (roles dependencyRoles) bindsMissing(role, key string) {
	roles.t.Helper()
	roles.selects(role, delegated(roles))
	apitest.SeedExec(roles.t, roles.rig.Database, "a plan that binds "+key, `
		update workflow_nodes set attributes = replace(attributes::text, $2, $3)::jsonb
		where kind = 'plan' and attributes->>'issue' = $1`, roles.key(role), roles.key("child"), key)
}

func appears(t *testing.T, database *store.Store, key, parent string) {
	t.Helper()
	apitest.SeedExec(t, database, "the issue "+key+", created late", `
		insert into issues (key, project_key, number, title, status, created_by, rank, parent_key)
		select $1, split_part($1, '-', 1), n, 'Late', 'todo', '{"kind":"user","id":"alice"}', 'Y' || n, nullif($2, '')
		from cast(split_part($1, '-', 2) as int) n`, key, parent)
}

//nolint:paralleltest // it installs the process's default log.
func TestTheBootRepairReopensOnceTheTreeIsFree(t *testing.T) {
	logged := apitest.CaptureLog(t)
	rig := newDependencyRig(t)
	roles := planting("issue", "second", "third", "fourth").then(func(roles dependencyRoles) {
		roles.set("issue root", `status = 'done', closed_at = now()`)
	})(t, rig, "REPAIRS")
	answer := missesRounds(t, roles.rootsOf("issue", "second", "third", "fourth"),
		func(stale *staleReads) *writing {
			return start(t, rig.Handler, roles.asPerson(http.MethodPost, bootRepairPath+roles.project, nil), stale.beforeLocks)
		},
		moving(t, rig.Database))
	apitest.WantStatus(t, "the repair", answer, http.StatusNoContent)
	requireStatusOf(t, roles, "issue root", "in_progress")
	requireSeries(t, rig, `envoy_dispatch_tree_lock_rounds_repeated_total 2`, `envoy_dispatch_tree_lock_conflicts_total 1`, `envoy_dispatch_tree_lock_trees_count 2`)
	wantConflictLogged(t, logged.String(), "parent-status-repair", "its issue trees changed in each round", "rounds=3")
}

func (roles dependencyRoles) comingKey() string {
	roles.t.Helper()
	var key string
	if err := roles.rig.Database.Pool.QueryRow(roles.t.Context(), `select key || '-' || next_number from projects where key = $1`, roles.project).Scan(&key); err != nil {
		roles.t.Fatal(err)
	}
	return key
}

//nolint:paralleltest // it installs the process's default log.
func TestAnIssueCreatedAfterTheRoundsIsAConflict(t *testing.T) {
	logged := apitest.CaptureLog(t)
	rig := newDependencyRig(t)
	parked := func(t *testing.T, project, parent string, request func(dependencyRoles) *http.Request) (dependencyRoles, func() *http.Request, *httptest.ResponseRecorder) {
		t.Helper()
		roles := planting("issue", "far").then(func(roles dependencyRoles) {
			roles.plant("sibling", "issue root")
			roles.plant("top", "")
			roles.plant("peer", "top")
			roles.plant("waiting", "top")
			roles.waits("waiting", "far")
		})(t, rig, project)
		roles.issues["late"], roles.issues[""] = project+"-90", ""
		again := repeated(t, request(roles))
		readRoots := false
		write := start(t, rig.Handler, again(), func(sql string, _ []any) bool {
			readRoots = readRoots || strings.Contains(sql, "with recursive up (issue, at, above)")
			return readRoots && strings.HasPrefix(sql, "release savepoint")
		})
		write.arrives(t)
		appears(t, rig.Database, roles.key("late"), roles.key(parent))
		stored := storedOf(t, rig.Database, project+"-%")
		answer := write.answers(t)
		requireStored(t, rig.Database, project+"-%", stored)
		return roles, again, answer
	}
	for i, write := range []struct {
		name, parent, tree, route string
		request                   func(dependencyRoles) *http.Request
	}{
		{"a need of a new issue, in a tree of its own", "", "late", "POST /api/v2/issues", creating("v2", func(roles dependencyRoles) map[string]any {
			return map[string]any{"needs": []string{roles.key("late")}, "priority": 2}
		})},
		{"a blocker of a new issue in the held tree, under an issue that waits on another tree", "waiting", "top", "POST /api/v1/issues", creating("v1", func(roles dependencyRoles) map[string]any {
			return map[string]any{"blocked_by": []string{roles.key("peer"), roles.key("late")}}
		})},
		{"the parent of a new issue with no blockers", "issue root", "issue root", "POST /api/v2/issues", creating("v2", func(roles dependencyRoles) map[string]any {
			return map[string]any{"parent": roles.key("late"), "priority": 2}
		})},
		{"the parent of a new issue, in the tree held shared for its blocker", "sibling", "issue root", "POST /api/v2/issues", creating("v2", func(roles dependencyRoles) map[string]any {
			return map[string]any{"parent": roles.key("late"), "needs": []string{roles.key("issue")}, "priority": 2}
		})},
		{"the child that the plan of a named blocker binds", "waiting", "top", "PATCH /api/v2/issues/{key}", func(roles dependencyRoles) *http.Request {
			roles.plant("binder", "")
			roles.plant("child", "binder")
			roles.bindsMissing("binder", roles.key("late"))
			return patching("v2", "issue", map[string]any{"needs_add": []string{roles.key("binder")}})(roles)
		}},
		{"the issue whose repo the write sets", "issue root", "issue root", "PATCH /api/v1/issues/{key}", patching("v1", "late", map[string]any{"repo": "acme/widgets"})},
	} {
		t.Run(write.name, func(t *testing.T) {
			before := len(logged.String())
			roles, again, answer := parked(t, fmt.Sprintf("LATER%d", i), write.parent, write.request)
			wantConflict(t, answer)
			wantConflictLogged(t, logged.String()[before:], write.route, "it reads an issue created after it took its locks", "rounds=1", "trees=["+roles.key(write.tree)+"]")
			if answer := rig.Serve(again()); answer.Code/100 != 2 {
				t.Errorf("the same request again answered %d %s", answer.Code, answer.Body)
			}
		})
	}
	t.Run("a need that a change adds stays missing, as the change first read it", func(t *testing.T) {
		add := requesting(http.MethodPatch, "v2", "issue", "", func(roles dependencyRoles) map[string]any {
			return map[string]any{"needs_add": []string{roles.key("late")}}
		})
		roles, _, answer := parked(t, "LATERADD", "", add)
		apitest.RequireRefused(t, answer, http.StatusBadRequest, "BLOCKED_BY_INPUT", roles.key("late"))
		requireBlockers(t, rig.Database, roles.key("issue"))
		apitest.WantStatus(t, "the change under a new key", rig.Serve(add(roles)), http.StatusOK)
	})
	t.Run("a need of a plan is missing, as one that never exists", func(t *testing.T) {
		plan := func(roles dependencyRoles) *http.Request {
			return roles.planRequest("issue", 1, apitest.GraphTask("work", issueNeed(roles, "late")))
		}
		roles, _, answer := parked(t, "LATERPLAN", "", plan)
		apitest.WantCode(t, answer, "PLAN_INPUT")
		apitest.WantStatus(t, "the plan under a new key", rig.Serve(plan(roles)), http.StatusOK)
	})
	t.Run("the coming key of the new issue itself is refused each time", func(t *testing.T) {
		roles := planting("issue")(t, rig, "COMING")
		create := creating("v2", func(roles dependencyRoles) map[string]any {
			return map[string]any{"needs": []string{roles.comingKey()}, "priority": 2}
		})
		for range 2 {
			apitest.WantCode(t, rig.Serve(create(roles)), "NEEDS_INPUT")
		}
	})
	for i, create := range []struct {
		name, version, refusal string
		body                   func(dependencyRoles) map[string]any
	}{
		{"with no parent", "v1", "DEPENDENCY_CYCLE", func(roles dependencyRoles) map[string]any {
			return map[string]any{"blocked_by": []string{roles.key("issue")}}
		}},
		{"with a parent", "v2", "ISSUE_CYCLE", func(roles dependencyRoles) map[string]any {
			return map[string]any{"needs": []string{roles.key("issue")}, "parent": roles.key("issue"), "priority": 2}
		}},
	} {
		t.Run("a new issue "+create.name+" that takes the key which its blocker's plan binds closes a ring", func(t *testing.T) {
			roles := planting("issue").then(func(roles dependencyRoles) {
				roles.plant("child", "issue")
				roles.bindsMissing("issue", roles.comingKey())
			})(t, rig, fmt.Sprintf("BOUND%d", i))
			apitest.WantCode(t, rig.Serve(creating(create.version, create.body)(roles)), create.refusal)
		})
	}
}

func (roles dependencyRoles) waitsOnTooManyTrees(role string) {
	roles.t.Helper()
	roles.plantMany(101, "")
	apitest.SeedExec(roles.t, roles.rig.Database, "the "+role+" waits on 1,024 trees", `
		insert into issue_links (issue_key, kind, target_key)
		select $2, 'blocked_by', key from issues where project_key = $1 and number between 101 and 1124`, roles.project, roles.key(role))
}

func (roles dependencyRoles) plantMany(first int, parent string) {
	roles.t.Helper()
	apitest.SeedExec(roles.t, roles.rig.Database, "1,024 issues", `
		insert into issues (key, project_key, number, title, status, created_by, rank, parent_key)
		select $1 || '-' || n, $1, n, 'Issue ' || n, 'todo', '{"kind":"user","id":"alice"}', 'Y' || n, nullif($3, '')
		from generate_series($2::int, $2::int + 1023) n`, roles.project, first, parent)
}

const overTheTreeLimit = "the dependency graph reads more than 1,024 issue trees"

var issueKeyInText = regexp.MustCompile(`[A-Z][A-Z0-9]+-\d+`)

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAWriteOverTheTreeLimitIsRefused(t *testing.T) {
	rig := newDependencyRig(t)
	roles := planting("issue", "blocker", "parent", "later").then(func(roles dependencyRoles) {
		roles.waitsOnTooManyTrees("blocker")
		roles.plantMany(2101, roles.key("parent"))
	})(t, rig, "LIMIT")
	for _, over := range []struct {
		name, code string
		request    *http.Request
	}{
		{"a link", "DEPENDENCY_CYCLE", patching("v1", "issue", map[string]any{"blocked_by": []string{roles.key("blocker")}})(roles)},
		{"a plan", "PLAN_INPUT", roles.planRequest("issue", 1, apitest.GraphTask("work", issueNeed(roles, "blocker")))},
		{"a state write", "CAP_EXCEEDED", putting("parent", map[string]any{"state": "done", "unlink_children": true})(roles)},
	} {
		t.Run(over.name, func(t *testing.T) {
			events := projectEvents(t, roles)
			answer := rig.Serve(over.request)
			apitest.WantCode(t, answer, over.code)
			if issueKeyInText.MatchString(answer.Body.String()) {
				t.Errorf("the refusal names an issue, which the page would call the one that waits on itself: %s", answer.Body)
			}
			if now := projectEvents(t, roles); now != events {
				t.Errorf("the refused write left %d events, want %d", now, events)
			}
			if !strings.Contains(answer.Body.String(), overTheTreeLimit) {
				t.Errorf("the refusal says %s, want %q", answer.Body, overTheTreeLimit)
			}
		})
	}
	requireSeries(t, rig, `envoy_dispatch_tree_lock_trees_bucket{le="1024"} 0`, `envoy_dispatch_tree_lock_trees_count 3`, `envoy_dispatch_tree_lock_rounds_repeated_total 0`)
	t.Run("a link that meets the limit in its second round", func(t *testing.T) {
		links := func(stale *staleReads) *writing {
			return start(t, rig.Handler, patching("v1", "issue", map[string]any{"blocked_by": []string{roles.key("later")}})(roles), stale.beforeLocks)
		}
		apitest.WantCode(t, missesRounds(t, []string{"later", "blocker"}, links, roles.waits), "DEPENDENCY_CYCLE")
		requireSeries(t, rig, `envoy_dispatch_tree_lock_trees_count 4`, `envoy_dispatch_tree_lock_rounds_repeated_total 1`)
	})
	t.Run("a state write at the limit whose child leaves for another tree while it counts", func(t *testing.T) {
		roles.issues["closed child"], roles.issues["leaving child"] = roles.project+"-2101", roles.project+"-2102"
		roles.set("closed child", closedIssue)
		request := putting("parent", map[string]any{"state": "done", "unlink_children": true, "expected_sequence": roles.sequence("parent") + 1})(roles)
		write := start(t, rig.Handler, request, func(sql string, args []any) bool {
			return strings.Contains(sql+fmt.Sprint(args), "dispatch-issue-dependencies-deployment")
		})
		write.arrives(t)
		moving(t, rig.Database)(roles.key("leaving child"), roles.key("later root"))
		apitest.WantCode(t, write.answers(t), "ISSUE_CHANGED")
	})
}

func requireSeries(t *testing.T, rig *dependencyRig, want ...string) {
	t.Helper()
	text := apitest.Scrape(t, api.ServerDepsForTest(rig.Served).Metrics)
	for _, line := range want {
		if !strings.Contains(text, "\n"+line+"\n") {
			name, _, _ := strings.Cut(line, "{")
			name, _, _ = strings.Cut(name, " ")
			t.Errorf("/metrics has no line %q; it has:", line)
			for has := range strings.Lines(text) {
				if strings.HasPrefix(has, name) {
					t.Log(strings.TrimSpace(has))
				}
			}
		}
	}
}

//nolint:paralleltest // it installs the process's lock timers and its default log.
func TestMetricsNameTheTreeLocksAndTheRepeatedRounds(t *testing.T) {
	logged := apitest.CaptureLog(t)
	rig := newDependencyRig(t)
	roles := planting("issue", "first", "second", "third", "fourth", "blocker", "once", "twice", "far").then(func(roles dependencyRoles) {
		roles.waits("issue", "blocker")
		roles.waitsOnTooManyTrees("far")
	})(t, rig, "SERIES")
	need := func(role string) *http.Request {
		return patching("v2", "issue", map[string]any{"needs_add": []string{roles.key(role)}})(roles)
	}
	missing := func(role string) func(*staleReads) *writing {
		return func(stale *staleReads) *writing { return start(t, rig.Handler, need(role), stale.beforeLocks) }
	}
	advisorystore.Instrument(api.ServerDepsForTest(rig.Served).Metrics)

	const held = 300 * time.Millisecond
	holder := holdTree(t, rig.Database, roles.key("issue root"))
	lasts := func(what string) {
		since := time.Now()
		testwait.Eventually(t, what+" to last as long as the series must show", func() bool { return time.Since(since) >= 2*held })
	}
	waiting := start(t, rig.Handler, patching("v2", "issue", map[string]any{"repo": "acme/widgets"})(roles), holdsItsTrees())
	waiting.waitsBehind(t, rig.Database, holder)
	lasts("the wait")
	holder.release(t)
	waiting.arrives(t)
	lasts("the hold")
	apitest.WantStatus(t, "the write that waited", waiting.answers(t), http.StatusOK)
	roles.selects("issue", apitest.GraphTask("work"))
	requireSeries(t, rig, `envoy_dispatch_tree_lock_rounds_repeated_total 0`, `envoy_dispatch_tree_lock_conflicts_total 0`,
		`envoy_dispatch_advisory_lock_wait_seconds_count{lock="dependency-tree"} 3`, `envoy_dispatch_advisory_lock_hold_seconds_count{lock="dependency-tree"} 3`,
		`envoy_dispatch_advisory_lock_wait_seconds_count{lock="deployment-issue-dependencies"} 1`, `envoy_dispatch_advisory_lock_hold_seconds_count{lock="deployment-issue-dependencies"} 1`,
		`envoy_dispatch_tree_lock_trees_count 2`)
	for _, name := range []string{"wait", "hold"} {
		series := "envoy_dispatch_advisory_lock_" + name + "_seconds"
		var took float64
		for line := range strings.Lines(string(api.ServerDepsForTest(rig.Served).Metrics.Text(series))) {
			_, _ = fmt.Sscanf(line, series+`_sum{lock="dependency-tree"} %g`, &took)
		}
		if took < held.Seconds() {
			t.Errorf("%s sums to %g s for the trees, want at least the %v that one write waited for a tree and then held it", series, took, held)
		}
	}

	apitest.WantStatus(t, "the write that missed one round",
		missesRounds(t, roles.rootsOf("once", "twice"), missing("once"), linking(t, rig.Database)), http.StatusOK)
	requireSeries(t, rig, `envoy_dispatch_tree_lock_rounds_repeated_total 1`, `envoy_dispatch_tree_lock_conflicts_total 0`, `envoy_dispatch_tree_lock_trees_count 3`)

	wantConflict(t, missesRounds(t, roles.rootsOf("first", "second", "third", "fourth"), missing("first"), linking(t, rig.Database)))
	requireSeries(t, rig, `envoy_dispatch_tree_lock_rounds_repeated_total 3`, `envoy_dispatch_tree_lock_conflicts_total 1`, `envoy_dispatch_tree_lock_trees_count 4`)
	wantConflictLogged(t, logged.String(), "PATCH /api/v2/issues/{key}", "its issue trees changed in each round", "rounds=3", "trees=["+roles.key("fourth root")+"]")

	wantConflict(t, movesEachProjectSet(t, rig, roles.project, roles.makesWait("blocker"),
		func(stale *staleReads) *writing {
			return start(t, rig.Handler, patching("v2", "issue", map[string]any{"priority": 1})(roles), stale.beforeLocks)
		}))
	requireSeries(t, rig, `envoy_dispatch_tree_lock_rounds_repeated_total 3`, `envoy_dispatch_tree_lock_conflicts_total 2`, `envoy_dispatch_tree_lock_trees_count 5`)
	wantConflictLogged(t, logged.String(), "PATCH /api/v2/issues/{key}", "the projects whose delivery order it moves changed at each attempt", "attempts=2")

	apitest.WantCode(t, rig.Serve(need("far")), "ISSUE_CYCLE")
	requireSeries(t, rig, `envoy_dispatch_tree_lock_conflicts_total 2`, `envoy_dispatch_tree_lock_trees_bucket{le="1024"} 5`, `envoy_dispatch_tree_lock_trees_count 6`)

	if strings.Contains(apitest.Scrape(t, api.ServerDepsForTest(rig.Served).Metrics), roles.project+"-") {
		t.Error("/metrics names an issue")
	}
}

func wantConflictLogged(t *testing.T, logged, route, cause string, attributes ...string) {
	t.Helper()
	var lines []string
	for line := range strings.Lines(logged) {
		if strings.Contains(line, "WRITE_CONFLICT") && strings.Contains(line, `cause="`+cause+`"`) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("the log has %d lines of the cause %q, want 1:\n%s", len(lines), cause, strings.Join(lines, ""))
	}
	for _, want := range append(attributes, route) {
		if !strings.Contains(lines[0], want) {
			t.Errorf("the log line lacks %q: %s", want, lines[0])
		}
	}
}
