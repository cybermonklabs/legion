//go:build !race

package api

//ci:reads packages/contracts/fixtures/hash-gate/* TestHashGateEmitsDigestAndDropsSyntheticCarries

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The hash gate (R14, root R28): on a converted query document a document write commits in its
// batched window, appends artifact.version with digest_owed true and writes no carried approval;
// the fill after the COMMIT records the version's record digest and appends one artifact.digest
// saying whether the approval stands (ApprovalStand.Approves); and a person's review of a version
// whose digest is owed fills it first, so the review pins the record's digest.

// hashGateSpec is the spec of the issue the hash gate's test writes: a criterion, a requirement,
// and a paragraph and a decision the spec query does not take.
const hashGateSpec = ":::criterion{#k1}\nI want the urgent list.\n:::\n\n" +
	":::requirement{#r1}\nAn urgent ask comes first.\n:::\n\n" +
	"A paragraph the spec query does not take.\n\n" +
	":::decision{#d1}\nWe ship on Friday.\n:::\n"

// hashGateChecks is the Verification document of the hash gate's issue: twoChecks with its
// pre-merge check under an id of its own, c1, since the spec's criterion holds k1 and no write of
// one document of an issue room takes an id another holds (R13 of the issue-tree spec).
const hashGateChecks = ":::check{#c1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k2 when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n"

// hashGateAsk is the ask block the test's spec takes through the edits route.
const hashGateAsk = ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Matches the platform\n- gRPC: Adds streaming\n:::\n"

// hashGateRig is a server on a traced pool holding one converted issue whose spec a person has
// approved, whose writes the test measures.
type hashGateRig struct {
	handler      http.Handler
	database     *store.Store
	service      *docs.Service
	tracer       *storetest.XidTracer
	issue        model.Issue
	spec         string
	verification string
	words        string
	counter      int
}

func newHashGateRig(t *testing.T) *hashGateRig {
	t.Helper()
	tracer := storetest.NewXidTracer()
	handler, database, deps := newTestServer(t, testServerOptions{tracer: tracer, settle: time.Hour, browserPeers: true})
	createRoomProject(t, handler, "HASH")
	issue, tree := createRoomIssue(t, handler, database, "HASH", "A converted issue under the hash gate", hashGateSpec, "")
	if tree == "" {
		t.Fatalf("issue %s holds no tree, want it born converted", issue.Key)
	}
	rig := &hashGateRig{handler: handler, database: database, service: deps.Docs.(*docs.Service), tracer: tracer, issue: issue,
		spec: issue.PrimaryArtifactID, words: "A paragraph the spec query does not take."}
	settleIssue(t, rig.service, issue.Key)
	awaitSettled(t, database, rig.spec)
	if edited := editDocument(t, handler, rig.spec, insertAtEnd(hashGateAsk)); edited.Code != http.StatusOK {
		t.Fatalf("add the ask block to the spec: status=%d body=%s", edited.Code, edited.Body.String())
	}
	settleIssue(t, rig.service, issue.Key)
	awaitSettled(t, database, rig.spec)
	uploaded := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", hashGateChecks)
	rig.verification = uploaded.Artifact.ID
	settleIssue(t, rig.service, issue.Key)
	awaitSettled(t, database, rig.verification)
	return rig
}

// measureHashGateWrite runs request under a marked context and holds every transaction it ran to
// storetest.XidBatchedWindow, the write's own and the fill's after it.
func (r *hashGateRig) measureHashGateWrite(t *testing.T, want int, request func(http.Handler) *httptest.ResponseRecorder) {
	t.Helper()
	fixture := xidFixture{handler: r.handler, database: r.database, tracer: r.tracer}
	fixture.measureBatched(t, want, request)
}

// eventsOf reads the events of eventType whose payload names the document artifactID, oldest first.
func (r *hashGateRig) eventsOf(t *testing.T, eventType, artifactID string) []hashGateEvent {
	t.Helper()
	return loggedEvents(t, r.database, eventType, artifactID)
}

// versionEventOf is the artifact.version of version number of the document artifactID, and the
// artifact.digest events that name that version.
func (r *hashGateRig) versionEventOf(t *testing.T, artifactID string, number int) (version *hashGateEvent, digests []hashGateEvent) {
	t.Helper()
	for _, held := range r.eventsOf(t, "artifact.version", artifactID) {
		fields, _ := held.payload["version"].(map[string]any)
		if got, _ := fields["number"].(float64); int(got) == number {
			version = &held
		}
	}
	for _, held := range r.eventsOf(t, "artifact.digest", artifactID) {
		if got, _ := held.payload["version"].(float64); int(got) == number {
			digests = append(digests, held)
		}
	}
	return version, digests
}

// markdownDigest is the sha256 of version number of the document artifactID as stored.
func (r *hashGateRig) markdownDigest(t *testing.T, artifactID string, number int) string {
	t.Helper()
	sum := sha256.Sum256([]byte(versionMarkdownAt(t, r.database, artifactID, number)))
	return hex.EncodeToString(sum[:])
}

func (r *hashGateRig) approvalOf(t *testing.T, artifactID string) hashGateApproval {
	t.Helper()
	return artifactDigestApproval(t, r.handler, artifactID)
}

// requireNoDigestOwedMember fails, naming what, unless the approval GET /api/v1/artifacts/{id}
// answers of the document artifactID holds no digest_owed member at all: neither a value nor null.
func (r *hashGateRig) requireNoDigestOwedMember(t *testing.T, what, artifactID string) {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodGet, "/api/v1/artifacts/"+artifactID, nil, "alice")
	succeeded(t, "the artifact read of "+artifactID, response)
	approval, _ := decodeBody[map[string]any](t, response)["approval"].(map[string]any)
	if approval == nil {
		t.Fatalf("%s: the artifact read of %s answers no approval", what, artifactID)
	}
	if value, present := approval["digest_owed"]; present {
		t.Errorf("%s holds the member digest_owed %v at %s@v%v, want it absent", what, value, refKeyOf(t, r.database, artifactID), approval["latest_version"])
	}
}

// newestApproval is the newest review of the document artifactID, which must be an approval: the
// review whose version and pin an artifact.digest appended now names (approved_version,
// approved_sha256).
func (r *hashGateRig) newestApproval(t *testing.T, artifactID string) model.ArtifactReview {
	t.Helper()
	reviews := listReviews(t, r.handler, artifactID)
	if len(reviews) == 0 || reviews[0].State != "approved" {
		t.Fatalf("the reviews of %s read %s, want an approval newest", artifactID, reviewsRead(reviews))
	}
	return reviews[0]
}

// counts is how many artifact.approved events, artifact.digest events and reviews the document
// artifactID holds.
func (r *hashGateRig) counts(t *testing.T, artifactID string) (approved, digests, reviews int) {
	t.Helper()
	return len(r.eventsOf(t, "artifact.approved", artifactID)), len(r.eventsOf(t, "artifact.digest", artifactID)), len(listReviews(t, r.handler, artifactID))
}

