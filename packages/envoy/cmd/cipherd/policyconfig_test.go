package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

var fixtureSettings = map[string]string{
	"BROKER_SECRETS_STORE":       "memory",
	"BROKER_SECRETS_PREFIX":      "fixture/",
	"BROKER_MEMORY_SECRETS_FILE": "/fixture/values-never-opened.json",
}

const (
	fixtureKeyARN      = "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"
	fixtureOtherKeyARN = "arn:aws:kms:us-east-1:111122223333:key/5678abcd-12ab-34cd-56ef-1234567890ab"
	fixtureGCPPrefix   = "projects/000000000000/secrets/fixture-"
	fixtureKeyName     = "projects/fixture-project/locations/global/keyRings/fixture/cryptoKeys/fixture"
	fixtureOtherKey    = "projects/fixture-project/locations/global/keyRings/fixture/cryptoKeys/other"
	fixtureVault       = "fixturevault00000000000000"
	fixtureOtherVault  = "fixturevault00000000000001"
	fixtureVMServices  = "vm-worker=fixture-reader@fixture-project.iam.gserviceaccount.com"
)

func runBinary(t *testing.T, bin string, env []string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append([]string{}, env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		t.Fatalf("broker %s: %v", strings.Join(args, " "), err)
	}
	t.Logf("broker %s = exit %d\nstdout:\n%sstderr:\n%s", strings.Join(args, " "), code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

var settingsLists sync.Map

func policySettings(t *testing.T, bin string) []string {
	t.Helper()
	if listed, ok := settingsLists.Load(bin); ok {
		return slices.Clone(listed.([]string))
	}
	code, stdout, stderr := runBinary(t, bin, nil, policyConfigCommand, policyConfigSettingsCommand)
	if code != 0 || stderr != "" {
		t.Fatalf("broker policy-config settings = exit %d, stderr %q; want exit 0", code, stderr)
	}
	listed := strings.Fields(stdout)
	settingsLists.Store(bin, listed)
	return slices.Clone(listed)
}

func settingsJSON(t *testing.T, bin string, values map[string]string) []byte {
	t.Helper()
	object := map[string]string{}
	for _, name := range policySettings(t, bin) {
		object[name] = values[name]
	}
	maps.Copy(object, values)
	data, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func settingsFile(t *testing.T, bin string, values map[string]string) string {
	t.Helper()
	return writeTempFile(t, "settings.json", settingsJSON(t, bin, values))
}

func withSettings(changes map[string]string) map[string]string {
	values := maps.Clone(fixtureSettings)
	maps.Copy(values, changes)
	return values
}

type printedDescriptor struct {
	Version   int                        `json:"descriptor_version"`
	Digest    string                     `json:"digest"`
	Inputs    map[string]json.RawMessage `json:"inputs"`
	Defaulted []string                   `json:"defaulted"`
}

// describe runs the built broker's `policy-config descriptor` on a settings file of values
// (settingsFile), fails t unless it exits 0 with one line and nothing on stderr, and answers the
// line and what it reads as.
func describe(t *testing.T, bin string, values map[string]string) (string, printedDescriptor) {
	t.Helper()
	code, stdout, stderr := runBinary(t, bin, nil, policyConfigCommand, policyConfigDescriptorCommand, "--"+settingsJSONFlag, settingsFile(t, bin, values))
	if code != 0 || stderr != "" || strings.Count(stdout, "\n") != 1 {
		t.Fatalf("broker policy-config descriptor = exit %d, stdout %q, stderr %q; want exit 0 and one line", code, stdout, stderr)
	}
	var line printedDescriptor
	if err := json.Unmarshal([]byte(stdout), &line); err != nil {
		t.Fatalf("the descriptor line %q: %v", stdout, err)
	}
	return stdout, line
}

// describeBoot runs the descriptor command as a boot reads it: the head's descriptor version, 0
// for a database with no head, and profiles, the file the broker starts with, or "" for a broker
// that reads none. The command alone prints the newest version this build writes, which is the
// version of a converted store; a boot over an unconverted one writes the version its file asks
// for (policy.CandidateDescriptorVersion), so only this form can be compared with a booted
// broker's identity.
func describeBoot(t *testing.T, bin string, values map[string]string, profiles string) printedDescriptor {
	t.Helper()
	args := []string{policyConfigCommand, policyConfigDescriptorCommand, "--" + settingsJSONFlag, settingsFile(t, bin, values),
		"--head-descriptor-version", "0", "--profiles", profiles}
	code, stdout, stderr := runBinary(t, bin, nil, args...)
	if code != 0 || stderr != "" || strings.Count(stdout, "\n") != 1 {
		t.Fatalf("broker policy-config descriptor as a boot reads it = exit %d, stdout %q, stderr %q; want exit 0 and one line", code, stdout, stderr)
	}
	var line printedDescriptor
	if err := json.Unmarshal([]byte(stdout), &line); err != nil {
		t.Fatalf("the descriptor line %q: %v", stdout, err)
	}
	return line
}

// describeUnconverted runs the descriptor command for a store that has not converted: a routine
// profiles file, one without the policy_store opt-in, raising a head of version 2. That is the
// version-2 descriptor, which holds both lists of the github_app field and is the line main prints
// for the same settings; describe alone prints version 3, which holds neither. It fails t unless
// the command exits 0 with one line of version 2 and nothing on stderr, and answers the line and
// what it reads as.
func describeUnconverted(t *testing.T, bin string, values map[string]string) (string, printedDescriptor) {
	t.Helper()
	routine := profilesFile(t, `{"generation": 2, "profiles": []}`)
	code, stdout, stderr := runBinary(t, bin, nil, policyConfigCommand, policyConfigDescriptorCommand, "--"+settingsJSONFlag, settingsFile(t, bin, values),
		"--profiles", routine, "--head-descriptor-version", "2")
	if code != 0 || stderr != "" || strings.Count(stdout, "\n") != 1 {
		t.Fatalf("broker policy-config descriptor for an unconverted store = exit %d, stdout %q, stderr %q; want exit 0 and one line", code, stdout, stderr)
	}
	var line printedDescriptor
	if err := json.Unmarshal([]byte(stdout), &line); err != nil {
		t.Fatalf("the descriptor line %q: %v", stdout, err)
	}
	if line.Version != 2 {
		t.Fatalf("the descriptor of an unconverted store raised by a routine file is of version %d; want 2, the version a store that has not converted keeps", line.Version)
	}
	return stdout, line
}

func descriptorFile(t *testing.T, bin string, values map[string]string) string {
	t.Helper()
	line, _ := describe(t, bin, values)
	return writeTempFile(t, "descriptor.json", []byte(line))
}

func configFlags(t *testing.T) []string {
	t.Helper()
	inputs, err := config.LoadPolicyInputs(func(name string) string { return fixtureSettings[name] })
	if err != nil {
		t.Fatal(err)
	}
	line, err := descriptorLine(inputs, policy.DescriptorVersion)
	if err != nil {
		t.Fatal(err)
	}
	path := writeTempFile(t, "descriptor.json", append(line, '\n'))
	return []string{"--" + configFlag, path, "--" + againstConfigFlag, path}
}

func buildBrokerWithUppercaseDefault(t *testing.T, value string) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "broker",
		Flags: []string{"-ldflags", "-X github.com/sjawhar/envoy/internal/cipher/config.uppercaseNamesDefault=" + value},
	})
}

