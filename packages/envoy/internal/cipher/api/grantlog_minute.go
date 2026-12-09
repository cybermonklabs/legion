package api

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/clock"
)

// GrantLogMinuteMessage is the INFO message of each grant-log minute record.
const GrantLogMinuteMessage = "broker: grant-log minute"

// GrantLogMinutes counts the answers of GET /v1/grant-log in one process. A configured verified
// account has its own counts, regardless of the policy name its tokens share with other accounts.
// An answer without such an account adds only to total_answers. The counter retains no request,
// token, source address or query, and counting makes no database call.
//
// Run writes each completed UTC minute, including empty ones. Stop writes the last, partial
// minute with clean_stop=true, once the HTTP server has drained. Both use the supplied broker
// logger; the process wires it to its standard output through the broker's JSON handler.
// The same lock orders a status's count, the minute boundary and each line's sequence, so an
// answer at a boundary belongs to the minute in which its status is written, even if Run is late.
// A record's accounts is a JSON array of the accounts keyed in its minute, sorted by kind and
// then account, so equal counts write the same bytes; a minute that keyed none writes [].
// Its memory is bounded by the accounts configured at construction.
type GrantLogMinutes struct {
	clock       clock.Clock
	log         *slog.Logger
	incarnation string
	pod         string
	startedAt   time.Time
	commit      string
	// accounts is one entry per configured verified account, sorted by kind and then account,
	// the order every record lists them in; byPrincipal finds the entry an answer counts in.
	accounts    []*grantLogMinuteAccount
	byPrincipal map[identity.Account]*grantLogMinuteAccount

	mu           sync.Mutex
	minute       time.Time
	sequence     uint64
	totalAnswers uint64
	stopped      bool
	done         chan struct{}
}

type grantLogMinuteAccount struct {
	Kind         identity.Kind `json:"kind"`
	Account      string        `json:"account"`
	Pages        uint64        `json:"pages"`
	Refused      uint64        `json:"refused_429"`
	Other        uint64        `json:"other"`
	PagesTotal   uint64        `json:"pages_total"`
	RefusedTotal uint64        `json:"refused_429_total"`
	OtherTotal   uint64        `json:"other_total"`
}

// NewGrantLogMinutes starts an incarnation's counters at clk.Now(), with a fresh random id
// (answer.NewID). clk nil means the wall clock; log nil means slog.Default(). The configured
// accounts are copied, so a request can neither add a principal nor enlarge a minute record.
func NewGrantLogMinutes(accounts map[identity.Account]Account, pod, commit string, clk clock.Clock, log *slog.Logger) *GrantLogMinutes {
	if clk == nil {
		clk = clock.Real()
	}
	if log == nil {
		log = slog.Default()
	}
	started := clk.Now().UTC()
	m := &GrantLogMinutes{
		clock: clk, log: log, incarnation: answer.NewID(), pod: pod, startedAt: started,
		commit:      commit,
		accounts:    make([]*grantLogMinuteAccount, 0, len(accounts)),
		byPrincipal: make(map[identity.Account]*grantLogMinuteAccount, len(accounts)),
		minute:      started.Truncate(time.Minute), done: make(chan struct{}),
	}
	for principal := range accounts {
		entry := &grantLogMinuteAccount{Kind: principal.Kind, Account: principal.Address}
		m.accounts = append(m.accounts, entry)
		m.byPrincipal[principal] = entry
	}
	slices.SortFunc(m.accounts, func(a, b *grantLogMinuteAccount) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Account, b.Account))
	})
	return m
}

// Run writes a record after each UTC minute until ctx ends or Stop writes its last record.
// Ending ctx does not write a stop record: only the clean-stop path knows serving has drained.
func (m *GrantLogMinutes) Run(ctx context.Context) {
	m.mu.Lock()
	next := m.minute.Add(time.Minute)
	m.mu.Unlock()
	timer := m.clock.NewTimer(time.Minute)
	defer timer.Stop()
	timer.ResetAt(next)
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.done:
			return
		case <-timer.C():
			m.mu.Lock()
			if !m.stopped {
				m.advance(m.clock.Now())
			}
			next = m.minute.Add(time.Minute)
			m.mu.Unlock()
			timer.ResetAt(next)
		}
	}
}

// Stop writes any completed minutes and one clean-stop record for the current minute. Call it
// only after serving has drained, so its total includes every answer. Repeated calls write nothing.
func (m *GrantLogMinutes) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return
	}
	m.advance(m.clock.Now())
	m.write(true)
	m.stopped = true
	close(m.done)
}

// count is called once, when the handler writes its final status. The clock is read under the
// count's lock: two racing writes never put a count into a minute that was already emitted.
func (m *GrantLogMinutes) count(principal identity.Account, status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.advance(m.clock.Now())
	m.totalAnswers++
	a, configured := m.byPrincipal[principal]
	if !configured {
		return
	}
	switch {
	case status >= 200 && status < 300:
		a.Pages++
		a.PagesTotal++
	case status == http.StatusTooManyRequests:
		a.Refused++
		a.RefusedTotal++
	default:
		a.Other++
		a.OtherTotal++
	}
}

// advance writes every completed minute before now. It runs under mu, both from Run and from a
// status written before Run got its tick, so the boundary never depends on goroutine scheduling.
func (m *GrantLogMinutes) advance(now time.Time) {
	for !now.Before(m.minute.Add(time.Minute)) {
		m.write(false)
		m.minute = m.minute.Add(time.Minute)
	}
}

// write emits the current minute and resets its counts, keeping each account's running totals.
// Only accounts keyed in this minute appear, in the sorted order of m.accounts. It runs under
// mu, so its sequence is the write order.
func (m *GrantLogMinutes) write(cleanStop bool) {
	accounts := make([]grantLogMinuteAccount, 0, len(m.accounts))
	for _, account := range m.accounts {
		if account.Pages+account.Refused+account.Other == 0 {
			continue
		}
		accounts = append(accounts, *account)
		account.Pages, account.Refused, account.Other = 0, 0, 0
	}
	m.sequence++
	m.log.Info(GrantLogMinuteMessage,
		"format", "grant-log-minute/v1", "incarnation", m.incarnation, "pod", m.pod,
		"started_at", m.startedAt, "commit", m.commit, "minute", m.minute,
		"sequence", m.sequence, "clean_stop", cleanStop, "accounts", accounts,
		"total_answers", m.totalAnswers)
}

// grantLogMinuteWriter counts the first final status the route writes, before passing it on.
// It wraps only this JSON route; Unwrap keeps answer.FromWriter and ResponseController working.
type grantLogMinuteWriter struct {
	http.ResponseWriter
	minutes   *GrantLogMinutes
	principal identity.Account
	written   bool
}

func (w *grantLogMinuteWriter) WriteHeader(status int) {
	if status >= 200 && !w.written {
		w.written = true
		w.minutes.count(w.principal, status)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *grantLogMinuteWriter) Write(body []byte) (int, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

func (w *grantLogMinuteWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// noteGrantLogPrincipal keeps a configured account's authenticated refusals under that principal
// too, including a refusal of its power. Other routes carry no minute writer and note nothing.
func noteGrantLogPrincipal(w http.ResponseWriter, principal identity.Account) {
	if minute, ok := w.(*grantLogMinuteWriter); ok {
		minute.principal = principal
	}
}
