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

// TestTheDocumentIsDispatchsGrant: dispatch-grant.json's lists and dispatch-grant-staged.json's allows
// are the lists of Dispatch's entry, so the document is that grant less natsgrant.DispatchStaged, and
// no staged allow is also one of its own.
//
// If this test fails because it is brittle, delete it.
func TestTheDocumentIsDispatchsGrant(t *testing.T) {
	t.Parallel()
	grant, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, machineID, natslayout.StoreAccountWords(), true, nil)
	require.NoError(t, err)
	want := map[string]map[string][]string{
		"publish":   {"allow": grant.Publish, "deny": grant.PublishDeny},
		"subscribe": {"allow": grant.Subscribe, "deny": grant.SubscribeDeny},
	}
	stagedGrant := natsgrant.DispatchStaged()
	staged := map[string]map[string][]string{
		"publish":   {"allow": stagedGrant.Publish},
		"subscribe": {"allow": stagedGrant.Subscribe},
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
			require.ElementsMatch(t, want[name][key], slices.Concat(list, staged[name][key]),
				"%s.%s and the staged %s do not hold the list of Dispatch's entry for %q", name, key, key, machineID)
			require.True(t, slices.IsSorted(list), "%s.%s is not sorted", name, key)
		}
	}
}

// TestTheDocumentStandsAsARecordAndAsTheGrantOfAnEarlierRelease: a record that copies
// dispatch-grant.json lacks exactly the allows of dispatch-grant-staged.json, against the document as
// an earlier release's grant, and a record that also holds them lacks no right.
func TestTheDocumentStandsAsARecordAndAsTheGrantOfAnEarlierRelease(t *testing.T) {
	t.Parallel()
	var document, refusals bytes.Buffer
	require.Zero(t, run(nil, &document, &refusals), refusals.String())
	staged := natsgrant.DispatchStaged()
	var stagedRights []string
	for _, subject := range staged.Publish {
		stagedRights = append(stagedRights, "publish "+subject)
	}
	for _, subject := range staged.Subscribe {
		stagedRights = append(stagedRights, "subscribe "+subject)
	}
	var whole grantDocument
	require.NoError(t, json.Unmarshal(document.Bytes(), &whole))
	whole.Publish.Allow = slices.Concat(whole.Publish.Allow, staged.Publish)
	whole.Subscribe.Allow = slices.Concat(whole.Subscribe.Allow, staged.Subscribe)
	wholeRecord, err := json.Marshal(whole)
	require.NoError(t, err)

	for _, row := range []struct {
		name   string
		record []byte
		lacks  []string
	}{
		{"a copy of the document", document.Bytes(), stagedRights},
		{"the document and the staged allows", wholeRecord, []string{}},
	} {
		records, err := natsgrant.ParseProgramRecords(fmt.Appendf(nil, `{"everyone":{"follow":[]},"dispatch":%s}`, row.record), nil, natslayout.StoreAccountWords())
		require.NoError(t, err, row.name)
		rights, err := records.NewDispatchRights(document.Bytes())
		require.NoError(t, err, row.name)
		lacks := []string{}
		for _, right := range rights {
			require.Empty(t, right.DeniedBy, "%s: %+v", row.name, right)
			lacks = append(lacks, right.Direction+" "+right.Subject)
		}
		require.ElementsMatch(t, row.lacks, lacks, row.name)
	}
}

func TestTheListenersDocumentIsWhatTheAuthServiceGrantsEachEntryThatNamesAMachine(t *testing.T) {
	t.Parallel()
	granted := testnatscallout.ServiceGrants(t, "example-listener")
	require.Contains(t, granted, "dispatch", "the app's own entry names a machine")
	entry, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, "example-listener", natslayout.StoreAccountWords(), true, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, entry.Publish, granted["dispatch"].Publish, "Dispatch's entry has other rights than the auth service grants")
	require.ElementsMatch(t, entry.Subscribe, granted["dispatch"].Subscribe, "Dispatch's entry has other rights than the auth service grants")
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
	require.Contains(t, stderr.String(), "usage: dispatch-grant [-listeners | -staged] [<path>]")
	require.Empty(t, stdout.String())

	stderr.Reset()
	require.Equal(t, 2, run([]string{"-listeners", "-staged"}, &stdout, &stderr))
	require.Contains(t, stderr.String(), "usage: dispatch-grant [-listeners | -staged] [<path>]")
	require.Empty(t, stdout.String())
}

func renderedDocument(t *testing.T, args ...string) grantDocument {
	t.Helper()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(args, &stdout, &stderr), stderr.String())
	var document grantDocument
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &document), stdout.String())
	return document
}