func TestPolicyConfigReadsOnlyItsFile(t *testing.T) {
	t.Parallel()
	bin := buildBroker(t)
	file := settingsFile(t, bin, fixtureSettings)
	code, stdout, stderr := runBinary(t, bin, []string{"BROKER_UPPERCASE_NAMES=off"}, policyConfigCommand, policyConfigDescriptorCommand, "--"+settingsJSONFlag, file)
	var line printedDescriptor
	if code != 0 || json.Unmarshal([]byte(stdout), &line) != nil {
		t.Fatalf("with BROKER_UPPERCASE_NAMES=off in the environment = exit %d, stdout %q, stderr %q; want exit 0 and the descriptor", code, stdout, stderr)
	}
	if got := string(line.Inputs["uppercase_names_off"]); got != "false" || !slices.Contains(line.Defaulted, "BROKER_UPPERCASE_NAMES") {
		t.Fatalf("with BROKER_UPPERCASE_NAMES=off in the environment and \"\" in the file, uppercase_names_off is %s and defaulted %v; want false, the image's default, and BROKER_UPPERCASE_NAMES defaulted", got, line.Defaulted)
	}
	unprefixed := settingsFile(t, bin, withSettings(map[string]string{"BROKER_SECRETS_PREFIX": ""}))
	code, stdout, stderr = runBinary(t, bin, []string{"BROKER_SECRETS_PREFIX=fixture/"}, policyConfigCommand, policyConfigDescriptorCommand, "--"+settingsJSONFlag, unprefixed)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "BROKER_SECRETS_PREFIX is required") {
		t.Fatalf("with BROKER_SECRETS_PREFIX in the environment and \"\" in the file = exit %d, stdout %q, stderr %q; want exit 1 naming it as required", code, stdout, stderr)
	}
}

