package bus

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const Stream = consumernames.NotificationStream

// StreamIDMetadataKey is the stream configuration's metadata key holding the stream's identity:
// set once, when the stream is created or when a start first finds it without one, and never
// changed after. It lives in the configuration, so a backup and restore, a reconcile and a leader
// election all keep it. The stream's Created time is no identity: a restore changes it, and after
// a clustered restore the servers can report different Created times (per nats-server's clustered
// restore code), so it can change again at a later leader election. Every relay frame carries the
// key's value in its Envoy-Stream-Id header (RelayFrameHeader), so a session can tell a cursor
// of its own apart from one belonging to a stream that was restored. It is the library's
// key (consumernames.StreamIdentityMetadataKey), so a last floor every family records is read
// against the one identity.
const StreamIDMetadataKey = consumernames.StreamIdentityMetadataKey

// The JetStream KV buckets Envoy's stores keep, each named for what it holds.
const (
	// InterestBucket holds each session's interests, the topics it subscribes to, keyed by session
	// id (internal/store). A stopped row keeps its topics for the next registration, but
	// names no listener and does not route delivery.
	InterestBucket = "envoy_interests"
	// RoleClaimBucket holds each role lane's claim, its holder session, keyed by role
	// (internal/store).
	RoleClaimBucket = "envoy_roles"
	// SessionBucket holds each live session's registration, keyed by session id
	// (internal/session).
	SessionBucket = "envoy_sessions"
	// KnownSessionBucket holds one record per session that registered in the last 30 days, keyed
	// by session id (internal/session). A record says the session was known in the last 30 days,
	// never that it is registered now: it outlives the session entry (SessionBucket), so a send
	// to a stopped session is queued rather than refused and a publish counts that session as a
	// recipient. A stopped interest row (InterestBucket) is kept for the same retention interval
	// and names no listener. The code that needs a live session or a role holder therefore never
	// reads the known-session record: role resolution (roleHolderSessions.Holder in
	// cmd/listener/role_holder.go) and the reapers each ask the session store, whose records
	// end when the session is gone.
	KnownSessionBucket = "envoy_known_sessions"
	// CIStateBucket holds the CI state of each commit of a pull request (internal/cistore). Its
	// name is the CI evidence contract's (cievidence.BucketName), which Dispatch's senders of a
	// read request open it by.
	CIStateBucket = cievidence.BucketName
	// MergeStateBucket holds the merge-state reads owed to pull requests with a subscribed session
	// (internal/mergestate); its records must outlive the expiring CI observations.
	MergeStateBucket = topology.MergeStateBucket
	// LegionAgentBucket holds the Legion agent registry: each Legion session the daemon ran, under
	// session.<id>, and the same entry under its issue (issue.<ISSUE>.<id>) and its role token
	// (role.<role_token>.<id>), never deleted (internal/legionagents).
	LegionAgentBucket = "legion_agents"
	// DPoPProofBucket holds one record per RFC 9449 proof a listener has already spent, keyed by
	// the proof's 'jti' and target URI, so a captured proof presented a second time inside its
	// acceptance window is refused by whichever listener of a deployment receives it
	// (cmd/listener/brokerauth.go). Its records are the only ones Envoy keeps on a bucket TTL
	// alone: nothing but a create of the same key reads a record back, and a key that has outlived
	// the window its proof could be presented in says nothing, so each key expires rather than being
	// deleted, except the record an edge listener deletes to give a proof back after a 503 it
	// answered before serving anything (proofSpend.release in cmd/listener).
	DPoPProofBucket = "envoy_dpop_proofs"
	// WebhookRedeliveryBucket holds the cursor and records of Dispatch's sweep of the GitHub App
	// webhook's failed deliveries (internal/dispatch/redeliver).
	WebhookRedeliveryBucket = topology.WebhookRedeliveryBucket
	// ListenerStateBucket holds the state every listener pod of a machine shares: the machine's
	// delivery lease (ListenerLeaseKey, cmd/listener), the clean-hand-back marks of its stopping
	// pods (ListenerHandBackPrefix), the standby marks of its pods that delivered without a lease
	// (ListenerStandbyPrefix), its delivery ledger (ListenerLedgerPrefix, internal/dedupe) and the
	// failed renewals of role claims each pod recorded (ListenerRenewalFailurePrefix), which every
	// pod of the machine reads. The listener keeps its keys 20 minutes past their last write
	// (topology.ListenerStateMaxAge). Like LastSeenBucket it is in no ListenerBuckets list: its
	// grant is narrower than KVWrite (natsgrant.ListenerState). The topology table owns its name
	// and declares the same retention policy.
	ListenerStateBucket = topology.ListenerStateBucket
	// LastSeenBucket holds every session's last-seen record (LastSeenPrefix, internal/session),
	// the answer every listener pod that has opened it gives for a lapsed session's last_seen (an
	// edge listener, and a pod that has not opened it yet, answer from their own process). It
	// is a bucket of its own because its records must outlive the session's last-seen window, 4
	// hours at the default session settings, and the lease records beside them must not: a record
	// must stay for that window and the interest reaper's allowance (cmd/listener's lastSeenAge),
	// and ListenerStateBucket's for 20 minutes. No listener makes the bucket or changes its age:
	// the listener only opens it, keeps last-seen times in its own process until the bucket is
	// there, and logs a WARN when the bucket keeps a record for less than lastSeenAge. Like
	// ListenerStateBucket it is in no ListenerBuckets list: its grant is narrower than KVWrite
	// (natsgrant.LastSeen), and the keeper keeps it only once the listener has opened it.
	LastSeenBucket = "envoy_last_seen"
	// RefusalsBucket holds refusal history by machine. It is outside ListenerBuckets because
	// its grant permits only the machine's own record subjects.
	RefusalsBucket = "envoy_refusals"
	// ConsumerRepairsBucket is for the claims under which a listener repairs a session consumer
	// past the stream's end in the fixed naming mode: one key per repair, under the session's id,
	// so two listeners that each find the consumer past the end do not both delete it. It is
	// created only, never updated, with a fixed age of one hour, one value per key and the
	// notification stream's copies. No listener of this build opens it yet. Like ListenerStateBucket
	// it is in no ListenerBuckets list: no listener copies, watches or keeps it, and its grant is
	// narrower than KVWrite (natsgrant.ConsumerRepairs).
	ConsumerRepairsBucket = "envoy_consumer_repairs"
	// PrivateProjectsBucket holds one key for each Dispatch project that is private or turns
	// private, the project's key, beside the writer's completion marker (PrivateProjectsSyncedKey).
	// Each project key's value is the revision and the state of the switch it stands for in
	// Dispatch's database, which only Dispatch reads: a listener reads the keys alone, to hold each
	// session to the projects its token names. A key leaves only when a person makes its project
	// public or cancels its switch, never because the database does not call the project private.
	// An entry that Dispatch did not write (ForeignEntry) counts as private at a listener until
	// Dispatch's next pass, which puts what the database says in its place.
	// The topology provisioner creates the bucket and Dispatch alone writes its keys. It is not a
	// copied bucket (CopiedBuckets) and no static listener grant reaches it (ListenerBuckets). The
	// auth service grants its calls to Dispatch and the listeners. Before a listener first sees a
	// synced listing, a missing or unsynced bucket is absent; thereafter either is a failed read.
	PrivateProjectsBucket = topology.PrivateProjectsBucket
	// RoleLeasesBucket holds the role service's leases, each role's holder and epoch,
	// RoleSuccessionBucket its succession records, and RoleGroupsBucket the two records under
	// RoleGroupKeys, of which RoleGroupsCopyBucket holds a second copy. Only the role service opens
	// them; the account layout places the first two each in an account of its own (natslayout).
	RoleLeasesBucket     = topology.RoleLeasesBucket
	RoleSuccessionBucket = topology.RoleSuccessionBucket
	RoleGroupsBucket     = topology.RoleGroupsBucket
	RoleGroupsCopyBucket = topology.RoleGroupsCopyBucket
	// RoleOutcomesBucket holds what became of each message to a role, under the id of its copy.
	RoleOutcomesBucket = topology.RoleOutcomesBucket
)

// The three keys of RoleLeasesBucket that only the held operator writes, each under a hold: the
// keys of the groups whose dropped leases were rebuilt, the hold's barrier key, and the record that
// the accounts moved. Every other grant natsgrant builds denies each one its publish allow
// overlaps (natsgrant.WithRoleLeaseKeyDeny). The barrier key is the literal key of this bucket
// alone; a barrier key of another bucket is no role-lease key.
const (
	RoleLeaseDroppedRebuiltKeys = "$KV." + RoleLeasesBucket + ".dropped.rebuilt.>"
	RoleLeaseHoldBarrierKey     = "$KV." + RoleLeasesBucket + ".hold.barrier"
	RoleLeaseAccountsMovedKey   = "$KV." + RoleLeasesBucket + ".accounts.moved"
)

// The keys in RoleGroupsBucket and RoleGroupsCopyBucket of the two records that say who serves a role,
// the listener or the role service (internal/roles, Group). RoleGroupKeys is the subject filter of
// both. Each record can lie in both buckets, so that the loss of one of them stops no role, and
// roles.JoinGroup says which of the two counts. Nobody serves a group whose record is missing in both.
// Without RoleGroupSmall no role at all is served, since only its list says which group a role is in.
const (
	RoleGroupSmall = "group.small"
	RoleGroupRest  = "group.rest"
	RoleGroupKeys  = "group.*"
)

