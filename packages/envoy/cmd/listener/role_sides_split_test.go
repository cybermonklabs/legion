//go:build testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	identityboot "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats/calloutinventory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

// splitHub is a hub at natslayout.StepContainment behind the broker's auth service: each store lies in its own
// account, and a client reaches it through the imports of that step alone. An admin of an account does
// everything there and nothing in another one. It starts with the stores that a hub without a role service has.
type splitHub struct {
	url    string
	tokens map[string]string
	admins map[string]*natsgo.Conn
	logs   *logtest.Buffer
}

func startSplitHub(t *testing.T, services ...string) *splitHub {
	t.Helper()
	return startSplitHubWithout(t, func(string) bool { return false }, services...)
}

func startSplitHubWithout(t *testing.T, missing func(subject string) bool, services ...string) *splitHub {
	t.Helper()
	layout, err := natslayout.Declared(natslayout.StepContainment, natslayout.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range layout.Accounts {
		layout.Accounts[i].ServiceImports = slices.DeleteFunc(layout.Accounts[i].ServiceImports, func(imported natslayout.ServiceImport) bool { return missing(imported.Subject) })
	}
	keys, seeds, users := testnats.NewCalloutKeys(t), map[string]string{}, map[string]string{}
	for _, store := range layout.StoreAccounts() {
		seeds[store.Name], users[store.Name] = testnats.User(t)
	}
	_, url := testnats.StartConfig(t, splitConfig(t, layout, keys, users), []string{"-js"}, false, testnats.AwaitSeed(seeds[natslayout.StoreAccount]))
	hub := &splitHub{url: url, tokens: map[string]string{}, admins: map[string]*natsgo.Conn{}, logs: &logtest.Buffer{}}
	for _, store := range layout.StoreAccounts() {
		conn, err := testnats.ConnectSeed(t, url, seeds[store.Name])
		if err != nil {
			t.Fatalf("connect as the admin of %s: %v", store.Name, err)
		}
		t.Cleanup(conn.Close)
		for _, stream := range store.JetStream.Streams {
			hub.admins[stream] = conn
		}
	}
	hub.makeStores(t, func(stream string) bool { return !roleServiceStore(stream) })
	hub.startAuthService(t, keys, services)
	return hub
}

func roleServiceStore(stream string) bool {
	return stream == native.RoleMailboxStream || slices.Contains(natsgrant.RoleServiceStores(), stream)
}

func (h *splitHub) makeStores(t *testing.T, made func(stream string) bool) {
	t.Helper()
	for stream, config := range rolestoretest.Configs() {
		if !made(stream) {
			continue
		}
		config.Metadata = maps.Clone(config.Metadata)
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		config.Metadata[bus.StreamIDMetadataKey] = id.New()
		testnats.CreateStreamOn(t, h.adminOf(stream), config)
	}
}

func (h *splitHub) adminOf(stream string) *natsgo.Conn {
	return h.admins[stream]
}

func splitConfig(t *testing.T, layout natslayout.Layout, keys testnats.CalloutKeys, admins map[string]string) string {
	t.Helper()
	type table = map[string]any
	accounts, signed := table{}, []string{keys.ServicePublic}
	for _, account := range layout.Accounts {
		exports, imports, users := []table{}, []table{}, []table{}
		for _, export := range account.ServiceExports {
			service := table{"service": export.Subject, "accounts": export.To}
			if export.Response.Type != 0 {
				service["response_type"] = map[natslayout.ResponseType]string{natslayout.ResponseSingleton: "singleton", natslayout.ResponseStream: "stream"}[export.Response.Type]
			}
			if export.Response.Threshold != 0 {
				service["response_threshold"] = export.Response.Threshold.String()
			}
			exports = append(exports, service)
		}
		for _, export := range account.StreamExports {
			exports = append(exports, table{"stream": export.Subject, "accounts": export.To})
		}
		for _, imported := range account.ServiceImports {
			imports = append(imports, table{"service": table{"account": imported.From, "subject": imported.Subject}})
		}
		for _, imported := range account.StreamImports {
			imports = append(imports, table{"stream": table{"account": imported.From, "subject": imported.Subject}})
		}
		if admin, stores := admins[account.Name]; stores {
			users, signed = append(users, table{"nkey": admin}), append(signed, admin)
		}
		if account.Name == layout.CalloutAccount {
			users = append(users, table{"nkey": keys.ServicePublic, "permissions": table{
				"publish": table{"allow": []string{"$SYS._INBOX.>"}}, "subscribe": table{"allow": []string{"$SYS.REQ.USER.AUTH"}},
			}})
		}
		accounts[account.Name] = table{"exports": exports, "imports": imports, "users": users}
		if account.JetStream != nil {
			accounts[account.Name].(table)["jetstream"] = "enabled"
		}
	}
	var text strings.Builder
	for _, block := range []struct {
		name  string
		value any
	}{
		{"accounts", accounts},
		{"authorization", table{"timeout": testnats.CalloutAuthTimeout, "auth_callout": table{
			"issuer": keys.IssuerPublic, "account": layout.CalloutAccount, "auth_users": signed, "xkey": keys.XKeyPublic,
		}}},
		{"server_tags", []string{natslayout.StepTag(layout.Step)}},
	} {
		var value bytes.Buffer
		encoder := json.NewEncoder(&value)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(block.value); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&text, "%s: %s", block.name, &value)
	}
	return text.String()
}

