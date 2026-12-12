package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// referenceTargetsRequest reads what references point at, as alice, with etag, when set, as
// If-None-Match (listRead). Each reference rides as its own ?ref=, in the order given
// (referenceTargetsOf).
func referenceTargetsRequest(t *testing.T, handler http.Handler, references []string, etag string) *httptest.ResponseRecorder {
	t.Helper()
	return listRead(t, handler, referenceTargetsOf(references...), listReadOptions{etag: etag})
}

// referenceTargets is the answer of a read that must succeed.
func referenceTargets(t *testing.T, handler http.Handler, references []string) ([]displaymodel.ReferenceTarget, string) {
	t.Helper()
	response := referenceTargetsRequest(t, handler, references, "")
	if response.Code != http.StatusOK {
		t.Fatalf("read %d references: status=%d body=%s", len(references), response.Code, response.Body.String())
	}
	etag := response.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("the read carries no ETag: %s", response.Body.String())
	}
	return decodeBody[displaymodel.ReferenceTargets](t, response).Targets, etag
}

// One request resolves a whole set: a block that exists, a block a later version deleted, an
// issue of its own, and that same issue written with whitespace around it. Each member carries
// the kind its reference names, the words a reader is shown for its target, an issue's status,
// and whether that target is gone — the deleted block answered, not refused, since a chip whose
// target is gone still has to draw — and each echoes its reference as the request wrote it, so a
// caller that matches the answer against the strings it sent finds every one of them.
//
// A second request names items and blocks by ids written short, which are read as GET
// /api/v1/references reads them: a comment, a block, an ask, a message and a block pinned to a
// version are each answered with the kind and the name of the one item of its owner that
// carries the prefix, the comment, the ask and the message with the author each of them was
// written by too, and each echoes the short reference as the request wrote it. The
// comment's prefix under an issue that holds no comment names nothing, and is answered gone. A
// prefix of a document's id is answered gone too, though it resolves: ResolvePrefixes finds the
// document that carries it (artifactShortIDCandidates), and wholeReferences writes the document's
// uuid into the reference's ID, where a document's reference holds its slug. The graph keys a
// document by its slug (text.TargetID), so TargetNames finds nothing under that uuid and the
// member is answered gone. GET /api/v1/references reads such a reference the same way
// (wholeReference), as the design of the new issue page decided.
func TestReferenceTargetsResolveABatchInOneRequest(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "First paragraph.\n\nSecond paragraph.\n")
	other := createReferenceAPIIssue(t, handler, "CORE")
	ids := blockIDsByText(t, handler, issue.PrimaryArtifactID)
	specRef := "dispatch://" + issue.Key + "/spec"
	held := specRef + "#b-" + text.EncodeBlockID(ids["First paragraph."])
	gone := specRef + "#b-" + text.EncodeBlockID(ids["Second paragraph."])
	if ids["First paragraph."] == "" || ids["Second paragraph."] == "" {
		t.Fatalf("the spec's blocks are %v, want both paragraphs", ids)
	}
	edited := editSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "find": "Second paragraph."}})

	padded := "  dispatch://" + other.Key + "  "
	targets, _ := referenceTargets(t, handler, []string{held, gone, "dispatch://" + other.Key, padded})
	if len(targets) != 4 {
		t.Fatalf("the read answered %#v, want one member per reference", targets)
	}
	if want := (displaymodel.ReferenceTarget{Ref: held, Kind: "block", Name: "First paragraph."}); !reflect.DeepEqual(targets[0], want) {
		t.Errorf("the block that exists answered %#v, want %#v", targets[0], want)
	}
	if want := (displaymodel.ReferenceTarget{Ref: gone, Kind: "block", Gone: true}); !reflect.DeepEqual(targets[1], want) {
		t.Errorf("the deleted block answered %#v, want it gone and unnamed", targets[1])
	}
	if want := (displaymodel.ReferenceTarget{Ref: "dispatch://" + other.Key, Kind: "issue", Name: other.Title, Status: other.Status}); !reflect.DeepEqual(targets[2], want) {
		t.Errorf("the other issue answered %#v, want %#v", targets[2], want)
	}
	if want := (displaymodel.ReferenceTarget{Ref: padded, Kind: "issue", Name: other.Title, Status: other.Status}); !reflect.DeepEqual(targets[3], want) {
		t.Errorf("the padded reference answered %#v, want it resolved and echoed as it was written: %#v", targets[3], want)
	}

	comment := createReferenceAPIComment(t, handler, other.Key, "A comment named short.")
	ask := createIssueAsk(t, handler, other.Key, "An ask named short?")
	asker := readPartAsk(t, handler, ask).Author
	message := createIssueMessage(t, handler, other.Key, map[string]any{"body": "A message named short."}, "alice")
	notes := uploadDocument(t, handler, "/api/v1/issues/"+other.Key, "notes.md", "A note.\n")
	shortBlock := specRef + "#b-" + text.EncodeBlockID(ids["First paragraph."][:8])
	wanted := []displaymodel.ReferenceTarget{
		{Ref: "dispatch://" + other.Key + "/comment/" + comment.ID[:8], Kind: "comment", Name: "A comment named short.", Author: &comment.Author},
		{Ref: shortBlock, Kind: "block", Name: "First paragraph."},
		{Ref: "dispatch://" + issue.Key + "/comment/" + comment.ID[:8], Kind: "comment", Gone: true},
		{Ref: "dispatch://" + other.Key + "/ask/" + ask[:8], Kind: "ask", Name: "An ask named short?", Author: &asker},
		{Ref: "dispatch://" + other.Key + "/message/" + message.ID[:8], Kind: "message", Name: "A message named short.", Author: &message.Author},
		{Ref: shortBlock + "@v" + strconv.Itoa(edited.Number), Kind: "block", Name: "First paragraph."},
		// Resolved to the document, then written under its uuid where its reference holds a
		// slug, so TargetNames finds nothing and the member is gone (the doc comment above).
		{Ref: "dispatch://" + other.Key + "/artifact/" + notes.Artifact.ID[:8], Kind: "artifact", Gone: true},
	}
	references := make([]string, len(wanted))
	for index, want := range wanted {
		references[index] = want.Ref
	}
	short, _ := referenceTargets(t, handler, references)
	if len(short) != len(wanted) {
		t.Fatalf("the read of short ids answered %#v, want one member per reference", short)
	}
	for index, want := range wanted {
		if !reflect.DeepEqual(short[index], want) {
			t.Errorf("%s answered %#v, want %#v", want.Ref, short[index], want)
		}
	}
}

