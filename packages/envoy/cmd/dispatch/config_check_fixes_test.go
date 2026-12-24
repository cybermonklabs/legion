package main

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// r1Base is the environment every R1 case stands beside: the two settings the server requires,
// and a home and config home of the test's own.
func r1Base(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"DATABASE_URL": "postgres://dispatch@127.0.0.1:5432/dispatch", "DISPATCH_AGENT_TOKEN": "agent-token",
		"HOME": t.TempDir(), "XDG_CONFIG_HOME": t.TempDir(),
	}
}

func TestConfigCheckNamesOnlyWhatEveryFixOfARefusedSettingStillRefuses(t *testing.T) {
	t.Parallel()
	base := r1Base(t)
	if named := r1ConfigCheck(base); len(named) > 0 {
		t.Fatalf("config check refuses the base every case is read beside:\n%s", r1List(named))
	}
	groups := r1Groups(t)
	fixes := r1AcceptedValues(t, groups)
	r1CheckCoverage(t, groups, fixes)
	for _, group := range groups {
		t.Run(group.name+": whole", func(t *testing.T) {
			t.Parallel()
			env := r1Env(base, group.whole)
			if named := r1ConfigCheck(env); len(named) > 0 {
				t.Fatalf("config check refuses the group set whole, so the table's values are not ones its readers take:\n%s\nenvironment:\n%s", r1List(named), r1EnvList(env))
			}
			r1Check(t, env, fixes)
		})
	}
	namedCases := r1Named(t)
	t.Logf("R1 named regressions: %d", len(namedCases))
	for _, tc := range namedCases {
		if tc.want == nil {
			t.Fatalf("named case %q has no independent expected report", tc.name)
		}
	}
	generated := r1Generated(groups)
	groupReads := r1GroupReads(t, base, groups, fixes)
	cases := append(append(namedCases, generated...), groupReads...)
	t.Logf("R1 table: %d groups, %d whole-group cases, %d generated cases, %d group-read cases, %d named cases", len(groups), len(groups), len(generated), len(groupReads), len(namedCases))
	for _, tc := range cases {
		env := r1Env(base, tc.env)
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.want != nil {
				r1CheckExpected(t, r1ConfigCheck(env), tc.want)
			}
			if len(tc.intents) > 0 {
				judged := r1ConfigJudged(env)
				for _, intent := range tc.intents {
					for name, value := range intent.states {
						if held, set := env[name]; value == r1Unset && set || value != r1Unset && held != value {
							t.Errorf("the environment generated for %s holds %s=%q, not the requested %q\nenvironment:\n%s", tc.name, name, held, value, r1EnvList(env))
						}
					}
					if intent.production != nil && !r1Registers(judged, intent.production) {
						t.Errorf("the production group of %s is not registered in the environment generated for it\nenvironment:\n%s", strings.Join(intent.production.names, ", "), r1EnvList(env))
					}
					if tc.reader != "" && !slices.ContainsFunc(judged.judgments.checks, func(check settingJudgment) bool {
						return check.name == tc.reader && slices.ContainsFunc(check.reads, func(name string) bool { return slices.Contains(intent.members, name) })
					}) {
						t.Errorf("the judgment of %s does not read the group %s in the environment generated for it\nenvironment:\n%s", tc.reader, strings.Join(intent.members, ", "), r1EnvList(env))
					}
				}
			}
			r1Check(t, env, fixes)
		})
	}
}

const r1Unset = "\x00unset"

func r1Env(parts ...map[string]string) map[string]string {
	env := map[string]string{}
	for _, part := range parts {
		for name, value := range part {
			if value == r1Unset {
				delete(env, name)
			} else {
				env[name] = value
			}
		}
	}
	return env
}

func r1ConfigJudged(env map[string]string) *settingProblems {
	_, _, problems := collectConfigJudged(envGetter(env), slices.Sorted(maps.Keys(env)))
	return problems
}

func r1ConfigCheck(env map[string]string) []settingProblem {
	return r1ConfigJudged(env).found
}

func r1Check(t *testing.T, env map[string]string, accepted map[string][]string) {
	t.Helper()
	before := r1ConfigJudged(env)
	named := before.found
	r1CheckReportOrder(t, before)
	r1CheckJudgments(t, before)
	cycles := r1ConflictCycles(before)
	obligations := r1OriginalObligations(before)
	targets := map[string]settingProblem{}
	for _, refused := range named {
		if refused.Class != "unknown" && refused.Class != "removed" {
			targets[refused.Name] = refused
		}
	}
	for _, target := range slices.Sorted(maps.Keys(targets)) {
		selected := targets[target]
		var common map[r1Diagnostic]bool
		tried, held := 0, 0
		for _, fix := range r1Fixes(t, target, accepted) {
			fixed := r1Env(env)
			if strings.Contains(target, " or ") {
				for _, alternative := range strings.Split(target, " or ") {
					delete(fixed, alternative)
				}
			}
			fixed = r1Env(fixed, r1Set(fix.name, fix.value))
			after := r1ConfigJudged(fixed)
			if !r1AcceptedFix(selected, fix, after) {
				if after.judgments.valueStates[fix.name] == judgmentOpen && !r1DiagnosticPresent(selected, after) {
					held++
				}
				continue
			}
			tried++
			r1CheckJudgments(t, after)
			still := map[r1Diagnostic]bool{}
			for _, problem := range after.found {
				diagnostic := r1ProblemIdentity(problem)
				if r1Demanded(obligations, diagnostic) {
					still[diagnostic] = true
				}
			}
			for _, other := range named {
				if other.Name == target || other.Name == fix.name || r1ObligationSurvives(other, before, after) ||
					r1SameCycle(cycles, other, fix.name, after) {
					continue
				}
				t.Errorf("R1 soundness: %s (%s) disappears under accepted fix %s of %s\nenvironment:\n%s\noriginal report:\n%s\nfixed report:\n%s",
					other.Name, other.Class, r1FixText(fix.name, fix.value), target, r1EnvList(env), r1List(named), r1List(after.found))
			}
			if common == nil {
				common = maps.Clone(still)
			} else {
				for diagnostic := range common {
					if !still[diagnostic] {
						delete(common, diagnostic)
					}
				}
			}
		}
		if tried == 0 && held > 0 {
			// Every candidate repair is open because it reads another refused setting,
			// so none can qualify until that refusal is repaired.
			continue
		}
		if err := r1RequireQualifyingRepair(target, tried); err != nil {
			t.Errorf("%v\nenvironment:\n%s", err, r1EnvList(env))
			continue
		}
		for _, diagnostic := range slices.SortedFunc(maps.Keys(common), r1CompareDiagnostics) {
			if !slices.ContainsFunc(named, func(problem settingProblem) bool {
				return problem.Name == diagnostic.name && problem.Class == diagnostic.class
			}) {
				t.Errorf("R1 completeness: %s (%s) appears under all %d accepted fixes of %s, but not in the original report\nenvironment:\n%s\noriginal report:\n%s",
					diagnostic.name, diagnostic.class, tried, target, r1EnvList(env), r1List(named))
			}
		}
	}
}

func r1RequireQualifyingRepair(target string, count int) error {
	if count == 0 {
		return fmt.Errorf("%s has no explicitly accepted fix among the table values", target)
	}
	return nil
}

func r1AcceptedFix(selected settingProblem, fix r1Fix, after *settingProblems) bool {
	if !slices.Contains(strings.Split(selected.Name, " or "), fix.name) {
		return false
	}
	if selected.Class == "required" && (fix.value == r1Unset || strings.TrimSpace(fix.value) == "") {
		return false
	}
	ordinary, exists := after.judgments.valueStates[fix.name]
	if exists && ordinary != judgmentAccepted {
		return false
	}
	if !exists && !slices.ContainsFunc(settings(), func(row setting) bool {
		return row.Name == fix.name || row.File && row.fileVariable() == fix.name
	}) {
		return false
	}
	return !r1DiagnosticPresent(selected, after)
}

func r1DiagnosticPresent(selected settingProblem, after *settingProblems) bool {
	return slices.ContainsFunc(after.found, func(problem settingProblem) bool {
		return r1ProblemIdentity(problem) == r1ProblemIdentity(selected)
	})
}

func TestConfigRepairQualification(t *testing.T) {
	t.Parallel()
	base := r1Base(t)
	const signInChoice = "DISPATCH_SIGNIN_DOMAIN or DISPATCH_SIGNIN_GROUP"
	reader := r1Env(r1DevSignIn, map[string]string{
		gitHubReadProfileSetting: comparisonTestProfile, gitHubReadRepositorySetting: comparisonTestRepo,
		gitHubReadServiceSetting: comparisonTestService, "DISPATCH_AGENT_SECRETS_URL": "https://secrets.example",
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": filepath.Join(t.TempDir(), "missing-projected-token"),
	})
	signIn := r1Set("DISPATCH_SIGNIN_CLIENT_ID", "dispatch-client")
	seed, _ := testnats.User(t)
	brokerReads := map[string]string{
		gitHubReadProfileSetting: comparisonTestProfile, gitHubReadRepositorySetting: comparisonTestRepo,
		gitHubReadServiceSetting: comparisonTestService, "DISPATCH_AGENT_SECRETS_URL": "https://secrets.example",
	}
	missingToken := r1Fix{"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", filepath.Join(t.TempDir(), "missing-projected-token")}
	token := writeFile(t, "nats-service-token", "fixture-service-token\n")
	for _, tc := range []struct {
		name, target, class string
		env                 map[string]string
		fixes               []r1Fix
		want                []bool
		ordinary, final     judgmentState
	}{
		{
			name: "an invalid broker URL can become required", target: "DISPATCH_AGENT_SECRETS_URL", class: "invalid",
			env: reader, fixes: []r1Fix{{"DISPATCH_AGENT_SECRETS_URL", r1Unset}}, want: []bool{true},
			ordinary: judgmentAccepted, final: judgmentRefused,
		},
		{
			name: "a token file that cannot be read repairs no missing one", target: "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", class: "required",
			env: brokerReads, fixes: []r1Fix{missingToken}, want: []bool{false},
			ordinary: judgmentRefused, final: judgmentRefused,
		},
		{
			name: "an unset or empty required member repairs nothing", target: "DISPATCH_SIGNIN_CLIENT_SECRET", class: "required",
			env: signIn, fixes: []r1Fix{{"DISPATCH_SIGNIN_CLIENT_SECRET", r1Unset}, {"DISPATCH_SIGNIN_CLIENT_SECRET", ""}, {"DISPATCH_SIGNIN_CLIENT_SECRET", " "}},
			want: []bool{false, false, false}, ordinary: judgmentAccepted, final: judgmentRefused,
		},
		{
			name: "a malformed alternative does not repair a requirement", target: signInChoice, class: "required",
			env: signIn, fixes: []r1Fix{{"DISPATCH_SIGNIN_DOMAIN", "not a domain"}}, want: []bool{false},
			ordinary: judgmentRefused, final: judgmentRefused,
		},
		{
			name: "every ordinary judgment must accept the replacement", target: "DISPATCH_AGENT_SECRETS_URL", class: "invalid",
			env: reader, fixes: []r1Fix{{"DISPATCH_AGENT_SECRETS_URL", "not-a-url"}}, want: []bool{false},
			ordinary: judgmentRefused, final: judgmentRefused,
		},
		{
			name: "a different ordinary refusal is not a repair", target: "DISPATCH_SIGNIN_ISSUER", class: "conflict",
			env:   r1Env(r1DevSignIn, r1Set("DISPATCH_SIGNIN_ISSUER", googleIssuer)),
			fixes: []r1Fix{{"DISPATCH_SIGNIN_ISSUER", "not-an-issuer"}}, want: []bool{false},
			ordinary: judgmentRefused, final: judgmentRefused,
		},
		{
			name: "an open replacement is not a repair", target: "DISPATCH_IDENTITY", class: "invalid",
			env:   r1Env(r1DevSignIn, map[string]string{"DISPATCH_DEV_SIGNIN": "yes", "DISPATCH_IDENTITY": "not-an-identity"}),
			fixes: []r1Fix{{"DISPATCH_IDENTITY", "iap"}}, want: []bool{false},
			ordinary: judgmentOpen, final: judgmentOpen,
		},
		{
			name: "removing the seed repairs its side of a credential conflict", target: "NATS_NKEY_SEED", class: "conflict",
			env:   map[string]string{"NATS_NKEY_SEED": seed, "NATS_SERVICE_TOKEN_FILE": token},
			fixes: []r1Fix{{"NATS_NKEY_SEED", r1Unset}}, want: []bool{true},
			ordinary: judgmentAccepted, final: judgmentAccepted,
		},
		{
			name: "removing the token file repairs its side of a credential conflict", target: "NATS_SERVICE_TOKEN_FILE", class: "conflict",
			env:   map[string]string{"NATS_NKEY_SEED": seed, "NATS_SERVICE_TOKEN_FILE": token},
			fixes: []r1Fix{{"NATS_SERVICE_TOKEN_FILE", r1Unset}}, want: []bool{true},
			ordinary: judgmentAccepted, final: judgmentAccepted,
		},
		{
			name: "a group repairs the combined requirement", target: signInChoice, class: "required",
			env: signIn, fixes: []r1Fix{{"DISPATCH_SIGNIN_GROUP", "dispatch-members"}}, want: []bool{true},
			ordinary: judgmentAccepted, final: judgmentAccepted,
		},
		{
			name: "a domain repairs the combined requirement", target: signInChoice, class: "required",
			env: signIn, fixes: []r1Fix{{"DISPATCH_SIGNIN_DOMAIN", "example.com"}}, want: []bool{true},
			ordinary: judgmentAccepted, final: judgmentOpen,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := r1Env(base, tc.env)
			before := r1ConfigJudged(env)
			index := slices.IndexFunc(before.found, func(problem settingProblem) bool {
				return problem.Name == tc.target && problem.Class == tc.class
			})
			if index < 0 {
				t.Fatalf("missing original %s (%s):\n%s", tc.target, tc.class, r1List(before.found))
			}
			for i, fix := range tc.fixes {
				after := r1ConfigJudged(r1Env(env, r1Set(fix.name, fix.value)))
				if ordinary, exists := after.judgments.valueStates[fix.name]; exists && ordinary != tc.ordinary {
					t.Errorf("%s ordinary state = %v; want %v", r1FixText(fix.name, fix.value), ordinary, tc.ordinary)
				} else if !exists && tc.ordinary != judgmentAccepted {
					t.Errorf("%s has no ordinary state; want %v", fix.name, tc.ordinary)
				}
				if got := after.judgments.state(fix.name); got != tc.final {
					t.Errorf("%s final state = %v; want %v", r1FixText(fix.name, fix.value), got, tc.final)
				}
				if got := r1AcceptedFix(before.found[index], fix, after); got != tc.want[i] {
					t.Errorf("%s qualifies = %v; want %v\noriginal report:\n%s\nfixed report:\n%s",
						r1FixText(fix.name, fix.value), got, tc.want[i], r1List(before.found), r1List(after.found))
				}
			}
		})
	}
}

func TestConfigRepairQualificationKeepsCircularAcceptanceInternal(t *testing.T) {
	t.Parallel()
	const target = "DISPATCH_SIGNIN_CLIENT_ID"
	const companion = "DISPATCH_SIGNIN_CLIENT_SECRET"
	const outside = "DISPATCH_SIGNIN_ISSUER"
	collect := func(value string) *settingProblems {
		env := envGetter(r1Set(target, value))
		problems := &settingProblems{}
		problems.judge(env, target, "invalid", func(env settingValues) error {
			env.get(companion)
			if env.get(target) == "bad" {
				return fmt.Errorf("invalid client")
			}
			return nil
		})
		problems.setTogether([]togetherMember{newTogetherMember(companion, false)}, func(accepted func(string) bool) bool {
			return accepted(target)
		}, func([]string) error { return fmt.Errorf("missing secret") })
		problems.setTogether([]togetherMember{newTogetherMember(outside, false)}, func(accepted func(string) bool) bool {
			return accepted(target)
		}, func([]string) error { return fmt.Errorf("missing issuer") })
		problems.settle()
		return problems
	}
	before, after := collect("bad"), collect("good")
	r1CheckExpected(t, before.found, []string{target + ": invalid"})
	r1CheckExpected(t, after.found, []string{companion + ": required"})
	if len(before.found) != 1 {
		t.Fatal("the selected diagnostic is not unique")
	}
	if after.judgments.valueStates[target] != judgmentAccepted || after.judgments.state(target) != judgmentOpen {
		t.Fatalf("circular target ordinary=%v final=%v; want accepted ordinary and exported open", after.judgments.valueStates[target], after.judgments.state(target))
	}
	if !r1AcceptedFix(before.found[0], r1Fix{target, "good"}, after) {
		t.Error("the repaired ordinary diagnostic did not qualify beside an exported open state")
	}
}

func TestConfigRepairQualificationRejectsDisappearingEmptyRequirements(t *testing.T) {
	t.Parallel()
	const target = "DISPATCH_SIGNIN_CLIENT_SECRET"
	env := envGetter(nil)
	before := &settingProblems{}
	before.judge(env, target, "invalid", func(env settingValues) error { env.get(target); return nil })
	before.setTogether([]togetherMember{newTogetherMember(target, false)}, func(func(string) bool) bool { return true },
		func([]string) error { return fmt.Errorf("missing secret") })
	before.settle()
	after := &settingProblems{}
	after.judge(env, target, "invalid", func(env settingValues) error { env.get(target); return nil })
	after.settle()
	r1CheckExpected(t, after.found, []string{})
	r1CheckExpected(t, before.found, []string{target + ": required"})
	if len(before.found) != 1 {
		t.Fatal("the selected requirement is not unique")
	}
	qualified := 0
	for _, value := range []string{r1Unset, "", " "} {
		if r1AcceptedFix(before.found[0], r1Fix{target, value}, after) {
			qualified++
		}
	}
	if qualified != 0 {
		t.Errorf("%d empty trials qualified without the original requirement callback; want zero", qualified)
	}
	if r1RequireQualifyingRepair(target, qualified) == nil {
		t.Error("zero qualifying repairs passed the counterfactual proof")
	}
	if err := r1RequireQualifyingRepair(target, 1); err != nil {
		t.Errorf("one qualifying repair failed the counterfactual proof: %v", err)
	}
}

func TestConfigCheckSeparatesSyntaxFactsFromSemanticAcceptance(t *testing.T) {
	t.Parallel()
	base := r1Base(t)
	token := writeFile(t, "nats-service-token", "fixture-service-token\n")
	missing := filepath.Join(t.TempDir(), "missing-service-token")
	for _, tc := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{
			name: "valid domain syntax supports the group conflict beside an invalid identity",
			env: map[string]string{
				"DISPATCH_IDENTITY": "oauth", "DISPATCH_SIGNIN_GROUP": "admins", "DISPATCH_SIGNIN_DOMAIN": "example.com",
			},
			want: []string{"DISPATCH_IDENTITY: invalid", "DISPATCH_SIGNIN_GROUP: conflict"},
		},
		{
			name: "malformed domain syntax cannot support the group conflict",
			env: map[string]string{
				"DISPATCH_IDENTITY": "oauth", "DISPATCH_SIGNIN_GROUP": "admins", "DISPATCH_SIGNIN_DOMAIN": "Example.COM",
			},
			want: []string{"DISPATCH_IDENTITY: invalid", "DISPATCH_SIGNIN_DOMAIN: invalid"},
		},
		{
			name: "an invalid header identity cannot support its semantic fence",
			env: map[string]string{
				"DISPATCH_IDENTITY": "header:Authorization", "DISPATCH_SIGNIN_DOMAIN": "example.com",
			},
			want: []string{"DISPATCH_IDENTITY: invalid"},
		},
		{
			name: "a malformed seed cannot support an audience conflict",
			env:  map[string]string{"NATS_NKEY_SEED": "not-a-seed", "NATS_SERVICE_GOOGLE_AUDIENCE": "audience"},
			want: []string{"NATS_NKEY_SEED: invalid"},
		},
		{
			name: "an unreadable token cannot support an audience conflict",
			env:  map[string]string{"NATS_SERVICE_TOKEN_FILE": missing, "NATS_SERVICE_GOOGLE_AUDIENCE": "audience"},
			want: []string{"NATS_SERVICE_TOKEN_FILE: invalid"},
		},
		{
			name: "a usable token supports both credential conflict sides",
			env:  map[string]string{"NATS_SERVICE_TOKEN_FILE": token, "NATS_SERVICE_GOOGLE_AUDIENCE": "audience"},
			want: []string{"NATS_SERVICE_GOOGLE_AUDIENCE: conflict", "NATS_SERVICE_TOKEN_FILE: conflict"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r1CheckExpected(t, r1ConfigCheck(r1Env(base, tc.env)), tc.want)
		})
	}
}

func r1CheckReportOrder(t *testing.T, problems *settingProblems) {
	t.Helper()
	rank := func(problem settingProblem) int {
		if problem.Class == "required" {
			return 3
		}
		rank := 2
		for _, check := range problems.judgments.checks {
			if check.name != problem.Name || check.class != problem.Class || check.state != judgmentRefused || check.err == nil {
				continue
			}
			if problem.Class != "conflict" && !slices.ContainsFunc(check.reads, func(name string) bool { return name != check.name }) {
				rank = 1
			}
		}
		return rank
	}
	seen := map[string]bool{}
	for i, problem := range problems.found {
		if seen[problem.Name] {
			t.Errorf("reported names %s more than once", problem.Name)
		}
		seen[problem.Name] = true
		if i > 0 {
			prior := problems.found[i-1]
			if rank(prior) > rank(problem) || rank(prior) == rank(problem) && prior.Name > problem.Name {
				t.Errorf("reported order puts %s (%s) before %s (%s)", prior.Name, prior.Class, problem.Name, problem.Class)
			}
		}
	}
}

type r1Diagnostic struct {
	registration
	name, class, trigger string
}

func r1ProblemIdentity(problem settingProblem) r1Diagnostic {
	trigger := problem.trigger
	if problem.Class == "required" {
		trigger = ""
	}
	return r1Diagnostic{problem.registration, problem.Name, problem.Class, trigger}
}

func r1JudgmentIdentity(check settingJudgment) r1Diagnostic {
	return r1ProblemIdentity(settingProblem{Name: check.name, Class: check.class, registration: check.registration, trigger: check.trigger})
}

