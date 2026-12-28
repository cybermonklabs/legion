package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type afterReferenceSnapshot struct{ beforeReferenceSnapshot }

type referenceSettingsSelectedKey struct{}

func (h *afterReferenceSnapshot) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = h.afterTheViewerRead.TraceQueryStart(ctx, conn, data)
	if _, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried && data.SQL == closureSettings {
		return context.WithValue(ctx, referenceSettingsSelectedKey{}, true)
	}
	return ctx
}

func (h *afterReferenceSnapshot) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if selected, _ := ctx.Value(referenceSettingsSelectedKey{}).(bool); selected && data.Err == nil && h.armed.CompareAndSwap(true, false) {
		h.act()
		h.ran.Store(true)
	}
}

func TestReferenceMembersUseTheSnapshotThatAdmittedThem(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"plain", "latest", "graph", "members", "links"} {
		t.Run(route, func(t *testing.T) {
			hook := &afterReferenceSnapshot{}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
			seedSnapshotReader(t, rig.database)
			target := rig.issue(t, privateTestProject, "Private target", nil)
			doc := createProjectDocument(t, rig.handler, privateTestProject, "Initial document", "# Initial document\n")
			createReferenceAPIComment(t, rig.handler, target, "See dispatch://"+privateTestProject+"/artifact/"+doc.Slug)
			path := "/api/v1/issues/" + target + "/references"
			switch route {
			case "graph":
				path += "?graph=true"
			case "latest":
				path += "?versions=latest"
			case "members", "links":
				path = "/api/v2/issues/" + target + "/references?relation=" + route
			}
			read := func() *httptest.ResponseRecorder {
				return rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
			}
			first := read()
			requireTaken(t, "member before revocation", first, http.StatusOK)
			if !strings.Contains(first.Body.String(), doc.ID) || !strings.Contains(first.Body.String(), doc.Name) || first.Header().Get("ETag") == "" {
				t.Fatalf("missing initial document or validator: %s", first.Body)
			}
			const secret = "Written after revocation"
			hook.act = func() {
				takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
				seedExec(t, rig.database, "rename the newly private document", "update artifacts set name = $2 where id = $1", doc.ID, secret)
			}
			hook.armed.Store(true)
			during := read()
			if !hook.ran.Load() {
				t.Fatal("reader did not reach its snapshot")
			}
			requireTaken(t, "ongoing read", during, http.StatusOK)
			if strings.Contains(during.Body.String(), secret) {
				t.Error("returned document name written after revocation")
			}
			if during.Body.String() != first.Body.String() || during.Header().Get("ETag") != first.Header().Get("ETag") {
				t.Error("the ongoing read mixed document snapshots")
			}
			requireTaken(t, "revoked caller in a fresh snapshot", read(), http.StatusNotFound)
			owner := rig.asPerson(t, http.MethodGet, path, nil)
			requireTaken(t, "owner in a fresh snapshot", owner, http.StatusOK)
			if !strings.Contains(owner.Body.String(), secret) {
				t.Fatalf("owner did not receive the committed name: %s", owner.Body)
			}
		})
	}
}
