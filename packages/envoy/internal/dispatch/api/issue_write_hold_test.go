package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheOwnerWritesWaitForAnEarlierBuildsOwnerRowOutsideTheirTransactions: beside an earlier build
// (registerEarlierBuildProcess), that build's writer holds the row of the owner a write's
// transaction locks first, taking no owner lock, for storetest.HeldWaitSpan once the write's
// backend queues behind it: the issue of a PATCH of blocked_by and of rank (writeIssue, its RetryHeld
// in writeIssueAgainOnStale), the project of a create under a parent (beginCreate) and the project
// of a v2 project patch (patchProjectV2). The write's owner call only tries the row, rolls its whole
// attempt back and waits for the row outside any transaction (store.RetryHeld, store.BusyOf): on
// the row lock's statement with no transaction older than storetest.HeldWaitTransactionBound, its
// wait and its write after the release in different virtualtransactions. Once the row is given back
// it answers what it answers with no earlier build: the write applied.
func TestTheOwnerWritesWaitForAnEarlierBuildsOwnerRowOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, row := range []struct {
		name  string
		ready func(t *testing.T) (lockedItemWrite, store.Owner)
	}{
		{"patch/blocked-by", func(t *testing.T) (lockedItemWrite, store.Owner) {
			write, _ := readyHeldBlockedByOwner(t)
			return write, write.owner
		}},
		{"patch/rank", func(t *testing.T) (lockedItemWrite, store.Owner) {
			write, _ := readyHeldRankOwner(t)
			return write, write.owner
		}},
		{"create/parent", func(t *testing.T) (lockedItemWrite, store.Owner) {
			write, _ := readyHeldCreateParent(t)
			return write, store.ProjectOwner("LOCK")
		}},
		{"project-patch/v2", func(t *testing.T) (lockedItemWrite, store.Owner) {
			write := readyProjectPatchV2(t, routeFixture{})
			return write, write.owner
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			write, owner := row.ready(t)
			registerEarlierBuildProcess(t, write.database)
			lock := storetest.HeldOwnerRow(t, write.database, owner, ownerRowWaitStatement(t, owner))
			_, samples := storetest.HoldPastTries(t, write.database, write.pid, lock, write.call)
			samples.RequireOutside(t, lock.Statement)
			write.wrote(t)
		})
	}
}

// ownerRowWaitStatement is the row lock a writer of owner takes beside an earlier build, `for no key
// update`, as owner's kind spells it: the statement a wait for that row runs while it waits, outside
// its transaction (store.WaitForOwnerRows) and, in a build that waits inside, in its owner call.
func ownerRowWaitStatement(t *testing.T, owner store.Owner) string {
	t.Helper()
	switch owner.Kind {
	case store.OwnerIssue:
		return issueOwnerRowWait
	case store.OwnerArtifact:
		return artifactOwnerRowWait
	case store.OwnerProject:
		return projectOwnerRowWait
	}
	t.Fatalf("owner %s has no row", owner.LockKey())
	return ""
}

