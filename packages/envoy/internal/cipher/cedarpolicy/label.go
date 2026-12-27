package cedarpolicy

import (
	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/ast"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

type LabelFacts struct {
	Requester  policy.Requester
	Attributes policyrev.CredentialAttributes
	// Open is the answer the requester would get were no project in the way (openProjects) and
	// every permit anybody's (unscoped), nil where that was not asked.
	Open *Answer
}

// Label explains a denial without using project or group data to grant anything. A requester no
// rule names is told so before any project is mentioned, as the tag policy reads the requesters
// first (policy.Set.Evaluate): a grant pauses on an unread group and ends on a project's reason.
func Label(answer Answer, facts LabelFacts) string {
	if answer.Kind != "" {
		return ""
	}
	if facts.Requester.Restricted {
		return policy.ReasonRestrictedMember
	}
	if answer.StaleWouldAllow {
		return policy.ReasonRequesterGroupUnread
	}
	reason := projectReason(facts)
	switch {
	case reason == "":
		return policy.ReasonNoPolicyPermits
	case facts.Open == nil || facts.Open.Kind != "":
		return reason
	case facts.Open.StaleWouldAllow:
		return policy.ReasonRequesterGroupUnread
	}
	return policy.ReasonNoPolicyPermits
}

// projectReason is why the credential's project, or its project's channels, would refuse the
// requester, and "" where neither would.
func projectReason(facts LabelFacts) string {
	if reason, _ := policy.ProjectRule(facts.Attributes.Project, facts.Requester); reason != "" {
		return reason
	}
	if facts.Attributes.ProjectChannels != "" && !facts.Attributes.Proxied && facts.Requester.ListsPrivate() {
		return policy.ReasonProjectChannelsNeedAirlock
	}
	return ""
}

// openProjects is req were no project in the way: the credential's project is public, and the
// requester lists no private one. It asks for a second and withholds nothing, so its answer says
// only whether some rule names the requester. It explains a denial and grants nothing.
func openProjects(req Request, project string) Request {
	req.Requester.ProjectStates = map[string]policy.ProjectState{project: policy.ProjectPublic}
	req.Requester.Named = nil
	req.Lifetime = policy.Lifetime{Seconds: 1}
	req.Withheld = false
	return req
}

// unscoped is c with each permit on key's action and resource open to every principal that meets
// its condition. A permit's scope says whose rule it is and its condition who may ask, so this
// tells a requester the rule lists from one it does not, as openProjects needs. It explains a
// denial and grants nothing.
func (c *Compiled) unscoped(key resourceKey) *Compiled {
	view, ok := c.resourceViews[key]
	if !ok {
		view = c.policies
	}
	open, changed := make(cedar.PolicyMap, len(view)), false
	for id, p := range view {
		tree := *(*xast.Policy)(p.AST())
		if _, anybodys := tree.Principal.(xast.ScopeTypeAll); tree.Effect == xast.EffectPermit && !anybodys {
			tree.Principal, changed = xast.ScopeTypeAll{}, true
			p = cedar.NewPolicyFromAST((*ast.Policy)(&tree))
		}
		open[id] = p
	}
	if !changed {
		return c
	}
	copied := *c
	copied.resourceViews = map[resourceKey]cedar.PolicyMap{key: open}
	return &copied
}
