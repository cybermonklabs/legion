package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

type sessionReading struct {
	standing   bool
	heard      relayProbe
	modeless   bool
	undeclared bool
	alias      bool
}

type sessionVerdict uint8

const (
	sessionConnected sessionVerdict = iota
	sessionNoReceiver
	sessionUnanswered
	sessionRuns
	sessionRunsUndeclared
	sessionStopped
	sessionUnread
)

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

func (v sessionVerdict) runs() bool {
	return v == sessionRuns || v == sessionRunsUndeclared
}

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

func (v sessionVerdict) connected() bool {
	return v != sessionUnanswered && v != sessionStopped && v != sessionRunsUndeclared
}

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

func probeUnread(w http.ResponseWriter, code, sessionID string, err error) int {
	w.Header().Set("Retry-After", "1")
	writeOutage(w, code, fmt.Sprintf("%s: the listener could not probe the relay subject of session %s: %v", busUnansweredPrefix, sessionID, err))
	return http.StatusServiceUnavailable
}

func recordedSession(hold *privateHold, sessionID string, entry session.SessionEntry, known session.KnownSession, state string) (listenerwire.StoppedSessionInfo, error) {
	topics, err := hold.topics(sessionID, known.Topics)
	if err != nil {
		return listenerwire.StoppedSessionInfo{}, err
	}
	return listenerwire.StoppedSessionInfo{
		SessionID:    sessionID,
		State:        state,
		LastSeen:     recordedLastSeen(entry, known),
		Title:        known.Title,
		Capabilities: append([]string{}, known.Capabilities...),
		Topics:       append([]string{}, topics...),
		FromRecord:   true,
	}, nil
}

func recordedLastSeen(entry session.SessionEntry, known session.KnownSession) int64 {
	if answersFromEntry(entry) {
		return entry.UpdatedAt
	}
	return known.LastSeen
}

func writeRecordedSession(ctx context.Context, w http.ResponseWriter, d *listenerDeps, hold *privateHold, sessionID string, entry session.SessionEntry, known session.KnownSession, recorded, stopped bool) bool {
	if !recorded {
		return false
	}
	heard, probeErr := probeRelaySubject(ctx, d.clk(), d.client, d.probeRequest, sessionID)
	switch verdict := judgeSession(sessionReading{heard: heard}); {
	case verdict == sessionUnread:
		probeUnread(w, listenerwire.CodeBusUnanswered, sessionID, probeErr)
	case verdict.runs() || stopped:
		info, err := recordedSession(hold, sessionID, entry, known, verdict.viewState())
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

const listProbeConcurrency = 128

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
				cut := relayUnprobed
				if sentAtStart := i < listProbeConcurrency; sentAtStart && errors.Is(errs[i], bus.ErrNoReply) {
					cut = relaySilent
				}
				heard[i], errs[i] = cut, nil
			}
			return nil
		})
	}
	_ = probes.Wait()
	return heard, errs
}

