package api

import (
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// roleCatalog is which names are roles of an issue and which phases each of Legion's roles works,
// as the daemon's owners say: the role grammar, the longest name it takes and the names it reserves
// (claim.RolePattern and claim.ReservedNames, the rule of claim.IsRole), Legion's six with the
// phases each works (claim.Roles with phase.All and phase.RoleFor), Legion's own roles of a step
// (plan.BuiltinRolesInOrder with plan.RunsAs), and the phase table (phase.All with phase.RoleFor
// and phase.Handoff, and phase.Order). Every member is the same for every deployment of one build,
// and no route serves it. TestRoleCatalogGolden writes it to
// packages/contracts/fixtures/daemon-api/role-catalog.json, from which
// packages/contracts/scripts/gen-go.ts generates the vocabulary of the readers that have no daemon
// to ask: a decoder of a token or a title, and a reading of an issue's past. Which roles a
// deployment defines of its own, and of what types, is its settings' `roles` and `role_types` to
// say.
type roleCatalog struct {
	Pattern      string             `json:"pattern"`
	MaxRoleBytes int                `json:"max_role_bytes"`
	Reserved     []string           `json:"reserved"`
	Roles        []roleCatalogRole  `json:"roles"`
	Steps        []roleCatalogStep  `json:"steps"`
	Phases       []roleCatalogPhase `json:"phases"`
	Order        []string           `json:"order"`
}

// roleCatalogRole is one of Legion's six and each phase of phase.All that phase.RoleFor gives it,
// in that order.
type roleCatalogRole struct {
	Name   string   `json:"name"`
	Phases []string `json:"phases"`
}

// roleCatalogStep is one of Legion's own roles of a step: its name, its type and the phase a step
// of it runs as. The architect works acceptance's step, so a step of acceptance and the architect's
// own claim are two names.
type roleCatalogStep struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	RunsAs string `json:"runs_as"`
}

// roleCatalogPhase is one phase of the transition table: its name; the role that works it, absent
// for a phase no role works and for step, whose role the issue's plan names; and the word of the
// handoff record it ends with, absent for a phase that ends with none.
type roleCatalogPhase struct {
	Name    string `json:"name"`
	Role    string `json:"role,omitempty"`
	Handoff string `json:"handoff,omitempty"`
}

// staticRoleCatalog is the role catalog of this build's owners (roleCatalog). Every slice it builds
// is non-nil, so the golden holds no `null`.
func staticRoleCatalog(t *testing.T) roleCatalog {
	t.Helper()
	catalog := roleCatalog{
		Pattern:      claim.RolePattern,
		MaxRoleBytes: longestRoleName(t),
		Reserved:     []string{},
		Roles:        make([]roleCatalogRole, 0, len(claim.Roles)),
		Steps:        []roleCatalogStep{},
		Phases:       make([]roleCatalogPhase, 0, len(phase.All)),
		Order:        make([]string, 0, len(phase.Order)),
	}
	for _, name := range claim.ReservedNames() {
		catalog.Reserved = append(catalog.Reserved, string(name))
	}
	for _, role := range claim.Roles {
		works := []string{}
		for _, p := range phase.All {
			if phase.RoleFor(p) == role {
				works = append(works, string(p))
			}
		}
		catalog.Roles = append(catalog.Roles, roleCatalogRole{Name: string(role), Phases: works})
	}
	for _, step := range plan.BuiltinRolesInOrder() {
		catalog.Steps = append(catalog.Steps, roleCatalogStep{Name: step.Name, Type: string(step.Type), RunsAs: string(plan.RunsAs(step.Name))})
	}
	for _, p := range phase.All {
		word, _, _ := phase.Handoff(p)
		catalog.Phases = append(catalog.Phases, roleCatalogPhase{Name: string(p), Role: string(phase.RoleFor(p)), Handoff: word})
	}
	for _, p := range phase.Order {
		catalog.Order = append(catalog.Order, string(p))
	}
	return catalog
}

