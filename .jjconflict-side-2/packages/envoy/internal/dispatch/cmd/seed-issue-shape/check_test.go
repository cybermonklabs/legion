package seedissueshape

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// checkedShape is the one-object shape the check seeds: a few documents, files and a picture,
// the first documents holding the most versions and the rest going to the last; two children, one
// blocked issue and two open asks; two citing documents whose blocks state five relations, three
// of them current, two with an older tuple, and whose own mentions their current blocks hold; and
// comments with two links for one of them, a message with two, and asks with two for one of them.
// Every citing kind so holds an item that cites the issue twice, which a comment and a message do
// from two paragraphs and an ask from its question and an option (citingItems). It is refused
// nothing, and each change of checkTheRefusals breaks one rule of refusal or one the seed before
// refused. A fresh value for each caller, so a change to it reaches no other.
func checkedShape() Shape {
	return Shape{
		Source:           "TestSeedIssueShape's checked shape",
		Docs:             3,
		Files:            2,
		Images:           1,
		Versions:         14,
		LargestVersions:  []int{5, 3},
		VersionBytes:     64,
		Children:         2,
		BlockedIssues:    1,
		OpenAsks:         2,
		CitingDocuments:  2,
		BlockRelations:   5,
		CurrentRelations: 3,
		TupleRows:        7,
		DocumentMentions: 2,
		Comments:         ItemLinks{Items: 2, Links: 3},
		Messages:         ItemLinks{Items: 1, Links: 2},
		Asks:             ItemLinks{Items: 2, Links: 3},
	}
}

// checkedCreatedAt is when the checked list's issue was created, a day before the run of the
// census it stands for.
var checkedCreatedAt = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

// largestFile is the size of the largest file a production issue's v2 read listed on 2026-12-02,
// the newest version of the checked issue's file.
const largestFile = 21148902

// checkedShapes is the list of six shapes the check seeds, the first three each a shape
// production holds that the seed before could not write, and the last three (factsShapes) shapes
// that give every fact of dispatch://INFRA-7290/artifact/facts-contract-md §4, which no shape
// before them gave:
//
//   - PRJA-1, an issue of 40 answered asks, 17 resolved ones and no open one, its sources in
//     project SRC: a primary document whose newest version the run writes (a text target), a plan
//     document, a file whose newest version is largestFile bytes from the file store, a JSON file
//     whose bytes the server gzips, its own comments, a subtree three deep, an issue it blocks, a
//     route and no claim, and backlinks the seed before refused: relations with more older tuples
//     than current ones, comments and asks citing it from three blocks, and a message whose one
//     citation is no longer current;
//   - project PRJA's own documents, one of which was converted from a file, its version 1 a PDF
//     from the file store and its version 2 Markdown;
//   - session-1's picture, every version of which the census read;
//   - PRJB-1, an issue of every fact, project PRJB's document awaiting approval, and PRJB-2, an
//     issue under ancestors that advance more priorities than it (factsShapes).
func checkedShapes() []Shape {
	created := checkedCreatedAt
	return append([]Shape{
		{
			Source: "TestSeedIssueShape's checked list: an issue", Key: "PRJA-1", SourcesProject: "SRC", CreatedAt: &created,
			Children: 2, Subtree: &Subtree{Depth: 3, Size: 5}, BlockedIssues: 1,
			AnsweredAsks: 40, ResolvedAsks: 17, OwnComments: 3, Route: "route-1",
			CitingDocuments: 2, BlockRelations: 5, CurrentRelations: 3, TupleRows: 11, DocumentMentions: 2,
			Comments: ItemLinks{Items: 2, Links: 5}, Messages: ItemLinks{Items: 2, Links: 1}, Asks: ItemLinks{Items: 1, Links: 3},
			Artifacts: []Artifact{
				{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 4, Bytes: 4000, TextTarget: true,
					Reads: []VersionRead{{Number: 4, Representation: representationMarkdown, Mime: "text/markdown", Bytes: 1000, Source: sourceRow, Served: true}}},
				{Name: "doc-2", Filename: "doc-2.md", Kind: "doc", Role: "plan", Versions: 3, Bytes: 301},
				{Name: "file-3", Filename: "file-3.pdf", Kind: "file", Versions: 2, Bytes: largestFile + 5000, Mime: "application/pdf",
					Reads: []VersionRead{{Number: 2, Representation: representationBytes, Mime: "application/pdf", Bytes: largestFile, Source: sourceObject, Served: true}}},
				{Name: "file-4", Filename: "file-4.json", Kind: "file", Versions: 1, Bytes: 40000, Mime: "application/json",
					Reads: []VersionRead{{Number: 1, Representation: representationBytes, Mime: "application/json", Bytes: 40000, Source: sourceObject, Served: true, GzipBytes: 9000}}},
			},
		},
		{
			Source: "TestSeedIssueShape's checked list: a project's documents",
			Artifacts: []Artifact{
				{Name: "doc-5", Filename: "doc-5.md", Kind: "doc", OwnerKind: ownerProject, Owner: "PRJA", Versions: 2, Bytes: 120},
				{Name: "doc-6", Filename: "doc-6.md", Kind: "doc", OwnerKind: ownerProject, Owner: "PRJA", Versions: 2, Bytes: 4096 + 50,
					Reads: []VersionRead{
						{Number: 1, Representation: representationBytes, Mime: "application/pdf", Bytes: 4096, Source: sourceObject, Served: true},
						{Number: 2, Representation: representationMarkdown, Mime: "text/markdown", Bytes: 50, Source: sourceRow, Served: true},
					}},
			},
		},
		{
			Source: "TestSeedIssueShape's checked list: a session's picture",
			Artifacts: []Artifact{
				{Name: "file-7", Filename: "file-7.png", Kind: "image", OwnerKind: ownerSession, Owner: "session-1", Versions: 2, Newest: 5, Bytes: 877,
					Reads: []VersionRead{
						{Number: 4, Representation: representationBytes, Mime: "image/png", Bytes: 100, Source: sourceObject},
						{Number: 5, Representation: representationBytes, Mime: "image/png", Bytes: 777, Source: sourceObject, Served: true},
					}},
			},
		},
	}, factsShapes()...)
}

