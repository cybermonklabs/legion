package api

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func TestActorBindingResponseOwnsItsWireShape(t *testing.T) {
	response := actorBindingResponse{ID: "binding-id", Session: "pilot-session", ActorUID: "actor-uid", Generation: 3,
		Registrar: "configured-registrar", Owner: "configured-owner", Thumbprint: "key-thumbprint",
		Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"}}
	if reflect.TypeFor[actorBindingResponse]() == reflect.TypeFor[oauthstore.ActorBinding]() {
		t.Error("the public registration reply changes when fields are added to the storage row")
	}
	got, err := json.Marshal(response)
	const want = `{"binding_id":"binding-id","session":"pilot-session","actor_uid":"actor-uid","binding_generation":3,"registrar":"configured-registrar","owner":"configured-owner","thumbprint":"key-thumbprint","person":"ada@example.com","project_scope":"named","projects":["ACME"]}`
	if err != nil || string(got) != want {
		t.Fatalf("registration reply = %s, %v; want %s", got, err, want)
	}
}

func TestActorBindingBodyCarriesTheGrant(t *testing.T) {
	var body actorBindingBody
	const sent = `{"session":"pilot-session","actor_uid":"actor-uid","binding_generation":3,"thumbprint":"key-thumbprint","person":"ada@example.com","project_scope":"named","projects":["ACME"]}`
	if err := json.Unmarshal([]byte(sent), &body); err != nil {
		t.Fatal(err)
	}
	got := body.binding()
	if got.Person != "ada@example.com" || got.ProjectScope != "named" || !reflect.DeepEqual(got.Projects, []string{"ACME"}) {
		t.Fatalf("the registration body %s reads as the grant %+v; want ada@example.com, named and [ACME]", sent, got)
	}
}
