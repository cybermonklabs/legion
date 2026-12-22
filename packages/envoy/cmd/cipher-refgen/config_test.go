package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// repoRoot is the repository root these tests read the broker's source from, as the docs build
// reads it.
func repoRoot() string { return filepath.Join("..", "..", "..", "..") }

// TestConfigReadsEachStoresVariables: a variable only one store's package parses is read and
// documented from that package, as one in config.Load or cmd/cipherd is, and BROKER_SECRETS_STORE
// carries the default its registry gives it.
func TestConfigReadsEachStoresVariables(t *testing.T) {
	vars, err := readConfig(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]variable{}
	for _, v := range vars {
		read[v.Name] = v
	}
	for name, where := range map[string]string{
		"BROKER_SECRETS_KMS_KEY_ARN":  envoyDir + "/internal/cipher/secretstore/aws/",
		"BROKER_SECRETS_KMS_KEY_NAME": envoyDir + "/internal/cipher/secretstore/gcp/",
		"BROKER_MEMORY_SECRETS_FILE":  envoyDir + "/internal/cipher/secretstore/memory/",
	} {
		v, ok := read[name]
		if !ok {
			t.Errorf("%s is read by no package the config page reads", name)
			continue
		}
		if !strings.HasPrefix(v.At, where) {
			t.Errorf("%s is read at %s, want its own store's package under %s", name, v.At, where)
		}
		if strings.TrimSpace(v.Doc) == "" {
			t.Errorf("%s has no documentation", name)
		}
	}
	store, ok := read["BROKER_SECRETS_STORE"]
	if !ok {
		t.Fatal("BROKER_SECRETS_STORE is not read")
	}
	if store.Default != "aws-secrets-manager" {
		t.Errorf("BROKER_SECRETS_STORE's default is %q, want aws-secrets-manager, the registry's", store.Default)
	}
	if gone := slices.IndexFunc(vars, func(v variable) bool { return v.Name == "BROKER_FAKE_SECRETS_FILE" }); gone < 0 || !vars[gone].Removed {
		t.Error("BROKER_FAKE_SECRETS_FILE is not among the removed variables")
	}
}

// TestConfigReadsTheIgnoredVariables: a row of config.go's ignoredVars, a setting the broker no
// longer reads and still starts with, is read as removedVars' rows are, with its reason as its
// doc and no comment of its own, and the configuration page lists it under "Variables the broker
// ignores" alone, not among the variables it reads or refuses.
func TestConfigReadsTheIgnoredVariables(t *testing.T) {
	vars, err := readConfig(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	const name = "BROKER_EXCHANGE_ISSUE_CREATE_ACCOUNTS"
	i := slices.IndexFunc(vars, func(v variable) bool { return v.Name == name })
	if i < 0 || !vars[i].Ignored || vars[i].Removed || !strings.Contains(vars[i].Doc, "BROKER_EXCHANGE_ISSUE_CREATE_PODS") {
		t.Fatalf("%s is not among the ignored variables with ignoredVars' reason: %+v", name, vars)
	}
	page, err := configPage(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	reads, rest, _ := strings.Cut(page, "## Variables the broker refuses")
	refuses, ignores, found := strings.Cut(rest, "## Variables the broker ignores")
	if !found {
		t.Fatal("the configuration page has no section \"Variables the broker ignores\" after the refused ones")
	}
	row := "| `" + name + "` |"
	if strings.Contains(reads, row) || strings.Contains(refuses, row) || !strings.Contains(ignores, row) {
		t.Errorf("%s is not listed under \"Variables the broker ignores\" alone", name)
	}
}

// TestConfigReadsEachProvidersVariables: a variable only one caller identity provider's package
// parses is read and documented from that package, as a store's is, so the configuration page
// keeps every identity setting after the providers took their own parsing.
func TestConfigReadsEachProvidersVariables(t *testing.T) {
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
