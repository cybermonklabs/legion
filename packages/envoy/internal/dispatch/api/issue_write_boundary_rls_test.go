package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestIssueCycleRefusalsUseStoredProjects(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		for _, hidden := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/hidden=%t", version, hidden), func(t *testing.T) {
				database := storetest.Open(t)
				seedIssueWriteProjects(t, database)
				middle, project := "PUB-2", "PRIV"
				if !hidden {
					middle, project = "PRIV-2", "PUB"
				}
				seedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
				seedIssueWriteRow(t, database, middle, "PUB-1", "triage", "B", nil)
				seedIssueWriteRow(t, database, "PUB-3", middle, "triage", "C", nil)
				seedExec(t, database, "store the ancestor's actual project", `update issues set project_key = $2 where key = $1`, middle, project)
				mounted := newRLSServer(t, database, true, testServerOptions{})
				takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
				for _, person := range []string{"bob", "alice"} {
					response := issueWriteRequest(t, mounted, person, http.MethodPatch, "/api/"+version+"/issues/PUB-1", map[string]any{"parent": "PUB-3"})
					requireTaken(t, "refuse the complete ancestor cycle", response, http.StatusConflict)
					code, reason := refusalOf(t, response)
					wantCode, path := "ISSUE_CYCLE", "PUB-1 → PUB-3 → "+middle+" → PUB-1"
					if version == "v1" {
						wantCode = "PARENT_INPUT"
					}
					if hidden && person == "bob" {
						path = "PUB-1 → PUB-3 → PUB-1"
					}
					if code != wantCode || reason != "would create a cycle: "+path {
						t.Fatalf("cycle refusal = %d %s, want %s with path %s", response.Code, response.Body, wantCode, path)
					}
				}
				if countRows(t, database, `select count(*) from events where issue_key = 'PUB-1'`) != 0 {
					t.Fatal("refused cycle appended an issue event")
				}
			})
		}
	}
}

