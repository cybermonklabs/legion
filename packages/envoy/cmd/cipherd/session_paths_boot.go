package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natsgrant"
)

var nativeGrantBuild string

func nativeGrant() func(session string) (natsgrant.Permissions, error) {
	if nativeGrantBuild == "" {
		return nil
	}
	return func(session string) (natsgrant.Permissions, error) {
		subjects := strings.Split(strings.ReplaceAll(nativeGrantBuild, "SESSION", session), ",")
		return natsgrant.Permissions{Publish: subjects, Subscribe: subjects}, nil
	}
}

func refuseSessionPathSettings(paths config.NATSSessionPaths, granted bool) error {
	rules := paths.Rules
	var faults []string
	switch rules.Offer {
	case sessionpath.Restoring:
		return nil
	case sessionpath.Offered:
		if !granted {
			faults = append(faults, config.NATSSessionProfilesVariable+" offers native, and this release has no grant for a session on native")
		}
		if paths.Install == "" {
			faults = append(faults, config.NATSSessionProfilesVariable+" offers native, and "+config.NATSNativeInstallVariable+" does not say which versions can run it")
		}
	case sessionpath.NotOffered:
		if len(rules.OfferedTo) > 0 {
			faults = append(faults, config.NATSNativeSessionsVariable+" names sessions, and "+config.NATSSessionProfilesVariable+" does not offer native")
		}
	}
	if rules.NewSessions == sessionpath.Native && (rules.Offer != sessionpath.Offered || len(rules.OfferedTo) > 0) {
		faults = append(faults, config.NATSNewSessionPathVariable+" is native, and native is not offered to every session")
	}
	if len(faults) == 0 {
		return nil
	}
	return errors.New("the settings of the sessions' mail paths do not go together: " + strings.Join(faults, "; "))
}

type sessionPaths struct {
	store   sessionpath.Store
	lists   sessionlist.Store
	rules   sessionpath.Rules
	text    string
	metrics *natscallout.Metrics
}

func preparesASignIn(schema string) func(context.Context, *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error {
		if err := logindb.PrepareWrites(ctx, conn); err != nil {
			return err
		}
		if err := (sessionpath.Store{Schema: schema}).PrepareAdmit(ctx, conn); err != nil {
			return err
		}
		return sessionlist.Store{Schema: schema}.PrepareHold(ctx, conn)
	}
}

func newSessionPaths(pool *pgxpool.Pool, schema string, settings config.NATSSessionPaths, looks bool, metrics *natscallout.Metrics) sessionPaths {
	writes := logindb.NewWrites(pool)
	return sessionPaths{
		store: sessionpath.Store{Pool: pool, Schema: schema, Writes: writes}, lists: sessionlist.Store{Pool: pool, Schema: schema, Looks: looks, Writes: writes},
		rules: settings.Rules, text: settings.Install, metrics: metrics,
	}
}

func (p sessionPaths) reading(ctx context.Context, read natscallout.Read) func(error) error {
	counted, ended := p.metrics.Reading(ctx, read), sessionpath.Reading(ctx, clock.Real(), p.store.Pool)
	return func(err error) error {
		if errors.Is(err, sessionpath.ErrUnknownPath) {
			counted(natscallout.BadRow, nil)
			return err
		}
		counted(natscallout.ReadOK, err)
		return ended(err)
	}
}

func watchPathPool(registry *metrics.Registry, pool, login *pgxpool.Pool) {
	name := "paths"
	if pool == login {
		name = "login"
	}
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: "broker_nats_path_pool_connections", Help: "Database connections of the pool that reads the sessions' mail paths, by pool (paths, login) and state (busy, idle, opening)."},
		{Name: "broker_nats_path_pool_waits_total", Counter: true, Help: "Reads and writes over the pool that reads the sessions' mail paths that found no free connection, by pool and " +
			"result: served (a connection came free or opened in time) and gave_up (the time ended first, or had ended before)."},
	}, func() [][]metrics.GaugeSample {
		stat := pool.Stat()
		sample := func(label, word string, value int64) metrics.GaugeSample {
			return metrics.GaugeSample{Labels: [][2]string{{"pool", name}, {label, word}}, Value: value}
		}
		return [][]metrics.GaugeSample{
			{sample("state", "busy", int64(stat.AcquiredConns())), sample("state", "idle", int64(stat.IdleConns())), sample("state", "opening", int64(stat.ConstructingConns()))},
			{sample("result", "served", stat.EmptyAcquireCount()), sample("result", "gave_up", stat.CanceledAcquireCount())},
		}
	})
}

