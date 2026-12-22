package cedarpolicy

import (
	"bytes"
	"cmp"
	"fmt"
	"iter"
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
		permits:             make(cedar.PolicyMap, len(rows.Policies)),
		principalParts:      make(cedar.PolicyMap, len(rows.Policies)),
		permissions:         make(map[string]string),
		selectionViews:      make(map[selectionKey]selectionViews, 2*len(rows.Credentials)+len(rows.Profiles)),
		selectionIdentities: make(map[types.EntityUID]bool),
	}
	for _, row := range rows.Credentials {
		if _, exists := c.credentials[row.Name]; exists || row.Name == "" {
			return nil, nil, fmt.Errorf("revision %d: invalid or duplicate credential name %q", revision, row.Name)
		}
		c.credentials[row.Name] = row
		if row.Attributes.Kind == policy.TypeGitHubApp {
			for _, action := range []policy.Action{policy.ActionUse, policy.ActionAppOperation} {
				c.selectionViews[selectionKey{uid("Action", string(action)), uid("Credential", row.Name)}] = newSelectionViews()
			}
		}
	}
	for _, row := range rows.Profiles {
		if _, exists := c.profiles[row.Name]; exists || row.Name == "" {
			return nil, nil, fmt.Errorf("revision %d: invalid or duplicate profile name %q", revision, row.Name)
		}
		if _, exists := c.credentials[row.Credential]; !exists {
			return nil, nil, fmt.Errorf("revision %d: profile %q has no credential %q", revision, row.Name, row.Credential)
		}
		c.profiles[row.Name] = row
		if c.credentials[row.Credential].Attributes.Kind == policy.TypeGitHubApp {
			c.selectionViews[selectionKey{uid("Action", string(policy.ActionUse)), uid("Profile", row.Name)}] = newSelectionViews()
		}
	}
	groups := make(map[types.EntityUID]string)
	rememberGroup := func(id types.EntityUID) {
		if id.Type == "Group" {
			groups[id] = groupAddress(id.ID)
		}
	}
	limits := make(map[types.EntityUID]bounds)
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
			c.permits[id] = p.cedar
			c.principalParts[id] = principalPart(p)
			if ann.permissions != "" {
				c.permissions[row.ID] = ann.permissions
			}
			c.addBounds(limits, p, ann.bounds)
		}
		if c.selectionIdentities != nil && !selectionIdentityNames(p, c.selectionIdentities) {
			c.selectionIdentities = nil
		}
		for key, views := range c.selectionViews {
			if !scopeCanMatch(p.tree().Action, key.action) || !scopeCanMatch(p.tree().Resource, key.resource) {
				continue
			}
			views.all[id] = p.cedar
			if p.tree().Effect == xast.EffectPermit {
				views.permits[id] = p.cedar
			}
		}
		rememberGroup(scopedEntity(p.tree().Principal))
		for _, condition := range p.tree().Conditions {
			xast.Inspect(xast.NewNode(condition.Body), func(n xast.IsNode) bool {
				if id, ok := literal[types.EntityUID](n); ok {
					rememberGroup(id)
				}
				return true
			})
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

func newSelectionViews() selectionViews {
	return selectionViews{all: make(cedar.PolicyMap), permits: make(cedar.PolicyMap)}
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
		if bytes.Equal(bytes.TrimSpace(p.Allow), []byte("null")) {
			p.Allow = nil
		} else {
			p.Allow = slices.Clone(p.Allow)
		}
	}
	for i := range rows.Policies {
		rows.Policies[i].Credentials = append([]string{}, rows.Policies[i].Credentials...)
	}
	return rows
}

func (s *Snapshot) Revision() int64      { return s.revision }
func (s *Snapshot) Digest() string       { return s.digest }
func (s *Snapshot) Rows() policyrev.Rows { return cloneRows(s.rows) }
func (s *Snapshot) Groups() []string     { return slices.Clone(s.groups) }
func (s *Snapshot) Compiled() *Compiled  { return s.compiled }

type GitHubCredential struct {
	AppID         string
	CoversAccount bool
}

func (s *Snapshot) GitHubCredentials(account string) iter.Seq2[string, GitHubCredential] {
	return func(yield func(string, GitHubCredential) bool) {
		for i := range s.rows.Credentials {
			row := &s.rows.Credentials[i]
			if row.Attributes.Kind != policy.TypeGitHubApp {
				continue
			}
			if !yield(row.Name, GitHubCredential{
				AppID:         row.Attributes.AppID,
				CoversAccount: slices.Contains(row.Attributes.Accounts, account),
			}) {
				return
			}
		}
	}
}

func (s *Snapshot) Withholds(r policy.Requester, name string) bool {
	if len(r.Withheld) == 0 {
		return false
	}
	source := s.credentialName(name)
	for _, withheld := range r.Withheld {
		if s.credentialName(withheld) == source {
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

func (s *Snapshot) Decide(action policy.Action, name string, r policy.Requester, l policy.Lifetime, target policy.Target, judgeAsked bool, groups record.Groups) (policy.Decision, error) {
	request := Request{Action: action, Name: name, Requester: r, Lifetime: l, Target: Target{Operation: target.Operation, Repository: target.Repository}, JudgeAsked: judgeAsked, Groups: groups}
	_, row, err := s.compiled.resource(request)
	if err != nil {
		return policy.Decision{}, err
	}
	request.Withheld = s.Withholds(r, row.Name)
	a := s.compiled.Authorize(request)
	if a.Err != nil {
		return policy.Decision{}, a.Err
	}
	if len(a.Errors) > 0 {
		return policy.Decision{Policies: a.Errors}, fmt.Errorf("Cedar evaluation failed for policies %s", strings.Join(a.Errors, ", "))
	}
	d := policy.Decision{Kind: a.Kind, Policies: a.Policies}
	if row.StoreID != "" {
		d.Source = policy.TypeSource(cmp.Or(row.Attributes.Legacy[policy.TagType], row.Attributes.Kind), row.StoreID)
	}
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
		d.Reason = Label(a, LabelFacts{Requester: r, Attributes: row.Attributes})
	}
	return d, nil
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