// longestRoleName is the most bytes a name of the role grammar holds, read off claim.RolePattern
// itself, so the bound Envoy's readers take (legionclaim.MaxRoleBytes) is the grammar's own.
func longestRoleName(t *testing.T) int {
	t.Helper()
	re, err := syntax.Parse(claim.RolePattern, syntax.Perl)
	if err != nil {
		t.Fatalf("parse the role pattern %q: %v", claim.RolePattern, err)
	}
	most, bounded := longestMatch(re)
	if !bounded {
		t.Fatalf("the role pattern %q takes names of any length, or holds a part longestMatch does not read", claim.RolePattern)
	}
	return most
}

// longestMatch is the most bytes a text that re matches holds, and false where re matches texts of
// any length or holds a part this reading does not bound: an alternation, or a literal of any case,
// which the role grammar holds neither of.
func longestMatch(re *syntax.Regexp) (int, bool) {
	switch re.Op {
	case syntax.OpBeginText, syntax.OpEndText:
		return 0, true
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase != 0 {
			return 0, false
		}
		most := 0
		for _, r := range re.Rune {
			most += utf8.RuneLen(r)
		}
		return most, true
	case syntax.OpCharClass:
		// Rune holds the class's ranges as low and high pairs in ascending order, so its last rune
		// is the widest the class takes.
		if len(re.Rune) == 0 {
			return 0, true
		}
		return utf8.RuneLen(re.Rune[len(re.Rune)-1]), true
	case syntax.OpCapture, syntax.OpQuest:
		return longestMatch(re.Sub[0])
	case syntax.OpRepeat:
		one, bounded := longestMatch(re.Sub[0])
		return one * re.Max, bounded && re.Max >= 0
	case syntax.OpConcat:
		most := 0
		for _, sub := range re.Sub {
			n, bounded := longestMatch(sub)
			if !bounded {
				return 0, false
			}
			most += n
		}
		return most, true
	}
	return 0, false
}

// The role catalog of this build's owners is written where packages/contracts/scripts/gen-go.ts
// reads it, which generates from it the vocabulary of every reader with no daemon to ask: Envoy's
// legionclaim (IsIssueRole, Roles, MaxRoleBytes) and dispatch/legion (the phase facts the metrics'
// bars and fallback timeline read), and the contracts' legion-roles. A change of claim's grammar or
// reserved names, of plan's roles of a step or of phase's table leaves this golden stale, and once
// it is written again, `bun run check:go` names each generated file stale.
func TestRoleCatalogGolden(t *testing.T) {
	golden(t, "role-catalog.json", staticRoleCatalog(t))
}

// The catalog reads a name as claim.IsRole does: a role of an issue is a name its pattern takes
// whole that is none of its reserved names, and claim.IsRole refuses no other name. A refusal
// claim.IsRole gains that the pattern and the reserved names do not carry would leave every reader
// generated from the catalog taking a name the daemon refuses, so each row compares the two
// answers: the controller's name, the sub-owner's and each name an issue pod uses for itself,
// Legion's six, the owner's acceptance, a name of 33 bytes, a name with a capital, and a name with
// a line break after it. And the longest name max_role_bytes says is the longest claim.IsRoleName
// takes.
func TestTheRoleCatalogReadsARoleAsClaimIsRoleDoes(t *testing.T) {
	catalog := staticRoleCatalog(t)
	pattern := regexp.MustCompile(catalog.Pattern)
	names := []string{string(claim.RoleController), string(claim.RoleSubOwner)}
	for _, role := range append(slices.Clone(claim.PodNames), claim.Roles...) {
		names = append(names, string(role))
	}
	names = append(names, "acceptance", strings.Repeat("r", 33), "Checker", "a\n")
	for _, name := range names {
		read := pattern.MatchString(name) && !slices.Contains(catalog.Reserved, name)
		if want := claim.IsRole(claim.Role(name)); read != want {
			t.Errorf("the catalog reads %q as a role of an issue = %t, claim.IsRole = %t", name, read, want)
		}
	}
	longest := strings.Repeat("r", catalog.MaxRoleBytes)
	if !claim.IsRoleName(longest) || claim.IsRoleName(longest+"r") {
		t.Errorf("max_role_bytes = %d, want the length of the longest name claim.IsRoleName takes", catalog.MaxRoleBytes)
	}
}