// TestAnOwnerWriteWhoseRowWaitIsCancelledLeavesNothingBehind: beside an earlier build whose writer
// holds the owner's row, a PATCH of blocked_by, a create and a v2 project patch whose request ends
// while the write waits for that row outside its transaction leave no backend waiting behind the row
// and no lock of the owner held, and wrote nothing; once the row is given back the same request
// writes.
func TestAnOwnerWriteWhoseRowWaitIsCancelledLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		owner          store.Owner
		method, target string
		body           func(fixture itemRowFixture, blocker string) map[string]any
		path           func(fixture itemRowFixture) string
		wrote          func(t *testing.T, fixture itemRowFixture, blocker string) bool
	}{
		{
			name: "patch/blocked-by", method: http.MethodPatch,
			path: func(fixture itemRowFixture) string { return "/api/v1/issues/" + fixture.issueKey },
			body: func(_ itemRowFixture, blocker string) map[string]any {
				return map[string]any{"blocked_by": []string{blocker}}
			},
			wrote: func(t *testing.T, fixture itemRowFixture, blocker string) bool {
				blockers := readTestIssue(t, fixture.handler, fixture.issueKey).BlockedBy
				return len(blockers) == 1 && blockers[0] == blocker
			},
		},
		{
			name: "create", method: http.MethodPost, owner: store.ProjectOwner("LOCK"),
			path: func(itemRowFixture) string { return "/api/v1/issues" },
			body: func(itemRowFixture, string) map[string]any {
				return map[string]any{"project": "LOCK", "title": "A create whose row wait is cancelled"}
			},
			wrote: func(t *testing.T, fixture itemRowFixture, _ string) bool {
				return fixture.rowCount(t, `select count(*) from issues where title = $1`, "A create whose row wait is cancelled") == 1
			},
		},
		{
			name: "project-patch/v2", method: http.MethodPatch, owner: store.ProjectOwner("LOCK"),
			path: func(itemRowFixture) string { return "/api/v2/projects/LOCK" },
			body: func(itemRowFixture, string) map[string]any {
				return map[string]any{"default_repository": "acme/widgets"}
			},
			wrote: func(t *testing.T, fixture itemRowFixture, _ string) bool {
				return fixture.rowCount(t, `select count(*) from projects where key = $1 and default_repo = 'acme/widgets'`, "LOCK") == 1
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "An owner write cancelled", "A spec.\n")
			blocker := createSpecIssue(t, fixture.handler, "LOCK", "The separate prerequisite for this dependency.\n").Key
			owner := row.owner
			if owner.Key == "" {
				owner = store.IssueOwner(fixture.issueKey)
			}
			registerEarlierBuildProcess(t, fixture.database)
			statement := ownerRowWaitStatement(t, owner)
			holder, err := fixture.database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(context.Background(), statement, []string{owner.Key}); err != nil {
				t.Fatalf("hold the row of %s as an earlier build's writer does: %v", owner.LockKey(), err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			answered := startJSONRequest(t, ctx, fixture.handler, row.method, row.path(fixture), row.body(fixture, blocker))
			storetest.WaitForStatementBehind(t, fixture.database, holder, statement)
			cancel()
			if response := testwait.Receive(t, "the cancelled request", answered); response.Code >= 200 && response.Code < 300 {
				t.Fatalf("the request cancelled while it waited for the row answered %d %s", response.Code, response.Body.String())
			}
			testwait.Until(t, "nothing of the cancelled request to remain", func() (string, bool) {
				waiting, err := storetest.LockWaiters(context.Background(), holder)
				if err != nil {
					t.Fatal(err)
				}
				held := fixture.rowCount(t, `
					select count(*) from pg_locks
					where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())
					  and objid = (hashtext($1::text)::bigint & 4294967295)::oid and objsubid = 2`, owner.LockKey())
				return fmt.Sprintf("waiting behind the row %d, holding %s's lock %d", waiting, owner.LockKey(), held), waiting == 0 && held == 0
			})
			if row.wrote(t, fixture, blocker) {
				t.Fatal("the cancelled request wrote what it writes")
			}
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
			if response := dispatchRequest(t, fixture.handler, row.method, row.path(fixture), row.body(fixture, blocker), "alice"); response.Code < 200 || response.Code >= 300 {
				t.Fatalf("the request once the row is given back: %d %s", response.Code, response.Body.String())
			}
			if !row.wrote(t, fixture, blocker) {
				t.Fatal("the request answered once the row was given back but what it writes is not in the database")
			}
		})
	}
}