func listedWithoutEntry(ctx context.Context, d *listenerDeps, records session.KnownLook, hold *privateHold, held map[string][]string, query listenerwire.SessionsQuery, gone []session.ListEntry, listed []listenerwire.SessionInfo) ([]listenerwire.SessionInfo, error) {
	shownRecords := map[string]session.KnownSession{}
	entries := map[string]session.SessionEntry{}
	probed := make([]string, 0, len(gone))
	for _, row := range gone {
		record, shown, err := knownRecordOf(records, row.SessionID)
		if shown {
			record, shown, _, err = hold.shownRecord(records, row.SessionID, row.SessionEntry, record, true)
		}
		if query.IDs == nil && errors.Is(err, errRecordUnread) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !shown {
			if query.IDs != nil && hold.blind() {
				return nil, errPrivateProjectsUnknown
			}
			continue
		}
		shownRecords[row.SessionID], entries[row.SessionID] = record, row.SessionEntry
		probed = append(probed, row.SessionID)
	}
	probed, err := shownByAgentEntry(ctx, d, hold, probed)
	if err != nil {
		return nil, err
	}
	selected := func(id string) bool {
		return sessionSelected(query, session.ListEntry{SessionID: id, SessionEntry: session.SessionEntry{Title: shownRecords[id].Title}})
	}
	judged := func(id string) (listenerwire.StoppedSessionInfo, []string, error) {
		info, err := recordedSession(hold, id, entries[id], shownRecords[id], "")
		if err != nil {
			return info, nil, err
		}
		roles, err := hold.roles(held[id])
		return info, roles, err
	}
	probed = slices.DeleteFunc(probed, func(id string) bool {
		if query.Dir != "" || !strings.Contains(shownRecords[id].Title, query.Title) {
			return true
		}
		if selected(id) {
			return false
		}
		_, _, err := judged(id)
		return err == nil
	})
	probeCtx, cancel := d.clk().WithTimeout(ctx, connectionProbeTimeout)
	defer cancel()
	heard, errs := probeEach(probeCtx, probed, func(ctx context.Context, id string) (relayProbe, error) {
		return probeRelaySubject(ctx, d.clk(), d.client, d.probeRequest, id)
	})
	rows := listed
	for i, id := range probed {
		verdict := judgeSession(sessionReading{heard: heard[i]})
		if verdict != sessionUnread && heard[i] != relayUnprobed && !verdict.runs() {
			continue
		}
		hidden, err := hold.hidesSession(d.sessions, d.known, id)
		if err != nil {
			return nil, err
		}
		if hidden {
			continue
		}
		if verdict == sessionUnread {
			return nil, &sessionUnreadError{sessionID: id, err: errs[i]}
		}
		info, roles, err := judged(id)
		if err != nil {
			return nil, err
		}
		if !selected(id) {
			continue
		}
		rows = append(rows, listenerwire.SessionInfo{
			SessionID:    id,
			State:        session.Unresponsive,
			Title:        info.Title,
			Capabilities: info.Capabilities,
			Topics:       info.Topics,
			Roles:        append([]string{}, roles...),
			LastSeen:     info.LastSeen,
			FromRecord:   true,
		})
	}
	if len(rows) > len(listed) {
		slices.SortFunc(rows, func(a, b listenerwire.SessionInfo) int { return cmp.Compare(a.SessionID, b.SessionID) })
	}
	return rows, nil
}

func shownByAgentEntry(ctx context.Context, d *listenerDeps, hold *privateHold, ids []string) ([]string, error) {
	if !hold.mayHide() {
		return ids, nil
	}
	ctx, cancel := d.clk().WithTimeout(ctx, sendRequestBound(connectionProbeTimeout))
	defer cancel()
	reads := make([]legionEntryRead, len(ids))
	var group errgroup.Group
	group.SetLimit(listProbeConcurrency)
	for i, id := range ids {
		group.Go(func() error {
			reads[i] = d.handoff.agentEntry(ctx, id, hold)
			return nil
		})
	}
	_ = group.Wait()
	shown := ids[:0]
	for i, id := range ids {
		shows, err := agentShows(reads[i], hold)
		if err != nil {
			return nil, err
		}
		if shows {
			shown = append(shown, id)
		}
	}
	return shown, nil
}

func agentShows(read legionEntryRead, hold *privateHold) (bool, error) {
	sought, needsList := soughtSession{state: session.Gone, recorded: true}.withAgent(read, hold)
	if needsList {
		return false, errPrivateProjectsUnknown
	}
	return sought.unseen == nil, nil
}

type sessionUnreadError struct {
	sessionID string
	err       error
}

func (e *sessionUnreadError) Error() string {
	return fmt.Sprintf("could not probe session %s: %v", e.sessionID, e.err)
}

func writeListedWithoutEntryError(w http.ResponseWriter, err error) {
	var unread *sessionUnreadError
	if errors.As(err, &unread) {
		probeUnread(w, listenerwire.CodeBusUnanswered, unread.sessionID, unread.err)
		return
	}
	if errors.Is(err, kvwatch.ErrRefilling) {
		writeListRefilling(w)
		return
	}
	writePrivateHoldError(w, err)
}