// TestPolicyConfigPrintsTheVersionACandidateCommits: with a candidate's profiles file and the
// version of the head it raises, the command prints the descriptor that candidate commits under. A
// store that has converted, or a file that converts it, is version 3, and every other pair is
// version 2, so an operator who activates a routine raise is not given the digest of a conversion.
//
// The control is the command with neither flag, which prints version 3: the same digest as each
// converted row, and another than each unconverted one.
func TestPolicyConfigPrintsTheVersionACandidateCommits(t *testing.T) {
	t.Parallel()
	bin := buildBroker(t)
	settings := settingsFile(t, bin, fixtureSettings)
	routine := profilesFile(t, `{"generation": 2, "profiles": []}`)
	converting := profilesFile(t, `{"generation": 2, "profiles": [], "policy_store": {"github_apps": []}}`)
	_, newest := describe(t, bin, fixtureSettings)
	if newest.Version != 3 {
		t.Fatalf("the command with neither flag prints version %d; every row below is weighed against version 3", newest.Version)
	}
	for _, c := range []struct {
		what, head, profiles string
		version              int
	}{
		{"no head and no profiles file", "0", "", 2},
		{"no head and a routine file", "0", routine, 2},
		{"no head and a file that converts", "0", converting, 3},
		{"an unconverted head and a routine file", "2", routine, 2},
		{"an older unconverted head and a routine file", "1", routine, 2},
		{"an unconverted head and a file that converts", "2", converting, 3},
		{"a converted head and a routine file", "3", routine, 3},
		{"a converted head and a file that converts", "3", converting, 3},
	} {
		code, stdout, stderr := runBinary(t, bin, nil, policyConfigCommand, policyConfigDescriptorCommand, "--"+settingsJSONFlag, settings,
			"--profiles", c.profiles, "--head-descriptor-version", c.head)
		var line printedDescriptor
		if code != 0 || stderr != "" || json.Unmarshal([]byte(stdout), &line) != nil {
			t.Errorf("%s = exit %d, stdout %q, stderr %q; want exit 0 and the descriptor", c.what, code, stdout, stderr)
			continue
		}
		if line.Version != c.version || (line.Digest == newest.Digest) != (c.version == 3) {
			t.Errorf("%s prints version %d and digest %s; want version %d, with the digest of version 3 (%s) for that version alone",
				c.what, line.Version, line.Digest, c.version, newest.Digest)
		}
	}
}

// TestPolicyConfigRefusesHalfACandidate: one of the two flags alone, a head version this binary
// does not read and a profiles file it cannot parse each print no digest, since each would be the
// digest of a candidate nobody described. Both flags given well is the control
// (TestPolicyConfigPrintsTheVersionACandidateCommits).
func TestPolicyConfigRefusesHalfACandidate(t *testing.T) {
	t.Parallel()
	bin := buildBroker(t)
	settings := settingsFile(t, bin, fixtureSettings)
	routine := profilesFile(t, `{"generation": 2, "profiles": []}`)
	malformed := profilesFile(t, `{"generation": 2, "profiles": [], "policy_store": true}`)
	for _, c := range []struct {
		what string
		args []string
		code int
		says string
	}{
		{"a profiles file with no head version", []string{"--profiles", routine}, 2, "--head-descriptor-version"},
		{"a head version with no profiles file", []string{"--head-descriptor-version", "2"}, 2, "--profiles"},
		{"a head version of a later release", []string{"--profiles", routine, "--head-descriptor-version", "4"}, 2, "no version this binary reads"},
		{"a profiles file whose policy_store is malformed", []string{"--profiles", malformed, "--head-descriptor-version", "2"}, 1, "policy_store"},
	} {
		args := append([]string{policyConfigCommand, policyConfigDescriptorCommand, "--" + settingsJSONFlag, settings}, c.args...)
		code, stdout, stderr := runBinary(t, bin, nil, args...)
		if code != c.code || stdout != "" || !strings.Contains(stderr, c.says) {
			t.Errorf("%s = exit %d, stdout %q, stderr %q; want exit %d, no digest, and a refusal that says %q", c.what, code, stdout, stderr, c.code, c.says)
		}
	}
}

