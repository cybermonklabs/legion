package api

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func TestActorBindingResponseOwnsItsWireShape(t *testing.T) {
	response := actorBindingResponse{ID: "binding-id", Session: "pilot-session", ActorUID: "actor-uid", Generation: 3,
		Registrar: "configured-registrar", Owner: "configured-owner", Thumbprint: "key-thumbprint"}
	if reflect.TypeFor[actorBindingResponse]() == reflect.TypeFor[oauthstore.ActorBinding]() {
		t.Error("the public registration reply changes when fields are added to the storage row")
	}
	got, err := json.Marshal(response)
	const want = `{"binding_id":"binding-id","session":"pilot-session","actor_uid":"actor-uid","binding_generation":3,"registrar":"configured-registrar","owner":"configured-owner","thumbprint":"key-thumbprint"}`
	if err != nil || string(got) != want {
		t.Fatalf("registration reply = %s, %v; want %s", got, err, want)
	}
}
