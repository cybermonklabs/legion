//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	AsOfProject              = "ASOF"
	AsOfOtherProject         = "ASOG"
	AsOfListenerSession      = "asof-listener"
	AsOfExternalRef          = "example/widgets#7"
	AsOfExternalURL          = "https://github.com/example/widgets/issues/7"
	AsOfKeptPriority         = "asof-keep-the-record"
	AsOfAddedPriority        = "asof-answer-the-past"
	AsOfSearchWord           = "lighthouse"
	AsOfTwoWordQuery         = "lighthouse marmalade"
	AsOfEditedMessageWord    = "plover"
	AsOfResolvedQuestionWord = "osprey"
	AsOfResolvedAnswerWord   = "albatross"
	AsOfOtherPerson          = "bob"
	AsOfOtherSession         = "ses_f6e5d4c3b2a1"
	AsOfUntiedSession        = "ses_7b3e9d1a5c2f"
)

var AsOfAgentSession = SessionActor()["id"].(string)

func AsOfWrite(t testing.TB, handler http.Handler, method, target string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	response := DispatchRequest(t, handler, method, target, body, login)
	if response.Code/100 != 2 {
		t.Fatalf("%s %s as %s: status=%d body=%s", method, target, login, response.Code, response.Body.String())
	}
	return response
}

func AsOfSessionWrite(t *testing.T, handler http.Handler, method, target string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["actor"] = SessionActor()
	response := SessionRequest(t, handler, method, target, body)
	if response.Code/100 != 2 {
		t.Fatalf("%s %s as the agent session: status=%d body=%s", method, target, response.Code, response.Body.String())
	}
	return response
}

func AsOfIssue(t *testing.T, handler http.Handler, body map[string]any) model.Issue {
	t.Helper()
	body["force"] = true
	return DecodeBody[model.Issue](t, AsOfWrite(t, handler, http.MethodPost, "/api/v2/issues", body, "alice"))
}

func AsOfUpload(t *testing.T, handler http.Handler, owner, name, content string) model.Artifact {
	t.Helper()
	body := map[string]any{"name": name}
	if content != "" {
		body["content"] = content
	}
	if base := UploadBaseNamed(t, handler, owner+"/artifacts", name); base != nil {
		body["precondition"] = base
	}
	return DecodeBody[UploadedArtifact](t, AsOfWrite(t, handler, http.MethodPost, owner+"/artifacts", body, "alice")).Artifact
}

func ReserveForItsAuthor(t *testing.T, database *store.Store, kind, id string) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadAnyNode(ctx, tx, kind, id)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("the store holds no node of it")
		}
		return graphseedtest.SeedAuthorOnly(ctx, tx, node)
	}); err != nil {
		t.Fatalf("reserve the %s %s for its author: %v", kind, id, err)
	}
}

type AsOfRead struct {
	Target       string
	Removed      bool
	Missing      bool
	Hidden       bool
	Resolved     bool
	EmptySearch  bool
	FixedSearch  func(caller AsOfReader) []AsOfFixedSearchHit
	KnownMatches func(caller AsOfReader) []AsOfKnownMatch
}

type AsOfFixedSearchHit struct {
	Kind    string
	ID      string
	Rank    float64
	Snippet string
	Owner   model.SearchOwner
	Href    string
}

type AsOfKnownMatch struct {
	Field string
	Kind  string
	ID    string
}

type AsOfReader struct {
	Name   string
	Token  string
	Person bool
	Login  string
}

