package policygate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

const controlPerson = "policy-gate-control@example.invalid"
const controlGroupBase = "policy-gate@example.invalid"

var repositoryEquality = regexp.MustCompile(`context\.target\.repository == GitHubRepository::("[^"/]+/[^"/]+")`)
var requesterPerson = regexp.MustCompile(`\bprincipal in \[Person::"(?:[^"\\]|\\.)*"`)

const automaticCondition = `context.decision == "automatic"`

func runControls(ctx context.Context, in Inputs, rows policyrev.Rows, snapshot *cedarpolicy.Snapshot, principals []policy.Requester, report *Report) error {
	return runControlsWithCensus(ctx, in, rows, snapshot, principals, report, policyPrincipals)
}

func runControlsWithCensus(ctx context.Context, in Inputs, rows policyrev.Rows, snapshot *cedarpolicy.Snapshot, principals []policy.Requester, report *Report, census func(policyrev.Rows) []policyPrincipal) error {
	in.HeldGrants = nil // The comparison has asked about them, and lose-held-grant plants its own.
	type fault struct {
		name    string
		matches func(string) bool
		change  func(string, string) string
		compare comparison
	}
	byName := func(s string) bool {
		return strings.Contains(s, `action == Action::"use", resource == Profile::`)
	}
	appOperation := func(s string) bool {
		return strings.Contains(s, `action == Action::"app-operation", resource == Profile::`)
	}
	faults := []fault{
		{"widen-repository", appOperation, widenRepository, compareAppOperations},
		{"widen-account", appOperation, widenAccount, compareAppOperations},
		{"use-target", byName, requireTargetRepository, compareRequests},
		{"change-requester", byName, changeRequester, compareDecisions},
		{"admit-unseen-outsider", byName, admitControlOutsider, compareDecisions},
		{"automatic-to-owner-approval", nil, nil, compareDecisions},
	}
	principalSet := func(rows policyrev.Rows) map[policyPrincipal]bool {
		names := census(rows)
		known := make(map[policyPrincipal]bool, len(names))
		for _, p := range names {
			known[p] = true
		}
		return known
	}
	originalNames := principalSet(rows)
	knownPeople := make(map[string]bool, len(principals))
	for p := range originalNames {
		if p.kind == "Person" {
			knownPeople[p.name] = true
		}
	}
	// Mutation-only names are not directory accounts; reuse the resolved project states.
	var projectStates map[string]policy.ProjectState
	for _, p := range principals {
		knownPeople[p.Operator] = true
		if projectStates == nil && p.Operator == "" {
			projectStates = p.ProjectStates
		}
	}
	outsider := unusedPrincipal("policy-gate-control-outsider@example.invalid", knownPeople)
	var augmented Inputs
	var augmentedRows policyrev.Rows
	var augmentedSnapshot *cedarpolicy.Snapshot
	var augmentedNames map[policyPrincipal]bool
	var witnessApp, witnessAccount string
	prepare := func() error {
		if witnessApp != "" {
			return nil
		}
		var err error
		augmented, witnessApp, witnessAccount, err = addControlWitness(ctx, in, rows.Credentials, snapshot.Groups(), false)
		if err != nil {
			return err
		}
		change, err := in.Convert(augmented.Inputs)
		if err != nil {
			return fmt.Errorf("convert deployment with control witness: %w", err)
		}
		augmentedRows = change.Put
		augmentedNames = principalSet(augmentedRows)
		augmentedSnapshot, err = cedarpolicy.NewSnapshot(in.Revision, augmentedRows)
		return err
	}
	for _, f := range faults {
		if err := ctx.Err(); err != nil {
			return err
		}
		control := ControlResult{Name: f.name}
		for _, witness := range []bool{false, true} {
			if f.name == "widen-account" && !witness {
				continue
			}
			input, original, baseline, names, tested := in, rows, snapshot, originalNames, principals
			if witness {
				if err := prepare(); err != nil {
					return err
				}
				input, original, baseline, names = augmented, augmentedRows, augmentedSnapshot, augmentedNames
				tested = append(slices.Clone(principals), policy.Requester{
					Operator: controlPerson, Holder: "person:" + controlPerson, Person: true, ProjectStates: projectStates,
				})
			}
			mutated := original
			mutated.Policies = slices.Clone(original.Policies)
			var credential string
			if f.change == nil {
				app := ""
				if witness {
					app = witnessApp
				}
				credential = narrowSharedApproval(input, &mutated, app)
			} else {
				for i, p := range mutated.Policies {
					if p.Effect != "permit" || !strings.Contains(p.Text, automaticCondition) || !f.matches(p.Text) {
						continue
					}
					if witness && !slices.Contains(p.Credentials, witnessApp) &&
						!((f.name == "widen-repository" || f.name == "widen-account") && (strings.Contains(p.Text, "Workload::"+strconv.Quote(witnessAccount)) ||
							strings.Contains(p.Text, "Workload::"+strconv.Quote(strings.Replace(witnessAccount, "@", "-peer@", 1))))) {
						continue
					}
					if len(p.Credentials) == 1 {
						principal := outsider
						if f.name == "widen-account" {
							principal = witnessAccount
						}
						if text := f.change(p.Text, principal); text != p.Text {
							mutated.Policies[i].Text = text
							credential = p.Credentials[0]
							break
						}
					}
				}
			}
			if credential == "" {
				continue
			}
			input.controlCredential = credential
			existing := len(tested)
			tested = addMutatedPrincipals(tested, names, census(mutated), projectStates)
			before := report.Differences
			if witness || len(tested) != existing {
				baselineCases := tested
				if !witness {
					baselineCases = tested[existing:]
				}
				extra, err := controlDifferences(ctx, f.compare, input, baseline, baselineCases, report)
				if err != nil {
					return fmt.Errorf("control %s baseline: %w", f.name, err)
				}
				if witness {
					before = extra
				} else {
					before = slices.Concat(before, extra)
				}
			}
			faultSnapshot, err := cedarpolicy.NewSnapshot(in.Revision, mutated)
			if err != nil {
				return fmt.Errorf("compile control %s: %w", f.name, err)
			}
			after, err := controlDifferences(ctx, f.compare, input, faultSnapshot, tested, report)
			if err != nil {
				return fmt.Errorf("control %s: %w", f.name, err)
			}
			differences := newControlDifferences(before, after)
			if f.name == "admit-unseen-outsider" {
				differences = slices.DeleteFunc(differences, func(d Difference) bool {
					return d.Case.Principal != "person:"+outsider
				})
			}
			if len(differences) == 0 {
				continue
			}
			if f.change == nil {
				index := slices.IndexFunc(differences, func(d Difference) bool {
					return strings.HasPrefix(d.Before, "automatic ") && strings.HasPrefix(d.After, "person by group:")
				})
				if index < 0 {
					continue
				}
				wrong, err := wrongOwnerDifferences(ctx, input, original, tested, before, differences[index].Case.Credential, outsider, report)
				if err != nil {
					return fmt.Errorf("control wrong owner: %w", err)
				}
				if len(wrong) == 0 {
					continue
				}
				differences = append(differences, wrong...)
			}
			control.Differences = differences
			control.Caught, control.Fixture = true, witness
			break
		}
		report.Controls = append(report.Controls, control)
	}
	if err := prepare(); err != nil {
		return err
	}
	if err := requestFaultControls(ctx, in, rows, principals, augmented, augmentedRows, augmentedSnapshot, witnessApp, report); err != nil {
		return err
	}
	if err := releaseControls(ctx, in, rows.Credentials, snapshot.Groups(), report); err != nil {
		return err
	}
	ownerInput, ownerRows := in, rows
	ownerWitness := len(rows.Credentials) == 0
	if ownerWitness {
		if err := prepare(); err != nil {
			return err
		}
		ownerInput, ownerRows = augmented, augmentedRows
	}
	report.OwnerControls = ownerTableControls(ownerInput, ownerRows, ownerWitness)
	return nil
}

