package main

import (
	"cmp"
	"context"
	"errors"
	"net/http"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

func (d *listenerDeps) readRecipient(ctx context.Context, r *http.Request, hold *privateHold, sessionID string, alias bool) (sought soughtSession, hasEntry, hidden bool, err error) {
	found, state, foundErr := d.shownSessionEntry(ctx, r, sessionID, sendRequestBound(sendSessionReadTimeout), notGone)
	var away nativeRecipient
	if !alias {
		away = d.recipientOf(ctx, sessionID, found, foundErr)
	}
	hidden, err = edgeScopeOf(r, nil).hidesRecipient(ctx, d.sessions, sessionID, found, foundErr, away)
	if hidden && !alias {
		err = d.recipientAsUnknown(ctx, sessionID, away).err
	}
	if hidden || err != nil {
		return soughtSession{}, false, hidden, err
	}
	sought, err = d.soughtAway(ctx, hold, sessionID, found, state, foundErr, away)
	registered := foundErr == nil
	if untold := sought.unseen != nil || !sought.recorded && (sought.away.path == onNewPath || registered && err != nil); untold && !alias {
		sought.away = d.recipientAsUnknown(ctx, sessionID, sought.away)
	}
	if unread := cmp.Or(sought.recordErr, err); unread != nil && !errors.Is(unread, nats.ErrKeyNotFound) {
		return sought, false, false, unread
	}
	return sought, err == nil, false, nil
}

func writeRecipient(ctx context.Context, w http.ResponseWriter, r *http.Request, d *listenerDeps, sessionID string) {
	recipient := listenerwire.Recipient{SessionID: sessionID, State: listenerwire.ResolvedUnknown}
	hold := d.privateProjects.holdOf(r)
	sought, hasEntry, hidden, err := d.readRecipient(ctx, r, hold, sessionID, false)
	isNoKey := errors.Is(err, bus.ErrRefused)
	if err != nil && !isNoKey {
		writeBusUnavailable(w, err)
		return
	}
	if hidden || isNoKey {
		writeJSON(w, http.StatusOK, recipient)
		return
	}
	target := sendTarget{soughtSession: sought, sessionID: sessionID, hasEntry: hasEntry}
	if !target.namesProjects() || !hasEntry && sought.away.path == onOldPath {
		read, handsOff := d.handoff.handsOffSession(ctx, sessionID, target.soughtSession, hold)
		var needsList bool
		if target.soughtSession, needsList = target.withAgent(read, hold); needsList {
			privateProjectsUnknownRefusal().write(w)
			return
		}
		recipient.Handoff = handsOff && target.away.path == onOldPath
	}
	switch {
	case hasEntry:
		recipient.State, recipient.LastSeen = string(target.state), lastSeenOf(ctx, d.sessions, hold, sessionID, target.entry)
	case target.onNewPath():
		if recipient.State = sessionStateStopped; target.away.runs {
			recipient.State = string(session.Live)
		}
		recipient.LastSeen = recordedLastSeen(target.entry, target.known)
	case target.recorded:
		heard, probeErr := d.probeOf(sessionID)(ctx)
		verdict := judgeSession(sessionReading{heard: heard})
		if verdict == sessionUnread {
			probeUnread(w, listenerwire.CodeBusUnanswered, sessionID, probeErr)
			return
		}
		recipient.State, recipient.LastSeen = verdict.viewState(), recordedLastSeen(target.entry, target.known)
		recipient.Handoff = recipient.Handoff && verdict == sessionStopped
	case target.away.path == pathNotKnown:
		writeBusUnavailable(w, target.away.err)
		return
	}
	writeJSON(w, http.StatusOK, recipient)
}
