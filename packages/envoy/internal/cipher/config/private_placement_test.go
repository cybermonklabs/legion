package config

import (
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
)

// TestThePrivatePlacementNamespacesSetting pins BROKER_PRIVATE_PLACEMENT_NAMESPACES at load:
// whitespace-separated namespace patterns, each holding {key} once, read into
// Config.PrivatePlacementNamespaces, which holds a namespace a pattern makes of a project's key in
// lower case for that project and for no other, and reads the project back out of each namespace.
// Unset, no namespace is a private placement. A pattern with no {key}, with two, with a character
// a namespace cannot hold, with a hyphen at either end of the namespace it makes, one too long for
// the longest key, and a pattern named twice each refuse the configuration, naming the setting and
// the pattern.
func TestThePrivatePlacementNamespacesSetting(t *testing.T) {
	t.Parallel()
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatalf("Load with the setting unset: %v", err)
	}
	if cfg.PrivatePlacementNamespaces.Holds("ACME", "legion-acme") || cfg.PrivatePlacementNamespaces.Projects("legion-acme") != nil {
		t.Fatal("with BROKER_PRIVATE_PLACEMENT_NAMESPACES unset, legion-acme reads as ACME's private placement; want no namespace a private placement")
	}
	e := validEnv()
	e["BROKER_PRIVATE_PLACEMENT_NAMESPACES"] = " legion-{key}\n\tlegion-{key}-sessions "
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatalf("Load with two patterns: %v", err)
	}
	placements := cfg.PrivatePlacementNamespaces
	for _, row := range []struct {
		project, namespace string
		holds              bool
	}{
		{"ACME", "legion-acme", true},
		{"ACME", "legion-acme-sessions", true},
		{"ACME", "legion", false},
		{"ACME", "legion-acme-other", false},
		{"ACME", "legion-priv", false},
		{"PRIV", "legion-priv-sessions", true},
		{"ACME", "LEGION-ACME", false},
	} {
		if got := placements.Holds(row.project, row.namespace); got != row.holds {
			t.Errorf("Holds(%s, %s) = %t, want %t", row.project, row.namespace, got, row.holds)
		}
	}
	for _, row := range []struct {
		namespace string
		projects  []string
	}{
		{"legion-acme", []string{"ACME"}},
		{"legion-acme-sessions", []string{"ACME"}},
		{"legion-a1-sessions", []string{"A1"}},
		{"legion", nil},
		{"legion-", nil},
		{"legion-a", nil},
		{"legion-1acme", nil},
		{"legion-abcdefghijk", nil},
		{"other-acme", nil},
	} {
		if got := placements.Projects(row.namespace); !slices.Equal(got, row.projects) {
			t.Errorf("Projects(%s) = %q, want %q", row.namespace, got, row.projects)
		}
	}
	tooLong := strings.Repeat("a", 54) + "-{key}"
	for _, row := range []struct{ setting, pattern string }{
		{"legion", "legion"},
		{"legion-{key} legion-{key}-{key}", "legion-{key}-{key}"},
		{"Legion-{key}", "Legion-{key}"},
		{"legion_{key}", "legion_{key}"},
		{"legion.{key}", "legion.{key}"},
		{"-{key}", "-{key}"},
		{"{key}-", "{key}-"},
		{tooLong, tooLong},
		{"legion-{key} legion-{key}", "legion-{key}"},
	} {
		e := validEnv()
		e["BROKER_PRIVATE_PLACEMENT_NAMESPACES"] = row.setting
		cfg, err := Load(env(e))
		if err == nil {
			t.Errorf("BROKER_PRIVATE_PLACEMENT_NAMESPACES = %q loaded %+v, want a refusal", row.setting, cfg.PrivatePlacementNamespaces)
			continue
		}
		for _, want := range []string{"BROKER_PRIVATE_PLACEMENT_NAMESPACES", strconv.Quote(row.pattern)} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("BROKER_PRIVATE_PLACEMENT_NAMESPACES = %q refused %q, which does not name %s", row.setting, err, want)
			}
		}
	}
}

