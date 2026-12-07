package githubrate

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// capturedBody is the request body the capture name under testdata holds: every line after its
// first, which names the command it was captured with and when, less the newline that ends the
// file.
func capturedBody(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	command, body, ok := strings.Cut(string(data), "\n")
	if !ok || !strings.HasPrefix(command, "# ") {
		t.Fatalf("testdata/%s does not open with a # line naming its command", name)
	}
	return strings.TrimSuffix(body, "\n")
}

// The Counter counts a content write beside each answered call that is one (ContentWrite): a REST
// POST, PATCH, PUT or DELETE, and a POST to GitHub's GraphQL endpoint whose operation is a
// mutation, the one operationName names or else the document's only one, read from the body's
// first GraphQLPeek bytes. A body whose operation that read cannot name counts as a write, so the
// count of writes is never short. A write counts only where its call does: under a registered
// token, and not on a 304. The two captured bodies are gh's own (testdata). The body the rule
// reads reaches GitHub whole, and whole again where the client sends it again at a redirect.
func TestTheCounterCountsContentWritesByKind(t *testing.T) {
	const caller = "airlock:GITHUB_WRITE:legion-implementer"
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, byPath(reset))
	transport := ownTransport(t)
	one, none := map[string]int{caller: 1}, map[string]int{}
	both := `query Q { viewer { login } } mutation M { __typename }`
	for _, row := range []struct {
		name, method, path, token, body string
		header                          http.Header
		core, coreWrites                map[string]int
		graphQL, graphQLWrites          map[string]int
	}{
		{"a REST GET is a call and no write", http.MethodGet, "/repos/acme/widgets/pulls/1", "ghs_first", "", nil, one, none, none, none},
		{"a REST POST is a write", http.MethodPost, "/repos/acme/widgets/issues/1/comments", "ghs_first", `{"body":"Merged."}`, nil, one, one, none, none},
		{"a REST PATCH is a write", http.MethodPatch, "/repos/acme/widgets/pulls/1", "ghs_first", `{"state":"closed"}`, nil, one, one, none, none},
		{"a REST PUT is a write", http.MethodPut, "/repos/acme/widgets/pulls/1/merge", "ghs_first", `{"merge_method":"squash"}`, nil, one, one, none, none},
		{"a REST DELETE is a write", http.MethodDelete, "/installation/token", "ghs_first", "", nil, one, one, none, none},
		{"a GraphQL mutation is a GraphQL write", http.MethodPost, "/graphql", "ghs_first", `{"query":"mutation { __typename }"}`, nil, none, none, one, one},
		{"a GraphQL query is a GraphQL call and no write", http.MethodPost, "/graphql", "ghs_first", `{"query":"query { viewer { login } }"}`, nil, none, none, one, none},
		{"the mutation operationName names beside a query is a write", http.MethodPost, "/graphql", "ghs_first", `{"query":"` + both + `","operationName":"M"}`, nil, none, none, one, one},
		{"the query operationName names beside a mutation is no write", http.MethodPost, "/graphql", "ghs_first", `{"query":"` + both + `","operationName":"Q"}`, nil, none, none, one, none},
		{"a query whose operation lies past the first 64 KiB is a write", http.MethodPost, "/graphql", "ghs_first",
			`{"padding":"` + strings.Repeat("x", GraphQLPeek) + `","query":"query { viewer { login } }"}`, nil, none, none, one, one},
		{"gh pr view's query, as gh sends it, is no write", http.MethodPost, "/graphql", "ghs_first", capturedBody(t, "graphql-query.txt"), nil, none, none, one, none},
		{"gh's mutation that changes nothing, as gh sends it, is a write", http.MethodPost, "/graphql", "ghs_first", capturedBody(t, "graphql-mutation.txt"), nil, none, none, one, one},
		{"a write under a token nobody registered counts nothing", http.MethodPost, "/repos/acme/widgets/issues/1/comments", "ghs_someone_else", `{"body":"Merged."}`, nil, none, none, none, none},
		{"a write GitHub answers 304 counts nothing", http.MethodPatch, "/repos/acme/widgets/pulls/1", "ghs_first", `{"state":"closed"}`, http.Header{"If-None-Match": {`"abc"`}}, none, none, none, none},
	} {
		t.Run(row.name, func(t *testing.T) {
			counter := NewCounter()
			counter.Register("ghs_first", "101")
			client := &http.Client{Transport: counter.Transport(transport)}
			sendWith(t, client, row.method, server.URL+row.path, row.token, caller, row.body, row.header)
			core, graphQL := counter.OwnCounts("101")
			wantCounts(t, "the core calls", core.Own, row.core)
			wantCounts(t, "the core writes", core.OwnWrites, row.coreWrites)
			wantCounts(t, "the GraphQL calls", graphQL.Own, row.graphQL)
			wantCounts(t, "the GraphQL writes", graphQL.OwnWrites, row.graphQLWrites)
		})
	}

	t.Run("a 70 KiB GraphQL body reaches GitHub byte for byte, and again at a redirect", func(t *testing.T) {
		body := `{"query":"mutation { __typename }","padding":"` + strings.Repeat("x", 70<<10) + `"}`
		var mu sync.Mutex
		var received []string
		redirecting := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			read, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the body of %s %s: %v", r.Method, r.URL.Path, err)
			}
			mu.Lock()
			received = append(received, r.URL.Path+" "+string(read))
			mu.Unlock()
			w.Header().Set(HeaderResource, GraphQL)
			w.Header().Set(HeaderReset, strconv.FormatInt(reset.Unix(), 10))
			w.Header().Set(HeaderUsed, "7")
			w.Header().Set(HeaderLimit, "5000")
			if r.URL.Path == "/graphql" {
				w.Header().Set("Location", "/api/graphql")
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"__typename":"Mutation"}}`)
		}})
		counter := NewCounter()
		counter.Register("ghs_first", "101")
		client := &http.Client{Transport: counter.Transport(transport)}
		if status := sendWith(t, client, http.MethodPost, redirecting.URL+"/graphql", "ghs_first", caller, body, nil); status != http.StatusOK {
			t.Fatalf("the redirected POST answered %d, want 200", status)
		}
		mu.Lock()
		defer mu.Unlock()
		if want := []string{"/graphql " + body, "/api/graphql " + body}; !slices.Equal(received, want) {
			var got []string
			for _, request := range received {
				path, sent, _ := strings.Cut(request, " ")
				got = append(got, fmt.Sprintf("%s: %d bytes, whole %t", path, len(sent), sent == body))
			}
			t.Errorf("GitHub received %v; want the %d-byte body whole at /graphql and again at /api/graphql", got, len(body))
		}
		// Both answers count, each a write: a read of the body's first 64 KiB names no operation.
		_, graphQL := counter.OwnCounts("101")
		wantCounts(t, "the GraphQL calls", graphQL.Own, map[string]int{caller: 2})
		wantCounts(t, "the GraphQL writes", graphQL.OwnWrites, map[string]int{caller: 2})
	})
}
