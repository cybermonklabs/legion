package supervise

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// EndCauseKind names why a claim's session last ended. A failed start, a lost process, a voluntary exit and a
// requested end are four different ends: a reader tells a launch that never came up from a running agent that
// died, from an agent that left on its own, from one the operator, the controller or the daemon asked to end.
type EndCauseKind string

const (
	// EndRequested is an end someone asked for: an end, a stop, a close, a fresh session, a pause or the
	// project release, and the daemon's own end of a start whose work left or of a process it replaces.
	EndRequested EndCauseKind = "requested"
	// EndVoluntaryExit is the agent's own report of its exit.
	EndVoluntaryExit EndCauseKind = "voluntary_exit"
	// EndProcessLoss is a process that ended after its agent said it was ready, without anyone asking.
	EndProcessLoss EndCauseKind = "process_loss"
	// EndFailedStart is a launch that produced no ready agent: a launch refused, a process that died before
	// ready, or an agent that never registered or never said it was ready.
	EndFailedStart EndCauseKind = "failed_start"
)

// EndCause is the cause of the claim's last end. Every end writes it, whether or not the end cut a turn or
// background work off (EndedWork records only what an end cut off), and a later end replaces it.
type EndCause struct {
	Kind EndCauseKind `json:"kind"`
	// Request names the request a requested end acted on: end, stop, close, retire unlaunched spawn, fresh
	// session, pause or project release.
	Request string `json:"request,omitempty"`
	// By names what asked for a requested end: operator, controller or daemon.
	By string `json:"by,omitempty"`
	// Reason is the reason a requested end's request carried, the reason an agent gave for its exit, or the
	// death or start failure a lost process or a failed start was recorded with.
	Reason string `json:"reason,omitempty"`
	// Generation is the launch generation whose end this is.
	Generation uint64    `json:"generation"`
	At         time.Time `json:"at"`
}

// askedEnd is the end a request asks for, which the end it makes records (Machine.ended).
func askedEnd(ev Event) *EndCause {
	name, _ := requestName(ev)
	asked := EndCause{Kind: EndRequested, Request: name, By: string(AskedByDaemon)}
	switch ev := ev.(type) {
	case RequestEnd:
		asked.Reason = ev.Reason
		switch {
		case ev.ProjectRelease:
			asked.Request = "project release"
		case ev.Pause != 0:
			asked.Request = "pause"
		}
	case RequestStop:
		asked.By, asked.Reason = string(ev.By), ev.Hold
	case RequestFreshSession:
		asked.By = string(ev.By)
	case RequestOperatorClose:
		asked.By = string(AskedByOperator)
	case RequestTreeClose, RequestIssueClose, RequestSpawnRetire:
	case RequestExit:
		asked = EndCause{Kind: EndVoluntaryExit, Reason: ev.Reason}
	default:
		return nil
	}
	return &asked
}

// daemonAsked is an end the daemon makes on its own, which no request asked for.
func daemonAsked(request, reason string) *EndCause {
	return &EndCause{Kind: EndRequested, Request: request, By: string(AskedByDaemon), Reason: reason}
}

// askEnd names the request the end this decision makes acts on; the end takes it (endCauseOf), and the
// decision's close drops it.
func (m *Machine) askEnd(asked *EndCause) {
	m.endAsk = asked
}

// endCauseOf is the cause an end of kind records: the request the decision acts on, or else, for an end no
// request asked for, the daemon's. An exit or a dead end that no request made follows the end of a process
// the machine observed, which recorded its own cause (processEnded), so it records none.
func (m *Machine) endCauseOf(kind endKind) *EndCause {
	if asked := m.endAsk; asked != nil {
		m.endAsk = nil
		return asked
	}
	switch kind {
	case exitEnd, deadEnd:
		return nil
	}
	return daemonAsked("end", endEnded)
}

// recordEndCause records cause as the claim's last end, for the claim's present generation. A repeat of the
// cause already recorded for this generation keeps the moment it was first recorded.
func (m *Machine) recordEndCause(cause EndCause) {
	cause.Request, cause.By = storetext.Text(cause.Request), storetext.Text(cause.By)
	cause.Reason = storetext.FarSideText(cause.Reason)
	cause.Generation = m.claim.Generation
	held := m.claim.EndCause
	if held.Kind == cause.Kind && held.Request == cause.Request && held.By == cause.By && held.Reason == cause.Reason &&
		held.Generation == cause.Generation && !held.At.IsZero() {
		return
	}
	cause.At = m.deps.Clock.Now()
	m.claim.EndCause = cause
}

// processEnded records the end of a process that no one asked to end: a failed start while its agent had not
// said it was ready, and a lost process after.
func (m *Machine) processEnded(reason string) {
	kind := EndProcessLoss
	if slices.Contains(unready, m.claim.State) {
		kind = EndFailedStart
	}
	m.recordEndCause(EndCause{Kind: kind, Reason: reason})
}

// endCauseFailedStart records a launch that produced no ready agent.
func (m *Machine) endCauseFailedStart(reason string) {
	m.recordEndCause(EndCause{Kind: EndFailedStart, Reason: reason})
}

// endsRecorded reports whether the claim records an end of its present generation, which an end of the same
// process that follows keeps (letGo).
func (m *Machine) endsRecorded() bool {
	held := m.claim.EndCause
	return held.Kind != "" && held.Generation == m.claim.Generation
}
