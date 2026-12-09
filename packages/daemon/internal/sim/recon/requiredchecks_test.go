package recon_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/recon"
)

func refCondition(include string) recon.Condition {
	return recon.Condition{ID: 21, Target: "ref_name", Parameters: json.RawMessage(`{"include":["` + include + `"],"exclude":[]}`)}
}

func checkRule(context string) recon.Rule {
	return recon.Rule{ID: 11, Type: "required_status_checks", Parameters: json.RawMessage(`{"required_status_checks":[{"context":"` + context + `","integration_id":7}]}`)}
}

func checksInput() recon.RequiredChecksInput {
	return recon.RequiredChecksInput{
		Repository: "acme/repo-1", RepositoryID: 1, Branch: "main", DefaultBranch: "main", From: moment(0), To: moment(4),
		Rulesets:        []recon.Ruleset{{ID: 1, Name: "main", SourceType: "Repository", Enforcement: "active", Conditions: []recon.Condition{refCondition("refs/heads/main")}, Rules: []recon.Rule{checkRule("ci/new")}}},
		ClassicContexts: []string{"classic"},
	}
}

type checksWant struct {
	from     int
	to       int
	contexts []string
	why      string
}

func assertChecks(t *testing.T, in recon.RequiredChecksInput, want []checksWant) {
	t.Helper()
	got, err := recon.RequiredChecks(in)
	if err != nil {
		t.Fatal(err)
	}
	var expected recon.RequiredChecksResult
	for _, span := range want {
		read := span.why == ""
		contexts := span.contexts
		if n := len(expected.Steps); n == 0 || expected.Steps[n-1].Read != read || !reflect.DeepEqual(expected.Steps[n-1].Contexts, contexts) {
			expected.Steps = append(expected.Steps, recon.RequiredChecksAt{From: moment(span.from), Contexts: contexts, Read: read})
		}
		if !read {
			expected.Unread = append(expected.Unread, recon.UnreadSpan{Subject: in.Branch, From: moment(span.from), To: moment(span.to), Why: span.why})
		}
	}
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("RequiredChecks =\n%+v\nwant\n%+v", got, expected)
	}
}

