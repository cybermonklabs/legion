package natscallout

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	authSubject      = "$SYS.REQ.USER.AUTH"
	queueGroup       = "envoy-auth"
	serverXKeyHeader = "Nats-Server-Xkey"
	// inboxPrefix is the prefix of the service's own connection's reply inboxes, which no other
	// client of the hub takes.
	inboxPrefix = "_INBOX_envoy_auth"
)

// connectionName is the name the service's own connection carries in the server's listings:
// `envoy-auth <build> hold-aware` when holdAware is true (this replica reads the hold row,
// Deps.Hold != nil), or `envoy-auth <build>` when it does not, and in a stamped binary the build
// bus appends to every connection name after it (`… legion@<commit>`). The writer hold's report
// (envoy-infra hold) admits a connection of the service's static user only under a name ending
// ` hold-aware`, or ` hold-aware` and that one build word, the mark of a replica whose decision
// refuses every client but the operator while the hold row holds held (outsideTheHold); a replica
// of an older build, or one that reads no hold row, names its connection without ` hold-aware`,
// and its connection stops the hold.
func connectionName(holdAware bool) string {
	name := "envoy-auth " + buildName()
	if holdAware {
		return name + " hold-aware"
	}
	return name
}

// connectionBuild is the build this binary names after its connection names
// (buildversion.ConnectionBuild): legion@<commit>, or "" for a build that holds no commit. A test
// replaces it.
var connectionBuild = buildversion.ConnectionBuild

// buildName names the build the service runs, one word: the first 12 characters of the commit
// connectionBuild names (legion@<commit>: the commit the image stamps, or the one Go recorded
// building from a checkout with no change), so the name carries the build bus appends after it in
// short and never twice whole; "dev" for a build that holds no commit.
func buildName() string {
	_, commit, found := strings.Cut(connectionBuild(), "@")
	if !found || len(commit) < 12 {
		return "dev"
	}
	return commit[:12]
}

const concurrentDecisions = 64

const maxWaiting = 1024

const maxRefusing = 1024

func waitingRefusal(bound int) *Refusal {
	return refuse(labelWaitingBound, fmt.Sprintf("%d requests already wait for a decision slot on this replica, the most it holds", bound))
}

const pendingBytes = 64 << 20

const decideBudget = 1500 * time.Millisecond

func budgetRefusal(step string) *Refusal {
	return refuse(labelBudget, "decision exceeded its budget at "+step)
}

const drainBound = 5 * time.Second

const minimumDecision = 100 * time.Millisecond

type Settings struct {
	URLs                                   []string
	SeedFile, IssuerSeedFile, XKeySeedFile string
	Services                               []config.NATSService
	Protected                              *natsgrant.ProtectedConsumers
	Account                                string
	replica                                *replicaSettings
}

type Service struct {
	conn                 *nats.Conn
	sub                  *nats.Subscription
	answer               *answerer
	slots                chan struct{}
	clock                clock.Clock
	wait                 sync.WaitGroup
	waiting, refusing    atomic.Int64
	delivered            chan struct{}
	beat                 atomic.Int64
	done                 chan struct{}
	beaten, counted      chan struct{}
	stopReport, reported chan struct{}
	closeOnce            sync.Once
	settings             replicaSettings
}

type replicaSettings struct {
	tick, bound, budget            time.Duration
	maxWaiting, maxRefusing, slots int
	holdDelivery                   func()
	refusalWork                    func()
	redialWait                     func(pass int, wait time.Duration) time.Duration
}

func deployed() replicaSettings {
	return replicaSettings{
		tick: livenessTick, bound: livenessBound, budget: decideBudget,
		maxWaiting: maxWaiting, maxRefusing: maxRefusing, slots: concurrentDecisions,
	}
}

const (
	livenessTick  = time.Second
	livenessBound = 10 * time.Second
)

