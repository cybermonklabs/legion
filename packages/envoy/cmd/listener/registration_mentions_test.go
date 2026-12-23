package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// repairMentionPackages are the packages whose production files the mention search reads, as
// paths in the module.
var repairMentionPackages = []string{"cmd/listener", "internal/session", "internal/store", "internal/bus"}

// repairMentionPhrase is the mention search's phrase on one line; repairMentionWrap is the same
// phrase with its line broken between the two words inside a // comment.
var (
	repairMentionPhrase = regexp.MustCompile(`(?i)next (heartbeat|registration)`)
	repairMentionWrap   = regexp.MustCompile(`(?im)next[ \t]*\n[ \t]*//[ \t]*(heartbeat|registration)`)
)

// repairMentionKey is what a mention is keyed by, as repairMention keys it: the file as a path in
// the module, the declaration that encloses it, the sentence that holds it, and whether the phrase
// wraps across a line break.
type repairMentionKey struct {
	file, function, sentence string
	wrapped                  bool
}

func (k repairMentionKey) String() string {
	wrapped := ""
	if k.wrapped {
		wrapped = ", wrapped across a line break"
	}
	return fmt.Sprintf("%s, %s%s: %q", k.file, k.function, wrapped, k.sentence)
}

// repairMention is one place where the production code of cmd/listener, internal/session,
// internal/store or internal/bus leaves a repair to a session's later registration, which a
// registration that takes the unchanged path no longer makes: a mention of the phrase "next"
// followed by "heartbeat" or "registration", on one line or wrapped across a comment's line break.
// It is keyed by file (its path in the module), the declaration that encloses it (function,
// Type.Method, or Type.Field) and the sentence that holds it, its comment lines joined by single
// spaces or, for a mention in a string, the string itself; wrapped marks one the phrase wraps
// across a line break of. It is linked to the cause of a full registration that makes the repair
// (cause), or says why it leaves none (noRepair).
type repairMention struct {
	file, function, sentence string
	wrapped                  bool
	cause                    registrationCause
	noRepair                 string
}

