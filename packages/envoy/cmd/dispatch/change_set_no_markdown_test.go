//go:build basebuild

// The change set of a document whose versions store no Markdown, read over HTTP from two builds that
// serve one database: the baseline and this head, each the build of a commit the run names
// (named_builds_test.go). It is a build Job's run once the head is a commit, from a clean checkout of
// that commit: the Job builds the baseline from the baseline's own source, stamped with it, and names
// both commits. The change that added this test compares with its fork point with main:
//
//	cd packages/envoy
//	export BASELINE_SHA=049e1bb12952715b7c73b43205527ff503c3ebbb HEAD_SHA=$(git rev-parse HEAD)
//	source=$(mktemp -d) && git -C ../.. archive "$BASELINE_SHA" | tar -x -C "$source"
//	(cd "$source/packages/envoy" && go build -ldflags "-X main.buildCommit=$BASELINE_SHA" -o "$TMPDIR/base-dispatch" ./cmd/dispatch)
//	log="$TMPDIR/TestTheChangeSetRefusesAVersionThatStoresNoMarkdown.log"
//	(
//		set -o pipefail
//		DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" EVIDENCE_DIR="$TMPDIR/evidence" go test -tags basebuild -timeout 30m ./cmd/dispatch -run '^TestTheChangeSetRefusesAVersionThatStoresNoMarkdown$' -count=1 -v 2>&1 | tee "$log" &&
//			grep -q '^--- PASS: TestTheChangeSetRefusesAVersionThatStoresNoMarkdown ' "$log" &&
//			! grep -q -- '--- SKIP' "$log"
//	)
//
// The run passes only where all three hold: go test exits 0, which pipefail keeps through the tee,
// so a test that passes before a TestMain teardown that fails still fails the run; the log holds
// this test's own --- PASS: line; and it holds no --- SKIP. The option is the subshell's alone.
//
// HEAD_SHA is the commit the checkout's files are, which the run holds them to: in a jj checkout
// whose working-copy commit is empty, git rev-parse HEAD names that commit's parent, the commit the
// files are. A later run names its own two commits; its baseline may hold the change already.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// noMarkdownPlanType is the type the plan stored as a file is seeded under, and noMarkdownPlanBytes
// the file, as api's tests seed them (node_version_missing_test.go).
const noMarkdownPlanType = "text/plain; charset=utf-8"

var noMarkdownPlanBytes = []byte("The plan, typed in an editor and saved as plan.txt.\n")

// The Markdown versions the run writes: the plan's version 2, the Markdown upload that makes the
// file the plan, and its version 3; and the version 2 of the notes, whose version 1 is "".
const (
	noMarkdownPlanSecond = "# Plan\n\n## Goal\n\nShip the service.\n"
	noMarkdownPlanThird  = "# Plan\n\n## Goal\n\nShip the service behind a flag.\n\n## Rollout\n\nOne region a day.\n"
	noMarkdownNotes      = "# Launch notes\n\n## Goal\n\nShip it.\n"
)

// noMarkdownDocuments are the three documents the run reads: plan, whose version 1 holds a file's
// bytes in its row and whose versions 2 and 3 are Markdown; lost, whose version 1 stores no
// Markdown, no bytes and no hash and whose version 2 is recorded as ""; and notes, whose version 1
// is recorded as "" and whose version 2 is text.
type noMarkdownDocuments struct {
	plan, lost, notes string
}

// apiPath is one read both APIs serve: the API, "/api/v1" or "/api/v2", whose names a refusal
// carries, and the path with its query.
type apiPath struct {
	api, path string
}

// changeSetReads is the change set from version from to version to of artifactID on both APIs:
// /api/v1's from and to, then /api/v2's version_from and version_to.
func changeSetReads(artifactID string, from, to int) []apiPath {
	return []apiPath{
		{api: "/api/v1", path: fmt.Sprintf("/api/v1/artifacts/%s/changes?from=%d&to=%d", artifactID, from, to)},
		{api: "/api/v2", path: fmt.Sprintf("/api/v2/artifacts/%s/changes?version_from=%d&version_to=%d", artifactID, from, to)},
	}
}

