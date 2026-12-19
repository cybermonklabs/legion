package personrule

import (
	"strconv"
	"strings"
	"testing"
)

const (
	// ruleIssuer is the issuer the rules below name, and otherIssuer one they do not: the same
	// account name in another cluster is another account, which its admission may let anyone make.
	ruleIssuer  = "cluster-a"
	otherIssuer = "cluster-b"
	// personRule is the person rule a deployment of example.com writes: an account person-<name>
	// in one of two role namespaces of ruleIssuer's cluster acts for <name>@example.com.
	personRule = `$1@example.com=^system:serviceaccount:(?:engineering|research):person-([a-z0-9-]+)$=` + ruleIssuer
)

// parsed is the rules value names, for example.com, or the test's end where Parse refuses it.
func parsed(t *testing.T, value string) Rules {
	t.Helper()
	list, err := Parse(value)
	if err != nil {
		t.Fatalf("Parse(%q) = %v, want it read", value, err)
	}
	return Rules{List: list, Domain: "example.com"}
}

// TestPersonOfMapsAMatchingAccountOfANamedIssuer: a token of ruleIssuer whose subject the rule
// matches acts for the person the template spells. The same account name of another issuer, an
// account in a namespace the pattern does not list, an account of another name, a namespace's
// default account and a subject of no account form act for nobody.
func TestPersonOfMapsAMatchingAccountOfANamedIssuer(t *testing.T) {
	rules := parsed(t, personRule)
	for _, tc := range []struct {
		name, issuer, subject, want string
	}{
		{"person-ada in engineering, of the rule's issuer", ruleIssuer, "system:serviceaccount:engineering:person-ada", "ada@example.com"},
		{"person-grace in research, of the rule's issuer", ruleIssuer, "system:serviceaccount:research:person-grace", "grace@example.com"},
		{"person-ada in engineering, of another issuer", otherIssuer, "system:serviceaccount:engineering:person-ada", ""},
		{"person-ada in engineering, of the issuer of no name", "", "system:serviceaccount:engineering:person-ada", ""},
		{"person-ada in a namespace the pattern does not list", ruleIssuer, "system:serviceaccount:legion:person-ada", ""},
		{"a daemon's account in engineering", ruleIssuer, "system:serviceaccount:engineering:legion-worker", ""},
		{"an account the pattern matches only in part", ruleIssuer, "system:serviceaccount:engineering:person-ada:extra", ""},
		{"a person whose name holds upper case", ruleIssuer, "system:serviceaccount:engineering:person-Ada", ""},
		{"a Google account", ruleIssuer, "google:ada@example.com", ""},
	} {
		if got := rules.PersonOf(tc.issuer, tc.subject); got != tc.want {
			t.Errorf("PersonOf(%q, %q) for %s = %q, want %q", tc.issuer, tc.subject, tc.name, got, tc.want)
		}
	}
}

// TestPersonOfMapsNobodyOutsideTheDomain: a rule whose template spells an address outside the
// deployment's person domain, or no lowercase email at all, maps the account to nobody, though
// its pattern matches.
func TestPersonOfMapsNobodyOutsideTheDomain(t *testing.T) {
	for _, tc := range []struct{ name, template string }{
		{"another domain", "$1@example.org"},
		{"a subdomain of the person domain", "$1@eng.example.com"},
		{"an address that ends in the domain's text", "$1@notexample.com"},
		{"no address at all", "$1"},
		{"an address with an empty local part", "${2}@example.com"},
		{"two @s", "$1@x@example.com"},
		{"upper case", "Person-$1@example.com"},
	} {
		value := tc.template + `=^system:serviceaccount:engineering:person-([a-z0-9-]+)$=` + ruleIssuer
		rules := parsed(t, value)
		if got := rules.PersonOf(ruleIssuer, "system:serviceaccount:engineering:person-ada"); got != "" {
			t.Errorf("PersonOf(person-ada) under the template of %s, %q, = %q, want nobody: the person must be a lowercase email of example.com", tc.name, tc.template, got)
		}
	}
	// The control: the same pattern under a template of the domain maps ada.
	rules := parsed(t, `$1@example.com=^system:serviceaccount:engineering:person-([a-z0-9-]+)$=`+ruleIssuer)
	if got := rules.PersonOf(ruleIssuer, "system:serviceaccount:engineering:person-ada"); got != "ada@example.com" {
		t.Fatalf("PersonOf(person-ada) under $1@example.com = %q, want ada@example.com", got)
	}
}

