package config

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

// The account every person's pod of the role namespace engineering runs as, and another account
// of that namespace, which no person's pod runs as.
const (
	engineeringSessionAccount = "system:serviceaccount:engineering:agent-session"
	engineeringOtherAccount   = "system:serviceaccount:engineering:fans"
)

// TestNoSettingGivesARoleNamespacesSessionAccountARole: with person pods, a setting that would give
// a role namespace's agent-session account a role of its own refuses the boot, naming the setting,
// the account and why: every member of the role can run a pod as that account. Each row sets its
// setting to name the account and is checked three ways: naming another account of the namespace
// it loads, naming the session account with no BROKER_PERSON_ROSTER_GROUPS it loads, so the refusal
// is the roster's and the account's, and naming the session account beside the roster it refuses.
// If this test fails because it is brittle, delete it.
func TestNoSettingGivesARoleNamespacesSessionAccountARole(t *testing.T) {
	natsUser, natsIssuer, natsCurve, _ := natsSeeds(t)
	const daemon = "system:serviceaccount:legion-system:legion-daemon"
	handover := func(from, to string) string {
		return `[{"session":"example-session","from":"` + from + `","to":"` + to + `","registrar":"system:serviceaccount:example-ns:example-daemon"}]`
	}
	exchange := func(e map[string]string) {
		e["BROKER_EXCHANGE_K8S_AUDIENCE"] = "dispatch"
		e["BROKER_EXCHANGE_K8S_ISSUER"] = secondIssuer.Name
	}
	for _, row := range []struct {
		name string
		// set sets the row's settings in e to name account.
		set func(e map[string]string, account string)
		// says is what the refusal must say besides the account and the reason.
		says []string
	}{
		{"a BROKER_API_ACCOUNTS caller", func(e map[string]string, account string) {
			e["BROKER_API_ACCOUNTS"] = "dispatch=" + account + "=" + secondIssuer.Name
		}, []string{"BROKER_API_ACCOUNTS", `"dispatch"`}},
		{"a BROKER_EXCHANGE_ACCOUNTS entry", func(e map[string]string, account string) {
			exchange(e)
			e["BROKER_EXCHANGE_ACCOUNTS"] = account + "=EXAMPLE=ada@example.com==" + secondIssuer.Name
		}, []string{"BROKER_EXCHANGE_ACCOUNTS"}},
		{"a BROKER_EXCHANGE_ACCOUNTS entry with a pod named by BROKER_EXCHANGE_ISSUE_CREATE_PODS", func(e map[string]string, account string) {
			exchange(e)
			e["BROKER_EXCHANGE_ACCOUNTS"] = account + "=EXAMPLE=ada@example.com==" + secondIssuer.Name
			e["BROKER_EXCHANGE_ISSUE_CREATE_PODS"] = account + "=example-project-controller"
		}, []string{"BROKER_EXCHANGE_ACCOUNTS"}},
		{"a BROKER_EXCHANGE_READ_ACCOUNTS entry", func(e map[string]string, account string) {
			exchange(e)
			e["BROKER_EXCHANGE_READ_ACCOUNTS"] = account + "=example-reader=example-read-session=" + secondIssuer.Name
		}, []string{"BROKER_EXCHANGE_READ_ACCOUNTS"}},
		{"a BROKER_EXCHANGE_JOB_ACCOUNTS entry", func(e map[string]string, account string) {
			exchange(e)
			e["BROKER_EXCHANGE_JOB_ACCOUNTS"] = account + "=EXAMPLE==" + secondIssuer.Name
		}, []string{"BROKER_EXCHANGE_JOB_ACCOUNTS"}},
		{"a BROKER_NATS_SERVICES entry", func(e map[string]string, account string) {
			e["BROKER_NATS_URLS"] = "nats://hub-a:4222"
			e["BROKER_NATS_LEGION_PROJECTS"], e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "FIXTURE", "fixture-listener"
			e["BROKER_NATS_SEED_FILE"] = natsUser
			e["BROKER_NATS_ISSUER_SEED_FILE"] = natsIssuer
			e["BROKER_NATS_XKEY_SEED_FILE"] = natsCurve
			e["BROKER_NATS_SERVICES"] = "daemon/-/*=" + account + "=" + secondIssuer.Name
		}, []string{"BROKER_NATS_SERVICES", `"daemon/-/*=` + engineeringSessionAccount + `=second"`}},
		{"a BROKER_POD_REGISTRARS registrar", func(e map[string]string, account string) {
			e["BROKER_POD_REGISTRARS"] = account + "=system:serviceaccount:legion:legion-worker"
		}, []string{"BROKER_POD_REGISTRARS", "registrar"}},
		{"a BROKER_POD_REGISTRARS pod account", func(e map[string]string, account string) {
			e["BROKER_POD_REGISTRARS"] = daemon + "=" + account
		}, []string{"BROKER_POD_REGISTRARS", "pod account"}},
		{"a BROKER_SESSION_ACCOUNT_PAIRS pair's first account", func(e map[string]string, account string) {
			e["BROKER_SESSION_ACCOUNT_PAIRS"] = account + "=system:serviceaccount:legion:legion-worker"
		}, []string{"BROKER_SESSION_ACCOUNT_PAIRS"}},
		{"a BROKER_SESSION_ACCOUNT_PAIRS pair's second account", func(e map[string]string, account string) {
			e["BROKER_SESSION_ACCOUNT_PAIRS"] = "system:serviceaccount:legion:legion-worker=" + account
		}, []string{"BROKER_SESSION_ACCOUNT_PAIRS"}},
		{"a BROKER_SESSION_HANDOVERS handover to it", func(e map[string]string, account string) {
			e["BROKER_SESSION_HANDOVERS"] = handover("person:grace@example.com", kubernetes.Principal(account))
		}, []string{"BROKER_SESSION_HANDOVERS", "hands its session name to it"}},
		{"a BROKER_SESSION_HANDOVERS handover from it", func(e map[string]string, account string) {
			e["BROKER_SESSION_HANDOVERS"] = handover(kubernetes.Principal(account), kubernetes.Principal("system:serviceaccount:legion:legion-worker"))
		}, []string{"BROKER_SESSION_HANDOVERS", "takes the session name from it"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			load := func(base func() map[string]string, account string) (Config, error) {
				e := base()
				row.set(e, account)
				return Load(env(e))
			}
			if _, err := load(personPodsEnv, engineeringOtherAccount); err != nil {
				t.Fatalf("Load(%s naming %s, beside person pods) = %v; want it loaded, so that the refusal below is the account's", row.name, engineeringOtherAccount, err)
			}
			if _, err := load(namedIssuersEnv, engineeringSessionAccount); err != nil {
				t.Fatalf("Load(%s naming %s, without person pods) = %v; want it loaded, so that the refusal below is the roster's", row.name, engineeringSessionAccount, err)
			}
			cfg, err := load(personPodsEnv, engineeringSessionAccount)
			if err == nil {
				t.Fatalf("Load(%s naming %s, beside person pods) loaded with rosters %v; want a refusal", row.name, engineeringSessionAccount, cfg.PersonRosters)
			}
			for _, want := range append([]string{engineeringSessionAccount, "BROKER_PERSON_ROSTER_GROUPS", "every member of that role can run a pod as it"}, row.says...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load(%s naming %s) = %q, want it to say %s", row.name, engineeringSessionAccount, err, want)
				}
			}
		})
	}
}

