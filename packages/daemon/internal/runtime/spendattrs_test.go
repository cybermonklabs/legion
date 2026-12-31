package runtime

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func operatorSpendAttributesFor(lane string) string {
	return "acme.project=legion,acme.lane=" + lane + ",acme.credential=gateway,acme.person=sami@example.com"
}

func liveAttributes(pairs ...string) map[string]string {
	attrs := map[string]string{
		"acme.project":    "legion",
		"acme.lane":       "legion-infra",
		"acme.credential": "gateway",
		"acme.person":     "sami@example.com",
	}
	for i := 0; i < len(pairs); i += 2 {
		attrs[pairs[i]] = pairs[i+1]
	}
	return attrs
}

func detectorAttributes(t *testing.T, value string) map[string]string {
	t.Helper()
	attrs := map[string]string{}
	for _, member := range strings.Split(value, ",") {
		if strings.TrimSpace(member) == "" {
			continue
		}
		parts := strings.Split(member, "=")
		if len(parts) != 2 {
			t.Fatalf("the detector throws on member %q of %q: it does not split on = into exactly two parts", member, value)
		}
		key, err := url.PathUnescape(strings.TrimSpace(parts[0]))
		if err != nil {
			t.Fatalf("the detector throws on the key of member %q of %q: %v", member, value, err)
		}
		if key == "" {
			t.Fatalf("the detector throws on member %q of %q: its key is empty", member, value)
		}
		decoded, err := url.PathUnescape(strings.TrimSpace(parts[1]))
		if err != nil {
			t.Fatalf("the detector throws on the value of member %q of %q: %v", member, value, err)
		}
		attrs[key] = decoded
	}
	return attrs
}

func TestSpendResourceAttributesAppendsTheLaunchAfterTheOperatorsOwn(t *testing.T) {
	const (
		issue      = "INFRA-312"
		issuePair  = SpendIssueAttribute + "=" + issue
		launchOnly = issuePair + ",legion.role=implementer"
	)
	live := operatorSpendAttributesFor("legion-infra")
	for _, tc := range []struct {
		name     string
		operator string
		spec     SpawnSpec
		want     string
		attrs    map[string]string
	}{
		{
			"an empty operator value", "",
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer},
			launchOnly,
			map[string]string{"legion.issue": issue, "legion.role": "implementer"},
		},
		{
			"a trailing comma", live + ",",
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer},
			live + "," + launchOnly,
			liveAttributes("legion.issue", issue, "legion.role", "implementer"),
		},
		{
			"trailing spaces after a trailing comma", live + ",  ",
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer},
			live + "," + launchOnly,
			liveAttributes("legion.issue", issue, "legion.role", "implementer"),
		},
		{
			"a trailing member of the detector's own whitespace", live + ",\uFEFF",
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer},
			live + "," + launchOnly,
			liveAttributes("legion.issue", issue, "legion.role", "implementer"),
		},
		{
			"an operator value of only commas and spaces", " , , ",
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer},
			launchOnly,
			map[string]string{"legion.issue": issue, "legion.role": "implementer"},
		},
		{
			"the shape the live deployment writes", live,
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer},
			live + "," + launchOnly,
			liveAttributes("legion.issue", issue, "legion.role", "implementer"),
		},
		{
			"a controller launch, which holds no issue", live,
			SpawnSpec{Role: claim.RoleController},
			live + ",legion.role=controller",
			liveAttributes("legion.role", "controller"),
		},
		{
			"the architect", live,
			SpawnSpec{Issue: issue, Role: claim.RoleArchitect},
			live + "," + issuePair + ",legion.role=architect",
			liveAttributes("legion.issue", issue, "legion.role", "architect"),
		},
		{
			"the planner", live,
			SpawnSpec{Issue: issue, Role: claim.RolePlanner},
			live + "," + issuePair + ",legion.role=planner",
			liveAttributes("legion.issue", issue, "legion.role", "planner"),
		},
		{
			"the implementer", live,
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer},
			live + "," + issuePair + ",legion.role=implementer",
			liveAttributes("legion.issue", issue, "legion.role", "implementer"),
		},
		{
			"the tester", live,
			SpawnSpec{Issue: issue, Role: claim.RoleTester},
			live + "," + issuePair + ",legion.role=tester",
			liveAttributes("legion.issue", issue, "legion.role", "tester"),
		},
		{
			"the reviewer", live,
			SpawnSpec{Issue: issue, Role: claim.RoleReviewer},
			live + "," + issuePair + ",legion.role=reviewer",
			liveAttributes("legion.issue", issue, "legion.role", "reviewer"),
		},
		{
			"the merger", live,
			SpawnSpec{Issue: issue, Role: claim.RoleMerger},
			live + "," + issuePair + ",legion.role=merger",
			liveAttributes("legion.issue", issue, "legion.role", "merger"),
		},
		{
			"the boot gate's probe, which is no role of no issue", live,
			SpawnSpec{},
			live,
			liveAttributes(),
		},
		{
			"the boot gate's probe with no operator value", "",
			SpawnSpec{},
			"",
			map[string]string{},
		},
		{
			"an operator value that already names the daemon's keys", "legion.issue=OLD-1," + live,
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer},
			"legion.issue=OLD-1," + live + "," + launchOnly,
			liveAttributes("legion.issue", issue, "legion.role", "implementer"),
		},
		{
			"an issue and a role that need escaping", "",
			SpawnSpec{Issue: "INFRA-312,x=y", Role: claim.Role("role one")},
			"legion.issue=INFRA-312%2Cx%3Dy,legion.role=role%20one",
			map[string]string{"legion.issue": "INFRA-312,x=y", "legion.role": "role one"},
		},
		{
			"a launch in an arm of each of two experiments, in the order the spec names them", live,
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer, Variants: []Variant{
				{Experiment: "memory", Name: "memory", ConfigFiles: []string{"/etc/m.yml"}},
				{Experiment: "open-model", Name: "kimi"},
			}},
			live + "," + launchOnly + ",legion.arms=memory%3Amemory%2Copen-model%3Akimi",
			liveAttributes("legion.issue", issue, "legion.role", "implementer", "legion.arms", "memory:memory,open-model:kimi"),
		},
		{
			"a launch in a control arm, which names no file", "",
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer, Variants: []Variant{{Experiment: "memory", Name: "none"}}},
			launchOnly + ",legion.arms=memory%3Anone",
			map[string]string{"legion.issue": issue, "legion.role": "implementer", "legion.arms": "memory:none"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SpendResourceAttributes(tc.operator, tc.spec)
			if got != tc.want {
				t.Errorf("SpendResourceAttributes(%q, %s) = %q, want %q", tc.operator, tc.spec.Role, got, tc.want)
			}
			if attrs := detectorAttributes(t, got); !maps.Equal(attrs, tc.attrs) {
				t.Errorf("the detector reads %v out of %q, want %v", attrs, got, tc.attrs)
			}
		})
	}
}