// TestTheIssueWritesWaitForTheirFirstLocksOutsideTheirTransactions holds, in another session for
// storetest.HeldWaitSpan once the write's backend queues behind it, a first lock of a branch of an
// issue PATCH (writeIssue, patchHold) or of a create (beginCreate, createHold) that its hold now
// takes before the transaction begins: the issue's owner behind a dependency write's and a rank
// move's own locks, and the project's dependency lock of a write that names a key no issue holds.
// Each write waits on the hold's statement with no transaction older than
// storetest.HeldWaitTransactionBound, and once the lock is given back answers what it answers
// with no hold: the write applied, or the key refused.
func TestTheIssueWritesWaitForTheirFirstLocksOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, row := range []struct {
		name  string
		ready func(t *testing.T) (lockedItemWrite, storetest.HeldWaitLock)
	}{
		{"patch/blocked-by-owner", readyHeldBlockedByOwner},
		{"patch/rank-owner", readyHeldRankOwner},
		{"patch/unknown-blocker-dependencies", readyHeldUnknownBlocker},
		{"create/unknown-parent-dependencies", readyHeldCreateUnknownParent},
		{"create/parent-dependencies", readyHeldCreateParent},
		{"patch/rank-key", readyHeldPatchRankKey},
		{"patch/project-dependency-key", readyHeldPatchProjectDependencies},
		{"patch/deployment-dependency-key", readyHeldPatchDeploymentDependencies},
		{"create/rank-key", readyHeldCreateRank},
		{"create/deployment-dependency-key", readyHeldCreateDeploymentDependencies},
	} {
		t.Run(row.name, func(t *testing.T) {
			write, lock := row.ready(t)
			_, samples := storetest.HoldPastTries(t, write.database, write.pid, lock, write.call)
			samples.RequireOutside(t, lock.Statement)
			write.wrote(t)
		})
	}
}

func TestNeedsChangesWaitForTheirDependencyAndOwnerLocksOutsideTheirTransactions(t *testing.T) {
	// Not parallel: checks HeldWaitTransactionBound over each 5.5 s HeldWaitSpan.
	for _, field := range []string{"needs_add", "needs_remove"} {
		locks := []string{"project", "deployment", "owner"}
		if field == "needs_add" {
			locks = append(locks, "foreign")
		}
		for _, lock := range locks {
			t.Run(field+"/"+lock, func(t *testing.T) {
				fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "Blocker delta behind a lock", "A spec.\n")
				blocker := createInteractionIssue(t, fixture.handler, "FOREIGN", "A prerequisite", "Another spec.\n")
				var links, added, removed []string
				if field == "needs_remove" {
					setBlockerLinks(t, fixture.handler, fixture.issueKey, blocker.Key)
					removed = []string{blocker.Key}
				} else {
					links, added = []string{blocker.Key}, []string{blocker.Key}
				}
				before := readTestIssue(t, fixture.handler, fixture.issueKey)
				write := fixture.routeWriteAndDocs(t, field, func(handler http.Handler) *httptest.ResponseRecorder {
					return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey,
						map[string]any{field: []string{blocker.Key}}, "alice")
				}, func(t *testing.T, answer *httptest.ResponseRecorder) {
					if answer.Code != http.StatusOK {
						t.Fatalf("PATCH %s after the hold: %d %s", field, answer.Code, answer.Body.String())
					}
					requireBlockerChange(t, field, decodeBody[blockerChangeAnswer](t, answer), links, added, removed)
					if stored := readTestIssue(t, fixture.handler, fixture.issueKey); !sameBlockerKeys(stored.BlockedBy, links) {
						t.Errorf("stored blocked_by %v, want %v", stored.BlockedBy, links)
					}
					requireOneBlockerEvent(t, fixture.handler, fixture.issueKey, before.LastSeq, links)
				})
				var held storetest.HeldWaitLock
				switch lock {
				case "project":
					held = storetest.HeldKey(store.ProjectDependenciesKey("LOCK"))
				case "foreign":
					held = storetest.HeldKey(store.ProjectDependenciesKey("FOREIGN"))
				case "deployment":
					held = storetest.HeldKey(store.DeploymentDependenciesKey())
				case "owner":
					held = storetest.HeldOwner(store.IssueOwner(fixture.issueKey), store.OwnerHoldStatement)
				}
				_, samples := storetest.HoldPastTries(t, write.database, write.pid, held, write.call)
				samples.RequireOutside(t, held.Statement)
				write.wrote(t)
			})
		}
	}
}

