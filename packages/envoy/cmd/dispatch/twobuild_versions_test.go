//go:build twobuild

// The stored-version half of the two-build suite. Every version the previous build wrote on a
// database it alone migrated reads back through this build, once this build's migrations have
// run, as the previous build answered it before they ran; and each build reads every version the
// other writes as its writer reads it, the CLI of each build among the readers.
// twobuild_harness_test.go holds the harness both tests start their builds with, and
// version_read_back_test.go the comparison they hold each answer to, with its control.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// readBackEarlierWord is a word only the chain's versions before the cut hold, and
	// readBackLaterWord one only its versions after the cut hold, so a search at the cut and one at
	// the present find different versions.
	readBackEarlierWord = "lighthouse"
	readBackLaterWord   = "zeppelin"
	// readBackChainAtTheCut is the chain's version visible at the cut: the cut falls between it and
	// the version after it.
	readBackChainAtTheCut = 3
	// readBackOpening is the chain's opening paragraph, which every version keeps and a comment
	// cites pinned to the version at the cut.
	readBackOpening = "The chain's opening paragraph stays as it was."
	// readBackReviewer is the person who approves, through this build, each version the previous
	// build's approval pinned.
	readBackReviewer = "bob"
	// readBackSession is the agent session whose conversation holds a file.
	readBackSession = "session-0123456789abcdef"
	// readBackChecks is the Verification document's first version: two checks.
	readBackChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
		"The server records a result against a check.\n" +
		":::\n\n" +
		":::check{#k2 when=\"after_merge\"}\n" +
		"Production answers at the merged commit.\n" +
		":::\n"
	// readBackPlanFile is the plan as an older upload stored it, a file under the plan's name, and
	// readBackPlanType its type.
	readBackPlanFile = "The plan, typed in an editor and saved as plan.txt.\n"
	readBackPlanType = "text/plain; charset=utf-8"
)

// readBackChainText is an uploaded version of the chain document: its heading and opening
// paragraph, which every version keeps, a line naming word and the version's number, and number
// steps.
func readBackChainText(number int, word string) string {
	var text strings.Builder
	fmt.Fprintf(&text, "# Chain\n\n%s\n\nThe %s of version %d.\n\n", readBackOpening, word, number)
	for step := 1; step <= number; step++ {
		fmt.Fprintf(&text, "- Step %d of the chain.\n", step)
	}
	return text.String()
}

// ───── writes ───────────────────────────────────────────────────────────────

// uploadText stores content under name on the owner whose artifacts path is ownerPath, through p's
// JSON upload: a new document where base is nil, or the next version of the document the owner
// holds under name, whose token base names (dispatchProcess.uploadBase). A Markdown upload under a
// role's name onto a file stored under that name names no token either: it makes the file that
// role's document. It answers the document's id and the version the upload wrote.
func uploadText(t *testing.T, p *dispatchProcess, ownerPath, name, content string, base map[string]string) (string, int) {
	t.Helper()
	body := map[string]any{"name": name, "content": content}
	if base != nil {
		body["precondition"] = base
	}
	return uploadAnswer(t, ownerPath, name, p.call(t, http.MethodPost, ownerPath, jsonBody(t, body), http.StatusCreated))
}

// uploadFile stores content under name on the owner whose artifacts path is ownerPath, through p's
// multipart upload, as a file of contentType: a new file, or the next version of the file the
// owner holds under name. It answers the file's id and the version the upload wrote.
func uploadFile(t *testing.T, p *dispatchProcess, ownerPath, name, contentType string, content []byte) (string, int) {
	t.Helper()
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": name}, name, contentType, content)
	if err != nil {
		t.Fatalf("write the upload of %s: %v", name, err)
	}
	header := asUser(dispatchTestLogin)
	header.Set("Content-Type", bodyType)
	answer := p.send(t, http.MethodPost, ownerPath, body.String(), header)
	if answer.status != http.StatusCreated {
		t.Fatalf("upload the file %s to %s: %s", name, ownerPath, answer)
	}
	return uploadAnswer(t, ownerPath, name, answer.body)
}

// uploadAnswer is the artifact's id and the version number an upload's answer names.
func uploadAnswer(t *testing.T, ownerPath, name string, answer []byte) (string, int) {
	t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" || uploaded.Version.Number == 0 {
		t.Fatalf("the upload of %s to %s answered no artifact and version: %v: %s", name, ownerPath, err, answer)
	}
	return uploaded.Artifact.ID, uploaded.Version.Number
}

// nameVersion names the document's live text as a version with summary through p (POST
// /api/v1/artifacts/{id}/versions) and answers the version it wrote.
func nameVersion(t *testing.T, p *dispatchProcess, artifactID, summary string) int {
	t.Helper()
	answer := p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/versions", jsonBody(t, map[string]string{"summary": summary}), http.StatusCreated)
	var named struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(answer, &named); err != nil || named.Number == 0 {
		t.Fatalf("the named version of %s answered no number: %v: %s", artifactID, err, answer)
	}
	return named.Number
}

// approveVersion approves version number of the document as login through p (POST
// /api/v1/artifacts/{id}/versions/{n}/reviews).
func approveVersion(t *testing.T, p *dispatchProcess, login, artifactID string, number int) {
	t.Helper()
	path := "/api/v1/artifacts/" + artifactID + "/versions/" + strconv.Itoa(number) + "/reviews"
	if answer := p.send(t, http.MethodPost, path, `{"state":"approved"}`, asUser(login)); answer.status != http.StatusCreated {
		t.Fatalf("approve version %d of %s as %s: POST %s: %s", number, artifactID, login, path, answer)
	}
}

// seedFileUnderRoleName stores, by SQL, the artifact name gives on issueKey as a file with no role,
// its version 1 holding content under contentType: the row an upload of a file under a role's name
// left before a release refused one (the API's own tests seed it so, seedRoleDocumentAsFile), and
// which no route of either build writes now. A Markdown upload under name then makes the artifact
// that role's document, and its version 1 a former file version of a document artifact. It
// answers the artifact's id.
func seedFileUnderRoleName(t *testing.T, database *store.Store, issueKey, name, contentType string, content []byte) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		select key, project_key, $2, $3, 'file', jsonb_build_object('kind', 'user', 'id', $4::text) from issues where key = $1
		returning id::text`, issueKey, model.ArtifactSlug(name), name, dispatchTestLogin).Scan(&id); err != nil {
		t.Fatalf("store %s on %s as a file: %v", name, issueKey, err)
	}
	sum := sha256.Sum256(content)
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1::uuid, 1, $2, $3, $4, $5, jsonb_build_array(jsonb_build_object('kind', 'user', 'id', $6::text)))`,
		id, content, contentType, len(content), hex.EncodeToString(sum[:]), dispatchTestLogin); err != nil {
		t.Fatalf("store version 1 of the file %s: %v", name, err)
	}
	return id
}

// blockIDOf is the id of the block of the document whose text, in its live markdown as p serves it
// (GET /api/v1/artifacts/{id}/text), is text.
func blockIDOf(t *testing.T, p *dispatchProcess, artifactID, text string) string {
	t.Helper()
	var live struct {
		Markdown string `json:"markdown"`
	}
	getJSON(t, p, "/api/v1/artifacts/"+artifactID+"/text", &live)
	var blocks []struct {
		ID   string `json:"id"`
		From int    `json:"from"`
		To   int    `json:"to"`
	}
	getJSON(t, p, "/api/v1/artifacts/"+artifactID+"/blocks", &blocks)
	for _, block := range blocks {
		if 0 <= block.From && block.From <= block.To && block.To <= len(live.Markdown) && live.Markdown[block.From:block.To] == text {
			return block.ID
		}
	}
	t.Fatalf("document %s lists no block whose text is %q: %+v\n%s", artifactID, text, blocks, live.Markdown)
	return ""
}

// databaseCutNow is the cut at the database's clock_timestamp(), rounded down to the microsecond as
// a route rounds an as_of (asof.CutAt).
func databaseCutNow(t *testing.T, database *store.Store) asof.Cut {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return asof.CutAt(now)
}

// awaitDatabaseClockPast waits until the database's clock is past at, so every write that starts
// once it returns is stamped after at.
func awaitDatabaseClockPast(t *testing.T, database *store.Store, at time.Time) {
	t.Helper()
	testwait.Until(t, "the database's clock to pass "+at.Format(time.RFC3339Nano)+" (the clock it read)", func() (time.Time, bool) {
		var clock time.Time
		var past bool
		if err := database.Pool.QueryRow(context.Background(), `select clock, clock > $1 from clock_timestamp() as database_clock(clock)`, at).Scan(&clock, &past); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return clock, past
	})
}

// awaitKeywordFillPast waits until the keyword table's fill has stored a reach at or past cut, of
// rules no earlier than rules (0 for any), so a search at cut reads the stored reach and is neither
// refused nor made to compute it again (store.TextVersionsAt).
func awaitKeywordFillPast(t *testing.T, database *store.Store, cut asof.Cut, rules int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the keyword table's fill to store a reach at or past the cut %s, of rules %d or later (the reach it stored)", cut, rules), func() (string, bool) {
		var reach *time.Time
		if err := database.Pool.QueryRow(context.Background(),
			`select (select reach from public.search_text_versions_fill where id = 1 and rules >= $1)`, rules).Scan(&reach); err != nil {
			t.Fatalf("read the keyword table's stored reach: %v", err)
		}
		if reach == nil {
			return "none", false
		}
		return reach.Format(time.RFC3339Nano), !reach.Before(cut.Time())
	})
}

