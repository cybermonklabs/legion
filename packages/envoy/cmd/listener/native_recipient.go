package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

type recipientPath uint8

const (
	onOldPath recipientPath = iota
	onNewPath
	pathNotKnown
)

var (
	errRecipientPathUnread     = errors.New("the listener cannot read now which path serves the session")
	errRecipientPresenceUnread = errors.New("the listener cannot read now whether the session runs")
	errRecipientAbsenceUnknown = errors.New("nobody can say now whether the session runs, since the service that hears it was away")
)

const nobodysSession = "ses_nobody"

type nativeRecipient struct {
	path   recipientPath
	asked  bool
	unread bool
	logged bool
	listed bool
	last   *loggedEntry
	entry  session.SessionEntry
	known  session.KnownSession
	end    string
	runs   bool
	err    error
}

type nativeRecipients struct {
	client   *bus.Client
	clock    clock.Clock
	delivery *sessionDelivery
	logger   *logging.Logger
}

type loggedEntry struct {
	listentry.Entry
	seq uint64
	at  time.Time
}

func (d *listenerDeps) recipientOf(ctx context.Context, sessionID string, entry session.SessionEntry, err error) nativeRecipient {
	if d.delivery == nil || err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return nativeRecipient{}
	}
	return d.delivery.recipients.look(ctx, sessionID, entry, err == nil)
}

func (d *listenerDeps) recipientAsUnknown(ctx context.Context, sessionID string, away nativeRecipient) nativeRecipient {
	if d.delivery == nil {
		return away
	}
	return d.delivery.recipients.asUnknown(ctx, sessionID, away)
}

func (n *nativeRecipients) look(ctx context.Context, sessionID string, entry session.SessionEntry, registered bool) nativeRecipient {
	if n == nil || !native.ValidNativeSessionID(sessionID) {
		return nativeRecipient{}
	}
	if registered && !n.movedAway(sessionID, entry) {
		return nativeRecipient{}
	}
	side := n.delivery.lastSide(sessionID, nil)
	ctx, cancel := clock.WithShownTimeout(n.clock, ctx, sendRequestBound(sendSessionReadTimeout))
	defer cancel()
	cameBack := side.Moved && side.Side == sessionpath.Old
	var found nativeRecipient
	if cameBack || side.Side == sessionpath.NotKnown && side.Lack == sessionpath.LacksRead {
		side = n.delivery.askSide(ctx, sessionID, nil)
		found.asked, found.unread = true, side.Unanswered
	}
	if side.Moved && side.Side == sessionpath.Old {
		return found
	}
	last, err := lastListEntry(ctx, n.client, sessionID)
	found.logged = true
	switch {
	case err != nil:
		return n.pathUnread(sessionID, err)
	case side.Moved:
	case last != nil && last.Kind() == listentry.MoveEnd:
		return found
	case last != nil, side.Side == sessionpath.NotOld && !side.Word, side.Side == sessionpath.NotKnown && side.Lack == sessionpath.LacksSide:
	case side.Side == sessionpath.NotKnown:
		return n.pathUnread(sessionID, &sideNotKnownError{lack: side.Lack})
	default:
		return found
	}
	found.path, found.last = onNewPath, last
	found.listed = n.listStands(sessionID, last, side)
	if last != nil {
		if found.entry, err = last.registration(sessionID, n.clock.Now()); err != nil {
			return n.pathUnread(sessionID, err)
		}
	}
	return found
}

func (n *nativeRecipients) movedAway(sessionID string, entry session.SessionEntry) bool {
	return entry.ServedElsewhere() || n != nil && n.delivery.lastSide(sessionID, nil).Side == sessionpath.NotOld
}