// A member that names an issue carries the issue's status as its issues.status column stores it,
// read beside its title, and every other member carries none and no key status at all: a block,
// a comment, a document, and an issue nothing holds, which is gone.
func TestTheReferenceTargetsReadAnswersAnIssuesStatusAlone(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "First paragraph.\n")
	other := createReferenceAPIIssue(t, handler, "CORE")
	if issue.Status == "" || issue.Status == "in_progress" {
		t.Fatalf("a new issue's status is %q, want one that is neither empty nor the status the test moves the other issue to", issue.Status)
	}
	if started := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+other.Key,
		map[string]string{"status": "in_progress"}, "alice"); started.Code != http.StatusOK {
		t.Fatalf("start the other issue: status=%d body=%s", started.Code, started.Body.String())
	}
	ids := blockIDsByText(t, handler, issue.PrimaryArtifactID)
	if ids["First paragraph."] == "" {
		t.Fatalf("the spec's blocks are %v, want the paragraph", ids)
	}
	block := "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(ids["First paragraph."])
	comment := createReferenceAPIComment(t, handler, other.Key, "A comment on the started issue.")
	live := uploadDocument(t, handler, "/api/v1/issues/"+other.Key, "notes.md", "A note.\n")

	wanted := []displaymodel.ReferenceTarget{
		{Ref: "dispatch://" + other.Key, Kind: "issue", Name: other.Title, Status: "in_progress"},
		{Ref: "dispatch://" + issue.Key, Kind: "issue", Name: issue.Title, Status: issue.Status},
		{Ref: block, Kind: "block", Name: "First paragraph."},
		{Ref: "dispatch://" + other.Key + "/comment/" + comment.ID, Kind: "comment", Name: "A comment on the started issue.", Author: &comment.Author},
		{Ref: "dispatch://" + other.Key + "/artifact/" + live.Artifact.Slug, Kind: "artifact", Name: live.Artifact.Name},
		{Ref: "dispatch://CORE-999", Kind: "issue", Gone: true},
	}
	references := make([]string, len(wanted))
	for index, want := range wanted {
		references[index] = want.Ref
	}
	response := referenceTargetsRequest(t, handler, references, "")
	if response.Code != http.StatusOK {
		t.Fatalf("read %d references: status=%d body=%s", len(references), response.Code, response.Body.String())
	}
	members := decodeBody[displaymodel.ReferenceTargets](t, response).Targets
	if len(members) != len(wanted) {
		t.Fatalf("the read answered %#v, want one member per reference", members)
	}
	for index, want := range wanted {
		if !reflect.DeepEqual(members[index], want) {
			t.Errorf("%s answered %#v, want %#v", want.Ref, members[index], want)
		}
	}
	keys := decodeBody[struct {
		Targets []map[string]any `json:"targets"`
	}](t, response).Targets
	for index, member := range keys {
		if _, carried := member["status"]; carried != (index < 2) {
			t.Errorf("%s answered %v, want the key status on a member naming an issue that is not gone alone", wanted[index].Ref, member)
		}
	}
}

