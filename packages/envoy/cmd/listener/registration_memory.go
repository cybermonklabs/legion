package main

import (
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/listenerwire"
)

// registrationCause is one cause that sends a session's registration to the full path: a change
// of what the session asks, or a repair a full registration makes, which the registration this
// listener keeps of the session no longer holds. Each is a member of registrationCauses.
type registrationCause int

const (
	causeFieldChanged registrationCause = iota + 1
	causePrincipalChanged
	causeAdmissionMoved
	causeNothingKept
	causeEntryWrittenByAnother
	causeInterestRowMoved
	causeKnownRecordNotStored
	causePlanDiffers
	causeReturnFromUnresponsive
	causeGrantRefused
	causeWarningsDiffer
	causeFilterUnconfirmed
	causeConsumerMissing
	causeConsumerMissingOffRelay
	causeConsumerRecreated
	causeConsumerDeletedAndCreated
	causeConsumerUnconfirmed
	causeDeleteRepairUnanswered
	causeDeleteRepairReadFailed
	causeFormerHolderUnnarrowed
	causeLeftOutTopic
	causeInterestRowHeld
)

// causeReach is how a cause reaches the listener that answers the session's registrations, one
// bit for each way: by a revision that listener compares at each registration (the entry's by its
// compare-and-swap, the interest row's in its cache, the known record's by the fence), in the task
// that holds the machine's durable binding and relays the session (local), or by the decision's own
// read at each registration.
type causeReach uint8

const (
	reachRevision causeReach = 1 << iota
	reachLocal
	reachDecision
)

// registrationCauseEntry is one member of registrationCauses: the cause, what it is, where it
// arises, and how it reaches the answering listener.
type registrationCauseEntry struct {
	cause   registrationCause
	what    string
	arises  string
	reaches causeReach
}

