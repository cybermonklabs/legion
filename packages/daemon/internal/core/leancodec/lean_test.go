//go:build leancopy

package leancodec

import (
	"math"
	"math/bits"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The type numbers of Cores/Core/Link.lean's roundtrip.
const (
	kindInt64 uint32 = iota
	kindBool
	kindString
	kindInt64s
	kindStrings
	kindOpen
	kindClose
	kindMoot
)

// linked stops a test that runs the Lean copy where no copy is linked. This file builds only with
// the tag leancopy, so an untagged binary holds no such test; where the run expects the copy
// (leanlink.Expected) and none is linked, the test fails rather than report a run it never made.
func linked(t *testing.T) {
	t.Helper()
	if leanlink.Available {
		return
	}
	if leanlink.Expected() {
		t.Fatal("no Lean copy is linked, though this run expects one (the tag leancopy or LEGION_LEAN_EXPECTED): build with the tags leancopy and cgo and the entry's archive, as cores.bzl's entry tests do")
	}
	t.Skip("built without the tags leancopy and cgo: no Lean copy is linked")
}

var words = []string{"", "a", "step", "T1", "é", "日本", "#1", strings.Repeat("x", 300)}

func someString(r *rand.Rand) string { return words[r.IntN(len(words))] }

func someInt64(r *rand.Rand) int64 {
	edges := []int64{0, 1, -1, 127, 128, math.MaxInt64, math.MinInt64, math.MaxInt64 - 3}
	if r.IntN(2) == 0 {
		return edges[r.IntN(len(edges))]
	}
	return int64(r.Uint64())
}

func values[T any](n int, seed uint64, some func(*rand.Rand) T) []T {
	r := rand.New(rand.NewPCG(seed, 0))
	out := make([]T, n)
	for i := range out {
		out[i] = some(r)
	}
	return out
}

func someOpen(r *rand.Rand) core.Open {
	return core.Open{Kind: someString(r), Subject: someString(r), Episode: someInt64(r), Owner: someString(r),
		WorkLimit: core.Bound(someString(r)), Until: core.Time(someInt64(r))}
}

func someClose(r *rand.Rand) core.Close {
	return core.Close{Kind: someString(r), Subject: someString(r), Episode: someInt64(r), Outcome: core.Outcome(someString(r))}
}

func someMoot(r *rand.Rand) core.Moot {
	return core.Moot{Kind: someString(r), Subject: someString(r), Episode: someInt64(r), By: core.Withdrawal(someString(r))}
}

func someList[T any](some func(*rand.Rand) T) func(*rand.Rand) []T {
	return func(r *rand.Rand) []T {
		var xs []T
		for range r.IntN(4) {
			xs = append(xs, some(r))
		}
		return xs
	}
}

func putList[T any](put func(*Writer, T)) func(*Writer, []T) {
	return func(w *Writer, xs []T) { List(w, xs, put) }
}

func getList[T any](get func(*Reader) T) func(*Reader) []T {
	return func(r *Reader) []T { return ReadList(r, get) }
}

func markList[T any](mark func(int64, T) T) func(int64, []T) []T {
	return func(place int64, xs []T) []T { return MarkList(place, xs, mark) }
}

const seed = 6532

func TestCodecAgreesWithLean(t *testing.T) {
	linked(t)
	checks := []error{
		RoundTrip(leancopy.Copy, kindInt64, values(200, seed, someInt64), (*Writer).Int64, (*Reader).Int64, MarkInt64),
		RoundTrip(leancopy.Copy, kindBool, []bool{false, true}, (*Writer).Bool, (*Reader).Bool, MarkBool),
		RoundTrip(leancopy.Copy, kindString, words, (*Writer).String, (*Reader).String, MarkString),
		RoundTrip(leancopy.Copy, kindInt64s, values(50, seed, someList(someInt64)), putList((*Writer).Int64),
			getList((*Reader).Int64), markList(MarkInt64)),
		RoundTrip(leancopy.Copy, kindStrings, values(50, seed, someList(someString)), putList((*Writer).String),
			getList((*Reader).String), markList(MarkString)),
		RoundTrip(leancopy.Copy, kindOpen, values(200, seed, someOpen), PutOpen, GetOpen, MarkOpen),
		RoundTrip(leancopy.Copy, kindClose, values(200, seed, someClose), PutClose, GetClose, MarkClose),
		RoundTrip(leancopy.Copy, kindMoot, values(200, seed, someMoot), PutMoot, GetMoot, MarkMoot),
	}
	for _, err := range checks {
		if err != nil {
			t.Error(err)
		}
	}
}

// Go writers and readers that agree with each other and differ from the copy: only the marks tell
// them from it, and the round trip names the first value.
func TestCodecAgreesWithLean_PlantedFault(t *testing.T) {
	linked(t)
	t.Run("swapped_fields", func(t *testing.T) {
		put := func(w *Writer, o core.Open) {
			o.Kind, o.Subject = o.Subject, o.Kind
			PutOpen(w, o)
		}
		get := func(r *Reader) core.Open {
			o := GetOpen(r)
			o.Kind, o.Subject = o.Subject, o.Kind
			return o
		}
		opens := []core.Open{{Kind: "step", Subject: "T1", Episode: 4, Owner: "arch", WorkLimit: core.DeliverBound}}
		err := RoundTrip(leancopy.Copy, kindOpen, opens, put, get, MarkOpen)
		if err == nil || !strings.Contains(err.Error(), "value 0 of type 5") || !strings.Contains(err.Error(), "Kind:step#3") {
			t.Fatalf("the round trip answered %v, want a failure naming value 0 and the swapped Kind", err)
		}
	})
	t.Run("reversed_list", func(t *testing.T) {
		put := func(w *Writer, xs []int64) {
			xs = slices.Clone(xs)
			slices.Reverse(xs)
			List(w, xs, (*Writer).Int64)
		}
		get := func(r *Reader) []int64 {
			xs := ReadList(r, (*Reader).Int64)
			slices.Reverse(xs)
			return xs
		}
		err := RoundTrip(leancopy.Copy, kindInt64s, [][]int64{{17, 29}}, put, get, markList(MarkInt64))
		if err == nil || !strings.Contains(err.Error(), "value 0 of type 3") {
			t.Fatalf("the round trip answered %v, want a failure naming value 0", err)
		}
	})
	t.Run("big_endian_int64", func(t *testing.T) {
		swap := func(v int64) int64 { return int64(bits.ReverseBytes64(uint64(v))) }
		put := func(w *Writer, v int64) { w.Int64(swap(v)) }
		get := func(r *Reader) int64 { return swap(r.Int64()) }
		err := RoundTrip(leancopy.Copy, kindInt64, []int64{258}, put, get, MarkInt64)
		if err == nil || !strings.Contains(err.Error(), "value 0 of type 0") {
			t.Fatalf("the round trip answered %v, want a failure naming value 0", err)
		}
	})
}

func TestLeanRefusesInvalidUTF8(t *testing.T) {
	linked(t)
	if _, err := leancopy.Copy.RoundTrip(kindString, []byte{2, 0xc3, 0x28}); err == nil {
		t.Fatal("the copy decoded a string that is not UTF-8")
	}
}

// A Lean call cannot be preempted, so a call past leanlink.Deadline must end the test binary rather
// than hang it or pass. The child process makes one slow call under a deadline of a millisecond.
func TestLeanCallPastItsDeadlineEndsTheBinary(t *testing.T) {
	linked(t)
	if os.Getenv("LEANCODEC_DEADLINE_CHILD") == "1" {
		leanlink.Deadline = time.Millisecond
		var w Writer
		List(&w, make([]int64, 2_000_000), (*Writer).Int64)
		_, _ = leancopy.Copy.RoundTrip(kindInt64s, w.Bytes())
		return
	}
	child := exec.Command(os.Args[0], "-test.run=^TestLeanCallPastItsDeadlineEndsTheBinary$")
	child.Env = append(os.Environ(), "LEANCODEC_DEADLINE_CHILD=1")
	out, err := child.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "ran past the deadline of 1ms") {
		t.Fatalf("the child ended with %v, want a panic naming the deadline:\n%s", err, out)
	}
}
