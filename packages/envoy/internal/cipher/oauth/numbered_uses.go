package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	useWait      = 2 * time.Second
	useInterval  = 5 * time.Second
	useSendBound = 10 * time.Second
	useBodyLimit = 16 << 20
)

// UseSettings shares the broker's configured project account and authority. Clock replaces only
// sender and measurement bounds, never credential lifetimes or a temporal access line.
type UseSettings struct {
	URL     string
	Account ciphertoken.Account
	HTTP    *http.Client
	Commit  string
	Clock   clock.Clock
	Metrics *metrics.Registry
	Log     *slog.Logger
}

type useSender struct {
	store           *oauthstore.Store
	policy          *exchange.Set
	historicalAfter int64
	reader          dispatchread.Reader
	clock           clock.Clock
	commit          string
	log             *slog.Logger
	ready           atomic.Bool
	wake            chan struct{}
	turn            chan struct{}
	messages        *metrics.FixedCounter
	newUses         *metrics.FixedCounter
	latency         *metrics.FixedHistogram
	gapMu           sync.Mutex
	gap             time.Time
	gapCount        int64
}

func newUseSender(settings *UseSettings, store *oauthstore.Store, policy *exchange.Set) *useSender {
	if settings == nil || settings.URL == "" {
		return nil
	}
	clk := settings.Clock
	if clk == nil {
		clk = clock.Real()
	}
	registry := settings.Metrics
	if registry == nil {
		registry = metrics.New()
	}
	log := settings.Log
	if log == nil {
		log = slog.Default()
	}
	s := &useSender{
		store: store, policy: policy, clock: clk, commit: settings.Commit, log: log,
		wake: make(chan struct{}, 1), turn: make(chan struct{}, 1),
		messages: registry.NewFixedCounter("broker_session_use_messages_without_answer_total", "Broker use messages without a complete valid Dispatch answer."),
		newUses: registry.NewFixedCounter("broker_session_use_sealed_new_total", "New sealed-session uses refused, or unconfirmed after two seconds with rules off.",
			metrics.Label{Name: "added", Values: []string{"person", "service", "project"}},
			metrics.Label{Name: "status", Values: []string{"refused", "would_refuse"}}),
		latency: registry.NewFixedHistogram("broker_session_use_confirmation_seconds", "Seconds until Dispatch confirms the same new use issued without YES or refused.", []float64{.01, .05, .1, .25, .5, 1, 2, 5, 10, 30, 60, 300, 3600, 86400}),
	}
	s.reader = dispatchread.NewOn(clk, "envoy-broker-session-uses", settings.URL, settings.Account, settings.HTTP, useSendBound, useBodyLimit)
	return s
}

