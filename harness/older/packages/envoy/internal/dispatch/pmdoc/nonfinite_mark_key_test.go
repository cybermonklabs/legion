package pmdoc

import (
	"math"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestNaNAnchorMarkKeysDistinguishFiniteAttributes(t *testing.T) {
	t.Parallel()
	key := func(number float64) string {
		t.Helper()
		node, err := deltaTextNode("x", crdt.Attributes{"proofComment--AAAAAAAA": map[string]any{
			"id": "c1", "nonfinite": math.NaN(), "number": number,
		}}, true)
		if err != nil {
			t.Fatal(err)
		}
		return markAttributeKey(node.Marks[0])
	}
	if first, second := key(1), key(2); first == second {
		t.Errorf("two anchor marks with NaN and different finite attributes share Y.Text key %q", first)
	}
}
