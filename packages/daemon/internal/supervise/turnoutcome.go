package supervise

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

type TurnOutcome struct {
	Generation uint64 `json:"generation"`
	Sequence   uint64 `json:"sequence"`
	Refused    bool   `json:"refused"`
	Message    string `json:"message,omitempty"`
	Carried    string `json:"carried"`
	RefusedRun int    `json:"refusedRun"`
	Failed     *bool  `json:"failed,omitempty"`
}

type taskRefusal struct {
	delivery string
	report   RequestTurnOutcome
	done     chan struct{}
	answer   TurnOutcomeAnswer
	err      error
}

var ErrTurnOutcomeUncommitted = errors.New("the turn report was not confirmed committed")

type turnCommitKey struct{}

type turnCommit struct {
	finished []*taskRefusal
	written  []TurnOutcome
	after    []func(context.Context)
	unused   bool
	done     bool
}

func AfterTurnCommit(ctx context.Context, action func(context.Context)) {
	if commit, _ := ctx.Value(turnCommitKey{}).(*turnCommit); commit != nil && !commit.done {
		commit.after = append(commit.after, action)
		return
	}
	action(ctx)
}

type turnOutcomeRecovery struct {
	before                  Claim
	owed                    *owedClaimWrite
	until                   time.Time
	asked                   askedTask
	askConfirmed, turnsTask string
	uncertain               *turnCommit
}

func (r *turnOutcomeRecovery) committed(row Claim) bool {
	if r.uncertain == nil || len(r.uncertain.written) == 0 {
		return false
	}
	for _, receipt := range r.uncertain.written {
		answer, found := row.CommittedTurnAnswer(receipt.Generation, receipt.Sequence)
		if !found || answer != (TurnOutcomeAnswer{RefusedRun: receipt.RefusedRun, Failed: *receipt.Failed}) {
			return false
		}
	}
	return true
}

func (r *turnOutcomeRecovery) restoreTaskEvidence(m *Machine) {
	m.writesWaitUntil = r.until
	if c := m.claim; c.Generation != r.before.Generation || c.Session != r.before.Session ||
		c.WorkRevision != r.before.WorkRevision || c.WorkRevisionOp != r.before.WorkRevisionOp {
		return
	}
	before, after := r.before.Pending, m.claim.Pending
	if before == nil && after == nil {
	} else if before != nil && after != nil && before.ID == after.ID && before.EventID == after.EventID &&
		before.ConfirmedAt.UnixMicro() == after.ConfirmedAt.UnixMicro() {
		m.asked, m.askConfirmed, m.turnsDelivery = r.asked, r.askConfirmed, r.turnsTask
	}
}

func (m *Machine) commitTurnOutcomes(ctx context.Context, reoffer bool, write func(context.Context) error) error {
	if commit, _ := ctx.Value(turnCommitKey{}).(*turnCommit); commit != nil && !commit.done {
		return write(ctx)
	}
	commit := &turnCommit{}
	recovery := &turnOutcomeRecovery{before: copyClaim(m.claim), owed: m.owedWrite, until: m.writesWaitUntil,
		asked: m.asked, askConfirmed: m.askConfirmed, turnsTask: m.turnsDelivery}
	apply := func(ctx context.Context) error {
		ctx = context.WithValue(ctx, turnCommitKey{}, commit)
		if err := write(ctx); err != nil {
			return err
		}
		if recovery.before.State != StateFailed && m.claim.State == StateFailed {
			if err := m.settle(ctx); err != nil {
				return err
			}
		}
		if commit.unused {
			return m.persist(ctx)
		}
		return nil
	}
	var err error
	if m.deps.CommitTurnOutcome == nil {
		err = apply(ctx)
	} else {
		writing, cancel := m.bounded(ctx)
		err = m.deps.CommitTurnOutcome(writing, reoffer, apply)
		cancel()
	}
	commit.done = true
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrTurnOutcomeUncommitted, err)
		if m.deps.CommitTurnOutcome == nil {
			m.claim.TurnOutcomes, m.claim.TurnReceipts = recovery.before.TurnOutcomes, recovery.before.TurnReceipts
			m.claim.ProviderErrorRun = recovery.before.ProviderErrorRun
			m.owedWrite = recovery.owed
		} else {
			if errors.Is(err, pg.ErrCommitOutcomeUnknown) {
				recovery.uncertain = commit
			}
			m.turnOutcomeRecovery = recovery
			if m.refusal == nil {
				m.reread(context.WithoutCancel(ctx), "turn outcome")
			}
		}
	} else {
		for _, action := range commit.after {
			action(ctx)
		}
	}
	for _, refusal := range commit.finished {
		refusal.err = err
		close(refusal.done)
	}
	return err
}

