package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type largeWriteRig struct {
	handler  http.Handler
	database *store.Store
	issueKey string
	specID   string
	editor   *docs.Service
}

type largeWrite struct {
	name  string
	write func(t *testing.T, rig largeWriteRig)
}

var largeWrites = []largeWrite{
	{"a document version", func(t *testing.T, rig largeWriteRig) {
		uploadIssueDocument(t, rig.handler, rig.issueKey, "large-notes.md", largeMarkdown("A paragraph of the large document."))
	}},
	{"a document version citing issues, with its mentions' excerpts", func(t *testing.T, rig largeWriteRig) {
		project, _, _ := strings.Cut(rig.issueKey, "-")
		var markdown strings.Builder
		padding := strings.Repeat("字", 470)
		for index := range 68 {
			fmt.Fprintf(&markdown, "dispatch://%s-%d %s\n\n", project, 1001+index, padding)
		}
		document := uploadIssueDocument(t, rig.handler, rig.issueKey, "large-citations.md", markdown.String())
		var excerptBytes int64
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select coalesce(sum(octet_length(excerpt_text)), 0) from refs
			where from_kind = 'artifact' and from_id = $1
		`, document.ID).Scan(&excerptBytes); err != nil {
			t.Fatalf("sum the citing document's stored excerpts: %v", err)
		}
		if excerptBytes <= 90<<10 {
			t.Fatalf("the citing document's stored excerpts hold %d bytes, want more than %d: this row no longer passes the ready insertion's excerpts past the bound",
				excerptBytes, 90<<10)
		}
	}},
	{"an upload's text", func(t *testing.T, rig largeWriteRig) {
		uploadVersions(t, rig.handler, "/api/v1/issues/"+rig.issueKey, "large-log.txt", "text/plain",
			[]byte(largeMarkdown("A line of the uploaded log.")))
	}},
	{"a comment, its stored display tree and its event's payload", func(t *testing.T, rig largeWriteRig) {
		created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issueKey+"/comments",
			map[string]any{"body": largeMarkdown("A paragraph of the large comment.")}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the comment: status=%d body=%s", created.Code, created.Body.String())
		}
	}},
	{"a message", func(t *testing.T, rig largeWriteRig) {
		createIssueMessage(t, rig.handler, rig.issueKey,
			map[string]any{"body": largeMarkdown("A paragraph of the large message.")}, "alice")
	}},
	{"a broadcast and its copies", func(t *testing.T, rig largeWriteRig) {
		response := postBroadcast(t, rig.handler, map[string]any{
			"body": largeMarkdown("A paragraph of the large broadcast."), "delivery": "steer", "session_ids": []string{"planner", "tester"},
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("send the broadcast: status=%d body=%s", response.Code, response.Body.String())
		}
	}},
	{"a phase handoff", func(t *testing.T, rig largeWriteRig) {
		body, err := json.Marshal(map[string]string{"notes": largeMarkdown("A paragraph of the large handoff.")})
		if err != nil {
			t.Fatalf("encode the handoff: %v", err)
		}
		recordedHandoff(t, rig.handler, rig.issueKey, "implement", string(body))
	}},
	{"a check result's observed text", func(t *testing.T, rig largeWriteRig) {
		uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issueKey, "verification.md", twoChecks)
		recorded := recordResult(t, rig.handler, rig.issueKey, resultBody("k1", "pass", headCommit,
			map[string]any{"surface": "cli", "observed": largeMarkdown("A paragraph of what the check printed.")}))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record the result: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
	}},
	{"an architecture import", func(t *testing.T, rig largeWriteRig) {
		createTestProject(t, rig.handler, "LARGEARCH")
		putSource(t, rig.handler, "LARGEARCH", "legion/arch", "main")
		if synced := syncSource(t, rig.handler, "LARGEARCH", "legion/arch"); synced.LastError != nil || synced.Components != 1 {
			t.Fatalf("import the large note: %s", synced)
		}
	}},
	{"an editor's update", func(t *testing.T, rig largeWriteRig) {
		peer := connectBrowserPeer(t, rig.editor, rig.specID)
		testcleanup.Add(t, peer.close)
		stored := storedUpdateCount(t, rig.database, rig.specID)
		peer.appendParagraph(t, largeMarkdown("A paragraph an editor typed."))
		awaitStoredUpdates(t, rig.database, rig.specID, stored+1)
	}},
	{"an ask's options, a JSON field", func(t *testing.T, rig largeWriteRig) {
		response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issueKey+"/asks", map[string]any{
			"question": "Which way?",
			"options": []map[string]string{
				{"label": "This way", "description": strings.Repeat("字", 30_000)},
				{"label": "That way"},
			},
			"actor": sessionActor(),
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("open the ask: status=%d body=%s", response.Code, response.Body.String())
		}
	}},
	{"an issue's spec", func(t *testing.T, rig largeWriteRig) {
		project, _, _ := strings.Cut(rig.issueKey, "-")
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": project, "title": "A large spec", "spec": largeMarkdown("A paragraph of the large spec."),
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create the issue: status=%d body=%s", response.Code, response.Body.String())
		}
	}},
}

func largeMarkdown(paragraph string) string {
	var text strings.Builder
	for line := 0; text.Len() < 100<<10; line++ {
		fmt.Fprintf(&text, "%s It is paragraph %d of the text.\n\n", paragraph, line)
	}
	return text.String()
}

func largeNoteRepository() *fakeGitHubApp {
	return &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos: map[string]*fakeArchitectureRepo{
			"legion/arch": {commit: shaArch, files: map[string]string{
				"large.md": "---\ntitle: Large\n---\n" + largeMarkdown("A paragraph of the large note."),
			}},
		},
	}
}

// A pooled connection gives back a statement's arguments on release only when the arguments it
// counts pass store.LargeArgumentBytesForTest, and it counts only the kinds whose size it reads
// cheaply (store.CountedArgumentBytesForTest): a value pgx encodes by marshalling it is not
// counted. So every statement a large write runs, alone or in a batch, must pass its bytes in a
// kind the release counts, or a connection keeps that write for the half hour it idles.
// If this test fails because it is brittle, delete it.
func TestNoLargeStoreWritePassesAnArgumentTheReleaseCannotCount(t *testing.T) {
	t.Parallel()
	reader := storetest.NewLargeArguments()
	testcleanup.Add(t, func() { reader.RequireCounted(t) })
	listener, _ := newBroadcastListener(t, broadcastSessions)
	options := architectureAppOptions(t, largeNoteRepository())
	options.tracer = reader
	options.envoyURL = listener.URL
	handler, database, _, srv := newRegisteredTestServer(t, options)
	editor := docs.New(docs.Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Identity: headerIdentity(database), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), editor) })
	issue := createInteractionIssue(t, handler, "LARGE", "Large writes", "A spec.")
	rig := largeWriteRig{
		handler: handler, database: database, issueKey: issue.Key, specID: issue.PrimaryArtifactID, editor: editor,
	}
	names := make([]string, 0, len(largeWrites))
	for _, large := range largeWrites {
		reader.Begin(large.name)
		large.write(t, rig)
		awaitBackgroundWrites(t, srv)
		names = append(names, large.name)
	}
	reader.Begin("a write left running")
	reader.RequireLarge(t, names...)
}