func (s *Service) beatWhileTurning() {
	defer close(s.beaten)
	ticker := clock.NewTicker(s.clock, s.settings.tick, false)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C():
			ticker.Took()
		}
		select {
		case s.slots <- struct{}{}:
			<-s.slots
			s.beat.Store(s.clock.Now().UnixNano())
			ticker.Next()
		case <-s.done:
			return
		}
	}
}

func Livez(service func() *Service) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if s := service(); s != nil {
			if age := s.clock.Now().Sub(time.Unix(0, s.beat.Load())); age > s.settings.bound {
				http.Error(w, fmt.Sprintf("the NATS auth service's loop last turned %s ago", age.Round(time.Second)), http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = w.Write([]byte("ok\n"))
	})
}

type DecideFunc func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error)

func Start(ctx context.Context, settings Settings, deps Deps) (*Service, error) {
	return start(ctx, settings, deps, Decide)
}

func StartDeciding(ctx context.Context, settings Settings, deps Deps, decide DecideFunc) (*Service, error) {
	return start(ctx, settings, deps, decide)
}

func start(_ context.Context, settings Settings, deps Deps, decide DecideFunc) (*Service, error) {
	if settings.Protected == nil {
		return nil, errors.New("natscallout: BROKER_NATS_LEGION_PROJECTS and BROKER_NATS_LISTENER_MACHINE_IDS must build the protected-consumer inventory before the auth service starts")
	}
	rs := deployed()
	if settings.replica != nil {
		rs = *settings.replica
	}
	clk := deps.clock()
	account, err := config.ParseNATSAccount(settings.Account)
	if err != nil {
		return nil, err
	}
	issuerPair, err := config.ReadSeedFile("BROKER_NATS_ISSUER_SEED_FILE", settings.IssuerSeedFile, nkeys.PrefixByteAccount)
	if err != nil {
		return nil, err
	}
	issuer, err := newIssuerKey(issuerPair)
	if err != nil {
		return nil, fmt.Errorf("natscallout: BROKER_NATS_ISSUER_SEED_FILE: %w", err)
	}
	if deps.ClickHouseIssuer == issuer.public {
		return nil, errors.New("natscallout: BROKER_NATS_CLICKHOUSE_ISSUER is the public key of BROKER_NATS_ISSUER_SEED_FILE's seed, which signs every answer; name the key whose seed the deployment holds for ClickHouse's JWTs")
	}
	curvePair, err := config.ReadSeedFile("BROKER_NATS_XKEY_SEED_FILE", settings.XKeySeedFile, nkeys.PrefixByteCurve)
	if err != nil {
		return nil, err
	}
	xkey, err := newCurveKey(curvePair)
	if err != nil {
		return nil, fmt.Errorf("natscallout: BROKER_NATS_XKEY_SEED_FILE: %w", err)
	}
	if _, err := config.ReadSeedFile("BROKER_NATS_SEED_FILE", settings.SeedFile, nkeys.PrefixByteUser); err != nil {
		return nil, err
	}
	if _, err := stepLayouts(); err != nil {
		return nil, fmt.Errorf("natscallout: the layout steps' declarations: %w", err)
	}
	lookup := func(name string) (string, bool) {
		switch name {
		case "NATS_NKEY_SEED_FILE":
			return settings.SeedFile, true
		case bus.AllowRemoteEnvVar:
			return "1", true
		}
		return "", false
	}
	options := []bus.DialOption{bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithInboxPrefix(inboxPrefix)}
	if rs.redialWait != nil {
		options = append(options, bus.WithRedialWait(rs.redialWait))
	}
	conn, err := bus.Dial(connectionName(deps.Hold != nil), settings.URLs, lookup, options...)
	if err != nil {
		entries := fmt.Sprintf("%d BROKER_NATS_URLS entries", len(settings.URLs))
		if len(settings.URLs) == 1 {
			entries = "1 BROKER_NATS_URLS entry"
		}
		return nil, fmt.Errorf("natscallout: connect to the hub's %s: %w", entries, err)
	}
	s := &Service{
		conn:  conn,
		clock: clk,
		answer: &answerer{issuer: issuer, xkey: xkey, account: account, protected: settings.Protected, deps: deps, services: settings.Services, decide: decide,
			clock: clk, refusalWork: rs.refusalWork, drops: &drops{}, hub: newHubClock(),
			dropped: &tally{clock: clk}, refusals: &tally{clock: clk}, unknownHolds: &tally{clock: clk}, failures: &tally{clock: clk}, sessions: &refusedSessions{clock: clk}},
		slots:      make(chan struct{}, rs.slots),
		delivered:  make(chan struct{}),
		done:       make(chan struct{}),
		beaten:     make(chan struct{}),
		counted:    make(chan struct{}),
		stopReport: make(chan struct{}),
		reported:   make(chan struct{}),
		settings:   rs,
	}
	s.beat.Store(s.clock.Now().UnixNano())
	s.sub, err = conn.QueueSubscribe(authSubject, queueGroup, s.deliver)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("natscallout: subscribe %s: %w", authSubject, err)
	}
	s.sub.SetClosedHandler(func(string) { close(s.delivered) })
	if err := s.sub.SetPendingLimits(s.settings.maxWaiting+s.settings.maxRefusing+1, pendingBytes); err != nil {
		conn.Close()
		return nil, fmt.Errorf("natscallout: bound the requests held for %s: %w", authSubject, err)
	}
	go s.beatWhileTurning()
	go s.countWhileRunning()
	go s.reportWhileRunning()
	return s, nil
}

