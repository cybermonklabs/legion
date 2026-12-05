package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The projects of the world TestAKeptListAnswerIsServedOnlyToAReaderWhoSeesWhatItHolds reads.
const (
	// sightListed is the public project whose lists are read: every reader of the test sees it.
	sightListed = rlsList
	// sightHidden is rlsOwner's private project, whose access list names nobody: rlsOwner sees it
	// and rlsMember does not.
	sightHidden = "TGT"
)

// sightWorld is what the test's lists are of: sightListed's issue, the ask on it that a comment of
// sightHidden cites, and sightListed's project document, each with a comment.
type sightWorld struct {
	issue, ask, document string
}

// seedSightWorld writes the world through server as rlsOwner, while both projects are public, then
// makes sightHidden private and waits until no settlement or other work of the writes is left, so
// no list's validator moves while the test reads it.
func seedSightWorld(t *testing.T, server *rlsServer) sightWorld {
	t.Helper()
	for _, project := range []string{sightListed, sightHidden} {
		server.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	issue := createdIssue(t, "file "+sightListed+"'s issue", server.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": sightListed, "title": "The listed issue",
	}))
	ask := decodeBody[model.Ask](t, server.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Is the lantern lit?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, http.StatusCreated)).ID
	createThreadComment(t, server.handler, issue.Key, map[string]any{"body": "A remark on the listed issue."}, rlsOwner)
	document := uploadDocument(t, server.handler, "/api/v1/projects/"+sightListed, "guide.md", "# Guide\n\nThe listed guide.\n").Artifact.ID
	server.asOK(t, rlsOwner, http.MethodPost, "/api/v1/artifacts/"+document+"/comments", map[string]any{"body": "A remark on the listed guide."}, http.StatusCreated)
	hidden := createdIssue(t, "file "+sightHidden+"'s issue", server.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": sightHidden, "title": "The hidden issue",
	}))
	createThreadComment(t, server.handler, hidden.Key, map[string]any{
		"body": "The hidden issue waits on dispatch://" + issue.Key + "/ask/" + ask + ".",
	}, rlsOwner)
	makeRLSPrivate(t, server.database, server.deps.Events, sightHidden)
	awaitSettledDocuments(t, server.database)
	server.awaitWork(t)
	return sightWorld{issue: issue.Key, ask: ask, document: document}
}

// sightRead is login's GET of target on server, holding etag as If-None-Match where it is not "".
func sightRead(t *testing.T, server *rlsServer, login, target, etag string) *httptest.ResponseRecorder {
	t.Helper()
	request := withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), login)
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	return server.serve(t, request)
}

// citedCount is the referenced_by_count of the ask.opened event of ask in a feed's body, a bare
// array of events (/api/v1) or a page of them (/api/v2). It fails unless the body holds that event
// with a count.
func citedCount(t *testing.T, what string, body []byte, ask string) float64 {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("%s: decode %s: %v", what, body, err)
	}
	if page, ok := decoded.(map[string]any); ok {
		decoded = page["items"]
	}
	events, _ := decoded.([]any)
	for _, item := range events {
		event, _ := item.(map[string]any)
		payload, _ := event["payload"].(map[string]any)
		if event["type"] != "ask.opened" || payload["id"] != ask {
			continue
		}
		if count, ok := payload[model.ReferencedByCountKey].(float64); ok {
			return count
		}
	}
	t.Fatalf("%s holds no ask.opened event of %s with a %s: %s", what, ask, model.ReferencedByCountKey, body)
	return 0
}

