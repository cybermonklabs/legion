package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var fixtureIssuePaths = []string{"/api/v1/issues/_test/create", "/api/v2/_test/issues/create"}

func fixtureIssueBody(project, title string) fixtureIssueInput {
	return fixtureIssueInput{Project: project, Title: title, Primary: fixtureIssuePrimary{
		ID: uuid.NewString(), CreatedBy: fixtureBob, CreatedAt: importTime(1, 0),
	}}
}

func requireFixtureIssue(t *testing.T, handler http.Handler, path string, input fixtureIssueInput) model.Issue {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the fixture issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

// The rejecting triggers observe the actual first node insertion and the artifact's insert,
// not a later projection. The primary's source creator/time deliberately differ from the issue's.
// Control: pass actor/createdAt rather than primaryActor/primaryCreatedAt to ArtifactNode, or
// generate the scaffold UUID instead of selecting primary.ID before RegisterPendingArtifact.
func TestFixtureIssueCreateSetsPrimaryProvenanceBeforeItsFirstWriteAndImports(t *testing.T) {
	t.Parallel()
	for _, path := range fixtureIssuePaths {
		t.Run(path, func(t *testing.T) {
			handler, database, _ := fixtureImportServer(t)
			createReferenceAPIProject(t, handler, "COPY")
			input := fixtureIssueBody("COPY", "A mapped primary with its own source provenance")
			seedExec(t, database, "the expected primary's first-write metadata", `
				create table test_fixture_primary (id uuid, ref_key text, creator jsonb, made_at timestamptz, inserted integer default 0)
			`)
			creator, err := json.Marshal(input.Primary.CreatedBy)
			if err != nil {
				t.Fatal(err)
			}
			seedExec(t, database, "the source primary metadata", `
				insert into test_fixture_primary (id, ref_key, creator, made_at) values ($1, 'COPY-1/spec', $2, $3)
			`, input.Primary.ID, creator, input.Primary.CreatedAt)
			seedExec(t, database, "the rejecting initial-node and artifact-row triggers", `
				create function test_fixture_primary_node() returns trigger language plpgsql as $$
				declare wanted test_fixture_primary%rowtype;
				begin
				  select * into strict wanted from test_fixture_primary;
				  if new.kind = 'artifact' and new.id = wanted.ref_key then
				    if new.made_by <> wanted.creator or new.made_at <> wanted.made_at
				       or new.project_key <> 'COPY'
				       or exists(select 1 from artifacts where id = wanted.id) then
				      raise exception 'the first primary node insertion did not carry source provenance before its row';
				    end if;
				    update test_fixture_primary set inserted = inserted + 1;
				  end if;
				  return new;
				end $$;
				create trigger test_fixture_primary_node after insert on graph_nodes
				  for each row execute function test_fixture_primary_node();
				create function test_fixture_primary_row() returns trigger language plpgsql as $$
				declare wanted test_fixture_primary%rowtype;
				begin
				  select * into strict wanted from test_fixture_primary;
				  if new.issue_key = 'COPY-1' and new.is_primary then
				    if new.id <> wanted.id or new.created_by <> wanted.creator or new.created_at <> wanted.made_at
				       or not exists(select 1 from graph_nodes where kind = 'artifact' and id = wanted.ref_key
				                     and made_by = wanted.creator and made_at = wanted.made_at) then
				      raise exception 'the first primary row did not carry the mapped identity and source provenance';
				    end if;
				  end if;
				  return new;
				end $$;
				create trigger zz_fixture_primary_row before insert on artifacts
				  for each row execute function test_fixture_primary_row()
			`)
			requireNodeBeforeRow(t, database, "issues", graphstore.KindIssue, "key")
			issue := requireFixtureIssue(t, handler, path, input)
			if issue.Key != "COPY-1" || issue.Project != "COPY" || issue.PrimaryArtifactID != input.Primary.ID || issue.LastSeq != 1 {
				t.Fatalf("created issue = %+v, want COPY-1 with mapped primary %s and one creation event", issue, input.Primary.ID)
			}
			if issue.CreatedBy == nil || !issue.CreatedBy.SameAs(fixtureAlice) || !issue.CreatedAt.After(input.Primary.CreatedAt) {
				t.Fatalf("issue provenance = %+v at %s, want alice at the ordinary creation clock", issue.CreatedBy, issue.CreatedAt)
			}
			created := eventOf(t, database, "issue.created", "issue_key", issue.Key)
			if actor := latestEventActor(t, database, issue.Key, "issue.created"); !reflect.DeepEqual(actor, *issue.CreatedBy) {
				t.Errorf("creation event actor = %+v, want issue actor %+v", actor, *issue.CreatedBy)
			}
			requireObjectNode(t, database, graphstore.KindIssue, issue.Key, graphstore.SupertagIssue, "COPY", nil, created)
			requireObjectNode(t, database, graphstore.KindArtifact, issue.Key+"/spec", graphstore.SupertagDocument, "COPY", nil, created)
			issueNode := readNode(t, handler, "dispatch://"+issue.Key)
			if !sameInstant(issueNode.MadeAt, &issue.CreatedAt) || !reflect.DeepEqual(actorNames(issueNode.MadeBy), []string{"user:alice"}) {
				t.Errorf("issue's consumer facts = %s, want its caller and ordinary clock", factsOf(issueNode))
			}
			scaffold := readDocument(t, handler, issue.PrimaryArtifactID)
			if !scaffold.CreatedBy.SameAs(input.Primary.CreatedBy) || !scaffold.CreatedAt.Equal(input.Primary.CreatedAt) ||
				!scaffold.Primary || scaffold.IssueKey == nil || *scaffold.IssueKey != issue.Key || scaffold.Project != "COPY" ||
				scaffold.Slug != "spec" || scaffold.Name != "spec.md" || scaffold.Kind != "doc" {
				t.Fatalf("scaffold = %+v, want an issue-owned spec with the source provenance", scaffold)
			}
			if len(scaffold.Versions) != 1 || scaffold.Versions[0].Number != 1 || documentMarkdown(t, handler, scaffold.ID) != "" {
				t.Fatalf("scaffold is not empty version 1: %+v", scaffold.Versions)
			}
			before := readNode(t, handler, "dispatch://"+issue.Key+"/spec")
			if !sameInstant(before.MadeAt, &input.Primary.CreatedAt) || !reflect.DeepEqual(actorNames(before.MadeBy), []string{"user:bob"}) ||
				before.Parent == nil || before.Parent.Kind != "issue" || before.Parent.ID != issue.Key {
				t.Fatalf("primary's consumer facts = %s, want bob at the historical time, owned by %s", factsOf(before), issue.Key)
			}

			text := storedSource(t, handler, "# Imported primary\n\nThe selected version keeps its source provenance.\n")
			versions := []fixtureImportVersion{
				unselectedText(2, 91, importTime(2, 0), fixtureBob),
				selectedText(7, text, importTime(3, 0), fixtureAlice, fixtureBob),
			}
			versions[1].Named, versions[1].Summary = true, new("Source checkpoint")
			imported := fixtureArtifact(issue.Key, "doc", "spec.md", "spec", versions...)
			imported.Artifact.ID, imported.Artifact.Primary = input.Primary.ID, true
			imported.Artifact.CreatedBy, imported.Artifact.CreatedAt = input.Primary.CreatedBy, input.Primary.CreatedAt
			wrong := imported
			wrong.Artifact.CreatedBy = fixtureAlice
			refusedMetadata := importFixture(t, handler, wrong)
			expectRefusal(t, "an import replacing the primary's provenance", refusedMetadata, http.StatusBadRequest, apicode.ArtifactInput.Name(), "first node insertion")
			if after := readDocument(t, handler, scaffold.ID); !reflect.DeepEqual(after, scaffold) {
				t.Fatalf("a refused provenance change altered the pristine scaffold: %+v", after)
			}
			receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, imported)
			if receipt.Artifact.ID != input.Primary.ID || receipt.Artifact.SourceID != imported.Artifact.SourceID || receipt.Artifact.RefKey != issue.Key+"/spec" {
				t.Errorf("import receipt = %+v, want the same mapped primary", receipt.Artifact)
			}
			requireVersionsAsImported(t, handler, input.Primary.ID, versions)
			requireVersionMarkdown(t, handler, input.Primary.ID, 7, text)
			// The unselected version keeps no body; its numbered reads name that absence.
			requireVersionRefused(t, handler, input.Primary.ID, 2, apicode.DocumentBodyAbsent, apicode.DocumentBodyAbsent)
			if len(receipt.Versions) != 2 || receipt.Versions[0].Body != "absent" ||
				receipt.Versions[1].SourceSHA256 == nil || *receipt.Versions[1].SourceSHA256 != fixtureDigest([]byte(text)) ||
				receipt.Versions[1].StoredSHA256 == nil || *receipt.Versions[1].StoredSHA256 != fixtureDigest([]byte(text)) {
				t.Errorf("primary version receipts = %+v, want the absent body and verified selected source/stored digests", receipt.Versions)
			}
			copied := readDocument(t, handler, input.Primary.ID)
			if !reflect.DeepEqual(copied.CreatedBy, scaffold.CreatedBy) || !copied.CreatedAt.Equal(scaffold.CreatedAt) {
				t.Errorf("import changed primary provenance: %+v at %s", copied.CreatedBy, copied.CreatedAt)
			}
			after := readNode(t, handler, "dispatch://"+issue.Key+"/spec")
			if !sameInstant(after.MadeAt, before.MadeAt) || !reflect.DeepEqual(after.MadeBy, before.MadeBy) || !reflect.DeepEqual(after.Parent, before.Parent) {
				t.Errorf("import moved primary creation/ownership facts from %s to %s", factsOf(before), factsOf(after))
			}
			var inserted int
			if err := database.Pool.QueryRow(t.Context(), `select inserted from test_fixture_primary`).Scan(&inserted); err != nil || inserted != 1 {
				t.Fatalf("initial primary node insertions = %d, err %v, want exactly one", inserted, err)
			}
			// Once the scaffold contains imported text, the same import must not replace it again.
			refused := importFixture(t, handler, imported)
			expectRefusal(t, "a second primary import", refused, http.StatusBadRequest, apicode.ArtifactInput.Name(), "pristine scaffold")
			requireVersionsAsImported(t, handler, input.Primary.ID, versions)
		})
	}
}

