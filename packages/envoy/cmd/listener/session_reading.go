// The listener's one rule for what a session is when something is addressed to it, from its entry
// in the session registry and the probe of its relay subject (connection_probe.go), and the reads
// that apply it: the send route (sendHandler), GET /v1/registry/<session_id>
// (sessionEntryHandler), GET /v1/sessions (listedWithoutEntry) and the durable's decision on a
// copy stored for a session with no entry (decideNoRecordAgentMessage).

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// sessionReading is what a route knows of a session when it decides where a message for it goes,
// or how to answer for it: whether an entry stands for it within the gone horizon (session.StateOf
// of the entry the session store holds; a known-session record is no entry), what the probe of
// its relay subject heard, relayUnprobed where none was sent, whether an entry that stands
// advertises no capabilities at all (modeless), whether the record of a session with no entry
// declares no delivery mode (undeclared: listenerwire.DeclaresDeliveryMode, which the send route
// alone reads), and whether the address is a task subagent's on its parent's entry.
type sessionReading struct {
	standing   bool
	heard      relayProbe
	modeless   bool
	undeclared bool
	alias      bool
}

// sessionVerdict is what judgeSession makes of a sessionReading.
type sessionVerdict uint8

const (
	// sessionConnected: an entry stands, and its probe was answered, met silence or failed, or none
	// was sent because the entry records no consumer delivery. Silence is no session's answer,
	// but the entry says the session runs, and a listener that cannot ask must not call every
	// session of the deployment unresponsive.
	sessionConnected sessionVerdict = iota
	// sessionNoReceiver: as sessionConnected for a probed entry that advertises no delivery mode,
	// as a Claude Code terminal does while no mod is connected to it: the session runs, but nothing
	// writes a message into its conversation now.
	sessionNoReceiver
	// sessionUnanswered: an entry stands and its probe met no responders. The entry stands for a
	// session that may only be stalled, so it is never stopped. A task subagent's address whose
	// parent's probe met no responders, or whose parent's entry records no consumer delivery, is
	// one too: no relay of the parent reaches the subagent now.
	sessionUnanswered
	// sessionRuns: no entry stands, and a plugin of the session answered its probe. It runs, and
	// registers again within one heartbeat.
	sessionRuns
	// sessionRunsUndeclared: as sessionRuns for a session whose record declares no delivery mode,
	// which only the send route reads. Such a session takes no mode now, so connected_only refuses
	// it as it refuses a stopped one: a model or effort switch stored for it would apply at an
	// unknown later time, which connected_only exists to prevent. Every other reader asks runs,
	// which takes both.
	sessionRunsUndeclared
	// sessionStopped: no entry stands, and the probe met silence or no responders, or none was
	// sent. Silence is no session's answer: a subscriber that holds the subject and is no session,
	// as an operator's natstail on notifications.> is, answers nothing.
	sessionStopped
	// sessionUnread: no entry stands, and the probe failed. This listener cannot tell whether the
	// session runs, so it is read neither running nor stopped: the routes answer the retryable 503,
	// as each does for a store read that did not answer. The durable asks again after another wait
	// where the message can take one, and decides it as one for a stopped session where it cannot
	// (decideNoRecordAgentMessage), so a failed probe loses no hand-off and no wake.
	sessionUnread
)

// judgeSession is the rule every route that probes a session applies, and the only place it is
// decided. A session reads stopped only when no entry stands for it within the gone horizon and
// the probe of its relay subject meets silence or no responders; a session with no such entry is
// probed only where its known-session record stands, so one neither store holds is stopped with
// nobody asked, which the send route answers 404. Every caller asks the verdict itself whether a
// message may be handed to the session's Legion daemon and woken for (sessionStopped alone) and
// whether it must be asked again (sessionUnread); its methods say the rest: whether the session
// runs with no entry (runs), the send's state and recipient_state (state, recipient), whether
// connected_only refuses it (connected), and the state a view answers a session with no entry in
// (viewState). The views answer an entry that stands by its age with no probe.
func judgeSession(reading sessionReading) sessionVerdict {
	switch {
	case !reading.standing:
		switch reading.heard {
		case relayAnswered:
			if reading.undeclared {
				return sessionRunsUndeclared
			}
			return sessionRuns
		case relayFailed:
			return sessionUnread
		default:
			return sessionStopped
		}
	case reading.heard == relayNoResponders, reading.alias && reading.heard == relayUnprobed:
		return sessionUnanswered
	case reading.heard != relayUnprobed && !reading.alias && reading.modeless:
		return sessionNoReceiver
	default:
		return sessionConnected
	}
}