// A kept list answer is written only to a request whose reader's sight is the sight it was read
// under, and a list's ETag moves when its reader's sight does (list_answers.go). The six lists that
// keep answers are held to it, with the owner of each and its metadata readable to both readers
// and unchanged throughout: the issue event feeds, the issue comment lists and the document comment
// lists of both versions. alice (rlsOwner) sees sightHidden and bob (rlsMember) does not.
//
//   - The bytes, on the issue event feeds. A comment of sightHidden cites an ask of sightListed's
//     issue, and the feed counts that citation as its reader may see it (referenced_by_count,
//     attachAskEventFields), so alice and bob are answered different bytes. Each feed is first
//     read on a server that keeps nothing, and the two bodies must differ; then alice fills the
//     cache, and bob's read must be his own bytes.
//   - The key itself, on the comment lists, whose bytes this world does not make differ between
//     the readers (a comment list reads its owner's comments as everyReader). After alice fills
//     the cache, bob's first read must not be written from it (listAnswerCache.answered does not
//     move), and his second read must be (it moves by one).
//   - The validator, on all six. bob's sight changes - sightHidden's access list names him, and
//     then no longer does - between the read that gave him a validator and the read that holds
//     it, and that read must be answered the list, not 304. Two requests of one sight, and of one
//     unchanged list, still share a kept answer and are answered 304.
func TestAKeptListAnswerIsServedOnlyToAReaderWhoSeesWhatItHolds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	server := newRLSServer(t, database, rlsServerConfig{})
	world := seedSightWorld(t, server)
	// uncached is a second server on the database that keeps nothing (a nil cache, as a server a
	// test builds directly keeps), so each answer it gives is read for its own request. It starts
	// once the world is written, and its own start's work ends before any read.
	uncached := newRLSServer(t, database, rlsServerConfig{})
	uncached.served.listAnswers = nil
	uncached.awaitWork(t)

	type sightList struct {
		name, target string
		// feed is whether this world's bytes of the list differ between alice and bob.
		feed bool
	}
	lists := []sightList{
		{"GET /api/v1/issues/{key}/events", "/api/v1/issues/" + world.issue + "/events", true},
		{"GET /api/v2/issues/{key}/events", "/api/v2/issues/" + world.issue + "/events", true},
		{"GET /api/v1/issues/{key}/comments", "/api/v1/issues/" + world.issue + "/comments", false},
		{"GET /api/v2/issues/{key}/comments", "/api/v2/issues/" + world.issue + "/comments", false},
		{"GET /api/v1/artifacts/{id}/comments", "/api/v1/artifacts/" + world.document + "/comments", false},
		{"GET /api/v2/artifacts/{id}/comments", "/api/v2/artifacts/" + world.document + "/comments", false},
	}
	// bobs is bob's own answer of each list while sightHidden's list does not name him, by target:
	// the read that gave it is the one his sight after the access change must be answered again.
	bobs := map[string][]byte{}

	t.Run("the bytes", func(t *testing.T) {
		for _, list := range lists {
			if !list.feed {
				continue
			}
			alices := sightRead(t, uncached, rlsOwner, list.target, "")
			listETagOf(t, alices, list.name+" as alice, uncached")
			bobsOwn := sightRead(t, uncached, rlsMember, list.target, "")
			listETagOf(t, bobsOwn, list.name+" as bob, uncached")
			if bytes.Equal(alices.Body.Bytes(), bobsOwn.Body.Bytes()) {
				t.Fatalf("%s answers alice and bob the same bytes, uncached: the row proves nothing\n%s", list.name, alices.Body.String())
			}
			if alice, bob := citedCount(t, list.name+" as alice", alices.Body.Bytes(), world.ask),
				citedCount(t, list.name+" as bob", bobsOwn.Body.Bytes(), world.ask); alice != 1 || bob != 0 {
				t.Fatalf("%s counts %v citations of the ask for alice and %v for bob, want 1 and 0: %s's comment cites it", list.name, alice, bob, sightHidden)
			}
			bobs[list.target] = bobsOwn.Body.Bytes()

			filled := sightRead(t, server, rlsOwner, list.target, "")
			listETagOf(t, filled, list.name+" as alice")
			if !bytes.Equal(filled.Body.Bytes(), alices.Body.Bytes()) {
				t.Fatalf("%s as alice answers %s, want her own bytes %s", list.name, filled.Body.String(), alices.Body.String())
			}
			answered := server.served.listAnswers.answered()
			if again := sightRead(t, server, rlsOwner, list.target, ""); !bytes.Equal(again.Body.Bytes(), alices.Body.Bytes()) ||
				server.served.listAnswers.answered() != answered+1 {
				t.Fatalf("%s as alice again was not written the answer her first read kept: the row proves nothing", list.name)
			}
			read := sightRead(t, server, rlsMember, list.target, "")
			listETagOf(t, read, list.name+" as bob after alice filled the cache")
			if !bytes.Equal(read.Body.Bytes(), bobsOwn.Body.Bytes()) {
				t.Errorf("%s as bob after alice filled the cache answers %s, want his own bytes %s", list.name, read.Body.String(), bobsOwn.Body.String())
			}
		}
	})

	t.Run("the key", func(t *testing.T) {
		for _, list := range lists {
			if list.feed {
				continue
			}
			alices := sightRead(t, server, rlsOwner, list.target, "")
			listETagOf(t, alices, list.name+" as alice")
			answered := server.served.listAnswers.answered()
			if again := sightRead(t, server, rlsOwner, list.target, ""); !bytes.Equal(again.Body.Bytes(), alices.Body.Bytes()) ||
				server.served.listAnswers.answered() != answered+1 {
				t.Fatalf("%s as alice again was not written the answer her first read kept: the row proves nothing", list.name)
			}

			answered = server.served.listAnswers.answered()
			first := sightRead(t, server, rlsMember, list.target, "")
			listETagOf(t, first, list.name+" as bob")
			if written := server.served.listAnswers.answered() - answered; written != 0 {
				t.Errorf("%s as bob after alice filled the cache was written %d kept answers, want none: alice's sight is not his", list.name, written)
			}
			bobs[list.target] = first.Body.Bytes()

			answered = server.served.listAnswers.answered()
			second := sightRead(t, server, rlsMember, list.target, "")
			listETagOf(t, second, list.name+" as bob again")
			if written := server.served.listAnswers.answered() - answered; written != 1 || !bytes.Equal(second.Body.Bytes(), first.Body.Bytes()) {
				t.Errorf("%s as bob again was written %d kept answers, want the one his first read kept", list.name, written)
			}
		}
	})

	t.Run("the validator", func(t *testing.T) {
		ctx := context.Background()
		listOnProject(t, database, sightHidden, "person", rlsMember)
		given := map[string]string{}
		for _, list := range lists {
			given[list.target] = listETagOf(t, sightRead(t, server, rlsMember, list.target, ""), list.name+" as bob while "+sightHidden+" lists him")
		}
		if _, err := database.Pool.Exec(ctx, `delete from project_access where project_key = $1 and principal = $2`, sightHidden, rlsMember); err != nil {
			t.Fatalf("take %s's listing of bob back: %v", sightHidden, err)
		}
		for _, list := range lists {
			what := list.name + " as bob holding the validator he was given while " + sightHidden + " listed him"
			response := sightRead(t, server, rlsMember, list.target, given[list.target])
			if response.Code == http.StatusNotModified {
				t.Errorf("%s answers 304: a reader whose sight changed is answered the list", what)
				continue
			}
			etag := listETagOf(t, response, what)
			if etag == given[list.target] {
				t.Errorf("%s answers the ETag he held, %s: his sight changed", what, etag)
			}
			if want, held := bobs[list.target]; held && !bytes.Equal(response.Body.Bytes(), want) {
				t.Errorf("%s answers %s, want his own bytes %s", what, response.Body.String(), want)
			}

			requireNotModified(t, sightRead(t, server, rlsMember, list.target, etag), etag, list.name+" as bob holding the validator of his own sight")
			answered := server.served.listAnswers.answered()
			if kept := sightRead(t, server, rlsMember, list.target, ""); !bytes.Equal(kept.Body.Bytes(), response.Body.Bytes()) ||
				server.served.listAnswers.answered() != answered+1 {
				t.Errorf("%s as bob with no validator was not written the answer kept for his sight", list.name)
			}
		}
	})
}