func (p sessionPaths) inTokens() oauth.PathSettings {
	return oauth.PathSettings{
		Tell: func(ctx context.Context, r sessionpath.TokenRequest) (sessionpath.Told, error) {
			reading := p.reading(ctx, natscallout.ReadPath)
			told, err := p.store.Tell(ctx, p.rules, r)
			return told, reading(err)
		},
		Stored:      p.standing(p.store.Stored),
		Serves:      p.standing(p.store.Serves),
		Hub:         config.NATSAuthReader(),
		ListDiffers: p.listDiffers,
		Install:     p.text,
	}
}

func (p sessionPaths) standing(ask func(context.Context, sessionpath.Rules, sessionpath.Login) (sessionpath.Standing, error)) func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
	return func(ctx context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
		if p.rules.Offer == sessionpath.Restoring {
			return ask(ctx, p.rules, l)
		}
		reading := p.reading(ctx, natscallout.ReadPath)
		standing, err := ask(ctx, p.rules, l)
		return standing, reading(err)
	}
}

func (p sessionPaths) holdList(ctx context.Context, session string, list sessionlist.List, lasts time.Duration) (string, []string, error) {
	reading := p.reading(ctx, natscallout.ReadProjectList)
	id, differs, err := p.lists.Hold(ctx, session, list, lasts)
	return id, differs, reading(err)
}

func (p sessionPaths) listDiffers(ctx context.Context, session string, list sessionlist.List) ([]string, error) {
	reading := p.reading(ctx, natscallout.ReadProjectList)
	differs, err := p.lists.Differs(ctx, session, list)
	return differs, reading(err)
}

func (p sessionPaths) routes(cfg config.Config, tokens natscallout.PlatformTokens) api.SessionPaths {
	routes := api.SessionPaths{Store: p.store, Rules: p.rules, Movers: cfg.NATS.SessionMovers()}
	if len(tokens.Verifiers) > 0 {
		routes.Token = tokens.Verify
	}
	return routes
}

func (p sessionPaths) atTheHub(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
	if p.rules.Offer == sessionpath.Restoring {
		return p.store.Admit(ctx, p.rules, login)
	}
	reading := p.reading(ctx, natscallout.ReadPath)
	admission, refused, err := p.store.Admit(ctx, p.rules, login)
	return admission, refused, reading(err)
}

func (p sessionPaths) log() {
	offers := map[sessionpath.Offer]string{sessionpath.NotOffered: "legacy", sessionpath.Offered: "legacy,native", sessionpath.Restoring: "restore"}
	newSessions := p.rules.NewSessions
	if newSessions == "" {
		newSessions = sessionpath.Legacy
	}
	slog.Info("session mail paths", "profiles", offers[p.rules.Offer], "named_sessions", len(p.rules.OfferedTo), "new_sessions", string(newSessions))
}

func (p sessionPaths) sweep(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	cuts, failing := ends.Store{Pool: p.store.Pool, Schema: p.store.Schema}, false
	for {
		sweeping, cancel := context.WithTimeout(ctx, time.Minute)
		err := errors.Join(p.store.Sweep(sweeping), p.lists.Sweep(sweeping), cuts.Sweep(sweeping))
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !failing:
			slog.Warn("broker: delete the mail paths and the lists of projects that count as none, and the ends of paths whose connections were cut a day ago", "error", err)
		case err == nil && failing:
			slog.Info("broker: the mail paths, the lists of projects and the ends of paths that count no more are deleted again")
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