// TestADaemonRegistersPrivatePodsOfItsOwnKeyAlone pins decision 15's load refusal: a
// BROKER_POD_REGISTRARS pair whose pod account is in a project's private placement loads only when
// its registrar is that project's daemon account, the one whose BROKER_EXCHANGE_ACCOUNTS entry
// names the project and fixes legion-daemon:<KEY>. PRIV's daemon paired with its two private
// accounts loads; PUBA's daemon paired with PRIV's private account is refused naming the entry
// and PRIV; a login that is no daemon (an account entry that fixes no daemon session, or an
// account no entry lists) paired with it is refused too; a pair into a namespace of no private
// placement, and any pair while the setting is unset, load as before. Then on the rig, which runs
// with PRIV's daemon as its deployment's rows give one (ciphertest.WithProjectDaemon), PRIV's
// daemon registers a pod of each of PRIV's private accounts, and PUBA's daemon registers none of
// them.
func TestADaemonRegistersPrivatePodsOfItsOwnKeyAlone(t *testing.T) {
	t.Parallel()
	privDaemon, pubaDaemon := ciphertest.ProjectDaemonAccount("PRIV"), ciphertest.ProjectDaemonAccount("PUBA")
	privPod, privSessions := ciphertest.PrivatePodAccount("PRIV"), ciphertest.PrivateSessionsAccount("PRIV")
	const tool, unlisted, publicPod = "system:serviceaccount:legion-system:legion-tool", "system:serviceaccount:legion-system:legion-stranger", "system:serviceaccount:legion:legion-worker"
	withPlacements := func(placements, registrars string) map[string]string {
		e := withK8sIssuer()
		e["BROKER_EXCHANGE_K8S_AUDIENCE"] = "dispatch-exchange"
		e["BROKER_EXCHANGE_ACCOUNTS"] = privDaemon + "=PRIV=ada@example.com=legion-daemon:PRIV " +
			pubaDaemon + "=PUBA=ada@example.com=legion-daemon:PUBA " +
			tool + "=PRIV=ada@example.com"
		if placements != "" {
			e["BROKER_PRIVATE_PLACEMENT_NAMESPACES"] = placements
		}
		e["BROKER_POD_REGISTRARS"] = registrars
		return e
	}
	for _, row := range []struct {
		name, placements, registrars string
		// refused is every text the refusal must name; none for a configuration that loads.
		refused []string
	}{
		{name: "PRIV's daemon paired with PRIV's private accounts", placements: ciphertest.PrivatePlacementNamespaces,
			registrars: privDaemon + "=" + privPod + " " + privDaemon + "=" + privSessions},
		{name: "PUBA's daemon paired with PRIV's private account", placements: ciphertest.PrivatePlacementNamespaces,
			registrars: pubaDaemon + "=" + privPod,
			refused:    []string{"BROKER_POD_REGISTRARS", strconv.Quote(pubaDaemon + "=" + privPod), "PRIV", "legion-daemon:PRIV"}},
		{name: "PUBA's daemon paired with PRIV's private session account", placements: ciphertest.PrivatePlacementNamespaces,
			registrars: privDaemon + "=" + privPod + " " + pubaDaemon + "=" + privSessions,
			refused:    []string{"BROKER_POD_REGISTRARS", strconv.Quote(pubaDaemon + "=" + privSessions), "PRIV"}},
		{name: "a login whose entry is no daemon's paired with PRIV's private account", placements: ciphertest.PrivatePlacementNamespaces,
			registrars: tool + "=" + privPod,
			refused:    []string{"BROKER_POD_REGISTRARS", strconv.Quote(tool + "=" + privPod), "PRIV"}},
		{name: "a login no entry lists paired with PRIV's private account", placements: ciphertest.PrivatePlacementNamespaces,
			registrars: unlisted + "=" + privPod,
			refused:    []string{"BROKER_POD_REGISTRARS", strconv.Quote(unlisted + "=" + privPod), "PRIV"}},
		{name: "PUBA's daemon paired with a pod of no private placement", placements: ciphertest.PrivatePlacementNamespaces,
			registrars: pubaDaemon + "=" + publicPod + " " + tool + "=" + publicPod},
		{name: "the setting unset", registrars: pubaDaemon + "=" + privPod + " " + tool + "=" + privSessions},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg, err := Load(env(withPlacements(row.placements, row.registrars)))
			for _, name := range row.refused {
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("Load = %v, want a refusal naming %s", err, strings.Join(row.refused, " and "))
				}
			}
			if len(row.refused) > 0 {
				return
			}
			if err != nil {
				t.Fatalf("Load = %v, want no refusal", err)
			}
			if got := len(cfg.PodRegistrars); got != len(strings.Fields(row.registrars)) {
				t.Fatalf("Load read the pairs %v, want each of %q", slices.Collect(maps.Keys(cfg.PodRegistrars)), row.registrars)
			}
		})
	}

	t.Run("a registration on the rig", func(t *testing.T) {
		rig := ciphertest.NewRig(t, ciphertest.WithProjectDaemon("PRIV"), ciphertest.WithProjectDaemon("PUBA"))
		register := func(registrar, account, pod, session string) (int, []byte) {
			t.Helper()
			return rig.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
				map[string]string{"Authorization": "Bearer " + rig.MintAccountToken(t, registrar, 20*time.Minute)},
				map[string]any{"pod_token": rig.MintAccountPodToken(t, account, pod, 20*time.Minute), "session": session})
		}
		for i, account := range []string{privPod, privSessions} {
			if status, body := register(pubaDaemon, account, "pod-uid-puba-"+strconv.Itoa(i), "puba-registers-priv-"+strconv.Itoa(i)); status != http.StatusForbidden || !strings.Contains(string(body), "POD_REGISTRAR_NOT_LISTED") {
				t.Errorf("PUBA's daemon registers a pod of %s = %d %s; want 403 POD_REGISTRAR_NOT_LISTED: a daemon registers pods of its own key's private accounts alone", account, status, body)
			}
			if status, body := register(privDaemon, account, "pod-uid-priv-"+strconv.Itoa(i), "priv-role-"+strconv.Itoa(i)); status != http.StatusCreated && status != http.StatusOK {
				t.Errorf("PRIV's daemon registers a pod of %s = %d %s; want it registered", account, status, body)
			}
		}
	})
}