// TestTheStagedDocumentHoldsTheControllerEntriesAndTheReadsTheBrokerServesFirst reads
// dispatch-grant-staged.json as run -staged writes it: the controller entries, the cutover operator's
// requests and their answers, and the question about a mailbox's floor with its answers. It holds no
// read of another service's consumer. dispatch-grant.json holds none of them.
func TestTheStagedDocumentHoldsTheControllerEntriesAndTheReadsTheBrokerServesFirst(t *testing.T) {
	t.Parallel()
	staged := renderedDocument(t, "-staged")
	require.ElementsMatch(t, []string{
		"$JS.API.STREAM.MSG.GET.ENVOY_CONTROLLER_FEED_RECEIPTS",
		"envoy.dispatch.controller-delivery.*",
		"envoy.dispatch.controller-delivery-reply.*",
		"envoy.dispatch.controller-projection-reply.*",
		"$JS.API.CONSUMER.INFO.ENVOY_KEPT_NOTICES.dispatch-marked-expiries",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_KEPT_NOTICES.dispatch-marked-expiries",
		"$JS.ACK.ENVOY_KEPT_NOTICES.dispatch-marked-expiries.>",
		"envoy.dispatch.historical-mail-floor.v1",
		"envoy.dispatch.marked-expiry.v1",
	}, staged.Publish.Allow)
	require.ElementsMatch(t, []string{
		"envoy.dispatch.controller-delivery.* dispatch-controller-delivery",
		"envoy.dispatch.controller-delivery-reply.*",
		"envoy.dispatch.controller-projection.*",
		"envoy.dispatch.historical-mail-floor-reply.*",
	}, staged.Subscribe.Allow)
	require.Equal(t, []string{}, staged.Publish.Deny)
	require.Equal(t, []string{}, staged.Subscribe.Deny)

	published := renderedDocument(t)
	for _, entry := range staged.Publish.Allow {
		require.NotContains(t, published.Publish.Allow, entry, "dispatch-grant.json allows the staged publish of %s", entry)
	}
	for _, entry := range staged.Subscribe.Allow {
		require.NotContains(t, published.Subscribe.Allow, entry, "dispatch-grant.json allows the staged subscribe of %s", entry)
	}
}

// TestTheAuthServiceGrantsADispatchEntryTheStagedDocument: the grant with which the auth service
// answers a client of a dispatch entry holds every allow of dispatch-grant-staged.json.
func TestTheAuthServiceGrantsADispatchEntryTheStagedDocument(t *testing.T) {
	t.Parallel()
	grant, found := testnatscallout.ServiceGrants(t, "dispatch")["dispatch"]
	require.True(t, found, "the auth service grants no dispatch entry")

	staged := renderedDocument(t, "-staged")
	require.NotEmpty(t, staged.Publish.Allow)
	for _, entry := range staged.Publish.Allow {
		require.Contains(t, grant.Publish, entry, "the dispatch entry's grant lacks the staged publish of %s", entry)
		require.NotContains(t, grant.PublishDeny, entry)
	}
	for _, entry := range staged.Subscribe.Allow {
		require.Contains(t, grant.Subscribe, entry, "the dispatch entry's grant lacks the staged subscribe of %s", entry)
		require.NotContains(t, grant.SubscribeDeny, entry)
	}
}

// TestAStagedDocumentHoldsNoDenyAndAnEmptiedOneHoldsEmptyLists: dispatch-grant-staged.json writes
// empty deny lists for any grant, and the staged grant that a release leaves once it moves each entry
// into Dispatch renders as four empty lists.
func TestAStagedDocumentHoldsNoDenyAndAnEmptiedOneHoldsEmptyLists(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		grant              natsgrant.Permissions
		publish, subscribe []string
	}{
		{"emptied", natsgrant.Permissions{}, []string{}, []string{}},
		{"with denies", natsgrant.Permissions{Publish: []string{"a"}, Subscribe: []string{"b"}, PublishDeny: []string{"c"}, SubscribeDeny: []string{"d"}}, []string{"a"}, []string{"b"}},
	} {
		document, err := renderStaged(row.grant)
		require.NoError(t, err, row.name)
		var staged grantDocument
		require.NoError(t, json.Unmarshal(document, &staged), row.name)
		require.Equal(t, row.publish, staged.Publish.Allow, row.name)
		require.Equal(t, row.subscribe, staged.Subscribe.Allow, row.name)
		require.Equal(t, []string{}, staged.Publish.Deny, row.name)
		require.Equal(t, []string{}, staged.Subscribe.Deny, row.name)
	}
}
