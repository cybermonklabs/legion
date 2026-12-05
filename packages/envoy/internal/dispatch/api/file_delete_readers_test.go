package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests of this file hold each read of a file's deleted mark that the artifact column list
// (docs.ArtifactColumns) does not make, each in a row named after it: the graph node of an
// artifact (refs' loadArtifactNodes, TestFileDeleteReferences), the batched reference read
// (refs.TargetName and the pinned version's mark, TestFileDeleteReferences), an issue's references
// read (loadArtifactsByRefKey, TestFileDeleteReferences), a project file's summary
// (getProjectDocumentSummary, TestFileDeleteProjectFile), the caller's document marks
// (documentMarksQuery, TestFileDeleteProjectFile) and a result's screenshots
// (refuseResultScreenshots, TestFileDeleteScreenshot). Three reads hold a document's mark alone,
// each in a row of TestFileDeleteProjectFile with its reason: the owner check of a write keyed by
// an ask or a comment (owner.go's ownerStatus, which refuses no file's mark there), the document a
// transition of an ask writes (asks.go's readAskForTransition), and a project's count of open asks
// (projects.go's projectOpenAsksJoin).

// fileDeleteScreenshot is one entry of the screenshots member of an image's references answer (GET
// /api/v1/artifacts/{id}/references, and /api/v2's with direction=in) as the wire carries it.
type fileDeleteScreenshot struct {
	ResultID      string `json:"result_id"`
	IssueKey      string `json:"issue_key"`
	CheckIssueKey string `json:"check_issue_key"`
	CheckBlockID  string `json:"check_block_id"`
	Ref           string `json:"ref"`
	Screenshot    string `json:"screenshot"`
}

// fileDeleteCiting is one item an artifact's references answer lists citing it (referenced_by at
// /api/v1, an item of direction=in at /api/v2) as the wire carries it: its id, and ref, the
// dispatch:// reference Dispatch built for it.
type fileDeleteCiting struct {
	ID  string `json:"id"`
	Ref string `json:"ref"`
}

// fileReferencesAnswer is an artifact's references answer, at either version of the API, as the
// tests of a file's links read it: the id of each item it lists citing the artifact, sorted, the
// ref each carries by its id, and its screenshots member, nil where the answer carries none.
type fileReferencesAnswer struct {
	citing      []string
	refs        map[string]string
	screenshots *[]fileDeleteScreenshot
}

