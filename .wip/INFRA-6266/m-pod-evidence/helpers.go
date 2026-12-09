// Package podmodelevidence is copied only into the historical evidence checkout.
// ITF decoding and execution remain modelreplay's; this package only reads named values.
package podmodelevidence

import (
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

func Replay(t *testing.T, name string, steps int, apply func(modelreplay.State, string, modelreplay.Record) error) {
	t.Helper()
	opts := modelreplay.RunOptions{Main: "tests/models/issue-pod/replay.qnt", Module: "pod_replay_" + name, Seed: "0x626603", Traces: 1, Samples: 1, Steps: steps}
	t.Logf("model=%s seed=%s traces=%d samples=%d steps=%d", opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
	traces := modelreplay.Quint(t).Run(t, opts)
	if len(traces) != 1 {
		t.Fatalf("model replay unavailable: got %d traces, want one", len(traces))
	}
	modelreplay.Replay(t, traces[0], func(s modelreplay.State) error {
		event, ok := Value(t, s.Vars, "last").(string)
		if !ok {
			t.Fatal("model replay unavailable: last is not text")
		}
		want, ok := Value(t, s.Vars, "s").(modelreplay.Record)
		if !ok {
			t.Fatal("model replay unavailable: s is not a record")
		}
		t.Logf("state=%d event=%s", s.Index, event)
		return apply(s, event, want)
	})
}
func Value(t testing.TB, record modelreplay.Record, name string) modelreplay.Value {
	t.Helper()
	var value modelreplay.Value
	found := false
	for key, v := range record {
		if key == name || strings.HasSuffix(key, "::"+name) {
			if found {
				t.Fatalf("model replay unavailable: ambiguous field %s", name)
			}
			value, found = v, true
		}
	}
	if !found {
		t.Fatalf("model replay unavailable: missing field %s", name)
	}
	return value
}
func Record(t testing.TB, r modelreplay.Record, name string) modelreplay.Record {
	t.Helper()
	v, ok := Value(t, r, name).(modelreplay.Record)
	if !ok {
		t.Fatalf("model replay unavailable: %s is not a record", name)
	}
	return v
}
func Number(t testing.TB, r modelreplay.Record, name string) int {
	t.Helper()
	n, ok := Value(t, r, name).(*big.Int)
	if !ok || !n.IsInt64() {
		t.Fatalf("model replay unavailable: %s is not a bounded integer", name)
	}
	return int(n.Int64())
}
func Role(t testing.TB, r modelreplay.Record, index int) modelreplay.Record {
	t.Helper()
	list, ok := Value(t, r, "roles").(modelreplay.List)
	if !ok || index >= len(list) {
		t.Fatalf("model replay unavailable: roles is %T", Value(t, r, "roles"))
	}
	role, ok := list[index].(modelreplay.Record)
	if !ok {
		t.Fatalf("model replay unavailable: role %d is not a record", index)
	}
	return role
}
func Difference(what string, got, want any) error {
	return fmt.Errorf("%s: Go=%v model=%v", what, got, want)
}