// owedWork counts what the writes leave for a background pass, which changes what a read answers
// once that pass runs: the settlements owed; the counts a seed must leave at zero to be settled
// (cmd/dispatch-seed's owedWorkCounts and searchItemsOwed: the documents owed a block index, the
// bodies owed a grammar pass, the items owed a block index, the mentions owed an excerpt or holding
// one older than their document's latest version, the document_search fills not done, the items
// owed a search table row); the documents owed their reference forms; and the edit notices due,
// each of which appends an event once its quiet window ends.
const owedWork = `
	select (select count(*) from doc_settlements_pending),
	       (select count(*) from document_block_versions where version is null),
	       (select count(*) from block_grammar_owed),
	       (select count(*) from comment_block_state where owed_at is not null)
	         + (select count(*) from message_block_state where owed_at is not null)
	         + (select count(*) from ask_block_state where owed_at is not null),
	       (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null),
	       (select count(*) from refs r
	         where r.from_kind = 'artifact'
	           and r.excerpt_version < (select coalesce(max(v.number), 0) from artifact_versions v
	                                     where v.artifact_id = r.from_id::uuid)),
	       (select count(*) from document_search_backfill where not done),
	       (select count(*) from search_items_queue),
	       (select count(*) from refs_forms_owed),
	       (select count(*) from document_edit_notices where due_at is not null)`

// awaitNothingOwed waits until nothing owedWork counts is owed, and no document or item is owed
// the embedding windows the block-index tick's window arm writes (refs.DocumentsOwedWindows,
// refs.ItemsOwedWindows, as cmd/dispatch-seed's checkNoOwedWindows asks): every pass a write
// starts has run, so a read answers what it answers from then on.
func awaitNothingOwed(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	testwait.Until(t, "every pass the writes started to have run (what is still owed)", func() (string, bool) {
		var counts [10]int
		if err := database.Pool.QueryRow(ctx, owedWork).Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4],
			&counts[5], &counts[6], &counts[7], &counts[8], &counts[9]); err != nil {
			t.Fatalf("count the owed work: %v", err)
		}
		owed, err := refs.DocumentsOwedWindows(ctx, database.Pool, "", 1)
		if err != nil {
			t.Fatalf("list the documents owed their windows: %v", err)
		}
		windows := len(owed)
		for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
			items, err := refs.ItemsOwedWindows(ctx, database.Pool, kind, "", 1)
			if err != nil {
				t.Fatalf("list the %ss owed their windows: %v", kind, err)
			}
			windows += len(items)
		}
		reading := fmt.Sprintf("%d settlements, %d documents' block indexes, %d bodies' grammar passes, %d items' block indexes, "+
			"%d mentions' excerpts, %d stale excerpts, %d document_search fills, %d search table rows, %d documents' reference forms, "+
			"%d edit notices due, and windows of at least %d owners", counts[0], counts[1], counts[2], counts[3], counts[4],
			counts[5], counts[6], counts[7], counts[8], counts[9], windows)
		return reading, counts == [10]int{} && windows == 0
	})
}

// ───── reads ────────────────────────────────────────────────────────────────

// servedDocument is one artifact a test reads back: its id, name and slug, the artifacts path of
// its owner that its slug routes read under (twin) and that path as the route table writes it
// (twinRoute), whether it is a file, the number of each of its versions, and, of a document, the
// number of each version that stores document text (textNumbers): each the artifact's list of
// versions gives no sha256, the hash a version stored as bytes carries (model.Version.SHA256), so
// a former file version of a document, one an older upload stored as a file
// (seedFileUnderRoleName), is not among them.
type servedDocument struct {
	id, name, slug  string
	twin, twinRoute string
	file            bool
	numbers         []int
	textNumbers     []int
}

// readServedDocument is the artifact as p serves it (GET /api/v1/artifacts/{id}), read under the
// owner path twin, whose route is twinRoute.
func readServedDocument(t *testing.T, p *dispatchProcess, artifactID, twin, twinRoute string) *servedDocument {
	t.Helper()
	var artifact struct {
		Name     string `json:"name"`
		Slug     string `json:"slug"`
		Kind     string `json:"kind"`
		Versions []struct {
			Number int     `json:"number"`
			SHA256 *string `json:"sha256"`
		} `json:"versions"`
	}
	getJSON(t, p, "/api/v1/artifacts/"+artifactID, &artifact)
	document := &servedDocument{id: artifactID, name: artifact.Name, slug: artifact.Slug, twin: twin, twinRoute: twinRoute, file: artifact.Kind != "doc"}
	for _, version := range artifact.Versions {
		document.numbers = append(document.numbers, version.Number)
		if !document.file && version.SHA256 == nil {
			document.textNumbers = append(document.textNumbers, version.Number)
		}
	}
	slices.Sort(document.numbers)
	slices.Sort(document.textNumbers)
	if len(document.numbers) == 0 || document.slug == "" {
		t.Fatalf("artifact %s reads with slug %q and no version", artifactID, document.slug)
	}
	if !document.file && len(document.textNumbers) == 0 {
		t.Fatalf("document %s lists no version that stores document text among %v", artifactID, document.numbers)
	}
	return document
}

// downloadRead is the read of version number's raw bytes (?download=true), whose answer's SHA-256 is
// the version's raw SHA-256.
func (d *servedDocument) downloadRead(number int) versionRead {
	n := strconv.Itoa(number)
	return versionRead{subject: d.name + " version " + n, route: "GET /api/v1/artifacts/{id}/versions/{number}",
		target: "/api/v1/artifacts/" + d.id + "/versions/" + n + "?download=true"}
}

// reads is every read of the routes that return version text that names the document: its reads
// with their version lists; its text now; its changes from its first version that stores document
// text to its last (a change set compares two such versions, so a former file version is no
// endpoint of one); its events, a named version's diff among them; and of each version, the JSON,
// the raw bytes, the blocks and the display trees by id and under its owner's slug, and the
// /api/v2 version with and without its blocks. A file has no text, changes or events of a document.
func (d *servedDocument) reads() []versionRead {
	var reads []versionRead
	add := func(subject, route, target string, trees bool) {
		reads = append(reads, versionRead{subject: subject, route: route, target: target, trees: trees})
	}
	byID, bySlug := "/api/v1/artifacts/"+d.id, d.twin+"/"+d.slug
	add(d.name, "GET /api/v1/artifacts/{id}", byID, false)
	add(d.name, "GET "+d.twinRoute+"/{slug}", bySlug, false)
	add(d.name, "GET /api/v2/artifacts/{id}/versions", "/api/v2/artifacts/"+d.id+"/versions", false)
	if d.file {
		add(d.name, "GET /api/v2/artifacts/{id}", "/api/v2/artifacts/"+d.id, false)
	} else {
		first, last := strconv.Itoa(d.textNumbers[0]), strconv.Itoa(d.textNumbers[len(d.textNumbers)-1])
		add(d.name, "GET /api/v2/artifacts/{id}", "/api/v2/artifacts/"+d.id+"?include=text", false)
		add(d.name, "GET /api/v1/artifacts/{id}/text", byID+"/text", false)
		add(d.name, "GET "+d.twinRoute+"/{slug}/text", bySlug+"/text", false)
		add(d.name, "GET /api/v1/artifacts/{id}/changes", byID+"/changes?"+url.Values{"from": {first}, "to": {last}}.Encode(), false)
		add(d.name, "GET /api/v2/artifacts/{id}/changes", "/api/v2/artifacts/"+d.id+"/changes?"+url.Values{"version_from": {first}, "version_to": {last}}.Encode(), false)
		add(d.name, "GET /api/v1/artifacts/{id}/events", byID+"/events", false)
	}
	for _, number := range d.numbers {
		n := strconv.Itoa(number)
		subject := d.name + " version " + n
		for _, path := range []struct{ route, target string }{
			{"GET /api/v1/artifacts/{id}/versions/{number}", byID + "/versions/" + n},
			{"GET " + d.twinRoute + "/{slug}/versions/{number}", bySlug + "/versions/" + n},
		} {
			add(subject, path.route, path.target, false)
			add(subject, path.route, path.target+"?download=true", false)
			add(subject, path.route, path.target+"?blocks=true", false)
			add(subject, path.route, path.target, true)
		}
		add(subject, "GET /api/v2/artifacts/{id}/versions/{number}", "/api/v2/artifacts/"+d.id+"/versions/"+n, false)
		add(subject, "GET /api/v2/artifacts/{id}/versions/{number}", "/api/v2/artifacts/"+d.id+"/versions/"+n+"?include=blocks", false)
	}
	return reads
}

// readThrough reads a versionRead through p as the test's login, with Dispatch-Trees: 1 where the
// read asks for the trees, and keeps the answer as sent.
func readThrough(t *testing.T, p *dispatchProcess) func(versionRead) versionAnswer {
	return func(read versionRead) versionAnswer {
		t.Helper()
		header := asUser(dispatchTestLogin)
		if read.trees {
			header.Set("Dispatch-Trees", "1")
		}
		answer := p.send(t, http.MethodGet, read.target, "", header)
		return versionAnswer{status: answer.status, header: answer.header, body: answer.body}
	}
}

// atTheCut is target with as_of set to cut.
func atTheCut(t *testing.T, target string, cut asof.Cut) string {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse %s: %v", target, err)
	}
	query := parsed.Query()
	query.Set("as_of", cut.String())
	parsed.RawQuery = query.Encode()
	return parsed.RequestURI()
}