// The ETag covers the whole answer: the same set, unchanged, is answered 304 under the same tag,
// and a set one of whose members was renamed is answered the new name under a new tag, as is a
// set whose issue moved to another status and nothing else. Nothing else in the set moved, so a
// tag over the references alone, or over the names alone, would tell a page holding it 304 for an
// answer that now names the issue differently or draws it under another status.
func TestTheReferenceTargetsETagAnswers304UntilAMemberChanges(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "First paragraph.\n")
	other := createReferenceAPIIssue(t, handler, "CORE")
	ids := blockIDsByText(t, handler, issue.PrimaryArtifactID)
	set := []string{
		"dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(ids["First paragraph."]),
		"dispatch://" + other.Key,
	}

	_, etag := referenceTargets(t, handler, set)
	unchanged := referenceTargetsRequest(t, handler, set, etag)
	if unchanged.Code != http.StatusNotModified || unchanged.Body.Len() != 0 || unchanged.Header().Get("ETag") != etag {
		t.Fatalf("the unchanged set answered status=%d etag=%q body=%q, want 304 under the same tag",
			unchanged.Code, unchanged.Header().Get("ETag"), unchanged.Body.String())
	}

	renamed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+other.Key, map[string]any{
		"title": "Reference issue, renamed",
	}, "alice")
	if renamed.Code != http.StatusOK {
		t.Fatalf("retitle the other issue: status=%d body=%s", renamed.Code, renamed.Body.String())
	}
	changed := referenceTargetsRequest(t, handler, set, etag)
	if changed.Code != http.StatusOK {
		t.Fatalf("the changed set answered status=%d body=%s, want the new answer", changed.Code, changed.Body.String())
	}
	if tag := changed.Header().Get("ETag"); tag == etag {
		t.Errorf("the changed set kept the ETag %s", tag)
	}
	targets := decodeBody[displaymodel.ReferenceTargets](t, changed).Targets
	if len(targets) != 2 || targets[1].Name != "Reference issue, renamed" {
		t.Errorf("the changed set answered %#v, want the issue's new title", targets)
	}

	renamedTag := changed.Header().Get("ETag")
	if again := referenceTargetsRequest(t, handler, set, renamedTag); again.Code != http.StatusNotModified {
		t.Fatalf("the renamed set read again answered status=%d body=%s, want 304 under its tag", again.Code, again.Body.String())
	}
	started := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+other.Key, map[string]any{
		"status": "in_progress",
	}, "alice")
	if started.Code != http.StatusOK {
		t.Fatalf("start the other issue: status=%d body=%s", started.Code, started.Body.String())
	}
	moved := referenceTargetsRequest(t, handler, set, renamedTag)
	if moved.Code != http.StatusOK {
		t.Fatalf("the set whose issue moved status answered status=%d body=%s, want the new answer", moved.Code, moved.Body.String())
	}
	if tag := moved.Header().Get("ETag"); tag == renamedTag {
		t.Errorf("the set whose issue moved status kept the ETag %s", tag)
	}
	targets = decodeBody[displaymodel.ReferenceTargets](t, moved).Targets
	if len(targets) != 2 || targets[1].Name != "Reference issue, renamed" || targets[1].Status != "in_progress" {
		t.Errorf("the set whose issue moved status answered %#v, want the same title under the status in_progress", targets)
	}
}

// The tag hashes each member's status: two answers that differ in an issue's status alone are
// answered under two tags.
func TestTheReferenceTargetsETagHashesAMembersStatus(t *testing.T) {
	t.Parallel()
	triaged := displaymodel.ReferenceTarget{Ref: "dispatch://CORE-1", Kind: "issue", Name: "An issue", Status: "triage"}
	started := triaged
	started.Status = "in_progress"
	if referenceTargetsETag([]displaymodel.ReferenceTarget{triaged}) == referenceTargetsETag([]displaymodel.ReferenceTarget{started}) {
		t.Errorf("an answer whose issue is %q and one whose issue is %q share a tag", triaged.Status, started.Status)
	}
}

