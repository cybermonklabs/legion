//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func pointerSpec(t *testing.T, handler http.Handler) (model.Issue, string) {
	t.Helper()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", ":::requirement{#r1}\nA requirement.\n:::\n\n"+
		":::callout{#k1 kind=\"note\" title=\"\"}\nA callout.\n:::\n\nA paragraph.\n")
	for text, id := range testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID) {
		if strings.TrimSpace(text) == "A paragraph." {
			return issue, id
		}
	}
	t.Fatal("GET …/blocks lists no block for the spec's own paragraph")
	return model.Issue{}, ""
}

func claimMarkdown(id, serves string) string {
	return ":::claim{#" + id + " serves=\"" + serves + "\"}\nIt holds.\n:::\n"
}

func uploadChecks(t *testing.T, handler http.Handler, issueKey, content string) *httptest.ResponseRecorder {
	t.Helper()
	owner := "/api/v1/issues/" + issueKey + "/artifacts"
	return apitest.DispatchRequest(t, handler, http.MethodPost, owner, map[string]any{
		"name": "checks.md", "content": content,
		"precondition": apitest.UploadBaseNamed(t, handler, owner, "checks.md"),
	}, "alice")
}

type checksState struct {
	ID       string
	Versions int
	Links    []blockRefRow
}

