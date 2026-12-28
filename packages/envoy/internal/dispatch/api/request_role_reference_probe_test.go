//go:build requestroletiming

package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestRequestRoleReferencePublication(t *testing.T) {
	t.Parallel()
	database, source, readers := requestRoleReferenceProbe(t)
	output := requestRoleReferenceProbeOutput(t)
	requestRolePublishReference(t, database, source, readers, output)
	for _, reader := range readers {
		response := requestRoleReferenceHTTP(t, reader, http.MethodGet,
			"/api/v1/references?to="+url.QueryEscape("dispatch://"+source.Target)+"&since=not-an-id", nil)
		requestRoleWriteFile(t, output, "reference-invalid-cursor-"+reader.name+".json", response.Body.Bytes())
		if response.Code != http.StatusBadRequest || decodeBody[struct {
			Code string `json:"code"`
		}](t, response).Code != "INVALID_SINCE" {
			t.Fatalf("%s accepted an invalid reference cursor: status=%d body=%s", reader.name, response.Code, response.Body.String())
		}
	}
	t.Logf("publication evidence: %s", filepath.Join(output, "reference-publication.json"))
}

func requestRoleReferenceProbeOutput(t *testing.T) string {
	t.Helper()
	root := os.Getenv("DISPATCH_REFERENCE_PROBE_OUT")
	if root == "" {
		root = os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	}
	if root == "" {
		return t.TempDir()
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("create the reference probe output root: %v", err)
	}
	output := filepath.Join(root, t.Name())
	if err := os.Mkdir(output, 0o700); err != nil {
		t.Fatalf("create a fresh reference probe output directory: %v", err)
	}
	return output
}

func requestRoleReferenceProbe(t *testing.T) (*store.Store, requestRoleReferenceSource, []requestRoleReferenceReader) {
	t.Helper()
	database := storetest.Open(t)
	owner := newRLSServer(t, database, false, testServerOptions{settle: pastTheRun})
	request := newRLSServer(t, database, true, testServerOptions{settle: pastTheRun})
	createReferenceAPIProject(t, owner.handler, "PUB")
	target := createReferenceAPIIssue(t, owner.handler, "PUB")
	citing := createReferenceAPIIssue(t, owner.handler, "PUB")
	const id = "00000000-0000-4000-8000-000000000018"
	first := "dispatch://" + target.Key + " Existing citation kept unchanged."
	body := first + "\n\nAnother existing paragraph."
	author := model.Actor{Kind: "user", ID: "alice"}
	encoded, err := json.Marshal(author)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := store.LockOwners(t.Context(), tx, store.IssueOwner(citing.Key)); err != nil {
		t.Fatal(err)
	}
	node, tuples := graphstore.CommentFacts(nil, id, author, at, graphstore.NoEvent, "", "", "PUB", nil)
	nodes, authored, named := graphstore.AuthorFacts(graphstore.KindComment, id, author, at, graphstore.NoEvent)
	if !named {
		t.Fatal("the fixture author has no graph identity")
	}
	for index := range nodes {
		nodes[index].Restates = true
	}
	nodes = append(nodes, node)
	tuples = append(tuples, authored...)
	if err := graphstore.Write(t.Context(), tx, nodes, tuples); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `insert into comments
		(id, issue_key, author, body, created_at, node_kind, node_address)
		values ($1::uuid, $2, $3::jsonb, $4, $5, 'comment', $6)`, id, citing.Key, encoded, body, at, id); err != nil {
		t.Fatal(err)
	}
	located := text.ExtractAt(body, testOrigins)
	if _, err := refs.IndexItem(t.Context(), tx, refs.ItemComment, id, body, testOrigins, at, located, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := refs.WriteItemWindows(t.Context(), tx, refs.ItemComment, id); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `insert into refs (from_kind, from_id, to_kind, to_id, created_at)
		values ('comment', $1, 'issue', $2, $3)`, id, target.Key, at); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	owner.awaitWork(t)
	request.awaitWork(t)
	source := requestRoleReadReferenceSource(t, database, target.Key, "alice")
	if source.ID != id || source.Issue != citing.Key || source.Target != target.Key || source.Body != body ||
		source.BlockID != "b1" || source.NodeID != "comment/"+id+"#b1" || source.BlockText != first || source.Excerpt != first {
		t.Fatalf("the eventless seed-shaped fixture changed: %+v", source)
	}
	readers := []requestRoleReferenceReader{
		{name: "owner", server: owner, login: "alice"},
		{name: store.RequestRole, server: request, login: "alice"},
	}
	for index, reader := range readers {
		var role string
		var isRequest, owns, bypass, superuser bool
		if err := reader.server.served.deps.Store.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{
			Person: "alice", Sees: []string{"PUB"}, Open: true,
		}), `select current_user::text, dispatch_request_role(),
			current_user = pg_get_userbyid((select relowner from pg_class where oid = 'issues'::regclass)),
			(select rolbypassrls from pg_roles where rolname = current_user),
			(select rolsuper from pg_roles where rolname = current_user)`).Scan(&role, &isRequest, &owns, &bypass, &superuser); err != nil {
			t.Fatal(err)
		}
		if index == 0 && (!owns || isRequest || store.IsRequestRole(role)) ||
			index == 1 && (role != store.RequestRole || !isRequest || owns || bypass || superuser) {
			t.Fatalf("%s role=%s request=%v owner=%v bypass=%v superuser=%v", reader.name, role, isRequest, owns, bypass, superuser)
		}
	}
	var created int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where payload->>'id' = $1`, id).Scan(&created); err != nil || created != 0 {
		t.Fatalf("the seed-shaped source must have no source event before publication: events=%d error=%v", created, err)
	}
	return database, source, readers
}