// requireDigestEvent fails, naming what and the document by its ref_key, unless the version number
// of the document artifactID holds exactly one artifact.digest, after the version's
// artifact.version, whose members are the ones the fill writes: the record's digest, which is no
// stored markdown's, whether the approval of approved stands, and the version and the digest that
// approval stands on.
func (r *hashGateRig) requireDigestEvent(t *testing.T, what, artifactID string, number int, approved model.ArtifactReview, wantCurrent bool) {
	t.Helper()
	ref := refKeyOf(t, r.database, artifactID)
	version, digests := r.versionEventOf(t, artifactID, number)
	if version == nil {
		t.Fatalf("%s: no artifact.version for %s@v%d", what, ref, number)
	}
	if len(digests) != 1 {
		t.Fatalf("%s: no artifact.digest for %s@v%d after its fill: %d events, want exactly one", what, ref, number, len(digests))
	}
	event := digests[0]
	record := versionDigestOf(t, r.database, artifactID, number)
	if event.id <= version.id {
		t.Errorf("%s: the artifact.digest of %s@v%d (event %d) comes before its artifact.version (event %d)", what, ref, number, event.id, version.id)
	}
	if record == r.markdownDigest(t, artifactID, number) {
		t.Errorf("%s: %s@v%d answers the digest of its stored markdown, %s, after its fill, want its record's", what, ref, number, record)
	}
	if got, _ := event.payload["content_sha256"].(string); got != record {
		t.Errorf("%s: the artifact.digest of %s@v%d carries content_sha256 %q, want the record's %s", what, ref, number, got, record)
	}
	if got, present := event.payload["approval_current"].(bool); !present || got != wantCurrent {
		t.Errorf("%s: the artifact.digest of %s@v%d carries approval_current %v, want %t", what, ref, number, event.payload["approval_current"], wantCurrent)
	}
	if got, _ := event.payload["approved_version"].(float64); int(got) != approved.Version {
		t.Errorf("%s: the artifact.digest of %s@v%d carries approved_version %v, want %d", what, ref, number, event.payload["approved_version"], approved.Version)
	}
	if got, _ := event.payload["approved_sha256"].(string); approved.ContentSHA256 == nil || got != *approved.ContentSHA256 {
		t.Errorf("%s: the artifact.digest of %s@v%d carries approved_sha256 %q, want the approval's %s", what, ref, number, got, valueOrNone(approved.ContentSHA256))
	}
	if got, _ := event.payload["name"].(string); got == "" {
		t.Errorf("%s: the artifact.digest of %s@v%d names no document", what, ref, number)
	}
	if got, _ := event.payload["artifact_id"].(string); got != artifactID {
		t.Errorf("%s: the artifact.digest of %s@v%d names the document %q, want %s", what, ref, number, got, artifactID)
	}
}

// requireWriteUnderApproval has alice approve the spec's newest version, runs request - a document
// write of status want - under the xid rig, and fails, naming what, unless the write committed in
// storetest.XidBatchedWindow (measure), appended one artifact.version with digest_owed true and
// the stored markdown's digest, wrote no review and no artifact.approved, and the fill appended
// the one artifact.digest of the version (requireDigestEvent). It answers the version written.
func (r *hashGateRig) requireWriteUnderApproval(t *testing.T, what string, want int, wantCurrent bool, request func(http.Handler) *httptest.ResponseRecorder) int {
	t.Helper()
	approved := reviewDocument(t, r.handler, r.spec, "alice", "approved", "")
	approvedBefore, _, reviewsBefore := r.counts(t, r.spec)
	latest := newestVersionOf(t, r.database, r.spec)
	r.measureHashGateWrite(t, want, request)
	number := newestVersionOf(t, r.database, r.spec)
	if number != latest+1 {
		t.Fatalf("%s: the write left version %d of the spec newest, want %d", what, number, latest+1)
	}
	version, _ := r.versionEventOf(t, r.spec, number)
	if version == nil {
		t.Fatalf("%s: no artifact.version for %s@v%d", what, r.spec, number)
	}
	if owed, _ := version.payload["digest_owed"].(bool); !owed {
		t.Errorf("%s: the artifact.version of %s@v%d carries digest_owed %v, want true", what, r.spec, number, version.payload["digest_owed"])
	}
	if got, _ := version.payload["content_sha256"].(string); got != r.markdownDigest(t, r.spec, number) {
		t.Errorf("%s: the artifact.version of %s@v%d carries content_sha256 %q, want the sha256 of its stored markdown, %s", what, r.spec, number, got, r.markdownDigest(t, r.spec, number))
	}
	approvedAfter, _, reviewsAfter := r.counts(t, r.spec)
	if approvedAfter != approvedBefore || reviewsAfter != reviewsBefore {
		t.Errorf("%s: the write left %d artifact.approved events and %d reviews of %s, want the %d and %d before it: it wrote a synthetic carried approval to %s@v%d",
			what, approvedAfter, reviewsAfter, r.spec, approvedBefore, reviewsBefore, refKeyOf(t, r.database, r.spec), number)
	}
	r.requireDigestEvent(t, what, r.spec, number, approved, wantCurrent)
	read := r.approvalOf(t, r.spec)
	if read.Approval == nil || read.Approval.DigestOwed == nil || *read.Approval.DigestOwed || read.Approval.CurrentSHA256 == nil ||
		*read.Approval.CurrentSHA256 != versionDigestOf(t, r.database, r.spec, number) {
		t.Errorf("%s: GET /api/v1/artifacts/%s answers %s after the fill, want digest_owed false and current_sha256 the record's digest of version %d", what, r.spec, approvalText(read), number)
	}
	if wantCurrent && (read.Approval == nil || read.Approval.State != "approved" ||
		read.Approval.Version == nil || *read.Approval.Version != approved.Version || approved.Version >= read.Approval.LatestVersion) {
		t.Errorf("%s: approval %s must stand at reviewed version %d, before latest version %d", what, approvalText(read), approved.Version, number)
	}
	return number
}

