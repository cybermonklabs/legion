package policygate

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// laterApp and laterProfile name what compareFloors adds to its copy of the rows, as somebody may
// after the conversion. They are legal names: a deployment that has one stops the run, since the
// copy then holds the name twice and does not compile.
const laterApp = "policy-gate.later-app"

func laterProfile(app string) string { return app + ".policy-gate-later" }

// floorRequesters is each form a principal that uses a credential takes, none of them known: a
// workload, a person, and a workload that acts for a person.
var floorRequesters = []policy.Requester{
	{Holder: "policy-gate-floor"},
	{Person: true, Operator: "policy-gate-floor@example.com"},
	{Holder: "policy-gate-floor-for-a-person", Operator: "policy-gate-floor@example.com"},
}

// compareFloors compares what the converted forbids leave open with what the conversion means to
// leave open for each App's tags (decisionsLeftOpen). A floor binds the permits people write after
// the conversion, so no request or decision of today shows that one was lost or weakened.
//
// To a copy of the converted rows it adds a permit for everybody, one more profile of each App and
// one more App, and asks for each App and profile which decisions still allow a use: withheld and
// not, for a second and for a session, as each of floorRequesters. It names no project, issue or
// target, so it does not see a floor that spares a request for one of those, a requester it names,
// or a grant longer than a second that is no session's.
func compareFloors(ctx context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, _ []policy.Requester, report *Report) error {
	rows := snapshot.Rows()
	apps, profiles := rows.Credentials, rows.Profiles
	later := policy.Secret{Name: laterApp, Owner: "policy-gate-later@example.com", Tier: policy.TierAgent}
	rows.Credentials = append(slices.Clone(apps), policyrev.CredentialRow{Name: later.Name,
		Attributes: policyrev.CredentialAttributes{Kind: policy.TypeGitHubApp, Owner: later.Owner, Tier: later.Tier}})
	rows.Profiles = slices.Clone(profiles)
	for _, row := range apps {
		rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: laterProfile(row.Name), Credential: row.Name})
	}
	rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "gate/any-use", Effect: "permit", Text: `permit (principal, action == Action::"use", resource);`})
	open, err := cedarpolicy.Compile(snapshot.Revision(), rows)
	if err != nil {
		return fmt.Errorf("compile the converted floors with an open permit: %w", err)
	}
	projects := make(map[string]string, len(apps))
	compare := func(c Case, kind, name string, app, s policy.Secret) error {
		c.Operation = string(policy.ActionUse)
		_, unserved := in.Unserved[c.Credential]
		// A service approves for nobody, so the App it owns has no approver a floor could ask for.
		direct := !unserved && !policy.ValidPersonOwner(app.Owner) && !policy.ValidGroupOwner(app.Owner) && app.Owner != policy.OwnerShared
		states := map[string]policy.ProjectState{projects[c.Credential]: policy.ProjectPublic}
		for _, withheld := range []bool{false, true} {
			c.Variant = "floor"
			if withheld {
				c.Variant = "floor of a withheld use"
			}
			want := decisionsLeftOpen(app, s, direct, withheld)
		asked:
			for _, r := range floorRequesters {
				r.ProjectStates = states
			lifetimes:
				for _, lifetime := range []policy.Lifetime{{Seconds: 1}, {Session: true}} {
					if err := ctx.Err(); err != nil {
						return err
					}
					var left []string
					for _, decision := range []string{policy.Automatic, "judge", "person"} {
						answer := open.Authorize(cedarpolicy.Request{Action: policy.ActionUse, Name: name, ResourceType: kind, Requester: r,
							Groups: in.Groups, Lifetime: lifetime, Decision: decision, Withheld: withheld})
						if err := cedarAnswerError(answer); err != nil {
							report.unanswered("floor of "+name, err)
							continue lifetimes
						}
						if answer.Kind == decision {
							left = append(left, decision)
						}
					}
					if !slices.Equal(left, want) {
						c.Principal, c.sort = principalLabel(r), principalSort(r)
						addDecisionDifference(report, c, strings.Join(want, ", "), strings.Join(left, ", "))
						break asked // the rest would mostly repeat it
					}
				}
			}
		}
		report.Sources["floors"]++
		return nil
	}
	for _, row := range apps {
		projects[row.Name] = row.Attributes.Project
		app, known := in.Sources[row.Name]
		if !known {
			continue
		}
		if err := compare(Case{Credential: row.Name}, "Credential", row.Name, app, app); err != nil {
			return err
		}
		if err := compare(Case{Credential: row.Name, Profile: laterProfile(row.Name)}, "Profile", laterProfile(row.Name), app, app); err != nil {
			return err
		}
	}
	for _, row := range profiles {
		app, known := in.Sources[row.Credential]
		if !known || row.BindingAppID != "" {
			continue
		}
		s := in.Set.Secrets[row.Name]
		if s.Profile == nil {
			s = app
			if entry := in.Profiles.Lookup(row.Name); entry != nil {
				s.Tier = cmp.Or(entry.Tier, app.Tier)
			}
		}
		if err := compare(Case{Credential: row.Credential, Profile: row.Name}, "Profile", row.Name, app, s); err != nil {
			return err
		}
	}
	return compare(Case{Credential: later.Name}, "Credential", later.Name, later, later)
}

// decisionsLeftOpen is the decisions the conversion means to leave to a later permit for s, a name
// app is behind: automatic on the agent tier, the judge there too or where the App has a judge tag,
// and a person always. An App whose every release a person approves has neither of the first two,
// and a withheld use is never automatic.
//
// It is wider than today's broker in three places, by choice. The judge may decide on the agent
// tier without a judge tag, where automatic is open too. The judge may decide a withheld use, which
// the request path (requests' currentPolicyAdmits) and the judge's own check of the policy (package
// judge) each refuse, and each must go on refusing. A service's own App has no floor, since a
// service approves for nobody and its converted permit names that service alone.
func decisionsLeftOpen(app, s policy.Secret, direct, withheld bool) []string {
	automatic, judge := true, true
	for _, held := range []policy.Secret{app, s} {
		agent := held.Tier == policy.TierAgent && !held.PersonApprovesEveryRelease()
		automatic = automatic && agent
		judge = judge && (agent || held.Judge != 0 && !held.PersonApprovesEveryRelease())
	}
	var left []string
	if (automatic || direct) && !withheld {
		left = append(left, policy.Automatic)
	}
	if judge || direct {
		left = append(left, "judge")
	}
	return append(left, "person")
}
