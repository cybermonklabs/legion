package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

// entitlementEnv is withK8sIssuer with a whole entitlement view: the reader account, three roster
// groups, the last with an end attribute, the receiver address and the channel token's file.
func entitlementEnv() map[string]string {
	e := withK8sIssuer()
	e["BROKER_DIRECTORY_ACCOUNT"] = groupReaderAccount
	e["BROKER_ENTITLEMENT_GROUPS"] = " engineering@example.com\tresearch@example.com\ntrial@example.com=trial.endDate "
	e["BROKER_ENTITLEMENT_RECEIVER_URL"] = "https://secrets.edge.example/v1/entitlement/notifications"
	e["BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE"] = "/var/run/secrets/entitlement/channel-token"
	return e
}

// TestTheEntitlementViewLoadsItsSettings: a whole set loads as written, the groups in order with
// their end attributes; unset, the broker keeps no view and reads no caller.
func TestTheEntitlementViewLoadsItsSettings(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EntitlementGroups != nil || cfg.EntitlementReceiverURL != "" || cfg.EntitlementChannelTokenFile != "" || cfg.EntitlementCallers != nil {
		t.Fatalf("with no entitlement setting, Load answered groups %v, receiver %q, token file %q, callers %v; want none", cfg.EntitlementGroups, cfg.EntitlementReceiverURL, cfg.EntitlementChannelTokenFile, cfg.EntitlementCallers)
	}

	e := entitlementEnv()
	e["BROKER_CLOUD_IDENTITY_URL"] = "http://127.0.0.1:8080/"
	if cfg, err = Load(env(e)); err != nil {
		t.Fatal(err)
	}
	want := []EntitlementGroup{{Address: "engineering@example.com"}, {Address: "research@example.com"}, {Address: "trial@example.com", EndAttribute: "trial.endDate"}}
	if !reflect.DeepEqual(cfg.EntitlementGroups, want) {
		t.Fatalf("BROKER_ENTITLEMENT_GROUPS is read as %+v; want %+v", cfg.EntitlementGroups, want)
	}
	if cfg.EntitlementReceiverURL != e["BROKER_ENTITLEMENT_RECEIVER_URL"] || cfg.EntitlementChannelTokenFile != e["BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE"] || cfg.CloudIdentityURL != "http://127.0.0.1:8080" {
		t.Fatalf("the receiver %q, token file %q and Cloud Identity URL %q are not read as set", cfg.EntitlementReceiverURL, cfg.EntitlementChannelTokenFile, cfg.CloudIdentityURL)
	}
}

// TestTheEntitlementViewRefusesAnIncompleteSet: each setting the groups need refuses the start
// when it is missing or of the wrong form, naming it; each of the other three refuses it without
// the groups.
func TestTheEntitlementViewRefusesAnIncompleteSet(t *testing.T) {
	for _, c := range []struct {
		name  string
		edit  func(map[string]string)
		names string
	}{
		{"no reader account", func(e map[string]string) { delete(e, "BROKER_DIRECTORY_ACCOUNT") }, "BROKER_DIRECTORY_ACCOUNT"},
		{"no receiver", func(e map[string]string) { delete(e, "BROKER_ENTITLEMENT_RECEIVER_URL") }, "BROKER_ENTITLEMENT_RECEIVER_URL"},
		{"a receiver on another path", func(e map[string]string) {
			e["BROKER_ENTITLEMENT_RECEIVER_URL"] = "https://secrets.edge.example/notifications"
		}, "BROKER_ENTITLEMENT_RECEIVER_URL"},
		{"a receiver in plain text to another host", func(e map[string]string) {
			e["BROKER_ENTITLEMENT_RECEIVER_URL"] = "http://secrets.edge.example/v1/entitlement/notifications"
		}, "BROKER_ENTITLEMENT_RECEIVER_URL"},
		{"a receiver with a query", func(e map[string]string) {
			e["BROKER_ENTITLEMENT_RECEIVER_URL"] = "https://secrets.edge.example/v1/entitlement/notifications?x=1"
		}, "BROKER_ENTITLEMENT_RECEIVER_URL"},
		{"no channel token file", func(e map[string]string) { delete(e, "BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE") }, "BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE"},
		{"a Cloud Identity URL in plain text to another host", func(e map[string]string) {
			e["BROKER_CLOUD_IDENTITY_URL"] = "http://cloudidentity.example"
		}, "BROKER_CLOUD_IDENTITY_URL"},
		{"a group in capitals", func(e map[string]string) { e["BROKER_ENTITLEMENT_GROUPS"] = "Engineering@example.com" }, "BROKER_ENTITLEMENT_GROUPS"},
		{"a group that is no address", func(e map[string]string) { e["BROKER_ENTITLEMENT_GROUPS"] = "engineering" }, "BROKER_ENTITLEMENT_GROUPS"},
		{"an end attribute with no field", func(e map[string]string) { e["BROKER_ENTITLEMENT_GROUPS"] = "trial@example.com=trial" }, "BROKER_ENTITLEMENT_GROUPS"},
		{"a group twice", func(e map[string]string) {
			e["BROKER_ENTITLEMENT_GROUPS"] = "trial@example.com trial@example.com=trial.endDate"
		}, "BROKER_ENTITLEMENT_GROUPS names the group trial@example.com twice"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := entitlementEnv()
			c.edit(e)
			if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("Load = %v; want a refusal naming %s", err, c.names)
			}
		})
	}
	for _, name := range []string{"BROKER_ENTITLEMENT_RECEIVER_URL", "BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE", "BROKER_CLOUD_IDENTITY_URL"} {
		t.Run(name+" without the groups", func(t *testing.T) {
			e := entitlementEnv()
			kept := e[name]
			if kept == "" {
				kept = "https://cloudidentity.example"
			}
			delete(e, "BROKER_ENTITLEMENT_GROUPS")
			delete(e, "BROKER_ENTITLEMENT_RECEIVER_URL")
			delete(e, "BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE")
			e[name] = kept
			if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), name+" is set and BROKER_ENTITLEMENT_GROUPS is not") {
				t.Fatalf("Load = %v; want a refusal of %s without BROKER_ENTITLEMENT_GROUPS", err, name)
			}
		})
	}
}

