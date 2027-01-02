package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	bootStopsBound        = 2 * time.Second
	bootStopReadsTogether = 8
)

type bootStops struct {
	work        *workflowRuntime
	supervision *supervision
	outbox      *outbox
	claims      []supervise.Claim
	ends        chan func()
	delivering  sync.Once
	looked      chan struct{}
	lookedOnce  sync.Once
	list        atomic.Pointer[bootList]
}

type bootList struct {
	shown map[string]int64
	above map[string][]string
}

func newBootStops(w *workflowRuntime, s *supervision) *bootStops {
	runner := w.outboxOf(s)
	runner.permits = newLanePermits(laneBound(w.pool))
	return &bootStops{work: w, supervision: s, outbox: runner, claims: slices.Clone(s.claims), ends: make(chan func()), looked: make(chan struct{})}
}

func (b *bootStops) take(ctx context.Context, listed []dispatch.IssueSummary) {
	defer b.lookedOnce.Do(func() { close(b.looked) })
	running := b.running()
	if len(running) == 0 {
		return
	}
	b.delivering.Do(func() { b.supervision.wg.Go(b.deliver) })
	began := time.Now()
	bounded, cancel := context.WithTimeout(ctx, bootStopsBound)
	defer cancel()
	records, parents, err := b.work.listingAncestry(bounded, listed)
	if err != nil {
		b.work.log.Warn("the boot could not look for the stops it missed; each issue's own read takes them", "error", err)
		return
	}
	list := newBootList(listed, parents, running)
	b.list.Store(list)
	var moved []string
	var reads errgroup.Group
	reads.SetLimit(bootStopReadsTogether)
	for _, summary := range listed {
		local := records[summary.Key]
		if local == nil || local.Project != b.work.dispatchProject || !list.runsUnder(summary.Key) || !mayShowMissedStop(*local, summary) {
			continue
		}
		moved = append(moved, summary.Key)
		reads.Go(func() error {
			if err := b.work.taskIssues.takeMissedStops(pg.Worker(bounded, pg.ClassBoot), *local); err != nil {
				b.work.log.Warn("the boot could not take an issue's missed stops; the issue's own read takes them", "issue", local.Key, "error", err)
			}
			return nil
		})
	}
	_ = reads.Wait()
	if len(moved) == 0 {
		return
	}
	ending := b.end(bounded, list, moved)
	b.work.log.Info("the boot looked for the stops it missed", "read", moved, "ending", ending, "took", time.Since(began))
}

func (b *bootStops) received(ctx context.Context, hint intake.IssueHint) {
	if !hint.Lifecycle || hint.Revision <= 0 {
		return
	}
	select {
	case <-b.work.taskReady:
		return
	default:
	}
	select {
	case <-b.looked:
	case <-b.work.taskReady:
		return
	case <-ctx.Done():
		return
	}
	list := b.list.Load()
	if list == nil || hint.Revision <= list.shown[hint.Issue] || !list.runsUnder(hint.Issue) {
		return
	}
	began := time.Now()
	bounded, cancel := context.WithTimeout(ctx, bootStopsBound)
	defer cancel()
	local, err := b.work.taskIssues.readTaskIssue(bounded, "read the record of an issue that moved during the boot", hint.Issue)
	if err == nil && local != nil && local.Project == b.work.dispatchProject && mayStop(*local, hint.Revision) {
		err = b.work.taskIssues.takeMissedStops(bounded, *local)
	}
	if err != nil {
		b.work.log.Warn("the boot could not take a stop it received; the issue's own read takes it", "issue", hint.Issue, "error", err)
		return
	}
	ending := b.end(bounded, list, []string{hint.Issue})
	b.work.log.Info("the boot looked for a stop it received", "issue", hint.Issue, "revision", hint.Revision, "ending", ending, "took", time.Since(began))
}

func (b *bootStops) deliver() {
	var ends sync.WaitGroup
	defer ends.Wait()
	for {
		select {
		case end := <-b.ends:
			ends.Go(end)
		case <-b.work.taskReady:
			return
		case <-b.supervision.supervisor.ctx.Done():
			return
		}
	}
}

func (b *bootStops) running() []supervise.Claim {
	return slices.DeleteFunc(slices.Clone(b.claims), func(c supervise.Claim) bool { return !runsAtBoot(c) })
}

func runsAtBoot(c supervise.Claim) bool {
	return c.Issue != "" && c.Locator != nil && !c.RunsNothing() && c.ProcessEndedAt().IsZero()
}

func relaunchesAtBoot(c supervise.Claim) bool {
	return c.BootRelaunchOwed || c.DeathCharged || c.ArchitectExitStep != ""
}

func newBootList(listed []dispatch.IssueSummary, parents map[string]string, running []supervise.Claim) *bootList {
	list := &bootList{shown: make(map[string]int64, len(listed)), above: make(map[string][]string, len(running))}
	for _, summary := range listed {
		list.shown[summary.Key] = summary.LastSeq
	}
	for _, c := range running {
		keys := []string{c.Issue}
		for key := parents[c.Issue]; key != "" && !slices.Contains(keys, key); key = parents[key] {
			keys = append(keys, key)
		}
		if c.Tree != "" && !slices.Contains(keys, c.Tree) {
			keys = append(keys, c.Tree)
		}
		list.above[c.Issue] = keys
	}
	return list
}

func (l *bootList) runsUnder(key string) bool {
	for _, above := range l.above {
		if slices.Contains(above, key) {
			return true
		}
	}
	return false
}

