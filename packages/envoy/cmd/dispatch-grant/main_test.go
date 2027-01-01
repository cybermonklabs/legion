package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// If this test fails because it is brittle, delete it.
func TestTheDocumentIsDispatchsGrant(t *testing.T) {
	t.Parallel()
	grant := natsgrant.Dispatch(machineID, natslayout.StoreAccountWords())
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
			require.ElementsMatch(t, want[name][key], list,
				"%s.%s does not hold natsgrant.Dispatch(%q)'s list", name, key, machineID)
			require.True(t, slices.IsSorted(list), "%s.%s is not sorted", name, key)
		}
	}
}

func TestTheListenersDocumentIsWhatTheAuthServiceGrantsEachEntryThatNamesAMachine(t *testing.T) {
	t.Parallel()
	now := time.Now()
	granted := map[string]natsgrant.Permissions{}
	for _, kind := range config.NATSServiceKinds() {
		for _, scope := range []string{"*", "EXAMPLE"} {
			services, err := config.ParseNATSServices(string(kind)+"/example-listener/"+scope+"=system:serviceaccount:example:listener", boot.Settings{})
			if err != nil {
				continue
			}
			token := func(context.Context, string) (identity.Caller, error) {
				return identity.Caller{Account: services[0].Account, IssuedAt: now, Expiry: now.Add(time.Hour)}, nil
			}
			decision, err := natscallout.Decide(t.Context(), natscallout.Deps{ServiceToken: token}, services,
				natscallout.Request{User: natscred.ServiceUser, Password: "token", Received: time.Now()})
			require.NoError(t, err, "%s", services[0].Text)
			granted[string(kind)] = decision.Grant
		}
	}
	require.Contains(t, granted, "dispatch", "the app's own entry names a machine")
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
	want, err := render(natsgrant.Dispatch(machineID, natslayout.StoreAccountWords()))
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
// requests and their answers, and the two reads of other services' consumers, the info of every
// consumer on the notifications stream and the message read of the session consumers' bucket.
// dispatch-grant.json holds none of them.
func TestTheStagedDocumentHoldsTheControllerEntriesAndTheReadsTheBrokerServesFirst(t *testing.T) {
	t.Parallel()
	staged := renderedDocument(t, "-staged")
	require.ElementsMatch(t, []string{
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers",
		"$JS.API.STREAM.MSG.GET.ENVOY_CONTROLLER_FEED_RECEIPTS",
		"envoy.dispatch.controller-delivery.*",
		"envoy.dispatch.controller-delivery-reply.*",
		"envoy.dispatch.controller-projection-reply.*",
		"envoy.dispatch.marked-expiry.v1",
		"$JS.API.CONSUMER.INFO.DISPATCH_MARKED_EXPIRIES.dispatch-marked-expiries",
		"$JS.API.CONSUMER.MSG.NEXT.DISPATCH_MARKED_EXPIRIES.dispatch-marked-expiries",
		"$JS.ACK.DISPATCH_MARKED_EXPIRIES.dispatch-marked-expiries.>",
	}, staged.Publish.Allow)
	require.ElementsMatch(t, []string{
		"envoy.dispatch.controller-delivery.* dispatch-controller-delivery",
		"envoy.dispatch.controller-delivery-reply.*",
		"envoy.dispatch.controller-projection.*",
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
	now := time.Now()
	services, err := config.ParseNATSServices("dispatch/dispatch/*=system:serviceaccount:example:dispatch", boot.Settings{})
	require.NoError(t, err)
	token := func(context.Context, string) (identity.Caller, error) {
		return identity.Caller{Account: services[0].Account, IssuedAt: now, Expiry: now.Add(time.Hour)}, nil
	}
	decision, err := natscallout.Decide(t.Context(), natscallout.Deps{ServiceToken: token}, services,
		natscallout.Request{User: natscred.ServiceUser, Password: "token", Received: now})
	require.NoError(t, err, "%s", services[0].Text)

	staged := renderedDocument(t, "-staged")
	require.NotEmpty(t, staged.Publish.Allow)
	for _, entry := range staged.Publish.Allow {
		require.Contains(t, decision.Grant.Publish, entry, "the dispatch entry's grant lacks the staged publish of %s", entry)
		require.NotContains(t, decision.Grant.PublishDeny, entry)
	}
	for _, entry := range staged.Subscribe.Allow {
		require.Contains(t, decision.Grant.Subscribe, entry, "the dispatch entry's grant lacks the staged subscribe of %s", entry)
		require.NotContains(t, decision.Grant.SubscribeDeny, entry)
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