// TestTheEntitlementCallersAreReadByAccount: each entry is keyed by its account, with its name,
// its roster right, its groups sorted and, for a Kubernetes account, the issuers its token is
// taken from; a Google account is read by its address and needs the Google audience.
func TestTheEntitlementCallersAreReadByAccount(t *testing.T) {
	e := entitlementEnv()
	e["BROKER_GOOGLE_OIDC_AUDIENCE"] = "example-vm-audience"
	e["BROKER_ENTITLEMENT_CALLERS"] = "namespace-admin=roster=system:serviceaccount:person-namespaces:namespace-admin " +
		"gateway=gateway-admins@example.com,eval-labelers@example.com=system:serviceaccount:model-gateway:gateway " +
		"boxes=roster=google:dev-box@example-project.iam.gserviceaccount.com"
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	want := map[identity.Account]api.EntitlementCaller{
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:person-namespaces:namespace-admin"}: {Name: "namespace-admin", Roster: true, Issuers: cfg.EntitlementCallers[identity.Account{Kind: kubernetes.Kind, Address: "system:serviceaccount:person-namespaces:namespace-admin"}].Issuers},
		{Kind: kubernetes.Kind, Address: "system:serviceaccount:model-gateway:gateway"}:             {Name: "gateway", Groups: []string{"eval-labelers@example.com", "gateway-admins@example.com"}, Issuers: cfg.EntitlementCallers[identity.Account{Kind: kubernetes.Kind, Address: "system:serviceaccount:model-gateway:gateway"}].Issuers},
		{Kind: google.Kind, Address: "dev-box@example-project.iam.gserviceaccount.com"}:             {Name: "boxes", Roster: true},
	}
	if !reflect.DeepEqual(cfg.EntitlementCallers, want) {
		t.Fatalf("BROKER_ENTITLEMENT_CALLERS is read as %+v; want %+v", cfg.EntitlementCallers, want)
	}
	for account, caller := range cfg.EntitlementCallers {
		if account.Kind == kubernetes.Kind && len(caller.Issuers) != 1 {
			t.Errorf("the Kubernetes caller %s takes its token from %v; want the first issuer alone, as an entry naming none does", account.Address, caller.Issuers)
		}
	}
}

// TestTheEntitlementCallersRefuseAnEntryTheyCannotRead: each fault refuses the start naming the
// setting or the fault.
func TestTheEntitlementCallersRefuseAnEntryTheyCannotRead(t *testing.T) {
	const gateway = "system:serviceaccount:model-gateway:gateway"
	for _, c := range []struct {
		name, value, names string
		edit               func(map[string]string)
	}{
		{"no rights", "gateway==" + gateway, "BROKER_ENTITLEMENT_CALLERS must be", nil},
		{"no account", "gateway=roster", "BROKER_ENTITLEMENT_CALLERS must be", nil},
		{"a name in capitals", "Gateway=roster=" + gateway, "BROKER_ENTITLEMENT_CALLERS must be", nil},
		{"a right of neither form", "gateway=everything=" + gateway, `names the right "everything"`, nil},
		{"a group in capitals", "gateway=Admins@example.com=" + gateway, `names the right "Admins@example.com"`, nil},
		{"a right twice", "gateway=roster,roster=" + gateway, `names the right "roster"`, nil},
		{"an account of no form", "gateway=roster=gateway", "BROKER_ENTITLEMENT_CALLERS must be", nil},
		{"an empty issuer list", "gateway=roster=" + gateway + "=", "BROKER_ENTITLEMENT_CALLERS must be", nil},
		{"a name twice", "gateway=roster=" + gateway + " gateway=roster=system:serviceaccount:other:other", `names the caller "gateway" twice`, nil},
		{"an account twice", "gateway=roster=" + gateway + " other=roster=" + gateway, "names the account " + gateway + " for both", nil},
		{"the roster right with no groups", "gateway=roster=" + gateway, "BROKER_ENTITLEMENT_GROUPS is unset", func(e map[string]string) {
			delete(e, "BROKER_ENTITLEMENT_GROUPS")
			delete(e, "BROKER_ENTITLEMENT_RECEIVER_URL")
			delete(e, "BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE")
		}},
		{"a group with no reader account", "gateway=admins@example.com=" + gateway, "BROKER_DIRECTORY_ACCOUNT is unset", func(e map[string]string) {
			for _, name := range []string{"BROKER_ENTITLEMENT_GROUPS", "BROKER_ENTITLEMENT_RECEIVER_URL", "BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE", "BROKER_DIRECTORY_ACCOUNT"} {
				delete(e, name)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := entitlementEnv()
			if c.edit != nil {
				c.edit(e)
			}
			e["BROKER_ENTITLEMENT_CALLERS"] = c.value
			if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("Load(BROKER_ENTITLEMENT_CALLERS=%q) = %v; want a refusal naming %s", c.value, err, c.names)
			}
		})
	}
}