// checkTheRefusals holds refusal to every rule it states: the checked shapes are refused
// nothing, each change below breaks one rule and is refused by that rule's words, and each shape
// production holds that the seed before refused (the census's README, "What it could not
// compute") is refused nothing, so a rule taken out of refusal, or one that refuses what it should
// not, fails here.
func checkTheRefusals(t *testing.T) {
	if refusal := asOneObjectFile(checkedShape()).refusal(); refusal != "" {
		t.Fatalf("the checked shape is refused: %s", refusal)
	}
	if refusal := shapesRefusal(checkedShapes()); refusal != "" {
		t.Fatalf("the checked list is refused: %s", refusal)
	}
	oneObject := func(change func(*Shape)) func() Shape {
		return func() Shape {
			shape := asOneObjectFile(checkedShape())
			change(&shape)
			return shape
		}
	}
	listed := func(index int, change func(*Shape)) func() Shape {
		return func() Shape {
			shape := checkedShapes()[index]
			change(&shape)
			return shape
		}
	}
	for _, refused := range []struct {
		shape func() Shape
		want  string
	}{
		{oneObject(func(s *Shape) { s.Docs = -1 }), "docs is below 0"},
		{oneObject(func(s *Shape) { s.Files = -1 }), "files is below 0"},
		{oneObject(func(s *Shape) { s.Images = -1 }), "images is below 0"},
		{oneObject(func(s *Shape) { s.Versions = -1 }), "versions is below 0"},
		{oneObject(func(s *Shape) { s.VersionBytes = -1 }), "version_bytes is below 0"},
		{oneObject(func(s *Shape) { s.Children = -1 }), "children is below 0"},
		{oneObject(func(s *Shape) { s.BlockedIssues = -1 }), "blocked_issues is below 0"},
		{oneObject(func(s *Shape) { s.OpenAsks = -1 }), "open_asks is below 0"},
		{oneObject(func(s *Shape) { s.AnsweredAsks = -1 }), "answered_asks is below 0"},
		{oneObject(func(s *Shape) { s.ResolvedAsks = -1 }), "resolved_asks is below 0"},
		{oneObject(func(s *Shape) { s.OwnComments = -1 }), "own_comments is below 0"},
		{oneObject(func(s *Shape) { s.CitingDocuments = -1 }), "citing_documents is below 0"},
		{oneObject(func(s *Shape) { s.BlockRelations = -1 }), "block_relations is below 0"},
		{oneObject(func(s *Shape) { s.CurrentRelations = -1 }), "current_relations is below 0"},
		{oneObject(func(s *Shape) { s.TupleRows = -1 }), "tuple_rows is below 0"},
		{oneObject(func(s *Shape) { s.DocumentMentions = -1 }), "document_mentions is below 0"},
		{oneObject(func(s *Shape) { s.LargestVersions = []int{5, 0} }), "largest_versions holds a document of no version"},
		{oneObject(func(s *Shape) { s.Docs, s.LargestVersions = 0, nil }), "docs must be at least 1: the versions go round the issue's documents"},
		{oneObject(func(s *Shape) { s.LargestVersions = []int{5, 3, 2, 1} }), "largest_versions names more documents than docs"},
		// The fewest versions are the largest documents' eight and one for each of the other
		// document, the two files and the picture: twelve.
		{oneObject(func(s *Shape) { s.Versions = 11 }), "versions is fewer than largest_versions and one for every other document and file"},
		// Every document in largest_versions: their ten and one for each of the two files and the
		// picture leave one of the fourteen versions to no document.
		{oneObject(func(s *Shape) { s.LargestVersions = []int{5, 3, 2} }), "versions is more than largest_versions and one for every file, with no document left to take the rest"},
		{oneObject(func(s *Shape) { s.Artifacts = checkedShapes()[0].Artifacts }), "a shape names its issue's artifacts by docs, files, images and versions or by artifacts, not both"},
		{oneObject(func(s *Shape) { s.CurrentRelations = 6 }), "current_relations is more than block_relations"},
		{oneObject(func(s *Shape) { s.TupleRows = 4 }), "tuple_rows must be at least block_relations, a tuple for each relation"},
		{oneObject(func(s *Shape) { s.CitingDocuments, s.DocumentMentions = 0, 0 }), "block_relations needs at least one citing document"},
		{oneObject(func(s *Shape) { s.CitingDocuments = 6 }), "citing_documents is more than block_relations, and a citing document holds a block that states one"},
		{oneObject(func(s *Shape) { s.DocumentMentions = 3 }), "document_mentions needs a citing document with a current block for each"},
		{oneObject(func(s *Shape) { s.CurrentRelations, s.TupleRows = 1, 6 }), "document_mentions needs a citing document with a current block for each"},
		{oneObject(func(s *Shape) { s.Comments = ItemLinks{Items: -1, Links: 0} }), "comments needs an item for its links"},
		{oneObject(func(s *Shape) { s.Messages = ItemLinks{Items: 0, Links: 1} }), "messages needs an item for its links"},
		{oneObject(func(s *Shape) { s.Key = "SHAPE" }), `key "SHAPE" is no issue key`},
		{oneObject(func(s *Shape) { s.SourcesProject = "src" }), `sources_project "src" is no project key`},
		{oneObject(func(s *Shape) { s.Subtree = &Subtree{Depth: 3, Size: 3} }), "subtree is smaller than its children and one issue at each level below them"},
		{oneObject(func(s *Shape) { s.Subtree = &Subtree{Depth: 1, Size: 3} }), "subtree holds issues below its children at a depth of 1"},
		{oneObject(func(s *Shape) { s.Children, s.Subtree = 0, &Subtree{Depth: 1, Size: 1} }), "subtree holds issues under an issue with no children"},
		{oneObject(func(s *Shape) { s.Subtree = &Subtree{Depth: 33, Size: 40} }), "subtree is deeper than refs.IssueDepthCap, 32"},
		{oneObject(func(s *Shape) { s.Claim = &Claim{Kind: "robot", Holder: "x"} }), `claim kind "robot" is neither session nor person`},
		{oneObject(func(s *Shape) { s.Claim = &Claim{Kind: "session", Holder: "a b"} }), `claim holder "a b" is no session id`},
		{oneObject(func(s *Shape) { s.Route = "session:abc" }), `route "session:abc" is no route placeholder (route-<n>)`},
		{listed(1, func(s *Shape) { s.OpenAsks = 1 }), "a shape with no key holds artifacts alone, and states nothing of an issue"},
		{listed(1, func(s *Shape) { s.Artifacts = nil }), "a shape with no key holds no artifact"},
		{listed(1, func(s *Shape) { s.Artifacts[0].OwnerKind = "" }), "artifact doc-5 names no owner"},
		{listed(1, func(s *Shape) { s.Artifacts[1].Name = "doc-5" }), "artifact doc-5 of project PRJA is named twice"},
		{listed(1, func(s *Shape) { s.Artifacts[0].Name = "Doc 5" }), "artifact Doc 5 of project PRJA: a slug of lower-case letters and digits and a filename are needed"},
		{listed(1, func(s *Shape) { s.Artifacts[0].Kind = "video" }), `artifact doc-5 of project PRJA: kind "video" is not doc, file or image`},
		{listed(2, func(s *Shape) { s.Artifacts[0].Kind = "doc" }), "artifact file-7 of session session-1: a session holds files and images only"},
		{listed(1, func(s *Shape) { s.Artifacts[0].Primary = true }), "artifact doc-5 of project PRJA: only an issue's document is primary"},
		{listed(0, func(s *Shape) { s.Artifacts[1].Role = "notes" }), `artifact doc-2 of issue PRJA-1: role "notes" is no document role`},
		{listed(1, func(s *Shape) { s.Artifacts[0].Role = "plan" }), "artifact doc-5 of project PRJA: only an issue's document plays a role"},
		{listed(0, func(s *Shape) { s.Artifacts[2].TextTarget = true }), "artifact file-3 of issue PRJA-1: a text target is a document with a version"},
		{listed(0, func(s *Shape) { s.Artifacts[2].Reads[0].Number = 3 }), "artifact file-3 of issue PRJA-1: it reads version 3 of 1 to 2"},
		{listed(0, func(s *Shape) { s.Artifacts[2].Newest = 1 }), "artifact file-3 of issue PRJA-1: its newest version, 1, is below its count of 2 versions"},
		{listed(2, func(s *Shape) { s.Artifacts[0].Reads[1].Number = 4 }), "artifact file-7 of session session-1: it reads version 4 twice"},
		{listed(2, func(s *Shape) { s.Artifacts[0].Reads[0].Representation = representationMarkdown }), "artifact file-7 of session session-1: version 4 is markdown of a image"},
		{listed(2, func(s *Shape) { s.Artifacts[0].Reads[1].Source = sourceNone }), "artifact file-7 of session session-1: version 5 is served and its bytes are nowhere"},
		{listed(0, func(s *Shape) {
			s.Artifacts[2].Reads[0].Bytes = maxServedBytes + 1
			s.Artifacts[2].Bytes = maxServedBytes + 5001
		}), "artifact file-3 of issue PRJA-1: version 2 is served at 26214401 bytes, past the store's 26214400"},
		{listed(0, func(s *Shape) { s.Artifacts[2].Bytes = 100 }), "artifact file-3 of issue PRJA-1: bytes 100 is less than the 21148902 of the versions it reads"},
		{listed(2, func(s *Shape) { s.Artifacts[0].Bytes = 900 }), "artifact file-7 of session session-1: bytes 900 is not the 877 of its versions, every one of which it reads"},
		{listed(4, func(s *Shape) { s.Facts = &IssueFacts{} }), "a shape with no key holds artifacts alone, and states nothing of an issue"},
		{listed(3, func(s *Shape) { s.Facts.Labels = -1 }), "facts.labels is below 0"},
		{listed(3, func(s *Shape) { s.Facts.Children[0].Needs = -1 }), "facts.children[0].needs is below 0"},
		{listed(3, func(s *Shape) { priority := 4; s.Facts.Priority = &priority }), "facts.priority 4 is outside 0 to 3"},
		{listed(3, func(s *Shape) { s.Facts.Tasks.Done = 6 }), "facts.tasks.done is more than facts.tasks.total"},
		{listed(3, func(s *Shape) { s.Facts.Ancestors = make([]AncestorFacts, 33) }), "facts.ancestors holds 33 issues, past refs.IssueDepthCap, 32"},
		{listed(3, func(s *Shape) { draft := "draft"; s.Facts.PullRequest = &draft }), `facts.pull_request "draft" is not open, merged or closed`},
		{listed(3, func(s *Shape) { s.Facts.Route.Form = "queue" }), "facts.route {Form:queue Holder:unresponsive} is no form of role, session or other held live, unresponsive or absent"},
		{listed(3, func(s *Shape) { s.Facts.Advances.Live = 3 }), "facts.advances.live is more than its tuples"},
		{listed(3, func(s *Shape) { zero := 0; s.Facts.Advances.Answered = &zero }),
			"facts.advances.answered 0 is below 1, the live advances of its largest level"},
		{listed(3, func(s *Shape) { four := 4; s.Facts.Advances.Answered = &four }),
			"facts.advances.answered 4 is above 3, the live advances of every level together"},
		{listed(3, func(s *Shape) { s.Facts.Ancestors[2].Components.Reason = false }), "facts.ancestors[2].components is of mode none, which a reason goes with"},
		{listed(3, func(s *Shape) { s.Facts.DesignGates[1].Step = "review" }), `facts.design_gates names the step "review", not decisions, criteria or spec`},
		{listed(3, func(s *Shape) { s.Facts.Asks[0].State = "waiting" }), `facts.asks[0].state "waiting" is not open, answered or resolved`},
		{listed(3, func(s *Shape) {
			for index := range 6 {
				s.Artifacts[index].TextTarget = true
			}
		}), "facts.asks[2] makes open block asks, and the issue holds no document the run's writes do not upload to hold their blocks"},
		{listed(3, func(s *Shape) { s.OwnComments = 6 }), "facts.asks reply 7 times, more than own_comments, 6, which counts every reply"},
		{listed(3, func(s *Shape) { s.Artifacts[0].Facts.Authors[0].Authors = json.RawMessage(`{"kind":"user"}`) }),
			"artifact doc-1 of issue PRJB-1: authors group 0's authors are neither a list nor null"},
		{listed(3, func(s *Shape) { s.Artifacts[6].Facts.Approval = &ApprovalFacts{} }), "artifact file-7 of issue PRJB-1: only a document has an approval"},
		{listed(3, func(s *Shape) { s.Artifacts[1].Facts.Approval.Latest.Behind = 3 }),
			"artifact doc-2 of issue PRJB-1: its latest review is 3 versions behind its newest, 3"},
		{listed(4, func(s *Shape) { s.Artifacts[0].Facts.Approval.Request.Documents = 0 }),
			"artifact doc-8 of project PRJB: an approval request names a document and no fewer than 0 replies"},
	} {
		if got := refused.shape().refusal(); got != refused.want {
			t.Errorf("a shape that breaks the rule %q is refused %q", refused.want, got)
		}
	}
	// Each shape production holds that the seed before refused, and two artifacts of one name whose
	// owners, a project and a session, share a key and an id: written now.
	for _, kept := range []struct {
		holds string
		shape func() Shape
	}{
		{"a relation with more than one older tuple", oneObject(func(s *Shape) { s.TupleRows = 9 })},
		{"an item citing from three or more blocks", oneObject(func(s *Shape) { s.Asks = ItemLinks{Items: 1, Links: 3} })},
		{"a held mention with no current block", oneObject(func(s *Shape) { s.Messages = ItemLinks{Items: 2, Links: 1} })},
		{"document mentions beside fewer current relations than citing documents",
			oneObject(func(s *Shape) { s.CurrentRelations, s.TupleRows, s.DocumentMentions = 1, 6, 1 })},
		{"an artifact with no version", listed(1, func(s *Shape) { s.Artifacts[0].Versions, s.Artifacts[0].Bytes = 0, 0 })},
		{"a project's document and a session's picture of one name, the session's id the project's key", listed(1, func(s *Shape) {
			s.Artifacts = append(s.Artifacts, Artifact{Name: "doc-5", Filename: "doc-5.png", Kind: "image", OwnerKind: ownerSession, Owner: "PRJA", Versions: 1, Bytes: 1})
		})},
		{"an ancestor of another project nearer than one of the issue's", listed(3, func(s *Shape) {
			s.Facts.Ancestors = []AncestorFacts{{SameProject: false}, {SameProject: true, Priority: true}}
		})},
		{"as many ancestors as the walks climb", listed(3, func(s *Shape) { s.Facts.Ancestors = make([]AncestorFacts, 32) })},
		{"an approval naming more documents than its issue holds, the rest removed", listed(3, func(s *Shape) {
			s.Facts.Asks[1].ApprovalDocuments = 7
		})},
		{"a project's approval request naming more documents than its project holds", listed(4, func(s *Shape) {
			s.Artifacts[0].Facts.Approval.Request.Documents = 3
		})},
		{"a resolved block ask of an issue all of whose documents the writes upload", listed(3, func(s *Shape) {
			for index := range 6 {
				s.Artifacts[index].TextTarget = true
			}
			s.Facts.Asks[2].State = "resolved"
		})},
	} {
		if got := kept.shape().refusal(); got != "" {
			t.Errorf("a shape that holds %s, which production holds, is refused %q", kept.holds, got)
		}
	}
}

