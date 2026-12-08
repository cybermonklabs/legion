package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// owedRoutesBound is the deployed block-index bound, docs' deferBlockIndexBlocks: a version of
	// more blocks leaves its block index to the block-index reconciliation, and the server's line
	// that says so names the bound it applied (owedRoutesDeferral's bound=), which the case reads,
	// so it runs at this bound and no lowered one.
	owedRoutesBound = 2_000
	// The server's lines the case reads: a version's deferral (docs' IndexDocumentReferences), and
	// a version write's payment of an earlier version's owed index and the failure of one that
	// could not pay it (docs' payOwedVersion). The pool's refusal of a second connection to a
	// caller that holds one is read by its error attribute (owedRoutesNested).
	owedRoutesDeferral = "dispatch: a document version left its blocks to the block-index reconciliation"
	owedRoutesPaid     = "dispatch: a version write paid the block index an earlier version owed"
	owedRoutesUnpaid   = "dispatch: a version write could not pay the block index an earlier version owes"
	// owedRoutesProject and owedRoutesName are the project of the case's issues and the name of the
	// document each of its issues holds.
	owedRoutesProject = "OWED"
	owedRoutesName    = "owed.md"
	// owedRoutesFirst is version 1 of each document, which its own write indexes, and the paragraph
	// every next version keeps; the edit route's write of version n+1 makes it owedRoutesEdited.
	owedRoutesFirst  = "The first version's paragraph."
	owedRoutesEdited = "The first version's paragraph, edited."
	// owedRoutesN is version n, the version that owes its block index, and owedRoutesNext n+1, the
	// version the routes write over it.
	owedRoutesN    = 2
	owedRoutesNext = 3
	// owedRoutesWait bounds the wait for a pass in flight to give the block-index lease back, a hang
	// guard on a wait nothing healthy reaches.
	owedRoutesWait = 2 * time.Minute
	// owedRoutesNestedFinding opens the finding of a request the pool refused a second connection
	// while it held one: what a payment inside the request's own transaction meets.
	owedRoutesNestedFinding = "the pool's refusal: the pool refused a request a second connection while it held one (store.ErrNestedAcquire)"
	// owedRoutesEdit and owedRoutesUpload are what the case calls the two routes it writes version
	// n+1 through, and owedRoutesFailed the document whose payment a test hook fails.
	owedRoutesEdit   = "the edit route"
	owedRoutesUpload = "the upload route"
	owedRoutesFailed = "the failed payment"
)

// owedRoutesControl is what an arm of the case arms beside the failed payment of its third
// document, through PUT /api/v1/artifacts/{id}/_test/owed-version-faults/{fault}.
type owedRoutesControl int

const (
	// owedRoutesNoControl arms nothing more.
	owedRoutesNoControl owedRoutesControl = iota
	// owedRoutesPaidInside has the edit route call its write without its payment first and pay
	// inside the request's own transaction instead (docs.FaultPaidInside).
	owedRoutesPaidInside
	// owedRoutesGoneOn has the upload route answer success over the failed payment
	// (docs.FaultGoneOn beside docs.FaultFailedPayment).
	owedRoutesGoneOn
)

// owedRoutesDocument is one document of an arm: what the case calls the route that writes its
// version n+1, the issue that holds it, its id, and version n's markdown.
type owedRoutesDocument struct {
	route     string
	issue     string
	id        string
	nMarkdown string
}

// owedRoutesOutcome is what an arm found: each assertion of the case that did not hold, named as
// the arm logged it.
type owedRoutesOutcome struct {
	findings []string
}

// observe records one assertion of the case: it logs what it read, and keeps it as a finding where
// the assertion does not hold.
func (o *owedRoutesOutcome) observe(t *testing.T, holds bool, format string, args ...any) {
	t.Helper()
	observed := fmt.Sprintf(format, args...)
	if holds {
		t.Logf("holds: %s", observed)
		return
	}
	t.Logf("fails: %s", observed)
	o.findings = append(o.findings, observed)
}