func (s *useSender) notify() {
	if s == nil {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *useSender) messageEnded(err error) {
	s.gapMu.Lock()
	defer s.gapMu.Unlock()
	if err != nil {
		s.messages.Inc()
		s.gapCount++
		if s.gap.IsZero() {
			s.gap = s.clock.Now()
			s.log.Warn("broker session uses FIRST missing answer", "error", err)
		}
		return
	}
	if !s.gap.IsZero() {
		s.log.Info("broker session uses LAST missing answer", "messages", s.gapCount, "seconds", s.clock.Now().Sub(s.gap).Seconds())
		s.gap, s.gapCount = time.Time{}, 0
	}
}

// A credential stops after its confirmed use and startup recovery, leaving other pages to the
// background sender. Its wait never includes a historical-account mapping pass.
func (s *useSender) send(ctx context.Context, until int64) error {
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	historicalDone := until != 0
	var asked []int64
	for ctx.Err() == nil {
		batch, err := s.store.UseBatch(ctx)
		if err != nil {
			return err
		}
		var historicalNext int64
		var historicalComplete bool
		if !historicalDone {
			principals, next, complete, err := s.store.HistoricalPrincipals(ctx, s.historicalAfter)
			if err != nil {
				return err
			}
			historicalNext, historicalComplete = next, complete
			batch.Request.HistoricalAccounts = make([]oauthwire.HistoricalAccount, 0, len(principals))
			for _, principal := range principals {
				mapping := oauthwire.HistoricalAccount{Principal: principal}
				if _, projects, known := s.policy.MappedProjects(principal); known {
					if projects == nil {
						projects = []string{}
					}
					mapping.Projects = &projects
				}
				batch.Request.HistoricalAccounts = append(batch.Request.HistoricalAccounts, mapping)
			}
		}
		raw, err := json.Marshal(batch.Request)
		if err != nil {
			return err
		}
		answer, err := s.reader.Post(ctx, s.commit, oauthwire.NumberedUsesPath, raw)
		if err == nil && answer.Status != http.StatusOK {
			err = fmt.Errorf("Dispatch answered session uses with HTTP %d", answer.Status)
		}
		var receipt oauthwire.UseConfirmation
		if err == nil {
			receipt, err = oauthwire.DecodeUseConfirmation(answer.Body)
		}
		if err == nil {
			err = receipt.ValidateFor(batch.Request)
		}
		batch.ConfirmedAt = s.clock.Now()
		if err == nil {
			err = s.store.ConfirmUses(ctx, batch, receipt)
		}
		if errors.Is(err, oauthstore.ErrUseAnswerObsolete) {
			continue
		}
		s.messageEnded(err)
		if err != nil {
			return err
		}
		mappingAdvanced := false
		if !receipt.Reset && !historicalDone {
			s.historicalAfter = historicalNext
			mappingAdvanced = len(batch.Request.HistoricalAccounts) != 0
			if historicalComplete {
				s.historicalAfter, historicalDone = 0, true
			}
		}
		next, err := s.store.UseBatch(ctx)
		if err != nil {
			return err
		}
		carriedAll := batch.Request.After == batch.Request.BrokerNewest
		if n := len(batch.Request.Uses); n != 0 {
			carriedAll = batch.Request.Uses[n-1].Number == batch.Request.BrokerNewest
		}
		if !batch.ReplayPending && !next.ReplayPending && !receipt.Reset && receipt.BrokerComplete && receipt.OwnComplete && receipt.SealsComplete && carriedAll {
			s.ready.Store(true)
		}
		if until != 0 && !receipt.Reset && receipt.Confirmed >= until && s.ready.Load() {
			s.notify()
			return nil
		}
		if !batch.ReplayPending && !next.ReplayPending && !receipt.Reset && receipt.BrokerComplete && receipt.OwnComplete && receipt.SealsComplete && len(next.Request.Uses) == 0 && len(next.Request.HeldOwn) == 0 && len(receipt.MissingOwn) == 0 && historicalDone {
			return nil
		}
		if !mappingAdvanced && next.ReplayPending == batch.ReplayPending && next.Request.After == batch.Request.After && next.Request.BrokerNewest == batch.Request.BrokerNewest &&
			next.Request.OwnNewest == batch.Request.OwnNewest && next.Request.SealCursor == batch.Request.SealCursor &&
			slices.Equal(next.Request.HeldOwn, batch.Request.HeldOwn) && slices.Equal(receipt.MissingOwn, asked) {
			return errors.New("Dispatch session-use exchange made no progress")
		}
		asked = receipt.MissingOwn
		if receipt.Reset && next.ReplayPending == batch.ReplayPending && next.Request.After == batch.Request.After && len(receipt.BrokerUses) == 0 && len(receipt.OwnUses) == 0 && len(receipt.SessionsToSeal) == 0 && len(receipt.MissingOwn) == 0 {
			return errors.New("Dispatch session-use reset made no progress")
		}
	}
	return ctx.Err()
}

// SendSessionUses sends pages under the background bound. Credential paths use a separate
// two-second context so large background replay never expands their response deadline.
func (p *Provider) SendSessionUses(ctx context.Context) error {
	if p.uses == nil {
		return nil
	}
	ctx, cancel := p.uses.clock.WithTimeout(ctx, useSendBound)
	defer cancel()
	return p.uses.send(ctx, 0)
}

// RunSessionUses runs in every broker process without a fleet lease. A separate measurement
// timer counts a public sealed use after two seconds even while HTTP is still waiting.
func (p *Provider) RunSessionUses(ctx context.Context) {
	if p.uses == nil {
		return
	}
	s := p.uses
	go func() {
		ticker := clock.NewTicker(s.clock, time.Second, false)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C():
				ticker.Took()
				if err := s.measure(ctx); err != nil && ctx.Err() == nil {
					s.log.Warn("broker session use measurement failed", "error", err)
				}
				ticker.Next()
			}
		}
	}()
	ticker := clock.NewTicker(s.clock, useInterval, true)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
			ticker.Took()
			_ = p.SendSessionUses(ctx)
			ticker.Next()
		case <-s.wake:
			_ = p.SendSessionUses(ctx)
		}
	}
}

