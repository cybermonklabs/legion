package main

import (
	"slices"
	"strings"
	"testing"
)

var configTree = map[string]string{
	configDir + "/config.go": `package config

import (
	"os"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
)

type Config struct {
	// BROKER_SECRETS_STORE: the secret store the broker reads.
	Store string
	// BROKER_LISTEN_PORT: the port the broker listens on.
	Port int
}

var removedVars = []struct{ name, reason string }{
	{"BROKER_RETIRED_STORE", "the broker names its store in BROKER_SECRETS_STORE"},
}

var ignoredVars = []struct{ name, reason string }{
	{"BROKER_FADING_PORT", "the broker listens on BROKER_LISTEN_PORT"},
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func Load() Config {
	var cfg Config
	cfg.Store = orDefault(os.Getenv("BROKER_SECRETS_STORE"), backends.Default)
	for _, row := range []struct {
		name          string
		field         *int
		def, low, top int
	}{
		{"BROKER_LISTEN_PORT", &cfg.Port, 8080, 1, 65535},
	} {
		_ = row
	}
	return cfg
}
`,
	brokerMain + "/main.go": `package main

import "os"

// BROKER_LOG_LEVEL: how much the broker logs.
var logLevel = os.Getenv("BROKER_LOG_LEVEL")
`,
	policyDir + "/policy.go": `package policy

type Configuration struct {
	Rules string
}
`,
	podpersonDir + "/podperson.go": "package podperson\n",
	storeDir + "secretstore.go":    "package secretstore\n",
	storeRegistryDir + "/backends.go": `package backends

const Default = "memory"
`,
	storeRegistryDir + "/memory.go": "package backends\n",
	storeRegistryDir + "/vault.go":  "package backends\n",
	storeDir + "memory/memory.go": `package memory

import "os"

// BROKER_MEMORY_SECRETS_FILE: the file the memory store reads its secrets from.
func path() string { return os.Getenv("BROKER_MEMORY_SECRETS_FILE") }
`,
	storeDir + "vault/vault.go": `package vault

import "os"

// BROKER_VAULT_ADDR: the address of the vault the store reads.
func addr() string { return os.Getenv("BROKER_VAULT_ADDR") }
`,
	identityRegistryDir + "/boot.go":       "package boot\n",
	identityRegistryDir + "/google.go":     "package boot\n",
	identityRegistryDir + "/kubernetes.go": "package boot\n",
	identityDir + "google/google.go": `package google

import "os"

// BROKER_GOOGLE_AUDIENCE, BROKER_GOOGLE_AUDIENCE_FILE: the audience a Google token names.
func audience() (string, string) {
	return os.Getenv("BROKER_GOOGLE_AUDIENCE"), os.Getenv("BROKER_GOOGLE_AUDIENCE_FILE")
}
`,
	identityDir + "kubernetes/kubernetes.go": `package kubernetes

import "os"

// BROKER_K8S_ISSUER: the issuer of the pods' ServiceAccount tokens.
func issuer() string { return os.Getenv("BROKER_K8S_ISSUER") }
`,
}

func readConfigTree(t *testing.T) map[string]variable {
	t.Helper()
	vars, err := readConfig(writeTree(t, configTree))
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]variable{}
	for _, v := range vars {
		read[v.Name] = v
	}
	return read
}

type wantVariable struct {
	pkg, doc, group string
}

func checkVariables(t *testing.T, read map[string]variable, want map[string]wantVariable) {
	t.Helper()
	for name, w := range want {
		v, ok := read[name]
		if !ok {
			t.Errorf("%s is not read", name)
			continue
		}
		if !strings.HasPrefix(v.At, w.pkg+"/") {
			t.Errorf("%s is read at %s, want under %s", name, v.At, w.pkg)
		}
		if v.Doc != w.doc || v.Group != w.group || v.Removed || v.Ignored {
			t.Errorf("%s = %+v, want doc %q, group %q, neither removed nor ignored", name, v, w.doc, w.group)
		}
	}
}