// Snapshots include seeded text/history and numbering as well as the existing creation roster.
func fixtureIssueState(t *testing.T, database *store.Store, project string) map[string]int64 {
	t.Helper()
	state := issueCreateRowCounts(t, database)
	var next, versions, updates int64
	if err := database.Pool.QueryRow(t.Context(), `
		select next_number, (select count(*) from artifact_versions), (select count(*) from doc_updates)
		from projects where key = $1
	`, project).Scan(&next, &versions, &updates); err != nil {
		t.Fatal(err)
	}
	state["next_number"], state["artifact_versions"], state["doc_updates"] = next, versions, updates
	return state
}

// Control: removing TestHook from the declaration mounts the path globally; removing
// RequireTestHooks from the handler lets malformed JSON win over the service-off refusal.
func TestFixtureIssueCreateKeepsBothHookSwitchesBeforeBodyParsing(t *testing.T) {
	t.Parallel()
	for _, switches := range []struct {
		name            string
		global, service bool
		code            string
	}{
		{"global off", false, true, ""},
		{"service off", true, false, apicode.TestHooksOff.Name()},
	} {
		t.Run(switches.name, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{testHooks: switches.global, documentTestHooks: switches.service, settle: time.Hour})
			createReferenceAPIProject(t, handler, "COPY")
			before := fixtureIssueState(t, database, "COPY")
			for _, path := range fixtureIssuePaths {
				request := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{"))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Dispatch-User", "alice")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != http.StatusNotFound || (switches.code != "" && !strings.Contains(response.Body.String(), switches.code)) ||
					(switches.code == "" && strings.Contains(response.Body.String(), apicode.TestHooksOff.Name())) {
					t.Fatalf("%s: status=%d body=%s, want 404 %q before JSON decoding", path, response.Code, response.Body.String(), switches.code)
				}
			}
			if after := fixtureIssueState(t, database, "COPY"); !reflect.DeepEqual(after, before) {
				t.Errorf("disabled hook changed state from %v to %v", before, after)
			}
		})
	}
}

