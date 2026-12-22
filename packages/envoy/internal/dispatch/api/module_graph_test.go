package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-graph holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-graph",
	"GET /api/v1/reference-reads",
	"GET /api/v2/artifacts/{id}/references",
	"GET /api/v2/block-links",
	"GET /api/v2/issues/{key}/coverage",
	"GET /api/v2/issues/{key}/decisions",
	"GET /api/v2/issues/{key}/references",
	"GET /api/v2/lens-kinds",
	"GET /api/v2/lenses",
	"GET /api/v2/nodes",
	"GET /api/v2/reference-reads",
	"GET /api/v2/reference-targets",
	"GET /api/v2/references",
	"POST /api/v2/issues/{key}/lenses",
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	// Single reads whose own drives answer a read-only credential as they answer its writer, the
	// question map with a query of its own inside its read=. The page answers 200 whatever its
	// members answer, so the window must hold the summary member's and the ask member's own reads,
	// as those rows' drives name them.
	"GET /api/v1/reference-reads": {
		target: "/api/v1/reference-reads?read=%2Fapi%2Fv1%2Fissues%2F$issue%2Fsummary" +
			"&read=%2Fapi%2Fv1%2Fasks%2F$ask" +
			"&read=%2Fapi%2Fv1%2Fcomments%2F$comment" +
			"&read=%2Fapi%2Fv1%2Freferences%2Fquestions%3Fkind%3Dartifact%26id%3D$spec",
		statement:     statementOf(`\bselect\s+key,\s*project_key,\s*title,\s*status\s+from\s+issues\b`),
		alsoStatement: statementOf(`\bfrom\s+ask_followers\s+where\s+ask_id\s*=\s*\$1\b`),
	},
	"GET /api/v2/lens-kinds": {target: "/api/v2/lens-kinds", statement: statementOf(`\bfrom\s+graph_nodes\s+catalogued\b`)},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/block-links":               {from: "GET /api/v1/block-links"},
	"GET /api/v2/issues/{key}/coverage":     {from: "GET /api/v1/issues/{key}/coverage"},
	"GET /api/v2/reference-reads":           {from: "GET /api/v1/reference-reads"},
	"GET /api/v2/issues/{key}/decisions":    {from: "GET /api/v1/issues/{key}/decisions"},
	"GET /api/v2/issues/{key}/references":   {from: "GET /api/v1/issues/{key}/references"},
	"GET /api/v2/lenses":                    {from: "GET /api/v1/lenses"},
	"GET /api/v2/reference-targets":         {from: "GET /api/v1/reference-targets"},
	"GET /api/v2/artifacts/{id}/references": {from: "GET /api/v1/artifacts/{id}/references", target: "/api/v2/artifacts/$spec/references?direction=out"},
	"GET /api/v2/nodes":                     {from: "GET /api/v1/people/{login}/nodes", target: "/api/v2/nodes?person=$person"},
	"GET /api/v2/references":                {from: "GET /api/v1/references", target: "/api/v2/references?to=$issueRef&after=0"},
})

var _ = AddDeletedRoutes(map[string]deletedRoute{
	"GET /api/v2/artifacts/{id}/references": byID("v2", "/references", nil),
	"GET /api/v2/issues/{key}/decisions":    sentAt(decisionsOnly, issueTarget("v2", "/decisions"), nil),
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state": sentAt(decisionsOnly, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v2/issues/" + f.issue + "/decisions/" + s.decision + "/state"
	}, fixed(map[string]any{"state": "kept", "text_sha256": walkDigest})),
	"GET /api/v2/references": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/references?to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/issues/{key}/references": sentAt(issueDocument, issueTarget("v2", "/references"), nil),
	"GET /api/v2/block-links": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/block-links?from=" + url.QueryEscape(s.linkRef) + "&to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/reference-targets": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/reference-targets?ref=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/nodes": sentAt(issueDocument, fixedTarget("/api/v2/nodes?person=alice"), nil),
	// A lens invoked before the delete stays readable with all its data.
	"GET /api/v2/lenses": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/lenses?on=" + url.QueryEscape(s.ref)
	}, nil),
	// A new lens on the deleted document (refuseDeletedDocumentParents).
	"POST /api/v2/issues/{key}/lenses": sentAt(issueDocument, issueTarget("v2", "/lenses"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"on": s.ref, "kind": "trade-off"}
	}),
})