// runs reports whether the verdict is a session with no entry whose plugin answered its probe,
// whatever its record declares.
func (v sessionVerdict) runs() bool {
	return v == sessionRuns || v == sessionRunsUndeclared
}

// state is the send's state for the verdict (listenerwire.SendResponse.State): connected for a
// session that runs, no_receiver, stopped, and none for an entry whose probe met no responders,
// which every client reads as connected beside recipient_state unresponsive.
func (v sessionVerdict) state() string {
	switch v {
	case sessionConnected, sessionRuns, sessionRunsUndeclared:
		return sessionStateConnected
	case sessionNoReceiver:
		return sessionStateNoReceiver
	case sessionStopped:
		return sessionStateStopped
	default:
		return ""
	}
}

// recipient is the send's recipient_state for the verdict, where age is the state the session
// registry reads the target in (session.StateOf, gone for no entry): age for a connected entry and
// a stopped session; none for no_receiver, whose entry's age may read live while no message reaches
// its conversation now; and unresponsive, whatever the age, for an entry whose probe met no
// responders and a session with no entry that runs.
func (v sessionVerdict) recipient(age session.State) session.State {
	switch v {
	case sessionNoReceiver, sessionUnread:
		return ""
	case sessionUnanswered, sessionRuns, sessionRunsUndeclared:
		return session.Unresponsive
	default:
		return age
	}
}

// connected reports whether connected_only takes the session, and a send to a task subagent's
// address, which always asks for a connected parent: a session that is not connected now, an entry
// whose probe met no responders and a running session whose record declares no delivery mode
// among them, is refused 409 with nothing stored. The refusal says "the session is stopped"
// whichever way it is not connected, the words Dispatch's contract names for every connected_only
// refusal (POST /api/v2/agents/{session_id}/messages); the session's own answers still name an
// entry that stands, or a session with no entry that runs, unresponsive.
func (v sessionVerdict) connected() bool {
	return v != sessionUnanswered && v != sessionStopped && v != sessionRunsUndeclared
}

// viewState is the state a view answers a session with no entry in: unresponsive where it runs,
// stopped where it is stopped, and none where it is unread.
func (v sessionVerdict) viewState() string {
	switch v {
	case sessionRuns, sessionRunsUndeclared:
		return string(session.Unresponsive)
	case sessionStopped:
		return sessionStateStopped
	default:
		return ""
	}
}

// probeUnread is the retryable 503 a route answers a session it could not probe (sessionUnread),
// with Retry-After: 1, under the prefix of a bus that did not answer, as it answers a store read
// that did not: whatever the probe met, a denial among them, which a publish of the route's own
// would answer 403, since the session is neither running nor stopped to the listener until it
// can ask. It answers the status it wrote.
func probeUnread(w http.ResponseWriter, sessionID string, err error) int {
	w.Header().Set("Retry-After", "1")
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{
		Error: fmt.Sprintf("%s: the listener could not probe the relay subject of session %s: %v", busUnansweredPrefix, sessionID, err),
	})
	return http.StatusServiceUnavailable
}

// recordedSession is the one answer the views build for a session with no entry within the gone
// horizon from its known-session record, in state: the record's title, capabilities and the
// topics the private rule shows (privateHold.topics), and last_seen as stoppedLastSeen names it,
// where entry is the gone entry the copy may still hold. It carries no machine, host, directory or
// roles, which the record holds none of: GET /v1/registry/<session_id> answers it as it stands, and
// the list adds the roles whose claims name the session (listenerwire.SessionInfo).
func recordedSession(d *listenerDeps, hold *privateHold, sessionID string, entry session.SessionEntry, known session.KnownSession, state string) (listenerwire.StoppedSessionInfo, error) {
	topics, err := hold.topics(sessionID, known.Topics)
	if err != nil {
		return listenerwire.StoppedSessionInfo{}, err
	}
	return listenerwire.StoppedSessionInfo{
		SessionID:    sessionID,
		State:        state,
		LastSeen:     stoppedLastSeen(d.sessions, sessionID, entry, known),
		Title:        known.Title,
		Capabilities: append([]string{}, known.Capabilities...),
		Topics:       append([]string{}, topics...),
		FromRecord:   true,
	}, nil
}