// Control: dropping the UUID/provenance validation or either strict member check admits one of
// these requests, or reaches the writer under an invalid identity.
func TestFixtureIssueCreateRefusesInvalidMetadataAndUndeclaredTextWithoutWrites(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	createReferenceAPIProject(t, handler, "COPY")
	for _, row := range []struct {
		name   string
		change func(map[string]any)
		code   apicode.Code
	}{
		{"invalid id", func(body map[string]any) { body["primary"].(map[string]any)["id"] = "not-a-uuid" }, apicode.ArtifactInput},
		{"missing primary", func(body map[string]any) { delete(body, "primary") }, apicode.ArtifactInput},
		{"missing creator", func(body map[string]any) { delete(body["primary"].(map[string]any), "created_by") }, apicode.ArtifactInput},
		{"blank creator", func(body map[string]any) {
			body["primary"].(map[string]any)["created_by"] = map[string]any{"kind": "user", "id": " "}
		}, apicode.ArtifactInput},
		{"missing time", func(body map[string]any) { delete(body["primary"].(map[string]any), "created_at") }, apicode.ArtifactInput},
		{"invalid time", func(body map[string]any) { body["primary"].(map[string]any)["created_at"] = "yesterday" }, apicode.InvalidJSON},
		{"spec text", func(body map[string]any) { body["spec"] = ":::unknown\nUnverified text.\n:::\n" }, apicode.InvalidJSON},
		{"source text", func(body map[string]any) { body["source_markdown"] = "Unverified text." }, apicode.InvalidJSON},
		{"nested text", func(body map[string]any) { body["primary"].(map[string]any)["body"] = "Unverified text." }, apicode.InvalidJSON},
		{"nested actor member", func(body map[string]any) {
			body["primary"].(map[string]any)["created_by"].(map[string]any)["bogus"] = true
		}, apicode.InvalidJSON},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, path := range fixtureIssuePaths {
				input := fixtureIssueBody("COPY", "A refused metadata request")
				wire, err := json.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				var body map[string]any
				if err := json.Unmarshal(wire, &body); err != nil {
					t.Fatal(err)
				}
				row.change(body)
				before := fixtureIssueState(t, database, "COPY")
				response := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
				requireRefused(t, response, http.StatusBadRequest, row.code.Name())
				if after := fixtureIssueState(t, database, "COPY"); !reflect.DeepEqual(after, before) {
					t.Errorf("refusal changed state from %v to %v", before, after)
				}
			}
		})
	}
	// The same surface succeeds once all metadata and members are valid.
	requireFixtureIssue(t, handler, fixtureIssuePaths[0], fixtureIssueBody("COPY", "A valid mapped scaffold"))
}