// repairMentions is every such mention, one row for each, so a sentence that holds two has two
// rows. It lives in this test file, so the search that checks it reads every non-test Go file of
// the four packages.
var repairMentions = []repairMention{
	{file: "cmd/listener/api.go", function: "roleSetHandler", sentence: "A narrowing that did not land by then is logged at WARN naming the role, the lane and both sessions, and the lane stays on the former holder's consumer until its next registration (a heartbeat, at most 90 s) or its relay's restart.", wrapped: true, cause: causeFormerHolderUnnarrowed},
	{file: "cmd/listener/api.go", function: "roleSetHandler", sentence: "An edge relay holds the session's frames to the projects of the token this replica admitted it on (edgeAdmissions), and relays nothing to a session it admitted none of, so the claim records the admission of its own token first, as a registration does (subscribeHandler): the relay the refresh starts here has it, and the session's messages keep reaching it before its next registration.", noRepair: "the role claim records the admission of its own token, as a registration does"},
	{file: "cmd/listener/api.go", function: "roleSetHandler", sentence: "Any other - a record the server wrote, a copy of another key's, a marker or none - is cleared to the machine and the self-subscription, with no credential recorded and its UpdatedAt stamped: a RePublish could set its own session's title, a non-consumer delivery that pauses its relay until the next registration, a display field or a gap mark, and none of them is written back as the session's own registration.", cause: causeEntryWrittenByAnother},
	{file: "cmd/listener/api.go", function: "listenerDeps.refreshClaimant", sentence: "A listener whose NATS user holds no session-consumer grant relays no session (sessionRelays.wanted), so its refresh keeps the machine the record names (PutClearingGapKeepingMachine): moved here, the session's relay would stop where it runs and start nowhere until its next registration.", noRepair: "a doc of a design the code does not use: the refresh keeps the machine"},
	{file: "cmd/listener/private_frames.go", function: "", sentence: "private_frames.go is the relay's half of the private rule (private_projects.go) on every listener but an edge one: a frame of a private project reaches a session registered with a broker token only where that token names the project, so a topic the session stored before the project became private, a wildcard such as notifications.dispatch.issue.> among them, and a role it claimed then hand it nothing of the project from that moment, not from its next registration.", noRepair: "the relay judges each frame as it relays it, on both paths"},
	{file: "cmd/listener/private_projects.go", function: "dropRefusedStored", sentence: "The filter is repaired strictly (sessionDelivery.refollowStrict): a lock that was not free and an update the server refused or denied are failures here, where the unsubscribe route's repair leaves them to the session's next heartbeat.", wrapped: true, cause: causeFilterUnconfirmed},
	{file: "cmd/listener/private_projects.go", function: "registrationRepairRefusal", sentence: "registrationRepairRefusal is that 503, with Retry-After: 1: the client's next registration repairs what this one could not.", noRepair: "a 503 keeps nothing"},
	{file: "cmd/listener/api.go", function: "roleSetHandler", sentence: "At the edge a claimant is handed the kept lanes of its token's projects' roles alone (edgeScope.roles): a claim of another project's role, which the session's next registration releases, hands it nothing.", wrapped: true, noRepair: "the unchanged path runs releaseRefusedRoles, as the full path does"},
	{file: "cmd/listener/api.go", function: "roleGetHandler", sentence: "A claim that names no process - one an earlier build wrote, or one whose claimant stated none - leaves the field out on both answers, as the 404 has always left it out (listenerwire.RoleRefusal.ClientInstanceID, omitempty): a client reads an absent field as \"no other process holds this role\" and an empty one as \"another process does\", so a 200 that wrote \"\" would send the holder of such a claim a soft claim it does not need and a 409 naming itself, until its next registration adopted the claim for its process.", noRepair: "a doc of a design the code does not use"},
	{file: "cmd/listener/api.go", function: "sessionDelivery.uncapturedTopics", sentence: "Neither the row nor the session's consumer filter (sessionConsumerFilter, bus.CanFilterOn) turns on this answer: a subject a later build adds captures such a topic from then on, and a topic out of the filter when it does would lose what the stream stores on it before the next registration took it in, since the consumer moves past a message its filter does not match as soon as it looks for its next one.", noRepair: "a warning only: neither the row nor the filter turns on it"},
	{file: "cmd/listener/api.go", function: "registrationPlanAttempts", sentence: "Past them the registration is answered the bus-unavailable 503 and the plugin's next heartbeat registers again, with nothing stored.", noRepair: "nothing is kept after a refusal"},
	{file: "cmd/listener/api.go", function: "listenerDeps.registerSession", sentence: "Answering 200 with the filter of an earlier plan would leave a topic the registration was answered 200 for out of the consumer until the session's next heartbeat, and every message published on it in that window undelivered.", noRepair: "the loop repairs it inside one registration"},
	{file: "cmd/listener/api.go", function: "listenerDeps.registerSession", sentence: "The loop keeps it within this registration's passes alone: the session's next registration finds the consumer there and is told no gap unless its resume point names another stream, is past the stream's end, or has a next sequence below the first sequence and is not yet told.", noRepair: "the unchanged path hands a resume point of another stream to the full path (keptRegistration.resumesAnotherStream), tells a point below the listener's held first sequence itself (sessionDelivery.heldResumeGap), and answers a point past the stream's end gap false, which only a read of the stream could judge"},
	{file: "cmd/listener/api.go", function: "listenerDeps.registerSession", sentence: "It writes the filter alone and creates no consumer, where the repair of an answered registration creates one: this registration was answered nothing, so it promises no consumer, and a session whose consumer a delete took away has one again at its next registration.", wrapped: true, cause: causeConsumerMissingOffRelay},
	{file: "cmd/listener/api.go", function: "answerRegistration", sentence: "A registration answered 200 that left no record would make the next such send the 404 of a session no store knows, and a session whose pod is released before its next heartbeat - which would write the record, since this listener's copy holds none - is then not stored for at all.", wrapped: true, cause: causeKnownRecordNotStored},
	{file: "cmd/listener/api.go", function: "registerV1Routes", sentence: "envoy-client's retry removes them again and sets the filter; a caller whose retry finds them gone (Dispatch's unsubscribeSession) leaves the filter to the session's next registration.", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/gap_notice.go", function: "registrationGap.refused", sentence: "refused settles a registration that answered anything but 200: its mark clears, counting a frame's notice it holds, and a resume point its entry write recorded as told is named in one WARN, since the answer that would have told the session its gap was never written and the next registration with that point is told none.", wrapped: true, noRepair: "a told point both paths read: the unchanged path keeps the entry's told point and tells no gap from it (sessionDelivery.heldResumeGap)"},
	{file: "cmd/listener/delivery.go", function: "decideAgentMessage", sentence: "A session whose record says its own consumer holds the copy has it held in the stream until that consumer takes it, and the copy's wake reported where it did not (decideConsumerCopy); a record that names no such consumer is acknowledged as a skip, since the consumer the session's next registration starts delivers the copy.", cause: causeConsumerMissing},
	{file: "cmd/listener/delivery.go", function: "decideAgentMessage", sentence: "The session's own consumer holds this message, or the consumer its next registration starts will.", cause: causeConsumerMissing},
	{file: "cmd/listener/durable.go", function: "agentSubjectNeedsDelivery", sentence: "A copy whose row names another listener, and one whose record names no consumer delivery or a consumer that starts past it, is acknowledged as before, counting that skip: the owner holds the first, and no consumer of this session holds the second, which the consumer its next registration starts delivers.", cause: causeConsumerMissing},
	{file: "cmd/listener/main.go", function: "main", sentence: "Cross-references envoy_sessions with envoy_interests (permanent) to stop the rows of dead sessions, keeping their subscriptions for their next registration.", cause: causeInterestRowMoved},
	{file: "cmd/listener/recipients.go", function: "carriedFor", sentence: "A registration of this build keeps such a topic out of the row and the record it writes (planWithoutLeftOut), but a row or a record an earlier build stored can hold one until the session's next registration, and its consumer delivers nothing on it.", cause: causeLeftOutTopic},
	{file: "cmd/listener/role_handover.go", function: "handoverRefusal", sentence: "What only a later claim can read is the error, wrapping errHandoverUnjudged: a read the leader did not answer, and a claimant whose own registration is not recorded with its principal, which its next registration writes.", cause: causeKnownRecordNotStored},
	{file: "cmd/listener/role_takeover.go", function: "narrowFormerHolder", sentence: "Every end that may leave the lane on former's consumer - the lock not free in time, the row or the claim unread, a consumer call the server refused or did not answer, the fence ending on an older row - is logged here at WARN, naming role, lane, former and claimant, since the lane then stays on former's consumer until its next registration (a heartbeat, at most 90 s, contracts.SessionHeartbeat) or its relay's restart.", cause: causeFormerHolderUnnarrowed},
	{file: "cmd/listener/role_takeover.go", function: "narrowFormerHolder", sentence: "listener role takeover left the former holder's consumer filter unnarrowed; the role's notice lane may reach that session until its next registration or relay restart", cause: causeFormerHolderUnnarrowed},
	{file: "cmd/listener/session_consumer_delete.go", function: "sessionDelivery.deleteConsumer", sentence: "Without that repair such a session holds no consumer until its next heartbeat, and a consumer is the one thing a session is delivered through.", cause: causeConsumerDeletedAndCreated},
	{file: "cmd/listener/session_delivery.go", function: "noGrantBackoff", sentence: "noGrantBackoff is how long, after a consumer call the server refused for want of a grant, every registration that asks for a consumer is refused no_grant without a call to the server; the next registration after it probes again.", wrapped: true, noRepair: "nothing is kept after a refusal"},
	{file: "cmd/listener/session_delivery.go", function: "sessionDeliveryOutcome.toldResume", sentence: "The entry the registration writes records it (session.SessionEntry.ToldResumeGap), so the next registration with the same point is told no gap from it.", noRepair: "a told point both paths read: the unchanged path keeps the entry's told point and tells no gap from it (sessionDelivery.heldResumeGap)"},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.locks", sentence: "So no call reads the row between a registration's filter and that registration's write: a restart that did would set the filter back to a row without the topic the registration is answered 200 for, and every message published on that topic until the session's next heartbeat would be skipped.", noRepair: "the lock's order inside one registration"},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.createsMu", sentence: "creates holds each session whose consumer create is in flight (consumerCreate), from the moment a registration fixes its start under the session's lock until the create has landed or failed; kept holds the start of each session whose create failed after its registration was answered, which its next registration creates it at (keptCreate).", cause: causeConsumerUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.admitHeld", sentence: "A registration and a role-claim refresh each record the admission of their own token so the relay they start here has it before the session's next registration.", noRepair: "the unchanged path still records the admission"},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.confirmRegistered", sentence: "A delete on another listener can take the consumer away between this registration's consumer call and its entry write and give it back from the record and the row an earlier registration wrote, which is a consumer without the topics this registration added: the session is answered 200 for them and receives nothing on them until its next heartbeat.", noRepair: "a delete deletes the entry, so the compare-and-swap is lost"},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.repairRegistered", sentence: "A pass that finds the bucket holding no record of the session ends the repair, and the fence with it: the record was deleted by a deregistration, a clean stop or a reaper pass, the same delete takes the consumer (deleteConsumer), and a session with no record has no next heartbeat to register again, so nothing is left to repair and nothing is left to repair it.", noRepair: "a gone session"},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.repairRegistered", sentence: "A failure is logged and returned: the caller's answer does not change, the record is deleted or not whatever this call did, and the session's next registration repairs the consumer again.", cause: causeConsumerUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.registeredTarget", sentence: "Both reads are of the bucket and not of the cache (session.SessionRegistry.Refresh, store.Registry.RefreshAt), since the watch that fills the cache may not have delivered the registration this repair answers for yet, and a cache that has not is exactly the reader that would leave the session with no consumer, or with one filtered on topics a registration has replaced: a topic it was answered 200 for would be left out, and the session would receive nothing on it until its next heartbeat.", noRepair: "a doc of a design the code does not use"},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.registeredTarget", sentence: "The session's next heartbeat registers again, writing both and asking for the consumer its own answer promises, so the cost is the messages published until that heartbeat.", cause: causeConsumerUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.registeredTarget", sentence: "A read that failed is logged rather than returned as a finding: the caller's answer does not change, and the session's next registration confirms the consumer again.", cause: causeConsumerUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.consumerFor", sentence: "A create that failed after its registration was answered is made again by the next registration, at the start that one was answered (keptCreate).", cause: causeConsumerUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "keptCreate", sentence: "The session's next registration creates the consumer at that start (bus.SessionConsumers.Prepare's kept), so the session is never started later than it was told, and its answer warns of the failure.", wrapped: true, cause: causeConsumerUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "keptCreate.warning", sentence: "warning is the answer's warning to sessionID's next registration that the create of its consumer failed after its last registration was answered, and why.", cause: causeConsumerUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.runCreate", sentence: "It then records how the create ended and closes done; where the registration answered before that (detached), it takes the create out of flight, keeping the start of one that failed for the session's next registration (keptCreate) in the same step, so a registration finds either the create in flight or its kept start, and lands it.", cause: causeConsumerUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.land", sentence: "A create that failed is logged at WARN, naming the session, the start its registration was answered and the cause; runCreate kept that start, and the session's next registration creates the consumer there and says why (keptCreate).", cause: causeConsumerUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.land", sentence: "session consumer create failed after its registration was answered; the session's next registration creates it at the start it was answered", cause: causeConsumerUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.refused", sentence: "The next registration reads it again.", noRepair: "nothing is kept after a refusal"},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.refollow", sentence: "refollow sets the filter of sessionID's consumer to its stored interest topics after a change that removed some (an unsubscribe), when the session's entry records consumer delivery; a session whose entry records none, an entry the previous build wrote, or whose consumer is gone, is left alone, and its next registration sets the filter.", cause: causeConsumerMissingOffRelay},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.refollow", sentence: "envoy-client's retry removes the same topics again and sets the filter; a caller whose retry finds the topics already gone, as Dispatch's unsubscribeSession does, calls this route no more, and the filter waits for the session's next registration.", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.refollowStrict", sentence: "refollowStrict is refollow for a registration refused for a private project's topic (dropRefusedStored), whose 403 holds only if the consumer no longer filters on the topic the row lost: every failure of the filter write is its error (strictFilterWrite), a lock that was not free and an update the server refused among them, so the route answers the retryable 503 and the client's next registration repairs the filter.", noRepair: "a 503 keeps nothing"},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.refollowStrict", sentence: "Every other caller keeps refollow, which leaves such a failure to the session's next heartbeat.", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_delivery.go", function: "sessionConsumerFilter", sentence: "A topic left out until a subject captures it would be lost: the consumer keeps its position through a filter write and moves past a message its filter does not match as soon as it looks for its next one, at a pull request or a message on its agent subject (fenceFilterWrite's doc states that cost), so a message stored before the next registration widened the filter would never be delivered.", wrapped: true, noRepair: "a doc of a design the code does not use"},
	{file: "cmd/listener/session_delivery.go", function: "fanoutLeftOutLogWindow", sentence: "A live session's row holds such a topic only as an earlier build stored it, and the session's next registration, at its next heartbeat (90 s by default), takes the topic out, so each such row is named once.", cause: causeLeftOutTopic},
	{file: "cmd/listener/session_delivery.go", function: "fanoutLeftOutLogWindow", sentence: "A live session's row holds such a topic only as an earlier build stored it, and the session's next registration, at its next heartbeat (90 s by default), takes the topic out, so each such row is named once.", cause: causeLeftOutTopic},
	{file: "cmd/listener/session_delivery.go", function: "skipLeftOutInterest", sentence: "skipLeftOutInterest reports whether the stored message on subject is one interest's session is no recipient of: interest's row matches subject only through topics the session's consumer filter leaves out by its fourth or fifth kind (carriedFor), which a row an earlier build stored can hold until the session's next registration takes them out.", cause: causeLeftOutTopic},
	{file: "cmd/listener/session_delivery.go", function: "sessionDelivery.storedRowFilter", sentence: "A topic the filter leaves out by its fourth or fifth kind is one a registration of this build keeps out of the row (planWithoutLeftOut), so the row that holds one is an earlier build's or another writer's, and each is logged (filterLeftOutLine, from stored_row) until the session's next registration takes it out of the row and names it.", cause: causeLeftOutTopic},
	{file: "cmd/listener/session_filter_fence.go", function: "filterWriteSettled", sentence: "filterWriteSettled is a pass that left the fence nothing to judge: it sent nothing because the consumer already filters on what its row asks, because the stream holds no consumer to filter at all (bus.ErrSessionConsumerNotFound), which the session's next registration creates, or because the record asks for no consumer of this session, a record an earlier build left, which nothing delivers to and which leaves no delivery a filter is a window in (registeredNoConsumerDelivery).", wrapped: true, cause: causeConsumerMissingOffRelay},
	{file: "cmd/listener/session_filter_fence.go", function: "filterWriteSessionGone", sentence: "The fence ends on it by logging what stands rather than on the line that leaves the filter to the next heartbeat, since this loop has none to wait on (fenceFilterWrite).", noRepair: "the session is gone"},
	{file: "cmd/listener/session_filter_fence.go", function: "filterFenceAttempts", sentence: "The registration that stores each of those rows sets the filter of the row it stores before it stores it (consumerFor) and judges that filter against the bucket once its entry is written (confirmRegistered); both of those are behind it by the time this listener's write lands over them, so that registration is answered and gone, and the topic it added stays filtered out of the consumer until the session's next heartbeat, 90 s away (contracts.SessionHeartbeat).", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_filter_fence.go", function: "fenceFilterWrite", sentence: "A relay that is pulling sends a request at least every 30 s (bus's sessionPullExpires), so a session a relay pulls for loses those messages within one pull rather than at its next heartbeat, 90 s away (contracts.SessionHeartbeat); a session no relay pulls for is offered them still once the filter is set again, since neither a filter update nor the registration that heartbeat makes moves the position by itself (bus.SessionConsumers.UpdateFilter, bus.SessionConsumers.Ensure).", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_filter_fence.go", function: "fenceFilterWrite", sentence: "A loop that ends on an older row's filter converges no further here: it logs that at WARN, naming the session, the revision it wrote from and the one the bucket answered, and leaves the filter to the session's next heartbeat, which registers again and writes both the row and the filter of it.", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_filter_fence.go", function: "fenceFilterWrite", sentence: "The filter standing is that row's, and whether the bucket holds a newer row than it is exactly what the fence could not read, so the line reports a filter that may be an older row's rather than one that is; what repairs it is the session's next heartbeat, which registers again and writes both the row and the filter of it, as it repairs a loop that ended out of passes.", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_filter_fence.go", function: "fenceFilterWrite", sentence: "The second and third end the loop on the line stated above that leaves the filter to the session's next heartbeat; the first is not known here, and the fourth on the line that names the revision that write was built from and the read's failure.", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_filter_fence.go", function: "fenceFilterWrite", sentence: "A caller whose passes go through storedFilterStep passes the label those passes log their own failures under, and the fence's other two lines leave it unnamed (storedFilterWrite, sessionRelays.settleFilter): both of those end on a filter the session's next heartbeat sets, which is the same act whatever the write followed.", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_filter_fence.go", function: "fenceFilterWrite", sentence: "The session is gone, so the line leaving the filter to its next heartbeat is wrong here.", noRepair: "the session is gone"},
	{file: "cmd/listener/session_filter_fence.go", function: "fenceFilterWrite", sentence: "session consumer filter written and left unjudged: the interest row could not be read again; the session's next heartbeat sets it", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_filter_fence.go", function: "fenceFilterWrite", sentence: "session consumer filter left on an older interest row than the bucket holds; the session's next heartbeat sets it", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_filter_fence.go", function: "rowMovedUnder", sentence: "A filter left naming the topics of a row since deleted delivers frames the session follows none of, which its plugin drops (refollow), and the delete of a session's record takes its consumer with it anyway (deleteConsumer); a filter emptied to the agent subject under a live session whose row a lagging copy has not got drops every topic it follows until its next heartbeat.", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_filter_fence.go", function: "sessionDelivery.storedFilterWriteMode", sentence: "session consumer filter left unchanged: the filter write's budget had ended before the write began; the session's next heartbeat sets it", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_filter_fence.go", function: "sessionDelivery.storedFilterWriteMode", sentence: "session consumer filter left unchanged: the session's lock was not free within the filter write's budget; the session's next heartbeat sets it", cause: causeFilterUnconfirmed},
	{file: "cmd/listener/session_filter_fence.go", function: "sessionDelivery.storedFilterStep", sentence: "It creates no consumer: one the stream does not hold is left to the session's next registration, so the server's answer for a consumer that is gone (bus.ErrSessionConsumerNotFound) is logged by nothing here and ends the fence, there being no consumer for a filter of any row to stand on (filterWriteSettled).", cause: causeConsumerMissingOffRelay},
	{file: "cmd/listener/session_relay.go", function: "relayEnded", sentence: "relayEnded: the relay was stopped, or it may start again only at the session's next registration, or, at the edge, a role claim.", wrapped: true, cause: causeConsumerMissing},
	{file: "cmd/listener/session_relay.go", function: "relayRun.ended", sentence: "ended reports whether the run's goroutine has returned: it was stopped, or it may start again only at the session's next registration, or at the edge a role claim it makes through this listener.", cause: causeConsumerMissing},
	{file: "cmd/listener/session_relay.go", function: "sessionRelays.restart", sentence: "A pull of nil comes with the outcome to return: relayEnded when the relay was stopped or pauses (the session has no consumer, which its next registration creates, or the grant does not carry session consumers), relayReconnected when a request of it lost its connection (relayRun.connLost), and relayRetry otherwise.", cause: causeConsumerMissing},
	{file: "cmd/listener/session_relay.go", function: "sessionRelays.restart", sentence: "Only a consumer missing with no start pending (never created, or removed after its inactive threshold) pauses the relay until the next registration.", cause: causeConsumerMissing},
	{file: "cmd/listener/session_relay.go", function: "sessionRelays.settleFilter", sentence: "The caller holds the session's lock, as it does for the restart's own call, so the corrections are ordered with every other consumer call this listener makes for the session, and each one is the step every writer of the stored row's filter takes (storedFilterStep): a consumer gone by the time a correction is sent is left to the session's next registration, as the restart itself leaves it.", cause: causeConsumerMissingOffRelay},
	{file: "cmd/listener/session_relay.go", function: "sessionRelays.restartFailed", sentence: "session relay paused: the session has no consumer; its next registration creates one", cause: causeConsumerMissing},
	{file: "cmd/listener/session_relay.go", function: "consumerRestartLost", sentence: "consumerRestartLost: a session whose relay found no consumer had it made again by its next registration (sessionConsumerCounts.registered).", wrapped: true, cause: causeConsumerMissing},
	{file: "cmd/listener/session_relay.go", function: "sessionConsumerCounts", sentence: "A session is without its consumer from its relay's restart that found none (restartFailed's bus.ErrSessionConsumerNotFound) until something gives it one again or its relay leaves this listener: its next registration's consumer call (registered), a repair (repaired), a later restart of its relay that finds or makes one (started), or the relay's end here (left).", cause: causeConsumerMissing},
	{file: "cmd/listener/session_relay.go", function: "sessionRelays.probeNATS", sentence: "A read that fails without answering (probeUnknown), and a stored filter that cannot be read, send nothing and pause again: the backoff, or the next registration, probes again.", wrapped: true, noRepair: "the unchanged path tells the relay of the registration (registrationAnswer), as the full path does"},
	{file: "cmd/listener/session_relay.go", function: "sessionRelays.release", sentence: "A session whose record is gone has no owner at all, since no listener relays a session with no record: the naks of such a hand-over reach the consumer a lapsed record leaves standing, which holds those messages for the session's next registration, and are publishes the server drops where a stop or a reap took the consumer with the record; the run's line says both (relayCancelSessionGone, relayHandOverLines).", wrapped: true, noRepair: "a lapsed or deleted record: the compare-and-swap is lost"},
	{file: "internal/bus/kv.go", function: "KeyValue.Get", sentence: "The window the direct get leaves is one write wide and is closed without that decoding: a delete and a registration each repair the session's consumer from the bucket's newest record and row (cmd/listener's registeredTarget, which states what a copy behind costs that repair), and the session's next heartbeat registers again.", wrapped: true, cause: causeConsumerUnconfirmed},
	{file: "internal/bus/session_consumers.go", function: "SessionConsumers.Delete", sentence: "Dropping the consumer's pending start (RestartAtFloor) goes before the delete, and that order is what makes the delete final: a pending start left standing would have the next registration or relay retry undo the delete, since both Ensure and the next restart create a consumer they find missing at that pending start, whatever the caller asked for, and nothing would delete that consumer again, the session's entry being gone already.", noRepair: "the order of a delete, which deletes the entry, so the compare-and-swap is lost"},
	{file: "internal/bus/session_consumers.go", function: "SessionConsumers.create", sentence: "A target of the sequence after the stream's last would skip every message stored between the loss and the session's next registration (cmd/listener TestASessionThatDeregisteredBeforeAWholeLossComesBackAtTheStreamsFirstSequence).", noRepair: "a start the create does not choose"},
	{file: "internal/bus/session_fresh.go", function: "SessionConsumers.freshRestartAtFloor", sentence: "A session whose record selects no current, or whose current the server no longer holds, is ErrSessionConsumerNotFound, and the restart creates nothing: the session's next registration creates it (freshEnsure), as the fixed mode's restart leaves a consumer it finds missing with no pending start.", cause: causeConsumerMissing},
	{file: "internal/bus/session_resume.go", function: "SessionConsumers.resumeFloor", sentence: "Its next heartbeat tries again; a repair logs the failure (cmd/listener repairRegistered).", noRepair: "a 503 keeps nothing, and a repair's failure is the consumer unconfirmed"},
	{file: "internal/bus/stream.go", function: "InterestBucket", sentence: "A stopped row keeps its topics for the next registration, but names no listener and does not route delivery.", cause: causeInterestRowMoved},
	{file: "internal/bus/stream.go", function: "ReachesPrivateStreamSubject", sentence: "roles is what the session holds, as each controller role's own claim record says (store.Registry's controllerLaneRoles, which reads the record of every lane's role from the claim bucket rather than the listener's copy of the claims), so a session that lost the role loses the lane at its next registration.", cause: causePlanDiffers},
	{file: "internal/session/handler.go", function: "AgentHasRecord", sentence: "Its consumer delivers the message, or the consumer its next registration starts does.", cause: causeConsumerMissing},
	{file: "internal/session/known.go", function: "KnownSession.PrincipalRecorded", sentence: "A listener of an earlier build reads a record with both fields unknown and writes one without them, so a record such a listener rewrote reads as one whose principal nobody knows - not as one that names none - until the session's next registration through this build, and the handover gate refuses it.", cause: causeKnownRecordNotStored},
	{file: "internal/session/known.go", function: "KnownSessions.writeRecord", sentence: "Write through, as the session registry's Put does: the next heartbeat then finds this record whether or not the watcher has delivered it back yet, so the throttle holds from the first write rather than from the first watch event.", noRepair: "the full path's throttle: the unchanged path writes no known record"},
	{file: "internal/session/registry.go", function: "SessionEntry.ConsumerStart", sentence: "Only a registration writes this field (cmd/listener sessionEntryFromSubscribe), though, so a repair or a relay restart that creates the consumer below it leaves it above the consumer's real start until the session's next registration rewrites it.", cause: causeConsumerRecreated},
	{file: "internal/session/registry.go", function: "SessionEntry.ConsumerStart", sentence: "The consumer holds that message all the same and its relay delivers it, and once the next registration has rewritten the start, ConsumerHoldsStored answers that the consumer holds it.", cause: causeConsumerRecreated},
	{file: "internal/session/registry.go", function: "SessionEntry.ConsumerHoldsStored", sentence: "For a message on the session's own agent subject it says whether the listener holds the message until the consumer takes it (cmd/listener's agentSubjectNeedsDelivery and decideConsumerCopy), or acknowledges it for the consumer the session's next registration starts.", cause: causeConsumerMissing},
	{file: "internal/session/registry.go", function: "SessionRegistry.putClearingGap", sentence: "Until the session's next heartbeat (contracts.SessionHeartbeat, 90 s) registers it again, its relay stops (cmd/listener's sessionRelays.wanted relays only a record on consumer delivery), and a message sent to it stays on its consumer - or, where a reap took that consumer, in the stream for the one the registration creates at its resume point; the registration writes the full record and the relay delivers the message then (cmd/listener's TestARoleClaimOverAMissingRecordHoldsAMessageUntilTheHeartbeat).", cause: causeEntryWrittenByAnother},
	{file: "internal/session/registry.go", function: "SessionRegistry.PutClearingGap", sentence: "A record whose credential this writes as none recorded is a session whose scope every reader holds as unknown until a claim that lands, or the session's next registration, records one.", cause: causeEntryWrittenByAnother},
	{file: "internal/store/interest.go", function: "Interest", sentence: "The session's next registration merges into the stopped row as into any other (mergeForUpsert), so a process that resumes the session follows them again without naming them.", wrapped: true, cause: causeInterestRowMoved},
	{file: "internal/store/interest.go", function: "InterestPlan.LeftOut", sentence: "A row or a known-session record that still holds one, until the session's next registration, counts the session as no recipient for it (cmd/listener's recipientCounts).", cause: causeLeftOutTopic},
	{file: "internal/store/interest_writes.go", function: "ErrInterestPlanConflict", sentence: "Its caller plans again (PlanInterestAfterConflict), filters the session's consumer on the new plan and writes again, a bounded number of times (registrationPlanAttempts in cmd/listener, whose loop this error belongs to); past that the listener answers the bus-unavailable 503 and the plugin's next heartbeat registers again.", noRepair: "a 503 keeps nothing"},
	{file: "internal/store/interest_writes.go", function: "Registry.UpsertPlanned", sentence: "Planning again is the caller's, not this call's: the filter of the session's consumer is built from the plan, so a plan made here would store a row the filter was never set for, and the two would name different sets until the session's next heartbeat (InterestPlan, cmd/listener's subscribeHandler).", noRepair: "a design the code does not use: the caller plans"},
	{file: "internal/store/interest_writes.go", function: "mergeForUpsert", sentence: "The merged row keeps no topic reaching a private stream subject that is not the session's own, and holds them sorted (MergedTopics): a row stored before the listener refused such a topic is cleaned at the session's next registration.", cause: causePlanDiffers},
	{file: "internal/store/reaper.go", function: "Registry.Reap", sentence: "A row it stops keeps the session's subscriptions (keptTopics) for its next registration.", cause: causeInterestRowMoved},
	{file: "internal/store/reaper.go", function: "Registry.ReapRoleClaims", sentence: "A marked claim is freed one live window after its last renewal and not at once, and that window is load-bearing: a holder whose claim names its process and a hand-back marked wrongly claims the role again at its next heartbeat and has it back, the record that grant writes carrying no mark (SetRoleWithPrevious).", noRepair: "a claim taken again through the role route, which no registration path changes"},
	{file: "internal/store/role_claim_repair.go", function: "RoleClaimRepairBound", sentence: "A claim the copy lost is back within the bound, and its holder's next heartbeat renews it within one heartbeat more, so the claim is renewed again before the live window its last renewal opened ends and before another session may take the role.", noRepair: "the renewal runs on both paths"},
	{file: "internal/store/role_renewal.go", function: "Registry.RenewRoleClaims", sentence: "Where both requests stamped one clock, that time is no later than the newest registration's, and the claim reads as no longer renewed at most that request's own duration before the holder's newest registration lapses: the side that never refuses a claimant the lookup has told the holder is gone, and the holder's next heartbeat (contracts.SessionHeartbeat, 90 s, against contracts.SessionLiveWindow, 300 s) stamps it again.", noRepair: "the renewal runs on both paths"},
	{file: "internal/store/role_renewal.go", function: "Registry.RenewRoleClaims", sentence: "A claim nothing has renewed so is adopted by the first registration of its session that states a process: a claim standing at a deploy, whose holder's next heartbeat adopts it, and a session pod's claim of its launch role, which the pod's role claimer writes naming no process for the session the pod's agent registered.", noRepair: "the renewal that adopts the claim runs on both paths"},
	{file: "internal/store/role_renewal.go", function: "Registry.ReleaseRefusedRoleClaims", sentence: "Each release is forced and frees the claim it read (releaseReadRoleClaim): a claim granted to the session again after that read is left standing, as one granted a moment after the delete is, and the next registration's release, which reads it, frees it.", noRepair: "the release runs on both paths"},
	{file: "internal/store/role_renewal.go", function: "Registry.ReleaseRefusedRoleClaims", sentence: "A role the row named was read once already, so the scan leaves it alone, whatever that release did: a grant made since that read is the next registration's, as it is where the copy names the role, and a release that failed is already the error.", noRepair: "the release runs on both paths"},
	{file: "internal/store/role_renewal.go", function: "Registry.renewRoleClaim", sentence: "The next registration renews the claim that stands, if it is still this session's.", noRepair: "the renewal runs on both paths"},
	{file: "internal/store/role_renewal.go", function: "Registry.RenewalFailedWithin", sentence: "A failure of the process the claim names is cleared by that process's next registration that renews the claim.", wrapped: true, noRepair: "the renewal runs on both paths"},
}

// TestEveryRepairLeftToTheNextRegistrationHasACause holds repairMentions to the production code
// it lists. A registration that takes the unchanged path makes none of the repairs a full
// registration makes, so every place where the code leaves a repair to a session's next
// registration or heartbeat is either a cause of a full registration (registrationCauses), which
// sends that registration to the full path, or says why it leaves no repair.
//
// It runs both mention searches, the phrase on one line and the phrase wrapped across a // line
// break, over the non-test Go files of cmd/listener, internal/session, internal/store and
// internal/bus in the module directory above this package's. Under Bazel that is the target's
// runfiles, which hold only the files its data declares (//packages/envoy:tree), so it reads no
// file of the checkout the target does not declare. It keys each
// mention as repairMention does, by its file, the declaration that encloses it (a function,
// Type.Method, a type, Type.Field, or a const or var) and its sentence: the comment's lines with
// the comment markers taken off, joined and with their runs of white space made one space, cut at
// the period and space before the phrase and after it; or, for a mention in a string, the string.
//
// It fails for a mention repairMentions holds no row of, for a row whose mention is gone, for a row
// that names neither a cause nor a reason, or both, and for a cause registrationCauses does not
// hold. It also fails for a line where the search finds a mention that no comment or string of the
// parsed file holds, so a mention the keying misses cannot pass unseen.
func TestEveryRepairLeftToTheNextRegistrationHasACause(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	found := map[repairMentionKey][]string{}
	read := 0
	for _, pkg := range repairMentionPackages {
		names, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pkg), "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			file := pkg + "/" + filepath.Base(name)
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			read++
			for _, mention := range repairMentionsIn(t, name, file) {
				found[mention.key] = append(found[mention.key], file+":"+strconv.Itoa(mention.line))
			}
		}
	}
	if read == 0 {
		t.Fatalf("the search read no file under %s", root)
	}

	causes := map[registrationCause]bool{}
	for _, entry := range registrationCauses {
		causes[entry.cause] = true
	}
	rows := map[repairMentionKey]int{}
	for _, row := range repairMentions {
		key := repairMentionKey{row.file, row.function, row.sentence, row.wrapped}
		rows[key]++
		switch {
		case row.cause == 0 && row.noRepair == "":
			t.Errorf("repairMentions row %s maps the mention to no cause and to no reason it leaves no repair", key)
		case row.cause != 0 && row.noRepair != "":
			t.Errorf("repairMentions row %s maps the mention both to a cause and to a reason it leaves no repair (%q)", key, row.noRepair)
		case row.cause != 0 && !causes[row.cause]:
			t.Errorf("repairMentions row %s maps the mention to cause %d, which registrationCauses does not hold", key, row.cause)
		}
	}
	for _, key := range sortedRepairMentionKeys(found) {
		if extra := len(found[key]) - rows[key]; extra > 0 {
			t.Errorf("a repair left to the next registration at %s has no row in repairMentions (%d of %d mentions keyed so): %s",
				strings.Join(found[key], ", "), extra, len(found[key]), key)
		}
	}
	for _, key := range sortedRepairMentionKeys(rows) {
		if gone := rows[key] - len(found[key]); gone > 0 {
			t.Errorf("repairMentions holds %d row(s) whose mention the code no longer has: %s", gone, key)
		}
	}
}

