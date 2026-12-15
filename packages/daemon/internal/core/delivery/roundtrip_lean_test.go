package delivery_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/delivery/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

func linked(t *testing.T) {
	t.Helper()
	if !leanlink.Available {
		t.Skip("built without the tags leancopy and cgo: no Lean copy is linked")
	}
}

func roundTrip(kind uint32, vs []any, put func(*leancodec.Writer, any), get func(*leancodec.Reader) any) error {
	return leancodec.RoundTrip(leancopy.Copy, kind, vs, put, get, leancopy.Mark)
}

func reader(like any) func(*leancodec.Reader) any {
	return func(r *leancodec.Reader) any { return leancopy.GetAs(r, like) }
}

func TestCodecAgreesWithLean(t *testing.T) {
	linked(t)
	for kind, like := range leancopy.Types {
		err := roundTrip(uint32(kind), leancopy.Values(50, 6532+uint64(kind), like), leancopy.Put, reader(like))
		if err != nil {
			t.Error(err)
		}
	}
}

// A Go writer and reader of Task that agree with each other and swap ID and Agent: only the copy's
// marks tell them apart, and the round trip names the first value of the type.
func TestCodecAgreesWithLean_PlantedFault(t *testing.T) {
	linked(t)
	swap := func(v any) any {
		u := v.(delivery.Task)
		u.ID, u.Agent = u.Agent, u.ID
		return u
	}
	put := func(w *leancodec.Writer, v any) { leancopy.Put(w, swap(v)) }
	get := func(r *leancodec.Reader) any { return swap(leancopy.GetAs(r, delivery.Task{})) }
	tasks := []any{delivery.Task{ID: "T1", Agent: "worker"}}
	const kindTask = 7
	err := roundTrip(kindTask, tasks, put, get)
	if err == nil {
		t.Fatal("the round trip passed a Task writer and reader that swap ID and Agent")
	}
	if !strings.Contains(err.Error(), "value 0 of type 7") || !strings.Contains(err.Error(), "ID:T1#2") {
		t.Fatalf("the round trip failed as %q, want it to name value 0 of type 7 and the swapped ID", err)
	}
	if err := roundTrip(kindTask, tasks, leancopy.Put, reader(delivery.Task{})); err != nil {
		t.Fatalf("the unchanged writer failed in the same run: %v", err)
	}
}

// The copy's type numbers are exactly leancopy.Types, the step's effect list the last.
func TestTypeNumbersCoverTheCore(t *testing.T) {
	linked(t)
	n := uint32(len(leancopy.Types))
	if _, err := leancopy.Copy.RoundTrip(n, leancopy.Encode(delivery.Obs{})); err == nil {
		t.Errorf("the copy answers type number %d, which leancopy.Types does not list", n)
	}
	if got := reflect.TypeOf(leancopy.Types[n-1]); got != reflect.TypeOf([]delivery.Effect(nil)) {
		t.Errorf("the last type number is %s, want the step's []delivery.Effect", got)
	}
}