// GET /api/v2/reference-targets answers each member as the v1 read does: a member naming an issue
// that is not gone carries the issue's status, and every other member carries no key status at
// all, a block, a comment, a document, and an issue nothing holds, which is gone. Its tag
// (referenceTargetsV2ETag) hashes each member's status too: the same set, unchanged, is answered
// 304 under the same tag, and the set whose issue moved to another status and nothing else is
// answered the new status under a new tag. Nothing else in the set moved, so a tag that hashed no
// status would tell a page holding it 304 for an answer that now draws the issue under another
// status.
func TestTheReferenceTargetsV2ReadAnswersAnIssuesStatusUnderATagThatMovesWithIt(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "First paragraph.\n")
	other := createReferenceAPIIssue(t, handler, "CORE")
	if other.Status == "" || other.Status == "in_progress" {
		t.Fatalf("a new issue's status is %q, want one that is neither empty nor the status the test moves it to", other.Status)
	}
	ids := blockIDsByText(t, handler, issue.PrimaryArtifactID)
	if ids["First paragraph."] == "" {
		t.Fatalf("the spec's blocks are %v, want the paragraph", ids)
	}
	block := "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(ids["First paragraph."])
	comment := createReferenceAPIComment(t, handler, other.Key, "A comment on the other issue.")
	notes := uploadDocument(t, handler, "/api/v1/issues/"+other.Key, "notes.md", "A note.\n")

	wanted := []displaymodel.ReferenceTarget{
		{Ref: "dispatch://" + other.Key, Kind: "issue", Name: other.Title, Status: other.Status},
		{Ref: "dispatch://" + issue.Key, Kind: "issue", Name: issue.Title, Status: issue.Status},
		{Ref: block, Kind: "block", Name: "First paragraph."},
		{Ref: "dispatch://" + other.Key + "/comment/" + comment.ID, Kind: "comment", Name: "A comment on the other issue.", Author: &comment.Author},
		{Ref: "dispatch://" + other.Key + "/artifact/" + notes.Artifact.Slug, Kind: "artifact", Name: notes.Artifact.Name},
		{Ref: "dispatch://CORE-999", Kind: "issue", Gone: true},
	}
	references := make([]string, len(wanted))
	for index, want := range wanted {
		references[index] = want.Ref
	}
	target := "/api/v2/reference-targets?" + url.Values{"ref": references}.Encode()
	read := func(etag string) *httptest.ResponseRecorder {
		t.Helper()
		return listRead(t, handler, target, listReadOptions{etag: etag})
	}
	// requireMembers fails unless response answers one page of every member of wanted, in order.
	requireMembers := func(response *httptest.ResponseRecorder, what string) {
		t.Helper()
		members := decodeBody[page[displaymodel.ReferenceTarget]](t, response)
		if members.Total != len(wanted) || len(members.Items) != len(wanted) {
			t.Fatalf("%s answered %#v, want one member per reference", what, members)
		}
		for index, want := range wanted {
			if !reflect.DeepEqual(members.Items[index], want) {
				t.Errorf("%s: %s answered %#v, want %#v", what, want.Ref, members.Items[index], want)
			}
		}
	}

	first := read("")
	etag := listETagOf(t, first, "GET /api/v2/reference-targets")
	requireMembers(first, "the first read")
	for index, member := range decodeBody[page[map[string]any]](t, first).Items {
		if _, carried := member["status"]; carried != (index < 2) {
			t.Errorf("%s answered %v, want the key status on a member naming an issue that is not gone alone", wanted[index].Ref, member)
		}
	}
	requireNotModified(t, read(etag), etag, "the unchanged set read under its tag")

	started := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+other.Key, map[string]any{
		"status": "in_progress",
	}, "alice")
	if started.Code != http.StatusOK {
		t.Fatalf("start the other issue: status=%d body=%s", started.Code, started.Body.String())
	}
	moved := read(etag)
	if moved.Code != http.StatusOK {
		t.Fatalf("the set whose issue moved status, read under the tag before the move, answered status=%d body=%q, want the new answer under a new tag",
			moved.Code, moved.Body.String())
	}
	if tag := listETagOf(t, moved, "the set whose issue moved status"); tag == etag {
		t.Errorf("the set whose issue moved status kept the ETag %s", tag)
	}
	wanted[0].Status = "in_progress"
	requireMembers(moved, "the set whose issue moved status")
}