func readChecks(t *testing.T, database *store.Store, issueKey string) checksState {
	t.Helper()
	var state checksState
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select id::text from artifacts where issue_key = $1 and slug = 'checks-md'), '')
	`, issueKey).Scan(&state.ID); err != nil {
		t.Fatalf("read checks.md: %v", err)
	}
	if state.ID == "" {
		return state
	}
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, state.ID).Scan(&state.Versions); err != nil {
		t.Fatalf("count the versions of checks.md: %v", err)
	}
	state.Links = readBlockRefs(t, database, state.ID)
	return state
}

func testAWriteRefusesABlockPointerToADisallowedType(t *testing.T) {
	handler, database := testserver.BlockIndexHandler(t)
	issue, paragraph := pointerSpec(t, handler)
	spec := "dispatch://" + issue.Key + "/spec"
	checks := "dispatch://" + issue.Key + "/artifact/checks-md"

	apitest.RequireRefused(t, uploadChecks(t, handler, issue.Key, claimMarkdown("c1", spec+"#b-"+paragraph)), http.StatusBadRequest,
		"INVALID_MARKDOWN", `"serves"`, spec+"#b-"+paragraph, `"paragraph"`, "requirement")
	apitest.RequireRefused(t, uploadChecks(t, handler, issue.Key, claimMarkdown("c1", spec+"#b-k1")), http.StatusBadRequest,
		"INVALID_MARKDOWN", `"serves"`, spec+"#b-k1", `"callout"`, "requirement")
	if state := readChecks(t, database, issue.Key); state.ID != "" {
		t.Fatalf("refused uploads left checks.md %+v, want no document", state)
	}

	apitest.RequireRefused(t, uploadChecks(t, handler, issue.Key, claimMarkdown("c1", spec+"#b-nowhere")), http.StatusBadRequest,
		"INVALID_MARKDOWN", `"serves"`, spec+"#b-nowhere", "no document holds")
	if state := readChecks(t, database, issue.Key); state.ID != "" {
		t.Fatalf("the refused upload left checks.md %+v, want no document", state)
	}

	if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", spec+"#b-r1")); response.Code != http.StatusCreated {
		t.Fatalf("a pointer to the spec's requirement: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	saved := readChecks(t, database, issue.Key)
	if saved.ID == "" || saved.Versions == 0 {
		t.Fatalf("checks.md after the accepted upload = %+v, want a version", saved)
	}

	apitest.RequireRefused(t, uploadChecks(t, handler, issue.Key, claimMarkdown("c1", spec+"#b-"+paragraph)), http.StatusBadRequest,
		"INVALID_MARKDOWN", `"serves"`, `"paragraph"`, "requirement")
	inserted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+saved.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": claimMarkdown("c2", spec+"#b-k1")}},
	}, "alice")
	apitest.RequireRefused(t, inserted, http.StatusBadRequest, "INVALID_OP", `field "attributes"`, `"serves"`, `"callout"`, "requirement")
	if after := readChecks(t, database, issue.Key); !reflect.DeepEqual(after, saved) {
		t.Fatalf("checks.md after refused writes = %+v, want %+v unchanged", after, saved)
	}

	if response := uploadChecks(t, handler, issue.Key, ":::requirement{#r2}\nOurs.\n:::\n\n"+claimMarkdown("c1", checks+"#b-r2")); response.Code != http.StatusCreated {
		t.Fatalf("a pointer to a requirement the same upload adds: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	saved = readChecks(t, database, issue.Key)
	apitest.RequireRefused(t,
		uploadChecks(t, handler, issue.Key, ":::callout{#k2 kind=\"note\" title=\"\"}\nOurs.\n:::\n\n"+claimMarkdown("c1", checks+"#b-k2")),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, checks+"#b-k2", `"callout"`, "requirement")
	apitest.RequireRefused(t,
		uploadChecks(t, handler, issue.Key, ":::callout{#r2 kind=\"note\" title=\"\"}\nOurs.\n:::\n\n"+claimMarkdown("c3", checks+"#b-r2")),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, checks+"#b-r2", `"callout"`, "requirement")
	if after := readChecks(t, database, issue.Key); !reflect.DeepEqual(after, saved) {
		t.Fatalf("checks.md after refused same-document writes = %+v, want %+v unchanged", after, saved)
	}
}

func testANewDocumentIsRefusedAPointerToItsOwnDisallowedBlock(t *testing.T) {
	handler, database := testserver.BlockIndexHandler(t)
	issue, _ := pointerSpec(t, handler)
	checks := "dispatch://" + issue.Key + "/artifact/checks-md"

	apitest.RequireRefused(t,
		uploadChecks(t, handler, issue.Key, ":::callout{#k2 kind=\"note\" title=\"\"}\nOurs.\n:::\n\n"+claimMarkdown("c1", checks+"#b-k2")),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, checks+"#b-k2", `"callout"`, "requirement")
	if state := readChecks(t, database, issue.Key); state.ID != "" {
		t.Fatalf("the refused upload left checks.md %+v, want no document", state)
	}
	if response := uploadChecks(t, handler, issue.Key, ":::requirement{#r2}\nOurs.\n:::\n\n"+claimMarkdown("c1", checks+"#b-r2")); response.Code != http.StatusCreated {
		t.Fatalf("a pointer to a requirement the same new document adds: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
}

func testAnUnchangedPointerIsNotRefusedWhenItsTargetIsRetyped(t *testing.T) {
	handler, _ := testserver.BlockIndexHandler(t)
	issue, _ := pointerSpec(t, handler)
	r1 := "dispatch://" + issue.Key + "/spec#b-r1"
	if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", r1)); response.Code != http.StatusCreated {
		t.Fatalf("a pointer to a requirement: status=%d body=%s, want 201", response.Code, response.Body.String())
	}

	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "retype", "block": "r1", "type": "callout"}})
	testserver.EditIssueDocument(t, handler, issue.Key, "checks-md", []map[string]any{{"op": "insert", "after": "end", "markdown": "More.\n"}})
	if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", r1)+"\nReworded.\n"); response.Code != http.StatusCreated {
		t.Fatalf("a replacement keeping the pointer: status=%d body=%s, want 201", response.Code, response.Body.String())
	}

	inserted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/checks-md/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": claimMarkdown("c2", r1)}},
	}, "alice")
	apitest.RequireRefused(t, inserted, http.StatusBadRequest, "INVALID_OP", `"serves"`, `"callout"`, "requirement")
}

func testARebuildFromMarkdownRefusesABlockPointerToADisallowedType(t *testing.T) {
	handler, database, broken := testserver.NewBrokenTestServer(t)
	issue, _ := pointerSpec(t, handler)
	if response := uploadChecks(t, handler, issue.Key, "Before.\n"); response.Code != http.StatusCreated {
		t.Fatalf("upload checks.md: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	saved := readChecks(t, database, issue.Key)
	rebuild := func(markdown string) *httptest.ResponseRecorder {
		broken.FailNextLoad(saved.ID)
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+saved.ID+"/rebuilds", map[string]any{"markdown": markdown}, "alice")
	}

	k1 := "dispatch://" + issue.Key + "/spec#b-k1"
	apitest.RequireRefused(t, rebuild(claimMarkdown("c1", k1)), http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, k1, `"callout"`, "requirement")
	if after := readChecks(t, database, issue.Key); !reflect.DeepEqual(after, saved) {
		t.Fatalf("checks.md after a refused rebuild = %+v, want %+v unchanged", after, saved)
	}

	if rebuilt := rebuild(claimMarkdown("c1", "dispatch://"+issue.Key+"/spec#b-r1")); rebuilt.Code != http.StatusOK {
		t.Fatalf("a rebuild pointing at a requirement: status=%d body=%s, want 200", rebuilt.Code, rebuilt.Body.String())
	}
}

func testAWriteRefusesABlockPointerOutsideItsIssueOrDocument(t *testing.T) {
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	requirement := ":::requirement{#r1}\nA requirement.\n:::\n"
	root := apitest.CreateSpecIssue(t, handler, "CORE", requirement)
	middle := apitest.CreateChildIssue(t, handler, "CORE", root.Key, requirement)
	issue := apitest.CreateChildIssue(t, handler, "CORE", middle.Key, requirement+"\n:::plan_task{#t9}\nTheirs.\n:::\n")
	sibling := apitest.CreateChildIssue(t, handler, "CORE", middle.Key, requirement)
	checks := "dispatch://" + issue.Key + "/artifact/checks-md"

	for _, key := range []string{issue.Key, middle.Key, root.Key} {
		if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", "dispatch://"+key+"/spec#b-r1")); response.Code != http.StatusCreated {
			t.Fatalf("a pointer at the requirement of %s: status=%d body=%s, want 201", key, response.Code, response.Body.String())
		}
	}
	saved := readChecks(t, database, issue.Key)

	siblingR1 := "dispatch://" + sibling.Key + "/spec#b-r1"
	apitest.RequireRefused(t, uploadChecks(t, handler, issue.Key, claimMarkdown("c1", siblingR1)), http.StatusBadRequest,
		"INVALID_MARKDOWN", `"serves"`, siblingR1, sibling.Key, issue.Key)
	theirTask := "dispatch://" + issue.Key + "/spec#b-t9"
	ourTask := ":::plan_task{#t1}\nOurs.\n:::\n"
	apitest.RequireRefused(t,
		uploadChecks(t, handler, issue.Key, ourTask+"\n:::plan_task{#t2 needs=\""+theirTask+"\"}\nAfter theirs.\n:::\n"),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"needs"`, theirTask, "its own document")
	if after := readChecks(t, database, issue.Key); !reflect.DeepEqual(after, saved) {
		t.Fatalf("checks.md after refused writes = %+v, want %+v unchanged", after, saved)
	}

	if response := uploadChecks(t, handler, issue.Key, ourTask+"\n:::plan_task{#t2 needs=\""+checks+"#b-t1\"}\nAfter ours.\n:::\n"); response.Code != http.StatusCreated {
		t.Fatalf("a needs naming a plan task of the same document: status=%d body=%s, want 201", response.Code, response.Body.String())
	}

	handbook := testserver.CreateProjectDocument(t, handler, "CORE", "handbook.md", requirement)
	notes := testserver.CreateProjectDocument(t, handler, "CORE", "notes.md", "Before.\n")
	handbookR1 := "dispatch://CORE/artifact/" + handbook.Slug + "#b-r1"
	outside := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+notes.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": claimMarkdown("c1", handbookR1)}},
	}, "alice")
	apitest.RequireRefused(t, outside, http.StatusBadRequest,
		"INVALID_OP", `field "attributes"`, `"serves"`, handbookR1, "a block of itself")
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+handbook.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": claimMarkdown("c1", handbookR1)}},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("a project document pointing at a requirement of its own: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

