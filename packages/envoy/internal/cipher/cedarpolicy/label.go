package cedarpolicy

import (
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

type LabelFacts struct {
	Requester  policy.Requester
	Attributes policyrev.CredentialAttributes
}

// Label explains a denial without using project or group data to grant anything.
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
	if reason, _ := policy.ProjectRule(facts.Attributes.Project, facts.Requester); reason != "" {
		return reason
	}
	if facts.Attributes.ProjectChannels != "" && !facts.Attributes.Proxied && facts.Requester.ListsPrivate() {
		return policy.ReasonProjectChannelsNeedAirlock
	}
	return policy.ReasonNoPolicyPermits
}
