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
	Set         *policy.Set
	Profiles    policy.Profiles
	Sources     map[string]policy.Secret
	Owners      map[string]string
	Unserved    map[string]string
	Values      map[string]string
	Legacy      config.LegacyGitHubInputs
	APIAccounts map[string][]string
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
		message.WriteString(problem.DiagnosticName())
		message.WriteString(" (")
		message.WriteString(problem.Reason)
		message.WriteByte(')')
		if problem.Value != "" {
			message.WriteString(", value ")
			message.WriteString(problem.Value)
		}
	}
	return message.String()
}

// CheckOwnerTableValues validates the table without a listing of credentials.
func CheckOwnerTableValues(owners map[string]string) error {
	var problems []policy.OwnerProblem
	for name, value := range owners {
		if reason := ownerTableValueProblem(value, policy.CanonicalConversionOwner(value)); reason != "" {
			problems = append(problems, policy.OwnerProblem{Name: name, Reason: reason, Value: describeOwnerValue(value)})
		}
	}
	return invalidOwners(problems)
}

func CheckOwners(in Inputs) error {
	var problems []policy.OwnerProblem
	for name, source := range in.Sources {
		if !policy.ActsAsGitHubApp(source.Type()) {
			continue
		}
		value, listed := in.Owners[name]
		owner := policy.CanonicalConversionOwner(value)
		legacy := policy.CanonicalConversionOwner(source.Owner)
		reason := ownerTableValueProblem(value, owner)
		switch {
		case !listed:
			reason = "missing from the owner table"
		case reason == "" && legacy != owner && policy.ConversionOwnerProblem(legacy) == "":
			reason = "owner-table-differs"
		}
		if reason != "" {
			problem := policy.OwnerProblem{Name: name, Reason: reason}
			if listed {
				problem.Value = describeOwnerValue(value)
			}
			problems = append(problems, problem)
		}
	}
	for name, value := range in.Owners {
		if !policy.ActsAsGitHubApp(in.Sources[name].Type()) {
			problems = append(problems, policy.OwnerProblem{
				Name: name, Reason: "owner table key does not name a listed GitHub App", Value: describeOwnerValue(value),
			})
		}
	}
	return invalidOwners(problems)
}

func ownerTableValueProblem(value, owner string) string {
	if owner == "" {
		return "owner table value is empty"
	}
	reason := policy.ConversionOwnerProblem(owner)
	if strings.HasPrefix(owner, "group:") && (value != owner || reason != "") {
		return "group owner must use group:<lowercase email>"
	}
	return reason
}

func invalidOwners(problems []policy.OwnerProblem) error {
	if len(problems) == 0 {
		return nil
	}
	slices.SortFunc(problems, func(a, b policy.OwnerProblem) int { return cmp.Compare(a.Name, b.Name) })
	return &InvalidOwnersError{Problems: problems}
}

func describeOwnerValue(value string) string {
	const displayLimit = 256
	if len(value) <= displayLimit {
		if quoted := strconv.Quote(value); len(quoted) <= displayLimit {
			return quoted
		}
	}
	return fmt.Sprintf("<%d bytes omitted>", len(value))
}

type conversion struct {
	rows              policyrev.Rows
	servedCredentials map[string]policyrev.CredentialRow
	profiles          map[string]policyrev.ProfileRow
}

func Convert(in Inputs) (policyrev.PolicyChange, error) {
	if err := CheckOwners(in); err != nil {
		return policyrev.PolicyChange{}, err
	}
	if in.Set == nil {
		return policyrev.PolicyChange{}, fmt.Errorf("convert GitHub Apps: no applied policy set")
	}
	c := conversion{servedCredentials: make(map[string]policyrev.CredentialRow), profiles: make(map[string]policyrev.ProfileRow)}
	for _, name := range slices.Sorted(maps.Keys(in.Sources)) {
		secret := in.Sources[name]
		if !policy.ActsAsGitHubApp(secret.Type()) {
			continue
		}
		_, unserved := in.Unserved[name]
		row, err := credentialRow(name, secret, policy.CanonicalConversionOwner(in.Owners[name]), in.Values[name], unserved)
		if err != nil {
			return policyrev.PolicyChange{}, err
		}
		if !unserved {
			c.servedCredentials[name] = row
		}
		c.rows.Credentials = append(c.rows.Credentials, row)
	}
	for _, name := range slices.Sorted(maps.Keys(in.Set.Secrets)) {
		served := in.Set.Secrets[name]
		p := served.Profile
		if p == nil {
			continue
		}
		row, moved := c.servedCredentials[p.Source]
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
		if _, moved := c.servedCredentials[p.Source]; !moved {
			continue
		}
		if err := c.addProfile(p, policy.ProfileKind(p, in.Sources[p.Source].Proxy)); err != nil {
			return policyrev.PolicyChange{}, err
		}
	}
	for _, row := range c.rows.Credentials {
		if _, served := c.servedCredentials[row.Name]; !served || isService(in.Sources[row.Name].Owner) {
			continue
		}
		limit := floorLimit(row.Attributes.Tier, row.Attributes.Admin)
		if limit != "" {
			c.addPolicy("converted/"+row.Name+"/floor", "forbid", row.Name,
				statement("forbid", "principal", "use", "resource in "+entity("Credential", row.Name), "", "", limit))
		}
	}
	c.addWithholdingFloor()
	if err := c.addAppOperations(in); err != nil {
		return policyrev.PolicyChange{}, err
	}
	c.addAppField(in)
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

func credentialRow(name string, s policy.Secret, owner, raw string, unserved bool) (policyrev.CredentialRow, error) {
	typ, storeID, _, err := policy.ParseTypeSource(s.Source)
	if err != nil {
		return policyrev.CredentialRow{}, fmt.Errorf("convert %s: %w", name, err)
	}
	var appID string
	if !unserved {
		value, err := secrets.ParseValue(typ, raw)
		if err != nil {
			return policyrev.CredentialRow{}, fmt.Errorf("convert %s: %w", name, err)
		}
		appID = cmp.Or(value.GitHubApp.AppID, value.GitHubAppKMS.AppID)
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
		Kind: policy.TypeGitHubApp, Owner: owner, Tier: s.Tier, Admin: s.Admin, Project: s.Project, ProjectChannels: s.ProjectChannels,
		Proxied: s.Proxy != "", Accounts: accounts, AppID: appID, Legacy: legacy,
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

func (c *conversion) addWithholdingFloor() {
	covered := slices.Sorted(maps.Keys(c.servedCredentials))
	if len(covered) == 0 {
		return
	}
	resources := make([]string, len(covered))
	for i, name := range covered {
		resources[i] = entity("Credential", name)
	}
	condition := "context.withheld && resource in [" + strings.Join(resources, ", ") + "]"
	c.rows.Policies = append(c.rows.Policies, policyrev.PolicyRow{
		ID: "converted/withheld-floor", Effect: "forbid", Credentials: covered,
		Text: statement("forbid", "principal", "use", "resource", condition, "", judgeOrPerson),
	})
}

func (c *conversion) addPolicy(id, effect, credential, text string) {
	const policyIDLimit = 255
	if len(id) > policyIDLimit {
		digest := sha256.Sum256([]byte(id))
		id = id[:policyIDLimit-1-2*sha256.Size] + ":" + hex.EncodeToString(digest[:])
	}
	c.rows.Policies = append(c.rows.Policies, policyrev.PolicyRow{ID: id, Effect: effect, Credentials: []string{credential}, Text: text})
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