// An issue created in one request seeds its spec inside the transaction that creates the issue,
// so neither the spec's artifacts row nor the issue's own row is readable while the seed runs:
// the pointer the spec introduces is held to the address the ledger carries - the spec's key,
// the issue, the parent the create already holds, and the issues above that parent, walked from
// it (refs.IssueAncestors) since no read of the transaction can see the issue's own row. A plan
// task serving a requirement of the parent's spec is created, and so is one serving a
// requirement of the grandparent's, each edge in the block index afterwards. The refusals that
// do not turn on the issue still stand: the same seeded shape pointing at a block no document
// holds is refused, as is one pointing at a requirement of an issue outside the new issue's own
// chain, which the walk above the parent must not reach. The shipped types carry this test, a
// plan task's `serves` pointing at requirements, so it swaps no schema.
func TestASeededSpecPointsIntoItsParentsSpec(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	requirement := ":::requirement{#r1}\nA requirement.\n:::\n"
	root := apitest.CreateSpecIssue(t, handler, "CORE", requirement)
	middle := apitest.CreateChildIssue(t, handler, "CORE", root.Key, "Nothing of its own.\n")
	outside := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "CORE", "title": "Telemetry retention windows", "spec": requirement,
	}))
	seed := func(title, parent, serves string) *httptest.ResponseRecorder {
		return apitest.CreateIssueRequest(t, handler, map[string]any{
			"project": "CORE", "title": title, "parent": parent,
			"spec": ":::plan_task{#t1 serves=\"" + serves + "\"}\nServe it.\n:::\n",
		})
	}
	requireSeededServes := func(t *testing.T, created *httptest.ResponseRecorder, target string) {
		t.Helper()
		if created.Code != http.StatusCreated {
			t.Fatalf("a seeded spec pointing at %s: status=%d body=%s, want 201", target, created.Code, created.Body.String())
		}
		issue := apitest.DecodeBody[model.Issue](t, created)
		rows := readBlockRefs(t, database, issue.PrimaryArtifactID)
		for _, row := range rows {
			if row.BlockID == "t1" && row.Kind == "serves" && row.ToID == target {
				return
			}
		}
		t.Fatalf("block_refs of the seeded spec = %#v, want t1's serves edge at %s", rows, target)
	}
	rootR1 := "dispatch://" + root.Key + "/spec#b-r1"

	t.Run("a requirement of its parent's spec", func(t *testing.T) {
		requireSeededServes(t, seed("A seeded child spec pointing into its parent", root.Key, rootR1), root.Key+"/spec#r1")
	})

	t.Run("a requirement of its grandparent's spec", func(t *testing.T) {
		requireSeededServes(t, seed("Grandchild plan serving the oldest requirement", middle.Key, rootR1), root.Key+"/spec#r1")
	})

	t.Run("a block no document holds", func(t *testing.T) {
		nowhere := "dispatch://" + root.Key + "/spec#b-nope"
		apitest.RequireRefused(t,
			seed("Zeta omega lambda sigma phantom", root.Key, nowhere),
			http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, nowhere, "no document holds")
	})

	t.Run("a requirement of an issue outside its own chain", func(t *testing.T) {
		outsideR1 := "dispatch://" + outside.Key + "/spec#b-r1"
		apitest.RequireRefused(t,
			seed("Rainfall gauge calibration backlog", middle.Key, outsideR1),
			http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, outsideR1, outside.Key, "or of an issue above it")
	})
}