func r1CompareDiagnostics(first, second r1Diagnostic) int {
	return cmp.Or(strings.Compare(first.name, second.name), strings.Compare(first.class, second.class),
		strings.Compare(first.trigger, second.trigger), cmp.Compare(first.origin, second.origin),
		cmp.Compare(first.occurrence, second.occurrence))
}

type r1Obligations struct {
	ordinary, requirements map[r1Diagnostic]bool
}

func r1OriginalObligations(problems *settingProblems) r1Obligations {
	obligations := r1Obligations{ordinary: map[r1Diagnostic]bool{}, requirements: map[r1Diagnostic]bool{}}
	raw := newSettingJudgments(problems.judgments.lookup)
	raw.valueStates = map[string]judgmentState{}
	for _, check := range problems.judgments.checks {
		if check.class == "required" {
			continue
		}
		diagnostic := r1JudgmentIdentity(check)
		demanded := check.err != nil || !slices.Contains(check.reads, check.name)
		obligations.ordinary[diagnostic] = obligations.ordinary[diagnostic] || demanded
		if check.err != nil {
			raw.valueStates[check.name] = judgmentRefused
		} else if _, exists := raw.valueStates[check.name]; !exists {
			raw.valueStates[check.name] = judgmentAccepted
		}
	}
	groupStates := make([]map[string]judgmentState, len(problems.groups))
	candidates := make([]bool, len(problems.groups))
	for index, group := range problems.groups {
		var set []string
		for _, member := range group.members {
			set = append(set, member.set...)
		}
		states := maps.Clone(raw.valueStates)
		for _, name := range set {
			if r1RefusedOnlyThroughGroup(problems, raw.valueStates, name, set) {
				states[name] = judgmentAccepted
			}
		}
		accepted := func(name string) bool {
			state, exists := states[name]
			return !exists || state == judgmentAccepted
		}
		groupStates[index] = states
		candidates[index] = group.enabled != nil && group.enabled(accepted) ||
			slices.ContainsFunc(group.members, func(member togetherMember) bool {
				return slices.ContainsFunc(member.set, accepted)
			})
	}
	for _, requirement := range problems.judgments.requirements {
		if requirement.group < 1 || requirement.group > len(problems.groups) || !candidates[requirement.group-1] {
			continue
		}
		group := problems.groups[requirement.group-1]
		if group.registration != requirement.registration || !slices.ContainsFunc(group.members, func(slot togetherMember) bool {
			return len(slot.set) == 0 && strings.Join(slot.names, " or ") == requirement.name
		}) {
			continue
		}
		view := &judgmentView{set: &settingJudgments{lookup: raw.lookup, valueStates: groupStates[requirement.group-1]}, requirement: true}
		if requirement.check(view) != nil {
			diagnostic := r1Diagnostic{registration: requirement.registration, name: requirement.name, class: "required"}
			obligations.requirements[diagnostic] = true
		}
	}
	return obligations
}

// r1RefusedOnlyThroughGroup reports whether each raw refusal of a set member
// waits on the same group (rulings af4ce778 and 2d5ddb27): its judgment reads
// another set member refused on its own, or reads nothing but this member and
// other raw-refused set members, as two members that refuse each other do.
// Every qualifying repair then leaves a set member of the group accepted, so
// the group is in use in the original configuration.
func r1RefusedOnlyThroughGroup(problems *settingProblems, raw map[string]judgmentState, name string, set []string) bool {
	refusedMember := func(other string) bool {
		return other != name && slices.Contains(set, other) && raw[other] == judgmentRefused
	}
	refusedOnItsOwn := func(other string) bool {
		return refusedMember(other) && slices.ContainsFunc(problems.judgments.checks, func(check settingJudgment) bool {
			return check.name == other && check.class != "required" && check.err != nil &&
				!slices.ContainsFunc(check.reads, func(read string) bool { return read != other && slices.Contains(set, read) })
		})
	}
	refused := false
	for _, check := range problems.judgments.checks {
		if check.name != name || check.class == "required" || check.err == nil {
			continue
		}
		refused = true
		mutual := slices.ContainsFunc(check.reads, refusedMember) &&
			!slices.ContainsFunc(check.reads, func(read string) bool { return read != name && !refusedMember(read) })
		if !mutual && !slices.ContainsFunc(check.reads, refusedOnItsOwn) {
			return false
		}
	}
	return refused
}

func r1Demanded(obligations r1Obligations, diagnostic r1Diagnostic) bool {
	if diagnostic.class == "required" {
		return obligations.requirements[diagnostic]
	}
	demanded, known := obligations.ordinary[diagnostic]
	return !known || demanded
}

func r1ObligationSurvives(problem settingProblem, before, after *settingProblems) bool {
	if slices.ContainsFunc(after.found, func(found settingProblem) bool {
		return found.Name == problem.Name && found.Class == problem.Class
	}) {
		return true
	}
	if !slices.ContainsFunc(after.found, func(found settingProblem) bool { return found.Name == problem.Name }) {
		return false
	}
	original := r1RefusedSupports(before, problem)
	for support := range r1RefusedSupports(after, problem) {
		if original[support] {
			return true
		}
	}
	return false
}

func r1RefusedSupports(problems *settingProblems, public settingProblem) map[r1Diagnostic]bool {
	supports := map[r1Diagnostic]bool{}
	for _, check := range problems.judgments.checks {
		if check.state == judgmentRefused && check.err != nil && check.name == public.Name {
			supports[r1JudgmentIdentity(check)] = true
		}
	}
	return supports
}

func TestConfigCompletenessDoesNotDemandRepairCreatedObligations(t *testing.T) {
	t.Parallel()
	base := r1Base(t)
	for _, tc := range []struct {
		name, problem, class string
		env                  map[string]string
		fix                  r1Fix
	}{
		{
			name: "broker token after setting the broker URL", problem: "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", class: "required",
			env: map[string]string{
				gitHubReadProfileSetting: comparisonTestProfile, gitHubReadRepositorySetting: comparisonTestRepo,
				gitHubReadServiceSetting: comparisonTestService,
			},
			fix: r1Fix{"DISPATCH_AGENT_SECRETS_URL", "https://secrets.example"},
		},
		{
			name: "unlisted model conflict after removing the list", problem: "DISPATCH_TEST_MODELS_AZURE_ENDPOINT", class: "conflict",
			env: r1Env(r1Hooks, map[string]string{
				testModelsSetting: "gm-1=azure,planted", "DISPATCH_TEST_MODELS_AZURE_ENDPOINT": r1ModelEndpoint,
			}),
			fix: r1Fix{testModelsSetting, r1Unset},
		},
		{
			name: "audience conflict after changing identity", problem: "DISPATCH_IAP_AUDIENCE", class: "conflict",
			env: r1Env(r1DevSignIn, map[string]string{
				"DISPATCH_IDENTITY": "iap", "DISPATCH_IAP_AUDIENCE": "/projects/123456789012/global/backendServices/9876543210",
			}),
			fix: r1Fix{"DISPATCH_IDENTITY", "cookie"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := r1Env(base, tc.env)
			before := r1ConfigJudged(env)
			after := r1ConfigJudged(r1Env(env, r1Set(tc.fix.name, tc.fix.value)))
			selected := slices.IndexFunc(before.found, func(problem settingProblem) bool { return problem.Name == tc.fix.name })
			if selected < 0 || !r1AcceptedFix(before.found[selected], tc.fix, after) {
				t.Fatalf("trial did not qualify as a repair\noriginal:\n%s\nfixed:\n%s", r1List(before.found), r1List(after.found))
			}
			index := slices.IndexFunc(after.found, func(problem settingProblem) bool {
				return problem.Name == tc.problem && problem.Class == tc.class
			})
			if index < 0 {
				t.Fatalf("repair did not create %s (%s):\n%s", tc.problem, tc.class, r1List(after.found))
			}
			diagnostic := r1ProblemIdentity(after.found[index])
			if r1Demanded(r1OriginalObligations(before), diagnostic) {
				t.Errorf("repair-created %s (%s) was demanded in the original configuration", tc.problem, tc.class)
			}
		})
	}
}

func TestConfigCompletenessKeepsGatedAndRawRefusingObligations(t *testing.T) {
	t.Parallel()
	const target = "DISPATCH_IAP_AUDIENCE"
	const gate = "DISPATCH_IDENTITY"
	for _, tc := range []struct {
		name                          string
		readOwn, rawRefusal, demanded bool
	}{
		{"a gate skipped the target", false, false, true},
		{"a gate stopped the judgment after it read its target", true, false, false},
		{"the raw refusal settled open", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			collect := func(value string) *settingProblems {
				env := envGetter(map[string]string{gate: value, target: "audience"})
				problems := &settingProblems{}
				problems.judge(env, gate, "invalid", func(env settingValues) error {
					if env.get(gate) == "bad" {
						return fmt.Errorf("invalid gate")
					}
					return nil
				})
				problems.judge(env, target, "conflict", func(env settingValues) error {
					if tc.readOwn {
						env.get(target)
					}
					if env.get(gate) == "bad" && !tc.rawRefusal {
						return nil
					}
					env.get(target)
					return fmt.Errorf("audience conflict")
				})
				problems.settle()
				return problems
			}
			before, after := collect("bad"), collect("good")
			r1CheckExpected(t, before.found, []string{gate + ": invalid"})
			r1CheckExpected(t, after.found, []string{target + ": conflict"})
			if before.judgments.checks[1].state != judgmentOpen {
				t.Fatal("original target did not settle open")
			}
			diagnostic := r1JudgmentIdentity(after.judgments.checks[1])
			if got := r1Demanded(r1OriginalObligations(before), diagnostic); got != tc.demanded {
				t.Errorf("original obligation demanded = %v; want %v", got, tc.demanded)
			}
		})
	}
}

func TestConfigCompletenessUsesRawRequirementCandidatesAndVerdicts(t *testing.T) {
	t.Parallel()
	const trigger = "DISPATCH_SIGNIN_DOMAIN"
	const missing = "DISPATCH_SIGNIN_CLIENT_SECRET"
	const outside = "DISPATCH_SIGNIN_ISSUER"
	for _, tc := range []struct {
		name                                          string
		enabler, triggerRefuses, rawRefusal, demanded bool
	}{
		{"open set member is a raw candidate", false, false, true, true},
		{"open enabler is a raw candidate", true, false, true, true},
		{"raw-refused member is not a candidate", false, true, true, false},
		{"raw-refused enabler is not a candidate", true, true, true, false},
		{"the particular raw requirement accepts", false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := envGetter(r1Set(trigger, "example.com"))
			problems := &settingProblems{}
			problems.judge(env, outside, "invalid", func(env settingValues) error {
				env.get(outside)
				return fmt.Errorf("invalid outside value")
			})
			problems.judge(env, trigger, "conflict", func(env settingValues) error {
				env.get(trigger)
				env.get(outside)
				if tc.triggerRefuses {
					return fmt.Errorf("raw trigger conflict")
				}
				return nil
			})
			members := []togetherMember{newTogetherMember(missing, false)}
			var enabled func(func(string) bool) bool
			if tc.enabler {
				enabled = func(accepted func(string) bool) bool { return accepted(trigger) }
			} else {
				members = append(members, newTogetherMember(trigger, true))
			}
			group := problems.setTogether(members, enabled, func([]string) error {
				if tc.rawRefusal {
					return fmt.Errorf("missing client secret")
				}
				return nil
			})
			problems.settle()
			if problems.judgments.state(trigger) != judgmentOpen {
				t.Fatal("fixture trigger did not settle open")
			}
			diagnostic := r1Diagnostic{registration: group.registration, name: missing, class: "required"}
			if got := r1Demanded(r1OriginalObligations(problems), diagnostic); got != tc.demanded {
				t.Errorf("raw requirement demanded = %v; want %v", got, tc.demanded)
			}
		})
	}
}

func TestConfigSoundnessKeepsHiddenSameNameObligation(t *testing.T) {
	t.Parallel()
	const prefix = "DISPATCH_REWRITE_DEFINE_MODEL_"
	env := r1Env(r1Base(t), r1Hooks, r1ModelGroup(prefix), r1Set(prefix+"KIND", r1Unset), r1Set("DISPATCH_TEST_MODEL_URL", r1StandIn))
	before := r1ConfigJudged(env)
	after := r1ConfigJudged(r1Env(env, r1Set(prefix+"KIND", "azure")))
	index := slices.IndexFunc(before.found, func(problem settingProblem) bool {
		return problem.Name == prefix+"ENDPOINT" && problem.Class == "conflict"
	})
	if index < 0 || !slices.ContainsFunc(after.found, func(problem settingProblem) bool {
		return problem.Name == prefix+"ENDPOINT" && problem.Class == "invalid"
	}) {
		t.Fatalf("endpoint did not change displayed class\noriginal:\n%s\nfixed:\n%s", r1List(before.found), r1List(after.found))
	}
	problem := before.found[index]
	if !r1ObligationSurvives(problem, before, after) {
		t.Error("the still-refused conflict hidden by endpoint syntax did not survive")
	}
	withoutName := *after
	withoutName.found = slices.DeleteFunc(slices.Clone(after.found), func(found settingProblem) bool {
		return found.Name == problem.Name
	})
	if r1ObligationSurvives(problem, before, &withoutName) {
		t.Error("an unreported setting passed soundness")
	}
	for _, field := range []string{"origin", "occurrence", "name", "class", "trigger"} {
		t.Run(field, func(t *testing.T) {
			different := *after
			different.judgments = newSettingJudgments(after.judgments.lookup)
			different.judgments.checks = slices.Clone(after.judgments.checks)
			for index := range different.judgments.checks {
				check := &different.judgments.checks[index]
				if check.name != problem.Name || check.class != problem.Class {
					continue
				}
				switch field {
				case "origin":
					check.origin++
				case "occurrence":
					check.occurrence++
				case "name":
					check.name = prefix + "DEPLOYMENT"
				case "class":
					check.class = "required"
				case "trigger":
					check.trigger = "another trigger"
				}
			}
			if r1ObligationSurvives(problem, before, &different) {
				t.Error("a different obligation inherited the hidden conflict's survival")
			}
		})
	}
	t.Run("a requirement keeps its identity when its support changes", func(t *testing.T) {
		original := r1Env(r1Base(t), r1Set("DISPATCH_SIGNIN_DOMAIN", "example.com"))
		before := r1ConfigJudged(original)
		after := r1ConfigJudged(r1Env(original, r1Set("DISPATCH_SIGNIN_CLIENT_ID", "dispatch-client")))
		for _, name := range []string{"DISPATCH_SIGNIN_CLIENT_SECRET", "DISPATCH_SIGNIN_ISSUER"} {
			first := slices.IndexFunc(before.found, func(problem settingProblem) bool { return problem.Name == name && problem.Class == "required" })
			second := slices.IndexFunc(after.found, func(problem settingProblem) bool { return problem.Name == name && problem.Class == "required" })
			if first < 0 || second < 0 {
				t.Fatalf("missing continuing requirement for %s\noriginal:\n%s\nfixed:\n%s", name, r1List(before.found), r1List(after.found))
			}
			if before.found[first].trigger == after.found[second].trigger {
				t.Fatalf("%s did not change its supporting trigger", name)
			}
			if r1ProblemIdentity(before.found[first]) != r1ProblemIdentity(after.found[second]) {
				t.Errorf("%s changed stable requirement identity with its supporting trigger", name)
			}
		}
	})
	t.Run("either filing order keeps a requirement supported by another group", func(t *testing.T) {
		const first = "DISPATCH_SIGNIN_CLIENT_ID"
		const second = "DISPATCH_SIGNIN_CLIENT_SECRET"
		const missing = "DISPATCH_SIGNIN_ISSUER"
		for _, reverse := range []bool{false, true} {
			removed := first
			if reverse {
				removed = second
			}
			collect := func(unset string) *settingProblems {
				values := map[string]string{first: "set", second: "set"}
				delete(values, unset)
				env := envGetter(values)
				problems := &settingProblems{}
				problems.ensure(env)
				register := []func(){
					func() {
						problems.setTogether([]togetherMember{newTogetherMember(missing, false)}, func(func(string) bool) bool {
							return env.get(first) != ""
						}, func([]string) error { return fmt.Errorf("first group needs issuer") })
					},
					func() {
						problems.setTogether([]togetherMember{newTogetherMember(missing, false)}, func(func(string) bool) bool {
							return env.get(second) != ""
						}, func([]string) error { return fmt.Errorf("second group needs issuer") })
					},
				}
				if reverse {
					slices.Reverse(register)
				}
				for _, add := range register {
					add()
				}
				problems.settle()
				return problems
			}
			before, after := collect(""), collect(removed)
			r1CheckExpected(t, before.found, []string{missing + ": required"})
			r1CheckExpected(t, after.found, []string{missing + ": required"})
			if len(before.found) != 1 || len(after.found) != 1 {
				t.Fatal("missing shared requirement")
			}
			if r1DiagnosticPresent(before.found[0], after) {
				t.Fatalf("reverse=%v: the first-filed group's obligation did not disappear", reverse)
			}
			if !r1ObligationSurvives(before.found[0], before, after) {
				t.Errorf("reverse=%v: the other group's public requirement failed soundness", reverse)
			}
		}
	})
	t.Run("a masked public class survives through any original support of its name", func(t *testing.T) {
		const domain = "DISPATCH_SIGNIN_DOMAIN"
		const first = "DISPATCH_SIGNIN_GROUP"
		const second = "DISPATCH_SIGNIN_ISSUER"
		const late = "DISPATCH_SIGNIN_CLIENT_ID"
		collect := func(reverse bool, values map[string]string) *settingProblems {
			env := envGetter(values)
			problems := &settingProblems{}
			supports := []func(){
				func() {
					problems.judge(env, domain, "conflict", func(env settingValues) error {
						if env.get(domain) != "" && env.get(first) != "" {
							return fmt.Errorf("the first support refuses")
						}
						return nil
					})
				},
				func() {
					problems.judge(env, domain, "conflict", func(env settingValues) error {
						if env.get(domain) != "" && env.get(second) != "" {
							return fmt.Errorf("the second support refuses")
						}
						return nil
					})
				},
			}
			if reverse {
				slices.Reverse(supports)
			}
			for _, add := range supports {
				add()
			}
			problems.judge(env, domain, "conflict", func(env settingValues) error {
				if env.get(late) != "" {
					return fmt.Errorf("a judgment the original configuration accepted refuses")
				}
				return nil
			})
			problems.judge(env, domain, "invalid", func(env settingValues) error {
				if env.get(domain) == "bad" {
					return fmt.Errorf("invalid domain")
				}
				return nil
			})
			problems.settle()
			return problems
		}
		supported := map[string]string{domain: "example.com", first: "set", second: "set"}
		for _, tc := range []struct {
			name            string
			before, after   map[string]string
			original, fixed string
			survives        bool
		}{
			{"the first support still refuses", supported, map[string]string{domain: "bad", first: "set"}, "conflict", "invalid", true},
			{"the second support still refuses", supported, map[string]string{domain: "bad", second: "set"}, "conflict", "invalid", true},
			{"no original support still refuses", supported, map[string]string{domain: "bad", late: "set"}, "conflict", "invalid", false},
			{"the public class survives under a support the original configuration accepted", supported, map[string]string{domain: "example.com", late: "set"}, "conflict", "conflict", true},
			{
				"an original support the public class hid still refuses",
				map[string]string{domain: "bad", first: "set"}, map[string]string{domain: "example.com", first: "set"}, "invalid", "conflict", true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, reverse := range []bool{false, true} {
					before, after := collect(reverse, tc.before), collect(reverse, tc.after)
					r1CheckExpected(t, before.found, []string{domain + ": " + tc.original})
					r1CheckExpected(t, after.found, []string{domain + ": " + tc.fixed})
					if len(before.found) != 1 {
						t.Fatalf("reverse=%v: missing the original public problem", reverse)
					}
					problem := before.found[0]
					if tc.original == "conflict" && r1ProblemIdentity(problem) != r1JudgmentIdentity(before.judgments.checks[0]) {
						t.Fatalf("reverse=%v: the public conflict does not name its first-filed support", reverse)
					}
					if got := r1ObligationSurvives(problem, before, after); got != tc.survives {
						t.Errorf("reverse=%v: soundness = %v; want %v", reverse, got, tc.survives)
					}
				}
			})
		}
	})
}

func TestConfigProofKeepsEachRegistrationAtOneCallSiteApart(t *testing.T) {
	t.Parallel()
	const domain = "DISPATCH_SIGNIN_DOMAIN"
	const first = "DISPATCH_SIGNIN_GROUP"
	const second = "DISPATCH_SIGNIN_ISSUER"
	t.Run("judgments", func(t *testing.T) {
		collect := func(values map[string]string) *settingProblems {
			env := envGetter(values)
			problems := &settingProblems{}
			for _, other := range []string{first, second} {
				problems.judge(env, domain, "conflict", func(env settingValues) error {
					if env.get(domain) != "" && env.get(other) != "" {
						return fmt.Errorf("the domain conflicts with %s", other)
					}
					return nil
				})
			}
			problems.judge(env, domain, "invalid", func(env settingValues) error {
				if env.get(domain) == "bad" {
					return fmt.Errorf("invalid domain")
				}
				return nil
			})
			problems.settle()
			return problems
		}
		before := collect(map[string]string{domain: "example.com", first: "set"})
		r1CheckExpected(t, before.found, []string{domain + ": conflict"})
		if len(before.found) != 1 {
			t.Fatal("missing the original conflict")
		}
		if r1JudgmentIdentity(before.judgments.checks[0]) == r1JudgmentIdentity(before.judgments.checks[1]) {
			t.Error("two registrations at one call site share an identity")
		}
		for _, tc := range []struct {
			name     string
			after    map[string]string
			survives bool
		}{
			{"the original registration still refuses", map[string]string{domain: "bad", first: "set"}, true},
			{"only the other registration refuses", map[string]string{domain: "bad", second: "set"}, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				after := collect(tc.after)
				r1CheckExpected(t, after.found, []string{domain + ": invalid"})
				for _, index := range []int{0, 1} {
					if r1JudgmentIdentity(before.judgments.checks[index]) != r1JudgmentIdentity(after.judgments.checks[index]) {
						t.Errorf("registration %d has another identity in another environment", index)
					}
				}
				if got := r1ObligationSurvives(before.found[0], before, after); got != tc.survives {
					t.Errorf("soundness = %v; want %v", got, tc.survives)
				}
			})
		}
	})
	t.Run("groups", func(t *testing.T) {
		env := envGetter(nil)
		problems := &settingProblems{}
		problems.ensure(env)
		var groups []*togetherGroup
		for _, enabled := range []bool{true, false} {
			groups = append(groups, problems.setTogether([]togetherMember{newTogetherMember(second, false)},
				func(func(string) bool) bool { return enabled },
				func([]string) error { return fmt.Errorf("missing issuer") }))
		}
		problems.settle()
		r1CheckExpected(t, problems.found, []string{second + ": required"})
		obligations := r1OriginalObligations(problems)
		for index, group := range groups {
			diagnostic := r1Diagnostic{registration: group.registration, name: second, class: "required"}
			if got, want := r1Demanded(obligations, diagnostic), index == 0; got != want {
				t.Errorf("group %d's requirement demanded = %v; want %v", index, got, want)
			}
		}
	})
}