var _ = AddDeletedListings(map[string]struct {
	listed listing
	before bool
}{
	"GET /api/v2/issues/{key}/decisions": {decisionsListed, true},
})

var _ = AddDeletedDocumentAnswers(map[string]deletedDocumentAnswer{
	"GET /api/v2/artifacts/{id}/references":               answerLive,
	"GET /api/v2/issues/{key}/decisions":                  answerListed,
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state": answer410,
	"GET /api/v2/references":                              answerLive,
	"GET /api/v2/issues/{key}/references":                 answerLive,
	"GET /api/v2/block-links":                             answerLive,
	"GET /api/v2/reference-targets":                       answerLive,
	"GET /api/v2/nodes":                                   answerLive,
	"GET /api/v2/lenses":                                  answerLive,
	"POST /api/v2/issues/{key}/lenses":                    answer410,
})

var _ = AddDocumentReachingRoutes([]string{
	"GET /api/v2/issues/{key}/decisions",
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state",
	"GET /api/v2/references",
	"GET /api/v2/issues/{key}/references",
	"GET /api/v2/block-links",
	"GET /api/v2/reference-targets",
	"GET /api/v2/nodes",
	"GET /api/v2/lenses",
	"POST /api/v2/issues/{key}/lenses",
})

var _ = AddRoutesWithTheirOwnValidator(map[string]bool{
	"GET /api/v2/issues/{key}/references": true,
	"GET /api/v2/reference-targets":       true,
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"GET /api/v2/nodes": {
		{Name: "a project that is no project key", Change: refusalQuery("project", "lower"), Code: apicode.InvalidProject},
	},
	"GET /api/v2/reference-targets": {
		{Name: "a ref that is no reference", Change: refusalQuery("ref", "not a ref"), Code: apicode.InvalidReference},
	},
})

var _ = AddStoredTextReads(map[string]storedTextRead{
	// The backlinks of the spec, which carry an excerpt of the item citing it: the drive reads
	// the other direction, the items the document cites, whose rows carry none.
	"GET /api/v2/artifacts/{id}/references": {also: []string{"/api/v2/artifacts/$spec/references"},
		why: "the drive reads direction=out, whose rows are cited items and carry no excerpt"},
	// The v2 read answers what the v1 read answers, and its chain=<lens address> reads the whole
	// chain the trade-off stands in.
	"GET /api/v2/lenses": {also: []string{"/api/v2/lenses?on=$specRef", "/api/v2/lenses?on=$lensRef", "/api/v2/lenses?on=$premortemRef", "/api/v2/lenses?chain=$lensRef"},
		why: "the drive reads the lenses on the issue, and the seed's stand on the spec"},
	// A reference target's name carries a tree only where it names a node of the node-model kinds
	// (nameTreeKinds), and the drive names an issue and a document.
	"GET /api/v2/reference-targets": {also: []string{"/api/v2/reference-targets?ref=$lensRef&ref=$riskRef&ref=$constraintRef"},
		why: "the drive names an issue and a document, whose names carry no tree"},
})