func requestFaultControls(ctx context.Context, in Inputs, rows policyrev.Rows, principals []policy.Requester, witness Inputs, witnessRows policyrev.Rows, witnessSnapshot *cedarpolicy.Snapshot, witnessName string, report *Report) error {
	witness.controlCredential = witnessName
	people := []policy.Requester{{Operator: controlPerson, Person: true}}
	missingInput, missingRows, missingPeople, missingName, fixture := witness, witnessRows, people, witnessName, true
	for _, key := range slices.Sorted(maps.Keys(report.ProfileCases)) {
		name, ok := strings.CutPrefix(key, requestsRoute+"/")
		if !ok || report.ProfileCases[key] == 0 {
			continue
		}
		secret, ok := in.Set.Secrets[name]
		if !ok || secret.Profile == nil {
			continue
		}
		missingInput, missingRows, missingPeople, missingName, fixture = in, rows, principals, name, false
		missingInput.controlCredential = secret.Profile.Source
		break
	}
	missingRows.Profiles = slices.DeleteFunc(slices.Clone(missingRows.Profiles), func(p policyrev.ProfileRow) bool { return p.Name == missingName })
	missingSnapshot, err := cedarpolicy.NewSnapshot(in.Revision, missingRows)
	if err != nil {
		return err
	}
	missing := Report{Sources: map[string]Count{}}
	if err := compareRequests(ctx, missingInput, missingSnapshot, missingPeople, &missing); err != nil {
		return err
	}
	missing.checkCounts()
	report.Controls = append(report.Controls, ControlResult{Name: "omit-request-profile", Fixture: fixture,
		Caught: missing.ExitCode() == 1 && slices.ContainsFunc(missing.Differences, func(d Difference) bool {
			return d.Gate == "case-census" && d.Case.Profile == requestsRoute+"/"+missingName
		}), Differences: missing.Differences})
	baseline, err := controlDifferences(ctx, compareRequests, witness, witnessSnapshot, people, report)
	if err != nil {
		return err
	}
	for _, fault := range []struct {
		name   string
		change func(mintAsk) mintAsk
	}{
		{"change-installation", func(m mintAsk) mintAsk { m.Installation += "-wrong-slot"; return m }},
		{"change-mint-permission", func(m mintAsk) mintAsk {
			m.Scope.Permissions = maps.Clone(m.Scope.Permissions)
			m.Scope.Permissions["pull_requests"] = "write"
			return m
		}},
	} {
		mutated := witness
		mutated.changeMint = fault.change
		after, err := controlDifferences(ctx, compareRequests, mutated, witnessSnapshot, people, report)
		if err != nil {
			return err
		}
		diffs := newControlDifferences(baseline, after)
		report.Controls = append(report.Controls, ControlResult{Name: fault.name, Fixture: true, Differences: diffs,
			Caught: slices.ContainsFunc(diffs, func(d Difference) bool {
				return d.Case.Profile == witnessName && d.Case.Request.Path != "" && strings.HasPrefix(d.Before, "allow ") && strings.HasPrefix(d.After, "allow ")
			})})
	}
	readable := witnessRows
	readable.Policies = append(slices.Clone(readable.Policies), policyrev.PolicyRow{
		ID: "control/refuse-readable-pair", Effect: "forbid", Text: `forbid (principal, action == Action::"use", resource == Profile::` + strconv.Quote(witnessName) + `) when { context.target has path && context.target.path like "*/pulls/1" };`,
	})
	changed, err := cedarpolicy.NewSnapshot(in.Revision, readable)
	if err != nil {
		return err
	}
	after, err := controlDifferences(ctx, compareRequests, witness, changed, people, report)
	if err != nil {
		return err
	}
	diffs := newControlDifferences(baseline, after)
	report.Controls = append(report.Controls, ControlResult{Name: "refuse-readable-pair", Fixture: true, Differences: diffs,
		Caught: slices.ContainsFunc(diffs, func(d Difference) bool { return d.Case.Profile == witnessName && d.Case.Variant == "readable-path" })})
	return nil
}