// A set at the cap is read, one past it is refused naming the cap, and a reference the grammar
// cannot read - an external URL, or a reference to a person, which it reads none of - is refused
// naming it. The cap is counted before anything is parsed, so a set past it costs no
// reference's parse. A block id written short that two blocks of the document carry refuses
// nothing: that reference is answered as one member, gone and ambiguous, with no name, and the
// other member of the set is answered with its name. The other member's answer carries no key
// ambiguous at all. The tag covers ambiguous: once no block carries the prefix, the reference is
// gone and not ambiguous, every other field as it was, and the ambiguous answer's tag sent back
// is answered with the new answer under a new tag, never 304.
func TestReferenceTargetsRefuseASetPastTheCapAndAReferenceItCannotRead(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	reference := "dispatch://" + issue.Key

	atCap := make([]string, referenceTargetsMax)
	for index := range atCap {
		atCap[index] = reference
	}
	targets, _ := referenceTargets(t, handler, atCap)
	if len(targets) != referenceTargetsMax || targets[referenceTargetsMax-1].Name != issue.Title {
		t.Fatalf("a set of %d references answered %d members, want one per reference, each the issue",
			referenceTargetsMax, len(targets))
	}

	past := referenceTargetsRequest(t, handler, append(atCap, reference), "")
	if past.Code != http.StatusBadRequest ||
		!strings.Contains(past.Body.String(), `"code":"CAP_EXCEEDED"`) ||
		!strings.Contains(past.Body.String(), "ref is 1 over the 256-item limit (257/256)") {
		t.Fatalf("a set one past the cap answered status=%d body=%s, want 400 CAP_EXCEEDED naming the cap",
			past.Code, past.Body.String())
	}

	unreadable := referenceTargetsRequest(t, handler, []string{reference, "https://example.com/notes"}, "")
	if unreadable.Code != http.StatusBadRequest ||
		!strings.Contains(unreadable.Body.String(), `"code":"INVALID_REFERENCE"`) ||
		!strings.Contains(unreadable.Body.String(), "https://example.com/notes") {
		t.Fatalf("a reference the grammar cannot read answered status=%d body=%s, want 400 INVALID_REFERENCE naming it",
			unreadable.Code, unreadable.Body.String())
	}

	const person = "dispatch://person/alice@example.com"
	personal := referenceTargetsRequest(t, handler, []string{reference, person}, "")
	if personal.Code != http.StatusBadRequest ||
		!strings.Contains(personal.Body.String(), `"code":"INVALID_REFERENCE"`) ||
		!strings.Contains(personal.Body.String(), person) {
		t.Fatalf("a reference to a person answered status=%d body=%s, want 400 INVALID_REFERENCE naming it",
			personal.Code, personal.Body.String())
	}

	none := referenceTargetsRequest(t, handler, nil, "")
	if none.Code != http.StatusBadRequest || !strings.Contains(none.Body.String(), `"code":"INVALID_REFERENCE"`) {
		t.Fatalf("a read naming no reference answered status=%d body=%s, want 400 INVALID_REFERENCE",
			none.Code, none.Body.String())
	}

	shared := createSpecIssue(t, handler, "CORE", ":::requirement{#deadbeef-one}\nThe first requirement.\n:::\n\n"+
		":::requirement{#deadbeef-two}\nThe second requirement.\n:::\n")
	short := "dispatch://" + shared.Key + "/spec#b-deadbeef"
	answered := referenceTargetsRequest(t, handler, []string{short, reference}, "")
	if answered.Code != http.StatusOK {
		t.Fatalf("a set that holds a block prefix two blocks carry answered status=%d body=%s, want 200",
			answered.Code, answered.Body.String())
	}
	members := decodeBody[displaymodel.ReferenceTargets](t, answered).Targets
	wanted := []displaymodel.ReferenceTarget{
		{Ref: short, Kind: "block", Name: "", Gone: true, Ambiguous: true},
		{Ref: reference, Kind: "issue", Name: issue.Title, Status: issue.Status},
	}
	if !reflect.DeepEqual(members, wanted) {
		t.Fatalf("a set that holds a block prefix two blocks carry answered %#v, want %#v", members, wanted)
	}
	keys := decodeBody[struct {
		Targets []map[string]any `json:"targets"`
	}](t, answered).Targets
	if keys[0]["ambiguous"] != true {
		t.Errorf("the ambiguous member is %v, want the key ambiguous true", keys[0])
	}
	if _, carried := keys[1]["ambiguous"]; carried {
		t.Errorf("the other member is %v, want no key ambiguous", keys[1])
	}

	ambiguousTag := answered.Header().Get("ETag")
	uploadDocument(t, handler, "/api/v1/issues/"+shared.Key, "spec.md", ":::requirement{#cafe-one}\nThe only requirement.\n:::\n")
	cleared := referenceTargetsRequest(t, handler, []string{short, reference}, ambiguousTag)
	if cleared.Code != http.StatusOK || cleared.Header().Get("ETag") == ambiguousTag {
		t.Fatalf("once no block carries the prefix, the ambiguous answer's tag answered status=%d etag=%q (was %q), want the new answer under a new tag",
			cleared.Code, cleared.Header().Get("ETag"), ambiguousTag)
	}
	wanted[0].Ambiguous = false
	if members := decodeBody[displaymodel.ReferenceTargets](t, cleared).Targets; !reflect.DeepEqual(members, wanted) {
		t.Fatalf("once no block carries the prefix, the set answered %#v, want %#v", members, wanted)
	}
}

