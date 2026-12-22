package policygate

import (
	"context"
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
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const controlPerson = "policy-gate-control@example.invalid"

var repositoryEquality = regexp.MustCompile(`context\.target\.repository == GitHubRepository::("[^"/]+/[^"/]+")`)
var requesterPerson = regexp.MustCompile(`\bprincipal in \[Person::"(?:[^"\\]|\\.)*"`)

const automaticCondition = `context.decision == "automatic"`

func runControls(ctx context.Context, in Inputs, rows policyrev.Rows, principals []policy.Requester, report *Report) error {
	type fault struct {
		name    string
		matches func(string) bool
		change  func(string, string) string
		compare comparison
	}
	selection := func(s string) bool {
		return strings.Contains(s, `action == Action::"use", resource == Credential::`)
	}
	byName := func(s string) bool {
		return strings.Contains(s, `action == Action::"use", resource == Profile::`)
	}
	appOperation := func(s string) bool {
		return strings.Contains(s, `action == Action::"app-operation", resource == Credential::`)
	}
	faults := []fault{
		{"widen-repository", appOperation, widenRepository, compareSelection},
		{"raise-permission", selection, raisePermission, compareSelection},
		{"widen-principal-reach", selection, admitControlOutsider, compareReach},
		{"change-requester", byName, changeRequester, compareDecisions},
		{"admit-unseen-outsider", byName, admitControlOutsider, compareDecisions},
		{"automatic-to-owner-approval", nil, nil, compareDecisions},
	}
	known := make(map[string]bool, len(principals))
	for _, p := range principals {
		known[p.Operator] = true
	}
	outsider := unusedPrincipal("policy-gate-control-outsider@example.invalid", known)
	fixture, err := fixtureControlInputs(ctx, in)
	if err != nil {
		return fmt.Errorf("build fallback control input: %w", err)
	}
	fixtureRows, err := cedarconvert.Convert(fixture.Inputs)
	if err != nil {
		return fmt.Errorf("convert fallback control input: %w", err)
	}
	fixturePrincipals := []policy.Requester{
		{Person: true, Operator: controlPerson, Holder: "person:" + controlPerson},
		{Person: true, Operator: outsider, Holder: "person:" + outsider},
	}
	productionOutsider := fixturePrincipals[1]
	for _, principal := range principals {
		if principal.Operator == "" && principal.ProjectStates != nil {
			productionOutsider.ProjectStates = principal.ProjectStates
			break
		}
	}
	productionPrincipals := append(slices.Clone(principals), productionOutsider)
	for _, f := range faults {
		if err := ctx.Err(); err != nil {
			return err
		}
		control := ControlResult{Name: f.name}
		for _, input := range []struct {
			in         Inputs
			rows       policyrev.Rows
			principals []policy.Requester
			fixture    bool
		}{{in, rows, productionPrincipals, false}, {fixture, fixtureRows.Put, fixturePrincipals, true}} {
			mutated := input.rows
			mutated.Policies = slices.Clone(input.rows.Policies)
			var changed bool
			if f.change == nil {
				changed = narrowSharedApproval(input.in, &mutated)
			} else {
				for i, p := range mutated.Policies {
					if p.Effect != "permit" || !strings.Contains(p.Text, automaticCondition) || !f.matches(p.Text) {
						continue
					}
					if text := f.change(p.Text, outsider); text != p.Text {
						mutated.Policies[i].Text = text
						changed = true
						break
					}
				}
			}
			if !changed {
				continue
			}
			before, err := controlDifferences(ctx, f.compare, input.in, input.rows, input.principals)
			if err != nil {
				return fmt.Errorf("control %s baseline: %w", f.name, err)
			}
			after, err := controlDifferences(ctx, f.compare, input.in, mutated, input.principals)
			if err != nil {
				return fmt.Errorf("control %s: %w", f.name, err)
			}
			for _, d := range after {
				if !slices.ContainsFunc(before, func(previous Difference) bool { return sameControlDifference(previous, d) }) {
					control.Differences = append(control.Differences, d)
				}
			}
			if len(control.Differences) != 0 {
				control.Caught, control.Fixture = true, input.fixture
				break
			}
		}
		report.Controls = append(report.Controls, control)
	}
	report.OwnerControls = ownerTableControls(in, rows, fixture, fixtureRows.Put)
	return nil
}

func ownerTableControls(in Inputs, rows policyrev.Rows, fixture Inputs, fixtureRows policyrev.Rows) []OwnerControlResult {
	usingFixture := len(rows.Credentials) == 0
	if usingFixture {
		fixture.Convert = in.Convert
		in, rows = fixture, fixtureRows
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
			control.Caught = slices.Equal(owners.Problems, []policy.OwnerProblem{{Name: name, Reason: fault.reason}}) &&
				reflect.DeepEqual(change, policyrev.PolicyChange{})
		}
		results = append(results, control)
	}
	return results
}

