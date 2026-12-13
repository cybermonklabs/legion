package api

// rls_held_validators_test.go holds the rows of a validator held across a switch to private, for
// the routes beside the conditional-read layer (conditional_reads.go): each route that keeps a
// validator of its own answers a reader who holds its tag, taken while the reader saw the object,
// as it answers the same read of a missing object once the object's project is private to that
// reader, and never 304. One row for each kind of validator: the lists' validators of metadata,
// the hash of the answer that references and reference-targets read, and a version's stored hash.
// The conditional-read layer gives two readers whose answers differ two tags, and every tagged 200
// and 304 carries `Cache-Control: private, no-cache`.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAValidatorHeldBeforeItsProjectTurnedPrivateAnswersAsMissing reads each route that keeps a
// validator of its own, as bob (rlsMember), while rlsVeil is public and he sees every project, so
// the lists answer him under their validators of metadata; then rlsVeil turns private, with
// rlsOwner its owner and nobody on its list, and the same read holding the tag bob was given
// answers what the read of a missing object answers.
func TestAValidatorHeldBeforeItsProjectTurnedPrivateAnswersAsMissing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	w := newRLSServer(t, database, rlsServerConfig{})
	w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": rlsVeil, "name": "The " + rlsVeil + " project"}, http.StatusCreated)
	issue := createdIssue(t, "file "+rlsVeil+"'s issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsVeil, "title": "The " + rlsWord[rlsVeil] + " issue", "spec": "# Spec\n\nThe " + rlsWord[rlsVeil] + " spec.\n", "force": true,
	}))
	createThreadComment(t, w.handler, issue.Key, map[string]any{"body": "A remark on the issue."}, rlsOwner)
	guide := createProjectDocument(t, w.handler, rlsVeil, "guide.md", "# Guide\n\nThe "+rlsWord[rlsVeil]+" guide.\n")
	w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/artifacts/"+guide.ID+"/comments", map[string]any{"body": "A remark on the guide."}, http.StatusCreated)
	upload := multipartRequest(t, w.handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "shot.png"},
		"shot.png", "image/png", pngBytes("the pixels a version read answers"), rlsOwner)
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload shot.png: status=%d body=%s", upload.Code, cutBody(upload.Body.String()))
	}
	image := decodeBody[uploaded](t, upload).Artifact.ID
	awaitSettledDocuments(t, database)
	w.awaitWork(t)
	bob := rlsMember
	if viewer := personViewer(t, database, bob); !viewer.SeesEveryProject() {
		t.Fatalf("bob's viewer %+v does not see every project while none is private: the row proves nothing", viewer)
	}

	missingDocument := missingUUID()
	key, specID := issue.Key, issue.PrimaryArtifactID
	reads := []struct {
		kind, target, missing, hiddenName, missingName string
	}{
		{"metadata list", "/api/v1/issues/" + key + "/comments", "/api/v1/issues/" + rlsMissingIssue + "/comments", key, rlsMissingIssue},
		{"metadata list", "/api/v2/issues/" + key + "/comments", "/api/v2/issues/" + rlsMissingIssue + "/comments", key, rlsMissingIssue},
		{"metadata list", "/api/v1/issues/" + key + "/events", "/api/v1/issues/" + rlsMissingIssue + "/events", key, rlsMissingIssue},
		{"metadata list", "/api/v2/issues/" + key + "/events", "/api/v2/issues/" + rlsMissingIssue + "/events", key, rlsMissingIssue},
		{"metadata list", "/api/v1/artifacts/" + guide.ID + "/comments", "/api/v1/artifacts/" + missingDocument + "/comments", guide.ID, missingDocument},
		{"metadata list", "/api/v2/artifacts/" + guide.ID + "/comments", "/api/v2/artifacts/" + missingDocument + "/comments", guide.ID, missingDocument},
		{"answer hash", "/api/v1/issues/" + key + "/references", "/api/v1/issues/" + rlsMissingIssue + "/references", key, rlsMissingIssue},
		{"answer hash", "/api/v2/issues/" + key + "/references", "/api/v2/issues/" + rlsMissingIssue + "/references", key, rlsMissingIssue},
		{"answer hash", "/api/v1/reference-targets?ref=dispatch://" + key, "/api/v1/reference-targets?ref=dispatch://" + rlsMissingIssue, key, rlsMissingIssue},
		{"answer hash", "/api/v2/reference-targets?ref=dispatch://" + key, "/api/v2/reference-targets?ref=dispatch://" + rlsMissingIssue, key, rlsMissingIssue},
		{"stored hash", "/api/v2/artifacts/" + image + "/versions/1", "/api/v2/artifacts/" + missingDocument + "/versions/1", image, missingDocument},
		{"stored hash", "/api/v2/artifacts/" + specID + "/versions/1?download=true", "/api/v2/artifacts/" + missingDocument + "/versions/1?download=true", specID, missingDocument},
	}
	held := map[string]string{}
	for _, read := range reads {
		what := "bob's " + read.kind + " read of " + read.target + " while he sees " + rlsVeil
		tag := listETagOf(t, w.readHolding(t, bob, read.target, ""), what)
		requireNotModified(t, w.readHolding(t, bob, read.target, tag), tag, what+", holding its tag")
		held[read.target] = tag
	}

	makeRLSPrivate(t, database, w.deps.Events, rlsVeil)
	if hidden := w.as(t, bob, http.MethodGet, "/api/v1/issues/"+key, nil); hidden.Code != http.StatusNotFound {
		t.Fatalf("bob reads %s %d once %s is private, want 404: the row proves nothing", key, hidden.Code, rlsVeil)
	}
	// The two comment lists read with no validator held, as a plain request reads them, answer as
	// the same read of a missing owner too.
	for _, plain := range []struct{ name, target, missing, hiddenName, missingName string }{
		{"plain_issue_comments", "/api/v1/issues/" + key + "/comments", "/api/v1/issues/" + rlsMissingIssue + "/comments", key, rlsMissingIssue},
		{"plain_document_comments", "/api/v1/artifacts/" + guide.ID + "/comments", "/api/v1/artifacts/" + missingDocument + "/comments", guide.ID, missingDocument},
	} {
		t.Run(plain.name, func(t *testing.T) {
			answeredAsMissing(t, "bob's plain read of "+plain.target, w.as(t, bob, http.MethodGet, plain.target, nil),
				w.as(t, bob, http.MethodGet, plain.missing, nil), plain.hiddenName, plain.missingName)
		})
	}
	for _, read := range reads {
		tag := held[read.target]
		hidden := w.readHolding(t, bob, read.target, tag)
		if hidden.Code == http.StatusNotModified {
			t.Errorf("bob's %s read of %s holding %s, the tag he was given while he saw %s, answers 304 once it is private to him",
				read.kind, read.target, tag, rlsVeil)
			continue
		}
		answeredAsMissing(t, "bob's "+read.kind+" read of "+read.target+" holding the tag he was given while he saw it",
			hidden, w.readHolding(t, bob, read.missing, tag), read.hiddenName, read.missingName)
	}

	// The conditional-read layer hashes the bytes each reader is sent: alice sees rlsVeil and bob
	// does not, so their project lists differ and so do their tags, and neither's tag answers the
	// other 304.
	projects := "/api/v2/projects"
	answers := map[string]*httptest.ResponseRecorder{}
	for _, login := range []string{rlsOwner, bob} {
		answer := w.readHolding(t, login, projects, "")
		tag := listETagOf(t, answer, login+"'s read of "+projects)
		if want := bodyETag(answer.Body.Bytes()); tag != want {
			t.Errorf("%s's read of %s carries ETag %s, want the hash of the bytes it sent %s", login, projects, tag, want)
		}
		if got := answer.Header().Get("Cache-Control"); got != taggedAnswerCacheControl {
			t.Errorf("%s's read of %s carries Cache-Control %q, want %q", login, projects, got, taggedAnswerCacheControl)
		}
		again := w.readHolding(t, login, projects, tag)
		requireNotModified(t, again, tag, login+"'s read of "+projects+" holding its own tag")
		if got := again.Header().Get("Cache-Control"); got != taggedAnswerCacheControl {
			t.Errorf("the 304 of %s's read of %s carries Cache-Control %q, want %q", login, projects, got, taggedAnswerCacheControl)
		}
		answers[login] = answer
	}
	alices, bobs := answers[rlsOwner].Header().Get("ETag"), answers[bob].Header().Get("ETag")
	if alices == bobs {
		t.Fatalf("alice and bob read %s under one tag %s, want two: alice sees %s and bob does not", projects, alices, rlsVeil)
	}
	if crossed := w.readHolding(t, bob, projects, alices); crossed.Code != http.StatusOK || crossed.Header().Get("ETag") != bobs {
		t.Errorf("bob's read of %s holding alice's tag answers %d under %s, want 200 under his own %s",
			projects, crossed.Code, crossed.Header().Get("ETag"), bobs)
	}
}