func (m *Machine) cancelTaskRefusals() {
	for _, refusal := range m.taskRefusals {
		refusal.err = ErrTurnOutcomeUncommitted
		close(refusal.done)
	}
	m.taskRefusals = nil
}

func (m *Machine) keepTaskRefusal(r RequestTurnOutcome) bool {
	p := m.claim.Pending
	if !r.Refused || !r.Unprompted || r.Carried == "" || r.Generation != m.claim.Generation ||
		p == nil || !p.ConfirmedAt.IsZero() {
		return false
	}
	if m.send == nil && (!carriesTask(*p, r.Carried) || (!m.publicationStands(p) && m.asked.delivery != p.ID)) {
		return false
	}
	if m.taskRefusals == nil {
		m.taskRefusals = make(map[uint64]*taskRefusal)
	}
	refusal := m.taskRefusals[r.Sequence]
	if refusal == nil {
		report := r
		report.waiting = nil
		refusal = &taskRefusal{delivery: p.ID, report: report, done: make(chan struct{})}
		m.taskRefusals[r.Sequence] = refusal
	}
	if r.waiting != nil {
		*r.waiting = refusal
	}
	if m.readRestoredTask(p) {
		m.checkTaskState(*p)
	}
	return true
}

func (m *Machine) applyTaskRefusal(ctx context.Context, p *Delivery, key, eventID string) (bool, error) {
	var matched *taskRefusal
	for _, refusal := range m.taskRefusals {
		carried := refusal.report.Carried
		if refusal.delivery == p.ID && (carried == key || carried == eventID) && !m.cleanTaskTurnAfter(*p, refusal.report) &&
			(matched == nil || refusal.report.Sequence < matched.report.Sequence) {
			matched = refusal
		}
	}
	if matched == nil {
		return false, nil
	}
	err := m.commitTurnOutcomes(ctx, false, func(ctx context.Context) error {
		r := matched.report
		delete(m.taskRefusals, r.Sequence)
		m.asked = askedTask{}
		m.stageTurnOutcome(ctx, r, true, true)
		m.completeTaskRefusal(ctx, matched)
		if err := m.unpromptedTurnEnded(ctx, r, false, askBackPending); err != nil {
			return err
		}
		m.discardTaskRefusals(ctx, nil)
		return nil
	})
	return true, err
}

func (m *Machine) completeTaskRefusal(ctx context.Context, refusal *taskRefusal) {
	commit := ctx.Value(turnCommitKey{}).(*turnCommit)
	refusal.answer, _ = m.claim.CommittedTurnAnswer(refusal.report.Generation, refusal.report.Sequence)
	commit.finished = append(commit.finished, refusal)
}

func (m *Machine) discardTaskRefusals(ctx context.Context, p *Delivery) {
	var unused []*taskRefusal
	for sequence, refusal := range m.taskRefusals {
		if p == nil || refusal.delivery != p.ID || !carriesTask(*p, refusal.report.Carried) {
			unused = append(unused, refusal)
			delete(m.taskRefusals, sequence)
		}
	}
	slices.SortFunc(unused, func(a, b *taskRefusal) int { return cmp.Compare(a.report.Sequence, b.report.Sequence) })
	for _, refusal := range unused {
		m.stageTurnOutcome(ctx, refusal.report, false, false)
		m.completeTaskRefusal(ctx, refusal)
		ctx.Value(turnCommitKey{}).(*turnCommit).unused = true
	}
}

func compareTurnOutcomes(a, b TurnOutcome) int {
	if by := cmp.Compare(a.Generation, b.Generation); by != 0 {
		return by
	}
	return cmp.Compare(a.Sequence, b.Sequence)
}

