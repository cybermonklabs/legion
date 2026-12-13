package bus

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

const Stream = topology.Stream

// StreamIDMetadataKey is the stream configuration's metadata key holding the stream's identity:
// set once, when the provisioning step creates the stream, and never changed after. It lives in
// the configuration, so a backup and restore, an apply and a leader
// election all keep it. The stream's Created time is no identity: a restore changes it, and after
// a clustered restore the servers can report different Created times (per nats-server's clustered
// restore code), so it can change again at a later leader election. Every relay frame carries the
// key's value in its Envoy-Stream-Id header (cmd/listener/session_relay.go), so a session can tell
// a cursor of its own apart from one belonging to a stream that was restored. It is the topology
// table's key, and the library's key (consumernames.StreamIdentityMetadataKey) holds the same
// value, so a last floor every family records is read against the one identity.
const StreamIDMetadataKey = topology.StreamIDMetadataKey

// The JetStream KV buckets Envoy's stores keep, each named for what it holds.
const (
	// InterestBucket holds each session's interests, the topics it subscribes to, keyed by session
	// id (internal/store). A stopped row keeps its topics for the next registration, but
	// names no listener and does not route delivery.
	InterestBucket = topology.InterestBucket
	// RoleClaimBucket holds each role lane's claim, its holder session, keyed by role
	// (internal/store).
	RoleClaimBucket = topology.RoleClaimBucket
	// SessionBucket holds each live session's registration, keyed by session id
	// (internal/session).
	SessionBucket = topology.SessionBucket
	// KnownSessionBucket holds one record per session that registered in the last 30 days, keyed
	// by session id (internal/session). A record says the session was known in the last 30 days,
	// never that it is registered now: it outlives the session entry (SessionBucket), so a send
	// to a stopped session is queued rather than refused and a publish counts that session as a
	// recipient. A stopped interest row (InterestBucket) is kept for the same retention interval
	// and names no listener. The code that needs a live session or a role holder therefore never
	// reads the known-session record: role resolution (roleHolderSessions.Holder in
	// cmd/listener/role_holder.go) and the reapers each ask the session store, whose records
	// end when the session is gone.
	KnownSessionBucket = topology.KnownSessionBucket
	// CIStateBucket holds the CI state of each commit of a pull request (internal/cistore). Its
	// name comes through topology from the CI evidence contract (cievidence.BucketName), which
	// Dispatch's senders of a read request open it by.
	CIStateBucket = topology.CIStateBucket
	// LegionAgentBucket holds the Legion agent registry: each Legion session the daemon ran, under
	// session.<id>, and the same entry under its issue (issue.<ISSUE>.<id>) and its role token
	// (role.<role_token>.<id>), never deleted (internal/legionagents).
	LegionAgentBucket = topology.LegionAgentBucket
	// DPoPProofBucket holds one record per RFC 9449 proof a listener has already spent, keyed by
	// the proof's 'jti' and target URI, so a captured proof presented a second time inside its
	// acceptance window is refused by whichever listener of a deployment receives it
	// (cmd/listener/brokerauth.go). Its records are the only ones Envoy keeps on a bucket TTL
	// alone: nothing but a create of the same key reads a record back, and a key that has outlived
	// the window its proof could be presented in says nothing, so each key expires rather than being
	// deleted, except the record an edge listener deletes to give a proof back after a 503 it
	// answered before serving anything (proofSpend.release in cmd/listener).
	DPoPProofBucket = topology.DPoPProofBucket
	// WebhookRedeliveryBucket holds the cursor and records of Dispatch's sweep of the GitHub App
	// webhook's failed deliveries (internal/dispatch/redeliver).
	WebhookRedeliveryBucket = topology.WebhookRedeliveryBucket
	// ListenerStateBucket is for a machine's delivery lease (ListenerLeaseKey), the clean-hand-back
	// marks of its stopping pods (ListenerHandBackPrefix) and its delivery ledger
	// (ListenerLedgerPrefix). No listener of this build opens it yet; the listener of
	// dispatch://INFRA-557 and dispatch://INFRA-6344 will, so that every listener pod of a machine
	// shares that state. Like LastSeenBucket it is in no ListenerBuckets list: its grant is
	// narrower than KVWrite (natsgrant.ListenerState).
	ListenerStateBucket = topology.ListenerStateBucket
	// LastSeenBucket is for each session's last-seen record (LastSeenPrefix). No listener of this
	// build opens it yet; the listener of dispatch://INFRA-557 and dispatch://INFRA-6344 will, so
	// that every listener pod of the fleet gives one last_seen for a lapsed session. It is a bucket
	// of its own because that listener gives the two buckets different ages: a last-seen record
	// must outlive the session's last-seen window, 4 hours at that listener's default session
	// settings, while the lease records expire much sooner. Like ListenerStateBucket it is in no
	// ListenerBuckets list: its grant is narrower than KVWrite (natsgrant.LastSeen).
	LastSeenBucket = topology.LastSeenBucket
	// PrivateProjectsBucket holds one key per private project, its value the repositories
	// Dispatch names for it, and a key exists exactly while its project is private: Dispatch writes
	// it and the listeners read it to hold each session to its token's projects. It is deliberately
	// in no list of the buckets a static grant reaches (ListenerBuckets): only the auth service
	// grants its calls, so a hub that runs none refuses both its write and its read, which both
	// sides read as no project being private.
	PrivateProjectsBucket = topology.PrivateProjectsBucket
	// SessionConsumersBucket records each listener session's consumer name on the notification
	// stream (envoy-infra consumer-names). The NATS writer hold protects it: only the operator
	// writes it, and only inside a hold (envoy-infra hold).
	SessionConsumersBucket = topology.SessionConsumersBucket
)

// ListenerBuckets reports the KV buckets envoy-listener opens, in the order its NATS grant lists
// them: the interest and role-claim buckets (internal/store), the session registry and the
// known-session store (internal/session), the Legion agent registry (internal/legionagents), the
// CI state bucket, which only a listener with the GitHub webhook route opens (internal/cistore),
// and the spent-proof bucket, which every listener opens at its start (cmd/listener/brokerauth.go).
// envoy-infra grants the listener and the host each one's calls
// (packages/envoy/infra/core/permissions.go), so a bucket named here is granted.
// A bucket named here is granted to the host and Dispatch users too; the note on that file's
// ListenerBuckets loop (listenerGrant) says where what that widens is written down.
// Each call returns a fresh slice, so no caller changes another's list.
func ListenerBuckets() []string {
	return []string{InterestBucket, RoleClaimBucket, SessionBucket, KnownSessionBucket, LegionAgentBucket, CIStateBucket, DPoPProofBucket}
}

