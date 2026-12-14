package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestLateReadMarkIssueV1KeepsHigherPositionAndOmitsChanged(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	key := createInteractionIssue(t, handler, "TEST", "Read issue", "A spec").Key
	path := "/api/v1/me/issues/" + key + "/state"
	lateReadRequest(t, handler, http.MethodPut, path, map[string]int{"last_read_seq": 9, "seq": 1})

	dismissed := []string{"ask-1"}
	response := lateReadRequest(t, handler, http.MethodPut, path, map[string]any{
		"last_read_seq": 4, "pinned": true, "dismissed": dismissed, "seq": 2,
	})
	want := userIssueState{LastReadSeq: 9, Pinned: true, Dismissed: dismissed, Seq: 2}
	checkLateReadIssueState(t, "response", decodeBody[userIssueState](t, response), want)
	checkLateReadIssueState(t, "stored row", readLateReadIssueState(t, database, key), want)
	checkLateReadIssueChanged(t, database, []string{"pinned", "dismissed"})
}

func TestLateReadMarkIssueV2KeepsHigherPositionAndOmitsChanged(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	for _, mode := range []string{"single", "bulk"} {
		t.Run(mode, func(t *testing.T) {
			key := createInteractionIssue(t, handler, strings.ToUpper(mode), "Read issue", "A spec").Key
			lateReadV2Mark(t, handler, mode, "issue", key, "last_read_seq", 9)
			response := lateReadV2Mark(t, handler, mode, "issue", key, "last_read_seq", 4)
			if got := decodeBody[markV2](t, response).LastReadSeq; got == nil || *got != 9 {
				t.Errorf("answer after lower mark = %s, want last_read_seq 9", response.Body.String())
			}
			if got := readLateReadIssueState(t, database, key).LastReadSeq; got != 9 {
				t.Errorf("stored last_read_seq = %d, want 9", got)
			}
			checkLateReadIssueChanged(t, database, []string{})
		})
	}
}

func TestLateReadMarkDocumentV1KeepsHigherVersion(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "TEST")
	id := createProjectDocument(t, handler, "TEST", "notes.md", "# Notes\n").ID
	path := "/api/v1/me/documents/" + id + "/read"
	lateReadRequest(t, handler, http.MethodPut, path, map[string]int{"version": 5})
	before := readLateReadDocument(t, database, id)

	response := lateReadRequest(t, handler, http.MethodPut, path, map[string]int{"version": 3})
	answer := decodeBody[model.DocumentRead](t, response)
	checkLateReadDocument(t, database, id, before, answer.Version, answer.ReadAt)
}

func TestLateReadMarkDocumentEqualVersionRefreshesReadAt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "TEST")
	id := createProjectDocument(t, handler, "TEST", "notes.md", "# Notes\n").ID
	path := "/api/v1/me/documents/" + id + "/read"
	lateReadRequest(t, handler, http.MethodPut, path, map[string]int{"version": 5})
	before := time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)
	if _, err := database.Pool.Exec(t.Context(), `
		update user_document_reads set read_at = $2 where login = 'alice' and artifact_id = $1
	`, id, before); err != nil {
		t.Fatalf("set the stored read time: %v", err)
	}

	response := lateReadRequest(t, handler, http.MethodPut, path, map[string]int{"version": 5})
	answer := decodeBody[model.DocumentRead](t, response)
	if answer.Version == nil || *answer.Version != 5 {
		t.Fatalf("answered read version = %v, want 5", answer.Version)
	}
	if answer.ReadAt == nil || !answer.ReadAt.After(before) {
		t.Fatalf("answered read_at = %v, want a time after %s", answer.ReadAt, before)
	}
	if after := readLateReadDocument(t, database, id); after.version != 5 || !after.readAt.Equal(*answer.ReadAt) {
		t.Errorf("stored mark = %d at %s, want 5 at %s", after.version, after.readAt, answer.ReadAt)
	}
}