func TestConfigReadsEachStoresVariables(t *testing.T) {
	read := readConfigTree(t)
	checkVariables(t, read, map[string]wantVariable{
		"BROKER_MEMORY_SECRETS_FILE": {storeDir + "memory", "the file the memory store reads its secrets from.", "BROKER_MEMORY_SECRETS_FILE"},
		"BROKER_VAULT_ADDR":          {storeDir + "vault", "the address of the vault the store reads.", "BROKER_VAULT_ADDR"},
	})
	if got := read["BROKER_SECRETS_STORE"]; got.Default != "memory" || got.Doc != "the secret store the broker reads." {
		t.Errorf("BROKER_SECRETS_STORE = %+v, want default memory, the registry's Default", got)
	}
	if got := read["BROKER_LISTEN_PORT"]; got.Default != "8080" || got.Accepted != "whole number from 1 to 65535" {
		t.Errorf("BROKER_LISTEN_PORT = %+v, want default 8080 accepted from 1 to 65535", got)
	}
}

func TestConfigReadsTheIgnoredVariables(t *testing.T) {
	read := readConfigTree(t)
	for name, want := range map[string]variable{
		"BROKER_FADING_PORT":   {Name: "BROKER_FADING_PORT", Ignored: true, Doc: "the broker listens on BROKER_LISTEN_PORT"},
		"BROKER_RETIRED_STORE": {Name: "BROKER_RETIRED_STORE", Removed: true, Doc: "the broker names its store in BROKER_SECRETS_STORE"},
	} {
		got := read[name]
		if got.Name != want.Name || got.Ignored != want.Ignored || got.Removed != want.Removed || got.Doc != want.Doc {
			t.Errorf("%s = %+v, want %+v", name, got, want)
		}
	}
	page, err := configPage(writeTree(t, configTree))
	if err != nil {
		t.Fatal(err)
	}
	sections := map[string][]string{}
	heading := ""
	for line := range strings.SplitSeq(page, "\n") {
		if title, ok := strings.CutPrefix(line, "## "); ok {
			heading = title
			continue
		}
		if name, _, ok := strings.Cut(strings.TrimPrefix(line, "| `"), "` |"); ok && strings.HasPrefix(line, "| `BROKER_") {
			sections[heading] = append(sections[heading], name)
		}
	}
	for heading, want := range map[string][]string{
		"Variables the broker reads":   {"BROKER_LISTEN_PORT", "BROKER_SECRETS_STORE"},
		"Variables the broker refuses": {"BROKER_RETIRED_STORE"},
		"Variables the broker ignores": {"BROKER_FADING_PORT"},
	} {
		got := sections[heading]
		for _, name := range want {
			if !slices.Contains(got, name) {
				t.Errorf("section %q lists %q, want %s", heading, got, name)
			}
		}
		for _, name := range []string{"BROKER_FADING_PORT", "BROKER_RETIRED_STORE"} {
			if slices.Contains(got, name) && !slices.Contains(want, name) {
				t.Errorf("section %q lists %s, which belongs to another section", heading, name)
			}
		}
	}
}

