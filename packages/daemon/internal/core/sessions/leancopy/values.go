// Package leancopy carries the sessions core to its Lean copy and back: the codec of every type of
// internal/core/sessions (codec.go), random values of them, and the Lean module Cores.Sessions.Link
// for leanlink (link.go; its archive is lake build Cores.Sessions.Link:archive in internal/core/lean).
// Only tests import this package.
package leancopy

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// Type is one struct of the sessions core: Check runs the copy's round trip over n values, and
// Local runs the Go codec's own round trip.
type Type struct {
	Name  string
	Check func(m leanlink.Module, n int, seed uint64) error
	Local func(n int, seed uint64) error
}

var words = []string{"", "a", "step", "T1", "workflow", "é", "日本", "#1", strings.Repeat("x", 300)}

var edges = []int64{0, 1, -1, 127, 128, math.MaxInt64, math.MinInt64, math.MaxInt64 - 3}

// Values gives n values of T from seed, every field filled through reflection, so a field the
// codec leaves out comes back as its zero value and fails the round trip. An empty list is nil,
// as the codec reads it.
func Values[T any](n int, seed uint64) []T {
	r := rand.New(rand.NewPCG(seed, 0))
	out := make([]T, n)
	for i := range out {
		fill(r, reflect.ValueOf(&out[i]).Elem())
	}
	return out
}

func fill(r *rand.Rand, v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(words[r.IntN(len(words))])
	case reflect.Int64:
		if r.IntN(2) == 0 {
			v.SetInt(edges[r.IntN(len(edges))])
		} else {
			v.SetInt(int64(r.Uint64()))
		}
	case reflect.Bool:
		v.SetBool(r.IntN(2) == 1)
	case reflect.Slice:
		n := r.IntN(4)
		if n == 0 {
			v.SetZero()
			return
		}
		s := reflect.MakeSlice(v.Type(), n, n)
		for i := range n {
			fill(r, s.Index(i))
		}
		v.Set(s)
	case reflect.Struct:
		for i := range v.NumField() {
			fill(r, v.Field(i))
		}
	default:
		panic(fmt.Sprintf("leancopy: no values for %s", v.Type()))
	}
}

func localRoundTrip[T any](values []T, put func(*leancodec.Writer, T), get func(*leancodec.Reader) T) error {
	for i, v := range values {
		var w leancodec.Writer
		put(&w, v)
		r := leancodec.NewReader(w.Bytes())
		got := get(r)
		if err := r.Done(); err != nil {
			return fmt.Errorf("value %d, %+v: %w", i, v, err)
		}
		if !reflect.DeepEqual(got, v) {
			return fmt.Errorf("value %d: read back %+v, want %+v", i, got, v)
		}
	}
	return nil
}