// A member naming a comment or an issue message, or the first block of one (#b-b1), carries its
// post's marks as every read of the post does, with trees and without. Before any correction no
// member carries a mark, each is named by its post's words, and each block's tree, for a caller
// that asked for trees, holds them. After the author's edit, which leaves the first block as it
// was, each member carries the edit's time, the block's name and tree as they were. After the
// delete no member gives a word of either post, with trees or without: a member naming the post
// keeps its place, not gone, named "" and carrying the delete's mark, and a member naming its
// block is gone, with no name and no tree and the same mark, as a block read of it is refused
// naming the deletion. Each still carries the time of the edit before the delete, whether the
// request names the post and its block (the whole set) or the blocks alone. The tag of a set
// naming the two blocks alone, which the edit leaves as they were, changes at the edit and again
// at the delete: a holder of the older tag is answered the new answer, never 304.
func TestReferenceTargetsMarkAnEditedPostAndGiveNoWordOfADeletedOne(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	const commentWords, messageWords = "zarquoncommentwords", "zarquonmessagewords"
	comment := createReferenceAPIComment(t, handler, issue.Key, commentWords+" first block.\n\nSecond block.")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": messageWords + " first block.\n\nSecond block."}, "alice")
	commentRef := "dispatch://" + issue.Key + "/comment/" + comment.ID
	messageRef := "dispatch://" + issue.Key + "/message/" + message.ID
	set := []string{commentRef, commentRef + "#b-b1", messageRef, messageRef + "#b-b1"}
	words := []string{commentWords, commentWords, messageWords, messageWords}
	blocks := []string{set[1], set[3]}

	// read is the answer to the whole set, as a caller given trees or given none is answered it,
	// and that answer's body.
	read := func(trees bool) ([]displaymodel.ReferenceTarget, string) {
		t.Helper()
		response := listRead(t, handler, referenceTargetsOf(set...), listReadOptions{trees: trees})
		if response.Code != http.StatusOK {
			t.Fatalf("read the set (trees %t): status=%d body=%s", trees, response.Code, response.Body.String())
		}
		members := decodeBody[displaymodel.ReferenceTargets](t, response).Targets
		if len(members) != len(set) {
			t.Fatalf("the set (trees %t) answered %#v, want one member per reference", trees, members)
		}
		return members, response.Body.String()
	}
	// changedBlocks reads the two blocks holding etag, and fails t unless it is answered the new
	// answer under a new tag, which it answers.
	changedBlocks := func(what, etag string) ([]displaymodel.ReferenceTarget, string) {
		t.Helper()
		response := referenceTargetsRequest(t, handler, blocks, etag)
		if response.Code != http.StatusOK || response.Header().Get("ETag") == etag {
			t.Fatalf("the blocks %s, read holding the tag before it, answered status=%d etag=%q (was %q), want the new answer under a new tag",
				what, response.Code, response.Header().Get("ETag"), etag)
		}
		return decodeBody[displaymodel.ReferenceTargets](t, response).Targets, response.Header().Get("ETag")
	}

	// standingTrees is each block member's tree before any correction, which the edit leaves as
	// it was.
	standingTrees := make([]string, len(set))
	for _, trees := range []bool{false, true} {
		members, _ := read(trees)
		for index, member := range members {
			if member.Gone || !strings.Contains(member.Name, words[index]) {
				t.Errorf("before any correction (trees %t) %s answered %#v, want its post's words", trees, set[index], member)
			}
			if member.EditedAt != nil || member.DeletedAt != nil || member.DeletedBy != nil {
				t.Errorf("before any correction (trees %t) %s carries a mark: %#v", trees, set[index], member)
			}
			if block := member.Kind == "block"; trees && block != strings.Contains(string(member.TextTree), words[index]) {
				t.Errorf("before any correction (trees %t) %s answered the tree %s, want its block's words in a block's tree alone", trees, set[index], member.TextTree)
			}
			if trees {
				standingTrees[index] = string(member.TextTree)
			}
		}
	}
	standingBlocks, standingTag := referenceTargets(t, handler, blocks)

	commentEdited := editThreadComment(t, handler, comment.ID, commentWords+" first block.\n\nSecond block, corrected.", "alice")
	messageEdited := editIssueMessage(t, handler, message.ID, messageWords+" first block.\n\nSecond block, corrected.", "alice").EditedAt
	if messageEdited == nil {
		t.Fatalf("the edit of the message answered no edited_at")
	}
	editedAt := []time.Time{commentEdited, commentEdited, *messageEdited, *messageEdited}
	for _, trees := range []bool{false, true} {
		members, _ := read(trees)
		for index, member := range members {
			if member.Gone || !strings.Contains(member.Name, words[index]) || member.DeletedAt != nil || member.DeletedBy != nil {
				t.Errorf("after the edit (trees %t) %s answered %#v, want its post's words and no delete mark", trees, set[index], member)
			}
			if member.EditedAt == nil || !member.EditedAt.Equal(editedAt[index]) {
				t.Errorf("after the edit (trees %t) %s carries edited_at %v, want the edit's time %s", trees, set[index], member.EditedAt, editedAt[index])
			}
			if trees && member.Kind == "block" && string(member.TextTree) != standingTrees[index] {
				t.Errorf("after the edit (trees %t) %s answered the tree %s, want the tree the edit left as it was, %s", trees, set[index], member.TextTree, standingTrees[index])
			}
		}
	}
	editedBlocks, editedTag := changedBlocks("after the edit", standingTag)
	for index, member := range editedBlocks {
		if member.Name != standingBlocks[index].Name {
			t.Errorf("after the edit %s is named %q, want the name the edit left as it was, %q", blocks[index], member.Name, standingBlocks[index].Name)
		}
	}

	commentDeleted := deleteThreadComment(t, handler, comment.ID, "alice").DeletedAt
	messageDeleted := deleteIssueMessage(t, handler, message.ID, "alice").DeletedAt
	if commentDeleted == nil || messageDeleted == nil {
		t.Fatalf("the deletes answered no mark: comment %v, message %v", commentDeleted, messageDeleted)
	}
	deletedAt := []time.Time{*commentDeleted, *commentDeleted, *messageDeleted, *messageDeleted}
	// deleteMarked fails t unless member, answered for ref after the delete in the read what names,
	// carries the edit before the delete at edited and alice's delete at deleted.
	deleteMarked := func(what, ref string, member displaymodel.ReferenceTarget, edited, deleted time.Time) {
		t.Helper()
		if member.EditedAt == nil || !member.EditedAt.Equal(edited) {
			t.Errorf("after the delete (%s) %s carries edited_at %v, want the edit's time %s", what, ref, member.EditedAt, edited)
		}
		if member.DeletedAt == nil || !member.DeletedAt.Equal(deleted) ||
			member.DeletedBy == nil || member.DeletedBy.Kind != "user" || member.DeletedBy.ID != "alice" {
			t.Errorf("after the delete (%s) %s carries the mark %v by %#v, want alice's delete at %s", what, ref, member.DeletedAt, member.DeletedBy, deleted)
		}
	}
	for _, trees := range []bool{false, true} {
		members, body := read(trees)
		for _, word := range []string{commentWords, messageWords} {
			if strings.Contains(body, word) {
				t.Errorf("after the delete (trees %t) the read gives the deleted words %q: %s", trees, word, body)
			}
		}
		for index, member := range members {
			if block := member.Kind == "block"; member.Gone != block || member.Name != "" || len(member.TextTree) != 0 {
				t.Errorf("after the delete (trees %t) %s answered %#v, want no name and no tree, the post in its place and its block gone", trees, set[index], member)
			}
			deleteMarked("the post and its block, trees "+strconv.FormatBool(trees), set[index], member, editedAt[index], deletedAt[index])
		}
	}
	deletedBlocks, _ := changedBlocks("after the delete", editedTag)
	if len(deletedBlocks) != len(blocks) {
		t.Fatalf("after the delete the blocks alone answered %#v, want one member per block", deletedBlocks)
	}
	for index, member := range deletedBlocks {
		if !member.Gone || member.Name != "" {
			t.Errorf("after the delete (the blocks alone) %s answered %#v, want it gone with no name", blocks[index], member)
		}
		deleteMarked("the blocks alone", blocks[index], member, editedAt[2*index+1], deletedAt[2*index+1])
	}
}