// Each row states how a planted audit change bounds a branch's required checks.
// Collection-time rules alone cannot supply any of the different before states.
func TestRequiredChecksUndoesRulesetAndProtectionChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		setup  func(*recon.RequiredChecksInput)
		action string
		fields string
		before []string
		after  []string
	}{
		// A newly created ruleset did not require its checks before creation.
		{"ruleset create", nil, "repository_ruleset.create", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_source_type":"Repository"`, []string{"classic"}, []string{"ci/new", "classic"}},
		// A deletion restores the complete recorded ruleset, not an empty rule.
		{"ruleset destroy", func(in *recon.RequiredChecksInput) { in.Rulesets = nil }, "repository_ruleset.destroy", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_source_type":"Repository","ruleset_enforcement":"active","ruleset_conditions":"[{\"id\":21,\"parameters\":{\"include\":[\"refs/heads/main\"],\"exclude\":[]},\"target\":\"ref_name\"}]","ruleset_rules":"[{\"id\":11,\"type\":\"required_status_checks\",\"parameters\":{\"required_status_checks\":[{\"context\":\"ci/old\",\"integration_id\":7}]}}]","ruleset_bypass_actors":"[]"`, []string{"ci/old", "classic"}, []string{"classic"}},
		// A destroyed organization ruleset restores repository scope along with its ref scope.
		{"organization ruleset destroy", func(in *recon.RequiredChecksInput) { in.Rulesets = nil }, "repository_ruleset.destroy", `"ruleset_id":1,"ruleset_source_type":"Organization","ruleset_enforcement":"active","ruleset_conditions":"[{\"id\":21,\"parameters\":{\"include\":[\"~DEFAULT_BRANCH\"],\"exclude\":[]},\"target\":\"ref_name\"},{\"id\":22,\"parameters\":{\"repository_ids\":[1]},\"target\":\"repository_id\"}]","ruleset_rules":"[{\"id\":11,\"type\":\"required_status_checks\",\"parameters\":{\"required_status_checks\":[{\"context\":\"ci/old\",\"integration_id\":7}]}}]","ruleset_bypass_actors":"[]"`, []string{"ci/old", "classic"}, []string{"classic"}},
		// Adding a rule leaves the earlier ruleset with no such check rule.
		{"rule added", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_enforcement":"active","ruleset_rules_added":"[{\"id\":11,\"type\":\"required_status_checks\",\"parameters\":{\"required_status_checks\":[{\"context\":\"ci/new\",\"integration_id\":7}]}}]"`, []string{"classic"}, []string{"ci/new", "classic"}},
		// Deleting a rule restores the whole rule that the entry records.
		{"rule deleted", func(in *recon.RequiredChecksInput) { in.Rulesets[0].Rules = []recon.Rule{} }, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_deleted":"[{\"id\":11,\"type\":\"required_status_checks\",\"parameters\":{\"required_status_checks\":[{\"context\":\"ci/old\",\"integration_id\":7}]}}]"`, []string{"ci/old", "classic"}, []string{"classic"}},
		// Updated entries have no type; the parameter key identifies the check rule.
		{"rule updated without type", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_updated":"[{\"id\":11,\"old_parameters\":{\"required_status_checks\":[{\"context\":\"ci/old\",\"integration_id\":7}]},\"parameters\":{\"required_status_checks\":[{\"context\":\"ci/new\",\"integration_id\":7}]}}]"`, []string{"ci/old", "classic"}, []string{"ci/new", "classic"}},
		// Old parameters alone suffice to identify a required-check rule.
		{"rule identified by old parameters", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_updated":"[{\"id\":11,\"old_parameters\":{\"required_status_checks\":[{\"context\":\"ci/old\",\"integration_id\":7}]},\"parameters\":{}}]"`, []string{"ci/old", "classic"}, []string{"ci/new", "classic"}},
		// The old branch condition can exclude the branch even when today's includes it.
		{"branch condition changed", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_updated":"[{\"id\":21,\"old_parameters\":{\"include\":[\"refs/heads/feature\"],\"exclude\":[]},\"parameters\":{\"include\":[\"refs/heads/main\"],\"exclude\":[]}}]"`, []string{"classic"}, []string{"ci/new", "classic"}},
		// Enforcement must be reconstructed before deciding whether checks apply.
		{"enforcement activated", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_old_enforcement":"disabled","ruleset_enforcement":"active"`, []string{"classic"}, []string{"ci/new", "classic"}},
		// Bypass actors change who can bypass, not the branch's required contexts.
		{"bypass actor added", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_bypass_actors_added":"[{\"actor_id\":7,\"actor_type\":\"Integration\",\"bypass_mode\":\"always\",\"id\":31}]"`, []string{"ci/new", "classic"}, []string{"ci/new", "classic"}},
		{"bypass actor deleted", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_bypass_actors_deleted":"[{\"actor_id\":7,\"actor_type\":\"Integration\",\"bypass_mode\":\"always\",\"id\":31}]"`, []string{"ci/new", "classic"}, []string{"ci/new", "classic"}},
		// Classic contexts are unioned with rulesets, including the checks representation.
		{"classic protection update", nil, "protected_branch.update", `"repo":"acme/repo-1","branch":"main","old_required_status_checks":"{\"contexts\":[\"classic/old\"],\"checks\":[{\"context\":\"classic/check\",\"app_id\":7}]}"`, []string{"ci/new", "classic/check", "classic/old"}, []string{"ci/new", "classic"}},
		// Explicit null establishes that the earlier branch had no required checks.
		{"classic protection create", nil, "protected_branch.create", `"repo":"acme/repo-1","branch":"refs/heads/main","old_required_status_checks":"null"`, []string{"ci/new"}, []string{"ci/new", "classic"}},
		// A destroyed classic protection is restored from the same old-value field.
		{"classic protection destroy", func(in *recon.RequiredChecksInput) { in.ClassicContexts = nil }, "protected_branch.destroy", `"repo":"acme/repo-1","branch":"main","old_required_status_checks":"{\"contexts\":[\"classic/old\"]}"`, []string{"ci/new", "classic/old"}, []string{"ci/new"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := checksInput()
			if tc.setup != nil {
				tc.setup(&in)
			}
			in.Audit = []recon.AuditEntry{audit(t, auditSpec{2, tc.action, tc.fields})}
			assertChecks(t, in, []checksWant{{0, 2, tc.before, ""}, {2, 4, tc.after, ""}})
		})
	}
}

// Organization scope, ref conditions and enforcement determine applicability
// before any rule contexts are unioned with classic protection.
func TestRequiredChecksApplicabilityAndUnion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*recon.RequiredChecksInput)
		want  []string
	}{
		// Required contexts form a set across all applicable active rulesets.
		{"union and deduplication", func(in *recon.RequiredChecksInput) {
			in.ClassicContexts = []string{"classic", "ci/new", "classic"}
			in.Rulesets[0].Rules = append(in.Rulesets[0].Rules, checkRule("ci/other"))
			other := in.Rulesets[0]
			other.ID = 2
			other.Rules = []recon.Rule{checkRule("ci/third")}
			in.Rulesets = append(in.Rulesets, other)
		}, []string{"ci/new", "ci/other", "ci/third", "classic"}},
		// An organization rule needs both repository and branch conditions.
		{"organization repository name", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].SourceType = "Organization"
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, recon.Condition{ID: 22, Target: "repository_name", Parameters: json.RawMessage(`{"include":["repo-*"],"exclude":["repo-2"],"protected":true}`)})
		}, []string{"ci/new", "classic"}},
		// Organization exclusions override an all-repositories inclusion.
		{"organization repository excluded", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].SourceType = "Organization"
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, recon.Condition{ID: 22, Target: "repository_name", Parameters: json.RawMessage(`{"include":["~ALL"],"exclude":["repo-1"]}`)})
		}, []string{"classic"}},
		// Numeric repository conditions do not match by a coincidental name.
		{"organization repository id", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].SourceType = "Organization"
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, recon.Condition{ID: 22, Target: "repository_id", Parameters: json.RawMessage(`{"repository_ids":[1,2]}`)})
		}, []string{"ci/new", "classic"}},
		{"organization other repository id", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].SourceType = "Organization"
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, recon.Condition{ID: 22, Target: "repository_id", Parameters: json.RawMessage(`{"repository_ids":[2]}`)})
		}, []string{"classic"}},
		// Ref exclusions override inclusions even when ~ALL matches first.
		{"ref exclusion", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Conditions[0].Parameters = json.RawMessage(`{"include":["~ALL"],"exclude":["refs/heads/main"]}`)
		}, []string{"classic"}},
		// ~DEFAULT_BRANCH compares the supplied default name, not the literal main.
		{"default branch token", func(in *recon.RequiredChecksInput) {
			in.Branch = "trunk"
			in.DefaultBranch = "trunk"
			in.Rulesets[0].Conditions[0] = refCondition("~DEFAULT_BRANCH")
		}, []string{"ci/new", "classic"}},
		// * cannot cross slash, while ** can reach a nested base branch.
		{"nested branch", func(in *recon.RequiredChecksInput) {
			in.Branch = "release/topic"
			in.Rulesets[0].Conditions[0] = refCondition("refs/heads/**")
		}, []string{"ci/new", "classic"}},
		{"single star excludes nested branch", func(in *recon.RequiredChecksInput) {
			in.Branch = "release/topic"
			in.Rulesets[0].Conditions[0] = refCondition("refs/heads/*")
		}, []string{"classic"}},
		// Evaluation and disabled rulesets do not require any check contexts.
		{"evaluate", func(in *recon.RequiredChecksInput) { in.Rulesets[0].Enforcement = "evaluate" }, []string{"classic"}},
		{"disabled", func(in *recon.RequiredChecksInput) { in.Rulesets[0].Enforcement = "disabled" }, []string{"classic"}},
		{"enabled", func(in *recon.RequiredChecksInput) { in.Rulesets[0].Enforcement = "enabled" }, []string{"ci/new", "classic"}},
		// Other rule types cannot introduce required status checks.
		{"non-check rule", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Rules = []recon.Rule{{ID: 12, Type: "pull_request", Parameters: json.RawMessage(`{"required_approving_review_count":1}`)}}
		}, []string{"classic"}},
		// A collected absence of protections is read, not an unsupported fact.
		{"no rules or classic protection", func(in *recon.RequiredChecksInput) { in.Rulesets = nil; in.ClassicContexts = nil }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := checksInput()
			tc.setup(&in)
			assertChecks(t, in, []checksWant{{0, 4, tc.want, ""}})
		})
	}
}