// A check points only at blocks that its writer may read. A target that they may not read is refused as a block that
// no document holds, also where its type is wrong or its issue stands above their own, and a pointer at it that the
// document holds already stays while they edit beside it.
func TestACheckPointsOnlyAtBlocksThatItsWriterMayRead(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "OPEN")
	apitest.CreateReferenceAPIProject(t, handler, "HIDE")
	const spec = ":::requirement{#r1}\nA requirement.\n:::\n\n:::callout{#k1 kind=\"note\" title=\"\"}\nA callout.\n:::\n"
	above := apitest.CreateSpecIssue(t, handler, "HIDE", spec)
	apart := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "HIDE", "title": "Rainfall gauge calibration", "spec": spec, "force": true,
	}))
	issue := apitest.CreateChildIssue(t, handler, "OPEN", above.Key, "# Scope\n")
	requirementAbove := "dispatch://" + above.Key + "/spec#b-r1"
	standing := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "standing.md",
		apitest.CheckServing("c1", requirementAbove)).Artifact.ID

	requireTargetsHidden := func(writer string) {
		t.Helper()
		var missing string
		for _, target := range []string{
			"dispatch://" + issue.Key + "/spec#b-absent",
			"dispatch://" + apart.Key + "/spec#b-r1",
			"dispatch://" + apart.Key + "/spec#b-k1",
			requirementAbove,
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts",
				map[string]any{"name": "checks.md", "content": apitest.CheckServing("c1", target)}, writer)
			apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, target, "which no document holds")
			answer := strings.ReplaceAll(response.Body.String(), target, "<target>")
			if missing == "" {
				missing = answer
			} else if answer != missing {
				t.Errorf("%s's check serving %s is answered %s, want the answer for a block that does not exist, %s", writer, target, answer, missing)
			}
		}
		apitest.WantStatus(t, writer+"'s note beside the check that serves "+requirementAbove,
			apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+standing+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A note by " + writer + "."}},
			}, writer), http.StatusOK)
	}

	testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", "OPEN")
	requireTargetsHidden(apitest.AccessRestricted)
	testserver.MakeProjectPrivate(t, database, deps, "HIDE")
	requireTargetsHidden("bob")
}

func testABrowserWritePointingAtAMissingBlockIsSavedAndUnresolved(t *testing.T) {
	settles := clocktest.New(time.Now())
	documents, handler, database := browserDocumentServiceOn(t, settles)
	issue, _ := pointerSpec(t, handler)
	if response := uploadChecks(t, handler, issue.Key, "Before.\n"); response.Code != http.StatusCreated {
		t.Fatalf("upload checks.md: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	checks := readChecks(t, database, issue.Key)
	missing := "dispatch://" + issue.Key + "/spec#b-nowhere"

	apitest.WriteBrowserDocument(t, documents, checks.ID, claimMarkdown("c1", missing))
	var owed bool
	if err := database.Pool.QueryRow(context.Background(), `select exists(select 1 from doc_settlements_pending where artifact_id = $1)`, checks.ID).Scan(&owed); err != nil {
		t.Fatalf("read checks.md's pending settlement: %v", err)
	}
	if !owed {
		t.Fatal("checks.md owes no settlement, want the upload's still owed")
	}
	settleIssueDocumentsOn(t, documents, issue.Key, settles)
	if version := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+checks.ID+"/versions/2", nil, "alice"); version.Code != http.StatusOK {
		t.Fatalf("checks.md version 2 once settled: status=%d body=%s, want 200", version.Code, version.Body.String())
	}

	stored := readBlockRefs(t, database, checks.ID)
	if len(stored) != 1 || stored[0].BlockID != "c1" || stored[0].Kind != "serves" || stored[0].ToID != issue.Key+"/spec#nowhere" {
		t.Fatalf("block_refs of checks.md = %#v, want c1's serves row at the missing block", stored)
	}
	requireReferenceNotFound(t, handler, url.Values{"to": {missing}}, `no block "nowhere" in dispatch://`+issue.Key+"/spec")
}

const issueSettleRetryReach = 100 * time.Millisecond

func settleIssueDocumentsOn(t *testing.T, documents *docs.Service, issueKey string, settles *clocktest.Fake) {
	t.Helper()
	returned := make(chan error, 1)
	go func() { returned <- documents.SettleIssueDocuments(context.Background(), issueKey) }()
	var err error
	testwait.Until(t, "the settlement of "+issueKey+"'s documents to return (how far ahead each deadline on its clock is)", func() ([]time.Duration, bool) {
		select {
		case err = <-returned:
			return nil, true
		default:
		}
		var ahead []time.Duration
		settles.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			for _, at := range armed {
				ahead = append(ahead, at.Sub(now))
			}
			if len(armed) == 0 {
				return time.Time{}, false
			}
			return armed[0], ahead[0] <= issueSettleRetryReach
		})
		return ahead, false
	})
	if err != nil {
		t.Fatalf("settle the issue's documents: %v", err)
	}
}

