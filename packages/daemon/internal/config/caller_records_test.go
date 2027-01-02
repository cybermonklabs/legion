package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const testCallerIssuer = "https://issuer.example/clusters/test"

const callerRecordsBlock = "caller_records:\n  issuer: " + testCallerIssuer + "\n"

func TestTheCallerRecordsBlockIsAbsentUnlessTheFileSetsIt(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, callerRecordsBase), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.CallerRecords; got != nil {
		t.Fatalf("caller_records = %+v with no block, want none, so the daemon writes no record", got)
	}
}

func TestTheCallerRecordsBlockIsReadAtTheTopLevelAndResolvesItsKubeconfig(t *testing.T) {
	path := writeConfigFile(t, callerRecordsBase+callerRecordsBlock)
	cfg, err := LoadForValidation(path, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	want := &CallerRecordsConfig{Issuer: testCallerIssuer}
	if got := cfg.CallerRecords; !reflect.DeepEqual(got, want) {
		t.Fatalf("caller_records = %+v, want %+v", got, want)
	}

	path = writeConfigFile(t, callerRecordsBase+callerRecordsBlock+"  kubeconfig: kube/records\n  context: records@example\n")
	if cfg, err = LoadForValidation(path, noEnv); err != nil {
		t.Fatal(err)
	}
	want = &CallerRecordsConfig{Issuer: testCallerIssuer, Kubeconfig: filepath.Join(filepath.Dir(path), "kube/records"), Context: "records@example"}
	if got := cfg.CallerRecords; !reflect.DeepEqual(got, want) {
		t.Fatalf("caller_records = %+v, want %+v", got, want)
	}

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
		"no issuer":            {callerRecordsBase + "caller_records:\n  kubeconfig: kube/records\n", key + ".issuer is required"},
		"an http issuer":       {callerRecordsBase + "caller_records:\n  issuer: http://issuer.example\n", "is not an https URL with a host"},
		"an issuer of no host": {callerRecordsBase + "caller_records:\n  issuer: https:///path\n", "is not an https URL with a host"},
		"an issuer with a query": {callerRecordsBase + "caller_records:\n  issuer: https://issuer.example/?a=b\n",
			"carries a user, a query or a fragment"},
		"an issuer with a user": {callerRecordsBase + "caller_records:\n  issuer: https://me@issuer.example\n",
			"carries a user, a query or a fragment"},
		"an issuer with a fragment": {callerRecordsBase + "caller_records:\n  issuer: https://issuer.example/clusters/test#part\n",
			"carries a user, a query or a fragment"},
		"an issuer with leading whitespace": {callerRecordsBase + "caller_records:\n  issuer: \" " + testCallerIssuer + "\"\n",
			"carries leading or trailing whitespace"},
		"a member named twice": {callerRecordsBase + "caller_records:\n" + issuer + issuer,
			key + " names issuer twice"},
		"a namespace": {callerRecordsBase + "caller_records:\n" + issuer + "  namespace: model-gateway-callers\n", "unknown key " + key + ".namespace"},
		"a context with no kubeconfig": {callerRecordsBase + "caller_records:\n" + issuer + "  context: records@example\n",
			key + ".context names a kubeconfig context, so it requires " + key + ".kubeconfig"},
		"an unknown key": {callerRecordsBase + "caller_records:\n" + issuer + "  class: high\n", "unknown key " + key + ".class"},
		"not a mapping":  {callerRecordsBase + "caller_records: yes\n", key + " must be a mapping"},
		"the block under runtime.actors": {callerRecordsBase + "    caller_records:\n      issuer: " + testCallerIssuer + "\n",
			"unknown key runtime.actors.caller_records"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

// callerRecordsBase is a whole file the caller_records block is added to: the block names no
// runtime, and the daemon keeps the record for the runtime that tells it its callers.
const callerRecordsBase = actorsTLS + minimalFile + actorsBlock
