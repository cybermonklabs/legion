package admit

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type rankReads struct {
	mu          sync.Mutex
	wake        func()
	next        uint64
	published   uint64
	pending     intake.RankAsk
	outstanding intake.RankAsk
	journal     []rankInput
	accepted    uint64
	decision    *record.RankDecision
}

func (a *Admission) UseRankReads(wake func()) { a.rank.wake = wake }

func (a *Admission) TakeRankAsk() (intake.RankAsk, bool) {
	r := &a.rank
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.outstanding.ID != 0 || r.pending.ID == 0 {
		return intake.RankAsk{}, false
	}
	r.outstanding, r.pending = r.pending, intake.RankAsk{}
	ask := r.outstanding
	ask.Returned, ask.Starting = slices.Clone(ask.Returned), slices.Clone(ask.Starting)
	ask.Holding, ask.Waiting = slices.Clone(ask.Holding), slices.Clone(ask.Waiting)
	return ask, true
}

func (a *Admission) RankDecision() (uint64, *record.RankDecision) {
	a.rank.mu.Lock()
	defer a.rank.mu.Unlock()
	return a.rank.accepted, a.rank.decision
}

func (a *Admission) RankWatch(key string, blockers []string) bool {
	r := &a.rank
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.outstanding.ID != 0 {
		return true
	}
	if r.decision == nil {
		return false
	}
	keys := r.decision.ReadSet.Issues
	if _, found := keys[key]; found {
		return true
	}
	for _, blocker := range blockers {
		if _, found := keys[blocker]; found {
			return true
		}
	}
	return false
}

func (r *rankReads) serial() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.next++
	return r.next
}

func (a *Admission) askRank(ctx context.Context, ask intake.RankAsk) {
	r := &a.rank
	ask.ID = r.serial()
	afterCommit(ctx, func() {
		r.mu.Lock()
		if ask.ID <= r.published {
			r.mu.Unlock()
			return
		}
		r.published, r.pending = ask.ID, ask
		r.mu.Unlock()
		if r.wake != nil {
			r.wake()
		}
	})
}

func rankAskOf(project string, j *passJudgement) intake.RankAsk {
	ask := intake.RankAsk{Project: project, Holding: holderKeys(record.OwnSlots(j.issues, j.slots)), Waiting: j.slotWaiters()}
	for _, entry := range j.line {
		ask.RecheckTaskAdmission = ask.RecheckTaskAdmission || entry.ReadyTaskWork
		if entry.Part == record.PartReturned {
			ask.Returned = append(ask.Returned, entry.Issue.Key)
		} else {
			ask.Starting = append(ask.Starting, entry.Issue.Key)
		}
	}
	return ask
}

func holderKeys(slots []record.Slot) []string {
	keys := make([]string, 0, len(slots))
	for _, slot := range slots {
		keys = append(keys, slot.Issue)
	}
	slices.Sort(keys)
	return keys
}

func (a *operation) putRankUnread(ctx context.Context, tx pgx.Tx, state record.RankState, reason string) error {
	since := a.now()
	if state.Unread != nil {
		if state.Unread.Reason == reason {
			return nil
		}
		since = state.Unread.Since
	}
	state.Unread = &record.RankUnread{Reason: reason, Since: since}
	return a.putRankState(ctx, tx, state)
}

func (a *operation) putRankState(ctx context.Context, tx pgx.Tx, state record.RankState) error {
	stood, err := a.lastStands(ctx, tx)
	if err != nil {
		return err
	}
	if err := a.store.PutRankState(ctx, tx, a.project, state); err != nil {
		return err
	}
	if !stood {
		return nil
	}
	read := a.last.passRead
	if read.writes, read.counted, err = a.store.JudgedWrites(ctx, tx); err != nil {
		return err
	}
	a.last = &passJudgement{passRead: read}
	return nil
}

func (a *operation) needRank(ctx context.Context, tx pgx.Tx, j *passJudgement) error {
	if err := a.putRankUnread(ctx, tx, j.judgedFacts.RankState, j.judgedFacts.RankReason); err != nil {
		return err
	}
	a.askRank(ctx, rankAskOf(a.project, j))
	return nil
}

type rankInput struct {
	issue, project, status string
	seq                    int64
	revision               *int64
	blockers               []string
}

var bootRankInput = rankInput{}

func (i rankInput) isBoot() bool { return i.issue == "" && i.project == "" }

func issueRankInput(key string, seq int64, revision *int64, status string, blockers []string) rankInput {
	return rankInput{issue: key, seq: seq, revision: revision, status: status, blockers: blockers}
}

