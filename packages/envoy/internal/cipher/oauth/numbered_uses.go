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

type useRecord struct {
	store      *oauthstore.Store
	clock      clock.Clock
	log        *slog.Logger
	unnumbered *metrics.FixedCounter
	failuresMu sync.Mutex
	failures   map[useFailure]useFailureRun
}

type useSender struct {
	*useRecord
	policy        *exchange.Set
	reader        dispatchread.Reader
	commit        string
	ready         atomic.Bool
	wake          chan struct{}
	turn          chan struct{}
	accountsAfter int64
	accountsDue   time.Time
	messages      *metrics.FixedCounter
	newUses       *metrics.FixedCounter
	latency       *metrics.FixedHistogram
}

type useFailure struct{ started, ended string }

type useFailureRun struct {
	since time.Time
	count int
}

var (
	useUnnumbered     = useFailure{"broker: giving the session uses their numbers failed", "broker: giving the session uses their numbers succeeds again"}
	useRecordUnread   = useFailure{"broker: reading the session uses to send failed", "broker: reading the session uses to send succeeds again"}
	useAccountsUnread = useFailure{"broker: reading the accounts of older sessions failed", "broker: reading the accounts of older sessions succeeds again"}
	useUnanswered     = useFailure{"broker: Dispatch gave no valid answer to the session uses", "broker: Dispatch gives valid answers to the session uses again"}
	useAnswerUnstored = useFailure{"broker: storing Dispatch's answer to the session uses failed", "broker: storing Dispatch's answer to the session uses succeeds again"}
	useStalled        = useFailure{"broker: sending the session uses to Dispatch makes no progress", "broker: sending the session uses to Dispatch makes progress again"}
	useUncounted      = useFailure{"broker: counting the new uses of sealed sessions failed", "broker: counting the new uses of sealed sessions succeeds again"}
	useCostUnwritten  = useFailure{"broker: writing down a new use for the counts failed", "broker: writing down a new use for the counts succeeds again"}
)

var errUsesStalled = errors.New("Dispatch's answers changed nothing")