func (n *nativeRecipients) asUnknown(ctx context.Context, sessionID string, away nativeRecipient) nativeRecipient {
	if n == nil || away.path == pathNotKnown || !native.ValidNativeSessionID(sessionID) {
		return away
	}
	ctx, cancel := clock.WithShownTimeout(n.clock, ctx, sendRequestBound(sendSessionReadTimeout))
	defer cancel()
	unread := false
	if side := n.delivery.lastSide(nobodysSession, nil); side.Side == sessionpath.NotKnown {
		unread = away.unread
		if !away.asked || !unread && n.delivery.paths.Recorded(sessionID) {
			unread = n.delivery.askSide(ctx, nobodysSession, nil).Unanswered
		}
	}
	if !away.logged {
		if _, err := n.client.LastStoredMessage(ctx, native.SessionListPrefix+sessionID); err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			return n.pathUnread(sessionID, err)
		}
	}
	if unread {
		return n.pathUnread(sessionID, &sideNotKnownError{lack: sessionpath.LacksRead})
	}
	return nativeRecipient{path: away.path, logged: true}
}

func (n *nativeRecipients) listStands(sessionID string, last *loggedEntry, side sessionpath.Answer) bool {
	if side.Lack == sessionpath.LacksRead {
		side = n.delivery.lastSide(sessionID, nil)
	}
	cameBack := side.Moved && side.Side == sessionpath.Old
	return last.isList() && !side.GoesBack && !side.StillBack && !cameBack
}

func (e *loggedEntry) isList() bool {
	return e != nil && e.Kind() != listentry.MoveEnd
}

func (d *listenerDeps) recipientOfSubagent(ctx context.Context, sessionID string, found nativeRecipient) nativeRecipient {
	if d.delivery == nil {
		return found
	}
	return d.delivery.recipients.ofSubagent(ctx, sessionID, found)
}

func (n *nativeRecipients) ofSubagent(ctx context.Context, sessionID string, found nativeRecipient) nativeRecipient {
	if n == nil || found.path != onNewPath {
		return found
	}
	if found.last.isList() && !found.asked {
		ctx, cancel := clock.WithShownTimeout(n.clock, ctx, sendRequestBound(sendSessionReadTimeout))
		defer cancel()
		side := n.delivery.askSide(ctx, sessionID, nil)
		found.asked, found.unread, found.listed = true, side.Unanswered, n.listStands(sessionID, found.last, side)
	}
	if found.listed {
		return found
	}
	return nativeRecipient{asked: found.asked, unread: found.unread, logged: found.logged}
}

func (r nativeRecipient) woken(sessionID string, read legionEntryRead) (string, legionEntryRead) {
	if r.end == "" || r.end == sessionID {
		return sessionID, read
	}
	return r.end, legionEntryRead{}
}

func (n *nativeRecipients) present(ctx context.Context, sessionID string, found nativeRecipient) nativeRecipient {
	ctx, cancel := clock.WithShownTimeout(n.clock, ctx, sendRequestBound(sendSessionReadTimeout))
	defer cancel()
	const line = "listener could not read whether the recipient of a message runs on the new path"
	reader, err := n.reader(ctx, sessionID, found.last)
	if err == nil && reader == "" {
		return found
	}
	found.end = reader
	var held heardPresence
	if err == nil {
		held, err = n.readPresence(ctx, reader)
	}
	if err != nil {
		n.unread(line, sessionID, err)
		found.err = errRecipientPresenceUnread
		return found
	}
	now := n.clock.Now()
	found.runs = held.StateAt(now) == session.Live
	if !found.runs && !held.service.AbsenceKnown(now) {
		if held.serviceErr != nil {
			n.unread(line, sessionID, held.serviceErr)
		}
		found.err = errRecipientAbsenceUnknown
	}
	for _, process := range held.Entries {
		at := max(found.known.LastSeen, process.StoredAt.UnixMilli())
		if record := process.Record; record != nil {
			found.known = session.KnownSession{SessionID: sessionID, Title: record.Title, Capabilities: record.Capabilities}
		}
		found.known.LastSeen = at
		if found.last != nil && at > found.entry.UpdatedAt {
			found.entry.UpdatedAt, found.entry.CredentialAt = at, at
		}
	}
	return found
}

func (n *nativeRecipients) pathUnread(sessionID string, err error) nativeRecipient {
	n.unread("listener could not read which path serves the recipient of a message", sessionID, err)
	return nativeRecipient{path: pathNotKnown, err: errRecipientPathUnread}
}

func (n *nativeRecipients) unread(line, sessionID string, err error) {
	n.logger.Warn(line, slog.String("session_id", sessionID), slog.String("error", err.Error()))
}