// compareHashGateFixture checks the JSON members shared with Legion. The fixtures use stable
// sample IDs, digests and version numbers; substitutions bind those examples to this write.
// Other response members, such as authors and timestamps, are not part of this comparison. read
// names the document and the version the JSON is of, `<ref_key>@v<n>`, which a failure prints.
func compareHashGateFixture(t *testing.T, name, read string, got map[string]any, bind map[any]any) {
	t.Helper()
	raw, err := os.ReadFile("../../../../contracts/fixtures/hash-gate/" + name)
	if err != nil {
		t.Fatalf("read hash gate fixture %s: %v", name, err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("decode hash gate fixture %s: %v", name, err)
	}
	var compare func(string, map[string]any, map[string]any)
	compare = func(path string, want, got map[string]any) {
		for key, example := range want {
			actual, present := got[key]
			field := path + "." + key
			if !present {
				t.Errorf("%s is absent from Dispatch JSON for %s", field, read)
				continue
			}
			if nested, ok := example.(map[string]any); ok {
				if object, ok := actual.(map[string]any); ok {
					compare(field, nested, object)
				} else {
					t.Errorf("%s = %v, want a JSON object, for %s", field, actual, read)
				}
				continue
			}
			if value, ok := bind[example]; ok {
				example = value
			}
			if !reflect.DeepEqual(actual, example) {
				t.Errorf("%s = %v, want %v, for %s", field, actual, example, read)
			}
		}
	}
	compare(name, want, got)
}

// hashGateSampleArtifact is the document id the hash-gate fixtures write, which each comparison
// binds to the spec (compareHashGateFixture).
const hashGateSampleArtifact = "00000000-0000-4000-8000-000000000001"

func (r *hashGateRig) requireWireFixtures(t *testing.T, number int) {
	t.Helper()
	bind := map[any]any{
		hashGateSampleArtifact:  r.spec,
		strings.Repeat("a", 64): versionDigestOf(t, r.database, r.spec, number),
		strings.Repeat("b", 64): r.markdownDigest(t, r.spec, number),
		float64(1):              float64(number - 1),
		float64(2):              float64(number),
	}
	read := fmt.Sprintf("%s@v%d", refKeyOf(t, r.database, r.spec), number)
	response := dispatchRequest(t, r.handler, http.MethodGet, "/api/v1/artifacts/"+r.spec, nil, "alice")
	succeeded(t, "read artifact for the hash gate fixture", response)
	artifact := decodeBody[map[string]any](t, response)
	compareHashGateFixture(t, "artifact.json", read, artifact, bind)
	version, digests := r.versionEventOf(t, r.spec, number)
	if version == nil || len(digests) != 1 {
		t.Fatalf("version %d has artifact.version %v and %d artifact.digest events; want one of each", number, version, len(digests))
	}
	compareHashGateFixture(t, "artifact-version.json", read, map[string]any{"type": "artifact.version", "payload": version.payload}, bind)
	compareHashGateFixture(t, "artifact-digest.json", read, map[string]any{"type": "artifact.digest", "payload": digests[0].payload}, bind)
}

// requireOwedFixture holds the fill of a prose edit's version (versionFillPause) under the
// approval that stands, and compares the artifact read Dispatch answers while that version's
// digest is owed with artifact-owed.json, overwriting no member of the read: current_sha256 null,
// digest_owed true, and the approval approved, since it pins the digest of the newest version
// whose digest is known. The fixture's content_sha256 binds to the digest the approval pins, its
// version 1 to the version approved and its latest_version 2 to the owed version. It then lets the
// fill go and takes the edit's answer.
func (r *hashGateRig) requireOwedFixture(t *testing.T) {
	t.Helper()
	defer r.service.HoldFills(nil)
	approved := r.newestApproval(t, r.spec)
	if approved.ContentSHA256 == nil {
		t.Fatalf("the approval of %s@v%d pins no digest", refKeyOf(t, r.database, r.spec), approved.Version)
	}
	hold := versionFillPause(t, r.service, r.issue.Key)
	from, to := r.nextWords()
	done := versionFillEdit(t, r.handler, r.spec, from, to)
	testwait.Receive(t, "the fill of the edit's version", hold.held)
	number := newestVersionOf(t, r.database, r.spec)
	if row := versionFillRowOf(t, r.database, r.spec, number); !row.owed || row.digest != nil {
		t.Fatalf("version %d of the spec holds digest_owed %t and record %s while its fill is held, want it owed", number, row.owed, valueOrNone(row.digest))
	}
	response := dispatchRequest(t, r.handler, http.MethodGet, "/api/v1/artifacts/"+r.spec, nil, "alice")
	succeeded(t, "the artifact read while the digest is owed", response)
	read := fmt.Sprintf("%s@v%d", refKeyOf(t, r.database, r.spec), number)
	// The read as Dispatch wrote it, the fixture's members among the others, for a reader of the
	// run to set beside artifact-owed.json.
	written := decodeBody[struct {
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Approval json.RawMessage `json:"approval"`
	}](t, response)
	t.Logf("the artifact read of %s while its digest is owed answers id %s, name %s and the approval %s (alice approved version %d, pinning %s)",
		read, written.ID, written.Name, written.Approval, approved.Version, *approved.ContentSHA256)
	compareHashGateFixture(t, "artifact-owed.json", read, decodeBody[map[string]any](t, response), map[any]any{
		hashGateSampleArtifact:  r.spec,
		strings.Repeat("b", 64): *approved.ContentSHA256,
		float64(1):              float64(approved.Version),
		float64(2):              float64(number),
	})
	hold.release()
	if edited := testwait.Receive(t, "the edit's answer", done); edited.Code != http.StatusOK {
		t.Fatalf("the held edit answered %d: %s", edited.Code, edited.Body.String())
	}
}

// requireOwedRead fails, naming what, unless the approval the artifact read answers of the spec,
// while version number's digest is owed, holds digest_owed true, the member current_sha256 as
// null, and the state want: the verdict on the newest version whose digest is known.
func (r *hashGateRig) requireOwedRead(t *testing.T, what string, number int, want string) {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodGet, "/api/v1/artifacts/"+r.spec, nil, "alice")
	succeeded(t, "the artifact read of "+r.spec, response)
	approval, _ := decodeBody[map[string]any](t, response)["approval"].(map[string]any)
	current, present := approval["current_sha256"]
	if approval["digest_owed"] != true || !present || current != nil || approval["state"] != want {
		t.Errorf("%s: GET /api/v1/artifacts/%s answers the approval %v while version %d's digest is owed, want digest_owed true, current_sha256 null and state %s",
			what, r.spec, approval, number, want)
	}
}

// edit is the request of the edits route that applies ops to the spec.
func (r *hashGateRig) edit(t *testing.T, ops ...map[string]any) func(http.Handler) *httptest.ResponseRecorder {
	return func(h http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, h, http.MethodPost, "/api/v1/artifacts/"+r.spec+"/edits", map[string]any{"ops": ops, "summary": "edit"}, "alice")
	}
}

func replaceOpOf(find, with string) map[string]any {
	return map[string]any{"op": "replace", "find": find, "with": with}
}

// nextWords is words the paragraph of the spec has not held yet, so each edit changes the spec.
func (r *hashGateRig) nextWords() (from, to string) {
	r.counter++
	from, to = r.words, fmt.Sprintf("A paragraph the spec query does not take, as edited %d times.", r.counter)
	r.words = to
	return from, to
}

