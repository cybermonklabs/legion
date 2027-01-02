//go:build twobuild

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	readBackEarlierWord   = "lighthouse"
	readBackLaterWord     = "zeppelin"
	readBackChainAtTheCut = 3
	readBackOpening       = "The chain's opening paragraph stays as it was."
	readBackReviewer      = "bob"
	readBackSession       = "session-0123456789abcdef"
	readBackChecks        = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
		"The server records a result against a check.\n" +
		":::\n\n" +
		":::check{#k2 when=\"after_merge\"}\n" +
		"Production answers at the merged commit.\n" +
		":::\n"
	readBackPlanFile      = "The plan, typed in an editor and saved as plan.txt.\n"
	readBackPlanType      = "text/plain; charset=utf-8"
	readBackSteadyTask    = ":::plan_task{#steady steps=\"tester\"}\nKeep testing the plan.\n:::\n"
	readBackReturningTask = ":::plan_task{#returning steps=\"tester\"}\nTest the part that returns.\n:::\n"
)

func readBackChainText(number int, word string) string {
	var text strings.Builder
	fmt.Fprintf(&text, "# Chain\n\n%s\n\nThe %s of version %d.\n\n", readBackOpening, word, number)
	for step := 1; step <= number; step++ {
		fmt.Fprintf(&text, "- Step %d of the chain.\n", step)
	}
	return text.String()
}

func uploadText(t *testing.T, p *dispatchProcess, ownerPath, name, content string, base map[string]string) (string, int) {
	t.Helper()
	body := map[string]any{"name": name, "content": content}
	if base != nil {
		body["precondition"] = base
	}
	return uploadAnswer(t, ownerPath, name, p.call(t, http.MethodPost, ownerPath, jsonBody(t, body), http.StatusCreated))
}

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

func approveVersion(t *testing.T, p *dispatchProcess, login, artifactID string, number int) {
	t.Helper()
	path := "/api/v1/artifacts/" + artifactID + "/versions/" + strconv.Itoa(number) + "/reviews"
	if answer := p.send(t, http.MethodPost, path, `{"state":"approved"}`, asUser(login)); answer.status != http.StatusCreated {
		t.Fatalf("approve version %d of %s as %s: POST %s: %s", number, artifactID, login, path, answer)
	}
}

func execPastDeadlocks(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		_, err := database.Pool.Exec(ctx, statement, args...)
		if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
			t.Logf("sending again a statement that lost a deadlock to a server's own work: %v", err)
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		return
	}
}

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
	execPastDeadlocks(t, database, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1::uuid, 1, $2, $3, $4, $5, jsonb_build_array(jsonb_build_object('kind', 'user', 'id', $6::text)))`,
		id, content, contentType, len(content), hex.EncodeToString(sum[:]), dispatchTestLogin)
	return id
}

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

func databaseCutNow(t *testing.T, database *store.Store) asof.Cut {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return asof.CutAt(now)
}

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

func awaitKeywordFillPast(t *testing.T, database *store.Store, cut asof.Cut) {
	t.Helper()
	var woken time.Time
	testwait.Until(t, fmt.Sprintf("the keyword table's fill to store a reach at or past the cut %s (the reach it stored)", cut), func() (string, bool) {
		var reach *time.Time
		if err := database.Pool.QueryRow(context.Background(),
			`select (select reach from public.search_text_versions_fill where id = 1)`).Scan(&reach); err != nil {
			t.Fatalf("read the keyword table's stored reach: %v", err)
		}
		stored, past := "none", false
		if reach != nil {
			stored, past = reach.Format(time.RFC3339Nano), !reach.Before(cut.Time())
		}
		if !past && time.Since(woken) >= 100*time.Millisecond {
			commitUnownedEvent(context.Background(), t, database)
			woken = time.Now()
		}
		return stored, past
	})
}

func awaitKeywordReachPast(t *testing.T, database *store.Store, cut asof.Cut) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the keyword table's fill to reach the cut %s (how far a server finds it)", cut), func() (string, bool) {
		reach, reached, err := database.TextVersionsReach(context.Background())
		if err != nil {
			t.Fatalf("read how far the keyword table's fill has reached: %v", err)
		}
		if !reached {
			return "none", false
		}
		return reach.Format(time.RFC3339Nano), !reach.Before(cut.Time())
	})
}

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
	       (select count(*) from search_items_queue),
	       (select count(*) from refs_forms_owed),
	       (select count(*) from document_edit_notices where due_at is not null)`

func awaitNothingOwed(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	wakeTwoBuildBlockIndexUntil(t, database, "every pass the writes started to have run (what is still owed)", func() (string, bool) {
		var counts [9]int
		if err := database.Pool.QueryRow(ctx, owedWork).Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4],
			&counts[5], &counts[6], &counts[7], &counts[8]); err != nil {
			t.Fatalf("count the owed work: %v", err)
		}
		if counts[8] != 0 {
			if _, err := database.Pool.Exec(ctx, `
				update document_edit_notices set due_at = now() where due_at > now()
			`); err != nil {
				t.Fatalf("make the pending edit notices due: %v", err)
			}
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
			"%d mentions' excerpts, %d stale excerpts, %d search table rows, %d documents' reference forms, "+
			"%d edit notices due, and windows of at least %d owners", counts[0], counts[1], counts[2], counts[3], counts[4],
			counts[5], counts[6], counts[7], counts[8], windows)
		return reading, counts == [9]int{} && windows == 0
	})
}

type servedDocument struct {
	id, name, slug  string
	twin, twinRoute string
	file            bool
	numbers         []int
	textNumbers     []int
}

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

func (d *servedDocument) downloadRead(number int) versionRead {
	n := strconv.Itoa(number)
	return versionRead{subject: d.name + " version " + n, route: "GET /api/v1/artifacts/{id}/versions/{number}",
		target: "/api/v1/artifacts/" + d.id + "/versions/" + n + "?download=true"}
}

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

var readBackClient = &http.Client{Transport: func() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	return transport
}()}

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

func requireSuccessesNameTheirCaller(t *testing.T, build string, reading versionManifest) {
	t.Helper()
	for _, read := range reading.reads {
		answer := reading.answers[read.key()]
		if callers := answer.header.Values(addedCallerHeader); answer.status < http.StatusBadRequest && (len(callers) != 1 || callers[0] == "") {
			t.Errorf("the %s answers the signed-in read %s with %d and the callers %q, want one", build, read, answer.status, callers)
		}
	}
}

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