// versionPath is GET of version number of artifactID on api.
func versionPath(api, artifactID string, number int) string {
	return fmt.Sprintf("%s/artifacts/%s/versions/%d", api, artifactID, number)
}

// answerRefusal is the body of a refusal: its code and its message. A body that is none decodes to
// the zero value.
type answerRefusal struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func refusalOf(answer httpAnswer) answerRefusal {
	var refusal answerRefusal
	_ = json.Unmarshal(answer.body, &refusal)
	return refusal
}

// The change set of a version that stores no Markdown is refused, on the head, and nothing a reader
// already had changes. The run serves one database of its own from the baseline and then the head,
// with no file store, each proved to be its commit's build (namedBuildRun.start). The head writes
// the documents through its own API but for the one state no build of today can write, which SQL
// seeds as api's tests do (seedNoMarkdownPlanFile): plan.md stored on an issue as a file, with no
// role. The Markdown upload under plan.md then makes that file the issue's plan document at version
// 2, keeping the file as version 1, and a guarded upload writes version 3. A second issue's plan.md
// is stored the same way, its version 1 then holding no bytes and no hash, and an upload of an empty
// Markdown file makes it the plan at a version 2 recorded as "". A third document is made with no
// content, recorded as "", and then written. The run calls no route but the uploads and the reads,
// so both issues stay as those writes leave them, and the two builds read the same rows.
//
// Every read goes to both builds, on both APIs, and each build's answer is kept as evidence. The
// baseline's answer to a read whose answer this change sets is evidence alone: the head is held to
// the answer the change states, never to the baseline's, which a later baseline that holds the
// change answers alike. Every other read is held to the baseline's answer, byte for byte:
//
//   - the plan's change set from 1 to 2 is 400 NOT_DOCUMENT naming version 1 on the head, never a
//     change set against an empty first version;
//   - from 2 to 3, two Markdown versions, it is the change set both builds answer;
//   - a version the document lacks is 404 NOT_FOUND naming it on both builds, though the other
//     number is a file or stores nothing;
//   - the second plan's change set from 1 to 2 is, on the head, the answer GET of its version 1
//     gives on the same API - 503 FILE_STORE_UNAVAILABLE on /api/v1 and 503 FILE_STORE_UNCONFIGURED
//     on /api/v2, with no file store - and never 200 unchanged; that GET is both builds' alike;
//   - the third document's change set from "" to its text is the change set both builds answer;
//   - GET of the plan's version 1 is the file it was, on both builds: status, type and bytes.
func TestTheChangeSetRefusesAVersionThatStoresNoMarkdown(t *testing.T) {
	ctx := context.Background()
	builds := prepareNamedBuilds(t)
	// Empty, not storetest's clone of this head's migrated template: the baseline migrates it
	// first, and the head then migrates it as a roll does.
	databaseURL := storetest.Empty(t)
	builds.start(t, baselineBuild, databaseURL, dispatchOptions{})
	head := builds.start(t, headBuild, databaseURL, dispatchOptions{})
	for _, role := range []buildRole{baselineBuild, headBuild} {
		health := builds.get(t, role, "/healthz")
		var reported struct {
			Files *bool `json:"files"`
		}
		if err := json.Unmarshal(health.body, &reported); err != nil {
			t.Fatalf("decode the %s build's /healthz: %v: %s", role.name, err, health)
		}
		if reported.Files != nil {
			couldNotRun(t, fmt.Sprintf("the %s build reports a file store on /healthz: %s; the 503s this run reads are those of a server with none", role.name, health))
		}
	}
	documents := seedNoMarkdownDocuments(t, ctx, head, databaseURL)

	// A version that stores a file: refused from its row, whatever the bytes.
	for _, read := range changeSetReads(documents.plan, 1, 2) {
		baseline := builds.get(t, baselineBuild, read.path)
		answer := builds.get(t, headBuild, read.path)
		t.Logf("GET %s: the baseline answers %s", read.path, baseline)
		if refusal := refusalOf(answer); answer.status != http.StatusBadRequest || refusal.Code != "NOT_DOCUMENT" || !strings.Contains(refusal.Error, "version 1") {
			t.Errorf("GET %s: the head answers %s; want 400 NOT_DOCUMENT naming version 1, never a change set against an empty first version", read.path, answer)
		}
	}
	// Two Markdown versions of the same document: Goal reworded, Rollout added.
	for _, read := range changeSetReads(documents.plan, 2, 3) {
		requireTheSameChangeSet(t, read.path, changeSet{
			ArtifactID: documents.plan, From: 2, To: 3,
			Sections: []changeSetSection{{Heading: "Goal", Occurrence: 0, Change: "changed"}, {Heading: "Rollout", Occurrence: 0, Change: "added"}},
			Blocks:   []changeSetBlock{},
		}, builds.get(t, baselineBuild, read.path), builds.get(t, headBuild, read.path))
	}
	// A number the document has no version of, beside a version that stores a file and one that
	// stores nothing: the number decides first, on both builds.
	for _, document := range []string{documents.plan, documents.lost} {
		for _, read := range changeSetReads(document, 1, 9) {
			baseline := builds.get(t, baselineBuild, read.path)
			answer := builds.get(t, headBuild, read.path)
			if refusal := refusalOf(answer); answer.status != http.StatusNotFound || refusal.Code != "NOT_FOUND" || refusal.Error != "the document has no version 9" {
				t.Errorf("GET %s: the head answers %s; want 404 NOT_FOUND, the document has no version 9", read.path, answer)
			}
			requireTheSameAnswer(t, read.path, baseline, answer)
		}
	}
	// A version that stores nothing: the head answers what GET of that version answers.
	unavailable := map[string]string{"/api/v1": "FILE_STORE_UNAVAILABLE", "/api/v2": "FILE_STORE_UNCONFIGURED"}
	for _, read := range changeSetReads(documents.lost, 1, 2) {
		version := versionPath(read.api, documents.lost, 1)
		served := builds.get(t, headBuild, version)
		requireTheSameAnswer(t, version, builds.get(t, baselineBuild, version), served)
		baseline := builds.get(t, baselineBuild, read.path)
		answer := builds.get(t, headBuild, read.path)
		t.Logf("GET %s: the baseline answers %s", read.path, baseline)
		refusal, servedRefusal := refusalOf(answer), refusalOf(served)
		if answer.status != http.StatusServiceUnavailable || refusal.Code != unavailable[read.api] {
			t.Errorf("GET %s: the head answers %s; want 503 %s, as a server with no file store answers a version that stores nothing, and never 200 unchanged",
				read.path, answer, unavailable[read.api])
		}
		if answer.status != served.status || refusal != servedRefusal {
			t.Errorf("GET %s: the head answers %s; want what it answers GET %s with, %s", read.path, answer, version, served)
		}
	}
	// A version recorded as "" is a text like any other: the later version adds the title above
	// every section, the run before the first section, and Goal.
	for _, read := range changeSetReads(documents.notes, 1, 2) {
		requireTheSameChangeSet(t, read.path, changeSet{
			ArtifactID: documents.notes, From: 1, To: 2,
			Sections: []changeSetSection{
				{Heading: "", Occurrence: 0, Change: "added", Place: "before_first_section"},
				{Heading: "Goal", Occurrence: 0, Change: "added"},
			},
			Blocks: []changeSetBlock{},
		}, builds.get(t, baselineBuild, read.path), builds.get(t, headBuild, read.path))
	}
	// The compatibility control: the file the plan was is still served as that file.
	for _, path := range []string{
		versionPath("/api/v1", documents.plan, 1), versionPath("/api/v1", documents.plan, 1) + "?blocks=true", versionPath("/api/v2", documents.plan, 1),
	} {
		baseline := builds.get(t, baselineBuild, path)
		answer := builds.get(t, headBuild, path)
		if answer.status != http.StatusOK || answer.header.Get("Content-Type") != noMarkdownPlanType || !bytes.Equal(answer.body, noMarkdownPlanBytes) {
			t.Errorf("GET %s: the head answers %d %q %q; want 200 and the %q bytes %q", path, answer.status, answer.header.Get("Content-Type"), answer.body,
				noMarkdownPlanType, noMarkdownPlanBytes)
		}
		requireTheSameAnswer(t, path, baseline, answer)
	}
}