func NewAsOfListener(t *testing.T) string {
	t.Helper()
	const sessions = `[{"session_id":"` + AsOfListenerSession + `","title":"reader","capabilities":["aside","btw","steer"]}]`
	var mu sync.Mutex
	sent := 0
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+AsOfListenerSession:
			WriteSessionRecord(t, w, sessions, AsOfListenerSession)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			mu.Lock()
			sent++
			envelope := sent
			mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"event_id":"asof-envelope-%d","recipient":%q}`, envelope, AsOfListenerSession)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

func DatabaseCut(t *testing.T, database *store.Store) asof.Cut {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return asof.CutAt(now)
}

func DatabaseClock(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	return DatabaseCut(t, database).Time()
}

func AwaitDatabasePast(t testing.TB, database *store.Store, at time.Time) {
	t.Helper()
	testwait.Until(t, "the database's clock to pass "+at.Format(time.RFC3339Nano)+" (the clock it read)", func() (time.Time, bool) {
		var clock time.Time
		var past bool
		if err := database.Pool.QueryRow(t.Context(), `select clock, clock > $1 from clock_timestamp() as database_clock(clock)`, at).Scan(&clock, &past); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return clock, past
	})
}

func AwaitGoClockPast(t *testing.T, reader string, at time.Time) {
	t.Helper()
	testwait.Until(t, "Go's clock, which "+reader+" takes its now from, to pass "+at.Format(time.RFC3339Nano)+" (the clock it read)", func() (time.Time, bool) {
		now := time.Now()
		return now, now.After(at)
	})
}

var searchAnswerFreshMembers = []string{"took_ms", "search_id"}

func DropFreshSearchMembers(docs ...any) {
	for _, member := range searchAnswerFreshMembers {
		for _, doc := range docs {
			DropMember(doc, []string{member})
		}
	}
}

type AsOfAnswer struct {
	Status int
	Header http.Header
	Body   []byte
}

func DecodeAsOfBody(body []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if decoder.More() {
		return nil, fmt.Errorf("more than one JSON value")
	}
	return value, nil
}

func AbsentPointers(header string) []string {
	var pointers []string
	for _, pointer := range strings.Split(header, ",") {
		if pointer = strings.TrimSpace(pointer); pointer != "" {
			pointers = append(pointers, pointer)
		}
	}
	return pointers
}

func PointerTokens(pointer string) []string {
	if pointer == "" {
		return nil
	}
	tokens := strings.Split(strings.TrimPrefix(pointer, "/"), "/")
	for index, token := range tokens {
		tokens[index] = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
	}
	return tokens
}

func PointerJoin(path, key string) string {
	return path + "/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

func EachParent(value any, tokens []string, path string, visit func(path string, parent map[string]any)) {
	if len(tokens) == 0 {
		if object, ok := value.(map[string]any); ok {
			visit(path, object)
		}
		return
	}
	token, rest := tokens[0], tokens[1:]
	switch node := value.(type) {
	case map[string]any:
		if member, ok := node[token]; ok {
			EachParent(member, rest, PointerJoin(path, token), visit)
		}
	case []any:
		if token == "*" {
			for index, element := range node {
				EachParent(element, rest, PointerJoin(path, strconv.Itoa(index)), visit)
			}
			return
		}
		if index, err := strconv.Atoi(token); err == nil && index >= 0 && index < len(node) {
			EachParent(node[index], rest, PointerJoin(path, token), visit)
		}
	}
}

func PointerMatches(pointer, path string) bool {
	want, got := PointerTokens(pointer), PointerTokens(path)
	if len(want) != len(got) {
		return false
	}
	for index := range want {
		if want[index] == "*" {
			if _, err := strconv.Atoi(got[index]); err == nil {
				continue
			}
			return false
		}
		if want[index] != got[index] {
			return false
		}
	}
	return true
}

func AbsentButGiven(doc any, pointers []string) []string {
	var problems []string
	for _, pointer := range pointers {
		tokens := PointerTokens(pointer)
		if len(tokens) == 0 {
			continue
		}
		reached, given := 0, 0
		EachParent(doc, tokens[:len(tokens)-1], "", func(_ string, parent map[string]any) {
			reached++
			if _, ok := parent[tokens[len(tokens)-1]]; ok {
				given++
			}
		})
		if reached > 0 && given == reached {
			problems = append(problems, fmt.Sprintf("it names %s absent, and gives it at each of the %d places it reaches", pointer, reached))
		}
	}
	return problems
}

func DropAbsent(then, asOf any, pointers []string) {
	for _, pointer := range pointers {
		tokens := PointerTokens(pointer)
		if len(tokens) == 0 {
			continue
		}
		key := tokens[len(tokens)-1]
		given := map[string]bool{}
		EachParent(asOf, tokens[:len(tokens)-1], "", func(path string, parent map[string]any) {
			_, given[path] = parent[key]
		})
		EachParent(then, tokens[:len(tokens)-1], "", func(path string, parent map[string]any) {
			if !given[path] {
				delete(parent, key)
			}
		})
	}
}

var AsOfSearchRoutes = map[string]bool{"GET /api/v1/search": true, "GET /api/v1/search/results": true}

func WithoutElement(value any, id string) (any, int) {
	switch node := value.(type) {
	case map[string]any:
		count := 0
		for key, member := range node {
			var dropped int
			node[key], dropped = WithoutElement(member, id)
			count += dropped
		}
		return node, count
	case []any:
		kept := make([]any, 0, len(node))
		count := 0
		for _, element := range node {
			if object, ok := element.(map[string]any); ok && object["id"] == id {
				count++
				continue
			}
			element, dropped := WithoutElement(element, id)
			count += dropped
			kept = append(kept, element)
		}
		return kept, count
	}
	return value, 0
}

func EachPost(value any, path string, post func(path string, object map[string]any), event func(path string, payload map[string]any, id string)) {
	switch node := value.(type) {
	case map[string]any:
		if payload, id := eventPayload(node); payload != nil {
			event(path, payload, id)
			for _, key := range slices.Sorted(maps.Keys(payload)) {
				EachPost(payload[key], PointerJoin(PointerJoin(path, "payload"), key), post, event)
			}
			return
		}
		if isPostObject(node) {
			post(path, node)
		}
		for _, key := range slices.Sorted(maps.Keys(node)) {
			EachPost(node[key], PointerJoin(path, key), post, event)
		}
	case []any:
		for index, element := range node {
			EachPost(element, PointerJoin(path, strconv.Itoa(index)), post, event)
		}
	}
}

func eventPayload(object map[string]any) (map[string]any, string) {
	kind, _ := object["type"].(string)
	if _, carries := refs.EventPostKinds[kind]; !carries {
		return nil, ""
	}
	payload, _ := object["payload"].(map[string]any)
	id, _ := payload["id"].(string)
	return payload, id
}

func isPostObject(object map[string]any) bool {
	_, author := object["author"]
	_, body := object["body"]
	_, deletedAt := object["deleted_at"]
	return author && (body || deletedAt)
}

func FrozenPreview(relative []string) bool {
	return slices.Equal(relative, []string{"payload", "reply_body"}) || slices.Equal(relative, []string{"payload", "reply_block", "text"})
}

func AnswersCursorWindow(_ asof.Cut, then, asOf any) []string {
	var problems []string
	asOfRoot, _ := asOf.(map[string]any)
	if cursor, held := asOfRoot["cursor"]; held {
		problems = append(problems, fmt.Sprintf("/cursor is %s as of the cut, want none: a read at a cut answers no cursor", AbbreviateValue(cursor)))
	}
	thenRoot, _ := then.(map[string]any)
	if _, held := thenRoot["cursor"]; !held {
		problems = append(problems, "/cursor is not in the answer at the cut, a read of the present that names no max_chars, which carries one")
	}
	DropMember(then, []string{"cursor"})
	return problems
}

func MeInboxWindow(_ asof.Cut, then, asOf any) []string {
	var problems []string
	if root, _ := asOf.(map[string]any); root != nil {
		items, _ := root["items"].([]any)
		for index, element := range items {
			if entry, _ := element.(map[string]any); entry["kind"] != "ask" {
				problems = append(problems, fmt.Sprintf("/items/%d is a %v entry as of the cut, want ask entries alone: no record gives a thread at the cut", index, entry["kind"]))
			}
		}
	}
	if root, _ := then.(map[string]any); root != nil {
		items, _ := root["items"].([]any)
		asks := make([]any, 0, len(items))
		for _, element := range items {
			if entry, _ := element.(map[string]any); entry["kind"] == "ask" {
				asks = append(asks, element)
			}
		}
		root["items"] = asks
	}
	return problems
}

// AsOfDocumentsRemoved is how many documents each list of documents of the fixture loses after the cut.
const AsOfDocumentsRemoved = 1

// PageWindow sets the total of a page read at the cut to the one that a read as of the cut answers. A
// document removed since the cut leaves its list and the list's total. So a page that holds the
// whole list counts the elements left of it, and a page of a part counts AsOfDocumentsRemoved fewer.
func PageWindow(_ asof.Cut, then, _ any) []string {
	page, _ := then.(map[string]any)
	items, listed := page["items"].([]any)
	if !listed {
		return nil
	}
	var counts [3]int64
	for index, member := range []string{"total", "limit", "offset"} {
		number, _ := page[member].(json.Number)
		count, err := number.Int64()
		if err != nil {
			return []string{fmt.Sprintf("/%s is %v at the cut, want a count", member, page[member])}
		}
		counts[index] = count
	}
	total, limit, offset := counts[0], counts[1], counts[2]
	left := total - AsOfDocumentsRemoved
	if offset == 0 && total <= limit {
		left = int64(len(items))
	}
	page["total"] = json.Number(strconv.FormatInt(left, 10))
	return nil
}

func NamesInstant(raw string, instant time.Time) bool {
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	return err == nil && parsed.Equal(instant)
}

func FirstDifference(path string, want, got any) (string, bool) {
	switch wanted := want.(type) {
	case map[string]any:
		gotObject, ok := got.(map[string]any)
		if !ok {
			break
		}
		keys := slices.Sorted(maps.Keys(wanted))
		for key := range gotObject {
			if _, ok := wanted[key]; !ok {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			wantMember, wantHeld := wanted[key]
			gotMember, gotHeld := gotObject[key]
			member := PointerJoin(path, key)
			switch {
			case !gotHeld:
				return fmt.Sprintf("%s is not in the answer as of the cut, and was %s at the cut", member, AbbreviateValue(wantMember)), true
			case !wantHeld:
				return fmt.Sprintf("%s is %s as of the cut, and was not in the answer at the cut", member, AbbreviateValue(gotMember)), true
			}
			if difference, found := FirstDifference(member, wantMember, gotMember); found {
				return difference, true
			}
		}
		return "", false
	case []any:
		gotArray, ok := got.([]any)
		if !ok {
			break
		}
		for index := range min(len(wanted), len(gotArray)) {
			if difference, found := FirstDifference(PointerJoin(path, strconv.Itoa(index)), wanted[index], gotArray[index]); found {
				return difference, true
			}
		}
		if len(wanted) != len(gotArray) {
			return fmt.Sprintf("%s holds %d elements as of the cut, and held %d at the cut", OrRoot(path), len(gotArray), len(wanted)), true
		}
		return "", false
	}
	if reflect.DeepEqual(want, got) {
		return "", false
	}
	return fmt.Sprintf("%s is %s as of the cut, and was %s at the cut", OrRoot(path), AbbreviateValue(got), AbbreviateValue(want)), true
}

func OrRoot(path string) string {
	if path == "" {
		return "the answer"
	}
	return path
}

var AddedToAskRows = []string{"opened_event_id", "ref", "issue", "document", "priority", "resolved_priority", "priority_from", "last_reply", "scope_artifact_id"}

func RequireSameMembers(t *testing.T, what string, was, is map[string]any, added []string) {
	t.Helper()
	for member, value := range was {
		now, held := is[member]
		switch {
		case !held:
			t.Errorf("%s: the new answer has no %s, which the old one gives as %s", what, member, AbbreviateValue(value))
		case !reflect.DeepEqual(value, now):
			t.Errorf("%s: %s is %s, want %s as the old route answers", what, member, AbbreviateValue(now), AbbreviateValue(value))
		}
	}
	for member, value := range is {
		if _, held := was[member]; !held && !slices.Contains(added, member) {
			t.Errorf("%s: the new answer has %s as well: %s", what, member, AbbreviateValue(value))
		}
	}
}

func AbbreviateValue(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return AbbreviateAnswer(encoded)
}

func AbbreviateAnswer(body []byte) string {
	const most = 240
	text := strings.TrimSpace(string(body))
	if len(text) <= most {
		return text
	}
	return text[:most] + fmt.Sprintf("… (%d bytes)", len(text))
}
