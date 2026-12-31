package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const callerIssuerLine = "      issuer: https://container.googleapis.com/v1/projects/theorem-agent-infra/locations/us-west1/clusters/dispatch\n"

func TestTheCallerRecordsBlockIsAbsentUnlessTheFileSetsIt(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Runtime.Kubernetes.CallerRecords; got != nil {
		t.Fatalf("caller_records = %+v with no block, want none, so the daemon writes no record", got)
	}
}

func TestTheCallerRecordsBlockSettlesItsNamespaceAndResolvesItsKubeconfig(t *testing.T) {
	path := writeConfigFile(t, kubernetesFile+"    caller_records:\n"+callerIssuerLine)
	cfg, err := LoadForValidation(path, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	want := &CallerRecordsConfig{Namespace: "model-gateway-callers",
		Issuer: "https://container.googleapis.com/v1/projects/theorem-agent-infra/locations/us-west1/clusters/dispatch"}
	if got := cfg.Runtime.Kubernetes.CallerRecords; !reflect.DeepEqual(got, want) {
		t.Fatalf("caller_records = %+v, want %+v", got, want)
	}

	path = writeConfigFile(t, kubernetesFile+"    caller_records:\n"+callerIssuerLine+
		"      namespace: callers-stg\n      kubeconfig: kube/records\n      context: records@example\n")
	cfg, err = LoadForValidation(path, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	want = &CallerRecordsConfig{Namespace: "callers-stg", Issuer: want.Issuer,
		Kubeconfig: filepath.Join(filepath.Dir(path), "kube/records"), Context: "records@example"}
	if got := cfg.Runtime.Kubernetes.CallerRecords; !reflect.DeepEqual(got, want) {
		t.Fatalf("caller_records = %+v, want %+v", got, want)
	}
}

func TestTheCallerRecordsBlockRefusals(t *testing.T) {
	const key = "runtime.kubernetes.caller_records"
	for name, tc := range map[string]struct{ block, want string }{
		"no issuer":            {"    caller_records:\n      namespace: callers\n", key + ".issuer"},
		"an http issuer":       {"    caller_records:\n      issuer: http://issuer.example\n", "is not an https URL with a host"},
		"an issuer of no host": {"    caller_records:\n      issuer: https:///path\n", "is not an https URL with a host"},
		"an issuer with a query": {"    caller_records:\n      issuer: https://issuer.example/?a=b\n",
			"carries a user, a query or a fragment"},
		"an issuer with a user": {"    caller_records:\n      issuer: https://me@issuer.example\n",
			"carries a user, a query or a fragment"},
		"a namespace of capitals": {"    caller_records:\n" + callerIssuerLine + "      namespace: Model-Gateway\n",
			key + ".namespace \"Model-Gateway\" is not a namespace name"},
		"a context with no kubeconfig": {"    caller_records:\n" + callerIssuerLine + "      context: records@example\n",
			key + ".context names a kubeconfig context, so it requires " + key + ".kubeconfig"},
		"an unknown key": {"    caller_records:\n" + callerIssuerLine + "      class: high\n", "unknown key " + key + ".class"},
		"not a mapping":  {"    caller_records: yes\n", key + " must be a mapping"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.block), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}