// ListenerBuckets reports the KV buckets envoy-listener opens, in the order its NATS grant lists
// them: the interest and role-claim buckets (internal/store), the session registry and the
// known-session store (internal/session), the Legion agent registry (internal/legionagents), the
// CI state bucket, which only a listener with the GitHub webhook route opens (internal/cistore),
// the merge-state bucket, which that listener opens too and Dispatch's merge-state reader writes
// (internal/mergestate), and the spent-proof bucket, which every listener opens at its start so an
// edge listener, whose grant creates no bucket, finds it (cmd/listener/brokerauth.go). The
// listener's keeper raises each of them (WithKeptBuckets), and envoy-infra grants the listener and
// the host each one's calls (packages/envoy/infra/core/permissions.go), so a bucket named here is
// both kept and granted.
// A bucket named here is granted to the host and Dispatch users too; the note on that file's
// ListenerBuckets loop (listenerGrant) says where what that widens is written down.
// Each call returns a fresh slice, so no caller changes another's list.
func ListenerBuckets() []string {
	return []string{InterestBucket, RoleClaimBucket, SessionBucket, KnownSessionBucket, LegionAgentBucket, CIStateBucket, MergeStateBucket, DPoPProofBucket}
}

// CopiedBuckets lists the watcher-fed buckets that the operator provisions. It includes the
// interest and role-claim buckets (internal/store), the session registry and the known-session
// store (internal/session), and the CI state bucket (internal/cistore). No program of a
// deployment creates one (EnsureKeyValue): a write one of them acknowledged
// is lost when it is deleted and created again, and its writer was told it landed, so the operator
// alone creates them, with `envoy-infra buckets create`, while writers run, since that creates
// only a bucket the server reports missing (CreateMissingCopiedBucket), which loses nothing to a
// create. `recreate`, which would delete a bucket, refuses until a `recreate` that runs inside
// the writer hold, `envoy-infra hold`, replaces the refusal. Each call returns a fresh slice.
func CopiedBuckets() []string {
	return []string{InterestBucket, RoleClaimBucket, SessionBucket, KnownSessionBucket, CIStateBucket}
}

// The ages the copied buckets are created with: the session registry's record lifetime, which
// ENVOY_SESSION_MAX_AGE changes on a running bucket (session.BucketMaxAge: session.GoneHorizon, an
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
// machine registered it: a role claim (RoleClaimBucket, one bucket for the whole fleet) names its
// holder session and no machine, so GET /v1/roles/<role> on any listener answers a lapsed
// holder's last_seen out of that session's record whichever machine the holder registered
// through. A key scoped to the writing machine would leave every such read with no record to find.
const LastSeenPrefix = "seen."

// LastSeenKey is sessionID's last-seen record's key in LastSeenBucket: LastSeenPrefix and the
// session's token (SessionKeyToken).
func LastSeenKey(sessionID string) string {
	return LastSeenPrefix + SessionKeyToken(sessionID)
}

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

// RefusalPrefix starts a refusal record key with the listener's durable encoded as one token.
func RefusalPrefix(durable string) string {
	return "refusal." + listenerStateToken(durable) + "."
}

// ListenerHandBackPrefix begins each clean-hand-back mark in ListenerStateBucket of the listeners
// that bind durable (ListenerDurable): a pod that stopped gracefully writes
// `handback.<durable>.<revision>` to vouch for the lease record it released at that revision, and
// the pod that takes that record reads the mark before it shortens its settle hold
// (cmd/listener, lease.MarkHandBack and lease.HandBackMarked). The listener's grant writes its own
// machine's marks and no other's, and the bucket's MaxAge removes a mark nobody reads. A mark is
// keyed by the revision it vouches for, not by the machine alone, so a stopping pod writes
// nothing about the lease record once another pod has taken it. durable is spelled in the key as
// listenerStateToken spells it.
func ListenerHandBackPrefix(durable string) string {
	return "handback." + listenerStateToken(durable) + "."
}

// ListenerStandbyPrefix begins each standby mark in ListenerStateBucket of the listeners that bind
// durable (ListenerDurable): a pod that delivered without a lease and stands by once its join reads
// another pod holding the lease writes `standby.<durable>.<holder boot>`, the boot that record
// names, and that holder's relays, which may have started beside this pod's binding, wait for the
// mark before they restart a session's consumer (cmd/listener, lease.MarkStandby and
// lease.StandbyMarked). The listener's grant writes its own machine's marks and no other's, and
// the bucket's MaxAge removes a mark nobody reads. durable is spelled in the key as
// listenerStateToken spells it.
func ListenerStandbyPrefix(durable string) string {
	return "standby." + listenerStateToken(durable) + "."
}

// ListenerRenewalFailurePrefix begins each record in ListenerStateBucket of a failed renewal of a
// role's claim that a listener binding durable (ListenerDurable) recorded: the key
// `renewal.<durable>.<digest>` holds the last failure written of one role's claim for one session
// (store.Registry's shared record of renewal failures), the digest the 32 hex digits
// store.RenewalFailureDigest makes of the role and the session id, so a role or session id of any
// spelling is one key token. Every pod of the machine writes these records and reads them, so the
// grant guard of POST /v1/roles/set answers alike on each. By a key write, the listener's grant
// (natsgrant.ListenerState) allows a write of its own machine's records and of no other machine's.
// durable is spelled in the key as listenerStateToken spells it.
func ListenerRenewalFailurePrefix(durable string) string {
	return "renewal." + listenerStateToken(durable) + "."
}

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

var plainSessionID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// SessionKeyToken is the session's token in a delivery ledger key of ListenerStateBucket
// (ListenerLedgerPrefix, internal/dedupe) and in a last-seen key of LastSeenBucket (LastSeenKey):
// the id itself when plainSessionID holds, so an operator reading the bucket sees whose record it
// is, else "=" and id.Keyed of the id, since an id can hold a character a KV key refuses (a dot
// splits a token, `:` leaves nats.go's key alphabet) or run past the key bound. A plain id holds
// no "=", so the two forms never meet.
func SessionKeyToken(sessionID string) string {
	if plainSessionID.MatchString(sessionID) {
		return sessionID
	}
	return "=" + id.Keyed(sessionID)
}

// NotificationTopicPrefix begins every notification topic: the subjects the stream carries, the
// role lanes and the exception lanes.
const NotificationTopicPrefix = "notifications."

// ExceptionTopicPrefix begins a delivery's exception lane: a failed or refused delivery is reported
// on ExceptionTopicPrefix followed by its original topic.
const ExceptionTopicPrefix = NotificationTopicPrefix + "envoy.exceptions."

// DeliveryExceptionDedupePrefix begins the dedupe key of a delivery exception the listener
// publishes on an ExceptionTopicPrefix topic: the key is this prefix and the exception's id.
const DeliveryExceptionDedupePrefix = "envoy.exception."

// DispatchTopicPrefix begins Dispatch's lane: every topic Dispatch publishes an issue's, a
// document's or a project's events on, the Legion records of a run of an issue, and its own
// announcements. Only Dispatch's NATS user may publish directly under it, and the listener beside
// Dispatch the copies for one session that Dispatch's sends ask of it, since the Legion daemon
// trusts an event there as Dispatch's (packages/envoy/natsgrant: listenerGrant's publish deny, which
// a hub's users and the auth service's answers both carry, and DispatchListener). A session on a
// host user it shares with the host's listener can still have a message stored under it, by a stream
// update that adds a subject transform, until the host's sessions connect through the auth service.
const DispatchTopicPrefix = NotificationTopicPrefix + "dispatch."

// The writer hold's stream barriers: the message the held operator stores in the notification
// stream and the one it stores in the mailbox stream, each to mark where the hold began. Only the
// held operator publishes them (natsgrant's operatorHeldRows). Every grant built on the listener
// grant denies both: Dispatch's through natsgrant.FamilyDeny, each other one from listenerGrant.
// Each stream of role mail has a barrier of its own (topology.RoleMailStream.HoldBarrier).
const (
	NotificationsHoldBarrier = NotificationTopicPrefix + "envoy.hold.barrier"
	MailboxHoldBarrier       = NotificationTopicPrefix + "envoy.mailbox.hold.barrier"
)

// The protected families of fan-out in the notification stream, each written by fan-out alone: its
// own lane and its authority records.
const (
	FanoutTopicPrefix    = NotificationTopicPrefix + "envoy.fanout."
	AuthorityTopicPrefix = NotificationTopicPrefix + "envoy.authority."
)

// RoleNoticeSubjects are the notices with which the role service tells a session that its message to
// a role ended unread: one token for the role's project and one for the session.
const RoleNoticeSubjects = NotificationTopicPrefix + "envoy.notice.*.*"

// CatchupSessionSubjects are catch-up's subjects of every session, envoy.catchup.v1.<verb>.session.<session
// id>.<context id>, which no client but a session's own native user publishes on, and that one only for its
// own session.
const CatchupSessionSubjects = native.CatchupPrefix + "*.session.>"

// CatchupCensusSubject is catch-up's census subject, which stays in the account it is published
// in: no import or export of the account layout carries it.
const CatchupCensusSubject = "envoy.catchup.census"

// FanoutCheckpointKeyPrefix begins the key of each checkpoint in fan-out's state bucket, and
// FanoutReadinessKey is the key fan-out writes its readiness at in the same bucket.
const (
	FanoutCheckpointKeyPrefix = "checkpoint."
	FanoutReadinessKey        = "readiness"
)

