package api

// document_socket_answered_ask_test.go holds the api package's half of an answered ask's keeping
// on the document socket: it hands the document service whether a broker-issued token's socket
// writes as its person (docs.SocketCaller.PersonScoped), read as the edits route reads it of the
// same token (personScoped), and the room refuses an update from a socket that does not when it
// takes an answered ask's block out (internal/dispatch/docs, kept_asks.go).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// answeredTransportAsk adds transportAsk, the ask of block decision, to the end of the rig's spec
// as the signed-in person, settles the spec so its ask is indexed, has the person answer it, and
// answers the ask's id.
func (rig *documentSocketTokenRig) answeredTransportAsk(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	if added := rig.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+rig.artifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": transportAsk}},
	}); added.Code != http.StatusOK {
		t.Fatalf("add the ask to the spec: status=%d body=%s", added.Code, added.Body.String())
	}
	var key string
	if err := rig.database.Pool.QueryRow(ctx, `select issue_key from artifacts where id = $1`, rig.artifactID).Scan(&key); err != nil {
		t.Fatalf("read the spec's issue: %v", err)
	}
	if err := rig.documents.SettleIssueDocuments(poolguard.WithTransactionTracking(ctx), key); err != nil {
		t.Fatalf("settle %s's documents: %v", key, err)
	}
	var askID string
	testwait.Until(t, "the ask of block decision to be indexed", func() (string, bool) {
		err := rig.database.Pool.QueryRow(ctx,
			`select id::text from asks where block_artifact_id = $1 and block_id = 'decision'`, rig.artifactID).Scan(&askID)
		return fmt.Sprint(err), err == nil
	})
	read := rig.asPerson(t, http.MethodGet, "/api/v1/asks/"+askID, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read ask %s: status=%d body=%s", askID, read.Code, read.Body.String())
	}
	ask := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, read).Ask
	if answered := rig.asPerson(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"REST"}, "expected_edited_at": ask.EditedAt,
	}); answered.Code != http.StatusOK {
		t.Fatalf("answer ask %s: status=%d body=%s", askID, answered.Code, answered.Body.String())
	}
	return askID
}

// withoutTopLevelBlockID takes the top-level block of id out of tree, for a syncedPeer's edit.
func withoutTopLevelBlockID(id string) func(*pmdoc.Node) error {
	return func(tree *pmdoc.Node) error {
		for index, child := range tree.Children {
			if child.ID() == id {
				tree.Children = append(tree.Children[:index:index], tree.Children[index+1:]...)
				return nil
			}
		}
		return fmt.Errorf("the tree holds no top-level block %s", id)
	}
}

// A broker-issued token's socket whose credential does not hold the person scope may not take an
// answered ask's block out of the document, as the edits route refuses the same token's write with
// 409 ANSWERED_ASK_KEPT; a token whose credential holds it may. The signed-in person adds
// transportAsk to the spec of the public project TEST and answers it. A token an operator's entry
// scoped to project BRK, whose socket the edits route's project rule opens read-write and whose
// credential holds no person scope, sends an update that removes the ask's block: the room closes
// its socket with DocumentTooLargeCloseCode and DocumentAskBlockKeptCloseReason, and the stored
// document still holds the ask. Then a token of its person, whose credential holds the person
// scope, sends the same removal, and the store takes it.
//
// Controls: decideDocumentSocketWrite handing PersonScoped true for every token fails the first
// case, since the project token's removal is stored; handing it false for every token fails the
// second, since the person's own token is refused.
func TestADocumentSocketKeepsAnAnsweredAskFromATokenWithoutThePersonScope(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, nil)
	rig.createSpec(t)
	rig.answeredTransportAsk(t)
	caller := newBrokerCaller(t)
	const projectToken, personToken = "a-project-token-beside-an-answered-ask", "a-person-scoped-token-beside-an-answered-ask"
	rig.broker.Says(projectToken, liveNamedToken(caller.jkt))
	rig.broker.Says(personToken, personScopedTokenAnswer(caller.jkt))
	const question = "Which transport?"

	t.Run("a token scoped to project BRK, which holds no person scope", func(t *testing.T) {
		peer := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, projectToken))
		if scope := tokenMessageScope(t, peer); scope != "read-write" {
			t.Fatalf("the socket is answered %q, want read-write: the edits route takes the token's write of a document of TEST", scope)
		}
		peer.edit(t, withoutTopLevelBlockID("decision"))
		connection := peer.connection()
		testwait.Until(t, "the room to close the socket whose update took the answered ask's block out", func() (struct{}, bool) {
			select {
			case <-connection.Ended:
				return struct{}{}, true
			default:
			}
			if stored := storedDocumentText(t, rig.database, rig.artifactID); !strings.Contains(stored, question) {
				t.Fatalf("the room stored the removal of the answered ask by a token without the person scope: %q", stored)
			}
			return struct{}{}, false
		})
		_, readErr := connection.DroppedWithoutCloseFrame()
		var closed *gws.CloseError
		if !errors.As(readErr, &closed) || closed.Code != contracts.DocumentTooLargeCloseCode || closed.Text != contracts.DocumentAskBlockKeptCloseReason {
			t.Fatalf("the socket ended with %v, want the close %d %q", readErr, contracts.DocumentTooLargeCloseCode, contracts.DocumentAskBlockKeptCloseReason)
		}
		if stored := storedDocumentText(t, rig.database, rig.artifactID); !strings.Contains(stored, question) {
			t.Fatalf("the stored document lost the answered ask a token without the person scope removed: %q", stored)
		}
	})

	t.Run("a token of its person, which holds the person scope", func(t *testing.T) {
		peer := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, personToken))
		if scope := tokenMessageScope(t, peer); scope != "read-write" {
			t.Fatalf("the socket is answered %q, want read-write: the token is its person's own", scope)
		}
		peer.edit(t, withoutTopLevelBlockID("decision"))
		connection := peer.connection()
		testwait.Until(t, "the person's own removal of the answered ask's block to be stored", func() (string, bool) {
			select {
			case <-connection.Ended:
				t.Fatalf("the room closed the person's own socket after its removal: %s", connection.Ending())
			default:
			}
			stored := storedDocumentText(t, rig.database, rig.artifactID)
			return stored, !strings.Contains(stored, question)
		})
	})
}
