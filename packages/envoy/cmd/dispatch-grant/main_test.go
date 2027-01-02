package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatscallout"
)

// If this test fails because it is brittle, delete it.
func TestTheDocumentIsDispatchsGrant(t *testing.T) {
	t.Parallel()
	grant, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, machineID, natslayout.StoreAccountWords(), true, nil)
	require.NoError(t, err)
	want := map[string]map[string][]string{
		"publish":   {"allow": grant.Publish, "deny": grant.PublishDeny},
		"subscribe": {"allow": grant.Subscribe, "deny": grant.SubscribeDeny},
	}

	document, err := renderDispatch()
	require.NoError(t, err)
	var directions map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(document, &directions))
	require.ElementsMatch(t, []string{"publish", "subscribe"}, slices.Collect(maps.Keys(directions)))
	for name, raw := range directions {
		var lists map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(raw, &lists), "%s", name)
		require.ElementsMatch(t, []string{"allow", "deny"}, slices.Collect(maps.Keys(lists)), "the keys of %s", name)
		for key, rawList := range lists {
			var list []string
			require.NoError(t, json.Unmarshal(rawList, &list), "%s.%s", name, key)
			require.NotNil(t, list, "%s.%s is null, where an empty list is []", name, key)
			require.ElementsMatch(t, want[name][key], list,
				"%s.%s does not hold the list of Dispatch's entry for %q", name, key, machineID)
			require.True(t, slices.IsSorted(list), "%s.%s is not sorted", name, key)
		}
	}
}

func TestTheDocumentStandsAsARecordAndAsTheGrantOfAnEarlierRelease(t *testing.T) {
	t.Parallel()
	var document, refusals bytes.Buffer
	require.Zero(t, run(nil, &document, &refusals), refusals.String())
	records, err := natsgrant.ParseProgramRecords(fmt.Appendf(nil, `{"everyone":{"follow":[]},"dispatch":%s}`, document.Bytes()), nil, natslayout.StoreAccountWords())
	require.NoError(t, err)
	rights, err := records.NewDispatchRights(document.Bytes())
	require.NoError(t, err)
	require.Empty(t, rights)
}

func TestTheListenersDocumentIsWhatTheAuthServiceGrantsEachEntryThatNamesAMachine(t *testing.T) {
	t.Parallel()
	granted := testnatscallout.ServiceGrants(t, "example-listener")
	require.Contains(t, granted, "dispatch", "the app's own entry names a machine")
	entry, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, "example-listener", natslayout.StoreAccountWords(), true, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, entry.Publish, granted["dispatch"].Publish, "dispatch-grant.json has other rights than the auth service grants")
	require.ElementsMatch(t, entry.Subscribe, granted["dispatch"].Subscribe, "dispatch-grant.json has other rights than the auth service grants")
	delete(granted, "dispatch")

	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run([]string{"-listeners"}, &stdout, &stderr), stderr.String())
	var documents map[string]map[string]map[string][]string
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &documents), stdout.String())
	require.ElementsMatch(t, slices.Collect(maps.Keys(granted)), slices.Collect(maps.Keys(documents)))
	for kind, grant := range granted {
		for name, want := range map[string]map[string][]string{
			"publish":   {"allow": grant.Publish, "deny": grant.PublishDeny},
			"subscribe": {"allow": grant.Subscribe, "deny": grant.SubscribeDeny},
		} {
			for key, list := range want {
				require.ElementsMatch(t, list, documents[kind][name][key], "%s.%s.%s is not what the auth service grants", kind, name, key)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestRunWritesThePathOrStdout(t *testing.T) {
	t.Parallel()
	want, err := renderDispatch()
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(nil, &stdout, &stderr), stderr.String())
	require.Equal(t, string(want), stdout.String())

	path := filepath.Join(t.TempDir(), "dispatch-grant.json")
	stdout.Reset()
	require.Equal(t, 0, run([]string{path}, &stdout, &stderr), stderr.String())
	written, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(want), string(written))
	require.Empty(t, stdout.String())

	require.Equal(t, 2, run([]string{path, path}, &stdout, &stderr))
	require.Contains(t, stderr.String(), "usage: dispatch-grant [-listeners] [<path>]")
	require.Empty(t, stdout.String())
}