// registrationCauses is every cause of a full registration, one entry for each.
var registrationCauses = []registrationCauseEntry{
	{cause: causeFieldChanged, what: "a request field of the full-path class changed, or plugin or plugin_version changed while delivery.consumer is false, or delivery.resume names a stream other than the kept answer's, which the full path answers a gap",
		arises: "the request (subscribeFieldClasses, keptRegistration.resumesAnotherStream)", reaches: reachDecision},
	{cause: causePrincipalChanged, what: "the principal, the token's projects or its broker mark changed, or the known record's scope is not the token's projects",
		arises: "requestPrincipal, registeringProjects, brokerCaller, session.Admission.Holds", reaches: reachDecision},
	{cause: causeAdmissionMoved, what: "the admission does not hold, or the known record's leader no longer stands at the admission's revision: another principal's admission and its clear among them",
		arises: "session.KnownSessions.AdmitRegistration and LeaderHoldsAdmission, read last", reaches: reachDecision},
	{cause: causeNothingKept, what: "nothing kept: a first registration, a listener restart, a mark, a 503 after registrationPlanAttempts, any answer but 200",
		arises: "the listener's own memory of the session", reaches: reachLocal},
	{cause: causeEntryWrittenByAnother, what: "the entry written by another writer: a role claim's PutClearingGap, an edge renewal, a gap mark set or cleared, a delete or a reap on any listener, a lapse",
		arises: "session.SessionRegistry's other writes and deletes", reaches: reachRevision},
	{cause: causeInterestRowMoved, what: "the interest row moved: an unsubscribe, an admin delete, a claim's or a takeover's SetRoleWithPrevious, an edge prune, another listener's registration, the interest reaper's stop",
		arises: "those writers of the interest bucket", reaches: reachRevision},
	{cause: causeKnownRecordNotStored, what: "the known record not stored: ErrRecordStands or ErrKnownSessionsUnavailable at the last full registration, or a principal an earlier build left unrecorded",
		arises: "answerRegistration, handoverRefusal", reaches: reachLocal | reachDecision | reachRevision},
	{cause: causePlanDiffers, what: "the plan from the cache differs: a controller lane lost by a freed claim, a private-subject topic, a left-out topic, the edge's hold",
		arises: "store.Registry's planning (controllerLaneRoles, mergeForUpsert), planWithoutLeftOut, edgeTopicHold.holdPlan", reaches: reachDecision},
	{cause: causeReturnFromUnresponsive, what: "a return from unresponsive",
		arises: "the session copy's Lookup", reaches: reachDecision},
	{cause: causeGrantRefused, what: "the delivery grant refused",
		arises: "sessionDelivery.grantRefused", reaches: reachDecision},
	{cause: causeWarningsDiffer, what: "the uncaptured warnings the held subjects give differ from the kept answer's, either way",
		arises: "bus.Client.DeployedStreamCaptures", reaches: reachDecision},
	{cause: causeFilterUnconfirmed, what: "a consumer filter write whose fence ends unconfirmed: left unjudged, on an older interest row, the session's lock not free, or a step that did not answer, an unsubscribe's or the admin route's refollow and the unsubscribe route's retry among them",
		arises: "any listener's settle, refollow, takeover narrowing, repair or relay settle (fenceFilterWrite, storedFilterWrite)", reaches: reachRevision | reachLocal},
	{cause: causeConsumerMissing, what: "the consumer missing at the relay: paused with no consumer, a grant refused at a restart, an edge run ended with no admission, a run that ended",
		arises: "the relay, which runs only in the task that holds the durable binding (sessionRelays.restartFailed, relayRun.ended)", reaches: reachLocal},
	{cause: causeConsumerMissingOffRelay, what: "the consumer missing, met outside the relay: a filter step that finds no consumer, or a delete's repair whose Ensure was answered with an error",
		arises: "any listener (storedFilterStep; repairRegistered after tryDelete)", reaches: reachRevision},
	{cause: causeConsumerRecreated, what: "the consumer created again at a new start: RestartAtFloor or RestartAtFloorDroppingRequests in the relay, or a repair's create after a registration",
		arises: "the relay in the binding task; the registering listener, whose entry write moves the revision", reaches: reachLocal | reachRevision},
	{cause: causeConsumerDeletedAndCreated, what: "the consumer deleted and created again by another listener's session reaper, clean stop, consumer sweep or retry by name",
		arises: "the repairing listener (tryDelete, repairRegistered), whose rewrite of the entry follows the create (rewriteAfterDelete, sessionRewrites)", reaches: reachLocal | reachRevision},
	{cause: causeConsumerUnconfirmed, what: "the consumer unconfirmed by the registration's own repair: its read failed, its Ensure failed or did not answer, its read found no record or a row below the one written, or it made none because the consumer's create was still in flight when the registration answered (the create's landing repairs the consumer, and a create that fails keeps its start for the registration after it, keptCreate)",
		arises: "the registering listener, in its own full registration (confirmRegistered, or sendCreate for a create still in flight)", reaches: reachLocal | reachRevision},
	{cause: causeDeleteRepairUnanswered, what: "a repair after a delete whose Ensure did not answer",
		arises: "any listener's session reaper, clean stop, consumer sweep or retry by name (tryDelete), whose repair asks for the entry's rewrite (repairRegistered, sessionRewrites)", reaches: reachRevision},
	{cause: causeDeleteRepairReadFailed, what: "a repair after a delete whose read of its target failed, or found no record on a replica that lags",
		arises: "any listener's session reaper, clean stop, consumer sweep or retry by name (registeredTarget), whose repair asks for the entry's rewrite (repairRegistered, sessionRewrites)", reaches: reachRevision},
	{cause: causeFormerHolderUnnarrowed, what: "a former holder's consumer filter left unnarrowed by a takeover",
		arises: "the claimant's listener (narrowFormerHolder), for a former holder another listener may answer", reaches: reachRevision},
	{cause: causeLeftOutTopic, what: "a left-out topic in the stored row or record, which an earlier build stored",
		arises: "storedRowFilter, skipLeftOutInterest, carriedFor", reaches: reachRevision | reachDecision},
	{cause: causeInterestRowHeld, what: "a rebuild of the session's consumer filter held over an interest row the bucket lost or this build cannot decode",
		arises: "any listener's held rebuild (holdForMissingRow), which marks the session and asks for the entry's rewrite (filterUnconfirmed, sessionRewrites)", reaches: reachLocal | reachRevision},
}

// subscribeFieldClass is what a field of POST /v1/interests/subscribe's body
// (listenerwire.SubscribeRequest, SubscribeDelivery and SubscribeResume) does to the path the
// registration takes. Each field has one class (subscribeFieldClasses).
type subscribeFieldClass int

const (
	// fieldFullPathCause is a field whose change sends the registration to the full path.
	fieldFullPathCause subscribeFieldClass = iota + 1
	// fieldRidesEntryWrite is a field only the session entry holds, which the one write of an
	// unchanged registration carries.
	fieldRidesEntryWrite
	// fieldRidesEntryWriteWhileConsumer rides the one write while delivery.consumer is true, and is
	// a full-path cause while it is false.
	fieldRidesEntryWriteWhileConsumer
	// fieldNoChange is a field whose change is no change of the registration: the session's key,
	// the resume point, and holder_epochs, which the renewal of either path weighs as the request
	// states it. A resume point that names a stream other than the kept answer's is still a
	// full-path cause, compared with that answer rather than with the last request
	// (keptRegistration.resumesAnotherStream).
	fieldNoChange
	// fieldHolder holds fields of their own, each classed one by one.
	fieldHolder
	// fieldRefusedBeforeEitherPath is a field the route refuses before either path runs.
	fieldRefusedBeforeEitherPath
)