// Stable timestamp order is essential when a ruleset is created and then
// changed at one instant; reversing input dates must not reverse history.
func TestRequiredChecksOrderingAndUnknownActions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		events []auditSpec
		want   []checksWant
	}{
		// A same-time update is undone before the same-time creation.
		{"ties", []auditSpec{{2, "repository_ruleset.create", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_source_type":"Repository"`}, {2, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_old_enforcement":"disabled","ruleset_enforcement":"active"`}}, []checksWant{{0, 2, []string{"classic"}, ""}, {2, 4, []string{"ci/new", "classic"}, ""}}},
		// An unsorted update after a creation still has the correct earlier state.
		{"reverse order", []auditSpec{{3, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_old_enforcement":"disabled","ruleset_enforcement":"active"`}, {1, "repository_ruleset.create", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_source_type":"Repository"`}}, []checksWant{{0, 3, []string{"classic"}, ""}, {3, 4, []string{"ci/new", "classic"}, ""}}},
		// Events strictly before the start are outside the reconstruction.
		{"before start", []auditSpec{{-1, "repository_ruleset.mystery", `"repo":"acme/repo-1","ruleset_id":1`}}, []checksWant{{0, 4, []string{"ci/new", "classic"}, ""}}},
		// Unknown actions in a relevant audit family cannot read as unchanged.
		{"unknown ruleset action", []auditSpec{{2, "repository_ruleset.mystery", `"repo":"acme/repo-1","ruleset_id":1`}}, []checksWant{{0, 2, nil, "unknown audit action repository_ruleset.mystery"}, {2, 4, []string{"ci/new", "classic"}, ""}}},
		// Other branches and repositories can be excluded from this subject.
		{"other subjects", []auditSpec{{2, "repository_ruleset.mystery", `"repo":"acme/repo-2","ruleset_id":2,"ruleset_source_type":"Repository"`}, {2, "protected_branch.update", `"repo":"acme/repo-1","branch":"feature"`}, {2, "repo.download_zip", `"repo":"acme/repo-1"`}}, []checksWant{{0, 4, []string{"ci/new", "classic"}, ""}}},
		// An audit event exactly at To governs the entire preceding span.
		{"at collection", []auditSpec{{4, "repository_ruleset.create", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_source_type":"Repository"`}}, []checksWant{{0, 4, []string{"classic"}, ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := checksInput()
			in.Audit = auditEntries(t, tc.events)
			assertChecks(t, in, tc.want)
		})
	}
}

// A branch whose required-check rule, applicability or classic protection
// cannot be restored is unread before that event, never known-empty.
func TestRequiredChecksUnplaceableAuditReasons(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		setup  func(*recon.RequiredChecksInput)
		action string
		fields string
		detail string
	}{
		{"unidentified rule update", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_updated":"[{\"id\":11,\"old_parameters\":{},\"parameters\":{}}]"`, "cannot identify rule 11 in ruleset_rules_updated"},
		{"rule old parameters missing", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_updated":"[{\"id\":11,\"parameters\":{\"required_status_checks\":[{\"context\":\"ci/new\"}]}}]"`, "rule 11 has no old_parameters"},
		{"rule cannot be located", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_updated":"[{\"id\":99,\"old_parameters\":{\"required_status_checks\":[]},\"parameters\":{\"required_status_checks\":[]}}]"`, "cannot place rule 99 in ruleset_rules_updated"},
		{"rule missing old checks", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_updated":"[{\"id\":11,\"old_parameters\":{},\"parameters\":{\"required_status_checks\":[]}}]"`, "missing or invalid required_status_checks parameters"},
		{"rule empty old context", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_updated":"[{\"id\":11,\"old_parameters\":{\"required_status_checks\":[{\"context\":\"\"}]},\"parameters\":{\"required_status_checks\":[]}}]"`, "required_status_checks has an empty context"},
		{"deleted rule still held", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_deleted":"[{\"id\":11,\"type\":\"required_status_checks\",\"parameters\":{\"required_status_checks\":[]}}]"`, "deleted rule 11 is still present"},
		{"invalid rules JSON text", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_added":"["`, "invalid ruleset_rules_added"},
		{"invalid deleted rules JSON text", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_deleted":"["`, "invalid ruleset_rules_deleted"},
		{"invalid updated rules JSON text", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_updated":"["`, "invalid ruleset_rules_updated"},
		{"invalid added conditions JSON text", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_added":"["`, "invalid ruleset_conditions_added"},
		{"invalid deleted conditions JSON text", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_deleted":"["`, "invalid ruleset_conditions_deleted"},
		{"condition old parameters missing", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_updated":"[{\"id\":21,\"parameters\":{\"include\":[\"~ALL\"],\"exclude\":[]}}]"`, "condition 21 has no old_parameters"},
		{"condition unplaceable", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_updated":"[{\"id\":99,\"old_parameters\":{\"include\":[\"~ALL\"],\"exclude\":[]},\"parameters\":{}}]"`, "cannot place condition 99 in ruleset_conditions_updated"},
		{"condition target changed", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_updated":"[{\"id\":21,\"target\":\"repository_id\",\"old_parameters\":{},\"parameters\":{}}]"`, "condition 21 changes target"},
		{"deleted condition not restorable", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_deleted":"[{\"id\":22,\"parameters\":{}}]"`, "cannot restore condition 22"},
		{"deleted condition still held", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_deleted":"[{\"id\":21,\"target\":\"ref_name\",\"parameters\":{\"include\":[\"~ALL\"],\"exclude\":[]}}]"`, "deleted condition 21 is still present"},
		{"invalid condition JSON text", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_updated":"["`, "invalid ruleset_conditions_updated"},
		{"no reversible fields", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1`, "ruleset update names no reversible change"},
		{"invalid old enforcement", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_old_enforcement":null`, "invalid ruleset_old_enforcement"},
		{"invalid unchanged enforcement", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_enforcement":null`, "invalid ruleset_enforcement"},
		{"unheld ruleset", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_id":2,"ruleset_old_enforcement":"disabled","ruleset_enforcement":"active"`, "ruleset is not held"},
		{"missing ruleset id", nil, "repository_ruleset.update", `"repo":"acme/repo-1","ruleset_old_enforcement":"disabled"`, "missing ruleset_id"},
		{"destroyed ruleset present", nil, "repository_ruleset.destroy", `"repo":"acme/repo-1","ruleset_id":1`, "destroyed ruleset is still present"},
		{"destroyed ruleset source missing", nil, "repository_ruleset.destroy", `"repo":"acme/repo-1","ruleset_id":2,"ruleset_enforcement":"active","ruleset_conditions":"[]","ruleset_rules":"[]"`, "destroyed ruleset has no source type or enforcement"},
		{"destroyed ruleset conditions missing", nil, "repository_ruleset.destroy", `"repo":"acme/repo-1","ruleset_id":2,"ruleset_source_type":"Repository","ruleset_enforcement":"active","ruleset_rules":"[]"`, "missing or invalid ruleset_conditions"},
		{"destroyed ruleset rules missing", nil, "repository_ruleset.destroy", `"repo":"acme/repo-1","ruleset_id":2,"ruleset_source_type":"Repository","ruleset_enforcement":"active","ruleset_conditions":"[]"`, "missing or invalid ruleset_rules"},
		{"classic old values missing", nil, "protected_branch.update", `"repo":"acme/repo-1","branch":"main"`, "missing old_required_status_checks"},
		{"classic old values malformed", nil, "protected_branch.update", `"repo":"acme/repo-1","branch":"main","old_required_status_checks":"{"`, "invalid old_required_status_checks"},
		{"classic old values empty object", nil, "protected_branch.update", `"repo":"acme/repo-1","branch":"main","old_required_status_checks":"{}"`, "invalid old_required_status_checks"},
		{"classic old check unnamed", nil, "protected_branch.update", `"repo":"acme/repo-1","branch":"main","old_required_status_checks":"{\"checks\":[{\"context\":\"\"}]}"`, "old_required_status_checks has an empty context"},
		{"classic old context empty", nil, "protected_branch.update", `"repo":"acme/repo-1","branch":"main","old_required_status_checks":"{\"contexts\":[\"\"]}"`, "old_required_status_checks has an empty context"},
		{"classic subject missing", nil, "protected_branch.update", `"repo":"acme/repo-1"`, "missing repo or branch"},
		{"classic branch prefix alone", nil, "protected_branch.update", `"repo":"acme/repo-1","branch":"refs/heads/","old_required_status_checks":"{\"contexts\":[\"classic/old\"]}"`, "missing repo or branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := checksInput()
			if tc.setup != nil {
				tc.setup(&in)
			}
			in.Audit = []recon.AuditEntry{audit(t, auditSpec{2, tc.action, tc.fields})}
			assertChecks(t, in, []checksWant{{0, 2, nil, eventWhy(tc.action, tc.detail)}, {2, 4, []string{"ci/new", "classic"}, ""}})
		})
	}
}

// Bad collection-time conditions cannot be treated as clean branch exclusions.
// Each unsupported fact makes the entire required-context set unread.
func TestRequiredChecksUnreadCurrentFacts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*recon.RequiredChecksInput)
		why   string
	}{
		{"unknown enforcement", func(in *recon.RequiredChecksInput) { in.Rulesets[0].Enforcement = "custom" }, `ruleset 1 has unknown enforcement "custom"`},
		{"unknown source", func(in *recon.RequiredChecksInput) { in.Rulesets[0].SourceType = "Other" }, "ruleset 1: unknown source type Other"},
		{"conditions missing", func(in *recon.RequiredChecksInput) { in.Rulesets[0].Conditions = nil }, "ruleset 1: conditions are not recorded"},
		{"ref condition missing", func(in *recon.RequiredChecksInput) { in.Rulesets[0].Conditions = []recon.Condition{} }, "ruleset 1: ref_name condition is not recorded"},
		{"ref include missing", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Conditions[0].Parameters = json.RawMessage(`{"exclude":[]}`)
		}, "ruleset 1: invalid ref_name parameters"},
		{"duplicate ref condition", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, refCondition("~ALL"))
		}, "ruleset 1: multiple ref_name conditions"},
		{"unsupported ref despite another match", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Conditions[0].Parameters = json.RawMessage(`{"include":["~ALL","refs/heads/[ab]"],"exclude":[]}`)
		}, "ruleset 1: unsupported ref pattern refs/heads/[ab]"},
		{"unsupported exclusion", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Conditions[0].Parameters = json.RawMessage(`{"include":["~ALL"],"exclude":["refs/heads/mai?"]}`)
		}, "ruleset 1: unsupported ref pattern refs/heads/mai?"},
		{"default branch unknown", func(in *recon.RequiredChecksInput) {
			in.DefaultBranch = ""
			in.Rulesets[0].Conditions[0] = refCondition("~DEFAULT_BRANCH")
		}, "ruleset 1: unsupported ref pattern ~DEFAULT_BRANCH"},
		{"organization repository condition missing", func(in *recon.RequiredChecksInput) { in.Rulesets[0].SourceType = "Organization" }, "ruleset 1: organization repository condition is not recorded"},
		{"repository name cannot be placed", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, recon.Condition{Target: "repository_name", Parameters: json.RawMessage(`{"include":["~ALL"],"exclude":[]}`)})
		}, "ruleset 1: unplaceable repository_name condition"},
		{"repository name include missing", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].SourceType = "Organization"
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, recon.Condition{Target: "repository_name", Parameters: json.RawMessage(`{"exclude":[],"protected":true}`)})
		}, "ruleset 1: unsupported repository_name parameters"},
		{"unsupported repository pattern", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].SourceType = "Organization"
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, recon.Condition{Target: "repository_name", Parameters: json.RawMessage(`{"include":["repo-?"],"exclude":[]}`)})
		}, "ruleset 1: unsupported repository pattern repo-?"},
		{"repository id cannot be placed", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, recon.Condition{Target: "repository_id", Parameters: json.RawMessage(`{"repository_ids":[1]}`)})
		}, "ruleset 1: unplaceable repository_id condition"},
		{"repository id unknown", func(in *recon.RequiredChecksInput) {
			in.RepositoryID = 0
			in.Rulesets[0].SourceType = "Organization"
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, recon.Condition{Target: "repository_id", Parameters: json.RawMessage(`{"repository_ids":[1]}`)})
		}, "ruleset 1: unread repository_id condition"},
		{"unsupported condition", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, recon.Condition{Target: "repository_property", Parameters: json.RawMessage(`{}`)})
		}, "ruleset 1: unsupported condition repository_property"},
		{"rules missing", func(in *recon.RequiredChecksInput) { in.Rulesets[0].Rules = nil }, "ruleset 1 has no rules"},
		{"rule type missing", func(in *recon.RequiredChecksInput) { in.Rulesets[0].Rules[0].Type = "" }, "ruleset 1 has a rule with no type"},
		{"required contexts missing", func(in *recon.RequiredChecksInput) { in.Rulesets[0].Rules[0].Parameters = json.RawMessage(`{}`) }, "ruleset 1: missing or invalid required_status_checks parameters"},
		{"required context empty", func(in *recon.RequiredChecksInput) { in.Rulesets[0].Rules[0] = checkRule("") }, "ruleset 1: required_status_checks has an empty context"},
		{"classic context empty", func(in *recon.RequiredChecksInput) { in.ClassicContexts = []string{""} }, "classic protection has an empty context"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := checksInput()
			tc.setup(&in)
			assertChecks(t, in, []checksWant{{0, 4, nil, tc.why}})
		})
	}
}

// Invalid identities must be refused before reconstructing any branch history.
func TestRequiredChecksRefusesInvalidIdentities(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*recon.RequiredChecksInput)
		why   string
	}{
		{"repository missing", func(in *recon.RequiredChecksInput) { in.Repository = "acme" }, "required checks need an owner/name repository and branch"},
		{"branch missing", func(in *recon.RequiredChecksInput) { in.Branch = "" }, "required checks need an owner/name repository and branch"},
		{"ruleset id missing", func(in *recon.RequiredChecksInput) { in.Rulesets[0].ID = 0 }, `ruleset "main" has no id`},
		{"duplicate ruleset id", func(in *recon.RequiredChecksInput) { in.Rulesets = append(in.Rulesets, in.Rulesets[0]) }, "duplicate ruleset id 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := checksInput()
			tc.setup(&in)
			_, err := recon.RequiredChecks(in)
			if err == nil || err.Error() != tc.why {
				t.Fatalf("RequiredChecks error = %v; want %q", err, tc.why)
			}
		})
	}
}

