package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

type executorPolicyRecords struct {
	client *bus.Client
	clock  clock.Clock
	roles.Windows
	ttl time.Duration
}

func executorHolderPolicy(client *bus.Client, cfg listenerDeliveryHandlerConfig) func(context.Context, string) (roles.Resolution, error) {
	live, horizon, ttl := session.LiveWindow, session.GoneHorizon, session.BucketMaxAge
	if cfg.sessions != nil {
		live, horizon = cfg.sessions.Windows()
		ttl = cfg.sessions.TTL()
	}
	now := cfg.now
	if now == nil {
		now = cfg.clk().Now
	}
	reader := executorPolicyRecords{
		client:  client,
		clock:   cfg.clk(),
		ttl:     ttl,
		Windows: roles.Windows{Live: live, Horizon: horizon, Now: now},
	}
	return func(ctx context.Context, role string) (roles.Resolution, error) {
		return roles.ResolveHolder(ctx, reader, reader, role)
	}
}

func (r executorPolicyRecords) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	kv, err := bus.OpenKeyValue(ctx, r.client.Connection(), r.client.JS(), bus.RoleClaimBucket)
	if err != nil {
		return store.RoleClaim{}, err
	}
	entry, answered, err := bus.BoundedOn(ctx, kv, func() (bus.LeaderEntry, error) { return kv.ReadFromLeader(ctx, role) })
	switch {
	case !answered || err != nil:
		return store.RoleClaim{}, fmt.Errorf("read role %s's claim: %w", role, err)
	case entry.Kind == bus.LeaderAbsent || entry.Kind == bus.LeaderMarker:
		return store.RoleClaim{}, nil
	case entry.Kind == bus.LeaderServerWritten:
		return store.RoleClaim{}, fmt.Errorf("%w: role %s's key holds a message the server wrote", store.ErrMalformedRoleClaim, role)
	}
	claim, err := store.DecodeRoleClaim(entry.Value)
	if err != nil {
		return store.RoleClaim{}, err
	}
	claim.Revision = entry.Revision
	return claim, nil
}

func (r executorPolicyRecords) Holder(ctx context.Context, id string) (session.SessionEntry, error) {
	ctx, cancel := clock.WithShownTimeout(r.clock, ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	kv, err := bus.OpenKeyValue(ctx, r.client.Connection(), r.client.JS(), bus.SessionBucket)
	if err != nil {
		return session.SessionEntry{}, err
	}
	entry, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.NewestFromLeader(ctx, id) })
	if !answered {
		return session.SessionEntry{}, fmt.Errorf("read session %s from the bucket: %w", id, err)
	}
	if errors.Is(err, nats.ErrKeyNotFound) {
		stream, subject := "KV_"+bus.SessionBucket, "$KV."+bus.SessionBucket+"."+id
		read, readErr := bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: listenerRoleRequests{client: r.client}}, stream, subject, "session_read")
		switch {
		case readErr != nil:
			err = fmt.Errorf("read session %s from the bucket: %w", id, readErr)
		case read.Listed && !read.Marker:
			err = fmt.Errorf("read session %s from the bucket: bus: stream %s, subject %s holds a value at sequence %d stored after the read that found none: %w", id, stream, subject, read.Seq, bus.ErrSubjectExists)
		}
	}
	if errors.Is(err, bus.ErrRefused) {
		return session.SessionEntry{}, fmt.Errorf("%w: %w", nats.ErrKeyNotFound, err)
	}
	if err != nil {
		return session.SessionEntry{}, err
	}
	if entry.Operation() != nats.KeyValuePut {
		return session.SessionEntry{}, nats.ErrKeyNotFound
	}
	holder, err := session.DecodeEntry(id, entry.Value())
	if err != nil {
		return session.SessionEntry{}, nats.ErrKeyNotFound
	}
	created := entry.Created()
	if created.IsZero() && holder.UpdatedAt > 0 {
		created = time.UnixMilli(holder.UpdatedAt)
	}
	if r.ttl > 0 && !created.IsZero() && r.Windows.Now().After(created.Add(r.ttl)) {
		return session.SessionEntry{}, nats.ErrKeyNotFound
	}
	return holder, nil
}

func (executorPolicyRecords) LastSeen(string) int64 { return 0 }