func (i rankInput) change(set record.RankReadSet, revisions *record.RankReadSet) string {
	var issueRevisions, projectRevisions map[string]int64
	if revisions != nil {
		issueRevisions, projectRevisions = revisions.Issues, revisions.Projects
	}
	switch {
	case i.isBoot():
		return record.RankReasonBoot
	case i.issue != "":
		if seq, found := set.Issues[i.issue]; found {
			if comparable, newer := newerRevision(i.revision, issueRevisions, i.issue); comparable {
				if newer {
					return fmt.Sprintf("A newer Dispatch rank input changed %s.", i.issue)
				}
				return ""
			}
			if i.seq == 0 {
				return fmt.Sprintf("The observation of %s has no comparable sequence.", i.issue)
			}
			if i.seq > seq {
				return fmt.Sprintf("A newer Dispatch observation changed %s.", i.issue)
			}
		} else if i.status != record.DoneStatus {
			for _, blocker := range i.blockers {
				if _, found := set.Issues[blocker]; found {
					return fmt.Sprintf("An issue outside the read now waits on %s.", blocker)
				}
			}
		}
	default:
		if seq, found := set.Projects[i.project]; found {
			if comparable, newer := newerRevision(i.revision, projectRevisions, i.project); comparable {
				if newer {
					return fmt.Sprintf("A Dispatch update changed the rank setting of %s.", i.project)
				}
				return ""
			}
			if i.seq == 0 || i.seq > seq {
				return fmt.Sprintf("A Dispatch update may have changed the rank setting of %s.", i.project)
			}
		}
	}
	return ""
}

func newerRevision(observed *int64, read map[string]int64, key string) (comparable, newer bool) {
	if observed == nil || *observed < 0 {
		return false, false
	}
	revision, present := read[key]
	if !present || revision < 0 {
		return false, false
	}
	return true, *observed > revision
}

func (a *operation) observeRankFact(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
	switch f := fact.(type) {
	case intake.DispatchIssue:
		return a.observeRank(ctx, tx, issueRankInput(f.Key, f.Seq, f.RankRevision, f.Status, f.Blockers))
	case intake.ForeignIssue:
		return a.observeRank(ctx, tx, issueRankInput(f.Key, f.Seq, f.RankRevision, f.Status, f.Blockers))
	case intake.ProjectUpdated:
		return a.observeRank(ctx, tx, rankInput{project: f.Project, seq: f.Seq, revision: f.RankRevision})
	case intake.ControllerTick:
		if len(f.Observed) != 0 {
			inputs := make([]rankInput, 0, len(f.Observed))
			for _, o := range f.Observed {
				inputs = append(inputs, issueRankInput(o.Key, o.Seq, o.RankRevision, o.Status, o.Blockers))
			}
			return a.observeRank(ctx, tx, inputs...)
		}
	case intake.RankExpired:
		if err := store.LockAdmission(ctx, tx); err != nil {
			return err
		}
		state, err := a.store.RankState(ctx, tx, a.project)
		if err != nil {
			return err
		}
		if d := state.Decision; state.Unread == nil && d != nil && d.Expired(f.At) {
			return a.putRankUnread(ctx, tx, state, record.RankReasonExpired)
		}
	}
	return nil
}

func (a *operation) observeRank(ctx context.Context, tx pgx.Tx, inputs ...rankInput) error {
	if err := store.LockAdmission(ctx, tx); err != nil {
		return err
	}
	r := &a.rank
	r.mu.Lock()
	if r.outstanding.ID != 0 {
		r.journal = append(r.journal, inputs...)
	}
	r.mu.Unlock()
	state, err := a.store.RankState(ctx, tx, a.project)
	if err != nil {
		return err
	}
	for _, input := range inputs {
		if input.isBoot() {
			return a.putRankUnread(ctx, tx, state, record.RankReasonBoot)
		}
		if state.Decision != nil && state.Unread == nil {
			if reason := input.change(state.Decision.ReadSet, state.Decision.Revisions); reason != "" {
				return a.putRankUnread(ctx, tx, state, reason)
			}
		}
	}
	return nil
}