var _ = AddNoTextAtPath(map[string]map[string]string{
	"GET /api/v2/issues/{key}/decisions": {
		"open_questions.[].answer.selected":                                 noAnswerOnAnOpenAsk,
		"open_questions.[].answer.text":                                     noAnswerOnAnOpenAsk,
		"open_questions.[].resolution.reason":                               noAnswerOnAnOpenAsk,
		"open_questions.[].thread.answers.[].selected":                      noThreadOnTheseAsks,
		"open_questions.[].thread.answers.[].text":                          noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].description": noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].label":       noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.question":               noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].body":                          noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].reply_block.text":              noThreadOnTheseAsks,
	},
	"GET /api/v2/issues/{key}/references": {
		"items.[].artifact.approval.reason":  noTextOnACitedDocument,
		"items.[].artifact.markdown":         noTextOnACitedDocument,
		"items.[].artifact.asks.[].answer":   noTextOnACitedDocument,
		"items.[].artifact.asks.[].selected": noTextOnACitedDocument,
	},
	"GET /api/v2/artifacts/{id}/references": {
		"items.[].artifact.approval.reason":  noTextOnACitedDocument,
		"items.[].artifact.markdown":         noTextOnACitedDocument,
		"items.[].artifact.asks.[].answer":   noTextOnACitedDocument,
		"items.[].artifact.asks.[].selected": noTextOnACitedDocument,
	},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	// Answers each member with what its single read's own route answers (referenceRead, through referenceReadRoutes), and those include getArtifact of an agent's file and the reference-targets, references and references/questions reads.
	{route: "GET /api/v1/reference-reads", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferenceReads"},
	// With direction=out handler calls refs.Outgoing (versions.SizeOf) -> citedArtifactV2 -> newArtifactV2 (returns latest_version_size).
	{route: "GET /api/v2/artifacts/{id}/references", class: returnsVersionText, handler: "(*server).listArtifactReferencesV2"},
	// Calls refs.Node("artifact") and refs.BlockLinks -> resolveNodes -> loadArtifactNodes/loadBlockNodes (v.authors, v.created_at).
	{route: "GET /api/v2/block-links", class: versionMetadata, handler: "(*server).getBlockLinksV2"},
	{route: "GET /api/v2/issues/{key}/coverage", class: noVersion, handler: "(*server).getIssueCoverageV2"},
	{route: "GET /api/v2/issues/{key}/decisions", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listIssueDecisionsV2"},
	// Calls referenceRowsV2 -> loadReferenceRowsV2 -> referenceRowsV2Statement (versions.SizeOf) and returns items[].artifact.latest_version_size.
	{route: "GET /api/v2/issues/{key}/references", class: returnsVersionText, handler: "(*server).listIssueReferencesV2"},
	// refs.LensCatalogue reads lens-kind and constraint graph_nodes and their tuples; the display trees are of the kinds' words.
	{route: "GET /api/v2/lens-kinds", class: noVersion, handler: "(*server).listLensKindsV2"},
	// The v1 read's readLenses (answerLenses), with the whole-chain walk over lens graph_nodes; a result node reads check_results alone (refs.loadResultNodes).
	{route: "GET /api/v2/lenses", class: versionMetadata, handler: "(*server).listLensesV2"},
	{route: "GET /api/v2/nodes", class: noVersion, handler: "(*server).listPersonNodesV2"},
	// The v1 read of several records under the v2 mount: each member is its single read's own answer (referenceRead).
	{route: "GET /api/v2/reference-reads", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferenceReads"},
	{route: "GET /api/v2/reference-targets", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferenceTargetsV2"},
	{route: "GET /api/v2/references", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferencesV2"},
})

var _ = AddTourSteps("documents-graph", documentsGraphTourSteps)

// documentsGraphTourSteps are the route tour's steps of a document's references: the read, and
// the read of what it cites.
func documentsGraphTourSteps() []tourStep {
	alice := tourPerson("alice")
	documentMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}
	onProjectDocument := func(query url.Values, body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": tour.document(t)}, Query: query, Body: body, As: alice}
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/references", Status: http.StatusOK,
			Setup: onProjectDocument(nil, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/references", Name: "what it cites", Status: http.StatusOK,
			Setup: onProjectDocument(url.Values{"direction": {"out"}}, nil), Missing: documentMissing,
		},
	}
}

var _ = AddTourSteps("issues-graph", issuesGraphTourSteps)

// issuesGraphTourSteps are the route tour's steps of an issue's coverage, decisions and
// references: each route, and the decisions with the spec's open questions.
func issuesGraphTourSteps() []tourStep {
	alice := tourPerson("alice")
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	onIssue := func(query url.Values, body func(*testing.T, *routeTour, tourIssue) any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			request := tourRequest{Path: map[string]string{"key": issue.Key}, Query: query, As: alice}
			if body != nil {
				request.Body = body(t, tour, issue)
			}
			return request
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/coverage", Status: http.StatusOK,
			Setup: onIssue(nil, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.decision(t, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Name: "with the spec's open questions", Status: http.StatusOK,
			Setup: onIssue(url.Values{"include": {"open_questions"}}, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/decisions/{block_id}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				block, sum := tour.decision(t, issue)
				return tourRequest{
					Path: map[string]string{"key": issue.Key, "block_id": block},
					Body: map[string]any{"state": "kept", "text_sha256": sum}, As: alice,
				}
			},
			Missing: append([]tourMissing{{Param: "block_id", Value: "b-nope-404", Code: apicode.BlockNotFound}}, issueMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/references", Status: http.StatusOK,
			// The issue cites a project document, so the contract is held on a member's row.
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue, project := tour.issue(t), tour.project(t)
				cited := createProjectDocument(t, tour.handler, project, "Tour cited notes.md", "# Cited\n\nWhat the issue cites.\n")
				createReferenceAPIComment(t, tour.handler, issue.Key, "dispatch://"+project+"/artifact/"+cited.Slug)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
	}
}

var _ = AddTourSteps("lenses", lensesTourSteps)

func lensesTourSteps() []tourStep {
	alice := tourPerson("alice")
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-9", Code: apicode.IssueNotFound}}
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/lenses", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				return tourRequest{
					Path: map[string]string{"key": issue.Key},
					Body: map[string]any{"on": "dispatch://" + issue.Key + "/spec", "kind": "botec"},
					As:   alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/lenses", Name: "on a node", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				spec := "dispatch://" + issue.Key + "/spec"
				if created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses",
					map[string]any{"on": spec, "kind": "botec"}, "alice"); created.Code != http.StatusCreated {
					t.Fatalf("seed a lens for the tour: %d %s", created.Code, created.Body.String())
				}
				return tourRequest{Query: url.Values{"on": {spec}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/lenses", Name: "whole chain of a lens", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				spec := "dispatch://" + issue.Key + "/spec"
				first := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses",
					map[string]any{"on": spec, "kind": "trade-off"}, "alice")
				if first.Code != http.StatusCreated {
					t.Fatalf("seed the first lens of the chain: %d %s", first.Code, first.Body.String())
				}
				firstLens := decodeBody[lensInvoked](t, first)
				second := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses",
					map[string]any{"on": spec, "kind": "botec", "triggered_by": firstLens.Address}, "alice")
				if second.Code != http.StatusCreated {
					t.Fatalf("seed the second lens of the chain: %d %s", second.Code, second.Body.String())
				}
				secondLens := decodeBody[lensInvoked](t, second)
				return tourRequest{Query: url.Values{"chain": {secondLens.Address}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/lens-kinds", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{} },
		},
	}
}

var _ = AddTourSteps("logs-graph", logsGraphTourSteps)

// logsGraphTourSteps are the route tour's steps of the references log: read whole, and the
// mentions above a source_seq.
func logsGraphTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/references", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"to": {"dispatch://" + tour.issue(t).Key}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/references", Name: "the mentions above a source_seq", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"to": {"dispatch://" + tour.issue(t).Key}, "after": {"0"}}, As: alice}
			},
		},
	}
}