// releaseControls loses what only a release, a judge turned off or a request for two repositories shows. The
// witness is an App of its own, which its person is served at once unless he withholds it.
func releaseControls(ctx context.Context, in Inputs, credentials []policyrev.CredentialRow, policyGroups []string, report *Report) error {
	witness, name, _, err := addControlWitness(ctx, in, credentials, policyGroups, true)
	if err != nil {
		return err
	}
	change, err := in.Convert(witness.Inputs)
	if err != nil {
		return fmt.Errorf("convert deployment with the witness of the release controls: %w", err)
	}
	rows := change.Put
	untouched, err := cedarpolicy.NewSnapshot(in.Revision, rows)
	if err != nil {
		return err
	}
	witness.controlCredential, witness.controlJudgeWays = name, true
	witness.Projects = nil // The witness is in no project, and nobody can answer for its made-up person.
	person := policy.Requester{Operator: controlPerson, Holder: "person:" + controlPerson, Person: true}
	withholding := person
	withholding.Withheld = []string{name}
	served, seconds := witness.Set.Secrets[name], 60
	approved := requests.HeldName{Name: name, Source: served.Source, ProfileDigest: served.ProfileDigest, Lifetime: &seconds,
		Decision: policy.Approval, DecidedBy: controlPerson}
	narrowed, readOnly := approved, false
	narrowed.Decision, narrowed.DecidedBy, narrowed.GitHubAppField, narrowed.GitHubAppReadOnly = policy.Automatic, "", true, &readOnly
	holding := witness
	holding.HeldGrants = []HeldGrant{{withholding, []requests.HeldName{approved}}, {person, []requests.HeldName{narrowed}}}

	personPermit := func(p policyrev.PolicyRow) bool {
		return p.Effect == "permit" && strings.Contains(p.Text, `action == Action::"use", resource == Profile::`+strconv.Quote(name)) &&
			strings.Contains(p.Text, `context.decision == "person"`)
	}
	fieldPermit := func(p policyrev.PolicyRow) bool {
		return p.Effect == "permit" && strings.Contains(p.Text, `action == Action::"app-field", resource == Credential::`+strconv.Quote(name))
	}
	judgeless := "" // How the variant of a question with no judge starts.
	if in.JudgeEnabled {
		judgeless = "without a judge "
	}
	second := witness.Set.Secrets[name].Profile.GitHub.Repositories[1]
	for _, fault := range []struct {
		name    string
		lost    func(policyrev.PolicyRow) bool
		gained  string
		in      Inputs
		compare comparison
		shown   []func(Case) bool // Each must hold for one of the differences.
	}{
		{"lose-person-approval", personPermit, "", witness, compareDecisions,
			[]func(Case) bool{func(c Case) bool { return strings.HasPrefix(c.Variant, judgeless+withheldVariant(true)) }}},
		{"lose-held-grant", func(p policyrev.PolicyRow) bool { return personPermit(p) || fieldPermit(p) }, "", holding, compareHeldGrants,
			[]func(Case) bool{
				func(c Case) bool { return strings.HasPrefix(c.Variant, heldGrant) },
				func(c Case) bool { return strings.HasPrefix(c.Variant, heldNarrowedGrant) },
			}},
		{"forbid-second-repository", func(policyrev.PolicyRow) bool { return false },
			`forbid (principal, action == Action::"use", resource == Profile::` + strconv.Quote(name) + `) when { context.target has graphqlType && context.target has repository && ` +
				`context.target.repository == GitHubRepository::` + strconv.Quote(second) + ` };`, witness, compareRequests,
			[]func(Case) bool{func(c Case) bool { return strings.HasSuffix(c.Variant, pairByGraphQL) }}},
	} {
		faulty := rows
		faulty.Policies = slices.DeleteFunc(slices.Clone(rows.Policies), fault.lost)
		if fault.gained != "" {
			faulty.Policies = append(faulty.Policies, policyrev.PolicyRow{ID: "control/" + fault.name, Effect: "forbid", Text: fault.gained})
		}
		changed, err := cedarpolicy.NewSnapshot(in.Revision, faulty)
		if err != nil {
			return fmt.Errorf("compile control %s: %w", fault.name, err)
		}
		before, err := controlDifferences(ctx, fault.compare, fault.in, untouched, []policy.Requester{person}, report)
		if err != nil {
			return fmt.Errorf("control %s baseline: %w", fault.name, err)
		}
		after, err := controlDifferences(ctx, fault.compare, fault.in, changed, []policy.Requester{person}, report)
		if err != nil {
			return fmt.Errorf("control %s: %w", fault.name, err)
		}
		differences := newControlDifferences(before, after)
		report.Controls = append(report.Controls, ControlResult{Name: fault.name, Fixture: true, Differences: differences,
			Caught: !slices.ContainsFunc(fault.shown, func(shows func(Case) bool) bool {
				return !slices.ContainsFunc(differences, func(d Difference) bool { return shows(d.Case) })
			})})
	}
	return nil
}