// checkedBucket is the bucket of the check's file store.
const checkedBucket = "seed-issue-shape"

// checkTheCounts seeds the checked list and a copy of the one-object shape for each project the
// check seeds (checkedProjects, or those ISSUE_SHAPE_PROJECTS names) into a database of the
// test's own, with a file store of its own, and holds each count the seed reads back to what the
// shapes imply (wantCounts, artifactMismatches, checkTheArtifactReadBack): the copies share one
// database, so a statement that wrote a project's key rather than binding it, and a read-back that
// read another copy's rows, fail here. It checks that every issue of a copy holds a primary
// document, that the seed left no block index owed but the text targets' (checkTheBlockIndex), and
// reads the checked list back through Dispatch's own routes, on a server over the same database
// and file store (checkTheReads).
func checkTheCounts(t *testing.T) {
	projects, err := seededProjects(os.Getenv(projectsEnv), checkedProjects)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	filestest.ServeS3(t, checkedBucket)
	fileStore, err := files.Open(t.Context(), checkedBucket)
	if err != nil {
		t.Fatal(err)
	}
	shapes := append(checkedShapes(), asProjectCopies(checkedShape(), projects)...)
	report, err := seed(t.Context(), database, fileStore, shapes)
	if err != nil {
		t.Fatal(err)
	}
	for _, mismatch := range report.Mismatches {
		t.Errorf("read back: %s", mismatch)
	}
	if issues := 3 + len(projects); len(report.Issues) != issues || report.Written.Objects != 4 {
		t.Errorf("the report names %d issues and %d served objects, want %d and 4: %+v", len(report.Issues), report.Written.Objects, issues, report)
	}
	// Each copy keeps the layout the seed of one project gives it: its sources under <project>-2
	// and its children <project>-3 and <project>-4.
	for _, project := range projects {
		var host, firstChild string
		if err := database.Pool.QueryRow(t.Context(), `
			select (select issue_key from artifacts where slug = 'cite-1' and project_key = $1),
			       (select key from issues where parent_key = $1 || '-1' order by number limit 1)`, project).Scan(&host, &firstChild); err != nil {
			t.Fatal(err)
		}
		if host != project+"-2" || firstChild != project+"-3" {
			t.Errorf("the copy in %s has its sources under %s and its first child %s, want %s-2 and %s-3", project, host, firstChild, project, project)
		}
	}
	var bare []string
	rows, err := database.Pool.Query(t.Context(), `
		select i.key from issues i
		where i.project_key = any($1) and not exists (select 1 from artifacts a where a.issue_key = i.key and a.is_primary)
		order by i.key`, projects)
	if err == nil {
		bare, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(bare) > 0 {
		t.Errorf("the copies' issues %q hold no primary document, and every issue a create writes holds one", bare)
	}
	// Each document's versions are one second apart over its history, its newest last.
	var spread, versions int
	if err := database.Pool.QueryRow(t.Context(), `
		select extract(epoch from max(v.created_at) - min(v.created_at))::int, count(*)
		from artifact_versions v join artifacts a on a.id = v.artifact_id where a.ref_key = 'PRJA-1/doc-2'`).Scan(&spread, &versions); err != nil {
		t.Fatal(err)
	}
	if versions != 3 || spread != 2 {
		t.Errorf("PRJA-1/doc-2 holds %d versions over %d s, want 3 over 2 s", versions, spread)
	}
	t.Logf("the seed of the checked shapes reads back %+v", report)
	checkTheBlockIndex(t, database, shapes, report.Written)
	checkTheArtifactReadBack(t, database, shapes)
	checkTheReads(t, newReadServer(t, database, fileStore), database)
}

// checkTheArtifactReadBack holds artifactMismatches, over the seeded database, to naming an
// artifact whose stored count of versions (its row of artifact_version_counts) is not its count of
// versions by that count, to naming none for an artifact with no row, a count not stored yet that
// every reader counts with count(*), and to reading the artifacts of a schema before
// artifact_version_counts (migration 20261203071000), the base build's, at which
// ISSUE_SHAPE_MIGRATE_THROUGH seeds: each in a transaction rolled back after it, the last with the
// table dropped.
func checkTheArtifactReadBack(t *testing.T, database *store.Store, shapes []Shape) {
	ctx := t.Context()
	const doc5 = `(select id from artifacts where ref_key = 'PRJA/doc-5')`
	for _, row := range []struct {
		change string
		want   []string
	}{
		{`update artifact_version_counts set version_count = 99 where artifact_id = ` + doc5,
			[]string{"artifact PRJA/doc-5: a doc of 2 versions (version_count 99), and the shape gives a doc of 2"}},
		{`delete from artifact_version_counts where artifact_id = ` + doc5, nil},
		{`drop table artifact_version_counts`, nil},
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, row.change); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: %v", row.change, err)
		}
		lines, err := artifactMismatches(ctx, tx, shapes)
		if rollback := tx.Rollback(ctx); rollback != nil {
			t.Fatal(rollback)
		}
		if err != nil || !slices.Equal(lines, row.want) {
			t.Errorf("the artifacts read back after %s = %q, %v; want %q", row.change, lines, err, row.want)
		}
	}
}

