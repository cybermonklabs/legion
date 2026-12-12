package dispatchblocks

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// A version answer carries its typed blocks beside its tree; a block list is read only beside a
// tree a client can decode, and an empty list stays an empty reading.
func TestReadTakesTheTypedBlocksBesideTheirTree(t *testing.T) {
	tree := json.RawMessage(`{"type":"doc","content":[{"type":"requirement","attrs":{"id":"r1"}}]}`)
	want := []Block{{ID: "r1", Type: "requirement"}, {ID: "k1", Type: "check", Refs: []Ref{
		{Attribute: "serves", Text: "dispatch://LEGION-1/spec#b-r1", Issue: "LEGION-1", Primary: true, Block: "r1"},
	}}}
	got, err := Read(tree, &want)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Read = %#v, %v; want %#v", got, err, want)
	}
	empty := []Block{}
	if got, err := Read(json.RawMessage(`{"type":"doc"}`), &empty); err != nil || len(got) != 0 {
		t.Fatalf("Read of an empty list = %#v, %v; want no block and no error", got, err)
	}
	// An empty text has no tree, and its answer's list is empty.
	if got, err := Read(nil, &empty); err != nil || len(got) != 0 {
		t.Fatalf("Read of an empty text = %#v, %v; want no block and no error", got, err)
	}
}

// A server of a build before typed blocks, or one that could not read the version's tree, gives
// an answer this read refuses, so a caller never reads a version as holding no requirement; a
// tree that is no document is refused too.
func TestReadRefusesAnAnswerWithoutItsBlocks(t *testing.T) {
	blocks := []Block{}
	if _, err := Read(json.RawMessage(`{"type":"doc"}`), nil); !errors.Is(err, ErrNoBlockFacts) {
		t.Errorf("Read with no typed_blocks = %v, want ErrNoBlockFacts", err)
	}
	if _, err := Read(nil, nil); !errors.Is(err, ErrNoBlockFacts) {
		t.Errorf("Read with neither = %v, want ErrNoBlockFacts", err)
	}
	if _, err := Read(json.RawMessage(`{"type":"paragraph"}`), &blocks); err == nil || !strings.Contains(err.Error(), "not doc") {
		t.Errorf("Read of a tree that is no document = %v, want it refused", err)
	}
}

// A reference is pinned in Dispatch's canonical spelling, the primary document as spec.
func TestPinnedToWritesTheCanonicalReferenceAtAVersion(t *testing.T) {
	for _, tc := range []struct {
		ref  Ref
		want string
	}{
		{Ref{Issue: "LEGION-1", Primary: true, Block: "r:2", Pin: 7}, "dispatch://LEGION-1/spec#b-r%3A2@v3"},
		{Ref{Project: "ACME", Slug: "roadmap", Block: "goal"}, "dispatch://ACME/artifact/roadmap#b-goal@v3"},
	} {
		if got := tc.ref.PinnedTo(3); got != tc.want {
			t.Errorf("PinnedTo(3) of %#v = %q, want %q", tc.ref, got, tc.want)
		}
	}
}
