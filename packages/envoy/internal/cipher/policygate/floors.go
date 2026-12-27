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

// compareFloors compares what the converted forbids leave open with what today's tags do. A floor
// binds the permits people write after the conversion, so no request or decision of today shows
// that one was lost or weakened. It adds a permit for everybody to a copy of the converted
// policies and asks for each App and profile which decisions still allow a use, as its owner asks
// it and as one that is withheld.
func compareFloors(ctx context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, _ []policy.Requester, report *Report) error {
	rows := snapshot.Rows()
	rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "gate/any-use", Effect: "permit", Text: `permit (principal, action == Action::"use", resource);`})
	open, err := cedarpolicy.Compile(snapshot.Revision(), rows)
	if err != nil {
		return fmt.Errorf("compile the converted floors with an open permit: %w", err)
	}
	projects := make(map[string]string, len(rows.Credentials))
	compare := func(c Case, kind, name string, app, s policy.Secret) error {
		c.Operation = string(policy.ActionUse)
		_, unserved := in.Unserved[c.Credential]
		// A service approves for nobody, so the App it owns has no approver a floor could ask for.
		direct := !unserved && !policy.ValidPersonOwner(app.Owner) && !policy.ValidGroupOwner(app.Owner) && app.Owner != policy.OwnerShared
		r := policy.Requester{Holder: "policy-gate-floor", ProjectStates: map[string]policy.ProjectState{projects[c.Credential]: policy.ProjectPublic}}
		for _, withheld := range []bool{false, true} {
			if err := ctx.Err(); err != nil {
				return err
			}
			var left []string
			for _, decision := range []string{policy.Automatic, "judge", "person"} {
				answer := open.Authorize(cedarpolicy.Request{Action: policy.ActionUse, Name: name, ResourceType: kind, Requester: r,
					Groups: in.Groups, Lifetime: policy.Lifetime{Seconds: 1}, Decision: decision, Withheld: withheld})
				if err := cedarAnswerError(answer); err != nil {
					return fmt.Errorf("floor of %s: %w", name, err)
				}
				if answer.Kind == decision {
					left = append(left, decision)
				}
			}
			c.Variant = "floor"
			if withheld {
				c.Variant = "floor of a withheld use"
			}
			if today := decisionsLeftOpen(app, s, direct, withheld); !slices.Equal(left, today) {
				addDecisionDifference(report, c, strings.Join(today, ", "), strings.Join(left, ", "))
			}
		}
		report.Sources["floors"]++
		return nil
	}
	for _, row := range rows.Credentials {
		projects[row.Name] = row.Attributes.Project
		app, known := in.Sources[row.Name]
		if !known {
			continue
		}
		if err := compare(Case{Credential: row.Name}, "Credential", row.Name, app, app); err != nil {
			return err
		}
	}
	for _, row := range rows.Profiles {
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
	return nil
}

// decisionsLeftOpen is the decisions today's tags leave to a permit for s, a name app is behind:
// automatic on the agent tier, the judge there too or where the App has a judge tag, and a person
// always. An App whose every release a person approves has neither of the first two, a service's
// own has all three, and a withheld use is never automatic.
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