// A condition's addition, deletion and update must rebuild applicability, not
// just its rule parameters. Missing scope remains unread instead of universal.
func TestRequiredChecksConditionCollections(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		setup  func(*recon.RequiredChecksInput)
		fields string
		want   []checksWant
	}{
		// Undoing the sole ref condition leaves no recorded earlier branch scope.
		{"condition added", nil,
			`"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_added":"[{\"id\":21,\"target\":\"ref_name\",\"parameters\":{\"include\":[\"refs/heads/main\"],\"exclude\":[]}}]"`,
			[]checksWant{{0, 2, nil, eventWhy("repository_ruleset.update", "ruleset 1: ref_name condition is not recorded")}, {2, 4, []string{"ci/new", "classic"}, ""}}},
		// A deleted whole condition supplies the earlier ref scope despite today's gap.
		{"condition deleted", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Conditions = []recon.Condition{}
		}, `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_deleted":"[{\"id\":21,\"target\":\"ref_name\",\"parameters\":{\"include\":[\"refs/heads/main\"],\"exclude\":[]}}]"`,
			[]checksWant{{0, 2, []string{"ci/new", "classic"}, ""}, {2, 4, nil, "ruleset 1: ref_name condition is not recorded"}}},
		// Repository scope is reconstructed for organization rules as well as ref scope.
		{"organization condition updated", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].SourceType = "Organization"
			in.Rulesets[0].Conditions = append(in.Rulesets[0].Conditions, recon.Condition{ID: 22, Target: "repository_name", Parameters: json.RawMessage(`{"include":["repo-1"],"exclude":[]}`)})
		}, `"ruleset_id":1,"ruleset_source_type":"Organization","ruleset_conditions_updated":"[{\"id\":22,\"old_parameters\":{\"include\":[\"repo-2\"],\"exclude\":[]},\"parameters\":{\"include\":[\"repo-1\"],\"exclude\":[]}}]"`,
			[]checksWant{{0, 2, []string{"classic"}, ""}, {2, 4, []string{"ci/new", "classic"}, ""}}},
		// A deleted organization repository condition restores only its named repository.
		{"organization condition deleted", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].SourceType = "Organization"
		}, `"ruleset_id":1,"ruleset_source_type":"Organization","ruleset_conditions_deleted":"[{\"id\":22,\"target\":\"repository_id\",\"parameters\":{\"repository_ids\":[1]}}]"`,
			[]checksWant{{0, 2, []string{"ci/new", "classic"}, ""}, {2, 4, nil, "ruleset 1: organization repository condition is not recorded"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := checksInput()
			if tc.setup != nil {
				tc.setup(&in)
			}
			in.Audit = []recon.AuditEntry{audit(t, auditSpec{2, "repository_ruleset.update", tc.fields})}
			assertChecks(t, in, tc.want)
		})
	}
}