// checkedServerURL is the URL the check's server names itself by.
const checkedServerURL = "https://dispatch.example"

// checkedListenerURL is the listener the check's server names, where nothing listens.
const checkedListenerURL = "http://127.0.0.1:1"

// newReadServer is Dispatch's API over database and fileStore, with the shared agent token
// agent-token and the header identity of the person alice, as the API's own tests build it. It
// names a listener, as the deployed server always does (ENVOY_URL's default), at an address
// nothing answers: a read of a route or a claim then judges by the route roster the seed stores
// (writeRoster), which stays fresh and is never fetched again, as a seeded stack reads it.
func newReadServer(t *testing.T, database *store.Store, fileStore files.Store) http.Handler {
	t.Helper()
	ctx := t.Context()
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(ctx, "alice"); err != nil {
		t.Fatalf("record alice: %v", err)
	}
	caller := identity.HeaderIdentity{People: people}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: caller, Origins: text.NewOrigins(checkedServerURL), Settle: time.Hour})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatal(err)
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: caller, AgentTokens: tokens, ServerURL: checkedServerURL,
		Docs: documents, Events: broker, Files: fileStore, EnvoyURL: checkedListenerURL,
	})
	if err != nil {
		t.Fatalf("build the API's dependencies: %v", err)
	}
	mux := http.NewServeMux()
	t.Cleanup(api.Register(mux, t.Context(), deps).Wait)
	return mux
}

