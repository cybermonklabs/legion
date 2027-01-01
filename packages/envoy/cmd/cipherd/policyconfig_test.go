package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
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
	line, err := descriptorLine(inputs)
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
		Flags: []string{"-ldflags", "-X github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config.uppercaseNamesDefault=" + value},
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
		{"the minting sources", "service_account_mint_sources", map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "KEY=fixture-reader@fixture-project.iam.gserviceaccount.com"},
			map[string]string{"BROKER_SERVICE_ACCOUNT_MINT_SOURCES": "KEY=fixture-source@fixture-project.iam.gserviceaccount.com"}},
		{"the azure-login secret", "azure_login_secret", nil, map[string]string{"BROKER_AZURE_LOGIN_SECRET": "AZURE_LOGIN"}},
		{"the project checks", "project_checks", nil, map[string]string{"BROKER_PROJECT_ACCESS_URL": "https://dispatch.example"}},
		{"the uppercase names", "uppercase_names_off", nil, map[string]string{"BROKER_UPPERCASE_NAMES": "off"}},
		{"the service enrollers", "service_enrollers", services, map[string]string{"BROKER_SERVICE_ENROLLERS": "launcher=worker"}},
		{"the sign-in switch", "signin_off", nil, map[string]string{"BROKER_SIGNIN": "off"}},
		{"the GitHub field", "github_app_field_off", nil, map[string]string{"BROKER_GITHUB_APP_FIELD": "off"}},
		{"the GitHub field's requesters", "github_app_field_requesters", nil, map[string]string{"BROKER_GITHUB_APP_FIELD_REQUESTERS": "ada@example.com"}},
		{"the GitHub field's secrets", "github_app_field_secrets", nil, map[string]string{"BROKER_GITHUB_APP_FIELD_SECRETS": "KEY"}},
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
	_, exported := describe(t, binary, values)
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
	line, _ := describe(t, buildBroker(t), withSettings(map[string]string{
		"BROKER_SERVICES":                 "worker=system:serviceaccount:fixture:worker reader=system:serviceaccount:fixture:reader",
		"BROKER_SERVICE_ACCOUNT_SECRETS":  "KEY=fixture-reader@fixture-project.iam.gserviceaccount.com",
		"BROKER_GITHUB_APP_FIELD_SECRETS": "ZETA_KEY ALPHA_KEY",
		"BROKER_UPPERCASE_NAMES":          "off",
	}))
	const inputs = `{"azure_login_secret":"","github_app_field_off":false,"github_app_field_requesters":[],"github_app_field_secrets":["ALPHA_KEY","ZETA_KEY"],"key_selection":"","prefix":"fixture/","project_checks":false,"registered_services":["reader","worker"],"second_prefix":"","second_source_prefix":"","service_account_mint_sources":{},"service_accounts":{"KEY":"fixture-reader@fixture-project.iam.gserviceaccount.com"},"service_enrollers":{},"signin_off":false,"source_prefix":"memory:fixture/","store_provider":"memory","uppercase_names_off":true}`
	sum := sha256.Sum256([]byte(`{"descriptor_version":3,"inputs":` + inputs + `}`))
	want := `{"defaulted":["BROKER_AZURE_LOGIN_SECRET","BROKER_GITHUB_APP_FIELD","BROKER_GITHUB_APP_FIELD_REQUESTERS","BROKER_PROJECT_ACCESS_URL","BROKER_SECRETS_SECOND_PREFIX","BROKER_SERVICE_ACCOUNT_MINT_SOURCES","BROKER_SERVICE_ENROLLERS","BROKER_SERVICE_LOGINS","BROKER_SIGNIN","BROKER_VM_SERVICES"],` +
		`"descriptor_version":3,"digest":"sha256:` + hex.EncodeToString(sum[:]) + `","inputs":` + inputs + "}\n"
	if line != want {
		t.Fatalf("the descriptor line is\n%s\nwant the RFC 8785 line\n%s", line, want)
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
