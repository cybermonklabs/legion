package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/judge/judgeconfig"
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

// TestTheConfigPageListsTheJudgeSettings: each setting cipher-judge reads, every name its serve
// and its replay ask their environment for (judgeconfig.LoadServe and LoadReplay, each given what
// it needs, so neither stops short of a name), is a row of the page's cipher-judge table with its
// own description; and the broker's own table describes the model's settings and the skip-checks
// switch too, which the broker's in-process judge still reads until the switch to cipher-judge.
func TestTheConfigPageListsTheJudgeSettings(t *testing.T) {
	env := map[string]string{
		judgeconfig.ModelURLSetting: "https://model.example", judgeconfig.ModelSetting: "model-example",
		judgeconfig.ModelAudienceSetting: "https://model.example", judgeconfig.DispatchURLSetting: "https://dispatch.example",
		judgeconfig.DispatchTokenFileSetting: "/var/run/dispatch/token", judgeconfig.BrokerURLSetting: "https://broker.example",
		judgeconfig.BrokerTokenFileSetting: "/var/run/judge/token", judgeconfig.ReviewTokenFileSetting: "/var/run/review/token",
		judgeconfig.AdmittedFileSetting: "/etc/judge/admitted.json",
	}
	asked := map[string]bool{}
	getenv := func(name string) string {
		asked[name] = true
		return env[name]
	}
	if _, err := judgeconfig.LoadServe(getenv); err != nil {
		t.Fatalf("LoadServe = %v; want it to read every setting", err)
	}
	if _, err := judgeconfig.LoadReplay(getenv); err != nil {
		t.Fatalf("LoadReplay = %v; want it to read every setting", err)
	}
	page, err := configPage(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	broker, judge, ok := strings.Cut(page, "\n## Variables cipher-judge reads\n")
	if !ok {
		t.Fatalf("the configuration page has no cipher-judge section:\n%s", page)
	}
	reads, _, ok := strings.Cut(broker, "\n## Variables the broker refuses\n")
	if !ok {
		t.Fatal("the configuration page has no section of the variables the broker refuses")
	}
	row := func(section, name string) string {
		for line := range strings.SplitSeq(section, "\n") {
			if rest, ok := strings.CutPrefix(line, "| `"+name+"` | "); ok {
				return strings.TrimSuffix(rest, " |")
			}
		}
		return ""
	}
	for _, name := range sortedKeys(asked) {
		if strings.TrimSpace(row(judge, name)) == "" {
			t.Errorf("cipher-judge reads %s, and the page's cipher-judge table has no row describing it", name)
		}
	}
	for _, name := range []string{
		judgeconfig.ModelURLSetting, judgeconfig.ModelSetting, judgeconfig.ModelProtocolSetting,
		judgeconfig.ModelAudienceSetting, judgeconfig.ModelAccountSetting, judgeconfig.SkipChecksSetting,
	} {
		if !strings.Contains(reads, "`"+name+"`") {
			t.Errorf("the broker's in-process judge reads %s, and the page's table of the broker's variables has no row naming it", name)
		}
	}
}

// TestAJudgeSettingNoCommentDocumentsIsRefused: a name judgeconfig spells out that no comment
// opens with is refused, naming it and where it is read, and so is a comment that documents a
// name judgeconfig does not read, so the cipher-judge table can only be complete.
func TestAJudgeSettingNoCommentDocumentsIsRefused(t *testing.T) {
	for _, c := range []struct{ name, source, refusal string }{
		{"undocumented", "package judgeconfig\n\n// The settings.\nconst (\n\t// JUDGE_ONE: the first.\n\tOne = \"JUDGE_ONE\"\n\tTwo = \"BROKER_JUDGE_TWO\"\n)\n",
			"cipher-judge reads BROKER_JUDGE_TWO, and no comment opens with"},
		{"unread", "package judgeconfig\n\n// JUDGE_ONE: the first.\nconst One = \"JUDGE_ONE\"\n\n// JUDGE_GONE: a setting nothing reads.\nvar _ = 0\n",
			"documents JUDGE_GONE, which cipher-judge does not read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := writeTree(t, map[string]string{judgeConfigDir + "/judgeconfig.go": c.source})
			if _, err := readJudgeConfig(root); err == nil || !strings.Contains(err.Error(), c.refusal) || !strings.Contains(err.Error(), "judgeconfig.go:") {
				t.Errorf("readJudgeConfig = %v; want a refusal saying %q and naming where", err, c.refusal)
			}
		})
	}
}