// read sends a GET of target to handler, as alice where person is set and under the agent token
// otherwise, and answers the response.
func read(t *testing.T, handler http.Handler, target string, person bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if person {
		request.Header.Set("X-Dispatch-User", "alice")
	} else {
		request.Header.Set("Authorization", "Bearer agent-token")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// readJSON reads target and decodes its 200 answer into a T.
func readJSON[T any](t *testing.T, handler http.Handler, target string, person bool) T {
	t.Helper()
	response := read(t, handler, target, person)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
	}
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode GET %s: %v", target, err)
	}
	return value
}

// checkTheReads reads the checked list back through Dispatch's routes: PRJA-1's asks by state
// (GET /api/v1/issues/{key}/asks, by its node's state as every read of an ask picks it), so a
// seed whose open count matches and whose total does not fails; each served version by a
// download, its content type and its length, from the file store or the row, and the JSON
// file's gzip size, which is the size of the server's own gzip answer of it; the project's and the
// session's lists; the issue's v1 read, whose route the roster read answers a route_status for,
// with no claim; the issue at a cut after its creation, which the read finds, and before it,
// which it does not; and every fact of the facts shapes (checkTheFacts).
func checkTheReads(t *testing.T, handler http.Handler, database *store.Store) {
	type askRow struct {
		State string `json:"state"`
	}
	states := map[string]int{}
	for _, state := range []string{"open", "answered", "all"} {
		rows := readJSON[[]askRow](t, handler, "/api/v1/issues/PRJA-1/asks?state="+state, false)
		states[state] = len(rows)
		for _, row := range rows {
			if state != "all" && row.State != state {
				t.Errorf("GET asks?state=%s answers an ask in state %s", state, row.State)
			}
			if state == "all" {
				states["row "+row.State]++
			}
		}
	}
	if states["open"] != 0 || states["answered"] != 40 || states["all"] != 57 || states["row resolved"] != 17 {
		t.Errorf("PRJA-1's asks read back as %v; want none open, 40 answered and 17 resolved of 57", states)
	}
	id := func(ref string) string {
		var id string
		if err := database.Pool.QueryRow(t.Context(), `select id::text from artifacts where ref_key = $1`, ref).Scan(&id); err != nil {
			t.Fatalf("find %s: %v", ref, err)
		}
		return id
	}
	for _, download := range []struct {
		ref    string
		number int
		mime   string
		size   int
	}{
		{"PRJA-1/file-3", 2, "application/pdf", largestFile},
		{"PRJA-1/file-4", 1, "application/json", 40000},
		{"PRJA/doc-6", 1, "application/pdf", 4096},
		{"PRJA/doc-6", 2, "text/markdown; charset=utf-8", 50},
		{"agent/session-1/file-7", 5, "image/png", 777},
	} {
		target := "/api/v1/artifacts/" + id(download.ref) + "/versions/" + strconv.Itoa(download.number) + "?download=true"
		response := read(t, handler, target, false)
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != download.mime ||
			len(body) != download.size || response.Header().Get("Content-Length") != strconv.Itoa(download.size) {
			t.Errorf("a download of version %d of %s answers %d, %q, %d bytes (Content-Length %s); want 200, %q, %d bytes",
				download.number, download.ref, response.Code, response.Header().Get("Content-Type"), len(body),
				response.Header().Get("Content-Length"), download.mime, download.size)
		}
		if download.ref == "PRJA-1/file-4" {
			if got := gzipSize(body); got < 9000*95/100 || got > 9000*105/100 {
				t.Errorf("the JSON file's bytes gzip to %d bytes, want within 5%% of 9000", got)
			}
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.Header.Set("Authorization", "Bearer agent-token")
			request.Header.Set("Accept-Encoding", "gzip")
			compressed := httptest.NewRecorder()
			handler.ServeHTTP(compressed, request)
			if compressed.Header().Get("Content-Encoding") != "gzip" || int64(compressed.Body.Len()) != gzipSize(body) {
				t.Errorf("the JSON file's answer to a caller that takes gzip is %d bytes (Content-Encoding %q), and gzipSize gives its bytes %d",
					compressed.Body.Len(), compressed.Header().Get("Content-Encoding"), gzipSize(body))
			}
		}
	}
	// The project's list answers every artifact of the project but an issue's primary document
	// (listProjectArtifacts): PRJA-1's plan document and two files, and the project's two.
	if got := readJSON[[]json.RawMessage](t, handler, "/api/v1/projects/PRJA/artifacts", false); len(got) != 5 {
		t.Errorf("PRJA's list answers %d artifacts, want 5", len(got))
	}
	if got := readJSON[[]json.RawMessage](t, handler, "/api/v1/agents/session-1/artifacts", true); len(got) != 1 {
		t.Errorf("session-1's list answers %d artifacts, want 1", len(got))
	}
	type issueRead struct {
		Key         string          `json:"key"`
		RouteStatus *string         `json:"route_status"`
		Claim       json.RawMessage `json:"claim"`
	}
	issue := readJSON[issueRead](t, handler, "/api/v1/issues/PRJA-1", false)
	if issue.RouteStatus == nil || string(issue.Claim) != "null" {
		t.Errorf("PRJA-1's v1 read answers route_status %v and claim %s; want a route_status, since its route reads the roster, and no claim",
			issue.RouteStatus, issue.Claim)
	}
	after := checkedCreatedAt.Add(time.Hour).Format(time.RFC3339)
	if atCut := readJSON[issueRead](t, handler, "/api/v1/issues/PRJA-1?as_of="+after, false); atCut.Key != "PRJA-1" {
		t.Errorf("PRJA-1 read at %s, after its creation, answers %+v", after, atCut)
	}
	before := checkedCreatedAt.Add(-time.Hour).Format(time.RFC3339)
	if response := read(t, handler, "/api/v1/issues/PRJA-1?as_of="+before, false); response.Code != http.StatusNotFound {
		t.Errorf("PRJA-1 read at %s, before its creation, answers %d %s; want 404", before, response.Code,
			strings.TrimSpace(response.Body.String()))
	}
	// The seed dates project PRJA by its earliest issue (datedProjects), PRJA-1 at checkedCreatedAt,
	// so its list read at a cut after that answers, as production's lists of a project read at a cut
	// after its content do; dated at the seed's own run, the read answers 404 PROJECT_NOT_FOUND.
	if response := read(t, handler, "/api/v1/projects/PRJA/artifacts?as_of="+after, false); response.Code != http.StatusOK {
		t.Errorf("project PRJA's list read at %s, after its first issue, answers %d %s; want 200", after, response.Code,
			strings.TrimSpace(response.Body.String()))
	}
	checkTheFacts(t, handler, database)
	checkTheWritesPaths(t, handler, database)
}

