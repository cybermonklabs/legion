package contracts

import (
	"regexp"
	"strings"
)

const RoleForwardDedupePrefix = "envoy.role.forward."

var mintedDedupeKey = regexp.MustCompile(MintedDedupeKeyPattern)

const legionOutboxKeyPrefix = "legion-outbox:"

func IsLegionOutboxKey(key string) bool {
	return strings.HasPrefix(strings.TrimPrefix(key, RoleForwardDedupePrefix), legionOutboxKeyPrefix)
}

func AgentSendDedupeKey(sessionID, idempotencyKey string) string {
	return "agent." + sessionID + "." + idempotencyKey
}

func RoleForwardDedupeKey(item Envelope, holder string) string {
	if key := item.MentionDedupeKeys[holder]; key != "" {
		return key
	}
	if holder != "" && strings.HasPrefix(item.DedupeKey, AgentSendDedupeKey(holder, "")) {
		return item.DedupeKey
	}
	return RoleForwardDedupePrefix + item.DedupeKey
}

func DedupeKeyNamesTheUpstreamEvent(item Envelope) bool {
	if item.Source == "dispatch" || mintedDedupeKey.MatchString(item.DedupeKey) {
		return true
	}
	switch item.Source {
	case "github":
		return item.SourceEventID != "" && (item.DedupeKey == "github."+item.SourceEventID ||
			item.DedupeKey == GithubCICopyDedupeKey(item.SourceEventID))
	case "slack":
		return item.SourceEventID != "" && item.DedupeKey == "slack."+item.SourceEventID
	default:
		return false
	}
}