// The routes pay the block index an earlier version owes before they write the next version.
// Package docs proves the rule on its own write path; this proves it through the routes that call
// it, since each route takes the document owner's lock before it calls docs, and the pool refuses
// a second transaction that would wait for that lock (store.ErrNestedAcquire): a payment the
// route made inside its own transaction would never be made.
//
// Each arm starts this build against a Postgres database of its own, with the pool's transaction
// tracking on, as every route's request context carries it (api's routeContext), the deployed
// bound of 2,000 blocks, and the block-index reconciliation held off by its lease, and writes three
// documents: version 1, a paragraph its own write indexes, then version n, more than 2,000 blocks
// that add a paragraph mentioning an issue, so n owes its block index. Version n+1 of the first is
// written through the real edit route (POST /api/v1/artifacts/{id}/edits) and of the second
// through the real upload route (POST /api/v1/issues/{key}/artifacts), with nothing of the test's
// between: each route must pay n's debt through the document service's one payment loop
// (docs.Service.WriteAfterPayingOwedBlockIndex), which pays before the route's try of its
// transaction opens and logs the payment while the route's request runs, before n+1 is written, so
// the block_refs rows of n's mention carry created_version n, document_indexed_versions holds n,
// and n+1 stands. The edit indexes n+1 in its own request, and the upload leaves n+1 to the
// reconciliation. On the third, the test hook failed-payment fails the pass that pays, and the
// upload route must answer the retryable 409 EARLIER_VERSION_INDEX_OWED, with Retry-After: 1,
// leaving no version n+1, no row and no event of the write. No request of the arm may meet the
// pool's refusal. The test logs the head, each route's answer, its status, code and Retry-After,
// and each assertion, one line each.
//
// Two arms are the check's negative controls, each the same case with one more fault armed through
// the test-hook route, which must fail it by name: an edit route that calls its write without its
// payment first, so that the payment runs inside the request's own transaction (paid-inside), must
// fail at the pool's refusal or at n's rows; and an upload route that answers success over the
// failed payment (gone-on) must fail at the refusal.
func TestTheRoutesPayAnOwedVersionBeforeTheyWrite(t *testing.T) {
	// Not parallel: owedRoutesServer sets DISPATCH_TEST_DATABASE_URL for the whole process (t.Setenv).
	owedRoutesServer(t)
	t.Logf("head %s", defectsCheckoutCommit(t))
	t.Run("the routes pay version n's owed index before they write n+1 and refuse a failed payment", func(t *testing.T) {
		requireOwedRoutesHold(t, runOwedRoutesArm(t, owedRoutesNoControl))
	})
	t.Run("control: an edit route that pays inside its own transaction fails the case", func(t *testing.T) {
		requireOwedRoutesFinding(t, runOwedRoutesArm(t, owedRoutesPaidInside),
			"at the pool's refusal (store.ErrNestedAcquire) or at n's rows", func(finding string) bool {
				return strings.HasPrefix(finding, owedRoutesNestedFinding) || strings.HasPrefix(finding, owedRoutesEdit+", n's rows:")
			})
	})
	t.Run("control: an upload route that answers success over a failed payment fails the case", func(t *testing.T) {
		requireOwedRoutesFinding(t, runOwedRoutesArm(t, owedRoutesGoneOn),
			"at the refusal", func(finding string) bool { return strings.HasPrefix(finding, owedRoutesFailed+", the refusal:") })
	})
}

// owedRoutesServer names the Postgres server the arms' databases are made on: the one
// LEGION_TEST_PG_DSN names, given to storetest as the server it reads (storetest.DatabaseURLEnv),
// where that is unset. With neither set the test fails naming both, since a skipped run is no
// evidence.
func owedRoutesServer(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) != "" {
		return
	}
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Fatalf("neither %s nor LEGION_TEST_PG_DSN names a Postgres server, and every arm starts Dispatch on a database of its own there", storetest.DatabaseURLEnv)
	}
	t.Setenv(storetest.DatabaseURLEnv, dsn)
}