// Control: remove the preflight collision read: the duplicate title reaches the near-copy gate
// and records its refusal instead of refusing the occupied identity without any write.
func TestFixtureIssueCreateRefusesACollidingIdentityWithoutChangingItsOwner(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	createReferenceAPIProject(t, handler, "TEST")
	existing := requireFixtureIssue(t, handler, fixtureIssuePaths[0], fixtureIssueBody("TEST", "The occupied empty primary"))
	original := readDocument(t, handler, existing.PrimaryArtifactID)
	for _, path := range fixtureIssuePaths {
		input := fixtureIssueBody("TEST", existing.Title)
		input.Primary.ID = existing.PrimaryArtifactID
		input.Primary.CreatedBy = fixtureAlice
		before := fixtureIssueState(t, database, "TEST")
		response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
		requireRefused(t, response, http.StatusBadRequest, apicode.ArtifactInput.Name())
		if after := fixtureIssueState(t, database, "TEST"); !reflect.DeepEqual(after, before) {
			t.Errorf("collision changed state from %v to %v", before, after)
		}
		if after := readDocument(t, handler, existing.PrimaryArtifactID); !reflect.DeepEqual(after, original) {
			t.Errorf("collision changed the existing primary from %+v to %+v", original, after)
		}
	}
}

// Control: removing OrdersAt admits an earlier statement at an address whose prior graph history
// remains. Refusal must precede SeedText, numbering and both initial object writes.
func TestFixtureIssueCreateRefusesAnUnorderableHistoricalClock(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	createReferenceAPIProject(t, handler, "COPY")
	seedExec(t, database, "a retained statement at the next primary address", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('artifact', 'COPY-1/spec', 'state', 'value', 'gone', $1, '{"kind":"user","id":"alice"}', 0, true)
	`, importTime(2, 0))
	before := fixtureIssueState(t, database, "COPY")
	for _, path := range fixtureIssuePaths {
		response := dispatchRequest(t, handler, http.MethodPost, path, fixtureIssueBody("COPY", "A historical graph ordering probe"), "alice")
		expectRefusal(t, "an unorderable primary creation", response, http.StatusBadRequest, apicode.ArtifactInput.Name(), "cannot order it")
		if after := fixtureIssueState(t, database, "COPY"); !reflect.DeepEqual(after, before) {
			t.Errorf("clock refusal changed state from %v to %v", before, after)
		}
	}
}

// Control: exposing primary metadata on createIssueInput, or overriding the shared actor/clock,
// changes the primary or issue facts observed here on an ordinary v1/v2 create.
func TestFixtureIssueCreateLeavesOrdinaryCreationWithoutMetadataOverrides(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	createReferenceAPIProject(t, handler, "COPY")
	for index, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		metadata := fixtureIssueBody("COPY", "Unused metadata")
		response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"project": "COPY", "title": fmt.Sprintf("Ordinary issue provenance control %d", index), "force": true,
			"primary": metadata.Primary,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("ordinary create: status=%d body=%s", response.Code, response.Body.String())
		}
		issue := decodeBody[model.Issue](t, response)
		primary := readDocument(t, handler, issue.PrimaryArtifactID)
		if issue.CreatedBy == nil || !issue.CreatedBy.SameAs(fixtureAlice) || !primary.CreatedBy.SameAs(*issue.CreatedBy) ||
			issue.PrimaryArtifactID == metadata.Primary.ID || !primary.CreatedAt.After(metadata.Primary.CreatedAt) ||
			documentMarkdown(t, handler, primary.ID) != "" || len(primary.Versions) != 1 {
			t.Errorf("ordinary create took fixture metadata: issue %+v primary %+v", issue, primary)
		}
	}
}

// The first-node provenance cannot be supplied at an address whose node already exists, even
// when no retained tuple constrains its clock.
// Control: dropping nodeTaken from createIssueFrom's collision refusal reuses the old provenance.
func TestFixtureIssueCreateRefusesAnExistingPrimaryNode(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	createReferenceAPIProject(t, handler, "COPY")
	seedExec(t, database, "a retained primary node without its artifact row", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ('artifact', 'COPY-1/spec', 'document', 'project', 'gone', '{}', $1,
		        '{"kind":"user","id":"alice"}', 0, 'COPY')
	`, importTime(2, 0))
	original := readDocumentNode(t, database, "COPY-1/spec")
	before := fixtureIssueState(t, database, "COPY")
	for _, path := range fixtureIssuePaths {
		input := fixtureIssueBody("COPY", "An occupied primary graph address")
		input.Primary.CreatedAt = importTime(3, 0)
		response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
		requireRefused(t, response, http.StatusBadRequest, apicode.ArtifactInput.Name())
		if after := fixtureIssueState(t, database, "COPY"); !reflect.DeepEqual(after, before) {
			t.Errorf("node collision changed state from %v to %v", before, after)
		}
		if after := readDocumentNode(t, database, "COPY-1/spec"); !reflect.DeepEqual(after, original) {
			t.Errorf("node collision changed the original node from %+v to %+v", original, after)
		}
	}
}