func (c Claim) CommittedTurnAnswer(generation, sequence uint64) (TurnOutcomeAnswer, bool) {
	if generation != c.Generation {
		return TurnOutcomeAnswer{}, false
	}
	i, found := slices.BinarySearchFunc(c.TurnReceipts, TurnOutcome{Generation: generation, Sequence: sequence}, compareTurnOutcomes)
	if !found || c.TurnReceipts[i].Failed == nil {
		return TurnOutcomeAnswer{}, false
	}
	receipt := c.TurnReceipts[i]
	return TurnOutcomeAnswer{RefusedRun: receipt.RefusedRun, Failed: *receipt.Failed}, true
}

func (c *Claim) RestoreTurnReceipts() {
	c.TurnReceipts = nil
	for _, outcome := range c.TurnOutcomes {
		if outcome.Generation == c.Generation && outcome.Failed != nil {
			c.TurnReceipts = append(c.TurnReceipts, outcome)
		}
	}
}

func (c Claim) PersistedTurnOutcomes() []TurnOutcome {
	records := slices.Clone(c.TurnReceipts)
	for _, outcome := range c.TurnOutcomes {
		if i, found := slices.BinarySearchFunc(records, outcome, compareTurnOutcomes); !found {
			outcome.Failed = nil
			records = slices.Insert(records, i, outcome)
		}
	}
	return records
}

func (m *Machine) stageTurnOutcome(ctx context.Context, r RequestTurnOutcome, judge, judgeOutsideWindow bool) bool {
	outcome := TurnOutcome{Generation: r.Generation, Sequence: r.Sequence, Refused: r.Refused, Message: r.Message, Carried: r.Carried}
	outcome.Message = redact.Runes(storetext.FarSideText(outcome.Message), maxRefusalMessage)
	kept := m.recordTurnOutcome(outcome)
	if r.Generation == m.claim.Generation {
		failed := judge && (kept || judgeOutsideWindow) && r.Refused && r.Unprompted &&
			classifyProviderError(r.HTTPStatus, r.Code).fails != ""
		outcome.Failed = &failed
		outcome.RefusedRun = m.claim.RefusedRun()
		i, found := slices.BinarySearchFunc(m.claim.TurnReceipts, outcome, compareTurnOutcomes)
		if !found {
			m.claim.TurnReceipts = slices.Insert(m.claim.TurnReceipts, i, outcome)
			commit := ctx.Value(turnCommitKey{}).(*turnCommit)
			commit.written = append(commit.written, outcome)
		}
	}
	return kept
}

const maxRefusalMessage = 500

func (m *Machine) turnOutcomeWindow() int { return m.deps.Limits.LaunchFailures }

func (m *Machine) recordTurnOutcome(o TurnOutcome) bool {
	at, found := slices.BinarySearchFunc(m.claim.TurnOutcomes, o, compareTurnOutcomes)
	kept := !found
	if found {
		m.claim.TurnOutcomes[at] = o
	} else {
		m.claim.TurnOutcomes = slices.Insert(m.claim.TurnOutcomes, at, o)
	}
	if extra := len(m.claim.TurnOutcomes) - m.turnOutcomeWindow(); extra > 0 {
		m.claim.TurnOutcomes = slices.Delete(m.claim.TurnOutcomes, 0, extra)
		kept = kept && at >= extra
		at -= extra
	}
	if kept && o.Refused && o.Carried != "" {
		m.claim.TurnOutcomes[at].RefusedRun = m.claim.RefusedRun()
	}
	return kept
}

func (c Claim) RefusedRun() int {
	run := 0
	for i := len(c.TurnOutcomes) - 1; i >= 0 && c.TurnOutcomes[i].Refused; i-- {
		run++
	}
	return run
}

func (c Claim) refusalAnswerCount(r RequestTurnOutcome) int {
	if r.Refused && r.Unprompted && r.Carried != "" {
		turn := TurnOutcome{Generation: r.Generation, Sequence: r.Sequence}
		if at, found := slices.BinarySearchFunc(c.TurnOutcomes, turn, compareTurnOutcomes); found {
			if recorded := c.TurnOutcomes[at]; recorded.Refused && recorded.Carried != "" {
				return recorded.RefusedRun
			}
		}
	}
	return c.RefusedRun()
}

