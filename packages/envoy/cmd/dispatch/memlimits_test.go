package main

import (
	"io"
	"slices"
	"testing"
)

//nolint:paralleltest
func TestTheServerAndTheWorkerSetTheirGoMemoryLimitsAsTheyStart(t *testing.T) {
	lookup, container, set := processLookupEnv, containerMemory, setMemoryLimit
	t.Cleanup(func() { processLookupEnv, containerMemory, setMemoryLimit = lookup, container, set })
	var got []int64
	processLookupEnv = func(string) (string, bool) { return "", false }
	containerMemory = func() int64 { return 4 << 30 }
	setMemoryLimit = func(limit int64) int64 { got = append(got, limit); return 0 }
	if code, done := startProcess(nil, envGetter(map[string]string{}), io.Discard, io.Discard); done {
		t.Fatalf("the server's start ended the process with %d", code)
	}
	if code, done := startProcess([]string{"agent"}, envGetter(map[string]string{}), io.Discard, io.Discard); !done || code != 2 {
		t.Fatalf("the worker with no private worker settings: ended %t with %d, want true with 2", done, code)
	}
	if want := []int64{4 << 30 / 10 * 9, 3 << 30}; !slices.Equal(got, want) {
		t.Errorf("the server and then the worker set Go memory limits %v, want %v", got, want)
	}
}

func TestTheServerSetsItsGoMemoryLimitToNinetyPercentOfItsContainer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		container, want int64
	}{
		{24 << 30, 24 << 30 / 10 * 9},
		{8 << 30, 8 << 30 / 10 * 9},
		{0, 0},
	} {
		if got := serverGoLimit(row.container); got != row.want {
			t.Errorf("serverGoLimit(%d) = %d, want %d", row.container, got, row.want)
		}
	}
}

func TestTheWorkerSetsItsGoMemoryLimitToThreeGiB(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		container, want int64
	}{
		{4 << 30, 3 << 30},
		{0, 3 << 30},
		{2 << 30, 3 << 29},
	} {
		if got := workerGoLimit(row.container); got != row.want {
			t.Errorf("workerGoLimit(%d) = %d, want %d", row.container, got, row.want)
		}
	}
}

func TestAProcessSetsItsGoMemoryLimitUnlessGOMEMLIMITSetsIt(t *testing.T) {
	t.Parallel()
	without := func(string) (string, bool) { return "", false }
	with := func(name string) (string, bool) { return "2GiB", name == "GOMEMLIMIT" }
	for _, row := range []struct {
		name      string
		lookupEnv func(string) (string, bool)
		limit     int64
		want      int64
	}{
		{"no GOMEMLIMIT", without, 3 << 30, 3 << 30},
		{"GOMEMLIMIT set", with, 3 << 30, -1},
		{"no container limit", without, 0, -1},
	} {
		got := int64(-1)
		set := setGoLimit(row.lookupEnv, row.limit, func(limit int64) int64 { got = limit; return 0 })
		if got != row.want || set != (row.want >= 0) {
			t.Errorf("%s: set %d (reported %t), want %d", row.name, got, set, row.want)
		}
	}
}