// LegionWakeTopic is the shared topic the listener reports a wake of a released Legion issue pod
// on: a message published to a role topic with no live holder, a message sent to the agent
// subject of a session that is gone, a message published on a topic a gone session follows, and
// the listener's own `listener_ready`. A report of a known project goes on that project's wake
// subject too, notifications.legion.<token>.wake (contracts.LegionWakeSubject), except from a
// listener under ENVOY_LISTENER_ROLE=host, which stores the shared copy alone. Each is a leaf
// under notifications.legion.>, which the stream already carries, so it is retained with no stream
// change and no new grant. Only the listener sees these, and it does not know which daemon owns a
// session: every Legion daemon consumes the topic on a durable of its own and acts only on a
// released claim of its own project. The listener's publish route refuses each wake subject to its
// callers (IsLegionWakeSubject).
const LegionWakeTopic = NotificationTopicPrefix + "legion.wake"

// IsLegionWakeSubject reports whether topic is a wake subject: LegionWakeTopic, a project's,
// notifications.legion.<token>.wake, or a private project's, private.<token>. before LegionWakeTopic
// (PrivateLegionWakeSubjects). The token is exactly one, which is not empty, whatever the token,
// a wildcard included: a message stored on notifications.legion.*.wake reaches each consumer that
// filters that place with a wildcard, as a daemon reading every project's wakes would. A Legion
// daemon acts on a report it reads on any of them, waking the pod it names, so the listener's publish
// route refuses each to every caller. A topic with a token after the wake
// (notifications.legion.wake.more) is another subject.
func IsLegionWakeSubject(topic string) bool {
	if rest, private := strings.CutPrefix(topic, contracts.PrivatePrefix); private {
		token, wrapped, _ := strings.Cut(rest, ".")
		return token != "" && wrapped == LegionWakeTopic
	}
	if topic == LegionWakeTopic {
		return true
	}
	rest, legion := strings.CutPrefix(topic, contracts.LegionNoticeTopicPrefix)
	token, wake := strings.CutSuffix(rest, ".wake")
	return legion && wake && token != "" && !strings.Contains(token, ".")
}

// PrivateLegionWakeSubjects are the private wake lane's subjects: every private project's own form
// of LegionWakeTopic (contracts.PrivateSubject), which that project's daemon reads. The role service
// and fan-out publish there, each from its own account of the account layout (natslayout).
func PrivateLegionWakeSubjects() string {
	return contracts.PrivateSubject("*", LegionWakeTopic)
}

// LegionReportSubject is where the listener stores a Legion project's role message reports,
// notifications.legion.<project>.reports. For a role message sent under the daemon's own session
// with Keep.Receipts, the listener stores take receipts and dead letters there. For a kept anonymous
// message with a reserved outbox key and a proved daemon of the role's project, the first live
// forward owes one take receipt there. An onward anonymous takeover owes none. Other dead letters
// addressed to a sender stay on its agent subject. The report subject is a leaf under
// notifications.legion.>, which the stream already carries. A shared listener's grant publishes
// every project's report subject. An edge listener's grant publishes the report subjects of the
// projects it serves (natsgrant.Edge). No session's grant publishes any (natsgrant.Session).
// A host user its sessions share can also publish reports, as it can publish wakes. The listener's
// publish route refuses report subjects to every caller (IsLegionReportSubject).
func LegionReportSubject(project string) string {
	return contracts.LegionNoticeTopicPrefix + project + ".reports"
}

// IsLegionReportSubject reports whether topic is a project's report subject,
// notifications.legion.<token>.reports for exactly one token, which is not empty, whatever the
// token, a wildcard included, as IsLegionWakeSubject reads the wake subjects: the listener's
// publish route refuses each to every caller, so no caller of the route stores a report there.
func IsLegionReportSubject(topic string) bool {
	rest, legion := strings.CutPrefix(topic, contracts.LegionNoticeTopicPrefix)
	token, report := strings.CutSuffix(rest, ".reports")
	return legion && report && token != "" && !strings.Contains(token, ".")
}

// DispatchDeliveryDurable is the stream's durable consumer Dispatch's delivery intake binds, over
// every GitHub notification (internal/dispatch/delivery).
const DispatchDeliveryDurable = consumernames.DispatchDeliveryDurable

// DispatchPullRequestDurable preserves the shared delivery durable's position when the
// worker can record pull request events but cannot read GitHub.
const DispatchPullRequestDurable = "delivery-pull-requests"

// DispatchJobDurable is the stream's durable consumer that an older Dispatch build binds, over a
// deploy run's job events. This build binds it nowhere, and its delivery reconcile deletes it once
// no process holds it.
const DispatchJobDurable = consumernames.DispatchJobDurable

// DispatchLegionStateDurable is the stream's durable consumer Dispatch's Legion state intake binds,
// over every Legion daemon's state lane, notifications.legion.*.state
// (internal/dispatch/legion, intake.go).
const DispatchLegionStateDurable = "legion-state-events"

// DispatchMergeBotRunnerDurable is the stream's durable consumer of a merge bot runner's run events.
// This build binds it nowhere; Dispatch's grant and its reserved durables name it (package natsgrant).
const DispatchMergeBotRunnerDurable = "merge-bot-runner-events"

// ClickHouseDurable is the stream's durable pull consumer the event store's reader, Redpanda
// Connect, reads (natsgrant.ClickHouse), over the subjects whose owners publish their own facts
// (ClickHouseDurableConfig). The reader binds only a durable that exists, and its grant creates
// none, so the listener whose user holds the session consumers' calls creates it at its start when
// it is absent (EnsureClickHouseDurable), and never updates it.
const ClickHouseDurable = "clickhouse-notifications"

