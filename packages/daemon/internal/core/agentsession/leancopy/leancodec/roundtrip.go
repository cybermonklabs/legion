package leancodec

import (
	"fmt"
	"reflect"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/agentsession/leancopy/leanlink"
)

// RoundTrip sends each value to the copy's round trip as type number kind, and returns an error that
// names the first value whose answer is not the value marked at place 1.
func RoundTrip[T any](copy leanlink.Module, kind uint32, values []T, put func(*Writer, T),
	get func(*Reader) T, mark func(int64, T) T) error {
	for i, v := range values {
		var w Writer
		put(&w, v)
		answer, err := copy.RoundTrip(kind, w.Bytes())
		if err != nil {
			return fmt.Errorf("value %d of type %d, %+v: %w", i, kind, v, err)
		}
		r := NewReader(answer)
		got := get(r)
		if err := r.Done(); err != nil {
			return fmt.Errorf("value %d of type %d, %+v: the answer % x does not read back: %w", i, kind, v, answer, err)
		}
		if want := mark(1, v); !reflect.DeepEqual(got, want) {
			return fmt.Errorf("value %d of type %d, %+v: the copy answered %+v, want %+v", i, kind, v, got, want)
		}
	}
	return nil
}
