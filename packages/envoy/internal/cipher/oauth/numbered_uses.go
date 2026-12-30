package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
	useWait          = 2 * time.Second
	useInterval      = 5 * time.Second
	useSendBound     = 10 * time.Second
	useCostBound     = time.Second
	useAccountsEvery = 5 * time.Minute
)

// UseSettings is the Dispatch that the broker tells of session uses, and the account it calls with.
// Clock moves the sender's waits and measurements only, never a credential's lifetime. A nil Clock
// or Log is the process's own, and without Metrics the counts are written nowhere.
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
	store         *oauthstore.Store
	policy        *exchange.Set
	reader        dispatchread.Reader
	clock         clock.Clock
	commit        string
	log           *slog.Logger
	ready         atomic.Bool
	wake          chan struct{}
	turn          chan struct{}
	accountsAfter int64
	accountsDue   time.Time
	messages      *metrics.FixedCounter
	newUses       *metrics.FixedCounter
	latency       *metrics.FixedHistogram
	failuresMu    sync.Mutex
	failures      map[useFailure]useFailureRun
}

type useFailure struct{ started, ended string }

type useFailureRun struct {
	since time.Time
	count int
}

var (
	useRecordUnread   = useFailure{"broker: reading the session uses to send failed", "broker: reading the session uses to send succeeds again"}
	useAccountsUnread = useFailure{"broker: reading the accounts of older sessions failed", "broker: reading the accounts of older sessions succeeds again"}
	useUnanswered     = useFailure{"broker: Dispatch gave no valid answer to the session uses", "broker: Dispatch gives valid answers to the session uses again"}
	useAnswerUnstored = useFailure{"broker: storing Dispatch's answer to the session uses failed", "broker: storing Dispatch's answer to the session uses succeeds again"}
	useStalled        = useFailure{"broker: sending the session uses to Dispatch makes no progress", "broker: sending the session uses to Dispatch makes progress again"}
	useUncounted      = useFailure{"broker: counting the new uses of sealed sessions failed", "broker: counting the new uses of sealed sessions succeeds again"}
	useCostUnwritten  = useFailure{"broker: writing down a new use for the counts failed", "broker: writing down a new use for the counts succeeds again"}
)

var errUsesStalled = errors.New("Dispatch's answers changed nothing")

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
		wake: make(chan struct{}, 1), turn: make(chan struct{}, 1), failures: map[useFailure]useFailureRun{},
		messages: registry.NewFixedCounter("broker_session_use_messages_without_answer_total", "Broker use messages without a complete valid Dispatch answer."),
		newUses: registry.NewFixedCounter("broker_session_use_sealed_new_total", "New sealed-session uses refused, or unconfirmed after two seconds with rules off.",
			metrics.Label{Name: "added", Values: []string{"person", "service", "project"}},
			metrics.Label{Name: "status", Values: []string{"refused", "would_refuse"}}),
		latency: registry.NewFixedHistogram("broker_session_use_confirmation_seconds", "Seconds until Dispatch confirms the same new use issued without YES or refused.", []float64{.01, .05, .1, .25, .5, 1, 2, 5, 10, 30, 60, 300, 3600, 86400}),
	}
	s.reader = dispatchread.NewOn(clk, "envoy-broker-session-uses", settings.URL, settings.Account, settings.HTTP, useSendBound, oauthwire.MaxUseAnswerBytes)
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

func (s *useSender) outcome(ctx context.Context, kind useFailure, err error) {
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	s.failuresMu.Lock()
	defer s.failuresMu.Unlock()
	run, failing := s.failures[kind]
	if err == nil {
		if failing {
			s.log.Info(kind.ended, "failures", run.count, "seconds", s.clock.Now().Sub(run.since).Seconds())
			delete(s.failures, kind)
		}
		return
	}
	if !failing {
		run.since = s.clock.Now()
		s.log.Warn(kind.started, "error", err)
	}
	run.count++
	s.failures[kind] = run
}

func (s *useSender) nextBatch(ctx context.Context) (oauthstore.UseBatch, error) {
	batch, err := s.store.UseBatch(ctx)
	s.outcome(ctx, useRecordUnread, err)
	return batch, err
}

func (s *useSender) send(ctx context.Context, until int64) error {
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	err := s.exchange(ctx, until)
	if err == nil || errors.Is(err, errUsesStalled) {
		s.outcome(ctx, useStalled, err)
	}
	return err
}