func addMutatedPrincipals(principals []policy.Requester, original map[policyPrincipal]bool, mutated []policyPrincipal, states map[string]policy.ProjectState) []policy.Requester {
	tested := principals
	for _, p := range mutated {
		if original[p] {
			continue
		}
		r := p.requester()
		r.ProjectStates = states
		if slices.ContainsFunc(principals, func(existing policy.Requester) bool {
			return existing.Holder == r.Holder && existing.Operator == r.Operator && existing.Service == r.Service && existing.Person == r.Person
		}) {
			continue
		}
		if len(tested) == len(principals) {
			tested = slices.Clip(tested)
		}
		tested = append(tested, r)
	}
	return tested
}

func ownerTableControls(in Inputs, rows policyrev.Rows, usingFixture bool) []OwnerControlResult {
	if len(rows.Credentials) == 0 {
		return []OwnerControlResult{{Name: "missing-owner-table-entry"}, {Name: "shared-owner-table-entry"}}
	}
	results := make([]OwnerControlResult, 0, 2)
	for i, fault := range []struct{ name, reason string }{
		{"missing-owner-table-entry", "missing from the owner table"},
		{"shared-owner-table-entry", "shared is not an owner"},
	} {
		name := rows.Credentials[i%len(rows.Credentials)].Name
		broken := in.Inputs
		broken.Owners = maps.Clone(broken.Owners)
		if i == 0 {
			delete(broken.Owners, name)
		} else {
			broken.Owners[name] = policy.OwnerShared
		}
		change, err := in.Convert(broken)
		control := OwnerControlResult{Name: fault.name, Credential: name, Unknown: []string{}, Fixture: usingFixture}
		var owners *cedarconvert.InvalidOwnersError
		if errors.As(err, &owners) {
			var refused Report
			refused.RejectOwners(owners.Problems)
			control.Unknown = refused.Unknown
			control.Caught = len(owners.Problems) == 1 && owners.Problems[0].Name == name &&
				owners.Problems[0].Reason == fault.reason &&
				reflect.DeepEqual(change, policyrev.PolicyChange{})
		}
		results = append(results, control)
	}
	return results
}