// requireTheSameAnswer fails the test unless the head answered path as the baseline did: the same
// status, the same type and the same body, byte for byte.
func requireTheSameAnswer(t *testing.T, path string, baseline, head httpAnswer) {
	t.Helper()
	if head.status != baseline.status || head.header.Get("Content-Type") != baseline.header.Get("Content-Type") || !bytes.Equal(head.body, baseline.body) {
		t.Errorf("GET %s: the head answers %d %q %q, the baseline %d %q %q; want the same answer from both",
			path, head.status, head.header.Get("Content-Type"), head.body, baseline.status, baseline.header.Get("Content-Type"), baseline.body)
	}
}

// changeSet is a change set as a caller decodes the route's JSON: the document and the two versions
// it read, its two flags, and what it names changed.
type changeSet struct {
	ArtifactID   string             `json:"artifact_id"`
	From         int                `json:"from"`
	To           int                `json:"to"`
	DecisionOnly bool               `json:"decision_only"`
	Unchanged    bool               `json:"unchanged"`
	Sections     []changeSetSection `json:"sections"`
	Blocks       []changeSetBlock   `json:"blocks"`
}

// changeSetSection is one changed section of a change set, or one changed run of the text outside
// every section, as the route's JSON names it. The place fields are pointers, so a field the route
// leaves out reads as absent rather than as "" or 0.
type changeSetSection struct {
	Heading         string  `json:"heading"`
	Occurrence      int     `json:"occurrence"`
	Change          string  `json:"change"`
	Place           string  `json:"place,omitempty"`
	AfterHeading    *string `json:"after_heading,omitempty"`
	AfterOccurrence *int    `json:"after_occurrence,omitempty"`
}

