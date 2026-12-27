package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
)

type eventBasisReadKey struct{}

type aroundEventBasis struct {
	armed  atomic.Bool
	ran    atomic.Bool
	before bool
	act    func()
}

func (h *aroundEventBasis) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	basis := strings.Contains(data.SQL, "cache_viewer as materialized") && strings.Contains(data.SQL, "from issues i where i.key=$1")
	if !basis || !h.armed.CompareAndSwap(true, false) {
		return ctx
	}
	if h.before {
		h.act()
		h.ran.Store(true)
		return ctx
	}
	return context.WithValue(ctx, eventBasisReadKey{}, true)
}

func (h *aroundEventBasis) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if basis, _ := ctx.Value(eventBasisReadKey{}).(bool); basis {
		h.act()
		h.ran.Store(true)
	}
}

func TestAnEventPageBindsItsInitialAndMissViewerAtomically(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			hook := &aroundEventBasis{}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
			seedSnapshotReader(t, rig.database)
			parent := rig.issue(t, brokerTestProject, "A public parent", nil)
			child := rig.issue(t, privateTestProject, "A child whose grant changes", nil)
			requireTaken(t, "link the child whose event visibility changes",
				rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": parent}), http.StatusOK)
			awaitBackgroundWrites(t, rig.served)
			target := "/api/" + version + "/issues/" + parent + "/events"
			read := func(tag string) *httptest.ResponseRecorder {
				request := withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), snapshotReader)
				if tag != "" {
					request.Header.Set("If-None-Match", tag)
				}
				return rig.serve(request)
			}
			assertAnswer := func(response *httptest.ResponseRecorder, visible bool) string {
				t.Helper()
				tag := listETagOf(t, response, "the event page under its own viewer")
				if strings.Contains(response.Body.String(), child) != visible {
					t.Fatalf("child visibility=%t: %d %s", visible, response.Code, response.Body.String())
				}
				kept := rig.served.listAnswers
				rig.served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
				fresh := read("")
				rig.served.listAnswers = kept
				if fresh.Code != http.StatusOK || fresh.Header().Get("ETag") != tag || !bytes.Equal(fresh.Body.Bytes(), response.Body.Bytes()) {
					t.Fatalf("event tag/body do not match the complete current page: raced=%d %q %s complete=%d %q %s",
						response.Code, tag, response.Body.String(), fresh.Code, fresh.Header().Get("ETag"), fresh.Body.String())
				}
				conditional := read(tag)
				if conditional.Code != http.StatusNotModified || conditional.Body.Len() != 0 {
					t.Fatalf("unchanged event page: %d %s, want empty 304", conditional.Code, conditional.Body.String())
				}
				return tag
			}
			open := assertAnswer(read(""), true)
			hook.before = true
			hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
			hook.armed.Store(true)
			closed := assertAnswer(read(open), false)
			if !hook.ran.Load() || closed == open {
				t.Fatalf("initial validation did not observe the changed grant: hook=%t old=%q new=%q", hook.ran.Load(), open, closed)
			}
			rig.served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
			hook.before = false
			hook.ran.Store(false)
			hook.act = func() {
				seedExec(t, rig.database, "the grant committed before the miss snapshot", `
					insert into project_access(project_key,principal_kind,principal,added_by)
					values($1,'person',$2,'{"kind":"user","id":"example-reader"}')`, privateTestProject, snapshotReader)
			}
			hook.armed.Store(true)
			reopened := assertAnswer(read(""), true)
			if !hook.ran.Load() || reopened == closed {
				t.Fatalf("miss snapshot did not observe the changed grant: hook=%t old=%q new=%q", hook.ran.Load(), closed, reopened)
			}
			rig.served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
			hook.ran.Store(false)
			hook.act = func() {
				seedExec(t, rig.database, "the reader becomes restricted before the miss snapshot", `
					update people set member_kind='restricted' where email=$1`, snapshotReader)
				seedExec(t, rig.database, "the restricted reader's parent-project grant", `
					insert into project_access(project_key,principal_kind,principal,added_by)
					values($1,'person',$2,'{"kind":"user","id":"example-reader"}')`, brokerTestProject, snapshotReader)
			}
			hook.armed.Store(true)
			limited := read("")
			wantTag := ""
			if version == "v2" {
				// The v2 route tags a limited member's recomputed bytes; v1 answers a limited member no ETag.
				wantTag = bodyETag(limited.Body.Bytes())
			}
			if !hook.ran.Load() || limited.Code != http.StatusOK || limited.Header().Get("Cache-Control") != "private, no-store" || limited.Header().Get("ETag") != wantTag {
				t.Fatalf("miss did not recompute restricted-viewer cache admission: hook=%t status=%d headers=%v body=%s",
					hook.ran.Load(), limited.Code, limited.Header(), limited.Body.String())
			}
		})
	}
}
