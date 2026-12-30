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
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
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
	member  sessionpath.MemberOf
}

func preparesASignIn(schema string) func(context.Context, *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error {
		if err := (sessionpath.Store{Schema: schema}).PrepareAdmit(ctx, conn); err != nil {
			return err
		}
		if err := (sessionlist.Store{Schema: schema}).PrepareHold(ctx, conn); err != nil {
			return err
		}
		return logindb.PrepareWrites(ctx, conn)
	}
}

func newSessionPaths(pool *pgxpool.Pool, schema string, settings config.NATSSessionPaths, looks bool, metrics *natscallout.Metrics) sessionPaths {
	writes := logindb.NewWrites(pool)
	return sessionPaths{
		store: sessionpath.Store{Pool: pool, Schema: schema, Writes: writes}, lists: sessionlist.Store{Pool: pool, Schema: schema, Looks: looks, Writes: writes},
		rules: settings.Rules, text: settings.Install, metrics: metrics,
	}
}

func (p *sessionPaths) withDispatch(cfg config.Config, client *projectaccess.Client) {
	if client != nil {
		domains := cfg.WorkspaceDomains()
		p.member = func(ctx context.Context, person string) (rights.Member, error) {
			kind, err := client.MemberKindOrKept(ctx, person)
			if err != nil {
				return rights.MemberUnknown, err
			}
			return projectaccess.ClassifyMember(kind, person, domains)
		}
	}
	if cfg.NATS.AccessKeys != nil {
		access := &people.Access{Keys: *cfg.NATS.AccessKeys, CutOn: cfg.NATS.ServerNames != nil}
		p.store.Access, p.lists.Access = access, access
	}
}

func (p sessionPaths) memberKinds() (member sessionpath.MemberOf, each bool) {
	return p.member, p.store.Access != nil
}

func (p sessionPaths) checkJudges(hub *natscallout.Deps) error {
	switch {
	case p.store.Access == nil:
		return nil
	case p.member == nil:
		return errors.New(config.NATSAccessKeysVariable + " is set, but this broker cannot ask Dispatch what kind of member a person is, so it could judge nobody by the list")
	case hub != nil && (hub.Member == nil || !hub.EachMember):
		return errors.New(config.NATSAccessKeysVariable + " is set, but the sign-in at the hub does not ask what kind of member each person is, so it could judge nobody by the list")
	}
	return nil
}

func (p sessionPaths) reading(ctx context.Context) func(error) {
	ended := p.metrics.Reading(ctx, natscallout.ReadPath)
	return func(err error) {
		if errors.Is(err, sessionpath.ErrUnknownPath) {
			ended(natscallout.BadRow, nil)
			return
		}
		ended(natscallout.ReadOK, err)
	}
}

func (p sessionPaths) inTokens() oauth.PathSettings {
	settings := oauth.PathSettings{
		Tell: func(ctx context.Context, r sessionpath.TokenRequest) (sessionpath.Told, error) {
			reading := p.reading(ctx)
			told, err := p.store.Tell(ctx, p.rules, r)
			reading(err)
			return told, err
		},
		Stored:      p.standing(p.store.Stored),
		Serves:      p.standing(p.store.Serves),
		Hub:         config.NATSAuthReader(),
		ListDiffers: p.listDiffers,
		Install:     p.text,
	}
	if member, each := p.memberKinds(); each {
		settings.Member = member
	}
	return settings
}

func (p sessionPaths) standing(ask func(context.Context, sessionpath.Rules, sessionpath.Login) (sessionpath.Standing, error)) func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
	return func(ctx context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
		if p.rules.Offer == sessionpath.Restoring {
			return ask(ctx, p.rules, l)
		}
		reading := p.reading(ctx)
		standing, err := ask(ctx, p.rules, l)
		reading(err)
		return standing, err
	}
}

func (p sessionPaths) holdList(ctx context.Context, session string, list sessionlist.List, lasts time.Duration) (string, []string, error) {
	ended := p.metrics.Reading(ctx, natscallout.ReadProjectList)
	id, differs, err := p.lists.Hold(ctx, session, list, lasts)
	if errors.As(err, new(*people.Changed)) {
		ended(natscallout.ReadChanged, nil)
		return id, differs, err
	}
	ended(natscallout.ReadOK, err)
	return id, differs, err
}

func (p sessionPaths) listDiffers(ctx context.Context, session string, list sessionlist.List) ([]string, error) {
	ended := p.metrics.Reading(ctx, natscallout.ReadProjectList)
	differs, err := p.lists.Differs(ctx, session, list)
	ended(natscallout.ReadOK, err)
	return differs, err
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
	reading := p.reading(ctx)
	admission, refused, err := p.store.Admit(ctx, p.rules, login)
	reading(err)
	return admission, refused, err
}

func (p sessionPaths) log() {
	offers := map[sessionpath.Offer]string{sessionpath.NotOffered: "legacy", sessionpath.Offered: "legacy,native", sessionpath.Restoring: "restore"}
	newSessions := p.rules.NewSessions
	if newSessions == "" {
		newSessions = sessionpath.Legacy
	}
	slog.Info("session mail paths", "profiles", offers[p.rules.Offer], "named_sessions", len(p.rules.OfferedTo), "new_sessions", string(newSessions))
}

func (p sessionPaths) startMarkingRestores(ctx context.Context, login *loginDatabase) {
	if p.rules.Offer != sessionpath.Restoring {
		return
	}
	restores := &people.Restores{Store: people.Store{Pool: login.Pool, Schema: login.Schema}, Clock: clock.Real(), Log: slog.Default()}
	go restores.Run(ctx)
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