// A read under cited=include resolves recorded results in both passes: a result a ref names,
// then one a requested block cites, followed by a result nobody recorded, answered gone. The
// requested members stay unmarked, the cited ones are marked, and an unchanged read is 304.
func TestReferenceTargetsCitedResolveRequestedAndCitedRecordedResults(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	var results [2]string
	for index, check := range []string{rig.check, rig.secondCheck} {
		recorded := recordResult(t, rig.handler, rig.issue, resultBody(check, "pass", headCommit, nil))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a result for %s: status=%d body=%s", check, recorded.Code, recorded.Body.String())
		}
		results[index] = refs.StoreRef(refs.ResultNodeKind, decodeBody[recordedResult](t, recorded).Result.ID)
	}
	missing := refs.StoreRef(refs.ResultNodeKind, uuid.NewString())
	comment := createReferenceAPIComment(t, rig.handler, rig.issue, results[1]+" "+missing)
	block := "dispatch://" + rig.issue + "/comment/" + comment.ID + "#b-b1"
	target := referenceTargetsOf(results[0], block) + "&cited=include"
	response := listRead(t, rig.handler, target, listReadOptions{trees: true})
	etag := listETagOf(t, response, "requested and cited recorded results")
	members := decodeBody[referenceTargetsCited](t, response).Targets
	if len(members) != 4 {
		t.Fatalf("the read answered %+v, want the requested result and block, then the cited result and missing result", members)
	}
	for index, want := range []struct {
		ref   string
		kind  string
		cited bool
		gone  bool
	}{
		{results[0], refs.ResultNodeKind, false, false},
		{block, "block", false, false},
		{results[1], refs.ResultNodeKind, true, false},
		{missing, refs.ResultNodeKind, true, true},
	} {
		if got := members[index]; got.Ref != want.ref || got.Kind != want.kind || got.Cited != want.cited || got.Gone != want.gone {
			t.Errorf("member %d is %+v, want ref=%s kind=%s cited=%t gone=%t", index, got, want.ref, want.kind, want.cited, want.gone)
		}
	}
	requireNotModified(t, listRead(t, rig.handler, target, listReadOptions{trees: true, etag: etag}), etag, "unchanged requested and cited recorded results")
}