// foundRepairMention is one mention the search found: its key and the line the phrase starts on.
type foundRepairMention struct {
	key  repairMentionKey
	line int
}

// repairMentionsIn is every mention in the Go file at path, which is file in the module. It fails
// the test for a line on which either search finds more mentions than the comments and strings
// the keying reads hold.
func repairMentionsIn(t *testing.T, path, file string) []foundRepairMention {
	t.Helper()
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, path, source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var mentions []foundRepairMention
	for _, group := range parsed.Comments {
		mentions = append(mentions, commentRepairMentions(fset, parsed, file, group)...)
	}
	ast.Inspect(parsed, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatalf("unquote the string at %s:%d: %v", file, fset.Position(literal.Pos()).Line, err)
		}
		for range repairMentionPhrase.FindAllStringIndex(value, -1) {
			mentions = append(mentions, foundRepairMention{
				key:  repairMentionKey{file: file, function: enclosingDeclaration(parsed, literal.Pos()), sentence: value},
				line: fset.Position(literal.Pos()).Line,
			})
		}
		return true
	})

	// Both searches as the lines read them, against what the keying found on each line.
	searched := map[[2]int]int{}
	for index, line := range strings.Split(string(source), "\n") {
		if n := len(repairMentionPhrase.FindAllStringIndex(line, -1)); n > 0 {
			searched[[2]int{index + 1, 0}] += n
		}
	}
	for _, match := range repairMentionWrap.FindAllIndex(source, -1) {
		searched[[2]int{1 + strings.Count(string(source[:match[0]]), "\n"), 1}]++
	}
	keyed := map[[2]int]int{}
	for _, mention := range mentions {
		wrapped := 0
		if mention.key.wrapped {
			wrapped = 1
		}
		keyed[[2]int{mention.line, wrapped}]++
	}
	for at, n := range searched {
		if keyed[at] < n {
			how := "on one line"
			if at[1] == 1 {
				how = "wrapped across a // line break"
			}
			t.Errorf("%s:%d holds %d mention(s) %s, and the comments and strings the keying reads hold %d there", file, at[0], n, how, keyed[at])
		}
	}
	return mentions
}