// String is the section as the route's JSON spells it, so a failure prints the place a run stands
// at rather than the addresses its pointers hold.
func (section changeSetSection) String() string {
	encoded, err := json.Marshal(section)
	if err != nil {
		return fmt.Sprintf("unencodable section %q: %v", section.Heading, err)
	}
	return string(encoded)
}

// changeSetBlock is one changed typed block of a change set, as the route's JSON names it.
type changeSetBlock struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Change string `json:"change"`
}

// requireTheSameChangeSet fails the test unless the head answered path with 200 and the change set
// want, field for field once decoded, and the baseline with the same answer byte for byte. want is
// the test's own, written from the two versions' Markdown, so two builds that agree on a change set
// naming the wrong sections, or none, still fail.
func requireTheSameChangeSet(t *testing.T, path string, want changeSet, baseline, head httpAnswer) {
	t.Helper()
	var changes changeSet
	if head.status != http.StatusOK {
		t.Errorf("GET %s: the head answers %s; want 200 and the change set %+v", path, head, want)
	} else if err := json.Unmarshal(head.body, &changes); err != nil {
		t.Errorf("GET %s: decode the head's change set: %v: %s", path, err, head)
	} else if !reflect.DeepEqual(changes, want) {
		t.Errorf("GET %s: the head answers the change set %+v; want %+v", path, changes, want)
	}
	requireTheSameAnswer(t, path, baseline, head)
}