// not allow, refused against the block index (refuseBlockPointers), and one naming a part of an
func testALiveRoomWriteRefusesABlockPointerItMayNotHold(t *testing.T) {
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue, paragraph := pointerSpec(t, handler)
	spec := "dispatch://" + issue.Key + "/spec"
	checks := "dispatch://" + issue.Key + "/artifact/checks-md"
	ask := "dispatch://" + issue.Key + "/ask/22222222-2222-4222-8222-222222222222#b-b2"
	actor := model.Actor{Kind: "user", ID: "alice"}
	if response := uploadChecks(t, handler, issue.Key, ":::requirement{#r2}\nOurs.\n:::\n\n"+claimMarkdown("c1", spec+"#b-r1")); response.Code != http.StatusCreated {
		t.Fatalf("upload checks.md: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	saved := readChecks(t, database, issue.Key)
	before := testserver.DocumentMarkdown(t, handler, saved.ID)

	for _, test := range []struct {
		name   string
		serves string
		target bool
		wants  []string
	}{
		{name: "a pointer at a paragraph", serves: spec + "#b-" + paragraph, target: true, wants: []string{`"serves"`, spec + "#b-" + paragraph, `"paragraph"`, "requirement"}},
		{name: "a pointer at a callout", serves: spec + "#b-k1", target: true, wants: []string{`"serves"`, spec + "#b-k1", `"callout"`, "requirement"}},
		{name: "a pointer at a part of an ask", serves: ask, wants: []string{`"serves"`, ask}},
		{name: "a pointer at a pinned part of an ask", serves: ask + "@v1", wants: []string{`"serves"`, ask + "@v1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := apitest.InsertLiveBlocks(database, deps.Docs, saved.ID, claimMarkdown("c2", test.serves), actor)
			if err == nil {
				t.Fatal("the write was accepted, want it refused")
			}
			if test.target {
				if !errors.Is(err, pmdoc.ErrBlockPointer) {
					t.Fatalf("error = %v, want a block pointer refusal", err)
				}
			} else {
				var invalid *docs.ErrInvalidOp
				if !errors.As(err, &invalid) || invalid.Field != "markdown" || !errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, docs.ErrDocSchema) {
					t.Fatalf("error = %v, want the markdown refused (%v), not the document (%v)", err, docs.ErrInvalidMarkdown, docs.ErrDocSchema)
				}
				const sentence = "is a block of an ask: a block[] attribute points only at a block of a document"
				if !strings.HasSuffix(err.Error(), sentence) {
					t.Fatalf("error = %v, want it to end %q", err, sentence)
				}
			}
			for _, want := range test.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error = %v, want it to name %s", err, want)
				}
			}
			if after := testserver.DocumentMarkdown(t, handler, saved.ID); after != before {
				t.Fatalf("the room after a refused write = %q, want %q unchanged", after, before)
			}
			if after := readChecks(t, database, issue.Key); !reflect.DeepEqual(after, saved) {
				t.Fatalf("checks.md after a refused write = %+v, want %+v unchanged", after, saved)
			}
		})
	}

	if err := apitest.InsertLiveBlocks(database, deps.Docs, saved.ID, claimMarkdown("c2", checks+"#b-r2"), actor); err != nil {
		t.Fatalf("a pointer at a requirement: %v, want the write accepted", err)
	}
	want := before + "\n" + claimMarkdown("c2", checks+"#b-r2")
	if after := testserver.DocumentMarkdown(t, handler, saved.ID); after != want {
		t.Fatalf("the room after the accepted write = %q, want %q", after, want)
	}
}