// commentRepairMentions is every mention in group: the phrase in the group's lines joined by one
// space, each line with its comment marker and its surrounding white space taken off, so a phrase
// broken across two // lines is found as one, and marked wrapped.
func commentRepairMentions(fset *token.FileSet, parsed *ast.File, file string, group *ast.CommentGroup) []foundRepairMention {
	var lines []string
	var lineNumbers []int
	for _, comment := range group.List {
		first := fset.Position(comment.Slash).Line
		text := comment.Text
		if rest, ok := strings.CutPrefix(text, "//"); ok {
			lines = append(lines, strings.TrimSpace(rest))
			lineNumbers = append(lineNumbers, first)
			continue
		}
		text = strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
		for index, line := range strings.Split(text, "\n") {
			lines = append(lines, strings.TrimSpace(line))
			lineNumbers = append(lineNumbers, first+index)
		}
	}
	// starts[i] is where line i begins in joined.
	starts := make([]int, len(lines))
	var joined strings.Builder
	for index, line := range lines {
		if index > 0 {
			joined.WriteByte(' ')
		}
		starts[index] = joined.Len()
		joined.WriteString(line)
	}
	text := joined.String()
	lineAt := func(offset int) int {
		index, _ := slices.BinarySearch(starts, offset+1)
		return index - 1
	}
	var mentions []foundRepairMention
	for _, match := range repairMentionPhrase.FindAllStringIndex(text, -1) {
		first, last := lineAt(match[0]), lineAt(match[1]-1)
		mentions = append(mentions, foundRepairMention{
			key: repairMentionKey{
				file:     file,
				function: enclosingDeclaration(parsed, group.Pos()),
				sentence: sentenceAround(text, match[0], match[1]),
				wrapped:  first != last,
			},
			line: lineNumbers[first],
		})
	}
	return mentions
}