func TestPolicyConfigRefusesAKeyOutsideTheList(t *testing.T) {
	t.Parallel()
	bin := buildBroker(t)
	const word = "fixture-database-word-never-printed"
	file := settingsFile(t, bin, withSettings(map[string]string{
		"BROKER_DATABASE_URL":  userinfoURL("postgres", "broker", word, "db.internal.example/broker"),
		"BROKER_SECRET_PREFIX": "misspelled-prefix-value/",
	}))
	code, stdout, stderr := runBinary(t, bin, nil, policyConfigCommand, policyConfigDescriptorCommand, "--"+settingsJSONFlag, file)
	if code != 2 || stdout != "" {
		t.Fatalf("a file with two keys outside the list = exit %d, stdout %q; want exit 2 and nothing on stdout", code, stdout)
	}
	for _, key := range []string{"BROKER_DATABASE_URL", "BROKER_SECRET_PREFIX"} {
		if !strings.Contains(stderr, key) {
			t.Errorf("the refusal does not name %s: %q", key, stderr)
		}
	}
	for _, value := range []string{word, "misspelled-prefix-value"} {
		if strings.Contains(stdout+stderr, value) {
			t.Errorf("the run printed the value %q: stdout %q, stderr %q", value, stdout, stderr)
		}
	}
}

func TestPolicyConfigRefusesAMissingListedSetting(t *testing.T) {
	t.Parallel()
	bin := buildBroker(t)
	whole := map[string]string{}
	if err := json.Unmarshal(settingsJSON(t, bin, fixtureSettings), &whole); err != nil {
		t.Fatal(err)
	}
	for _, name := range policySettings(t, bin) {
		t.Run(name, func(t *testing.T) {
			object := maps.Clone(whole)
			delete(object, name)
			data, err := json.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := runBinary(t, bin, nil, policyConfigCommand, policyConfigDescriptorCommand, "--"+settingsJSONFlag, writeTempFile(t, "settings.json", data))
			if code != 2 || stdout != "" || !strings.Contains(stderr, name) {
				t.Fatalf("a file without %s = exit %d, stdout %q, stderr %q; want exit 2 naming it", name, code, stdout, stderr)
			}
		})
	}
}