func TestLateReadMarkDocumentV2KeepsHigherVersion(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "TEST")
	for _, mode := range []string{"single", "bulk"} {
		t.Run(mode, func(t *testing.T) {
			id := createProjectDocument(t, handler, "TEST", mode+"-notes.md", "# Notes\n").ID
			lateReadV2Mark(t, handler, mode, "document", id, "read_version", 5)
			before := readLateReadDocument(t, database, id)

			response := lateReadV2Mark(t, handler, mode, "document", id, "read_version", 3)
			answer := decodeBody[struct {
				Version *int       `json:"read_version"`
				ReadAt  *time.Time `json:"read_at"`
			}](t, response)
			checkLateReadDocument(t, database, id, before, answer.Version, answer.ReadAt)
		})
	}
}

func TestLateReadMarkIssueForwardAdvancesPosition(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	key := createInteractionIssue(t, handler, "TEST", "Read issue", "A spec").Key
	issuePath := "/api/v1/me/issues/" + key + "/state"
	lateReadRequest(t, handler, http.MethodPut, issuePath, map[string]int{"last_read_seq": 4})
	lateReadRequest(t, handler, http.MethodPut, issuePath, map[string]int{"last_read_seq": 9})
	if got := readLateReadIssueState(t, database, key).LastReadSeq; got != 9 {
		t.Errorf("stored last_read_seq after a higher mark = %d, want 9", got)
	}
	checkLateReadIssueChanged(t, database, []string{"last_read_seq"})

	id := createProjectDocument(t, handler, "TEST", "notes.md", "# Notes\n").ID
	documentPath := "/api/v1/me/documents/" + id + "/read"
	lateReadRequest(t, handler, http.MethodPut, documentPath, map[string]int{"version": 3})
	lateReadRequest(t, handler, http.MethodPut, documentPath, map[string]int{"version": 5})
	if got := readLateReadDocument(t, database, id).version; got != 5 {
		t.Errorf("stored document version after a higher mark = %d, want 5", got)
	}
}

func TestLateReadMarkRoutesAndGuideSayForwardOnly(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	Register(mux, t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")})
	v1 := decodeBody[routeIndex](t, lateReadRequest(t, mux, http.MethodGet, "/api/v1", nil)).Routes
	v2 := decodeBody[page[routeIndexEntry]](t, lateReadRequest(t, mux, http.MethodGet, "/api/v2", nil)).Items
	guide, err := os.ReadFile(filepath.Join("..", "..", "..", "cmd", "dispatch", "README.md"))
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	const issueForward = "last_read_seq moves forward only"
	const issueLower = "a lower mark keeps the stored position"
	const documentForward = "version moves forward only"
	const documentLower = "a lower mark keeps the stored version"
	const documentRefresh = "a mark at or above the stored version refreshes read_at"
	const changed = "leaves last_read_seq out of the changed list of its user_state.updated event"
	issueRules := []string{issueForward, issueLower, changed}
	documentRules := []string{documentForward, documentLower, documentRefresh}
	v2Rules := append(append([]string{"read_version moves forward only"}, issueRules...), documentRules[1:]...)
	for _, route := range []struct {
		method, path string
		index        []routeIndexEntry
		rules        []string
	}{
		{http.MethodPut, "/api/v1/me/issues/{key}/state", v1, issueRules},
		{http.MethodPut, "/api/v1/me/documents/{id}/read", v1, documentRules},
		{http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", v2, v2Rules},
		{http.MethodPatch, "/api/v2/me/marks", v2, v2Rules},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			i := slices.IndexFunc(route.index, func(entry routeIndexEntry) bool {
				return entry.Method == route.method && entry.Path == route.path
			})
			if i < 0 {
				t.Fatal("route is missing from the served index")
			}
			checkLateReadMarkWords(t, "served description", route.index[i].Description, route.rules)
		})
	}

	// The guide states each mark kind's rules once, in its own list item of "Read marks".
	_, section, found := strings.Cut(string(guide), "\n## Read marks\n")
	if !found {
		t.Fatal(`the guide has no "Read marks" section`)
	}
	section, _, _ = strings.Cut(section, "\n## ")
	for _, mark := range []struct {
		item  string
		rules []string
	}{
		{"- An issue mark:", issueRules},
		{"- A document mark:", documentRules},
	} {
		_, item, found := strings.Cut(section, mark.item)
		if !found {
			t.Errorf("the guide's Read marks section has no item %q", mark.item)
			continue
		}
		item, _, _ = strings.Cut(item, "\n\n")
		checkLateReadMarkWords(t, "guide item "+mark.item, item, mark.rules)
	}
}