func narrowSharedApproval(in Inputs, rows *policyrev.Rows, witnessApp string) string {
	for _, credential := range rows.Credentials {
		if witnessApp != "" && credential.Name != witnessApp {
			continue
		}
		legacy := in.Sources[credential.Name]
		group, ok := record.GroupOf(credential.Attributes.Owner)
		if !ok || legacy.Owner != policy.OwnerShared || legacy.Tier != policy.TierAgent {
			continue
		}
		ownerTest := "principal in Group::" + strconv.Quote(group)
		for i, p := range rows.Policies {
			if p.Effect != "permit" || len(p.Credentials) != 1 || p.Credentials[0] != credential.Name ||
				!strings.Contains(p.Text, `action == Action::"use", resource == Profile::`) || !strings.Contains(p.Text, automaticCondition) {
				continue
			}
			rows.Policies[i].Text = strings.Replace(p.Text, automaticCondition, automaticCondition+" && "+ownerTest, 1)
			p.ID = fmt.Sprintf("control-owner-approval/%x", sha256.Sum256([]byte(p.ID)))
			p.Text = strings.Replace(p.Text, automaticCondition, `context.decision == "person" && !(`+ownerTest+")", 1)
			rows.Policies = append(rows.Policies, p)
			return credential.Name
		}
	}
	return ""
}

func newControlDifferences(before, after []Difference) []Difference {
	return slices.DeleteFunc(after, func(d Difference) bool {
		return slices.ContainsFunc(before, func(previous Difference) bool { return sameControlDifference(previous, d) })
	})
}