func TestConfigReadsEachProvidersVariables(t *testing.T) {
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
	const group = "BROKER_GOOGLE_AUDIENCE, BROKER_GOOGLE_AUDIENCE_FILE"
	checkVariables(t, readConfigTree(t), map[string]wantVariable{
		"BROKER_K8S_ISSUER":           {identityDir + "kubernetes", "the issuer of the pods' ServiceAccount tokens.", "BROKER_K8S_ISSUER"},
		"BROKER_GOOGLE_AUDIENCE":      {identityDir + "google", "the audience a Google token names.", group},
		"BROKER_GOOGLE_AUDIENCE_FILE": {identityDir + "google", "the audience a Google token names.", group},
	})
}
||||||| 31582146
	vars, err := readConfig(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]variable{}
	for _, v := range vars {
		read[v.Name] = v
	}
	for name, where := range map[string]string{
		"BROKER_K8S_OIDC_ISSUER":           envoyDir + "/internal/cipher/identity/kubernetes/",
		"BROKER_POD_REGISTRATION_AUDIENCE": envoyDir + "/internal/cipher/identity/kubernetes/",
		"BROKER_GOOGLE_OIDC_AUDIENCE":      envoyDir + "/internal/cipher/identity/google/",
		"BROKER_VM_SERVICES":               envoyDir + "/internal/cipher/identity/google/",
		"BROKER_EXCHANGE_GITHUB_ISSUER":    envoyDir + "/internal/cipher/identity/github/",
	} {
		v, ok := read[name]
		if !ok {
			t.Errorf("%s is read by no package the config page reads", name)
			continue
		}
		if !strings.HasPrefix(v.At, where) {
			t.Errorf("%s is read at %s, want its own provider's package under %s", name, v.At, where)
		}
		if strings.TrimSpace(v.Doc) == "" {
			t.Errorf("%s has no documentation", name)
		}
	}
}

// TestSettingsFieldsAreDocumented: GET /v1/settings's body lists each store's own fields, each
// with the text its SettingsFields struct documents it by, beside the fields every store answers;
// and the kinds it lists, with each kind's name and variables documented too.
func TestSettingsFieldsAreDocumented(t *testing.T) {
	g, err := newGraph(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	ref, err := g.localStruct("settingsResponse")
	if err != nil {
		t.Fatal(err)
	}
	read, err := g.fields(ref)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{}
	var kinds *structRef
	for _, f := range read {
		fields[f.Name] = f.Doc
		if f.Name == "kinds" {
			kinds = f.Object
		}
	}
	if len(fields) == 0 {
		t.Fatal("UNKNOWN: settingsResponse has no field, so this checks nothing")
	}
	for _, name := range []string{
		"store", "secrets_prefix", "secret_type_tag", "kinds",
		"kms_key_arn", "aws_account_id", "aws_region",
		"kms_key_name", "gcp_project",
		"memory_secrets_file",
	} {
		doc, ok := fields[name]
		if !ok {
			t.Errorf("GET /v1/settings documents no field %s", name)
			continue
		}
		if strings.TrimSpace(doc) == "" {
			t.Errorf("GET /v1/settings's field %s has no documentation", name)
		}
	}
	if kinds == nil {
		t.Fatal("GET /v1/settings's field kinds holds no object whose fields the page lists")
	}
	kind, err := g.fields(*kinds)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"name", "variables"} {
		at := slices.IndexFunc(kind, func(f jsonField) bool { return f.Name == name })
		if at < 0 {
			t.Errorf("GET /v1/settings documents no field %s of each kind", name)
			continue
		}
		if strings.TrimSpace(kind[at].Doc) == "" {
			t.Errorf("the field %s of each kind GET /v1/settings lists has no documentation", name)
		}
	}
}
=======
	vars, err := readConfig(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]variable{}
	for _, v := range vars {
		read[v.Name] = v
	}
	for name, where := range map[string]string{
		"BROKER_K8S_OIDC_ISSUER":           envoyDir + "/internal/cipher/identity/kubernetes/",
		"BROKER_POD_REGISTRATION_AUDIENCE": envoyDir + "/internal/cipher/identity/kubernetes/",
		"BROKER_GOOGLE_OIDC_AUDIENCE":      envoyDir + "/internal/cipher/identity/google/",
		"BROKER_VM_SERVICES":               envoyDir + "/internal/cipher/identity/google/",
		"BROKER_EXCHANGE_GITHUB_ISSUER":    envoyDir + "/internal/cipher/identity/github/",
	} {
		v, ok := read[name]
		if !ok {
			t.Errorf("%s is read by no package the config page reads", name)
			continue
		}
		if !strings.HasPrefix(v.At, where) {
			t.Errorf("%s is read at %s, want its own provider's package under %s", name, v.At, where)
		}
		if strings.TrimSpace(v.Doc) == "" {
			t.Errorf("%s has no documentation", name)
		}
	}
}
>>>>>>> f18118e6
