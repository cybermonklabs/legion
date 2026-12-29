package api

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

const schemaCommentBody = ":::callout{#c1}\nInside the callout.\n:::\n"

func postSchemaComment(t *testing.T, handler http.Handler) (string, string) {
	t.Helper()
	issue := createInteractionIssue(t, handler, "SCHEMA", "A list after an install", "Spec.\n")
	target := "/api/v1/issues/" + issue.Key + "/comments"
	if response := sessionRequest(t, handler, http.MethodPost, target, map[string]any{"body": schemaCommentBody, "actor": sessionActor()}); response.Code >= http.StatusMultipleChoices {
		t.Fatalf("post the comment: status=%d body=%s, want it written", response.Code, response.Body.String())
	}
	return issue.Key, target
}

//nolint:paralleltest // it installs the process-wide block schema.
func TestACommentListAfterASchemaInstallAnswersANewETag(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue, target := postSchemaComment(t, handler)
	options := listReadOptions{trees: true}
	before := listRead(t, handler, target, options)
	beforeTag := listETagOf(t, before, "the comment list before the install")
	if bytes.Contains(before.Body.Bytes(), []byte(`"kind":"note"`)) || !bytes.Contains(before.Body.Bytes(), []byte(`"body_tree"`)) {
		t.Fatalf("before the install: %s, want the callout tree without its unavailable kind", before.Body.Bytes())
	}
	oldKey := commentListKey{owner: issue, trees: true, schema: pmdoc.ServedSchema().Digest()}
	oldRows := served.commentLists.get(oldKey)
	if oldRows == nil {
		t.Fatal("the first read kept no row cache")
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
		t.Fatal(err)
	}
	again := listRead(t, handler, target, options)
	if tag := listETagOf(t, again, "the unchanged install"); tag != beforeTag || !bytes.Equal(again.Body.Bytes(), before.Body.Bytes()) || served.commentLists.get(oldKey) != oldRows {
		t.Fatalf("an unchanged install replaced the current answer: ETag %s, want %s", tag, beforeTag)
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatal(err)
	}
	options.etag = beforeTag
	after := listRead(t, handler, target, options)
	afterTag := listETagOf(t, after, "the comment list after the install with the old validator")
	if afterTag == beforeTag || bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) || !bytes.Contains(after.Body.Bytes(), []byte(`"kind":"note"`)) {
		t.Fatalf("after the install: ETag %s body %s; want a new validator and the installed kind", afterTag, after.Body.Bytes())
	}
	options.etag = afterTag
	requireNotModified(t, listRead(t, handler, target, options), afterTag, "the current validator")
	control := served.commentLists.get(oldKey)
	if control == nil || !bytes.Equal(control.plain(), before.Body.Bytes()) || bytes.Equal(control.plain(), after.Body.Bytes()) {
		t.Fatal("negative control: the old schema key did not return the stale response bytes")
	}
	t.Logf("GET %s: before ETag=%s body=%s; after ETag=%s body=%s; old-key negative control=%s", target, beforeTag, before.Body.Bytes(), afterTag, after.Body.Bytes(), control.plain())
}

type commentSchemaInstalls struct {
	mu sync.Mutex
	match string
	install func()
}

func (i *commentSchemaInstalls) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	match := i.match
	if match == "" {
		match = "from comments\n"
	}
	if ctx.Value(countedRead{}) == nil || !strings.Contains(data.SQL, match) {
		return ctx
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.install != nil {
		i.install()
	}
	return ctx
}

func (*commentSchemaInstalls) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (i *commentSchemaInstalls) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		i.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL})
	}
	return ctx
}

func (*commentSchemaInstalls) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*commentSchemaInstalls) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

//nolint:paralleltest // it installs the process-wide block schema during a request.
func TestACommentListRetriesItsWholeReadAfterOneInstall(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &commentSchemaInstalls{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: installs})
	issue, target := postSchemaComment(t, handler)
	old := pmdoc.ServedSchema()
	reads := 0
	installs.install = func() {
		reads++
		if reads == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Error(err)
			}
		}
	}
	response := listRead(t, handler, target, listReadOptions{trees: true, counted: true})
	listETagOf(t, response, "the read an install overtook")
	if reads != 2 || !bytes.Contains(response.Body.Bytes(), []byte(`"kind":"note"`)) {
		t.Fatalf("the read ran %d row queries and returned %s, want two reads and the installed spelling", reads, response.Body.Bytes())
	}
	if served.commentLists.get(commentListKey{owner: issue, trees: true, schema: old.Digest()}) != nil {
		t.Fatal("the overtaken attempt published its row cache")
	}
	if served.commentLists.get(commentListKey{owner: issue, trees: true, schema: pmdoc.ServedSchema().Digest()}) == nil {
		t.Fatal("the winning read published no row cache")
	}
}