// stoppedLastSeen is the last heartbeat a send to a session with no entry within the gone horizon,
// and the record-based answers of the views (recordedSession), name: the entry's while the copy
// still holds one, and otherwise the later of the heartbeat the registry remembers (lastSeenOf)
// and the known record's last_seen, whose time can be a later clean stop.
func stoppedLastSeen(sessions *session.SessionRegistry, sessionID string, entry session.SessionEntry, known session.KnownSession) int64 {
	if entry.UpdatedAt != 0 {
		return entry.UpdatedAt
	}
	return max(sessions.LastSeen(sessionID), known.LastSeen)
}

// writeRecordedSession answers GET /v1/registry/<session_id>, asked with include=unresponsive or
// include=stopped, for a session with no entry within the gone horizon, where entry is the gone
// entry the copy may still hold: one the known-session store holds a record of is probed and
// judged (judgeSession), and answered recordedSession's 200 where it runs, or where it is stopped
// and stopped asks for that, and probeUnread's 503 where its probe failed. It reports whether it
// wrote an answer; a session with no record, and a stopped one stopped does not ask for, are left
// to the route's 404.
func writeRecordedSession(ctx context.Context, w http.ResponseWriter, d *listenerDeps, hold *privateHold, sessionID string, entry session.SessionEntry, known session.KnownSession, recorded, stopped bool) bool {
	if !recorded {
		return false
	}
	heard, probeErr := probeRelaySubject(ctx, d.clk(), d.client, d.probeRequest, sessionID)
	switch verdict := judgeSession(sessionReading{heard: heard}); {
	case verdict == sessionUnread:
		probeUnread(w, sessionID, probeErr)
	case verdict.runs() || stopped:
		info, err := recordedSession(d, hold, sessionID, entry, known, verdict.viewState())
		if err != nil {
			writePrivateHoldError(w, err)
			return true
		}
		writeJSON(w, http.StatusOK, info)
	default:
		return false
	}
	return true
}

// listProbeConcurrency is how many probes GET /v1/sessions?include=unresponsive has in flight at
// once (probeEach). A probe answered or met by no responders takes milliseconds; only a silent
// subscriber holds one for its whole second (connectionProbeTimeout).
const listProbeConcurrency = 128

// probeEach probes the relay subject of each of ids (probe, probeRelaySubject in the list), at
// most listProbeConcurrency at once, and answers what each heard, in the order of ids, with each
// failed probe's error. A probe whose turn comes once ctx has ended is not sent, and one ctx cut
// short, whose error is ctx's own, heard nothing either: each reads relayUnprobed, so the end of
// ctx neither reads a session silent nor fails the list. A probe that failed on its own, with ctx
// still running, reads relayFailed, and so does one that waited out a reconnect until ctx ended
// (bus.ErrReconnecting), since that says this listener could not probe, whatever ended its wait.
func probeEach(ctx context.Context, ids []string, probe func(ctx context.Context, sessionID string) (relayProbe, error)) ([]relayProbe, []error) {
	heard, errs := make([]relayProbe, len(ids)), make([]error, len(ids))
	var probes errgroup.Group
	probes.SetLimit(listProbeConcurrency)
	for i, id := range ids {
		probes.Go(func() error {
			if ctx.Err() != nil {
				return nil
			}
			heard[i], errs[i] = probe(ctx, id)
			if heard[i] == relayFailed && ctx.Err() != nil && errors.Is(errs[i], ctx.Err()) && !errors.Is(errs[i], bus.ErrReconnecting) {
				heard[i], errs[i] = relayUnprobed, nil
			}
			return nil
		})
	}
	_ = probes.Wait()
	return heard, errs
}

