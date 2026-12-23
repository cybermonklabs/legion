//go:build twobuild

// The stored-version half of the two-build suite. Every version the previous build wrote on a
// database it alone migrated reads back through this build, once this build's migrations have
// run and its version pass has stored the older versions as deltas, as the previous build
// answered it before they ran, and so it does from a restore of that database; each build reads
// every version the other writes as its writer reads it, the CLI of each build among the readers;
// and the reading build, the release before this one, reads every delta row this build's pass
// writes, beside it and alone after a rollback. twobuild_harness_test.go holds the harness the
// tests start their builds with, and version_read_back_test.go the comparison they hold each
// answer to, with its control.

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// readBackClient sends the read-back's reads. Its transport asks for no compression, so the test
// sends Accept-Encoding itself: a transport that asks for gzip decodes the answer and drops its
// Content-Encoding and Content-Length, which the comparison holds. Its transport is a clone of the
// default made before TestMain runs, as dispatchTestClient's is.
var readBackClient = &http.Client{Transport: func() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	return transport
}()}

// readThrough reads a versionRead through p as the test's login, asking for gzip as a client does,
// with Dispatch-Trees: 1 where the read asks for the trees. It keeps the status and headers as
// sent, and the body decoded from its Content-Encoding.
func readThrough(t *testing.T, p *dispatchProcess) func(versionRead) versionAnswer {
	return func(read versionRead) versionAnswer {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, p.url(read.target), nil)
		if err != nil {
			t.Fatalf("GET %s: %v", read.target, err)
		}
		request.Header.Set("Content-Type", "application/json")
		for name, values := range asUser(dispatchTestLogin) {
			request.Header[name] = values
		}
		request.Header.Set("Accept-Encoding", "gzip")
		if read.trees {
			request.Header.Set("Dispatch-Trees", "1")
		}
		response, err := readBackClient.Do(request)
		if err != nil {
			t.Fatalf("GET %s: %v", read.target, err)
		}
		defer func() { _ = response.Body.Close() }()
		sent, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("GET %s: read the answer: %v", read.target, err)
		}
		body := sent
		switch encoding := response.Header.Get("Content-Encoding"); encoding {
		case "":
		case "gzip":
			reader, err := gzip.NewReader(bytes.NewReader(sent))
			if err != nil {
				t.Fatalf("GET %s: the answer says Content-Encoding gzip: %v", read.target, err)
			}
			if body, err = io.ReadAll(reader); err != nil {
				t.Fatalf("GET %s: decode the gzipped answer: %v", read.target, err)
			}
		default:
			t.Fatalf("GET %s: the answer says Content-Encoding %q, which the read-back does not decode", read.target, encoding)
		}
		return versionAnswer{status: response.StatusCode, header: response.Header, body: body}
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
// the issue and its spec, the agent session and its file, the cut, every artifact, the references
// the reference reads name, and each version the previous build approved.
type previousWorld struct {
	project, issue, session string
	cut                     asof.Cut
	documents               []*servedDocument
	spec, chain, handbook   *servedDocument
	notes, brief            *servedDocument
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
	w.brief = readServedDocument(t, p, briefID, agentArtifacts, "/api/v1/agents/{session_id}/artifacts")
	w.documents = []*servedDocument{
		w.spec, w.chain, w.handbook, w.notes,
		readServedDocument(t, p, verificationID, issueTwin, issueTwinRoute),
		readServedDocument(t, p, planID, issueTwin, issueTwinRoute),
		readServedDocument(t, p, diagramID, issueTwin, issueTwinRoute),
		w.brief,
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

// reads is every read the read-back makes, each read again at the cut: a route that answers as_of
// answers the version visible then, or 404 for one written after it, and one that does not
// refuses it, which the manifest records alike.
func (w *previousWorld) reads(t *testing.T) []versionRead {
	t.Helper()
	var present []versionRead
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
	members := url.Values{"read": {
		"/api/v1/references?" + url.Values{"to": {w.chainRef}}.Encode(),
		"/api/v1/reference-targets?" + targets,
		"/api/v1/references/questions?" + url.Values{"kind": {"artifact"}, "id": {w.spec.id}}.Encode(),
		w.brief.twin + "/" + w.brief.slug,
	}}.Encode()
	several := "the references to " + w.chain.name + ", its targets, the spec's questions and " + w.brief.name + ", read together"
	add(several, "GET /api/v1/reference-reads", "/api/v1/reference-reads?"+members, true)
	add(several, "GET /api/v2/reference-reads", "/api/v2/reference-reads?"+members, true)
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

	reads := slices.Clone(present)
	for _, read := range present {
		atCut := read
		atCut.subject = read.subject + " at the cut " + w.cut.String()
		atCut.target = atTheCut(t, read.target, w.cut)
		reads = append(reads, atCut)
	}
	return reads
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
// approval's content hash. The text at the cut must be the chain's version 3, and the manifest
// must hold answers, versions and approvals, or the comparison would hold nothing.
//
// Then this build's migrate step runs its migrations and this build starts beside the previous
// build, with its version pass calling each 200 ms. Once the pass has nothing left
// (waitForVersionPass), every version is stored in the form the storage rule gives it
// (assertVersionForms), and once every pass its boot started has run, every answer of this build
// equals the manifest: its status; every header as the server sent it (readThrough),
// Content-Encoding and Vary among them, its presence and its values, but the values of those a
// server makes again on each read (unreadHeaders), of which Content-Length's presence is held, and
// an ETag's value, since both builds send an ETag or neither does and its value is each build's own
// validator; and its body, decoded from its Content-Encoding, but the members a server makes again
// on each read (unreadMembers) and each member the previous release does not send, an addition a
// deployed client ignores, which the test names in its output and does not compare; a read at the
// cut of a route that answers no as_of is refused QUERY_KEY_UNKNOWN by both builds, and a query key
// this build's route declares beside the previous release's keys is such an addition
// (declaredKeysAdded). So does every answer of the previous build, which still serves beside it,
// where a member one answer holds and the other lacks differs; each version keeps its id and raw
// SHA-256 and each approval its content hash; and none the previous build wrote before the record
// holds a schema version. A difference names the build, the version or list, the route and the
// request. The subtest restore dumps the database whole (storetest.Dump, whose tools
// storetest.RequireDumpTools finds before the first write), restores the dump into an empty
// database and starts this build on it with no pass and a NATS of its own, while the pair still
// serves: every read of the manifest answers there as the manifest holds it, the as-of reads at the
// cut and each document's live text, which its room loads from its stored updates, among them. Its
// control restores a dump without the version forms' rows, where the read of each version the pass
// made a delta differs from the manifest. Outside that comparison, this build answers a change set
// from a former file version of a document, on both APIs, with 400 NOT_DOCUMENT naming that
// version: a change set compares two versions that store document text, and the previous release
// can answer that one otherwise. Then this build approves each version the previous build approved,
// and its approval's content hash is the one the previous build's holds. Last, this build writes
// the chain's next versions (writeHeadVersions): an upload, an edit through the document's socket
// where its page may write, and an unchanged named save, the version before it approved. Once the
// pass has nothing left again, every version is in its rule's form, both builds read each new
// version as this build wrote it, and the approval's content hash is its text's SHA-256. Each
// control first finds this build's answer to its read equal to the manifest's, then changes one
// answer, or one byte of the stored delta it reads, and must fail the comparison with a line naming
// that version and route.
func TestEveryVersionThePreviousReleaseWroteReadsBackTheSame(t *testing.T) {
	ctx := context.Background()
	builds := newTwoBuildsOnThePreviousSchema(t)
	tools := storetest.RequireDumpTools(t, builds.database)
	previous := builds.startPrevious(t, nil)
	previousRecords := hasTable(t, builds.database, "artifact_version_forms")
	world := writePreviousWorld(t, builds)
	awaitNothingOwed(t, builds.database)
	awaitKeywordFillPast(t, builds.database, world.cut, 0)
	reads := world.reads(t)
	manifest := recordManifest(t, previous, reads)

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

	present, atCut := 0, 0
	for index, read := range reads {
		if manifest.answers[read.key()].status == http.StatusOK {
			if index < len(reads)/2 {
				present++
			} else {
				atCut++
			}
		}
	}
	if len(reads) == 0 || len(facts) == 0 || len(world.approvals) == 0 || present == 0 || atCut == 0 {
		t.Fatalf("the manifest holds %d reads (%d answered 200 at the present, %d at the cut), %d versions and %d approvals; an empty manifest compares nothing",
			len(reads), present, atCut, len(facts), len(world.approvals))
	}
	textAtTheCut := manifest.answers[versionRead{target: atTheCut(t, "/api/v1/artifacts/"+world.chain.id+"/text", world.cut)}.key()]
	versionAtTheCut := manifest.answers[versionRead{target: "/api/v1/artifacts/" + world.chain.id + "/versions/" + strconv.Itoa(readBackChainAtTheCut)}.key()]
	gotAtTheCut, readAtTheCut := versionMarkdownIn(textAtTheCut)
	wantAtTheCut, readVersion := versionMarkdownIn(versionAtTheCut)
	if !readAtTheCut || !readVersion || gotAtTheCut != wantAtTheCut || !strings.Contains(wantAtTheCut, readBackEarlierWord) {
		t.Fatalf("the previous build answers the chain's text at the cut %s with %s; want version %d's text, %s",
			world.cut, abbreviatedBody(textAtTheCut.body), readBackChainAtTheCut, abbreviatedBody(versionAtTheCut.body))
	}

	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, versionPassEvery200ms())
	if !hasTable(t, builds.database, "artifact_version_forms") {
		t.Fatalf("the %s's migrate step ran on the database and it holds no artifact_version_forms: its migrations did not run", builds.currentName())
	}
	// Every pass the boot started runs first, so no settlement writes a version once the version
	// pass has nothing left and the forms are read.
	awaitNothingOwed(t, builds.database)
	waitForVersionPass(t, builds.database)
	assertVersionForms(t, builds.database)
	awaitNothingOwed(t, builds.database)
	awaitKeywordFillPast(t, builds.database, world.cut, store.TextVersionsRules)
	currentReading := readEvery(reads, readThrough(t, current))
	previousReading := readEvery(reads, readThrough(t, previous))
	var problems []string
	currentLines, additions := manifest.differences(currentReading, acrossBuilds)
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
	var recorded int
	if err := builds.database.Pool.QueryRow(ctx, `
		select count(*) from artifact_version_forms where $1 and schema_version is not null
	`, !previousRecords).Scan(&recorded); err != nil {
		t.Fatalf("count the form rows that hold a schema version: %v", err)
	}
	if recorded != 0 {
		problems = append(problems, fmt.Sprintf("%d version form rows hold a schema version the previous build did not write, once the %s started", recorded, builds.currentName()))
	}
	if len(problems) > 0 {
		t.Errorf("%d answers and facts differ from the manifest the previous build (%s) answered at its own schema:\n%s",
			len(problems), builds.build.commit, strings.Join(problems, "\n"))
	}

	deltas := deltasOf(t, builds, world.documents)
	t.Run("restore", func(t *testing.T) {
		began := time.Now()
		restored, process := startOnARestore(t, builds, tools, "read-back")
		awaitNothingOwed(t, restored)
		awaitKeywordFillPast(t, restored, world.cut, store.TextVersionsRules)
		lines, additions := manifest.differences(readEvery(reads, readThrough(t, process)), acrossBuilds)
		for _, line := range lines {
			t.Errorf("the %s on the restored database: %s", builds.currentName(), line)
		}
		for _, addition := range additions {
			t.Logf("the %s on the restored database: %s: the previous release does not send this member, and the comparison does not compare it", builds.currentName(), addition)
		}
		stop(t, process)
		t.Logf("the dump, the restore, the boot and the %d reads of the restored database took %s", len(reads), time.Since(began).Round(time.Millisecond))
	})
	t.Run("restore control: a dump without the version forms' rows reads each version the pass made a delta otherwise, naming it", func(t *testing.T) {
		if len(deltas) == 0 {
			t.Fatal("the pass stored no version of the read-back as a delta, so the control holds nothing")
		}
		_, process := startOnARestore(t, builds, tools, "read-back-without-forms", "artifact_version_forms")
		reads := make([]versionRead, len(deltas))
		for index, delta := range deltas {
			reads[index] = delta.document.downloadRead(delta.number)
		}
		reading := readEvery(reads, readThrough(t, process))
		for _, read := range reads {
			if line, _ := manifest.difference(read, reading, acrossBuilds); line != "" {
				t.Logf("as the control needs: %s", line)
				continue
			}
			t.Errorf("%s, %s: a restore without the version forms' rows answers it as the manifest holds it, so the restore's comparison would pass a dump that loses its delta", read.subject, read)
		}
		stop(t, process)
	})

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

	written, approved := writeHeadVersions(t, builds, world)
	waitForVersionPass(t, builds.database)
	assertVersionForms(t, builds.database)
	for _, version := range written {
		path := "/api/v1/artifacts/" + world.chain.id + "/versions/" + strconv.Itoa(version.number)
		for _, reader := range []*dispatchProcess{previous, current} {
			if markdown := versionMarkdownThrough(t, reader, world.chain.id, version.number); markdown != version.text {
				t.Errorf("the %s reads %s version %d, which this build wrote at the head through %s, as\n%s\nwant\n%s",
					builds.buildName(reader), world.chain.name, version.number, version.how, markdown, version.text)
			}
			if answer := reader.send(t, http.MethodGet, path+"?download=true", "", asUser(dispatchTestLogin)); answer.status != http.StatusOK || string(answer.body) != version.text {
				t.Errorf("the %s answers GET %s?download=true, %s version %d, which this build wrote at the head through %s, with %d %s; want 200 and\n%s",
					builds.buildName(reader), path, world.chain.name, version.number, version.how, answer.status, abbreviatedBody(answer.body), version.text)
			}
		}
	}
	approvedSum := sha256.Sum256([]byte(approved.text))
	if hash := approvalHash(t, builds, world.chain.id, approved.number, readBackReviewer); hash != hex.EncodeToString(approvedSum[:]) {
		t.Errorf("%s version %d, written at the head through %s and approved by %s: the approval holds the content hash %q, where its text's SHA-256 is %s",
			world.chain.name, approved.number, approved.how, readBackReviewer, hash, hex.EncodeToString(approvedSum[:]))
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
				if held := manifest.answers[versionJSON.key()].header.Values(addedHeader); held != nil {
					t.Fatalf("the control needs a header the manifest's answer lacks, and its answer to %s, %s, carries %s %q", versionJSON.subject, versionJSON, addedHeader, held)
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

	t.Run("control: this build's gzipped answer with no Content-Encoding fails the comparison, naming the header, its version and route", func(t *testing.T) {
		at := slices.IndexFunc(reads, func(read versionRead) bool {
			line, _ := manifest.difference(read, currentReading, acrossBuilds)
			return manifest.answers[read.key()].header.Get("Content-Encoding") == "gzip" && line == ""
		})
		if at < 0 {
			t.Fatal("the control needs a read the previous build answered gzipped and this build's answer equals, and the manifest holds none")
		}
		read := reads[at]
		changed := currentReading.withAnswer(read, func(answer *versionAnswer) { answer.header.Del("Content-Encoding") })
		if line, _ := manifest.difference(read, changed, acrossBuilds); !strings.HasPrefix(line, read.subject+", "+read.String()+": ") || !strings.Contains(line, "Content-Encoding") {
			t.Errorf("this build's gzipped answer to %s, %s, with no Content-Encoding, fails the comparison with %q; want a line naming that version, route and header", read.subject, read, line)
		}
	})

	t.Run("control: one byte of a stored delta changed fails the comparison, naming its version and route", func(t *testing.T) {
		read := world.chain.downloadRead(readBackChainAtTheCut)
		var versionID string
		var delta []byte
		if err := builds.database.Pool.QueryRow(ctx, `
			select v.id::text, f.delta::text
			  from artifact_versions v join artifact_version_forms f on f.version_id = v.id
			 where v.artifact_id = $1::uuid and v.number = $2 and v.markdown is null and f.text_form = 2`,
			world.chain.id, readBackChainAtTheCut).Scan(&versionID, &delta); err != nil {
			t.Fatalf("the control needs %s, which the pass stores as a delta: %v", read.subject, err)
		}
		if line, _ := manifest.difference(read, readEvery([]versionRead{read}, readThrough(t, current)), acrossBuilds); line != "" {
			t.Fatalf("the control needs an entry this build's answer equals, and %s", line)
		}
		storeDelta := func(stored []byte) {
			t.Helper()
			if _, err := builds.database.Pool.Exec(ctx, `update artifact_version_forms set delta = $2::jsonb where version_id = $1::uuid`, versionID, string(stored)); err != nil {
				t.Fatalf("store the delta of %s: %v", read.subject, err)
			}
		}
		storeDelta(deltaWithOneByteChanged(t, delta))
		defer storeDelta(delta)
		line, _ := manifest.difference(read, readEvery([]versionRead{read}, readThrough(t, current)), acrossBuilds)
		if !strings.HasPrefix(line, read.subject+", "+read.route+" ("+read.target) {
			t.Errorf("%s, %s, read with one byte of its stored delta changed, fails the comparison with %q; want a line naming that version and route", read.subject, read, line)
		}
	})

	routes := map[string]bool{}
	gzipped := 0
	for _, read := range reads {
		routes[read.route] = true
		if manifest.answers[read.key()].header.Get("Content-Encoding") == "gzip" {
			gzipped++
		}
	}
	t.Logf("the previous build, commit %s, answered %d reads (%d answered 200 at the present, %d at the cut %s; %d answered gzipped) of %d versions; the %s and the previous build beside it were held to them on these %d routes:\n%s",
		builds.build.commit, len(reads), present, atCut, world.cut, gzipped, len(facts), builds.currentName(), len(routes), strings.Join(slices.Sorted(maps.Keys(routes)), "\n"))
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
// holds held. A socket joins its room read-only, and the answer to its token is what makes it
// writable (docs' Service.authorizeSchemaVersion), so the socket must answer writable before
// anything is typed. The room's settlement then writes the next version; it answers that
// version's number and true.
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
	if scope, err := editor.AwaitAuthentication(t, writer.page.token); err != nil || scope != writableScope {
		t.Fatalf("the %s admits its own page's socket (%s) with scope %q, %v; want %q, as the page admission states", writer.name, writer.page, scope, err, writableScope)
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

// registeredVersionForms is processes.VersionForms's value. It is a literal so that this file also
// compiles on a tree without that constant, as the read-back's control at the base runs it.
const registeredVersionForms = 2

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
// version the other build reads holds what its writer wrote. No form row holds a delta (text_form
// and delta are null), since no pass runs. Each version this build wrote records
// pmdoc.DocumentSince of its text as its schema version in its form row; each the previous build
// wrote records none, unless the previous build's own migrations made artifact_version_forms, as
// this tree built as the previous build does in dispatch-two-builds-same; a file records none.
// This build's process, found in the registry by its commit, has its row in
// server_process_version_forms at registeredVersionForms, and the previous build's has no row
// there, or one at that value where its own migrations made that table. Last, the CLI of each
// build, against the other build's server, reads the plan's former file version, the plan's
// document version and a version the other build wrote (`dispatch doc-read --version <n>`), each
// as it is stored. Both builds start with the version pass off (DISPATCH_VERSION_PASS=off, which
// a release before the pass ignores): where the previous build is this tree, as in the same-build
// pairing, its pass would otherwise store the older versions as deltas, and this test holds the
// rows each build's writes store.
func TestEachBuildReadsEveryVersionTheOtherWrites(t *testing.T) {
	ctx := context.Background()
	builds := newTwoBuildsOnThePreviousSchema(t)
	builds.startPrevious(t, versionPassOff())
	previousRecords := hasTable(t, builds.database, "artifact_version_forms")
	previousForms := "no row"
	if hasTable(t, builds.database, "server_process_version_forms") {
		previousForms = strconv.Itoa(registeredVersionForms)
	}
	builds.migrateLane(t, builds.executable)
	builds.startCurrent(t, versionPassOff())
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
	if got, want := forms[builds.executable.stamp], []string{strconv.Itoa(registeredVersionForms)}; !slices.Equal(got, want) {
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

// ───── the version pass ─────────────────────────────────────────────────────

// versionPassEvery200ms is the environment of a process of this tree whose version pass calls each
// 200 ms (DISPATCH_TEST_VERSION_PASS_INTERVAL), so a test waits for it in seconds; a release before
// the pass ignores the setting.
func versionPassEvery200ms() map[string]string {
	return map[string]string{"DISPATCH_TEST_VERSION_PASS_INTERVAL": "200ms"}
}

// versionPassOff is the environment of a process that runs no version pass (DISPATCH_VERSION_PASS);
// a release before the pass ignores the setting.
func versionPassOff() map[string]string {
	return map[string]string{"DISPATCH_VERSION_PASS": "off"}
}

// versionPassBound is the longest waitForVersionPass waits.
const versionPassBound = 120 * time.Second

// waitForVersionPass waits, asking each 200 ms within versionPassBound, until the version pass has
// nothing left on database: no document owed (artifact_version_pass_owed) and the sweep of the
// stored documents finished (artifact_version_pass_sweep.finished_at). A schema without those
// tables, one before the pass, runs no pass, so the wait returns at once and assertVersionForms
// is what fails there. A wait that gives up names each registered process whose version forms are
// not registeredVersionForms, since the pass writes no delta row while such a process is live.
func waitForVersionPass(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var tables bool
	if err := database.Pool.QueryRow(ctx, `
		select to_regclass('public.artifact_version_pass_owed') is not null
		   and to_regclass('public.artifact_version_pass_sweep') is not null`).Scan(&tables); err != nil {
		t.Fatalf("read whether the database holds the version pass's tables: %v", err)
	}
	if !tables {
		t.Log("the database holds no table of the version pass, so no pass runs on it and none is waited for")
		return
	}
	began := time.Now()
	var owed int
	var swept bool
	if !testwait.Holds(versionPassBound, 200*time.Millisecond, func() bool {
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from artifact_version_pass_owed),
			       coalesce((select finished_at is not null from artifact_version_pass_sweep), false)`).Scan(&owed, &swept); err != nil {
			t.Fatalf("read what the version pass has left: %v", err)
		}
		return owed == 0 && swept
	}) {
		rows, err := database.Pool.Query(ctx, `
			select coalesce(nullif(p.commit, ''), 'no commit') || ' (' || coalesce(f.version_forms::text, 'no row') || ')'
			  from server_processes p left join server_process_version_forms f on f.instance = p.instance
			 where f.version_forms is distinct from $1`, registeredVersionForms)
		if err != nil {
			t.Fatalf("read the registered processes' version forms: %v", err)
		}
		lacking, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the registered processes' version forms: %v", err)
		}
		t.Fatalf("the version pass left %d documents owed after %s, and its sweep finished: %t; the registered processes whose version forms are not %d, for which the pass writes no delta row: %q",
			owed, versionPassBound, swept, registeredVersionForms, lacking)
	}
	t.Logf("the version pass had nothing left %s after the wait began", time.Since(began).Round(time.Millisecond))
}

// storedVersionForm is one version of a document as assertVersionForms reads it: its document's id
// and name, its number, whether it stores document text, whether that text is whole, the
// delta_base of a delta, and the SHA-256 of its text (artifact_version_text_sha256).
type storedVersionForm struct {
	artifact, name  string
	number          int
	document, whole bool
	base            int
	sha             string
}

// ruleForm is the form the storage rule gives a document version: whole, or a delta on base, as a
// member of the run whose top base is, or as a top on the version after it.
type ruleForm struct {
	whole, member bool
	base          int
}

// ruleFormsOf is the form the storage rule gives each document version of rows, the versions of
// one document in number order. It is this file's own copy of the rule (the plan's model, and
// versions' plan), so the file compiles on a tree without it. A run is a longest range of
// consecutive document versions with equal text: each member, every version of it but its top,
// the highest, names the top. A top is whole where it is the newest version or the version after
// it is no document version; otherwise it is a delta on the version after it while a read from
// its block's first run walks at most 15 steps, a member's step to its top and a top's step to
// the version after it one step each, where entering the next run costs two once it has members,
// or while it is the newest version alone, which may yet grow; else it stays whole and starts the
// next block.
func ruleFormsOf(rows []storedVersionForm) map[int]ruleForm {
	type run struct{ first, top int }
	var runs []run
	for index, row := range rows {
		if !row.document {
			continue
		}
		if n := len(runs); n > 0 && runs[n-1].top == index-1 && rows[index-1].number == row.number-1 && rows[index-1].sha == row.sha {
			runs[n-1].top = index
			continue
		}
		runs = append(runs, run{first: index, top: index})
	}
	forms := map[int]ruleForm{}
	newest := rows[len(rows)-1].number
	worst, inBlock := 0, false
	for k, r := range runs {
		top := rows[r.top].number
		for index := r.first; index < r.top; index++ {
			forms[rows[index].number] = ruleForm{member: true, base: top}
		}
		members := 0
		if r.top > r.first {
			members = 1
		}
		if inBlock {
			worst += 1 + members
		} else {
			worst, inBlock = members, true
		}
		if top == newest || k+1 == len(runs) || rows[runs[k+1].first].number != top+1 {
			forms[top], inBlock = ruleForm{whole: true}, false
			continue
		}
		enter := 1
		if next := runs[k+1]; next.top > next.first || rows[next.top].number == newest {
			enter = 2
		}
		if worst+enter <= 15 {
			forms[top] = ruleForm{base: top + 1}
		} else {
			forms[top], inBlock = ruleForm{whole: true}, false
		}
	}
	return forms
}

// assertVersionForms reads every version of every document on database in its own SQL - whether
// its markdown is held, its form row's text_form and delta_base, and its text's SHA-256
// (artifact_version_text_sha256) - and fails t, naming each version whose stored form is not the
// one the storage rule gives it (ruleFormsOf): a whole row where the rule makes a delta, a delta
// where it keeps the row whole, or a delta on another version than the rule's, a member's on
// another than its run's top among them. Where no pass ran, as at the merge base, it fails on
// each version the rule makes a delta; where the rule makes none, the comparison holds nothing,
// and it fails too.
func assertVersionForms(t *testing.T, database *store.Store) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select v.artifact_id::text, a.name, v.number,
		       v.markdown is not null or coalesce(f.text_form = 2, false),
		       v.markdown is not null,
		       coalesce(f.delta_base, 0),
		       coalesce(artifact_version_text_sha256(v.artifact_id, v.number), '')
		  from artifact_versions v
		  join artifacts a on a.id = v.artifact_id
		  left join artifact_version_forms f on f.version_id = v.id
		 where a.kind = 'doc'
		 order by v.artifact_id, v.number`)
	if err != nil {
		t.Fatalf("read the versions' forms: %v", err)
	}
	var documents [][]storedVersionForm
	for rows.Next() {
		var row storedVersionForm
		if err := rows.Scan(&row.artifact, &row.name, &row.number, &row.document, &row.whole, &row.base, &row.sha); err != nil {
			rows.Close()
			t.Fatalf("read a version's form: %v", err)
		}
		if n := len(documents); n == 0 || documents[n-1][0].artifact != row.artifact {
			documents = append(documents, nil)
		}
		documents[len(documents)-1] = append(documents[len(documents)-1], row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the versions' forms: %v", err)
	}
	var problems []string
	deltas := 0
	for _, versions := range documents {
		forms := ruleFormsOf(versions)
		for _, version := range versions {
			want, documentVersion := forms[version.number]
			if !documentVersion {
				continue
			}
			if !want.whole {
				deltas++
			}
			label := fmt.Sprintf("%s (%s) version %d", version.name, version.artifact, version.number)
			switch {
			case want.whole && !version.whole:
				problems = append(problems, fmt.Sprintf("%s: a delta on version %d, where the rule keeps it whole", label, version.base))
			case want.whole:
			case version.whole:
				problems = append(problems, fmt.Sprintf("%s: whole, where the rule makes it a delta on version %d", label, want.base))
			case want.member && version.base != want.base:
				problems = append(problems, fmt.Sprintf("%s: a member of the run whose top is version %d, whose delta_base names version %d", label, want.base, version.base))
			case version.base != want.base:
				problems = append(problems, fmt.Sprintf("%s: a delta on version %d, where the rule makes it a delta on version %d", label, version.base, want.base))
			}
		}
	}
	if len(problems) > 0 {
		t.Fatalf("%d versions are not stored in the form the storage rule gives them:\n%s", len(problems), strings.Join(problems, "\n"))
	}
	if deltas == 0 {
		t.Fatalf("the storage rule makes no version of the %d documents a delta, so the comparison of their forms holds nothing", len(documents))
	}
	t.Logf("every version of %d documents is stored in the form the storage rule gives it, %d of them as deltas", len(documents), deltas)
}

// readBackDelta is a version of the read-back's documents that the pass stored as a delta.
type readBackDelta struct {
	document *servedDocument
	number   int
}

// deltasOf is each version of documents stored as a delta: its markdown null, its form row's
// text_form 2.
func deltasOf(t *testing.T, builds *twoBuilds, documents []*servedDocument) []readBackDelta {
	t.Helper()
	var deltas []readBackDelta
	for _, document := range documents {
		for _, number := range queryRows(t, builds, "read the versions stored as deltas", `
			select v.number::text
			  from artifact_versions v join artifact_version_forms f on f.version_id = v.id
			 where v.artifact_id = $1::uuid and v.markdown is null and f.text_form = 2
			 order by v.number`, document.id) {
			read, err := strconv.Atoi(number)
			if err != nil {
				t.Fatalf("read a version number of %s: %v", document.name, err)
			}
			deltas = append(deltas, readBackDelta{document: document, number: read})
		}
	}
	return deltas
}

// startOnARestore dumps the pair's database whole with tools (storetest.Dump), the data of each
// table of excludedData left out, restores the dump into an empty database (storetest.Restore) and
// starts this tree's server alone on it, with the options the pair's current process starts with
// but its version pass off and a NATS of its own: it then joins none of the pair's durable
// consumers while the pair still serves. It answers the restored database and the server, once the
// server serves.
func startOnARestore(t *testing.T, builds *twoBuilds, tools storetest.DumpTools, name string, excludedData ...string) (*store.Store, *dispatchProcess) {
	t.Helper()
	restoredURL := storetest.Restore(t, tools, storetest.Dump(t, tools, builds.database, name, excludedData...))
	restored, err := store.Open(context.Background(), restoredURL)
	if err != nil {
		t.Fatalf("open the restored database: %v", err)
	}
	t.Cleanup(restored.Pool.Close)
	_, nats := multiprocessNATS(t)
	options := builds.options(versionPassOff())
	options.NATSURL = nats
	process := builds.executable.start(t, databaseURLOf(t, restored), options)
	waitTwoBuildHealthy(t, process)
	return restored, process
}

// deltaWithOneByteChanged is delta, a stored delta's JSON array of copies and inserts, with one
// byte changed of its last insert that holds an ASCII letter or digit (oneByteChanged), or, where
// no insert holds one, its last copy one byte shorter: either way the delta builds another text
// than the one its form row records.
func deltaWithOneByteChanged(t *testing.T, delta []byte) []byte {
	t.Helper()
	var steps []json.RawMessage
	if err := json.Unmarshal(delta, &steps); err != nil {
		t.Fatalf("read the stored delta %s: %v", delta, err)
	}
	encode := func(value any) json.RawMessage {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode a changed delta: %v", err)
		}
		return encoded
	}
	for index := len(steps) - 1; index >= 0; index-- {
		var insert string
		if json.Unmarshal(steps[index], &insert) != nil {
			continue
		}
		if changed, ok := oneByteChanged([]byte(insert)); ok {
			steps[index] = encode(string(changed))
			return encode(steps)
		}
	}
	for index := len(steps) - 1; index >= 0; index-- {
		var copied [2]int
		if json.Unmarshal(steps[index], &copied) == nil && copied[1] > 0 {
			copied[1]--
			steps[index] = encode(copied)
			return encode(steps)
		}
	}
	t.Fatalf("the stored delta %s holds no insert with an ASCII letter or digit and no copy to shorten", delta)
	return nil
}

// headVersion is a version this build wrote at the head: its number, how it was written, and its
// text as this build read it once written.
type headVersion struct {
	number    int
	how, text string
}

// writeHeadVersions writes, through this build beside the previous build, the chain's next
// versions: an upload, an edit through the document's socket where this build's page may write
// (settleThroughTheSocket), and an unchanged named save. Before the named save it approves the
// newest version as readBackReviewer, so the approved version is one the pass then stores as a
// delta, a member of the save's run. It answers the versions written and the one approved.
func writeHeadVersions(t *testing.T, builds *twoBuilds, world *previousWorld) ([]headVersion, headVersion) {
	t.Helper()
	current := builds.current()
	owner := "/api/v1/issues/" + world.issue + "/artifacts"
	var written []headVersion
	record := func(number int, how string) {
		written = append(written, headVersion{number: number, how: how, text: versionMarkdownThrough(t, current, world.chain.id, number)})
	}
	const uploaded = "The upload this build wrote at the head."
	_, number := uploadText(t, current, owner, "chain.md", readBackChainText(7, readBackLaterWord)+"\n"+uploaded+"\n",
		current.uploadBase(t, owner, "chain.md"))
	record(number, "an upload")
	if settled, settles := settleThroughTheSocket(t, builds, builds.documentSides(t)[1], world.chain.id, uploaded, "The edit this build's page typed at the head."); settles {
		waitForSettled(t, builds, world.chain.id)
		record(settled, "an edit through the document's socket")
	}
	approved := written[len(written)-1]
	approveVersion(t, current, readBackReviewer, world.chain.id, approved.number)
	record(nameVersion(t, current, world.chain.id, "The chain as the head left it"), "an unchanged named save")
	if saved := written[len(written)-1]; saved.text != approved.text {
		t.Fatalf("the unchanged named save of %s wrote version %d as\n%s\nwant the text of version %d,\n%s", world.chain.name, saved.number, saved.text, approved.number, approved.text)
	}
	return written, approved
}

// ───── the reading build beside the version pass, and after a rollback ─────────

// passTestDeadline bounds each of the version pass's two-build tests, counted from once its server
// slots are reserved.
const passTestDeadline = 240 * time.Second

// passDocumentVersions is how many versions each document of those tests holds.
const passDocumentVersions = 40

// passBuild is a build those tests write and read through: what a failure calls it, its process,
// and its CLI.
type passBuild struct {
	name    string
	process *dispatchProcess
	cli     cliBuild
}

// passVersion is a version those tests wrote: its number, how and by which build, and its text as
// its writer read it once written.
type passVersion struct {
	number            int
	how, writer, text string
}

// passDocument is a document those tests write: its name and title, its id once written, which of
// its versions are unchanged named saves, the index of the build that wrote its newest version,
// and each version written.
type passDocument struct {
	name, title, id string
	saves           func(number int) bool
	writer          int
	versions        []passVersion
}

// passDocuments are the three documents of those tests: one of uploads alone; one whose versions
// 1 to 20 hold one text, each of versions 2 to 20 an unchanged named save, with uploads of other
// texts after them; and one where versions 3 and 4 of every five are unchanged named saves.
func passDocuments() []*passDocument {
	return []*passDocument{
		{name: "uploads.md", title: "Uploads", saves: func(int) bool { return false }},
		{name: "run.md", title: "Run", saves: func(number int) bool { return 2 <= number && number <= 20 }},
		{name: "saves.md", title: "Saves", saves: func(number int) bool { return number%5 == 3 || number%5 == 4 }},
	}
}

// passUploadLine is the line of the upload of version number of the document titled title that no
// other text holds.
func passUploadLine(title string, number int) string {
	return fmt.Sprintf("The text of upload %d of %s.", number, title)
}

// passText is the upload of version number of the document titled title: its title, its line
// (passUploadLine) and a list as long as the number sets.
func passText(title string, number int) string {
	var text strings.Builder
	fmt.Fprintf(&text, "# %s\n\n%s\n\n", title, passUploadLine(title, number))
	for item := 1; item <= 3+number%5; item++ {
		fmt.Fprintf(&text, "- Item %d of the list.\n", item)
	}
	return text.String()
}

// writePassVersions writes versions from to to of each of documents on the issue: version number
// of the k-th document by builds[(number+k) % len(builds)], but an unchanged named save by the build
// that wrote the version before it, whose room holds the text it names. It records each version
// with its text as its writer reads it once written, and fails t where the upload's text lacks its
// line or a named save's text is not the version's before it.
func writePassVersions(t *testing.T, issue string, builds []passBuild, documents []*passDocument, from, to int) {
	t.Helper()
	owner := "/api/v1/issues/" + issue + "/artifacts"
	for k, document := range documents {
		for number := from; number <= to; number++ {
			at, how := (number+k)%len(builds), "an upload"
			var written int
			switch {
			case number > 1 && document.saves(number):
				at, how = document.writer, "an unchanged named save"
				written = nameVersion(t, builds[at].process, document.id, fmt.Sprintf("Version %d, unchanged", number))
			case number == 1:
				document.id, written = uploadText(t, builds[at].process, owner, document.name, passText(document.title, number), nil)
			default:
				p := builds[at].process
				_, written = uploadText(t, p, owner, document.name, passText(document.title, number), p.uploadBase(t, owner, document.name))
			}
			writer := builds[at]
			if written != number {
				t.Fatalf("the %s's %s of %s wrote version %d, want %d", writer.name, how, document.name, written, number)
			}
			text := versionMarkdownThrough(t, writer.process, document.id, number)
			if document.saves(number) && number > 1 {
				if before := document.versions[len(document.versions)-1]; text != before.text {
					t.Fatalf("the %s's unchanged named save of %s wrote version %d as\n%s\nwant the text of version %d,\n%s", writer.name, document.name, number, text, before.number, before.text)
				}
			} else if !strings.Contains(text, passUploadLine(document.title, number)) {
				t.Fatalf("the %s's upload of %s wrote version %d as\n%s\nwant it to hold %q", writer.name, document.name, number, text, passUploadLine(document.title, number))
			}
			document.writer = at
			document.versions = append(document.versions, passVersion{number: number, how: how, writer: writer.name, text: text})
		}
	}
}

// readPassVersions reads every version of documents through each of readers - its version JSON
// (GET /api/v1/artifacts/{id}/versions/{n}), its download=true body and the reader's own CLI
// (`dispatch doc-read --version <n>`) - and fails t naming each read that is not the text its
// writer read once written, by text and SHA-256, or that answers as a file, and each version whose
// artifact_version_text_sha256 is not its text's SHA-256. It answers how long the CLI reads took.
func readPassVersions(t *testing.T, builds *twoBuilds, issue string, readers []passBuild, documents []*passDocument) time.Duration {
	t.Helper()
	var problems []string
	var cliReads time.Duration
	for _, reader := range readers {
		home := t.TempDir()
		for _, document := range documents {
			for _, version := range document.versions {
				n := strconv.Itoa(version.number)
				subject := fmt.Sprintf("the %s reads %s version %d, written by the %s through %s,", reader.name, document.name, version.number, version.writer, version.how)
				path := "/api/v1/artifacts/" + document.id + "/versions/" + n
				answer := reader.process.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
				if markdown, isDocument := versionMarkdownIn(versionAnswer{status: answer.status, header: answer.header, body: answer.body}); !isDocument || markdown != version.text {
					problems = append(problems, fmt.Sprintf("%s through GET %s as %d %s; want its JSON, with the markdown written", subject, path, answer.status, abbreviatedBody(answer.body)))
				}
				download := reader.process.send(t, http.MethodGet, path+"?download=true", "", asUser(dispatchTestLogin))
				if got, want := sha256.Sum256(download.body), sha256.Sum256([]byte(version.text)); download.status != http.StatusOK || got != want {
					problems = append(problems, fmt.Sprintf("%s through GET %s?download=true as %d, %d bytes of SHA-256 %x; want 200 and the %d bytes written, of SHA-256 %x",
						subject, path, download.status, len(download.body), got, len(version.text), want))
				}
				began := time.Now()
				run := reader.cli.run(t, reader.process, home, "doc-read", "--issue", issue, "--artifact", document.id, "--version", n)
				cliReads += time.Since(began)
				if run.code != 0 || strings.HasPrefix(run.stdout, "File ") || !strings.Contains(run.stdout, version.text) {
					problems = append(problems, fmt.Sprintf("%s through its CLI (dispatch doc-read --version %s) as\n%s\nwant the text written", subject, n, run))
				}
			}
		}
	}
	for _, document := range documents {
		for _, version := range document.versions {
			sum := sha256.Sum256([]byte(version.text))
			want := hex.EncodeToString(sum[:])
			if found := queryRows(t, builds, "read a version's SHA-256", `select coalesce(artifact_version_text_sha256($1::uuid, $2), '')`, document.id, version.number); len(found) != 1 || found[0] != want {
				problems = append(problems, fmt.Sprintf("%s version %d: artifact_version_text_sha256 gives %q, where its text's SHA-256 is %s", document.name, version.number, found, want))
			}
		}
	}
	if len(problems) > 0 {
		t.Errorf("%d reads differ from the versions written:\n%s", len(problems), strings.Join(problems, "\n"))
	}
	return cliReads
}

// requireReadingBuildReadsDeltas fails t, naming the pin, unless the previous build's process
// registered version forms registeredVersionForms in server_process_version_forms: a build that
// registers none reads a delta row as a file version, so it is no reading build.
func requireReadingBuildReadsDeltas(t *testing.T, builds *twoBuilds) {
	t.Helper()
	forms := testwait.Until(t, "the "+builds.previousName()+" to register its process (its version forms)", func() (string, bool) {
		found := queryRows(t, builds, "read the previous build's version forms", `
			select coalesce(f.version_forms::text, 'no row')
			  from server_processes p left join server_process_version_forms f on f.instance = p.instance
			 where p.commit = $1`, builds.build.commit)
		if len(found) == 0 {
			return "no registered process", false
		}
		return found[0], true
	})
	if forms != strconv.Itoa(registeredVersionForms) {
		t.Fatalf("the %s, commit %s, registers version forms %s in server_process_version_forms, want %d: it reads a delta row as a file version, so it is no reading build. VERSION_PASS_FLOOR_COMMIT in packages/envoy/scripts/dispatch-build-pins.txt, the previous build of dispatch_twobuild_version_pass_previous_test, must pin a release that registers them.",
			builds.previousName(), builds.build.commit, forms, registeredVersionForms)
	}
}

// requireRunMembers fails t unless versions 1 to top-1 of document are members of the run whose
// top is version top: each stored as a delta (markdown null, text_form 2) whose delta_base names
// top.
func requireRunMembers(t *testing.T, builds *twoBuilds, document *passDocument, top int) {
	t.Helper()
	members := queryRows(t, builds, "read the run's members", `
		select v.number::text
		  from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		 where v.artifact_id = $1::uuid and v.number < $2 and v.markdown is null and f.text_form = 2 and f.delta_base = $2
		 order by v.number`, document.id, top)
	if len(members) != top-1 {
		t.Errorf("%s holds versions %v as members whose delta_base names version %d, the top of its run; want versions 1 to %d", document.name, members, top, top-1)
	}
}

// readingTextFunctionMigration is the migration that made the reading build's own
// artifact_version_text, which steps from a version only to the one after it.
const readingTextFunctionMigration = "migrations/20261222010749_artifact_version_text_functions.up.sql"

// readingBuildTextFunction is the reading build's artifact_version_text, read from the embedded
// migration that made it, as a create or replace function of the same name, argument types and
// language: the migration's own create function fails with SQLSTATE 42723 while this build's
// function of that name and those types exists.
func readingBuildTextFunction(t *testing.T) string {
	t.Helper()
	migration, err := fs.ReadFile(store.Migrations(), readingTextFunctionMigration)
	if err != nil {
		t.Fatalf("read the embedded migration %s: %v", readingTextFunctionMigration, err)
	}
	const create, end = "create function artifact_version_text(p_artifact uuid, p_number integer)", "end $$;"
	text := string(migration)
	start := strings.Index(text, create)
	if start < 0 {
		t.Fatalf("%s holds no statement that starts %q", readingTextFunctionMigration, create)
	}
	length := strings.Index(text[start:], end)
	if length < 0 {
		t.Fatalf("%s holds no %q after %q", readingTextFunctionMigration, end, create)
	}
	return "create or replace function" + strings.TrimPrefix(text[start:start+length+len(end)], "create function")
}

// passTestTook logs how long the test took from began, its CLI reads among it, and fails t past
// passTestDeadline.
func passTestTook(t *testing.T, began time.Time, cliReads time.Duration) {
	t.Helper()
	took := time.Since(began)
	t.Logf("the test took %s once its server slots were reserved, of its deadline of %s; its CLI reads took %s of it",
		took.Round(time.Millisecond), passTestDeadline, cliReads.Round(time.Millisecond))
	if took > passTestDeadline {
		t.Errorf("the test took %s once its server slots were reserved, past its deadline of %s", took.Round(time.Millisecond), passTestDeadline)
	}
}

// The previous build, the reading build, and this tree's server serve the lane's database, which
// they migrated in production's order, each with its version pass calling each 200 ms. The
// reading build registered version forms registeredVersionForms, so the pass writes delta rows
// beside it (requireReadingBuildReadsDeltas). The two builds in turn write the three documents of
// passDocuments, passDocumentVersions versions each, uploads and unchanged named saves
// (writePassVersions): half before the pass has nothing left (waitForVersionPass), and half into
// documents its sweep has passed, which the insert trigger marks owed again, the reading build's
// writes among them. Once the pass has nothing left, every version is stored in the form the
// storage rule gives it (assertVersionForms), and every version reads through both builds as its
// writer read it once written: its version JSON, its download=true body and each build's own CLI,
// by text and SHA-256, none as a file (readPassVersions). Versions 1 to 19 of run.md, whose
// versions 1 to 20 hold one text, are members whose delta_base names version 20, the run's top
// (requireRunMembers), and the reading build reads its version 1 as written. The control installs
// the reading build's own artifact_version_text (readingBuildTextFunction), which refuses a delta
// whose base is not the version after it: the reading build's read of version 1 then fails, and
// the function refuses it with SQLSTATE XX001 naming malformed delta metadata; this build's
// function then goes back in place. The test takes at most passTestDeadline once its two server
// slots are reserved, and logs its time.
func TestTheReadingBuildReadsEveryDeltaRowThisBuildWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	builds := newTwoBuilds(t)
	// The lane template is resolved; reserve the two slots the running pair needs.
	dispatchSlots.reserve(t, 2)
	began := time.Now()
	reading := passBuild{name: builds.previousName(), process: builds.startPrevious(t, versionPassEvery200ms()), cli: builds.previousCLI()}
	requireReadingBuildReadsDeltas(t, builds)
	current := passBuild{name: builds.currentName(), process: builds.startCurrent(t, versionPassEvery200ms()), cli: builds.currentCLI(t)}

	project := uniqueProjectKey(t, "VPR")
	reading.process.createProject(t, project, "Delta rows the reading build reads")
	issue, _ := createDocument(t, reading.process, project, "The reading build reads every delta row", "# Delta rows\n\nThe spec of the reading build's reads.\n")
	builders := []passBuild{reading, current}
	documents := passDocuments()
	writePassVersions(t, issue, builders, documents, 1, passDocumentVersions/2)
	waitForVersionPass(t, builds.database)
	writePassVersions(t, issue, builders, documents, passDocumentVersions/2+1, passDocumentVersions)
	waitForVersionPass(t, builds.database)
	assertVersionForms(t, builds.database)
	cliReads := readPassVersions(t, builds, issue, builders, documents)

	run := documents[1]
	requireRunMembers(t, builds, run, 20)
	if text := versionMarkdownThrough(t, reading.process, run.id, 1); text != run.versions[0].text {
		t.Errorf("the %s reads %s version 1, a member of the run whose top is version 20, as\n%s\nwant\n%s", reading.name, run.name, text, run.versions[0].text)
	}

	t.Run("control: with its own text function, the reading build's read of a run's member fails, naming malformed delta metadata", func(t *testing.T) {
		var ours string
		if err := builds.database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.artifact_version_text(uuid, integer)'::regprocedure)`).Scan(&ours); err != nil {
			t.Fatalf("read this build's artifact_version_text: %v", err)
		}
		install := func(what, statement string) {
			t.Helper()
			if _, err := builds.database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("install %s: %v", what, err)
			}
		}
		install("the reading build's artifact_version_text", readingBuildTextFunction(t))
		defer install("this build's artifact_version_text again", ours)
		var text *string
		err := builds.database.Pool.QueryRow(ctx, `select artifact_version_text($1::uuid, 1)`, run.id).Scan(&text)
		var refusal *pgconn.PgError
		if !errors.As(err, &refusal) || refusal.Code != "XX001" || !strings.Contains(refusal.Message, "malformed delta metadata") {
			t.Errorf("with the reading build's own artifact_version_text, a read of %s version 1, a member of the run whose top is version 20, answers %v; want SQLSTATE XX001 naming malformed delta metadata", run.name, err)
		}
		path := "/api/v1/artifacts/" + run.id + "/versions/1"
		if answer := reading.process.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin)); answer.status == http.StatusOK {
			t.Errorf("with its own artifact_version_text, the %s answers GET %s, %s version 1, with 200 %s; want the read to fail", reading.name, path, run.name, abbreviatedBody(answer.body))
		}
	})
	passTestTook(t, began, cliReads)
}

// This tree's server alone, its version pass calling each 200 ms, writes the three documents of
// passDocuments, passDocumentVersions versions each, on the lane's database (writePassVersions);
// once the pass has nothing left (waitForVersionPass), every version is stored in the form the
// storage rule gives it (assertVersionForms), and the server stops. The previous build, the
// rollback build, then boots alone on the same database and reads every version through its
// routes and its CLI as this build read it once written (readPassVersions): a build that reads a
// delta row as a file version fails here, naming each such read. The test takes at most
// passTestDeadline once its server slot is reserved, and logs its time.
func TestARollbackBuildReadsEveryDeltaRowThisBuildWrote(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	// The lane template is resolved; reserve the slot each of the test's processes takes in turn.
	dispatchSlots.reserve(t, 1)
	began := time.Now()
	current := passBuild{name: builds.currentName(), process: builds.startCurrent(t, versionPassEvery200ms())}
	project := uniqueProjectKey(t, "VPB")
	current.process.createProject(t, project, "Delta rows a rollback build reads")
	issue, _ := createDocument(t, current.process, project, "A rollback build reads every delta row", "# Rollback\n\nThe spec of the rollback build's reads.\n")
	documents := passDocuments()
	writePassVersions(t, issue, []passBuild{current}, documents, 1, passDocumentVersions)
	waitForVersionPass(t, builds.database)
	assertVersionForms(t, builds.database)
	stop(t, current.process)

	rollback := passBuild{name: builds.previousName(), process: builds.startPrevious(t, nil), cli: builds.previousCLI()}
	cliReads := readPassVersions(t, builds, issue, []passBuild{rollback}, documents)
	passTestTook(t, began, cliReads)
}
