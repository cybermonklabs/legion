package cedarconvert

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

type Inputs struct {
	Set      *policy.Set
	Profiles policy.Profiles
	// Sources are needed because applying profiles removes the stored App's own entry
	// and can replace its tier, requesters, accounts and lifetime in each served profile.
	Sources       map[string]policy.Secret
	OwnerProblems []policy.OwnerProblem
	Values        map[string]string
	Legacy        config.LegacyGitHubInputs
	APIAccounts   map[string][]string
}

type InvalidOwnersError struct {
	Problems []policy.OwnerProblem
}

func (e *InvalidOwnersError) Error() string {
	var message strings.Builder
	message.WriteString("convert GitHub Apps: invalid owners: ")
	for i, problem := range e.Problems {
		if i != 0 {
			message.WriteString("; ")
		}
		message.WriteString(problem.Name)
		message.WriteString(" (")
		message.WriteString(problem.Reason)
		message.WriteByte(')')
	}
	return message.String()
}

// CheckOwners includes rejected metadata because a refused App can be absent from Sources.
func CheckOwners(in Inputs) error {
	byName := make(map[string]string)
	for _, problem := range in.OwnerProblems {
		byName[problem.Name] = problem.Reason
	}
	for name, source := range in.Sources {
		if !policy.ActsAsGitHubApp(source.Type()) {
			continue
		}
		if _, reported := byName[name]; reported {
			continue
		}
		if reason := policy.ConversionOwnerProblem(source.Owner); reason != "" {
			byName[name] = reason
		}
	}
	if len(byName) == 0 {
		return nil
	}
	problems := make([]policy.OwnerProblem, 0, len(byName))
	for name, reason := range byName {
		problems = append(problems, policy.OwnerProblem{Name: name, Reason: reason})
	}
	slices.SortFunc(problems, func(a, b policy.OwnerProblem) int { return cmp.Compare(a.Name, b.Name) })
	return &InvalidOwnersError{Problems: problems}
}

type conversion struct {
	rows        policyrev.Rows
	credentials map[string]policyrev.CredentialRow
	profiles    map[string]policyrev.ProfileRow
}

func Convert(in Inputs) (policyrev.PolicyChange, error) {
	if err := CheckOwners(in); err != nil {
		return policyrev.PolicyChange{}, err
	}
	if in.Set == nil {
		return policyrev.PolicyChange{}, fmt.Errorf("convert GitHub Apps: no applied policy set")
	}
	c := conversion{credentials: make(map[string]policyrev.CredentialRow), profiles: make(map[string]policyrev.ProfileRow)}
	for _, name := range slices.Sorted(maps.Keys(in.Sources)) {
		secret := in.Sources[name]
		if !policy.ActsAsGitHubApp(secret.Type()) {
			continue
		}
		row, err := credentialRow(name, secret, in.Values[name])
		if err != nil {
			return policyrev.PolicyChange{}, err
		}
		c.credentials[name] = row
		c.rows.Credentials = append(c.rows.Credentials, row)
	}
	for _, name := range slices.Sorted(maps.Keys(in.Set.Secrets)) {
		served := in.Set.Secrets[name]
		p := served.Profile
		if p == nil {
			continue
		}
		row, moved := c.credentials[p.Source]
		if !moved {
			continue
		}
		if err := c.addProfile(p, served.Proxy); err != nil {
			return policyrev.PolicyChange{}, err
		}
		if err := c.addUse(row, served, in.Set.ProxyRules(), in.Profiles.FileRules()); err != nil {
			return policyrev.PolicyChange{}, err
		}
	}
	for _, name := range in.Profiles.Names() {
		// Only the applied set can confer access. Keep the file entry's row
		// when it was refused, but do not give it any permits.
		if _, served := c.profiles[name]; served {
			continue
		}
		p := in.Profiles.Lookup(name)
		if _, moved := c.credentials[p.Source]; !moved {
			continue
		}
		if err := c.addProfile(p, policy.ProfileKind(p, in.Sources[p.Source].Proxy)); err != nil {
			return policyrev.PolicyChange{}, err
		}
	}
	for _, row := range c.rows.Credentials {
		limit := floorLimit(row.Attributes.Tier, row.Attributes.Admin)
		if limit != "" {
			c.addPolicy("converted/"+row.Name+"/floor", "forbid", row.Name,
				statement("forbid", "principal", "use", "resource in "+entity("Credential", row.Name), "", "", limit))
		}
	}
	if len(c.credentials) != 0 {
		c.addPolicy("converted/withheld-floor", "forbid", "", statement("forbid", "principal", "use", "resource", "context.withheld", "", judgeOrPerson))
	}
	if err := c.addAppOperations(in); err != nil {
		return policyrev.PolicyChange{}, err
	}
	c.addAppField(in.Legacy)
	c.addAdministration()
	for _, name := range slices.Sorted(maps.Keys(c.profiles)) {
		c.rows.Profiles = append(c.rows.Profiles, c.profiles[name])
	}
	slices.SortFunc(c.rows.Policies, func(a, b policyrev.PolicyRow) int { return cmp.Compare(a.ID, b.ID) })
	for i, row := range c.rows.Policies {
		if i > 0 && c.rows.Policies[i-1].ID == row.ID {
			return policyrev.PolicyChange{}, fmt.Errorf("converted policy ID %q is not unique", row.ID)
		}
		parsed, err := cedarpolicy.ParsePolicy(row.ID, row.Text)
		if err != nil {
			return policyrev.PolicyChange{}, err
		}
		if err := cedarpolicy.CheckAnnotations(parsed); err != nil {
			return policyrev.PolicyChange{}, err
		}
	}
	return policyrev.PolicyChange{Name: "github-apps", Author: "broker:conversion", Via: "conversion", Put: c.rows}, nil
}