// TestPersonOfAsksTheEntitlementHook: Entitled, where set, is asked of the namespace of the
// subject and the person a rule spells, and a person it does not hold maps to nobody. Unset, every
// person the rules spell is entitled.
func TestPersonOfAsksTheEntitlementHook(t *testing.T) {
	rules := parsed(t, personRule)
	var asked []string
	rules.Entitled = func(namespace, person string) bool {
		asked = append(asked, namespace+" "+person)
		return person == "grace@example.com"
	}
	if got := rules.PersonOf(ruleIssuer, "system:serviceaccount:engineering:person-ada"); got != "" {
		t.Errorf("PersonOf(person-ada) with ada not entitled = %q, want nobody", got)
	}
	if got := rules.PersonOf(ruleIssuer, "system:serviceaccount:research:person-grace"); got != "grace@example.com" {
		t.Errorf("PersonOf(person-grace) with grace entitled = %q, want grace@example.com", got)
	}
	if strings.Join(asked, ", ") != "engineering ada@example.com, research grace@example.com" {
		t.Errorf("Entitled was asked %q, want engineering ada@example.com, then research grace@example.com", asked)
	}
}

// TestTheFirstRuleOfTheIssuerDecides: rules are read in the setting's order, and the first rule
// whose issuers hold the token's and whose pattern matches decides, also when the person it
// spells is no person: a later rule does not stand in for it.
func TestTheFirstRuleOfTheIssuerDecides(t *testing.T) {
	rules := parsed(t, `$1@example.org=^system:serviceaccount:research:person-([a-z0-9-]+)$=`+ruleIssuer+" "+
		`$1@example.com=^system:serviceaccount:research:person-([a-z0-9-]+)$=`+otherIssuer+" "+
		personRule)
	if got := rules.PersonOf(ruleIssuer, "system:serviceaccount:research:person-ada"); got != "" {
		t.Errorf("PersonOf(research person-ada of %s) = %q, want nobody: the first rule of the issuer matches and spells an address of another domain", ruleIssuer, got)
	}
	if got := rules.PersonOf(otherIssuer, "system:serviceaccount:research:person-ada"); got != "ada@example.com" {
		t.Errorf("PersonOf(research person-ada of %s) = %q, want ada@example.com from the one rule of that issuer", otherIssuer, got)
	}
	if got := rules.PersonOf(ruleIssuer, "system:serviceaccount:engineering:person-ada"); got != "ada@example.com" {
		t.Errorf("PersonOf(engineering person-ada of %s) = %q, want ada@example.com from the third rule", ruleIssuer, got)
	}
}