func wrongOwnerDifferences(ctx context.Context, in Inputs, rows policyrev.Rows, principals []policy.Requester, baseline []Difference, app, outsider string, report *Report) ([]Difference, error) {
	rows.Credentials = slices.Clone(rows.Credentials)
	for i, row := range rows.Credentials {
		if row.Name == app {
			rows.Credentials[i].Attributes.Owner = outsider
			break
		}
	}
	mutated, err := cedarpolicy.NewSnapshot(in.Revision, rows)
	if err != nil {
		return nil, err
	}
	after, err := controlDifferences(ctx, compareDecisions, in, mutated, principals, report)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(newControlDifferences(baseline, after), func(d Difference) bool {
		return d.Case.Credential != app || !strings.HasPrefix(d.Before, "person by "+record.AnyoneApprover+" ") ||
			!strings.HasPrefix(d.After, "person by "+outsider+" ") || !strings.HasPrefix(d.Expected, "person by group:")
	}), nil
}

func sameControlDifference(a, b Difference) bool {
	x, y := a.Case, b.Case
	return a.Gate == b.Gate && a.Before == b.Before && a.After == b.After && a.Expected == b.Expected &&
		x.Principal == y.Principal && x.Credential == y.Credential && x.Profile == y.Profile &&
		x.Operation == y.Operation && x.Repository == y.Repository && x.Variant == y.Variant &&
		x.Request.Method == y.Request.Method && x.Request.Path == y.Request.Path && x.Request.Host == y.Request.Host &&
		slices.Equal(x.Request.Repositories, y.Request.Repositories)
}

// controlDifferences is what compare finds. report is told of each question that then had no answer, since a
// control could otherwise pass by what it could not ask.
func controlDifferences(ctx context.Context, compare comparison, in Inputs, snapshot *cedarpolicy.Snapshot, principals []policy.Requester, report *Report) ([]Difference, error) {
	r := Report{Sources: map[string]Count{}}
	if err := compare(ctx, in, snapshot, principals, &r); err != nil {
		return nil, err
	}
	for _, reason := range r.withoutAnswer {
		report.addUnanswered(reason)
	}
	return r.Differences, nil
}

func widenRepository(text, _ string) string {
	m := repositoryEquality.FindStringSubmatch(text)
	if m == nil {
		return text
	}
	repo, _ := strconv.Unquote(m[1])
	owner, _, ok := strings.Cut(repo, "/")
	if !ok {
		return text
	}
	return strings.Replace(text, m[0], `context.target.repository in GitHubAccount::`+strconv.Quote(owner), 1)
}

func widenAccount(text, primary string) string {
	return widenOperationPrincipal(text, strings.Replace(primary, "@", "-peer@", 1), primary)
}

func widenOperationPrincipal(text, from, added string) string {
	original := "Workload::" + strconv.Quote(from)
	scope := "principal == " + original + ","
	if !strings.Contains(text, scope) {
		return text
	}
	text = strings.Replace(text, scope, "principal,", 1)
	return strings.Replace(text, "when { ", "when { (principal == "+original+" || principal == Workload::"+strconv.Quote(added)+") && ", 1)
}

func requireTargetRepository(text, _ string) string {
	return strings.TrimSuffix(text, ";") + " when { context.target has repository };"
}

func admitControlOutsider(text, outsider string) string {
	before, rest, ok := strings.Cut(text, `when { context.decision == "automatic"`)
	if !ok {
		return text
	}
	condition, after, ok := strings.Cut(rest, " }")
	if !ok {
		return text
	}
	// The converted automatic permit puts its optional @maxGrant check last.
	// Keep it outside the widened requester condition so Cedar still validates the annotation.
	const capPrefix = " && (!context.session && context.lifetime <= duration("
	var capSuffix string
	if terms, cap, ok := strings.Cut(condition, capPrefix); ok {
		condition, capSuffix = terms, capPrefix+cap
	}
	return before + `when { context.decision == "automatic" && (principal == Person::` + strconv.Quote(outsider) +
		` || (true` + condition + `))` + capSuffix + ` }` + after
}

func changeRequester(text, outsider string) string {
	match := requesterPerson.FindStringIndex(text)
	if match == nil {
		return text
	}
	return text[:match[0]] + "principal in [Person::" + strconv.Quote(outsider) + text[match[1]:]
}

func fixtureControlInputs(ctx context.Context, base Inputs) (Inputs, error) {
	in, _, _, err := addControlWitness(ctx, base, nil, nil, false)
	return in, err
}