func newUses(settings *UseSettings, store *oauthstore.Store, policy *exchange.Set) (*useRecord, *useSender) {
	if settings == nil {
		settings = &UseSettings{}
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
	record := &useRecord{
		store: store, clock: clk, log: log, failures: map[useFailure]useFailureRun{},
		unnumbered: registry.NewFixedCounter("broker_session_use_numbering_failures_total", "Turns of numbering the session uses that failed or left a use without its number."),
	}
	if settings.URL == "" {
		return record, nil
	}
	s := &useSender{
		useRecord: record, policy: policy, commit: settings.Commit,
		wake: make(chan struct{}, 1), turn: make(chan struct{}, 1),
		messages: registry.NewFixedCounter("broker_session_use_messages_without_answer_total", "Broker use messages without a complete valid Dispatch answer."),
		newUses: registry.NewFixedCounter("broker_session_use_sealed_new_total", "New sealed-session uses refused, or unconfirmed after two seconds with rules off.",
			metrics.Label{Name: "added", Values: []string{"person", "service", "project"}},
			metrics.Label{Name: "status", Values: []string{"refused", "would_refuse"}}),
		latency: registry.NewFixedHistogram("broker_session_use_confirmation_seconds", "Seconds until Dispatch confirms the same new use issued without YES or refused.", []float64{.01, .05, .1, .25, .5, 1, 2, 5, 10, 30, 60, 300, 3600, 86400}),
	}
	s.reader = dispatchread.NewOn(clk, "envoy-broker-session-uses", settings.URL, settings.Account, settings.HTTP, useSendBound, oauthwire.MaxUseAnswerBytes)
	return record, s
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

func (r *useRecord) outcome(ctx context.Context, kind useFailure, err error) {
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	r.failuresMu.Lock()
	defer r.failuresMu.Unlock()
	run, failing := r.failures[kind]
	if err == nil {
		if failing {
			r.log.Info(kind.ended, "failures", run.count, "seconds", r.clock.Now().Sub(run.since).Seconds())
			delete(r.failures, kind)
		}
		return
	}
	if !failing {
		run.since = r.clock.Now()
		r.log.Warn(kind.started, "error", err)
	}
	run.count++
	r.failures[kind] = run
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

func (p *Provider) numberSessionUses(ctx context.Context) bool {
	ctx, cancel := p.record.clock.WithTimeout(ctx, useSendBound)
	defer cancel()
	added, err := p.record.store.NumberUses(ctx)
	p.record.outcome(ctx, useUnnumbered, err)
	if err != nil {
		p.record.unnumbered.Inc()
	}
	if p.uses == nil {
		return false
	}
	for _, use := range added {
		admission, err := p.record.store.ReadUseAdmission(ctx, use.Session, use.Number)
		if err != nil {
			p.record.outcome(ctx, useCostUnwritten, err)
			break
		}
		p.uses.issued(ctx, admission)
	}
	return len(added) != 0
}

// SendSessionUses gives the session uses their numbers and sends Dispatch every one that it has not
// confirmed yet, for at most 10 seconds. A credential's own request numbers and sends its one use alone,
// under a bound of 2 seconds, and only while the row rules are on.
func (p *Provider) SendSessionUses(ctx context.Context) error {
	if p.uses == nil {
		return nil
	}
	ctx, cancel := p.uses.clock.WithTimeout(ctx, useSendBound)
	defer cancel()
	p.numberSessionUses(ctx)
	return p.uses.send(ctx, 0)
}

// RunSessionUses gives the session uses their numbers every second, and sends them every 5 seconds and
// at once after a new one, until ctx ends. After a failed attempt a new use waits for the next of the 5
// seconds. Every broker process runs it, and one without the address of a Dispatch only numbers them. It
// numbers them, and counts the sealed sessions' new uses, on a timer of its own, so a slow answer from
// Dispatch delays neither.
func (p *Provider) RunSessionUses(ctx context.Context) {
	if p.uses == nil {
		p.runNumbering(ctx)
		return
	}
	s := p.uses
	go p.runNumbering(ctx)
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

func (p *Provider) runNumbering(ctx context.Context) {
	ticker := clock.NewTicker(p.record.clock, time.Second, false)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
			ticker.Took()
			if p.numberSessionUses(ctx) {
				p.uses.notify()
			}
			if p.uses != nil {
				p.uses.outcome(ctx, useUncounted, p.uses.measure(ctx))
			}
			ticker.Next()
		}
	}
}

type issuedUse struct {
	use    oauthwire.NumberedUse
	number int64
}

func (p *Provider) tellSessionUse(ctx context.Context, principal string, claims oauthwire.Claims, requestedAt time.Time, checks func(context.Context) error) (issuedUse, error) {
	if claims.Session == "" {
		return issuedUse{}, nil
	}
	issued := issuedUse{use: oauthstore.CredentialUse(principal, claims)}
	at := requestedAt.UTC()
	issued.use.FirstTokenAt = &at
	on, err := p.store.SessionUsesEffectiveOn(ctx)
	if err != nil {
		return issued, sessionUseError(err)
	}
	if !on {
		return issued, nil
	}
	if checks != nil {
		if err := p.beforeSessionUse(ctx, checks); err != nil {
			return issued, err
		}
	}
	number, err := p.store.RecordUse(ctx, issued.use)
	if err != nil {
		return issued, sessionUseError(err)
	}
	issued.number = number
	admission, err := p.store.ReadUseAdmission(ctx, claims.Session, number)
	if err != nil {
		return issued, sessionUseError(err)
	}
	s := p.uses
	if s == nil {
		if admission.Refused(true) {
			return issued, sessionUseError(oauthstore.ErrUseUnconfirmed)
		}
		return issued, nil
	}
	if admission.Known || !admission.EffectiveOn {
		return issued, nil
	}
	s.cost(ctx, func(ctx context.Context) error { return s.store.RecordUseCost(ctx, admission, s.clock.Now()) })
	wait, cancel := s.clock.WithTimeout(ctx, useWait)
	_ = s.send(wait, number)
	cancel()
	admission, err = p.store.ReadUseAdmission(ctx, claims.Session, number)
	if err != nil {
		return issued, sessionUseError(err)
	}
	if admission.Refused(s.ready.Load()) {
		s.refused(ctx, admission)
		return issued, sessionUseError(oauthstore.ErrUseUnconfirmed)
	}
	return issued, nil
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

func (p *Provider) commitSessionUse(ctx, tx context.Context, issued issuedUse) error {
	session, number := issued.use.Session, issued.number
	if session != "" && number == 0 {
		off, err := p.store.HoldRulesOff(tx)
		if err == nil && !off {
			number, err = p.store.RecordUse(tx, issued.use)
		}
		if err != nil {
			_ = p.store.Rollback(tx)
			return sessionUseError(err)
		}
	}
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