// versionMarkdownIn is the markdown member of a JSON answer of a version or text read, and whether
// the answer is one.
func versionMarkdownIn(answer versionAnswer) (string, bool) {
	var read struct {
		Markdown *string `json:"markdown"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &read) != nil || read.Markdown == nil {
		return "", false
	}
	return *read.Markdown, true
}

// ───── every version the previous build wrote reads back the same ──────────

// previousWorld is what the previous build wrote on the database it alone migrated: the project,
// the issue and its spec, the agent session, the cut, every artifact, the references the reference
// reads name, and each version the previous build approved.
type previousWorld struct {
	project, issue, session string
	cut                     asof.Cut
	documents               []*servedDocument
	spec, chain, handbook   *servedDocument
	notes                   *servedDocument
	chainRef, blockRef      string
	approvals               []*servedApproval
}

// servedApproval is an approval of version number of a document: its content hash as the previous
// build stored it (artifact_reviews.content_sha256).
type servedApproval struct {
	document *servedDocument
	number   int
	hash     string
}

// approvalHash is the content hash of login's approval of version number of the document, the
// newest where login made more than one, or "" where login made none.
func approvalHash(t *testing.T, builds *twoBuilds, artifactID string, number int, login string) string {
	t.Helper()
	hashes := queryRows(t, builds, "read the approval's content hash", `
		select coalesce(content_sha256, '') from artifact_reviews
		where artifact_id = $1::uuid and version = $2 and state = 'approved' and actor->>'id' = $3
		order by created_at desc limit 1
	`, artifactID, number, login)
	if len(hashes) == 0 {
		return ""
	}
	return hashes[0]
}

// writePreviousWorld writes, through the previous build alone, the documents the read-back reads:
// the issue's spec, with a task, and its second version after the cut, citing the chain; the chain,
// two uploads and an edit before the cut and an upload, an edit and a named version after it; a
// project document with a version on each side of the cut; the notes document, with a named
// version equal to the version before it; the Verification document, with a version on each side
// of the cut; the plan, whose first version an older upload stored as a file (seedFileUnderRoleName)
// and which a Markdown upload made a document, with a version after the cut; a file in two
// versions; and a file in an agent session's conversation. After the cut it writes a comment that
// cites the chain and its opening paragraph pinned to the version at the cut, and approves the
// chain's newest version and the project document's.
func writePreviousWorld(t *testing.T, builds *twoBuilds) *previousWorld {
	t.Helper()
	p := builds.previous()
	w := &previousWorld{project: uniqueProjectKey(t, "RBK"), session: readBackSession}
	p.createProject(t, w.project, "Versions the previous build wrote")
	var specID string
	w.issue, specID = createDocument(t, p, w.project, "Every version reads back the same",
		"# Read back\n\nThe spec of the read-back.\n\n- [ ] A task of the spec\n")
	issueArtifacts := "/api/v1/issues/" + w.issue + "/artifacts"
	projectArtifacts := "/api/v1/projects/" + w.project + "/artifacts"
	agentArtifacts := "/api/v1/agents/" + w.session + "/artifacts"

	// Before the cut.
	chainID, _ := uploadText(t, p, issueArtifacts, "chain.md", readBackChainText(1, readBackEarlierWord), nil)
	uploadText(t, p, issueArtifacts, "chain.md", readBackChainText(2, readBackEarlierWord), p.uploadBase(t, issueArtifacts, "chain.md"))
	appendParagraph(t, p, chainID, "The edit that writes the chain's version 3.")
	handbookID, _ := uploadText(t, p, projectArtifacts, "handbook.md", "# Handbook\n\nThe handbook of the read-back.\n", nil)
	notesID, _ := uploadText(t, p, issueArtifacts, "notes.md", "## Read each version back\n\nThe note as first written.\n", nil)
	nameVersion(t, p, notesID, "The note as first written")
	uploadText(t, p, issueArtifacts, "notes.md", "## Read each version back\n\nThe note as first written, then kept.\n",
		p.uploadBase(t, issueArtifacts, "notes.md"))
	verificationID, _ := uploadText(t, p, issueArtifacts, "verification.md", readBackChecks, nil)
	planID := seedFileUnderRoleName(t, builds.database, w.issue, "plan.md", readBackPlanType, []byte(readBackPlanFile))
	if _, number := uploadText(t, p, issueArtifacts, "plan.md", "# Plan\n\nThe plan as Markdown.\n", nil); number != 2 {
		t.Fatalf("the Markdown upload under plan.md onto the plan stored as a file wrote version %d, want 2", number)
	}
	uploadFile(t, p, issueArtifacts, "diagram.txt", "text/plain", []byte("The diagram as first drawn."))
	diagramID, _ := uploadFile(t, p, issueArtifacts, "diagram.txt", "text/plain", []byte("The diagram as drawn again."))
	briefID, _ := uploadFile(t, p, agentArtifacts, "brief.txt", "text/plain", []byte("The brief as first sent."))

	// The cut, strictly between the chain's version 3 and its version 4.
	w.cut = databaseCutNow(t, builds.database)
	awaitDatabaseClockPast(t, builds.database, w.cut.Time())

	// After the cut.
	uploadText(t, p, issueArtifacts, "chain.md", readBackChainText(4, readBackLaterWord), p.uploadBase(t, issueArtifacts, "chain.md"))
	appendParagraph(t, p, chainID, "The edit that writes the chain's version 5.")
	nameVersion(t, p, chainID, "The chain as edited after the cut")
	uploadText(t, p, issueArtifacts, "verification.md", readBackChecks+"\nThe Verification document after the cut.\n",
		p.uploadBase(t, issueArtifacts, "verification.md"))
	uploadText(t, p, projectArtifacts, "handbook.md", "# Handbook\n\nThe handbook of the read-back, after the cut.\n",
		p.uploadBase(t, projectArtifacts, "handbook.md"))
	uploadText(t, p, issueArtifacts, "plan.md", "# Plan\n\nThe plan as Markdown, then revised.\n", p.uploadBase(t, issueArtifacts, "plan.md"))

	issueTwin, issueTwinRoute := issueArtifacts, "/api/v1/issues/{key}/artifacts"
	w.chain = readServedDocument(t, p, chainID, issueTwin, issueTwinRoute)
	w.chainRef = "dispatch://" + w.issue + "/artifact/" + w.chain.slug
	appendParagraph(t, p, specID, "- [ ] A task written after the cut, which reads "+w.chainRef+".")
	w.blockRef = refs.BlockRef(w.chainRef, blockIDOf(t, p, chainID, readBackOpening)) + "@v" + strconv.Itoa(readBackChainAtTheCut)
	p.call(t, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments",
		jsonBody(t, map[string]string{"body": "Read " + w.blockRef + " beside " + w.chainRef + "."}), http.StatusCreated)

	w.spec = readServedDocument(t, p, specID, issueTwin, issueTwinRoute)
	w.handbook = readServedDocument(t, p, handbookID, projectArtifacts, "/api/v1/projects/{key}/artifacts")
	w.notes = readServedDocument(t, p, notesID, issueTwin, issueTwinRoute)
	w.documents = []*servedDocument{
		w.spec, w.chain, w.handbook, w.notes,
		readServedDocument(t, p, verificationID, issueTwin, issueTwinRoute),
		readServedDocument(t, p, planID, issueTwin, issueTwinRoute),
		readServedDocument(t, p, diagramID, issueTwin, issueTwinRoute),
		readServedDocument(t, p, briefID, agentArtifacts, "/api/v1/agents/{session_id}/artifacts"),
	}
	if got := w.chain.numbers; len(got) != 6 || got[readBackChainAtTheCut-1] != readBackChainAtTheCut {
		t.Fatalf("the chain holds versions %v, want 1 to 6, the cut after version %d", got, readBackChainAtTheCut)
	}

	for _, document := range []*servedDocument{w.chain, w.handbook} {
		number := document.numbers[len(document.numbers)-1]
		approveVersion(t, p, dispatchTestLogin, document.id, number)
		w.approvals = append(w.approvals, &servedApproval{document: document, number: number})
	}
	return w
}

// reads is every read the read-back makes: each document's own (servedDocument.reads); the lists of
// the issue's, the project's and the agent session's documents, with their text where a list
// carries it; the chain's text with its blocks, and the blocks under the issue's and the project's
// slug routes; the spec form of a chain version and of the spec; the project's spec sources; the
// decisions; the issue, its listing, its results and checks and its references; the references
// to the chain and to its block pinned to the version at the cut, with the display trees, the
// reference targets, the spec's questions and asks; the keyword searches for a word of the versions
// before the cut and one of the versions after it; and the project's related terms. Those are the
// reads at the present. Each is read again at the cut, where a route that answers as of a cut
// answers the version visible then, or 404 for one written after it, and one that does not refuses
// the cut (heldCuts). A read whose route is no operation of this build's documents is mislabelled
// or reads a route this build removed, so it fails here (routesOfThisBuild).
func (w *previousWorld) reads(t *testing.T) (present []versionRead, cuts []cutRead) {
	t.Helper()
	add := func(subject, route, target string, trees bool) {
		present = append(present, versionRead{subject: subject, route: route, target: target, trees: trees})
	}
	for _, document := range w.documents {
		present = append(present, document.reads()...)
	}
	issue, project := "/api/v1/issues/"+w.issue, "/api/v1/projects/"+w.project
	add("the issue's documents", "GET /api/v1/issues/{key}/artifacts", issue+"/artifacts", false)
	add("the project's documents", "GET /api/v1/projects/{key}/artifacts", project+"/artifacts", false)
	add("the agent session's files", "GET /api/v1/agents/{session_id}/artifacts", "/api/v1/agents/"+w.session+"/artifacts", false)
	add("the agent session's files", "GET /api/v2/agents/{session_id}/artifacts", "/api/v2/agents/"+w.session+"/artifacts", false)
	add("the issue", "GET /api/v2/issues/{key}", "/api/v2/issues/"+w.issue, false)
	add("the issue's documents with their text", "GET /api/v2/issues/{key}/artifacts", "/api/v2/issues/"+w.issue+"/artifacts?include=text", false)
	add("the project's documents with their text", "GET /api/v2/projects/{key}/artifacts", "/api/v2/projects/"+w.project+"/artifacts?include=text", false)
	add(w.chain.name, "GET /api/v1/artifacts/{id}/text", "/api/v1/artifacts/"+w.chain.id+"/text?blocks=true", false)
	add(w.chain.name, "GET /api/v1/issues/{key}/artifacts/{slug}/blocks", issue+"/artifacts/"+w.chain.slug+"/blocks", false)
	add(w.handbook.name, "GET /api/v1/projects/{key}/artifacts/{slug}/blocks", project+"/artifacts/"+w.handbook.slug+"/blocks", false)
	add(w.chain.name+" version 2", "GET /api/v1/artifacts/{id}/spec-form", "/api/v1/artifacts/"+w.chain.id+"/spec-form?version=2", false)
	add(w.spec.name+" version 1", "GET /api/v1/artifacts/{id}/spec-form", "/api/v1/artifacts/"+w.spec.id+"/spec-form?version=1", false)
	add("the project's spec sources", "GET /api/v1/projects/{key}/spec-sources", project+"/spec-sources", false)
	add("the issue's decisions", "GET /api/v1/issues/{key}/decisions", issue+"/decisions", false)
	add("the issue's decisions", "GET /api/v2/issues/{key}/decisions", "/api/v2/issues/"+w.issue+"/decisions", false)
	add("the project's issues", "GET /api/v1/issues", "/api/v1/issues?"+url.Values{"project": {w.project}}.Encode(), false)
	add("the issue", "GET /api/v1/issues/{key}", issue, false)
	add("the issue's results", "GET /api/v1/issues/{key}/results", issue+"/results", false)
	add("the issue's checks", "GET /api/v2/issues/{key}/checks", "/api/v2/issues/"+w.issue+"/checks", false)
	add("the issue's references", "GET /api/v1/issues/{key}/references", issue+"/references", false)
	add("the issue's references", "GET /api/v2/issues/{key}/references", "/api/v2/issues/"+w.issue+"/references", false)
	add("the spec's references", "GET /api/v1/artifacts/{id}/references", "/api/v1/artifacts/"+w.spec.id+"/references", false)
	add("the spec's references", "GET /api/v2/artifacts/{id}/references", "/api/v2/artifacts/"+w.spec.id+"/references?direction=out", false)
	pinned := "the chain's opening paragraph pinned to version " + strconv.Itoa(readBackChainAtTheCut)
	add(pinned, "GET /api/v1/references", "/api/v1/references?"+url.Values{"to": {w.blockRef}}.Encode(), true)
	add("the references to "+w.chain.name, "GET /api/v1/references", "/api/v1/references?"+url.Values{"to": {w.chainRef}}.Encode(), true)
	add("the references to "+w.chain.name, "GET /api/v2/references", "/api/v2/references?"+url.Values{"to": {w.chainRef}}.Encode(), true)
	targets := url.Values{"ref": {w.chainRef, w.blockRef}}.Encode()
	add(w.chain.name+" and "+pinned, "GET /api/v1/reference-targets", "/api/v1/reference-targets?"+targets, true)
	add(w.chain.name+" and "+pinned, "GET /api/v2/reference-targets", "/api/v2/reference-targets?"+targets, true)
	add("the spec's questions", "GET /api/v1/references/questions", "/api/v1/references/questions?"+url.Values{"kind": {"artifact"}, "id": {w.spec.id}}.Encode(), false)
	add("the spec's asks", "GET /api/v2/asks", "/api/v2/asks?"+url.Values{"source": {"artifact:" + w.spec.id}}.Encode(), false)
	for _, word := range []string{readBackEarlierWord, readBackLaterWord} {
		subject := "the search for " + word
		keywords := url.Values{"q": {word}, "keywords_only": {"true"}}.Encode()
		add(subject, "GET /api/v1/search", "/api/v1/search?"+keywords, false)
		add(subject, "GET /api/v1/search/results", "/api/v1/search/results?"+keywords, false)
		add(subject, "GET /api/v2/search-results", "/api/v2/search-results?"+url.Values{"q": {word}}.Encode(), false)
	}
	add("the project's related terms", "GET /api/v1/projects/{key}/related", project+"/related?"+url.Values{
		"title": {"Keep the " + readBackEarlierWord},
		"text":  {"The " + readBackEarlierWord + " and the " + readBackLaterWord + " of the chain."},
	}.Encode(), false)

	routes := routesOfThisBuild(t)
	for _, read := range present {
		if !routes[read.route] {
			t.Fatalf("%s reads %s, which is no operation of this build's documents", read.subject, read.route)
		}
		cut := read
		cut.subject = read.subject + " at the cut " + w.cut.String()
		cut.target = atTheCut(t, read.target, w.cut)
		cuts = append(cuts, cutRead{present: read, atCut: cut})
	}
	return present, cuts
}

// routesOfThisBuild is each operation of this build's public documents, named as a versionRead
// names its route ("GET <pattern>").
func routesOfThisBuild(t *testing.T) map[string]bool {
	t.Helper()
	files, err := api.RenderOpenAPI()
	if err != nil {
		t.Fatalf("render this build's OpenAPI documents: %v", err)
	}
	operations := map[string]bool{}
	for _, file := range files {
		if file.Version == 0 {
			// The test hooks' own document: no read of the read-back reaches a hook.
			continue
		}
		var document struct {
			Paths map[string]map[string]json.RawMessage `json:"paths"`
		}
		if err := json.Unmarshal(file.Bytes, &document); err != nil {
			t.Fatalf("decode %s: %v", file.Path, err)
		}
		for pattern, item := range document.Paths {
			for method := range item {
				if slices.Contains([]string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}, method) {
					operations[strings.ToUpper(method)+" "+pattern] = true
				}
			}
		}
	}
	return operations
}

// cutRead is a read at the cut beside the same read at the present.
type cutRead struct {
	present, atCut versionRead
}

// heldCuts is the reads at the cut, sorted by the previous build's answer to each (sortCuts), which
// decides how a later build's answer to it is held (heldToTheManifest).
type heldCuts struct {
	// answered holds each read the previous build answers as of the cut: with a version (2xx), with
	// 404 for a version written after the cut, or with the refusal, by status and code, that its
	// read at the present gets too, as GET /api/v1/artifacts/{id}/events refuses a document an issue
	// holds (ARTIFACT_LINKED). A later build's answer to it is compared in full, so a route that no
	// longer answers as of a cut fails.
	answered []cutRead
	// withoutCut holds each read the previous build refuses because its route takes no cut, with 400
	// QUERY_KEY_UNKNOWN naming as_of or 400 AS_OF_NOT_SERVED, where its read at the present gets
	// another answer. The previous release has no answer at the cut there for a client to depend on.
	withoutCut []cutRead
	// refused names each read at the cut the previous build answers otherwise: a build that answers
	// no version where it should.
	refused []string
}

// codeAndKey is the code and the query key a refusal's body names, empty where the body is no JSON
// object that names them.
func codeAndKey(body []byte) (code, key string) {
	var refusal struct {
		Code string `json:"code"`
		Key  string `json:"key"`
	}
	_ = json.Unmarshal(body, &refusal)
	return refusal.Code, refusal.Key
}

// sortCuts sorts cuts by the previous build's answers in manifest (heldCuts).
func sortCuts(cuts []cutRead, manifest versionManifest) heldCuts {
	var held heldCuts
	for _, cut := range cuts {
		answer, now := manifest.answers[cut.atCut.key()], manifest.answers[cut.present.key()]
		code, key := codeAndKey(answer.body)
		nowCode, _ := codeAndKey(now.body)
		switch {
		case answer.status/100 == 2, answer.status == http.StatusNotFound, answer.status == now.status && code == nowCode:
			held.answered = append(held.answered, cut)
		case answer.status == http.StatusBadRequest && (code == "QUERY_KEY_UNKNOWN" && key == "as_of" || code == "AS_OF_NOT_SERVED"):
			held.withoutCut = append(held.withoutCut, cut)
		default:
			held.refused = append(held.refused, fmt.Sprintf("%s, %s: %d %s", cut.atCut.subject, cut.atCut, answer.status, abbreviatedBody(answer.body)))
		}
	}
	return held
}

// heldToTheManifest is how reading, a later build's reading of the manifest's reads, differs from
// the manifest, the previous build's. It gives a line for each read at the present, and each read
// at the cut the previous build answered (heldCuts.answered), whose answer differs
// (versionManifest.differences) or is missing. It gives a line, too, for each read at the cut the
// previous build refused for its cut (heldCuts.withoutCut) that reading leaves unanswered, or
// answers with neither the same refusal, by status and code, nor a 2xx or a 404 answer: the keys a
// QUERY_KEY_UNKNOWN refusal lists move whenever a route gains one, so they are not compared. A
// deployed client of the previous release reads no addition: members holds each member only
// reading's answer holds (acrossBuilds), and answers each read at the cut that reading answers
// where the previous release refused it for its cut.
func heldToTheManifest(manifest versionManifest, present []versionRead, held heldCuts, reading versionManifest) (lines, members, answers []string) {
	compared := versionManifest{reads: slices.Clone(present), answers: manifest.answers}
	for _, cut := range held.answered {
		compared.reads = append(compared.reads, cut.atCut)
	}
	lines, members = compared.differences(reading, acrossBuilds)
	for _, cut := range held.withoutCut {
		named := cut.atCut.subject + ", " + cut.atCut.String()
		base := manifest.answers[cut.atCut.key()]
		code, _ := codeAndKey(base.body)
		answer, answered := reading.answers[cut.atCut.key()]
		answerCode, _ := codeAndKey(answer.body)
		switch {
		case !answered:
			lines = append(lines, named+": the reading holds no answer to it")
		case answer.status == base.status && answerCode == code:
		case answer.status/100 == 2 || answer.status == http.StatusNotFound:
			answers = append(answers, fmt.Sprintf("%s: it answers %d, where the previous release refuses the read with 400 %s", named, answer.status, code))
		default:
			lines = append(lines, fmt.Sprintf("%s: it answered %d %s, where the previous release refuses the read with 400 %s; want that refusal, or a 2xx or 404 answer",
				named, answer.status, abbreviatedBody(answer.body), code))
		}
	}
	return lines, members, answers
}

// controlRefusal is a 400 answer with code, and with key where key is not empty, as Dispatch writes
// a refusal: a control's stand-in for a build's answer.
func controlRefusal(t *testing.T, code, key string) versionAnswer {
	t.Helper()
	refusal := map[string]string{"code": code, "error": "a control's refusal"}
	if key != "" {
		refusal["key"] = key
	}
	body, err := json.Marshal(refusal)
	if err != nil {
		t.Fatalf("encode a control's refusal: %v", err)
	}
	return versionAnswer{status: http.StatusBadRequest, header: http.Header{"Content-Type": {"application/json"}}, body: body}
}

// recordManifest reads every read through p until two readings in a row answer alike, and answers
// the last: the previous build's answers once what its writes left running has finished. Two
// readings of one build compare as answerDifference holds them, where a member one answer holds and
// the other lacks differs. A read whose answer changes on every reading never settles, and the wait
// gives up naming it: a member or a header a server makes again on each read belongs in
// unreadMembers or unreadHeaders, with its reason.
func recordManifest(t *testing.T, p *dispatchProcess, reads []versionRead) versionManifest {
	t.Helper()
	var manifest versionManifest
	testwait.Until(t, "two readings in a row of every read through the previous build to answer alike (the reads whose answers still changed)", func() (string, bool) {
		reading := readEvery(reads, readThrough(t, p))
		if manifest.answers == nil {
			manifest = reading
			return "the first reading", false
		}
		changed, _ := manifest.differences(reading, oneBuild)
		manifest = reading
		return strings.Join(changed, "\n"), len(changed) == 0
	})
	return manifest
}

// The previous build alone migrated the database, and alone serves it: it writes the documents the
// read-back reads (writePreviousWorld), with uploads, edits, a named version, approvals, a former
// file version of a document artifact and two files. Once every pass its writes started has run
// (awaitNothingOwed) and the keyword fill has reached the cut, the test records the manifest at the
// previous build's schema, before this build's migrations: the answer of every read of the routes
// that return version text (previousWorld.reads), each at the present and at the cut, which falls
// strictly between the chain's versions 3 and 4; each version's id and raw SHA-256; and each
// approval's content hash. The previous build's answer to each read at the cut decides how it is
// held (sortCuts). Where it answers the cut, with a version, with 404 for a version written after
// the cut, or with the refusal its read at the present gets too, this build's answer is compared
// as any answer is, so a route that no longer answers as of a cut fails. Where it refuses the read
// because the route takes no cut, with 400 QUERY_KEY_UNKNOWN naming as_of or 400 AS_OF_NOT_SERVED,
// the previous release has no answer at the cut, and this build answers it with the same refusal,
// by status and code alone, or with a 2xx or a 404 answer, an addition the test names. Any other
// answer at the cut is a build that answers no version where it should, and fails, naming the
// read. The text at the cut must be the chain's version 3, and the manifest must hold answers,
// versions and approvals, or the comparison would hold nothing.
//
// Then this build starts beside the previous build, which runs its migrations, and once every pass
// its boot started has run, every answer of this build equals the manifest, but for the reads at
// the cut the previous build refused for the cut, held as above (heldToTheManifest): its status;
// every header, its presence and its values, but those a server makes again on each read
// (unreadHeaders) and an ETag's value, since both builds send an ETag or neither does and its value
// is each build's own validator; and its body, but the members a server makes again on each read
// (unreadMembers) and each member the previous release does not send, an addition a deployed
// client ignores, which the test names in its output and does not compare. So does every answer of
// the previous build, which still serves beside it, where a member one answer holds and the other
// lacks differs; each version keeps its id and raw SHA-256 and each approval its content hash; no
// row holds a delta, and none the previous build wrote before the record holds a schema version. A
// difference names the build, the version or list, the route and the request. Outside that
// comparison, this build answers a change set from a former file version of a document, on both
// APIs, with 400 NOT_DOCUMENT naming that version: a change set compares two versions that store
// document text, and the previous release can answer that one otherwise. Last, this build approves
// each version the previous build approved, and its approval's content hash is the one the
// previous build's holds. Each control first finds this build's answer to its read equal to the
// manifest's, then changes one answer and must fail the comparison with a line naming that version
// and route. Three controls hold the reads at the cut: one the previous build answered 200, which
// this build refuses with 400 QUERY_KEY_UNKNOWN naming as_of, fails, naming the read; one the
// previous build refused for its cut, which this build answers 200, is an addition and no failure;
// and one the previous build refuses with another code, where it answers its read at the present
// 200, fails, naming the read.
func TestEveryVersionThePreviousReleaseWroteReadsBackTheSame(t *testing.T) {
	ctx := context.Background()
	builds := newTwoBuildsOnThePreviousSchema(t)
	previous := builds.startPrevious(t, nil)
	previousRecords := hasTable(t, builds.database, "artifact_version_forms")
	world := writePreviousWorld(t, builds)
	awaitNothingOwed(t, builds.database)
	awaitKeywordFillPast(t, builds.database, world.cut, 0)
	present, cuts := world.reads(t)
	atCut := make([]versionRead, len(cuts))
	for index, cut := range cuts {
		atCut[index] = cut.atCut
	}
	reads := slices.Concat(present, atCut)
	manifest := recordManifest(t, previous, reads)
	held := sortCuts(cuts, manifest)
	if len(held.refused) > 0 {
		t.Fatalf("the previous build answers %d of the %d reads at the cut %s with neither a version, a 404, the refusal its read at the present gets, nor a refusal of the cut:\n%s",
			len(held.refused), len(cuts), world.cut, strings.Join(held.refused, "\n"))
	}

	type versionFact struct {
		document *servedDocument
		number   int
		id       string
		raw      string
	}
	var facts []versionFact
	for _, document := range world.documents {
		for _, number := range document.numbers {
			read := document.downloadRead(number)
			answer := manifest.answers[read.key()]
			if answer.status != http.StatusOK {
				t.Fatalf("the previous build answers %s, %s, with %d %s; want its bytes", read.subject, read, answer.status, abbreviatedBody(answer.body))
			}
			sum := sha256.Sum256(answer.body)
			facts = append(facts, versionFact{document: document, number: number, raw: hex.EncodeToString(sum[:])})
		}
	}
	versionIDs := func() []string {
		ids := make([]string, len(facts))
		for index, fact := range facts {
			found := queryRows(t, builds, "read a version's id", `select id::text from artifact_versions where artifact_id = $1::uuid and number = $2`,
				fact.document.id, fact.number)
			if len(found) != 1 {
				t.Fatalf("%s holds %d rows of version %d", fact.document.name, len(found), fact.number)
			}
			ids[index] = found[0]
		}
		return ids
	}
	for index, id := range versionIDs() {
		facts[index].id = id
	}
	for _, approval := range world.approvals {
		if approval.hash = approvalHash(t, builds, approval.document.id, approval.number, dispatchTestLogin); approval.hash == "" {
			t.Fatalf("the previous build's approval of %s version %d holds no content hash", approval.document.name, approval.number)
		}
	}

	answeredNow, answeredAtCut := 0, 0
	for _, read := range present {
		if manifest.answers[read.key()].status == http.StatusOK {
			answeredNow++
		}
	}
	for _, cut := range held.answered {
		if manifest.answers[cut.atCut.key()].status == http.StatusOK {
			answeredAtCut++
		}
	}
	if len(reads) == 0 || len(facts) == 0 || len(world.approvals) == 0 || answeredNow == 0 || answeredAtCut == 0 {
		t.Fatalf("the manifest holds %d reads (%d answered 200 at the present, %d of the %d it answered as of the cut), %d versions and %d approvals; an empty manifest compares nothing",
			len(reads), answeredNow, answeredAtCut, len(held.answered), len(facts), len(world.approvals))
	}
	textAtTheCut := manifest.answers[versionRead{target: atTheCut(t, "/api/v1/artifacts/"+world.chain.id+"/text", world.cut)}.key()]
	versionAtTheCut := manifest.answers[versionRead{target: "/api/v1/artifacts/" + world.chain.id + "/versions/" + strconv.Itoa(readBackChainAtTheCut)}.key()]
	gotAtTheCut, readAtTheCut := versionMarkdownIn(textAtTheCut)
	wantAtTheCut, readVersion := versionMarkdownIn(versionAtTheCut)
	if !readAtTheCut || !readVersion || gotAtTheCut != wantAtTheCut || !strings.Contains(wantAtTheCut, readBackEarlierWord) {
		t.Fatalf("the previous build answers the chain's text at the cut %s with %s; want version %d's text, %s",
			world.cut, abbreviatedBody(textAtTheCut.body), readBackChainAtTheCut, abbreviatedBody(versionAtTheCut.body))
	}

	current := builds.startCurrent(t, nil)
	if !hasTable(t, builds.database, "artifact_version_forms") {
		t.Fatalf("the %s started on the database and it holds no artifact_version_forms: its migrations did not run", builds.currentName())
	}
	awaitNothingOwed(t, builds.database)
	awaitKeywordFillPast(t, builds.database, world.cut, store.TextVersionsRules)
	currentReading := readEvery(reads, readThrough(t, current))
	previousReading := readEvery(reads, readThrough(t, previous))
	var problems []string
	currentLines, additions, cutAnswers := heldToTheManifest(manifest, present, held, currentReading)
	for _, line := range currentLines {
		problems = append(problems, "the "+builds.currentName()+": "+line)
	}
	previousLines, _ := manifest.differences(previousReading, oneBuild)
	for _, line := range previousLines {
		problems = append(problems, "the "+builds.previousName()+", beside it: "+line)
	}
	for _, addition := range additions {
		t.Logf("the %s: %s: the previous release does not send this member, and the comparison does not compare it", builds.currentName(), addition)
	}
	logCutAnswer := func(t *testing.T, answer string) {
		t.Logf("the %s: %s: an addition, since the previous release gives a client no answer at the cut to depend on", builds.currentName(), answer)
	}
	for _, answer := range cutAnswers {
		logCutAnswer(t, answer)
	}
	for index, id := range versionIDs() {
		fact := facts[index]
		if id != fact.id {
			problems = append(problems, fmt.Sprintf("%s version %d: its id is %s, and %s in the manifest", fact.document.name, fact.number, id, fact.id))
		}
		read := fact.document.downloadRead(fact.number)
		sum := sha256.Sum256(currentReading.answers[read.key()].body)
		if raw := hex.EncodeToString(sum[:]); raw != fact.raw {
			problems = append(problems, fmt.Sprintf("%s, %s: the %s answers bytes of SHA-256 %s, and %s in the manifest", read.subject, read, builds.currentName(), raw, fact.raw))
		}
	}
	for _, approval := range world.approvals {
		if hash := approvalHash(t, builds, approval.document.id, approval.number, dispatchTestLogin); hash != approval.hash {
			problems = append(problems, fmt.Sprintf("the previous build's approval of %s version %d holds the content hash %s, and %s in the manifest",
				approval.document.name, approval.number, hash, approval.hash))
		}
	}
	var rewritten int
	if err := builds.database.Pool.QueryRow(ctx, `
		select count(*) from artifact_version_forms where text_form is not null or delta is not null or ($1 and schema_version is not null)
	`, !previousRecords).Scan(&rewritten); err != nil {
		t.Fatalf("count the form rows that hold a delta or a schema version: %v", err)
	}
	if rewritten != 0 {
		problems = append(problems, fmt.Sprintf("%d version form rows hold a delta, or a schema version the previous build did not write, once the %s started", rewritten, builds.currentName()))
	}
	if len(problems) > 0 {
		t.Errorf("%d answers and facts differ from the manifest the previous build (%s) answered at its own schema:\n%s",
			len(problems), builds.build.commit, strings.Join(problems, "\n"))
	}

	// A change set compares two versions that store document text, so one from a former file
	// version of a document is the refusal this build answers on purpose, 400 NOT_DOCUMENT naming
	// that version. The comparison above does not hold it, since the previous release can answer it
	// otherwise: the plan's version 1, stored as a file before a Markdown upload made the plan a
	// document (seedFileUnderRoleName), is such a version.
	formerFiles := 0
	for _, document := range world.documents {
		if document.file {
			continue
		}
		last := strconv.Itoa(document.textNumbers[len(document.textNumbers)-1])
		for _, number := range document.numbers {
			if slices.Contains(document.textNumbers, number) {
				continue
			}
			formerFiles++
			from := strconv.Itoa(number)
			for _, target := range []string{
				"/api/v1/artifacts/" + document.id + "/changes?" + url.Values{"from": {from}, "to": {last}}.Encode(),
				"/api/v2/artifacts/" + document.id + "/changes?" + url.Values{"version_from": {from}, "version_to": {last}}.Encode(),
			} {
				answer := current.send(t, http.MethodGet, target, "", asUser(dispatchTestLogin))
				var refusal struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				if err := json.Unmarshal(answer.body, &refusal); err != nil || answer.status != http.StatusBadRequest ||
					refusal.Code != "NOT_DOCUMENT" || !strings.Contains(refusal.Error, "version "+from) {
					t.Errorf("the %s answers GET %s, a change set from %s version %s, which stores a file, with %d %s; want 400 NOT_DOCUMENT naming version %s",
						builds.currentName(), target, document.name, from, answer.status, abbreviatedBody(answer.body), from)
				}
			}
		}
	}
	if formerFiles == 0 {
		t.Error("no document of the read-back holds a former file version, so the change set's refusal of one is not held")
	}

	for _, approval := range world.approvals {
		approveVersion(t, current, readBackReviewer, approval.document.id, approval.number)
		if hash := approvalHash(t, builds, approval.document.id, approval.number, readBackReviewer); hash != approval.hash {
			t.Errorf("%s version %d: the %s's approval (POST /api/v1/artifacts/{id}/versions/{n}/reviews) holds the content hash %q, where the previous build's holds %q",
				approval.document.name, approval.number, builds.currentName(), hash, approval.hash)
		}
	}

	t.Run("control: a manifest entry changed by one byte fails the comparison, naming its version and route", func(t *testing.T) {
		read := world.chain.downloadRead(readBackChainAtTheCut)
		if line, _ := manifest.difference(read, currentReading, acrossBuilds); line != "" {
			t.Fatalf("the control needs an entry this build's answer equals, and %s", line)
		}
		line, _ := manifest.withOneByteChanged(t, read).difference(read, currentReading, acrossBuilds)
		if !strings.HasPrefix(line, read.subject+", "+read.route+" ("+read.target) {
			t.Errorf("the manifest's answer to %s, %s, changed by one byte fails the comparison with %q; want a line naming that version and route", read.subject, read, line)
		}
	})

	number := strconv.Itoa(readBackChainAtTheCut)
	versionJSON := versionRead{subject: world.chain.name + " version " + number, route: "GET /api/v1/artifacts/{id}/versions/{number}",
		target: "/api/v1/artifacts/" + world.chain.id + "/versions/" + number}
	versionV2 := versionRead{subject: world.chain.name + " version " + number, route: "GET /api/v2/artifacts/{id}/versions/{number}",
		target: "/api/v2/artifacts/" + world.chain.id + "/versions/" + number}
	const addedHeader = "X-Read-Back-Control"
	for _, control := range []struct {
		name   string
		read   versionRead
		change func(t *testing.T, answer *versionAnswer)
	}{
		{"control: a member the manifest's answer holds, removed from this build's answer, fails the comparison, naming its version and route", versionJSON,
			func(t *testing.T, answer *versionAnswer) {
				changeVersionJSON(t, answer, func(object map[string]any) { delete(object, "markdown") })
			}},
		{"control: one byte of a member's value, changed in this build's answer, fails the comparison, naming its version and route", versionJSON,
			func(t *testing.T, answer *versionAnswer) {
				changeVersionJSON(t, answer, func(object map[string]any) {
					markdown, _ := object["markdown"].(string)
					changed, ok := oneByteChanged([]byte(markdown))
					if !ok {
						t.Fatalf("the markdown of this build's answer to %s, %s, holds no ASCII letter or digit to change: %q", versionJSON.subject, versionJSON, markdown)
					}
					object["markdown"] = string(changed)
				})
			}},
		{"control: this build's answer with no ETag, where the manifest's answer carries one, fails the comparison, naming its version and route", versionV2,
			func(t *testing.T, answer *versionAnswer) {
				if manifest.answers[versionV2.key()].header.Get("ETag") == "" {
					t.Fatalf("the control needs an answer whose manifest answer carries an ETag, and the manifest's answer to %s, %s, carries none", versionV2.subject, versionV2)
				}
				answer.header.Del("ETag")
			}},
		{"control: a header this build's answer adds, which the manifest's answer lacks, fails the comparison, naming its version and route", versionJSON,
			func(t *testing.T, answer *versionAnswer) {
				if values := manifest.answers[versionJSON.key()].header.Values(addedHeader); values != nil {
					t.Fatalf("the control needs a header the manifest's answer lacks, and its answer to %s, %s, carries %s %q", versionJSON.subject, versionJSON, addedHeader, values)
				}
				answer.header.Set(addedHeader, "added")
			}},
	} {
		t.Run(control.name, func(t *testing.T) {
			if line, _ := manifest.difference(control.read, currentReading, acrossBuilds); line != "" {
				t.Fatalf("the control needs an entry this build's answer equals, and %s", line)
			}
			changed := currentReading.withAnswer(control.read, func(answer *versionAnswer) { control.change(t, answer) })
			if line, _ := manifest.difference(control.read, changed, acrossBuilds); !strings.HasPrefix(line, control.read.subject+", "+control.read.String()+": ") {
				t.Errorf("this build's answer to %s, %s, changed so, fails the comparison with %q; want a line naming that version and route", control.read.subject, control.read, line)
			}
		})
	}

	namesRead := func(lines []string, read versionRead) int {
		prefix := read.subject + ", " + read.String() + ": "
		count := 0
		for _, line := range lines {
			if strings.HasPrefix(line, prefix) {
				count++
			}
		}
		return count
	}
	t.Run("control: a read at the cut the previous build answered 200, which this build refuses for its cut, fails the read-back, naming the read", func(t *testing.T) {
		index := slices.IndexFunc(held.answered, func(cut cutRead) bool { return manifest.answers[cut.atCut.key()].status == http.StatusOK })
		if index < 0 {
			t.Fatal("the control needs a read at the cut the previous build answered 200, and the manifest holds none")
		}
		read := held.answered[index].atCut
		if lines, _, _ := heldToTheManifest(manifest, present, held, currentReading); namesRead(lines, read) != 0 {
			t.Fatalf("the control needs a read at the cut this build's answer equals, and %s, %s, differs: %q", read.subject, read, lines)
		}
		changed := currentReading.withAnswer(read, func(answer *versionAnswer) { *answer = controlRefusal(t, "QUERY_KEY_UNKNOWN", "as_of") })
		if lines, _, _ := heldToTheManifest(manifest, present, held, changed); namesRead(lines, read) != 1 {
			t.Errorf("this build's answer to %s, %s, replaced by 400 QUERY_KEY_UNKNOWN naming as_of, fails the read-back with %q; want one line naming that read", read.subject, read, lines)
		}
	})
	t.Run("control: a read at the cut the previous build refused for its cut, which this build answers 200, is an addition and no failure", func(t *testing.T) {
		index := slices.IndexFunc(held.withoutCut, func(cut cutRead) bool { return currentReading.answers[cut.present.key()].status == http.StatusOK })
		if index < 0 {
			t.Fatal("the control needs a read at the cut the previous build refused for its cut, where this build answers its read at the present 200, and the reading holds none")
		}
		read, atThePresent := held.withoutCut[index].atCut, currentReading.answers[held.withoutCut[index].present.key()]
		if lines, _, _ := heldToTheManifest(manifest, present, held, currentReading); namesRead(lines, read) != 0 {
			t.Fatalf("the control needs a read at the cut this build's answer holds to the previous build's refusal, and %s, %s, differs: %q", read.subject, read, lines)
		}
		changed := currentReading.withAnswer(read, func(answer *versionAnswer) { *answer = atThePresent })
		lines, _, answers := heldToTheManifest(manifest, present, held, changed)
		if namesRead(lines, read) != 0 || namesRead(answers, read) != 1 {
			t.Errorf("this build's answer to %s, %s, replaced by its 200 answer at the present, is held as the lines %q and the additions %q; want one addition naming that read and no line", read.subject, read, lines, answers)
		}
		for _, answer := range answers {
			if namesRead([]string{answer}, read) == 1 {
				logCutAnswer(t, answer)
			}
		}
	})
	t.Run("control: a read at the cut the previous build refuses with another code, where it answers its read at the present 200, fails, naming the read", func(t *testing.T) {
		index := slices.IndexFunc(held.answered, func(cut cutRead) bool {
			return manifest.answers[cut.present.key()].status == http.StatusOK && manifest.answers[cut.atCut.key()].status == http.StatusOK
		})
		if index < 0 {
			t.Fatal("the control needs a read the previous build answered 200 at the present and at the cut, and the manifest holds none")
		}
		read := held.answered[index].atCut
		changed := manifest.withAnswer(read, func(answer *versionAnswer) { *answer = controlRefusal(t, "INVALID_QUERY", "") })
		if refused := sortCuts(cuts, changed).refused; len(refused) != 1 || !strings.HasPrefix(refused[0], read.subject+", "+read.String()+": 400 ") {
			t.Errorf("the previous build's answer to %s, %s, replaced by 400 INVALID_QUERY, fails the read-back with %q; want one refusal naming that read", read.subject, read, refused)
		}
	})

	routes := map[string]bool{}
	for _, read := range reads {
		routes[read.route] = true
	}
	t.Logf("the previous build, commit %s, answered %d reads (%d answered 200 at the present; of the %d reads at the cut %s, it answered %d as of the cut, %d of them 200, and refused %d because the route takes no cut) of %d versions; the %s and the previous build beside it were held to them on these %d routes:\n%s",
		builds.build.commit, len(reads), answeredNow, len(cuts), world.cut, len(held.answered), answeredAtCut, len(held.withoutCut), len(facts), builds.currentName(), len(routes), strings.Join(slices.Sorted(maps.Keys(routes)), "\n"))
}

// ───── each build reads every version the other writes ──────────────────────

// writtenVersion is one version a build wrote, the test's record of which: its document, its
// number, the build that wrote it (nil for the row seedFileUnderRoleName stores), how, and a text it
// must hold ("" where the test checks none).
type writtenVersion struct {
	document *servedDocument
	number   int
	writer   *documentSide
	how      string
	holds    string
}

// settleThroughTheSocket types paragraph at the end of the document through a document socket of
// writer's process, opened with the page parameters writer's own page presents and authenticated
// with that page's token, as a person typing in that build's page does, once the socket's copy
// holds held. The room's settlement then writes the next version; it answers that version's
// number and true.
//
// Where the page admission's rule (admittedScope) admits writer's own page read-only while both
// builds serve - as it does on both builds once the newer one creates elements of a manifest
// version the older one cannot read, until the older build is gone - no person can type in that
// page, so no settlement writes a version. Then it opens the socket, requires the server to admit
// it read-only, as the rule says, and answers false.
func settleThroughTheSocket(t *testing.T, builds *twoBuilds, writer documentSide, artifactID, held, paragraph string) (int, bool) {
	t.Helper()
	if scope := admittedScope(writer, writer, builds.fleet(t)); scope != writableScope {
		socket := openDocumentSocket(t, writer.process, artifactID, writer.page)
		if socket.scope != scope {
			t.Fatalf("the %s admits its own page's socket (%s) as %q while both builds serve, want %q", writer.name, writer.page, socket.scope, scope)
		}
		t.Logf("the %s admits its own page's socket (%s) as %q while both builds serve, so no settlement writes a version of %s", writer.name, writer.page, socket.scope, artifactID)
		return 0, false
	}
	before, _ := latestVersionOf(t, writer.process, artifactID)
	address := "ws://127.0.0.1:" + strconv.Itoa(writer.process.port) + "/ws/doc/" + artifactID + "?" + writer.page.query.Encode()
	editor := docstest.Dial(t, address, http.Header{"X-Dispatch-User": {dispatchTestLogin}}, artifactID, crdt.New())
	defer editor.Close()
	if _, err := editor.AwaitAuthentication(t, writer.page.token); err != nil {
		t.Fatalf("authenticate the %s's document socket for %s (%s): %v:\n%s", writer.name, artifactID, writer.page, err, writer.process.Output.String())
	}
	holding := func(peer *docstest.Peer) string {
		if rendered := markdown(peer); !strings.Contains(rendered, held) {
			return rendered
		}
		return held
	}
	if err := editor.AwaitText(t, holding, held); err != nil {
		t.Fatalf("the %s's document socket for %s: %v", writer.name, artifactID, err)
	}
	typed, err := pmdoc.Parse(paragraph + "\n")
	if err != nil {
		t.Fatalf("parse %q: %v", paragraph, err)
	}
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := editor.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		tree.Children = append(tree.Children, typed.Children...)
		changeErr = pmdoc.Update(txn, fragment, tree)
	}); err != nil || changeErr != nil {
		t.Fatalf("type %q on the %s's document socket: %v %v", paragraph, writer.name, err, changeErr)
	}
	settled := testwait.Until(t, fmt.Sprintf("the %s's settlement of %s to write a version holding %q", writer.name, artifactID, paragraph), func() (int, bool) {
		number, stored := latestVersionOf(t, writer.process, artifactID)
		return number, number > before && strings.Contains(stored, paragraph)
	})
	return settled, true
}

// versionMarkdownThrough is the markdown of version number of the document as p serves it (GET
// /api/v1/artifacts/{id}/versions/{n}).
func versionMarkdownThrough(t *testing.T, p *dispatchProcess, artifactID string, number int) string {
	t.Helper()
	var version struct {
		Markdown string `json:"markdown"`
	}
	getJSON(t, p, "/api/v1/artifacts/"+artifactID+"/versions/"+strconv.Itoa(number), &version)
	return version.Markdown
}

// Both builds serve one database, which the previous build alone migrated before this build's
// migrations ran beside it. The previous build creates the issue, whose spec it writes, and makes
// the plan, stored as a file by an older upload (seedFileUnderRoleName), a document with a Markdown
// upload. Then each build writes a document of its own: an upload that creates it, an upload of its
// next version, an edit, a named version, and a settlement through the document socket its own page
// opens, where the page admission lets that page write (settleThroughTheSocket); the test records
// which build wrote each version. The other build reads each document and each version through the
// routes that return version text (servedDocument.reads), and the current build's answer to each
// read equals the previous build's, whichever build wrote, as
// answerDifference holds this build's answer to the previous release's: the test names in its
// output each member the previous build does not send, and compares the rest of the answer. Each
// version the other build reads holds what its writer wrote. No form row holds a delta
// (text_form and delta are null). Each version this build wrote records pmdoc.DocumentSince of its
// text as its schema version in its form row; each the previous build wrote records none, unless
// the previous build's own migrations made artifact_version_forms, as this tree built as the
// previous build does in dispatch-two-builds-same; a file records none. This build's process,
// found in the registry by its commit, has its row in server_process_version_forms at
// processes.VersionForms, and the previous build's has no row there, or one at VersionForms where
// its own migrations made that table. Last, the CLI of each build, against the other build's
// server, reads the plan's former file version, the plan's document version and a version the
// other build wrote (`dispatch doc-read --version <n>`), each as it is stored.
func TestEachBuildReadsEveryVersionTheOtherWrites(t *testing.T) {
	ctx := context.Background()
	builds := newTwoBuildsOnThePreviousSchema(t)
	builds.startPrevious(t, nil)
	previousRecords := hasTable(t, builds.database, "artifact_version_forms")
	previousForms := "no row"
	if hasTable(t, builds.database, "server_process_version_forms") {
		previousForms = strconv.Itoa(processes.VersionForms)
	}
	builds.startCurrent(t, nil)
	sides := builds.documentSides(t)
	previousSide, currentSide := &sides[0], &sides[1]
	previous := previousSide.process

	project := uniqueProjectKey(t, "XBV")
	previous.createProject(t, project, "Versions each build writes")
	issue, specID := createDocument(t, previous, project, "Each build reads the other's versions", "# Versions across builds\n\nThe spec the previous build wrote.\n")
	issueArtifacts := "/api/v1/issues/" + issue + "/artifacts"
	twinRoute := "/api/v1/issues/{key}/artifacts"
	planID := seedFileUnderRoleName(t, builds.database, issue, "plan.md", readBackPlanType, []byte(readBackPlanFile))
	const planMarkdown = "# Plan\n\nThe plan the previous build made a document.\n"
	if _, number := uploadText(t, previous, issueArtifacts, "plan.md", planMarkdown, nil); number != 2 {
		t.Fatalf("the Markdown upload under plan.md onto the plan stored as a file wrote version %d, want 2", number)
	}
	spec := readServedDocument(t, previous, specID, issueArtifacts, twinRoute)
	plan := readServedDocument(t, previous, planID, issueArtifacts, twinRoute)
	written := []writtenVersion{
		{document: spec, number: 1, writer: previousSide, how: "issue creation", holds: "The spec the previous build wrote."},
		{document: plan, number: 1, how: "an older upload of a file"},
		{document: plan, number: 2, writer: previousSide, how: "an upload that made the file a document", holds: "The plan the previous build made a document."},
	}

	own := map[*documentSide]*servedDocument{}
	for _, writer := range []*documentSide{previousSide, currentSide} {
		// The texts name the build by a plain word, so its markdown renders as written.
		label := strings.Fields(writer.name)[0] + " build"
		p, name := writer.process, "written-by-the-"+strings.Fields(writer.name)[0]+".md"
		id, first := uploadText(t, p, issueArtifacts, name, "# Written by the "+label+"\n\nThe first upload of the "+label+".\n", nil)
		secondText := "The second upload of the " + label + "."
		_, second := uploadText(t, p, issueArtifacts, name, "# Written by the "+label+"\n\n"+secondText+"\n", p.uploadBase(t, issueArtifacts, name))
		edit := "The edit of the " + label + "."
		appendParagraph(t, p, id, edit)
		edited, _ := latestVersionOf(t, p, id)
		named := nameVersion(t, p, id, "The "+label+"'s edit, named")
		typed := "Typed on the document socket of the " + label + "."
		settled, settles := settleThroughTheSocket(t, builds, *writer, id, edit, typed)
		waitForSettled(t, builds, id)
		document := readServedDocument(t, p, id, issueArtifacts, twinRoute)
		own[writer] = document
		written = append(written,
			writtenVersion{document: document, number: first, writer: writer, how: "an upload that created it", holds: "The first upload of the " + label + "."},
			writtenVersion{document: document, number: second, writer: writer, how: "an upload", holds: secondText},
			writtenVersion{document: document, number: edited, writer: writer, how: "an edit", holds: edit},
			writtenVersion{document: document, number: named, writer: writer, how: "a named version", holds: edit},
		)
		if settles {
			written = append(written, writtenVersion{document: document, number: settled, writer: writer, how: "a settlement through the document socket", holds: typed})
		}
	}

	// Each read below is made through both builds, one after the other, so every pass the writes
	// started has run first: an edit notice that went between the two would differ them.
	awaitNothingOwed(t, builds.database)

	var deltas int
	if err := builds.database.Pool.QueryRow(ctx, `select count(*) from artifact_version_forms where text_form is not null or delta is not null`).Scan(&deltas); err != nil {
		t.Fatalf("count the form rows that hold a delta: %v", err)
	}
	if deltas != 0 {
		t.Errorf("%d version form rows hold text_form or delta; every row either build writes is whole", deltas)
	}

	for _, version := range written {
		var recorded *int
		var stored *string
		if err := builds.database.Pool.QueryRow(ctx, `
			select f.schema_version, v.markdown
			  from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
			 where v.artifact_id = $1::uuid and v.number = $2`,
			version.document.id, version.number).Scan(&recorded, &stored); err != nil {
			t.Fatalf("read %s version %d: %v", version.document.name, version.number, err)
		}
		var want *int
		writer := version.writerName()
		if stored != nil && version.writer != nil && (version.writer == currentSide || previousRecords) {
			tree, err := pmdoc.ParseRendering(*stored)
			if err != nil {
				t.Fatalf("read %s version %d: %v\n%s", version.document.name, version.number, err, *stored)
			}
			since := pmdoc.DocumentSince(tree)
			want = &since
		}
		if (recorded == nil) != (want == nil) || recorded != nil && *recorded != *want {
			t.Errorf("%s version %d, written by %s through %s, records the schema version %s; want %s",
				version.document.name, version.number, writer, version.how, schemaVersionText(recorded), schemaVersionText(want))
		}
	}

	// Each process's version forms as its row in server_process_version_forms holds them, or "no
	// row" for a process that has none there.
	forms := map[string][]string{}
	rows, err := builds.database.Pool.Query(ctx, `
		select coalesce(p.commit, ''), coalesce(f.version_forms::text, 'no row')
		  from server_processes p left join server_process_version_forms f on f.instance = p.instance
		 order by p.started_at`)
	if err != nil {
		t.Fatalf("read the registered server processes: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var commit, form string
		if err := rows.Scan(&commit, &form); err != nil {
			t.Fatalf("read a registered server process: %v", err)
		}
		forms[commit] = append(forms[commit], form)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the registered server processes: %v", err)
	}
	if got, want := forms[builds.executable.stamp], []string{strconv.Itoa(processes.VersionForms)}; !slices.Equal(got, want) {
		t.Errorf("the %s's process, registered with commit %q, registers version forms %v in server_process_version_forms; want %v: %v",
			builds.currentName(), builds.executable.stamp, got, want, forms)
	}
	if got, want := forms[builds.build.commit], []string{previousForms}; !slices.Equal(got, want) {
		t.Errorf("the %s's process, registered with commit %s, registers version forms %v in server_process_version_forms; want %v: %v",
			builds.previousName(), builds.build.commit, got, want, forms)
	}

	for _, group := range []struct {
		writer, reader *documentSide
		documents      []*servedDocument
		lists          bool
	}{
		{previousSide, currentSide, []*servedDocument{spec, plan, own[previousSide]}, true},
		{currentSide, previousSide, []*servedDocument{own[currentSide]}, false},
	} {
		var reads []versionRead
		for _, document := range group.documents {
			reads = append(reads, document.reads()...)
		}
		if group.lists {
			reads = append(reads,
				versionRead{subject: "the issue's documents", route: "GET /api/v1/issues/{key}/artifacts", target: issueArtifacts},
				versionRead{subject: "the issue", route: "GET /api/v2/issues/{key}", target: "/api/v2/issues/" + issue},
				versionRead{subject: "the issue's documents with their text", route: "GET /api/v2/issues/{key}/artifacts", target: "/api/v2/issues/" + issue + "/artifacts?include=text"},
			)
		}
		// The previous build's answer is the base of each comparison, whichever build wrote, so a
		// member only the current build sends is an addition.
		writerReading := readEvery(reads, readThrough(t, group.writer.process))
		readerReading := readEvery(reads, readThrough(t, group.reader.process))
		previousReading, currentReading := writerReading, readerReading
		if group.reader == previousSide {
			previousReading, currentReading = readerReading, writerReading
		}
		lines, additions := previousReading.differences(currentReading, acrossBuilds)
		for _, line := range lines {
			t.Errorf("the %s reads otherwise than the %s, which wrote it, with the %s's answers as the manifest: %s", group.reader.name, group.writer.name, previousSide.name, line)
		}
		for _, addition := range additions {
			t.Logf("the %s's answer, of what the %s wrote: %s: the previous release does not send this member, and the comparison does not compare it", currentSide.name, group.writer.name, addition)
		}
	}
	for _, version := range written {
		for _, reader := range []*documentSide{previousSide, currentSide} {
			if reader == version.writer || version.holds == "" {
				continue
			}
			if stored := versionMarkdownThrough(t, reader.process, version.document.id, version.number); !strings.Contains(stored, version.holds) {
				t.Errorf("the %s reads %s version %d, written through %s, as\n%s\nwant it to hold %q", reader.name, version.document.name, version.number, version.how, stored, version.holds)
			}
		}
	}

	planSum := sha256.Sum256([]byte(readBackPlanFile))
	planHash := hex.EncodeToString(planSum[:])
	for _, run := range []struct {
		cli          cliBuild
		server       *documentSide
		otherWritten *servedDocument
	}{
		{builds.previousCLI(), currentSide, own[currentSide]},
		{builds.currentCLI(t), previousSide, own[previousSide]},
	} {
		home := t.TempDir()
		read := func(document *servedDocument, number int) string {
			t.Helper()
			return run.cli.runOK(t, run.server.process, run.server.name, home,
				"doc-read", "--issue", issue, "--artifact", document.id, "--version", strconv.Itoa(number)).stdout
		}
		if printed := read(plan, 1); !strings.Contains(printed, readBackPlanFile) || !strings.Contains(printed, "Content: sha256:"+planHash) {
			t.Errorf("the %s against the %s prints the plan's former file version 1 as\n%s\nwant its bytes %q and the line Content: sha256:%s",
				run.cli.name, run.server.name, printed, readBackPlanFile, planHash)
		}
		for _, version := range []struct {
			document *servedDocument
			number   int
		}{{plan, 2}, {run.otherWritten, run.otherWritten.numbers[len(run.otherWritten.numbers)-1]}} {
			want := versionMarkdownThrough(t, run.server.process, version.document.id, version.number)
			if printed := read(version.document, version.number); want == "" || !strings.Contains(printed, want) {
				t.Errorf("the %s against the %s prints %s version %d as\n%s\nwant its text\n%s", run.cli.name, run.server.name, version.document.name, version.number, printed, want)
			}
		}
	}
	t.Logf("the %s and the %s each read every version the other wrote:\n%s", builds.previousName(), builds.currentName(), writtenText(written))
}

// writerName is what a failure calls the build that wrote the version: "the <build>", or "no
// build" for the row seedFileUnderRoleName stores.
func (v writtenVersion) writerName() string {
	if v.writer == nil {
		return "no build"
	}
	return "the " + v.writer.name
}

// writtenText is one line for each written version: its document and number, the build that wrote
// it and how.
func writtenText(written []writtenVersion) string {
	var text strings.Builder
	for _, version := range written {
		fmt.Fprintf(&text, "\t%s version %d: %s, through %s\n", version.document.name, version.number, version.writerName(), version.how)
	}
	return text.String()
}

// schemaVersionText is a version row's schema_version as a failure says it: its number, or "none".
func schemaVersionText(recorded *int) string {
	if recorded == nil {
		return "none"
	}
	return strconv.Itoa(*recorded)
}