type r1ConflictGraph struct {
	checks     []settingJudgment
	components []int
}

func r1ConflictCycles(problems *settingProblems) r1ConflictGraph {
	checks := problems.judgments.checks
	graph := r1ConflictGraph{checks: checks, components: make([]int, len(checks))}
	byName := map[string][]int{}
	indices, low := make([]int, len(checks)), make([]int, len(checks))
	onStack := make([]bool, len(checks))
	for index, check := range checks {
		indices[index], graph.components[index] = -1, -1
		if check.class == "conflict" && check.state == judgmentRefused && check.err != nil {
			byName[check.name] = append(byName[check.name], index)
		}
	}
	var stack []int
	next, componentID := 0, 0
	var visit func(int)
	visit = func(index int) {
		indices[index], low[index] = next, next
		next++
		stack = append(stack, index)
		onStack[index] = true
		for _, name := range checks[index].reads {
			if name == checks[index].name {
				continue
			}
			for _, dependency := range byName[name] {
				if indices[dependency] < 0 {
					visit(dependency)
					low[index] = min(low[index], low[dependency])
				} else if onStack[dependency] {
					low[index] = min(low[index], indices[dependency])
				}
			}
		}
		if low[index] != indices[index] {
			return
		}
		var component []int
		for {
			member := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[member] = false
			component = append(component, member)
			if member == index {
				break
			}
		}
		if len(component) > 1 {
			for _, member := range component {
				graph.components[member] = componentID
			}
			componentID++
		}
	}
	for index, check := range checks {
		if check.class == "conflict" && check.state == judgmentRefused && check.err != nil && indices[index] < 0 {
			visit(index)
		}
	}
	return graph
}

func r1SameCycle(graph r1ConflictGraph, problem settingProblem, repaired string, after *settingProblems) bool {
	if problem.Class != "conflict" {
		return false
	}
	for index, check := range graph.checks {
		component := graph.components[index]
		if component < 0 || r1JudgmentIdentity(check) != r1ProblemIdentity(problem) {
			continue
		}
		for target, candidate := range graph.checks {
			if candidate.name != repaired || graph.components[target] != component {
				continue
			}
			if !slices.ContainsFunc(after.judgments.checks, func(current settingJudgment) bool {
				return current.state == judgmentRefused && current.err != nil &&
					r1JudgmentIdentity(current) == r1JudgmentIdentity(candidate)
			}) {
				return true
			}
		}
	}
	return false
}

func TestConfigConflictProofKeepsHiddenPairSeparateFromReportedIssuer(t *testing.T) {
	t.Parallel()
	const domain = "DISPATCH_SIGNIN_DOMAIN"
	const group = "DISPATCH_SIGNIN_GROUP"
	const issuer = "DISPATCH_SIGNIN_ISSUER"
	collect := func(domainValue, groupValue string) *settingProblems {
		env := envGetter(map[string]string{domain: domainValue, group: groupValue, issuer: "https://issuer.example"})
		problems := &settingProblems{}
		problems.judge(env, domain, "conflict", func(env settingValues) error {
			value := env.get(domain)
			source, _ := env.fact(issuer, nil)
			if value != "" && source != googleIssuer {
				return fmt.Errorf("domain conflicts with issuer")
			}
			return nil
		})
		problems.judge(env, group, "conflict", func(env settingValues) error {
			value := env.get(group)
			source, _ := env.fact(domain, nil)
			if value != "" && source != "" {
				return fmt.Errorf("group conflicts with domain")
			}
			return nil
		})
		problems.judge(env, domain, "conflict", func(env settingValues) error {
			value := env.get(domain)
			source, _ := env.fact(group, nil)
			if value != "" && source != "" {
				return fmt.Errorf("domain conflicts with group")
			}
			return nil
		})
		problems.settle()
		return problems
	}
	before := collect("example.com", "admins")
	r1CheckExpected(t, before.found, []string{domain + ": conflict", group + ": conflict"})
	if len(before.found) != 2 || r1ProblemIdentity(before.found[0]) != r1JudgmentIdentity(before.judgments.checks[0]) {
		t.Fatal("the report did not keep the domain issuer judgment filed before the pair")
	}
	cycles := r1ConflictCycles(before)
	withoutDomain, withoutGroup := collect("", "admins"), collect("example.com", "")
	r1CheckExpected(t, withoutDomain.found, []string{})
	r1CheckExpected(t, withoutGroup.found, []string{domain + ": conflict"})
	if !r1AcceptedFix(before.found[0], r1Fix{domain, r1Unset}, withoutDomain) ||
		!r1AcceptedFix(before.found[1], r1Fix{group, r1Unset}, withoutGroup) {
		t.Fatal("removing either side did not qualify as its diagnostic's repair")
	}
	if !r1SameCycle(cycles, before.found[1], domain, withoutDomain) {
		t.Error("the hidden domain pair judgment supplied no exemption for the group pair")
	}
	if r1SameCycle(cycles, before.found[0], group, withoutGroup) {
		t.Error("the independent domain issuer judgment inherited the hidden pair's exemption")
	}
	if r1SameCycle(cycles, before.found[1], domain, before) {
		t.Error("a target judgment that remains refused supplied an exemption")
	}
	for _, field := range []string{"origin", "occurrence", "name", "class", "trigger"} {
		t.Run(field, func(t *testing.T) {
			problem := before.found[1]
			switch field {
			case "origin":
				problem.origin++
			case "occurrence":
				problem.occurrence++
			case "name":
				problem.Name = issuer
			case "class":
				problem.Class = "invalid"
			case "trigger":
				problem.trigger = "another trigger"
			}
			if r1SameCycle(cycles, problem, domain, withoutDomain) {
				t.Error("a different originating diagnostic inherited the pair's exemption")
			}
		})
	}
	for _, check := range before.judgments.checks {
		if slices.ContainsFunc(check.dependencies, func(name string) bool { return name != check.name }) {
			t.Errorf("%s records semantic dependencies %v from fact-only influence", check.name, check.dependencies)
		}
	}
}

func TestConfigConflictProofRejectsOneWayReaders(t *testing.T) {
	t.Parallel()
	const domain = "DISPATCH_SIGNIN_DOMAIN"
	const group = "DISPATCH_SIGNIN_GROUP"
	const issuer = "DISPATCH_SIGNIN_ISSUER"
	collect := func(value string) *settingProblems {
		env := envGetter(r1Set(domain, value))
		problems := &settingProblems{}
		problems.judge(env, domain, "conflict", func(env settingValues) error {
			if env.get(domain) != "" {
				return fmt.Errorf("domain conflict")
			}
			return nil
		})
		for _, name := range []string{group, issuer} {
			problems.judge(env, name, "conflict", func(env settingValues) error {
				if source, _ := env.fact(domain, nil); source != "" {
					return fmt.Errorf("reader conflict")
				}
				return nil
			})
		}
		problems.settle()
		return problems
	}
	before, after := collect("example.com"), collect("")
	r1CheckExpected(t, before.found, []string{domain + ": conflict", group + ": conflict", issuer + ": conflict"})
	r1CheckExpected(t, after.found, []string{})
	cycles := r1ConflictCycles(before)
	for _, problem := range before.found {
		if r1SameCycle(cycles, problem, domain, after) {
			t.Errorf("%s received an exemption from one-way or self-target reads", problem.Name)
		}
		if r1SameCycle(cycles, problem, group, after) {
			t.Errorf("%s received an exemption from a shared source", problem.Name)
		}
	}
}

func TestConfigConflictProofFindsDirectedThreeSettingCycle(t *testing.T) {
	t.Parallel()
	names := []string{"DISPATCH_SIGNIN_DOMAIN", "DISPATCH_SIGNIN_GROUP", "DISPATCH_SIGNIN_ISSUER"}
	collect := func(unset string) *settingProblems {
		values := map[string]string{}
		for _, name := range names {
			if name != unset {
				values[name] = "set"
			}
		}
		env := envGetter(values)
		problems := &settingProblems{}
		for i, name := range names {
			next := names[(i+1)%len(names)]
			problems.judge(env, name, "conflict", func(env settingValues) error {
				value := env.get(name)
				source, _ := env.fact(next, nil)
				if value != "" && source != "" {
					return fmt.Errorf("directed conflict")
				}
				return nil
			})
		}
		problems.settle()
		return problems
	}
	before := collect("")
	r1CheckExpected(t, before.found, []string{
		"DISPATCH_SIGNIN_DOMAIN: conflict", "DISPATCH_SIGNIN_GROUP: conflict", "DISPATCH_SIGNIN_ISSUER: conflict",
	})
	cycles := r1ConflictCycles(before)
	for _, target := range before.found {
		after := collect(target.Name)
		if !r1AcceptedFix(target, r1Fix{target.Name, r1Unset}, after) {
			t.Fatalf("removing %s did not qualify as its diagnostic's repair", target.Name)
		}
		for _, problem := range before.found {
			if problem.Name != target.Name && !r1SameCycle(cycles, problem, target.Name, after) {
				t.Errorf("%s did not share the directed cycle with %s", problem.Name, target.Name)
			}
		}
	}
}

func TestConfigConflictProofAllowsAsymmetricRepairsOfRecordedCycle(t *testing.T) {
	t.Parallel()
	const domain = "DISPATCH_SIGNIN_DOMAIN"
	const group = "DISPATCH_SIGNIN_GROUP"
	collect := func(groupValue, domainValue string) *settingProblems {
		env := envGetter(map[string]string{group: groupValue, domain: domainValue})
		problems := &settingProblems{}
		problems.judge(env, group, "conflict", func(env settingValues) error {
			value, _ := strconv.Atoi(env.get(group))
			source, _ := env.fact(domain, nil)
			other, _ := strconv.Atoi(source)
			if value < other {
				return fmt.Errorf("group is below domain")
			}
			return nil
		})
		problems.judge(env, domain, "conflict", func(env settingValues) error {
			value, _ := strconv.Atoi(env.get(domain))
			source, _ := env.fact(group, nil)
			other, _ := strconv.Atoi(source)
			if value+other != 6 {
				return fmt.Errorf("group and domain do not total six")
			}
			return nil
		})
		problems.settle()
		return problems
	}
	before := collect("1", "3")
	r1CheckExpected(t, before.found, []string{domain + ": conflict", group + ": conflict"})
	if len(before.found) != 2 {
		t.Fatal("missing original conflict pair")
	}
	domainRepair, groupRepair := collect("1", "5"), collect("3", "3")
	r1CheckExpected(t, domainRepair.found, []string{group + ": conflict"})
	r1CheckExpected(t, groupRepair.found, []string{})
	if !r1AcceptedFix(before.found[0], r1Fix{domain, "5"}, domainRepair) ||
		!r1AcceptedFix(before.found[1], r1Fix{group, "3"}, groupRepair) {
		t.Fatal("the asymmetric trials did not qualify as repairs")
	}
	if !r1SameCycle(r1ConflictCycles(before), before.found[0], group, groupRepair) {
		t.Error("asymmetric repair effects erased a recorded cycle's exemption")
	}
}

func TestConfigConflictProofRejectsUnrecordedMutualReads(t *testing.T) {
	t.Parallel()
	const domain = "DISPATCH_SIGNIN_DOMAIN"
	const group = "DISPATCH_SIGNIN_GROUP"
	for _, recordOwn := range []bool{false, true} {
		t.Run(fmt.Sprintf("record own reads=%v", recordOwn), func(t *testing.T) {
			collect := func(unset string) *settingProblems {
				values := map[string]string{domain: "example.com", group: "admins"}
				delete(values, unset)
				env := envGetter(values)
				capturedDomain, capturedGroup := env.get(domain), env.get(group)
				problems := &settingProblems{}
				for _, name := range []string{domain, group} {
					problems.judge(env, name, "conflict", func(env settingValues) error {
						if recordOwn {
							env.get(name)
						}
						if capturedDomain != "" && capturedGroup != "" {
							return fmt.Errorf("captured conflict")
						}
						return nil
					})
				}
				problems.settle()
				return problems
			}
			before := collect("")
			r1CheckExpected(t, before.found, []string{domain + ": conflict", group + ": conflict"})
			cycles := r1ConflictCycles(before)
			for _, target := range before.found {
				after := collect(target.Name)
				r1CheckExpected(t, after.found, []string{})
				if !r1AcceptedFix(target, r1Fix{target.Name, r1Unset}, after) {
					t.Fatalf("removing %s did not qualify as its diagnostic's repair", target.Name)
				}
				for _, problem := range before.found {
					if r1SameCycle(cycles, problem, target.Name, after) {
						t.Errorf("%s received an exemption from unrecorded mutual influence", problem.Name)
					}
				}
			}
		})
	}
}

func r1CheckJudgments(t *testing.T, problems *settingProblems) {
	t.Helper()
	declared := map[string]bool{"HOME": true}
	for _, row := range settings() {
		declared[row.Name] = true
		if row.File {
			declared[row.fileVariable()] = true
		}
	}
	var hasCause func(string, map[string]bool) bool
	hasCause = func(name string, seen map[string]bool) bool {
		if seen[name] {
			return false
		}
		seen[name] = true
		if problems.judgments.state(name) == judgmentRefused {
			return slices.ContainsFunc(problems.found, func(problem settingProblem) bool { return problem.Name == name })
		}
		for _, check := range problems.judgments.checks {
			if check.name == name && check.state == judgmentOpen {
				for _, read := range check.reads {
					if read != name && hasCause(read, seen) {
						return true
					}
				}
			}
		}
		return false
	}
	for _, check := range problems.judgments.checks {
		for _, read := range check.reads {
			if !declared[read] {
				t.Errorf("%s judgment reads undeclared setting %s", check.name, read)
			}
		}
		switch check.state {
		case judgmentAccepted:
		case judgmentRefused:
			if check.err == nil || !slices.ContainsFunc(problems.found, func(problem settingProblem) bool { return problem.Name == check.name }) {
				t.Errorf("refused judgment %s (%s) has no named refusal", check.name, check.class)
			}
		case judgmentOpen:
			cause := false
			for _, read := range check.reads {
				if read != check.name && hasCause(read, map[string]bool{}) {
					cause = true
					break
				}
			}
			if !cause {
				t.Errorf("open judgment %s (%s) has no recorded path to a named refusal; reads %v", check.name, check.class, check.reads)
			}
		default:
			t.Errorf("%s (%s) remains unsettled", check.name, check.class)
		}
	}
}

var r1Choices = map[string][]string{
	"DISPATCH_DEV_SIGNIN":                {"1"},
	"DISPATCH_DEV_EMBEDDER":              {"1"},
	"DISPATCH_TEST_HOOKS":                {"1"},
	"ENVOY_ALLOW_REMOTE_NATS":            {"1", "0"},
	"DISPATCH_NATS_DISABLED":             {"1"},
	"DISPATCH_IDENTITY_HEADER_TRUSTED":   {"1"},
	"DISPATCH_EMBEDDER":                  {"bedrock", "azure"},
	"DISPATCH_IDENTITY":                  {"cookie", "iap", "header:" + identity.UserHeader},
	"DISPATCH_REWRITE_DEFINE_MODEL_KIND": {"azure", "anthropic"},
	"DISPATCH_COMMAND_BAR_MODEL_KIND":    {"anthropic"},
	"DISPATCH_REVIEWER_RULES":            ruleSetNames(reviewer.AllRuleSets...),
	"DISPATCH_MERGE_BOT_MODES":           {"acme/widgets=off", "acme/widgets=print", "acme/widgets=stage", "acme/widgets=drain", "acme/widgets=land"},
	"DISPATCH_MIGRATE_STEP":              {"off", "on"},
	"DISPATCH_CLOSE_PULL_REQUESTS":       {"on"},
	"DISPATCH_ISSUE_CREATE_SCOPE":        {"off", "on"},
	"DISPATCH_SEARCH_FILL":               {"off", "on"},
	"DISPATCH_TEXT_TREE_FILL":            {"off", "on"},
	"DISPATCH_TEST_DELIVERY_COMMIT":      {"hold", "rollback"},
}

var r1URLs = map[string][2]string{
	"DISPATCH_SIGNIN_ISSUER":                  {"http://127.0.0.1:8443/pool", "https://issuer.example/pool"},
	"DISPATCH_OIDC_ISSUER":                    {"http://127.0.0.1:8443", "https://oidc.example"},
	"DISPATCH_GITHUB_API_BASE":                {"http://127.0.0.1:9022", "https://api.github.com"},
	"DISPATCH_AGENT_SECRETS_URL":              {"http://127.0.0.1:8787", "https://secrets.example"},
	"ENVOY_URL":                               {"http://127.0.0.1:9020", "https://envoy.example"},
	"DISPATCH_SERVER_URL":                     {devSignInOrigin, "https://dispatch.example"},
	"DISPATCH_MERGE_WINDOW_WORKER_URL":        {"http://127.0.0.1:8780", "http://merge-window.example:8780"},
	"DISPATCH_BROKER_URL":                     {"http://127.0.0.1:8787", "https://secrets.internal.example"},
	"DISPATCH_BROKER_PROXY_URL":               {"http://127.0.0.1:3128", "http://secrets.internal.example:3128"},
	"DISPATCH_CLICKHOUSE_URL":                 {"http://127.0.0.1:8123", "https://clickhouse.example"},
	"DISPATCH_DECISION_MODEL_ENDPOINT":        {"https://127.0.0.1:8443", "https://decide.example"},
	"DISPATCH_AZURE_EMBED_ENDPOINT":           {"https://127.0.0.1:8443/models", "https://embed.example/models"},
	"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT":  {"https://127.0.0.1:4000", r1ModelEndpoint},
	"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT":     {"https://127.0.0.1:4000", r1ModelEndpoint},
	"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":     {"https://127.0.0.1:4000", r1ModelEndpoint},
	"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": {"https://127.0.0.1:4000", r1ModelEndpoint},
	"DISPATCH_TEST_MODEL_URL":                 {r1StandIn, "https://stand-in.example"},
	"DISPATCH_GITHUB_WEB_ORIGIN":              {"http://127.0.0.1:8080", "https://github.com"},
	"DISPATCH_GITHUB_LINK_CALLBACK_URL":       {"http://127.0.0.1:8080/auth/github/callback", "https://dispatch.example/auth/github/callback"},
	"DISPATCH_TEST_BROKER_IAM_URL":            {"http://127.0.0.1:8777", "https://iam.example"},
	"NATS_URLS":                               {"nats://127.0.0.1:4222", "nats://nats.example:4222"},
}

type r1Fix struct {
	name, value string
}

func r1Fixes(t *testing.T, name string, accepted map[string][]string) []r1Fix {
	t.Helper()
	var fixes []r1Fix
	for _, alternative := range strings.Split(name, " or ") {
		values, ok := accepted[alternative]
		if !ok || len(values) == 0 {
			t.Fatalf("%s has no accepted-value fix in the table", alternative)
		}
		values = append([]string{r1Unset}, values...)
		values = append(values, r1Choices[alternative]...)
		if urls, ok := r1URLs[alternative]; ok {
			values = append(values, urls[:]...)
		}
		seen := map[string]bool{}
		for _, value := range values {
			if !seen[value] {
				seen[value] = true
				fixes = append(fixes, r1Fix{alternative, value})
			}
		}
	}
	return fixes
}

func r1FixText(name, fix string) string {
	if fix == r1Unset {
		return name + " is unset"
	}
	return name + "=" + fix
}

func r1List(problems []settingProblem) string {
	var lines []string
	for _, problem := range problems {
		lines = append(lines, "  "+problem.Name+": "+problem.Class)
	}
	if len(lines) == 0 {
		return "  nothing"
	}
	return strings.Join(lines, "\n")
}

func r1EnvList(env map[string]string) string {
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(env)) {
		lines = append(lines, fmt.Sprintf("  %s=%q", name, env[name]))
	}
	return strings.Join(lines, "\n")
}

type r1Refusal struct {
	by  string
	env map[string]string
}

type r1Setting struct {
	name    string
	set     map[string]string
	refused []r1Refusal
}

type r1Group struct {
	name      string
	beside    map[string]string
	whole     map[string]string
	members   []r1Setting
	governing []r1Setting
}

type r1Case struct {
	name   string
	env    map[string]string
	want   []string
	binary bool
	// reader names the judgment a generated case is meant to reach, and intents
	// what each generation of the case asked of its environment.
	reader  string
	intents []r1Intent
}

// r1Intent is what one generation of a case asks of its environment: members
// are the group the reader reads there, states each member's requested value,
// r1Unset for an unset one, and production the production group the member
// states register without the reader's fixture, which the fixture must leave
// registered, nil where the case asserts none.
type r1Intent struct {
	members    []string
	states     map[string]string
	production *r1Production
}

// r1Production names a production group by the call that registers it and the
// members it had where the case was generated; the members a registration
// holds can change with its members' values.
type r1Production struct {
	origin uintptr
	names  []string
}

func r1CheckExpected(t *testing.T, found []settingProblem, want []string) {
	t.Helper()
	got := make([]string, 0, len(found))
	for _, problem := range found {
		got = append(got, problem.Name+": "+problem.Class)
	}
	if !slices.Equal(got, want) {
		t.Errorf("config check report = %q; want exactly %q", got, want)
	}
}