func TestIssueDerivedEventsUseStoredProjects(t *testing.T) {
	for _, operation := range []string{"status", "detach", "priority", "rank"} {
		for _, hidden := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/hidden=%t", operation, hidden), func(t *testing.T) {
				database := storetest.Open(t)
				seedIssueWriteProjects(t, database)
				related, project := "PUB-10", "PRIV"
				if !hidden {
					related, project = "PRIV-10", "PUB"
				}
				seedIssueWriteRow(t, database, "PUB-1", "", "triage", "z", new(1))
				seedIssueWriteRow(t, database, related, "", "triage", "M", nil)
				seedExec(t, database, "store the related issue's actual project", `update issues set project_key = $2 where key = $1`, related, project)
				body, eventType := map[string]any{}, "issue.updated"
				switch operation {
				case "status", "detach":
					seedExec(t, database, "attach the visible child", `update issues set parent_key = $1 where key = 'PUB-1'`, related)
					if operation == "status" {
						body["status"], eventType = "todo", contracts.DispatchChildStatus
					} else {
						body["parent"], eventType = nil, contracts.DispatchChildRemoved
					}
				case "priority":
					seedExec(t, database, "attach the inheriting descendant", `update issues set parent_key = 'PUB-1' where key = $1`, related)
					body["priority"] = 2
				case "rank":
					seedIssueWriteRow(t, database, "PUB-2", "", "triage", "M", nil)
					seedIssueWriteRow(t, database, "PUB-3", "", "triage", "T", nil)
					seedExec(t, database, "order the tied ranks", `update issues set created_at = '2026-01-01'::timestamptz + number * interval '1 second'`)
					body["rank"] = map[string]string{"after": "PUB-2"}
				}
				mounted := newRLSServer(t, database, true, testServerOptions{})
				takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
				published, stop := mounted.served.deps.Events.Subscribe()
				defer stop()
				response := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/v2/issues/PUB-1", body)
				requireTaken(t, "write with a stored-project mismatch", response, http.StatusOK)
				if hidden && strings.Contains(response.Body.String(), related) {
					t.Fatalf("write disclosed the hidden related issue: %s", response.Body)
				}
				var sequence, last int
				if err := database.Pool.QueryRow(t.Context(), `select e.seq, i.last_seq from events e join issues i on i.key = e.issue_key where e.issue_key = $1 and e.type = $2`, related, eventType).Scan(&sequence, &last); err != nil || sequence != 1 || last != 1 {
					t.Fatalf("derived event sequence = %d, owner sequence = %d: %v", sequence, last, err)
				}
				seen := false
				for {
					select {
					case event := <-published:
						seen = seen || event.IssueKey != nil && *event.IssueKey == related && event.Type == eventType
					default:
						if seen == hidden {
							t.Errorf("derived event published = %t, hidden = %t", seen, hidden)
						}
						goto drained
					}
				}
			drained:
				if operation == "priority" || operation == "rank" {
					var payload model.IssueEventPayload
					if err := database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = $1 and type = 'issue.updated'`, related).Scan(&payload); err != nil {
						t.Fatal(err)
					}
					if operation == "priority" && (payload.ResolvedPriority == nil || *payload.ResolvedPriority != 2 || !slices.Equal(payload.Ancestors, []string{"PUB-1"})) {
						t.Fatalf("derived priority event lost its value or ancestry: %+v", payload)
					}
					if operation == "rank" && (payload.Cause == nil || payload.Cause.Issue != "PUB-1" || !slices.Equal(payload.Changed, []string{"rank"})) {
						t.Fatalf("derived rank event lost its cause: %+v", payload)
					}
				}
			})
		}
	}
}

func TestP0ClearRefusalUsesTheSourcesStoredProject(t *testing.T) {
	for _, hidden := range []bool{true, false} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			parent, project := "PUB-10", "PRIV"
			if !hidden {
				parent, project = "PRIV-10", "PUB"
			}
			seedIssueWriteRow(t, database, parent, "", "triage", "A", new(0))
			seedIssueWriteRow(t, database, "PUB-1", parent, "triage", "B", new(1))
			seedExec(t, database, "store the priority source's actual project", `update issues set project_key = $2 where key = $1`, parent, project)
			mounted := newRLSServer(t, database, true, testServerOptions{})
			takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
			token := personalTokenOwnedBy(t, database, "bob", model.ScopePerson)
			before := readP0Issue(t, database, "PUB-1")
			response := mounted.serve(t, brokerRequest(t, http.MethodPatch, "/api/v2/issues/PUB-1", map[string]any{"priority": nil, "actor": sessionActor()}, "Bearer "+token, ""))
			requireP0Refusal(t, response)
			requireP0IssueKept(t, database, "PUB-1", before)
			if strings.Contains(response.Body.String(), parent) == hidden || hidden && !strings.Contains(response.Body.String(), "an ancestor") {
				t.Fatalf("P0 refusal used the source's prefix: %s", response.Body)
			}
		})
	}
}

func TestNeedsRemovalKeepsAuthorizedAndPublicControls(t *testing.T) {
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			seedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
			seedIssueWriteRow(t, database, "PRIV-10", "", "triage", "B", nil)
			seedExec(t, database, "hold a blocker for authorized removal", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-10')`)
			mounted := newRLSServer(t, database, true, testServerOptions{})
			if private {
				takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
			}
			writer := "bob"
			if private {
				writer = "alice"
			}
			for _, version := range []string{"v1", "v2"} {
				if version == "v2" {
					seedExec(t, database, "restore the authorized blocker", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-10')`)
				}
				before := issueBoundaryRevisionOf(t, database, "PUB-1")
				response := issueWriteRequest(t, mounted, writer, http.MethodPatch, "/api/"+version+"/issues/PUB-1", map[string]any{"needs_remove": []string{"PRIV-10"}})
				requireTaken(t, "remove an authorized blocker", response, http.StatusOK)
				requireBlockerChange(t, writer, decodeBody[blockerChangeAnswer](t, response), nil, nil, []string{"PRIV-10"})
				if countRows(t, database, `select count(*) from issue_links where issue_key = 'PUB-1'`) != 0 || issueBoundaryRevisionOf(t, database, "PUB-1").events != before.events+1 {
					t.Fatal("authorized removal failed to delete and record its link")
				}
			}
		})
	}
}

type issueBoundaryRevision struct {
	row    string
	events int
}