func TestEachIncludedInputChangesTheDescriptor(t *testing.T) {
	t.Parallel()
	bin := buildBroker(t)
	gcp := map[string]string{"BROKER_SECRETS_STORE": "gcp-secret-manager", "BROKER_MEMORY_SECRETS_FILE": "", "BROKER_SECRETS_PREFIX": fixtureGCPPrefix, "BROKER_SECRETS_KMS_KEY_NAME": fixtureKeyName}
	aws := map[string]string{"BROKER_SECRETS_STORE": "aws-secrets-manager", "BROKER_MEMORY_SECRETS_FILE": "", "BROKER_SECRETS_KMS_KEY_ARN": fixtureKeyARN}
	onePassword := map[string]string{"BROKER_SECRETS_STORE": "onepassword", "BROKER_MEMORY_SECRETS_FILE": "", "BROKER_SECRETS_PREFIX": "fixture-", "BROKER_ONEPASSWORD_VAULT": fixtureVault}
	services := map[string]string{"BROKER_SERVICES": "worker=system:serviceaccount:fixture:worker", "BROKER_SERVICE_LOGINS": "launcher=system:serviceaccount:fixture:launcher"}
	_, fixture := describe(t, bin, fixtureSettings)
	for _, row := range []struct {
		name, member string
		base, change map[string]string
	}{
		{"the store", "store_provider", nil, aws},
		{"the prefix", "prefix", nil, map[string]string{"BROKER_SECRETS_PREFIX": "other/"}},
		{"the second prefix", "second_prefix", nil, map[string]string{"BROKER_SECRETS_SECOND_PREFIX": "old/"}},
		{"the gcp KMS key name", "key_selection", gcp, map[string]string{"BROKER_SECRETS_KMS_KEY_NAME": fixtureOtherKey}},
		{"the aws key ARN", "key_selection", aws, map[string]string{"BROKER_SECRETS_KMS_KEY_ARN": fixtureOtherKeyARN}},
		{"the 1Password vault", "key_selection", onePassword, map[string]string{"BROKER_ONEPASSWORD_VAULT": fixtureOtherVault}},
		{"the services of BROKER_SERVICES", "registered_services", nil, map[string]string{"BROKER_SERVICES": "worker=system:serviceaccount:fixture:worker"}},
		{"the services of BROKER_VM_SERVICES", "registered_services", nil, map[string]string{"BROKER_VM_SERVICES": fixtureVMServices}},
		{"the service-account restrictions", "service_accounts", nil, map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "KEY=fixture-reader@fixture-project.iam.gserviceaccount.com"}},
		{"the azure-login secret", "azure_login_secret", nil, map[string]string{"BROKER_AZURE_LOGIN_SECRET": "AZURE_LOGIN"}},
		{"the project checks", "project_checks", nil, map[string]string{"BROKER_PROJECT_ACCESS_URL": "https://dispatch.example"}},
		{"the uppercase names", "uppercase_names_off", nil, map[string]string{"BROKER_UPPERCASE_NAMES": "off"}},
		{"the service enrollers", "service_enrollers", services, map[string]string{"BROKER_SERVICE_ENROLLERS": "launcher=worker"}},
		{"the sign-in switch", "signin_off", nil, map[string]string{"BROKER_SIGNIN": "off"}},
		{"the GitHub field", "github_app_field_off", nil, map[string]string{"BROKER_GITHUB_APP_FIELD": "off"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := fixture
			changed := withSettings(row.base)
			if row.base != nil {
				_, before = describe(t, bin, changed)
			}
			maps.Copy(changed, row.change)
			_, after := describe(t, bin, changed)
			if after.Digest == before.Digest {
				t.Errorf("%s changed and the digest stayed %s", row.name, before.Digest)
			}
			if bytes.Equal(after.Inputs[row.member], before.Inputs[row.member]) {
				t.Errorf("%s changed and %s stayed %s", row.name, row.member, before.Inputs[row.member])
			}
		})
	}
	// The two lists of the github_app field are members of version 2 and not of version 3
	// (policy.Configuration), and version 2 is the descriptor of every store that has not
	// converted (policy.CandidateDescriptorVersion). So their rows are asked of that form
	// (describeUnconverted). Each also holds that the version-3 digest, which holds neither list,
	// stays where it was; the version-2 change beside it shows the setting was read.
	_, unconverted := describeUnconverted(t, bin, fixtureSettings)
	for _, row := range []struct {
		name, member string
		change       map[string]string
	}{
		{"the GitHub field's requesters", "github_app_field_requesters", map[string]string{"BROKER_GITHUB_APP_FIELD_REQUESTERS": "ada@example.com"}},
		{"the GitHub field's secrets", "github_app_field_secrets", map[string]string{"BROKER_GITHUB_APP_FIELD_SECRETS": "KEY"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := withSettings(row.change)
			_, after := describeUnconverted(t, bin, changed)
			if after.Digest == unconverted.Digest {
				t.Errorf("%s changed and the version-2 digest stayed %s", row.name, unconverted.Digest)
			}
			if bytes.Equal(after.Inputs[row.member], unconverted.Inputs[row.member]) {
				t.Errorf("%s changed and %s stayed %s", row.name, row.member, unconverted.Inputs[row.member])
			}
			_, newest := describe(t, bin, changed)
			if newest.Digest != fixture.Digest {
				t.Errorf("%s changed and the version-3 digest moved from %s to %s; version 3 holds neither list of the github_app field", row.name, fixture.Digest, newest.Digest)
			}
			if value, held := newest.Inputs[row.member]; held {
				t.Errorf("%s changed and the version-3 descriptor holds %s = %s; version 3 holds neither list of the github_app field", row.name, row.member, value)
			}
		})
	}
	t.Run("the memory store's file path, which locates values", func(t *testing.T) {
		before := fixture
		_, after := describe(t, bin, withSettings(map[string]string{"BROKER_MEMORY_SECRETS_FILE": "/fixture/other-values-never-opened.json"}))
		if after.Digest != before.Digest {
			t.Errorf("the memory store's file path changed the digest from %s to %s", before.Digest, after.Digest)
		}
	})
}

func TestAnImageDefaultChangesTheDescriptor(t *testing.T) {
	t.Parallel()
	_, ordinary := describe(t, buildBroker(t), fixtureSettings)
	_, seamed := describe(t, buildBrokerWithUppercaseDefault(t, "off"), fixtureSettings)
	if seamed.Digest == ordinary.Digest {
		t.Fatalf("an image whose uppercase names default to off gave the digest of one whose default is on, %s", ordinary.Digest)
	}
	if string(ordinary.Inputs["uppercase_names_off"]) != "false" || string(seamed.Inputs["uppercase_names_off"]) != "true" {
		t.Fatalf("uppercase_names_off is %s and %s; want false under the default on and true under the default off", ordinary.Inputs["uppercase_names_off"], seamed.Inputs["uppercase_names_off"])
	}
	for _, line := range []printedDescriptor{ordinary, seamed} {
		if !slices.Contains(line.Defaulted, "BROKER_UPPERCASE_NAMES") {
			t.Errorf("defaulted %v does not name BROKER_UPPERCASE_NAMES, given \"\"", line.Defaulted)
		}
	}
}