func (s *useSender) exchange(ctx context.Context, until int64) error {
	accounts := until == 0 && !s.clock.Now().Before(s.accountsDue)
	answered := map[[sha256.Size]byte]bool{}
	batch, err := s.nextBatch(ctx)
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		if until != 0 {
			if confirmed, err := s.store.UseConfirmed(ctx, until); err != nil || confirmed {
				return err
			}
		}
		var accountsNext int64
		var accountsLast bool
		if accounts {
			batch.Request.HistoricalAccounts, accountsNext, accountsLast, err = s.accounts(ctx)
			if err != nil {
				return err
			}
		}
		raw, err := json.Marshal(batch.Request)
		if err != nil {
			return err
		}
		message := sha256.Sum256(raw)
		if answered[message] {
			return errUsesStalled
		}
		receipt, err := s.ask(ctx, batch.Request, raw)
		s.outcome(ctx, useUnanswered, err)
		if err != nil {
			s.messages.Inc()
			return err
		}
		at := s.clock.Now()
		err = s.store.ConfirmUses(ctx, batch, receipt)
		obsolete := errors.Is(err, oauthstore.ErrUseAnswerObsolete)
		if !obsolete {
			s.outcome(ctx, useAnswerUnstored, err)
			if err != nil {
				return err
			}
			answered[message] = true
			switch {
			case receipt.Reset:
				s.accountsAfter, s.accountsDue, accounts = 0, time.Time{}, until == 0
			case accounts && accountsLast:
				s.accountsAfter, s.accountsDue, accounts = 0, at.Add(useAccountsEvery), false
			case accounts:
				s.accountsAfter = accountsNext
			}
			if !receipt.Reset {
				s.confirmedCosts(ctx, batch.Request.Uses, at)
			}
		}
		next, err := s.nextBatch(ctx)
		if err != nil {
			return err
		}
		if !obsolete && !batch.ReplayPending && !next.ReplayPending && !receipt.Reset && receipt.BrokerComplete && receipt.OwnComplete && receipt.SealsComplete {
			if !next.Unsealed {
				s.ready.Store(true)
			}
			if !accounts && len(next.Request.Uses) == 0 && len(next.Request.HeldOwn) == 0 && len(receipt.MissingOwn) == 0 {
				return nil
			}
		}
		batch = next
	}
	return ctx.Err()
}

func (s *useSender) accounts(ctx context.Context) (accounts []oauthwire.HistoricalAccount, next int64, last bool, err error) {
	principals, next, last, err := s.store.HistoricalPrincipals(ctx, s.accountsAfter)
	s.outcome(ctx, useAccountsUnread, err)
	accounts = make([]oauthwire.HistoricalAccount, 0, len(principals))
	for _, principal := range principals {
		account := oauthwire.HistoricalAccount{Principal: principal}
		if _, projects, known := s.policy.MappedProjects(principal); known {
			if projects == nil {
				projects = []string{}
			}
			account.Projects = &projects
		}
		accounts = append(accounts, account)
	}
	return accounts, next, last, err
}

func (s *useSender) cost(ctx context.Context, write func(context.Context) error) {
	bounded, cancel := s.clock.WithTimeout(context.WithoutCancel(ctx), useCostBound)
	defer cancel()
	s.outcome(bounded, useCostUnwritten, write(bounded))
}

func (s *useSender) confirmedCosts(ctx context.Context, uses []oauthwire.NumberedUse, at time.Time) {
	var numbers []int64
	for _, use := range uses {
		if use.Kind == oauthwire.UseRecord {
			numbers = append(numbers, use.Number)
		}
	}
	if len(numbers) != 0 {
		s.cost(ctx, func(ctx context.Context) error { return s.store.ConfirmUseCosts(ctx, numbers, at) })
	}
}

func (s *useSender) refused(ctx context.Context, admission oauthstore.UseAdmission) {
	s.cost(ctx, func(ctx context.Context) error {
		if err := s.store.RecordUseCost(ctx, admission, s.clock.Now()); err != nil {
			return err
		}
		return s.store.RefuseUseCost(ctx, admission.Number)
	})
	s.notify()
}

func (s *useSender) issued(ctx context.Context, admission oauthstore.UseAdmission) {
	if !admission.Known {
		s.cost(ctx, func(ctx context.Context) error {
			if err := s.store.RecordUseCost(ctx, admission, s.clock.Now()); err != nil {
				return err
			}
			return s.store.IssueUseCost(ctx, admission.Number, s.clock.Now())
		})
	}
	if admission.Added {
		s.notify()
	}
}

