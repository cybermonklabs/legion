// Package personrule reads BROKER_POD_PERSON_RULES, the rules that map a Kubernetes
// ServiceAccount to the person its pods act for, in the form of Workload Identity Federation's
// attribute mapping: an account whose subject a rule's pattern matches, in a token of an issuer
// the rule names, acts for the person the rule's template spells from it. A rule names no person,
// so a deployment maps every person's account with one rule and no entry for each person.
//
// What makes a rule safe is not the account's name but who may make an account of that name and
// run a pod as it in the rule's cluster: a rule names the issuers of the clusters whose admission
// holds that, and a token of any other issuer is mapped to nobody, the same account name there
// being another account.
package personrule

import (
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// Setting is the variable the rules are read from.
const Setting = "BROKER_POD_PERSON_RULES"

// LoginService is the service every account a rule maps logs in as with its token, in place of a
// BROKER_SERVICE_LOGINS entry of its own. It is no service: no other setting may name it, so no
// secret names it as its owner and no launcher logs in as it.
const LoginService = "person"

// accountPrefix opens every subject a rule may match, a Kubernetes ServiceAccount's.
const accountPrefix = "system:serviceaccount:"

// form is the entry form every refusal of an entry quotes.
const form = "<person template>=<pattern>=<issuer name>[,<issuer name>…]"

// Rule is one entry of the setting: its text as written, the template that spells the person from
// the subject (regexp.Regexp.Expand's: $1, ${name}), the pattern a subject must match whole, and
// the names, in BROKER_K8S_OIDC_ISSUER, of the issuers whose tokens it maps.
type Rule struct {
	Text     string
	Template string
	Pattern  *regexp.Regexp
	Issuers  []string
}

// Rules is the setting as the broker holds it: its rules in the setting's order, and the one
// domain whose people they may map (BROKER_PERSON_DOMAIN).
type Rules struct {
	List   []Rule
	Domain string
	// Entitled, where set, is asked of each person a rule spells, with the namespace of the
	// subject the rule matched, since whom a role admits depends on the role's namespace, and a
	// person it does not hold is mapped to nobody: the place a deployment's entitlement check
	// reads its view. nil holds every person the rules spell.
	Entitled func(namespace, person string) bool
}

// Parse reads value's whitespace-separated entries, each <person template>=<pattern>=<issuer
// names>, in order. It refuses, naming Setting and the entry: one not of that form, with an empty
// template or an empty issuer name among them; a pattern RE2 does not compile; a pattern not
// anchored at both ends of the subject (anchoredWhole), since a pattern that matches inside a
// subject maps accounts its author never wrote; and a pattern whose literal prefix is not
// ^system:serviceaccount:, which keeps every rule to Kubernetes ServiceAccounts. The issuer names
// are the caller's to check against the issuers the broker trusts. No entry answers nil.
func Parse(value string) ([]Rule, error) {
	var rules []Rule
	for _, text := range strings.Fields(value) {
		fields := strings.Split(text, "=")
		if len(fields) != 3 || fields[0] == "" || slices.Contains(strings.Split(fields[2], ","), "") {
			return nil, fmt.Errorf("%s must be %s entries, such as $1@example.com=^system:serviceaccount:(?:engineering|research):person-([a-z0-9-]+)$=example-cluster, got %q", Setting, form, text)
		}
		template, pattern, names := fields[0], fields[1], fields[2]
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("%s: the pattern of %q does not compile as RE2: %v", Setting, text, err)
		}
		if !anchoredWhole(pattern) {
			return nil, fmt.Errorf("%s: the pattern of %q is not anchored at both ends of the subject; write it as ^…$, with any alternation inside a group, so it matches a whole subject and nothing inside one", Setting, text)
		}
		if prefix, _ := compiled.LiteralPrefix(); !strings.HasPrefix(prefix, accountPrefix) {
			return nil, fmt.Errorf("%s: the pattern of %q must open with ^%s, so a rule maps Kubernetes ServiceAccounts alone", Setting, text, accountPrefix)
		}
		rules = append(rules, Rule{Text: text, Template: template, Pattern: compiled, Issuers: strings.Split(names, ",")})
	}
	return rules, nil
}

