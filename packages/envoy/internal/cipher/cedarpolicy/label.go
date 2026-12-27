package cedarpolicy

import (
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

type LabelFacts struct {
	Requester  policy.Requester
	Attributes policyrev.CredentialAttributes
	// Open is the answer the requester would get were no project in the way (openProjects), nil
	// where that was not asked.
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
