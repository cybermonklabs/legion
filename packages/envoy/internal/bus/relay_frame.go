package bus

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	RelayHeaderSubject      = "Envoy-Subject"
	RelayHeaderScopeSubject = "Envoy-Scope-Subject"
	RelayHeaderProjects     = "Envoy-Projects"
	RelayHeaderStreamSeq    = "Envoy-Stream-Seq"
	RelayHeaderStreamID     = "Envoy-Stream-Id"
	RelayHeaderDelivered    = "Envoy-Delivered"
	RelayHeaderStoredAt     = "Envoy-Stored-At"
	RelayHeaderGap          = "Envoy-Gap"
	RelayHeaderGapReason    = "Envoy-Gap-Reason"
	RelayHeaderGapStreamID  = "Envoy-Gap-Stream-Id"
	RelayHeaderGapStreamSeq = "Envoy-Gap-Stream-Seq"
)

type RelayGapReason uint8

const (
	RelayGapRetention RelayGapReason = iota
	RelayGapRepositoryWithheld
	RelayGapReasonCount
)

var relayGapReasonNames = [RelayGapReasonCount]string{RelayGapRepositoryWithheld: "repository_withheld"}

func (r RelayGapReason) Name() string { return relayGapReasonNames[r] }

// JoinRelayGap is the reason one frame marks for a gap of reason next where it marks one of reason
// already (marked): the stream's retention gap over any other.
func JoinRelayGap(marked bool, reason, next RelayGapReason) RelayGapReason {
	if marked && reason == RelayGapRetention {
		return reason
	}
	return next
}

// RelayGapOf reads the gap mark of a relay frame's header: whether it marks a gap, and its reason.
func RelayGapOf(header nats.Header) (bool, RelayGapReason) {
	if header.Get(RelayHeaderGap) != "true" {
		return false, RelayGapRetention
	}
	if header.Get(RelayHeaderGapReason) == RelayGapRepositoryWithheld.Name() {
		return true, RelayGapRepositoryWithheld
	}
	return true, RelayGapRetention
}

// MarkRelayGap marks header with a gap of reason, as RelayFrameHeader writes one.
func MarkRelayGap(header nats.Header, reason RelayGapReason) {
	header.Set(RelayHeaderGap, "true")
	if name := reason.Name(); name != "" {
		header.Set(RelayHeaderGapReason, name)
	} else {
		header.Del(RelayHeaderGapReason)
	}
}

func RelayFrameHeader(subject string, seq uint64, streamID string, delivered uint64, storedAt time.Time, gap bool, gapReason RelayGapReason) nats.Header {
	header := nats.Header{}
	header.Set(RelayHeaderSubject, subject)
	header.Set(RelayHeaderStreamSeq, strconv.FormatUint(seq, 10))
	header.Set(RelayHeaderStreamID, streamID)
	header.Set(RelayHeaderDelivered, strconv.FormatUint(delivered, 10))
	header.Set(RelayHeaderStoredAt, storedAt.UTC().Format(time.RFC3339Nano))
	if gap {
		MarkRelayGap(header, gapReason)
	}
	return header
}

// MarkRelayScope names scope in header's RelayHeaderScopeSubject, as the relay writes it on the
// frame of a copy whose scope subject RelayFrameSubjects gives; an empty scope names none.
func MarkRelayScope(header nats.Header, scope string) {
	if scope != "" {
		header.Set(RelayHeaderScopeSubject, scope)
	}
}

// RelayFrameSubjects is the subject the relay shows a copy stored on stored under, in
// RelayHeaderSubject, and the scope subject it names in RelayHeaderScopeSubject, "" for none.
// origin is the copy's first-read subject: stored, or the Envoy-Origin-Subject that KeepOf trusts on
// it. A copy on a per-session form is shown under the agent subject of the session the form names,
// with the form as its scope subject. A copy whose trusted origin is a per-session form, an agent
// subject, a Slack subject, or a role subject or kept role lane that names a project is shown under
// stored, with that origin as its scope subject. Any other copy is shown under stored and names none.
func RelayFrameSubjects(stored, origin string) (shown, scope string) {
	if form, ok := contracts.PerSessionFormOf(stored); ok {
		return contracts.LegacyAgentSubject(form.Session), stored
	}
	if origin != stored && isRelayScopeSubject(origin) {
		return stored, origin
	}
	return stored, ""
}

func isRelayScopeSubject(subject string) bool {
	if !ConcreteSubject(subject) {
		return false
	}
	if _, ok := contracts.PerSessionFormOf(subject); ok {
		return true
	}
	if _, slack := contracts.SubjectSlackChannel(subject); slack {
		return true
	}
	if _, _, kept := ParseKeptRoleSubject(subject); kept || strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
		return len(contracts.SubjectProjects(subject)) > 0
	}
	rest, agent := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	if !agent || IsTaskSubagentAgentTopic(subject) {
		return false
	}
	token, session, scoped := strings.Cut(rest, ".")
	if !scoped {
		return true
	}
	project, _, _ := contracts.SubjectProject(subject)
	return !strings.Contains(session, ".") && project == token
}

// RelayFrameCopy is the stored subject and the origin of a copy that RelayFrameSubjects shows under
// shown with the scope subject scope, "" for none, and whether a relay can write that pair at all.
// Two copies have the pair of a session's agent subject and its own per-session form: one stored on
// the form, which RelayFrameCopy answers, and one stored on the agent subject whose trusted origin
// is the form, as a message handed from the session to another and back is. Both name the same
// session, projects and repository.
func RelayFrameCopy(shown, scope string) (stored, origin string, writes bool) {
	stored, origin = shown, scope
	switch form, ok := contracts.PerSessionFormOf(scope); {
	case scope == "":
		origin = shown
	case ok && contracts.LegacyAgentSubject(form.Session) == shown:
		stored = scope
	case !originHeaderTrusted(shown):
		return "", "", false
	}
	gotShown, gotScope := RelayFrameSubjects(stored, origin)
	if gotShown != shown || gotScope != scope {
		return "", "", false
	}
	return stored, origin, true
}

var relayFrameHeaderBase, relayScopeLineBytes = largestRelayFrameHeader()

func largestRelayFrameHeader() (base, scopeLine int) {
	longest := RelayGapRetention
	for reason := range RelayGapReasonCount {
		if len(reason.Name()) > len(longest.Name()) {
			longest = reason
		}
	}
	latest := time.Date(9999, time.December, 31, 23, 59, 59, 999_999_999, time.UTC)
	header := RelayFrameHeader("", math.MaxUint64, strings.Repeat("f", StreamIDBytes), math.MaxUint64, latest, true, longest)
	base = MessageBytes(&nats.Msg{Header: header})
	const scope = "s"
	MarkRelayScope(header, scope)
	return base, MessageBytes(&nats.Msg{Header: header}) - base - len(scope)
}

const StreamIDBytes = 32

// RelayFrameHeaderBytes is the largest header block the relay writes on a frame of a message
// stored on subject with no trusted origin.
func RelayFrameHeaderBytes(subject string) int {
	shown, scope := RelayFrameSubjects(subject, subject)
	if scope == "" {
		return relayFrameHeaderBase + len(shown)
	}
	return relayFrameHeaderBase + len(shown) + relayScopeLineBytes + len(scope)
}
