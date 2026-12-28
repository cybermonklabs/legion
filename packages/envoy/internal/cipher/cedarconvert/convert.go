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
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

type Inputs struct {
	Set         *policy.Set
	Profiles    policy.Profiles
	Sources     map[string]policy.Secret
	Owners      map[string]string
	Unserved    map[string]string
	AppIDs      map[string]string // IDs from validated stored values, without credentials.
	Legacy      config.LegacyGitHubInputs
	APIAccounts map[string][]string
}

// RefusedByName reports whether the load refuses the file entry p by its name alone
// (policy.ProfileNameFault) and the name does not stand for p's source: it is another dotted App's own, or
// has an access word's shape and is no word that p's source serves. A row for p would make the name stand
// for p's source, so a person who withholds the App of that name would withhold another one. It is false for
// a refused entry of its source's own name, or of a word its source serves: a row changes nothing there.
func (in Inputs) RefusedByName(p *policy.Profile) bool {
	return p.Name != p.Source && !slices.Contains(in.Set.ProfilesOf(p.Source), p.Name)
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
		row, err := credentialRow(name, secret, policy.CanonicalConversionOwner(in.Owners[name]), in.AppIDs[name], unserved)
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
		if err := c.addProfile(p, served.Proxy, in.Profiles); err != nil {
			return policyrev.PolicyChange{}, err
		}
		c.addUse(row, in.Sources[p.Source], served)
	}
	for _, name := range in.Profiles.Names() {
		// Only the applied set can confer access. Keep the file entry's row when it was refused,
		// but do not give it any permits. An entry whose name does not stand for its source gets no
		// row. A capability's entry moves no credential: it names none, and its source reads as its own name.
		if _, served := c.profiles[name]; served || in.Profiles.Mints(name) {
			continue
		}
		p := in.Profiles.Lookup(name)
		row, moved := c.servedCredentials[p.Source]
		if !moved || in.RefusedByName(p) {
			continue
		}
		source := in.Sources[p.Source]
		if err := c.addProfile(p, policy.ProfileKind(p, source.Proxy), in.Profiles); err != nil {
			return policyrev.PolicyChange{}, err
		}
		mended := source
		mended.Tier = cmp.Or(p.Tier, source.Tier)
		c.addProfileFloor(row, source, mended, name)
	}
	for _, row := range c.rows.Credentials {
		source := in.Sources[row.Name]
		// A served App a service owns has no approver to ask, so no permit the floor could stop.
		if _, served := c.servedCredentials[row.Name]; served && isService(source.Owner) {
			continue
		}
		if limit := floorLimit(source); limit != "" {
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
	if err := c.addProvenance(in); err != nil {
		return policyrev.PolicyChange{}, err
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

func credentialRow(name string, s policy.Secret, owner, appID string, unserved bool) (policyrev.CredentialRow, error) {
	typ, storeID, _, err := policy.ParseTypeSource(s.Source)
	if err != nil {
		return policyrev.CredentialRow{}, fmt.Errorf("convert %s: %w", name, err)
	}
	if unserved {
		appID = ""
	} else if appID == "" {
		return policyrev.CredentialRow{}, fmt.Errorf("convert %s: missing validated GitHub App ID", name)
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

// addProfile writes one profile row. Its provenance, the pair that keeps its live grants, is
// stamped once every row is written (addProvenance), because the hash it records is of what the
// load will read, and the load reads the converted policies.
func (c *conversion) addProfile(p *policy.Profile, proxy string, profiles policy.Profiles) error {
	if _, exists := c.profiles[p.Name]; exists {
		return duplicateProfile(p.Name)
	}
	github, err := json.Marshal(p.GitHub)
	if err != nil {
		return fmt.Errorf("profile %s GitHub scope: %w", p.Name, err)
	}
	allow, err := json.Marshal(p.Allow)
	if err != nil {
		return fmt.Errorf("profile %s proxy allow: %w", p.Name, err)
	}
	private, err := privateKind(proxy, profiles)
	if err != nil {
		return fmt.Errorf("profile %s: %w", p.Name, err)
	}
	c.profiles[p.Name] = policyrev.ProfileRow{Name: p.Name, Credential: p.Source, GitHub: github, Allow: allow, ProxyKind: proxy, PrivateKind: private, Tier: p.Tier}
	return nil
}

// addProvenance records, on each profile row the profiles file served with a fingerprint, the
// pair that keeps its live grants: that fingerprint (policy.Secret.ProfileDigest, "" for a file
// entry the applied set refuses, which serves no grant) and the hash of the effective inputs the
// row is written from (policy.ProfileContent). A load serves the recorded fingerprint while the
// row still hashes to that content, so an equivalent conversion ends no live grant, and
// fingerprints the profile from its own inputs once anything it reads changes. The two are written
// together or not at all.
//
// The hash reads the judge seconds of the converted policies, which is what the load reads
// (policy.secretOfRows), and never the judge tag they were written from: the converter writes no
// judge permit for an admin, a service-owned or an unjudged name, so a profile of one carries no
// judge seconds after the conversion however its source was tagged. Hashing the tag instead would
// leave such a profile's recorded content unreachable and end every live grant of it.
func (c *conversion) addProvenance(in Inputs) error {
	snapshot, err := cedarpolicy.NewSnapshot(0, c.rows)
	if err != nil {
		return fmt.Errorf("compile the converted policies: %w", err)
	}
	for i := range c.rows.Profiles {
		row := &c.rows.Profiles[i]
		served, ok := in.Set.Secrets[row.Name]
		if !ok || served.ProfileDigest == "" {
			continue
		}
		judge, _ := snapshot.JudgeSeconds(row.Name)
		content, err := policy.ProfileContent(*row, c.servedCredentials[row.Credential].Attributes, in.Profiles, judge)
		if err != nil {
			return fmt.Errorf("profile %s content: %w", row.Name, err)
		}
		row.ConvertedDigest, row.ConvertedContent = served.ProfileDigest, content
	}
	return nil
}

// privateKind is the kind of name for the profile's own row, where profiles makes it from the
// profile's proxy block, which leaves the file with the profile. It is nil for a declared kind,
// which stays in the file, and for one the file does not hold, which policyrev.ProfileRow.Kind
// refuses in the row as the load refuses it today.
func privateKind(name string, profiles policy.Profiles) (json.RawMessage, error) {
	if name == "" || slices.ContainsFunc(profiles.Kinds(), func(k proxyrules.Kind) bool { return k.Name == name }) {
		return nil, nil
	}
	kind := profiles.FileRules().Kind(name)
	if kind == nil {
		return nil, nil
	}
	return policyrev.EncodePrivateKind(*kind)
}

func duplicateProfile(name string) error {
	return fmt.Errorf("profile %q would replace another converted profile", name)
}

// addWithholdingFloor refuses an automatic use of any withheld credential. It names none, so it
// also covers an App added or first served after the conversion.
func (c *conversion) addWithholdingFloor() {
	c.rows.Policies = append(c.rows.Policies, policyrev.PolicyRow{
		ID: "converted/withheld-floor", Effect: "forbid", Credentials: []string{},
		Text: statement("forbid", "principal", "use", "resource", "context.withheld", "", judgeOrPerson),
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