// sentenceAround is the sentence of text that holds text[from:to]: from just after the last period
// and space before it to the first period followed by a space, or the end, after it, with its runs
// of white space made one space.
func sentenceAround(text string, from, to int) string {
	start := strings.LastIndex(text[:from], ". ")
	if start < 0 {
		start = 0
	} else {
		start += 2
	}
	end := len(text)
	if stop := strings.Index(text[to:], ". "); stop >= 0 {
		end = to + stop + 1
	}
	return strings.Join(strings.Fields(text[start:end]), " ")
}

// enclosingDeclaration names the top-level declaration of parsed that holds pos, its doc comment
// included: a function, Type.Method for a method, the name of a type, const or var, and Type.Field
// for a field of a struct type (Type.Method for a method of an interface type). The doc comment of
// a declaration of one type, const or var names that one. A position outside every declaration,
// and one in a group of several that none of them holds, is named by nothing.
func enclosingDeclaration(parsed *ast.File, pos token.Pos) string {
	at := sourcePosition{pos}
	for _, declared := range parsed.Decls {
		switch decl := declared.(type) {
		case *ast.FuncDecl:
			if !at.in(decl) && !at.inComment(decl.Doc) {
				continue
			}
			if decl.Recv == nil || len(decl.Recv.List) == 0 {
				return decl.Name.Name
			}
			return receiverTypeName(decl.Recv.List[0].Type) + "." + decl.Name.Name
		case *ast.GenDecl:
			if !at.in(decl) && !at.inComment(decl.Doc) {
				continue
			}
			for _, spec := range decl.Specs {
				if name := specDeclaration(spec, at); name != "" {
					return name
				}
			}
			if len(decl.Specs) == 1 {
				return specName(decl.Specs[0])
			}
			return ""
		}
	}
	return ""
}