func versionMarkdownIn(answer versionAnswer) (string, bool) {
	var read struct {
		Markdown *string `json:"markdown"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &read) != nil || read.Markdown == nil {
		return "", false
	}
	return *read.Markdown, true
}

type previousWorld struct {
	project, issue, session string
	cut                     asof.Cut
	documents               []*servedDocument
	spec, chain, handbook   *servedDocument
	notes, plan, brief      *servedDocument
	chainRef, blockRef      string
	approvals               []*servedApproval
}

type servedApproval struct {
	document *servedDocument
	number   int
	hash     string
}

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
	planText := "# Plan\n\nThe plan as Markdown.\n\n" + readBackSteadyTask + "\n" + readBackReturningTask
	if _, number := uploadText(t, p, issueArtifacts, "plan.md", planText, nil); number != 2 {
		t.Fatalf("the Markdown upload under plan.md onto the plan stored as a file wrote version %d, want 2", number)
	}
	uploadFile(t, p, issueArtifacts, "diagram.txt", "text/plain", []byte("The diagram as first drawn."))
	diagramID, _ := uploadFile(t, p, issueArtifacts, "diagram.txt", "text/plain", []byte("The diagram as drawn again."))
	briefID, _ := uploadFile(t, p, agentArtifacts, "brief.txt", "text/plain", []byte("The brief as first sent."))

	w.cut = databaseCutNow(t, builds.database)
	awaitDatabaseClockPast(t, builds.database, w.cut.Time())

	uploadText(t, p, issueArtifacts, "chain.md", readBackChainText(4, readBackLaterWord), p.uploadBase(t, issueArtifacts, "chain.md"))
	appendParagraph(t, p, chainID, "The edit that writes the chain's version 5.")
	nameVersion(t, p, chainID, "The chain as edited after the cut")
	uploadText(t, p, issueArtifacts, "verification.md", readBackChecks+"\nThe Verification document after the cut.\n",
		p.uploadBase(t, issueArtifacts, "verification.md"))
	uploadText(t, p, projectArtifacts, "handbook.md", "# Handbook\n\nThe handbook of the read-back, after the cut.\n",
		p.uploadBase(t, projectArtifacts, "handbook.md"))
	planText = "# Plan\n\nThe plan as Markdown, then revised.\n\n" + readBackSteadyTask
	if _, number := uploadText(t, p, issueArtifacts, "plan.md", planText, p.uploadBase(t, issueArtifacts, "plan.md")); number != 3 {
		t.Fatalf("the plan upload that removes returning wrote version %d, want 3", number)
	}
	planText += "\n" + readBackReturningTask
	if _, number := uploadText(t, p, issueArtifacts, "plan.md", planText, p.uploadBase(t, issueArtifacts, "plan.md")); number != 4 {
		t.Fatalf("the plan upload that restores returning wrote version %d, want 4", number)
	}
	appendParagraph(t, p, planID, "The following edit keeps both plan tasks.")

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
	w.plan = readServedDocument(t, p, planID, issueTwin, issueTwinRoute)
	if !slices.Equal(w.plan.numbers, []int{1, 2, 3, 4, 5}) || !slices.Equal(w.plan.textNumbers, []int{2, 3, 4, 5}) {
		t.Fatalf("the plan holds versions %v and Markdown versions %v, want a file at 1 and Markdown at 2 to 5", w.plan.numbers, w.plan.textNumbers)
	}
	w.documents = []*servedDocument{
		w.spec, w.chain, w.handbook, w.notes,
		readServedDocument(t, p, verificationID, issueTwin, issueTwinRoute),
		w.plan,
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
	awaitNothingOwed(t, builds.database)
	return w
}

func (w *previousWorld) reads(t *testing.T) []versionRead {
	t.Helper()
	var present []versionRead
	add := func(subject, route, target string, trees bool) {
		present = append(present, versionRead{subject: subject, route: route, target: target, trees: trees})
	}
	for _, document := range w.documents {
		present = append(present, document.reads()...)
		if document == w.plan {
			for _, number := range w.plan.textNumbers {
				n := strconv.Itoa(number)
				subject := w.plan.name + " version " + n
				add(subject, "GET /api/v1/artifacts/{id}/versions/{number}", "/api/v1/artifacts/"+w.plan.id+"/versions/"+n+"?blocks=true&task-identities=true", false)
				add(subject, "GET /api/v2/artifacts/{id}/versions/{number}", "/api/v2/artifacts/"+w.plan.id+"/versions/"+n+"?include=blocks&task-identities=true", false)
			}
		}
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

	reads := slices.Clone(present)
	for _, read := range present {
		atCut := read
		atCut.subject = read.subject + " at the cut " + w.cut.String()
		atCut.target = atTheCut(t, read.target, w.cut)
		reads = append(reads, atCut)
	}
	return reads
}

func (w *previousWorld) holdPlanIndexGap(t *testing.T, database *store.Store, processes ...*dispatchProcess) func() {
	t.Helper()
	release := holdWorkerLeases(t, "the plan's historical task identities", database, []string{docs.BlockIndexLease}, processes...)
	tag, err := database.Pool.Exec(context.Background(),
		`delete from document_indexed_versions where artifact_id = $1::uuid and version = 3`, w.plan.id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("remove the plan's version 3 index marker: deleted %d rows, want 1: %v", tag.RowsAffected(), err)
	}
	held := true
	restore := func() {
		if !held {
			return
		}
		tag, err := database.Pool.Exec(context.Background(),
			`insert into document_indexed_versions (artifact_id, version) values ($1::uuid, 3)`, w.plan.id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Errorf("restore the plan's version 3 index marker: inserted %d rows, want 1: %v", tag.RowsAffected(), err)
		}
		held = false
		release()
	}
	t.Cleanup(restore)
	return restore
}

func (w *previousWorld) readThroughPlanIndexGap(t *testing.T, database *store.Store, process *dispatchProcess) func(versionRead) versionAnswer {
	t.Helper()
	requireGap := func(read versionRead) {
		t.Helper()
		var markers int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from document_indexed_versions where artifact_id = $1::uuid and version = 3
		`, w.plan.id).Scan(&markers); err != nil {
			t.Fatalf("%s: read the plan's incomplete block index: %v", read, err)
		}
		if markers != 0 {
			t.Fatalf("%s: the plan's block index holds %d version 3 markers, want version 3 missing", read, markers)
		}
	}
	read := readThrough(t, process)
	return func(request versionRead) versionAnswer {
		if !strings.Contains(request.target, "task-identities=true") {
			return read(request)
		}
		requireGap(request)
		answer := read(request)
		requireGap(request)
		return answer
	}
}

func planTaskIdentities(answer versionAnswer) (map[string]string, error) {
	var listed struct {
		Blocks *[]model.ArtifactBlock `json:"blocks"`
	}
	if err := json.Unmarshal(answer.body, &listed); err != nil || answer.status != http.StatusOK || listed.Blocks == nil {
		return nil, fmt.Errorf("answered %d %s, want plan task blocks: %v", answer.status, abbreviatedBody(answer.body), err)
	}
	identities := make(map[string]string, len(*listed.Blocks))
	for _, block := range *listed.Blocks {
		if block.Type != "plan_task" {
			return nil, fmt.Errorf("lists block %s of type %q, want plan_task", block.ID, block.Type)
		}
		if _, held := identities[block.ID]; held {
			return nil, fmt.Errorf("lists plan task %s more than once", block.ID)
		}
		identities[block.ID] = block.BlockID
	}
	return identities, nil
}