// seedNoMarkdownDocuments writes the run's three documents (noMarkdownDocuments) through head, but
// for the two files stored under plan.md, which it seeds by SQL, and holds each version it wrote to
// what it stores. A failure here is the seeding's, and says so: no answer of a build under test is
// read yet.
func seedNoMarkdownDocuments(t *testing.T, ctx context.Context, head *dispatchProcess, databaseURL string) noMarkdownDocuments {
	t.Helper()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("seed: connect to the run's database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	head.call(t, http.MethodPost, "/api/v1/projects", `{"key":"NOMD","name":"Versions with no Markdown"}`, http.StatusCreated)
	planIssue, _ := createCensusIssue(t, head, "NOMD", "A plan stored as a file", "# A plan stored as a file\n\nThe plan was a file once.\n")
	lostIssue, _ := createCensusIssue(t, head, "NOMD", "A plan whose first version stores nothing", "# A plan whose file is lost\n\nIts bytes are gone.\n")
	var documents noMarkdownDocuments

	documents.plan = seedNoMarkdownPlanFile(t, ctx, conn, planIssue, noMarkdownPlanBytes)
	requireConvertedPlan(t, documents.plan, head.send(t, http.MethodPost, "/api/v1/issues/"+planIssue+"/artifacts",
		encodeJSON(t, map[string]string{"name": "plan.md", "content": noMarkdownPlanSecond, "summary": "The plan as Markdown"}), asUser(dispatchTestLogin)))
	requireUploadedVersion(t, "plan.md's guarded upload", uploadDocument(t, head, planIssue, "plan.md", noMarkdownPlanThird), 3)

	documents.lost = seedNoMarkdownPlanFile(t, ctx, conn, lostIssue, []byte("The plan's lost bytes.\n"))
	if _, err := conn.Exec(ctx, `update artifact_versions set content = null, sha256 = null where artifact_id = $1 and number = 1`, documents.lost); err != nil {
		t.Fatalf("seed: clear the bytes and the hash of %s's version 1: %v", lostIssue, err)
	}
	empty, contentType, err := apitest.MultipartUpload(map[string]string{"name": "plan.md"}, "plan.md", "text/markdown", nil)
	if err != nil {
		t.Fatalf("seed: encode an empty plan.md: %v", err)
	}
	header := asUser(dispatchTestLogin)
	header.Set("Content-Type", contentType)
	requireConvertedPlan(t, documents.lost, head.send(t, http.MethodPost, "/api/v1/issues/"+lostIssue+"/artifacts", empty.String(), header))

	made := head.send(t, http.MethodPost, "/api/v1/issues/"+planIssue+"/artifacts", `{"name":"Launch notes"}`, asUser(dispatchTestLogin))
	requireUploadedVersion(t, "Launch notes with no content", made, 1)
	documents.notes = uploadedID(t, made)
	requireUploadedVersion(t, "Launch notes' text", uploadDocument(t, head, planIssue, "Launch notes", noMarkdownNotes), 2)

	requireStoredWithoutMarkdown(t, ctx, conn, documents.plan, 1, true)
	requireStoredMarkdown(t, ctx, conn, documents.plan, 2, noMarkdownPlanSecond)
	requireStoredMarkdown(t, ctx, conn, documents.plan, 3, noMarkdownPlanThird)
	requireStoredWithoutMarkdown(t, ctx, conn, documents.lost, 1, false)
	requireStoredMarkdown(t, ctx, conn, documents.lost, 2, "")
	requireStoredMarkdown(t, ctx, conn, documents.notes, 1, "")
	requireStoredMarkdown(t, ctx, conn, documents.notes, 2, noMarkdownNotes)
	t.Logf("seeded the plan %s, the plan %s whose version 1 stores nothing, and the notes %s", documents.plan, documents.lost, documents.notes)
	return documents
}

// seedNoMarkdownPlanFile stores plan.md on issueKey by SQL as the file an upload under a role's
// name left before such an upload was refused, which no build of today writes: an artifact of kind
// file with no role, whose version 1 holds content in its row under noMarkdownPlanType, with its
// hash beside it. The statements are api's seedRoleDocumentAsFile's (role_document_kind_test.go),
// as the test's person. It answers the artifact's id.
func seedNoMarkdownPlanFile(t *testing.T, ctx context.Context, conn *pgx.Conn, issueKey string, content []byte) string {
	t.Helper()
	var id string
	if err := conn.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		select key, project_key, $2, $3, 'file', '{"kind":"user","id":"alice"}' from issues where key = $1
		returning id::text`, issueKey, model.ArtifactSlug("plan.md"), "plan.md").Scan(&id); err != nil {
		t.Fatalf("seed: store plan.md on %s as a file: %v", issueKey, err)
	}
	if _, err := conn.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, 1, $2, $3, $4, $5, '[{"kind":"user","id":"alice"}]')`,
		id, content, noMarkdownPlanType, len(content), files.SHA256(content)); err != nil {
		t.Fatalf("seed: store version 1 of %s's plan.md: %v", issueKey, err)
	}
	return id
}