// TestTheSettingsThatOwnAnAccountMayNameARoleNamespacesSessionAccount: BROKER_SERVICE_LOGINS and
// BROKER_SERVICES may name a role namespace's agent-session account beside person pods, since an
// account one of them names is that setting's and no person's pod's; so may BROKER_POD_OPERATORS,
// beside the login it needs.
func TestTheSettingsThatOwnAnAccountMayNameARoleNamespacesSessionAccount(t *testing.T) {
	for name, settings := range map[string]map[string]string{
		"BROKER_SERVICE_LOGINS": {"BROKER_SERVICE_LOGINS": "example-service=" + engineeringSessionAccount + "=" + secondIssuer.Name},
		"BROKER_SERVICES":       {"BROKER_SERVICES": "example-service=" + engineeringSessionAccount},
		"BROKER_POD_OPERATORS": {
			"BROKER_SERVICE_LOGINS": "person-ada=" + engineeringSessionAccount + "=" + secondIssuer.Name,
			"BROKER_POD_OPERATORS":  "ada@example.com=" + engineeringSessionAccount,
		},
	} {
		e := personPodsEnv()
		for key, value := range settings {
			e[key] = value
		}
		if _, err := Load(env(e)); err != nil {
			t.Errorf("Load(%s naming %s, beside person pods) = %v, want it loaded", name, engineeringSessionAccount, err)
		}
	}
}