// subscribeFieldClasses is the class of each field of the subscribe body, by its JSON path from
// listenerwire.SubscribeRequest.
var subscribeFieldClasses = map[string]subscribeFieldClass{
	"session_id":                fieldNoChange,
	"dir":                       fieldFullPathCause,
	"topics":                    fieldFullPathCause,
	"port":                      fieldRefusedBeforeEitherPath,
	"title":                     fieldFullPathCause,
	"capabilities":              fieldFullPathCause,
	"self_subscribed":           fieldRidesEntryWrite,
	"host":                      fieldRidesEntryWrite,
	"machine_label":             fieldRidesEntryWrite,
	"tmux_place":                fieldRidesEntryWrite,
	"plugin":                    fieldRidesEntryWriteWhileConsumer,
	"plugin_version":            fieldRidesEntryWriteWhileConsumer,
	"client_instance_id":        fieldFullPathCause,
	"holder_epochs":             fieldNoChange,
	"delivery":                  fieldHolder,
	"delivery.consumer":         fieldFullPathCause,
	"delivery.epoch":            fieldFullPathCause,
	"delivery.resume":           fieldNoChange,
	"delivery.resume.stream_id": fieldNoChange,
	"delivery.resume.seq":       fieldNoChange,
}

// registrationMemorySize is how many distinct sessions the listener's memory of full registrations
// holds: each session whose registration it keeps, and each session for which a full registration
// left a cause generation behind, counted once, whether or not that registration is still running.
// It is what bounds that memory by the sessions still registered with this listener.
func (d *listenerDeps) registrationMemorySize() int {
	if d.consumers == nil {
		return 0
	}
	m := &d.consumers.registrations
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

// keptRegistration is the last complete registration, with the two revisions its heartbeat
// compares. Its entry carries the stored gap mark and the immutable unknown JSON fields; projects
// and brokerToken are the credential the registration's token presented, which the entry records.
type keptRegistration struct {
	body        listenerwire.SubscribeRequest
	principal   string
	projects    []string
	brokerToken bool
	machineID   string
	registered  registeredSession
	uncaptured  map[string]struct{}
}

type registrationState struct {
	generation uint64
	kept       *keptRegistration
}

// registrationMemory holds one state per session, including registrations still in flight.
// Marks invalidate an in-flight generation without allocating state for an unremembered session.
type registrationMemory struct {
	mu       sync.Mutex
	sessions map[string]registrationState
}

var registrationGeneration atomic.Uint64

func (m *registrationMemory) begin(sessionID string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions == nil {
		m.sessions = make(map[string]registrationState)
	}
	generation := registrationGeneration.Add(1)
	m.sessions[sessionID] = registrationState{generation: generation}
	return generation
}

func (m *registrationMemory) get(sessionID string) (*keptRegistration, uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.sessions[sessionID]
	return state.kept, state.generation
}

// mark drops the retained registration and invalidates a full registration still in flight, for a
// session a cause of registrationCauses has met.
func (m *registrationMemory) mark(sessionID string) {
	m.mu.Lock()
	delete(m.sessions, sessionID)
	m.mu.Unlock()
}

// forgetGeneration drops only the state the request first saw, never a later overlapping
// registration's result.
func (m *registrationMemory) forgetGeneration(sessionID string, generation uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions[sessionID].generation == generation {
		delete(m.sessions, sessionID)
	}
}

func (m *registrationMemory) clear() {
	m.mu.Lock()
	clear(m.sessions)
	m.mu.Unlock()
}

func (m *registrationMemory) finish(sessionID string, generation uint64, kept *keptRegistration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions[sessionID].generation != generation {
		return
	}
	if kept == nil {
		if m.sessions[sessionID].kept == nil {
			delete(m.sessions, sessionID)
		}
		return
	}
	m.sessions[sessionID] = registrationState{generation: generation, kept: kept}
}

func (m *registrationMemory) written(sessionID string, generation, revision uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.sessions[sessionID]
	if state.generation != generation || state.kept == nil {
		return
	}
	kept := *state.kept
	kept.registered.entryRevision = revision
	state.kept = &kept
	m.sessions[sessionID] = state
}

// sameRequest compares only fields whose changes need a full registration. The entry-only
// fields and resume point ride the heartbeat, but for a resume point of another stream, which
// resumesAnotherStream reads; plugin identity also decides unasked delivery.
func (k *keptRegistration) sameRequest(body listenerwire.SubscribeRequest) bool {
	before, now := subscribeDelivery(k.body), subscribeDelivery(body)
	return slices.Equal(k.body.Topics, body.Topics) &&
		k.body.Dir == body.Dir && k.body.Title == body.Title &&
		slices.Equal(k.body.Capabilities, body.Capabilities) &&
		k.body.ClientInstanceID == body.ClientInstanceID &&
		before.Consumer == now.Consumer && before.Epoch == now.Epoch &&
		(now.Consumer || k.body.Plugin == body.Plugin && k.body.PluginVersion == body.PluginVersion)
}

func subscribeDelivery(body listenerwire.SubscribeRequest) listenerwire.SubscribeDelivery {
	if body.Delivery == nil {
		return listenerwire.SubscribeDelivery{}
	}
	return *body.Delivery
}