func narrowSharedApproval(in Inputs, rows *policyrev.Rows) bool {
	for _, credential := range rows.Credentials {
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
			p.ID += "/control-owner-approval"
			p.Text = strings.Replace(p.Text, automaticCondition, `context.decision == "person" && !(`+ownerTest+")", 1)
			rows.Policies = append(rows.Policies, p)
			return true
		}
	}
	return false
}

func sameControlDifference(a, b Difference) bool {
	x, y := a.Case, b.Case
	return a.Gate == b.Gate && a.Before == b.Before && a.After == b.After && a.Expected == b.Expected &&
		x.Principal == y.Principal && x.Credential == y.Credential && x.Profile == y.Profile &&
		x.Operation == y.Operation && x.Repository == y.Repository && x.Variant == y.Variant &&
		x.Request.Method == y.Request.Method && x.Request.Path == y.Request.Path && x.Request.Host == y.Request.Host &&
		slices.Equal(x.Request.Repositories, y.Request.Repositories)
}

func controlDifferences(ctx context.Context, compare comparison, in Inputs, rows policyrev.Rows, principals []policy.Requester) ([]Difference, error) {
	snapshot, err := cedarpolicy.NewSnapshot(in.Revision, rows)
	if err != nil {
		return nil, err
	}
	r := Report{Sources: map[string]Count{}}
	if err := compare(ctx, in, snapshot, principals, &r); err != nil {
		return nil, err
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

func raisePermission(text, _ string) string {
	head, tail, ok := strings.Cut(text, "permit (")
	if !ok || strings.Contains(tail, `"pull_requests:write"`) || !strings.Contains(tail, `"pull_requests:read"`) {
		return text
	}
	return strings.Replace(head, "pull_requests:read", "pull_requests:write", 1) + "permit (" +
		strings.Replace(tail, `"pull_requests:read"`, `"pull_requests:read", "pull_requests:write"`, 1)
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
	return before + `when { context.decision == "automatic" && (principal == Person::` + strconv.Quote(outsider) +
		` || (true` + condition + `)) }` + after
}

func changeRequester(text, outsider string) string {
	match := requesterPerson.FindStringIndex(text)
	if match == nil {
		return text
	}
	return text[:match[0]] + "principal in [Person::" + strconv.Quote(outsider) + text[match[1]:]
}

// An existing App cannot witness a widening if another profile already covers it or its install
// is not served. The fallback gives each fault a distinguishing case without granting live access.
func fixtureControlInputs(ctx context.Context, base Inputs) (Inputs, error) {
	const prefix, name = "policy-gate/agent-secrets/", "POLICY_GATE_CONTROL_APP"
	const account = "google:control@fixture-project.iam.gserviceaccount.com"
	const value = `{"app_id":"321","kms_key_version":"projects/example/locations/global/keyRings/apps/cryptoKeys/github/cryptoKeyVersions/1"}`
	profiles, err := policy.ParseProfiles([]byte(`{"profiles":[{
		"name":"POLICY_GATE_CONTROL_READ","source":"POLICY_GATE_CONTROL_APP",
		"github":{"accounts":["policy-gate-example"],"repositories":["policy-gate-example/widgets"],
		          "permissions":{"metadata":"read","pull_requests":"read"},"value":"token"}
	}]}`))
	if err != nil {
		return Inputs{}, err
	}
	store := memory.New(memory.Secret{
		Name: prefix + "policy-gate-control-app", Value: value,
		Tags: map[string]string{policy.TagType: policy.TypeGitHubAppKMS, policy.TagOwner: policy.OwnerShared,
			policy.TagTier: policy.TierAgent, policy.TagGitHubOwners: "policy-gate-example", policy.TagRequesters: controlPerson},
	})
	loader := policy.Loader{Configuration: policy.Configuration{Prefix: prefix}, Profiles: profiles, Store: store}
	sources, err := loader.Load(ctx)
	if err != nil {
		return Inputs{}, err
	}
	return Inputs{
		Inputs: cedarconvert.Inputs{
			Set: loader.ApplyProfiles(sources), Profiles: profiles,
			Sources: sources.Secrets, Values: map[string]string{name: value},
			Owners:      map[string]string{name: "group:policy-gate@example.invalid"},
			APIAccounts: map[string][]string{"dispatch": {account}},
			Legacy: config.LegacyGitHubInputs{
				AppOperations: map[string]config.AppOperationBinding{"dispatch": {Source: name, AppID: "321"}},
				Repositories:  map[string][]string{account: {"policy-gate-example/widgets"}},
			},
		},
		Revision: base.Revision,
		Served:   func(credential string) bool { return credential == name },
	}, nil
}
