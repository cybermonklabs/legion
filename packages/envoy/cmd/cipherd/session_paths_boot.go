package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natsgrant"
)

// sessionPathPoolSize is the connections of the pool that every question about a session's mail path
// uses, so that a table of paths that does not answer takes none that a secret request waits on.
const sessionPathPoolSize = 8

// nativeGrantBuild is the subjects, parted by commas, that a session on sessionpath.Native may publish
// and subscribe to, SESSION standing for its id. The linker sets it in a test build alone: this
// release has no grant for that path, and so refuses to start where a setting offers it
// (refuseSessionPathSettings).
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

// refuseSessionPathSettings refuses settings that do not go together. While the stack restores its
// database they stand as they will be afterwards, and none of them is used.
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
	store sessionpath.Store
	lists sessionlist.Store
	rules sessionpath.Rules
	text  string
}

func newSessionPaths(pool *pgxpool.Pool, schema string, settings config.NATSSessionPaths) sessionPaths {
	return sessionPaths{
		store: sessionpath.Store{Pool: pool, Schema: schema}, lists: sessionlist.Store{Pool: pool, Schema: schema},
		rules: settings.Rules, text: settings.Install,
	}
}

func (p sessionPaths) inTokens() oauth.PathSettings {
	return oauth.PathSettings{
		Tell: func(ctx context.Context, r sessionpath.TokenRequest) (sessionpath.Told, error) {
			return p.store.Tell(ctx, p.rules, r)
		},
		Stored: func(ctx context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
			return p.store.Stored(ctx, p.rules, l)
		},
		ListDiffers: p.lists.Differs,
		Install:     p.text,
	}
}

func (p sessionPaths) routes(cfg config.Config, tokens natscallout.PlatformTokens) api.SessionPaths {
	routes := api.SessionPaths{Store: p.store, Rules: p.rules, Movers: cfg.NATS.SessionMovers()}
	if len(tokens.Verifiers) > 0 {
		routes.Token = tokens.Verify
	}
	return routes
}

func (p sessionPaths) atTheHub(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
	return p.store.Admit(ctx, p.rules, login)
}

func (p sessionPaths) log() {
	offers := map[sessionpath.Offer]string{sessionpath.NotOffered: "legacy", sessionpath.Offered: "legacy,native", sessionpath.Restoring: "restore"}
	newSessions := p.rules.NewSessions
	if newSessions == "" {
		newSessions = sessionpath.Legacy
	}
	slog.Info("session mail paths", "profiles", offers[p.rules.Offer], "named_sessions", len(p.rules.OfferedTo), "new_sessions", string(newSessions))
}

// sweep deletes the paths and the lists of projects that count as none, apart from the broker's other clean-ups: those go on
// while the login's database is away.
func (p sessionPaths) sweep(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	failing := false
	for {
		sweeping, cancel := context.WithTimeout(ctx, time.Minute)
		err := errors.Join(p.store.Sweep(sweeping), p.lists.Sweep(sweeping))
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !failing:
			slog.Warn("broker: delete the mail paths and the lists of projects that count as none", "error", err)
		case err == nil && failing:
			slog.Info("broker: the mail paths and the lists of projects that count as none are deleted again")
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