// runOwedRoutesArm runs one arm of the case (TestTheRoutesPayAnOwedVersionBeforeTheyWrite) with
// control armed and answers what it found. A premise of the case that does not hold - a version
// that did not take the path its blocks give it, a debt that is not owed, a row that stands before
// n+1, a hook that failed no payment - fails the test at once, so a control that broke its setup
// is never read as the case failing.
func runOwedRoutesArm(t *testing.T, control owedRoutesControl) owedRoutesOutcome {
	t.Helper()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{SettleDelay: time.Hour})
	process.waitHealthy(t)
	t.Cleanup(holdBlockIndexLease(t, database.Pool, "the writes of the owed versions", owedRoutesWait, process.Output.String))
	process.createProject(t, owedRoutesProject, "Owed versions")
	mentioned, _ := process.createIssueIn(t, owedRoutesProject, "The issue version n mentions", "The issue the owed version's paragraph mentions.\n")

	edited := writeOwedRoutesVersionN(t, process, database, owedRoutesEdit, mentioned)
	uploaded := writeOwedRoutesVersionN(t, process, database, owedRoutesUpload, mentioned)
	failed := writeOwedRoutesVersionN(t, process, database, owedRoutesFailed, mentioned)
	armOwedRoutesFault(t, process, failed, docs.FaultFailedPayment)
	switch control {
	case owedRoutesPaidInside:
		armOwedRoutesFault(t, process, edited, docs.FaultPaidInside)
	case owedRoutesGoneOn:
		armOwedRoutesFault(t, process, failed, docs.FaultGoneOn)
	}

	var outcome owedRoutesOutcome
	editPath := "/api/v1/artifacts/" + edited.id + "/edits"
	edit, err := json.Marshal(map[string]any{"ops": []map[string]any{{"op": "replace", "find": owedRoutesFirst, "with": owedRoutesEdited}}})
	if err != nil {
		t.Fatalf("encode the edit of %s: %v", edited.id, err)
	}
	answer, sent := owedRoutesSend(t, process, owedRoutesEdit, editPath, string(edit))
	requireOwedRoutesPaid(t, &outcome, process, database, edited, mentioned, answer, sent, http.StatusOK)

	uploadPath := "/api/v1/issues/" + uploaded.issue + "/artifacts"
	answer, sent = owedRoutesSend(t, process, owedRoutesUpload, uploadPath, owedRoutesUploadBody(t, process, uploaded.issue, owedRoutesNextMarkdown(uploaded)))
	requireOwedRoutesPaid(t, &outcome, process, database, uploaded, mentioned, answer, sent, http.StatusCreated)

	requireOwedRoutesRefused(t, &outcome, process, database, failed)

	nested := process.logLines(owedRoutesNested())
	first := ""
	if len(nested) > 0 {
		first, _, _ = strings.Cut(nested[0], " stack=")
	}
	outcome.observe(t, len(nested) == 0, "%s: the server logged %d such refusals, want none (first: %q)", owedRoutesNestedFinding, len(nested), first)
	return outcome
}

// owedRoutesNested is what the pool's line of its refusal of a second connection to a caller that
// holds one holds (store's logRefusal): its error attribute, store.ErrNestedAcquire.
func owedRoutesNested() string {
	return "error=" + strconv.Quote(store.ErrNestedAcquire.Error())
}

