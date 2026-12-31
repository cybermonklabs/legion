package config

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

const (
	engineeringSessionAccount = "system:serviceaccount:engineering:agent-session"
	engineeringOtherAccount   = "system:serviceaccount:engineering:fans"
)

type roleSetting struct {
	name string
	set  func(e map[string]string, account string)
	says []string
}

func roleSettings(t *testing.T) []roleSetting {
	natsUser, natsIssuer, natsCurve, _ := natsSeeds(t)
	holdReaders := clusterReadersEnv(t, "")
	const daemon = "system:serviceaccount:legion-system:legion-daemon"
	handover := func(from, to string) string {
		return `[{"session":"example-session","from":"` + from + `","to":"` + to + `","registrar":"system:serviceaccount:example-ns:example-daemon"}]`
	}
	exchange := func(e map[string]string) {
		e["BROKER_EXCHANGE_K8S_AUDIENCE"] = "dispatch"
		e["BROKER_EXCHANGE_K8S_ISSUER"] = secondIssuer.Name
	}
	return []roleSetting{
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
		{"a BROKER_NATS_HOLD_CLUSTER_READERS entry", func(e map[string]string, account string) {
			for name, value := range holdReaders {
				if strings.HasPrefix(name, "BROKER_NATS_") {
					e[name] = value
				}
			}
			e["BROKER_NATS_HOLD_CLUSTER_READERS"] = account + "=" + secondIssuer.Name
		}, []string{`the BROKER_NATS_HOLD_CLUSTER_READERS entry "` + engineeringSessionAccount + `=second" names it`}},
		{"a BROKER_POD_REGISTRARS registrar", func(e map[string]string, account string) {
			e["BROKER_POD_REGISTRARS"] = account + "=system:serviceaccount:legion:legion-worker"
		}, []string{"BROKER_POD_REGISTRARS", "registrar"}},
		{"a BROKER_POD_REGISTRARS pod account", func(e map[string]string, account string) {
			e["BROKER_POD_REGISTRARS"] = daemon + "=" + account
		}, []string{"BROKER_POD_REGISTRARS", "pod account"}},
		{"a BROKER_PANE_REGISTRARS entry", func(e map[string]string, account string) {
			e["BROKER_PANE_REGISTRARS"] = account
		}, []string{"BROKER_PANE_REGISTRARS names it"}},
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
	}
}

// If this test fails because it is brittle, delete it.
func TestNoSettingGivesARoleNamespacesSessionAccountARole(t *testing.T) {
	for _, row := range roleSettings(t) {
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

func holdsAnAccount(of reflect.Type, seen map[reflect.Type]bool) bool {
	if of == reflect.TypeFor[identity.Account]() {
		return true
	}
	if seen[of] {
		return false
	}
	seen[of] = true
	switch of.Kind() {
	case reflect.Map:
		return holdsAnAccount(of.Key(), seen) || holdsAnAccount(of.Elem(), seen)
	case reflect.Slice, reflect.Array, reflect.Pointer:
		return holdsAnAccount(of.Elem(), seen)
	case reflect.Struct:
		for i := range of.NumField() {
			if holdsAnAccount(of.Field(i).Type, seen) {
				return true
			}
		}
	}
	return false
}

func TestEverySettingThatHoldsAnAccountIsJudgedForPeoplesPods(t *testing.T) {
	type loaded struct {
		row string
		env map[string]string
	}
	var roles, mapped []loaded
	for _, row := range roleSettings(t) {
		e := namedIssuersEnv()
		row.set(e, engineeringSessionAccount)
		roles = append(roles, loaded{row.name, e})
	}
	for _, tc := range mappedAccountRefusalCases(t) {
		mapped = append(mapped, loaded{tc.name, tc.env()})
	}
	const (
		googleOnly   = "it takes a Google account alone"
		takesAnother = "it takes only accounts that BROKER_API_ACCOUNTS or an exchange entry names too"
	)
	for _, refusal := range []struct {
		name, account string
		rows          []loaded
		admits        map[string]string
	}{
		{"personPodAccountRefusal", engineeringSessionAccount, roles, map[string]string{
			"BoxRequesterRoles": googleOnly, "NATSHoldReaders": googleOnly, "Introspectors": takesAnother,
		}},
		{"mappedAccountRefusal", adaAccount, mapped, map[string]string{
			"BoxRequesterRoles": googleOnly, "NATSHoldReaders": googleOnly, "Introspectors": takesAnother,
			"PaneRegistrars": "a pane acts for the person of its registrar's exchange entry, the person the account is mapped to",
		}},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			judged := map[string]bool{}
			for _, row := range refusal.rows {
				cfg, err := Load(env(row.env))
				if err != nil {
					t.Fatalf("%s: Load = %v, want it loaded", row.row, err)
				}
				value := reflect.ValueOf(cfg)
				for i := range value.NumField() {
					if strings.Contains(fmt.Sprintf("%+v", value.Field(i)), refusal.account) {
						judged[value.Type().Field(i).Name] = true
					}
				}
			}
			for i := range reflect.TypeFor[Config]().NumField() {
				field := reflect.TypeFor[Config]().Field(i)
				if holdsAnAccount(field.Type, map[reflect.Type]bool{}) && !judged[field.Name] && refusal.admits[field.Name] == "" {
					t.Errorf("Config.%s holds an account, and no row above gives it %s: refuse the account in %s, or say here why it may stand", field.Name, refusal.account, refusal.name)
				}
			}
		})
	}
}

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
