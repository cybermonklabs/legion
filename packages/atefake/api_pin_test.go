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
	const cut = "b850fc75d8bfe30a0f30da0b5fc24ad0ef88af53"
	const want = "1b4d7485ae9a19dfd4295d6aa7e4c3e0f4d87fb4ecd5be5b5f5f1fafc3991e56"
	bytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(protodesc.ToFileDescriptorProto(ateapi.File_api_ateapi_v1_ateapi_proto))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(bytes)); got != want {
		t.Fatalf("linked Agent Substrate descriptor is %s; fork cut %s expects %s", got, cut, want)
	}
}
