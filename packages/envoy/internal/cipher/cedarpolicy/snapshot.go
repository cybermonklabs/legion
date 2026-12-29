package cedarpolicy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

var _ policy.CredentialPolicies = (*Snapshot)(nil)

type Snapshot struct {
	revision int64
	digest   string
	rows     policyrev.Rows
	compiled *Compiled
	groups   []string
	bounds   map[types.EntityUID]bounds
}

func Compile(revision int64, rows policyrev.Rows) (*Compiled, error) {
	c, _, err := compile(revision, cloneRows(rows))
	return c, err
}

func compile(revision int64, rows policyrev.Rows) (*Compiled, map[types.EntityUID]bounds, error) {
	c := &Compiled{
		credentials:         make(map[string]policyrev.CredentialRow, len(rows.Credentials)),
		profiles:            make(map[string]policyrev.ProfileRow, len(rows.Profiles)),
		policies:            make(cedar.PolicyMap, len(rows.Policies)),
		resourceViews:       make(map[resourceKey]cedar.PolicyMap, len(rows.Credentials)+len(rows.Profiles)),
		principalIdentities: make(map[types.EntityUID]bool),
		policyGroups:        make(map[types.PolicyID][]types.EntityUID),
		reach:               make(map[string]tokenReach),
	}
	for _, row := range rows.Credentials {
		if _, exists := c.credentials[row.Name]; exists || row.Name == "" {
			return nil, nil, fmt.Errorf("revision %d: invalid or duplicate credential name %q", revision, row.Name)
		}
		c.credentials[row.Name] = row
		if row.Attributes.Kind == policy.TypeGitHubApp {
			c.resourceViews[resourceKey{uid("Action", string(policy.ActionUse)), uid("Credential", row.Name)}] = make(cedar.PolicyMap)
		}
	}
	listed := make(map[string]tokenReach)
	for _, row := range rows.Profiles {
		if _, exists := c.profiles[row.Name]; exists || row.Name == "" {
			return nil, nil, fmt.Errorf("revision %d: invalid or duplicate profile name %q", revision, row.Name)
		}
		if _, exists := c.credentials[row.Credential]; !exists {
			return nil, nil, fmt.Errorf("revision %d: profile %q has no credential %q", revision, row.Name, row.Credential)
		}
		c.profiles[row.Name] = row
		if repositories, released := policy.TokenRepositories(row, c.credentials[row.Credential].Attributes); len(repositories) != 0 {
			listed[row.Name] = tokenReach{use: repositories, field: repositories, released: released}
		}
		if c.credentials[row.Credential].Attributes.Kind == policy.TypeGitHubApp {
			action := policy.ActionUse
			if row.BindingAppID != "" {
				action = policy.ActionAppOperation
			}
			c.resourceViews[resourceKey{uid("Action", string(action)), uid("Profile", row.Name)}] = make(cedar.PolicyMap)
		}
	}
	groups := make(map[types.EntityUID]string)
	limits := make(map[types.EntityUID]bounds)
	use, field := uid("Action", string(policy.ActionUse)), uid("Action", string(policy.ActionAppField))
	handing := []types.EntityUID{use, field}
	var byRepository []Policy
	for _, row := range rows.Policies {
		id := types.PolicyID(row.ID)
		if _, exists := c.policies[id]; exists {
			return nil, nil, fmt.Errorf("revision %d: duplicate policy ID %q", revision, row.ID)
		}
		p, err := ParsePolicy(row.ID, row.Text)
		if err != nil {
			return nil, nil, fmt.Errorf("revision %d: %w", revision, err)
		}
		if p.Effect() != row.Effect {
			return nil, nil, fmt.Errorf("policy %q: row effect %q disagrees with %s", row.ID, row.Effect, p.Effect())
		}
		ann, err := annotations(p)
		if err != nil {
			return nil, nil, fmt.Errorf("revision %d: %w", revision, err)
		}
		c.policies[id] = p.cedar
		if p.tree().Effect == xast.EffectPermit {
			c.addBounds(limits, p, ann)
		}
		if c.principalIdentities != nil && !principalIdentityNames(p, c.principalIdentities) {
			c.principalIdentities = nil
		}
		for key, view := range c.resourceViews {
			if !scopeCanMatch(p.tree().Action, key.action) || !scopeCanMatch(p.tree().Resource, key.resource) {
				continue
			}
			view[id] = p.cedar
		}
		if named := groupsNamed(p.tree()); len(named) != 0 {
			c.policyGroups[id] = named
			for _, group := range named {
				groups[group] = groupAddress(group.ID)
			}
		}
		if len(listed) != 0 && slices.ContainsFunc(handing, func(action types.EntityUID) bool { return scopeCovers(p.tree().Action, action, types.EntityUID{}) }) &&
			slices.Contains(p.RequestFields(), "repository") {
			byRepository = append(byRepository, p)
		}
	}
	for name, reach := range listed {
		repositories, credential := reach.use, uid("Credential", c.profiles[name].Credential)
		read := func(action, resource, parent types.EntityUID) []string {
			if slices.ContainsFunc(byRepository, func(p Policy) bool {
				return scopeCovers(p.tree().Action, action, types.EntityUID{}) && scopeCovers(p.tree().Resource, resource, parent)
			}) {
				return repositories
			}
			return nil
		}
		reach.use, reach.field = read(use, uid("Profile", name), credential), read(field, credential, types.EntityUID{})
		if reach.use != nil || reach.field != nil {
			c.reach[name] = reach
		}
	}
	for id, address := range groups {
		c.groupIDs = append(c.groupIDs, groupID{uid: id, address: address})
	}
	slices.SortFunc(c.groupIDs, func(a, b groupID) int {
		return cmp.Or(cmp.Compare(a.address, b.address), cmp.Compare(a.uid.ID, b.uid.ID))
	})
	return c, limits, nil
}