func (h *splitHub) startAuthService(t *testing.T, keys testnats.CalloutKeys, services []string) {
	t.Helper()
	dir, issued := t.TempDir(), time.Now()
	if err := keys.WriteSeeds(dir); err != nil {
		t.Fatal(err)
	}
	accounts, entries := map[string]string{}, []string{}
	for _, service := range services {
		token := unsignedServiceToken(passAccount(service))
		accounts[token], entries = passAccount(service), append(entries, service+"="+passAccount(service))
		h.tokens[service] = filepath.Join(dir, passAccountName.Replace(service))
		if err := os.WriteFile(h.tokens[service], []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := config.ParseNATSServices(strings.Join(entries, " "), identityboot.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	protected, err := calloutinventory.Of(listed, nil)
	if err != nil {
		t.Fatal(err)
	}
	service, err := natscallout.StartDeciding(t.Context(), natscallout.Settings{
		URLs: []string{h.url}, SeedFile: filepath.Join(dir, "service.seed"), IssuerSeedFile: filepath.Join(dir, "issuer.seed"),
		XKeySeedFile: filepath.Join(dir, "xkey.seed"), Services: listed, Protected: protected,
	}, natscallout.Deps{
		ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) {
			account, known := accounts[raw]
			if !known {
				return identity.Caller{}, errors.New("no token of this test")
			}
			return identity.Caller{Account: identity.Account{Kind: "kubernetes", Address: account}, IssuedAt: issued, Expiry: issued.Add(time.Hour)}, nil
		},
		Log: slog.New(slog.NewTextHandler(h.logs, nil)),
	}, natscallout.Decide)
	if err != nil {
		t.Fatalf("start the auth service: %v", err)
	}
	t.Cleanup(service.Close)
	if err := service.Ready(testwait.Context(t)); err != nil {
		t.Fatalf("the auth service did not reach the hub: %v\n%s", err, h.logs)
	}
}

const splitListener = "listener/test-machine/*"

// splitRig is a sidesRig that reads who serves a role on hub. The stores that the listener watches are on a hub
// with one account: at that step a watch delivers only under an inbox of its store's account, and today's
// listener watches each store under the one inbox that it shares with its other calls.
func splitRig(t *testing.T, hub *splitHub) *sidesRig {
	t.Helper()
	_, url := testnats.Start(t)
	rig := &sidesRig{
		privateRig: newPrivateRigWith(t, privateRigOptions{url: url}), serviceLogs: &logtest.Buffer{}, admin: hub.adminOf("KV_" + bus.RoleGroupsBucket),
	}
	watched := rig.harness.client
	rig.harness.client = hub.signIn(t)
	rig.followSides(t)
	rig.harness.client = watched
	return rig
}

func (h *splitHub) signIn(t *testing.T) *bus.Client {
	t.Helper()
	settings := map[string]string{bus.ServiceTokenFileEnvVar: h.tokens[splitListener], bus.AllowRemoteEnvVar: "1"}
	client, err := bus.Connect([]string{h.url}, bustest.Answered(t, bus.WithEnvironment(func(name string) (string, bool) {
		value, set := settings[name]
		return value, set
	}))...)
	if err != nil {
		t.Fatalf("sign in as the listener: %v\n%s", err, h.logs)
	}
	t.Cleanup(client.Close)
	return client
}

func (h *splitHub) serveRoles(t *testing.T, logs *logtest.Buffer) {
	t.Helper()
	calls, _ := natscred.RoleService(natscred.ServiceFile(h.tokens[passRoleService], natscred.ServiceTokenFileEnvVar))
	stores, _ := natscred.RoleStorage(natscred.ServiceFile(h.tokens[passRoleStorage], natscred.ServiceTokenFileEnvVar))
	dial := func(credential natsgo.Option, inbox string) func() (*natsgo.Conn, error) {
		return func() (*natsgo.Conn, error) {
			return natsgo.Connect(h.url, credential, natsgo.CustomInboxPrefix(inbox), natsgo.NoReconnect())
		}
	}
	runRoleService(t, logs, dial(calls, natsgrant.RoleServiceInbox), dial(stores, natsgrant.RoleStorageInbox))
}

func (r *sidesRig) actOn(t *testing.T, holder, sender, role string, lies func(when string, held bool)) {
	t.Helper()
	answered := func(act string, answer *httptest.ResponseRecorder, says string) {
		t.Helper()
		if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), says) {
			t.Errorf("%s %s was answered %d %s, want 200 with %s", act, role, answer.Code, answer.Body, says)
		}
	}
	answered("a claim of", r.claimRole(t, holder, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": role}), `"holder_epoch":`)
	lies("after it was made,", true)
	answered("a lookup of", r.call(t, http.MethodGet, sender, "/v1/roles/"+role, ""), sidesHolder)
	answered("a send to", r.publish(t, sender, sidesOther, role, "split-"+role), sidesHolder)
	answered("a release of", r.claimRole(t, holder, "/v1/interests/unsubscribe", map[string]any{
		"session_id": sidesHolder, "topics": []string{"notifications.role." + role}, "client_instance_id": "epoch-1",
	}), "notifications.role."+role)
	lies("after its release,", false)
}

func TestAListenerServesRolesOnAHubThatKeepsEachStoreInItsOwnAccount(t *testing.T) {
	t.Parallel()
	hub, serviceLogs := startSplitHub(t, splitListener, passRoleService, passRoleStorage), &logtest.Buffer{}
	hub.makeStores(t, roleServiceStore)
	rolestoretest.Private(t, hub.adminOf("KV_"+bus.PrivateProjectsBucket))
	rolestoretest.Serve(t, hub.adminOf("KV_"+bus.RoleGroupsBucket), onListener(sidesSmall), onService())
	hub.serveRoles(t, serviceLogs)
	rig := splitRig(t, hub)
	now := rig.deps.sides.now()
	for group, key := range map[string]roleKey{bus.RoleGroupSmall: now.small, bus.RoleGroupRest: now.rest} {
		for n, store := range key.stores {
			if store.Said != roles.GroupGood {
				t.Errorf("of the group %s store %d is %s to the listener (%v), want its record", group, n+1, saidOf(store, key.group.Number), store.Why)
			}
		}
	}
	holder, sender := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	for _, row := range []struct {
		role    string
		service bool
	}{{sidesSmall, false}, {sidesRole, true}} {
		rig.actOn(t, holder, sender, row.role, func(when string, held bool) {
			t.Helper()
			here, there := rig.claimAtListener(t, row.role).HolderSessionID == sidesHolder, rig.lease(t, row.role).Holder != nil
			if here != (held && !row.service) || there != (held && row.service) {
				t.Errorf("%s the claim of %s lies at the listener: %t, at the service: %t", when, row.role, here, there)
			}
		})
	}
	if t.Failed() {
		t.Logf("the role service: %s", serviceLogs)
	}
}

func TestAListenerServesEveryRoleOnAHubOfSplitAccountsWithoutARoleService(t *testing.T) {
	t.Parallel()
	rig := splitRig(t, startSplitHub(t, splitListener))
	if !rig.deps.sides.listenerServesAll() {
		t.Errorf("the listener takes the hub for one with a role service: %+v", rig.deps.sides.now())
	}
	holder, sender := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	for _, role := range []string{sidesSmall, sidesRole} {
		rig.actOn(t, holder, sender, role, func(when string, held bool) {
			t.Helper()
			if here := rig.claimAtListener(t, role).HolderSessionID == sidesHolder; here != held {
				t.Errorf("%s the claim of %s lies at the listener: %t, want %t", when, role, here, held)
			}
		})
	}
}