var _ = AddTourSteps("misc-graph", miscGraphTourSteps)

// miscGraphTourSteps are the route tour's steps of the block links, the reference targets and a
// person's nodes.
func miscGraphTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/block-links", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				spec := "dispatch://" + tour.issue(t).Key + "/spec"
				return tourRequest{Query: url.Values{"from": {spec}, "to": {spec}}, As: alice}
			},
		},
		{
			// One reference that names the toured issue and one that names nothing, which is
			// answered gone rather than refused; the path names no stored object.
			Method: http.MethodGet, Pattern: "/reference-targets", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := "dispatch://" + tour.issue(t).Key
				return tourRequest{Query: url.Values{"ref": {issue, "dispatch://NOPE-1"}}, As: alice}
			},
		},
		{
			// One person's nodes: alice's comment on a toured issue is one of them.
			Method: http.MethodGet, Pattern: "/nodes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.comment(t, tour.issue(t))
				return tourRequest{Query: url.Values{"person": {"alice"}}, As: alice}
			},
		},
	}
}

var _ = AddTourSteps("reference-reads", referenceReadsTourSteps)

// referenceReadsTourSteps is the route tour's step of the read of several records: the summary of
// the toured issue and a comment nobody holds, which is that member's 404 rather than a refusal of
// the request.
func referenceReadsTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/reference-reads", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			summary := "/api/v1/issues/" + tour.issue(t).Key + "/summary"
			return tourRequest{
				Query: url.Values{"read": {summary, "/api/v1/comments/" + uuid.NewString()}},
				As:    tourPerson("alice"),
			}
		},
	}}
}