func (s *useSender) ask(ctx context.Context, request oauthwire.NumberedUses, raw []byte) (oauthwire.UseConfirmation, error) {
	answer, err := s.reader.Post(ctx, s.commit, oauthwire.NumberedUsesPath, raw)
	if err != nil {
		return oauthwire.UseConfirmation{}, err
	}
	if answer.Status != http.StatusOK {
		return oauthwire.UseConfirmation{}, fmt.Errorf("Dispatch answered session uses with HTTP %d", answer.Status)
	}
	receipt, err := oauthwire.DecodeUseConfirmation(answer.Body)
	if err != nil {
		return oauthwire.UseConfirmation{}, err
	}
	return receipt, receipt.ValidateFor(request)
}

// SendSessionUses sends Dispatch every session use that it has not confirmed yet, for at most 10
// seconds. A credential's own request waits for its one use under a bound of 2 seconds instead.
func (p *Provider) SendSessionUses(ctx context.Context) error {
	if p.uses == nil {
		return nil
	}
	ctx, cancel := p.uses.clock.WithTimeout(ctx, useSendBound)
	defer cancel()
	return p.uses.send(ctx, 0)
}

// RunSessionUses sends the session uses every 5 seconds, and at once after a new one, until ctx
// ends. After a failed attempt a new use waits for the next of the 5 seconds. Every broker process
// runs it. It counts the sealed sessions' new uses on a timer of its own, so a slow answer from
// Dispatch delays no count.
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
				s.outcome(ctx, useUncounted, s.measure(ctx))
				ticker.Next()
			}
		}
	}()
	ticker := clock.NewTicker(s.clock, useInterval, true)
	defer ticker.Stop()
	var failed error
	for {
		wake := s.wake
		if failed != nil {
			wake = nil
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
			ticker.Took()
			failed = p.SendSessionUses(ctx)
			ticker.Next()
		case <-wake:
			failed = p.SendSessionUses(ctx)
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
	admission, err := p.store.ReadUseAdmission(ctx, use.Session, number)
	if err != nil {
		return 0, sessionUseError(err)
	}
	s := p.uses
	if s == nil {
		if admission.Refused(true) {
			return 0, sessionUseError(oauthstore.ErrUseUnconfirmed)
		}
		return number, nil
	}
	if admission.Known {
		return number, nil
	}
	if !admission.EffectiveOn {
		s.notify()
		return number, nil
	}
	s.cost(ctx, func(ctx context.Context) error { return s.store.RecordUseCost(ctx, admission, s.clock.Now()) })
	wait, cancel := s.clock.WithTimeout(ctx, useWait)
	_ = s.send(wait, number)
	cancel()
	admission, err = p.store.ReadUseAdmission(ctx, use.Session, number)
	if err != nil {
		return 0, sessionUseError(err)
	}
	if admission.Refused(s.ready.Load()) {
		s.refused(ctx, admission)
		return 0, sessionUseError(oauthstore.ErrUseUnconfirmed)
	}
	return number, nil
}

func sessionUseError(err error) error {
	switch {
	case errors.Is(err, oauthstore.ErrUseUnconfirmed):
		return oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch has not confirmed this session's new use; try again.").WithWrap(err)
	case errors.Is(err, context.DeadlineExceeded) || oauthstore.RecordBusy(err):
		return oauth2.ErrTemporarilyUnavailable.WithHint("The broker's record of session uses did not answer in time; try again.").WithWrap(err).WithDebugError(err)
	}
	return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
}

func (p *Provider) commitSessionUse(ctx, tx context.Context, session string, number int64) error {
	var admission oauthstore.UseAdmission
	if number != 0 {
		var err error
		if p.uses == nil {
			admission, err = p.store.GuardUseWithoutDispatch(tx, session, number)
		} else {
			admission, err = p.store.GuardUse(tx, session, number, p.uses.ready.Load())
		}
		if err != nil {
			_ = p.store.Rollback(tx)
			if p.uses != nil && errors.Is(err, oauthstore.ErrUseUnconfirmed) {
				p.uses.refused(ctx, admission)
			}
			return sessionUseError(err)
		}
	}
	if err := p.store.Commit(tx); err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if p.uses != nil && number != 0 {
		p.uses.issued(ctx, admission)
	}
	return nil
}

func (p *Provider) beforeSessionUse(ctx context.Context, checks func(context.Context) error) error {
	tx, err := p.store.BeginTX(ctx)
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	defer func() { _ = p.store.Rollback(tx) }()
	return checks(tx)
}

func (s *useSender) measure(ctx context.Context) error {
	ctx, cancel := s.clock.WithTimeout(ctx, useInterval)
	defer cancel()
	costs, err := s.store.MeasureUseCosts(ctx, s.clock.Now(), useWait)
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