// Exclude only impossible equality scopes. Cedar still evaluates every
// membership scope and condition, including forbids and their diagnostics.
func scopeCanMatch(scope xast.IsScopeNode, entity types.EntityUID) bool {
	equal, exact := scope.(xast.ScopeTypeEq)
	return !exact || equal.Entity == entity
}

func groupAddress(id types.String) string {
	return record.GroupPrefix + strings.TrimPrefix(record.CanonicalLogin(string(id)), record.GroupPrefix)
}

func NewSnapshot(revision int64, rows policyrev.Rows) (*Snapshot, error) {
	rows = cloneRows(rows)
	slices.SortFunc(rows.Credentials, func(a, b policyrev.CredentialRow) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(rows.Profiles, func(a, b policyrev.ProfileRow) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(rows.Policies, func(a, b policyrev.PolicyRow) int { return cmp.Compare(a.ID, b.ID) })
	c, limits, err := compile(revision, rows)
	if err != nil {
		return nil, err
	}
	_, hash, err := policy.CanonicalDigest(rows)
	if err != nil {
		return nil, fmt.Errorf("revision %d: canonical Cedar rows: %w", revision, err)
	}
	s := &Snapshot{revision: revision, digest: strings.TrimPrefix(hash, "sha256:"), rows: rows, compiled: c, bounds: limits}
	for _, g := range c.groupIDs {
		s.groups = append(s.groups, g.address)
	}
	s.groups = slices.Compact(s.groups)
	return s, nil
}

func cloneRows(in policyrev.Rows) policyrev.Rows {
	rows := policyrev.Rows{
		Credentials: append([]policyrev.CredentialRow{}, in.Credentials...),
		Profiles:    append([]policyrev.ProfileRow{}, in.Profiles...),
		Policies:    append([]policyrev.PolicyRow{}, in.Policies...),
	}
	for i := range rows.Credentials {
		a := &rows.Credentials[i].Attributes
		a.Accounts = slices.Clone(a.Accounts)
		a.Legacy = maps.Clone(a.Legacy)
	}
	for i := range rows.Profiles {
		p := &rows.Profiles[i]
		p.GitHub = slices.Clone(p.GitHub)
		p.Allow = cloneOptional(p.Allow)
		p.PrivateKind = cloneOptional(p.PrivateKind)
	}
	for i := range rows.Policies {
		rows.Policies[i].Credentials = append([]string{}, rows.Policies[i].Credentials...)
	}
	return rows
}

// cloneOptional is a copy of raw, and nil for a JSON null and for no text at all, so that a value
// read back from the store as either has the digest of one that was never set.
func cloneOptional(raw json.RawMessage) json.RawMessage {
	if text := bytes.TrimSpace(raw); len(text) == 0 || bytes.Equal(text, []byte("null")) {
		return nil
	}
	return slices.Clone(raw)
}

func (s *Snapshot) Revision() int64      { return s.revision }
func (s *Snapshot) Digest() string       { return s.digest }
func (s *Snapshot) Rows() policyrev.Rows { return cloneRows(s.rows) }
func (s *Snapshot) Groups() []string     { return slices.Clone(s.groups) }
func (s *Snapshot) Compiled() *Compiled  { return s.compiled }

func (s *Snapshot) Withholds(r policy.Requester, name string) bool {
	return len(r.Withheld) > 0 && s.withholdsCredential(r, s.credentialName(name))
}

// withholdsCredential takes the name of a credential's row and never resolves it: a superseded
// credential's name is also a profile of the one that took its place.
func (s *Snapshot) withholdsCredential(r policy.Requester, credential string) bool {
	for _, withheld := range r.Withheld {
		if s.credentialName(withheld) == credential {
			return true
		}
	}
	return false
}

func (s *Snapshot) credentialName(name string) string {
	if p, ok := s.compiled.profiles[name]; ok {
		return p.Credential
	}
	return name
}

// decidedAt is the repositories an action is decided at, which are those the token it hands over
// reaches, and none for an action that is one question. A target outside the profile's list is given no
// token (requests' gitHubScope), and here it narrows nothing.
func (s *Snapshot) decidedAt(action policy.Action, name string, target policy.Target) []string {
	var listed []string
	switch action {
	case policy.ActionUse:
		if reach := s.compiled.reach[name]; reach.released || target.Handed {
			listed = reach.use
		}
	case policy.ActionAppField:
		listed = s.compiled.reach[target.Profile].field
	}
	if narrowed := policy.NarrowedRepositories(listed, target.Narrowed); narrowed != nil {
		return narrowed
	}
	return listed
}

// Decide answers no Source: where a secret is kept is the listing's to say and never the row's. An
// action that names no operation and no repository, and hands the session a token that GitHub holds to
// listed repositories, is decided at each one the token reaches where a policy that applies reads the
// repository, and once otherwise (tokenReach, decidedAt, decideReach).
func (s *Snapshot) Decide(action policy.Action, name string, r policy.Requester, l policy.Lifetime, target policy.Target, judgeAsked bool, groups record.Groups) (policy.Decision, error) {
	if target.Operation == "" && target.Repository == "" {
		if repositories := s.decidedAt(action, name, target); len(repositories) != 0 {
			return s.decideReach(action, repositories, name, r, l, target.Held, judgeAsked, groups)
		}
	}
	request := Request{Action: action, Name: name, Requester: r, Lifetime: l, Target: Target{Operation: target.Operation, Repository: target.Repository}, Held: target.Held, JudgeAsked: judgeAsked, Groups: groups}
	resource, row, err := s.compiled.resource(request)
	if err != nil {
		return policy.Decision{}, err
	}
	request.Withheld = s.withholdsCredential(r, row.Name)
	a := s.compiled.Authorize(request)
	if a.Err != nil {
		return policy.Decision{}, a.Err
	}
	if len(a.Errors) > 0 {
		return policy.Decision{Policies: a.Errors}, fmt.Errorf("Cedar evaluation failed for policies %s", strings.Join(a.ErrorTexts, "; "))
	}
	d := policy.Decision{Kind: a.Kind, Policies: a.Policies}
	switch a.Kind {
	case policy.Automatic:
		d.Outcome = policy.Automatic
	case "judge", "person":
		d.Outcome, d.Approver = policy.Approval, row.Attributes.Owner
		if d.Approver == policy.OwnerShared {
			d.Approver = record.AnyoneApprover
		}
	default:
		d.Outcome = policy.Deny
		facts := LabelFacts{Requester: r, Attributes: row.Attributes}
		// The proxy that project-channels asks for is the profile's own as well as its App's.
		facts.Attributes.Proxied = facts.Attributes.Proxied || s.compiled.profiles[name].ProxyKind != ""
		if projectReason(facts) != "" || len(a.StaleGroups) != 0 {
			// An error here loses only the explanation, so the project's own reason stands.
			listed := s.compiled.unscoped(resourceKey{uid("Action", string(action)), resource})
			if open := listed.Authorize(openProjects(request, row.Attributes.Project)); open.Err == nil && len(open.Errors) == 0 {
				facts.Open = &open
			}
		}
		d.Reason = Label(a, facts)
	}
	return d, nil
}

// decideReach decides an action that hands a token to the session at each of repositories, which are
// all that GitHub lets it reach. Cipher sees no request made with it, so a policy that limits a request
// by its repository is held here or nowhere. The answer is the strictest one: a repository that no
// policy permits refuses the token, and is named, and one that needs a person or the judge has the
// whole grant need them. Nothing else of a request is known, and nothing else is given: a method, a
// path or a type is no limit on a token.
func (s *Snapshot) decideReach(action policy.Action, repositories []string, name string, r policy.Requester, l policy.Lifetime, kind string, judgeAsked bool, groups record.Groups) (policy.Decision, error) {
	var strictest policy.Decision
	for i, repository := range repositories {
		d, err := s.Decide(action, name, r, l, policy.Target{Repository: repository, Held: kind}, judgeAsked, groups)
		if err != nil {
			return d, err
		}
		switch at, held := strictness(d), strictness(strictest); {
		case at == refusedForGood:
			if d.Reason == policy.ReasonNoPolicyPermits {
				d.Repository = repository
			}
			return d, nil
		case i == 0 || at > held:
			strictest = d
		case at == held:
			strictest.Policies = orderedUnique(slices.Concat(strictest.Policies, d.Policies))
		}
	}
	return strictest, nil
}

// refusedForGood is the strictness of a denial that no fresh read of a group can lift.
const refusedForGood = 4

// strictness orders the answers a grant can get: at once, by the judge, by a person, refused while a
// group is unread, and refused.
func strictness(d policy.Decision) int {
	switch {
	case d.Kind == policy.Automatic:
		return 0
	case d.Kind == "judge":
		return 1
	case d.Kind == "person":
		return 2
	case d.Reason == policy.ReasonRequesterGroupUnread:
		return 3
	}
	return refusedForGood
}

func (s *Snapshot) nameBounds(name string) bounds {
	id := uid("Credential", name)
	if _, ok := s.compiled.profiles[name]; ok {
		id.Type = "Profile"
	}
	return s.bounds[id]
}

func (s *Snapshot) JudgeSeconds(name string) (uint32, bool) {
	n := s.nameBounds(name).judge
	return n, n != 0
}

func (s *Snapshot) MaxGrant(name string) time.Duration {
	b := s.nameBounds(name)
	if b.uncapped {
		return 0
	}
	return b.grant
}

func (c *Compiled) addBounds(limits map[types.EntityUID]bounds, p Policy, b bounds) {
	if !scopeCovers(p.tree().Action, uid("Action", string(policy.ActionUse)), types.EntityUID{}) {
		return
	}
	b.uncapped = b.judge == 0 && b.grant == 0
	if b.grant == 0 { // the judge's permit covers no lifetime past its seconds, so without a cap they are its cap
		b.grant = time.Duration(b.judge) * time.Second
	}
	add := func(id types.EntityUID) {
		current := limits[id]
		limits[id] = bounds{
			judge:    max(current.judge, b.judge),
			grant:    max(current.grant, b.grant),
			uncapped: current.uncapped || b.uncapped,
		}
	}
	scope := p.tree().Resource
	if eq, ok := scope.(xast.ScopeTypeEq); ok {
		add(eq.Entity)
		return
	}
	for name := range c.credentials {
		id := uid("Credential", name)
		if scopeCovers(scope, id, types.EntityUID{}) {
			add(id)
		}
	}
	for name, p := range c.profiles {
		id := uid("Profile", name)
		if scopeCovers(scope, id, uid("Credential", p.Credential)) {
			add(id)
		}
	}
}

func scopeCovers(scope xast.IsScopeNode, id, parent types.EntityUID) bool {
	switch s := scope.(type) {
	case xast.ScopeTypeAll:
		return true
	case xast.ScopeTypeEq:
		return id == s.Entity
	case xast.ScopeTypeIn:
		return id == s.Entity || parent == s.Entity
	case xast.ScopeTypeInSet:
		return slices.Contains(s.Entities, id)
	case xast.ScopeTypeIs:
		return id.Type == s.Type
	case xast.ScopeTypeIsIn:
		return id.Type == s.Type && (id == s.Entity || parent == s.Entity)
	}
	return false
}