// TestTheBlockSchemaWhoseClaimServesRequirements runs, beside each other, the tests that read and
// write by one block schema for their whole run: the schema in use with a test type claim whose
// serves attribute points only at requirements (pmdoctest.BlockPointerSchema(nil)). The block
// schema is the process's, so this test installs it once, before any subtest builds a server or
// service, and puts the one in use before back only once every subtest has ended:
// pmdoctest.UseBlockSchema's cleanup is this test's, and a test's cleanups run after its parallel
// subtests. A test that installs another block schema, or this one for part of its run, is not
// one of them.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it installs pmdoctest.BlockPointerSchema(nil) as pmdoc's block schema for the whole process (pmdoctest.UseBlockSchema) while its subtests run beside each other under it.
func TestTheBlockSchemaWhoseClaimServesRequirements(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(nil))
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"TestAWriteRefusesABlockPointerToADisallowedType", testAWriteRefusesABlockPointerToADisallowedType},
		{"TestANewDocumentIsRefusedAPointerToItsOwnDisallowedBlock", testANewDocumentIsRefusedAPointerToItsOwnDisallowedBlock},
		{"TestAnUnchangedPointerIsNotRefusedWhenItsTargetIsRetyped", testAnUnchangedPointerIsNotRefusedWhenItsTargetIsRetyped},
		{"TestARebuildFromMarkdownRefusesABlockPointerToADisallowedType", testARebuildFromMarkdownRefusesABlockPointerToADisallowedType},
		{"TestAWriteRefusesABlockPointerOutsideItsIssueOrDocument", testAWriteRefusesABlockPointerOutsideItsIssueOrDocument},
		{"TestABrowserWritePointingAtAMissingBlockIsSavedAndUnresolved", testABrowserWritePointingAtAMissingBlockIsSavedAndUnresolved},
		{"TestALiveRoomWriteRefusesABlockPointerItMayNotHold", testALiveRoomWriteRefusesABlockPointerItMayNotHold},
		{"TestASavedBlockPointerIsALinkNamedByItsAttribute", testASavedBlockPointerIsALinkNamedByItsAttribute},
		{"TestABlockPointerAttributeLinksEachDistinctTargetOnce", testABlockPointerAttributeLinksEachDistinctTargetOnce},
		{"TestABlockPointerIsListedOnlyWhileItsTargetHasAnAllowedType", testABlockPointerIsListedOnlyWhileItsTargetHasAnAllowedType},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			test.run(t)
		})
	}
}