func (s *Service) deliver(msg *nats.Msg) {
	if s.settings.holdDelivery != nil {
		s.settings.holdDelivery()
	}
	received := s.clock.Now()
	if s.waiting.Add(1) <= int64(s.settings.maxWaiting) {
		deadline := received.Add(s.settings.budget)
		ctx, cancel := s.clock.WithDeadline(context.Background(), deadline)
		s.wait.Add(1)
		go func() {
			defer s.wait.Done()
			defer cancel()
			select {
			case s.slots <- struct{}{}:
				s.waiting.Add(-1)
				defer func() { <-s.slots }()
			case <-ctx.Done():
				s.waiting.Add(-1)
			}
			s.answer.answer(msg, received, s.answer.decideWithin(ctx, deadline))
		}()
		return
	}
	s.waiting.Add(-1)
	if s.refusing.Add(1) <= int64(s.settings.maxRefusing) {
		s.wait.Add(1)
		go func() {
			defer s.wait.Done()
			defer s.refusing.Add(-1)
			s.answer.answer(msg, received, refuseWith(waitingRefusal(s.settings.maxWaiting)))
		}()
		return
	}
	s.refusing.Add(-1)
	if s.answer.drops.add(dropPastBounds) {
		s.answer.drops.note(dropPastBounds, pastBoundsDetail)
	}
}

func (s *Service) Close() {
	s.closeOnce.Do(s.close)
}

func (s *Service) close() {
	close(s.done)
	<-s.beaten
	<-s.counted
	s.countDrops()
	if s.conn.IsConnected() {
		reconnects := s.conn.Stats().Reconnects
		if s.sub.Drain() == nil {
			s.awaitDelivered()
		}
		_ = s.sub.Unsubscribe()
		if s.conn.Stats().Reconnects != reconnects {
			s.conn.Close()
		}
	} else {
		_ = s.sub.Unsubscribe()
	}
	s.awaitDelivered()
	s.wait.Wait()
	s.countDrops()
	close(s.stopReport)
	select {
	case <-s.reported:
	case <-time.After(drainBound):
	}
	s.conn.Close()
}

func (s *Service) awaitDelivered() {
	timer := s.clock.NewTimer(drainBound)
	defer timer.Stop()
	select {
	case <-s.delivered:
	case <-timer.C():
	}
}

const (
	readyPoll  = 50 * time.Millisecond
	readyFlush = time.Second
)

func (s *Service) Ready(ctx context.Context) error {
	for {
		if s.conn.IsConnected() && s.conn.FlushTimeout(readyFlush) == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(readyPoll):
		}
	}
}