func lateReadRequest(t *testing.T, handler http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, handler, method, path, body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s %s: status=%d body=%s, want 200", method, path, response.Code, response.Body.String())
	}
	return response
}

func lateReadV2Mark(t *testing.T, handler http.Handler, mode, kind, id, field string, value int) *httptest.ResponseRecorder {
	t.Helper()
	const marks = "/api/v2/me/marks"
	path := marks + "/" + kind + "/" + id
	if mode == "single" {
		return lateReadRequest(t, handler, http.MethodPatch, path, map[string]int{field: value})
	}
	response := lateReadRequest(t, handler, http.MethodPatch, marks, map[string]any{
		"items": []map[string]any{{"kind": kind, "id": id, field: value}},
	})
	if got := decodeBody[struct {
		Updated int `json:"updated"`
	}](t, response); got.Updated != 1 {
		t.Fatalf("bulk PATCH answered %s, want updated 1", response.Body.String())
	}
	return lateReadRequest(t, handler, http.MethodGet, path, nil)
}

func readLateReadIssueState(t *testing.T, database *store.Store, key string) userIssueState {
	t.Helper()
	var state userIssueState
	if err := database.Pool.QueryRow(t.Context(), `
		select pinned, last_read_seq, dismissed, seq from user_issue_state where login = 'alice' and issue_key = $1
	`, key).Scan(&state.Pinned, &state.LastReadSeq, &state.Dismissed, &state.Seq); err != nil {
		t.Fatalf("read the stored issue state: %v", err)
	}
	return state
}

func checkLateReadIssueState(t *testing.T, source string, got, want userIssueState) {
	t.Helper()
	if got.LastReadSeq != want.LastReadSeq || got.Pinned != want.Pinned || !slices.Equal(got.Dismissed, want.Dismissed) || got.Seq != want.Seq {
		t.Errorf("%s = %+v, want %+v", source, got, want)
	}
}

func checkLateReadIssueChanged(t *testing.T, database *store.Store, want []string) {
	t.Helper()
	event := newestEventPayload[struct {
		Login   string         `json:"login"`
		Changed []string       `json:"changed"`
		State   userIssueState `json:"state"`
	}](t, database, "user_state.updated", "")
	if event.Login != "alice" || event.Changed == nil || !slices.Equal(event.Changed, want) || event.State.LastReadSeq != 9 {
		t.Errorf("user_state.updated login=%q last_read_seq=%d changed=%#v, want alice's last_read_seq 9 and changed %#v",
			event.Login, event.State.LastReadSeq, event.Changed, want)
	}
}

type lateReadDocumentRow struct {
	version int
	readAt  time.Time
}

func readLateReadDocument(t *testing.T, database *store.Store, id string) lateReadDocumentRow {
	t.Helper()
	var row lateReadDocumentRow
	if err := database.Pool.QueryRow(t.Context(), `
		select version, read_at from user_document_reads where login = 'alice' and artifact_id = $1
	`, id).Scan(&row.version, &row.readAt); err != nil {
		t.Fatalf("read the stored document mark: %v", err)
	}
	return row
}

func checkLateReadDocument(t *testing.T, database *store.Store, id string, before lateReadDocumentRow, version *int, readAt *time.Time) {
	t.Helper()
	if before.version != 5 {
		t.Errorf("stored version before the lower mark = %d, want 5", before.version)
	}
	if version == nil {
		t.Error("answer after lower mark has no read version, want 5")
	} else if *version != 5 {
		t.Errorf("answered read version = %d, want 5", *version)
	}
	if readAt == nil || !readAt.Equal(before.readAt) {
		t.Errorf("answered read_at = %v, want %s", readAt, before.readAt)
	}
	if after := readLateReadDocument(t, database, id); after.version != 5 || !after.readAt.Equal(before.readAt) {
		t.Errorf("stored mark after lower version = %d at %s, want 5 at %s", after.version, after.readAt, before.readAt)
	}
}

func checkLateReadMarkWords(t *testing.T, source, text string, rules []string) {
	t.Helper()
	text = strings.ToLower(strings.ReplaceAll(text, "`", ""))
	for _, rule := range rules {
		if !strings.Contains(text, rule) {
			t.Errorf("%s does not say %q: %s", source, rule, text)
		}
	}
}
