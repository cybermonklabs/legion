package api

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestRoleHolderWritesRequireProvenDaemonSession(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		version, suffix string
	}{
		{"/api/v1", "role-holders"},
		{"/api/v2", "role-holder-set"},
		{"/api/v2", "role-holder-session-set"},
	} {
		for _, provenSessions := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/proven_sessions=%t", strings.TrimPrefix(route.version, "/api/"), route.suffix, provenSessions), func(t *testing.T) {
				handler, database, _, _ := newStepTestServer(t, testServerOptions{})
				issue := roleHolderIssue(t, handler)
				setDaemonWriteTestProvenSessions(t, handler, "ACME", provenSessions)
				path := route.version + "/issues/" + issue + "/" + route.suffix
				old := issueRoleHolderSetEntry{Role: "tester", Session: "old-tester"}
				next := issueRoleHolderSetEntry{Role: "reviewer", Session: "new-reviewer"}
				if route.suffix == "role-holder-session-set" {
					old.Claim, old.WorksStep = claimTokenOf(issue, old.Role), true
					next.Claim, next.WorksStep = claimTokenOf(issue, next.Role), true
				}
				body := func(holder issueRoleHolderSetEntry) map[string]any {
					return map[string]any{"actor": daemonSessionOf("ACME"), "holders": []issueRoleHolderSetEntry{holder}}
				}
				seed := body(old)
				replace := body(next)
				requireTaken(t, "proven seed", daemonStepRequest(t, handler, path, seed), http.StatusOK)
				readSession := func(t *testing.T) issueRoleHolderSet {
					t.Helper()
					got, found, err := readIssueRoleHolderSet(t.Context(), database.Pool, issue)
					if err != nil || !found {
						t.Fatalf("read by-session holders of %s: found=%t, %v", issue, found, err)
					}
					return got
				}
				events := func(t *testing.T) int64 {
					t.Helper()
					return countRows(t, database, `select count(*) from events where issue_key = $1`, issue)
				}
				assertStored := func(t *testing.T, want issueRoleHolderSetEntry) {
					t.Helper()
					requireStoredRoleHolders(t, readStoredRoleHolders(t, database, issue), []issueRoleHolder{{Role: want.Role, Session: want.Session}})
					got := readSession(t).Holders
					if len(got) != 1 || got[0].Role != want.Role || got[0].Session != want.Session ||
						got[0].Claim != want.Claim || got[0].WorksStep != want.WorksStep {
						t.Errorf("stored by-session holders = %+v, want %+v", got, want)
					} else if !got[0].daemonProven {
						t.Error("the broker-proven publication did not mark the stored holder")
					}
					requireNoRoleHolderMark(t, database, "ACME")
				}
				assertStored(t, old)
				beforeLegacy, beforeSession, beforeEvents := readStoredRoleHolders(t, database, issue), readSession(t), events(t)
				assertUnchanged := func(t *testing.T, legacy []storedRoleHolder, session issueRoleHolderSet, eventCount int64) {
					t.Helper()
					if got := readStoredRoleHolders(t, database, issue); !sameStoredRoleHolders(got, legacy) {
						t.Errorf("legacy holders changed: before %+v, after %+v", legacy, got)
					}
					if got := readSession(t); !reflect.DeepEqual(got, session) {
						t.Errorf("by-session holders changed: before %+v, after %+v", session, got)
					}
					requireNoRoleHolderMark(t, database, "ACME")
					if got := events(t); got != eventCount {
						t.Errorf("issue events = %d, want %d", got, eventCount)
					}
				}
				for _, attempt := range []struct {
					name string
					body map[string]any
				}{
					{"replay", seed},
					{"replace", replace},
				} {
					t.Run(attempt.name, func(t *testing.T) {
						response := sessionRequest(t, handler, http.MethodPut, path, attempt.body)
						code, reason := refusalOf(t, response)
						if response.Code != http.StatusForbidden || code != "ROLE_HOLDER_NOT_PROVEN" ||
							!strings.Contains(reason, "legion-daemon:ACME") ||
							!strings.Contains(reason, "does not prove") {
							t.Errorf("status=%d code=%q reason=%q, want 403 ROLE_HOLDER_NOT_PROVEN naming missing proof of legion-daemon:ACME",
								response.Code, code, reason)
						}
						assertUnchanged(t, beforeLegacy, beforeSession, beforeEvents)
					})
				}

				requireProvenAnswer := func(stage string) {
					t.Helper()
					answer := daemonStepRequest(t, handler, path, replace)
					requireTaken(t, stage, answer, http.StatusOK)
					if route.suffix == "role-holder-session-set" {
						got := decodeBody[issueRoleHolderSet](t, answer)
						want := readSession(t)
						for i := range want.Holders {
							// Publisher proof is stored, not returned in the API.
							want.Holders[i].daemonProven = false
						}
						if !reflect.DeepEqual(got, want) {
							t.Errorf("%s answered %+v, want stored by-session holders %+v", stage, got, want)
						}
						return
					}
					got := decodeBody[issueRoleHolders](t, answer)
					if got.Issue != issue || len(got.Holders) != 1 ||
						got.Holders[0].Role != next.Role || got.Holders[0].Session != next.Session {
						t.Errorf("%s answered %+v, want issue %s with holder %+v", stage, got, issue, next)
					}
				}
				requireProvenAnswer("proven replacement")
				assertStored(t, next)
				afterLegacy, afterSession, afterEvents := readStoredRoleHolders(t, database, issue), readSession(t), events(t)
				if afterEvents != beforeEvents+1 {
					t.Errorf("replacement left %d issue events, want %d", afterEvents, beforeEvents+1)
				}
				requireProvenAnswer("proven replay")
				assertUnchanged(t, afterLegacy, afterSession, afterEvents)

				if route.version == "/api/v2" {
					t.Run("replay of a historical unproven set", func(t *testing.T) {
						tag, err := database.Pool.Exec(t.Context(), `
							update issue_role_session_holders set daemon_proven = false
							where issue_key = $1 and session = $2`, issue, next.Session)
						if err != nil || tag.RowsAffected() != 1 {
							t.Fatalf("seed the historical unproven holder: rows=%d, err=%v", tag.RowsAffected(), err)
						}
						historical := readSession(t)
						requireRefused(t, sessionRequest(t, handler, http.MethodPut, path, replace),
							http.StatusForbidden, "ROLE_HOLDER_NOT_PROVEN")
						assertUnchanged(t, afterLegacy, historical, afterEvents)
					})
				}
			})
		}
	}
}