// ListenerDurable is the fixed durable consumer name of the listener of machine machineID.
func ListenerDurable(machineID string) string {
	return listenerName("listener-", machineID)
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

const listenerNameRefused = " \t\r\n\f.*>\\/"

const machineIDEscape = '%'

const maxConsumerNameBytes = 255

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

// CheckListenerMachineID refuses a machine id whose listener names collide with another id's or a reserved durable, or whose fixed durable exceeds NATS's 255-byte consumer-name limit.
func CheckListenerMachineID(machineID string) error {
	durable := ListenerDurable(machineID)
	if err := checkMachineIDNames(machineID, durable); err != nil {
		return err
	}
	if n := len(durable); n > maxConsumerNameBytes {
		return fmt.Errorf("makes the durable name listener-<id> %d bytes long, over NATS's %d-byte limit for a consumer name", n, maxConsumerNameBytes)
	}
	return nil
}

func checkMachineIDNames(machineID, durable string) error {
	if strings.ContainsRune(machineID, machineIDEscape) {
		return fmt.Errorf("holds %q, which starts an escape in the listener's NATS names, so another machine id can give the same names", machineIDEscape)
	}
	if durable == ListenerCIRepairsDurable {
		return fmt.Errorf("makes the durable name %s, which the CI repair reader owns", ListenerCIRepairsDurable)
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
// from a plain NATS subscription of its own (packages/envoy/ARCHITECTURE.md, "Invariants").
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

// The replies a session sends on a relay frame's reply subject, each exactly one ASCII word: the
// listener's session relay reads them (cmd/listener's sessionRelays.onReply), and every session
// client and stand-in answers with them. Beside them a session may send two replies that are no
// word, a refusal's class and a refusal summary (cmd/listener's parseRelayRefusedClass and
// parseRelayRefusalSummary); the relay socket passes on no other body.
const (
	// RelayReplyReceived: the frame decoded, before any host work. The receipt.
	RelayReplyReceived = "received"
	// RelayReplyProgress: the frame is held unwritten; its ack wait starts again.
	RelayReplyProgress = "progress"
	// RelayReplyDone: the frame is written (or skipped); the message is acked. Also a receipt.
	RelayReplyDone = "done"
	// RelayReplyNak: the session cannot take the frame; the server delivers it again after the
	// delay the message's own delivery count earns (cmd/listener's relayNakDelayFor).
	RelayReplyNak = "nak"
)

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
// service gives it (natsgrant.Session or natsgrant.NativeSession), publishes SessionReplies in place of every _INBOX.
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
// admits nothing extra. Both builders of a session's grant check it first: natsgrant.Session calls
// natsgrant.SessionToken before it calls SessionReplies, and natsgrant.NativeSession has
// natsgrant.RoleSession refuse it. The NATS auth service refuses such an id as bad_session_id
// (natscallout's decideSession).
func SessionReplies(sessionID string) string {
	return nats.InboxPrefix + "*." + sessionID + ".>"
}

// ConnectionProbeHeader is the one header the listener's connection probe carries on a session's
// relay subject (DeliverSubject), with the value "1", and no body: a core request whose answer, or
// a second of silence, says something still subscribes the subject, and whose no-responders says
// nothing does (cmd/listener/connection_probe.go). It is not a relay frame header (Envoy-Subject
// and the rest, RelayFrameHeader): the probe carries none of those, since a message on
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
// deliver them and the drain cursors over them (cmd/listener/role_keep.go), the expiry notices
// Dispatch's outbox reads (KeptExpiredSubjectPrefix), and the stored notices to each project's
// daemon (KeptDaemonPrefix). No session may register a topic under it
// (ReachesPrivateStreamSubject), and no consumer of the notification stream that this package's
// filters build delivers one: the stream carries the prefix (streamCarriedSubjects) where no filter
// built from the stream's subjects does (StreamSubjects), and the listener's durable, whose filter
// takes every subject the stream stores, acknowledges a record under it undelivered
// (cmd/listener's jetStreamDeliveryHandler). A reader of one of its notice families reads that family
// from the stream itself.
const KeptTopicPrefix = NotificationTopicPrefix + "envoy.kept."

// UnseenSessionSubject is the kept lane's subject for a copy of a message to a session that the
// message's writer may not see. On the session's own subject the copy would reach the session or wake it. No
// reader of the kept lane takes this subject, since it names no role's lane, cursor or expiry
// notice, and the stream still answers a second copy under one message id as a duplicate.
const UnseenSessionSubject = KeptTopicPrefix + "unseen"

// KeptFilter names the whole kept lane, including role copies, cursors and notices.
func KeptFilter() string {
	return KeptTopicPrefix + ">"
}

// KeptRoleSubjectPrefix begins every role's default kept lane (KeptRoleSubject). The kept-role
// sweep reads the role back from each default copy's subject after this prefix
// (ParseKeptRoleSubject).
const KeptRoleSubjectPrefix = KeptTopicPrefix + "role."

// KeptRoleSubject is the default kept lane of role: the role messages the listener could not
// deliver, each held until the role is claimed and then forwarded to the new holder.
// The role name is written into the segment as contracts.RoleTopicPrefix writes it,
// unsanitized, so a role's kept subject follows from its role topic.
func KeptRoleSubject(role string) string {
	return contracts.KeptRoleSubject(role)
}

// KeptCursorPrefix begins every default kept lane's drain cursor (KeptRoleCursorSubject).
const KeptCursorPrefix = KeptTopicPrefix + "cursor."

// KeptRoleCursorSubject is the drain cursor of role's default kept lane: how far the listener
// has read it, so a kept message already forwarded is not forwarded again.
// The role name is written into the segment as contracts.RoleTopicPrefix writes it,
// unsanitized, so a role's cursor subject follows from its role topic.
func KeptRoleCursorSubject(role string) string {
	return KeptCursorPrefix + role
}

// KeptRoleForPrefix begins the keep-time lanes and their cursors. The notification stream already
// carries them through notifications.envoy.kept.> (listenerOwnStreamLanes), which no filter built
// from the stream's subjects takes and whose records the listener's durable acknowledges
// undelivered. An earlier listener walks only the default role lanes and ends none of these copies.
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

// KeptDaemonPrefix begins the stored notices to each project's daemon (KeptDaemonSubject). Only the
// role service's storage identity writes them, never a listener. It lies under KeptTopicPrefix, so
// the stream carries it as one of the listener's own lanes (listenerOwnStreamLanes): no consumer
// filter this package computes takes it, no session may register an interest reaching it, the
// publish route refuses a topic under it, and the kept-role sweep, which reads the whole kept
// prefix, passes over it: ParseKeptRoleSubject names no role copy in it. The daemon of project <P>
// reads its own notices through a durable consumer it creates on the stream itself, filtered to
// KeptDaemonPrefix + <P> + ".>", which no other project's notice matches.
const KeptDaemonPrefix = KeptTopicPrefix + "daemon."

// KeptDaemonSubject is the subject of a stored notice to project's daemon about a message for
// role: notifications.envoy.kept.daemon.<project>.<role>. project is the project's key, the token
// a reader takes the project from (contracts.SubjectProject), never read from role; role keeps
// its spelling, as KeptRoleSubject writes it.
func KeptDaemonSubject(project, role string) string {
	return KeptDaemonPrefix + project + "." + role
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

const streamDuplicateWindow = contracts.DeliveryDuplicateWindow

var streamSubjects = []string{
	"notifications.agent.>",
	DispatchTopicPrefix + ">",
	"notifications.github.>",
	"notifications.slack.>",
	"notifications.legion.>",
	PrivateLegionWakeSubjects(),
	"notifications.ghostwispr.>",
	"notifications.whatsapp.>",
	"notifications.team.>",
	ExceptionTopicPrefix + contracts.AgentTopicPrefix + ">",
	ExceptionTopicPrefix + "notifications.team.>",
}

var listenerOwnStreamLanes = []string{
	KeptTopicPrefix + ">",
	SessionResumeSubjectPrefix + ">",
	TakeoverSubjectPrefix + ">",
	DirectSendReceiptPrefix + ">",
}

var streamFilterLanes = []string{native.BrokerWakePrefix + ">", native.NoticePrefix + ">"}

type programReach uint8

const (
	rootProtected programReach = iota + 1
	rootOpen
)

var streamRootReach = map[string]programReach{
	"notifications.agent.>":                                 rootProtected,
	DispatchTopicPrefix + ">":                               rootProtected,
	"notifications.github.>":                                rootProtected,
	"notifications.slack.>":                                 rootProtected,
	"notifications.legion.>":                                rootProtected,
	PrivateLegionWakeSubjects():                             rootProtected,
	"notifications.ghostwispr.>":                            rootOpen,
	"notifications.whatsapp.>":                              rootOpen,
	"notifications.team.>":                                  rootOpen,
	ExceptionTopicPrefix + contracts.AgentTopicPrefix + ">": rootProtected,
	ExceptionTopicPrefix + "notifications.team.>":           rootProtected,
	KeptTopicPrefix + ">":                                   rootProtected,
	SessionResumeSubjectPrefix + ">":                        rootProtected,
	TakeoverSubjectPrefix + ">":                             rootProtected,
	DirectSendReceiptPrefix + ">":                           rootProtected,
	contracts.GithubRateTopicPrefix + ">":                   rootProtected,
	native.BrokerWakePrefix + ">":                           rootProtected,
	native.NoticePrefix + ">":                               rootProtected,
}

// OpenToPrograms reports whether a program outside Envoy may read topic, which can be a pattern, with a
// consumer of its own on the stream. NATS checks no denial when a consumer hands out stored messages, so
// topic has to lie whole in one root that is marked as open, and a root without a mark is closed.
func OpenToPrograms(topic string) bool {
	for root, reach := range streamRootReach {
		if reach == rootOpen && SubjectContains(root, topic) {
			return true
		}
	}
	return false
}

// RefusedMessageEndSubjectPrefix precedes the session token of a refused-message end event.
const RefusedMessageEndSubjectPrefix = NotificationTopicPrefix + "envoy.refused_message_end."

// ListenerOwnLanes reports the lanes the stream carries for the listener itself
// (listenerOwnStreamLanes), each as the prefix every topic of that lane begins with
// (`notifications.envoy.kept.`) rather than the `>` pattern the stream carries it as. That is the
// shape a caller builds a topic of one with. A caller judging one topic asks ListenerOwnLaneOf
// instead, which reads the same list.
func ListenerOwnLanes() []string {
	return lanePrefixes(listenerOwnStreamLanes)
}

// ListenerOwnLaneOf is the lane of the listener's own that topic lies under, spelled as
// ListenerOwnLanes spells it, and "" for a topic under none. It is the one test a caller makes
// of such a topic, so a lane added to listenerOwnStreamLanes is covered wherever the question is
// asked, and no caller lists a lane of its own.
func ListenerOwnLaneOf(topic string) string {
	for _, lane := range listenerOwnStreamLanes {
		if SubjectContains(lane, topic) {
			return listenerOwnLanePrefix(lane)
		}
	}
	return ""
}

func lanePrefixes(lanes []string) []string {
	prefixes := make([]string, len(lanes))
	for i, lane := range lanes {
		prefixes[i] = listenerOwnLanePrefix(lane)
	}
	return prefixes
}

func listenerOwnLanePrefix(lane string) string {
	return strings.TrimSuffix(lane, ">")
}

var readerOwnStreamLanes = []string{contracts.GithubRateTopicPrefix + ">"}

// IsReaderOwnLane reports whether a subject belongs to a reader outside the listener.
func IsReaderOwnLane(subject string) bool {
	return slices.ContainsFunc(readerOwnStreamLanes, func(lane string) bool {
		return SubjectContains(lane, subject)
	})
}

var streamCarriedSubjects = slices.Concat(streamSubjects, listenerOwnStreamLanes, readerOwnStreamLanes)

var privateStreamSubjects = []string{
	contracts.AgentTopicPrefix + ">",
	contracts.LegionNoticeTopicPrefix + ">",
	ExceptionTopicPrefix + contracts.AgentTopicPrefix + ">",
	ExceptionTopicPrefix + "notifications.team.>",
	KeptTopicPrefix + ">",
	SessionResumeSubjectPrefix + ">",
	TakeoverSubjectPrefix + ">",
	DirectSendReceiptPrefix + ">",
	native.SessionListPrefix + ">",
	native.DeadLetterPrefix + ">",
}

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

// IsTaskSubagentAgentTopic includes malformed aliases so they cannot fall back to ordinary agent subjects.
func IsTaskSubagentAgentTopic(topic string) bool {
	rest, ok := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
	if !ok {
		return false
	}
	_, target, _ := strings.Cut(rest, ".")
	return strings.HasPrefix(rest, contracts.TaskSubagentPrefix) || strings.HasPrefix(target, contracts.TaskSubagentPrefix)
}

// ReachesPrivateStreamSubject reports whether a topic sessionID registers as an interest reaches a
// private stream subject (privateStreamSubjects) that is not its own: it overlaps one under NATS
// wildcard rules (subjectsOverlap), so another session's inbox, a failed-delivery lane, a list
// (native.SessionListPrefix) and the record of a refused message (native.DeadLetterPrefix), a
// session's own included, another project's controller notice lane, and
// wildcards reaching any of them (notifications.>, notifications.*.<x>, notifications.envoy.>)
// count. It permits an exact task-subagent subject that names this session as parent, with no
// wildcard in either form. It also permits the session's agent subject, in either form
// (contracts.LegacyAgentSubject, and contracts.AgentSubject under a project, NoProject or a
// wildcard over every project, whose old form contracts.LegacyTwin reads back), and the controller
// notice lane of a project whose controller role roles names (ControllerNoticeRole), which its
// holder registers because a session receives what its own consumer delivers and nothing else, the
// lane's core subscription having gone with the rest of that receive path. roles is what the
// session holds, as each controller role's own claim record says (store.Registry's
// controllerLaneRoles, which reads the record of every lane's role from the claim bucket rather
// than the listener's copy of the claims), so a session that lost the role loses the lane at its
// next registration. A session id holding `*` or `>` makes a wildcard of its "own" agent subject,
// which is no session's alone and counts too.
func ReachesPrivateStreamSubject(sessionID, topic string, roles []string) bool {
	if !OverlapsPrivateStreamSubject(topic) {
		return false
	}
	if role, lane := ControllerNoticeRole(topic); lane {
		return !slices.Contains(roles, role)
	}
	if IsTaskSubagentAgentTopic(topic) {
		owner, ok := contracts.TaskSubagentTopicOwner(topic)
		return !ok || owner != sessionID || strings.ContainsAny(topic, "*>")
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
	return slices.ContainsFunc(privateStreamSubjects, func(private string) bool { return subjectsOverlap(topic, private) })
}

// StreamSubjects reports the notification subjects the stream carries (streamSubjects), one of them
// private (PrivateLegionWakeSubjects), and the two envoy lanes it does not carry yet
// (streamFilterLanes). The listener's own kept, resume and
// takeover lanes are not in it. The listener's durable takes every subject instead (cmd/listener
// consumerFilterAll). The GitHub rate lane is not in it either, and a session can follow that lane
// explicitly. The stream's own list is StreamCarriedSubjects.
func StreamSubjects() []string {
	return slices.Concat(streamSubjects, streamFilterLanes)
}

// StreamCarriedSubjects reports every subject the stream itself carries (streamCarriedSubjects):
// the notification subjects, the listener's own lanes and the lanes of a reader outside it, and
// neither envoy lane that StreamSubjects adds (streamFilterLanes). A caller that builds or checks
// the stream takes it.
func StreamCarriedSubjects() []string {
	return slices.Clone(streamCarriedSubjects)
}

// StreamCapturableSubjects reports every subject the stream captures or can take: what
// StreamCarriedSubjects reports and the two envoy lanes (streamFilterLanes). A caller that judges
// what a deployed stream can hold takes it.
func StreamCapturableSubjects() []string {
	return slices.Concat(streamCarriedSubjects, streamFilterLanes)
}

// StreamCaptures reports whether the stream retains a publish to topic: some subject this binary
// compiles into the stream matches it. It allocates nothing, and no subject is split. A topic is read
// literally: a `*` or `>` in it is a character of the topic, not a wildcard, which is what nats.go
// publishes it as.
func StreamCaptures(topic string) bool {
	return slices.ContainsFunc(streamCarriedSubjects, func(subject string) bool { return takesLiteral(subject, topic) })
}

func takesLiteral(subject, topic string) bool {
	for {
		literal, after, star := strings.Cut(subject, "*")
		if !star {
			prefix, open := strings.CutSuffix(literal, ">")
			return strings.HasPrefix(topic, prefix) && (len(topic) > len(prefix)) == open
		}
		rest, begins := strings.CutPrefix(topic, literal)
		token, _, _ := strings.Cut(rest, ".")
		if !begins || token == "" {
			return false
		}
		subject, topic = after, rest[len(token):]
	}
}

func subjectsCapture(subjects []string, topic string) bool {
	topicTokens := strings.Split(topic, ".")
	return slices.ContainsFunc(subjects, func(subject string) bool {
		subjectTokens := strings.Split(subject, ".")
		for index, token := range subjectTokens {
			if token == ">" {
				return len(topicTokens) > index
			}
			if index >= len(topicTokens) || (token != "*" && token != topicTokens[index]) {
				return false
			}
		}
		return len(subjectTokens) == len(topicTokens)
	})
}

func readStreamSubjects(js nats.JetStreamContext) ([]string, error) {
	info, err := js.StreamInfo(Stream)
	eventline.APIError("readStreamSubjects", "STREAM.INFO", err)
	if err != nil {
		return nil, err
	}
	return info.Config.Subjects, nil
}

// streamConfigGeneration is stamped on the stream by every write of this build. From generation 10
// the writer keeps allow_batched as the stream holds it, which a writer of a lower generation drops.
// A writer leaves the stream of a higher generation alone (newerBuild).
const streamConfigGeneration = 11

const streamGenerationKey = "dispatch.stream-generation"

const streamMaxConsumers = 24000

// StreamMaxConsumers is the consumer cap this package configures on the stream, the sizing basis
// of every consumer on it: each session's, and each open check wait's. #2852 sized it at twice the
// sessions' population, an assumption no code enforces, so sessions are taken to hold up to half.
// The listener's check wait limits keep the waits of at most six listener processes on one hub to
// an eighth of it, 3,000, a quarter of the sessions' room to grow: 500 per listener, 125 of them
// per caller. A stream made with a larger cap keeps it (ownedStream), and other readers hold
// consumers too, such as the ClickHouse durable and the catch-up search reader.
const StreamMaxConsumers = streamMaxConsumers

const streamMaxConsumersFloor = "v2.12.5"

const (
	streamMaxConsumersDefaultMajor = 2
	streamMaxConsumersDefaultMinor = 15
)

func (c *Client) connectedDefaultsAnUnsetCap(ctx context.Context, conn *nats.Conn) (bool, error) {
	version, err := c.connectedVersion(ctx, conn)
	if err != nil {
		return false, err
	}
	return serverDefaultsAnUnsetCap(version), nil
}

func reportedVersion(_ context.Context, conn *nats.Conn) string {
	return conn.ConnectedServerVersion()
}

func serverDefaultsAnUnsetCap(serverVersion string) bool {
	major, rest, split := strings.Cut(strings.TrimPrefix(serverVersion, "v"), ".")
	if !split {
		return false
	}
	minor, _, _ := strings.Cut(rest, ".")
	gotMajor, gotMinor := versionNumber(major), versionNumber(minor)
	if gotMajor < 0 || gotMinor < 0 {
		return false
	}
	return gotMajor > streamMaxConsumersDefaultMajor ||
		(gotMajor == streamMaxConsumersDefaultMajor && gotMinor >= streamMaxConsumersDefaultMinor)
}

func versionNumber(field string) int {
	digits := 0
	for digits < len(field) && field[digits] >= '0' && field[digits] <= '9' {
		digits++
	}
	number, err := strconv.Atoi(field[:digits])
	if err != nil {
		return -1
	}
	return number
}

var streamCfg = &nats.StreamConfig{
	Name:         Stream,
	Subjects:     streamCarriedSubjects,
	Retention:    nats.LimitsPolicy,
	MaxConsumers: streamMaxConsumers,
	MaxAge:       streamDuplicateWindow,
	Duplicates:   streamDuplicateWindow,
	Discard:      nats.DiscardNew,
	Storage:      nats.FileStorage,
}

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

func subjectCapturesRoleLanes(subject string) bool {
	return slices.ContainsFunc(roleLaneSubjects, func(roleLane string) bool { return subjectsOverlap(subject, roleLane) })
}

func streamCapturesRoleLanes(subjects []string) bool {
	return slices.ContainsFunc(subjects, subjectCapturesRoleLanes)
}

func purgeLegacyRoleMessages(js nats.JetStreamContext) error {
	for _, subject := range roleLaneSubjects {
		err := js.PurgeStream(Stream, &nats.StreamPurgeRequest{Subject: subject})
		eventline.APIError("purgeLegacyRoleMessages", "STREAM.PURGE", err)
		if err != nil {
			return err
		}
	}
	return nil
}

func consumerFilterSubjects(subjects []string) []string {
	lanes := slices.Concat(listenerOwnStreamLanes, readerOwnStreamLanes)
	return slices.DeleteFunc(slices.Clone(subjects), func(subject string) bool {
		return !strings.HasPrefix(subject, NotificationTopicPrefix) || slices.ContainsFunc(lanes, func(lane string) bool {
			return subjectsOverlap(subject, lane)
		})
	})
}

// migrateLegacyConsumerFilters rewrites the filter of each consumer of the stream whose one filter
// is notifications.>, which took the role lanes, to those of subjects that begin with notifications.,
// which alone it took before, without the listener's own lanes (consumerFilterSubjects). It lists the
// stream's consumers first, every page through pages within
// ctx (listConsumerNames), and a page that fails fails the migration with that page's error before
// any consumer is read or rewritten. Each listed consumer is then read and, when its filter is the
// legacy one, updated through js, and the first read or update that fails, a refusal of a consumer
// the grant does not reach among them (Dispatch's grant reads no consumer but its own durables', its
// listener's and the ClickHouse durable's info),
// fails the migration with its error.
func migrateLegacyConsumerFilters(ctx context.Context, js nats.JetStreamContext, pages consumerNamesPages, subjects []string) error {
	names, err := listConsumerNames(ctx, pages)
	if err != nil {
		return err
	}
	for _, name := range names {
		info, err := js.ConsumerInfo(Stream, name)
		eventline.APIError("migrateLegacyConsumerFilters", "CONSUMER.INFO", err)
		if err != nil {
			return err
		}
		if info.Config.FilterSubject != "notifications.>" {
			continue
		}
		config := info.Config
		config.FilterSubject = ""
		config.FilterSubjects = consumerFilterSubjects(subjects)
		_, err = js.UpdateConsumer(Stream, &config)
		eventline.APIError("migrateLegacyConsumerFilters", "CONSUMER.CREATE", err)
		if err != nil {
			return err
		}
	}
	return nil
}

func migrateRoleLanesOffStream(ctx context.Context, js nats.JetStreamContext, pages consumerNamesPages, oldConfig, newConfig *nats.StreamConfig) error {
	if !streamCapturesRoleLanes(oldConfig.Subjects) || streamCapturesRoleLanes(newConfig.Subjects) {
		return nil
	}
	if err := migrateLegacyConsumerFilters(ctx, js, pages, newConfig.Subjects); err != nil {
		return err
	}
	return purgeLegacyRoleMessages(js)
}

func subjectsOverlap(a, b string) bool {
	for {
		aToken, aRest, aMore := strings.Cut(a, ".")
		bToken, bRest, bMore := strings.Cut(b, ".")
		if aToken == ">" || bToken == ">" {
			return true
		}
		if aToken != "*" && bToken != "*" && aToken != bToken {
			return false
		}
		if !aMore || !bMore {
			return aMore == bMore
		}
		a, b = aRest, bRest
	}
}

// SubjectsOverlap reports whether some subject matches both patterns a and b (subjectsOverlap), for
// a caller outside this package.
func SubjectsOverlap(a, b string) bool {
	return subjectsOverlap(a, b)
}

// SubjectsMeet is the one pattern whose subjects are exactly those both patterns a and b match,
// and true, or "" and false when they overlap in no subject (subjectsOverlap, which it asks
// first). Where they overlap, each token of the meeting is the more particular of the two: a
// literal over *, and at a terminal > of one, the rest of the other.
func SubjectsMeet(a, b string) (string, bool) {
	if !subjectsOverlap(a, b) {
		return "", false
	}
	aTokens, bTokens := strings.Split(a, "."), strings.Split(b, ".")
	meet := make([]string, 0, max(len(aTokens), len(bTokens)))
	for index := range len(aTokens) {
		aToken, bToken := aTokens[index], bTokens[index]
		switch {
		case aToken == ">":
			return strings.Join(append(meet, bTokens[index:]...), "."), true
		case bToken == ">":
			return strings.Join(append(meet, aTokens[index:]...), "."), true
		case aToken == "*":
			meet = append(meet, bToken)
		default:
			meet = append(meet, aToken)
		}
	}
	return strings.Join(meet, "."), true
}

type streamReconciliation struct {
	subjects []string
	replaced []subjectReplacement
	foreign  []string
}

type subjectReplacement struct {
	dropped string
	kept    []string
}

func reconcileSubjects(deployed, own []string) streamReconciliation {
	result := streamReconciliation{subjects: make([]string, 0, len(deployed)+len(own))}
	for _, subject := range deployed {
		if subjectCapturesRoleLanes(subject) {
			continue
		}
		if !slices.Contains(own, subject) {
			var overlapping []string
			for _, ownSubject := range own {
				if subjectsOverlap(subject, ownSubject) {
					overlapping = append(overlapping, ownSubject)
				}
			}
			if len(overlapping) > 0 {
				result.replaced = append(result.replaced, subjectReplacement{dropped: subject, kept: overlapping})
				continue
			}
			result.foreign = append(result.foreign, subject)
		}
		result.subjects = append(result.subjects, subject)
	}
	for _, subject := range own {
		if !slices.Contains(result.subjects, subject) {
			result.subjects = append(result.subjects, subject)
		}
	}
	return result
}

func (r streamReconciliation) log(logger *slog.Logger) {
	for _, replacement := range r.replaced {
		logger.Warn("envoy nats stream subject replaced by an overlapping one", slog.String("dropped", replacement.dropped), slog.Any("kept", replacement.kept))
	}
	if len(r.foreign) > 0 {
		logger.Info("envoy nats stream keeps subjects this binary does not compile", slog.Any("subjects", r.foreign))
	}
}

type streamEnsure int

const (
	atStart streamEnsure = iota + 1
	atReconnect
)

func ensureStreamWithConfig(ctx context.Context, logger *slog.Logger, js servedJetStream, pages consumerNamesPages, cfg *nats.StreamConfig, defaultsAnUnsetCap bool, at streamEnsure) ([]string, error) {
	ctx, cancel := hangGuard(ctx, startGuardOf(ctx))
	defer cancel()
	ctx = withReadLimit(ctx)
	limits := readLimitOf(ctx)
	read, create := Stream+" STREAM.INFO", Stream+" STREAM.CREATE"
	streamInfo := func() (*nats.StreamInfo, error) { return js.StreamInfo(Stream) }
	readStream := func() (*nats.StreamInfo, error) {
		info, err := readAgain(ctx, logger, read, limits, streamInfo)
		eventline.APIError("ensureStreamWithConfig", "STREAM.INFO", err)
		return info, err
	}
	checkMessageTTL := func(current *nats.StreamInfo, mustBeEnabled bool) error {
		if !cfg.AllowMsgTTL {
			return nil
		}
		if current.Config.Retention != nats.LimitsPolicy {
			return fmt.Errorf("%s=true requires Limits retention on %s, found %s", NotificationsAllowMsgTTLEnvVar, Stream, current.Config.Retention)
		}
		if mustBeEnabled && !current.Config.AllowMsgTTL {
			return fmt.Errorf("%s=true: %s does not report allow_msg_ttl=true", NotificationsAllowMsgTTLEnvVar, Stream)
		}
		return nil
	}
	info, err := readStream()
	if errors.Is(err, nats.ErrStreamNotFound) {
		created := *cfg
		created.Metadata = stampGeneration(cfg.Metadata)
		created.Metadata[StreamIDMetadataKey] = id.New()
		var made *nats.StreamInfo
		made, err = sentAgain(ctx, logger, create, func() (*nats.StreamInfo, error) { return js.AddStream(&created) })
		eventline.APIError("ensureStreamWithConfig", "STREAM.CREATE", err)
		if err == nil {
			if created.Replicas > 1 {
				err = awaitStreamLeader(ctx, logger, js, afterCreate, Stream)
			}
			if err != nil {
				return nil, err
			}
			if err := checkMessageTTL(made, true); err != nil {
				return nil, err
			}
			return created.Subjects, nil
		}
		if unanswered(err) || ctx.Err() != nil {
			return nil, namedRequest(create, err)
		}
		if !errors.Is(err, nats.ErrStreamNameAlreadyInUse) {
			return nil, refusedSettings(err, nil, &created)
		}
		info, err = awaitApplied(ctx, logger, "the stream",
			"envoy nats stream another start created has not reached the member yet, waiting", slog.String("stream", Stream), streamNotFound, readStream)
	}
	if unanswered(err) || ctx.Err() != nil {
		return nil, namedRequest(read, err)
	}
	if err != nil {
		return nil, err
	}
	if leaderless(info) && at == atStart {
		if info, err = awaitLedStream(ctx, logger, js, afterOpen, Stream); err != nil {
			return nil, err
		}
	}
	if err := checkMessageTTL(info, false); err != nil {
		return nil, err
	}
	if newerBuild(info) {
		if err := checkMessageTTL(info, true); err != nil {
			return nil, err
		}
		logLeftToNewerBuild(logger, info)
		return info.Config.Subjects, nil
	}
	if leftToTheRetentionDurable(ctx, info) {
		logLeftToTheRetentionDurable(logger, info)
		return info.Config.Subjects, nil
	}
	desired, reconciliation := reconciledStream(info, cfg, defaultsAnUnsetCap)
	if reflect.DeepEqual(desired, info.Config) {
		reconciliation.log(logger)
		return info.Config.Subjects, nil
	}
	written := func(step string, write func() error) error {
		_, err := sentAgainWhile(ctx, logger, step, NoLeader, func() (struct{}, error) { return struct{}{}, write() })
		if err != nil && ctx.Err() != nil {
			return fmt.Errorf("%s %s: %w", step, Stream, err)
		}
		return err
	}
	migratingRoleLanes := streamCapturesRoleLanes(info.Config.Subjects) && !streamCapturesRoleLanes(desired.Subjects)
	migrations := 0
	if err := written("migrate", func() error {
		if migrations++; migrations > 1 {
			again, err := readStream()
			if err != nil {
				return namedRequest(read, err)
			}
			if info = again; leavesStreamAsItIs(ctx, info) {
				return nil
			}
			desired, reconciliation = reconciledStream(info, cfg, defaultsAnUnsetCap)
		}
		return migrateRoleLanesOffStream(ctx, js, pages, &info.Config, &desired)
	}); err != nil {
		return nil, err
	}
	reconcile := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		if leavesStreamAsItIs(ctx, current) || checkMessageTTL(current, false) != nil {
			return nats.StreamConfig{}, false
		}
		reconciled, _ := reconciledStream(current, cfg, defaultsAnUnsetCap)
		return reconciled, true
	}
	update, err := updateStream(ctx, logger, js, info, reconcile, func(again *nats.StreamInfo) bool {
		reconciled, write := reconcile(again)
		return write && reflect.DeepEqual(reconciled, again.Config)
	})
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, fmt.Errorf("update %s: %w", Stream, err)
	case err != nil:
		return nil, refusedSettings(err, &update.from.Config, &update.sent)
	case update.declined:
		if err := checkMessageTTL(update.from, true); err != nil {
			return nil, err
		}
		if leaderless(update.from) && at == atStart {
			if err := awaitStreamLeader(ctx, logger, js, afterOpen, Stream); err != nil {
				return nil, err
			}
		}
		if newerBuild(update.from) {
			logLeftToNewerBuild(logger, update.from)
		} else {
			logLeftToTheRetentionDurable(logger, update.from)
		}
		return update.from.Config.Subjects, nil
	}
	_, reconciliation = reconciledStream(update.from, cfg, defaultsAnUnsetCap)
	reconciliation.log(logger)
	if update.sent.Replicas > update.fewestCopies {
		if err := awaitStreamLeader(ctx, logger, js, afterRaise, Stream); err != nil {
			return nil, err
		}
	}
	if cfg.AllowMsgTTL && !update.from.Config.AllowMsgTTL {
		applied, err := readStream()
		if err != nil {
			return nil, fmt.Errorf("%s=true: read back %s: %w", NotificationsAllowMsgTTLEnvVar, Stream, err)
		}
		if err := checkMessageTTL(applied, true); err != nil {
			return nil, err
		}
	}
	if migratingRoleLanes {
		if err := written("purge", func() error { return purgeLegacyRoleMessages(js) }); err != nil {
			return nil, err
		}
	}
	return update.sent.Subjects, nil
}

// ErrStreamNotMade is a stream or a bucket a process with StreamsOperatorMadeEnvVar set found
// missing: such a process makes no store, since another step makes each one. Every such error is a
// *StoreNotMadeError, which names the store and that step (MissingStore).
var ErrStreamNotMade = errors.New(StreamsOperatorMadeEnvVar + "=1 makes no store")

// Repair is the step a message names for a missing store: the one that makes it
// (MissingStoreRepair). Its String is the words a message names it in.
type Repair int

const (
	// RepairBucketsCreate is `envoy-infra buckets create`, the maker of each copied bucket
	// (CopiedBuckets). A missing one is ErrBucketMissing, whose text names it.
	RepairBucketsCreate Repair = iota + 1
	// RepairTopologyJob is the topology Job, which applies the topology table (topology.Declared)
	// and makes each store of it.
	RepairTopologyJob
	// RepairSessionListener is a restart of the hub's session listener, envoy-nats-listener,
	// which runs with StreamsOperatorMadeEnvVar unset and makes every other store at its start.
	RepairSessionListener
)

func (r Repair) String() string {
	switch r {
	case RepairBucketsCreate:
		return "only `envoy-infra buckets create` creates it"
	case RepairTopologyJob:
		return "the topology Job makes it from its table, and a change to the Job's pod template runs the Job again"
	case RepairSessionListener:
		return "restart the hub's session listener (envoy-nats-listener), whose start makes it"
	default:
		return fmt.Sprintf("Repair(%d)", int(r))
	}
}

// MissingStoreRepair is the repair of stream, a stream's name (KV_<bucket> for a bucket), when the
// hub lacks it: the step that makes it.
func MissingStoreRepair(stream string) Repair {
	if bucket, ok := strings.CutPrefix(stream, "KV_"); ok && slices.Contains(CopiedBuckets(), bucket) {
		return RepairBucketsCreate
	}
	for _, store := range topology.Declared() {
		if store.Name() == stream {
			return RepairTopologyJob
		}
	}
	return RepairSessionListener
}

// StoreNotMadeError is a store of a row or of the session listener's start that a process with
// StreamsOperatorMadeEnvVar set found missing (MissingStore): Stream is its name, KV_<bucket> for a
// bucket, and ProcessMakesIt whether the process makes it with the variable unset. It reads as
// ErrStreamNotMade and as the server's answer.
type StoreNotMadeError struct {
	Stream         string
	ProcessMakesIt bool
	answer         error
}

// MissingStore is the error of a process that found stream missing, KV_<bucket> for a bucket, and
// the one place a missing store's message is made: operatorMade is whether the process has
// StreamsOperatorMadeEnvVar set, processMakesIt whether it makes the store with the variable unset,
// and answer the server's answer to the read that found it missing, nil where the process sent
// none. The message names the repair of the store's maker (MissingStoreRepair) and is followed by
// the answer, which the error reads as too. A copied bucket is ErrBucketMissing named for its
// stream, with the variable set or not, since no process makes one. With the variable set any
// other store is a *StoreNotMadeError. With it unset the message names no variable.
func MissingStore(stream string, operatorMade, processMakesIt bool, answer error) error {
	switch repair := MissingStoreRepair(stream); {
	case repair == RepairBucketsCreate:
		return &missingStoreError{text: stream + ": " + ErrBucketMissing.Error(), reads: withAnswer([]error{ErrBucketMissing}, answer)}
	case operatorMade:
		return &StoreNotMadeError{Stream: stream, ProcessMakesIt: processMakesIt, answer: answer}
	default:
		return &missingStoreError{text: followedByAnswer(fmt.Sprintf("%s is missing: %v", stream, repair), answer), reads: withAnswer(nil, answer)}
	}
}

// Repair is the repair the error names, MissingStoreRepair of its stream.
func (e *StoreNotMadeError) Repair() Repair { return MissingStoreRepair(e.Stream) }

// Error names the store, the variable and the repair. Where the repair is the session listener's
// restart and the process makes the store with the variable unset, it names the variable's
// removal too: a store with a row has the topology Job alone as its maker.
func (e *StoreNotMadeError) Error() string {
	repair := e.Repair()
	message := fmt.Sprintf("%s is missing, and %v: %v", e.Stream, ErrStreamNotMade, repair)
	if repair == RepairSessionListener && e.ProcessMakesIt {
		message += ", or remove " + StreamsOperatorMadeEnvVar + " from this process"
	}
	return followedByAnswer(message, e.answer)
}

func (e *StoreNotMadeError) Unwrap() []error {
	return withAnswer([]error{ErrStreamNotMade}, e.answer)
}

type missingStoreError struct {
	text  string
	reads []error
}

func (e *missingStoreError) Error() string { return e.text }

func (e *missingStoreError) Unwrap() []error { return e.reads }

func followedByAnswer(message string, answer error) string {
	if answer == nil {
		return message
	}
	return message + " (" + answer.Error() + ")"
}

func withAnswer(errs []error, answer error) []error {
	if answer == nil {
		return errs
	}
	return append(errs, answer)
}

func readOperatorMadeStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, at streamEnsure) ([]string, error) {
	ctx, cancel := hangGuard(ctx, startGuardOf(ctx))
	defer cancel()
	ctx = withReadLimit(ctx)
	read := Stream + " STREAM.INFO"
	info, err := readAgain(ctx, logger, read, readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(Stream) })
	eventline.APIError("readOperatorMadeStream", "STREAM.INFO", err)
	switch {
	case unanswered(err) || ctx.Err() != nil:
		return nil, namedRequest(read, err)
	case err != nil:
		return nil, err
	}
	if leaderless(info) && at == atStart {
		if err := awaitStreamLeader(ctx, logger, js, afterOpen, Stream); err != nil {
			return nil, err
		}
	}
	return info.Config.Subjects, nil
}

type startGuardKey struct{}

func withStartGuard(ctx context.Context, guard time.Duration) context.Context {
	return context.WithValue(ctx, startGuardKey{}, guard)
}

func startGuardOf(ctx context.Context) time.Duration {
	if guard, ok := ctx.Value(startGuardKey{}).(time.Duration); ok && guard > 0 {
		return guard
	}
	return startHangGuard
}

func newerBuild(info *nats.StreamInfo) bool {
	return MetadataGeneration(info.Config.Metadata, streamGenerationKey) > streamConfigGeneration
}

func logLeftToNewerBuild(logger *slog.Logger, info *nats.StreamInfo) {
	logger.Info("envoy nats stream settings belong to a newer build, so this build leaves them as they are",
		slog.Int("deployed_generation", MetadataGeneration(info.Config.Metadata, streamGenerationKey)), slog.Int("own_generation", streamConfigGeneration))
}

func logLeftToTheRetentionDurable(logger *slog.Logger, info *nats.StreamInfo) {
	logger.Info("envoy nats stream runs interest retention at a lower generation and this client has not created its generation's retention durable, so it leaves the stream as it is",
		slog.Int("deployed_generation", MetadataGeneration(info.Config.Metadata, streamGenerationKey)), slog.Int("own_generation", streamConfigGeneration),
		slog.String("durable", RetentionDurable))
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
		if !strings.HasPrefix(key, "_nats.") {
			metadata[key] = value
		}
	}
	return metadata
}