// CopiedBuckets are the buckets a listener keeps a watcher-fed copy of (internal/kvwatch): the
// interest and role-claim buckets (internal/store), the session registry and the known-session
// store (internal/session), and the CI state bucket (internal/cistore). No program of a
// deployment creates one, as it creates no other bucket: a write one of them acknowledged is lost
// when it is deleted and created again, and its writer was told it landed. `envoy-infra buckets`
// creates, recreates and checks them inside the writer hold, once every writer has ended, and on a
// hub that runs no hold `envoy-infra topology apply` makes a missing one, which loses nothing to a
// create. Each call returns a fresh slice.
func CopiedBuckets() []string {
	return []string{InterestBucket, RoleClaimBucket, SessionBucket, KnownSessionBucket, CIStateBucket}
}

// The ages the copied buckets are created with: the session registry's record lifetime, which the
// provisioning step's session age sets (session.BucketMaxAge: session.GoneHorizon, an
// hour, plus an hour, written out here since this package cannot import that one); a known
// session's 30-day record (session.KnownSessionRetention); and a pull request commit's CI record, a
// week. The interest and role-claim buckets keep their records until they are deleted.
const (
	SessionBucketMaxAge      = 2 * time.Hour
	KnownSessionBucketMaxAge = 30 * 24 * time.Hour
	CIStateBucketMaxAge      = 7 * 24 * time.Hour
)

// CopiedBucketConfig is the configuration a copied bucket (CopiedBuckets) is created with, at
// replicas copies: file storage, and the age above where it has one. It answers false for any
// other bucket.
func CopiedBucketConfig(bucket string, replicas int) (nats.KeyValueConfig, bool) {
	config := nats.KeyValueConfig{Bucket: bucket, Replicas: replicas, Storage: nats.FileStorage}
	switch bucket {
	case InterestBucket, RoleClaimBucket:
	case SessionBucket:
		config.TTL = SessionBucketMaxAge
	case KnownSessionBucket:
		config.TTL = KnownSessionBucketMaxAge
	case CIStateBucket:
		config.TTL = CIStateBucketMaxAge
	default:
		return nats.KeyValueConfig{}, false
	}
	return config, true
}

// LastSeenPrefix begins each session's last-seen record in LastSeenBucket. The listener's grant
// (natsgrant.LastSeen) allows a read and a write of these keys for every session, whichever
// machine registered it, because the listener of dispatch://INFRA-557 and dispatch://INFRA-6344
// will read them across machines: a role claim (RoleClaimBucket, one bucket for the whole fleet)
// names its holder session and no machine, so that listener will read a lapsed holder's record on
// whichever machine the role is asked about, not only on the one the holder registered through.
// A key scoped to the writing machine would leave such a read with no record to find.
const LastSeenPrefix = "seen."

// ListenerLeaseKey is the key for machine machineID's delivery lease in ListenerStateBucket. By a
// key write, the listener's grant (natsgrant.ListenerState) allows a write of this key and of no
// other machine's lease key. The machine's token in it is its durable's name in the bucket's
// spelling (listenerStateToken).
func ListenerLeaseKey(machineID string) string {
	return "lease." + listenerStateToken(ListenerDurable(machineID))
}

// ListenerLedgerPrefix begins each key for the delivery ledger in ListenerStateBucket of the
// listeners that bind durable (ListenerDurable), durable spelled as one token of the bucket's keys
// (listenerStateToken). By a key write, the listener's grant (natsgrant.ListenerState) allows a
// write of its own machine's ledger keys and of no other machine's.
func ListenerLedgerPrefix(durable string) string {
	return "delivery." + listenerStateToken(durable) + "."
}

// ListenerHandBackPrefix begins each clean-hand-back mark in ListenerStateBucket of the listeners
// that bind durable (ListenerDurable): the key `handback.<durable>.<revision>` is for a mark that
// vouches for the lease record released at that revision. No listener of this build writes or
// reads one yet. In the listener of dispatch://INFRA-557 and dispatch://INFRA-6344, a pod that
// stops gracefully will write that mark, and the pod that takes the record will read it before it
// shortens its settle hold. By a key write, the listener's grant (natsgrant.ListenerState) allows
// a write of its own machine's marks and of no other machine's, and the MaxAge that listener gives
// the bucket removes a mark nobody reads. A mark is keyed by the revision it vouches for, not by
// the machine alone, so a mark that names the revision a stopping pod released says nothing about
// the record another pod wrote when it took the lease. durable is spelled in the key as
// listenerStateToken spells it.
func ListenerHandBackPrefix(durable string) string {
	return "handback." + listenerStateToken(durable) + "."
}

// listenerStateToken is durable, a listener's durable name (ListenerDurable), as one token of a
// key of ListenerStateBucket. nats.go takes a key only in its alphabet, `-`, `/`, `_`, `=`, `.`, a
// letter or a digit (nats.go@v1.55.0 kv.go validKeyRe), and a `.` there separates two tokens of the
// key, so every byte outside that alphabet, and a `.`, is written as `/` and its two upper-case hex
// digits: the `%` that starts each escape in a dotted machine id's durable
// (listener-host%2Eexample%2Einternal) is `/25`, so that machine's lease key is
// `lease.listener-host/252Eexample/252Einternal`. Every other byte stays as it is, so a durable
// that holds only `-`, `_`, `=`, letters and digits, such as listener-example-host, is its own
// token. A durable never holds a `/`, which listenerName escapes, so no two durables give one
// token, and each machine's grant (natsgrant.ListenerState) names its own keys alone.
func listenerStateToken(durable string) string {
	keySafe := func(c byte) bool {
		return c == '-' || c == '/' || c == '_' || c == '=' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
	}
	escape := false
	for i := range len(durable) {
		if !keySafe(durable[i]) {
			escape = true
			break
		}
	}
	if !escape {
		return durable
	}
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(3 * len(durable))
	for i := range len(durable) {
		if c := durable[i]; keySafe(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('/')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		}
	}
	return b.String()
}

// NotificationTopicPrefix begins every notification topic: the subjects the stream carries, the
// role lanes and the exception lanes.
const NotificationTopicPrefix = "notifications."

// ExceptionTopicPrefix begins a delivery's exception lane: a failed or refused delivery is reported
// on ExceptionTopicPrefix followed by its original topic.
const ExceptionTopicPrefix = NotificationTopicPrefix + "envoy.exceptions."

// DispatchTopicPrefix begins Dispatch's lane: every topic Dispatch publishes an issue's, a
// document's or a project's events on, and its own announcements. Only Dispatch's NATS user may
// publish directly under it, since the Legion daemon trusts an event there as Dispatch's
// (packages/envoy/natsgrant, listenerGrant's publish deny, which a hub's users and the auth
// service's answers both carry). A session on a host user it shares with the host's listener can
// still have a message stored under it, by a stream update that adds a subject transform, until
// the host's sessions connect through the auth service.
const DispatchTopicPrefix = NotificationTopicPrefix + "dispatch."