// writeOwedRoutesVersionN uploads, under an issue of its own, version 1 of a document, which its
// own write indexes, and then version n, a version of more than owedRoutesBound blocks that adds a
// paragraph mentioning the issue mentioned, which its write leaves to the block-index
// reconciliation, so the document owes n's block index; and it requires both premises. route is
// what the case calls the route that writes the document's version n+1.
func writeOwedRoutesVersionN(t *testing.T, process *dispatchProcess, database *store.Store, route, mentioned string) owedRoutesDocument {
	t.Helper()
	issue, _ := process.createIssueIn(t, owedRoutesProject, "The document "+route+" writes", "The issue whose document "+route+" writes.\n")
	document := owedRoutesDocument{route: route, issue: issue}
	var opened int
	document.id, opened = uploadOwedRoutesVersion(t, process, issue, owedRoutesFirst+"\n")
	if indexed := owedRoutesIndexedVersion(t, database, document.id); opened != 1 || indexed != "1" {
		t.Fatalf("%s: the first upload wrote version %d and left the block index at version %s, want version 1 indexed by its own write", route, opened, indexed)
	}
	var list strings.Builder
	for item := 1; item <= owedRoutesBound; item++ {
		fmt.Fprintf(&list, "- item %d\n", item)
	}
	document.nMarkdown = owedRoutesFirst + "\n\nThe owed version's mention of dispatch://" + mentioned + ".\n\n" + list.String()
	if _, n := uploadOwedRoutesVersion(t, process, issue, document.nMarkdown); n != owedRoutesN {
		t.Fatalf("%s: the second upload wrote version %d, want %d", route, n, owedRoutesN)
	}
	parts := []string{owedRoutesDeferral, "artifact=" + document.id + " ", "version=" + strconv.Itoa(owedRoutesN) + " "}
	process.awaitLog(t, parts...)
	if line := process.logLines(parts...)[0]; !strings.HasSuffix(line, " bound="+strconv.Itoa(owedRoutesBound)) {
		t.Fatalf("%s: version %d was left to the reconciliation at another bound than the deployed %d: %s", route, owedRoutesN, owedRoutesBound, line)
	}
	if indexed := owedRoutesIndexedVersion(t, database, document.id); indexed != "null" {
		t.Fatalf("%s: the block index stands at version %s after version %d's write, want it owed while the reconciliation is held off", route, indexed, owedRoutesN)
	}
	if rows := owedRoutesMentionRows(t, database, document, mentioned); len(rows) != 0 {
		t.Fatalf("%s: block_refs holds rows of version %d's mention of %s at created_version %v before version %d is written: something but a payment indexed them",
			route, owedRoutesN, mentioned, rows, owedRoutesNext)
	}
	return document
}

// requireOwedRoutesPaid holds document's version n+1, which route answered as answer to the
// request sent once the server's output held sent lines, to the case: the route answered status
// naming version n+1; the server logged its payment of version n's owed index while that request
// ran, so the route paid it through its own entry point, as nothing else could while the
// reconciliation is held off; n's mention's block_refs rows carry created_version n, which they
// carry only where n was paid before n+1 was written; document_indexed_versions holds n; and n+1 is
// the document's latest version.
func requireOwedRoutesPaid(t *testing.T, outcome *owedRoutesOutcome, process *dispatchProcess, database *store.Store, document owedRoutesDocument, mentioned string, answer httpAnswer, sent, status int) {
	t.Helper()
	var written struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	version := 0
	if json.Unmarshal(answer.body, &written) == nil && written.Version != nil {
		version = written.Version.Number
	}
	outcome.observe(t, answer.status == status && version == owedRoutesNext,
		"%s, its answer: status %d naming version %d, want %d naming version %d", document.route, answer.status, version, status, owedRoutesNext)

	paid := owedRoutesLineAt(process, owedRoutesPaid, "artifact="+document.id+" ", "version="+strconv.Itoa(owedRoutesN)+" ")
	outcome.observe(t, paid >= sent,
		"%s, the payment: the server logged its payment of version %d's owed index at line %d of its output (-1 for none), want it at line %d or later, where the route's request began",
		document.route, owedRoutesN, paid, sent)

	rows := owedRoutesMentionRows(t, database, document, mentioned)
	outcome.observe(t, len(rows) > 0 && !slices.ContainsFunc(rows, func(created int64) bool { return created != owedRoutesN }),
		"%s, n's rows: the block_refs rows of version %d's mention of %s carry created_version %v, want at least one and each %d",
		document.route, owedRoutesN, mentioned, rows, owedRoutesN)

	indexed := owedRoutesIndexedVersions(t, database, document.id)
	outcome.observe(t, slices.Contains(indexed, owedRoutesN),
		"%s, n's indexed version: document_indexed_versions holds versions %v of the document, want %d among them", document.route, indexed, owedRoutesN)

	latest := owedRoutesLatestVersion(t, database, document.id)
	outcome.observe(t, latest == owedRoutesNext,
		"%s, n+1 stands: the document's latest version is %d, want %d", document.route, latest, owedRoutesNext)
}

