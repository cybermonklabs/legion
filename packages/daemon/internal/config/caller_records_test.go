package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// testCallerIssuer is a synthetic issuer: no cluster's.
const testCallerIssuer = "https://issuer.example/clusters/test"

const callerRecordsBlock = "caller_records:\n  issuer: " + testCallerIssuer + "\n"

func TestTheCallerRecordsBlockIsAbsentUnlessTheFileSetsIt(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.CallerRecords; got != nil {
		t.Fatalf("caller_records = %+v with no block, want none, so the daemon writes no record", got)
	}
}

func TestTheCallerRecordsBlockIsReadAtTheTopLevelAndResolvesItsKubeconfig(t *testing.T) {
	path := writeConfigFile(t, kubernetesFile+callerRecordsBlock)
	cfg, err := LoadForValidation(path, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	want := &CallerRecordsConfig{Issuer: testCallerIssuer}
	if got := cfg.CallerRecords; !reflect.DeepEqual(got, want) {
		t.Fatalf("caller_records = %+v, want %+v", got, want)
	}

	path = writeConfigFile(t, kubernetesFile+callerRecordsBlock+"  kubeconfig: kube/records\n  context: records@example\n")
	if cfg, err = LoadForValidation(path, noEnv); err != nil {
		t.Fatal(err)
	}
	want = &CallerRecordsConfig{Issuer: testCallerIssuer, Kubeconfig: filepath.Join(filepath.Dir(path), "kube/records"), Context: "records@example"}
	if got := cfg.CallerRecords; !reflect.DeepEqual(got, want) {
		t.Fatalf("caller_records = %+v, want %+v", got, want)
	}

	// The block names no runtime: the loader reads it beside any runtime, and the daemon decides at
	// boot by whether its runtime tells it its callers.
	if cfg, err = LoadForValidation(writeConfigFile(t, minimalFile+callerRecordsBlock), noEnv); err != nil {
		t.Fatal(err)
	}
	if got := cfg.CallerRecords; !reflect.DeepEqual(got, &CallerRecordsConfig{Issuer: testCallerIssuer}) {
		t.Fatalf("caller_records beside runtime tmux = %+v, want the block as written", got)
	}
}

func TestTheCallerRecordsBlockRefusals(t *testing.T) {
	const key = "caller_records"
	issuer := "  issuer: " + testCallerIssuer + "\n"
	for name, tc := range map[string]struct{ body, want string }{
		"no issuer":            {kubernetesFile + "caller_records:\n  kubeconfig: kube/records\n", key + ".issuer is required"},
		"an http issuer":       {kubernetesFile + "caller_records:\n  issuer: http://issuer.example\n", "is not an https URL with a host"},
		"an issuer of no host": {kubernetesFile + "caller_records:\n  issuer: https:///path\n", "is not an https URL with a host"},
		"an issuer with a query": {kubernetesFile + "caller_records:\n  issuer: https://issuer.example/?a=b\n",
			"carries a user, a query or a fragment"},
		"an issuer with a user": {kubernetesFile + "caller_records:\n  issuer: https://me@issuer.example\n",
			"carries a user, a query or a fragment"},
		"an issuer with a fragment": {kubernetesFile + "caller_records:\n  issuer: https://issuer.example/clusters/test#part\n",
			"carries a user, a query or a fragment"},
		"an issuer with leading whitespace": {kubernetesFile + "caller_records:\n  issuer: \" " + testCallerIssuer + "\"\n",
			"carries leading or trailing whitespace"},
		"a member named twice": {kubernetesFile + "caller_records:\n" + issuer + issuer,
			key + " names issuer twice"},
		// The namespace is fixed, since the gateway reads that one alone, so naming one is an
		// unknown key rather than a setting the reader would not follow.
		"a namespace": {kubernetesFile + "caller_records:\n" + issuer + "  namespace: model-gateway-callers\n", "unknown key " + key + ".namespace"},
		"a context with no kubeconfig": {kubernetesFile + "caller_records:\n" + issuer + "  context: records@example\n",
			key + ".context names a kubeconfig context, so it requires " + key + ".kubeconfig"},
		"an unknown key": {kubernetesFile + "caller_records:\n" + issuer + "  class: high\n", "unknown key " + key + ".class"},
		"not a mapping":  {kubernetesFile + "caller_records: yes\n", key + " must be a mapping"},
		// The block moved out of runtime.kubernetes, so the old place is no key.
		"the block under runtime.kubernetes": {kubernetesFile + "    caller_records:\n      issuer: " + testCallerIssuer + "\n",
			"unknown key runtime.kubernetes.caller_records"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}