func TestSpendAttributeKeysAreTheOnesTheComposerWrites(t *testing.T) {
	composed := SpendResourceAttributes("", SpawnSpec{Issue: "INFRA-312", Role: claim.RoleTester,
		Variants: []Variant{{Experiment: "memory", Name: "memory"}}})
	for _, key := range []string{SpendIssueAttribute, SpendRoleAttribute, SpendArmsAttribute} {
		if !strings.Contains(composed, key+"=") {
			t.Errorf("the composed value %q holds no %s member", composed, key)
		}
		if SpendAttributesRefusal(key+"=x") == "" {
			t.Errorf("SpendAttributesRefusal(%s=x) refuses nothing; the runtime writes that key itself", key)
		}
	}
	if SpendAttributesVariable != "OTEL_RESOURCE_ATTRIBUTES" {
		t.Errorf("SpendAttributesVariable = %q, want the variable the detector reads", SpendAttributesVariable)
	}
}

func TestSpendAttributesRefusalAppliesTheDetectorsOwnRules(t *testing.T) {
	const prefix = "acme.project=legion,acme.note="
	long := prefix + strings.Repeat("a", 256)
	for _, tc := range []struct {
		name, value, want string
	}{
		{"the smoke project's value", operatorSpendAttributesFor("legion-smoke"), ""},
		{"the linux project's value", operatorSpendAttributesFor("legion-linux"), ""},
		{"the bet project's value", operatorSpendAttributesFor("legion-bet"), ""},
		{"the infra project's value", operatorSpendAttributesFor("legion-infra"), ""},
		{"the ossv project's value", operatorSpendAttributesFor("legion-ossv"), ""},
		{"an empty operator value", "", ""},
		{"only commas and spaces", " , , ", ""},
		{"a member with two =", "acme.project=legion,a=b=c", `its member "a=b=c" does not split on = into exactly one key and one value`},
		{"a member with no =", "acme.project", `its member "acme.project" does not split on = into exactly one key and one value`},
		{"a member with a bare %", "acme.project=100%", `its member "acme.project=100%" has a value with a malformed percent escape`},
		{"a key with a bare %", "acme.%=legion", `its member "acme.%=legion" has a key with a malformed percent escape`},
		{"a percent sequence that is not valid UTF-8", "acme.project=%FF", `its member "acme.project=%FF" has a value with percent escapes that are not valid UTF-8`},
		{"a 256-character decoded value", long, fmt.Sprintf("its member %q has a value of 256 characters once percent-decoded, over the detector's 255", "acme.note="+strings.Repeat("a", 256))},
		{"a 255-character decoded value", prefix + strings.Repeat("a", 255), ""},
		{"an empty key", "=value", `its member "=value" has an empty key`},
		{"a member naming legion.issue", "acme.project=legion,legion.issue=SHOP-1", `its member "legion.issue=SHOP-1" names legion.issue, which the runtime writes into every launch itself`},
		{"a member naming legion.role, percent-encoded", "legion%2Erole=tester", `its member "legion%2Erole=tester" names legion.role, which the runtime writes into every launch itself`},
		{"a member naming legion.arms", "acme.project=legion,legion.arms=memory%3Anone", `its member "legion.arms=memory%3Anone" names legion.arms, which the runtime writes into every launch that runs in an experiment's arm`},
		{"a member of U+0085 alone, which the detector keeps and throws on",
			"acme.project=legion,\u0085",
			fmt.Sprintf("its member %q does not split on = into exactly one key and one value", "\u0085")},
		{"a key of U+FEFF, which the detector trims to empty and throws on",
			"\uFEFF=v", `its member "=v" has an empty key`},
		{"a member of U+FEFF alone, which the detector trims to empty and filters away",
			"acme.project=legion,\uFEFF", ""},
		{"a key of U+0085, which the detector keeps as one character and parses",
			"\u0085=v", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SpendAttributesRefusal(tc.value); got != tc.want {
				t.Errorf("SpendAttributesRefusal(%q) = %q, want %q", tc.value, got, tc.want)
			}
		})
	}
}

