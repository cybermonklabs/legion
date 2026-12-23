//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A broker-issued token opens a document socket with no cookie, as the session it names, and the
// room registers the connection as an API write with the same token records its writer. Three
// tokens may write a document of project BRK: one an operator's entry scopes to BRK
// (liveNamedToken), a dev box session's acting as its person (personScopedTokenAnswer), and an
// account entry's naming its person and no project. Each writes the document first through POST
// /api/v1/artifacts/{id}/edits on the same server, and the version that write stores names its
// author: the session, its owner, Proven, and the act naming the session the broker proved. Then
// the socket opens with the same token and a proof of its own: 101, its token message is answered
// readonly, since a token's connection writes nothing, and the actor the room registered for the
// connection (docs.Service.ConnectedActors) is that very author, as a row records it, which
// graphstore reads as the token's person (ActingCredential).
//
// Controls: the mount with no decideBrokerToken layer, the document service asking identity.Login
// alone, refuses the socket 401 and the row fails at its open; the connection's actor handed as a
// bare session with no owner, Proven or act fails on the registered actor; authorize admitting
// every caller writable answers the token read-write and fails on the scope.
func TestADocumentSocketAdmitsABrokerTokenAsItsSession(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, nil, withBrokerTokenServer)
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": brokerTestProject, "name": "Broker"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", brokerTestProject, created.Code, created.Body.String())
	}
	// Each case's issue is written in words no other case's shares, so the near-copy gate on
	// POST /api/v1/issues reads no case's issue as a copy of an earlier one's.
	for index, token := range []struct {
		name                 string
		title, first, second string
		answer               func(jkt string) ciphertoken.Introspection
	}{
		{"a token of the document's project", "Harbor buoy maintenance", "Buoys bob near the jetty.", "Lanterns glow at dusk.", liveNamedToken},
		{"a token acting as its person", "Alpine trail markers", "Cairns guide hikers upward.", "Snowfields glare at noon.", personScopedTokenAnswer},
		{"a named token naming its person and no project", "Desert cactus census", "Saguaros store rainwater.", "Coyotes howl past midnight.",
			func(jkt string) ciphertoken.Introspection {
				answer := liveNamedToken(jkt)
				answer.Projects = nil
				return answer
			}},
	} {
		t.Run(token.name, func(t *testing.T) {
			room := rig.issueSpec(t, brokerTestProject, token.title, token.first)
			caller := newBrokerCaller(t)
			value := fmt.Sprintf("a-token-that-opens-its-own-document-%d", index)
			rig.broker.Says(value, token.answer(caller.jkt))

			edited := rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/artifacts/"+room+"/edits", value, map[string]any{
				"ops": []map[string]string{{"op": "replace", "find": token.first, "with": token.second}},
			}))
			if edited.Code != http.StatusOK {
				t.Fatalf("the API write with the token: status=%d body=%s", edited.Code, edited.Body.String())
			}
			waitForArtifactVersion(t, rig.tokens.handler, room, 2)
			var encoded []byte
			if err := rig.database.Pool.QueryRow(context.Background(), `
				select authors from artifact_versions where artifact_id = $1 and number = 2
			`, room).Scan(&encoded); err != nil {
				t.Fatalf("read the API write's version: %v", err)
			}
			var written []model.Actor
			if err := json.Unmarshal(encoded, &written); err != nil || len(written) != 1 {
				t.Fatalf("the API write's version lists the authors %s (%v), want its writer alone", encoded, err)
			}
			requireSessionProven(t, "the API write's author", written[0], true)

			peer := rig.openDocument(t, room, false, presentingAt(t, caller, room, value))
			if scope := tokenMessageScope(t, peer); scope != "readonly" {
				t.Fatalf("the token's socket is answered %q, want readonly: a token's connection writes nothing", scope)
			}
			registered := rig.documents.ConnectedActors(room)
			if len(registered) != 1 {
				t.Fatalf("the room registered %+v, want the token's session alone", registered)
			}
			connection := asStored(t, registered[0])
			if !reflect.DeepEqual(connection, written[0]) {
				t.Fatalf("the room registered the socket as %+v, want the author %+v the API write with the same token recorded", connection, written[0])
			}
			encoded, _ = graphstore.ActingCredential(connection).([]byte)
			var credential struct {
				Author struct{ Kind, ID string } `json:"author"`
			}
			if err := json.Unmarshal(encoded, &credential); err != nil || credential.Author.Kind != "person" || credential.Author.ID != brokerTestPerson {
				t.Fatalf("graphstore reads the socket's connection as %s (%v), want the token's person %s", encoded, err, brokerTestPerson)
			}
		})
	}
}

// A request that presents a broker-issued token is decided by the token, and a cookie beside it is
// not read, as on the API. A sound token acting as its person, beside the cookie of another person
// (the rig's alice@d.example, where the token names alice), opens the socket as the token's
// session: its token message is answered readonly, as every token's is, and the room registers
// the connection as that session, its owner the token's person, and not as the cookie's person. A
// token the broker does not hold live, beside a cookie that opens the same room alone
// (openedDoor), is refused 401 BROKER_TOKEN_NOT_ACTIVE, as JSON, and no socket opens.
//
// Control: the cookie read before the presented token opens the first socket as the cookie's
// person, read-write, and the row fails on the scope and on the registered actor.
func TestADocumentSocketTakesAPresentedTokenOverACookie(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, nil)
	rig.createSpec(t)
	caller := newBrokerCaller(t)

	t.Run("a sound token beside the cookie of another person", func(t *testing.T) {
		const token = "a-sound-token-beside-a-cookie"
		rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
		peer := rig.openDocument(t, rig.artifactID, true, presentingAt(t, caller, rig.artifactID, token))
		if scope := tokenMessageScope(t, peer); scope != "readonly" {
			t.Fatalf("the socket is answered %q, want readonly: the token decides, and a token's connection writes nothing", scope)
		}
		registered := rig.documents.ConnectedActors(rig.artifactID)
		if len(registered) != 1 {
			t.Fatalf("the room registered %+v, want one connection", registered)
		}
		requireSessionProven(t, "the actor the room registered for the socket", registered[0], true)
		if registered[0].Owner == nil || *registered[0].Owner != brokerTestPerson {
			t.Fatalf("the room registered the socket for the owner %v, want the token's person %s", registered[0].Owner, brokerTestPerson)
		}
	})

	t.Run("a token the broker does not hold live beside a sound cookie", func(t *testing.T) {
		door := openedDoor(t, rig.server, rig.artifactID, rig.cookie)
		headers := door.presenting(t, caller, "a-token-the-broker-never-issued")
		headers.Set("Cookie", rig.cookie.Name+"="+rig.cookie.Value)
		answer := door.knock(t, headers)
		if answer.opened {
			t.Fatalf("the socket opened (%d) on the cookie beside a token the broker does not hold live, want 401 BROKER_TOKEN_NOT_ACTIVE", answer.status)
		}
		var refusal refusalAnswer
		if err := json.Unmarshal([]byte(answer.body), &refusal); err != nil || answer.status != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Fatalf("answered %d %s, want 401 BROKER_TOKEN_NOT_ACTIVE as JSON: the token decides", answer.status, strings.TrimSpace(answer.body))
		}
	})
}