func TestTheExportedDescriptorIsTheBootDescriptor(t *testing.T) {
	t.Parallel()
	binary := buildBrokerWithUppercaseDefault(t, "off")
	values := withSettings(map[string]string{"BROKER_MEMORY_SECRETS_FILE": emptyMemoryFile(t), "BROKER_UPPERCASE_NAMES": ""})
	// The broker reads no profiles file, so its first revision takes the version a file without
	// the opt-in asks for, and the export is asked the same way.
	exported := describeBoot(t, binary, values, "")
	broker := startBroker(t, brokerOptions{Binary: binary, Env: configurationBrokerEnv(t, storetest.URL(t), values)})
	identity := adoptedIdentity(t, broker)
	if identity.ConfigurationDigest != exported.Digest || identity.DescriptorVersion != exported.Version {
		t.Fatalf("boot configuration %s version %d; export %s version %d", identity.ConfigurationDigest, identity.DescriptorVersion, exported.Digest, exported.Version)
	}
	if string(exported.Inputs["uppercase_names_off"]) != "true" {
		t.Fatal("the image-default seam was not exercised")
	}
}

// If this test fails because it is brittle, delete it.
func TestTheProducerUsesTheCanonicalSerializer(t *testing.T) {
	t.Parallel()
	bin := buildBroker(t)
	values := withSettings(map[string]string{
		"BROKER_SERVICES":                 "worker=system:serviceaccount:fixture:worker reader=system:serviceaccount:fixture:reader",
		"BROKER_SERVICE_ACCOUNT_SECRETS":  "KEY=fixture-reader@fixture-project.iam.gserviceaccount.com",
		"BROKER_GITHUB_APP_FIELD_SECRETS": "ZETA_KEY ALPHA_KEY",
		"BROKER_UPPERCASE_NAMES":          "off",
	})
	line, _ := describe(t, bin, values)
	const inputs = `{"azure_login_secret":"","github_app_field_off":false,"key_selection":"","prefix":"fixture/","project_checks":false,"registered_services":["reader","worker"],"second_prefix":"","second_source_prefix":"","service_accounts":{"KEY":"fixture-reader@fixture-project.iam.gserviceaccount.com"},"service_enrollers":{},"signin_off":false,"source_prefix":"memory:fixture/","store_provider":"memory","uppercase_names_off":true}`
	sum := sha256.Sum256([]byte(`{"descriptor_version":3,"inputs":` + inputs + `}`))
	want := `{"defaulted":["BROKER_AZURE_LOGIN_SECRET","BROKER_GITHUB_APP_FIELD","BROKER_GITHUB_APP_FIELD_REQUESTERS","BROKER_PROJECT_ACCESS_URL","BROKER_SECRETS_SECOND_PREFIX","BROKER_SERVICE_ENROLLERS","BROKER_SERVICE_LOGINS","BROKER_SIGNIN","BROKER_VM_SERVICES"],` +
		`"descriptor_version":3,"digest":"sha256:` + hex.EncodeToString(sum[:]) + `","inputs":` + inputs + "}\n"
	if line != want {
		t.Fatalf("the descriptor line is\n%s\nwant the RFC 8785 line\n%s", line, want)
	}

	// The same settings described for a store that has not converted: version 2, which holds both
	// lists of the github_app field, in the bytes main prints.
	unconvertedLine, _ := describeUnconverted(t, bin, values)
	const unconvertedInputs = `{"azure_login_secret":"","github_app_field_off":false,"github_app_field_requesters":[],"github_app_field_secrets":["ALPHA_KEY","ZETA_KEY"],"key_selection":"","prefix":"fixture/","project_checks":false,"registered_services":["reader","worker"],"second_prefix":"","second_source_prefix":"","service_accounts":{"KEY":"fixture-reader@fixture-project.iam.gserviceaccount.com"},"service_enrollers":{},"signin_off":false,"source_prefix":"memory:fixture/","store_provider":"memory","uppercase_names_off":true}`
	unconvertedSum := sha256.Sum256([]byte(`{"descriptor_version":2,"inputs":` + unconvertedInputs + `}`))
	unconvertedWant := `{"defaulted":["BROKER_AZURE_LOGIN_SECRET","BROKER_GITHUB_APP_FIELD","BROKER_GITHUB_APP_FIELD_REQUESTERS","BROKER_PROJECT_ACCESS_URL","BROKER_SECRETS_SECOND_PREFIX","BROKER_SERVICE_ENROLLERS","BROKER_SERVICE_LOGINS","BROKER_SIGNIN","BROKER_VM_SERVICES"],` +
		`"descriptor_version":2,"digest":"sha256:` + hex.EncodeToString(unconvertedSum[:]) + `","inputs":` + unconvertedInputs + "}\n"
	if unconvertedLine != unconvertedWant {
		t.Fatalf("the version-2 descriptor line is\n%s\nwant the RFC 8785 line\n%s", unconvertedLine, unconvertedWant)
	}

	fixture := policy.HeadIdentity{IdentityVersion: 1, Revision: "42", SnapshotDigest: "sha256:aa", ProfileGeneration: "9223372036854775807",
		ProfileFileDigest: "bb", ConfigurationDigest: "sha256:cc", DescriptorVersion: 1}
	got, err := policy.CanonicalJSON(fixture)
	if err != nil {
		t.Fatal(err)
	}
	const wantIdentity = `{"configuration_digest":"sha256:cc","descriptor_version":1,"identity_version":1,"profile_file_digest":"bb","profile_generation":"9223372036854775807","revision":"42","snapshot_digest":"sha256:aa","validated_at":null,"validated_revision":null}`
	if string(got) != wantIdentity {
		t.Fatalf("the head identity serializes to\n%s\nwant the RFC 8785 bytes\n%s", got, wantIdentity)
	}
}