func TestSpendAttributesRefusalNamesOnlyTheMemberItRefuses(t *testing.T) {
	got := SpendAttributesRefusal(operatorSpendAttributesFor("legion-infra") + ",a=b=c")
	if got == "" {
		t.Fatal("SpendAttributesRefusal refuses nothing for a member with two =")
	}
	for _, other := range []string{"acme.person", "sami@example.com", "gateway", "legion-infra"} {
		if strings.Contains(got, other) {
			t.Errorf("SpendAttributesRefusal = %q, which repeats %q from another member", got, other)
		}
	}
}

// spendTagCases are launches of the spend tag tests: the issue that a launch runs, and the project
// that its tags must name, or "" where the launch must report no issue.
var spendTagCases = []struct{ name, issue, project string }{
	{"an issue of ABC", "ABC-12", "ABC"},
	{"an issue of INFRA", "INFRA-9380", "INFRA"},
	{"a project in lower case", "abc-12", ""},
	{"no number", "ABC-", ""},
	{"no project", "-12", ""},
	{"two keys on two lines", "ABC-12\nDEF-3", ""},
	{"a key and a line end", "ABC-12\n", ""},
	{"a key and a space", "ABC-12 ", ""},
	{"no issue", "", ""},
}

// codexLegionProvider is the text of the table [model_providers.legion] in a Codex config, from the
// line end of its header to the line end before the next table's, so each of its lines lies between
// two line ends.
func codexLegionProvider(t *testing.T, config string) string {
	t.Helper()
	_, table, found := strings.Cut(config, "\n[model_providers.legion]\n")
	if !found {
		t.Fatalf("the config has no table [model_providers.legion]:\n%s", config)
	}
	table, _, _ = strings.Cut(table, "\n[")
	return "\n" + table + "\n"
}

func TestCodexReportsTheLaunchsIssueToTheGateway(t *testing.T) {
	t.Parallel()
	const base = "https://models.example/v1"
	model, err := ResolveCodexModel(base, "openai/codex-example")
	if err != nil {
		t.Fatal(err)
	}
	install := CodexInstall{Binary: "/opt/codex/bin/codex", Bun: "/opt/bun/bin/bun", Plugin: "/opt/codex-envoy", RoleEntry: "/opt/" + CodexRoleEntry}
	for _, tc := range spendTagCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			argv := install.Argv("/opt/legion/bin/legion", base, model, tc.issue, "/state/system-prompt.md", CodexPodTokenFile)
			at := slices.Index(argv, "legion-codex") + 1
			if at == 0 || at >= len(argv) {
				t.Fatalf("the launch %q passes the startup script no config", argv)
			}
			config := argv[at]
			named := strings.Count(strings.ToLower(config), "x-litellm-tags") + strings.Count(config, "http_headers")
			if tc.project == "" {
				if named != 0 {
					t.Errorf("a launch of %q writes a header in the config, want none:\n%s", tc.issue, config)
				}
				return
			}
			want := `http_headers = { "x-litellm-tags" = "legion-project:` + tc.project + `,legion-issue:` + tc.issue + `" }`
			if named != 2 || !strings.Contains(codexLegionProvider(t, config), "\n"+want+"\n") {
				t.Errorf("a launch of %q writes the config below, want the line %s once in [model_providers.legion], and no other header:\n%s", tc.issue, want, config)
			}
		})
	}
}