func withControlEntry[K comparable, V any](original map[K]V, key K, value V) map[K]V {
	copy := make(map[K]V, len(original)+1)
	maps.Copy(copy, original)
	copy[key] = value
	return copy
}

// Add the witness only to the gate's copy; the converter and comparisons still see the
// deployment's other credentials, profiles, principals and existing bindings. With forReleases the App also
// has a judge, a second repository and the github_app field, which releaseControls needs. The other controls
// would read another answer with them.
func addControlWitness(ctx context.Context, base Inputs, credentials []policyrev.CredentialRow, policyGroups []string, forReleases bool) (Inputs, string, string, error) {
	const prefix = "policy-gate/agent-secrets/"
	name := strings.ReplaceAll(freshProbeName("POLICY_GATE_CONTROL_APP", func(name string) bool {
		name = strings.ReplaceAll(name, "-", "_")
		_, stored := base.Sources[name]
		if stored || base.Set == nil {
			return stored
		}
		_, served := base.Set.Secrets[name]
		return served || base.Profiles.Lookup(name) != nil
	}), "-", "_")
	owner := freshProbeName("policy-gate-example", func(owner string) bool {
		for _, source := range base.Sources {
			if slices.Contains(source.GitHubOwnerLogins(), owner) {
				return true
			}
		}
		return false
	})
	const appID = "321"
	repositories := []string{owner + "/widgets"}
	tags := map[string]string{policy.TagType: policy.TypeGitHubAppKMS, policy.TagOwner: policy.OwnerShared,
		policy.TagTier: policy.TierAgent, policy.TagGitHubOwners: owner, policy.TagRequesters: controlPerson}
	if forReleases {
		repositories = append(repositories, owner+"/gadgets")
		tags[policy.TagJudge] = "600"
	}
	listed, err := json.Marshal(repositories)
	if err != nil {
		return Inputs{}, "", "", err
	}
	profiles, err := policy.ParseProfiles([]byte(fmt.Sprintf(`{"profiles":[{
		"name":%[1]q,"source":%[1]q,
		"github":{"accounts":[%[2]q],"repositories":%[3]s,
		          "permissions":{"metadata":"read","pull_requests":"read"},"value":"token"}
	}]}`, name, owner, listed)))
	if err != nil {
		return Inputs{}, "", "", err
	}
	id := prefix + strings.ToLower(strings.ReplaceAll(name, "_", "-"))
	loader := policy.Loader{Configuration: policy.Configuration{Prefix: prefix}, Profiles: profiles}
	sources, err := loader.LoadListed(ctx, []secretstore.Listing{{
		ID: id, Source: id, HasCurrentValue: true,
		OnKey: func(context.Context) (bool, error) { return true, nil },
		Tags:  tags,
	}})
	if err != nil {
		return Inputs{}, "", "", err
	}
	applied := loader.ApplyProfiles(sources)
	out := base
	out.Sources = withControlEntry(base.Sources, name, sources.Secrets[name])
	group := controlGroupAddress(base, policyGroups)
	out.Owners = withControlEntry(base.Owners, name, record.GroupPrefix+group)
	out.Groups = controlGroups{base: base.Groups, group: group}
	if forReleases {
		// A person as the owner, since the group above lists nobody and so admits no approval.
		out.Owners[name] = controlPerson
		out.Legacy.FieldSecrets = append(slices.Clone(base.Legacy.FieldSecrets), name)
		out.Legacy.FieldRequesters = append(slices.Clone(base.Legacy.FieldRequesters), controlPerson)
	}
	out.AppIDs = withControlEntry(base.AppIDs, name, appID)
	out.Served = func(credential string) bool {
		return credential == name || base.Served != nil && base.Served(credential)
	}
	if base.Set == nil {
		out.Set, out.Profiles = applied, profiles
	} else {
		copy := *base.Set
		copy.Secrets = withControlEntry(copy.Secrets, name, applied.Secrets[name])
		out.Set = &copy
	}
	address := freshProbeName("policy-gate-control", func(local string) bool {
		account := "google:" + local + "@fixture-project.iam.gserviceaccount.com"
		for _, accounts := range base.APIAccounts {
			if slices.Contains(accounts, account) || slices.Contains(accounts, strings.Replace(account, "@", "-peer@", 1)) {
				return true
			}
		}
		return false
	})
	account := "google:" + address + "@fixture-project.iam.gserviceaccount.com"
	caller, boundOwner := controlOperationBinding(&out, name, owner, base.Legacy.AppOperations, credentials)
	if caller == "" {
		return out, name, "", nil
	}
	peer := strings.Replace(account, "@", "-peer@", 1)
	out.APIAccounts = withControlEntry(base.APIAccounts, caller, append(slices.Clone(base.APIAccounts[caller]), account, peer))
	out.Legacy.Repositories = withControlEntry(base.Legacy.Repositories, account, []string{boundOwner + "/widgets"})
	out.Legacy.Repositories[peer] = []string{boundOwner + "/gadgets"}
	return out, name, account, nil
}

