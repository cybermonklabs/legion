package atefake

import (
	"crypto/sha256"
	"fmt"
	"testing"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
)

func TestControlDescriptorMatchesForkCut(t *testing.T) {
	// Both Bazel and module-mode Go must link the descriptor from this fork cut.
	const cut = "ef10c1dfc02726707717165ac44d2518a459a705"
	const want = "ac0b23d9155f4c54fcaacd637806cf1b832a47b5fc0e712481adcf349ea3b3e3"
	bytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(protodesc.ToFileDescriptorProto(ateapi.File_api_ateapi_v1_ateapi_proto))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(bytes)); got != want {
		t.Fatalf("linked Agent Substrate descriptor is %s; fork cut %s expects %s", got, cut, want)
	}
}