// The fixture primary's actor is source data, never the credential authorizing issue creation.
// Control: skipping refuseIssueCreateWithoutScope for the fixture seam admits the job token;
// classing the hook as deployment-wide refuses even a named token's own project.
func TestFixtureIssueCreateKeepsAuthenticationAndIssueScope(t *testing.T) {
	t.Parallel()
	for _, enforcement := range []bool{true, false} {
		t.Run(fmt.Sprintf("scope enforcement %t", enforcement), func(t *testing.T) {
			rig := newBrokerTokenRigOn(t, testServerOptions{
				testHooks: true, documentTestHooks: true, issueCreateScope: enforcement, settle: time.Hour,
			})
			seedProject(t, rig, brokerTestProject, "Fixture scope")
			caller := newBrokerCaller(t)
			const jobToken, allowedToken = "fixture-job-token", "fixture-authorized-token"
			rig.broker.Says(jobToken, liveJobNamedToken(caller.jkt))
			allowed := liveNamedToken(caller.jkt)
			if enforcement {
				allowed = personScopedTokenAnswer(caller.jkt)
			}
			rig.broker.Says(allowedToken, allowed)
			for _, path := range fixtureIssuePaths {
				input := fixtureIssueBody(brokerTestProject, "")
				input.Title = input.Primary.ID
				awaitBackgroundWrites(t, rig.served)
				before := fixtureIssueState(t, rig.database, brokerTestProject)
				anonymous := dispatchRequest(t, rig.handler, http.MethodPost, path, input, "")
				requireRefused(t, anonymous, http.StatusUnauthorized, apicode.NoIdentity.Name())
				if enforcement {
					refused := rig.serve(caller.presenting(t, http.MethodPost, path, jobToken, input))
					requireRefused(t, refused, http.StatusForbidden, apicode.IssueCreateScopeRequired.Name())
				}
				awaitBackgroundWrites(t, rig.served)
				if after := fixtureIssueState(t, rig.database, brokerTestProject); !reflect.DeepEqual(after, before) {
					t.Errorf("credential refusal changed state from %v to %v", before, after)
				}
				response := rig.serve(caller.presenting(t, http.MethodPost, path, allowedToken, input))
				if response.Code != http.StatusCreated {
					t.Fatalf("the authorized fixture create: status=%d body=%s", response.Code, response.Body.String())
				}
				issue := decodeBody[model.Issue](t, response)
				if issue.CreatedBy == nil || issue.CreatedBy.Kind != "session" || issue.CreatedBy.ID != brokerTestSession {
					t.Errorf("fixture issue actor = %+v, want the authenticated session %s", issue.CreatedBy, brokerTestSession)
				}
				primary := readDocument(t, rig.handler, issue.PrimaryArtifactID)
				if !primary.CreatedBy.SameAs(input.Primary.CreatedBy) || !primary.CreatedAt.Equal(input.Primary.CreatedAt) {
					t.Errorf("fixture primary lost its source provenance: %+v at %s", primary.CreatedBy, primary.CreatedAt)
				}
			}
		})
	}
}