// controlGroups answers for the witness App's owner group, as a group that was read and lists
// nobody, and passes every other name to the group source the gate was given. The control
// comparisons ask Membership alone; the reader methods serve a Run on the witness's own inputs.
type controlGroups struct {
	base  record.Groups
	group string
}

func (g controlGroups) Membership(group, login string) (bool, bool) {
	if group == g.group {
		return false, true
	}
	if g.base == nil {
		// With no source, whom a group names is unknown, as both evaluators answer without one.
		return false, false
	}
	return g.base.Membership(group, login)
}

func (g controlGroups) reader() (gateGroupReader, bool) {
	reader, ok := g.base.(gateGroupReader)
	return reader, ok
}

// Want leaves the witness's group out: Members answers for it, so a directory read would be for a
// group that exists only here. controlGroupAddress picks a group the inputs do not name, so no
// configured group is left out. The copy keeps the caller's slice, which readGroups reads again.
func (g controlGroups) Want(names []string) {
	if reader, ok := g.reader(); ok {
		reader.Want(slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == g.group }))
	}
}

func (g controlGroups) ReadAll(ctx context.Context) {
	if reader, ok := g.reader(); ok {
		reader.ReadAll(ctx)
	}
}

func (g controlGroups) WaitReads(ctx context.Context) {
	if reader, ok := g.reader(); ok {
		reader.WaitReads(ctx)
	}
}

func (g controlGroups) Members(name string) ([]string, bool) {
	if name == g.group {
		return nil, true
	}
	if reader, ok := g.reader(); ok {
		return reader.Members(name)
	}
	return nil, false
}

// controlGroupAddress picks the witness App's owner group against every group the inputs name, so
// that the wrapper answers for no group the deployment configured. It is a strict superset of the
// groups a comparison consults: comparedGroups filters the owner table by ActsAsGitHubApp, and a
// non-App owner's group is still one this must not take, so that loop stays unfiltered here.
func controlGroupAddress(base Inputs, policyGroups []string) string {
	named := map[string]bool{}
	for _, group := range readableGroups(base, comparedGroups(base, policyGroups)) {
		named[group] = true
	}
	for _, owner := range base.Owners {
		if group, ok := record.GroupOf(policy.CanonicalConversionOwner(owner)); ok {
			named[group] = true
		}
	}
	return unusedPrincipal(controlGroupBase, named)
}

func controlOperationBinding(out *Inputs, name, owner string, bindings map[string]config.AppOperationBinding, credentials []policyrev.CredentialRow) (caller, boundOwner string) {
	for _, caller := range []string{"dispatch", "legion-daemond"} {
		if _, exists := bindings[caller]; !exists {
			out.Legacy.AppOperations = withControlEntry(bindings, caller, config.AppOperationBinding{Source: name, AppID: "321"})
			return caller, owner
		}
	}
	for _, caller := range []string{"dispatch", "legion-daemond"} {
		binding := bindings[caller]
		bound := slices.ContainsFunc(credentials, func(row policyrev.CredentialRow) bool {
			return row.Name == binding.Source && row.Attributes.AppID == binding.AppID
		})
		if accounts := out.Sources[binding.Source].GitHubOwnerLogins(); bound && out.Served(binding.Source) && len(accounts) != 0 {
			return caller, accounts[0]
		}
	}
	return "", ""
}