// requireConvertedPlan fails the seeding unless answer is a Markdown upload's under plan.md that made
// plan, a file seedNoMarkdownPlanFile stored, the issue's plan document at version 2.
func requireConvertedPlan(t *testing.T, plan string, answer httpAnswer) {
	t.Helper()
	var uploaded struct {
		Artifact struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
			Role string `json:"role"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &uploaded) != nil || uploaded.Artifact.ID != plan ||
		uploaded.Artifact.Kind != "doc" || uploaded.Artifact.Role != model.ArtifactRolePlan || uploaded.Version.Number != 2 {
		t.Fatalf("seed: a Markdown upload under plan.md onto the file %s answers %s; want 201, that artifact the issue's plan document at version 2", plan, answer)
	}
}

// requireUploadedVersion fails the seeding unless answer is an upload's that wrote version number.
func requireUploadedVersion(t *testing.T, what string, answer httpAnswer, number int) {
	t.Helper()
	var uploaded struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &uploaded) != nil || uploaded.Version.Number != number {
		t.Fatalf("seed: %s answers %s; want 201 version %d", what, answer, number)
	}
}

// requireStoredMarkdown fails the seeding unless version number of artifactID records markdown,
// "" counting as Markdown.
func requireStoredMarkdown(t *testing.T, ctx context.Context, conn *pgx.Conn, artifactID string, number int, markdown string) {
	t.Helper()
	stored, _, _ := storedVersion(t, ctx, conn, artifactID, number)
	if stored == nil || *stored != markdown {
		t.Fatalf("seed: version %d of %s records the Markdown %s; want %q", number, artifactID, quotedMarkdown(stored), markdown)
	}
}

// requireStoredWithoutMarkdown fails the seeding unless version number of artifactID records no
// Markdown, and holds bytes in its row with their hash beside them where file says so, and neither
// where it does not.
func requireStoredWithoutMarkdown(t *testing.T, ctx context.Context, conn *pgx.Conn, artifactID string, number int, file bool) {
	t.Helper()
	stored, content, hash := storedVersion(t, ctx, conn, artifactID, number)
	if stored != nil || content != file || hash != file {
		t.Fatalf("seed: version %d of %s records the Markdown %s, bytes %t and a hash %t; want no Markdown, and bytes and a hash %t",
			number, artifactID, quotedMarkdown(stored), content, hash, file)
	}
}

// storedVersion is what version number of artifactID records: its Markdown, nil where it records
// none, and whether its row holds bytes and a hash.
func storedVersion(t *testing.T, ctx context.Context, conn *pgx.Conn, artifactID string, number int) (markdown *string, content, hash bool) {
	t.Helper()
	if err := conn.QueryRow(ctx, `
		select markdown, content is not null, sha256 is not null from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, number).Scan(&markdown, &content, &hash); err != nil {
		t.Fatalf("seed: read version %d of %s: %v", number, artifactID, err)
	}
	return markdown, content, hash
}

func quotedMarkdown(markdown *string) string {
	if markdown == nil {
		return "null"
	}
	return fmt.Sprintf("%q", *markdown)
}