// TestHashGateEmitsDigestAndDropsSyntheticCarries drives Dispatch's side of R14's hash gate on a
// converted issue (root R28, c-hash-gate). A prose edit, an ask-attribute rewrite, a reading and a
// restore of the approved text each commit in storetest.XidBatchedWindow (2 statements), emit
// artifact.version with digest_owed true and zero artifact.approved, and then artifact.digest from
// the fill with approval_current true. One write that adds a criterion and changes an ask attribute
// emits zero artifact.approved and artifact.digest with approval_current false. POST /reviews on a
// version whose digest is owed fills that digest before it records, so the review pins the record's
// digest, and the fill's artifact.digest comes before the review's artifact.approved or
// artifact.changes_requested. Recording a result on an approved Verification document leaves its
// approval current with zero carried review. GET /api/v1/artifacts/{id} (the artifact-read)
// answers current_sha256 and digest_owed beside content_sha256; a non-query document and an
// unconverted issue's query document omit digest_owed. While a version's digest is owed, the
// artifact-read answers current_sha256 null and digest_owed true, as artifact-owed.json holds, with
// the verdict on the newest version whose digest is known: approved where the approval pins its
// digest, stale where it pins none that matches. No route decides on that verdict: an approval
// request made while a version that moved a requirement owes its digest asks the person, and a
// plan review made while a plan version owes its digest fills it first, so the review pins the
// record's digest and the approval it records stands. An agent's credential - the deployment's
// shared token acting for a session, or a person's token without the person or the approve scope -
// is refused a review of the gated spec on both review routes with 403 OAUTH_SCOPE_REQUIRED, and
// the session's plan review of it with 409 NOT_PLAN_DOCUMENT, and writes no review, so the next
// fill's artifact.digest still judges the person's stale approval and reads approval_current false:
// approval_current stands only on a person's review, made with the person and approve scopes, or
// on Dispatch's carry of one.
func TestHashGateEmitsDigestAndDropsSyntheticCarries(t *testing.T) {
	// Not parallel: the xid rig measures only in a test that runs alone in the process.
	rig := newHashGateRig(t)

	t.Run("a prose edit", func(t *testing.T) {
		from, to := rig.nextWords()
		number := rig.requireWriteUnderApproval(t, "a prose edit", http.StatusOK, true, rig.edit(t, replaceOpOf(from, to)))
		rig.requireWireFixtures(t, number)
		rig.requireOwedFixture(t)
	})
	t.Run("artifact-read answers current_sha256 and digest_owed beside content_sha256", func(t *testing.T) {
		ref, number := refKeyOf(t, rig.database, rig.spec), newestVersionOf(t, rig.database, rig.spec)
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/artifacts/"+rig.spec, nil, "alice")
		succeeded(t, "the artifact read of "+ref, response)
		approval, _ := decodeBody[map[string]any](t, response)["approval"].(map[string]any)
		if approval == nil {
			t.Fatalf("the artifact-read of %s@v%d answers no approval", ref, number)
		}
		for _, member := range []string{"content_sha256", "current_sha256", "digest_owed"} {
			if _, present := approval[member]; !present {
				t.Errorf("the artifact-read of %s@v%d: approval.%s is absent from Dispatch JSON", ref, number, member)
			}
		}
		if got, _ := approval["current_sha256"].(string); got != versionDigestOf(t, rig.database, rig.spec, number) {
			t.Errorf("the artifact-read of %s@v%d: approval.current_sha256 is %v, want the record's digest %s", ref, number, approval["current_sha256"], versionDigestOf(t, rig.database, rig.spec, number))
		}
		if owed, present := approval["digest_owed"].(bool); !present || owed {
			t.Errorf("the artifact-read of %s@v%d: approval.digest_owed is %v, want false once the fill has run", ref, number, approval["digest_owed"])
		}
		if got, _ := approval["content_sha256"].(string); got == "" {
			t.Errorf("the artifact-read of %s@v%d: approval.content_sha256 is %v, want the digest the approval pins", ref, number, approval["content_sha256"])
		}
	})
	t.Run("an ask-attribute rewrite", func(t *testing.T) {
		latest := newestVersionOf(t, rig.database, rig.spec)
		text := versionMarkdown(t, rig.handler, rig.spec, latest)
		rewritten := replacedOnce(t, text, `#a1 urgency="med"`, `#a1 urgency="high"`)
		base := uploadBase(t, rig.handler, rig.spec)
		rig.requireWriteUnderApproval(t, "an ask-attribute rewrite", http.StatusCreated, true, func(h http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, h, http.MethodPost, "/api/v1/issues/"+rig.issue.Key+"/artifacts",
				map[string]any{"name": "spec.md", "content": rewritten, "precondition": base}, "alice")
		})
	})
	t.Run("a reading", func(t *testing.T) {
		rig.requireWriteUnderApproval(t, "a reading", http.StatusOK, true,
			rig.edit(t, replaceOpOf("We ship on Friday.",
				"::::decision{#d1}\nWe ship on Friday.\n\n:::reading{#d1-r1}\nThe agent reads it as Friday.\n:::\n::::")))
	})
	t.Run("a restore of the approved text", func(t *testing.T) {
		approved := reviewDocument(t, rig.handler, rig.spec, "alice", "approved", "")
		text := versionMarkdown(t, rig.handler, rig.spec, approved.Version)
		// A write that moves the record leaves the approval stale; the restore then returns the
		// approved text, and the approval stands again by its digest alone.
		if moved := rig.edit(t, replaceOpOf("An urgent ask comes first.", "An urgent ask comes second."))(rig.handler); moved.Code != http.StatusOK {
			t.Fatalf("move the requirement: status=%d body=%s", moved.Code, moved.Body.String())
		}
		stale := newestVersionOf(t, rig.database, rig.spec)
		_, digests := rig.versionEventOf(t, rig.spec, stale)
		if len(digests) != 1 || digests[0].payload["approval_current"] != false {
			t.Fatalf("a restore of the approved text: the write that moved the requirement gave version %d the digest events %+v, want one with approval_current false", stale, digests)
		}
		// The move's artifact.digest carries each of its members, as every artifact.digest does.
		rig.requireDigestEvent(t, "a restore of the approved text: the write that moved the requirement", rig.spec, stale, approved, false)
		request := requestApproval(t, rig.handler, rig.spec)
		base := uploadBase(t, rig.handler, rig.spec)
		approvedBefore, _, reviewsBefore := rig.counts(t, rig.spec)
		rig.measureHashGateWrite(t, http.StatusCreated, func(h http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, h, http.MethodPost, "/api/v1/issues/"+rig.issue.Key+"/artifacts",
				map[string]any{"name": documentName(t, rig.database, rig.spec), "content": text, "precondition": base}, "alice")
		})
		restored := newestVersionOf(t, rig.database, rig.spec)
		if restored != stale+1 {
			t.Fatalf("a restore of the approved text: the upload left version %d newest, want %d", restored, stale+1)
		}
		version, _ := rig.versionEventOf(t, rig.spec, restored)
		if version == nil || version.payload["digest_owed"] != true {
			t.Errorf("a restore of the approved text: the artifact.version of %s@v%d is %+v, want digest_owed true", rig.spec, restored, version)
		}
		if approvedAfter, _, reviewsAfter := rig.counts(t, rig.spec); approvedAfter != approvedBefore || reviewsAfter != reviewsBefore {
			t.Errorf("a restore of the approved text: the write left %d artifact.approved events and %d reviews, want the %d and %d before it: it wrote a synthetic carried approval to %s@v%d",
				approvedAfter, reviewsAfter, approvedBefore, reviewsBefore, refKeyOf(t, rig.database, rig.spec), restored)
		}
		rig.requireDigestEvent(t, "a restore of the approved text", rig.spec, restored, approved, true)
		closed := readBlockAsk(t, rig.handler, request.ID)
		wantReason := fmt.Sprintf("No longer needed: spec.md version %d matches the standing approval of version %d.", restored, approved.Version)
		if closed.State != "resolved" || closed.Resolution == nil || closed.Resolution.Kind != "retracted" || closed.Resolution.Reason != wantReason {
			t.Errorf("the restore left the approval request %q with resolution %+v, want retracted with reason %q", closed.State, closed.Resolution, wantReason)
		}
		if counts := askEventCounts(t, rig.handler, rig.issue.Key, request.ID); counts["ask.resolved"] != 1 || counts["artifact.approved"] != 0 {
			t.Errorf("the restore's request events are %v, want one ask.resolved and no synthetic artifact.approved: the restore wrote %s@v%d", counts, refKeyOf(t, rig.database, rig.spec), restored)
		}
	})
	t.Run("a settlement that adds a criterion and changes an ask attribute", func(t *testing.T) {
		approved := reviewDocument(t, rig.handler, rig.spec, "alice", "approved", "")
		approvedBefore, _, reviewsBefore := rig.counts(t, rig.spec)
		latest := newestVersionOf(t, rig.database, rig.spec)
		peer := connectBrowserPeer(t, rig.handler, rig.service, rig.spec)
		defer peer.closeAndWait(t)
		peer.edit(t, func(tree *pmdoc.Node) error {
			criterion, err := pmdoc.Parse(":::criterion{#k2}\nI want the quiet list too.\n:::\n")
			if err != nil {
				return err
			}
			for _, block := range tree.Children {
				if block.Type == "ask" && block.Attrs[pmdoc.BlockIDAttr] == "a1" && block.Attrs["urgency"] != "low" {
					block.Attrs["urgency"] = "low"
					tree.Children = append(tree.Children, criterion.Children...)
					return nil
				}
			}
			return fmt.Errorf("the spec no longer holds ask a1 with an urgency to change")
		})
		peer.barrier(t)
		settleIssue(t, rig.service, rig.issue.Key)
		settled := newestVersionOf(t, rig.database, rig.spec)
		if settled != latest+1 {
			t.Fatalf("the settlement left version %d of the spec newest, want %d", settled, latest+1)
		}
		if version, _ := rig.versionEventOf(t, rig.spec, settled); version == nil || version.payload["digest_owed"] != true {
			t.Errorf("the settlement's artifact.version of %s@v%d is %+v, want digest_owed true", rig.spec, settled, version)
		}
		if approvedAfter, _, reviewsAfter := rig.counts(t, rig.spec); approvedAfter != approvedBefore || reviewsAfter != reviewsBefore {
			t.Errorf("the settlement left %d artifact.approved events and %d reviews, want %d and %d: it wrote a synthetic carried approval to %s@v%d",
				approvedAfter, reviewsAfter, approvedBefore, reviewsBefore, refKeyOf(t, rig.database, rig.spec), settled)
		}
		rig.requireDigestEvent(t, "a settlement that adds a criterion and changes an ask attribute", rig.spec, settled, approved, false)
	})
	t.Run("POST /reviews fills an owed digest before it records", func(t *testing.T) {
		defer rig.service.HoldFills(nil)
		hold := versionFillPause(t, rig.service, rig.issue.Key)
		from, to := rig.nextWords()
		done := versionFillEdit(t, rig.handler, rig.spec, from, to)
		testwait.Receive(t, "the fill of the edit's version", hold.held)
		number := newestVersionOf(t, rig.database, rig.spec)
		markdown := rig.markdownDigest(t, rig.spec, number)
		if row := versionFillRowOf(t, rig.database, rig.spec, number); !row.owed || row.digest != nil {
			t.Fatalf("version %d of the spec holds digest_owed %t and record %s while its fill is held, want it owed", number, row.owed, valueOrNone(row.digest))
		}
		// The approval the settlement's subtest gave pins the record before the settlement added k2,
		// and the settlement's version is the newest whose digest is known, so the owed read
		// answers it stale.
		rig.requireOwedRead(t, "POST /reviews fills an owed digest before it records", number, "stale")
		approvedBefore, _, _ := rig.counts(t, rig.spec)
		// The fill the review runs states its verdict on the approval that stands before it: the
		// settlement's subtest approved the version before the settlement added k2, so that approval
		// does not stand on this version's record.
		prior := rig.newestApproval(t, rig.spec)
		review := reviewDocument(t, rig.handler, rig.spec, "alice", "approved", "")
		record := versionDigestOf(t, rig.database, rig.spec, number)
		if row := versionFillRowOf(t, rig.database, rig.spec, number); row.owed || row.digest == nil || *row.digest != record {
			t.Errorf("version %d of the spec holds digest_owed %t and record %s after the review, want the route to have filled it", number, row.owed, valueOrNone(row.digest))
		}
		switch {
		case review.Version != number:
			t.Errorf("the review records version %d, want %d", review.Version, number)
		case review.ContentSHA256 == nil || *review.ContentSHA256 == markdown:
			t.Errorf("approval of %s@v%d pinned the markdown digest while its digest was owed: the review pins %s, want the record's digest %s", rig.spec, number, valueOrNone(review.ContentSHA256), record)
		case *review.ContentSHA256 != record:
			t.Errorf("the review of %s@v%d pins %s, want the record's digest %s", rig.spec, number, *review.ContentSHA256, record)
		}
		if review.CarriedFromVersion != nil {
			t.Errorf("the review of %s@v%d is carried from version %d, want the person's own", rig.spec, number, *review.CarriedFromVersion)
		}
		approvals := rig.eventsOf(t, "artifact.approved", rig.spec)
		if len(approvals) != approvedBefore+1 {
			t.Errorf("the review left %d artifact.approved events, want the person's one beyond the %d before it (the review of %s@v%d)", len(approvals), approvedBefore, refKeyOf(t, rig.database, rig.spec), number)
		} else if current, _ := approvals[len(approvals)-1].payload["approval_current"].(bool); !current {
			t.Errorf("the artifact.approved of the review carries approval_current %v, want true (the review of %s@v%d)", approvals[len(approvals)-1].payload["approval_current"], refKeyOf(t, rig.database, rig.spec), number)
		}
		hold.release()
		if response := testwait.Receive(t, "the edit's answer", done); response.Code != http.StatusOK {
			t.Fatalf("the held edit answered %d: %s", response.Code, response.Body.String())
		}
		version, digests := rig.versionEventOf(t, rig.spec, number)
		if version == nil || len(digests) != 1 || len(approvals) != approvedBefore+1 {
			t.Fatalf("version %d holds artifact.version %v, %d digests and %d new approvals; want one of each", number, version, len(digests), len(approvals)-approvedBefore)
		}
		if approval := approvals[len(approvals)-1]; version.id >= digests[0].id || digests[0].id >= approval.id {
			t.Errorf("version %d event order: artifact.version %d, artifact.digest %d, artifact.approved %d; want strictly increasing", number, version.id, digests[0].id, approval.id)
		}
		// The fill's artifact.digest carries each of its members, as every artifact.digest does.
		rig.requireDigestEvent(t, "POST /reviews fills an owed digest before it records", rig.spec, number, prior, false)
		read := rig.approvalOf(t, rig.spec)
		if read.Approval == nil || read.Approval.State != "approved" || read.Approval.DigestOwed == nil || *read.Approval.DigestOwed ||
			read.Approval.CurrentSHA256 == nil || *read.Approval.CurrentSHA256 != record {
			t.Errorf("GET /api/v1/artifacts/%s answers %s after the review, want approved with digest_owed false and current_sha256 %s", rig.spec, approvalText(read), record)
		}
	})
	t.Run("POST /reviews fills an owed digest before it records a request for changes", func(t *testing.T) {
		defer rig.service.HoldFills(nil)
		hold := versionFillPause(t, rig.service, rig.issue.Key)
		from, to := rig.nextWords()
		done := versionFillEdit(t, rig.handler, rig.spec, from, to)
		testwait.Receive(t, "the fill of the edit's version", hold.held)
		number := newestVersionOf(t, rig.database, rig.spec)
		if row := versionFillRowOf(t, rig.database, rig.spec, number); !row.owed || row.digest != nil {
			t.Fatalf("version %d of the spec holds digest_owed %t and record %s while its fill is held, want it owed", number, row.owed, valueOrNone(row.digest))
		}
		requestsBefore := len(rig.eventsOf(t, "artifact.changes_requested", rig.spec))
		// The approval the subtest before gave stands on this version's record, since the edit
		// changed only a paragraph the spec query does not take.
		prior := rig.newestApproval(t, rig.spec)
		review := reviewDocument(t, rig.handler, rig.spec, "alice", "changes_requested", "The paragraph needs another pass.")
		record := versionDigestOf(t, rig.database, rig.spec, number)
		if row := versionFillRowOf(t, rig.database, rig.spec, number); row.owed || row.digest == nil || *row.digest != record {
			t.Errorf("version %d of the spec holds digest_owed %t and record %s after the request for changes, want the route to have filled it", number, row.owed, valueOrNone(row.digest))
		}
		if review.Version != number || review.State != "changes_requested" {
			t.Errorf("the review records %s at version %d, want changes_requested at %d", review.State, review.Version, number)
		}
		hold.release()
		if response := testwait.Receive(t, "the edit's answer", done); response.Code != http.StatusOK {
			t.Fatalf("the held edit answered %d: %s", response.Code, response.Body.String())
		}
		version, digests := rig.versionEventOf(t, rig.spec, number)
		requests := rig.eventsOf(t, "artifact.changes_requested", rig.spec)
		if version == nil || len(digests) != 1 || len(requests) != requestsBefore+1 {
			t.Fatalf("version %d holds artifact.version %v, %d digests and %d new artifact.changes_requested; want one of each", number, version, len(digests), len(requests)-requestsBefore)
		}
		if request := requests[len(requests)-1]; version.id >= digests[0].id || digests[0].id >= request.id {
			t.Errorf("version %d event order: artifact.version %d, artifact.digest %d, artifact.changes_requested %d; want strictly increasing", number, version.id, digests[0].id, request.id)
		}
		rig.requireDigestEvent(t, "POST /reviews fills an owed digest before it records a request for changes", rig.spec, number, prior, true)
	})
	t.Run("a result on an approved Verification document", func(t *testing.T) {
		approved := reviewDocument(t, rig.handler, rig.verification, "alice", "approved", "")
		approvedBefore, digestsBefore, reviewsBefore := rig.counts(t, rig.verification)
		latest := newestVersionOf(t, rig.database, rig.verification)
		digest := versionDigestOf(t, rig.database, rig.verification, latest)
		recorded := recordResult(t, rig.handler, rig.issue.Key, resultBody("c1", "pass", headCommit, nil))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a result on c1: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
		result := decodeBody[recordedResult](t, recorded).Result
		requireStands := func(what string) {
			t.Helper()
			// A result moves no check, so no fill states that the approval stopped standing: every
			// artifact.digest of the Verification document after the result carries
			// approval_current true, and there is none.
			ref, digests := refKeyOf(t, rig.database, rig.verification), rig.eventsOf(t, "artifact.digest", rig.verification)
			for _, event := range digests[min(digestsBefore, len(digests)):] {
				if current, _ := event.payload["approval_current"].(bool); !current {
					t.Errorf("%s: the artifact.digest of %s@v%v reads approval_current: %v, want true: a result moved the approved Verification record",
						what, ref, event.payload["version"], event.payload["approval_current"])
				}
			}
			if newest := newestVersionOf(t, rig.database, rig.verification); newest != latest {
				t.Errorf("%s: the Verification document holds version %d, want version %d: the result moved no check, so no drained version", what, newest, latest)
			}
			approvedAfter, digestsAfter, reviewsAfter := rig.counts(t, rig.verification)
			if approvedAfter != approvedBefore || reviewsAfter != reviewsBefore || digestsAfter != digestsBefore {
				t.Errorf("%s: the Verification document holds %d artifact.approved events, %d artifact.digest events and %d reviews, want the %d, %d and %d before it: a result writes no carried review (%s@v%d)",
					what, approvedAfter, digestsAfter, reviewsAfter, approvedBefore, digestsBefore, reviewsBefore, ref, latest)
			}
			if got := versionDigestOf(t, rig.database, rig.verification, latest); got != digest {
				t.Errorf("%s: version %d of the Verification document answers the digest %s, want %s: a result moved the verification digest", what, latest, got, digest)
			}
			read := rig.approvalOf(t, rig.verification)
			if read.Approval == nil || read.Approval.State != "approved" || read.Approval.Version == nil || *read.Approval.Version != approved.Version ||
				read.Approval.DigestOwed == nil || *read.Approval.DigestOwed || read.Approval.CurrentSHA256 == nil || *read.Approval.CurrentSHA256 != digest {
				t.Errorf("%s: GET /api/v1/artifacts/%s answers %s, want the approval of version %d standing (approval_current true) at digest %s", what, rig.verification, approvalText(read), approved.Version, digest)
			}
		}
		requireStands("a recorded result")
		if retracted := retractAsPerson(t, rig.handler, result.ID, "recorded against the wrong commit"); retracted.Code != http.StatusCreated {
			t.Fatalf("retract the result: status=%d body=%s", retracted.Code, retracted.Body.String())
		}
		requireStands("a retracted result")
	})
	t.Run("a markdown document omits the hash gate flag", func(t *testing.T) {
		notes := uncoveredDocument(t, rig.handler, rig.issue.Key, "Some notes.\n")
		latest := newestVersionOf(t, rig.database, notes)
		agentEdit(t, rig.handler, notes, latest+1, replaceOp("Some notes.", "Updated notes."))
		if read := rig.approvalOf(t, notes); read.Approval == nil || read.Approval.DigestOwed != nil {
			t.Errorf("the notes approval is %s, want digest_owed absent on a non-query document", approvalText(read))
		}
		rig.requireNoDigestOwedMember(t, "the notes approval", notes)
		version, digests := rig.versionEventOf(t, notes, latest+1)
		if version == nil || len(digests) != 0 {
			t.Fatalf("notes emitted artifact.version %v and %d artifact.digest events; want a version alone", version, len(digests))
		}
		if value, present := version.payload["digest_owed"]; present {
			t.Errorf("notes artifact.version carries digest_owed %v, want it absent (%s@v%d)", value, refKeyOf(t, rig.database, notes), latest+1)
		}
	})
	t.Run("an unconverted issue's spec omits the hash gate flag", func(t *testing.T) {
		// The spec of an issue that has not converted: the document the spec query covers once
		// the issue converts, whose node the create writes as a document's until then
		// (issue_create.go), so no version of it owes a record digest and the flag is absent from
		// the approval and from each artifact.version.
		unconverted := createDigestIssue(t, rig.handler, rig.database, "HASH", "An issue that has not converted",
			":::requirement{#r1}\nThe unconverted list comes first.\n:::\n", true)
		spec := unconverted.PrimaryArtifactID
		latest := newestVersionOf(t, rig.database, spec)
		agentEdit(t, rig.handler, spec, latest+1, replaceOp("The unconverted list comes first.", "The unconverted list comes first, always."))
		if read := rig.approvalOf(t, spec); read.Approval == nil || read.Approval.DigestOwed != nil {
			t.Errorf("the artifact read of the spec of %s, which has not converted, answers %s, want digest_owed absent on an unconverted issue's spec", unconverted.Key, approvalText(read))
		}
		rig.requireNoDigestOwedMember(t, "the artifact read of the spec of "+unconverted.Key+", which has not converted,", spec)
		version, _ := rig.versionEventOf(t, spec, latest+1)
		if version == nil {
			t.Fatalf("the edit of the spec of %s emitted no artifact.version for version %d", unconverted.Key, latest+1)
		}
		if value, present := version.payload["digest_owed"]; present {
			t.Errorf("the artifact.version of the spec of %s, which has not converted, carries digest_owed %v, want it absent (%s@v%d)", unconverted.Key, value, refKeyOf(t, rig.database, spec), latest+1)
		}
	})
	t.Run("an approval request while a requirement's move owes its digest asks the person", func(t *testing.T) {
		defer rig.service.HoldFills(nil)
		approved := reviewDocument(t, rig.handler, rig.spec, "alice", "approved", "")
		hold := versionFillPause(t, rig.service, rig.issue.Key)
		done := versionFillEdit(t, rig.handler, rig.spec, "An urgent ask comes first.", "An urgent ask comes third.")
		testwait.Receive(t, "the fill of the edit's version", hold.held)
		number := newestVersionOf(t, rig.database, rig.spec)
		ref := fmt.Sprintf("%s@v%d", refKeyOf(t, rig.database, rig.spec), number)
		if row := versionFillRowOf(t, rig.database, rig.spec, number); !row.owed || row.digest != nil {
			t.Fatalf("version %d of the spec holds digest_owed %t and record %s while its fill is held, want it owed", number, row.owed, valueOrNone(row.digest))
		}
		// The artifact read judges the approval against the newest version whose digest is known,
		// which the approval pins, so it reads approved while the move's digest is owed. The
		// request judges the approval at the latest version, and so asks the person.
		rig.requireOwedRead(t, "the requirement's move", number, "approved")
		requested := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/approval-requests", map[string]any{"actor": sessionActor()})
		answer := decodeBody[struct {
			Ask *carriedAsk `json:"ask"`
		}](t, requested)
		if (requested.Code != http.StatusCreated && requested.Code != http.StatusOK) || answer.Ask == nil {
			t.Errorf("an approval request of %s, which moved a requirement and owes its digest, answered %d with no ask, want an ask to the person: it answered already approved on the owed state (body %s)",
				ref, requested.Code, requested.Body.String())
		}
		hold.release()
		if edited := testwait.Receive(t, "the edit's answer", done); edited.Code != http.StatusOK {
			t.Fatalf("the held edit answered %d: %s", edited.Code, edited.Body.String())
		}
		rig.requireDigestEvent(t, "an approval request while a requirement's move owes its digest", rig.spec, number, approved, false)
	})
	t.Run("a plan review while the plan owes its digest pins the record's digest", func(t *testing.T) {
		defer rig.service.HoldFills(nil)
		plan := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, "plan.md",
			":::plan_task{#t1 serves=\"dispatch://"+rig.issue.Key+"/spec#b-r1\"}\nShip the urgent list.\n:::\n").Artifact.ID
		settleIssue(t, rig.service, rig.issue.Key)
		awaitSettled(t, rig.database, plan)
		hold := versionFillPause(t, rig.service, rig.issue.Key)
		done := versionFillEdit(t, rig.handler, plan, "Ship the urgent list.", "Ship the urgent list first.")
		testwait.Receive(t, "the fill of the plan edit's version", hold.held)
		number := newestVersionOf(t, rig.database, plan)
		ref := fmt.Sprintf("%s@v%d", refKeyOf(t, rig.database, plan), number)
		if row := versionFillRowOf(t, rig.database, plan, number); !row.owed || row.digest != nil {
			t.Fatalf("version %d of the plan holds digest_owed %t and record %s while its fill is held, want it owed", number, row.owed, valueOrNone(row.digest))
		}
		markdown := rig.markdownDigest(t, plan, number)
		reviewed := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+plan+"/plan-reviews",
			map[string]any{"actor": sessionActor(), "version": number})
		if reviewed.Code != http.StatusCreated {
			t.Fatalf("the plan review of %s while its digest is owed answered %d: %s", ref, reviewed.Code, reviewed.Body.String())
		}
		review := decodeBody[model.ArtifactReview](t, reviewed)
		hold.release()
		if edited := testwait.Receive(t, "the plan edit's answer", done); edited.Code != http.StatusOK {
			t.Fatalf("the held plan edit answered %d: %s", edited.Code, edited.Body.String())
		}
		// The record's digest of the version, which the plan review's own fill wrote before it
		// recorded, and which the edit's fill, released only now, writes where the review did not.
		record := versionDigestOf(t, rig.database, plan, number)
		if review.ContentSHA256 == nil || *review.ContentSHA256 != record {
			t.Errorf("the plan review of %s, made while its digest was owed, pins %s (the stored markdown's digest is %s), want the record's digest %s: it recorded the approval before it filled the owed digest",
				ref, valueOrNone(review.ContentSHA256), markdown, record)
		}
		if read := rig.approvalOf(t, plan); read.Approval == nil || read.Approval.State != "approved" || read.Approval.Version == nil ||
			*read.Approval.Version != number || read.Approval.DigestOwed == nil || *read.Approval.DigestOwed {
			t.Errorf("GET /api/v1/artifacts/%s answers %s after the plan review of %s, want approved at version %d with digest_owed false: the approval the plan review recorded stands",
				plan, approvalText(read), ref, number)
		}
	})
	t.Run("the issue read's gate reads Approves at the latest version and never the owed state", func(t *testing.T) {
		defer rig.service.HoldFills(nil)
		publishDesignGates(t, rig.handler, rig.issue.Key, []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: rig.spec}})
		approved := reviewDocument(t, rig.handler, rig.spec, "alice", "approved", "")
		hold := versionFillPause(t, rig.service, rig.issue.Key)
		done := versionFillEdit(t, rig.handler, rig.spec, "An urgent ask comes third.", "An urgent ask comes fourth.")
		testwait.Receive(t, "the fill of the edit's version", hold.held)
		number := newestVersionOf(t, rig.database, rig.spec)
		ref := fmt.Sprintf("%s@v%d", refKeyOf(t, rig.database, rig.spec), number)
		if row := versionFillRowOf(t, rig.database, rig.spec, number); !row.owed || row.digest != nil {
			t.Fatalf("version %d of the spec holds digest_owed %t and record %s while its fill is held, want it owed", number, row.owed, valueOrNone(row.digest))
		}
		// The artifact read answers approved on the newest version whose digest is known while
		// this version owes its digest; the issue read's gate loads versions without digests and
		// judges Approves at the latest version from the review's pin and the digest
		// artifact_version_text_sha256 answers for that version, so it answers stale and omits
		// digest_owed.
		rig.requireOwedRead(t, "the issue read's gate while a digest is owed", number, "approved")
		latestDigest := versionDigestOf(t, rig.database, rig.spec, number)
		wantApproved := docs.ApprovalStand{
			Query: true, Pin: approved.ContentSHA256, Current: &latestDigest, Latest: number,
		}.Approves(approved.Version, number)
		if wantApproved {
			t.Fatalf("ApprovalStand.Approves at latest version %d of %s (pin %s, digest %s) answered true while its digest is owed, want false: this case proves nothing",
				number, ref, valueOrNone(approved.ContentSHA256), latestDigest)
		}
		wantState := "stale"
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue.Key, nil, "alice")
		succeeded(t, "read issue "+rig.issue.Key+" while its spec owes its digest", response)
		read := decodeBody[struct {
			DesignGates []issueDesignGate `json:"design_gates"`
			Artifacts   []struct {
				ID       string         `json:"id"`
				Approval map[string]any `json:"approval"`
			} `json:"artifacts"`
		}](t, response)
		gate := slices.IndexFunc(read.DesignGates, func(gate issueDesignGate) bool { return gate.Step == model.GatedStepSpec })
		if gate < 0 || read.DesignGates[gate].ArtifactID != rig.spec {
			t.Fatalf("the design gates of %s read %+v, want step %s on %s", rig.issue.Key, read.DesignGates, model.GatedStepSpec, rig.spec)
		}
		held := slices.IndexFunc(read.Artifacts, func(artifact struct {
			ID       string         `json:"id"`
			Approval map[string]any `json:"approval"`
		}) bool {
			return artifact.ID == rig.spec
		})
		if held < 0 || read.Artifacts[held].Approval == nil {
			t.Fatalf("GET /api/v1/issues/%s answers no approval for %s while its digest is owed", rig.issue.Key, ref)
		}
		approval := read.Artifacts[held].Approval
		if state, _ := approval["state"].(string); state != wantState {
			t.Errorf("GET /api/v1/issues/%s (design gate %s) answers %s approval %v (state %q) while its digest is owed, want %q as ApprovalStand.Approves gives at latest version %d (pin %s, digest %s), never the owed state",
				rig.issue.Key, model.GatedStepSpec, ref, approval, state, wantState, number, valueOrNone(approved.ContentSHA256), latestDigest)
		}
		if value, present := approval["digest_owed"]; present {
			t.Errorf("GET /api/v1/issues/%s (design gate %s) carries approval.digest_owed %v for %s while its digest is owed, want it absent: the issue read reads no digest",
				rig.issue.Key, model.GatedStepSpec, value, ref)
		}
		hold.release()
		if edited := testwait.Receive(t, "the edit's answer", done); edited.Code != http.StatusOK {
			t.Fatalf("the held edit answered %d: %s", edited.Code, edited.Body.String())
		}
		rig.requireDigestEvent(t, "the issue read's gate while a digest is owed", rig.spec, number, approved, false)
	})
	t.Run("an approval ask's answer fills an owed digest before it records", func(t *testing.T) {
		defer rig.service.HoldFills(nil)
		prior := reviewDocument(t, rig.handler, rig.spec, "alice", "approved", "")
		hold := versionFillPause(t, rig.service, rig.issue.Key)
		done := versionFillEdit(t, rig.handler, rig.spec, "An urgent ask comes fourth.", "An urgent ask comes fifth.")
		testwait.Receive(t, "the fill of the edit's version", hold.held)
		number := newestVersionOf(t, rig.database, rig.spec)
		ref := fmt.Sprintf("%s@v%d", refKeyOf(t, rig.database, rig.spec), number)
		markdown := rig.markdownDigest(t, rig.spec, number)
		if row := versionFillRowOf(t, rig.database, rig.spec, number); !row.owed || row.digest != nil {
			t.Fatalf("version %d of the spec holds digest_owed %t and record %s while its fill is held, want it owed", number, row.owed, valueOrNone(row.digest))
		}
		requested := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/approval-requests", map[string]any{"actor": sessionActor()})
		request := decodeBody[struct {
			Ask *carriedAsk `json:"ask"`
		}](t, requested)
		if (requested.Code != http.StatusCreated && requested.Code != http.StatusOK) || request.Ask == nil {
			t.Fatalf("open an approval ask for %s while its digest is owed: status=%d body=%s", ref, requested.Code, requested.Body.String())
		}
		if request.Ask.Approval.Version != number {
			t.Fatalf("the approval ask %s names version %d of %s, want %d", request.Ask.ID, request.Ask.Approval.Version, ref, number)
		}
		if row := versionFillRowOf(t, rig.database, rig.spec, number); !row.owed || row.digest != nil {
			t.Fatalf("version %d of the spec holds digest_owed %t and record %s before the ask is answered, want it still owed", number, row.owed, valueOrNone(row.digest))
		}
		approvedBefore, _, _ := rig.counts(t, rig.spec)
		answered := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+request.Ask.ID+"/answer",
			map[string]any{"selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": nil}, "alice")
		if answered.Code != http.StatusOK {
			t.Fatalf("answer the approval ask %s of %s while its digest is owed: status=%d body=%s", request.Ask.ID, ref, answered.Code, answered.Body.String())
		}
		// Read the fill row before releasing the edit's fill, so a fault that skipped filling in
		// the answer route still shows digest_owed true and record none here.
		beforeRelease := versionFillRowOf(t, rig.database, rig.spec, number)
		review := rig.newestApproval(t, rig.spec)
		approvals := rig.eventsOf(t, "artifact.approved", rig.spec)
		hold.release()
		if edited := testwait.Receive(t, "the edit's answer", done); edited.Code != http.StatusOK {
			t.Fatalf("the held edit answered %d: %s", edited.Code, edited.Body.String())
		}
		// Build the spec query's record independently from the tree rather than trusting the
		// stored digest, and compare the review's pin and the fill row with that built digest.
		built, err := docs.ReadQueryRecord(context.Background(), rig.database.Pool, rig.issue.Key, graphstore.QuerySpec, refs.TreeCut{})
		if err != nil {
			t.Fatalf("build the spec record of %s: %v", ref, err)
		}
		record := built.Digest
		if want := contentHash(string(built.Record)); record != want {
			t.Fatalf("the spec record of %s answers digest %s, want the sha256 of its bytes %s", ref, record, want)
		}
		if record == markdown {
			t.Fatalf("the built spec record of %s digests to its stored markdown's sha256 %s, want distinct digests: this case proves nothing", ref, record)
		}
		if beforeRelease.owed || beforeRelease.digest == nil || *beforeRelease.digest != record {
			t.Errorf("version %d of the spec holds digest_owed %t and record %s after the approval ask %s was answered, want the answer route to have filled it to %s",
				number, beforeRelease.owed, valueOrNone(beforeRelease.digest), request.Ask.ID, record)
		}
		switch {
		case review.Version != number:
			t.Errorf("the review recorded by approval ask %s names version %d, want %d", request.Ask.ID, review.Version, number)
		case review.AskID == nil || *review.AskID != request.Ask.ID:
			t.Errorf("the review of %s names ask_id %s, want %s", ref, valueOrNone(review.AskID), request.Ask.ID)
		case review.ContentSHA256 == nil || *review.ContentSHA256 == markdown:
			t.Errorf("the approval ask %s's answer of %s pinned the markdown digest while its digest was owed: the review pins %s, want the record's digest %s",
				request.Ask.ID, ref, valueOrNone(review.ContentSHA256), record)
		case *review.ContentSHA256 != record:
			t.Errorf("the approval ask %s's answer of %s pins %s, want the record's digest %s",
				request.Ask.ID, ref, *review.ContentSHA256, record)
		}
		if len(approvals) != approvedBefore+1 {
			t.Errorf("answering approval ask %s left %d artifact.approved events, want one beyond the %d before it (%s)",
				request.Ask.ID, len(approvals), approvedBefore, ref)
		}
		version, digests := rig.versionEventOf(t, rig.spec, number)
		if version == nil || len(digests) != 1 || len(approvals) != approvedBefore+1 {
			t.Fatalf("version %d holds artifact.version %v, %d digests and %d new approvals; want one of each",
				number, version, len(digests), len(approvals)-approvedBefore)
		}
		if approval := approvals[len(approvals)-1]; version.id >= digests[0].id || digests[0].id >= approval.id {
			t.Errorf("version %d event order after approval ask %s: artifact.version %d, artifact.digest %d, artifact.approved %d; want strictly increasing",
				number, request.Ask.ID, version.id, digests[0].id, approval.id)
		}
		rig.requireDigestEvent(t, "an approval ask's answer fills an owed digest before it records", rig.spec, number, prior, false)
		read := rig.approvalOf(t, rig.spec)
		if read.Approval == nil || read.Approval.State != "approved" || read.Approval.DigestOwed == nil || *read.Approval.DigestOwed ||
			read.Approval.CurrentSHA256 == nil || *read.Approval.CurrentSHA256 != record {
			t.Errorf("GET /api/v1/artifacts/%s answers %s after answering approval ask %s of %s, want approved with digest_owed false and current_sha256 %s",
				rig.spec, approvalText(read), request.Ask.ID, ref, record)
		}
	})
	// The fill judges the newest review of the document whoever gave it (readDigestVerdict), and
	// the daemon opens a gate on approval_current alone, so approval_current stays a person's only
	// while both review routes refuse every credential that lacks the person or the approve scope,
	// and the plan review route, which takes an agent's credential, refuses every document but a
	// plan.
	t.Run("a review by an agent credential is refused and approval_current stays false", func(t *testing.T) {
		publishDesignGates(t, rig.handler, rig.issue.Key, []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: rig.spec}})
		prior := reviewDocument(t, rig.handler, rig.spec, "alice", "approved", "")
		// A reword of the requirement moves the spec's record, so the person's approval is stale
		// and only a new approval of the reworded version would read current.
		if moved := rig.edit(t, replaceOpOf("An urgent ask comes fifth.", "An urgent ask comes sixth."))(rig.handler); moved.Code != http.StatusOK {
			t.Fatalf("reword the requirement: status=%d body=%s", moved.Code, moved.Body.String())
		}
		stale := newestVersionOf(t, rig.database, rig.spec)
		rig.requireDigestEvent(t, "an agent credential's review: the reword before it", rig.spec, stale, prior, false)
		ref := fmt.Sprintf("%s@v%d", refKeyOf(t, rig.database, rig.spec), stale)
		approvedBefore, _, reviewsBefore := rig.counts(t, rig.spec)
		// A token holds approve only beside person (agent_tokens_scopes_check), so the token
		// without the person scope holds no scope at all.
		noScope := personalTokenHolding(t, rig.database)
		personOnly := personalTokenHolding(t, rig.database, model.ScopePerson)
		credentials := []struct {
			name    string
			request func(target string) *httptest.ResponseRecorder
		}{
			{"the deployment's shared token acting for a session", func(target string) *httptest.ResponseRecorder {
				return sessionRequest(t, rig.handler, http.MethodPost, target, map[string]any{"state": "approved", "actor": sessionActor()})
			}},
			{"alice's token holding no scope", func(target string) *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodPost, target, map[string]any{"state": "approved"}, noScope)
			}},
			{"alice's token holding person without approve", func(target string) *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodPost, target, map[string]any{"state": "approved"}, personOnly)
			}},
		}
		for _, credential := range credentials {
			for _, target := range []string{"/api/v1/artifacts/" + rig.spec + "/reviews", fmt.Sprintf("/api/v1/artifacts/%s/versions/%d/reviews", rig.spec, stale)} {
				response := credential.request(target)
				if response.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, response).Code != apicode.OAuthScopeRequired.V1Name() {
					t.Errorf("POST %s by %s on the gated spec %s answered %d %s, want 403 %s: an agent's credential reviewed a gated document",
						target, credential.name, ref, response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
				}
			}
		}
		planReview := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/plan-reviews",
			map[string]any{"actor": sessionActor(), "version": stale})
		if planReview.Code != http.StatusConflict || decodeBody[refusalAnswer](t, planReview).Code != "NOT_PLAN_DOCUMENT" {
			t.Errorf("POST /api/v1/artifacts/%s/plan-reviews by the deployment's shared token acting for a session on the gated spec %s answered %d %s, want 409 NOT_PLAN_DOCUMENT: an agent's plan review approved a gated document",
				rig.spec, ref, planReview.Code, planReview.Body.String())
		}
		if approvedAfter, _, reviewsAfter := rig.counts(t, rig.spec); approvedAfter != approvedBefore || reviewsAfter != reviewsBefore {
			t.Errorf("the agent credentials' reviews of %s left %d artifact.approved events and %d reviews, want the %d and %d before them: %s",
				ref, approvedAfter, reviewsAfter, approvedBefore, reviewsBefore, reviewsRead(listReviews(t, rig.handler, rig.spec)))
		}
		// A prose edit moves no record, so its fill reads approval_current true only where an
		// approval of the reworded version is the newest review.
		from, to := rig.nextWords()
		if edited := rig.edit(t, replaceOpOf(from, to))(rig.handler); edited.Code != http.StatusOK {
			t.Fatalf("the prose edit after the agent credentials' reviews of %s: status=%d body=%s", ref, edited.Code, edited.Body.String())
		}
		number := newestVersionOf(t, rig.database, rig.spec)
		_, digests := rig.versionEventOf(t, rig.spec, number)
		if len(digests) != 1 {
			t.Fatalf("no artifact.digest for %s@v%d after the prose edit's fill: %d events, want exactly one", refKeyOf(t, rig.database, rig.spec), number, len(digests))
		}
		if current, present := digests[0].payload["approval_current"].(bool); !present || current || digests[0].payload["approved_version"] != float64(prior.Version) {
			t.Errorf("after agent credentials reviewed the gated spec %s, the artifact.digest of %s@v%d reads approval_current %v judging the approval of version %v, want false judging the person's approval of version %d: %s",
				ref, refKeyOf(t, rig.database, rig.spec), number, digests[0].payload["approval_current"], digests[0].payload["approved_version"], prior.Version, reviewsRead(listReviews(t, rig.handler, rig.spec)))
		}
	})
}