func (p *Provider) tellSessionUse(ctx context.Context, principal string, claims oauthwire.Claims, requestedAt time.Time) (int64, error) {
	if claims.Session == "" {
		return 0, nil
	}
	use := oauthstore.CredentialUse(principal, claims)
	at := requestedAt.UTC()
	use.FirstTokenAt = &at
	number, err := p.store.RecordUse(ctx, use)
	if err != nil {
		return 0, sessionUseError(err)
	}
	if p.uses == nil {
		admission, err := p.store.ReadUseAdmission(ctx, use.Session, number)
		if err != nil {
			return 0, sessionUseError(err)
		}
		if admission.EffectiveOn && admission.Sealed && !admission.Known {
			return 0, sessionUseError(oauthstore.ErrUseUnconfirmed)
		}
		return number, nil
	}
	s := p.uses
	admission, err := p.store.ReadUseAdmission(ctx, use.Session, number)
	if err != nil {
		return 0, sessionUseError(err)
	}
	if admission.Known && (admission.Issued || s.ready.Load() || !admission.EffectiveOn) {
		return number, nil
	}
	if !admission.EffectiveOn {
		s.notify()
		return number, nil
	}
	if err := p.store.RecordUseCost(ctx, admission, s.clock.Now()); err != nil {
		return 0, sessionUseError(err)
	}
	wait, cancel := s.clock.WithTimeout(ctx, useWait)
	sendErr := s.send(wait, number)
	cancel()
	if errors.Is(sendErr, dispatchread.ErrBrokerRefused) {
		return 0, sessionUseError(sendErr)
	}
	admission, err = p.store.ReadUseAdmission(ctx, use.Session, number)
	if err != nil {
		return 0, sessionUseError(err)
	}
	if admission.EffectiveOn && (!s.ready.Load() && !(admission.Known && admission.Issued) || !admission.Known && admission.Sealed) {
		if err := p.store.RefuseUseCost(ctx, number); err != nil {
			return 0, sessionUseError(err)
		}
		s.notify()
		return 0, sessionUseError(oauthstore.ErrUseUnconfirmed)
	}
	return number, nil
}

func sessionUseError(err error) error {
	if errors.Is(err, oauthstore.ErrUseUnconfirmed) || errors.Is(err, context.DeadlineExceeded) {
		return oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch has not confirmed this session's new use; try again.").WithWrap(err)
	}
	return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
}

func (p *Provider) guardSessionUse(ctx context.Context, session string, number int64) error {
	if number == 0 {
		return nil
	}
	if p.uses == nil {
		return sessionUseErrorIfAny(p.store.GuardUseWithoutDispatch(ctx, session, number))
	}
	a, err := p.store.ReadUseAdmission(ctx, session, number)
	if err != nil {
		return sessionUseError(err)
	}
	if err := p.store.GuardUse(ctx, session, number, p.uses.ready.Load()); err != nil {
		return sessionUseError(err)
	}
	if !a.Known {
		if err := p.store.RecordUseCost(ctx, a, p.uses.clock.Now()); err != nil {
			return sessionUseError(err)
		}
		if err := p.store.IssueUseCost(ctx, number, p.uses.clock.Now()); err != nil {
			return sessionUseError(err)
		}
	}
	return nil
}

func sessionUseErrorIfAny(err error) error {
	if err == nil {
		return nil
	}
	return sessionUseError(err)
}

func (p *Provider) sessionUseIssued(_ context.Context, number int64) {
	if p.uses != nil && number != 0 {
		p.uses.notify()
	}
}

func (s *useSender) measure(ctx context.Context) error {
	costs, err := s.store.MeasureUseCosts(ctx, s.clock.Now())
	if err != nil {
		return err
	}
	for _, cost := range costs {
		status := "would_refuse"
		if cost.Refused {
			status = "refused"
		}
		if cost.Count {
			if cost.Person {
				s.newUses.Inc("person", status)
			}
			if cost.Service {
				s.newUses.Inc("service", status)
			}
			if cost.Project {
				s.newUses.Inc("project", status)
			}
		}
		if cost.Latency != nil {
			s.latency.Observe(cost.Latency.Seconds())
		}
	}
	return nil
}

// MeasureSessionUses advances cost measurements on the sender's injectable clock.
func (p *Provider) MeasureSessionUses(ctx context.Context) error {
	if p.uses == nil {
		return nil
	}
	return p.uses.measure(ctx)
}
