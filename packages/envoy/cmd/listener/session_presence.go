package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const presenceWritesMetric = "envoy_listener_presence_writes_total"

const (
	presenceWritten   = "written"
	presenceFailed    = "failed"
	presenceUnkeyable = "unkeyable"
)

const (
	presenceCallTimeout      = 400 * time.Millisecond
	presenceWriteAfterBudget = 1250 * time.Millisecond
	presenceWarningInterval  = time.Minute
)

func newPresenceWrites(met *metrics.Registry) *metrics.FixedCounter {
	return met.NewFixedCounter(presenceWritesMetric,
		"Presence records the listener wrote for the registrations it accepted, by outcome: written; failed, a put that was refused, had no answer in its time or had no time left; or unkeyable, a session id or client instance id that fits no key, for which nothing was sent",
		metrics.Label{Name: "outcome", Values: []string{presenceWritten, presenceFailed, presenceUnkeyable}})
}

type presenceWriter struct {
	client *bus.Client
	clock  clock.Clock
	logger *logging.Logger
	writes *metrics.FixedCounter

	mu        sync.Mutex
	warnedAt  time.Time
	putWarned bool
}

func presentEntry(body listenerwire.SubscribeRequest, machineID string) session.SessionEntry {
	entry := sessionEntryFromSubscribe(body, machineID, sessionDeliveryOutcome{}, session.TokenProjects{}, false, session.SessionEntry{})
	entry.SessionID = body.SessionID
	return entry
}

func (p *presenceWriter) registered(ctx context.Context, entry session.SessionEntry, budgetEnds time.Time) {
	if p == nil {
		return
	}
	deadline := p.clock.Now().Add(requestBoundAtLeast(presenceCallTimeout))
	if last := budgetEnds.Add(requestBoundAtLeast(presenceWriteAfterBudget)); last.Before(deadline) {
		deadline = last
	}
	_ = p.write(ctx, entry, entry.ClientInstanceID, deadline)
}

func (p *presenceWriter) write(ctx context.Context, entry session.SessionEntry, clientInstanceID string, deadline time.Time) error {
	if p == nil {
		return nil
	}
	if _, err := native.PresenceKey(entry.SessionID, clientInstanceID); err != nil {
		p.writes.Inc(presenceUnkeyable)
		return err
	}
	bounded, cancel := p.clock.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	shown, _ := clock.WithShownDeadline(bounded)
	record := presenceRecord(entry, clientInstanceID)
	return p.putPresence(shown, record, false)
}

var errNoPresenceToRenew = errors.New("this process has no presence to renew")

func (p *presenceWriter) renewed(ctx context.Context, entry session.SessionEntry) error {
	if p == nil {
		return errNoPresenceToRenew
	}
	bounded, cancel := clock.WithShownTimeout(p.clock, ctx, requestBoundAtLeast(presenceCallTimeout))
	defer cancel()
	return p.putPresence(bounded, presenceRecord(entry, entry.ClientInstanceID), true)
}

func (p *presenceWriter) putPresence(ctx context.Context, record native.Presence, renewExisting bool) error {
	_, _, err := bus.BoundedOnConnection(ctx, p.client, func() (uint64, error) {
		conn := p.client.Connection()
		if renewExisting {
			return renewStoredPresence(ctx, conn, record)
		}
		return presence.Write(ctx, conn, record.SessionID, record)
	})
	if errors.Is(err, errNoPresenceToRenew) {
		return err
	}
	if err != nil {
		p.noteFailed(record.SessionID, err)
		return err
	}
	p.noteWritten()
	return nil
}

func renewStoredPresence(ctx context.Context, conn *nats.Conn, stated native.Presence) (uint64, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return 0, err
	}
	present, err := presence.ReadSession(ctx, js, stated.SessionID)
	if err != nil {
		return 0, err
	}
	own := slices.IndexFunc(present.Entries, func(entry presence.PresenceEntry) bool {
		return entry.ClientInstanceID == stated.ClientInstanceID
	})
	if own < 0 {
		return 0, errNoPresenceToRenew
	}
	entry := present.Entries[own]
	key, err := stated.Key()
	if err != nil {
		return 0, err
	}
	if entry.Record != nil && entry.Record.SessionID == stated.SessionID &&
		entry.Record.ClientInstanceID == stated.ClientInstanceID {
		stated = *entry.Record
	}
	value, err := native.EncodePresence(stated)
	if err != nil {
		return 0, err
	}
	bucket, err := js.KeyValue(ctx, native.PresenceBucket)
	if err != nil {
		return 0, err
	}
	return bucket.Update(ctx, key, value, entry.Revision)
}

