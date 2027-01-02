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
	const cut = "e25999d9378a3ea22b66ef61b6bc9bb90c92c818"
	const want = "3825b0bad28d1651fc0b8534f8993cf6df616e52603f56e9ec03de21b53182f5"
	bytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(protodesc.ToFileDescriptorProto(ateapi.File_api_ateapi_v1_ateapi_proto))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(bytes)); got != want {
		t.Fatalf("linked Agent Substrate descriptor is %s; fork cut %s expects %s", got, cut, want)
	}
}