// requireOwedRoutesRefused writes document's version n+1 through the upload route while the test
// hook failed-payment fails the pass that pays n's owed index, and holds the write to the case: the
// route answers 409 EARLIER_VERSION_INDEX_OWED with Retry-After: 1, and the write leaves no version
// n+1, no row and no event. It requires the premise that the hook failed the payment: the server's
// error line reporting the failed payment.
func requireOwedRoutesRefused(t *testing.T, outcome *owedRoutesOutcome, process *dispatchProcess, database *store.Store, document owedRoutesDocument) {
	t.Helper()
	path := "/api/v1/issues/" + document.issue + "/artifacts"
	body := owedRoutesUploadBody(t, process, document.issue, owedRoutesNextMarkdown(document))
	before := owedRoutesState(t, database, document)
	answer, _ := owedRoutesSend(t, process, document.route, path, body)
	after := owedRoutesState(t, database, document)
	if lines := process.logLines(owedRoutesUnpaid, "artifact="+document.id+" ", "version="+strconv.Itoa(owedRoutesN)+" "); len(lines) == 0 {
		t.Fatalf("%s: the server logged no %q line for version %d of the document: the test hook failed no payment, and the case proves nothing:\n%s",
			document.route, owedRoutesUnpaid, owedRoutesN, process.Output.String())
	}

	outcome.observe(t, answer.status == http.StatusConflict && answer.code() == "EARLIER_VERSION_INDEX_OWED" && answer.header.Get("Retry-After") == "1",
		"%s, the refusal: the upload route answered %d %s with Retry-After %q, want 409 EARLIER_VERSION_INDEX_OWED with Retry-After \"1\"",
		document.route, answer.status, answer.code(), answer.header.Get("Retry-After"))
	outcome.observe(t, after.latest == owedRoutesN,
		"%s, no version n+1: the document's latest version is %d, want %d", document.route, after.latest, owedRoutesN)
	outcome.observe(t, after.versions == before.versions && after.rows == before.rows,
		"%s, no row: the document holds %d versions and block-index rows %s after the write, where it held %d and %s before it",
		document.route, after.versions, after.rows, before.versions, before.rows)
	outcome.observe(t, after.events == before.events,
		"%s, no event: the document's issue %s holds %d events after the write, where it held %d before it", document.route, document.issue, after.events, before.events)
}

// armOwedRoutesFault arms fault for document on process (docs.ArmOwedVersionFaultForTest, through
// PUT /api/v1/artifacts/{id}/_test/owed-version-faults/{fault}), and fails the test unless the
// process armed it.
func armOwedRoutesFault(t *testing.T, process *dispatchProcess, document owedRoutesDocument, fault docs.OwedVersionFault) {
	t.Helper()
	path := "/api/v1/artifacts/" + document.id + "/_test/owed-version-faults/" + string(fault)
	if answer := process.send(t, http.MethodPut, path, "", asUser(dispatchTestLogin)); answer.status != http.StatusNoContent {
		t.Fatalf("PUT %s answers %s, want 204: the case needs the test hook %s", path, answer, fault)
	}
	t.Logf("%s: armed the test hook %s", document.route, fault)
}