func stampGeneration(metadata map[string]string) map[string]string {
	stamped := maps.Clone(metadata)
	if stamped == nil {
		stamped = map[string]string{}
	}
	stamped[streamGenerationKey] = strconv.Itoa(streamConfigGeneration)
	return stamped
}

func reconciledStream(info *nats.StreamInfo, cfg *nats.StreamConfig, defaultsAnUnsetCap bool) (nats.StreamConfig, streamReconciliation) {
	reconciliation := reconcileSubjects(info.Config.Subjects, cfg.Subjects)
	desired := ownedStream(info, cfg, defaultsAnUnsetCap)
	desired.Subjects = reconciliation.subjects
	return desired, reconciliation
}

func keptStream(info *nats.StreamInfo, cfg *nats.StreamConfig, defaultsAnUnsetCap bool) nats.StreamConfig {
	kept := ownedStream(info, cfg, defaultsAnUnsetCap)
	kept.Subjects = keptSubjects(info.Config.Subjects, cfg.Subjects)
	return kept
}

func ownedStream(info *nats.StreamInfo, cfg *nats.StreamConfig, defaultsAnUnsetCap bool) nats.StreamConfig {
	owned := info.Config
	owned.AllowMsgTTL = owned.AllowMsgTTL || (cfg.AllowMsgTTL && owned.Retention == nats.LimitsPolicy)
	owned.Replicas = max(info.Config.Replicas, cfg.Replicas)
	if cfg.MaxBytes > 0 {
		owned.MaxBytes = max(info.Config.MaxBytes, cfg.MaxBytes)
	}
	if cfg.MaxConsumers > 0 && (info.Config.MaxConsumers > 0 || defaultsAnUnsetCap) {
		owned.MaxConsumers = max(info.Config.MaxConsumers, cfg.MaxConsumers)
	}
	owned.MaxAge = cfg.MaxAge
	owned.Duplicates = cfg.Duplicates
	owned.Discard = cfg.Discard
	owned.Metadata = stampGeneration(identifiedMetadata(info))
	return owned
}