var errMalformedSessionList = errors.New("malformed session list")

func lastListEntry(ctx context.Context, client *bus.Client, sessionID string) (*loggedEntry, error) {
	stored, err := client.LastStoredMessage(ctx, native.SessionListPrefix+sessionID)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the last list entry of session %s: %w", sessionID, err)
	}
	lines, err := listenerwire.ParseStoredHeaderBlock(stored.HeaderBlock)
	header := make(map[string][]string, len(lines))
	for _, line := range lines {
		header[line.Key] = append(header[line.Key], line.Value)
	}
	entry := loggedEntry{seq: stored.Sequence, at: stored.Time}
	if err == nil {
		entry.Entry, err = listentry.Decode(header, stored.Data)
	}
	if err != nil {
		return nil, fmt.Errorf("read the last list entry of session %s, stored at %d: %w: %w", sessionID, stored.Sequence, errMalformedSessionList, err)
	}
	return &entry, nil
}

func (e loggedEntry) rights(sessionID string) (native.CanonicalScope, error) {
	var rights native.CanonicalScope
	if err := json.Unmarshal(e.List.Scope, &rights); err != nil {
		return native.CanonicalScope{}, fmt.Errorf("read the rights of the last list entry of session %s, stored at %d: %w: %w", sessionID, e.seq, errMalformedSessionList, err)
	}
	return rights, nil
}

func (e loggedEntry) registration(sessionID string, now time.Time) (session.SessionEntry, error) {
	rights, err := e.rights(sessionID)
	if err != nil {
		return session.SessionEntry{}, err
	}
	return session.SessionEntry{
		SessionID: sessionID, Projects: rights.Projects, BrokerToken: true, ProjectsCheckedAt: now.UnixMilli(),
		UpdatedAt: e.at.UnixMilli(), CredentialAt: e.at.UnixMilli(),
	}, nil
}

type heardPresence struct {
	presence.SessionPresence
	service    presence.ServiceRecord
	serviceErr error
}

func (n *nativeRecipients) readPresence(ctx context.Context, sessionID string) (heardPresence, error) {
	js, err := jetstream.New(n.client.Connection())
	if err != nil {
		return heardPresence{}, err
	}
	held, _, err := bus.BoundedOnConnection(ctx, n.client, func() (held heardPresence, err error) {
		held.service, held.serviceErr = presence.ReadServiceRecord(ctx, js, native.ReadServiceKey)
		held.SessionPresence, err = presence.ReadSession(ctx, js, sessionID)
		return held, err
	})
	return held, err
}

func (n *nativeRecipients) reader(ctx context.Context, sessionID string, last *loggedEntry) (string, error) {
	first := last.node(sessionID)
	first.OnNewPath = true
	way, err := handoverWay(first, func(next string) (mailrules.HandoverNode, error) {
		entry, err := lastListEntry(ctx, n.client, next)
		return entry.node(next), err
	})
	if err != nil {
		return "", err
	}
	end := mailrules.FollowHandovers(sessionID, way)
	if end.Nowhere {
		return "", nil
	}
	return cmp.Or(end.End, sessionID), nil
}

func handoverWay(first mailrules.HandoverNode, read func(sessionID string) (mailrules.HandoverNode, error)) ([]mailrules.HandoverNode, error) {
	way := []mailrules.HandoverNode{first}
	for next := first.To; next != "" && !slices.ContainsFunc(way, func(node mailrules.HandoverNode) bool { return node.Session == next }); {
		node, err := read(next)
		if err != nil {
			return nil, err
		}
		way = append(way, node)
		next = node.To
	}
	return way, nil
}

func (e *loggedEntry) node(sessionID string) mailrules.HandoverNode {
	node := mailrules.HandoverNode{Session: sessionID, Known: true, OnNewPath: true}
	if e == nil {
		return node
	}
	node.Number, node.OnNewPath = e.seq, e.Kind() != listentry.MoveEnd
	if first := e.List.FirstSeq; first != nil {
		node.FirstNumber = *first
	}
	if handover := e.List.Handover; handover != nil {
		node.To = handover.To
	}
	return node
}