func r1Generated(groups []r1Group) []r1Case {
	var cases []r1Case
	for _, group := range groups {
		states := []r1Refusal{{}}
		for _, governing := range group.governing {
			absent := map[string]string{}
			if _, single := governing.set[governing.name]; single {
				absent[governing.name] = r1Unset
			} else {
				for name := range governing.set {
					absent[name] = r1Unset
				}
			}
			states = append(states,
				r1Refusal{governing.name + " absent", absent},
				r1Refusal{governing.name + " set", governing.set})
			for _, refusal := range governing.refused {
				states = append(states, r1Refusal{governing.name + " refused by " + refusal.by, refusal.env})
			}
		}
		for _, state := range states {
			name := func(what string) string {
				if state.by == "" {
					return group.name + ": " + what
				}
				return group.name + ": " + state.by + ", " + what
			}
			if state.by != "" {
				cases = append(cases, r1Case{name: group.name + ": " + state.by, env: r1Env(group.beside, state.env)})
			}
			for _, member := range group.members {
				ways := append([]r1Refusal{{"alone", member.set}}, member.refused...)
				for _, way := range ways {
					if r1Overrides(state.env, way.env) {
						continue
					}
					what := member.name + " " + way.by
					if way.by != "alone" {
						what = member.name + " refused by " + way.by
					}
					cases = append(cases, r1Case{name: name(what), env: r1Env(group.beside, state.env, way.env)})
				}
			}
		}
	}
	return cases
}

type r1Way struct {
	name string
	r1Refusal
}

