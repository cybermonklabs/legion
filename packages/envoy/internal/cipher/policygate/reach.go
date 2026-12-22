package policygate

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

func compareReach(ctx context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, principals []policy.Requester, report *Report) error {
	legacy := make(map[string][]policy.Secret)
	for _, secret := range legacyAppProfiles(in) {
		if secret.Profile.GitHub != nil && secret.Profile.GitHub.Value != githubname.ValueApp && in.Served(secret.Profile.Source) {
			legacy[secret.Profile.Source] = append(legacy[secret.Profile.Source], secret)
		}
	}
	operations, err := legacyOperationReach(in)
	if err != nil {
		return err
	}
	rows := snapshot.Rows()
	type credentialReach struct {
		project   string
		converted bool
	}
	credentials := make(map[string]credentialReach, len(rows.Credentials)+len(legacy))
	for _, row := range rows.Credentials {
		_, unserved := in.Unserved[row.Name]
		if row.Attributes.Kind == policy.TypeGitHubApp && (in.Served(row.Name) || unserved) {
			credentials[row.Name] = credentialReach{project: row.Attributes.Project, converted: true}
		}
	}
	for name := range legacy {
		if _, found := credentials[name]; !found {
			credentials[name] = credentialReach{}
		}
	}
	for _, name := range operations {
		if _, found := credentials[name]; !found {
			credentials[name] = credentialReach{}
		}
	}
	profiles := make(map[string][]string)
	for _, row := range rows.Profiles {
		if credentials[row.Credential].converted {
			profiles[row.Credential] = append(profiles[row.Credential], row.Name)
		}
	}
	compiled := snapshot.Compiled().PrincipalParts()
	if report.Sources == nil {
		report.Sources = make(map[string]Count)
	}
	report.Sources["reach cases"] = 0
	for _, name := range slices.Sorted(maps.Keys(credentials)) {
		if in.controlCredential != "" && name != in.controlCredential {
			continue
		}
		credential := credentials[name]
		for _, r := range principals {
			if err := ctx.Err(); err != nil {
				return err
			}
			before := !r.Restricted && !r.Person && operations[r.Holder] == name
			if !before {
				before, err = legacyProfileReach(in.Set, legacy[name], r)
				if err != nil {
					return fmt.Errorf("legacy reach of %s on %s: %w", principalLabel(r), name, err)
				}
			}
			var after bool
			if credential.converted {
				after, err = convertedReach(compiled, snapshot, in, name, credential.project, profiles[name], r)
				if err != nil {
					return fmt.Errorf("converted reach of %s on %s: %w", principalLabel(r), name, err)
				}
			}
			report.Sources["reach cases"]++
			if before != after {
				report.Differences = append(report.Differences, Difference{Gate: "reach", Case: Case{Principal: principalLabel(r), Credential: name}, Before: automaticWord(before), After: automaticWord(after)})
			}
		}
	}
	return nil
}

func legacyProfileReach(set *policy.Set, profiles []policy.Secret, r policy.Requester) (bool, error) {
	// The projection is about eligible principals, not which resource project or channel the
	// target requires. Session withholding still limits which Apps the session may use.
	r.Named = nil
	var public map[string]policy.ProjectState
	for _, secret := range profiles {
		if secret.Project != "" {
			if public == nil {
				public = make(map[string]policy.ProjectState)
			}
			public[secret.Project] = policy.ProjectPublic
			r.ProjectStates = public
		}
		d, err := set.Evaluate(secret.Name, r)
		if err != nil || d.Outcome == policy.Automatic {
			return d.Outcome == policy.Automatic, err
		}
	}
	return false, nil
}

func legacyOperationReach(in Inputs) (map[string]string, error) {
	reach := make(map[string]string)
	for caller, binding := range in.Legacy.AppOperations {
		if !in.Served(binding.Source) || len(in.APIAccounts[caller]) == 0 {
			continue
		}
		source, ok := in.Sources[binding.Source]
		if !ok || !policy.ActsAsGitHubApp(source.Type()) {
			continue
		}
		value, _ := policy.TrimLineEnding(in.Values[binding.Source])
		parsed, err := secrets.ParseValue(source.Type(), value)
		if err != nil {
			return nil, fmt.Errorf("App-operation binding for %s: %w", caller, err)
		}
		if cmp.Or(parsed.GitHubApp.AppID, parsed.GitHubAppKMS.AppID) != binding.AppID {
			continue
		}
		for _, account := range in.APIAccounts[caller] {
			reach[account] = binding.Source
		}
	}
	return reach, nil
}

func convertedReach(compiled *cedarpolicy.Compiled, snapshot *cedarpolicy.Snapshot, in Inputs, name, project string, profiles []string, r policy.Requester) (bool, error) {
	if r.Restricted {
		return false, nil
	}
	req := cedarpolicy.Request{Action: policy.ActionUse, Name: name, ResourceType: "Credential", Requester: r, Decision: policy.Automatic, Groups: in.Groups}
	if !snapshot.Withholds(r, name) {
		if project != "" && r.ProjectStates[project] == policy.ProjectStateUnknown {
			// The state is needed to build the resource, but is not used in PrincipalParts.
			req.Requester.ProjectStates = map[string]policy.ProjectState{project: policy.ProjectPublic}
		}
		a := compiled.Authorize(req)
		if err := cedarAnswerError(a); err != nil || a.Kind == policy.Automatic {
			return a.Kind == policy.Automatic, err
		}
	}
	if r.Person {
		return false, nil
	}
	req.Action = policy.ActionAppOperation
	a := compiled.Authorize(req)
	if err := cedarAnswerError(a); err != nil || a.Kind == policy.Automatic {
		return a.Kind == policy.Automatic, err
	}
	req.ResourceType = "Profile"
	for _, profile := range profiles {
		req.Name = profile
		a = compiled.Authorize(req)
		if err := cedarAnswerError(a); err != nil || a.Kind == policy.Automatic {
			return a.Kind == policy.Automatic, err
		}
	}
	return false, nil
}