func TestADescriptorFileReadsItsVersionAsTheHeadIdentityDoes(t *testing.T) {
	t.Parallel()
	const notAVersion = "descriptor_version is not a version"
	for _, row := range []struct{ version, says string }{
		{"2147483648", notAVersion},
		{"9223372036854775808", notAVersion},
		{"0", notAVersion},
		{"-1", notAVersion},
		{"1.0", notAVersion},
		{"1e0", notAVersion},
		{`"1"`, notAVersion},
		{strconv.Itoa(policy.DescriptorVersion + 1), fmt.Sprintf("descriptor_version %d is newer than", policy.DescriptorVersion+1)},
		{"2147483647", "descriptor_version 2147483647 is newer than"},
	} {
		path := writeTempFile(t, "descriptor.json", []byte(`{"defaulted":[],"descriptor_version":`+row.version+`,"digest":"sha256:00","inputs":{}}`))
		if _, err := readDescriptorFile(path); err == nil || !strings.Contains(err.Error(), row.says) {
			t.Errorf("a descriptor file of descriptor_version %s = %v; want an error saying %q", row.version, err, row.says)
		}
	}
}

// The version-2 descriptor a real version-2 build printed, and the settings file it read: the
// output of `envoy-broker policy-config descriptor --settings-json <settings>` of
// cybermonklabs/legion c73d1b57245582eddd13dc3e556c12d2cd65c774, whose DescriptorVersion is 2,
// recorded verbatim. It is the producer's bytes, not this build's belief about them, which is what
// a stored version-2 head holds.
const (
	recordedV2Descriptor = "testdata/descriptor-v2-c73d1b57245.json"
	recordedV2Settings   = "testdata/descriptor-v2-c73d1b57245-settings.json"
)

// recordedDescriptor is that recording: the line as it reads, its inputs object as the producer
// wrote its bytes, and the settings the producer read.
type recordedDescriptor struct {
	line     printedDescriptor
	inputs   json.RawMessage
	settings map[string]string
}

// recordedV2 reads the recording and fails t unless it is what this test rests on: a version-2
// line whose digest is the hash of its own descriptor_version and inputs, holding both lists of
// the github_app field, non-empty, which is what a version-3 descriptor does not hold.
func recordedV2(t *testing.T) recordedDescriptor {
	t.Helper()
	data, err := os.ReadFile(recordedV2Descriptor)
	if err != nil {
		t.Fatalf("read the recorded version-2 descriptor: %v", err)
	}
	var r recordedDescriptor
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &r.line); err != nil {
		t.Fatalf("%s: %v", recordedV2Descriptor, err)
	}
	if err := json.Unmarshal(data, &members); err != nil {
		t.Fatalf("%s: %v", recordedV2Descriptor, err)
	}
	r.inputs = members["inputs"]
	if r.line.Version != 2 {
		t.Fatalf("%s is of descriptor_version %d; this test rests on a version-2 build's line", recordedV2Descriptor, r.line.Version)
	}
	sum := sha256.Sum256([]byte(`{"descriptor_version":2,"inputs":` + string(r.inputs) + `}`))
	if want := "sha256:" + hex.EncodeToString(sum[:]); r.line.Digest != want {
		t.Fatalf("%s carries the digest %s and its own descriptor hashes to %s; the recording is not one producer's line", recordedV2Descriptor, r.line.Digest, want)
	}
	for _, name := range []string{"github_app_field_requesters", "github_app_field_secrets"} {
		if value, held := r.line.Inputs[name]; !held || string(value) == "[]" {
			t.Fatalf("%s holds %s = %s, held %t; this test rests on a non-empty list a version-3 descriptor does not hold", recordedV2Descriptor, name, value, held)
		}
	}
	settings, err := os.ReadFile(recordedV2Settings)
	if err != nil {
		t.Fatalf("read the settings the recorded producer read: %v", err)
	}
	if err := json.Unmarshal(settings, &r.settings); err != nil || len(r.settings) == 0 {
		t.Fatalf("%s is not one JSON object of settings: %v", recordedV2Settings, err)
	}
	return r
}

