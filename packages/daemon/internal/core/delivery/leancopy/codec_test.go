package leancopy

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
)

func TestCodecRoundTrips(t *testing.T) {
	for kind, like := range Types {
		for i, v := range Values(100, 6532+uint64(kind), like) {
			r := leancodec.NewReader(Encode(v))
			got := GetAs(r, like)
			if err := r.Done(); err != nil {
				t.Fatalf("value %d of type %d, %+v: %v", i, kind, v, err)
			}
			if !reflect.DeepEqual(got, v) {
				t.Fatalf("value %d of type %d: read back %+v, want %+v", i, kind, got, v)
			}
		}
	}
}

// A state cut short, or followed by bytes of something else, is refused.
func TestDecodeRefusesAPartialState(t *testing.T) {
	b := Encode(delivery.State{Now: 5, Tasks: []delivery.Task{{ID: "T1", Agent: "a"}}})
	if _, err := Decode[delivery.State](b[:len(b)-1]); err == nil {
		t.Error("a state with its last byte cut decoded")
	}
	if _, err := Decode[delivery.State](append(b, 0)); err == nil {
		t.Error("a state with a byte after it decoded")
	}
	if s, err := Decode[delivery.State](b); err != nil || s.Tasks[0].ID != "T1" {
		t.Errorf("the whole state decoded as %+v, %v", s, err)
	}
}
