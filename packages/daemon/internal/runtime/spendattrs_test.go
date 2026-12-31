package runtime

import (
	"fmt"
	"maps"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

var longestRepository = "Acme-" + strings.Repeat("o", 34) + "/widgets_" + strings.Repeat("n", 92)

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
		{
			"a worker of an issue in a repository", live,
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer, Repository: ghrepo.MustParse("acme/widgets")},
			live + "," + launchOnly + ",legion.repository=acme%2Fwidgets",
			liveAttributes("legion.issue", issue, "legion.role", "implementer", "legion.repository", "acme/widgets"),
		},
		{
			"a worker of an issue in a repository and an arm, which the arms still end", "",
			SpawnSpec{Issue: issue, Role: claim.RoleTester, Repository: ghrepo.MustParse("Acme_Corp/widgets.go"),
				Variants: []Variant{{Experiment: "memory", Name: "none"}}},
			issuePair + ",legion.role=tester,legion.repository=acme_corp%2Fwidgets.go,legion.arms=memory%3Anone",
			map[string]string{"legion.issue": issue, "legion.role": "tester", "legion.repository": "acme_corp/widgets.go", "legion.arms": "memory:none"},
		},
		{
			// An issue's record holds GitHub's spelling and a task's placement Dispatch's lower case: one repository
			// is one value.
			"a worker of a repository GitHub spells with capitals", "",
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer, Repository: ghrepo.MustParse("Acme/Widgets")},
			launchOnly + ",legion.repository=acme%2Fwidgets",
			map[string]string{"legion.issue": issue, "legion.role": "implementer", "legion.repository": "acme/widgets"},
		},
		{
			"a worker whose repository a rename moved, which names GitHub's current name", "",
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer, Repository: ghrepo.MustParse("sjawhar/legion"),
				CurrentRepository: ghrepo.MustParse("CyberMonkLabs/Legion")},
			launchOnly + ",legion.repository=cybermonklabs%2Flegion",
			map[string]string{"legion.issue": issue, "legion.role": "implementer", "legion.repository": "cybermonklabs/legion"},
		},
		{
			"an operator value that already names the repository", "legion.repository=old/name," + live,
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer, Repository: ghrepo.MustParse("acme/widgets")},
			"legion.repository=old/name," + live + "," + launchOnly + ",legion.repository=acme%2Fwidgets",
			liveAttributes("legion.issue", issue, "legion.role", "implementer", "legion.repository", "acme/widgets"),
		},
		{
			"the longest repository GitHub allows", "",
			SpawnSpec{Issue: issue, Role: claim.RoleImplementer, Repository: ghrepo.MustParse(longestRepository)},
			launchOnly + ",legion.repository=" + strings.Replace(strings.ToLower(longestRepository), "/", "%2F", 1),
			map[string]string{"legion.issue": issue, "legion.role": "implementer", "legion.repository": strings.ToLower(longestRepository)},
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
		Repository: ghrepo.MustParse("acme/widgets"), Variants: []Variant{{Experiment: "memory", Name: "memory"}}})
	for _, key := range []string{SpendIssueAttribute, SpendRoleAttribute, SpendRepositoryAttribute, SpendArmsAttribute} {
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
		{"a member naming legion.repository", "acme.project=legion,legion.repository=acme%2Fwidgets", `its member "legion.repository=acme%2Fwidgets" names legion.repository, which the runtime writes into every launch that works in a repository`},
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

func TestTheLongestRepositoryGitHubAllowsFitsTheDetectorsLimit(t *testing.T) {
	if _, err := ghrepo.Parse("repository", longestRepository); err != nil {
		t.Fatalf("ghrepo.Parse(%q): %v", longestRepository, err)
	}
	owner, name, _ := strings.Cut(longestRepository, "/")
	for _, longer := range []string{owner + "a/" + name, owner + "/" + name + "a"} {
		if _, err := ghrepo.Parse("repository", longer); err == nil {
			t.Errorf("ghrepo.Parse(%q) accepts it, so %q is not the longest repository a launch can carry", longer, longestRepository)
		}
	}
	composed := SpendResourceAttributes("", SpawnSpec{Issue: "INFRA-312", Role: claim.RoleTester, Repository: ghrepo.MustParse(longestRepository)})
	for _, member := range strings.Split(composed, ",") {
		value, ok := strings.CutPrefix(member, SpendRepositoryAttribute+"=")
		if !ok {
			continue
		}
		if why := SpendAttributesRefusal("acme.repository=" + value); why != "" {
			t.Errorf("the detector's rules refuse the value %q the runtime writes for the longest repository: %s", value, why)
		}
		return
	}
	t.Errorf("the composed value %q holds no %s member", composed, SpendRepositoryAttribute)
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
