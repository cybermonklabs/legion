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

const (
	listRolesTime = sendRequestBudget * 12 / 14
	listAsksTime  = sendRequestBudget * 13 / 14
)

func probeEach[T any](ctx context.Context, sessions []T, probe func(ctx context.Context, each T) (relayProbe, error)) ([]relayProbe, []error) {
	heard, errs := make([]relayProbe, len(sessions)), make([]error, len(sessions))
	var probes errgroup.Group
	probes.SetLimit(listProbeConcurrency)
	for i, each := range sessions {
		probes.Go(func() error {
			if ctx.Err() != nil {
				return nil
			}
			heard[i], errs[i] = probe(ctx, each)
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

func (d *listenerDeps) watchForCut() (cut func() bool) {
	changed, connected := d.client.ConnectionChanged(), d.client.Connected()
	return func() bool {
		select {
		case <-changed:
			return true
		default:
			return !connected
		}
	}
}

func (d *listenerDeps) probeForList(ctx context.Context, sessionID string) (relayProbe, error) {
	cut := d.watchForCut()
	heard, err := probeRelaySubject(ctx, d.clk(), d.client, d.probeRequest, sessionID)
	if (heard == relaySilent || errors.Is(err, bus.ErrNoReply)) && cut() {
		return relayUnprobed, nil
	}
	return heard, err
}

type listCandidate struct {
	session.ListEntry
	record   session.KnownSession
	unseen   error
	heard    relayProbe
	probeErr error
}

func (c listCandidate) selected(query listenerwire.SessionsQuery) bool {
	return sessionSelected(query, session.ListEntry{SessionID: c.SessionID, SessionEntry: session.SessionEntry{Title: c.record.Title}})
}

func (c listCandidate) row(hold *privateHold, held map[string][]string) (listenerwire.SessionInfo, error) {
	info, err := recordedSession(hold, c.SessionID, c.SessionEntry, c.record, "")
	if err != nil {
		return listenerwire.SessionInfo{}, err
	}
	roles, err := hold.roles(held[c.SessionID])
	return listenerwire.SessionInfo{
		SessionID:    c.SessionID,
		State:        session.Unresponsive,
		Title:        info.Title,
		Capabilities: info.Capabilities,
		Topics:       info.Topics,
		Roles:        append([]string{}, roles...),
		LastSeen:     info.LastSeen,
		FromRecord:   true,
	}, err
}

func listedWithoutEntry(ctx context.Context, d *listenerDeps, arrived time.Time, records session.KnownLook, hold *privateHold, held map[string][]string, query listenerwire.SessionsQuery, gone []session.ListEntry, listed []listenerwire.SessionInfo) ([]listenerwire.SessionInfo, error) {
	withoutRow := len(gone) > 0 || len(listed) < len(query.IDs)
	agentsDecide, cut := withoutRow && query.Dir == "" && hold.mayHide(), func() bool { return false }
	if agentsDecide {
		if err := d.handoff.registryUnread(); err != nil {
			return nil, agentUnread(err)
		}
		cut = d.watchForCut()
	}
	recorded := make([]listCandidate, 0, len(gone))
	for _, entry := range gone {
		record, shown, err := knownRecordOf(records, entry.SessionID)
		if shown {
			record, shown, _, err = hold.shownRecord(records, entry.SessionID, entry.SessionEntry, record, true)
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
		recorded = append(recorded, listCandidate{ListEntry: entry, record: record})
	}

	asks, cancelAsks := d.clk().WithDeadline(ctx, arrived.Add(sendRequestBound(listAsksTime)))
	defer cancelAsks()
	judgeAgents(asks, d, hold, recorded)
	if query.IDs != nil && cut() {
		return nil, errLegionEntryUnread
	}
	probed := make([]listCandidate, 0, len(recorded))
	for _, candidate := range recorded {
		if errors.Is(candidate.unseen, errPrivateProjectsUnknown) {
			return nil, errPrivateProjectsUnknown
		}
		if agentsDecide && query.IDs == nil && d.handoff.unanswered(candidate.unseen) {
			return nil, candidate.unseen
		}
		if candidate.unseen != nil || query.Dir != "" || !strings.Contains(candidate.record.Title, query.Title) {
			continue
		}
		if !candidate.selected(query) {
			if _, err := candidate.row(hold, held); err == nil {
				continue
			}
		}
		probed = append(probed, candidate)
	}

	probeCtx, cancel := d.clk().WithTimeout(asks, connectionProbeTimeout)
	defer cancel()
	heard, errs := probeEach(probeCtx, probed, func(ctx context.Context, candidate listCandidate) (relayProbe, error) {
		return d.probeForList(ctx, candidate.SessionID)
	})
	cutShort := asks.Err() != nil
	running := make([]listCandidate, 0, len(probed))
	for i, candidate := range probed {
		candidate.heard, candidate.probeErr = heard[i], errs[i]
		if cutShort && candidate.heard == relaySilent {
			candidate.heard = relayUnprobed
		}
		if judgeSession(sessionReading{heard: candidate.heard}) != sessionStopped || candidate.heard == relayUnprobed {
			running = append(running, candidate)
		}
	}

	judgeAgents(ctx, d, hold, running)
	rows := listed
	for _, candidate := range running {
		hidden, err := hold.hidesSession(d.sessions, d.known, candidate.SessionID)
		if query.IDs == nil && errors.Is(err, errRecordUnread) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if hidden || errors.Is(candidate.unseen, errHidden) {
			continue
		}
		if query.IDs == nil && errors.Is(candidate.unseen, errLegionEntryUnread) && !d.handoff.unanswered(candidate.unseen) {
			continue
		}
		if candidate.unseen != nil {
			return nil, candidate.unseen
		}
		if judgeSession(sessionReading{heard: candidate.heard}) == sessionUnread {
			return nil, &sessionUnreadError{sessionID: candidate.SessionID, err: candidate.probeErr}
		}
		hidden, err = hold.hidesSessionScope(candidate.SessionID, recordScope(candidate.record))
		if err != nil {
			return nil, err
		}
		if hidden {
			continue
		}
		row, err := candidate.row(hold, held)
		if err != nil {
			return nil, err
		}
		if candidate.selected(query) {
			rows = append(rows, row)
		}
	}
	if len(rows) > len(listed) {
		slices.SortFunc(rows, func(a, b listenerwire.SessionInfo) int { return cmp.Compare(a.SessionID, b.SessionID) })
	}
	return rows, nil
}

func judgeAgents(ctx context.Context, d *listenerDeps, hold *privateHold, candidates []listCandidate) {
	if !hold.mayHide() {
		return
	}
	ctx, cancel := d.clk().WithTimeout(ctx, sendRequestBound(connectionProbeTimeout))
	defer cancel()
	var reads errgroup.Group
	reads.SetLimit(listProbeConcurrency)
	for i := range candidates {
		reads.Go(func() error {
			candidates[i].unseen = agentUnseen(d.handoff.agentEntry(ctx, candidates[i].SessionID, hold), hold)
			return nil
		})
	}
	_ = reads.Wait()
}

func agentUnseen(read legionEntryRead, hold *privateHold) error {
	sought, _ := soughtSession{state: session.Gone, recorded: true}.withAgent(read, hold)
	return sought.unseen
}

func agentShows(read legionEntryRead, hold *privateHold) (bool, error) {
	unseen := agentUnseen(read, hold)
	if errors.Is(unseen, errPrivateProjectsUnknown) {
		return false, errPrivateProjectsUnknown
	}
	return unseen == nil, nil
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
	away      nativeRecipient
	entry     session.SessionEntry
	state     session.State
	known     session.KnownSession
	recorded  bool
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
		s = s.hidden(agentUnread(read.err))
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

func (d *listenerDeps) shownSessionEntry(ctx context.Context, r *http.Request, sessionID string, bound time.Duration, accept func(session.State) bool) (session.SessionEntry, session.State, error) {
	scope, hold := edgeScopeOf(r, nil), d.privateProjects.holdOf(r)
	if scope == nil && !hold.mayHide() {
		return liveSessionEntry(ctx, d.clk(), d.sessions, sessionID, bound, accept, d.sessions.Refresh)
	}
	entry, state := d.sessions.Lookup(sessionID)
	if accept(state) && scope.shows(entry) && hold.unseen(sessionID, entryScope(entry)) == nil {
		return entry, state, nil
	}
	read, readState, err := readSessionEntry(ctx, d.clk(), d.sessions, sessionID, bound, accept, d.sessions.Refresh)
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
		sought, err := d.sought(hold, sessionID, entry, state, err)
		sought.away = away
		return sought, err
	}
	if away.entry.SessionID != "" {
		entry, err = away.entry, nil
	}
	sought, err := d.sought(hold, sessionID, entry, state, err)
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

func (d *listenerDeps) sought(hold *privateHold, sessionID string, entry session.SessionEntry, state session.State, err error) (soughtSession, error) {
	records := d.known.Look()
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
	known, recorded, recordErr := knownRecordOf(records, sessionID)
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
