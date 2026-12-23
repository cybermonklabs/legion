package contracts

import (
	"regexp"
	"strings"
)

// RoleForwardDedupePrefix starts the dedupe key of a role forward: an envelope sent to a role's
// holder on the holder's agent subject, its topic still the role's, its dedupe key this prefix and
// the original's. The listener's role arbiter and Dispatch's outbox both forward under it, and an
// envelope carrying it is never arbitrated again.
const RoleForwardDedupePrefix = "envoy.role.forward."

// CallerKeyPrefix separates caller-derived storage ids from publisher-owned ids.
// No publisher writes a dedupe key beginning with this prefix.
const CallerKeyPrefix = "envoy.caller."

// The listener refuses these sources from callers other than their own publishers.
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

// legionDaemonKeyPrefix begins every dedupe key of the Legion daemon's own key family:
// legion-outbox:, legion-update-ask: and legion-answer:.
const legionDaemonKeyPrefix = "legion-"

// IsLegionDaemonKey reports whether key is of the Legion daemon's key family: it begins with
// legion-, alone or behind RoleForwardDedupePrefix.
func IsLegionDaemonKey(key string) bool {
	return strings.HasPrefix(strings.TrimPrefix(key, RoleForwardDedupePrefix), legionDaemonKeyPrefix)
}

var mintedDedupeKey = regexp.MustCompile(MintedDedupeKeyPattern)

// legionOutboxKeyPrefix begins the dedupe key the Legion daemon publishes an outbox row under,
// legion-outbox:<row id>:<created_at> (OutboxPublishKey in packages/daemon/internal/record).
const legionOutboxKeyPrefix = "legion-outbox:"

// IsLegionOutboxKey reports whether key is in the Legion daemon outbox key space: it begins with
// legion-outbox:, alone or behind RoleForwardDedupePrefix as a role forward of a row carries it,
// whatever follows. Such a key does not name its event (DedupeKeyNamesTheUpstreamEvent), so no
// host drops a message by it, but the listener names a stored copy under it by its content too
// (bus.MsgIDKey). The whole space is hashed, including the legacy ID-only form, so a key
// a caller chooses, such as one spelled as a row's own content key, can never equal that key.
func IsLegionOutboxKey(key string) bool {
	return strings.HasPrefix(strings.TrimPrefix(key, RoleForwardDedupePrefix), legionOutboxKeyPrefix)
}

// AgentSendDedupeKey is the dedupe key of a direct send to sessionID's own topic
// (notifications.agent.<session>) under idempotencyKey: the listener keys every send by it, and
// Dispatch's outbox gives it to the copy of a comment it publishes to a session whose mention of
// that comment failed, so a host that already holds the mention drops the copy.
func AgentSendDedupeKey(sessionID, idempotencyKey string) string {
	return "agent." + sessionID + "." + idempotencyKey
}

// RoleForwardDedupeKey is the dedupe key a role forward of item to holder carries: the key
// holder's own mention of the comment went under when the envelope names one
// (Envelope.MentionDedupeKeys, which only a copy kept on a role's kept lane carries), else the
// message's own key unchanged when that key is already holder's own agent send key
// (AgentSendDedupeKey, a key beginning agent.<holder>.), and RoleForwardDedupePrefix in front of
// it for every other key, which is what a role forward has always carried.
//
// The exceptions are there because such a key is one the holder's host has claimed already: the
// send that minted it - Dispatch's outbox gives the copy of a comment the key of the mention of
// that session whose send failed - may have landed before the attempt failed, so a copy carrying
// that key is dropped at that host and the session is shown the comment once, while the prefix
// would make it a key no host has seen and show the comment a second time. A key naming another
// session names no claim of this holder's, and an empty holder names no host at all, so both
// take the prefix. The carried keys are what a copy kept for a role nobody holds has in place of
// the holder it cannot know: which of the comment's mentioned sessions claims the role next is
// decided after the copy is stored, so the key of that holder's own mention is chosen here, by
// whoever forwards the copy on, rather than stored with it.
//
// Both the listener's role forwarders and Dispatch's outbox use this key so a publisher's
// copies collapse to one stored message per holder through bus.MsgIDKey and bus.ForwardMsgID.
func RoleForwardDedupeKey(item Envelope, holder string) string {
	if key := item.MentionDedupeKeys[holder]; key != "" {
		return key
	}
	if holder != "" && strings.HasPrefix(item.DedupeKey, AgentSendDedupeKey(holder, "")) {
		return item.DedupeKey
	}
	return RoleForwardDedupePrefix + item.DedupeKey
}

// DedupeKeyNamesTheUpstreamEvent reports whether an envelope's dedupe key names its event, so that a
// second envelope carrying it is the same event arriving again and the stream may drop it. It is
// dedupeKeyNamesItsEvent in packages/contracts, which every core-NATS host asks too: for Dispatch the
// idempotency key Dispatch supplies; for a webhook source the key the normalizers mint, the source
// plus the upstream's own delivery id, and github-ci.<delivery> for a raw GitHub CI copy; and a key
// minted once for its message by the listener or the shared transport
// (MintedDedupeKeyPattern), which only a re-send of that message repeats. The source name alone is
// not enough, because other producers publish under these names with keys of their own shape that
// two distinct events can share (TestMCPBridge_TwoEventsSharingADedupeKeyBothLand). A deliberate
// replay inside the stream's 72-hour duplicate window is therefore stored once unless it carries a
// new key. Storing is all the MsgId decides: a core-NATS subscriber is handed the replay anyway and
// recognises it by its dedupe key (DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts).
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