// readFileReferences reads GET /api/<version>/artifacts/{id}/references as alice, the items citing
// the artifact (referenced_by at /api/v1, the items of direction=in at /api/v2) and its
// screenshots (decodeFileReferences).
func readFileReferences(t *testing.T, handler http.Handler, version, id string) fileReferencesAnswer {
	t.Helper()
	return decodeFileReferences(t, "read the references of "+id+" at /api/"+version,
		dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/artifacts/"+id+"/references", nil, "alice"))
}

// decodeFileReferences reads response, an answer of GET /api/<version>/artifacts/{id}/references,
// as the items it lists citing the artifact, with the ref of each, and its screenshots, failing
// the test where it is not 200.
func decodeFileReferences(t *testing.T, what string, response *httptest.ResponseRecorder) fileReferencesAnswer {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	var answer struct {
		ReferencedBy []fileDeleteCiting      `json:"referenced_by"`
		Items        []fileDeleteCiting      `json:"items"`
		Screenshots  *[]fileDeleteScreenshot `json:"screenshots"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%s: decode %v: %s", what, err, response.Body.String())
	}
	var citing []string
	refs := map[string]string{}
	for _, row := range append(answer.ReferencedBy, answer.Items...) {
		citing = append(citing, row.ID)
		refs[row.ID] = row.Ref
	}
	slices.Sort(citing)
	return fileReferencesAnswer{citing: citing, refs: refs, screenshots: answer.Screenshots}
}

// postedID sends a create to path as alice and answers the id of what it created (createdID),
// failing the test where it does not answer 201.
func postedID(t *testing.T, handler http.Handler, path string, body map[string]any) string {
	t.Helper()
	return createdID(t, dispatchRequest(t, handler, http.MethodPost, path, body, "alice"))
}

// recordScreenshotResult records a pass of check k1 (twoChecks) on issue at /api/<version> as
// alice, its screenshots those given.
func recordScreenshotResult(t *testing.T, handler http.Handler, version, issue string, screenshots ...string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+issue+"/results", map[string]any{
		"check": "k1", "verdict": "pass", "commit": headCommit, "screenshots": screenshots,
	}, "alice")
}

// recordedScreenshotResult is recordScreenshotResult that must be recorded, answering the result's
// id.
func recordedScreenshotResult(t *testing.T, handler http.Handler, version, issue string, screenshots ...string) string {
	t.Helper()
	response := recordScreenshotResult(t, handler, version, issue, screenshots...)
	if response.Code != http.StatusCreated {
		t.Fatalf("record a result on %s at /api/%s naming %v: status=%d body=%s", issue, version, screenshots, response.Code, response.Body.String())
	}
	return decodeBody[recordedResult](t, response).Result.ID
}

// checkResultCount is how many check results the database holds of issue, and how many
// result.recorded events its history holds: the record of a refused result changes neither.
func checkResultCount(t *testing.T, database *store.Store, issue string) (results, events int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*)::int from check_results where issue_key = $1 or check_issue_key = $1),
		       (select count(*)::int from events where issue_key = $1 and type = 'result.recorded')
	`, issue).Scan(&results, &events); err != nil {
		t.Fatalf("count the results of %s: %v", issue, err)
	}
	return results, events
}

// newestMark is when the newest version of artifactID was deleted, the file's own mark once its
// delete took every version, failing the test where that version is live.
func newestMark(t *testing.T, database *store.Store, artifactID string) time.Time {
	t.Helper()
	versions := fileVersionRows(t, database, artifactID)
	if len(versions) == 0 || versions[len(versions)-1].DeletedAt == nil {
		t.Fatalf("the newest version of %s is live: %+v", artifactID, versions)
	}
	return *versions[len(versions)-1].DeletedAt
}

// tombstoneUnderLock makes every live version of artifactID a tombstone by user alice inside tx,
// with the whole delete's own statement (fileTombstonesWrite), and commits tx, which holds the
// owner lock a waiting write queued behind, so that write takes the lock after the delete
// committed.
func tombstoneUnderLock(t *testing.T, ctx context.Context, tx pgx.Tx, artifactID string) {
	t.Helper()
	if _, err := tx.Exec(ctx, fileTombstonesWrite, artifactID, []byte(`{"kind": "user", "id": "alice"}`)); err != nil {
		t.Fatalf("delete the versions of %s under the held lock: %v", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the delete of %s: %v", artifactID, err)
	}
}

// TestFileDeleteTheRefusal: a file or an image a delete took, and one version of a live file, are
// refused 410 ARTIFACT_DELETED at /api/v1 and /api/v2 alike, with the body a deleted document
// gets - code, error, deleted_at, deleted_by - and Cache-Control: no-store, the error in the
// spec's words naming no way back: `<name> was deleted by <kind> <id> at <time>.`, and for a
// version `Version <N> of <name> was deleted by ...`, whose body names the version too. A deleted
// document's refusal keeps its own words, which name the restore. A write keyed by a deleted
// image, a result whose screenshot names it, is refused alike (refuseResultScreenshots).
func TestFileDeleteTheRefusal(t *testing.T) {
	t.Parallel()
	f := newFileDeleteFixture(t, "FDRT", false)
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.issue, "verification.md", twoChecks)
	document := uploadDocument(t, f.handler, "/api/v1/issues/"+f.issue, "notes.md", "# Notes\n\nOne.\n").Artifact
	f.deleteSubjects(t)
	removedDocument(t, f.handler, document.ID)

	for _, version := range []string{"v1", "v2"} {
		for _, subject := range f.subjects {
			requireFileDeletedAnswer(t, "GET /api/"+version+"/artifacts/{id} of "+subject.what,
				dispatchRequest(t, f.handler, http.MethodGet, "/api/"+version+"/artifacts/"+subject.deleted.ID, nil, "alice"),
				subject.deleted.Name, subject.deletedAt, 0)
			requireFileDeletedAnswer(t, "GET /api/"+version+"/artifacts/{id}/versions/1 of the twin of "+subject.what,
				dispatchRequest(t, f.handler, http.MethodGet, "/api/"+version+"/artifacts/"+subject.live.ID+"/versions/1", nil, "alice"),
				subject.live.Name, subject.versionAt, 1)
		}
		requireDeletedAnswer(t, "GET /api/"+version+"/artifacts/{id} of a deleted document",
			dispatchRequest(t, f.handler, http.MethodGet, "/api/"+version+"/artifacts/"+document.ID, nil, "alice"))
	}

	// The record of a result refuses a screenshot of the deleted image in the same body and words,
	// at both versions, and records nothing.
	image := f.subjects[1]
	if !strings.HasSuffix(image.deleted.Name, ".png") || image.deleted.IssueKey == nil {
		t.Fatalf("the fixture's second subject is %+v, want the issue's image", image.deleted)
	}
	results, events := checkResultCount(t, f.database, f.issue)
	for _, version := range []string{"v1", "v2"} {
		requireFileDeletedAnswer(t, "POST /api/"+version+"/issues/{key}/results naming the deleted image",
			recordScreenshotResult(t, f.handler, version, f.issue, "dispatch://"+f.issue+"/artifact/"+image.deleted.Slug),
			image.deleted.Name, image.deletedAt, 0)
	}
	if again, appended := checkResultCount(t, f.database, f.issue); again != results || appended != events {
		t.Errorf("the refused records wrote %d results and %d events, want none", again-results, appended-events)
	}
}

// TestFileDeleteReferences: a file's delete takes no reference to it and marks each read of it.
// GET /api/v1/references?to=dispatch://<issue> keeps the attached_to edge of the issue's deleted
// file and image and marks their node with who deleted them and when (loadArtifactNodes), as it
// marks a deleted document's, and leaves the node of a live twin whose version 1 is deleted
// unmarked. GET /api/v1/reference-targets answers a deleted file or image gone, with its name and
// its mark (refs.TargetName), and so a reference pinned to any version of it; a reference pinned to
// a version of a live file that a delete took is gone with that version's mark, as `@v<N>` and as a
// dashboard page's ?v= or ?version= pin it; a reference to the live file, or pinned to its live
// version or to a version it does not have, is live; a deleted document is not gone and carries its
// mark. GET /api/v1/issues/{key}/references of an issue that links each file reads each deleted
// file as a member and as a link carrying its mark (loadArtifactsByRefKey, loadArtifactNodes), and
// each twin with none.
func TestFileDeleteReferences(t *testing.T) {
	t.Parallel()
	f := newFileDeleteFixture(t, "FDRR", false)
	document := uploadDocument(t, f.handler, "/api/v1/issues/"+f.issue, "notes.md", "# Notes\n\nOne.\n").Artifact
	linker := issueIn(t, f.handler, f.project, "The issue that links the files")
	refOf := func(artifact model.Artifact) string {
		if artifact.IssueKey != nil {
			return "dispatch://" + *artifact.IssueKey + "/artifact/" + artifact.Slug
		}
		return "dispatch://" + f.project + "/artifact/" + artifact.Slug
	}
	var links []string
	for _, subject := range f.subjects {
		links = append(links, refOf(subject.deleted), refOf(subject.live))
	}
	comment := postedID(t, f.handler, "/api/v1/issues/"+linker+"/comments", map[string]any{
		"body": "The files: " + strings.Join(links, " and ") + ".",
	})
	for _, link := range links {
		awaitLinked(t, f.handler, link, comment)
	}
	f.deleteSubjects(t)
	removedDocument(t, f.handler, document.ID)
	documentMarked, _ := deletedMark(t, f.database, document.ID)
	if documentMarked == nil {
		t.Fatalf("the deleted document %s carries no mark", document.ID)
	}
	documentAt := *documentMarked

	t.Run("loadArtifactNodes: GET /api/v1/references?to=dispatch://<issue>", func(t *testing.T) {
		nodes := map[string]model.GraphNode{}
		for _, edge := range graphEdges(t, f.handler, url.Values{"to": {"dispatch://" + f.issue}}).Edges {
			if edge.Kind == "attached_to" && edge.Node.Kind == "artifact" {
				nodes[edge.Node.ID] = edge.Node
			}
		}
		for _, subject := range f.subjects {
			if subject.deleted.IssueKey == nil {
				continue
			}
			node, kept := nodes[subject.deleted.ID]
			if !kept || node.DeletedAt == nil || !node.DeletedAt.Equal(subject.deletedAt) || node.DeletedBy == nil ||
				node.DeletedBy.Kind != "user" || node.DeletedBy.ID != "alice" {
				t.Errorf("the attached_to edge of %s, which its delete took, is %+v (kept %t), want it kept with the mark at %s by user alice",
					subject.what, node, kept, subject.deletedAt.Format(time.RFC3339Nano))
			}
			if twin, kept := nodes[subject.live.ID]; !kept || twin.DeletedAt != nil || twin.DeletedBy != nil {
				t.Errorf("the attached_to edge of the twin of %s is %+v (kept %t), want it kept with no mark", subject.what, twin, kept)
			}
		}
		if node, kept := nodes[document.ID]; !kept || node.DeletedAt == nil || !node.DeletedAt.Equal(documentAt) {
			t.Errorf("the attached_to edge of the deleted document is %+v (kept %t), want its mark at %s", node, kept, documentAt)
		}
	})

	t.Run("refs.TargetName and the pinned version: GET /api/v1/reference-targets", func(t *testing.T) {
		type wanted struct {
			ref  string
			name string
			gone bool
			at   *time.Time
		}
		var rows []wanted
		for _, subject := range f.subjects {
			deleted, live := refOf(subject.deleted), refOf(subject.live)
			page := testServerURL + "/issues/" + f.issue + "/artifacts/" + subject.live.Slug + "?v=1"
			if subject.live.IssueKey == nil {
				page = testServerURL + "/projects/" + f.project + "/documents/" + subject.live.Slug + "?version=1"
			}
			rows = append(rows,
				wanted{deleted, subject.deleted.Name, true, &subject.deletedAt},
				wanted{deleted + "@v1", subject.deleted.Name, true, &subject.deletedAt},
				wanted{deleted + "@v2", subject.deleted.Name, true, &subject.deletedAt},
				wanted{live, subject.live.Name, false, nil},
				wanted{live + "@v1", subject.live.Name, true, &subject.versionAt},
				wanted{page, subject.live.Name, true, &subject.versionAt},
				wanted{live + "@v2", subject.live.Name, false, nil},
				wanted{live + "@v3", subject.live.Name, false, nil},
			)
		}
		documentRef := "dispatch://" + f.issue + "/artifact/" + document.Slug
		rows = append(rows,
			wanted{documentRef, document.Name, false, &documentAt},
			wanted{documentRef + "@v1", document.Name, false, &documentAt},
		)
		references := make([]string, len(rows))
		for index, row := range rows {
			references[index] = row.ref
		}
		targets, _ := referenceTargets(t, f.handler, references)
		if len(targets) != len(rows) {
			t.Fatalf("the read answered %d members for %d references", len(targets), len(rows))
		}
		for index, row := range rows {
			target := targets[index]
			marked := row.at != nil
			if target.Ref != row.ref || target.Kind != "artifact" || target.Name != row.name || target.Gone != row.gone ||
				(target.DeletedAt != nil) != marked || (marked && !target.DeletedAt.Equal(*row.at)) ||
				(target.DeletedBy != nil) != marked || (marked && (target.DeletedBy.Kind != "user" || target.DeletedBy.ID != "alice")) {
				t.Errorf("%s answers %+v (deleted_by %+v), want the artifact %q gone %t and marked %t at %v by user alice",
					row.ref, target, target.DeletedBy, row.name, row.gone, marked, row.at)
			}
		}
	})

	t.Run("loadArtifactsByRefKey: GET /api/v1/issues/{key}/references", func(t *testing.T) {
		response := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+linker+"/references", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the references of %s: status=%d body=%s", linker, response.Code, response.Body.String())
		}
		read := decodeBody[struct {
			Members []model.ReferenceMember `json:"members"`
			Links   []struct {
				Node model.GraphNode `json:"node"`
			} `json:"links"`
		}](t, response)
		members, nodes := map[string]model.Artifact{}, map[string]model.GraphNode{}
		for _, member := range read.Members {
			members[member.Artifact.ID] = member.Artifact
		}
		for _, link := range read.Links {
			nodes[link.Node.ID] = link.Node
		}
		for _, subject := range f.subjects {
			member, listed := members[subject.deleted.ID]
			if !listed || member.DeletedAt == nil || !member.DeletedAt.Equal(subject.deletedAt) || member.DeletedBy == nil || member.DeletedBy.ID != "alice" {
				t.Errorf("the member of %s, which its delete took, is %+v (listed %t), want it with the mark at %s by alice",
					subject.what, member, listed, subject.deletedAt.Format(time.RFC3339Nano))
			}
			if node, linked := nodes[subject.deleted.ID]; !linked || node.DeletedAt == nil || !node.DeletedAt.Equal(subject.deletedAt) {
				t.Errorf("the link to %s, which its delete took, is %+v (linked %t), want it with the mark", subject.what, node, linked)
			}
			if twin, listed := members[subject.live.ID]; !listed || twin.DeletedAt != nil || twin.DeletedBy != nil {
				t.Errorf("the member of the twin of %s is %+v (listed %t), want it with no mark", subject.what, twin, listed)
			}
			if twin, linked := nodes[subject.live.ID]; !linked || twin.DeletedAt != nil {
				t.Errorf("the link to the twin of %s is %+v (linked %t), want it with no mark", subject.what, twin, linked)
			}
		}
	})
}

