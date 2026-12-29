package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

const RoleForwardDedupePrefix = "envoy.role.forward."

// CallerKeyPrefix separates caller-derived storage ids from publisher-owned ids.
// No publisher writes a dedupe key beginning with this prefix.
const CallerKeyPrefix = "envoy.caller."

var publisherSources = map[string]string{
	"dispatch":      "Dispatch",
	"github":        "the listener that receives GitHub's webhook",
	"legion-daemon": "a Legion daemon, on its own NATS connection,",
}

// PublisherOf names the publisher that alone writes source, and whether source is such a source.
func PublisherOf(source string) (publisher string, ok bool) {
	publisher, ok = publisherSources[source]
	return publisher, ok
}

// PublisherOwnsKey distinguishes publisher-owned keys from keys a route caller can choose.
// A minted form alone does not establish ownership.
func PublisherOwnsKey(item Envelope) bool {
	if _, ok := PublisherOf(item.Source); ok {
		return true
	}
	return item.Source == "slack" && slackKeyNamesItsDelivery(item)
}

const legionDaemonKeyPrefix = "legion-"

// IsLegionDaemonKey reports whether key is of the Legion daemon's key family: it begins with
// legion-, alone or behind RoleForwardDedupePrefix.
func IsLegionDaemonKey(key string) bool {
	return strings.HasPrefix(strings.TrimPrefix(key, RoleForwardDedupePrefix), legionDaemonKeyPrefix)
}

var mintedDedupeKey = regexp.MustCompile(MintedDedupeKeyPattern)

const legionOutboxKeyPrefix = "legion-outbox:"

func IsLegionOutboxKey(key string) bool {
	return strings.HasPrefix(strings.TrimPrefix(key, RoleForwardDedupePrefix), legionOutboxKeyPrefix)
}

const agentSendKeyPrefix = "agent."

func AgentSendDedupeKey(sessionID, idempotencyKey string) string {
	return agentSendKeyPrefix + sessionID + "." + idempotencyKey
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

// ReceiverDedupeKey is the key of the frame that receiver gets of an item keyed key. The key of another session's send
// holds that session's id, so its digest stands for it: the same one for each copy, by which receiver knows a repeat.
func ReceiverDedupeKey(key, receiver string) string {
	send := strings.TrimPrefix(key, RoleForwardDedupePrefix)
	if !strings.HasPrefix(send, agentSendKeyPrefix) || strings.HasPrefix(send, AgentSendDedupeKey(receiver, "")) {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return RoleForwardDedupePrefix + hex.EncodeToString(sum[:])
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
		return slackKeyNamesItsDelivery(item)
	default:
		return false
	}
}

func slackKeyNamesItsDelivery(item Envelope) bool {
	return item.SourceEventID != "" && item.DedupeKey == "slack."+item.SourceEventID
}