// r1GroupReads gives, for each set-together group that a judgment reads, every
// combination of its members' states: unset, valid, and invalid where the member
// has an own-value refusal, from the authored table, else valid from the fix
// table. The members are the production group's, with the authored group's.
// Each combination stands beside the group's surrounding settings, and beside
// each value of an outside reader's own setting under which that reader reads
// the group: with the settings that enable the read (the surroundings, and the
// test hooks where the read needs them), and with the hooks alone. It fails a
// production group that no combination of its members registers.
func r1GroupReads(t *testing.T, base map[string]string, groups []r1Group, accepted map[string][]string) (cases []r1Case) {
	t.Helper()
	var ways []r1Way
	valid, invalid := map[string]map[string]string{}, map[string]map[string]string{}
	for _, group := range groups {
		for _, setting := range append(slices.Clone(group.members), group.governing...) {
			ways = append(ways, r1Way{setting.name, r1Refusal{"set", setting.set}})
			for _, refusal := range setting.refused {
				ways = append(ways, r1Way{setting.name, refusal})
			}
			if _, own := setting.set[setting.name]; own && valid[setting.name] == nil {
				valid[setting.name] = setting.set
			}
			if index := slices.IndexFunc(setting.refused, func(refusal r1Refusal) bool { return refusal.by == "its own value" }); index >= 0 && invalid[setting.name] == nil {
				invalid[setting.name] = setting.refused[index].env
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(accepted)) {
		for _, value := range accepted[name] {
			ways = append(ways, r1Way{name, r1Refusal{value, r1Set(name, value)}})
		}
		if valid[name] == nil && len(accepted[name]) > 0 {
			valid[name] = r1Set(name, accepted[name][0])
		}
	}
	type memberStates struct {
		by        string
		env       map[string]string
		requested map[string]string
	}
	combine := func(members []string) []memberStates {
		own := func(member string, env map[string]string) map[string]string {
			kept := map[string]string{}
			for name, value := range env {
				if name == member || !slices.Contains(members, name) {
					kept[name] = value
				}
			}
			return kept
		}
		combinations := []memberStates{{"", map[string]string{}, map[string]string{}}}
		for _, member := range members {
			states := []r1Refusal{{member + " unset", r1Set(member, r1Unset)}}
			if valid[member] != nil {
				states = append(states, r1Refusal{member + " valid", own(member, valid[member])})
			}
			if invalid[member] != nil {
				states = append(states, r1Refusal{member + " invalid", own(member, invalid[member])})
			}
			var next []memberStates
			for _, combination := range combinations {
				for _, state := range states {
					merged := maps.Clone(combination.env)
					maps.Copy(merged, state.env)
					requested := maps.Clone(combination.requested)
					requested[member] = state.env[member]
					next = append(next, memberStates{strings.TrimPrefix(combination.by+", "+state.by, ", "), merged, requested})
				}
			}
			combinations = next
		}
		return combinations
	}
	seen := map[string]int{}
	add := func(tc r1Case, intent r1Intent) {
		key := r1EnvList(tc.env) + "\x00" + tc.reader
		if index, held := seen[key]; held {
			cases[index].intents = append(cases[index].intents, intent)
			return
		}
		seen[key] = len(cases)
		tc.intents = []r1Intent{intent}
		cases = append(cases, tc)
	}
	for _, group := range groups {
		for _, gate := range []map[string]string{{}, r1Hooks} {
			context := r1Env(group.beside, gate)
			whole := r1Env(base, context, group.whole)
			type membership struct {
				members    []string
				production *r1Production
			}
			var memberships []membership
			for _, production := range r1ConfigJudged(whole).groups {
				names := r1GroupNames(production)
				if !slices.ContainsFunc(group.members, func(member r1Setting) bool { return slices.Contains(names, member.name) }) {
					continue
				}
				members := slices.Clone(names)
				for _, member := range group.members {
					if !slices.Contains(members, member.name) {
						members = append(members, member.name)
					}
				}
				slices.Sort(members)
				memberships = append(memberships, membership{members, &r1Production{production.origin, names}})
			}
			if len(memberships) == 0 {
				var names []string
				for _, member := range group.members {
					names = append(names, member.name)
				}
				memberships = append(memberships, membership{members: names})
			}
			for _, membership := range memberships {
				members, production := membership.members, membership.production
				conditions := map[string]string{}
				for name, value := range group.whole {
					if !slices.Contains(members, name) {
						conditions[name] = value
					}
				}
				combinations := combine(members)
				for _, combination := range combinations {
					add(r1Case{name: group.name + " members: " + combination.by, env: r1Env(context, conditions, combination.env)}, r1Intent{members, combination.requested, nil})
				}
				registered := func(beside map[string]string) []*r1Production {
					held := make([]*r1Production, len(combinations))
					if production == nil {
						return held
					}
					for index, combination := range combinations {
						if r1Registers(r1ConfigJudged(r1Env(base, beside, conditions, combination.env)), production) {
							held[index] = production
						}
					}
					return held
				}
				besides := registered(context)
				if production != nil && !slices.ContainsFunc(besides, func(held *r1Production) bool { return held != nil }) {
					t.Errorf("no combination of the members of %s (%s) registers the production group they were generated for", group.name, strings.Join(production.names, ", "))
				}
				var alone []*r1Production
				for _, way := range ways {
					if slices.Contains(members, way.name) || slices.ContainsFunc(slices.Collect(maps.Keys(way.env)), func(name string) bool { return slices.Contains(members, name) }) {
						continue
					}
					if r1Overrides(conditions, way.env) || r1Overrides(gate, way.env) {
						continue
					}
					reads := slices.ContainsFunc(r1ConfigJudged(r1Env(whole, way.env)).judgments.checks, func(check settingJudgment) bool {
						return check.name == way.name && slices.ContainsFunc(check.reads, func(name string) bool { return slices.Contains(members, name) })
					})
					if !reads {
						continue
					}
					if alone == nil {
						alone = registered(gate)
					}
					for index, combination := range combinations {
						what := group.name + " members read by " + way.name + " (" + way.by + "): " + combination.by
						if !r1Overrides(group.beside, way.env) {
							add(r1Case{name: what, env: r1Env(context, conditions, way.env, combination.env), reader: way.name}, r1Intent{members, combination.requested, besides[index]})
						}
						add(r1Case{name: what + ", nothing beside", env: r1Env(gate, conditions, way.env, combination.env), reader: way.name}, r1Intent{members, combination.requested, alone[index]})
					}
				}
			}
		}
	}
	return cases
}

func r1GroupNames(group *togetherGroup) []string {
	var names []string
	for _, member := range group.members {
		names = append(names, member.names...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func r1Registers(problems *settingProblems, production *r1Production) bool {
	return production != nil && slices.ContainsFunc(problems.groups, func(group *togetherGroup) bool {
		return group.origin == production.origin && slices.ContainsFunc(r1GroupNames(group), func(name string) bool { return slices.Contains(production.names, name) })
	})
}

func r1Overrides(state, over map[string]string) bool {
	for name, value := range over {
		if prior, set := state[name]; set && prior != value {
			return true
		}
	}
	return false
}

const (
	r1SignInIssuer  = "https://issuer.example/pool"
	r1StandIn       = "http://127.0.0.1:9040"
	r1ModelEndpoint = "https://models.example/models"
	r1Ceiling       = "1000000"
	r1KeyFile       = "/var/run/model-gateway-key/key"
	r1TokenFile     = "/var/run/secrets/azure-federation/token"
)

var (
	r1DevSignIn = map[string]string{"DISPATCH_DEV_SIGNIN": "1", "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_SERVER_URL": devSignInOrigin}
	r1Hooks     = map[string]string{"DISPATCH_TEST_HOOKS": "1"}
	r1Header    = map[string]string{"DISPATCH_IDENTITY": "header:" + identity.UserHeader, "DISPATCH_IDENTITY_HEADER_TRUSTED": "1"}
	r1IAP       = map[string]string{"DISPATCH_IDENTITY": "iap", "DISPATCH_IAP_AUDIENCE": testIAPAudience, "DISPATCH_SIGNIN_DOMAIN": "example.com"}
	r1AzureSign = map[string]string{"DISPATCH_AZURE_TENANT_ID": "tenant-id", "DISPATCH_AZURE_CLIENT_ID": "client-id", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": r1TokenFile}
	r1AzureEmb  = map[string]string{"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "60000"}
	r1Repos     = map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780"}
)

func r1Set(name, value string) map[string]string { return map[string]string{name: value} }

func r1Own(name, value string) r1Refusal { return r1Refusal{"its own value", r1Set(name, value)} }

func r1SignInFences(name, value string) []r1Refusal {
	fences := []r1Refusal{
		{"dev sign-in's fence", r1Env(r1DevSignIn, r1Set(name, value))},
		{"header identity", r1Env(r1Header, r1Set(name, value))},
	}
	if name != "DISPATCH_SIGNIN_DOMAIN" {
		fences = append(fences, r1Refusal{"IAP identity", r1Env(r1IAP, r1Set(name, value))})
	}
	return fences
}

func r1ModelGroup(prefix string) map[string]string {
	return map[string]string{
		prefix + "KIND": "anthropic", prefix + "ENDPOINT": gatewayEndpoint, prefix + "DEPLOYMENT": "claude-haiku-4-5-20251001",
		prefix + "KEY_FILE": r1KeyFile, prefix + "TOKENS_PER_MINUTE": "40000",
	}
}

func r1StandInRefusal(name, value string) r1Refusal {
	return r1Refusal{"the stand-in model", r1Env(r1Hooks, r1Set("DISPATCH_TEST_MODEL_URL", r1StandIn), r1Set(name, value))}
}

var r1StandInSetting = r1Setting{
	name: "DISPATCH_TEST_MODEL_URL",
	set:  r1Env(r1Hooks, r1Set("DISPATCH_TEST_MODEL_URL", r1StandIn)),
	refused: []r1Refusal{
		{"its own value", r1Env(r1Hooks, r1Set("DISPATCH_TEST_MODEL_URL", "stand-in"))},
		{"no test hooks", map[string]string{"DISPATCH_TEST_MODEL_URL": r1StandIn, "DISPATCH_TEST_HOOKS": r1Unset}},
	},
}

func r1Groups(t *testing.T) []r1Group {
	t.Helper()
	_, pem := githubtest.Key(t)
	readerToken := writeFile(t, "projected-token", comparisonPodToken("example-reader"))
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, testAuthorityPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	noCertificate := writeFile(t, "no-certificate.crt", "no certificate\n")
	const (
		issuer = "DISPATCH_SIGNIN_ISSUER"
		group  = "DISPATCH_SIGNIN_GROUP"
		domain = "DISPATCH_SIGNIN_DOMAIN"
		rd     = "DISPATCH_REWRITE_DEFINE_MODEL_"
		bar    = "DISPATCH_COMMAND_BAR_MODEL_"
		azure  = "DISPATCH_TEST_MODELS_AZURE_"
		anth   = "DISPATCH_TEST_MODELS_ANTHROPIC_"
	)
	signInMember := func(name, value string, own ...r1Refusal) r1Setting {
		return r1Setting{name, r1Set(name, value), append(own, r1SignInFences(name, value)...)}
	}
	gitHubReads := map[string]string{
		gitHubReadProfileSetting: comparisonTestProfile, gitHubReadRepositorySetting: comparisonTestRepo, gitHubReadServiceSetting: comparisonTestService,
	}
	brokerIdentity := map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://secrets.example", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": readerToken}
	broker := map[string]string{
		"DISPATCH_BROKER_URL": "https://secrets.internal.example", "DISPATCH_BROKER_PROXY_URL": "http://secrets.internal.example:3128", "DISPATCH_BROKER_CA_FILE": caFile,
	}
	cancelApp := map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel", "DISPATCH_CANCEL_APP_ID": "4242", "DISPATCH_CANCEL_APP_PEM_B64": pem}
	azureRewriteDefine := map[string]string{rd + "KIND": "azure", rd + "ENDPOINT": r1ModelEndpoint, rd + "DEPLOYMENT": "grok-4.7", rd + "TOKENS_PER_MINUTE": "60000"}
	azureTestModels := r1Env(r1Hooks, map[string]string{testModelsSetting: "gm-1=azure", azure + "ENDPOINT": r1ModelEndpoint, azure + "TOKENS_PER_MINUTE": r1Ceiling})
	modelGroup := func(prefix string, kind r1Refusal, governing ...r1Setting) r1Group {
		return r1Group{
			beside: map[string]string{},
			whole:  r1ModelGroup(prefix),
			members: []r1Setting{
				{prefix + "KIND", r1Set(prefix+"KIND", "anthropic"), []r1Refusal{kind}},
				{prefix + "ENDPOINT", r1Set(prefix+"ENDPOINT", gatewayEndpoint), []r1Refusal{
					r1Own(prefix+"ENDPOINT", "http://models.example"), r1StandInRefusal(prefix+"ENDPOINT", gatewayEndpoint),
				}},
				{prefix + "DEPLOYMENT", r1Set(prefix+"DEPLOYMENT", "claude-haiku-4-5-20251001"), nil},
				{prefix + "TOKENS_PER_MINUTE", r1Set(prefix+"TOKENS_PER_MINUTE", "40000"), []r1Refusal{
					r1Own(prefix+"TOKENS_PER_MINUTE", "0"),
					{"the least a call is charged", r1Set(prefix+"TOKENS_PER_MINUTE", "1")},
					{"the least a call is charged under any rule sets", map[string]string{prefix + "TOKENS_PER_MINUTE": "1", "DISPATCH_REVIEWER_RULES": "no-such-rules"}},
				}},
				{prefix + "KEY_FILE", r1Set(prefix+"KEY_FILE", r1KeyFile), []r1Refusal{r1StandInRefusal(prefix+"KEY_FILE", r1KeyFile)}},
			},
			governing: governing,
		}
	}
	rewriteDefine := modelGroup(rd, r1Own(rd+"KIND", "anthropics"), r1StandInSetting, r1Setting{
		"DISPATCH_REVIEWER_RULES", r1Set("DISPATCH_REVIEWER_RULES", string(reviewer.RulePhrases)), []r1Refusal{r1Own("DISPATCH_REVIEWER_RULES", "no-such-rules")},
	})
	rewriteDefine.name = "Rewrite and Define's model group"
	rewriteDefine.members[4].refused = append(rewriteDefine.members[4].refused, r1Refusal{"an azure kind", map[string]string{rd + "KIND": "azure", rd + "KEY_FILE": r1KeyFile}})
	rewriteDefine.members = append(rewriteDefine.members,
		r1Setting{rd + "API_VERSION", r1Set(rd+"API_VERSION", "2024-10-21"), []r1Refusal{{"an anthropic kind", map[string]string{rd + "KIND": "anthropic", rd + "API_VERSION": "2024-10-21"}}}},
		r1Setting{rd + "SCOPE", r1Set(rd+"SCOPE", "api://models/.default"), []r1Refusal{
			{"an anthropic kind", map[string]string{rd + "KIND": "anthropic", rd + "SCOPE": "api://models/.default"}}, r1StandInRefusal(rd+"SCOPE", "api://models/.default"),
		}},
	)
	commandBar := modelGroup(bar, r1Own(bar+"KIND", "azure"), r1StandInSetting)
	commandBar.name = "the command bar's model group"
	testModels := func(kind, entry string, members ...r1Setting) r1Group {
		return r1Group{
			name:    "the " + kind + " test models",
			beside:  r1Hooks,
			members: members,
			governing: []r1Setting{
				{testModelsSetting, r1Set(testModelsSetting, entry), []r1Refusal{
					r1Own(testModelsSetting, entry+",planted"),
					{"no test hooks", map[string]string{testModelsSetting: entry, "DISPATCH_TEST_HOOKS": r1Unset}},
				}},
				r1StandInSetting,
			},
		}
	}
	azureModels := testModels(modelKindAzure, "gm-1=azure",
		r1Setting{azure + "ENDPOINT", r1Set(azure+"ENDPOINT", r1ModelEndpoint), []r1Refusal{
			r1Own(azure+"ENDPOINT", "http://models.example"), r1StandInRefusal(azure+"ENDPOINT", r1ModelEndpoint),
		}},
		r1Setting{azure + "TOKENS_PER_MINUTE", r1Set(azure+"TOKENS_PER_MINUTE", r1Ceiling), []r1Refusal{
			r1Own(azure+"TOKENS_PER_MINUTE", "0"), {"the least a call is charged", r1Set(azure+"TOKENS_PER_MINUTE", "1")},
		}},
		r1Setting{azure + "API_VERSION", r1Set(azure+"API_VERSION", "2024-10-21"), nil},
		r1Setting{azure + "SCOPE", r1Set(azure+"SCOPE", "api://models/.default"), []r1Refusal{r1StandInRefusal(azure+"SCOPE", "api://models/.default")}},
	)
	azureModels.whole = r1Env(azureTestModels, r1AzureSign)
	anthropicModels := testModels(modelKindAnthropic, "gm-2=anthropic",
		r1Setting{anth + "ENDPOINT", r1Set(anth+"ENDPOINT", gatewayEndpoint), []r1Refusal{
			r1Own(anth+"ENDPOINT", "http://models.example"), r1StandInRefusal(anth+"ENDPOINT", gatewayEndpoint),
		}},
		r1Setting{anth + "KEY_FILE", r1Set(anth+"KEY_FILE", r1KeyFile), []r1Refusal{r1StandInRefusal(anth+"KEY_FILE", r1KeyFile)}},
		r1Setting{anth + "TOKENS_PER_MINUTE", r1Set(anth+"TOKENS_PER_MINUTE", r1Ceiling), []r1Refusal{
			r1Own(anth+"TOKENS_PER_MINUTE", "0"), {"the least a call is charged", r1Set(anth+"TOKENS_PER_MINUTE", "1")},
		}},
	)
	anthropicModels.whole = r1Env(r1Hooks, map[string]string{
		testModelsSetting: "gm-2=anthropic", anth + "ENDPOINT": gatewayEndpoint, anth + "KEY_FILE": r1KeyFile, anth + "TOKENS_PER_MINUTE": r1Ceiling,
	})
	keylessMember := func(name, value string) r1Setting {
		return r1Setting{name, r1Set(name, value), []r1Refusal{
			{"the embedder's key beside it", r1Env(r1AzureEmb, r1Set("DISPATCH_AZURE_EMBED_KEY", "embed-key"), r1Set(name, value))},
		}}
	}
	repos := r1Setting{"DISPATCH_MERGE_WINDOW_REPOS", r1Set("DISPATCH_MERGE_WINDOW_REPOS", "acme/widgets"), []r1Refusal{
		r1Own("DISPATCH_MERGE_WINDOW_REPOS", "acme"),
		{"DISPATCH_NATS_DISABLED", map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_NATS_DISABLED": "1"}},
		{"its own value beside DISPATCH_NATS_DISABLED", map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "acme", "DISPATCH_NATS_DISABLED": "1"}},
	}}
	modes := func(mode string) r1Setting {
		return r1Setting{"DISPATCH_MERGE_BOT_MODES", r1Set("DISPATCH_MERGE_BOT_MODES", "acme/widgets="+mode), []r1Refusal{
			r1Own("DISPATCH_MERGE_BOT_MODES", "acme/widgets="+mode+"ing"),
			{"a refused DISPATCH_MERGE_WINDOW_REPOS", map[string]string{"DISPATCH_MERGE_BOT_MODES": "acme/widgets=" + mode, "DISPATCH_MERGE_WINDOW_REPOS": "acme"}},
		}}
	}
	groups := []r1Group{
		{
			name:  "Google sign-in",
			whole: map[string]string{issuer: r1SignInIssuer, "DISPATCH_SIGNIN_CLIENT_ID": "dispatch-client", "DISPATCH_SIGNIN_CLIENT_SECRET": "client-secret-not-a-secret", group: "dispatch-members"},
			members: []r1Setting{
				signInMember(issuer, r1SignInIssuer, r1Own(issuer, r1SignInIssuer+"?tenant=1")),
				signInMember("DISPATCH_SIGNIN_CLIENT_ID", "dispatch-client"),
				signInMember("DISPATCH_SIGNIN_CLIENT_SECRET", "client-secret-not-a-secret"),
				signInMember(group, "dispatch-members",
					r1Refusal{"Google's issuer", map[string]string{issuer: googleIssuer, group: "dispatch-members"}},
					r1Refusal{"DISPATCH_SIGNIN_DOMAIN", map[string]string{group: "dispatch-members", domain: "example.com"}}),
				signInMember(domain, "example.com", r1Own(domain, "Example.com"),
					r1Refusal{"an issuer other than Google's", map[string]string{issuer: r1SignInIssuer, domain: "example.com"}}),
			},
			governing: []r1Setting{
				{"DISPATCH_IDENTITY", r1Set("DISPATCH_IDENTITY", "cookie"), []r1Refusal{r1Own("DISPATCH_IDENTITY", "bogus")}},
				{"DISPATCH_DEV_SIGNIN", r1DevSignIn, []r1Refusal{{"its own value", r1Env(r1DevSignIn, r1Set("DISPATCH_DEV_SIGNIN", "yes"))}}},
			},
		},
		{
			name:  "IAP identity",
			whole: r1IAP,
			members: []r1Setting{
				{"DISPATCH_IAP_AUDIENCE", r1Set("DISPATCH_IAP_AUDIENCE", testIAPAudience), []r1Refusal{r1Own("DISPATCH_IAP_AUDIENCE", "not-an-audience")}},
				{domain, r1Set(domain, "example.com"), []r1Refusal{r1Own(domain, "Example.com")}},
			},
			governing: []r1Setting{{"DISPATCH_IDENTITY", r1Set("DISPATCH_IDENTITY", "iap"), []r1Refusal{
				r1Own("DISPATCH_IDENTITY", "bogus"), {"dev sign-in's fence", r1Env(r1DevSignIn, r1Set("DISPATCH_IDENTITY", "iap"))},
			}}},
		},
		{
			name:    "header identity",
			whole:   r1Header,
			members: []r1Setting{{"DISPATCH_IDENTITY_HEADER_TRUSTED", r1Set("DISPATCH_IDENTITY_HEADER_TRUSTED", "1"), nil}},
			governing: []r1Setting{{"DISPATCH_IDENTITY", r1Set("DISPATCH_IDENTITY", r1Header["DISPATCH_IDENTITY"]), []r1Refusal{
				r1Own("DISPATCH_IDENTITY", "header:Authorization"), {"dev sign-in's fence", r1Env(r1DevSignIn, r1Set("DISPATCH_IDENTITY", r1Header["DISPATCH_IDENTITY"]))},
			}}},
		},
		{
			name:  "the OIDC pair",
			whole: map[string]string{"DISPATCH_OIDC_ISSUER": "https://oidc.example", "DISPATCH_OIDC_AUDIENCE": "dispatch"},
			members: []r1Setting{
				{"DISPATCH_OIDC_ISSUER", r1Set("DISPATCH_OIDC_ISSUER", "https://oidc.example"), []r1Refusal{r1Own("DISPATCH_OIDC_ISSUER", "https://oidc.example?aud=1")}},
				{"DISPATCH_OIDC_AUDIENCE", r1Set("DISPATCH_OIDC_AUDIENCE", "dispatch"), nil},
			},
		},
		{
			name:    "ClickHouse's schema user",
			whole:   map[string]string{"DISPATCH_CLICKHOUSE_URL": "http://clickhouse.example:8123", "DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema"},
			members: []r1Setting{{"DISPATCH_CLICKHOUSE_SCHEMA_USER", r1Set("DISPATCH_CLICKHOUSE_SCHEMA_USER", "legion_schema"), nil}},
			governing: []r1Setting{{"DISPATCH_CLICKHOUSE_URL", r1Set("DISPATCH_CLICKHOUSE_URL", "http://clickhouse.example:8123"), []r1Refusal{
				r1Own("DISPATCH_CLICKHOUSE_URL", "clickhouse.example:8123"),
			}}},
		},
		{
			name:  "the decision model",
			whole: map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": "https://decide.example", "DISPATCH_DECISION_MODEL_TOKEN_FILE": "/var/run/decision/token"},
			members: []r1Setting{
				{"DISPATCH_DECISION_MODEL_ENDPOINT", r1Set("DISPATCH_DECISION_MODEL_ENDPOINT", "https://decide.example"), []r1Refusal{r1Own("DISPATCH_DECISION_MODEL_ENDPOINT", "http://decide.example")}},
				{"DISPATCH_DECISION_MODEL_TOKEN_FILE", r1Set("DISPATCH_DECISION_MODEL_TOKEN_FILE", "/var/run/decision/token"), nil},
			},
		},
		{
			name:   "broker-backed GitHub reads",
			beside: brokerIdentity,
			whole:  r1Env(gitHubReads, brokerIdentity),
			members: []r1Setting{
				{gitHubReadProfileSetting, r1Set(gitHubReadProfileSetting, comparisonTestProfile), []r1Refusal{
					{"a primary GitHub App key", r1Env(gitHubReads, map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.primary", "DISPATCH_APP_PEM_B64": pem})},
				}},
				{gitHubReadRepositorySetting, r1Set(gitHubReadRepositorySetting, comparisonTestRepo), []r1Refusal{r1Own(gitHubReadRepositorySetting, "not-a-repository")}},
				{gitHubReadServiceSetting, r1Set(gitHubReadServiceSetting, comparisonTestService), []r1Refusal{r1Own(gitHubReadServiceSetting, "Not_A_Service")}},
			},
		},
		{
			name:   "the GitHub reads' broker",
			beside: r1Set("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", readerToken),
			whole:  r1Env(gitHubReads, brokerIdentity),
			members: []r1Setting{{"DISPATCH_AGENT_SECRETS_URL", r1Set("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example"), []r1Refusal{
				r1Own("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example/broker"),
				{"the reads' trust", r1Set("DISPATCH_AGENT_SECRETS_URL", "http://secrets.example")},
				{"dev sign-in's fence", r1Env(r1DevSignIn, r1Set("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example"))},
			}}},
			governing: []r1Setting{{"the GitHub reads", gitHubReads, []r1Refusal{
				{"its repository's own value", r1Env(gitHubReads, r1Set(gitHubReadRepositorySetting, "not-a-repository"))},
			}}},
		},
		{
			name:    "the secrets broker's token file",
			whole:   brokerIdentity,
			members: []r1Setting{{"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", r1Set("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", readerToken), nil}},
			governing: []r1Setting{{"DISPATCH_AGENT_SECRETS_URL", r1Set("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example"), []r1Refusal{
				r1Own("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example/broker"),
				{"dev sign-in's fence", r1Env(r1DevSignIn, r1Set("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example"))},
			}}},
		},
		{
			name:  "the connection budget",
			whole: map[string]string{"DISPATCH_CONNECTION_BUDGET": "10000", "DISPATCH_CONNECTION_PROCESSES": "2"},
			members: []r1Setting{
				{"DISPATCH_CONNECTION_BUDGET", r1Set("DISPATCH_CONNECTION_BUDGET", "10000"), []r1Refusal{
					r1Own("DISPATCH_CONNECTION_BUDGET", "0"),
					{"processes whose connections pass it", map[string]string{"DISPATCH_CONNECTION_BUDGET": "1", "DISPATCH_CONNECTION_PROCESSES": "2"}},
				}},
				{"DISPATCH_CONNECTION_PROCESSES", r1Set("DISPATCH_CONNECTION_PROCESSES", "2"), []r1Refusal{
					r1Own("DISPATCH_CONNECTION_PROCESSES", "0"),
					{"connections that pass the budget", map[string]string{"DISPATCH_CONNECTION_BUDGET": "10000", "DISPATCH_CONNECTION_PROCESSES": "100000"}},
				}},
			},
		},
		{
			name:  "the privacy stores",
			whole: map[string]string{"DISPATCH_OIDC_ISSUER": "https://oidc.example", "DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_PRIVACY_STORES": "archive/system:serviceaccount:example:reader"},
			members: []r1Setting{{"DISPATCH_PRIVACY_STORES", r1Set("DISPATCH_PRIVACY_STORES", "archive/system:serviceaccount:example:reader"), []r1Refusal{
				r1Own("DISPATCH_PRIVACY_STORES", "archive/system:serviceaccount:example:reader,backup/system:serviceaccount:example:reader"),
			}}},
			governing: []r1Setting{{"DISPATCH_OIDC_ISSUER", map[string]string{"DISPATCH_OIDC_ISSUER": "https://oidc.example", "DISPATCH_OIDC_AUDIENCE": "dispatch"}, []r1Refusal{
				{"its own value", map[string]string{"DISPATCH_OIDC_ISSUER": "https://oidc.example?bad=1", "DISPATCH_OIDC_AUDIENCE": "dispatch"}},
			}}},
		},
		{
			name:   "the merge window's repository entries",
			beside: r1Set("DISPATCH_MERGE_WINDOW_WORKER_URL", r1Repos["DISPATCH_MERGE_WINDOW_WORKER_URL"]),
			whole:  r1Env(r1Repos, map[string]string{"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/widgets=4", "DISPATCH_MERGE_BOT_STACKS": "acme/widgets"}),
			members: []r1Setting{
				{"DISPATCH_MERGE_WINDOW_QUEUE_CAPS", r1Set("DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "acme/widgets=4"), []r1Refusal{
					{"a repository the list does not name", r1Set("DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "acme/other=4")},
				}},
				{"DISPATCH_MERGE_BOT_STACKS", r1Set("DISPATCH_MERGE_BOT_STACKS", "acme/widgets"), []r1Refusal{
					{"a repository the list does not name", r1Set("DISPATCH_MERGE_BOT_STACKS", "acme/other")},
				}},
				{"DISPATCH_MERGE_WINDOW_CI_GATE", r1Set("DISPATCH_MERGE_WINDOW_CI_GATE", "acme/widgets"), []r1Refusal{
					{"a repository the list does not name", r1Set("DISPATCH_MERGE_WINDOW_CI_GATE", "acme/other")},
				}},
			},
			governing: []r1Setting{repos},
		},
		{
			name:   "the merge window's approval check",
			beside: r1Set("DISPATCH_MERGE_WINDOW_WORKER_URL", r1Repos["DISPATCH_MERGE_WINDOW_WORKER_URL"]),
			whole:  r1Env(r1Repos, map[string]string{"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approval", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "12345"}),
			members: []r1Setting{
				{"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", r1Set("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", "approval"), []r1Refusal{r1Own("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", "merge-window")}},
				{"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID", r1Set("DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID", "12345"), []r1Refusal{r1Own("DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID", "0")}},
			},
			governing: []r1Setting{repos},
		},
		{
			name:  "the merge window's worker",
			whole: r1Repos,
			members: []r1Setting{{"DISPATCH_MERGE_WINDOW_WORKER_URL", r1Set("DISPATCH_MERGE_WINDOW_WORKER_URL", r1Repos["DISPATCH_MERGE_WINDOW_WORKER_URL"]), []r1Refusal{
				r1Own("DISPATCH_MERGE_WINDOW_WORKER_URL", "merge-window.example:8780"),
			}}},
			governing: []r1Setting{repos},
		},
		{
			name:      "the merge bot's group sizes",
			beside:    r1Repos,
			whole:     r1Env(r1Repos, map[string]string{"DISPATCH_MERGE_BOT_MODES": "acme/widgets=print", "DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/widgets=4"}),
			members:   []r1Setting{{"DISPATCH_MERGE_BOT_GROUP_SIZES", r1Set("DISPATCH_MERGE_BOT_GROUP_SIZES", "acme/widgets=4"), []r1Refusal{r1Own("DISPATCH_MERGE_BOT_GROUP_SIZES", "acme/widgets=0")}}},
			governing: []r1Setting{modes("print")},
		},
		{
			name:   "the merge bot's broker",
			beside: r1Env(r1Repos, r1Set("DISPATCH_MERGE_BOT_GROUP_SIZES", "acme/widgets=4")),
			whole:  r1Env(r1Repos, map[string]string{"DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/widgets=4", "DISPATCH_MERGE_BOT_MODES": "acme/widgets=land"}, broker),
			members: []r1Setting{
				{"DISPATCH_BROKER_URL", r1Set("DISPATCH_BROKER_URL", broker["DISPATCH_BROKER_URL"]), []r1Refusal{r1Own("DISPATCH_BROKER_URL", "http://secrets.internal.example")}},
				{"DISPATCH_BROKER_PROXY_URL", r1Set("DISPATCH_BROKER_PROXY_URL", broker["DISPATCH_BROKER_PROXY_URL"]), []r1Refusal{r1Own("DISPATCH_BROKER_PROXY_URL", "secrets.internal.example:3128")}},
				{"DISPATCH_BROKER_CA_FILE", r1Set("DISPATCH_BROKER_CA_FILE", caFile), []r1Refusal{r1Own("DISPATCH_BROKER_CA_FILE", noCertificate)}},
			},
			governing: []r1Setting{modes("land")},
		},
		{
			name:  "the merge-group cancel's App",
			whole: r1Env(cancelApp, r1Set("DISPATCH_MERGE_GROUP_CANCELS", "acme/widgets/ci.yaml")),
			members: []r1Setting{
				{"DISPATCH_CANCEL_APP_CLIENT_ID", r1Set("DISPATCH_CANCEL_APP_CLIENT_ID", "Iv1.cancel"), nil},
				{"DISPATCH_CANCEL_APP_ID", r1Set("DISPATCH_CANCEL_APP_ID", "4242"), []r1Refusal{r1Own("DISPATCH_CANCEL_APP_ID", "0")}},
				{"DISPATCH_CANCEL_APP_PEM_B64", r1Set("DISPATCH_CANCEL_APP_PEM_B64", pem), []r1Refusal{
					r1Own("DISPATCH_CANCEL_APP_PEM_B64", "not-a-key"),
					{"dev sign-in's fence", r1Env(r1DevSignIn, map[string]string{"DISPATCH_CANCEL_APP_PEM_B64": pem, "DISPATCH_GITHUB_API_BASE": "https://api.github.com"})},
				}},
			},
			governing: []r1Setting{{"DISPATCH_MERGE_GROUP_CANCELS", r1Set("DISPATCH_MERGE_GROUP_CANCELS", "acme/widgets/ci.yaml"), []r1Refusal{
				r1Own("DISPATCH_MERGE_GROUP_CANCELS", "acme/widgets"),
				{"DISPATCH_NATS_DISABLED", map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": "acme/widgets/ci.yaml", "DISPATCH_NATS_DISABLED": "1"}},
			}}},
		},
		{
			name:  "the keyless Azure sign-in",
			whole: r1Env(r1AzureEmb, r1AzureSign),
			members: []r1Setting{
				keylessMember("DISPATCH_AZURE_TENANT_ID", "tenant-id"),
				keylessMember("DISPATCH_AZURE_CLIENT_ID", "client-id"),
				keylessMember("DISPATCH_AZURE_FEDERATED_TOKEN_FILE", r1TokenFile),
			},
			governing: []r1Setting{
				{"DISPATCH_EMBEDDER", r1AzureEmb, []r1Refusal{{"its own value", r1Env(r1AzureEmb, r1Set("DISPATCH_EMBEDDER", "azur"))}}},
				{rd + "KIND", azureRewriteDefine, []r1Refusal{
					{"its own value", r1Env(azureRewriteDefine, r1Set(rd+"KIND", "azur"))},
					{"the stand-in model", r1Env(azureRewriteDefine, r1Hooks, map[string]string{rd + "ENDPOINT": r1Unset, "DISPATCH_TEST_MODEL_URL": r1StandIn})},
				}},
				{testModelsSetting, azureTestModels, []r1Refusal{
					{"its own value", r1Env(azureTestModels, r1Set(testModelsSetting, "gm-1=azure,planted"))},
					{"no test hooks", r1Env(azureTestModels, r1Set("DISPATCH_TEST_HOOKS", r1Unset))},
				}},
			},
		},
		{
			name:   "the Azure embedder",
			beside: r1Set("DISPATCH_EMBEDDER", "azure"),
			whole:  r1Env(r1AzureEmb, r1Set("DISPATCH_AZURE_EMBED_KEY", "embed-key")),
			members: []r1Setting{
				{"DISPATCH_AZURE_EMBED_ENDPOINT", r1Set("DISPATCH_AZURE_EMBED_ENDPOINT", r1AzureEmb["DISPATCH_AZURE_EMBED_ENDPOINT"]), []r1Refusal{r1Own("DISPATCH_AZURE_EMBED_ENDPOINT", "http://embed.example/models")}},
				{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", r1Set("DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", "60000"), []r1Refusal{r1Own("DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", "0")}},
				{"DISPATCH_AZURE_EMBED_KEY", r1Set("DISPATCH_AZURE_EMBED_KEY", "embed-key"), []r1Refusal{
					{"the keyless sign-in beside it", map[string]string{"DISPATCH_AZURE_EMBED_KEY": "embed-key", "DISPATCH_AZURE_TENANT_ID": "tenant-id"}},
				}},
				{"DISPATCH_AZURE_EMBED_KEY_FILE", r1Set("DISPATCH_AZURE_EMBED_KEY_FILE", writeFile(t, "embed-key", "embed-key\n")), []r1Refusal{
					r1Own("DISPATCH_AZURE_EMBED_KEY_FILE", filepath.Join(t.TempDir(), "missing-key")),
				}},
				{"DISPATCH_AZURE_EMBED_DEPLOYMENT", r1Set("DISPATCH_AZURE_EMBED_DEPLOYMENT", "embed-v-4-0"), nil},
			},
			governing: []r1Setting{{"DISPATCH_EMBEDDER", r1Set("DISPATCH_EMBEDDER", "azure"), []r1Refusal{
				r1Own("DISPATCH_EMBEDDER", "azur"),
				{"DISPATCH_DEV_EMBEDDER", r1Env(r1DevSignIn, map[string]string{"DISPATCH_DEV_EMBEDDER": "1", "DISPATCH_EMBEDDER": "azure"})},
				{"a refused DISPATCH_DEV_EMBEDDER", map[string]string{"DISPATCH_DEV_EMBEDDER": "yes", "DISPATCH_EMBEDDER": "azure"}},
			}}},
		},
		rewriteDefine,
		commandBar,
		azureModels,
		anthropicModels,
	}
	for _, mode := range []string{"stage", "drain"} {
		groups = append(groups, r1Group{
			name:      "the merge bot's broker in " + mode + " mode",
			beside:    r1Env(r1Repos, r1Set("DISPATCH_MERGE_BOT_GROUP_SIZES", "acme/widgets=4")),
			whole:     r1Env(r1Repos, map[string]string{"DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/widgets=4", "DISPATCH_MERGE_BOT_MODES": "acme/widgets=" + mode}, broker),
			members:   slices.Clone(groups[slices.IndexFunc(groups, func(group r1Group) bool { return group.name == "the merge bot's broker" })].members),
			governing: []r1Setting{modes(mode)},
		})
	}
	for i := range groups {
		group := &groups[i]
		for j := range group.members {
			setting := &group.members[j]
			if group.name == "the Azure embedder" {
				setting.refused = append(setting.refused,
					r1Refusal{"the dev embedder", r1Env(r1DevSignIn, setting.set, r1Set("DISPATCH_DEV_EMBEDDER", "1"))},
					r1Refusal{"the bedrock embedder", r1Env(setting.set, r1Set("DISPATCH_EMBEDDER", "bedrock"))})
			}
			if value := setting.set[setting.name]; value != "" {
				setting.refused = append(setting.refused, r1Refusal{"an unset value beside the other members", r1Env(group.whole, r1Set(setting.name, r1Unset))})
			}
		}
	}
	return groups
}

type r1Ungrouped struct {
	names, value, why string
}

var r1NoGroup = []r1Ungrouped{
	{"DATABASE_URL", "postgres://dispatch@127.0.0.1:5432/dispatch", "the database is required independently of any feature group"},
	{"DISPATCH_AGENT_TOKEN DISPATCH_SIGNING_KEY", "fixture-key", "independent authentication keys; neither requires a companion"},
	{"DISPATCH_INSECURE_COOKIE ENVOY_ALLOW_REMOTE_NATS DISPATCH_NATS_DISABLED", "1", "independent flags, not a both-or-neither group"},
	{"DISPATCH_NEW_ISSUE_LABEL DISPATCH_NEW_ISSUE_SESSION", "fixture", "optional defaults, each used independently"},
	{"DISPATCH_PROJECT_OWNER_FALLBACK DISPATCH_ADMINS", "reader@example.com", "independent person lists"},
	{"DISPATCH_PROJECT_REPOSITORY_READERS DISPATCH_SESSION_MOVE_CONSUMERS DISPATCH_ACCESS_ACCOUNTS", "system:serviceaccount:example:reader", "optional authorization lists; no missing companion is required"},
	{"DISPATCH_EXCLUSION_ROSTER_READERS", "ACME=example-reader", "an optional project-to-service list"},
	{"DISPATCH_SPEC_ROOTS", "ACME-1", "an optional list of root issues"},
	{"DISPATCH_PARENT_STATUS_RULE_PROJECTS DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS", "ACME", "optional project lists"},
	{"DISPATCH_ISSUE_CREATE_SCOPE DISPATCH_MIGRATE_STEP DISPATCH_CLOSE_PULL_REQUESTS", "on", "independent feature switches"},
	{"DISPATCH_PROOF_ORIGINS", "https://proof.example", "optional accepted origins"},
	{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD DISPATCH_CLICKHOUSE_READ_PASSWORD", "fixture-password", "passwordless logins need no password"},
	{"DISPATCH_CLICKHOUSE_READ_USER", "legion_reader", "optional reader login; it does not enable the schema-user group"},
	{"DISPATCH_DECISION_MODEL", "fixture-model", "a measured model name alone does not require an endpoint"},
	{"DISPATCH_AZURE_EMBED_DEPLOYMENT", "embed-v-4-0", "optional deployment with a default"},
	{"ENVOY_URL", "http://127.0.0.1:9020", "the listener has a default URL and no required companion"},
	{"ENVOY_TOKEN ENVOY_ACCOUNT_TOKEN_FILE ENVOY_ACCOUNT_GOOGLE_AUDIENCE", "fixture", "optional alternative listener credentials, not a set-together group"},
	{"ENVOY_SESSION_LIVE_WINDOW ENVOY_SESSION_GONE_HORIZON", "1m", "independent session windows"},
	{"DISPATCH_APP_CLIENT_ID DISPATCH_APP_SLUG DISPATCH_APP_NAME", "fixture-app", "primary App metadata permits a keyless App"},
	{"DISPATCH_APP_PEM_B64", "", "the primary App key is optional and does not enable a companion group"},
	{"DISPATCH_APP_ID DISPATCH_VERDICT_APP_ID", "12345", "independent App identifiers"},
	{"DISPATCH_GITHUB_API_BASE", "https://api.github.com", "a shared base URL, not a companion requirement"},
	{"DISPATCH_GITHUB_WEB_ORIGIN", "https://github.com", "an optional OAuth origin with a default"},
	{"DISPATCH_GITHUB_LINK_CALLBACK_URL", "https://dispatch.example/auth/github/callback", "missing link configuration disables linking rather than refusing boot"},
	{"DISPATCH_GITHUB_LINK_CLIENT_SECRET", "fixture-secret", "missing link configuration disables linking rather than refusing boot"},
	{"DISPATCH_REDELIVERY_HOOK", "fixture-hook", "an independent redelivery namespace"},
	{"DISPATCH_SIGNIN_WORKSPACE_DOMAINS DISPATCH_NATIVE_REMOVAL_STEP", "fixture", "legacy settings accepted without being read"},
	{"DISPATCH_PUSH_VAPID_KEY", "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE", "an optional push key; without it push is off"},
	{"DISPATCH_PUSH_ENDPOINT_ORIGINS", "https://push.example", "optional push-service origins beside the known ones"},
	{"DISPATCH_POD_VIEW_PROJECT", "example-project", "the pod view's project needs no companion"},
	{"DISPATCH_POD_VIEW_LOCATIONS", "example-cluster/example-sessions", "an optional location list, read only beside the pod view's project"},
	{"DISPATCH_POD_VIEW_EVICTIONS DISPATCH_POD_VIEW_OOM_KILLS", "fixture_counter", "optional counters, read only beside the pod view's project"},
	{"DISPATCH_POD_VIEW_DISK_VOLUME", "workdir", "an optional volume name, read only beside the pod view's project"},
	{"DISPATCH_POD_VIEW_SPEND_TABLE DISPATCH_POD_VIEW_CALLS_TABLE", "example-project.models.calls", "optional tables, read only beside the pod view's project"},
	{"DISPATCH_PRIVACY_STORES", "archive/system:serviceaccount:example:reader", "an optional store-to-service list"},
	{"DISPATCH_LEGION_STATE_TOKEN_DIR", "/var/run/legion", "the state-token directory is consulted at request time"},
	{"DISPATCH_LEGION_STATE_TOKEN_URLS", "ACME=https://legion.example", "bindings are checked at request time and require no boot companion"},
	{"DISPATCH_WEB_DIST XDG_CONFIG_HOME", "/tmp", "independent local paths"},
	{"DISPATCH_RUM_APPLICATION_ID DISPATCH_RUM_CLIENT_TOKEN DISPATCH_RUM_ENV", "fixture", "partial RUM configuration warns and disables RUM, never requires companions"},
	{"DISPATCH_RUM_SITE", "datadoghq.com", "an unsupported or incomplete RUM setup warns rather than refusing"},
	{"DISPATCH_API_V1_END", "2027-01-01T00:00:00Z", "an independent API cutoff"},
	{"DISPATCH_DEV_SIGNIN_SHARED_KEY", "fixture-dev-key", "an optional key guarded by dev sign-in, not a group member"},
	{"DISPATCH_DEV_EMBEDDER DISPATCH_TEST_HOOKS", "1", "outside selectors and fences, not required companions"},
	{"DISPATCH_TEST_RUM_INTAKE_ORIGIN", "http://127.0.0.1:8126", "a fenced optional test override"},
	{"DISPATCH_TEST_ROOM_QUERY_DEADLINE DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE DISPATCH_TEST_INTAKE_TAKE_DEADLINE DISPATCH_TEST_ENVOY_CALL_DEADLINE", "none", "optional test deadlines gated by hooks"},
	{"DISPATCH_TEST_GOING_FROZEN_SEARCH", "", "an optional hook-gated file, with no required companion"},
	{"DISPATCH_TEST_CUTOVER_HOLD_DIR", "/tmp/cutover-hold", "an optional hook-gated directory, with no required companion"},
	{"DISPATCH_TEST_DELIVERY_SHORT_HOLDS DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD", "1", "optional test hold schedules gated by hooks"},
	{"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD DISPATCH_TEST_STREAM_KEEP_PERIOD", "1ms", "optional positive test periods gated by hooks"},
	{"DISPATCH_TEST_MIGRATE_WAIT_ONCE", "1", "an optional test snapshot mode gated by hooks"},
	{"DISPATCH_TEST_ROSTER_UNCACHED DISPATCH_TEST_EMBEDDER_OFF DISPATCH_TEST_CREATE_STAGED DISPATCH_TEST_RECONCILE_AT_START DISPATCH_TEST_HOLD_DECISIONS_STEP DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START DISPATCH_TEST_CI_RECONCILE_AT_START DISPATCH_TEST_MERGE_BOT_FAST DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", "1", "optional test flags gated by hooks"},
	{"DISPATCH_TEST_BLOCK_INDEX_WAKE DISPATCH_TEST_DELIVERY_STANDBY_REPORTS", "1", "optional test wake and reporting flags gated by hooks"},
	{"DISPATCH_TEST_CURSOR_FILL_BATCH_SIZE", "2", "an optional test batch size gated by hooks"},
	{"DISPATCH_TEST_MIGRATE_RETRY_BUDGET", "6s", "an optional migration test retry budget gated by hooks"},
	{"DISPATCH_TEST_SETTLE_DELAY DISPATCH_TEST_MARK_WAIT DISPATCH_TEST_UNRECORDED_MARK_TTL DISPATCH_TEST_ROUTE_ROSTER_TTL DISPATCH_TEST_CREDENTIAL_CHECK DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW DISPATCH_TEST_DEFINE_BOUND DISPATCH_TEST_HORIZON_STALL_AFTER DISPATCH_TEST_HORIZON_WARN_EVERY DISPATCH_TEST_EDIT_NOTICE_QUIET DISPATCH_TEST_DECISIONS_STEP_INTERVAL DISPATCH_TEST_CI_RECONCILE_INTERVAL DISPATCH_TEST_REDELIVERY_INTERVAL DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL DISPATCH_TEST_HNSW_FREEZE_INTERVAL DISPATCH_TEST_PROCESS_HEARTBEAT DISPATCH_TEST_COVERAGE_FILL_TIMEOUT DISPATCH_TEST_COVERAGE_FILL_BACKOFF DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT DISPATCH_TEST_BOOT_REPAIR_RETRY DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY DISPATCH_TEST_SEARCH_INDEX_RETRY DISPATCH_TEST_HTTP_DRAIN DISPATCH_TEST_POOL_IDLE DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT DISPATCH_TEST_RATE_READING_BEFORE_RESET DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD DISPATCH_TEST_OIDC_DISCOVERY_RETRY", "1ms", "optional positive test durations gated by hooks"},
	{"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", "20s", "an optional deadline after the statement timeout"},
	{"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD DISPATCH_TEST_COVERAGE_FILL_FAILURES", "1", "optional positive test counts gated by hooks"},
	{"DISPATCH_TEST_POOL_BUDGET", "100", "an optional test pool limit gated by hooks"},
	{"DISPATCH_TEST_DELIVERY_COMMIT", "hold", "an optional test transaction hold gated by hooks"},
	{"DISPATCH_MEANING_FILL_DUTY", "0.25", "an independent pacing share"},
	{"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", "2097152", "an independent pacing rate"},
	{"DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "acme/widgets=4", "an optional repository-keyed cap, not a required companion"},
	{"DISPATCH_MERGE_BOT_STACKS", "acme/widgets", "an optional proven-stack list"},
	{"DISPATCH_MERGE_WINDOW_CI_GATE", "acme/widgets", "an optional gated-repository list"},
	{"NATS_URLS", "nats://127.0.0.1:4222", "a transport URL with a default, not a set-together group"},
	{"NATS_NKEY_SEED", "", "an optional credential, mutually exclusive with other credential forms"},
	{"NATS_SERVICE_TOKEN_FILE", "", "an optional token-file credential, mutually exclusive with other credential forms"},
	{"NATS_SERVICE_GOOGLE_AUDIENCE", "fixture-audience", "an optional audience credential, mutually exclusive with other credential forms"},
	{"ENVOY_NATS_SOCKS5_PROXY", "127.0.0.1:1055", "an optional transport override"},
	{"ENVOY_NATS_REPLICAS", "1", "an independent bucket replica count"},
	{"DISPATCH_TEST_BROKER_IAM_URL", "http://127.0.0.1:8777", "an optional test override, not a required broker companion"},
	{"DISPATCH_SEARCH_FILL DISPATCH_TEXT_TREE_FILL", "on", "independent background-fill switches"},
	{"DISPATCH_SEARCH_HEDGE_AFTER", "1s", "an optional search hedge"},
	{"DISPATCH_LISTEN_HOST", "127.0.0.1", "a listener address default, not a required companion"},
	{"DISPATCH_PORT DISPATCH_PPROF_PORT", "8766", "independent listener ports"},
	{"DISPATCH_LISTEN_FD", "", "an optional inherited socket, not a companion requirement"},
	{"DISPATCH_MAX_LIVE_ROOMS DISPATCH_MAX_DOC_CONNECTIONS", "1000", "independent admission limits"},
	{"DISPATCH_SERVER_URL", "https://dispatch.example", "the canonical origin has no required companion"},
	{"DISPATCH_SERVED_ORIGINS", "https://served.example", "an optional additional origin list"},
	{"DISPATCH_FORMER_ORIGINS", "https://former.example", "an optional retired-origin list"},
	{"DISPATCH_CONVERSATION_FRAME_ORIGINS", "https://frame.example", "optional framing origins"},
	{"DISPATCH_TRUSTED_PROXY_RANGES", "192.0.2.0/24", "an optional trust-boundary list"},
	{"DISPATCH_FILE_STORE_BUCKET", "fixture-bucket", "an optional file-store selection"},
	{"DISPATCH_LARGE_FILE_STORAGE", "the file store", "independent upload guidance"},
	{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS", "grok-4.7=1000000", "deployment pacing is optional and requires no model group"},
}

func r1AcceptedValues(t *testing.T, groups []r1Group) map[string][]string {
	t.Helper()
	_, maximumCharge, err := rewriteDefineModelSpec.ruleChargeBounds()
	if err != nil {
		t.Fatal(err)
	}
	commandBarCharge, err := commandBarModelSpec.leastCharge(nil)
	if err != nil {
		t.Fatal(err)
	}
	modelCeiling := strconv.Itoa(maximumCharge + 1)
	commandBarCeiling := strconv.Itoa(commandBarCharge + 1)
	deploymentQuota := strconv.Itoa(max(maximumCharge, commandBarCharge) + 1)
	t.Logf("R1 accepted quotas: reviewer maximum=%d accepted=%s; command bar charge=%d accepted=%s; shared deployment=%s",
		maximumCharge, modelCeiling, commandBarCharge, commandBarCeiling, deploymentQuota)
	accepted := map[string][]string{}
	add := func(name, value string) {
		if value != r1Unset && !slices.Contains(accepted[name], value) {
			accepted[name] = append(accepted[name], value)
		}
	}
	for _, group := range groups {
		for _, setting := range append(slices.Clone(group.members), group.governing...) {
			for name, value := range setting.set {
				add(name, value)
			}
		}
		for name, value := range group.whole {
			add(name, value)
		}
	}
	for _, row := range r1NoGroup {
		for _, name := range strings.Fields(row.names) {
			if row.value != "" {
				add(name, row.value)
			}
		}
	}
	for name, values := range map[string][]string{
		"DISPATCH_SIGNIN_ISSUER":                           {"https://accounts.google.com", "https://issuer.example/pool"},
		"DISPATCH_IDENTITY":                                {"cookie", "iap", "header:" + identity.UserHeader},
		"DISPATCH_NATS_DISABLED":                           {"1", "0", "yes"},
		"ENVOY_ALLOW_REMOTE_NATS":                          {"1", "0"},
		"DISPATCH_INSECURE_COOKIE":                         {"1", "0"},
		"DISPATCH_TEST_MODELS":                             {"gm-1=azure", "gm-2=anthropic", "gm-1=azure,gm-2=anthropic", "gm-3:low=anthropic"},
		"DISPATCH_REVIEWER_RULES":                          {"phrases", strings.Join(ruleSetNames(reviewer.DefaultRules...), ","), strings.Join(ruleSetNames(reviewer.AllRuleSets...), ",")},
		"DISPATCH_MERGE_WINDOW_REPOS":                      {"acme/widgets", "acme/one", "acme/one,acme/two", "acme/widgets,acme/other"},
		"DISPATCH_MERGE_BOT_MODES":                         {"acme/one=off", "acme/one=print", "acme/one=stage", "acme/one=drain", "acme/one=land"},
		"DISPATCH_MERGE_BOT_GROUP_SIZES":                   {"acme/widgets=1", "acme/widgets=2", "acme/widgets=4", "acme/widgets=43", "acme/widgets=44", "acme/widgets=2147483647", "acme/one=2"},
		"DISPATCH_MODEL_DEPLOYMENT_QUOTAS":                 {"grok-4.7=" + deploymentQuota, "claude-haiku-4-5-20251001=" + deploymentQuota, "gm-1=" + deploymentQuota + ",gm-2=" + deploymentQuota},
		"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE":  {modelCeiling, strconv.Itoa(leastChargedUnder(t, []reviewer.RuleSet{reviewer.RulePhrases}) + 1)},
		"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE":     {commandBarCeiling},
		"DISPATCH_TEST_MODELS_AZURE_API_VERSION":           {"2024-10-21", "2025-01-01-preview"},
		"DISPATCH_TEST_MODELS_AZURE_SCOPE":                 {"api://models/.default", "https://cognitiveservices.azure.com/.default"},
		"DISPATCH_REWRITE_DEFINE_MODEL_API_VERSION":        {"2024-10-21", "2025-01-01-preview"},
		"DISPATCH_REWRITE_DEFINE_MODEL_SCOPE":              {"api://models/.default", "https://cognitiveservices.azure.com/.default"},
		"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE":     {modelCeiling},
		"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": {modelCeiling},
		"DISPATCH_PROJECT_REPOSITORY_READERS":              {"system:serviceaccount:example:reader=oidc"},
		"DISPATCH_SESSION_MOVE_CONSUMERS":                  {"system:serviceaccount:example:reader=oidc"},
		"DISPATCH_ACCESS_ACCOUNTS":                         {"system:serviceaccount:example:reader=oidc"},
		"DISPATCH_PRIVACY_STORES":                          {"archive/system:serviceaccount:example:reader=oidc"},
		"DISPATCH_OIDC_ISSUER":                             {"oidc=https://oidc.example"},
	} {
		for _, value := range values {
			add(name, value)
		}
	}
	for _, row := range r1NoGroup {
		if row.value != "1" {
			continue
		}
		for _, name := range strings.Fields(row.names) {
			if strings.HasPrefix(name, "DISPATCH_TEST_") {
				add(name, "0")
			}
		}
	}
	_, pem := githubtest.Key(t)
	add("DISPATCH_APP_PEM_B64", pem)
	seed, _ := testnats.User(t)
	add("NATS_NKEY_SEED", seed)
	add("NATS_SERVICE_TOKEN_FILE", writeFile(t, "nats-service-token", "fixture-service-token\n"))
	add("DISPATCH_TEST_GOING_FROZEN_SEARCH", writeFile(t, "frozen-search.jsonl",
		`{"project":"ACME","words":"fixture","reads":[{"read_at":"2026-12-20T01:26:06Z","answer":{"results":[],"total":0,"limit":20,"offset":0,"took_ms":1}}]}`+"\n"))
	for _, address := range []string{"127.0.0.1:0", "0.0.0.0:0"} {
		fd, _ := listeningFD(t, "tcp4", address)
		add("DISPATCH_LISTEN_FD", fd)
	}
	add("HOME", t.TempDir())
	add("XDG_CONFIG_HOME", t.TempDir())
	for _, urls := range []string{`["nats://%zz"]`, `["nats://nats.example:4222"]`} {
		envoyJSON := writeFile(t, filepath.Join("legion", "envoy.json"), `{"envoy": {"natsUrls": `+urls+`}}`)
		add("XDG_CONFIG_HOME", filepath.Dir(filepath.Dir(envoyJSON)))
	}
	add("DISPATCH_PROOF_ORIGINS", "https://dispatch.example")
	add("DISPATCH_WEB_DIST", t.TempDir())
	for _, row := range settings() {
		if row.File {
			for _, value := range accepted[row.Name] {
				if value != "" {
					add(row.fileVariable(), writeFile(t, row.Name, value+"\n"))
				}
			}
		}
	}
	return accepted
}

func r1CheckCoverage(t *testing.T, groups []r1Group, accepted map[string][]string) {
	t.Helper()
	covered := map[string]bool{}
	for _, group := range groups {
		for _, member := range group.members {
			covered[member.name] = true
		}
		for _, governing := range group.governing {
			for name := range governing.set {
				covered[name] = true
			}
		}
	}
	for _, row := range r1NoGroup {
		if row.why == "" {
			t.Errorf("in-no-group entry %s has no reason", row.names)
		}
		for _, name := range strings.Fields(row.names) {
			covered[name] = true
		}
	}
	for _, row := range settings() {
		if !covered[row.Name] {
			t.Errorf("%s is neither a member, an enabler nor explicitly in no group", row.Name)
		}
		delete(covered, row.Name)
		if row.File {
			delete(covered, row.fileVariable())
		}
		if len(accepted[row.Name]) == 0 {
			t.Errorf("%s has no accepted-value fix", row.Name)
		}
	}
	for name := range covered {
		t.Errorf("coverage entry %s names no setting row", name)
	}
}

func r1Named(t *testing.T) []r1Case {
	t.Helper()
	_, pem := githubtest.Key(t)
	seed, _ := testnats.User(t)
	token := writeFile(t, "nats-service-token", "fixture-service-token\n")
	loopbackFD, _ := listeningFD(t, "tcp4", "127.0.0.1:0")
	const rd = "DISPATCH_REWRITE_DEFINE_MODEL_"
	return []r1Case{
		{
			name: "the reviewer's finding 1: dev sign-in beside Google's issuer alone",
			env:  r1Env(r1DevSignIn, r1Set("DISPATCH_SIGNIN_ISSUER", googleIssuer)),
			want: []string{"DISPATCH_SIGNIN_ISSUER: conflict"}, binary: true,
		},
		{
			name: "the reviewer's finding 2: an anthropic kind beside a ceiling no call fits in",
			env:  map[string]string{rd + "KIND": "anthropic", rd + "TOKENS_PER_MINUTE": "1"},
			want: []string{
				"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: invalid",
				"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE: required",
			},
		},
		{
			name: "the reviewer's finding 3: an azure test model in a list the boot read in part",
			env:  r1Env(r1Hooks, r1Set(testModelsSetting, "gm-1=azure,planted")),
			want: []string{"DISPATCH_TEST_MODELS: invalid"}, binary: true,
		},
		{
			name: "the reviewer's finding 4a: an azure test model and no Azure setting",
			env:  r1Env(r1Hooks, r1Set(testModelsSetting, "gm-1=azure")),
			want: []string{
				"DISPATCH_AZURE_CLIENT_ID: required",
				"DISPATCH_AZURE_FEDERATED_TOKEN_FILE: required",
				"DISPATCH_AZURE_TENANT_ID: required",
				"DISPATCH_TEST_MODELS_AZURE_ENDPOINT: required",
				"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE: required",
			},
		},
		{
			name: "a deployment quota beside Rewrite and Define",
			env:  r1Env(r1ModelGroup(rd), r1Set("DISPATCH_MODEL_DEPLOYMENT_QUOTAS", "claude-haiku-4-5-20251001=1")),
			want: []string{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS: invalid"},
		},
		{
			name: "a deployment quota beside the command bar",
			env:  r1Env(r1ModelGroup("DISPATCH_COMMAND_BAR_MODEL_"), r1Set("DISPATCH_MODEL_DEPLOYMENT_QUOTAS", "claude-haiku-4-5-20251001=1")),
			want: []string{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS: invalid"},
		},
		{
			name: "a deployment quota beside an Azure test model",
			env:  r1Env(r1Hooks, map[string]string{"DISPATCH_TEST_MODELS": "gm-1=azure", "DISPATCH_MODEL_DEPLOYMENT_QUOTAS": "gm-1=1"}),
			want: []string{
				"DISPATCH_MODEL_DEPLOYMENT_QUOTAS: invalid",
				"DISPATCH_AZURE_CLIENT_ID: required",
				"DISPATCH_AZURE_FEDERATED_TOKEN_FILE: required",
				"DISPATCH_AZURE_TENANT_ID: required",
				"DISPATCH_TEST_MODELS_AZURE_ENDPOINT: required",
				"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE: required",
			},
		},
		{
			name: "a deployment quota beside an Anthropic test model",
			env:  r1Env(r1Hooks, map[string]string{"DISPATCH_TEST_MODELS": "gm-2=anthropic", "DISPATCH_MODEL_DEPLOYMENT_QUOTAS": "gm-2=1"}),
			want: []string{
				"DISPATCH_MODEL_DEPLOYMENT_QUOTAS: invalid",
				"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT: required",
				"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE: required",
				"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE: required",
			},
		},
		{
			name: "the reviewer's finding 4b: an azure group beside the stand-in and the tenant alone",
			env: r1Env(r1Hooks, map[string]string{
				"DISPATCH_TEST_MODEL_URL": r1StandIn, rd + "KIND": "azure", rd + "DEPLOYMENT": "grok-4.7", rd + "TOKENS_PER_MINUTE": "60000", "DISPATCH_AZURE_TENANT_ID": "tenant-id",
			}),
			want: []string{"DISPATCH_AZURE_TENANT_ID: conflict"},
		},
		{
			name: "the architect's case A: dev sign-in beside the issuer alone",
			env:  r1Env(r1DevSignIn, r1Set("DISPATCH_SIGNIN_ISSUER", r1SignInIssuer)),
			want: []string{"DISPATCH_SIGNIN_ISSUER: conflict"},
		},
		{
			name: "the architect's case B: dev sign-in beside the cancel key alone and a remote API base",
			env:  r1Env(r1DevSignIn, map[string]string{"DISPATCH_CANCEL_APP_PEM_B64": pem, "DISPATCH_GITHUB_API_BASE": "https://api.github.com"}),
			want: []string{"DISPATCH_CANCEL_APP_PEM_B64: conflict"}, binary: true,
		},
		{
			name: "both App keys beside dev sign-in and a remote API base",
			env: r1Env(r1DevSignIn, map[string]string{
				"DISPATCH_APP_CLIENT_ID": "Iv1.primary", "DISPATCH_APP_PEM_B64": pem,
				"DISPATCH_CANCEL_APP_PEM_B64": pem, "DISPATCH_GITHUB_API_BASE": "https://api.github.com",
			}),
			want: []string{"DISPATCH_APP_PEM_B64: conflict", "DISPATCH_CANCEL_APP_PEM_B64: conflict"},
		},
		{
			name: "the primary App key beside refused dev sign-in",
			env: r1Env(r1DevSignIn, map[string]string{
				"DISPATCH_DEV_SIGNIN": "yes", "DISPATCH_APP_CLIENT_ID": "Iv1.primary", "DISPATCH_APP_PEM_B64": pem, "DISPATCH_GITHUB_API_BASE": "https://api.github.com",
			}),
			want: []string{"DISPATCH_DEV_SIGNIN: invalid"},
		},
		{
			name: "the primary App key beside dev sign-in and a refused API base",
			env: r1Env(r1DevSignIn, map[string]string{
				"DISPATCH_APP_CLIENT_ID": "Iv1.primary", "DISPATCH_APP_PEM_B64": pem, "DISPATCH_GITHUB_API_BASE": "not-a-url",
			}),
			want: []string{"DISPATCH_GITHUB_API_BASE: invalid"},
		},
		{
			name: "a refused stand-in beside only an endpoint",
			env:  r1Env(r1Hooks, map[string]string{"DISPATCH_TEST_MODEL_URL": "stand-in", rd + "ENDPOINT": r1ModelEndpoint}),
			want: []string{"DISPATCH_TEST_MODEL_URL: invalid"},
		},
		{
			name: "a refused stand-in beside only a key file",
			env:  r1Env(r1Hooks, map[string]string{"DISPATCH_TEST_MODEL_URL": "stand-in", rd + "KEY_FILE": r1KeyFile}),
			want: []string{"DISPATCH_TEST_MODEL_URL: invalid"},
		},
		{
			name: "a refused stand-in beside only a scope",
			env:  r1Env(r1Hooks, map[string]string{"DISPATCH_TEST_MODEL_URL": "stand-in", rd + "SCOPE": "api://models/.default"}),
			want: []string{"DISPATCH_TEST_MODEL_URL: invalid"},
		},
		{
			name: "a non-enabling NATS flag leaves repository requirements unchanged",
			env:  map[string]string{"DISPATCH_NATS_DISABLED": "yes", "DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approval"},
			want: []string{"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: required", "DISPATCH_MERGE_WINDOW_WORKER_URL: required"},
		},
		{
			name: "open propagates from refused dev sign-in through IAP identity",
			env:  r1Env(r1DevSignIn, map[string]string{"DISPATCH_DEV_SIGNIN": "yes", "DISPATCH_IDENTITY": "iap"}),
			want: []string{"DISPATCH_DEV_SIGNIN: invalid"},
		},
		{
			name: "a refused repository list leaves the approval pair open",
			env:  map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "acme", "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approval"},
			want: []string{"DISPATCH_MERGE_WINDOW_REPOS: invalid"},
		},
		{
			name: "the cancel key's own refusal precedes a required App ID",
			env:  map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel", "DISPATCH_CANCEL_APP_PEM_B64": "not-a-key"},
			want: []string{"DISPATCH_CANCEL_APP_PEM_B64: invalid", "DISPATCH_CANCEL_APP_ID: required"},
		},
		{
			name: "the three report classes precede lexical order",
			env: r1Env(r1DevSignIn, map[string]string{
				"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel", "DISPATCH_CANCEL_APP_PEM_B64": "not-a-key", "DISPATCH_SIGNIN_ISSUER": googleIssuer,
			}),
			want: []string{"DISPATCH_CANCEL_APP_PEM_B64: invalid", "DISPATCH_SIGNIN_ISSUER: conflict", "DISPATCH_CANCEL_APP_ID: required"}, binary: true,
		},
		{
			name: "the reader cycle without a primary App",
			env: map[string]string{
				"DISPATCH_GITHUB_READ_BROKER_PROFILE": comparisonTestProfile, "DISPATCH_GITHUB_READ_REPOSITORY": comparisonTestRepo,
				"DISPATCH_GITHUB_READ_BROKER_SERVICE": comparisonTestService, "DISPATCH_GITHUB_API_BASE": "http://remote.example",
			},
			want: []string{"DISPATCH_GITHUB_API_BASE: invalid", "DISPATCH_AGENT_SECRETS_URL: required"}, binary: true,
		},
		{
			name: "the reader cycle with a primary App",
			env: map[string]string{
				"DISPATCH_GITHUB_READ_BROKER_PROFILE": comparisonTestProfile, "DISPATCH_GITHUB_READ_REPOSITORY": comparisonTestRepo,
				"DISPATCH_GITHUB_READ_BROKER_SERVICE": comparisonTestService, "DISPATCH_GITHUB_API_BASE": "http://remote.example",
				"DISPATCH_APP_CLIENT_ID": "Iv1.primary", "DISPATCH_APP_PEM_B64": pem,
			},
			want: []string{"DISPATCH_APP_PEM_B64: conflict", "DISPATCH_GITHUB_API_BASE: invalid", "DISPATCH_AGENT_SECRETS_URL: required"}, binary: true,
		},
		{
			name: "recorded-read finding 1: refused rules leave a rule-dependent ceiling open",
			env:  map[string]string{"DISPATCH_REVIEWER_RULES": "not-a-rule", rd + "TOKENS_PER_MINUTE": strconv.Itoa(leastChargedUnder(t, reviewer.DefaultRules))},
			want: []string{"DISPATCH_REVIEWER_RULES: invalid"},
		},
		{
			name: "recorded-read finding 2: malformed modes leave an independent size membership refusal",
			env: map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS": "acme/one", "DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_MODES": "malformed", "DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/two=2",
			},
			want: []string{"DISPATCH_MERGE_BOT_MODES: invalid", "DISPATCH_MERGE_BOT_GROUP_SIZES: invalid"},
		},
		{
			name: "recorded-read finding 3: malformed served origins leave the canonical frame collision",
			env: map[string]string{
				"DISPATCH_SERVER_URL": "https://dispatch.example", "DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://dispatch.example", "DISPATCH_SERVED_ORIGINS": "not-an-origin",
			},
			want: []string{"DISPATCH_SERVED_ORIGINS: invalid", "DISPATCH_CONVERSATION_FRAME_ORIGINS: conflict"},
		},
		{
			name: "recorded-read finding 4: a remote broker fence prevents a projected token read",
			env: r1Env(r1DevSignIn, map[string]string{
				"DISPATCH_GITHUB_READ_BROKER_PROFILE": comparisonTestProfile, "DISPATCH_GITHUB_READ_REPOSITORY": comparisonTestRepo,
				"DISPATCH_GITHUB_READ_BROKER_SERVICE": comparisonTestService, "DISPATCH_AGENT_SECRETS_URL": "https://secrets.example",
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": filepath.Join(t.TempDir(), "missing-projected-token"),
			}),
			want: []string{"DISPATCH_AGENT_SECRETS_URL: invalid"},
		},
		{
			name: "recorded-read finding 5: an unusable NATS seed keeps its boot setting name",
			env:  r1Set("NATS_NKEY_SEED", "not-an-nkey"),
			want: []string{"NATS_NKEY_SEED: invalid"}, binary: true,
		},
		{
			name: "the sign-in either-or requirement is one named problem",
			env: map[string]string{
				"DISPATCH_SIGNIN_CLIENT_ID": "dispatch-client", "DISPATCH_SIGNIN_CLIENT_SECRET": "client-secret-not-a-secret",
			},
			want: []string{"DISPATCH_SIGNIN_DOMAIN or DISPATCH_SIGNIN_GROUP: required", "DISPATCH_SIGNIN_ISSUER: required"},
		},
		{
			name: "recorded-read finding 5: conflicting NATS credentials keep both boot setting names",
			env:  map[string]string{"NATS_NKEY_SEED": seed, "NATS_SERVICE_TOKEN_FILE": token},
			want: []string{"NATS_NKEY_SEED: conflict", "NATS_SERVICE_TOKEN_FILE: conflict"},
		},
		{
			name: "a required broker URL opens its dependent IAM override",
			env: r1Env(r1Hooks, map[string]string{
				"DISPATCH_BROKER_PROXY_URL":    "http://127.0.0.1:3128",
				"DISPATCH_TEST_BROKER_IAM_URL": "http://127.0.0.1:8777",
			}),
			want: []string{"DISPATCH_BROKER_CA_FILE: required", "DISPATCH_BROKER_URL: required"},
		},
		{
			name: "a required model kind opens the Azure sign-in conflict without dropping companions",
			env:  r1Env(r1AzureSign, r1Set(rd+"ENDPOINT", r1ModelEndpoint)),
			want: []string{
				"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_KIND: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: required",
			},
		},
		{
			name: "a test-hooks value of 1 inside spaces leaves the hooks off for an azure test model",
			env:  map[string]string{"DISPATCH_TEST_HOOKS": " 1 ", testModelsSetting: "gm-1=azure"},
			want: []string{"DISPATCH_TEST_MODELS: invalid"}, binary: true,
		},
		{
			name: "a test-hooks value of 1 with a trailing space leaves the hooks off for an azure test model",
			env:  map[string]string{"DISPATCH_TEST_HOOKS": "1 ", testModelsSetting: "gm-1=azure"},
			want: []string{"DISPATCH_TEST_MODELS: invalid"}, binary: true,
		},
		{
			name: "a test-hooks value of 1 after a tab leaves the hooks off for an azure test model",
			env:  map[string]string{"DISPATCH_TEST_HOOKS": "\t1", testModelsSetting: "gm-1=azure"},
			want: []string{"DISPATCH_TEST_MODELS: invalid"}, binary: true,
		},
		{
			name: "the NATS-disabled gate refuses no SOCKS proxy beside no remote permission",
			env:  map[string]string{"DISPATCH_NATS_DISABLED": "1", "ENVOY_NATS_SOCKS5_PROXY": "127.0.0.1:1055"},
			want: []string{}, binary: true,
		},
		{
			name: "the NATS-disabled gate refuses no SOCKS proxy that is not host:port",
			env:  map[string]string{"DISPATCH_NATS_DISABLED": "1", "ENVOY_NATS_SOCKS5_PROXY": "127.0.0.1"},
			want: []string{}, binary: true,
		},
		{
			name: "a seed file that is not there beside disabled NATS",
			env:  map[string]string{"DISPATCH_NATS_DISABLED": "1", "NATS_NKEY_SEED_FILE": filepath.Join(t.TempDir(), "missing-seed")},
			want: []string{"NATS_NKEY_SEED_FILE: it does not exist"}, binary: true,
		},
		{
			name: "a token file that is not there takes no part in the audience and seed conflict",
			env: map[string]string{
				"NATS_SERVICE_TOKEN_FILE": filepath.Join(t.TempDir(), "missing-service-token"), "NATS_SERVICE_GOOGLE_AUDIENCE": "audience", "NATS_NKEY_SEED": seed,
			},
			want: []string{"NATS_NKEY_SEED: conflict", "NATS_SERVICE_GOOGLE_AUDIENCE: conflict", "NATS_SERVICE_TOKEN_FILE: invalid"}, binary: true,
		},
		{
			name: "a seed file that is empty",
			env:  r1Set("NATS_NKEY_SEED_FILE", writeFile(t, "empty-nats-seed", "")),
			want: []string{"NATS_NKEY_SEED_FILE: empty"}, binary: true,
		},
		{
			name: "service-account entries that name no issuer beside named issuers",
			env: map[string]string{
				"DISPATCH_OIDC_ISSUER":                "oidc=https://oidc.example",
				"DISPATCH_OIDC_AUDIENCE":              "dispatch",
				"DISPATCH_PROJECT_REPOSITORY_READERS": "system:serviceaccount:example:reader",
				"DISPATCH_SESSION_MOVE_CONSUMERS":     "system:serviceaccount:example:reader",
				"DISPATCH_ACCESS_ACCOUNTS":            "system:serviceaccount:example:reader",
			},
			want: []string{"DISPATCH_ACCESS_ACCOUNTS: invalid", "DISPATCH_PROJECT_REPOSITORY_READERS: invalid", "DISPATCH_SESSION_MOVE_CONSUMERS: invalid"}, binary: true,
		},
		{
			name: "a NATS list that ends in an empty entry beside remote NATS",
			env:  map[string]string{"NATS_URLS": "nats://nats.example:4222,", "ENVOY_ALLOW_REMOTE_NATS": "1"},
			want: []string{"NATS_URLS: invalid"}, binary: true,
		},
		{
			name: "an empty home is refused, and no app.json is read in its place",
			env:  map[string]string{"HOME": ""},
			want: []string{"HOME: invalid"},
		},
		{
			name: "pre-read finding 1: a key in app.json beside dev sign-in and a refused API base",
			env: r1Env(r1DevSignIn, map[string]string{
				"HOME":                     filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(writeFile(t, filepath.Join(".local", "share", "dispatch", "app.json"), `{"clientId":"Iv1.file","pem":"app private key"}`))))),
				"DISPATCH_GITHUB_API_BASE": "not-a-url",
			}),
			want: []string{"DISPATCH_GITHUB_API_BASE: invalid", "DISPATCH_APP_CLIENT_ID: conflict"}, binary: true,
		},
		{
			name: "pre-read finding 1: a trusted API base beside the cancel key and a reader without its profile under dev sign-in",
			env: r1Env(r1DevSignIn, map[string]string{
				"DISPATCH_CANCEL_APP_PEM_B64": pem, "DISPATCH_GITHUB_API_BASE": "https://api.github.com",
				gitHubReadRepositorySetting: comparisonTestRepo, gitHubReadServiceSetting: comparisonTestService,
			}),
			want: []string{"DISPATCH_CANCEL_APP_PEM_B64: conflict", "DISPATCH_GITHUB_READ_BROKER_PROFILE: required"}, binary: true,
		},
		{
			name: "pre-read finding 1: a trusted API base beside both App keys and a reader without its profile under dev sign-in",
			env: r1Env(r1DevSignIn, map[string]string{
				"DISPATCH_APP_CLIENT_ID": "Iv1.primary", "DISPATCH_APP_PEM_B64": pem,
				"DISPATCH_CANCEL_APP_PEM_B64": pem, "DISPATCH_GITHUB_API_BASE": "https://api.github.com",
				gitHubReadRepositorySetting: comparisonTestRepo, gitHubReadServiceSetting: comparisonTestService,
			}),
			want: []string{"DISPATCH_APP_PEM_B64: conflict", "DISPATCH_CANCEL_APP_PEM_B64: conflict", "DISPATCH_GITHUB_READ_BROKER_PROFILE: required"}, binary: true,
		},
		{
			name: "E1: a refused repository beside an untrusted broker URL keeps the reads and the URL open",
			env:  map[string]string{"DISPATCH_AGENT_SECRETS_URL": "http://secrets.example", gitHubReadRepositorySetting: "not-a-repository"},
			want: []string{"DISPATCH_GITHUB_READ_REPOSITORY: invalid"}, binary: true,
		},
		{
			name: "E2: a repository beside an untrusted broker URL requires the profile and the service",
			env:  map[string]string{"DISPATCH_AGENT_SECRETS_URL": "http://secrets.example", gitHubReadRepositorySetting: comparisonTestRepo},
			want: []string{"DISPATCH_GITHUB_READ_BROKER_PROFILE: required", "DISPATCH_GITHUB_READ_BROKER_SERVICE: required"}, binary: true,
		},
		{
			name: "E3: a repository and a profile beside an untrusted broker URL require the service",
			env: map[string]string{
				"DISPATCH_AGENT_SECRETS_URL": "http://secrets.example", gitHubReadRepositorySetting: comparisonTestRepo, gitHubReadProfileSetting: comparisonTestProfile,
			},
			want: []string{"DISPATCH_GITHUB_READ_BROKER_SERVICE: required"}, binary: true,
		},
		{
			name: "E1 with the repository unset: an untrusted broker URL beside no reads requires its token file",
			env:  map[string]string{"DISPATCH_AGENT_SECRETS_URL": "http://secrets.example"},
			want: []string{"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: required"}, binary: true,
		},
		{
			name: "the domain's issuer conflict stays owed beside the sign-in members it requires",
			env:  map[string]string{"DISPATCH_SIGNIN_DOMAIN": "example.com", "DISPATCH_SIGNIN_ISSUER": "https://issuer.example"},
			want: []string{"DISPATCH_SIGNIN_DOMAIN: conflict", "DISPATCH_SIGNIN_CLIENT_ID: required", "DISPATCH_SIGNIN_CLIENT_SECRET: required"}, binary: true,
		},
		{
			name: "Rewrite and Define's key-file conflict stays owed beside the azure group's requirements",
			env:  map[string]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND": "azure", "DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE": r1KeyFile},
			want: []string{
				"DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE: conflict",
				"DISPATCH_AZURE_CLIENT_ID: required",
				"DISPATCH_AZURE_FEDERATED_TOKEN_FILE: required",
				"DISPATCH_AZURE_TENANT_ID: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: required",
			}, binary: true,
		},
		{
			name: "the tenant beside an incomplete azure Rewrite and Define group is not named",
			env:  map[string]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND": "azure", "DISPATCH_AZURE_TENANT_ID": "tenant-id"},
			want: []string{
				"DISPATCH_AZURE_CLIENT_ID: required",
				"DISPATCH_AZURE_FEDERATED_TOKEN_FILE: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: required",
			}, binary: true,
		},
		{
			name: "the tenant beside a refused quota of an unkinded Rewrite and Define group stays open",
			env:  map[string]string{"DISPATCH_AZURE_TENANT_ID": "tenant-id", "DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE": "abc"},
			want: []string{"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: invalid"}, binary: true,
		},
		{
			name: "the broker's IAM URL beside a refused proxy and no broker URL stays open",
			env: map[string]string{
				"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_BROKER_IAM_URL": "http://127.0.0.1:8777", "DISPATCH_BROKER_PROXY_URL": "secrets.internal.example:3128",
			},
			want: []string{"DISPATCH_BROKER_PROXY_URL: invalid"}, binary: true,
		},
		{
			name: "a key file held open by a refused kind still requires the rest of the group",
			env:  map[string]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND": "anthropics", "DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE": r1KeyFile},
			want: []string{
				"DISPATCH_REWRITE_DEFINE_MODEL_KIND: invalid",
				"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT: required",
				"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: required",
			}, binary: true,
		},
		{
			name: "a sign-in group held open by a refused issuer still requires the client",
			env:  map[string]string{"DISPATCH_SIGNIN_ISSUER": r1SignInIssuer + "?tenant=1", "DISPATCH_SIGNIN_GROUP": "dispatch-members"},
			want: []string{"DISPATCH_SIGNIN_ISSUER: invalid", "DISPATCH_SIGNIN_CLIENT_ID: required", "DISPATCH_SIGNIN_CLIENT_SECRET: required"}, binary: true,
		},
		{
			name: "a domain whose issuer conflict waits on a malformed issuer still requires the client",
			env:  map[string]string{"DISPATCH_SIGNIN_ISSUER": r1SignInIssuer + "?tenant=1", "DISPATCH_SIGNIN_DOMAIN": "example.com"},
			want: []string{"DISPATCH_SIGNIN_ISSUER: invalid", "DISPATCH_SIGNIN_CLIENT_ID: required", "DISPATCH_SIGNIN_CLIENT_SECRET: required"}, binary: true,
		},
		{
			name: "a group and a domain that refuse each other still require the issuer and the client",
			env:  map[string]string{"DISPATCH_SIGNIN_DOMAIN": "example.com", "DISPATCH_SIGNIN_GROUP": "dispatch-members"},
			want: []string{
				"DISPATCH_SIGNIN_DOMAIN: conflict",
				"DISPATCH_SIGNIN_GROUP: conflict",
				"DISPATCH_SIGNIN_CLIENT_ID: required",
				"DISPATCH_SIGNIN_CLIENT_SECRET: required",
				"DISPATCH_SIGNIN_ISSUER: required",
			}, binary: true,
		},
		{
			name: "an endpoint every kind refuses, beside a malformed kind, requires no deployment or quota",
			env:  map[string]string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND": "azur", "DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT": "http://models.example"},
			want: []string{"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT: invalid", "DISPATCH_REWRITE_DEFINE_MODEL_KIND: invalid"}, binary: true,
		},
		{
			name: "a privacy-store pair naming two stores is refused beside a malformed issuer",
			env: map[string]string{
				"DISPATCH_OIDC_ISSUER": "https://oidc.example?bad=1", "DISPATCH_OIDC_AUDIENCE": "dispatch",
				"DISPATCH_PRIVACY_STORES": "archive/system:serviceaccount:example:reader,backup/system:serviceaccount:example:reader",
			},
			want: []string{"DISPATCH_OIDC_ISSUER: invalid", "DISPATCH_PRIVACY_STORES: invalid"}, binary: true,
		},
		{
			name: "entries no repair of a repository list refused beside a disabled NATS can admit are refused",
			env: map[string]string{
				"DISPATCH_NATS_DISABLED": "1", "DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_CI_GATE": "acme/other",
				"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/other=4", "DISPATCH_MERGE_BOT_MODES": "acme/other=print",
				"DISPATCH_MERGE_BOT_STACKS": "acme/other", "DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/other=2",
			},
			want: []string{
				"DISPATCH_MERGE_BOT_GROUP_SIZES: invalid", "DISPATCH_MERGE_BOT_MODES: invalid", "DISPATCH_MERGE_BOT_STACKS: invalid",
				"DISPATCH_MERGE_WINDOW_CI_GATE: invalid", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS: invalid", "DISPATCH_MERGE_WINDOW_REPOS: invalid",
			}, binary: true,
		},
		{
			name: "entries beside a malformed repository list and a disabled NATS are judged against no repository",
			env: map[string]string{
				"DISPATCH_NATS_DISABLED": "1", "DISPATCH_MERGE_WINDOW_REPOS": "acme", "DISPATCH_MERGE_WINDOW_CI_GATE": "acme/other",
				"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/other=4", "DISPATCH_MERGE_BOT_MODES": "acme/other=print",
				"DISPATCH_MERGE_BOT_STACKS": "acme/other", "DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/other=2",
				"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approval", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "12345",
			},
			want: []string{
				"DISPATCH_MERGE_WINDOW_REPOS: invalid", "DISPATCH_MERGE_BOT_GROUP_SIZES: invalid", "DISPATCH_MERGE_BOT_MODES: invalid", "DISPATCH_MERGE_BOT_STACKS: invalid",
				"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: invalid", "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK: invalid",
				"DISPATCH_MERGE_WINDOW_CI_GATE: invalid", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS: invalid",
			}, binary: true,
		},
		{
			name: "entries a well-formed repository list beside a disabled NATS names are accepted",
			env: map[string]string{
				"DISPATCH_NATS_DISABLED": "1", "DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/widgets=4",
				"DISPATCH_MERGE_BOT_STACKS": "acme/widgets",
			},
			want: []string{"DISPATCH_MERGE_WINDOW_REPOS: invalid"}, binary: true,
		},
		{
			name: "DISPATCH_PRIVACY_STORES naming an issuer outside the issuer-name form is refused beside a refused issuer",
			env:  map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_PRIVACY_STORES": "archive/reader=oidc,backup/reader= oidc"},
			want: []string{"DISPATCH_PRIVACY_STORES: invalid", "DISPATCH_OIDC_ISSUER: required"}, binary: true,
		},
		{
			name: "DISPATCH_ACCESS_ACCOUNTS naming an issuer outside the issuer-name form is refused beside a refused issuer",
			env:  map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_ACCESS_ACCOUNTS": "reader=OIDC"},
			want: []string{"DISPATCH_ACCESS_ACCOUNTS: invalid", "DISPATCH_OIDC_ISSUER: required"}, binary: true,
		},
		{
			name: "DISPATCH_PROJECT_REPOSITORY_READERS naming an issuer outside the issuer-name form is refused beside a refused issuer",
			env:  map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_PROJECT_REPOSITORY_READERS": "reader=OIDC"},
			want: []string{"DISPATCH_PROJECT_REPOSITORY_READERS: invalid", "DISPATCH_OIDC_ISSUER: required"}, binary: true,
		},
		{
			name: "DISPATCH_SESSION_MOVE_CONSUMERS naming an issuer outside the issuer-name form is refused beside a refused issuer",
			env:  map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_SESSION_MOVE_CONSUMERS": "reader=OIDC"},
			want: []string{"DISPATCH_SESSION_MOVE_CONSUMERS: invalid", "DISPATCH_OIDC_ISSUER: required"}, binary: true,
		},
		{
			name: "DISPATCH_PRIVACY_STORES mixing bare and named entries is refused beside a refused issuer",
			env:  map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_PRIVACY_STORES": "archive/reader,backup/writer=oidc"},
			want: []string{"DISPATCH_PRIVACY_STORES: invalid", "DISPATCH_OIDC_ISSUER: required"}, binary: true,
		},
		{
			name: "DISPATCH_ACCESS_ACCOUNTS mixing bare and named entries is refused beside a refused issuer",
			env:  map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_ACCESS_ACCOUNTS": "reader,writer=oidc"},
			want: []string{"DISPATCH_ACCESS_ACCOUNTS: invalid", "DISPATCH_OIDC_ISSUER: required"}, binary: true,
		},
		{
			name: "DISPATCH_PROJECT_REPOSITORY_READERS mixing bare and named entries is refused beside a refused issuer",
			env:  map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_PROJECT_REPOSITORY_READERS": "reader writer=oidc"},
			want: []string{"DISPATCH_PROJECT_REPOSITORY_READERS: invalid", "DISPATCH_OIDC_ISSUER: required"}, binary: true,
		},
		{
			name: "DISPATCH_SESSION_MOVE_CONSUMERS mixing bare and named entries is refused beside a refused issuer",
			env:  map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_SESSION_MOVE_CONSUMERS": "reader writer=oidc"},
			want: []string{"DISPATCH_SESSION_MOVE_CONSUMERS: invalid", "DISPATCH_OIDC_ISSUER: required"}, binary: true,
		},
		{
			name: "a mixed list and an issuer reference outside the issuer-name form are both own-value refusals, ranked by name",
			env: map[string]string{
				"DISPATCH_OIDC_ISSUER": "oidc=https://oidc.example", "DISPATCH_OIDC_AUDIENCE": "dispatch",
				"DISPATCH_PROJECT_REPOSITORY_READERS": "reader writer=oidc", "DISPATCH_SESSION_MOVE_CONSUMERS": "watch=OIDC",
			},
			want: []string{"DISPATCH_PROJECT_REPOSITORY_READERS: invalid", "DISPATCH_SESSION_MOVE_CONSUMERS: invalid"}, binary: true,
		},
		{
			name: "two privacy stores whose subjects differ only in spacing are two accounts, as authorization reads them",
			env: map[string]string{
				"DISPATCH_OIDC_ISSUER": "first=https://oidc.example", "DISPATCH_OIDC_AUDIENCE": "dispatch",
				"DISPATCH_PRIVACY_STORES": "archive/reader=first,backup/reader =first",
			},
			want: []string{}, binary: true,
		},
		{
			name: "processes whose connections pass the budget are one conflict of both settings",
			env:  map[string]string{"DISPATCH_CONNECTION_BUDGET": "1", "DISPATCH_CONNECTION_PROCESSES": "2"},
			want: []string{"DISPATCH_CONNECTION_BUDGET: conflict", "DISPATCH_CONNECTION_PROCESSES: conflict"}, binary: true,
		},
		{
			name: "a relative config home is refused beside no home",
			env:  map[string]string{"HOME": r1Unset, "XDG_CONFIG_HOME": "relative"},
			want: []string{"HOME: invalid", "XDG_CONFIG_HOME: invalid"},
		},
		{
			name: "a CI gate requires the broker",
			env: map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_WINDOW_CI_GATE": "acme/widgets",
			},
			want: []string{"DISPATCH_BROKER_CA_FILE: required", "DISPATCH_BROKER_PROXY_URL: required", "DISPATCH_BROKER_URL: required"}, binary: true,
		},
		{
			name: "a missing key file beside part of the keyless sign-in under the azure embedder requires the rest of the sign-in",
			env: map[string]string{
				"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "60000",
				"DISPATCH_AZURE_CLIENT_ID": "client-id", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": r1TokenFile,
				"DISPATCH_AZURE_EMBED_KEY_FILE": filepath.Join(t.TempDir(), "missing-key"),
			},
			want: []string{"DISPATCH_AZURE_EMBED_KEY_FILE: it does not exist", "DISPATCH_AZURE_TENANT_ID: required"}, binary: true,
		},
		{
			name: "a readable key file beside part of the keyless sign-in under the azure embedder is the key file's conflict",
			env: map[string]string{
				"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "60000",
				"DISPATCH_AZURE_CLIENT_ID": "client-id", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": r1TokenFile,
				"DISPATCH_AZURE_EMBED_KEY_FILE": writeFile(t, "embed-key", "embed-key\n"),
			},
			want: []string{"DISPATCH_AZURE_EMBED_KEY_FILE: conflict", "DISPATCH_AZURE_TENANT_ID: required"}, binary: true,
		},
		{
			name: "a sign-in group held open by a refused domain still requires the rest of the sign-in",
			env:  map[string]string{"DISPATCH_SIGNIN_DOMAIN": "Example.com", "DISPATCH_SIGNIN_GROUP": "dispatch-members"},
			want: []string{
				"DISPATCH_SIGNIN_DOMAIN: invalid",
				"DISPATCH_SIGNIN_CLIENT_ID: required",
				"DISPATCH_SIGNIN_CLIENT_SECRET: required",
				"DISPATCH_SIGNIN_ISSUER: required",
			}, binary: true,
		},
		{
			name: "pre-read finding 1: a listen host on every interface beside a refused port under dev sign-in",
			env:  r1Env(r1DevSignIn, map[string]string{"DISPATCH_LISTEN_HOST": "0.0.0.0", "DISPATCH_PORT": "http"}),
			want: []string{"DISPATCH_PORT: invalid", "DISPATCH_LISTEN_HOST: invalid"}, binary: true,
		},
		{
			name: "pre-read finding 1: a sole-kind group's key file beside a refused kind",
			env: map[string]string{
				"DISPATCH_COMMAND_BAR_MODEL_KIND":     "bogus",
				"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE": writeFile(t, "command-bar-key", "fixture-key\n"),
			},
			want: []string{
				"DISPATCH_COMMAND_BAR_MODEL_KIND: invalid",
				"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT: required",
				"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT: required",
				"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE: required",
			},
			binary: true,
		},
		{
			name: "pre-read finding 1: a refused stand-in beside the tenant alone and no azure reader",
			env:  map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MODEL_URL": "not-a-url", "DISPATCH_AZURE_TENANT_ID": "tenant-id"},
			want: []string{"DISPATCH_TEST_MODEL_URL: invalid", "DISPATCH_AZURE_TENANT_ID: conflict"}, binary: true,
		},
		{
			name: "a stand-in URL of no usable form with the hooks off is refused by its own value",
			env:  map[string]string{"DISPATCH_TEST_MODEL_URL": "not-a-url", "DISPATCH_TRUSTED_PROXY_RANGES": "not-a-range"},
			want: []string{"DISPATCH_TEST_MODEL_URL: invalid", "DISPATCH_TRUSTED_PROXY_RANGES: invalid"}, binary: true,
		},
		{
			name: "a loopback server URL beside refused dev sign-in keeps a served origin on its host refused",
			env:  map[string]string{"DISPATCH_DEV_SIGNIN": "yes", "DISPATCH_SERVER_URL": devSignInOrigin, "DISPATCH_SERVED_ORIGINS": "http://127.0.0.1:8800"},
			want: []string{"DISPATCH_DEV_SIGNIN: invalid", "DISPATCH_SERVED_ORIGINS: conflict"}, binary: true,
		},
		{
			name: "a loopback inherited socket beside refused dev sign-in keeps another listen host's conflict",
			env:  map[string]string{"DISPATCH_DEV_SIGNIN": "yes", "DISPATCH_LISTEN_FD": loopbackFD, "DISPATCH_LISTEN_HOST": "0.0.0.0"},
			want: []string{"DISPATCH_DEV_SIGNIN: invalid", "DISPATCH_LISTEN_HOST: conflict"},
		},
		{
			name: "a loopback broker URL beside refused dev sign-in still requires its token file",
			env:  map[string]string{"DISPATCH_DEV_SIGNIN": "yes", "DISPATCH_AGENT_SECRETS_URL": "http://127.0.0.1:8787"},
			want: []string{"DISPATCH_DEV_SIGNIN: invalid", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: required"}, binary: true,
		},
		{
			name: "a shared dev key of whitespace beside no dev sign-in",
			env:  map[string]string{"DISPATCH_DEV_SIGNIN_SHARED_KEY": " "},
			want: []string{"DISPATCH_DEV_SIGNIN_SHARED_KEY: conflict"}, binary: true,
		},
		{
			name: "hook-gated values refused by their own form and bounds beside the hooks off",
			env:  r1HookGatedRefusals(t, map[string]string{}),
			want: r1HookGatedWant, binary: true,
		},
		{
			name: "hook-gated values refused by their own form and bounds beside the hooks on",
			env:  r1HookGatedRefusals(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}),
			want: r1HookGatedWant, binary: true,
		},
	}
}

var r1HookGatedWant = []string{
	"DISPATCH_TEST_COVERAGE_FILL_FAILURES: invalid",
	"DISPATCH_TEST_CUTOVER_HOLD_DIR: invalid",
	"DISPATCH_TEST_DELIVERY_COMMIT: invalid",
	"DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE: invalid",
	"DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD: invalid",
	"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD: invalid",
	"DISPATCH_TEST_POOL_BUDGET: invalid",
	"DISPATCH_TEST_SETTLE_DELAY: invalid",
	"DISPATCH_TRUSTED_PROXY_RANGES: invalid",
}

func r1HookGatedRefusals(t *testing.T, hooks map[string]string) map[string]string {
	t.Helper()
	return r1Env(hooks, map[string]string{
		"DISPATCH_TEST_COVERAGE_FILL_FAILURES":           "0",
		"DISPATCH_TEST_CUTOVER_HOLD_DIR":                 "relative",
		"DISPATCH_TEST_DELIVERY_COMMIT":                  "maybe",
		"DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE": "90s",
		"DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD":       "61s",
		"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD":            "-1",
		"DISPATCH_TEST_POOL_BUDGET":                      "x",
		"DISPATCH_TEST_SETTLE_DELAY":                     "soon",
		"DISPATCH_TRUSTED_PROXY_RANGES":                  "not-a-range",
	})
}

func TestServingBootStartsBesideAnUnknownDispatchVariable(t *testing.T) {
	t.Parallel()
	const unknown = "DISPATCH_SIGNIN_OUTSIDE"
	values := r1Infrastructure161Environment(t)
	if _, err := resolveBootConfig(envGetter(values)); err != nil {
		t.Fatalf("serving boot refuses envoy-infra-v16.1.0's environment: %v", err)
	}
	found := r1ConfigCheck(values)
	if !slices.ContainsFunc(found, func(problem settingProblem) bool { return problem.Name == unknown && problem.Class == "unknown" }) {
		t.Errorf("config check does not identify the unread production variable %s:\n%s", unknown, r1List(found))
	}
}

func r1Infrastructure161Environment(t *testing.T) map[string]string {
	t.Helper()
	seed, _ := testnats.User(t)
	return map[string]string{
		"HOME":                              t.TempDir(),
		"XDG_CONFIG_HOME":                   t.TempDir(),
		"DATABASE_URL":                      "postgres://dispatch@127.0.0.1:5432/dispatch",
		"DISPATCH_AGENT_TOKEN":              "agent-token",
		"DISPATCH_SIGNING_KEY":              "fixture-signing-key",
		"DISPATCH_PUSH_VAPID_KEY":           "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE",
		"DISPATCH_SIGNIN_CLIENT_SECRET":     "client-secret-not-a-secret",
		"DISPATCH_SIGNIN_ISSUER":            googleIssuer,
		"DISPATCH_SIGNIN_CLIENT_ID":         "example-client-id",
		"DISPATCH_SIGNIN_DOMAIN":            "example.com",
		"DISPATCH_SIGNIN_WORKSPACE_DOMAINS": "example.net,example.org",
		"DISPATCH_SIGNIN_OUTSIDE":           "1",
		"DISPATCH_OUTSIDE_ORIGIN":           "https://dispatch-outside.example.com",
		"DISPATCH_SIGNIN_PASSKEY":           "1",
		"DISPATCH_SERVER_URL":               "https://example-dispatch.example-tailnet.ts.net",
		"DISPATCH_LISTEN_HOST":              "0.0.0.0",
		"DISPATCH_NATIVE_REMOVAL_STEP":      "off",
		"NATS_URLS":                         "nats://example-hub.example-tailnet.ts.net:4222",
		"ENVOY_ALLOW_REMOTE_NATS":           "1",
		"NATS_NKEY_SEED_FILE":               writeFile(t, "nats-seed", seed),
		"ENVOY_NATS_SOCKS5_PROXY":           "example-dispatch-tailnet.dispatch.svc.cluster.local:1055",
		"ENVOY_URL":                         "http://example-dispatch-listener.dispatch.svc.cluster.local:9020",
		"ENVOY_ACCOUNT_TOKEN_FILE":          "/var/run/secrets/envoy-listener/token",
		"ENVOY_TOKEN":                       "envoy-token",
	}
}

func TestConfigCheckGeneratedRowsMatchTheBinary(t *testing.T) {
	t.Parallel()
	rows := append(r1Named(t), r1Case{
		name:   "envoy-infra-v16.1.0's rendered environment",
		env:    r1Infrastructure161Environment(t),
		want:   []string{"DISPATCH_OUTSIDE_ORIGIN: unknown", "DISPATCH_SIGNIN_OUTSIDE: unknown", "DISPATCH_SIGNIN_PASSKEY: unknown"},
		binary: true,
	})
	for _, tc := range rows {
		if !tc.binary {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := r1Env(r1Base(t), tc.env)
			r1CheckExpected(t, r1ConfigCheck(env), tc.want)
			code, stdout, stderr := runReleaseCommand(t, env, "config", "check")
			wantCode, wantStdout := 0, "config check: OK\n"
			if len(tc.want) > 0 {
				wantCode, wantStdout = 1, ""
			}
			wantStderr := strings.Join(tc.want, "\n")
			if wantStderr != "" {
				wantStderr += "\n"
			}
			if code != wantCode || stdout != wantStdout || stderr != wantStderr {
				t.Errorf("binary exit=%d stdout=%q stderr=%q; want exit=%d stdout=%q stderr=%q", code, stdout, stderr, wantCode, wantStdout, wantStderr)
			}
			for name, value := range env {
				if len(value) >= 8 && (strings.Contains(stdout, value) || strings.Contains(stderr, value)) {
					t.Errorf("config check output leaks the value of %s", name)
				}
			}
		})
	}
}

func TestTheFixTableRepairsEachServiceAccountListAndARemoteNATSList(t *testing.T) {
	t.Parallel()
	accepted := r1AcceptedValues(t, r1Groups(t))
	base := r1Base(t)
	lists := map[string]string{
		"DISPATCH_OIDC_ISSUER":                "oidc=https://oidc.example",
		"DISPATCH_OIDC_AUDIENCE":              "dispatch",
		"DISPATCH_PROJECT_REPOSITORY_READERS": "system:serviceaccount:example:reader",
		"DISPATCH_SESSION_MOVE_CONSUMERS":     "system:serviceaccount:example:reader",
		"DISPATCH_ACCESS_ACCOUNTS":            "system:serviceaccount:example:reader",
	}
	remoteNATS := map[string]string{"NATS_URLS": "nats://nats.example:4222,", "ENVOY_ALLOW_REMOTE_NATS": "1"}
	for _, row := range []struct {
		env           map[string]string
		target, value string
	}{
		{lists, "DISPATCH_PROJECT_REPOSITORY_READERS", "system:serviceaccount:example:reader=oidc"},
		{lists, "DISPATCH_SESSION_MOVE_CONSUMERS", "system:serviceaccount:example:reader=oidc"},
		{lists, "DISPATCH_ACCESS_ACCOUNTS", "system:serviceaccount:example:reader=oidc"},
		{remoteNATS, "NATS_URLS", "nats://nats.example:4222"},
	} {
		t.Run(row.target, func(t *testing.T) {
			t.Parallel()
			fix := r1Fix{name: row.target, value: row.value}
			if !slices.Contains(r1Fixes(t, row.target, accepted), fix) {
				t.Fatalf("the proof never tries %s", r1FixText(fix.name, fix.value))
			}
			env := r1Env(base, row.env)
			found := r1ConfigCheck(env)
			index := slices.IndexFunc(found, func(problem settingProblem) bool { return problem.Name == row.target })
			if index < 0 {
				t.Fatalf("config check does not refuse %s:\n%s", row.target, r1EnvList(env))
			}
			if after := r1ConfigJudged(r1Env(env, r1Set(fix.name, fix.value))); !r1AcceptedFix(found[index], fix, after) {
				t.Errorf("%s does not qualify as a repair of %s (%s):\n%s", r1FixText(fix.name, fix.value), found[index].Name, found[index].Class, r1List(after.found))
			}
		})
	}
}

func TestAnAbsentSettingBesideARefusedOneIsAccepted(t *testing.T) {
	t.Parallel()
	base := r1Base(t)
	for _, row := range []struct {
		name    string
		refused map[string]string
		absent  []string
	}{
		{"the process count beside a refused budget", map[string]string{"DISPATCH_CONNECTION_BUDGET": "0"}, []string{"DISPATCH_CONNECTION_PROCESSES"}},
		{"the pod view's settings beside a refused project", map[string]string{podViewProjectSetting: "invalid_project"}, []string{
			podViewLocationsSetting, podViewEvictionsSetting, podViewOOMKillsSetting, podViewDiskVolumeSetting, podViewSpendTableSetting, podViewCallsTableSetting,
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			judgments := r1ConfigJudged(r1Env(base, row.refused)).judgments
			for name := range row.refused {
				if state := judgments.valueStates[name]; state != judgmentRefused {
					t.Errorf("%s ordinary state = %v; want refused", name, state)
				}
			}
			for _, name := range row.absent {
				if state, judged := judgments.valueStates[name]; !judged || state != judgmentAccepted {
					t.Errorf("%s ordinary state = %v (judged %t); want accepted: unset, it reads no refused setting", name, state, judged)
				}
			}
		})
	}
}

func TestAMessageArgumentIsNoReadOfTheVerdict(t *testing.T) {
	t.Parallel()
	base := r1Base(t)
	for _, row := range []struct {
		name, judged string
		env          map[string]string
		unread       []string
	}{
		{"the port in a remote listen host's refusal", "DISPATCH_LISTEN_HOST", r1Env(r1DevSignIn, map[string]string{"DISPATCH_LISTEN_HOST": "0.0.0.0", "DISPATCH_PORT": "8080"}), []string{"DISPATCH_PORT"}},
		{"the sign-in members a conflict with a key lists", "DISPATCH_AZURE_TENANT_ID", r1Env(r1AzureSign, r1Set("DISPATCH_AZURE_EMBED_KEY", "embed-key")), []string{"DISPATCH_AZURE_CLIENT_ID", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			refused := false
			for _, check := range r1ConfigJudged(r1Env(base, row.env)).judgments.checks {
				if check.name != row.judged || check.err == nil {
					continue
				}
				refused = true
				for _, name := range row.unread {
					if slices.Contains(check.reads, name) {
						t.Errorf("the refusal %q of %s records a read of %s, which only its words use", check.err, row.judged, name)
					}
				}
			}
			if !refused {
				t.Fatalf("%s is not refused in %s", row.judged, r1EnvList(r1Env(base, row.env)))
			}
		})
	}
}

func TestConfigCheckReadsNoAppFileWithoutAHome(t *testing.T) {
	t.Parallel()
	cmd := releaseCommand(t, nil, "config", "check")
	cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool { return strings.HasPrefix(entry, "HOME=") })
	if err := syscall.Mkfifo(filepath.Join(cmd.Dir, "app.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	exited := make(chan error, 1)
	go func() { exited <- cmd.Run() }()
	if _, finished := testwait.Within(exited, time.Minute); !finished {
		_ = cmd.Process.Kill()
		t.Fatalf("config check did not finish within a minute: it opened ./app.json, a FIFO that no writer serves (killed: %v)", <-exited)
	}
	const want = "HOME: invalid\n"
	if code := cmd.ProcessState.ExitCode(); code != 1 || stdout.String() != "" || stderr.String() != want {
		t.Errorf("binary exit=%d stdout=%q stderr=%q; want exit=1 stdout=\"\" stderr=%q", code, stdout.String(), stderr.String(), want)
	}
}

func TestConfigCheckKeepsAnotherListenHostsConflictBesideALoopbackInheritedSocket(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on loopback: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	socket, err := listener.(*net.TCPListener).File()
	if err != nil {
		t.Fatalf("take the listening socket's descriptor: %v", err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	cmd := releaseCommand(t, map[string]string{"DISPATCH_DEV_SIGNIN": "yes", "DISPATCH_LISTEN_FD": "3", "DISPATCH_LISTEN_HOST": "0.0.0.0"}, "config", "check")
	cmd.ExtraFiles = []*os.File{socket}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	_ = cmd.Run()
	const want = "DISPATCH_DEV_SIGNIN: invalid\nDISPATCH_LISTEN_HOST: conflict\n"
	if code := cmd.ProcessState.ExitCode(); code != 1 || stdout.String() != "" || stderr.String() != want {
		t.Errorf("binary exit=%d stdout=%q stderr=%q; want exit=1 stdout=\"\" stderr=%q", code, stdout.String(), stderr.String(), want)
	}
}