// LegionWakeTopic is the one topic the listener reports a wake of a released Legion issue pod
// on: a message published to a role topic with no live holder, a message sent to the agent
// subject of a session that is gone, a message published on a topic a gone session follows, and
// the listener's own `listener_ready`. It is a new leaf under notifications.legion.>, which the
// stream already carries, so it is retained with no stream change and no new grant. Only the
// listener sees these, and it does not know which daemon owns a session: every Legion daemon
// consumes the topic on a durable of its own and acts only on a released claim of its own project.
const LegionWakeTopic = NotificationTopicPrefix + "legion.wake"

// WebhookRedeliveryRetention is the webhook redelivery bucket's TTL, GitHub's own horizon: past
// three days GitHub neither lists nor redelivers an attempt, so nothing older is worth
// remembering, and a delivery still failing that long after its first failed attempt is expired
// (internal/dispatch/redeliver). The operator makes the bucket with it too (internal/streamset),
// which is why it lives here, beside the bucket's name, and not in Dispatch's code.
const WebhookRedeliveryRetention = 72 * time.Hour

// DispatchDeliveryDurable is the stream's durable consumer Dispatch's delivery intake binds, over
// every GitHub notification (internal/dispatch/delivery): the family table's
// (consumernames.DispatchDeliveryDurable), one of the two keys of Dispatch's selection store.
const DispatchDeliveryDurable = consumernames.DispatchDeliveryDurable

// DispatchJobDurable is the stream's durable consumer Dispatch's job intake binds, over a deploy
// run's job events (internal/dispatch/delivery): the family table's
// (consumernames.DispatchJobDurable), the other key of Dispatch's selection store.
const DispatchJobDurable = consumernames.DispatchJobDurable

// DispatchDeliveryFilter is the subject Dispatch's delivery intake consumes: every GitHub
// notification. DispatchJobFilter is the job intake's: a deploy run's job events.
const (
	DispatchDeliveryFilter = NotificationTopicPrefix + "github.>"
	DispatchJobFilter      = NotificationTopicPrefix + "github.*.*.job.>"
)

// DispatchDeliveryConsumer is the shape of Dispatch's delivery intake's durable: its name, one
// push consumer over every GitHub notification, starting at new messages and acknowledged one
// message at a time. It names no deliver subject: the intake adds a reply inbox of its own, with
// its ack wait, pending bound and generation (internal/dispatch/delivery), and the operator's
// census keeps a consumer of that name only while it has this shape, delivered to a reply inbox
// (packages/envoy/infra/streams), so the two cannot drift apart.
func DispatchDeliveryConsumer() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:       DispatchDeliveryDurable,
		FilterSubject: DispatchDeliveryFilter,
		DeliverPolicy: nats.DeliverNewPolicy,
		AckPolicy:     nats.AckExplicitPolicy,
	}
}

// DispatchJobConsumer is the shape of Dispatch's job intake's durable, as DispatchDeliveryConsumer
// is the delivery intake's: one push consumer over a deploy run's job events, starting at new
// messages.
func DispatchJobConsumer() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:       DispatchJobDurable,
		FilterSubject: DispatchJobFilter,
		DeliverPolicy: nats.DeliverNewPolicy,
		AckPolicy:     nats.AckExplicitPolicy,
	}
}

// DispatchLegionStateDurable is the stream's durable consumer Dispatch's Legion state intake binds,
// over every Legion daemon's state lane, notifications.legion.*.state
// (internal/dispatch/legion, intake.go).
const DispatchLegionStateDurable = "legion-state-events"

// DispatchLegionStateFilter is the subject Dispatch's Legion state intake consumes: every Legion
// daemon's state lane, from the generated contract the daemon's publish names too
// (contracts.LegionStateSubject).
const DispatchLegionStateFilter = contracts.LegionNoticeTopicPrefix + "*" + contracts.LegionStateSuffix

// DispatchLegionStateConsumer is the shape of Dispatch's Legion state intake's durable, as
// DispatchDeliveryConsumer is the delivery intake's: one push consumer over every daemon's state
// lane, starting at new messages, acknowledged one message at a time. The intake adds its reply
// inbox, ack wait and pending bound (internal/dispatch/legion), and the operator's census keeps a
// consumer of that name only while it has this shape (packages/envoy/infra/streams).
func DispatchLegionStateConsumer() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:       DispatchLegionStateDurable,
		FilterSubject: DispatchLegionStateFilter,
		DeliverPolicy: nats.DeliverNewPolicy,
		AckPolicy:     nats.AckExplicitPolicy,
	}
}

// ListenerDurable is the durable consumer of the stream that the listener of machine machineID
// binds: the family table's prefix (consumernames.ListenerDurablePrefix, listener-), the one the
// session store's key rule takes a durable's key by, then machineID in the listener's spelling
// (listenerName).
func ListenerDurable(machineID string) string {
	return listenerName(consumernames.ListenerDurablePrefix, machineID)
}

// ListenerQueue is the queue group the listener of machine machineID subscribes the role lanes in,
// so NATS hands each role message to one of the machine's listeners while a rolling deploy runs two:
// envoy-listener-<machineID> in the listener's spelling (listenerName).
func ListenerQueue(machineID string) string {
	return listenerName("envoy-listener-", machineID)
}

// ListenerSpelling is machineID in the listener's spelling (listenerName) with no prefix: the token
// ListenerDurable and ListenerQueue carry after theirs. An edge listener's inbox prefix and its
// receipt family carry it too (natsgrant.EdgeInboxPrefix, natsgrant.EdgeRelayReplyPrefix), so a
// dotted id, such as a fully qualified host name, is one subject token there as well. An id that
// holds none of the characters listenerName escapes stays as it is.
func ListenerSpelling(machineID string) string {
	return listenerName("", machineID)
}

// listenerNameRefused are the characters NATS refuses in a consumer name: nats-server refuses a
// space, a tab, a carriage return, a line feed, a form feed, '.', '*', '>', '\' and '/'
// (server/jetstream.go isValidAssetName), and nats.go refuses '.' and a space (jsm.go
// checkConsumerName). A dot is also the separator of the subject tokens that carry the durable's
// name ($JS.API.CONSUMER.CREATE.<stream>.<durable>, $JS.ACK.<stream>.<durable>.>).
const listenerNameRefused = " \t\r\n\f.*>\\/"

// machineIDEscape starts each escape in a listener name (listenerName).
const machineIDEscape = '%'

// maxConsumerNameBytes is the longest consumer name nats-server takes (server/jetstream_api.go
// JSMaxNameLen).
const maxConsumerNameBytes = 255