// Under cited=include an answer carries at most referenceTargetsCitedMax members that its blocks
// cite. A requirement whose words cite that many addresses no ref names, of issues nobody holds,
// is answered with each of them after itself, in the order its words write them, each of kind
// issue, gone and marked cited, and itself unmarked. One whose words cite one more is refused 400
// CAP_EXCEEDED naming the count and the cap, so no address it cites is dropped in silence.
func TestReferenceTargetsCitedRefuseAnAnswerPastTheCitedCap(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	cites := func(count int) []string {
		addresses := make([]string, count)
		for index := range addresses {
			addresses[index] = "dispatch://CORE-" + strconv.Itoa(1000+index)
		}
		return addresses
	}
	atCap, pastCap := cites(referenceTargetsCitedMax), cites(referenceTargetsCitedMax+1)
	issue := createSpecIssue(t, handler, "CORE",
		":::requirement{#at-cap}\nIt cites "+strings.Join(atCap, " ")+".\n:::\n\n"+
			":::requirement{#past-cap}\nIt cites "+strings.Join(pastCap, " ")+".\n:::\n")
	read := func(block string) *httptest.ResponseRecorder {
		t.Helper()
		target := referenceTargetsOf("dispatch://"+issue.Key+"/spec#b-"+block) + "&cited=include"
		return listRead(t, handler, target, listReadOptions{trees: true})
	}

	at := read("at-cap")
	if at.Code != http.StatusOK {
		t.Fatalf("a block citing %d addresses answered status=%d body=%s, want 200", referenceTargetsCitedMax, at.Code, at.Body.String())
	}
	members := decodeBody[referenceTargetsCited](t, at).Targets
	if len(members) != 1+referenceTargetsCitedMax || members[0].Cited || members[0].Kind != "block" {
		t.Fatalf("a block citing %d addresses answered %d members, the first %+v: want the block unmarked and then each address",
			referenceTargetsCitedMax, len(members), members[0])
	}
	for index, address := range atCap {
		if member := members[index+1]; member.Ref != address || !member.Cited || !member.Gone || member.Kind != "issue" {
			t.Fatalf("cited member %d is %+v, want %s of kind issue, gone and cited", index, member, address)
		}
	}

	past := read("past-cap")
	count := strconv.Itoa(referenceTargetsCitedMax + 1)
	want := "cite " + count + " addresses no ref names, 1 over the " + strconv.Itoa(referenceTargetsCitedMax)
	if past.Code != http.StatusBadRequest || !strings.Contains(past.Body.String(), `"code":"CAP_EXCEEDED"`) ||
		!strings.Contains(past.Body.String(), want) {
		t.Fatalf("a block citing %s addresses answered status=%d body=%s, want 400 CAP_EXCEEDED naming %q",
			count, past.Code, past.Body.String(), want)
	}
}