type answerer struct {
	issuer, xkey                              nkeys.KeyPair
	account                                   string
	protected                                 *natsgrant.ProtectedConsumers
	deps                                      Deps
	services                                  []config.NATSService
	decide                                    DecideFunc
	clock                                     clock.Clock
	refusalWork                               func()
	drops                                     *drops
	dropped, refusals, unknownHolds, failures *tally
	sessions                                  *refusedSessions
	hub                                       *hubClock
}

type settle func(req Request) (Decision, *Refusal)

func (a *answerer) decideWithin(ctx context.Context, deadline time.Time) settle {
	return func(req Request) (Decision, *Refusal) {
		if deadline.Sub(a.clock.Now()) < minimumDecision {
			return Decision{}, budgetRefusal("the wait for a decision slot")
		}
		decision, err := a.decide(ctx, a.deps, a.services, req)
		refused := asRefusal(err)
		if refused == nil && ctx.Err() != nil {
			refused = budgetRefusal("the answer")
		}
		return decision, refused
	}
}

func refuseWith(refused *Refusal) settle {
	return func(Request) (Decision, *Refusal) { return Decision{}, refused }
}

const issuelessAllowance = ciphertoken.ProofClockSkew

func (a *answerer) hubGaveUp(claims *jwt.AuthorizationRequestClaims, received time.Time) bool {
	switch {
	case claims.Expires <= 0:
		return false
	case claims.IssuedAt <= 0:
		return a.deps.now().After(time.Unix(claims.Expires, 0).Add(issuelessAllowance))
	default:
		return a.hub.gaveUp(claims.Server.ID, claims.IssuedAt, claims.Expires, received, a.clock.Now())
	}
}

func (a *answerer) answer(msg *nats.Msg, received time.Time, settle settle) {
	serverXKey := msg.Header.Get(serverXKeyHeader)
	data := msg.Data
	if serverXKey != "" {
		opened, err := a.xkey.Open(data, serverXKey)
		if err != nil {
			if a.drops.add(dropUnopened) {
				a.drops.note(dropUnopened, "did not open with the service's curve key: "+err.Error())
			}
			return
		}
		data = opened
	}
	claims, err := jwt.DecodeAuthorizationRequestClaims(string(data))
	if err != nil {
		if a.drops.add(dropUnreadable) {
			a.drops.note(dropUnreadable, "no authorization request JWT: "+err.Error())
		}
		return
	}
	req := Request{
		UserNkey: claims.UserNkey, ServerID: claims.Server.ID,
		Nonce: claims.ClientInformation.Nonce, Token: claims.ConnectOptions.Token, Sig: claims.ConnectOptions.SignedNonce,
		User: claims.ConnectOptions.Username, Password: claims.ConnectOptions.Password, Host: claims.ClientInformation.Host,
		ClientName: claims.ConnectOptions.Name,
		ServerTags: claims.Server.Tags,
	}
	if claims.IssuedAt > 0 {
		req.IssuedAt = time.Unix(claims.IssuedAt, 0)
	}
	kind := credentialKind(req)
	var decision Decision
	var refused *Refusal
	switch {
	case serverXKey == "":
		refused = refuse(labelUnsealed, "the authorization request was not sealed to the service's key")
	case a.hubGaveUp(claims, received):
		if a.drops.add(dropHubGaveUp) {
			a.drops.note(dropHubGaveUp, fmt.Sprintf("the hub %s had given up on a request from %s, expiring at %s on its clock",
				claims.Server.ID, req.Host, time.Unix(claims.Expires, 0).UTC().Format(time.RFC3339)))
		}
		return
	default:
		decision, refused = settle(req)
	}
	user, refused := admit(a.account, a.protected, req, a.deps.now(), decision, refused)
	if refused != nil && a.refusalWork != nil {
		a.refusalWork()
	}
	a.send(msg, req, user, refused, serverXKey)
	a.deps.Metrics.record(kind, refused, a.clock.Now().Sub(received))
	if refused != nil {
		a.refusals.add(refused.Label, func() string {
			detail := refused.Reason + " (" + kind + " from " + req.Host + ")"
			if refused.Cause != nil {
				detail += ": " + refused.Cause.Error()
			}
			return detail
		})
		if refused.Session != "" {
			a.sessions.add(refused.Session, refused.Label)
		}
	} else if decision.HoldUnknown != nil {
		a.unknownHolds.add(labelHoldUnknown, func() string { return decision.Name + " from " + req.Host + ": " + decision.HoldUnknown.Error() })
	}
}