func (c Claim) LastRefusal() string {
	for i := len(c.TurnOutcomes) - 1; i >= 0; i-- {
		if c.TurnOutcomes[i].Refused {
			return c.TurnOutcomes[i].Message
		}
	}
	return ""
}

func turnOutcome(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(RequestTurnOutcome)
	o := TurnOutcome{Generation: r.Generation, Sequence: r.Sequence}
	codex := m.claim.RecordedSessionBackend() == runtime.BackendCodex
	if r.Refused && r.Unprompted && r.Carried != "" {
		if _, recorded := slices.BinarySearchFunc(m.claim.TurnOutcomes, o, compareTurnOutcomes); recorded {
			return nil
		}
	}
	if m.keepTaskRefusal(r) {
		return nil
	}
	restarted := r.Refused && r.Unprompted && r.Carried != "" && r.Generation == m.claim.Generation &&
		m.claim.Pending == nil && m.lastSend == nil
	reoffer := restarted && m.claim.CompletedPhaseOwns(r.Carried) && m.deps.ReofferCompletedTask != nil
	return m.commitTurnOutcomes(ctx, reoffer, func(ctx context.Context) error {
		back := m.askTakeBack(r)
		// On Codex the retired ask stands only while the claim still owes that task (#14315).
		if codex && back == askBackRetired {
			stands, err := m.retiredAskStands(ctx, m.askRetired)
			if err != nil {
				return err
			}
			if !stands {
				back = askBackNone
			}
		}
		kept := m.stageTurnOutcome(ctx, r, true, back == askBackRetired)
		m.log.Info("supervise: a turn ended", "generation", r.Generation, "sequence", r.Sequence,
			"refused", r.Refused, "httpStatus", r.HTTPStatus, "code", r.Code, "unprompted", r.Unprompted,
			"refusedRun", m.claim.RefusedRun())
		if codex && r.Unprompted && r.Carried != "" {
			defer m.settleAskedOutcome(r.Carried)
		}
		switch {
		case (!kept && back != askBackRetired) || r.Generation != m.claim.Generation:
		case !r.Refused:
			if m.newestTurnOutcome(o) {
				m.providerErrorRunOver("supervise: a turn ended with no provider error; the run of provider errors is over",
					"generation", r.Generation, "sequence", r.Sequence, "unprompted", r.Unprompted)
			}
		case r.Unprompted:
			switch {
			case reoffer:
				if err := m.deps.ReofferCompletedTask(ctx, m.claim, r.Carried); err != nil {
					return err
				}
			case restarted:
				m.log.Error("supervise: cannot reconstruct the retired task refused after daemon restart",
					"claim", m.claim.Token, "key", r.Carried)
			}
			return m.applyUnpromptedTurnOutcome(ctx, r, back)
		}
		return m.persist(ctx)
	})
}

func (m *Machine) newestTurnOutcome(o TurnOutcome) bool {
	window := m.claim.TurnOutcomes
	return len(window) > 0 && compareTurnOutcomes(window[len(window)-1], o) == 0
}

func (m *Machine) cleanTurnAfter(o TurnOutcome) bool {
	window := m.claim.TurnOutcomes
	for i := len(window) - 1; i >= 0 && compareTurnOutcomes(window[i], o) > 0; i-- {
		if !window[i].Refused {
			return true
		}
	}
	return false
}

func (m *Machine) cleanTaskTurnAfter(task Delivery, refusal RequestTurnOutcome) bool {
	refused := TurnOutcome{Generation: refusal.Generation, Sequence: refusal.Sequence}
	window := m.claim.TurnOutcomes
	for i := len(window) - 1; i >= 0 && compareTurnOutcomes(window[i], refused) > 0; i-- {
		if !window[i].Refused && carriesTask(task, window[i].Carried) {
			return true
		}
	}
	return false
}

func freshSession(ev Event) (bool, string) {
	asked := false
	switch ev := ev.(type) {
	case RequestRetry:
		asked = ev.FreshSession
	case RequestAskedRetry:
		asked = ev.FreshSession
	}
	if asked {
		return true, "the retry asked for a new session"
	}
	return false, ""
}
