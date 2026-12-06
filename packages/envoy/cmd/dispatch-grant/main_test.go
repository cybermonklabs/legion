package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// The document is natsgrant.Dispatch(machineID) at this commit: exactly the keys publish and
// subscribe, each with exactly the keys allow and deny, and each list the grant's own list, sorted,
// entry for entry. The test decodes the document into maps rather than through asset, so a renamed,
// missing or extra key fails here, and sorts the grant's lists itself.
func TestTheDocumentIsDispatchsGrant(t *testing.T) {
	t.Parallel()
	grant := natsgrant.Dispatch(machineID)
	// A subscribe entry with a queue group is a subject, a space and the group; the grant holds
	// such entries, so this test also holds their text.
	require.True(t, slices.ContainsFunc(grant.Subscribe, func(entry string) bool { return strings.Contains(entry, " ") }),
		"natsgrant.Dispatch(%q) holds no subscribe entry with a queue group", machineID)
	want := map[string]map[string][]string{
		"publish":   {"allow": grant.Publish, "deny": grant.PublishDeny},
		"subscribe": {"allow": grant.Subscribe, "deny": grant.SubscribeDeny},
	}

	document, err := render(grant)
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
			require.Equal(t, sortedCopy(want[name][key]), list,
				"%s.%s is not natsgrant.Dispatch(%q)'s list, sorted", name, key, machineID)
		}
	}
}

// An empty list is written as [], each list is sorted, a subscribe entry keeps its queue group
// after its space, a > is not escaped, and the bytes are Go's encoder's with two-space indents
// and one newline at the end.
func TestTheDocumentsBytes(t *testing.T) {
	t.Parallel()
	document, err := render(natsgrant.Permissions{
		Publish:   []string{"b.>", "a.*"},
		Subscribe: []string{"notifications.role.> queue", "_INBOX.>"},
	})
	require.NoError(t, err)
	require.Equal(t, `{
  "publish": {
    "allow": [
      "a.*",
      "b.>"
    ],
    "deny": []
  },
  "subscribe": {
    "allow": [
      "_INBOX.>",
      "notifications.role.> queue"
    ],
    "deny": []
  }
}
`, string(document))
}

// run writes the same bytes to a path it is given as to stdout without one, and refuses two
// arguments as a usage error.
func TestRunWritesThePathOrStdout(t *testing.T) {
	t.Parallel()
	want, err := render(natsgrant.Dispatch(machineID))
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
	require.Contains(t, stderr.String(), "usage: dispatch-grant [<path>]")
	require.Empty(t, stdout.String())
}

// sortedCopy is list sorted, as a new list that is empty rather than nil when list is, as a
// decoded [] is.
func sortedCopy(list []string) []string {
	copied := append([]string{}, list...)
	slices.Sort(copied)
	return copied
}