// TestParseRefusesARuleItCannotRead: each entry that is not <person template>=<pattern>=<issuer
// names>, with a pattern RE2 compiles, anchored at both ends and opening with
// ^system:serviceaccount:, refuses the boot. The refusal names the setting and the entry.
func TestParseRefusesARuleItCannotRead(t *testing.T) {
	const tail = "=" + ruleIssuer
	for _, tc := range []struct{ name, entry, says string }{
		{"no issuer field", `$1@example.com=^system:serviceaccount:engineering:person-([a-z0-9-]+)$`, "<person template>=<pattern>=<issuer name>"},
		{"an empty issuer field", `$1@example.com=^system:serviceaccount:engineering:person-([a-z0-9-]+)$=`, "<person template>=<pattern>=<issuer name>"},
		{"an empty issuer name", `$1@example.com=^system:serviceaccount:engineering:person-([a-z0-9-]+)$=` + ruleIssuer + ",", "<person template>=<pattern>=<issuer name>"},
		{"an empty template", `=^system:serviceaccount:engineering:person-([a-z0-9-]+)$` + tail, "<person template>=<pattern>=<issuer name>"},
		{"a fourth field", `$1@example.com=^system:serviceaccount:engineering:person-([a-z0-9-]+)$=x` + tail, "<person template>=<pattern>=<issuer name>"},
		{"a pattern RE2 does not compile", `$1@example.com=^system:serviceaccount:engineering:person-([a-z0-9-]+$` + tail, "does not compile"},
		{"a pattern anchored at its start alone", `$1@example.com=^system:serviceaccount:engineering:person-([a-z0-9-]+)` + tail, "anchored"},
		{"a pattern anchored at its end alone", `$1@example.com=system:serviceaccount:engineering:person-([a-z0-9-]+)$` + tail, "anchored"},
		{"a pattern anchored at neither end", `$1@example.com=system:serviceaccount:engineering:person-([a-z0-9-]+)` + tail, "anchored"},
		{"an alternation that leaves its second branch unanchored", `$1@example.com=^system:serviceaccount:engineering:person-([a-z0-9-]+)$|person-([a-z]+)` + tail, "anchored"},
		{"anchors of a line rather than of the subject", `$1@example.com=(?m)^system:serviceaccount:engineering:person-([a-z0-9-]+)$` + tail, "anchored"},
		{"a pattern that matches no service account", `$1@example.com=^google:([a-z0-9-]+)@example\.com$` + tail, "^system:serviceaccount:"},
		{"a pattern of any namespace's account", `$1@example.com=^(system:serviceaccount:[a-z-]+:person-([a-z0-9-]+))$` + tail, "^system:serviceaccount:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list, err := Parse(tc.entry)
			if err == nil {
				t.Fatalf("Parse(%q) = %v, want a refusal", tc.entry, list)
			}
			for _, want := range []string{Setting, strconv.Quote(tc.entry), tc.says} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Parse(%q) = %q, want it to name %q", tc.entry, err, want)
				}
			}
		})
	}
	// The control: the rule each row breaks loads, with its issuers in order.
	list, err := Parse(" " + personRule + "\n\t" + `$1@example.com=\Asystem:serviceaccount:trial:person-([a-z0-9-]+)\z=` + otherIssuer + "," + ruleIssuer + " ")
	if err != nil {
		t.Fatalf("Parse(two valid rules) = %v, want both read", err)
	}
	if len(list) != 2 || strings.Join(list[0].Issuers, ",") != ruleIssuer || strings.Join(list[1].Issuers, ",") != otherIssuer+","+ruleIssuer {
		t.Fatalf("Parse(two valid rules) = %+v, want two rules, the second of %s and %s in that order", list, otherIssuer, ruleIssuer)
	}
	if none, err := Parse(" \n\t "); err != nil || none != nil {
		t.Fatalf("Parse(only white space) = %v, %v, want no rule and no refusal", none, err)
	}
}

// TestMatchingIgnoresTheIssuer: Matching answers the first rule whose pattern matches an account
// of any issuer, the question a boot refusal asks of an account another setting names.
func TestMatchingIgnoresTheIssuer(t *testing.T) {
	rules := parsed(t, personRule)
	if rule, ok := rules.Matching("system:serviceaccount:research:person-ada"); !ok || rule.Text != personRule {
		t.Errorf("Matching(research person-ada) = %+v, %v, want the person rule", rule, ok)
	}
	if rule, ok := rules.Matching("system:serviceaccount:legion:legion-daemon"); ok {
		t.Errorf("Matching(legion-daemon) = %+v, want no rule", rule)
	}
}

// TestSessionNameIsThePodsNamespaceAndName: a person's pod's session is named for the pod, by its
// namespace and its name, which name one pod at a time in a cluster.
func TestSessionNameIsThePodsNamespaceAndName(t *testing.T) {
	if got := SessionName("system:serviceaccount:engineering:person-ada", "agent-session-0042"); got != "engineering/agent-session-0042" {
		t.Fatalf("SessionName = %q, want engineering/agent-session-0042", got)
	}
}
