package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestCurrentStateReadsVerificationFromDispatch(t *testing.T) {
	const issue = "DEMO-9"
	state := api.State{Issues: map[string]api.Issue{
		issue:    {Key: issue, RunEpoch: new(int64(2)), Phase: phase.Verifying},
		"DEMO-8": {Key: "DEMO-8", RunEpoch: new(int64(4)), Phase: phase.Implementing},
	}}
	var reads []string
	got := stateDispatchVerification(state, func(key string) (dispatch.IssueResults, error) {
		reads = append(reads, key)
		return dispatch.IssueResults{Issue: issue, Checks: []dispatch.CheckBlock{{BlockID: "build", When: dispatch.CheckAfterMerge,
			PassStands: dispatch.PassStands{Answer: "no", Reason: "fail"}}}}, nil
	})
	if !slices.Equal(reads, []string{issue}) || !slices.Equal(got, []string{"Dispatch verification DEMO-9: build: no (fail)"}) {
		t.Fatalf("reads %v and output %q", reads, got)
	}
	missing := stateDispatchVerification(state, func(string) (dispatch.IssueResults, error) { return dispatch.IssueResults{}, errors.New("unavailable") })
	empty := stateDispatchVerification(state, func(string) (dispatch.IssueResults, error) {
		return dispatch.IssueResults{Issue: issue, Checks: []dispatch.CheckBlock{}}, nil
	})
	if !slices.Equal(missing, []string{"Dispatch verification DEMO-9: unread (unavailable)"}) ||
		!slices.Equal(empty, []string{"Dispatch verification DEMO-9: no recorded checks"}) {
		t.Fatalf("unread %q and empty %q must be distinguishable", missing, empty)
	}
}

func TestStateReadsDispatchVerificationAtAndAboveTheRunStateContract(t *testing.T) {
	stateVerificationDispatch(t, `#!/bin/sh
[ "$*" = "api --path /api/v1/issues/DEMO-9/results" ] || exit 2
printf '%s\n' '{"issue":"DEMO-9","checks":[]}'
`)
	entries := api.NumberedEntries()
	entry := slices.IndexFunc(entries, func(e api.NumberedEntry) bool { return e.Slug == "engine-run-state" })
	if entry < 0 {
		t.Fatal("the daemon has no engine-run-state contract entry")
	}
	first := entries[entry].Number
	for _, tc := range []struct {
		name   string
		caller int
		want   string
	}{
		{name: "before entry", caller: first - 1, want: "open production checks: none"},
		{name: "at entry", caller: first, want: "Dispatch verification DEMO-9: no recorded checks"},
		{name: "newer daemon", caller: api.DaemonAPIVersion() + 1, want: "Dispatch verification DEMO-9: no recorded checks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := api.State{
				Contract: &api.ContractView{Daemon: api.DaemonAPIVersion() + 1, Caller: tc.caller},
				Issues:   map[string]api.Issue{"DEMO-9": {Key: "DEMO-9", Phase: phase.Verifying}},
			}
			var out strings.Builder
			printStateVerification(t.Context(), &out, state)
			if got := out.String(); !strings.Contains(got, tc.want) {
				t.Errorf("verification output at contract %d = %q, want %q", tc.caller, got, tc.want)
			}
		})
	}
}

func TestStateShowsWhyDispatchVerificationWasUnread(t *testing.T) {
	stateVerificationDispatch(t, `#!/bin/sh
printf '\033[31m%s\n' 'run dispatch login first' >&2
exit 7
`)
	state := api.State{
		Issues: map[string]api.Issue{"DEMO-9": {Key: "DEMO-9", Phase: phase.Verifying, RunEpoch: new(int64(3))}},
	}
	var out strings.Builder
	printStateVerification(t.Context(), &out, state)
	if got := out.String(); !strings.Contains(got, "unread") || !strings.Contains(got, "exit status 7") ||
		!strings.Contains(got, "run dispatch login first") || strings.ContainsRune(got, '\x1b') {
		t.Fatalf("verification output = %q, want unread with the exit status and printable login instructions", got)
	}
}

func stateVerificationDispatch(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "dispatch"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}
