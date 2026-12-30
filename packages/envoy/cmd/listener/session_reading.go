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

func probeUnread(w http.ResponseWriter, sessionID string, err error) int {
	w.Header().Set("Retry-After", "1")
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{
		Error: fmt.Sprintf("%s: the listener could not probe the relay subject of session %s: %v", busUnansweredPrefix, sessionID, err),
	})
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
		probeUnread(w, sessionID, probeErr)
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
				heard[i], errs[i] = relayUnprobed, nil
			}
			return nil
		})
	}
	_ = probes.Wait()
	return heard, errs
}

type listFilter struct{ dir, title string }

func (f listFilter) matches(dir, title string) bool {
	return strings.Contains(dir, f.dir) && strings.Contains(title, f.title)
}

func listedWithoutEntry(ctx context.Context, d *listenerDeps, hold *privateHold, held map[string][]string, ids []string, requested bool, entries []session.ListEntry, listed []listenerwire.SessionInfo, filter listFilter) ([]listenerwire.SessionInfo, error) {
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
		record, recorded, _, err := hold.stoppedRecord(d.known, id, entry, true)
		if err != nil {
			return nil, err
		}
		if !recorded {
			if requested && hold.blind() {
				return nil, errPrivateProjectsUnknown
			}
			continue
		}
		candidates[id] = candidate{entry: entry, record: record}
		probed = append(probed, id)
	}
	probed, err := shownByAgentEntry(ctx, d, hold, probed)
	if err != nil {
		return nil, err
	}
	probed = slices.DeleteFunc(probed, func(id string) bool { return !filter.matches("", candidates[id].record.Title) })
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
		info, err := recordedSession(hold, id, each.entry, each.record, verdict.viewState())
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
		probeUnread(w, unread.sessionID, unread.err)
		return
	}
	writePrivateHoldError(w, err)
}