//nolint:paralleltest // it installs the process-wide block schema during both attempts.
func TestACommentListTwoInstallsOvertakeReturnsNoStaleAnswer(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &commentSchemaInstalls{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: installs})
	_, target := postSchemaComment(t, handler)
	served.detached.Wait()
	served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
	reads := 0
	installs.install = func() {
		reads++
		since := 1
		if reads == 2 {
			since = pmdoc.BuiltSchemaVersion()+1
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
			t.Error(err)
		}
	}
	response := listRead(t, handler, target, listReadOptions{trees: true, counted: true})
	if response.Code != http.StatusServiceUnavailable || reads != 2 || response.Header().Get("ETag") != "" || bytes.Contains(response.Body.Bytes(), []byte(`"body_tree"`)) {
		t.Fatalf("two installs: %d reads, status=%d ETag=%q body=%s, want read-again 503 without a tree or validator", reads, response.Code, response.Header().Get("ETag"), response.Body.Bytes())
	}
	if served.listAnswers.Held() != 0 {
		t.Fatal("the refused read kept a whole response")
	}
}

//nolint:paralleltest // each row installs the process-wide block schema.
func TestEveryConditionalListRetriesItsValidatorUnderTheInstalledSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &commentSchemaInstalls{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: installs})
	issue, _ := postSchemaComment(t, handler)
	var document string
	if err := database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, issue).Scan(&document); err != nil {
		t.Fatal(err)
	}
	documentComments := "/api/v2/artifacts/" + document + "/comments"
	if response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments", map[string]any{"body": schemaCommentBody, "actor": sessionActor()}); response.Code >= http.StatusMultipleChoices {
		t.Fatalf("post a document comment: %d %s", response.Code, response.Body.Bytes())
	}
	for _, row := range []struct {
		path string
		match string
	}{
		{"/api/v1/issues/" + issue + "/comments", "comment_watermarks"},
		{"/api/v2/issues/" + issue + "/comments", "comment_watermarks"},
		{"/api/v1/issues/" + issue + "/events", "select i.last_seq, i.created_at"},
		{"/api/v2/issues/" + issue + "/events", "select i.last_seq, i.created_at"},
		{documentComments, "comment_watermarks"},
	} {
		t.Run(row.path, func(t *testing.T) {
			installs.install = nil
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			before := listRead(t, handler, row.path, listReadOptions{trees: true})
			etag := listETagOf(t, before, "the old schema's list")
			if bytes.Contains(before.Body.Bytes(), []byte(`"kind":"note"`)) {
				t.Fatalf("the control already holds the installed kind: %s", before.Body.Bytes())
			}
			reads := 0
			installs.match = row.match
			installs.install = func() {
				reads++
				if reads == 1 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						t.Error(err)
					}
				}
			}
			response := listRead(t, handler, row.path, listReadOptions{trees: true, counted: true, etag: etag})
			next := listETagOf(t, response, "the validator read an install overtook")
			if reads != 2 || next == etag || !bytes.Contains(response.Body.Bytes(), []byte(`"kind":"note"`)) {
				t.Fatalf("queries=%d ETag=%s body=%s, want two attempts and the installed tree under a new ETag", reads, next, response.Body.Bytes())
			}
			installs.install = nil
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Fatal(err)
			}
			requireNotModified(t, listRead(t, handler, row.path, listReadOptions{trees: true, etag: next}), next, "the unchanged schema's validator")
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			reads = 0
			installs.install = func() {
				reads++
				since := 1
				if reads == 2 {
					since = pmdoc.BuiltSchemaVersion()+1
				}
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
					t.Error(err)
				}
			}
			refused := listRead(t, handler, row.path, listReadOptions{trees: true, counted: true, etag: etag})
			if refused.Code != http.StatusServiceUnavailable || reads != 2 || refused.Header().Get("ETag") != "" || bytes.Contains(refused.Body.Bytes(), []byte(`"kind":"note"`)) {
				t.Fatalf("two installs: reads=%d status=%d ETag=%q body=%s, want two attempts and a validator-free 503", reads, refused.Code, refused.Header().Get("ETag"), refused.Body.Bytes())
			}
			installs.install = nil
			served.detached.Wait()
		})
	}
}