// owedRoutesSend posts body to path as the test's login, through the route the case calls route,
// and answers the answer and how many lines the server's output held as the request was sent. It
// waits for the server's access-log line of the request (accesslog.Message), which the server
// writes once the route's handler has returned, so every line the handler logged stands in the
// output when it returns, and it logs the answer.
func owedRoutesSend(t *testing.T, process *dispatchProcess, route, path, body string) (httpAnswer, int) {
	t.Helper()
	served := []string{`msg="` + accesslog.Message + `"`, "method=" + http.MethodPost + " ", "path=" + path + " "}
	before := len(process.logLines(served...))
	sent := strings.Count(process.Output.String(), "\n")
	answer := process.send(t, http.MethodPost, path, body, asUser(dispatchTestLogin))
	testwait.Until(t, fmt.Sprintf("%s: the server to log the end of POST %s", route, path), func() (int, bool) {
		logged := len(process.logLines(served...))
		return logged, logged > before
	})
	t.Logf("%s: POST %s answered status %d, code %q, Retry-After %q", route, path, answer.status, answer.code(), answer.header.Get("Retry-After"))
	return answer, sent
}

// uploadOwedRoutesVersion uploads content as the issue's document owedRoutesName and answers the
// document's id and the number of the version the upload wrote.
func uploadOwedRoutesVersion(t *testing.T, process *dispatchProcess, issue, content string) (string, int) {
	t.Helper()
	answer := process.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", owedRoutesUploadBody(t, process, issue, content), asUser(dispatchTestLogin))
	if answer.status != http.StatusCreated {
		t.Fatalf("upload %s to %s: %s", owedRoutesName, issue, answer)
	}
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if err := json.Unmarshal(answer.body, &uploaded); err != nil || uploaded.Artifact.ID == "" || uploaded.Version.Number == 0 {
		t.Fatalf("read the document and the version an upload wrote: %v: %s", err, answer)
	}
	return uploaded.Artifact.ID, uploaded.Version.Number
}

// owedRoutesUploadBody is the body of an upload of content as the issue's document
// owedRoutesName, naming the token of the version it replaces where the document has one
// (uploadBase).
func owedRoutesUploadBody(t *testing.T, process *dispatchProcess, issue, content string) string {
	t.Helper()
	body := map[string]any{"name": owedRoutesName, "content": content}
	if base := process.uploadBase(t, "/api/v1/issues/"+issue+"/artifacts", owedRoutesName); base != nil {
		body["precondition"] = base
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the upload of %s: %v", owedRoutesName, err)
	}
	return string(encoded)
}

// owedRoutesNextMarkdown is version n+1 as the upload route writes it: version n with its first
// paragraph edited, as the edit route's write of it edits it.
func owedRoutesNextMarkdown(document owedRoutesDocument) string {
	return strings.Replace(document.nMarkdown, owedRoutesFirst, owedRoutesEdited, 1)
}

// owedRoutesIndexedVersion is the version the document's block index stands at, "null" while it is
// owed (document_block_versions).
func owedRoutesIndexedVersion(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	var version *int
	if err := database.Pool.QueryRow(context.Background(),
		`select version from document_block_versions where artifact_id = $1::uuid`, artifactID).Scan(&version); err != nil {
		t.Fatalf("read the block index of %s: %v", artifactID, err)
	}
	if version == nil {
		return "null"
	}
	return strconv.Itoa(*version)
}

// owedRoutesLatestVersion is the latest version number stored for artifactID, 0 when none is.
func owedRoutesLatestVersion(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var latest int
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(max(number), 0) from artifact_versions where artifact_id = $1::uuid`, artifactID).Scan(&latest); err != nil {
		t.Fatalf("read the latest version of %s: %v", artifactID, err)
	}
	return latest
}

// owedRoutesIndexedVersions is every version document_indexed_versions holds of the document, in
// order.
func owedRoutesIndexedVersions(t *testing.T, database *store.Store, artifactID string) []int64 {
	t.Helper()
	var versions []int64
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(version order by version), '{}') from document_indexed_versions where artifact_id = $1::uuid
	`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("read the indexed versions of %s: %v", artifactID, err)
	}
	return versions
}

