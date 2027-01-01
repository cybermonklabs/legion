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
)

type nativeRecipient struct {
	path  recipientPath
	last  *loggedEntry
	entry session.SessionEntry
	known session.KnownSession
	runs  bool
	err   error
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

func (n *nativeRecipients) look(ctx context.Context, sessionID string, entry session.SessionEntry, registered bool) nativeRecipient {
	if n == nil || !native.ValidNativeSessionID(sessionID) {
		return nativeRecipient{}
	}
	side := n.delivery.lastSide(sessionID, nil)
	if registered && !entry.ServedElsewhere() && side.Side != sessionpath.NotOld {
		return nativeRecipient{}
	}
	ctx, cancel := clock.WithShownTimeout(n.clock, ctx, sendRequestBound(sendSessionReadTimeout))
	defer cancel()
	if side.Side == sessionpath.NotKnown && side.Lack == sessionpath.LacksRead {
		side = n.delivery.askSide(ctx, sessionID, nil)
	}
	if side.Moved && side.Side == sessionpath.Old {
		return nativeRecipient{}
	}
	last, err := n.lastEntry(ctx, sessionID)
	switch {
	case err != nil:
		return n.pathUnread(sessionID, err)
	case side.Moved:
	case last != nil && last.Kind() == listentry.MoveEnd:
		return nativeRecipient{}
	case last != nil, side.Side == sessionpath.NotOld && !side.Word, side.Side == sessionpath.NotKnown && side.Lack == sessionpath.LacksSide:
	case side.Side == sessionpath.NotKnown:
		return n.pathUnread(sessionID, &sideNotKnownError{lack: side.Lack})
	default:
		return nativeRecipient{}
	}
	found := nativeRecipient{path: onNewPath, last: last}
	if last != nil {
		if found.entry, err = last.registration(sessionID, n.clock.Now()); err != nil {
			return n.pathUnread(sessionID, err)
		}
	}
	return found
}

func (n *nativeRecipients) present(ctx context.Context, sessionID string, found nativeRecipient) nativeRecipient {
	ctx, cancel := clock.WithShownTimeout(n.clock, ctx, sendRequestBound(sendSessionReadTimeout))
	defer cancel()
	held, err := n.readPresence(ctx, sessionID, found.last)
	if err != nil {
		n.unread("listener could not read whether the recipient of a message runs on the new path", sessionID, err)
		found.err = errRecipientPresenceUnread
		return found
	}
	found.runs = held.StateAt(n.clock.Now()) == session.Live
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

func (n *nativeRecipients) lastEntry(ctx context.Context, sessionID string) (*loggedEntry, error) {
	stored, err := n.client.LastStoredMessage(ctx, native.SessionListPrefix+sessionID)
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
		return nil, fmt.Errorf("read the last list entry of session %s, stored at %d: %w", sessionID, stored.Sequence, err)
	}
	return &entry, nil
}

func (e loggedEntry) registration(sessionID string, now time.Time) (session.SessionEntry, error) {
	var rights native.CanonicalScope
	if err := json.Unmarshal(e.List.Scope, &rights); err != nil {
		return session.SessionEntry{}, fmt.Errorf("read the rights of the last list entry of session %s, stored at %d: %w", sessionID, e.seq, err)
	}
	return session.SessionEntry{
		SessionID: sessionID, Projects: rights.Projects, BrokerToken: true, ProjectsCheckedAt: now.UnixMilli(),
		UpdatedAt: e.at.UnixMilli(), CredentialAt: e.at.UnixMilli(),
	}, nil
}

func (n *nativeRecipients) readPresence(ctx context.Context, sessionID string, last *loggedEntry) (presence.SessionPresence, error) {
	reader, err := n.reader(ctx, sessionID, last)
	if err != nil || reader == "" {
		return presence.SessionPresence{}, err
	}
	js, err := jetstream.New(n.client.Connection())
	if err != nil {
		return presence.SessionPresence{}, err
	}
	held, _, err := bus.BoundedOnConnection(ctx, n.client, func() (presence.SessionPresence, error) {
		return presence.ReadSession(ctx, js, reader)
	})
	return held, err
}

func (n *nativeRecipients) reader(ctx context.Context, sessionID string, last *loggedEntry) (string, error) {
	way := []mailrules.HandoverNode{last.node(sessionID)}
	way[0].OnNewPath = true
	for next := way[0].To; next != "" && !slices.ContainsFunc(way, func(node mailrules.HandoverNode) bool { return node.Session == next }); {
		entry, err := n.lastEntry(ctx, next)
		if err != nil {
			return "", err
		}
		way = append(way, entry.node(next))
		next = way[len(way)-1].To
	}
	end := mailrules.FollowHandovers(sessionID, way)
	if end.Nowhere {
		return "", nil
	}
	return cmp.Or(end.End, sessionID), nil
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