type soughtSession struct {
	away     nativeRecipient
	entry    session.SessionEntry
	state    session.State
	known    session.KnownSession
	recorded bool
	// copied is whether the record is this listener's copy, which soughtConfirmed takes without a
	// request.
	copied    bool
	recordErr error
	unseen    error
}

func unseenSession(why error) soughtSession {
	return soughtSession{state: session.Gone, unseen: why}
}

func (s soughtSession) hidden(why error) soughtSession {
	hidden := unseenSession(why)
	hidden.away = s.away
	return hidden
}

func (s soughtSession) onNewPath() bool { return s.away.path == onNewPath && s.recorded }

func (s soughtSession) held() bool { return s.recorded || weighsEntry(s.entry) }

func (s soughtSession) withAgent(read legionEntryRead, hold *privateHold) (sought soughtSession, needsList bool) {
	switch {
	case read.unseen != nil:
		s = s.hidden(read.unseen)
	case read.err != nil && !errors.Is(read.err, legionagents.ErrNotFound) && !errors.Is(read.err, legionagents.ErrInvalid) && hold.mayHide():
		s = s.hidden(errLegionEntryUnread)
	}
	return s, errors.Is(s.unseen, errPrivateProjectsUnknown) || !s.held() && read.entry == nil && hold.blind()
}

func (s soughtSession) unplaced(read legionEntryRead, hold *privateHold) bool {
	return s.unseen != nil || !s.held() && read.entry == nil && hold.mayHide()
}

func (s soughtSession) refusal(ctx context.Context, sessions *session.SessionRegistry, sessionID string, hold *privateHold) listenerwire.NoLiveSessionRefusal {
	if s.unseen != nil || !s.held() && hold.mayHide() {
		return unknownSession(sessionID)
	}
	return noLiveSession(ctx, sessions, hold, sessionID, s.entry, s.state)
}

func (d *listenerDeps) shownSessionEntry(ctx context.Context, r *http.Request, sessionID string, bound time.Duration, accept func(session.State) bool, readEntry func(context.Context, string) (session.SessionEntry, error)) (session.SessionEntry, session.State, error) {
	scope, hold := edgeScopeOf(r, nil), d.privateProjects.holdOf(r)
	if scope == nil && !hold.mayHide() {
		return liveSessionEntry(ctx, d.clk(), d.sessions, sessionID, bound, accept, readEntry)
	}
	entry, state := d.sessions.Lookup(sessionID)
	if accept(state) && scope.shows(entry) && hold.unseen(sessionID, entryScope(entry)) == nil {
		return entry, state, nil
	}
	read, readState, err := readSessionEntry(ctx, d.clk(), d.sessions, sessionID, bound, accept, readEntry)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return session.SessionEntry{}, session.Gone, err
	}
	kept, revision, missing := d.sessions.GetRevision(sessionID)
	switch {
	case missing == nil:
		if state = d.sessions.EntryState(kept); !accept(state) {
			missing = nats.ErrKeyNotFound
		}
		return kept, state, missing
	case revision != 0:
		return session.SessionEntry{}, session.Gone, missing
	}
	return read, readState, err
}

func knownRecordOf(records session.KnownLook, sessionID string) (session.KnownSession, bool, error) {
	record, recorded, err := records.Lookup(sessionID)
	if neverOpened := errors.Is(err, session.ErrKnownSessionsUnavailable) && !errors.Is(err, kvwatch.ErrRefilling); neverOpened {
		err = nil
	}
	return record, recorded, err
}

