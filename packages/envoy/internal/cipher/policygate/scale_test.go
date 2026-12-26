package policygate

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

func productionShapeInputs(t testing.TB, recordedProjects bool) Inputs {
	t.Helper()
	var stored []memory.Secret
	var profiles []string
	appIDs, owners := map[string]string{}, map[string]string{}
	for i := range 11 {
		name := fmt.Sprintf("github.scale.app%d", i)
		account := "acme"
		if i >= 6 {
			account = fmt.Sprintf("acme%d", i)
		}
		owner, tableOwner := policy.OwnerShared, "group:scale@example.invalid"
		if recordedProjects && i%3 != 0 {
			owner = fmt.Sprintf("person%d@example.invalid", 100+i)
			tableOwner = owner
		}
		value := strings.Replace(requestAppValue, `"321"`, fmt.Sprintf(`"%d"`, 321+i), 1)
		secret := policytest.TypeSecret(name, owner, policy.TierAgent, policy.TypeGitHubAppKMS, value)
		secret.Tags[policy.TagGitHubOwners] = account
		secret.Tags[policy.TagJudge] = "300"
		stored = append(stored, secret)
		profiles = append(profiles, fmt.Sprintf(`{"name":"FILE_%d","source":%q,"github":{"accounts":[%q],"repositories":["%s/widgets"],"permissions":{"metadata":"read","pull_requests":"read"},"value":"token"}}`, i, name, account, account))
		appIDs[name], owners[name] = fmt.Sprint(321+i), tableOwner
	}
	// Production serves this shape with a directory account, so the group the owner table names
	// is one the gate reads. It lists nobody here, as the fixture's people hold their Apps by
	// name: the gate knows the group's members rather than assuming it has none.
	directory := fixtureDirectory{groups: map[string][]string{"scale@example.invalid": nil}}
	loader := policytest.Loader(memory.New(stored...))
	loader.Groups = directory
	loader.Profiles = policytest.Profiles(t, policytest.Declaring(policytest.ProfilesFile(profiles...), "scale"))
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	in := Inputs{
		Inputs:       cedarconvert.Inputs{Set: loader.ApplyProfiles(raw), Profiles: loader.Profiles, Sources: raw.Secrets, AppIDs: appIDs, Owners: owners},
		JudgeEnabled: true,
		Groups:       directory,
		Served:       func(name string) bool { return appIDs[name] != "" },
		Repositories: func(_ context.Context, _, owner string) (RepositorySample, error) {
			return RepositorySample{Names: []string{owner + "/widgets", owner + "/tools"}, Total: 2}, nil
		},
	}
	for i := range 150 {
		in.Persons = append(in.Persons, fmt.Sprintf("person%d@example.invalid", i))
	}
	if recordedProjects {
		for i := range 100 {
			in.Principals = append(in.Principals, policy.Requester{
				Holder: fmt.Sprintf("recorded-named:%d", i), Operator: in.Persons[i],
				Named: []string{fmt.Sprintf("PROJECT%d", i)},
			})
		}
	} else {
		for i := range 6 {
			in.Principals = append(in.Principals, policy.Requester{
				Holder: fmt.Sprintf("recorded-session:%d", i), Operator: in.Persons[i],
			})
		}
	}
	if len(in.Set.Secrets) != 66 || len(in.Sources) != 11 {
		t.Fatalf("scale fixture has %d Apps and %d profiles; want 11 and 66; raw refusals: %+v; applied refusals: %+v", len(in.Sources), len(in.Set.Secrets), raw.Refused, in.Set.Refused)
	}
	return in
}

func TestPolicyGateProductionShapeFixture(t *testing.T) {
	for _, fixture := range []struct {
		name             string
		recordedProjects bool
		sessions         int
	}{
		{name: "original", sessions: 6},
		{name: "recorded-projects", recordedProjects: true, sessions: 100},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			in := productionShapeInputs(t, fixture.recordedProjects)
			if len(in.Persons) != 150 || len(in.Principals) != fixture.sessions || !in.JudgeEnabled {
				t.Fatalf("scale fixture has %d people, %d recorded principals, judge enabled %t", len(in.Persons), len(in.Principals), in.JudgeEnabled)
			}
			change, err := cedarconvert.Convert(in.Inputs)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := cedarpolicy.NewSnapshot(0, change.Put)
			if err != nil {
				t.Fatal(err)
			}
			report := Report{Sources: make(map[string]Count)}
			principals := gatePrincipals(t.Context(), in, change.Put, &report)
			classes, _ := snapshot.Compiled().PrincipalClasses(principals, nil)
			if len(principals) < 300 || len(classes) >= len(principals)/10 {
				t.Fatalf("production-shaped fixture did not combine equivalent Cedar principals: %d classes for %d principals", len(classes), len(principals))
			}
		})
	}
}

func BenchmarkPolicyGateProductionShape(b *testing.B) {
	benchmarkPolicyGateProductionShape(b, productionShapeInputs(b, false))
}

func BenchmarkPolicyGateProductionShapeRecordedProjects(b *testing.B) {
	benchmarkPolicyGateProductionShape(b, productionShapeInputs(b, true))
}

func benchmarkPolicyGateProductionShape(b *testing.B, in Inputs) {
	b.Helper()
	for b.Loop() {
		report, err := Run(b.Context(), in, true)
		if err != nil || report.ExitCode() != 0 || len(report.Differences) != 0 || report.Sources["principals"] < 300 ||
			report.Sources[requestsRoute] == 0 || len(report.Controls) != 11 || len(report.OwnerControls) != 2 {
			b.Fatalf("gate exit %d, unknown %v, %d differences, %d controls, err %v", report.ExitCode(), report.Unknown, len(report.Differences), len(report.Controls), err)
		}
		b.ReportMetric(float64(report.Sources["principals"]), "principals/op")
		b.ReportMetric(float64(report.Sources[requestsRoute]), "requests/op")
	}
}
