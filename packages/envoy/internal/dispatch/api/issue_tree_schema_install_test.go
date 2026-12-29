package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

type treeSchemaInstalls struct {
	mu      sync.Mutex
	start   string
	match   string
	at      int
	stage   int
	install func()
}

func (i *treeSchemaInstalls) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedRead{}) == nil {
		return ctx
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.install == nil {
		return ctx
	}
	if strings.Contains(data.SQL, i.start) {
		i.stage = 0
	}
	if strings.Contains(data.SQL, i.match) {
		i.stage++
		if i.stage == i.at {
			i.install()
		}
	}
	return ctx
}

func (*treeSchemaInstalls) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func schemaPageRequest(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(t.Context(), countedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set("Dispatch-Trees", "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

//nolint:paralleltest // it installs the process-wide block schema during page preparation.
func TestIssueTreePagesRetryCompletePreparationAfterSchemaInstalls(t *testing.T) {
	for _, view := range []struct {
		name, query, start, statement string
		at                            int
	}{
		{"ordinary", "", "with recent as (", "with recursive chain (ordinality, artifact_id", 2},
		{"plan", "?view=plan", "with recursive held(key,title,status,parent,path,visible,closed,rank)", "with recursive chain (ordinality, artifact_id", 2},
		{"children", "?kind=issue", "select exists(select from ancestors where key=$4)", "select exists(select from ancestors where key=$4)", 1},
	} {
		t.Run(view.name, func(t *testing.T) {
			for _, moves := range []int{0, 1, 2} {
				t.Run(string(rune('0'+moves))+"-moves", func(t *testing.T) {
					pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
					installs := &treeSchemaInstalls{start: view.start, match: view.statement, at: view.at}
					handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{tracer: installs})
					issue := createInteractionIssue(t, handler, "TREESCHEMA", "A coherent tree", "::::requirement{#r}\n"+schemaCommentBody+"::::\n")
					createIssueDocument(t, handler, issue.Key, "plan.md", "::::plan_task{#first}\n"+schemaCommentBody+"::::\n\n::::plan_task{#second}\n"+strings.ReplaceAll(schemaCommentBody, "#c1", "#c2")+"::::\n")
					createThreadComment(t, handler, issue.Key, map[string]any{"body": schemaCommentBody}, "alice")
					createAtCutIssue(t, handler, "TREESCHEMA", "A child", map[string]any{"parent": issue.Key})
					target := "/api/v2/issues/" + issue.Key + "/tree" + view.query
					before := schemaPageRequest(t, handler, target)
					if before.Code != http.StatusOK {
						t.Fatalf("unchanged tree: %d %s", before.Code, before.Body.Bytes())
					}
					reads := 0
					installs.install = func() {
						reads++
						move := reads
						if move > moves {
							return
						}
						since := 1
						if move == 2 {
							since = pmdoc.BuiltSchemaVersion() + 1
						}
						if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
							t.Error(err)
						}
					}
					response := schemaPageRequest(t, handler, target)
					installs.install = nil
					wantReads := 1
					if moves > 0 {
						wantReads *= 2
					}
					if reads != wantReads {
						t.Fatalf("page preparation ran %d stages, want %d complete attempts", reads, wantReads)
					}
					if moves == 2 {
						if response.Code != http.StatusServiceUnavailable || bytes.Contains(response.Body.Bytes(), []byte(`"nodes"`)) || response.Header().Get("ETag") != "" {
							t.Fatalf("two moves: %d %s, want refusal without a page or validator", response.Code, response.Body.Bytes())
						}
						return
					}
					stable := schemaPageRequest(t, handler, target)
					if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), stable.Body.Bytes()) || response.Body.Len() > issuetree.MaxBytes {
						t.Fatalf("accepted page differs from the installed-schema page: %d %s; stable %d %s", response.Code, response.Body.Bytes(), stable.Code, stable.Body.Bytes())
					}
					if moves == 1 && view.name != "children" && bytes.Equal(before.Body.Bytes(), stable.Body.Bytes()) {
						t.Fatal("negative control: the effective install changed no schema-dependent page output")
					}
					answer := decodeBody[displaymodel.IssueTreeRead](t, response)
					if len(answer.Nodes) == 0 {
						t.Fatal("the accepted page has no fixture nodes")
					}
				})
			}
		})
	}
}