// checkTheWritesPaths holds the seed to the two ways the run's writes (loadgen issue-reads-writes)
// finish a text target over it: an upload through the stack's route of the document the seed left
// the newest version of writes that version (PRJA-1's doc-1, of whose four versions the seed wrote
// three) and a text read then answers it, settled; and a stored history copied from another
// document, an upload of the text the live state is to hold, makes the text read of a document the
// seed wrote no live state for (PRJA-1's doc-2) answer that text, settled at its version 2 once
// that version's row holds it.
func checkTheWritesPaths(t *testing.T, handler http.Handler, database *store.Store) {
	ctx := t.Context()
	upload := func(owner, name, content string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"name": name, "content": content, "actor": map[string]string{"kind": "session", "id": "loadgen-issue-reads-writes"}})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, owner+"/artifacts", strings.NewReader(string(body)))
		request.Header.Set("Authorization", "Bearer agent-token")
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code/100 != 2 {
			t.Fatalf("upload %s to %s: %d %s", name, owner, response.Code, response.Body.String())
		}
	}
	id := func(ref string) string {
		var id string
		if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where ref_key = $1`, ref).Scan(&id); err != nil {
			t.Fatalf("find %s: %v", ref, err)
		}
		return id
	}
	type text struct {
		Markdown  string `json:"markdown"`
		Unsettled bool   `json:"unsettled"`
		Version   *int   `json:"version"`
	}
	upload("/api/v1/issues/PRJA-1", "doc-1", "The newest version of the shaped issue's spec.\n")
	if got := readJSON[text](t, handler, "/api/v1/artifacts/"+id("PRJA-1/doc-1")+"/text", false); got.Unsettled || got.Version == nil || *got.Version != 4 {
		t.Errorf("PRJA-1's doc-1 after the upload reads as version %v, unsettled %v; want its version 4, settled", got.Version, got.Unsettled)
	}
	upload("/api/v1/projects/PRJA", "live-scratch", "The live text of an older version.\n")
	target, scratch := id("PRJA-1/doc-2"), id("PRJA/live-scratch")
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{
		`select pg_advisory_xact_lock(hashtext($1))`,
		`update artifact_versions set markdown = (select markdown from artifact_versions where artifact_id = $2::uuid order by number desc limit 1)
			where artifact_id = $1::uuid and number = 2`,
		`insert into doc_updates (artifact_id, version, update, content_changed)
			select $1::uuid, version, update, content_changed from doc_updates where artifact_id = $2::uuid`,
	} {
		args := []any{target}
		if strings.Contains(statement, "$2") {
			args = append(args, scratch)
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("copy the scratch document's history: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := readJSON[text](t, handler, "/api/v1/artifacts/"+target+"/text", false)
	if got.Markdown != "The live text of an older version.\n" || got.Unsettled || got.Version == nil || *got.Version != 2 {
		t.Errorf("PRJA-1's doc-2 with the copied history reads %q as version %v, unsettled %v; want that text at its version 2, settled",
			got.Markdown, got.Version, got.Unsettled)
	}
}