func keptSubjects(deployed, own []string) []string {
	kept := slices.Clone(deployed)
	for _, subject := range own {
		if slices.ContainsFunc(kept, func(other string) bool { return subjectsOverlap(subject, other) }) {
			continue
		}
		kept = append(kept, subject)
	}
	return kept
}

type streamUpdate struct {
	from         *nats.StreamInfo
	sent         nats.StreamConfig
	fewestCopies int
	declined     bool
}

func updateStream(ctx context.Context, logger *slog.Logger, js servedJetStream, info *nats.StreamInfo, change func(*nats.StreamInfo) (nats.StreamConfig, bool), holds func(*nats.StreamInfo) bool) (streamUpdate, error) {
	name := info.Config.Name
	request, limit := name+" STREAM.INFO", readLimitOf(ctx)
	keeps := name == Stream
	var settings servedSettings
	send := func(update *nats.StreamConfig) (*nats.StreamInfo, error) {
		if keeps {
			return js.updateStreamServed(update, settings)
		}
		return js.UpdateStream(update)
	}
	read := func() (servedStream, error) {
		served, err := readAgain(ctx, logger, request, limit, func() (servedStream, error) {
			if keeps {
				return js.streamInfoServed(name)
			}
			again, err := js.StreamInfo(name)
			return servedStream{info: again}, err
		})
		eventline.APIError("updateStream", "STREAM.INFO", err)
		return served, err
	}
	result := streamUpdate{from: info, sent: info.Config, fewestCopies: info.Config.Replicas}
	if keeps {
		served, err := read()
		if err != nil {
			return result, namedRequest(request, err)
		}
		result.from, settings = served.info, served.settings
	}
	var leaderless noLeaderAnswer
	var refusal error
	for overlaps := 0; ; {
		result.fewestCopies = min(result.fewestCopies, result.from.Config.Replicas)
		update, write := change(result.from)
		if !write {
			result.declined = true
			return result, nil
		}
		if refusal != nil && ctx.Err() != nil {
			return result, leaderless.named(fmt.Errorf("%w, and the wait ended before it was sent again: %w", refusal, context.Cause(ctx)))
		}
		result.sent = update
		_, answered, err := Bounded(ctx, nil, func() (*nats.StreamInfo, error) { return send(&update) })
		eventline.APIError("updateStream", "STREAM.UPDATE", err)
		switch {
		case !answered && refusal != nil:
			return result, leaderless.named(fmt.Errorf("%w, and the wait ended before an update sent again was answered: %w", refusal, context.Cause(ctx)))
		case !answered:
			return result, leaderless.named(fmt.Errorf("the update drew no answer when the wait ended: %w", context.Cause(ctx)))
		case refusedUnsent(err) && LockHeld(ctx):
			return result, err
		case refusedUnsent(err):
			refusal = err
			logger.Warn(refusedWhileReconnectingWarning, slog.String("request", name+" STREAM.UPDATE"))
		case overlapRefused(err):
			refusal = nil
			overlaps++
		case waitsForLeader(ctx) && leaderless.drew(logger, name+" STREAM.UPDATE", err):
			refusal = nil
		case !unanswered(err):
			return result, err
		default:
			refusal = nil
		}
		awaitReconnect(ctx, limit.clock, nil, err)
		waited := func(d time.Duration) error {
			if ended := pause(ctx, d); ended != nil {
				return leaderless.named(fmt.Errorf("%w, and the wait ended before it was sent again: %w", err, ended))
			}
			return nil
		}
		noLeader := NoLeader(err)
		if noLeader {
			if ended := waited(noLeaderInterval); ended != nil {
				return result, ended
			}
		}
		again, readErr := read()
		switch {
		case readErr == nil && holds(again.info):
			return result, nil
		case readErr != nil:
			return result, leaderless.named(fmt.Errorf("%w, and the read after it: %w", err, readErr))
		case overlaps == overlapSends:
			return result, err
		}
		if !noLeader {
			if ended := waited(bucketAppliedInterval); ended != nil {
				return result, ended
			}
		}
		result.from, settings = again.info, again.settings
	}
}