func (a *operation) applyRankOrder(ctx context.Context, tx pgx.Tx, order intake.RankOrder) (bool, error) {
	if err := store.LockAdmission(ctx, tx); err != nil {
		return false, err
	}
	state, err := a.store.RankState(ctx, tx, a.project)
	if err != nil {
		return false, err
	}
	if d := state.Decision; d != nil && d.Committed != nil {
		if order.Revision < d.Committed.Revision || order.Unread == "" && order.Revision == d.Committed.Revision &&
			(state.Unread == nil || !slices.Equal(order.Keys, d.Committed.Keys)) {
			return false, nil
		}
	}
	if order.Unread != "" {
		ranked := state.Decision != nil && state.Decision.Committed == nil && state.Unread == nil
		if ranked || state.Unread != nil && state.Unread.Reason == order.Unread {
			return false, nil
		}
		pg.OnCommit(ctx, func() {
			a.log.Warn("admission: Dispatch can read no order of the project, so its ranks order the line",
				"project", order.Project, "reason", order.Unread)
		})
		return true, a.putRankUnread(ctx, tx, state, order.Unread)
	}
	return true, a.storeRankOrder(ctx, tx, order)
}

func (a *operation) storeRankOrder(ctx context.Context, tx pgx.Tx, order intake.RankOrder) error {
	decision := &record.RankDecision{Project: order.Project, Setting: record.BoardRankAlone,
		Committed: &record.CommittedOrder{Revision: order.Revision, Keys: order.Keys}}
	if err := a.putRankState(ctx, tx, record.RankState{Decision: decision}); err != nil {
		return err
	}
	r := &a.rank
	serial := r.serial()
	afterCommit(ctx, func() {
		r.mu.Lock()
		if serial > r.published {
			r.published, r.pending = serial, intake.RankAsk{}
			r.outstanding, r.journal = intake.RankAsk{}, nil
			r.accepted, r.decision = serial, decision
		}
		r.mu.Unlock()
		if r.wake != nil {
			r.wake()
		}
	})
	return nil
}

func (a *operation) applyRankRead(ctx context.Context, tx pgx.Tx, fact intake.RankDecisionRead) (bool, error) {
	r := &a.rank
	r.mu.Lock()
	ask, journal := r.outstanding, r.journal
	r.mu.Unlock()
	if ask.ID == 0 || ask.ID != fact.Ask.ID || ask.Project != fact.Ask.Project {
		return false, nil
	}
	state, err := a.store.RankState(ctx, tx, a.project)
	if err != nil {
		return false, err
	}
	if state.Decision != nil && state.Decision.Committed != nil && state.Unread == nil {
		return false, nil
	}
	if order := fact.Order; order != nil {
		a.rankNeedsTaskRead = a.taskAdmission != nil
		return true, a.storeRankOrder(ctx, tx, *order)
	}
	answer, refused, stale := fact.Answer, fact.Unread, ""
	switch {
	case refused != "":
	case answer == nil:
		refused = "Dispatch did not return a delivery rank decision."
	case answer.Project != ask.Project:
		refused = "Dispatch returned a delivery rank decision for a different project."
	default:
		decision := *answer
		decision.Waiting = ask.Waiting
		answer = &decision
		if _, _, ok := record.RankLine(nil, *answer); !ok {
			refused = "Dispatch's delivery rank decision orders no line: its setting, its bands or its keys are not ones the daemon reads."
		} else if answer.Expired(a.now()) {
			stale = record.RankReasonExpired
		} else {
			for _, input := range journal {
				if stale = input.change(answer.ReadSet, answer.Revisions); stale != "" {
					break
				}
			}
		}
	}
	switch {
	case refused != "":
		if err := a.putRankUnread(ctx, tx, state, refused); err != nil {
			return false, err
		}
		answer = nil
	case stale != "":
		since := a.now()
		if state.Unread != nil {
			since = state.Unread.Since
		}
		if err := a.putRankState(ctx, tx, record.RankState{Decision: answer, Unread: &record.RankUnread{Reason: stale, Since: since}}); err != nil {
			return false, err
		}
	default:
		if err := a.putRankState(ctx, tx, record.RankState{Decision: answer}); err != nil {
			return false, err
		}
		a.rankedStarting = ask.Starting
	}
	a.rankNeedsTaskRead = ask.RecheckTaskAdmission && (answer != nil && stale == "" || refused == record.RankReasonNoRoute)
	serial := r.serial()
	afterCommit(ctx, func() {
		r.mu.Lock()
		if r.outstanding.ID != ask.ID {
			r.mu.Unlock()
			return
		}
		r.outstanding, r.journal = intake.RankAsk{}, nil
		if answer != nil {
			r.accepted, r.decision = ask.ID, answer
			if serial > r.published {
				r.published, r.pending = serial, intake.RankAsk{}
			}
		}
		r.mu.Unlock()
		if r.wake != nil {
			r.wake()
		}
	})
	return true, nil
}