// configuration is the policy configuration this build loads from the recorded settings, with
// changes over them, as a broker or a gate started with those settings loads it.
func (r recordedDescriptor) configuration(t *testing.T, changes map[string]string) policy.Configuration {
	t.Helper()
	settings := maps.Clone(r.settings)
	maps.Copy(settings, changes)
	inputs, err := config.LoadPolicyInputs(func(name string) string { return settings[name] })
	if err != nil {
		t.Fatalf("load the recorded settings with %v: %v", changes, err)
	}
	return inputs.Configuration
}

// recordedRequestersChanged is the one input the controls change: the requesters list, with one
// requester another, in the setting's form and in the descriptor's.
const (
	recordedRequestersChanged      = "ada@example.com,other-service"
	recordedRequestersChangedInput = `["ada@example.com","other-service"]`
)

// TestPolicyConfigReadsARecordedV2Descriptor: a descriptor file a version-2 build printed reads at
// its own version, and this build, given the same settings, recomputes exactly its bytes and its
// digest, so `profiles check --against-config` and every reader of such a file go on comparing a
// version-2 deployment's configuration with no difference invented by this build.
//
// Its controls are the same recording with one requester changed. Rewritten with its digest, it
// reads, and the comparison names exactly that input; rewritten without its digest, it is refused
// for a digest that is not its own. A build that writes a version-2 descriptor without the two
// lists fails the first half, as does one that cannot read them.
func TestPolicyConfigReadsARecordedV2Descriptor(t *testing.T) {
	t.Parallel()
	r := recordedV2(t)
	recorded, err := readDescriptorFile(recordedV2Descriptor)
	if err != nil {
		t.Fatalf("the version-2 build's own descriptor = %v; want it read at its version", err)
	}
	if recorded.version != 2 || recorded.digest != r.line.Digest {
		t.Fatalf("the recording read as version %d, digest %s; want version 2, digest %s", recorded.version, recorded.digest, r.line.Digest)
	}
	data, digest, err := r.configuration(t, nil).DescriptorOf(2)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"descriptor_version":2,"inputs":` + string(r.inputs) + `}`; string(data) != want || digest != r.line.Digest {
		t.Fatalf("this build, from the recorded settings, writes the version-2 descriptor\n%s\ndigest %s;\nthe version-2 build wrote\n%s\ndigest %s", data, digest, want, r.line.Digest)
	}
	now, err := r.configuration(t, nil).Inputs(2)
	if err != nil {
		t.Fatal(err)
	}
	if changes := configurationChanges(recorded, configDescriptor{version: 2, inputs: now}); len(changes) != 0 {
		t.Fatalf("the recording against this build's recompute of its settings names %v; want no change", changes)
	}

	edit := func(_, inputs map[string]json.RawMessage) {
		inputs["github_app_field_requesters"] = json.RawMessage(recordedRequestersChangedInput)
	}
	changed, err := readDescriptorFile(rewrittenDescriptor(t, recordedV2Descriptor, true, edit))
	if err != nil {
		t.Fatalf("the control, one requester changed and the digest recomputed = %v; want it read", err)
	}
	want := []string{fmt.Sprintf("github_app_field_requesters %s → %s", r.line.Inputs["github_app_field_requesters"], recordedRequestersChangedInput)}
	if changes := configurationChanges(recorded, changed); !slices.Equal(changes, want) {
		t.Fatalf("the control names %q; want exactly %q", changes, want)
	}
	if _, err := readDescriptorFile(rewrittenDescriptor(t, recordedV2Descriptor, false, edit)); err == nil || !strings.Contains(err.Error(), "is not the digest of its descriptor_version and inputs") {
		t.Fatalf("the control, one requester changed and the digest kept = %v; want it refused for its digest", err)
	}
}