const overlapSends = 5

const jsStreamSubjectOverlap = 10065

func overlapRefused(err error) bool {
	var apiErr *nats.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode == jsStreamSubjectOverlap
}

const maxConsumersRefusal = "stream configuration update can not change MaxConsumers"

func unanswered(err error) bool {
	return errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRequestLostWithConnection)
}

const (
	jsStreamReplicasNotUpdatable   = 10061
	jsStreamMaxStreamBytesExceeded = 10122
)

const placementPeersShort = "no suitable peers for placement"

type judgedSettings uint8

const (
	judgesReplicas judgedSettings = 1 << iota
	judgesMaxBytes
	judgesMsgTTL
	judgesMaxConsumers
)

func writeAnswer(err error) *nats.APIError {
	for err != nil {
		switch wrapped := err.(type) {
		case *nats.APIError:
			return wrapped
		case nats.JetStreamError:
			return wrapped.APIError()
		case interface{ Unwrap() []error }:
			joined := wrapped.Unwrap()
			if len(joined) == 0 {
				return nil
			}
			err = joined[0]
		case interface{ Unwrap() error }:
			err = wrapped.Unwrap()
		default:
			return nil
		}
	}
	return nil
}

func judgedBy(answer *nats.APIError) judgedSettings {
	if answer == nil {
		return 0
	}
	switch answer.ErrorCode {
	case jsStreamReplicasNotSupported, jsStreamReplicasNotUpdatable:
		return judgesReplicas
	case jsStreamMaxStreamBytesExceeded, jsStorageResourcesExceeded, jsMemoryResourcesExceeded:
		return judgesMaxBytes
	case jsClusterNoPeers:
		reasons, _, _ := strings.Cut(answer.Description, ", tags not matched [")
		reasons, _, _ = strings.Cut(reasons, ", tags excluded [")
		switch {
		case answer.Description == placementPeersShort:
			return judgesReplicas
		case strings.HasPrefix(reasons, placementPeersShort) && strings.Contains(reasons, "insufficient storage"):
			return judgesMaxBytes
		}
	case nats.JSStreamInvalidConfig:
		switch {
		case strings.Contains(answer.Description, "maximum replicas"):
			return judgesReplicas
		case strings.Contains(answer.Description, "message TTL"):
			return judgesMsgTTL
		case strings.Contains(answer.Description, maxConsumersRefusal):
			return judgesMaxConsumers
		}
	}
	return 0
}