func (w *previousWorld) requirePlanTaskIdentities(t *testing.T, label string, reading versionManifest) {
	t.Helper()
	refKey := w.issue + "/plan-md"
	for _, version := range []struct {
		number    int
		returning string
	}{
		{2, refKey + "#returning@2"},
		{3, ""},
		{4, refKey + "#returning@4"},
		{5, refKey + "#returning@4"},
	} {
		want := map[string]string{"steady": refKey + "#steady@2"}
		if version.returning != "" {
			want["returning"] = version.returning
		}
		for _, route := range []struct {
			target string
			v2     bool
		}{
			{fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true&task-identities=true", w.plan.id, version.number), false},
			{fmt.Sprintf("/api/v2/artifacts/%s/versions/%d?include=blocks&task-identities=true", w.plan.id, version.number), true},
		} {
			for _, atCut := range []bool{false, true} {
				read := versionRead{target: route.target}
				if atCut {
					read.target = atTheCut(t, route.target, w.cut)
				}
				answer, held := reading.answers[read.key()]
				if !held {
					t.Errorf("%s: the manifest holds no plan task identity request GET %s", label, read.target)
					continue
				}
				if atCut && route.v2 {
					var refusal struct {
						Code string `json:"code"`
						Key  string `json:"key"`
					}
					if err := json.Unmarshal(answer.body, &refusal); err != nil || answer.status != http.StatusBadRequest ||
						refusal.Code != queryKeyUnknownCode || refusal.Key != "as_of" {
						t.Errorf("%s: GET %s answered %d %s, want 400 %s naming the key as_of, which the /api/v2 version route does not declare: %v",
							label, read.target, answer.status, abbreviatedBody(answer.body), queryKeyUnknownCode, err)
					}
					continue
				}
				if atCut && version.number > 2 {
					if answer.status != http.StatusNotFound {
						t.Errorf("%s: GET %s answered %d %s, want 404 for a plan version after the cut", label, read.target, answer.status, abbreviatedBody(answer.body))
					}
					continue
				}
				got, err := planTaskIdentities(answer)
				if err != nil {
					t.Errorf("%s: GET %s %v", label, read.target, err)
					continue
				}
				if !maps.Equal(got, want) {
					t.Errorf("%s: GET %s lists task identities %v, want %v", label, read.target, got, want)
				}
			}
		}
	}
}

func (w *previousWorld) requirePlanPredecessorDeltas(t *testing.T, database *store.Store) {
	t.Helper()
	for _, want := range []struct{ number, base int }{{2, 3}, {3, 4}, {4, 5}, {5, 0}} {
		var whole, delta bool
		var base int
		if err := database.Pool.QueryRow(context.Background(), `
			select v.markdown is not null, coalesce(f.text_form = 2, false), coalesce(f.delta_base, 0)
			from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
			where v.artifact_id = $1::uuid and v.number = $2
		`, w.plan.id, want.number).Scan(&whole, &delta, &base); err != nil {
			t.Fatalf("read the plan's version %d storage form: %v", want.number, err)
		}
		wantWhole := want.number == 5
		if whole != wantWhole || delta == wantWhole || base != want.base {
			t.Fatalf("the plan's version %d has whole=%t, delta=%t, base=%d; want whole=%t, delta=%t, base=%d",
				want.number, whole, delta, base, wantWhole, !wantWhole, want.base)
		}
	}
	t.Log("the selected plan version 5 is whole; its predecessors 4, 3 and 2 store deltas on 5, 4 and 3")
}

func (w *previousWorld) storedPlanTaskRuns(t *testing.T, database *store.Store) string {
	t.Helper()
	return migrateRead[string](t, database, `
		select jsonb_object_agg(v.number, f.task_run_starts)::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1::uuid`, w.plan.id)
}

func recordManifest(t *testing.T, reads []versionRead, read func(versionRead) versionAnswer) versionManifest {
	t.Helper()
	var manifest versionManifest
	testwait.Until(t, "two readings in a row of every read to answer alike (the reads whose answers still changed)", func() (string, bool) {
		reading := readEvery(reads, read)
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

func startVersionReadBackUpgrade(t *testing.T, builds *twoBuilds, env map[string]string) *dispatchProcess {
	t.Helper()
	builds.migrateLane(t, builds.executable)
	env = maps.Clone(env)
	env[blockIndexWakeSetting] = "1"
	return builds.startCurrent(t, env)
}

func awaitVersionReadBackUpgrade(t *testing.T, builds *twoBuilds, world *previousWorld) {
	t.Helper()
	waitForVersionPass(t, builds.database)
	assertVersionForms(t, builds.database)
	awaitNothingOwed(t, builds.database)
	awaitKeywordReachPast(t, builds.database, world.cut)
}

func TestEveryVersionThePreviousReleaseWroteReadsBackTheSame(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	env := map[string]string{blockIndexWakeSetting: "1"}
	previous := builds.startPrevious(t, env)
	previousRecords := hasTable(t, builds.database, "artifact_version_forms")
	world := writePreviousWorld(t, builds)
	awaitKeywordFillPast(t, builds.database, world.cut)
	reads := world.reads(t)
	releasePlanIndex := world.holdPlanIndexGap(t, builds.database, previous)
	manifest := recordManifest(t, reads, world.readThroughPlanIndexGap(t, builds.database, previous))
	world.requirePlanTaskIdentities(t, "the previous build before the pass", manifest)
	releasePlanIndex()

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

	current := startVersionReadBackUpgrade(t, builds, versionPassEvery200ms())
	if !hasTable(t, builds.database, "artifact_version_forms") {
		t.Fatalf("the %s's migrate step ran on the database and it holds no artifact_version_forms: its migrations did not run", builds.currentName())
	}
	awaitNothingOwed(t, builds.database)
	awaitVersionReadBackUpgrade(t, builds, world)
	world.requirePlanPredecessorDeltas(t, builds.database)
	releasePlanIndex = world.holdPlanIndexGap(t, builds.database, previous, current)
	currentReading := readEvery(reads, world.readThroughPlanIndexGap(t, builds.database, current))
	requireSuccessesNameTheirCaller(t, builds.currentName(), currentReading)
	currentReading = manifest.withoutNewAbsentMarkers(builds.build.commit, currentReading)
	previousReading := readEvery(reads, world.readThroughPlanIndexGap(t, builds.database, previous))
	world.requirePlanTaskIdentities(t, "the current build after the pass", currentReading)
	world.requirePlanTaskIdentities(t, "the previous build beside it after the pass", previousReading)
	t.Run("the plan's task identities read through deltas without saved starts", func(t *testing.T) {
		if _, err := builds.database.Pool.Exec(ctx, `
			update artifact_version_forms f set task_run_starts = null
			from artifact_versions v where v.id = f.version_id and v.artifact_id = $1::uuid
		`, world.plan.id); err != nil {
			t.Fatalf("remove the plan's saved task run starts: %v", err)
		}
		requireNoStarts := func() {
			t.Helper()
			var saved int
			if err := builds.database.Pool.QueryRow(ctx, `
				select count(*) from artifact_version_forms f join artifact_versions v on v.id = f.version_id
				where v.artifact_id = $1::uuid and f.task_run_starts is not null
			`, world.plan.id).Scan(&saved); err != nil || saved != 0 {
				t.Fatalf("the plan holds %d saved task run maps, want none: %v", saved, err)
			}
		}
		var identities []versionRead
		for _, read := range reads {
			if strings.Contains(read.target, "task-identities=true") {
				identities = append(identities, read)
			}
		}
		requireNoStarts()
		for _, reader := range []*dispatchProcess{current, previous} {
			reading := readEvery(identities, world.readThroughPlanIndexGap(t, builds.database, reader))
			world.requirePlanTaskIdentities(t, "the "+builds.buildName(reader)+" without saved task run starts", reading)
			requireNoStarts()
		}
	})
	releasePlanIndex()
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
		t.Logf("the %s: %s: the previous release does not have it, and the comparison does not compare it", builds.currentName(), addition)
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
			for target, code := range map[string]string{
				"/api/v1/artifacts/" + document.id + "/changes?" + url.Values{"from": {from}, "to": {last}}.Encode():                 "NOT_DOCUMENT",
				"/api/v2/artifacts/" + document.id + "/changes?" + url.Values{"version_from": {from}, "version_to": {last}}.Encode(): "INVALID_INPUT",
			} {
				answer := current.send(t, http.MethodGet, target, "", asUser(dispatchTestLogin))
				var refusal struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				if err := json.Unmarshal(answer.body, &refusal); err != nil || answer.status != http.StatusBadRequest ||
					refusal.Code != code || !strings.Contains(refusal.Error, "version "+from) {
					t.Errorf("the %s answers GET %s, a change set from %s version %s, which stores a file, with %d %s; want 400 %s naming version %s",
						builds.currentName(), target, document.name, from, answer.status, abbreviatedBody(answer.body), code, from)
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

type writtenVersion struct {
	document *servedDocument
	number   int
	writer   *documentSide
	how      string
	holds    string
}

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

func versionMarkdownThrough(t *testing.T, p *dispatchProcess, artifactID string, number int) string {
	t.Helper()
	var version struct {
		Markdown string `json:"markdown"`
	}
	getJSON(t, p, "/api/v1/artifacts/"+artifactID+"/versions/"+strconv.Itoa(number), &version)
	return version.Markdown
}

const registeredVersionForms = 2

func TestEachBuildReadsEveryVersionTheOtherWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	env := versionPassOff()
	env[blockIndexWakeSetting] = "1"
	builds.startPrevious(t, env)
	previousRecords := hasTable(t, builds.database, "artifact_version_forms")
	previousForms := "no row"
	if hasTable(t, builds.database, "server_process_version_forms") {
		previousForms = strconv.Itoa(registeredVersionForms)
	}
	builds.migrateLane(t, builds.executable)
	builds.startCurrent(t, env)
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
		waitForSettlementOwed(t, builds.database, id, false)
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
		writerReading := readEvery(reads, readThrough(t, group.writer.process))
		readerReading := readEvery(reads, readThrough(t, group.reader.process))
		previousReading, currentReading := writerReading, readerReading
		if group.reader == previousSide {
			previousReading, currentReading = readerReading, writerReading
		}
		requireSuccessesNameTheirCaller(t, currentSide.name, currentReading)
		lines, additions := previousReading.differences(currentReading, acrossBuilds)
		for _, line := range lines {
			t.Errorf("the %s reads otherwise than the %s, which wrote it, with the %s's answers as the manifest: %s", group.reader.name, group.writer.name, previousSide.name, line)
		}
		for _, addition := range additions {
			t.Logf("the %s's answer, of what the %s wrote: %s: the previous release does not have it, and the comparison does not compare it", currentSide.name, group.writer.name, addition)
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

func (v writtenVersion) writerName() string {
	if v.writer == nil {
		return "no build"
	}
	return "the " + v.writer.name
}

func writtenText(written []writtenVersion) string {
	var text strings.Builder
	for _, version := range written {
		fmt.Fprintf(&text, "\t%s version %d: %s, through %s\n", version.document.name, version.number, version.writerName(), version.how)
	}
	return text.String()
}

func schemaVersionText(recorded *int) string {
	if recorded == nil {
		return "none"
	}
	return strconv.Itoa(*recorded)
}

func versionPassEvery200ms() map[string]string {
	return map[string]string{"DISPATCH_TEST_VERSION_PASS_INTERVAL": "200ms"}
}

func withBriefWaits(env map[string]string) map[string]string {
	env = maps.Clone(env)
	env["DISPATCH_TEST_SETTLE_DELAY"] = "100ms"
	env["DISPATCH_TEST_LEASE_INTERVAL"] = "200ms"
	return env
}

func versionPassOff() map[string]string {
	return map[string]string{"DISPATCH_VERSION_PASS": "off"}
}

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
	left := lazyText(func() string {
		t.Helper()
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
		return fmt.Sprintf("%d documents owed, the sweep finished: %t; the registered processes whose version forms are not %d, for which the pass writes no delta row: %q",
			owed, swept, registeredVersionForms, lacking)
	})
	testwait.UntilPolling(t, 200*time.Millisecond, "the version pass to leave no document owed and to finish its sweep", func() (lazyText, bool) {
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from artifact_version_pass_owed),
			       coalesce((select finished_at is not null from artifact_version_pass_sweep), false)`).Scan(&owed, &swept); err != nil {
			t.Fatalf("read what the version pass has left: %v", err)
		}
		return left, owed == 0 && swept
	})
	t.Logf("the version pass had nothing left %s after the wait began", time.Since(began).Round(time.Millisecond))
}

type storedVersionForm struct {
	artifact, name  string
	number          int
	document, whole bool
	base            int
	sha             string
}

type ruleForm struct {
	whole, member bool
	base          int
}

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

func TestEveryVersionThePreviousReleaseWroteReadsBackAfterRestore(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 3)
	tools := storetest.RequireClients(t, builds.database)
	builds.startPrevious(t, withBriefWaits(map[string]string{blockIndexWakeSetting: "1"}))
	world := writePreviousWorld(t, builds)
	world.writeLogbook(t, builds)
	folding := withBriefWaits(versionPassEvery200ms())
	folding["DISPATCH_VERSION_FOLD"] = "on"
	startVersionReadBackUpgrade(t, builds, folding)
	awaitVersionReadBackUpgrade(t, builds, world)
	testwait.UntilPolling(t, 200*time.Millisecond, "the version fold to fold the 120 old versions of the logbook", func() (int, bool) {
		folded := foldedVersions(t, builds.database)
		return folded, folded == 120
	})
	search := atTheCut(t, "/api/v1/search?"+url.Values{"q": {readBackEarlierWord}, "keywords_only": {"true"}}.Encode(), world.cut)
	if answer := builds.current().send(t, http.MethodGet, search, "", asUser(dispatchTestLogin)); answer.status != http.StatusOK || !strings.Contains(string(answer.body), "logbook") {
		t.Errorf("once the logbook's versions are folded, GET %s does not find the one that held at the cut: %s", search, answer)
	}
	for _, approval := range world.approvals {
		approveVersion(t, builds.current(), readBackReviewer, approval.document.id, approval.number)
	}
	written, _ := writeHeadVersions(t, builds, world)
	checkTheRestore(t, builds, tools, world, world.reads(t), written)
}

func (w *previousWorld) writeLogbook(t *testing.T, builds *twoBuilds) {
	t.Helper()
	page := func(word string) string { return "# Logbook\n\nThe " + word + " stands on page 1.\n" }
	opened := w.cut.Literal() + " - interval '1 hour'"
	var id string
	if err := builds.database.Pool.QueryRow(t.Context(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		select key, project_key, 'logbook', 'logbook.md', 'doc', jsonb_build_object('kind', 'user', 'id', $2::text), `+opened+` from issues where key = $1
		returning id::text`, w.issue, dispatchTestLogin).Scan(&id); err != nil {
		t.Fatalf("store the logbook: %v", err)
	}
	execPastDeadlocks(t, builds.database, `
		insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		select $1::uuid, page, replace(case when page <= 60 then $2 else $3 end, 'page 1', 'page ' || page), '[]',
		       case when page <= 60 then `+opened+` + page * interval '1 second' else now() end
		  from generate_series(1, 121) page`, id, page(readBackEarlierWord), page(readBackLaterWord))
}

func holdAsASave(t *testing.T, database *store.Store, statement string, args ...any) (release func()) {
	t.Helper()
	tx, err := database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatalf("begin a transaction that holds a lock: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(testwait.Context(t), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return func() {
		t.Helper()
		if err := tx.Rollback(testwait.Context(t)); err != nil {
			t.Fatalf("release the lock of %s: %v", statement, err)
		}
	}
}

func awaitAWaitFor(t *testing.T, database *store.Store, table string) {
	t.Helper()
	testwait.Until(t, "a migration to wait for "+table, func() (waits, held bool) {
		if err := database.Pool.QueryRow(testwait.Context(t), `select exists (select from pg_locks l join pg_database d on d.oid = l.database
			where d.datname = current_database() and l.relation = $1::regclass and not l.granted)`, table).Scan(&waits); err != nil {
			t.Fatalf("read who waits for %s: %v", table, err)
		}
		return waits, waits
	})
}

func (b *twoBuilds) migrateBehindSaves(t *testing.T) {
	t.Helper()
	page := lanePage(t)
	releaseForms := holdAsASave(t, b.database, `lock table artifact_version_forms in row exclusive mode`)
	step := startLaneMigrate(t, b.executable, b.databaseURL(t), page, nil)
	awaitAWaitFor(t, b.database, "artifact_version_forms")
	releaseDocuments := holdAsASave(t, b.database, `lock table artifacts in row exclusive mode`)
	releaseForms()
	awaitAWaitFor(t, b.database, "artifacts")
	releaseDocuments()
	requireLaneMigrate(t, b.database, page, step)
}

func TestTwoBuildsFindTheSameVersionsBeforeAndAfterOneFoldsThem(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	previousSettings := withBriefWaits(map[string]string{blockIndexWakeSetting: "1"})
	builds.startPrevious(t, previousSettings)
	world := writePreviousWorld(t, builds)
	world.writeLogbook(t, builds)
	awaitKeywordFillPast(t, builds.database, world.cut)
	var logbook string
	if err := builds.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where slug = 'logbook'`).Scan(&logbook); err != nil {
		t.Fatalf("read the logbook: %v", err)
	}
	ask := func(process *dispatchProcess) map[string][]string {
		t.Helper()
		found := map[string][]string{}
		for _, words := range []string{
			readBackEarlierWord, `"` + readBackEarlierWord + ` stands on page"`, "stands -" + readBackLaterWord, readBackEarlierWord + " stands -barnacle",
		} {
			target := atTheCut(t, "/api/v1/search/results?"+url.Values{"q": {words}, "keywords_only": {"true"}}.Encode(), world.cut)
			answer := process.send(t, http.MethodGet, target, "", asUser(dispatchTestLogin))
			var read struct {
				Results []struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				} `json:"results"`
			}
			if err := json.Unmarshal(answer.body, &read); err != nil || answer.status != http.StatusOK {
				t.Fatalf("the %s answers GET %s with %s, %v", builds.buildName(process), target, answer, err)
			}
			for _, result := range read.Results {
				found[words] = append(found[words], result.Kind+" "+result.ID)
			}
		}
		return found
	}
	before := ask(builds.previous())
	for words, found := range before {
		if !slices.Contains(found, "document "+logbook) {
			t.Fatalf("before the migrations, the search at the cut for %s finds %q without the logbook, so it compares little", words, found)
		}
	}
	requireSame := func(when string, processes ...*dispatchProcess) {
		t.Helper()
		for _, process := range processes {
			for words, found := range ask(process) {
				if !slices.Equal(found, before[words]) {
					t.Errorf("%s, the %s finds for %s at the cut\n%q\nwant\n%q", when, builds.buildName(process), words, found, before[words])
				}
			}
		}
	}

	first := !hasTable(t, builds.database, "artifact_version_sections")
	if first {
		builds.migrateBehindSaves(t)
	} else {
		builds.migrateLane(t, builds.executable)
	}
	release := holdAsASave(t, builds.database, `select from artifacts where id = $1::uuid for update`, logbook)
	folding := withBriefWaits(versionPassEvery200ms())
	folding["DISPATCH_VERSION_FOLD"], folding[blockIndexWakeSetting] = "on", "1"
	builds.startCurrent(t, folding)
	requireSame("before the fold", builds.previous(), builds.current())
	if folded := foldedVersions(t, builds.database); folded != 0 {
		t.Fatalf("%d versions are folded while the logbook is held, so nothing was asked before the fold", folded)
	}
	release()
	testwait.UntilPolling(t, 200*time.Millisecond, "the version fold to fold the 120 old versions of the logbook", func() (int, bool) {
		requireSame("while the versions are folded", builds.previous(), builds.current())
		folded := foldedVersions(t, builds.database)
		return folded, folded == 120
	})
	requireSame("after the fold", builds.previous(), builds.current())
	stop(t, builds.previous())
	stop(t, builds.current())
	builds.startPrevious(t, previousSettings)
	requireSame("after both stopped and the release before started again", builds.previous())
	if !first || !builds.build.earlier {
		return
	}
	if _, err := builds.database.Pool.Exec(t.Context(), `create or replace function public.artifact_version_search(p_search tsvector) returns tsvector
		language sql immutable parallel safe as 'select $1'`); err != nil {
		t.Fatalf("put the function of the release before back: %v", err)
	}
	for words, found := range ask(builds.previous()) {
		if slices.Contains(found, "document "+logbook) {
			t.Errorf("control: with its own artifact_version_search the %s still finds the logbook for %s, so the function did not give it the folded words", builds.previousName(), words)
		}
	}
	t.Logf("control: with its own artifact_version_search the %s was asked %d searches again", builds.previousName(), len(before))
}

func checkTheRestore(t *testing.T, builds *twoBuilds, tools storetest.Clients, world *previousWorld, reads []versionRead, written []headVersion) {
	t.Helper()
	deltas := deltasOf(t, builds, world.documents)
	headText := make(map[int]string, len(written))
	for _, version := range written {
		headText[version.number] = version.text
	}
	awaitNothingOwed(t, builds.database)
	world.requirePlanPredecessorDeltas(t, builds.database)
	releasePlanIndex := world.holdPlanIndexGap(t, builds.database, builds.previous(), builds.current())
	dumped := readEvery(reads, world.readThroughPlanIndexGap(t, builds.database, builds.current()))
	world.requirePlanTaskIdentities(t, "the current build before the dump", dumped)
	releasePlanIndex()
	planTaskRuns := world.storedPlanTaskRuns(t, builds.database)
	const wantPlanTaskRuns = `{"1": null, "2": {"steady": 2, "returning": 2}, "3": {"steady": 2}, "4": {"steady": 2, "returning": 4}, "5": {"steady": 2, "returning": 4}}`
	if planTaskRuns != wantPlanTaskRuns {
		t.Fatalf("the plan's stored task run maps before the dump are %s, want %s", planTaskRuns, wantPlanTaskRuns)
	}
	began := time.Now()
	restored := restoreReadBack(t, builds, tools)
	restoredTaskRuns := world.storedPlanTaskRuns(t, restored)
	if before, after := foldedVersions(t, builds.database), foldedVersions(t, restored); before == 0 || after != before {
		t.Errorf("the restored database has %d folded versions, want the %d of the dumped one and at least one", after, before)
	}
	_, nats := multiprocessNATS(t)
	options := builds.options(versionPassOff())
	options.NATSURL = nats
	process := builds.executable.start(t, databaseURLOf(t, restored), options)
	waitTwoBuildHealthy(t, process)
	t.Run("restore", func(t *testing.T) {
		if restoredTaskRuns != planTaskRuns {
			t.Errorf("the plan's stored task run maps immediately after restore, before boot, are %s, want the maps stored before the dump: %s", restoredTaskRuns, planTaskRuns)
		}
		awaitNothingOwed(t, restored)
		awaitKeywordReachPast(t, restored, world.cut)
		world.requirePlanPredecessorDeltas(t, restored)
		releasePlanIndex := world.holdPlanIndexGap(t, restored, process)
		defer releasePlanIndex()
		reading := readEvery(reads, world.readThroughPlanIndexGap(t, restored, process))
		world.requirePlanTaskIdentities(t, "the current build on the restored database", reading)
		lines, _ := dumped.differences(reading, oneBuild)
		for _, line := range lines {
			t.Errorf("the %s on the restored database, against its own reading just before the dump: %s", builds.currentName(), line)
		}
		for _, version := range written {
			if markdown := versionMarkdownThrough(t, process, world.chain.id, version.number); markdown != version.text {
				t.Errorf("the %s on the restored database reads %s version %d, which this build wrote at the head through %s, as\n%s\nwant\n%s",
					builds.currentName(), world.chain.name, version.number, version.how, markdown, version.text)
			}
			path := "/api/v1/artifacts/" + world.chain.id + "/versions/" + strconv.Itoa(version.number) + "?download=true"
			if answer := process.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin)); answer.status != http.StatusOK || string(answer.body) != version.text {
				t.Errorf("the %s on the restored database answers GET %s, %s version %d, which this build wrote at the head, with %d %s; want 200 and\n%s",
					builds.currentName(), path, world.chain.name, version.number, answer.status, abbreviatedBody(answer.body), version.text)
			}
		}
		t.Logf("the dump, the restore, the boot, the %d reads and the reads of the %d versions this build wrote at the head before the dump took %s", len(reads), len(written), time.Since(began).Round(time.Millisecond))
	})
	t.Run("save after the restore: the pass makes the version before the save a delta, and every version of the document reads back the same", func(t *testing.T) {
		deltas = append(deltas, saveOnTheRestoredDatabase(t, process, restored, world, dumped, headText))
	})
	t.Run("restore control: the restored database with its version forms' rows emptied reads each version the pass made a delta otherwise, naming it", func(t *testing.T) {
		var deltaReads []versionRead
		var headDeltas []int
		var identityReads []versionRead
		for _, read := range reads {
			if read.target == "/api/v1/artifacts/"+world.plan.id+"/versions/5?blocks=true&task-identities=true" ||
				read.target == "/api/v2/artifacts/"+world.plan.id+"/versions/5?include=blocks&task-identities=true" {
				identityReads = append(identityReads, read)
			}
		}
		if len(identityReads) != 2 {
			t.Fatalf("the restore control holds %d plan version 5 identity requests, want v1 and v2", len(identityReads))
		}
		for _, delta := range deltas {
			read := delta.document.downloadRead(delta.number)
			if _, held := dumped.answers[read.key()]; held {
				deltaReads = append(deltaReads, read)
			} else if _, wrote := headText[delta.number]; wrote && delta.document.id == world.chain.id {
				headDeltas = append(headDeltas, delta.number)
			} else {
				t.Errorf("%s version %d is a delta that neither the reads nor the head's writes hold", delta.document.name, delta.number)
			}
		}
		if len(deltaReads) == 0 || len(headDeltas) == 0 {
			t.Fatalf("the pass stored %d versions the reads name and %d written at the head as deltas, so the control holds nothing of one of them", len(deltaReads), len(headDeltas))
		}
		releasePlanIndex := world.holdPlanIndexGap(t, restored, process)
		defer releasePlanIndex()
		if _, err := restored.Pool.Exec(context.Background(), `truncate artifact_version_forms`); err != nil {
			t.Fatalf("empty the restored database's version forms: %v", err)
		}
		if got := world.storedPlanTaskRuns(t, restored); got == planTaskRuns {
			t.Errorf("the plan's stored task run maps after emptying its version forms still equal %s, so the stored-map comparison would pass a restore that loses them", got)
		}
		reading := readEvery(deltaReads, readThrough(t, process))
		for _, read := range deltaReads {
			if line, _ := dumped.difference(read, reading, oneBuild); line != "" {
				t.Logf("as the control needs: %s", line)
				continue
			}
			t.Errorf("%s, %s: the restored database without its version forms' rows answers it as the database did before the dump, so the restore's comparison would pass a restore that loses its deltas' forms", read.subject, read)
		}
		for _, number := range headDeltas {
			path := "/api/v1/artifacts/" + world.chain.id + "/versions/" + strconv.Itoa(number) + "?download=true"
			answer := process.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
			if answer.status != http.StatusOK || string(answer.body) != headText[number] {
				t.Logf("as the control needs: GET %s, %s version %d written at the head, answers %d %s", path, world.chain.name, number, answer.status, abbreviatedBody(answer.body))
				continue
			}
			t.Errorf("GET %s: the restored database without its version forms' rows answers %s version %d, written at the head, as written, so the restore's comparison would pass a restore that loses its deltas' forms", path, world.chain.name, number)
		}
		identities := readEvery(identityReads, world.readThroughPlanIndexGap(t, restored, process))
		for _, read := range identityReads {
			if line, _ := dumped.difference(read, identities, oneBuild); line != "" {
				t.Logf("as the control needs: %s", line)
			} else {
				t.Errorf("%s, %s: the restored database without its version forms' rows answers the whole plan version 5's task identities as before the dump, so the restore's comparison would pass a restore that loses its predecessor deltas' forms", read.subject, read)
			}
			got, err := planTaskIdentities(identities.answers[read.key()])
			if err != nil {
				t.Errorf("%s, %s: the restored database without its version forms' rows %v", read.subject, read, err)
				continue
			}
			refKey := world.issue + "/plan-md"
			want := map[string]string{"steady": refKey + "#steady@2", "returning": refKey + "#returning@4"}
			if len(got) != 2 || got["steady"] == "" || got["returning"] == "" || maps.Equal(got, want) {
				t.Errorf("%s, %s: the restored database without its version forms' rows answers task identities %v, want both tasks with identities changed from %v because their predecessor text is missing", read.subject, read, got, want)
			}
		}
	})
	stop(t, process)
}

func saveOnTheRestoredDatabase(t *testing.T, process *dispatchProcess, restored *store.Store, world *previousWorld, dumped versionManifest, headText map[int]string) readBackDelta {
	t.Helper()
	former := slices.Max(slices.Collect(maps.Keys(headText)))
	texts := maps.Clone(headText)
	for _, number := range world.chain.numbers {
		read := versionRead{target: "/api/v1/artifacts/" + world.chain.id + "/versions/" + strconv.Itoa(number)}
		text, held := versionMarkdownIn(dumped.answers[read.key()])
		if !held {
			t.Fatalf("the reading before the dump holds no text of %s version %d", world.chain.name, number)
		}
		texts[number] = text
	}
	appendParagraph(t, process, world.chain.id, "The edit this build wrote on the restored database.")
	saved, text := latestVersionOf(t, process, world.chain.id)
	texts[saved] = text
	if saved != former+1 || len(texts) != saved {
		t.Fatalf("the save on the restored database left %s at version %d with the texts of %d versions known, want version %d and the text of each version up to it",
			world.chain.name, saved, len(texts), former+1)
	}
	formerForm := func() string {
		t.Helper()
		return migrateRead[string](t, restored, `
			select case when v.markdown is not null then 'whole' when f.text_form = 2 then 'a delta on version ' || f.delta_base else 'no text' end
			from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
			where v.artifact_id = $1::uuid and v.number = $2`, world.chain.id, former)
	}
	if form := formerForm(); form != "whole" {
		t.Fatalf("%s version %d is stored as %s once version %d is saved and before the pass, want whole", world.chain.name, former, form, saved)
	}
	process.call(t, http.MethodPut, "/api/v1/artifacts/_test/version-pass", "", http.StatusOK)
	if form, want := formerForm(), fmt.Sprintf("a delta on version %d", saved); form != want {
		t.Fatalf("%s version %d is stored as %s after the pass on the restored database, want %s", world.chain.name, former, form, want)
	}
	for _, number := range slices.Sorted(maps.Keys(texts)) {
		path := "/api/v1/artifacts/" + world.chain.id + "/versions/" + strconv.Itoa(number)
		markdown := versionMarkdownThrough(t, process, world.chain.id, number)
		download := process.send(t, http.MethodGet, path+"?download=true", "", asUser(dispatchTestLogin))
		if markdown != texts[number] || download.status != http.StatusOK || string(download.body) != texts[number] {
			t.Errorf("after the pass on the restored database, GET %s answers the text\n%s\nand its download answers %d %s; want both to hold\n%s",
				path, markdown, download.status, abbreviatedBody(download.body), texts[number])
		}
	}
	return readBackDelta{document: world.chain, number: former}
}

type readBackDelta struct {
	document *servedDocument
	number   int
}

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

func restoreReadBack(t *testing.T, builds *twoBuilds, tools storetest.Clients) *store.Store {
	t.Helper()
	restoredURL := tools.Restore(t, tools.Dump(t, builds.database))
	restored, err := store.Open(context.Background(), restoredURL)
	if err != nil {
		t.Fatalf("open the restored database: %v", err)
	}
	t.Cleanup(restored.Pool.Close)
	return restored
}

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

type headVersion struct {
	number    int
	how, text string
}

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
		waitForSettlementOwed(t, builds.database, world.chain.id, false)
		record(settled, "an edit through the document's socket")
	}
	approved := written[len(written)-1]
	approveVersion(t, current, readBackReviewer, world.chain.id, approved.number)
	record(nameVersion(t, current, world.chain.id, "The chain as the head left it"), "an unchanged named save")
	if saved := written[len(written)-1]; saved.text != approved.text {
		t.Fatalf("the unchanged named save of %s wrote version %d as\n%s\nwant the text of version %d,\n%s", world.chain.name, saved.number, saved.text, approved.number, approved.text)
	}
	waitForVersionPass(t, builds.database)
	assertVersionForms(t, builds.database)
	return written, approved
}

const passTestDeadline = 240 * time.Second

const passDocumentVersions = 40

type passBuild struct {
	name    string
	process *dispatchProcess
	cli     cliBuild
}

type passVersion struct {
	number            int
	how, writer, text string
}

type passDocument struct {
	name, title, id string
	saves           func(number int) bool
	turn, writer    int
	versions        []passVersion
}

func passUploads() *passDocument {
	return &passDocument{name: "uploads.md", title: "Uploads", saves: func(int) bool { return false }}
}

func passRun() *passDocument {
	return &passDocument{name: "run.md", title: "Run", turn: 1, saves: func(number int) bool { return 2 <= number && number <= 20 }}
}

func passSaves() *passDocument {
	return &passDocument{name: "saves.md", title: "Saves", turn: 2, saves: func(number int) bool { return number%5 == 3 || number%5 == 4 }}
}

func passUploadLine(title string, number int) string {
	return fmt.Sprintf("The text of upload %d of %s.", number, title)
}

func passText(title string, number int) string {
	var text strings.Builder
	fmt.Fprintf(&text, "# %s\n\n%s\n\n", title, passUploadLine(title, number))
	for item := 1; item <= 3+number%5; item++ {
		fmt.Fprintf(&text, "- Item %d of the list.\n", item)
	}
	return text.String()
}

func writePassVersions(t *testing.T, issue string, builds []passBuild, document *passDocument, from, to int) {
	t.Helper()
	owner := "/api/v1/issues/" + issue + "/artifacts"
	for number := from; number <= to; number++ {
		at, how := (number+document.turn)%len(builds), "an upload"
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

const cliReadsAtOnce = 4

func readPassVersions(t *testing.T, builds *twoBuilds, issue string, readers []passBuild, document *passDocument) time.Duration {
	t.Helper()
	var problems []string
	var cliReads time.Duration
	type cliRead struct{ subject, number, text string }
	for _, reader := range readers {
		var reads []cliRead
		var calls [][]string
		for _, version := range document.versions {
			n := strconv.Itoa(version.number)
			subject := fmt.Sprintf("the %s reads %s version %d, written by the %s through %s,", reader.name, document.name, version.number, version.writer, version.how)
			path := "/api/v1/artifacts/" + document.id + "/versions/" + n
			answer := reader.process.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
			if markdown, isDocument := versionMarkdownIn(versionAnswer(answer)); !isDocument || markdown != version.text {
				problems = append(problems, fmt.Sprintf("%s through GET %s as %d %s; want its JSON, with the markdown written", subject, path, answer.status, abbreviatedBody(answer.body)))
			}
			download := reader.process.send(t, http.MethodGet, path+"?download=true", "", asUser(dispatchTestLogin))
			if got, want := sha256.Sum256(download.body), sha256.Sum256([]byte(version.text)); download.status != http.StatusOK || got != want {
				problems = append(problems, fmt.Sprintf("%s through GET %s?download=true as %d, %d bytes of SHA-256 %x; want 200 and the %d bytes written, of SHA-256 %x",
					subject, path, download.status, len(download.body), got, len(version.text), want))
			}
			reads = append(reads, cliRead{subject: subject, number: n, text: version.text})
			calls = append(calls, []string{"doc-read", "--issue", issue, "--artifact", document.id, "--version", n})
		}
		homes := make([]string, cliReadsAtOnce)
		for index := range homes {
			homes[index] = t.TempDir()
		}
		began := time.Now()
		runs := reader.cli.runAll(t, reader.process, homes, calls)
		cliReads += time.Since(began)
		for index, run := range runs {
			if read := reads[index]; run.code != 0 || strings.HasPrefix(run.stdout, "File ") || !strings.Contains(run.stdout, read.text) {
				problems = append(problems, fmt.Sprintf("%s through its CLI (dispatch doc-read --version %s) as\n%s\nwant the text written", read.subject, read.number, run))
			}
		}
	}
	for _, version := range document.versions {
		sum := sha256.Sum256([]byte(version.text))
		want := hex.EncodeToString(sum[:])
		if found := queryRows(t, builds, "read a version's SHA-256", `select coalesce(artifact_version_text_sha256($1::uuid, $2), '')`, document.id, version.number); len(found) != 1 || found[0] != want {
			problems = append(problems, fmt.Sprintf("%s version %d: artifact_version_text_sha256 gives %q, where its text's SHA-256 is %s", document.name, version.number, found, want))
		}
	}
	if len(problems) > 0 {
		t.Errorf("%d reads differ from the versions written:\n%s", len(problems), strings.Join(problems, "\n"))
	}
	return cliReads
}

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
		t.Fatalf("the %s, commit %s, registers version forms %s in server_process_version_forms, want %d: it reads a delta row as a file version, so it is no reading build. The previous build must carry the version-form migrations.",
			builds.previousName(), builds.build.commit, forms, registeredVersionForms)
	}
}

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

func passTestTook(t *testing.T, began time.Time, cliReads time.Duration) {
	t.Helper()
	took := time.Since(began)
	t.Logf("the test took %s once its server slots were reserved, of its deadline of %s; its CLI reads took %s of it",
		took.Round(time.Millisecond), passTestDeadline, cliReads.Round(time.Millisecond))
	if took > passTestDeadline {
		t.Errorf("the test took %s once its server slots were reserved, past its deadline of %s", took.Round(time.Millisecond), passTestDeadline)
	}
}

func readingBuildWritesAndReads(t *testing.T, key string, document *passDocument) (*twoBuilds, passBuild, time.Time, time.Duration) {
	t.Helper()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	began := time.Now()
	reading := passBuild{name: builds.previousName(), process: builds.startPrevious(t, versionPassEvery200ms()), cli: builds.previousCLI()}
	requireReadingBuildReadsDeltas(t, builds)
	current := passBuild{name: builds.currentName(), process: builds.startCurrent(t, versionPassEvery200ms()), cli: builds.currentCLI(t)}

	project := uniqueProjectKey(t, key)
	reading.process.createProject(t, project, "Delta rows the reading build reads")
	issue, _ := createDocument(t, reading.process, project, "The reading build reads every delta row", "# Delta rows\n\nThe spec of the reading build's reads.\n")
	builders := []passBuild{reading, current}
	writePassVersions(t, issue, builders, document, 1, passDocumentVersions/2)
	waitForVersionPass(t, builds.database)
	writePassVersions(t, issue, builders, document, passDocumentVersions/2+1, passDocumentVersions)
	waitForVersionPass(t, builds.database)
	assertVersionForms(t, builds.database)
	return builds, reading, began, readPassVersions(t, builds, issue, builders, document)
}

// The previous build, the reading build, and this tree's server serve the lane's database, which
// they migrated in production's order, each with its version pass calling each 200 ms. The
// reading build registered version forms registeredVersionForms, so the pass writes delta rows
// beside it (requireReadingBuildReadsDeltas). The two builds in turn write run.md,
// passDocumentVersions versions whose versions 1 to 20 hold one text, through uploads and
// unchanged named saves (writePassVersions): half before the pass has nothing left
// (waitForVersionPass), and half into a document its sweep has passed, which the insert trigger
// marks owed again, the reading build's writes among them. Once the pass has nothing left, every
// version is stored in the form the storage rule gives it (assertVersionForms), and every version
// reads through both builds as its writer read it once written: its version JSON, its
// download=true body and each build's own CLI, by text and SHA-256, none as a file
// (readPassVersions). Versions 1 to 19 are members whose delta_base names version 20, the run's top
// (requireRunMembers), and the reading build reads version 1 as written. The control installs the
// artifact_version_text of a build before runs had members, which refuses a delta whose base is not
// the version after it: the reading build's read of version 1 then fails, and the function refuses
// it with SQLSTATE XX001 naming malformed delta metadata; this build's function then goes back in
// place. The test takes at most passTestDeadline once its two server slots are
// reserved, and logs its time.
func TestTheReadingBuildReadsEveryDeltaRowThisBuildWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := passRun()
	builds, reading, began, cliReads := readingBuildWritesAndReads(t, "VPR", run)

	requireRunMembers(t, builds, run, 20)
	if text := versionMarkdownThrough(t, reading.process, run.id, 1); text != run.versions[0].text {
		t.Errorf("the %s reads %s version 1, a member of the run whose top is version 20, as\n%s\nwant\n%s", reading.name, run.name, text, run.versions[0].text)
	}

	t.Run("control: with a text function that refuses a run's member, the reading build's read of a run's member fails, naming malformed delta metadata", func(t *testing.T) {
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
		const anyLaterBase, nextVersionOnly = "or v_row.delta_base <= v_number\n", "or v_row.delta_base <> v_number + 1\n"
		refusing := strings.Replace(ours, anyLaterBase, nextVersionOnly, 1)
		if refusing == ours {
			t.Fatalf("this build's artifact_version_text holds no %q", anyLaterBase)
		}
		install("the refusing artifact_version_text", refusing)
		defer install("this build's artifact_version_text again", ours)
		var text *string
		err := builds.database.Pool.QueryRow(ctx, `select artifact_version_text($1::uuid, 1)`, run.id).Scan(&text)
		if refusal := store.ReadSQLState(err); !refusal.Is(pgerrcode.DataCorrupted) || !strings.Contains(refusal.PgError().Message, "malformed delta metadata") {
			t.Errorf("with the refusing artifact_version_text, a read of %s version 1, a member of the run whose top is version 20, answers %v; want SQLSTATE %s naming malformed delta metadata", run.name, err, pgerrcode.DataCorrupted)
		}
		path := "/api/v1/artifacts/" + run.id + "/versions/1"
		if answer := reading.process.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin)); answer.status == http.StatusOK {
			t.Errorf("with the refusing artifact_version_text, the %s answers GET %s, %s version 1, with 200 %s; want the read to fail", reading.name, path, run.name, abbreviatedBody(answer.body))
		}
	})
	passTestTook(t, began, cliReads)
}

// As TestTheReadingBuildReadsEveryDeltaRowThisBuildWrites, for uploads.md, whose
// passDocumentVersions versions are each an upload of a text of its own.
func TestTheReadingBuildReadsEveryDeltaRowOfUploadsAlone(t *testing.T) {
	t.Parallel()
	_, _, began, cliReads := readingBuildWritesAndReads(t, "VPU", passUploads())
	passTestTook(t, began, cliReads)
}

// As TestTheReadingBuildReadsEveryDeltaRowThisBuildWrites, for saves.md, where each version whose
// number is 3 or 4 modulo 5 is an unchanged named save of the version before it.
func TestTheReadingBuildReadsEveryDeltaRowOfInterleavedSaves(t *testing.T) {
	t.Parallel()
	_, _, began, cliReads := readingBuildWritesAndReads(t, "VPS", passSaves())
	passTestTook(t, began, cliReads)
}

func rollbackBuildReads(t *testing.T, key string, document *passDocument) {
	t.Helper()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 1)
	began := time.Now()
	current := passBuild{name: builds.currentName(), process: builds.startCurrent(t, versionPassEvery200ms())}
	project := uniqueProjectKey(t, key)
	current.process.createProject(t, project, "Delta rows a rollback build reads")
	issue, _ := createDocument(t, current.process, project, "A rollback build reads every delta row", "# Rollback\n\nThe spec of the rollback build's reads.\n")
	writePassVersions(t, issue, []passBuild{current}, document, 1, passDocumentVersions)
	waitForVersionPass(t, builds.database)
	assertVersionForms(t, builds.database)
	stop(t, current.process)

	rollback := passBuild{name: builds.previousName(), process: builds.startPrevious(t, nil), cli: builds.previousCLI()}
	cliReads := readPassVersions(t, builds, issue, []passBuild{rollback}, document)
	passTestTook(t, began, cliReads)
}

// This tree's server alone, its version pass calling each 200 ms, writes run.md,
// passDocumentVersions versions whose versions 1 to 20 hold one text, on the lane's database
// (writePassVersions); once the pass has nothing left (waitForVersionPass), every version is
// stored in the form the storage rule gives it (assertVersionForms), and the server stops. The
// previous build, the rollback build, then boots alone on the same database and reads every
// version through its routes and its CLI as this build read it once written (readPassVersions): a
// build that reads a delta row as a file version fails here, naming each such read. The test takes
// at most passTestDeadline once its server slot is reserved, and logs its time.
func TestARollbackBuildReadsEveryDeltaRowThisBuildWrote(t *testing.T) {
	t.Parallel()
	rollbackBuildReads(t, "VPB", passRun())
}

// As TestARollbackBuildReadsEveryDeltaRowThisBuildWrote, for uploads.md, whose
// passDocumentVersions versions are each an upload of a text of its own.
func TestARollbackBuildReadsEveryDeltaRowOfUploadsAlone(t *testing.T) {
	t.Parallel()
	rollbackBuildReads(t, "VPC", passUploads())
}

// As TestARollbackBuildReadsEveryDeltaRowThisBuildWrote, for saves.md, where each version whose
// number is 3 or 4 modulo 5 is an unchanged named save of the version before it.
func TestARollbackBuildReadsEveryDeltaRowOfInterleavedSaves(t *testing.T) {
	t.Parallel()
	rollbackBuildReads(t, "VPD", passSaves())
}