func mayStop(local record.Issue, revision int64) bool {
	return local.StoppedBy == "" && !record.OutOfWorkflow(local.Status) && local.Behind(revision)
}

func mayShowMissedStop(local record.Issue, summary dispatch.IssueSummary) bool {
	return mayStop(local, summary.LastSeq) && summary.Status != record.DoneStatus &&
		(summary.Status != local.Status || summary.Status == "todo" || summary.HandedOver != local.HandedOver)
}

func (b *bootStops) end(ctx context.Context, list *bootList, moved []string) []claim.Token {
	var ending []claim.Token
	for issue, above := range list.above {
		if !slices.ContainsFunc(above, func(key string) bool { return slices.Contains(moved, key) }) {
			continue
		}
		ends, err := b.endSessions(ctx, issue)
		if err != nil {
			b.work.log.Warn("the boot could not end a stopped issue's sessions; the outbox ends them", "issue", issue, "error", err)
		}
		ending = append(ending, ends...)
	}
	slices.Sort(ending)
	return ending
}

func (b *bootStops) endSessions(ctx context.Context, issue string) ([]claim.Token, error) {
	due, err := b.outbox.listDue(ctx, issue, record.LaneKinds(record.LaneOf(record.OutboxKindSupervise)), b.outbox.now().UTC())
	if err != nil || len(due) == 0 {
		return nil, err
	}
	sup := b.supervision.supervisor
	var rows []record.OutboxRow
	var ending []claim.Token
	var restore []supervise.Claim
	for _, row := range due[:record.LeadingEndsOfOneStop(b.outbox.project, due)] {
		token, ends := record.EndedClaim(b.outbox.project, row)
		at := slices.IndexFunc(b.claims, func(c supervise.Claim) bool { return c.Token == token })
		if !ends || at < 0 || !runsAtBoot(b.claims[at]) || relaunchesAtBoot(b.claims[at]) {
			continue
		}
		rows, ending, restore = append(rows, row), append(ending, token), append(restore, b.claims[at])
	}
	if len(rows) == 0 {
		return nil, nil
	}
	if err := sup.restoreEarly(ctx, restore); err != nil {
		return nil, err
	}
	deliver := func() {
		delivering := pg.Worker(sup.ctx, pg.ClassOutbox)
		if err := b.outbox.runTogether(delivering, rows); err != nil && delivering.Err() == nil {
			b.work.log.Warn("the boot did not end every session of a stopped issue; the outbox ends the rest", "issue", issue, "error", err)
		}
		b.work.wakeOutbox(issue, record.OutboxKindSupervise)
	}
	select {
	case b.ends <- deliver:
		return ending, nil
	case <-b.work.taskReady:
	case <-sup.ctx.Done():
	}
	return nil, nil
}

func (q *taskIssueQueue) takeMissedStops(ctx context.Context, local record.Issue) error {
	stage, err := store.ReadTaskWorkflowImport(ctx, q.work.pool, local.Key)
	if err != nil {
		return err
	}
	if stage.ID != "" && (!stage.Imported || stage.PendingRun != "") {
		return nil
	}
	var snapshot dispatch.WorkflowSnapshot
	var shown dispatch.Issue
	reads, reading := errgroup.WithContext(ctx)
	reads.Go(func() (err error) {
		snapshot, err = q.workflowSnapshot(reading, local.Key)
		return err
	})
	reads.Go(func() (err error) {
		shown, err = q.work.dispatch.IssueRow(reading, local.Key)
		return err
	})
	if err := reads.Wait(); dispatch.Missing(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("read the workflow of %s: %w", local.Key, err)
	}
	if snapshot.Issue != local.Key || !snapshot.Open || snapshot.Lifecycle == nil || snapshot.Lifecycle.CloseSeq > local.LastDispatchSeq {
		return nil
	}
	snapshot = workflowReadmissionForIssue(snapshot, &local)
	if !snapshotRecoversTaskLifecycle(snapshot, local) || intake.TaskReadmissionFact(snapshot) == nil && local.ClosedOnChecksAt != nil {
		return nil
	}
	err = q.recoverSnapshotLifecycle(ctx, snapshot, snapshot.Revision, 0, &local, &missedStopScan{stopsOnly: true, shown: &shown})
	if errors.Is(err, errRootSnapshotNeedsHistory) {
		return nil
	}
	return err
}

func (s *supervisor) restoreEarly(ctx context.Context, claims []supervise.Claim) error {
	s.restoring.Lock()
	defer s.restoring.Unlock()
	if s.restoredAtBoot {
		return nil
	}
	claims = slices.DeleteFunc(claims, func(c supervise.Claim) bool {
		_, supervised := s.Machine(c.Token)
		return supervised
	})
	for _, c := range claims {
		s.early.mark(c.Token, false)
	}
	_, err := s.restoreClaims(ctx, claims)
	for _, c := range claims {
		if _, supervised := s.Machine(c.Token); supervised {
			s.early.mark(c.Token, true)
		}
	}
	return err
}

func (s *supervisor) takeEarly(token claim.Token) (supervise.Claim, bool) {
	if !s.early.untaken(token) {
		return supervise.Claim{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	held, supervised := s.supervisedMember(token)
	if !supervised {
		return supervise.Claim{}, false
	}
	s.early.mark(token, false)
	c := held.machine.View().Claim
	s.evictLocked(token, held)
	return c, true
}