func refusedSettings(err error, deployed, request *nats.StreamConfig) error {
	judged := judgedBy(writeAnswer(err))
	var settings []string
	if judged&judgesReplicas != 0 && request.Replicas > 1 && (deployed == nil || request.Replicas != deployed.Replicas) {
		settings = append(settings, fmt.Sprintf("%s=%d", ReplicasEnvVar, request.Replicas))
	}
	if judged&judgesMaxBytes != 0 && request.MaxBytes > 0 && (deployed == nil || request.MaxBytes != deployed.MaxBytes) {
		settings = append(settings, fmt.Sprintf("%s=%d", StreamMaxBytesEnvVar, request.MaxBytes))
	}
	if judged&judgesMsgTTL != 0 && request.Name == Stream && request.AllowMsgTTL && (deployed == nil || !deployed.AllowMsgTTL) {
		settings = append(settings, NotificationsAllowMsgTTLEnvVar+"=true")
	}
	if judged&judgesMaxConsumers != 0 && deployed != nil && request.MaxConsumers != deployed.MaxConsumers {
		settings = append(settings, fmt.Sprintf("max_consumers %d (only nats-server %s and later can change it on an existing stream)", request.MaxConsumers, streamMaxConsumersFloor))
	}
	if len(settings) == 0 {
		return err
	}
	return fmt.Errorf("%s: %w", strings.Join(settings, ", "), err)
}

func identifiedMetadata(info *nats.StreamInfo) map[string]string {
	metadata := maps.Clone(info.Config.Metadata)
	if metadata == nil {
		metadata = map[string]string{}
	}
	if metadata[StreamIDMetadataKey] == "" {
		metadata[StreamIDMetadataKey] = deployedStreamID(info.Created)
	}
	return metadata
}

func deployedStreamID(created time.Time) string {
	sum := sha256.Sum256([]byte(Stream + "\x00" + created.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(sum[:16])
}