func (d *listenerDeps) soughtAway(ctx context.Context, hold *privateHold, sessionID string, entry session.SessionEntry, state session.State, err error, away nativeRecipient) (soughtSession, error) {
	if away.path != onNewPath {
		sought, err := d.soughtConfirmed(ctx, hold, sessionID, entry, state, err)
		sought.away = away
		return sought, err
	}
	if away.entry.SessionID != "" {
		entry, err = away.entry, nil
	}
	sought, err := d.soughtConfirmed(ctx, hold, sessionID, entry, state, err)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return soughtSession{}, err
	}
	sought.away, sought.state = away, session.Gone
	if sought.unseen != nil || !sought.held() && hold.mayHide() {
		return sought, nats.ErrKeyNotFound
	}
	away = d.delivery.recipients.present(ctx, sessionID, away)
	if sought.away = away; away.entry.SessionID != "" {
		sought.entry = away.entry
	}
	if away.runs {
		sought.state = session.Live
	}
	if !sought.recorded {
		sought.known, _ = d.known.Get(sessionID)
	}
	if away.known.SessionID != "" {
		sought.known = away.known
	}
	sought.known.LastSeen = max(sought.known.LastSeen, away.known.LastSeen)
	sought.recorded = true
	return sought, nats.ErrKeyNotFound
}

func (d *listenerDeps) sought(records session.KnownLook, hold *privateHold, sessionID string, entry session.SessionEntry, state session.State, err error, readRecord func(session.KnownLook, string) (session.KnownSession, bool, error)) (soughtSession, error) {
	if err == nil {
		unseen := hold.unseen(sessionID, entryScope(entry))
		switch {
		case unseen == nil:
			return soughtSession{entry: entry, state: state}, nil
		case records.Err() != nil:
			return soughtSession{}, hold.unjudged(sessionID, errSessionUnjudged)
		}
		return unseenSession(unseen), nats.ErrKeyNotFound
	}
	if !errors.Is(err, nats.ErrKeyNotFound) {
		return soughtSession{}, err
	}
	known, recorded, recordErr := readRecord(records, sessionID)
	known, shown, hidden, hideErr := hold.shownRecord(records, sessionID, entry, known, recorded)
	switch {
	case hidden:
		return unseenSession(errHidden), err
	case errors.Is(hideErr, errPrivateProjectsUnknown):
		return unseenSession(hideErr), err
	case hideErr != nil:
		return soughtSession{}, hideErr
	}
	return soughtSession{entry: entry, state: state, known: known, recorded: shown, recordErr: recordErr}, err
}

// soughtConfirmed is sought for a caller that acts on an absence: where this listener's copy holds no
// record, the bucket's leader is asked for one. It is asked the same of a session the private rule
// hides, so that the reads do not tell a hidden session from a missing one.
func (d *listenerDeps) soughtConfirmed(ctx context.Context, hold *privateHold, sessionID string, entry session.SessionEntry, state session.State, err error) (soughtSession, error) {
	records := d.known.Look()
	sought, soughtErr := d.sought(records, hold, sessionID, entry, state, err, copiedRecord)
	if !errors.Is(soughtErr, nats.ErrKeyNotFound) || sought.recorded {
		sought.copied = sought.recorded
		return sought, soughtErr
	}
	record, recorded, unread := d.leaderRecord(ctx, hold, sessionID)
	if unread != nil && hold.mayHide() {
		return soughtSession{}, unread
	}
	if sought.unseen != nil {
		return sought, soughtErr
	}
	return d.sought(records, hold, sessionID, entry, state, err, func(session.KnownLook, string) (session.KnownSession, bool, error) {
		return record, recorded, unread
	})
}

// withAgentConfirmed is withAgent for what soughtConfirmed answered. A session that only the read of its
// Legion agent registry entry hides, or whose entry could not be read, can have a record in this
// listener's copy, so the leader is asked for that record here, as for the other sessions the private
// rule hides.
func (d *listenerDeps) withAgentConfirmed(ctx context.Context, hold *privateHold, sessionID string, sought soughtSession, read legionEntryRead) (soughtSession, bool, error) {
	judged, needsList := sought.withAgent(read, hold)
	if judged.unseen != nil && sought.copied {
		if _, _, unread := d.leaderRecord(ctx, hold, sessionID); unread != nil {
			return soughtSession{}, false, unread
		}
	}
	return judged, needsList, nil
}

func copiedRecord(records session.KnownLook, sessionID string) (session.KnownSession, bool, error) {
	record, recorded, _ := records.Lookup(sessionID)
	return record, recorded, nil
}