// TestClosingAndReopeningWaitForTheirDocumentsRoomOutsideTheirTransactions holds a settled
// document's room while an issue close withdraws its open asks, or a reopen restores them.
// The fixture has no pending settlement, so the close's preparatory settlement takes no room
// lock: the waiter is the PATCH's document write, not that preparation. Both paths reserve the
// documents before BEGIN and write the ask states after the lock is released.
func TestClosingAndReopeningWaitForTheirDocumentsRoomOutsideTheirTransactions(t *testing.T) {
	// Not parallel: each row checks the 2.25 s bound over a 5.5 s hold.
	for _, status := range []string{"done", "todo"} {
		t.Run(status, func(t *testing.T) {
			f := newCloseAsksFixtureSettlingAfter(t, time.Hour)
			wantOpen := 0
			if status == "todo" {
				closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue,
					map[string]any{"status": "done"}, "alice")
				if closed.Code != http.StatusOK {
					t.Fatalf("close the issue: %d %s", closed.Code, closed.Body.String())
				}
				if open := readIssueDetail(t, f.handler, f.issue).OpenAsks; len(open) != 0 {
					t.Fatalf("open asks after the close = %d, want none", len(open))
				}
				wantOpen = len(f.open())
			}
			room := store.RoomKey(f.spec)
			got, samples := storetest.HoldPastTries(t, f.database, 0, storetest.HeldKey(room), func() *httptest.ResponseRecorder {
				return dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue,
					map[string]any{"status": status}, "alice")
			})
			samples.RequireOutside(t, room.Session)
			if got.Code != http.StatusOK {
				t.Fatalf("PATCH status %s after the hold: %d %s", status, got.Code, got.Body.String())
			}
			if open := readIssueDetail(t, f.handler, f.issue).OpenAsks; len(open) != wantOpen {
				t.Fatalf("open asks after status %s = %d, want %d", status, len(open), wantOpen)
			}
		})
	}
}

// readyHeldBlockedByOwner is a PATCH of blocked_by, a dependency write, behind the issue's owner,
// which its transaction locks after the dependency locks. The PATCH's transaction runs under
// docs.Service.WithPrepared (writeIssuePrepared), which waits for a busy legacy owner row on its
// document service's pool, so the handler shares its one connection with its document service
// (routeWriteAndDocs).
func readyHeldBlockedByOwner(t *testing.T) (lockedItemWrite, storetest.HeldWaitLock) {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "Blocked behind an owner", "A spec.\n")
	blocker := createSpecIssue(t, fixture.handler, "LOCK", "The separate prerequisite for this dependency.\n")
	write := fixture.routeWriteAndDocs(t, "the issue's blocked_by", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey,
			map[string]any{"blocked_by": []string{blocker.Key}}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("PATCH blocked_by after the hold: %d %s", answer.Code, answer.Body.String())
		}
	})
	return write, storetest.HeldOwner(store.IssueOwner(fixture.issueKey), store.OwnerHoldStatement)
}

// readyHeldRankOwner is a PATCH of rank behind the issue's owner, which its transaction locks,
// with the neighbour's, after the project's rank lock. Its handler shares its one connection with
// its document service, as readyHeldBlockedByOwner's does.
func readyHeldRankOwner(t *testing.T) (lockedItemWrite, storetest.HeldWaitLock) {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "Ranked behind an owner", "A spec.\n")
	neighbour := createSpecIssue(t, fixture.handler, "LOCK", "An adjacent card with unrelated work.\n")
	write := fixture.routeWriteAndDocs(t, "the issue's rank", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey,
			map[string]any{"rank": map[string]any{"after": neighbour.Key}}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("PATCH rank after the hold: %d %s", answer.Code, answer.Body.String())
		}
	})
	return write, storetest.HeldOwner(store.IssueOwner(fixture.issueKey), store.OwnerHashHoldStatement)
}