// The source primary's actor must never be used as the bearer caller's session. The fixture
// surface takes the ordinary actor field and leaves its validation to requestWriter.
// Control: omit Actor when building createIssueInput, or substitute primary.CreatedBy for it.
func TestFixtureIssueCreateKeepsTheOrdinaryBearerActorContract(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	createReferenceAPIProject(t, handler, "COPY")
	for _, path := range fixtureIssuePaths {
		input := fixtureIssueBody("COPY", "")
		input.Title = input.Primary.ID
		before := fixtureIssueState(t, database, "COPY")
		missingActor := sessionRequest(t, handler, http.MethodPost, path, input)
		requireRefused(t, missingActor, http.StatusBadRequest, apicode.ActorKind.Name())
		if after := fixtureIssueState(t, database, "COPY"); !reflect.DeepEqual(after, before) {
			t.Errorf("a source creator supplied no caller, but changed state from %v to %v", before, after)
		}
		input.Actor = &model.Actor{Kind: "session", ID: "fixture-copy-session"}
		response := sessionRequest(t, handler, http.MethodPost, path, input)
		if response.Code != http.StatusCreated {
			t.Fatalf("create as the bearer session: status=%d body=%s", response.Code, response.Body.String())
		}
		issue := decodeBody[model.Issue](t, response)
		if issue.CreatedBy == nil || !issue.CreatedBy.SameAs(*input.Actor) || issue.CreatedBy.Proven {
			t.Errorf("fixture issue actor = %+v, want the ordinary unproven bearer session %+v", issue.CreatedBy, input.Actor)
		}
		primary := readDocument(t, handler, issue.PrimaryArtifactID)
		if !primary.CreatedBy.SameAs(input.Primary.CreatedBy) || !primary.CreatedAt.Equal(input.Primary.CreatedAt) {
			t.Errorf("the bearer session replaced primary source provenance with %+v at %s", primary.CreatedBy, primary.CreatedAt)
		}
	}
}