//nolint:paralleltest // it installs the following release's block schema while writing the plans.
func TestTaskNeedDocumentWritePreservesChildAndParentRefs(t *testing.T) {
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "HIDE")
	newIssue := func(project, title, parent string) model.Issue {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "spec": "# Scope", "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		return apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, body))
	}
	root := newIssue("CORE", "Composition root", "")
	child := newIssue("CORE", "First child", root.Key)
	sibling := newIssue("CORE", "Second child", root.Key)
	other := newIssue("CORE", "Separate root", "")
	hidden := newIssue("HIDE", "Later private child", root.Key)

	planPath := func(issue model.Issue) string { return "/api/v1/issues/" + issue.Key + "/artifacts/plan-md" }
	taskRef := func(issue model.Issue, block string) string {
		return "dispatch://" + issue.Key + "/artifact/plan-md#b-" + block
	}
	for _, issue := range []model.Issue{root, child, sibling, other, hidden} {
		path := "/api/v1/issues/" + issue.Key + "/artifacts"
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"name": "plan.md", "precondition": apitest.UploadBaseNamed(t, handler, path, "plan.md"),
			"content": ":::plan_task{#build}\nBuild the part.\n:::\n\n:::requirement{#rule}\nThe part holds.\n:::\n",
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("seed %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
		}
	}

	deletes := map[string]int{}
	insertNeedAs := func(issue model.Issue, need, login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodPost, planPath(issue)+"/edits", map[string]any{
			"delete_count": deletes[issue.Key],
			"summary":      "Add a task",
			"ops": []map[string]any{{"op": "insert", "after": "end",
				"markdown": ":::plan_task{#after-build needs=\"" + need + "\"}\nUse the build.\n:::\n"}},
		}, login)
	}
	insertNeed := func(issue model.Issue, need string) *httptest.ResponseRecorder {
		return insertNeedAs(issue, need, "bob")
	}
	readNeeds := func(issue model.Issue, version int, needs string) {
		t.Helper()
		read := apitest.DispatchRequest(t, handler, http.MethodGet, planPath(issue)+"/versions/"+strconv.Itoa(version)+"?blocks=true", nil, "bob")
		if read.Code != http.StatusOK {
			t.Fatalf("read saved version: status=%d body=%s", read.Code, read.Body.String())
		}
		saved := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, read)
		if saved.Blocks == nil {
			t.Fatal("saved version listed no blocks")
		}
		apitest.RequireTaskAttribute(t, issue.Key, saved, "needs", pmdoc.BlockAttributeBlockList, map[string]string{
			"build": "", "after-build": needs,
		})
	}
	writeNeed := func(from model.Issue, needs string) int {
		t.Helper()
		response := insertNeed(from, needs)
		if response.Code != http.StatusOK {
			t.Fatalf("write %s needs %s: status=%d body=%s", from.Key, needs, response.Code, response.Body.String())
		}
		edit := apitest.DecodeBody[struct{ Version *model.Version }](t, response)
		if edit.Version == nil {
			t.Fatal("structured write returned no version")
		}
		return edit.Version.Number
	}

	rootNeeds := taskRef(child, "build")
	childNeeds := taskRef(root, "build") + " " + taskRef(sibling, "build")
	apitest.RequireRefused(t, insertNeed(root, rootNeeds),
		http.StatusBadRequest, "INVALID_OP", "cannot introduce")

	restore, err := pmdoc.SetBlockSchemaForTest(apitest.IssueTreeNeedsSchema(t))
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	rootVersion := writeNeed(root, rootNeeds)
	apitest.SeedExec(t, database, "mark the sibling plan deleted", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"user","id":"alice"}', 1 from artifacts where ref_key = $1
	`, sibling.Key+"/plan-md")
	apitest.RequireRefused(t, insertNeed(child, childNeeds),
		http.StatusBadRequest, "INVALID_OP", taskRef(sibling, "build"), "no document holds")
	apitest.SeedExec(t, database, "restore the sibling plan without removing its deletion history", `
		update artifact_deletions set deleted_at = null, deleted_by = null
		where artifact_id = (select id from artifacts where ref_key = $1)
	`, sibling.Key+"/plan-md")
	deletes[sibling.Key] = 1
	childVersion := writeNeed(child, childNeeds)
	apitest.RequireRefused(t, insertNeed(sibling, taskRef(other, "build")), http.StatusBadRequest, "INVALID_OP", "this issue tree")
	apitest.RequireRefused(t, insertNeed(sibling, taskRef(child, "rule")), http.StatusBadRequest, "INVALID_OP", `"requirement"`)
	apitest.SeedExec(t, database, "make one child project private", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)
	var missing string
	for _, block := range []string{"absent", "build", "rule"} {
		ref := taskRef(hidden, block)
		refused := insertNeed(sibling, ref)
		message := strings.ReplaceAll(apitest.RequireRefused(t, refused, http.StatusBadRequest, "INVALID_OP", ref, "no document holds").Error, ref, "<target>")
		if block == "absent" {
			missing = message
		} else if message != missing {
			t.Fatalf("refusal for unreadable %s = %q, want the missing-target refusal %q", block, message, missing)
		}
	}
	if read := apitest.DispatchRequest(t, handler, http.MethodGet, planPath(sibling)+"/versions/2", nil, "bob"); read.Code != http.StatusNotFound {
		t.Fatalf("refused writes left a version: status=%d body=%s", read.Code, read.Body.String())
	}
	if visible := insertNeedAs(sibling, taskRef(hidden, "build"), "alice"); visible.Code != http.StatusOK {
		t.Fatalf("private target visible to its owner: status=%d body=%s", visible.Code, visible.Body.String())
	}

	restore()
	readNeeds(root, rootVersion, rootNeeds)
	readNeeds(child, childVersion, childNeeds)
	revised := testserver.EditIssueDocumentAs(t, handler, root.Key, "plan-md", "bob", []map[string]any{
		{"op": "insert", "after": "end", "markdown": "Notes."},
	})
	readNeeds(root, revised.Number, rootNeeds)
}

//nolint:paralleltest // this test toggles the process-wide staged-write setting.
func TestRolePlanPublishesQualifiedNeedsThroughTheDocumentWriter(t *testing.T) {
	handler, database := testserver.BlockIndexHandler(t)
	for _, project := range []string{"CORE", "OTHER", "HIDE"} {
		apitest.CreateReferenceAPIProject(t, handler, project)
	}
	source := apitest.CreateSpecIssue(t, handler, "CORE", "# Source\n")
	target := apitest.CreateSpecIssue(t, handler, "OTHER", "# Shared dependency\n")
	private := apitest.CreateSpecIssue(t, handler, "HIDE", "# Private dependency\n")
	publish := func(issue model.Issue, name, markdown, author string) *httptest.ResponseRecorder {
		t.Helper()
		path := "/api/v1/issues/" + issue.Key + "/artifacts"
		return apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"name": name, "precondition": apitest.UploadBaseNamed(t, handler, path, name), "content": markdown,
		}, author)
	}
	restoreSeeding := pmdoc.CreateStagedForTest()
	t.Cleanup(restoreSeeding)
	targetPlan := ":::plan_task{#build role=\"implementer\"}\nBuild it.\n:::\n\n" +
		":::requirement{#rule}\nThe build works.\n:::\n"
	for _, issue := range []model.Issue{target, private} {
		apitest.WantStatus(t, "publish the target plan", publish(issue, "plan.md", targetPlan, "alice"), http.StatusCreated)
	}
	apitest.WantStatus(t, "publish the plan that the current reader edits",
		publish(source, "reader.md", ":::plan_task{#work role=\"implementer\"}\nUse the dependency.\n:::\n", "bob"), http.StatusCreated)
	restoreSeeding()
	apitest.SeedExec(t, database, "make the hidden project private", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)

	task := func(role, attribute, value string) string {
		return ":::plan_task{#work" + role + " " + attribute + "=\"" + value + "\"}\nUse the dependency.\n:::\n"
	}
	const authored = ` role="implementer"`
	whole := "dispatch://" + target.Key
	block := whole + "/artifact/plan-md#b-build"
	defaultTask := whole + "/tasks/default/change"
	for _, need := range []string{block, whole, defaultTask} {
		t.Run("reader refuses "+need, func(t *testing.T) {
			apitest.RequireRefused(t,
				publish(source, "reader.md", task(authored, "needs", need), "bob"),
				http.StatusBadRequest, "INVALID_MARKDOWN", "cannot introduce")
		})
	}
	restore := pmdoc.CreateStagedForTest()
	t.Cleanup(restore)
	apitest.RequireRefused(t,
		publish(source, "plan.md", task(` steps="implementer"`, "needs", block), "bob"),
		http.StatusBadRequest, "INVALID_MARKDOWN", "this issue tree")
	apitest.RequireRefused(t,
		publish(source, "plan.md", task(authored, "attests", block), "bob"),
		http.StatusBadRequest, "INVALID_MARKDOWN", "an issue above it")
	apitest.RequireRefused(t,
		publish(source, "plan.md", task(authored, "needs", whole+"/artifact/plan-md#b-rule"), "bob"),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"requirement"`)
	for _, suffix := range []string{"", "/tasks/default/change", "/artifact/plan-md#b-build"} {
		missing := "dispatch://HIDE-999999" + suffix
		hidden := "dispatch://" + private.Key + suffix
		var missingError string
		for _, need := range []string{missing, hidden} {
			response := publish(source, "plan.md", task(authored, "needs", need), "bob")
			problem := strings.ReplaceAll(apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_MARKDOWN", need).Error, need, "<target>")
			if need == missing {
				missingError = problem
			} else if problem != missingError {
				t.Error("the refused private target was distinguishable from an absent target")
			}
		}
	}
	for _, row := range []struct{ role, attribute, need string }{
		{` steps="implementer"`, "needs", whole},
		{authored, "attests", whole},
		{authored, "needs", whole + "/tasks/default/"},
		{authored, "needs", whole + "/tasks/default/change/more"},
		{authored, "needs", whole + "/comment/ae26e2eb-36d6-48a7-98ba-faa0eb00d31e"},
	} {
		apitest.RequireRefused(t,
			publish(source, "plan.md", task(row.role, row.attribute, row.need), "bob"),
			http.StatusBadRequest, "INVALID_MARKDOWN", row.need)
	}
	for _, row := range []struct{ name, slug, need string }{
		{"plan.md", "plan-md", block},
		{"whole.md", "whole-md", whole},
		{"default.md", "default-md", defaultTask},
		{"mixed.md", "mixed-md", block + " " + whole + " " + defaultTask},
	} {
		t.Run(row.slug, func(t *testing.T) {
			apitest.WantStatus(t, "publish the qualified need", publish(source, row.name, task(authored, "needs", row.need), "bob"), http.StatusCreated)
			path := "/api/v1/issues/" + source.Key + "/artifacts/" + row.slug + "/versions/1?blocks=true"
			read := apitest.WantStatus(t, "read the published task", apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob"), http.StatusOK)
			saved := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, read)
			apitest.RequireTaskAttribute(t, row.name, saved, "needs", pmdoc.BlockAttributeBlockList, map[string]string{"work": row.need})
		})
	}
	t.Run("a check in the same write", func(t *testing.T) {
		mixed := task(authored, "needs", whole) + "\n" + apitest.CheckServing("c1", "dispatch://"+private.Key+"/artifact/plan-md#b-rule")
		apitest.RequireRefused(t, publish(source, "both.md", mixed, "bob"), http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, "which no document holds")
		apitest.RequireRefused(t, publish(source, "both.md", mixed, "alice"), http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, "or of an issue above it")
	})
	t.Run("private target visible to the author", func(t *testing.T) {
		privateIssue := "dispatch://" + private.Key
		privateNeeds := privateIssue + " " + privateIssue + "/tasks/default/change " + privateIssue + "/artifact/plan-md#b-build"
		apitest.WantStatus(t, "publish the visible private needs",
			publish(source, "private-needs.md", task(authored, "needs", privateNeeds), "alice"), http.StatusCreated)
	})
	if t.Failed() {
		return
	}
	restore()
	revised := testserver.EditIssueDocumentAs(t, handler, source.Key, "mixed-md", "bob", []map[string]any{
		{"op": "insert", "after": "end", "markdown": "Notes."},
	})
	path := "/api/v1/issues/" + source.Key + "/artifacts/mixed-md/versions/" + strconv.Itoa(revised.Number) + "?blocks=true"
	read := apitest.WantStatus(t, "the current reader keeps all stored forms", apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob"), http.StatusOK)
	apitest.RequireTaskAttribute(t, "stored mixed needs", apitest.DecodeBody[apitest.VersionBlocksAnswer](t, read), "needs", pmdoc.BlockAttributeBlockList,
		map[string]string{"work": block + " " + whole + " " + defaultTask})
}