// owedRoutesMentionRows is the created_version of each block_refs row of the document that mentions
// the issue mentioned, in block order.
func owedRoutesMentionRows(t *testing.T, database *store.Store, document owedRoutesDocument, mentioned string) []int64 {
	t.Helper()
	var rows []int64
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(created_version order by block_id), '{}') from block_refs
		where artifact_id = $1::uuid and kind = 'mentions' and to_id = $2
	`, document.id, mentioned).Scan(&rows); err != nil {
		t.Fatalf("read the block_refs rows of %s's mention of %s: %v", document.id, mentioned, err)
	}
	return rows
}

// owedRoutesDocumentState is what the case reads of a document around a write: how many versions
// it holds and its latest one's number, the md5 of every block-index row it holds (document_blocks,
// block_refs, document_block_texts, document_indexed_versions and document_block_versions), each
// whole, in key order, and how many events its issue holds.
type owedRoutesDocumentState struct {
	versions, latest int
	rows             string
	events           int
}

// owedRoutesState reads owedRoutesDocumentState of document in one statement.
func owedRoutesState(t *testing.T, database *store.Store, document owedRoutesDocument) owedRoutesDocumentState {
	t.Helper()
	var state owedRoutesDocumentState
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions where artifact_id = $1::uuid),
		       (select coalesce(max(number), 0) from artifact_versions where artifact_id = $1::uuid),
		       md5(coalesce((select string_agg(to_jsonb(d)::text, '|' order by d.block_id)
		                     from document_blocks d where d.artifact_id = $1::uuid), '') || '#' ||
		           coalesce((select string_agg(to_jsonb(r)::text, '|' order by r.block_id, r.kind, r.to_kind, r.to_id)
		                     from block_refs r where r.artifact_id = $1::uuid), '') || '#' ||
		           coalesce((select string_agg(to_jsonb(x)::text, '|' order by x.block_id, x.version)
		                     from document_block_texts x where x.artifact_id = $1::uuid), '') || '#' ||
		           coalesce((select string_agg(v.version::text, ',' order by v.version)
		                     from document_indexed_versions v where v.artifact_id = $1::uuid), '') || '#' ||
		           coalesce((select b.version::text from document_block_versions b where b.artifact_id = $1::uuid), 'null')),
		       (select count(*) from events where issue_key = $2)
	`, document.id, document.issue).Scan(&state.versions, &state.latest, &state.rows, &state.events); err != nil {
		t.Fatalf("read the versions, block-index rows and events of %s: %v", document.id, err)
	}
	return state
}

// owedRoutesLineAt is the number, from 0, of the first line of the process's output holding all of
// parts, and -1 where none does.
func owedRoutesLineAt(process *dispatchProcess, parts ...string) int {
	number := 0
	for line := range strings.Lines(process.Output.String()) {
		if holdsAll(line, parts...) {
			return number
		}
		number++
	}
	return -1
}

// requireOwedRoutesHold fails the test with each finding of an arm that must pass.
func requireOwedRoutesHold(t *testing.T, outcome owedRoutesOutcome) {
	t.Helper()
	for _, finding := range outcome.findings {
		t.Errorf("%s", finding)
	}
}

// requireOwedRoutesFinding fails the test unless a control arm failed the case as it must (how), by
// a finding matches holds, and logs each finding it made.
func requireOwedRoutesFinding(t *testing.T, outcome owedRoutesOutcome, how string, matches func(string) bool) {
	t.Helper()
	for _, finding := range outcome.findings {
		t.Logf("the control's finding: %s", finding)
	}
	if !slices.ContainsFunc(outcome.findings, matches) {
		t.Errorf("the control passed where the case must fail %s; its findings: %q", how, outcome.findings)
	}
}