// sourcePosition is a position of a parsed file, and which nodes and comments hold it.
type sourcePosition struct{ pos token.Pos }

func (p sourcePosition) in(node ast.Node) bool { return node.Pos() <= p.pos && p.pos < node.End() }

func (p sourcePosition) inComment(group *ast.CommentGroup) bool { return group != nil && p.in(group) }

// specDeclaration names spec when it holds at, its doc and line comments included, and is empty
// otherwise.
func specDeclaration(spec ast.Spec, at sourcePosition) string {
	switch s := spec.(type) {
	case *ast.ValueSpec:
		if at.in(s) || at.inComment(s.Doc) || at.inComment(s.Comment) {
			return s.Names[0].Name
		}
	case *ast.TypeSpec:
		if !at.in(s) && !at.inComment(s.Doc) && !at.inComment(s.Comment) {
			return ""
		}
		var fields *ast.FieldList
		switch typ := s.Type.(type) {
		case *ast.StructType:
			fields = typ.Fields
		case *ast.InterfaceType:
			fields = typ.Methods
		}
		if fields != nil {
			for _, field := range fields.List {
				if at.in(field) || at.inComment(field.Doc) || at.inComment(field.Comment) {
					if len(field.Names) > 0 {
						return s.Name.Name + "." + field.Names[0].Name
					}
					return s.Name.Name + "." + receiverTypeName(field.Type)
				}
			}
		}
		return s.Name.Name
	}
	return ""
}

// specName is the name spec declares: a type's, or the first of a const or var spec's names.
func specName(spec ast.Spec) string {
	switch s := spec.(type) {
	case *ast.ValueSpec:
		return s.Names[0].Name
	case *ast.TypeSpec:
		return s.Name.Name
	}
	return ""
}

// receiverTypeName is the name of the type expr names, with a pointer and type arguments taken
// off.
func receiverTypeName(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.SelectorExpr:
			return e.Sel.Name
		case *ast.Ident:
			return e.Name
		default:
			return fmt.Sprintf("%T", expr)
		}
	}
}

// sortedRepairMentionKeys is the keys of keyed in a stable order, for messages that read the same
// at each run.
func sortedRepairMentionKeys[V any](keyed map[repairMentionKey]V) []repairMentionKey {
	keys := make([]repairMentionKey, 0, len(keyed))
	for key := range keyed {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b repairMentionKey) int { return strings.Compare(a.String(), b.String()) })
	return keys
}