// TestFileDeleteLinkedItems: the references answer of an image (GET
// /api/v1/artifacts/{id}/references, and /api/v2's with direction=in) lists the comment, the
// message and the document that link to it, and under screenshots each check result whose
// screenshots name it, newest first: a result recorded on the image's issue, and one recorded on a
// child issue against a check of the image's issue that names the image pinned to its version 1,
// each with its id, its issue, its check's issue and block id, the reference of that check block
// and the screenshot as the result wrote it. A result naming another image is not listed. A file,
// a document and an image of a project, which no result can name, answer no screenshots member,
// and the project's image an empty one. The answer is the same after the image's delete, which
// changes no record that links to it.
func TestFileDeleteLinkedItems(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "FDLI", "An image many things name", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	verification := uploadDocument(t, handler, owner, "verification.md", twoChecks).Artifact
	image := uploadImage(t, handler, issue, "diagram.png", "pixels").Artifact
	other := uploadImage(t, handler, issue, "other.png", "other pixels").Artifact
	file := uploadVersions(t, handler, owner, "log.txt", "text/plain", []byte("A log.\n"))
	projectImage := uploadVersions(t, handler, "/api/v1/projects/FDLI", "logo.png", "image/png", pngBytes("logo"))
	child := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "FDLI", "title": "A child that records against its parent's check", "parent": issue, "force": true}, "alice")).Key
	ref := "dispatch://" + issue + "/artifact/" + image.Slug

	comment := postedID(t, handler, owner+"/comments", map[string]any{"body": "The diagram is at " + ref + "."})
	message := postedID(t, handler, owner+"/messages", map[string]any{"body": "See " + ref + " before the review."})
	document := uploadDocument(t, handler, owner, "design.md", "# Design\n\n![The diagram]("+ref+")\n").Artifact
	for _, link := range []string{comment, message, document.ID} {
		awaitLinked(t, handler, ref, link)
	}
	own := recordedScreenshotResult(t, handler, "v1", issue, ref)
	recordedScreenshotResult(t, handler, "v1", issue, "dispatch://"+issue+"/artifact/"+other.Slug)
	fromChild := recordedScreenshotResult(t, handler, "v2", child, ref+"@v1")

	check := "dispatch://" + issue + "/artifact/" + verification.Slug + "#b-k1"
	wantCiting := []string{comment, message, document.ID}
	slices.Sort(wantCiting)
	wantScreenshots := []fileDeleteScreenshot{
		{ResultID: fromChild, IssueKey: child, CheckIssueKey: issue, CheckBlockID: "k1", Ref: check, Screenshot: ref + "@v1"},
		{ResultID: own, IssueKey: issue, CheckIssueKey: issue, CheckBlockID: "k1", Ref: check, Screenshot: ref},
	}
	requireLinkedItems := func(t *testing.T, when string) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			read := readFileReferences(t, handler, version, image.ID)
			if !slices.Equal(read.citing, wantCiting) {
				t.Errorf("%s, the image's references at /api/%s list %v as citing it, want the comment, the message and the document %v",
					when, version, read.citing, wantCiting)
			}
			if read.screenshots == nil || !slices.Equal(*read.screenshots, wantScreenshots) {
				t.Errorf("%s, the image's screenshots at /api/%s are %+v, want %+v", when, version, read.screenshots, wantScreenshots)
			}
		}
	}
	requireLinkedItems(t, "before the delete")
	for _, version := range []string{"v1", "v2"} {
		for _, none := range []struct{ what, id string }{
			{"a file", file.ID},
			{"a document", document.ID},
		} {
			if read := readFileReferences(t, handler, version, none.id); read.screenshots != nil {
				t.Errorf("the references of %s at /api/%s carry screenshots %+v, want no such member", none.what, version, *read.screenshots)
			}
		}
		if read := readFileReferences(t, handler, version, projectImage.ID); read.screenshots == nil || len(*read.screenshots) != 0 {
			t.Errorf("the references of a project's image at /api/%s carry screenshots %v, want an empty list", version, read.screenshots)
		}
	}
	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+image.ID+"/references?direction=out", nil, "alice"); response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"screenshots"`) {
		t.Errorf("the image's references at /api/v2 with direction=out: status=%d body=%s, want 200 with no screenshots, which cite the image",
			response.Code, response.Body.String())
	}

	requireDeleteAnswered(t, "delete the image", dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+image.ID, nil, "alice"))
	requireLinkedItems(t, "after the delete")
}

// TestFileDeleteLinkedItemRefs: each item an artifact's references answer lists citing it carries
// ref, the dispatch:// reference Dispatch built for it (refs.ReferencedBy, from the graph node's
// own Ref), at /api/v1 and at /api/v2, which the page links and dispatch artifact-delete prints. A
// project file is cited by a comment and an ask of a project document, which name no issue and
// are addressed under that document (dispatch://<project>/artifact/<slug>/comment/<id>), by the
// document itself, addressed under its project, and by a comment of an issue, addressed under its
// issue. The answer is the same after the file's delete, which changes no record that links to it.
func TestFileDeleteLinkedItemRefs(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	const project = "FDIR"
	issue := createInteractionIssue(t, handler, project, "A project file things link to", "The spec.\n").Key
	projectOwner := "/api/v1/projects/" + project
	file := uploadVersions(t, handler, projectOwner, "rubric.tar.gz", "application/gzip", []byte("A rubric.\n"))
	ref := "dispatch://" + project + "/artifact/" + file.Slug

	document := uploadDocument(t, handler, projectOwner, "runbook.md", "# Runbook\n\nThe rubric is "+ref+".\n").Artifact
	comment := postedID(t, handler, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "The rubric is at " + ref + "."})
	ask := postedID(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Do we keep " + ref + "?", "options": []map[string]any{{"label": "Keep"}, {"label": "Drop"}},
	})
	issueComment := postedID(t, handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "See " + ref + " before the review."})
	for _, link := range []string{document.ID, comment, ask, issueComment} {
		awaitLinked(t, handler, ref, link)
	}

	under := "dispatch://" + project + "/artifact/" + document.Slug
	want := map[string]string{
		document.ID:  under,
		comment:      under + "/comment/" + comment,
		ask:          under + "/ask/" + ask,
		issueComment: "dispatch://" + issue + "/comment/" + issueComment,
	}
	requireRefs := func(t *testing.T, when string) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			if read := readFileReferences(t, handler, version, file.ID); !maps.Equal(read.refs, want) {
				t.Errorf("%s, the items citing the file at /api/%s carry the refs %v, want %v", when, version, read.refs, want)
			}
		}
	}
	requireRefs(t, "before the delete")
	requireDeleteAnswered(t, "delete the project's file", dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+file.ID, nil, "alice"))
	requireRefs(t, "after the delete")
}

// TestFileDeleteLinkedItemsOfAPrivateIssue: an image's references answer holds both the items
// citing it (referenced_by at /api/v1, items at /api/v2) and its screenshots member to the
// private-project rule (seenBy): a credential naming one project sees no citing item of a private
// project it does not name, and no check result recorded on, or proving a check of, an issue of
// such a project, so such a caller learns neither a private document's slug in ref nor a private
// issue's key or check block. The image, of an issue of a public project, is named by three
// results: one recorded on the image's issue against a check of its parent, an issue of a private
// project; one recorded on a child of the image's issue in that private project against a check of
// the image's issue; and one recorded on the image's issue against its own check. It is also cited
// by a comment on its own issue and a comment on a document of the private project. At /api/v1 and
// /api/v2, a token naming the image's project reads the third result and the public comment alone,
// with no private document slug in the answer; a token naming the private project, and a person
// who can read both, read all three results and both citing comments.
func TestFileDeleteLinkedItemsOfAPrivateIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "A private parent whose check names an image", map[string]any{"spec": "# Spec"})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", twoChecks)
	own := rig.issue(t, brokerTestProject, "An image a private issue's results name", map[string]any{"parent": parent})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+own, "verification.md", strings.ReplaceAll(twoChecks, "{#k1", "{#k3"))
	child := rig.issue(t, privateTestProject, "A private child that records on its parent's check", map[string]any{"parent": own})
	image := uploadImage(t, rig.handler, own, "diagram.png", "pixels").Artifact
	ref := "dispatch://" + own + "/artifact/" + image.Slug
	// record records a pass of check on issue as alice, its one screenshot the image, and answers
	// the result's id.
	record := func(issue, check string) string {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
			"check": check, "verdict": "pass", "commit": headCommit, "screenshots": []string{ref},
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("record a result of %s on %s naming %s: status=%d body=%s", check, issue, ref, response.Code, response.Body.String())
		}
		return decodeBody[recordedResult](t, response).Result.ID
	}
	onPrivateCheck := record(own, "k1")
	fromPrivateIssue := record(child, "k3")
	onOwnCheck := record(own, "k3")
	privateDoc := uploadDocument(t, rig.handler, "/api/v1/projects/"+privateTestProject, "secret-notes.md", "# Secret notes\n").Artifact
	privateComment := postedID(t, rig.handler, "/api/v1/artifacts/"+privateDoc.ID+"/comments", map[string]any{
		"body": "The image is " + ref + ".",
	})
	ownComment := postedID(t, rig.handler, "/api/v1/issues/"+own+"/comments", map[string]any{
		"body": "Our own comment on " + ref + ".",
	})
	for _, link := range []string{privateComment, ownComment} {
		awaitLinked(t, rig.handler, ref, link)
	}
	rig.makePrivate(t)

	everyShot := []string{onOwnCheck, fromPrivateIssue, onPrivateCheck}
	bothCiting := []string{ownComment, privateComment}
	slices.Sort(bothCiting)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/artifacts/" + image.ID + "/references"
		for _, reader := range []struct {
			name       string
			read       func() *httptest.ResponseRecorder
			wantShots  []string
			wantCiting []string
		}{
			{"a token naming the image's project alone", func() *httptest.ResponseRecorder {
				return rig.send(t, scopedToken, http.MethodGet, path, nil)
			}, []string{onOwnCheck}, []string{ownComment}},
			{"a token naming the private project", func() *httptest.ResponseRecorder {
				return rig.send(t, namingToken, http.MethodGet, path, nil)
			}, everyShot, bothCiting},
			{"a person", func() *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
			}, everyShot, bothCiting},
		} {
			read := decodeFileReferences(t, "GET "+path+" as "+reader.name, reader.read())
			var listed []string
			if read.screenshots != nil {
				for _, shot := range *read.screenshots {
					listed = append(listed, shot.ResultID)
				}
			}
			if read.screenshots == nil || !slices.Equal(listed, reader.wantShots) {
				t.Errorf("GET %s as %s lists the screenshots of the results %v, want %v", path, reader.name, listed, reader.wantShots)
			}
			if !slices.Equal(read.citing, reader.wantCiting) {
				t.Errorf("GET %s as %s lists the citing items %v (refs %v), want %v", path, reader.name, read.citing, read.refs, reader.wantCiting)
			}
			if slices.Contains(reader.wantCiting, privateComment) && read.refs[privateComment] != "dispatch://"+privateTestProject+"/artifact/"+privateDoc.Slug+"/comment/"+privateComment {
				t.Errorf("GET %s as %s answers ref %q for the private comment, want its project-document ref", path, reader.name, read.refs[privateComment])
			}
		}
	}
}

// TestFileDeleteScreenshot: the record of a result refuses a screenshot of an image a delete took
// 410 ARTIFACT_DELETED (refuseResultScreenshots), at /api/v1 and /api/v2, by its reference as
// written and pinned to a version, on the image's issue and on a child issue recording against a
// check of the image's issue, and records nothing; a screenshot that names no image document is
// refused 400 RESULT_INPUT first, as it is beside a live image. A result recorded before the
// delete keeps its screenshot, and a live image is taken. A screenshot pinned to a version of a
// live image that a delete took is refused 410 in the version's words, its body naming the
// version, and one pinned to its live version, or naming it unpinned, is taken. A delete that
// commits while the record waits for the issue's owner lock is read under that lock: the record is
// refused. An upload under the deleted image's name makes it live, and its screenshot is taken
// again, where one pinned to a version the delete took is still refused.
func TestFileDeleteScreenshot(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "FDSS", "Screenshots of deleted images", "The spec.\n").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	child := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "FDSS", "title": "A child", "parent": issue, "force": true}, "alice")).Key
	image := uploadImage(t, handler, issue, "diagram.png", "pixels").Artifact
	kept := uploadImage(t, handler, issue, "kept.png", "kept pixels").Artifact
	ref, keptRef := "dispatch://"+issue+"/artifact/"+image.Slug, "dispatch://"+issue+"/artifact/"+kept.Slug
	before := recordedScreenshotResult(t, handler, "v1", issue, ref)

	requireDeleteAnswered(t, "delete the image", dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+image.ID, nil, "alice"))
	at := newestMark(t, database, image.ID)

	results, events := checkResultCount(t, database, issue)
	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct {
			what, on    string
			screenshots []string
		}{
			{"the image on its issue", issue, []string{ref}},
			{"the image pinned to its version 1", issue, []string{ref + "@v1"}},
			{"the image beside a live one", issue, []string{keptRef, ref}},
			{"the image of the check's issue, from a child", child, []string{ref}},
		} {
			requireFileDeletedAnswer(t, "POST /api/"+version+"/issues/{key}/results naming "+row.what,
				recordScreenshotResult(t, handler, version, row.on, row.screenshots...), image.Name, at, 0)
		}
		requireMarkWriteRefused(t, "a screenshot of the deleted image beside one that names no image at /api/"+version,
			recordScreenshotResult(t, handler, version, issue, ref, "dispatch://"+issue+"/artifact/no-such-png"),
			http.StatusBadRequest, "RESULT_INPUT")
	}
	if again, appended := checkResultCount(t, database, issue); again != results || appended != events {
		t.Errorf("the refused records wrote %d results and %d events, want none", again-results, appended-events)
	}

	recordedScreenshotResult(t, handler, "v2", issue, keptRef)
	stored := resultRead(t, readResults(t, handler, issue), "k1", before)
	if !slices.Equal(stored.Screenshots, []string{ref}) {
		t.Errorf("the result recorded before the delete reads screenshots %v, want %v as it was recorded", stored.Screenshots, []string{ref})
	}

	t.Run("a delete that commits while the record waits for the owner lock", func(t *testing.T) {
		raced := uploadImage(t, handler, issue, "raced.png", "raced pixels").Artifact
		racedRef := "dispatch://" + issue + "/artifact/" + raced.Slug
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
			t.Fatalf("hold the issue's owner lock: %v", err)
		}
		callHandler, callPID := oneConnectionHandler(t, deps)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- recordScreenshotResult(t, callHandler, "v1", issue, racedRef) }()
		if response, early := storetest.WaitForQueuedBehind(t, tx, callPID, answered); early {
			t.Fatalf("the record answered %d before it queued behind the issue's owner lock: %s", response.Code, response.Body.String())
		}
		results, events := checkResultCount(t, database, issue)
		tombstoneUnderLock(t, ctx, tx, raced.ID)
		response := testwait.Receive(t, "the record once the issue's owner lock was free", answered)
		requireFileDeletedAnswer(t, "the record racing a committed delete", response, raced.Name, newestMark(t, database, raced.ID), 0)
		if again, appended := checkResultCount(t, database, issue); again != results || appended != events {
			t.Errorf("the refused record wrote %d results and %d events, want none", again-results, appended-events)
		}
	})

	t.Run("a screenshot pinned to a version a delete took of a live image", func(t *testing.T) {
		versioned := uploadImage(t, handler, issue, "versioned.png", "first pixels").Artifact
		if again := uploadImage(t, handler, issue, "versioned.png", "second pixels").Artifact; again.ID != versioned.ID {
			t.Fatalf("the second upload of versioned.png made %s, want version 2 of %s", again.ID, versioned.ID)
		}
		requireDeleteAnswered(t, "delete version 1 of the image",
			dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+versioned.ID+"/versions/1", nil, "alice"))
		versions := fileVersionRows(t, database, versioned.ID)
		if len(versions) != 2 || versions[0].DeletedAt == nil || versions[1].DeletedAt != nil {
			t.Fatalf("the image's versions are %+v, want version 1 deleted and version 2 live", versions)
		}
		versionedRef := "dispatch://" + issue + "/artifact/" + versioned.Slug
		results, events := checkResultCount(t, database, issue)
		for _, version := range []string{"v1", "v2"} {
			for _, row := range []struct {
				what        string
				screenshots []string
			}{
				{"its deleted version 1", []string{versionedRef + "@v1"}},
				{"its deleted version 1 beside a live image", []string{keptRef, versionedRef + "@v1"}},
			} {
				requireFileDeletedAnswer(t, "POST /api/"+version+"/issues/{key}/results naming "+row.what,
					recordScreenshotResult(t, handler, version, issue, row.screenshots...), versioned.Name, *versions[0].DeletedAt, 1)
			}
		}
		if again, appended := checkResultCount(t, database, issue); again != results || appended != events {
			t.Errorf("the refused records wrote %d results and %d events, want none", again-results, appended-events)
		}
		recordedScreenshotResult(t, handler, "v1", issue, versionedRef+"@v2")
		recordedScreenshotResult(t, handler, "v2", issue, versionedRef)
	})

	t.Run("an upload under the deleted image's name makes it live", func(t *testing.T) {
		again := uploadImage(t, handler, issue, "diagram.png", "new pixels").Artifact
		if again.ID != image.ID {
			t.Fatalf("the upload under the deleted image's name made %s, want the next version of %s", again.ID, image.ID)
		}
		recordedScreenshotResult(t, handler, "v1", issue, ref)
		requireFileDeletedAnswer(t, "a screenshot pinned to version 1 of the image made live again",
			recordScreenshotResult(t, handler, "v1", issue, ref+"@v1"), image.Name, at, 1)
	})
}

// TestFileDeleteProjectFile: a project's file keeps what hangs on it once its delete takes it. A
// new comment or ask keyed by the file is refused 410 ARTIFACT_DELETED, at /api/v1 and /api/v2,
// before its transaction, and under the file's owner lock when the delete commits while the
// create waits for that lock; neither inserts a row or an event. A write keyed by an ask or a
// comment that already hangs on the file is taken: an answer and a resolve of its asks, a reply to
// its comment at both versions and a reply in its ask's thread. Its comments, asks and events read
// as they read live, its events holding the delete's artifact.removed by alice; the project counts
// its open asks as before. Its summary is refused 410 (getProjectDocumentSummary), and the
// caller's document marks leave its mark out, as a deleted document's (documentMarksQuery).
func TestFileDeleteProjectFile(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	const project = "FDPF"
	createInteractionIssue(t, handler, project, "A project whose file is deleted", "The spec.\n")
	upload := func(name string) model.Artifact {
		return uploadVersions(t, handler, "/api/v1/projects/"+project, name, "text/plain", []byte("The words of "+name+".\n"))
	}
	file, kept := upload("runbook.txt"), upload("kept.txt")
	askBody := func(question string) map[string]any {
		return map[string]any{"question": question, "options": []map[string]any{{"label": "This"}, {"label": "That"}}}
	}
	answered := postedID(t, handler, "/api/v1/artifacts/"+file.ID+"/asks", askBody("Which runbook do we keep?"))
	resolved := postedID(t, handler, "/api/v1/artifacts/"+file.ID+"/asks", askBody("Is the runbook current?"))
	comment := postedID(t, handler, "/api/v1/artifacts/"+file.ID+"/comments", map[string]any{"body": "The runbook is out of date."})
	for _, read := range []model.Artifact{file, kept} {
		if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/documents/"+read.ID+"/read", map[string]any{"version": 1}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("mark %s read: status=%d body=%s", read.Name, response.Code, response.Body.String())
		}
	}
	openAsks := func() int {
		t.Helper()
		for _, listed := range decodeBody[[]model.Project](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice")) {
			if listed.Key == project {
				return listed.OpenAsks
			}
		}
		t.Fatalf("GET /api/v1/projects lists no %s", project)
		return 0
	}
	lists := []string{"asks", "comments", "events"}
	before := map[string]deletedReadAnswer{}
	for _, version := range []string{"v1", "v2"} {
		for _, list := range lists {
			before[version+" "+list] = answerOf(dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/artifacts/"+file.ID+"/"+list, nil, "alice"))
		}
	}
	asksBefore := openAsks()

	requireDeleteAnswered(t, "delete the project's file", dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+file.ID, nil, "alice"))
	at := newestMark(t, database, file.ID)
	countOf := func(table string, artifactID string) int {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*)::int from `+table+` where artifact_id = $1`, artifactID).Scan(&rows); err != nil {
			t.Fatalf("count the %s of %s: %v", table, artifactID, err)
		}
		return rows
	}
	creates := []struct {
		name, path, table string
		body              map[string]any
	}{
		{"v1 ask", "/api/v1/artifacts/%s/asks", "asks", askBody("Which store?")},
		{"v2 ask", "/api/v2/artifacts/%s/asks", "asks", askBody("Which store?")},
		{"v1 comment", "/api/v1/artifacts/%s/comments", "comments", map[string]any{"body": "A comment on a deleted file."}},
		{"v2 comment", "/api/v2/artifacts/%s/comments", "comments", map[string]any{"body": "A comment on a deleted file."}},
	}

	t.Run("a new comment or ask is refused before its transaction", func(t *testing.T) {
		asks, comments := countOf("asks", file.ID), countOf("comments", file.ID)
		for _, create := range creates {
			requireFileDeletedAnswer(t, create.name+" on the deleted file",
				dispatchRequest(t, handler, http.MethodPost, fmt.Sprintf(create.path, file.ID), create.body, "alice"), file.Name, at, 0)
		}
		if countOf("asks", file.ID) != asks || countOf("comments", file.ID) != comments {
			t.Errorf("the refused creates inserted rows on the deleted file")
		}
	})

	t.Run("projects.go's projectOpenAsksJoin counts its open asks, which stay answerable", func(t *testing.T) {
		// The count reads a document's own mark alone: a deleted file's asks are taken by every
		// write keyed by them, so they are open asks of the project as they were.
		if now := openAsks(); now != asksBefore {
			t.Errorf("the project counts %d open asks after the file's delete, want the %d it counted before", now, asksBefore)
		}
	})

	t.Run("owner.go's ownerStatus and asks.go's ask document read: the writes keyed by an ask or a comment are taken", func(t *testing.T) {
		// The owner check of a write keyed by an ask or a comment (transitionAskTx and
		// lockCommentOwner through ownerStatus) refuses a document's own mark alone, and the read of
		// the document a transition of an ask writes (readAskForTransition) names a block ask's or
		// an approval request's document, never a file, which holds no block and takes no approval
		// request: a deleted file's delete changes no record that links to it, and its open asks
		// must still close.
		for _, write := range []struct {
			what, method, path string
			body               map[string]any
			status             int
		}{
			{"a reply in the thread of its ask", http.MethodPost, "/api/v1/artifacts/" + file.ID + "/comments",
				map[string]any{"body": "We keep this one.", "ask_id": answered}, http.StatusCreated},
			{"a reply to its comment at /api/v1", http.MethodPost, "/api/v1/artifacts/" + file.ID + "/comments",
				map[string]any{"body": "It was.", "reply_to": comment}, http.StatusCreated},
			{"a reply to its comment at /api/v2", http.MethodPost, "/api/v2/artifacts/" + file.ID + "/comments",
				map[string]any{"body": "And now it is gone.", "reply_to": comment}, http.StatusCreated},
			{"the answer of its ask", http.MethodPost, "/api/v1/asks/" + answered + "/answer",
				map[string]any{"selected": []string{"This"}, "text": "This one.", "expected_edited_at": nil}, http.StatusOK},
			{"the resolve of its ask", http.MethodPost, "/api/v1/asks/" + resolved + "/resolve",
				map[string]any{"kind": "resolved", "reason": "The runbook is gone."}, http.StatusOK},
		} {
			if response := dispatchRequest(t, handler, write.method, write.path, write.body, "alice"); response.Code != write.status {
				t.Errorf("%s on the deleted file: status=%d body=%s, want %d", write.what, response.Code, response.Body.String(), write.status)
			}
		}
	})

	t.Run("its comments, asks and events read as they read live", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			for _, list := range lists {
				was := before[version+" "+list]
				now := answerOf(dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/artifacts/"+file.ID+"/"+list, nil, "alice"))
				if now.status != http.StatusOK || was.status != http.StatusOK {
					t.Errorf("GET /api/%s/artifacts/{id}/%s of the deleted file: status=%d body=%s, want 200 as before (%d)",
						version, list, now.status, now.body, was.status)
				}
				for _, id := range was.ids {
					if !slices.Contains(now.ids, id) {
						t.Errorf("GET /api/%s/artifacts/{id}/%s of the deleted file no longer names %s: %s", version, list, id, now.body)
					}
				}
			}
		}
		events := decodeBody[[]model.Event](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+file.ID+"/events", nil, "alice"))
		if !slices.ContainsFunc(events, func(event model.Event) bool {
			return event.Type == "artifact.removed" && event.Actor.Kind == "user" && event.Actor.ID == "alice"
		}) {
			t.Errorf("the deleted file's own events hold no artifact.removed by alice: %+v", events)
		}
	})

	t.Run("getProjectDocumentSummary: its summary is refused", func(t *testing.T) {
		requireFileDeletedAnswer(t, "GET /api/v1/projects/{key}/artifacts/{slug}/summary of the deleted file",
			dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/artifacts/"+file.Slug+"/summary", nil, "alice"),
			file.Name, at, 0)
	})

	t.Run("documentMarksQuery: GET /api/v2/me/marks leaves its mark out", func(t *testing.T) {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks?kind=document", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list alice's document marks: status=%d body=%s", response.Code, response.Body.String())
		}
		var marked []string
		for _, mark := range decodeBody[page[markV2]](t, response).Items {
			marked = append(marked, mark.ID)
		}
		if slices.Contains(marked, file.ID) || !slices.Contains(marked, kept.ID) {
			t.Errorf("alice's document marks name %v, want the live file %s and not the deleted %s", marked, kept.ID, file.ID)
		}
	})

	for _, create := range creates {
		t.Run(create.name+" waiting for the owner lock while the delete commits", func(t *testing.T) {
			raced := upload("raced " + strings.ReplaceAll(create.name, " ", "-") + ".txt")
			ctx := context.Background()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := store.LockOwner(ctx, tx, store.ArtifactOwner(raced.ID)); err != nil {
				t.Fatalf("hold the file's owner lock: %v", err)
			}
			callHandler, callPID := oneConnectionHandler(t, deps)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- dispatchRequest(t, callHandler, http.MethodPost, fmt.Sprintf(create.path, raced.ID), create.body, "alice")
			}()
			if response, early := storetest.WaitForQueuedBehind(t, tx, callPID, answered); early {
				t.Fatalf("%s answered %d before it queued behind the file's owner lock: %s", create.name, response.Code, response.Body.String())
			}
			tombstoneUnderLock(t, ctx, tx, raced.ID)
			response := testwait.Receive(t, "the "+create.name+" once the file's owner lock was free", answered)
			requireFileDeletedAnswer(t, create.name+" racing a committed delete", response, raced.Name, newestMark(t, database, raced.ID), 0)
			if rows := countOf(create.table, raced.ID); rows != 0 {
				t.Errorf("%s inserted %d rows in %s on a deleted file, want none", create.name, rows, create.table)
			}
			var events int
			if err := database.Pool.QueryRow(ctx, `select count(*)::int from events where artifact_id = $1 and type in ('ask.opened', 'comment.created')`,
				raced.ID).Scan(&events); err != nil {
				t.Fatalf("count the events of %s: %v", raced.ID, err)
			}
			if events != 0 {
				t.Errorf("%s appended %d events on a deleted file, want none", create.name, events)
			}
		})
	}
}