func issueBoundaryRevisionOf(t *testing.T, database *store.Store, key string) issueBoundaryRevision {
	t.Helper()
	var revision issueBoundaryRevision
	if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(i)::text, (select count(*) from events e where e.issue_key = i.key) from issues i where i.key = $1`, key).Scan(&revision.row, &revision.events); err != nil {
		t.Fatal(err)
	}
	return revision
}

func TestHiddenNeedsRemovalsMatchMissingTargets(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		for _, mixed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/mixed=%t", version, mixed), func(t *testing.T) {
				var twin blockerChangeAnswer
				var twinBody string
				var twinHeaders http.Header
				for _, target := range []string{"PRIV-10", "PRIV-999999"} {
					database := storetest.Open(t)
					seedIssueWriteProjects(t, database)
					seedIssueWriteRow(t, database, "PRIV-10", "", "triage", "A", nil)
					seedIssueWriteRow(t, database, "PUB-1", "PRIV-10", "triage", "B", nil)
					seedIssueWriteRow(t, database, "PUB-2", "", "triage", "C", nil)
					seedExec(t, database, "seed the twins' held blockers", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-10'), ('PUB-1', 'blocked_by', 'PUB-2')`)
					mounted := newRLSServer(t, database, true, testServerOptions{})
					takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
					before := issueBoundaryRevisionOf(t, database, "PUB-1")
					body := map[string]any{"needs_remove": []string{target}}
					wantLinks, wantRemoved, wantEvents := []string{"PUB-2"}, []string(nil), 0
					if mixed {
						body["needs_remove"], body["title"] = []string{target, "PUB-2"}, "A real visible edit"
						wantLinks, wantRemoved, wantEvents = nil, []string{"PUB-2"}, 1
					}
					response := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/"+version+"/issues/PUB-1", body)
					requireTaken(t, "ignore an unseen or missing removal", response, http.StatusOK)
					answer := decodeBody[blockerChangeAnswer](t, response)
					requireBlockerChange(t, target, answer, wantLinks, nil, wantRemoved)
					normalized := compatibilityAnswer(t, apiRoute{Method: http.MethodPatch, Pattern: "/api/" + version + "/issues/{key}"}, response)
					if target == "PRIV-10" {
						twinBody = normalized
					} else if normalized != twinBody {
						t.Fatalf("hidden and missing HTTP answers differ: %s, %s", twinBody, normalized)
					}
					if target == "PRIV-10" {
						twinHeaders = response.Header().Clone()
					} else {
						for _, header := range []string{"ETag", "Last-Modified", "Cache-Control", "WWW-Authenticate", "Content-Type"} {
							if !slices.Equal(twinHeaders.Values(header), response.Header().Values(header)) {
								t.Fatalf("hidden and missing %s headers differ: %v, %v", header, twinHeaders.Values(header), response.Header().Values(header))
							}
						}
					}
					after := issueBoundaryRevisionOf(t, database, "PUB-1")
					if after.events-before.events != wantEvents || !mixed && after != before {
						t.Fatalf("removal changed the wrong revision: before %+v, after %+v", before, after)
					}
					if countRows(t, database, `select count(*) from issue_links where issue_key = 'PUB-1' and target_key = 'PRIV-10'`) != 1 {
						t.Fatal("guessed removal deleted the hidden link")
					}
					if mixed {
						var payload model.IssueEventPayload
						if err := database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = 'PUB-1' and type = 'issue.updated'`).Scan(&payload); err != nil {
							t.Fatal(err)
						}
						if payload.Title != "A real visible edit" || !slices.Equal(payload.BlockedBy, []string{"PRIV-10"}) || !slices.Equal(payload.Ancestors, []string{"PRIV-10"}) {
							t.Fatalf("mixed edit lost full edges or ancestry: %+v", payload)
						}
					}
					if target == "PRIV-10" {
						twin = answer
					} else if answer.LastSeq != twin.LastSeq || !sameBlockerKeys(answer.BlockedBy, twin.BlockedBy) || string(answer.NeedsChange) != string(twin.NeedsChange) {
						t.Fatalf("hidden and missing twins differ: %+v, %+v", twin, answer)
					}
				}
			})
		}
	}
}

func TestHiddenNeedsRemovalsCannotMakeRoomPastTwenty(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			seedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
			seedIssueWriteRow(t, database, "PRIV-10", "", "triage", "B", nil)
			for number := 2; number <= 21; number++ {
				seedIssueWriteRow(t, database, fmt.Sprintf("PUB-%d", number), "", "triage", "C", nil)
			}
			seedExec(t, database, "hold twenty blockers including an unseen one", `insert into issue_links (issue_key, kind, target_key) select 'PUB-1', 'blocked_by', key from issues where key = 'PRIV-10' or project_key = 'PUB' and number between 2 and 20`)
			mounted := newRLSServer(t, database, true, testServerOptions{})
			takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
			before := issueBoundaryRevisionOf(t, database, "PUB-1")
			for _, target := range []string{"PRIV-10", "PRIV-999999"} {
				response := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/"+version+"/issues/PUB-1", map[string]any{"needs_add": []string{"PUB-21"}, "needs_remove": []string{target}})
				code, reason := refusalOf(t, response)
				if response.Code != http.StatusBadRequest || code != "BLOCKED_BY_INPUT" || reason != "blocked_by is 1 over the 20-item limit (21/20)" {
					t.Fatalf("hidden removal bypassed the limit: %d %s", response.Code, response.Body)
				}
				if after := issueBoundaryRevisionOf(t, database, "PUB-1"); after != before {
					t.Fatal("refused twenty-first link changed the issue or its events")
				}
			}
			valid := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/"+version+"/issues/PUB-1", map[string]any{"needs_add": []string{"PUB-21"}, "needs_remove": []string{"PUB-2", "PRIV-10"}})
			requireTaken(t, "replace a visible blocker at the limit", valid, http.StatusOK)
			if countRows(t, database, `select count(*) from issue_links where issue_key = 'PUB-1'`) != 20 || countRows(t, database, `select count(*) from issue_links where issue_key = 'PUB-1' and target_key = 'PRIV-10'`) != 1 {
				t.Fatal("visible replacement did not retain exactly twenty blockers and the hidden link")
			}
			full := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/"+version+"/issues/PUB-1", map[string]any{"blocked_by": []string{}})
			requireTaken(t, "full replacement retains its existing semantics", full, http.StatusOK)
			if countRows(t, database, `select count(*) from issue_links where issue_key = 'PUB-1'`) != 0 {
				t.Fatal("full-list replacement failed to clear stored links")
			}
		})
	}
}

func TestListedIssuePrechecksUseOnlyTheAdmittedWriteViewer(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{parentStatusRuleProjects: []string{privateTestProject}, settle: time.Hour})
			seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
			root := rig.issue(t, privateTestProject, "Listed Legion parent", map[string]any{"labels": []string{"legion"}})
			key := rig.issue(t, privateTestProject, "Listed child with pending work", map[string]any{"parent": root, "spec": "Context\n"})
			read := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+key, nil)
			issue := decodeBody[model.Issue](t, read)
			if _, err := replaceDocumentText(rig.database, rig.deps.Docs, issue.PrimaryArtifactID, "Context\n\n:::ask{#listed-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n", model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
				t.Fatal(err)
			}
			repo := "o/" + strings.Repeat("r", 36)
			own := repoLabelPrefix + repo
			seedExec(t, rig.database, "retain the import's own long repository label", `update issues set labels = $2 where key = $1`, key, []string{own, "before"})
			seedExec(t, rig.database, "retain the matching imported issue link", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, key, "https://github.com/"+repo+"/issues/1")
			rig.makePrivate(t)
			token := rig.namingTokenOf(unlistedPerson)
			before := issueBoundaryRevisionOf(t, rig.database, key)
			versions := uploadedVersionCount(t, rig.database, issue.PrimaryArtifactID)
			refused := rig.send(t, token, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{"status": "done", "actor": model.Actor{Kind: "session", ID: brokerTestSession}})
			requireChildStatusRefusal(t, refused, "STATUS_WRITE_NOT_PERMITTED", "done")
			if after := issueBoundaryRevisionOf(t, rig.database, key); after != before || uploadedVersionCount(t, rig.database, issue.PrimaryArtifactID) != versions {
				t.Fatal("refused listed close settled the document or changed the issue")
			}
			replacement := []string{own, "after"}
			accepted := rig.send(t, token, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{"labels": replacement, "actor": model.Actor{Kind: "session", ID: brokerTestSession}})
			requireTaken(t, "retain the admitted issue's own long repo label", accepted, http.StatusOK)
			if got := decodeBody[model.Issue](t, accepted).Labels; !slices.Equal(got, replacement) {
				t.Fatalf("replacement labels = %v, want %v", got, replacement)
			}
			invalid := rig.send(t, token, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{"labels": []string{own, strings.Repeat("x", 41)}, "actor": model.Actor{Kind: "session", ID: brokerTestSession}})
			requireRefused(t, invalid, http.StatusBadRequest, "LABELS_INPUT")
			requireTaken(t, "admitted write does not widen an ordinary read", rig.send(t, token, http.MethodGet, "/api/v1/issues/"+key, nil), http.StatusNotFound)
		})
		t.Run(version+"/p0-precheck", func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
			seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
			parent := rig.issue(t, privateTestProject, "Listed priority source", map[string]any{"priority": 0})
			key := rig.issue(t, privateTestProject, "Listed priority child", map[string]any{"parent": parent, "priority": 1, "spec": "Context\n"})
			read := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+key, nil)
			issue := decodeBody[model.Issue](t, read)
			if _, err := replaceDocumentText(rig.database, rig.deps.Docs, issue.PrimaryArtifactID, "Context\n\n:::ask{#listed-p0 urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n", model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
				t.Fatal(err)
			}
			rig.makePrivate(t)
			token := rig.namingTokenOf(unlistedPerson)
			before := issueBoundaryRevisionOf(t, rig.database, key)
			versions := uploadedVersionCount(t, rig.database, issue.PrimaryArtifactID)
			response := rig.send(t, token, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{"status": "done", "priority": nil, "actor": model.Actor{Kind: "session", ID: brokerTestSession}})
			requireP0Refusal(t, response)
			if after := issueBoundaryRevisionOf(t, rig.database, key); after != before || uploadedVersionCount(t, rig.database, issue.PrimaryArtifactID) != versions {
				t.Fatal("refused listed P0 close settled the document or changed the issue")
			}
			requireTaken(t, "P0 precheck does not widen an ordinary read", rig.send(t, token, http.MethodGet, "/api/v1/issues/"+key, nil), http.StatusNotFound)
		})
	}
}

func TestListedNeedsRemovalUsesItsAdmittedProject(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
			target := rig.issue(t, privateTestProject, "A listed blocker", nil)
			key := rig.issue(t, privateTestProject, "Its listed blocked issue", map[string]any{"blocked_by": []string{target}})
			rig.makePrivate(t)
			token := rig.namingTokenOf(unlistedPerson)
			response := rig.send(t, token, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{
				"needs_remove": []string{target}, "actor": model.Actor{Kind: "session", ID: brokerTestSession},
			})
			requireTaken(t, "remove the blocker through the admitted write", response, http.StatusOK)
			requireBlockerChange(t, "listed-project removal", decodeBody[blockerChangeAnswer](t, response), nil, nil, []string{target})
			if countRows(t, rig.database, `select count(*) from issue_links where issue_key = $1`, key) != 0 {
				t.Fatal("admitted removal retained its authorized blocker")
			}
			requireTaken(t, "removal admission does not widen ordinary reads", rig.send(t, token, http.MethodGet, "/api/v1/issues/"+target, nil), http.StatusNotFound)
		})
	}
}

func TestListedAskCreateChecksItsAdmittedProject(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
			key := rig.issue(t, privateTestProject, "A listed issue", nil)
			rig.makePrivate(t)
			token := rig.namingTokenOf(unlistedPerson)
			response := rig.send(t, token, http.MethodPost, "/api/"+version+"/issues/"+key+"/asks", map[string]any{
				"question": "Which harbor light fails first?", "options": []map[string]any{{"label": "North"}, {"label": "South"}},
				"actor": model.Actor{Kind: "session", ID: brokerTestSession},
			})
			requireTaken(t, "ask on the admitted issue", response, http.StatusCreated)
			got := decodeBody[struct {
				Advice struct {
					Suggestions displaymodel.Suggestions `json:"suggestions"`
				} `json:"advice"`
			}](t, response).Advice.Suggestions
			if got.Outcome != relatedNone {
				t.Fatalf("the admitted ask's related check = %+v, want %s", got, relatedNone)
			}
			requireTaken(t, "ask admission does not widen ordinary reads", rig.send(t, token, http.MethodGet, "/api/v1/issues/"+key, nil), http.StatusNotFound)
		})
	}
}
