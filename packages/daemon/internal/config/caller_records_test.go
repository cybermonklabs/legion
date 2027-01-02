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
		"an issuer with an empty query": {kubernetesFile + "caller_records:\n  issuer: \"https://issuer.example?\"\n",
			"carries a user, a query or a fragment"},
		"an issuer with an empty fragment": {kubernetesFile + "caller_records:\n  issuer: \"https://issuer.example#\"\n",
			"carries a user, a query or a fragment"},
		"an issuer with leading whitespace": {kubernetesFile + "caller_records:\n  issuer: \" " + testCallerIssuer + "\"\n",
			"carries leading or trailing whitespace"},
		"a member named twice": {kubernetesFile + "caller_records:\n" + issuer + issuer,
			key + " names issuer twice"},
		"a namespace": {kubernetesFile + "caller_records:\n" + issuer + "  namespace: model-gateway-callers\n", "unknown key " + key + ".namespace"},
		"a context with no kubeconfig": {kubernetesFile + "caller_records:\n" + issuer + "  context: records@example\n",
			key + ".context names a kubeconfig context, so it requires " + key + ".kubeconfig"},
		"an unknown key": {kubernetesFile + "caller_records:\n" + issuer + "  class: high\n", "unknown key " + key + ".class"},
		"not a mapping":  {kubernetesFile + "caller_records: yes\n", key + " must be a mapping"},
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

// Under runtime actors each entry of the caller record names an actor by the iss of its actor token,
// so an actors file takes a caller_records.issuer that is one of runtime.actors.actor_token_issuers
// and refuses another, with an error that names that key. A kubernetes file takes the same issuer
// that the actors file refuses: its pods' tokens come from a cluster that the file does not name.
func TestAnActorsDaemonTakesOnlyACallerRecordsIssuerOfItsActorTokenIssuers(t *testing.T) {
	t.Parallel()
	for _, issuer := range []string{"https://issuer.staging.example", "https://issuer.prod.example"} {
		cfg, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")+"caller_records:\n  issuer: "+issuer+"\n"), noEnv)
		if err != nil {
			t.Fatalf("an actors file whose caller_records.issuer is its actor token issuer %s: %v", issuer, err)
		}
		if got := cfg.CallerRecords; !reflect.DeepEqual(got, &CallerRecordsConfig{Issuer: issuer}) {
			t.Errorf("caller_records = %+v, want the issuer %s", got, issuer)
		}
	}

	const want = `caller_records.issuer "` + testCallerIssuer + `" is none of runtime.actors.actor_token_issuers[].url ` +
		`["https://issuer.staging.example" "https://issuer.prod.example"]`
	for name, issuer := range map[string]string{
		"another issuer":        testCallerIssuer,
		"an issuer with a path": "https://issuer.prod.example/",
	} {
		_, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")+"caller_records:\n  issuer: "+issuer+"\n"), noEnv)
		wanted := strings.Replace(want, testCallerIssuer, issuer, 1)
		if err == nil || !strings.Contains(err.Error(), wanted) {
			t.Errorf("an actors file whose caller_records.issuer is %s: err %v, want %q", name, err, wanted)
		}
	}

	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+callerRecordsBlock), noEnv)
	if err != nil {
		t.Fatalf("control: a kubernetes file with the caller_records.issuer %s: %v", testCallerIssuer, err)
	}
	if got := cfg.CallerRecords; !reflect.DeepEqual(got, &CallerRecordsConfig{Issuer: testCallerIssuer}) {
		t.Errorf("control: caller_records of the kubernetes file = %+v, want the issuer %s", got, testCallerIssuer)
	}
}

// The daemon keeps the caller record in its workflow, which reads each caller's class from the issues
// it records, so a file that sets caller_records and no dispatch_url is refused: its daemon could run
// the actors that an earlier boot started and write no entry for them. The control is the same actors
// file with no caller_records block, which loads.
func TestTheCallerRecordsBlockNeedsDispatchURL(t *testing.T) {
	t.Parallel()
	const noDispatch = "project: DEMO\nstate_dir: /var/lib/legion\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\n"
	body := actorsTLS + noDispatch + actorsBlock
	if _, err := LoadForValidation(writeConfigFile(t, body), noEnv); err != nil {
		t.Fatalf("control: the actors file with no dispatch_url and no caller_records: %v", err)
	}
	const want = "caller_records needs dispatch_url: the daemon keeps the record in its workflow, which reads each caller's class from the issues it records"
	_, err := LoadForValidation(writeConfigFile(t, body+"caller_records:\n  issuer: https://issuer.staging.example\n"), noEnv)
	if err == nil || err.Error() != want {
		t.Errorf("the actors file with caller_records and no dispatch_url: err %v, want %q", err, want)
	}
}