// An unsupported old applicability or enforcement value is attributed to the
// audit event that supplied it, rather than silently reusing the current rule.
func TestRequiredChecksNamesUnplaceableOldFacts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fields string
		detail string
	}{
		// Unsupported syntax in an old condition is just as unread as today's.
		{"old pattern unsupported", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_updated":"[{\"id\":21,\"old_parameters\":{\"include\":[\"refs/heads/mai?\"],\"exclude\":[]},\"parameters\":{\"include\":[\"refs/heads/main\"],\"exclude\":[]}}]"`, "ruleset 1: unsupported ref pattern refs/heads/mai?"},
		// A malformed old condition cannot stand for an empty include list.
		{"old condition malformed", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_updated":"[{\"id\":21,\"old_parameters\":{},\"parameters\":{\"include\":[\"refs/heads/main\"],\"exclude\":[]}}]"`, "ruleset 1: invalid ref_name parameters"},
		// An unrecognized enforcement is not equivalent to disabled.
		{"old enforcement unknown", `"repo":"acme/repo-1","ruleset_id":1,"ruleset_old_enforcement":"custom","ruleset_enforcement":"active"`, `ruleset 1 has unknown enforcement "custom"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := checksInput()
			in.Audit = []recon.AuditEntry{audit(t, auditSpec{2, "repository_ruleset.update", tc.fields})}
			assertChecks(t, in, []checksWant{{0, 2, nil, eventWhy("repository_ruleset.update", tc.detail)}, {2, 4, []string{"ci/new", "classic"}, ""}})
		})
	}
}

// Unknown protection actions are unread even if they happen to carry a familiar
// old-value key. Multiple failures keep the earliest forward reason per span.
func TestRequiredChecksUnknownProtectionAndEarliestReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		events []auditSpec
		want   []checksWant
	}{
		// A familiar field does not establish unknown event semantics.
		{"unknown protection", []auditSpec{{2, "protected_branch.mystery", `"repo":"acme/repo-1","branch":"main","old_required_status_checks":"{\"contexts\":[\"classic\"]}"`}},
			[]checksWant{{0, 2, nil, "unknown audit action protected_branch.mystery"}, {2, 4, []string{"ci/new", "classic"}, ""}}},
		// The first unplaceable change after each moment explains that moment's gap.
		{"earliest reason", []auditSpec{{1, "repository_ruleset.mystery", `"repo":"acme/repo-1","ruleset_id":1`}, {3, "protected_branch.update", `"repo":"acme/repo-1","branch":"main"`}},
			[]checksWant{{0, 1, nil, "unknown audit action repository_ruleset.mystery"}, {1, 3, nil, "protected_branch.update at 2001-03-05T03:00:00Z: missing old_required_status_checks"}, {3, 4, []string{"ci/new", "classic"}, ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := checksInput()
			in.Audit = auditEntries(t, tc.events)
			assertChecks(t, in, tc.want)
		})
	}
}

// Collection-time REST conditions and rules may have no audit ids.
// A unique type or complete new parameter value may identify them, but an
// ambiguous or mismatched condition must remain unread.
func TestRequiredChecksPlacesChangesWithoutCollectionIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		setup  func(*recon.RequiredChecksInput)
		fields string
		want   []checksWant
	}{
		// The required_status_checks key identifies the one current check rule.
		{"rule without id", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Rules[0].ID = 0
		}, `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_updated":"[{\"id\":11,\"old_parameters\":{\"required_status_checks\":[{\"context\":\"ci/old\",\"integration_id\":7}]},\"parameters\":{\"required_status_checks\":[{\"context\":\"ci/new\",\"integration_id\":7}]}}]"`,
			[]checksWant{{0, 2, []string{"ci/old", "classic"}, ""}, {2, 4, []string{"ci/new", "classic"}, ""}}},
		// Object member order does not prevent a complete parameter match.
		{"condition without id", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Conditions[0].ID = 0
		}, `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_updated":"[{\"id\":21,\"old_parameters\":{\"include\":[\"refs/heads/feature\"],\"exclude\":[]},\"parameters\":{\"exclude\":[],\"include\":[\"refs/heads/main\"]}}]"`,
			[]checksWant{{0, 2, []string{"classic"}, ""}, {2, 4, []string{"ci/new", "classic"}, ""}}},
		// Different new parameters cannot be assigned to a condition by position.
		{"condition parameters do not match", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Conditions[0].ID = 0
		}, `"repo":"acme/repo-1","ruleset_id":1,"ruleset_conditions_updated":"[{\"id\":21,\"old_parameters\":{\"include\":[\"refs/heads/feature\"],\"exclude\":[]},\"parameters\":{\"include\":[\"refs/heads/other\"],\"exclude\":[]}}]"`,
			[]checksWant{{0, 2, nil, eventWhy("repository_ruleset.update", "cannot place condition 21 in ruleset_conditions_updated")}, {2, 4, []string{"ci/new", "classic"}, ""}}},
		// Identical parameters cannot distinguish ref and repository conditions.
		{"ambiguous condition parameters", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].SourceType = "Organization"
			in.Rulesets[0].Conditions = []recon.Condition{
				{Target: "ref_name", Parameters: json.RawMessage(`{"include":["~ALL"],"exclude":[]}`)},
				{Target: "repository_name", Parameters: json.RawMessage(`{"include":["~ALL"],"exclude":[]}`)},
			}
		}, `"ruleset_id":1,"ruleset_source_type":"Organization","ruleset_conditions_updated":"[{\"id\":21,\"old_parameters\":{\"include\":[\"refs/heads/feature\"],\"exclude\":[]},\"parameters\":{\"include\":[\"~ALL\"],\"exclude\":[]}}]"`,
			[]checksWant{{0, 2, nil, eventWhy("repository_ruleset.update", "cannot place condition 21 in ruleset_conditions_updated")}, {2, 4, []string{"ci/new", "classic"}, ""}}},
		// Two candidate check rules cannot be disambiguated by the shared type.
		{"ambiguous check rule", func(in *recon.RequiredChecksInput) {
			in.Rulesets[0].Rules[0].ID = 0
			other := checkRule("ci/other")
			other.ID = 0
			in.Rulesets[0].Rules = append(in.Rulesets[0].Rules, other)
		}, `"repo":"acme/repo-1","ruleset_id":1,"ruleset_rules_updated":"[{\"id\":11,\"old_parameters\":{\"required_status_checks\":[{\"context\":\"ci/old\",\"integration_id\":7}]},\"parameters\":{\"required_status_checks\":[{\"context\":\"ci/new\",\"integration_id\":7}]}}]"`,
			[]checksWant{{0, 2, nil, eventWhy("repository_ruleset.update", "cannot place rule 11 in ruleset_rules_updated")}, {2, 4, []string{"ci/new", "ci/other", "classic"}, ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := checksInput()
			tc.setup(&in)
			in.Audit = []recon.AuditEntry{audit(t, auditSpec{2, "repository_ruleset.update", tc.fields})}
			assertChecks(t, in, tc.want)
		})
	}
}