func (a *answerer) send(msg *nats.Msg, req Request, user *jwt.UserClaims, refused *Refusal, serverXKey string) {
	encoded, err := sign(a.issuer, req, user, refused)
	if err != nil {
		a.failures.add("encode", func() string { return "could not be encoded for " + req.Host + ": " + err.Error() })
		return
	}
	out := []byte(encoded)
	if serverXKey != "" {
		if out, err = a.xkey.Seal(out, serverXKey); err != nil {
			a.failures.add("seal", func() string { return "could not be sealed to the server's key: " + err.Error() })
			return
		}
	}
	if err := msg.Respond(out); err != nil {
		a.failures.add("send", func() string { return "could not be sent to " + req.Host + ": " + err.Error() })
	}
}

func (a *answerer) logAt(level slog.Level, message string, args ...any) {
	if a.deps.Log != nil {
		a.deps.Log.Log(context.Background(), level, message, args...)
	}
}

func asRefusal(err error) *Refusal {
	if err == nil {
		return nil
	}
	var refused *Refusal
	if errors.As(err, &refused) {
		return refused
	}
	return refuse(labelServiceFailed, "the service failed").because(err)
}

const userLife = natsgrant.CalloutUserLife

const unnamedTimeReserve = 2 * time.Minute

func loginEnd(issued, now, expires time.Time) (time.Time, bool) {
	left := min(userLife, expires.Sub(now))
	if issued.IsZero() {
		issued, left = now.Truncate(time.Second), left-unnamedTimeReserve
	}
	return issued.Add((left + time.Second - 1).Truncate(time.Second)), left > 0
}

func issued(protected *natsgrant.ProtectedConsumers, decision Decision) natsgrant.Permissions {
	return natsgrant.FamilyDeny(protected.Deny(decision.Grant, decision.Owner), decision.Families)
}

func admit(account string, protected *natsgrant.ProtectedConsumers, req Request, now time.Time, decision Decision, refused *Refusal) (*jwt.UserClaims, *Refusal) {
	if refused != nil {
		return nil, refused
	}
	decision.Grant = issued(protected, decision)
	if decision.Account != "" {
		account = decision.Account
	}
	if refused := guard(account, decision); refused != nil {
		return nil, refused
	}
	expires, live := loginEnd(req.IssuedAt, now, decision.Expires)
	if !live {
		return nil, refuse(labelTokenNotLive, "the login has no time left")
	}
	user := jwt.NewUserClaims(req.UserNkey)
	user.Audience = account
	user.Name = decision.Name
	user.Tags.Add(decision.Labels...)
	user.Expires = expires.Unix()
	user.Pub.Allow.Add(decision.Grant.Publish...)
	user.Sub.Allow.Add(decision.Grant.Subscribe...)
	user.Pub.Deny.Add(decision.Grant.PublishDeny...)
	user.Sub.Deny.Add(decision.Grant.SubscribeDeny...)
	return user, nil
}

func sign(issuer nkeys.KeyPair, req Request, user *jwt.UserClaims, refused *Refusal) (string, error) {
	response := jwt.NewAuthorizationResponseClaims(req.UserNkey)
	if response == nil {
		return "", errors.New("natscallout: the request names no user key")
	}
	response.Audience = req.ServerID
	if refused != nil {
		response.Error = refused.Reason
		return response.Encode(issuer)
	}
	userJWT, err := user.Encode(issuer)
	if err != nil {
		return "", err
	}
	response.Jwt = userJWT
	return response.Encode(issuer)
}