// listedWithoutEntry is listed, the rows GET /v1/sessions?include=unresponsive lists from the
// session copy (entries), with the rows it lists beside them, all sorted by id: each of ids that
// no row of entries names, that the copy reads gone (session.SessionRegistry.Lookup: no entry
// within the gone horizon) and that the known-session store holds a record of, which judgeSession
// reads running, as GET /v1/registry/<session_id> answers it: recordedSession's answer,
// unresponsive, with the roles of held whose claims name it. ids is every session the copy reads
// gone that it still knows of (session.SessionRegistry.GoneIDs), or the ids the request names.
// Each passes the list's title filter on its record, and the private rule
// (privateHold.hidesStopped), before it is probed; a list filtered by directory lists none, since
// the record holds no directory.
//
// The probes run at most listProbeConcurrency at once, all within one probe's second
// (connectionProbeTimeout) from the first, inside ctx, the list's bound (roleHolderReadTimeout's
// 2 s): Dispatch's roster gives the whole list 2 s from before its request (routeRosterTimeout in
// internal/dispatch/api), so the probes end well inside that. A probe answered or met by no
// responders takes milliseconds, and only a silent subscriber holds its slot for the whole second.
// A probe that second cut or left unsent, which takes more than listProbeConcurrency silent
// sessions, is no probe (probeEach): its session is the row it would be with no probe, which
// lists no session with no entry, so the list answers whole. A probe that failed on its own, or
// waited out a reconnect until that second ended, is its error, a sessionUnreadError, which the
// route answers the retryable 503 (probeUnread), never a list short of a session that may run. A
// decision of the private rule it could not make is its error too. writeListedWithoutEntryError
// answers either.
//
// A listener that restarted remembers no last heartbeat (session.LastSeenMemory), so a session
// whose entry left the bucket before the restart is not among ids until it registers again. A
// running plugin registers again within one heartbeat (SESSION_HEARTBEAT_MS), and is then a row
// of entries: that heartbeat bounds how long a restart leaves it off the list.
func listedWithoutEntry(ctx context.Context, d *listenerDeps, hold *privateHold, held map[string][]string, ids []string, entries []session.ListEntry, listed []listenerwire.SessionInfo, title string) ([]listenerwire.SessionInfo, error) {
	type candidate struct {
		entry  session.SessionEntry
		record session.KnownSession
	}
	candidates := map[string]candidate{}
	probed := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, listed := slices.BinarySearchFunc(entries, id, func(row session.ListEntry, id string) int { return cmp.Compare(row.SessionID, id) }); listed {
			continue
		}
		entry, state := d.sessions.Lookup(id)
		if state != session.Gone {
			continue
		}
		record, recorded := d.known.Get(id)
		if !recorded || !strings.Contains(record.Title, title) {
			continue
		}
		hidden, err := hold.hidesStoppedRecord(d.known, id, entry, record, recorded, false)
		if err != nil {
			return nil, err
		}
		if !hidden {
			candidates[id] = candidate{entry: entry, record: record}
			probed = append(probed, id)
		}
	}
	probeCtx, cancel := d.clk().WithTimeout(ctx, sendRequestBound(connectionProbeTimeout))
	defer cancel()
	heard, errs := probeEach(probeCtx, probed, func(ctx context.Context, id string) (relayProbe, error) {
		return probeRelaySubject(ctx, d.clk(), d.client, d.probeRequest, id)
	})
	rows := listed
	for i, id := range probed {
		verdict := judgeSession(sessionReading{heard: heard[i]})
		if verdict == sessionUnread {
			return nil, &sessionUnreadError{sessionID: id, err: errs[i]}
		}
		if !verdict.runs() {
			continue
		}
		each := candidates[id]
		info, err := recordedSession(d, hold, id, each.entry, each.record, verdict.viewState())
		if err != nil {
			return nil, err
		}
		claimed := held[id]
		if claimed == nil {
			claimed = []string{}
		}
		roles, err := hold.roles(claimed)
		if err != nil {
			return nil, err
		}
		rows = append(rows, listenerwire.SessionInfo{
			SessionID:    id,
			State:        session.State(info.State),
			Title:        info.Title,
			Capabilities: info.Capabilities,
			Topics:       info.Topics,
			Roles:        roles,
			LastSeen:     info.LastSeen,
			FromRecord:   true,
		})
	}
	if len(rows) > len(listed) {
		slices.SortFunc(rows, func(a, b listenerwire.SessionInfo) int { return cmp.Compare(a.SessionID, b.SessionID) })
	}
	return rows, nil
}

// sessionUnreadError is a session the list could not probe (listedWithoutEntry), with the probe's
// error.
type sessionUnreadError struct {
	sessionID string
	err       error
}

func (e *sessionUnreadError) Error() string {
	return fmt.Sprintf("could not probe session %s: %v", e.sessionID, e.err)
}

// writeListedWithoutEntryError answers err, listedWithoutEntry's: probeUnread for a session it
// could not probe, and writePrivateHoldError's answer for a decision of the private rule it could
// not make.
func writeListedWithoutEntryError(w http.ResponseWriter, err error) {
	var unread *sessionUnreadError
	if errors.As(err, &unread) {
		probeUnread(w, unread.sessionID, unread.err)
		return
	}
	writePrivateHoldError(w, err)
}