// anchoredWhole reports whether pattern matches only a whole text: parsed as regexp.Compile
// parses it, it is a concatenation that opens at the start of the text and closes at its end. ^
// and $ outside multi-line mode, and \A and \z, are those anchors; a top-level alternation, or
// (?m)'s line anchors, are not.
func anchoredWhole(pattern string) bool {
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return false
	}
	parsed = parsed.Simplify()
	return parsed.Op == syntax.OpConcat && len(parsed.Sub) >= 2 &&
		parsed.Sub[0].Op == syntax.OpBeginText && parsed.Sub[len(parsed.Sub)-1].Op == syntax.OpEndText
}

// PersonOf answers the person a pod of the ServiceAccount subject acts for, from a token of the
// issuer named issuer (identity.AccountClaims.Issuer), in record.CanonicalLogin's form: what the
// first rule whose issuers hold issuer and whose pattern matches subject spells. It answers ""
// where no rule of issuer matches, for a namespace's default account, which every pod there whose
// spec names no account runs as, and where the first matching rule spells no lowercase email of
// Domain, or a person Entitled does not hold: a later rule does not stand in for it, so one
// subject has one answer.
func (r Rules) PersonOf(issuer, subject string) string {
	if strings.HasSuffix(subject, ":default") {
		return ""
	}
	for _, rule := range r.List {
		if !slices.Contains(rule.Issuers, issuer) {
			continue
		}
		match := rule.Pattern.FindStringSubmatchIndex(subject)
		if match == nil {
			continue
		}
		person := string(rule.Pattern.ExpandString(nil, rule.Template, subject, match))
		if !r.ofDomain(person) || (r.Entitled != nil && !r.Entitled(Namespace(subject), person)) {
			return ""
		}
		return person
	}
	return ""
}

// ofDomain reports whether person is a lowercase email, in record.CanonicalLogin's form, of
// Domain itself, not of a subdomain.
func (r Rules) ofDomain(person string) bool {
	local, domain, ok := strings.Cut(person, "@")
	return ok && local != "" && r.Domain != "" && domain == r.Domain &&
		record.CanonicalLogin(person) == person && policy.ValidPersonOwner(person)
}

// Matching answers the first rule whose pattern matches subject, of whichever issuer: the
// question a refusal of a rule that maps an account another setting names asks.
func (r Rules) Matching(subject string) (Rule, bool) {
	for _, rule := range r.List {
		if rule.Pattern.MatchString(subject) {
			return rule, true
		}
	}
	return Rule{}, false
}

// NamedAccountRefusal is the refusal of rule, which matches account, an account setting names:
// an account a setting names is that setting's, a service's, a caller's or one person's by an
// exact entry, and a rule maps only the accounts no setting names. Every setting the broker and
// its identity providers read refuses such a rule in these words.
func NamedAccountRefusal(rule Rule, setting, account string) error {
	return fmt.Errorf("%s: the rule %q matches the service account %s, which %s names; an account a setting names is that setting's and no rule's, so narrow the rule's pattern or take the account out of %s", Setting, rule.Text, account, setting, setting)
}

// SessionName is the session name the broker gives the enrollment of a pod whose account a rule
// maps: the pod's namespace, the one in its ServiceAccount subject, and its name, which name one
// pod of a cluster at a time. A replacement pod of the same name gets the same name, and is a new
// session all the same, since its enrollment's grants follow its pod's UID (enroll.Service's
// carry principal).
func SessionName(subject, pod string) string {
	return Namespace(subject) + "/" + pod
}

// Namespace is the namespace of the ServiceAccount subject, system:serviceaccount:<namespace>:<name>.
func Namespace(subject string) string {
	namespace, _, _ := strings.Cut(strings.TrimPrefix(subject, accountPrefix), ":")
	return namespace
}