func presenceRecord(entry session.SessionEntry, clientInstanceID string) native.Presence {
	record := native.Presence{
		SessionID: entry.SessionID, ClientInstanceID: clientInstanceID,
		Plugin: entry.Plugin, PluginVersion: entry.PluginVersion,
		MachineID: entry.MachineID, Host: entry.Host, MachineLabel: entry.MachineLabel,
		Dir: entry.Dir, Title: entry.Title, Capabilities: entry.Capabilities,
	}
	if place := entry.TmuxPlace; place != nil {
		record.TmuxPlace = &native.TmuxPlace{
			Socket: place.Socket, ServerPID: place.ServerPID, SessionName: place.SessionName,
			WindowID: place.WindowID, WindowIndex: uint64(place.WindowIndex), WindowName: place.WindowName,
			PaneID: place.PaneID, PaneIndex: uint64(place.PaneIndex),
			Layout: place.Layout, Zoomed: place.Zoomed,
		}
	}
	return native.FitPresence(record)
}

func (p *presenceWriter) noteFailed(sessionID string, err error) {
	p.writes.Inc(presenceFailed)
	if !p.mayWarn(true) {
		return
	}
	p.logger.Warn("listener does not know that a session's presence record is written; if this lasts, check that the bucket exists and that this user may write it",
		slog.String("bucket", "KV_"+native.PresenceBucket),
		slog.String("session_id", sessionID),
		slog.String("error", err.Error()))
}

func (p *presenceWriter) mayWarn(ofPut bool) bool {
	now := p.clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.warnedAt.IsZero() && now.Sub(p.warnedAt) < presenceWarningInterval {
		return false
	}
	p.warnedAt = now
	p.putWarned = p.putWarned || ofPut
	return true
}

func (p *presenceWriter) noteWritten() {
	p.writes.Inc(presenceWritten)
	p.mu.Lock()
	ended := p.putWarned
	p.putWarned = false
	p.mu.Unlock()
	if ended {
		p.logger.Info("listener writes presence records again", slog.String("bucket", "KV_"+native.PresenceBucket))
	}
}

func (p *presenceWriter) stopped(ctx context.Context, sessionID, clientInstanceID string, endedAt time.Time) {
	if p == nil {
		return
	}
	if _, err := native.PresenceKey(sessionID, clientInstanceID); err != nil {
		return
	}
	bounded, cancel := clock.WithShownTimeout(p.clock, context.WithoutCancel(ctx), requestBoundAtLeast(presenceCallTimeout))
	defer cancel()
	_, _, err := bus.BoundedOnConnection(bounded, p.client, func() (struct{}, error) {
		return struct{}{}, p.deleteRecord(bounded, sessionID, clientInstanceID, endedAt)
	})
	if err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) && p.mayWarn(false) {
		p.logger.Warn("listener does not know that a stopped process's presence record is deleted; while the record stands, the process reads as live until the record ages",
			slog.String("session_id", sessionID), slog.String("client_instance_id", clientInstanceID), slog.String("error", err.Error()))
	}
}

func (p *presenceWriter) deleteRecord(ctx context.Context, sessionID, clientInstanceID string, endedAt time.Time) error {
	js, err := jetstream.New(p.client.Connection())
	if err != nil {
		return err
	}
	held, err := presence.ReadSession(ctx, js, sessionID)
	if err != nil {
		return err
	}
	own := slices.IndexFunc(held.Entries, func(entry presence.PresenceEntry) bool { return entry.ClientInstanceID == clientInstanceID })
	if own < 0 {
		return nil
	}
	_, err = presence.StopIf(ctx, js, sessionID, presence.StopConditions{
		ClientInstanceID: clientInstanceID, InstanceMissing: clientInstanceID == "",
		Revision: held.Entries[own].Revision, EndedAt: endedAt,
	})
	return err
}
