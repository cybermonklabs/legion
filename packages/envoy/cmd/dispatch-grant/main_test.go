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
	require.Contains(t, stderr.String(), "usage: dispatch-grant [-listeners] [<path>]")
	require.Empty(t, stdout.String())
}

// TestTheDocumentHoldsTheControllerEntriesButNotTheReadsTheBrokerServesFirst reads dispatch-grant.json
// as run writes it. It holds the controller entries, and it holds neither the info of every consumer on
// the notifications stream nor the message read of the session consumers' bucket: a deployment's broker
// serves those two before Dispatch's grant holds them.
func TestTheDocumentHoldsTheControllerEntriesButNotTheReadsTheBrokerServesFirst(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(nil, &stdout, &stderr), stderr.String())
	var document grantDocument
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &document), stdout.String())
	for _, entry := range []string{
		"$JS.API.STREAM.MSG.GET.ENVOY_CONTROLLER_FEED_RECEIPTS",
		"envoy.dispatch.controller-delivery.*",
		"envoy.dispatch.controller-delivery-reply.*",
		"envoy.dispatch.marked-expiry.v1",
		"$JS.API.CONSUMER.INFO.DISPATCH_MARKED_EXPIRIES.dispatch-marked-expiries",
		"$JS.API.CONSUMER.MSG.NEXT.DISPATCH_MARKED_EXPIRIES.dispatch-marked-expiries",
		"$JS.ACK.DISPATCH_MARKED_EXPIRIES.dispatch-marked-expiries.>",
	} {
		require.Contains(t, document.Publish.Allow, entry, "dispatch-grant.json lacks the publish of %s", entry)
	}
	for _, entry := range []string{
		"envoy.dispatch.controller-delivery.* dispatch-controller-delivery",
		"envoy.dispatch.controller-delivery-reply.*",
	} {
		require.Contains(t, document.Subscribe.Allow, entry, "dispatch-grant.json lacks the subscribe of %s", entry)
	}
	for _, entry := range []string{
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers",
	} {
		require.NotContains(t, document.Publish.Allow, entry, "dispatch-grant.json allows the publish of %s", entry)
	}
}