// readyHeldUnknownBlocker is a PATCH naming a blocker no issue holds, from a credential that names
// no project, behind the project's dependency lock: the hold holds it, and the write's own read
// under it refuses the key as it does with no hold, rolling back what it wrote under the key, so the
// issue's dependencies are what they were.
func readyHeldUnknownBlocker(t *testing.T) (lockedItemWrite, storetest.HeldWaitLock) {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "Blocked by nothing", "A spec.\n")
	before := readTestIssue(t, fixture.handler, fixture.issueKey).BlockedBy
	write := fixture.routeWrite(t, "no blocked_by", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey,
			map[string]any{"blocked_by": []string{"LOCK-999"}}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusBadRequest || refusalCode(answer.Body.Bytes()) != "BLOCKED_BY_INPUT" {
			t.Fatalf("PATCH of an unknown blocker after the hold: %d %s, want 400 BLOCKED_BY_INPUT", answer.Code, answer.Body.String())
		}
		if after := readTestIssue(t, fixture.handler, fixture.issueKey).BlockedBy; !slices.Equal(after, before) {
			t.Fatalf("the refused PATCH left %s blocked by %v, want %v: its write under the key was not rolled back", fixture.issueKey, after, before)
		}
	})
	// The PATCH writes under the dependency key before its blocker check refuses and rolls that write
	// back, so the identity check (Separate) applies, not Refusing's "writes nothing".
	return write, storetest.HeldKey(store.ProjectDependenciesKey("LOCK"))
}

// readyHeldCreateUnknownParent is a create under a parent no issue holds, behind the project's
// dependency lock: the hold holds it, and the create's own read under it refuses the parent as it
// does with no hold.
func readyHeldCreateUnknownParent(t *testing.T) (lockedItemWrite, storetest.HeldWaitLock) {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "A parent's sibling", "A spec.\n")
	write := fixture.routeWrite(t, "no child", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "LOCK", "title": "An orphan", "parent": "LOCK-999"}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusBadRequest || refusalCode(answer.Body.Bytes()) != "PARENT_INPUT" {
			t.Fatalf("create under an unknown parent after the hold: %d %s, want 400 PARENT_INPUT", answer.Code, answer.Body.String())
		}
	})
	return write, storetest.HeldKey(store.ProjectDependenciesKey("LOCK")).Refusing()
}

// readyHeldCreateParent creates a child of a real issue after its dependency-lock wait.
func readyHeldCreateParent(t *testing.T) (lockedItemWrite, storetest.HeldWaitLock) {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "The parent of a held child", "A spec.\n")
	write := fixture.routeWrite(t, "the child", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "LOCK", "title": "A child created after the dependency wait", "parent": fixture.issueKey}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusCreated {
			t.Fatalf("create under a parent after the hold: %d %s", answer.Code, answer.Body.String())
		}
	})
	return write, storetest.HeldKey(store.ProjectDependenciesKey("LOCK"))
}

// These rows hold the actual producers' rank and dependency keys, not their owner keys.
func readyHeldPatchRankKey(t *testing.T) (lockedItemWrite, storetest.HeldWaitLock) {
	write, _ := readyHeldRankOwner(t)
	return write, storetest.HeldKey(store.IssueRankKey("LOCK"))
}

func readyHeldPatchProjectDependencies(t *testing.T) (lockedItemWrite, storetest.HeldWaitLock) {
	write, _ := readyHeldBlockedByOwner(t)
	return write, storetest.HeldKey(store.ProjectDependenciesKey("LOCK"))
}

func readyHeldPatchDeploymentDependencies(t *testing.T) (lockedItemWrite, storetest.HeldWaitLock) {
	write, _ := readyHeldBlockedByOwner(t)
	return write, storetest.HeldKey(store.DeploymentDependenciesKey())
}

func readyHeldCreateRank(t *testing.T) (lockedItemWrite, storetest.HeldWaitLock) {
	write, _ := readyHeldCreateParent(t)
	// A retried create updates the project number before its rank try. The new issue's insert
	// is the write protected by the rank key.
	return write, storetest.HeldKey(store.IssueRankKey("LOCK")).Writing("issues")
}

func readyHeldCreateDeploymentDependencies(t *testing.T) (lockedItemWrite, storetest.HeldWaitLock) {
	write, _ := readyHeldCreateParent(t)
	return write, storetest.HeldKey(store.DeploymentDependenciesKey())
}