func credentialRow(name string, s policy.Secret, raw string) (policyrev.CredentialRow, error) {
	typ, storeID, _, err := policy.ParseTypeSource(s.Source)
	if err != nil {
		return policyrev.CredentialRow{}, fmt.Errorf("convert %s: %w", name, err)
	}
	value, err := secrets.ParseValue(typ, raw)
	if err != nil {
		return policyrev.CredentialRow{}, fmt.Errorf("convert %s: %w", name, err)
	}
	legacy := map[string]string{policy.TagType: typ}
	if s.Proxy != "" {
		legacy[policy.TagProxy] = s.Proxy
	}
	if s.ProxyNarrowed {
		legacy[policy.TagProxyNarrowed] = policy.ProxyNarrowedTrue
	}
	if s.SessionDefault {
		legacy[policy.TagDefaultGrant] = policy.DefaultGrantSession
	}
	if s.SupersededBy != "" {
		legacy[policy.TagSupersededBy] = s.SupersededBy
	}
	if s.Guidance != "" {
		legacy[policy.TagGuidance] = s.Guidance
	}
	accounts := s.GitHubOwnerLogins()
	return policyrev.CredentialRow{Name: name, StoreID: storeID, Attributes: policyrev.CredentialAttributes{
		Kind: policy.TypeGitHubApp, Owner: s.Owner, Tier: s.Tier, Admin: s.Admin, Project: s.Project, ProjectChannels: s.ProjectChannels,
		Proxied: s.Proxy != "", Accounts: accounts, AppID: cmp.Or(value.GitHubApp.AppID, value.GitHubAppKMS.AppID), Legacy: legacy,
	}}, nil
}

func (c *conversion) addProfile(p *policy.Profile, proxy string) error {
	if _, exists := c.profiles[p.Name]; exists {
		return fmt.Errorf("profile %q would replace another converted profile", p.Name)
	}
	github, err := json.Marshal(p.GitHub)
	if err != nil {
		return fmt.Errorf("profile %s GitHub scope: %w", p.Name, err)
	}
	allow, err := json.Marshal(p.Allow)
	if err != nil {
		return fmt.Errorf("profile %s proxy allow: %w", p.Name, err)
	}
	c.profiles[p.Name] = policyrev.ProfileRow{Name: p.Name, Credential: p.Source, GitHub: github, Allow: allow, ProxyKind: proxy}
	return nil
}

func (c *conversion) addPolicy(id, effect, credential, text string) {
	covered := []string{credential}
	if credential == "" {
		covered = make([]string, 0, len(c.credentials))
		if id == "converted/withheld-floor" {
			for _, row := range c.rows.Credentials {
				covered = append(covered, row.Name)
			}
		}
	}
	const policyIDLimit = 255
	if len(id) > policyIDLimit {
		// A credential and its profile can each have a valid name whose
		// combined ID exceeds Cedar's limit.
		digest := sha256.Sum256([]byte(id))
		id = id[:policyIDLimit-1-2*sha256.Size] + ":" + hex.EncodeToString(digest[:])
	}
	c.rows.Policies = append(c.rows.Policies, policyrev.PolicyRow{ID: id, Effect: effect, Credentials: covered, Text: text})
}

func entity(typ, id string) string { return typ + "::" + strconv.Quote(id) }

func statement(effect, principal, action, resource, first, second, unless string) string {
	var text strings.Builder
	text.WriteString(effect + " (" + principal + ", action == " + entity("Action", action) + ", " + resource + ")")
	if first != "" {
		text.WriteString(" when { " + first + " }")
	}
	if second != "" {
		text.WriteString(" when { " + second + " }")
	}
	if unless != "" {
		text.WriteString(" unless { " + unless + " }")
	}
	text.WriteByte(';')
	return text.String()
}