// listenerName is prefix then machineID, with each ordinary space as a hyphen, as the listener has
// always named its durable and queue group, and each other character NATS refuses in a consumer
// name (listenerNameRefused) as machineIDEscape and that byte in two upper-case hex digits: a dot is
// "%2E". Every other byte stays as it is, so the names of a machine id NATS takes do not change.
// The escape makes a name NATS takes of an id with a dot, such as a fully qualified host name. An
// id that holds machineIDEscape is refused (CheckListenerMachineID), so no two ids a listener
// starts with give one name, except a space and a hyphen, which the listener has always spelled
// alike.
func listenerName(prefix, machineID string) string {
	if !strings.ContainsAny(machineID, listenerNameRefused) {
		return prefix + machineID
	}
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(prefix) + 3*len(machineID))
	b.WriteString(prefix)
	for i := range len(machineID) {
		switch c := machineID[i]; {
		case c == ' ':
			b.WriteByte('-')
		case strings.IndexByte(listenerNameRefused, c) >= 0:
			b.WriteByte(machineIDEscape)
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// CheckListenerMachineID refuses a machine id whose listener names (ListenerDurable,
// ListenerQueue) can be the names of another id, or that NATS refuses, for a listener in the fixed
// naming mode (consumernames.ModeFixed: ENVOY_CONSUMER_NAMES unset or fixed). An id that holds
// machineIDEscape can spell the escape of a dot in another id, and then the two ids share one
// durable and one queue group. An id whose durable, listener-<id>, is over NATS's 255-byte limit
// for a consumer name names no durable: a plain id fits up to 246 bytes, each escape counting
// three. CheckFreshListenerMachineID is the fresh naming mode's rule. The error does not name the
// setting: the caller adds the name of the setting it read the id from.
func CheckListenerMachineID(machineID string) error {
	if err := checkMachineIDEscape(machineID); err != nil {
		return err
	}
	if n := len(ListenerDurable(machineID)); n > maxConsumerNameBytes {
		return fmt.Errorf("makes the durable name listener-<id> %d bytes long, over NATS's %d-byte limit for a consumer name", n, maxConsumerNameBytes)
	}
	return nil
}

// CheckFreshListenerMachineID is CheckListenerMachineID for a listener in the fresh naming mode
// (consumernames.ModeFresh), whose durable is a fresh name (consumernames.FreshName): listener-<id>,
// '~' and consumernames.FreshSuffixLength characters. It refuses an id that holds machineIDEscape
// as CheckListenerMachineID does, and an id whose fresh durable is over NATS's 255-byte limit for
// a consumer name, naming the mode: a plain id fits up to 223 bytes, each escape counting three.
// The error does not name the setting either.
func CheckFreshListenerMachineID(machineID string) error {
	if err := checkMachineIDEscape(machineID); err != nil {
		return err
	}
	if n := len(ListenerDurable(machineID)) + len("~") + consumernames.FreshSuffixLength; n > maxConsumerNameBytes {
		return fmt.Errorf("makes the fresh durable name listener-<id>~<%d characters> %d bytes long in the fresh naming mode (%s=%s), over NATS's %d-byte limit for a consumer name",
			consumernames.FreshSuffixLength, n, consumernames.ModeEnvVar, consumernames.ModeFresh, maxConsumerNameBytes)
	}
	return nil
}

// CheckListenerMachineIDInMode is the rule for a listener's machine id in naming mode mode:
// CheckFreshListenerMachineID's for consumernames.ModeFresh, CheckListenerMachineID's otherwise.
func CheckListenerMachineIDInMode(machineID string, mode consumernames.Mode) error {
	if mode == consumernames.ModeFresh {
		return CheckFreshListenerMachineID(machineID)
	}
	return CheckListenerMachineID(machineID)
}

// checkMachineIDEscape refuses a machine id that holds machineIDEscape, in either naming mode
// (CheckListenerMachineID, CheckFreshListenerMachineID).
func checkMachineIDEscape(machineID string) error {
	if strings.ContainsRune(machineID, machineIDEscape) {
		return fmt.Errorf("holds %q, which starts an escape in the listener's NATS names, so another machine id can give the same names", machineIDEscape)
	}
	return nil
}

// RoleLaneQueue is the queue group every listener subscribes the role lanes in, whatever its
// machine, so NATS hands each role message to one listener and the holder's stream copy is
// forwarded once. A listener whose NATS user may not subscribe in it (a hub whose grant predates
// it) subscribes in its machine's group, ListenerQueue, instead (ConnectRoleLane).
const RoleLaneQueue = "envoy-roles"

// DeliverSubjectPrefix begins the relay subject a listener publishes a session's consumer
// messages on, DeliverSubject. No stream subject captures it (StreamCaptures), so a relay frame
// travels over core NATS and the stream stores nothing twice.
const DeliverSubjectPrefix = NotificationTopicPrefix + "envoy.deliver."

// DeliverSubject is the relay subject of session sessionID: the subject the listener that owns the
// session publishes each message of its consumer (SessionConsumerName) on, and the session
// subscribes to. Every message a session on NATS gets travels on it: no session takes a message
// from a plain NATS subscription of its own (packages/envoy/docs/architecture.md, "Session
// consumers" under "Runtime shape").
func DeliverSubject(sessionID string) string {
	return DeliverSubjectPrefix + sessionID
}

// RelayReplyPrefix begins the receipt family of the edge listeners: an edge machine's relay frame
// receipts are this prefix and its machine id in the listener's spelling (ListenerSpelling), then a
// nuid, the session id and a token
// (relayreply.<machine>.<nuid>.<session id>.<token>; natsgrant.EdgeRelayReplyPrefix).
// Its grant subscribes only its own machine's and publishes every machine's, since the listener
// serving a session's relay socket answers on the family of the machine holding the session's
// consumer (natsgrant.Edge). The edge's session relay names its frames' receipts here, and the
// relay socket publishes each receipt its client sends on the subject the frame named
// (cmd/listener's startSessionRelays and relay_socket.go). No stream subject captures it
// (StreamCaptures), so a receipt travels over core NATS, as the frame does, and the stream stores
// none.
const RelayReplyPrefix = NotificationTopicPrefix + "envoy.relayreply."

// SessionReplySubject is the reply subject of one request made of session sessionID,
// <inbox>.<session id>.<token>: inbox a reply inbox of the requester's own (nats.NewInbox), or an
// edge listener's receipt family and a nuid (RelayReplyPrefix), then the session's id, then a
// token of 128 random bits (crypto/rand.Text, 26 base32 characters).
// Every request a session answers carries one - the relay's frames (cmd/listener's
// sessionRelays), the listener's connection probe and Dispatch's agent stream replay
// (internal/dispatch/agentstream). The id is there so that a grant can admit a session's own
// replies alone (SessionReplies) and the relay can refuse a reply that names another session
// than its frame's; the token is random so that no session can guess the subject of a request
// made of another, since it is derived from nothing a session can see, and a session's grant
// reads no other session's relay or control subject. A session's own grant, the one the NATS auth
// service gives it (natsgrant.Session), publishes SessionReplies in place of every _INBOX.
// subject, so a session on that grant can neither answer a request made of another session nor
// guess the subject of one. The relay moves a frame only on a reply whose subject names the
// session the frame was sent to (sessionRelays.onReply), and logs the first reply that names
// another at WARN, then at most one a minute. A holder of the shared session user or of a host
// user reads every session's relay subject and may publish to every _INBOX. subject, so none of
// this holds against it: the relay reads the session a reply subject names, not who published the
// reply. sessionID is one subject token, as every session with a consumer's is
// (SessionConsumerName).
func SessionReplySubject(inbox, sessionID string) string {
	return inbox + "." + sessionID + "." + rand.Text()
}

// SessionReplies is the one publish entry under _INBOX. a grant of session sessionID needs: it
// admits every reply subject SessionReplySubject makes for that session, and none it makes for
// another, nor a requester's plain inbox (_INBOX.<id> or nats.go's _INBOX.<id>.<token>).
//
// sessionID must be one subject token: no dot, no wildcard (* or >) and no whitespace, the rule
// SessionConsumerName holds a session's id to. SessionReplies does not check it, so its caller
// must: an id of * admits every session's replies, and since the entry ends in >, the entry of an
// id also admits the replies of every id that extends it by a dot (a's entry admits a.b's, and
// a.b's admits a.b.c's), so no session id may hold a dot. An id such as a* is one plain token and
// admits nothing extra. The one builder of a session grant checks it first: natsgrant.Session
// calls natsgrant.SessionToken before it calls SessionReplies, and the NATS auth service refuses
// such an id as bad_session_id (natscallout's decideSession).
func SessionReplies(sessionID string) string {
	return nats.InboxPrefix + "*." + sessionID + ".>"
}

// ConnectionProbeHeader is the one header the listener's connection probe carries on a session's
// relay subject (DeliverSubject), with the value "1", and no body: a core request whose answer, or
// a second of silence, says something still subscribes the subject, and whose no-responders says
// nothing does (cmd/listener/connection_probe.go). It is not a relay frame header (Envoy-Subject
// and the rest, cmd/listener/session_relay.go): the probe carries none of those, since a message on
// the relay subject that carried them would be read as a frame and move the session's resume point
// past the messages it stands for. Every subscriber of a relay subject that stands for a session -
// the plugins, and each stand-in for one in the tests, the load test and the end-to-end scripts -
// answers a message carrying this header done, when it carries a reply subject, before it decodes
// anything, and takes nothing else from it: no frame, no envelope, no count. The plugins answer it
// in their shared consumer delivery (packages/envoy-client/src/consumer-delivery.ts, by
// RelayHeader.probe of packages/envoy-client/src/relay-frame.ts); one older than the header
// answers the same bytes, which decode as no frame, done too. A subscriber that is no session and
// holds the subject only through a wildcard - natstail on notifications.>, an end-to-end capture
// of every notification - passes it over unanswered and takes nothing from it either: an answer
// would speak for a session it is not.
const ConnectionProbeHeader = "Envoy-Probe"

// KeptTopicPrefix begins the listener's kept lane: the role messages it kept because it could not
// deliver them and the drain cursors over them (cmd/listener/role_keep.go). The listener alone
// publishes under it and reads it, no session may register a topic under it
// (ReachesPrivateStreamSubject), and no consumer of the notification stream delivers one: the
// stream carries the prefix (streamCarriedSubjects) where no consumer filter does
// (StreamSubjects).
const KeptTopicPrefix = NotificationTopicPrefix + "envoy.kept."

// KeptRoleSubjectPrefix begins every role's default kept lane (KeptRoleSubject). The kept-role
// sweep reads the role back from each default copy's subject after this prefix
// (ParseKeptRoleSubject).
const KeptRoleSubjectPrefix = KeptTopicPrefix + "role."

// KeptRoleSubject is the default kept lane of role: the role messages the listener could not
// deliver, each held until the role is claimed and then forwarded to the new holder.
// The role name is written into the segment as contracts.RoleTopicPrefix writes it,
// unsanitized, so a role's kept subject follows from its role topic.
func KeptRoleSubject(role string) string {
	return KeptRoleSubjectPrefix + role
}

// KeptRoleCursorSubject is the drain cursor of role's default kept lane: how far the listener
// has read it, so a kept message already forwarded is not forwarded again.
// The role name is written into the segment as contracts.RoleTopicPrefix writes it,
// unsanitized, so a role's cursor subject follows from its role topic.
func KeptRoleCursorSubject(role string) string {
	return KeptTopicPrefix + "cursor." + role
}

// KeptRoleForPrefix begins the keep-time lanes and their cursors. The notification stream already
// carries them through notifications.envoy.kept.> (listenerOwnStreamLanes), which no consumer
// filter takes. An earlier listener walks only the default role lanes and ends none of these
// copies.
const KeptRoleForPrefix = KeptTopicPrefix + "for."

// KeptRoleForSubject names the lane for role and its whole-minute keep time. Every copy on that
// lane has the same keep time, so copies end in store order. The role keeps its spelling, as
// KeptRoleSubject writes it.
func KeptRoleForSubject(keepFor time.Duration, role string) string {
	return keptRoleForSubject(keepFor, ".role.", role)
}

// KeptRoleForCursorSubject names the drain cursor for just the keep-time lane it reads, so
// advancing this cursor does not pass over copies on the role's other lanes.
func KeptRoleForCursorSubject(keepFor time.Duration, role string) string {
	return keptRoleForSubject(keepFor, ".cursor.", role)
}

// keptRoleForSubject writes a keep time as decimal minutes before the lane kind and role.
func keptRoleForSubject(keepFor time.Duration, kind, role string) string {
	var token [20]byte
	minutes := strconv.AppendInt(token[:0], int64(keepFor/time.Minute), 10)
	return KeptRoleForPrefix + string(minutes) + kind + role
}

// KeptRoleForSubjects matches every keep-time copy lane for role, or for every role when role is
// ">". It does not match cursors or copies on the default lane.
func KeptRoleForSubjects(role string) string {
	return KeptRoleForPrefix + "*.role." + role
}

// ParseKeptRoleSubject reads the role and keep time of a stored role copy. The default lane
// reports a zero keep time. Cursors, expiry notices and subjects that name no role lane return
// false.
func ParseKeptRoleSubject(subject string) (role string, keepFor time.Duration, ok bool) {
	role, ok = strings.CutPrefix(subject, KeptRoleSubjectPrefix)
	if !ok {
		lane, isKeepTime := strings.CutPrefix(subject, KeptRoleForPrefix)
		if !isKeepTime {
			return "", 0, false
		}
		token, tail, _ := strings.Cut(lane, ".")
		role, ok = strings.CutPrefix(tail, "role.")
		if !ok || token == "" || token[0] < '1' || token[0] > '9' {
			return "", 0, false
		}
		minutes, err := strconv.Atoi(token)
		if err != nil || minutes > int(KeptRoleWindowMax/time.Minute) {
			return "", 0, false
		}
		keepFor = time.Duration(minutes) * time.Minute
	}
	first, second, qualified := strings.Cut(role, ".")
	if first == "" || qualified && (second == "" || strings.Contains(second, ".")) || strings.ContainsAny(role, "*>") {
		return "", 0, false
	}
	return role, keepFor, true
}

// streamDuplicateWindow covers the entire retained notification lifetime, so
// an outbox retry after a crash before published_at is recorded cannot create a
// second retained Dispatch event while the original remains observable, and a
// webhook redelivery of an event the stream already holds adds no second copy.
// GitHub redelivers only deliveries from the past three days, so its whole
// redelivery horizon falls inside this window.
//
// It is also the window of the dashboard's retry promise, which the stream holds only in part: it
// keeps one copy of a repeat and reports it duplicate, while a core-NATS subscriber is handed the
// repeat anyway and drops it itself. The promise, and the part each side plays, is stated once on
// DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts, from which contracts.DeliveryDuplicateWindow
// is generated.
const streamDuplicateWindow = contracts.DeliveryDuplicateWindow

// streamSubjects are the notification subjects every consumer filter takes (StreamSubjects).
// The stream also carries the private daemon wake lane, the listener's own lanes and the
// store-service lanes, which no ordinary consumer filter takes (streamCarriedSubjects).
var streamSubjects = []string{
	"notifications.agent.>",
	DispatchTopicPrefix + ">",
	"notifications.github.>",
	"notifications.slack.>",
	// The Go Legion daemon's state lane (notifications.legion.<token>.state) and, from a daemon of
	// an earlier release, its controller notices (notifications.legion.<project>.controller; a
	// current daemon sends them to the controller's role topic); its workflow notices go to each
	// owning architect's role topic.
	"notifications.legion.>",
	"notifications.ghostwispr.>",
	"notifications.whatsapp.>",
	// A team's own topic, the one namespace an agent names itself
	// (notifications.team.deploy-squad): the listener's publish route stores it so a session
	// that was not connected reads it from its consumer later, and refuses by name every other
	// notifications. topic no subject here captures (cmd/listener/api.go).
	"notifications.team.>",
	ExceptionTopicPrefix + contracts.AgentTopicPrefix + ">",
	ExceptionTopicPrefix + "notifications.team.>",
}

// privateLegionWakeSubject is the private wake lane retained for a project's daemon. It is
// deliberately absent from streamSubjects: ordinary session consumers never take it.
const privateLegionWakeSubject = "private.*.notifications.legion.*.wake"

// listenerOwnStreamLanes are the subjects the stream carries for the listener itself: the kept
// lane, holding the role messages it could not deliver and the per-role drain cursors over them
// (KeptTopicPrefix), the resume lane, holding where each deleted session consumer stopped
// (SessionResumeSubjectPrefix), and the takeover lane, holding each role a session took from
// another and how far the copy of the other's role messages has gone (TakeoverSubjectPrefix).
// Each is the stream's alone and no consumer filter takes one: a kept
// copy still carries its role topic in the envelope, so a consumer handed one would deliver it as
// a role message and re-trigger role delivery on every listener, and a drain cursor, a resume
// record and a takeover record are no envelope at all. The listener reads the lanes itself instead
// (cmd/listener/role_keep.go, cmd/listener/role_takeover.go, SessionConsumers). A lane added here
// is carried by the stream and kept out of every consumer's filter by that one list.
var listenerOwnStreamLanes = []string{KeptTopicPrefix + ">", SessionResumeSubjectPrefix + ">", TakeoverSubjectPrefix + ">"}

// ListenerOwnLanes reports the lanes the stream carries for the listener itself
// (listenerOwnStreamLanes), each as the prefix every topic of that lane begins with
// (`notifications.envoy.kept.`) rather than the `>` pattern the stream carries it as. That is the
// shape a caller names a lane in and builds a topic of one with: the publish route's refusal
// names the lane it refused, and the row that tests that refusal is the lanes themselves
// (cmd/listener), so a lane the stream gains is named and covered with nothing written out a
// second time. A caller judging one topic asks ListenerOwnLaneOf instead, which reads the same
// list.
func ListenerOwnLanes() []string {
	lanes := make([]string, len(listenerOwnStreamLanes))
	for i, lane := range listenerOwnStreamLanes {
		lanes[i] = listenerOwnLanePrefix(lane)
	}
	return lanes
}

// ListenerOwnLaneOf is the lane of the listener's own that topic lies under, spelled as
// ListenerOwnLanes spells it, and "" for a topic under none. It is the one test a caller makes
// of such a topic, and the name it puts in a refusal: the publish route refuses one, since a
// session writing a drain cursor or a resume floor would take over a role's lane or move
// another session's delivery (cmd/listener/api.go). So a lane added to listenerOwnStreamLanes
// is covered wherever the question is asked, and no caller lists a lane of its own.
func ListenerOwnLaneOf(topic string) string {
	for _, lane := range listenerOwnStreamLanes {
		if SubjectContains(lane, topic) {
			return listenerOwnLanePrefix(lane)
		}
	}
	return ""
}

// listenerOwnLanePrefix is lane, a subject pattern of listenerOwnStreamLanes, as the prefix every
// topic of that lane begins with: the pattern without its trailing `>`.
func listenerOwnLanePrefix(lane string) string {
	return strings.TrimSuffix(lane, ">")
}

// storeServiceStreamLanes are the native store's copy fence, context records, authority records,
// dead letters, writer fences, retirement requests and agent-input cut barrier. They are protocol
// records, not notification envelopes: the stream carries them, no session consumer takes them,
// and no session may register an interest reaching them. No publisher in this build writes them;
// the retirement requests are read by the catch-up service's one durable, which the topology's
// provisioning makes (topology.CatchupRetirementsDurable).
var storeServiceStreamLanes = []string{
	"notifications.envoy.fanout.owner.>",
	"notifications.envoy.context.>",
	"notifications.envoy.authority.>",
	"notifications.envoy.deadletter.>",
	"notifications.envoy.writer.>",
	"notifications.envoy.retire.*",
	"notifications.envoy.agentinput.cut",
}

// StoreServiceLanes returns the store-service subject patterns, including the literal cut barrier.
func StoreServiceLanes() []string {
	return slices.Clone(storeServiceStreamLanes)
}

// StoreServiceLaneOf names the store-service lane containing topic, or "" for none. Families
// are named by their prefix and the cut barrier by its exact subject, so a publish refusal
// names what it refused without treating a subject beside the barrier as part of it.
func StoreServiceLaneOf(topic string) string {
	for _, lane := range storeServiceStreamLanes {
		if prefix, ok := capturesLiterally(lane, topic); ok {
			return prefix
		}
	}
	return ""
}

// streamCarriedSubjects is every subject the stream itself carries: the notification subjects,
// the private daemon wake lane, the listener's own lanes and the store-service lanes.
var streamCarriedSubjects = slices.Concat(streamSubjects, []string{privateLegionWakeSubject}, listenerOwnStreamLanes, storeServiceStreamLanes)

var streamCarriedSubjectTokens = func() [][]string {
	tokens := make([][]string, len(streamCarriedSubjects))
	for i, subject := range streamCarriedSubjects {
		tokens[i] = strings.Split(subject, ".")
	}
	return tokens
}()

// privateStreamSubjects are the carried subjects reserved for one session's payload or for
// internal protocol records. A session may register no interest reaching one but its own agent
// subject and its own project's controller notice lane (ReachesPrivateStreamSubject, which
// POST /v1/interests/subscribe applies). Stored topics drive both the listener's fan-out and
// the session's own consumer filter. TestEveryStreamSubjectIsClassifiedForInterestRegistration
// names every other stream subject deliberately left out of this list, so a new subject cannot
// enter the stream without an interest-registration rule.
var privateStreamSubjects = slices.Concat([]string{
	// Each session's own inbox: Dispatch's routes, follower and author copies, and every
	// message sent to one session (contracts.AgentSubject, and contracts.LegacyAgentSubject in
	// the old form).
	contracts.AgentTopicPrefix + ">",
	// The Legion daemon's state lane (notifications.legion.<token>.state), which no session may
	// register, and, from a daemon of an earlier release, its notices for one project's
	// controller, which only the session holding that project's controller role may register
	// (ControllerNoticeRole), and no other session may.
	contracts.LegionNoticeTopicPrefix + ">",
	// Private project wakes are for the project's daemon, never a session's interest.
	privateLegionWakeSubject,
	// A failed delivery's report, carrying the undelivered message's payload and the session it
	// was for (cmd/listener publishDeliveryException); a session's own lane included.
	ExceptionTopicPrefix + contracts.AgentTopicPrefix + ">",
	// A failed delivery on a team topic, carrying that message's payload and the session it
	// was for, as the agent lane above does; only the exception's own reader may have it.
	ExceptionTopicPrefix + "notifications.team.>",
	// A role message the listener could not deliver, carrying that message's payload and the
	// holder it was meant for, and the per-role drain cursor over them: the listener alone
	// reads the lane, and no session may register a topic under it.
	KeptTopicPrefix + ">",
	// The resume floor of a session whose consumer was deleted, which names the session and
	// the stream sequence its delivery stopped at (SessionResumeSubject): no session may
	// register a topic under it and no replay hands one out.
	SessionResumeSubjectPrefix + ">",
	// A role a session took from another, which names both sessions and how far the copy of the
	// previous holder's role messages has read (TakeoverSubject): the listener alone reads the
	// lane, and no session may register a topic under it.
	TakeoverSubjectPrefix + ">",
}, storeServiceStreamLanes)

var privateStreamSubjectTokens = func() [][]string {
	tokens := make([][]string, len(privateStreamSubjects))
	for i, subject := range privateStreamSubjects {
		tokens[i] = strings.Split(subject, ".")
	}
	return tokens
}()

// PrivateStreamSubjects returns a copy of the stream's private subject patterns.
func PrivateStreamSubjects() []string {
	return slices.Clone(privateStreamSubjects)
}

// ControllerNoticeRole reports the Legion role token whose holder topic's notices are for, and
// whether topic is a controller notice lane at all: project <p>'s lane is
// contracts.LegionNoticeTopicPrefix + <p> + contracts.ControllerNoticeSuffix and its role token
// is contracts.ControllerRoleToken(<p>), all three generated from legionControllerNoticeSubject
// and controllerToken in packages/contracts (scripts/gen-go.ts), so a rename there reaches this
// package rather than a hand copy of it. Both are read here from the one project token the lane
// names, so no caller builds the pair a second time. Only a literal lane names a role: a wildcard
// token, an empty project, a longer subject, and the issue notices of the same family
// (notifications.legion.<p>.<issue key>) name none.
func ControllerNoticeRole(topic string) (string, bool) {
	project, found := strings.CutPrefix(topic, contracts.LegionNoticeTopicPrefix)
	if !found {
		return "", false
	}
	project, found = strings.CutSuffix(project, contracts.ControllerNoticeSuffix)
	if !found || project == "" || strings.ContainsAny(project, ".*>") {
		return "", false
	}
	return contracts.ControllerRoleToken(project), true
}

// ControllerNoticeLane is ControllerNoticeRole read backwards: the notice lane whose holder role
// is, and whether role is a Legion project's controller role at all. The project is read out of
// role by the shape contracts.ControllerRoleToken gives it, taken from that func itself, and the
// lane built from it must name role again, so a role token of any other shape names no lane.
func ControllerNoticeLane(role string) (string, bool) {
	prefix, suffix, _ := strings.Cut(contracts.ControllerRoleToken("\x00"), "\x00")
	project, found := strings.CutPrefix(role, prefix)
	if !found {
		return "", false
	}
	if project, found = strings.CutSuffix(project, suffix); !found {
		return "", false
	}
	lane := contracts.LegionNoticeTopicPrefix + project + contracts.ControllerNoticeSuffix
	if named, isLane := ControllerNoticeRole(lane); !isLane || named != role {
		return "", false
	}
	return lane, true
}

// NamesControllerNoticeLane reports whether any of topics is a controller notice lane
// (ControllerNoticeRole). It is the one question a caller asks before reading a controller role's
// claim: that lane is the only private stream subject whose owner ReachesPrivateStreamSubject
// reads the session's roles for, so a topic set naming none needs no claim read
// (store.Registry's controllerLaneRoles).
func NamesControllerNoticeLane(topics []string) bool {
	return slices.ContainsFunc(topics, func(topic string) bool {
		_, lane := ControllerNoticeRole(topic)
		return lane
	})
}

// ReachesPrivateStreamSubject reports whether a topic sessionID registers as an interest reaches a
// private stream subject (privateStreamSubjects) that is not its own: it overlaps one under NATS
// wildcard rules (subjectsOverlap), so another session's inbox, a failed-delivery lane (a session's
// own included), another project's controller notice lane, and wildcards reaching any of them
// (notifications.>, notifications.*.<x>, notifications.envoy.>) count. Two literal subjects are a
// session's own: its agent subject, in either form (contracts.LegacyAgentSubject, and
// contracts.AgentSubject under a project, NoProject or a wildcard over every project, whose old
// form contracts.LegacyTwin reads back), and the controller notice lane of a project whose
// controller role roles names (ControllerNoticeRole), which its holder registers because a session
// receives what its own consumer delivers and nothing else, the lane's core subscription having
// gone with the rest of that receive path. roles is what the session holds, as each controller
// role's own claim record says (store.Registry's controllerLaneRoles, which reads the record of
// every lane's role from the claim bucket rather than the listener's copy of the claims), so a
// session that lost the role loses the lane at its next registration. A session id holding `*` or
// `>` makes a wildcard of its "own" agent subject, which is no session's alone and counts too.
func ReachesPrivateStreamSubject(sessionID, topic string, roles []string) bool {
	if !OverlapsPrivateStreamSubject(topic) {
		return false
	}
	if role, lane := ControllerNoticeRole(topic); lane {
		return !slices.Contains(roles, role)
	}
	own := contracts.LegacyAgentSubject(sessionID)
	twin, _ := contracts.LegacyTwin(topic)
	return (topic != own && twin != own) || strings.ContainsAny(sessionID, "*>")
}

// OverlapsPrivateStreamSubject reports whether topic overlaps a private stream subject
// (privateStreamSubjects) under NATS wildcard rules, whoever's that subject is: the first question
// ReachesPrivateStreamSubject asks, so a topic it answers false for reaches no session's private
// subject, whatever session or roles a caller would weigh it for.
func OverlapsPrivateStreamSubject(topic string) bool {
	tokens := strings.Split(topic, ".")
	for _, private := range privateStreamSubjectTokens {
		if TokensOverlap(tokens, private) {
			return true
		}
	}
	return false
}

// StreamSubjects reports the notification subjects every ordinary consumer filter takes. Role
// lanes, private daemon wakes, the listener's own lanes and store-service records are excluded.
// StreamCarriedSubjects names everything retained by the stream.
func StreamSubjects() []string {
	return slices.Clone(streamSubjects)
}

// StreamCarriedSubjects reports every subject the stream itself carries (streamCarriedSubjects):
// notification subjects, private daemon wakes, the listener's own lanes and store-service records.
// A caller that builds or checks the stream takes it; an ordinary filter takes StreamSubjects.
func StreamCarriedSubjects() []string {
	return slices.Clone(streamCarriedSubjects)
}

// StreamCaptures reports whether the stream retains topic under NATS token rules
// (TokensContain), including the private daemon wake lane's single-token wildcards.
func StreamCaptures(topic string) bool {
	if !validSubject(topic) {
		return false
	}
	tokens := strings.Split(topic, ".")
	return slices.ContainsFunc(streamCarriedSubjectTokens, func(subject []string) bool {
		return TokensContain(subject, tokens)
	})
}

// capturesLiterally matches against topic, read literally, a literal subject, a literal prefix
// followed by `.>` (the prefix and at least one more byte), or a literal prefix followed by `.*`
// (the prefix and one non-empty token), and returns the subject without its trailing wildcard.
func capturesLiterally(subject, topic string) (prefix string, ok bool) {
	if prefix, wildcard := strings.CutSuffix(subject, ">"); wildcard {
		return prefix, len(topic) > len(prefix) && strings.HasPrefix(topic, prefix)
	}
	if prefix, token := strings.CutSuffix(subject, "*"); token {
		rest, found := strings.CutPrefix(topic, prefix)
		return prefix, found && rest != "" && !strings.Contains(rest, ".")
	}
	return subject, topic == subject
}

// subjectsCapture reports whether one of subjects contains topic under NATS token rules.
// Empty tokens and whitespace name no valid subject. Compiled and deployed inventories use
// the same containment rule.
func subjectsCapture(subjects []string, topic string) bool {
	if !validSubject(topic) {
		return false
	}
	tokens := strings.Split(topic, ".")
	return slices.ContainsFunc(subjects, func(subject string) bool {
		return TokensContain(strings.Split(subject, "."), tokens)
	})
}

// readStreamSubjects reads the subjects the deployed stream carries, which may hold subjects this
// build does not compile: the topology a newer build's provisioning applied adds its own.
func readStreamSubjects(js nats.JetStreamContext) ([]string, error) {
	info, err := js.StreamInfo(Stream)
	if err != nil {
		return nil, err
	}
	return info.Config.Subjects, nil
}

// roleLaneSubjects are the role lanes and their exceptions twin. They travel over core NATS and
// the stream must never retain them.
var roleLaneSubjects = []string{
	contracts.RoleTopicPrefix + ">",
	ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">",
}

// RoleLane reports whether topic is a role lane or the exception lane of one (roleLaneSubjects),
// read literally as a published topic is, as subjectsCapture reads it: notifications.role.> is a
// role lane and so is every topic under it. The publish path sends such a topic over core NATS
// (publishPathOf), and a session's consumer filter leaves it out (cmd/listener's
// sessionConsumerFilter), since the stream never stores it and a role message reaches its holder
// as a forward on the holder's agent subject.
func RoleLane(topic string) bool {
	return subjectsCapture(roleLaneSubjects, topic)
}

// subjectsOverlap reports whether some subject matches both patterns. JetStream refuses two such
// subjects in one stream.
func subjectsOverlap(a, b string) bool {
	return TokensOverlap(strings.Split(a, "."), strings.Split(b, "."))
}

// SubjectsOverlap reports whether some subject matches both patterns a and b (subjectsOverlap), for
// a caller outside this package: cmd/listener's reduction test reads it to check that each of its
// rows overlaps as the case says (TestAFilterWhoseTopicsReduceToAnotherSessionsSubjectsLeavesThemOut).
// A caller that weighs each subject against many others splits it once and calls TokensOverlap.
func SubjectsOverlap(a, b string) bool {
	return subjectsOverlap(a, b)
}

// TokensOverlap is subjectsOverlap on two subjects already split into their tokens, for a caller
// that weighs each subject against many others and splits it once: the reduction of a consumer's
// filters here, and natsgrant.ForCallout's weighing of a grant's entries against the stream calls.
func TokensOverlap(aTokens, bTokens []string) bool {
	for index := 0; index < len(aTokens) && index < len(bTokens); index++ {
		aToken, bToken := aTokens[index], bTokens[index]
		if aToken == ">" || bToken == ">" {
			return true
		}
		if aToken != "*" && bToken != "*" && aToken != bToken {
			return false
		}
	}
	return len(aTokens) == len(bTokens)
}

// MetadataGeneration is the generation metadata holds under key, as a stream or a durable consumer
// carries it: 0 when it holds none, as one a build before generations last set does, or holds one
// that is not a number.
func MetadataGeneration(metadata map[string]string, key string) int {
	generation, err := strconv.Atoi(metadata[key])
	if err != nil {
		return 0
	}
	return generation
}

// OwnMetadata is a copy of deployed without the keys nats-server sets itself (the `_nats.` prefix),
// which the server sets again on every create and update, with room for extra more keys. The copy
// is never nil, so a caller can add keys to it.
func OwnMetadata(deployed map[string]string, extra int) map[string]string {
	metadata := make(map[string]string, len(deployed)+extra)
	for key, value := range deployed {
		if !strings.HasPrefix(key, topology.ServerMetadataPrefix) {
			metadata[key] = value
		}
	}
	return metadata
}

// unanswered reports whether err is a JetStream request that drew no answer, rather than the
// server's refusal: its wait ran out (nats.ErrTimeout, context.DeadlineExceeded), or it was lost
// with its connection (ErrRequestLostWithConnection).
func unanswered(err error) bool {
	return errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRequestLostWithConnection)
}
