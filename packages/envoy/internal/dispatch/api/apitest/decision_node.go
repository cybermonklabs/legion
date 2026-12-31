//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type DecisionDocument struct {
	Id, RefKey string
}

func (d DecisionDocument) Address(block string) string { return d.RefKey + "#" + block }

func ReadDecisionDocument(t *testing.T, database *store.Store, issueKey, slug string) DecisionDocument {
	t.Helper()
	var document DecisionDocument
	if err := database.Pool.QueryRow(context.Background(),
		`select id::text, ref_key from artifacts where issue_key = $1 and slug = $2`, issueKey, slug).Scan(&document.Id, &document.RefKey); err != nil {
		t.Fatalf("read the document %s of %s: %v", slug, issueKey, err)
	}
	return document
}

func UploadAs(t *testing.T, handler http.Handler, issueKey, name, content, login string) {
	t.Helper()
	path := "/api/v1/issues/" + issueKey + "/artifacts"
	response := DispatchRequest(t, handler, http.MethodPost, path, map[string]any{
		"name": name, "content": content, "precondition": UploadBaseNamed(t, handler, path, name),
	}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s as %s: status=%d body=%s", name, login, response.Code, response.Body.String())
	}
}

func VersionEvent(t *testing.T, database *store.Store, artifactID string, number int) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events
		where (type = 'artifact.created' and $2 = 1 and payload->'artifact'->>'id' = $1)
		   or (type = 'artifact.version' and payload->>'artifact_id' = $1 and (payload->'version'->>'number')::int = $2)
	`, artifactID, number).Scan(&id); err != nil {
		t.Fatalf("read the event of version %d of %s: %v", number, artifactID, err)
	}
	return id
}

func CurrentTies(t *testing.T, database *store.Store, address, kind string) []graphstore.Tuple {
	t.Helper()
	held, err := graphstore.CurrentOut(context.Background(), database.Pool, refs.BlockNodeKind, address, []string{kind})
	if err != nil {
		t.Fatalf("read the %s of %s: %v", kind, address, err)
	}
	return held
}

func RequireDecidedByNode(t *testing.T, database *store.Store, what, address, kind, id string) graphstore.Tuple {
	t.Helper()
	held := CurrentTies(t, database, address, graphstore.TupleDecidedBy)
	if len(held) != 1 || held[0].ToKind != kind || held[0].ToID != id {
		var logins []string
		for _, tuple := range held {
			logins = append(logins, tuple.ToKind+":"+tuple.ToID)
		}
		t.Errorf("%s: the stored decided_by of %s is %+v, holding the login %v; want the writer %s:%s, whose credential the write proved",
			what, address, held, logins, kind, id)
		return graphstore.Tuple{}
	}
	return held[0]
}

const DecidingSession = "session-0123456789abcdef"

func RequireAgentWrite(t *testing.T, what string, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), want)
	}
}

func RequireSupertag(t *testing.T, database *store.Store, address, want string) {
	t.Helper()
	var supertag string
	if err := database.Pool.QueryRow(context.Background(),
		`select supertag from graph_nodes where kind = $1 and id = $2`, refs.BlockNodeKind, address).Scan(&supertag); err != nil {
		t.Fatalf("read the node of %s: %v", address, err)
	}
	if supertag != want {
		t.Errorf("the node of %s has the supertag %q, want %q", address, supertag, want)
	}
}

func RequireValue(t *testing.T, database *store.Store, address, attribute, want string) {
	t.Helper()
	value, held, err := graphstoretest.CurrentValue(context.Background(), database.Pool, refs.BlockNodeKind, address, attribute)
	if err != nil {
		t.Fatalf("read %s of %s: %v", attribute, address, err)
	}
	if want == "" && held {
		t.Errorf("%s of %s holds %q, want it absent: its author recorded none", attribute, address, value)
	}
	if want != "" && (!held || value != want) {
		t.Errorf("%s of %s holds %q (held %t), want %q", attribute, address, value, held, want)
	}
}

func SettleIssue(t *testing.T, documents *docs.Service, issueKey string) {
	t.Helper()
	if err := documents.SettleIssueDocuments(context.Background(), issueKey); err != nil {
		t.Fatalf("settle the documents of %s: %v", issueKey, err)
	}
}

func ConnectPeerAs(t *testing.T, documentService *docs.Service, artifactID, login string) *SyncedPeer {
	t.Helper()
	sockets := &ServedSockets{Finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.Serve(documentService.ServeHTTP))
	testcleanup.Add(t, server.Close)
	peer := &SyncedPeer{
		WsURL: "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID, Sockets: sockets,
		Headers: http.Header{"X-Dispatch-User": []string{login}}, ArtifactID: artifactID, Doc: crdt.New(),
	}
	peer.Connect(t)
	return peer
}
