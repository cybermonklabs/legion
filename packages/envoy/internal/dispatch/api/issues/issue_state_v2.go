package issues

import (
	"context"

	"errors"
	"fmt"
	"maps"
	"net/http"

	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
)

func (s *Server) putIssueStateV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.IssueStateRecovery]) {
	input, ok := core.V2BodyArm(r).(issues.StateInput)
	if !ok {
		s.WriteHandlerError(w, r, core.Errorf(apicode.StateInvalid, "state must be one of %s", strings.Join(model.IssueStatuses, ", ")))
		return
	}
	writer, err := s.RequestWriter(r, requestkit.IssueStateActor(input.Actor))
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	change, err := issuekit.ParseStatusChange(issuekit.StatusChangeInput{
		Status: input.State, IncludeChildren: input.IncludeChildren, UnlinkChildren: input.UnlinkChildren,
		IncludeParent: input.IncludeParent, DryRun: input.DryRun, ExpectedSeq: input.ExpectedSeq,
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	run := issueStateRun{
		server: s.Server, key: r.PathValue("key"), change: change, writer: writer,
		callerName:  StatusChangeCallerName(writer.Actor),
		outliving:   core.OutlivingTheClient(r),
		adviceRoute: core.RouteName(r.Context()),
		recovery:    recovery,
		facts:       checkkit.IssueGitHubFacts{},
	}
	s.UnderDecodedWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		attempt := run
		var err error
		if attempt.reason, err = checkedIssueStateReason(input.Reason); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		attempt.last = func(tx pgx.Tx, answer core.WriteAnswer) error { return core.HandOver(w, r, tx, answer) }
		answer, err := attempt.write(r.Context())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		routing.WriteJSON(w, http.StatusOK, answer)
	})
}

func checkedIssueStateReason(sent *string) (*string, error) {
	if sent == nil {
		return nil, nil
	}
	reason, err := conversationkit.MessageBody(*sent, apicode.InvalidMessage)
	if err != nil {
		return nil, err
	}
	if length := text.Units16(reason); length > contracts.DispatchEventBodyMax {
		return nil, apiform.CapExceeded("reason", length, contracts.DispatchEventBodyMax)
	}
	return &reason, nil
}

type issueStateRun struct {
	server      *core.Server
	key         string
	change      core.StatusChange
	reason      *string
	writer      core.IssueWriter
	callerName  string
	outliving   context.Context
	adviceRoute string
	recovery    core.RecoveryHandle[core.IssueStateRecovery]
	last        func(tx pgx.Tx, answer core.WriteAnswer) error
	facts       checkkit.IssueGitHubFacts
}

type issueStatePreparation struct {
	reading  bool
	deferred []docs.CloseSnapshot
	failures map[string]int
	deadline map[string]time.Time
	issue    string
	checks   map[string]requestkit.IssueStateCheck
}

func (preparation *issueStatePreparation) lockDeploys(ctx context.Context, tx pgx.Tx) error {
	reads := make([]*core.CloseCheckRead, 0, len(preparation.checks))
	for _, check := range preparation.checks {
		reads = append(reads, check.Read)
	}
	return issuekit.LockCloseReads(ctx, tx, reads...)
}

type issueStateTreesMissedError struct {
	trees  []string
	needed int
}

func (e *issueStateTreesMissedError) Error() string {
	return "the state write changes issue trees that it does not hold: " + strings.Join(e.trees, ", ")
}

func (run *issueStateRun) planContended() error {
	return core.Errorf(apicode.ParentContended,
		"the issues that the state write of %s changes moved at every attempt, and nothing was written; read the issue and retry", run.key)
}

func (run *issueStateRun) write(ctx context.Context) (core.StatusChangeAnswer, error) {
	preparation := &issueStatePreparation{
		reading:  run.change.Status == "done",
		failures: make(map[string]int), deadline: make(map[string]time.Time), checks: make(map[string]requestkit.IssueStateCheck),
	}
	reads := store.WithBackgroundPass(ctx)
	rounds, contentions, lookups, stale := 0, 0, 0, false
	for {
		answer, discovery, err := run.attempt(ctx, preparation)
		if err == nil && discovery == nil {
			return answer, nil
		}
		var failed *docs.ClosePreparationError
		var missed *issueStateTreesMissedError
		switch {
		case docs.IsTransactionSchemaChanged(err):
			return core.StatusChangeAnswer{}, err
		case errors.As(err, &failed):
			document := failed.Snapshot.DocumentID()
			preparation.failures[document]++
			if errors.Is(err, docs.ErrDocumentTooLarge) || preparation.failures[document] >= requestkit.IssueStateSettleAttempts || !run.server.Clock().Now().Before(preparation.deadline[preparation.issue]) {
				preparation.deferred = append(preparation.deferred, failed.Snapshot)
			} else if err := run.server.Clock().Sleep(ctx, min(requestkit.IssueStateSettleRetryPause, preparation.deadline[preparation.issue].Sub(run.server.Clock().Now()))); err != nil {
				return core.StatusChangeAnswer{}, err
			}
			if err := run.server.Deps.Docs.AwaitRoomCleared(ctx, document); err != nil {
				return core.StatusChangeAnswer{}, err
			}
			continue
		case errors.As(err, &missed):
			rounds++
			if err := issuekit.Of(run.server).RefuseMissedTrees(ctx, rounds, missed.trees, missed.needed); err != nil {
				return core.StatusChangeAnswer{}, err
			}
			continue
		case errors.Is(err, issuekit.ErrIssueStatePlanMoved):
			contentions++
			if contentions >= issuekit.ParentLockAttempts {
				return core.StatusChangeAnswer{}, run.planContended()
			}
			continue
		case errors.Is(err, core.ErrStaleCloseChecks):
			clear(run.facts)
			preparation.checks, preparation.reading, stale = make(map[string]requestkit.IssueStateCheck), true, true
		case err != nil && preparation.reading:
			preparation.reading = false
		case err != nil:
			return core.StatusChangeAnswer{}, err
		}
		if discovery == nil {
			continue
		}
		if lookups == issuekit.CloseCheckAttempts {
			if stale || discovery.ChecksChanged {
				return core.StatusChangeAnswer{}, issuekit.CloseCheckInputsChanged(run.key)
			}
			return core.StatusChangeAnswer{}, run.planContended()
		}
		lookups, stale = lookups+1, false
		for _, key := range discovery.Keys {
			projection := discovery.Projections[key]
			if preparation.checks[key].Read != nil {
				delete(run.facts, key)
			}
			read, err := issuekit.Of(run.server).ReadProjectedCloseChecks(run.facts.Under(reads, key), key, nil, run.change.DryRun, projection)
			if err != nil {
				return core.StatusChangeAnswer{}, err
			}
			preparation.checks[key] = requestkit.IssueStateCheck{Read: read, Projection: projection}
		}
		preparation.reading = false
	}
}

type issueStatePlan struct {
	plan     StatusChangePlan
	joined   *issuekit.IssueWriteTransaction
	feed     core.ControllerFeed
	noOp     bool
	reason   *conversationkit.PreparedIssueComment
	summary  *conversationkit.PreparedIssueComment
	results  []issuekit.IssueWriteResult
	checks   map[string]requestkit.IssueStateCheck
	appended []*model.Event
	displays map[string][]string
	answer   core.StatusChangeAnswer
}

func (run *issueStateRun) attempt(
	ctx context.Context, preparation *issueStatePreparation,
) (core.StatusChangeAnswer, *requestkit.IssueStateDiscovery, error) {
	s := run.server
	var opening issueStateOpening
	tx, err := s.BeginInTurnAt(ctx, pgx.ReadCommitted, func(ctx context.Context, tx pgx.Tx) (err error) {
		opening, err = run.open(ctx, tx, preparation)
		return err
	})
	if err != nil {
		return core.StatusChangeAnswer{}, nil, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	planned, discovery, err := run.plan(ctx, documentCtx, tx, ledger, preparation, opening)
	if err != nil || discovery != nil {
		return core.StatusChangeAnswer{}, discovery, err
	}
	if planned.noOp {
		return projectedStatusChange(ctx, tx, core.StatusChangeAnswer{Issue: planned.plan.Named, Changed: []core.StatusChangeEntry{}}), nil, nil
	}
	if run.change.DryRun {
		return projectedStatusChange(ctx, tx, planned.plan.DryRunAnswer()), nil, nil
	}
	answer, err := run.apply(ctx, documentCtx, tx, ledger, planned)
	if err != nil {
		return core.StatusChangeAnswer{}, nil, err
	}
	run.publish(ctx, ledger.CommittedAt(), planned)
	return answer, nil, nil
}

type issueStateOpening struct {
	read           core.StatusChangeRead
	owners         []string
	chains         map[string][]string
	provenSessions map[string]bool
	trees          *treelocks.Trees
	rankProjects   []string
	feed           core.ControllerFeed
}

func (run *issueStateRun) open(ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation) (opening issueStateOpening, err error) {
	change := run.change
	if !change.DryRun {
		if err := preparation.lockDeploys(ctx, tx); err != nil {
			return opening, err
		}
	}
	read, err := issuekit.ReadStatusChange(ctx, tx, run.key, change)
	if err != nil {
		return opening, requestkit.IssueStateReadError(run.key, err)
	}
	if opening.provenSessions, err = run.readProvenSessions(ctx, tx, preparation, read.Steps(change)); err != nil {
		return opening, err
	}
	if opening.trees, read, err = run.lockDependencies(ctx, tx, preparation, read); err != nil {
		return opening, err
	}
	locks, err := readIssueStateLocks(ctx, tx, read.Steps(change))
	if err != nil {
		return opening, err
	}
	opening.owners = locks.owners
	if err := LockIssueWriteOwners(ctx, tx, opening.owners); err != nil {
		return opening, err
	}
	if opening.read, err = issuekit.ReadStatusChange(ctx, tx, run.key, change); err != nil {
		return opening, requestkit.IssueStateReadError(run.key, err)
	}
	write, err := run.dependencyTrees(ctx, tx, preparation, opening.read)
	if err != nil {
		return opening, err
	}
	missed, needed, err := opening.trees.Missing(ctx, write)
	if err != nil {
		return opening, err
	}
	if len(missed) != 0 {
		return opening, &issueStateTreesMissedError{missed, needed}
	}
	if locks, err = readIssueStateLocks(ctx, tx, opening.read.Steps(change)); err != nil {
		return opening, err
	}
	opening.chains = locks.chains
	for _, key := range locks.owners {
		if _, found := slices.BinarySearch(opening.owners, key); !found {
			return opening, issuekit.ErrIssueStatePlanMoved
		}
	}
	if !change.DryRun {
		if err := docs.ClaimIssueDocuments(ctx, tx, locks.changesAsks...); err != nil {
			return opening, err
		}
	}
	if !change.DryRun && !preparation.reading {
		projects, err := issuekit.Of(run.server).LockRankProjects(ctx, tx, locks.rankSeeds)
		if err != nil {
			return opening, err
		}
		opening.rankProjects = projects.All
		if len(locks.changesAsks) > 0 || run.reason != nil || change.IncludeChildren || change.UnlinkChildren {
			opening.feed = locks.feed
		} else if err := locks.feed.LockProjects(ctx, tx); err != nil {
			return opening, err
		}
	}
	return opening, nil
}

func (run *issueStateRun) plan(
	ctx, documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, preparation *issueStatePreparation, opening issueStateOpening,
) (*issueStatePlan, *requestkit.IssueStateDiscovery, error) {
	s, change, provenSessions := run.server, run.change, opening.provenSessions
	named, err := (&Server{Server: s}).LoadStatusChangeIssue(ctx, tx, run.key, change, run.writer, nil)
	if err != nil {
		return nil, nil, err
	}
	steps, writes, err := VisibleStatusChangeSteps(ctx, tx, run.writer, opening.read, opening.read.Steps(change))
	if err != nil {
		return nil, nil, err
	}
	if provenSessions != nil {
		for _, step := range steps {
			if _, read := provenSessions[step.Project]; !read {
				return nil, nil, issuekit.ErrIssueStatePlanMoved
			}
		}
	}
	if named.Status == change.Status && !slices.ContainsFunc(steps, func(step core.StatusChangeStep) bool {
		return step.Key != run.key && (step.ChangesParent() || step.ChangesStatus())
	}) {
		setter, err := requestkit.LatestIssueStatusSetter(ctx, tx, run.key)
		if err != nil {
			return nil, nil, err
		}
		if setter != nil && setter.SameAs(run.writer.Actor) {
			return &issueStatePlan{plan: StatusChangePlan{Named: named}, noOp: true}, nil, nil
		}
	}
	if named.ClosedAt != nil && change.Status == "done" {
		return nil, nil, core.Errorf(apicode.IssueClosed, "issue is closed")
	}
	plan, err := (&Server{Server: s}).JudgeStatusChangePlan(ctx, tx, named, change, run.writer, steps, writes, nil)
	if err != nil {
		return nil, nil, err
	}
	if plan.Conflict != nil {
		return nil, nil, plan.Conflict
	}
	joined := &issuekit.IssueWriteTransaction{
		Server: s,
		Chains: opening.chains, Owners: opening.owners,
		Named: run.key, Reason: run.reason,
		Trees: opening.trees, ProvenSessions: provenSessions, RankProjects: opening.rankProjects,
	}
	planned := &issueStatePlan{
		plan: plan, joined: joined, feed: opening.feed, checks: preparation.checks,
		displays: make(map[string][]string),
	}
	discovery := &requestkit.IssueStateDiscovery{Projections: make(map[string]*checkkit.IssueStateVerification)}
	for _, step := range steps {
		if !step.Closes() {
			continue
		}
		var projection *checkkit.IssueStateVerification
		if !change.DryRun {
			preparation.issue = step.Key
			if _, set := preparation.deadline[step.Key]; !set {
				preparation.deadline[step.Key] = s.Clock().Now().Add(requestkit.IssueStateSettleBudget)
			}
			if err := s.Deps.Docs.PrepareIssueClose(documentCtx, step.Key, preparation.deferred); err != nil {
				return nil, nil, err
			}
			projection, err = requestkit.Of(s).PreparedIssueVerification(ctx, tx, ledger, step.Key)
			if err != nil {
				return nil, nil, err
			}
		}
		checked := preparation.checks[step.Key]
		if checked.Read == nil || !requestkit.SameIssueStateVerification(checked.Projection, projection) {
			discovery.Projections[step.Key] = projection
			discovery.Keys = append(discovery.Keys, step.Key)
			discovery.ChecksChanged = discovery.ChecksChanged || checked.Read != nil
		}
	}
	if len(discovery.Projections) != 0 {
		return nil, discovery, nil
	}
	if change.DryRun {
		for _, step := range steps {
			if checked, held := preparation.checks[step.Key]; held {
				if _, err := issuekit.Of(s).ConfirmCloseCheckRead(ctx, tx, step.Key, checked.Read); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	return planned, nil, nil
}

func (run *issueStateRun) dependencyTrees(
	ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation, read core.StatusChangeRead,
) (treelocks.Write, error) {
	if run.change.DryRun || preparation.reading {
		return treelocks.Write{}, nil
	}
	steps, _, err := VisibleStatusChangeSteps(ctx, tx, run.writer, read, read.Steps(run.change))
	if err != nil {
		return treelocks.Write{}, err
	}
	return issuekit.StatusChangeTrees(ctx, tx, steps)
}

func (run *issueStateRun) readProvenSessions(
	ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation, steps []core.StatusChangeStep,
) (map[string]bool, error) {
	if run.change.DryRun || preparation.reading {
		return nil, nil
	}
	keys := make([]string, len(steps))
	for i, step := range steps {
		keys[i] = step.Key
	}
	rows, err := issuekit.ReadIssueWriteRows(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	projects := make([]string, 0, len(rows))
	for _, row := range rows {
		projects = append(projects, row.Project)
	}
	slices.Sort(projects)
	settings := make(map[string]bool, 1)
	for _, project := range slices.Compact(projects) {
		if settings[project], err = core.ReadProvenSessionsShared(ctx, tx, project); err != nil {
			return nil, err
		}
	}
	return settings, nil
}

func (run *issueStateRun) lockDependencies(
	ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation, read core.StatusChangeRead,
) (*treelocks.Trees, core.StatusChangeRead, error) {
	write, err := run.dependencyTrees(ctx, tx, preparation, read)
	if err != nil || len(write.Exclusive) == 0 {
		return treelocks.NoTrees(tx), read, err
	}
	write.Again = func(ctx context.Context, tx pgx.Tx) (treelocks.Write, error) {
		again, err := issuekit.ReadStatusChange(ctx, tx, run.key, run.change)
		if err != nil {
			return treelocks.Write{}, requestkit.IssueStateReadError(run.key, err)
		}
		read = again
		return run.dependencyTrees(ctx, tx, preparation, again)
	}
	trees, err := issuekit.Of(run.server).LockDependencyWrite(ctx, tx, write, apicode.CapExceeded)
	return trees, read, err
}

type issueStateLocks struct {
	owners, changesAsks []string
	rankSeeds           []deliveryrank.Seed
	chains              map[string][]string
	feed                core.ControllerFeed
}

func stepsThatReopen(ctx context.Context, tx pgx.Tx, steps []core.StatusChangeStep) (map[string]bool, error) {
	reopens := make(map[string]bool, len(steps))
	var open []string
	for _, step := range steps {
		switch {
		case step.StatusAfter == nil || step.Closes():
		case step.StatusBefore == "done":
			reopens[step.Key] = true
		default:
			open = append(open, step.Key)
		}
	}
	if len(open) == 0 {
		return reopens, nil
	}
	var closed []string
	if err := tx.QueryRow(ctx, `select array(select key from issues where key = any($1::text[]) and closed_at is not null)`, open).Scan(&closed); err != nil {
		return nil, fmt.Errorf("read which issues of a status change have a closing time: %w", err)
	}
	for _, key := range closed {
		reopens[key] = true
	}
	return reopens, nil
}

func readIssueStateLocks(ctx context.Context, tx pgx.Tx, steps []core.StatusChangeStep) (issueStateLocks, error) {
	locks := issueStateLocks{owners: IssueWriteLocks(steps), chains: make(map[string][]string, len(steps))}
	reopens, err := stepsThatReopen(ctx, tx, steps)
	if err != nil {
		return issueStateLocks{}, err
	}
	for _, step := range steps {
		chain, err := refs.IssueAncestors(ctx, tx, step.Key)
		if err != nil {
			return issueStateLocks{}, err
		}
		locks.chains[step.Key] = chain
		locks.owners = append(locks.owners, chain...)
		if !step.Reparent && !step.ChangesStatus() && !reopens[step.Key] {
			continue
		}
		locks.rankSeeds = append(locks.rankSeeds, deliveryrank.Seed{Issue: step.Key, Gate: true})
		if step.Reparent {
			locks.feed.Changed = append(locks.feed.Changed, step.Key)
			below, err := refs.IssueInheritingDescendantRows(ctx, tx, step.Key)
			if err != nil {
				return issueStateLocks{}, err
			}
			for _, descendant := range below {
				locks.owners = append(locks.owners, descendant.Key)
				locks.rankSeeds = append(locks.rankSeeds, deliveryrank.Seed{Issue: descendant.Key})
			}
		}
		if step.StatusAfter == nil {
			continue
		}
		if issuekit.ParkPlansStop(step.StatusBefore, *step.StatusAfter) {
			stopped, err := issuekit.StopFanoutRecipients(ctx, tx, step.Key)
			if err != nil {
				return issueStateLocks{}, err
			}
			locks.owners = append(locks.owners, stopped...)
		}
		if reopens[step.Key] {
			locks.changesAsks = append(locks.changesAsks, step.Key)
			locks.changesAsks = append(locks.changesAsks, chain...)
			for _, above := range chain {
				locks.rankSeeds = append(locks.rankSeeds, deliveryrank.Seed{Issue: above, Gate: true})
			}
		} else if step.Closes() {
			locks.feed.Closed = append(locks.feed.Closed, step.Key)
			locks.changesAsks = append(locks.changesAsks, step.Key)
		}
	}
	waiting, err := issuekit.IssuesWaitingOn(ctx, tx, locks.changesAsks)
	if err != nil {
		return issueStateLocks{}, err
	}
	locks.owners = append(locks.owners, waiting...)
	slices.Sort(locks.owners)
	locks.owners = slices.Compact(locks.owners)
	slices.Sort(locks.changesAsks)
	locks.changesAsks = slices.Compact(locks.changesAsks)
	return locks, nil
}

func (run *issueStateRun) apply(
	ctx, documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, planned *issueStatePlan,
) (core.StatusChangeAnswer, error) {
	s := run.server
	var applies []issuekit.PreparedIssueWrite
	opened := issuekit.OpenedIssueWrite{Tx: tx, Ledger: ledger, DocumentCtx: documentCtx}
	adapter := &StatusChangeRun{
		Server: s, Key: run.key, Writer: run.writer, Change: run.change, CallerName: run.callerName,
		Outliving: run.outliving, AdviceRoute: run.adviceRoute, CloseReads: make(map[string]*core.CloseCheckRead),
	}
	for _, step := range planned.plan.Steps {
		adapter.CloseReads[step.Key] = planned.checks[step.Key].Read
		call := adapter.Call(step, nil, nil)
		read, err := issuekit.ReadIssueWrite(ctx, tx, call)
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
		_, err = issuekit.Of(s).PrepareIssueWrite(ctx, call, read, opened, planned.joined, func(apply issuekit.PreparedIssueWrite) (issuekit.IssueWriteResult, error) {
			applies = append(applies, apply)
			return issuekit.IssueWriteResult{}, nil
		})
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
		if step.Option != "" {
			move := core.StatusChangeMove{Key: step.Key, Option: step.Option}
			if step.StatusAfter != nil {
				move.From, move.To = step.StatusBefore, *step.StatusAfter
			}
			adapter.Moved = append(adapter.Moved, move)
		}
	}
	movedOrders, err := planned.joined.MovedRankOrders(ctx, tx)
	if err != nil {
		return core.StatusChangeAnswer{}, err
	}
	if run.reason != nil {
		var err error
		planned.reason, err = conversationkit.Of(s).PrepareStateReason(documentCtx, tx, run.key, run.writer.Actor, *run.reason)
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
	}
	if body := adapter.NamedComment(); body != "" {
		var err error
		planned.summary, err = conversationkit.Of(s).PrepareIssueComment(documentCtx, tx, core.IssueOwner(run.key), core.ParentStatusRuleActor.After(run.writer.Actor), body)
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
	}
	if err := planned.feed.LockProjects(ctx, tx); err != nil {
		return core.StatusChangeAnswer{}, err
	}
	for _, apply := range applies {
		written, err := apply()
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
		if !written.Wrote {
			continue
		}
		planned.results = append(planned.results, written)
		planned.appended = append(planned.appended, written.Appended...)
		for key, body := range written.Displays {
			planned.displays[key] = append(planned.displays[key], body)
		}
	}
	eligibility, err := events.IssueEligibilityNotices(ctx, tx, planned.joined.Unblocked, issuekit.IssueEligibilityActor.After(run.writer.Actor))
	if err != nil {
		return core.StatusChangeAnswer{}, err
	}
	for _, notice := range eligibility {
		if !planned.joined.HoldsOwner(*notice.IssueKey) {
			return core.StatusChangeAnswer{}, issuekit.ErrIssueStatePlanMoved
		}
		event, err := s.QueueEvent(ledger, notice)
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
		planned.appended = append(planned.appended, event)
	}
	for _, comment := range []*conversationkit.PreparedIssueComment{planned.summary, planned.reason} {
		if comment == nil {
			continue
		}
		event, body, err := conversationkit.Of(s).QueuePreparedIssueComment(documentCtx, tx, ledger, comment)
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
		planned.appended = append(planned.appended, event)
		planned.displays[run.key] = append(planned.displays[run.key], body)
	}
	if err := issuekit.Of(s).QueueRankOrderChanges(ledger, movedOrders); err != nil {
		return core.StatusChangeAnswer{}, err
	}
	planned.answer = core.StatusChangeAnswer{Issue: planned.plan.Named, Changed: []core.StatusChangeEntry{}}
	for _, written := range planned.results {
		planned.answer.Changed = append(planned.answer.Changed, issuekit.AnsweredStatusChangeEntry(written.Issue, written.PreviousLastSeq))
		planned.answer.Changed = written.ReopenedAbove.AppendEntries(ctx, planned.answer.Changed, run.writer.CallerProject, nil)
		if written.Issue.Key == run.key {
			planned.answer.Issue = written.Issue
		}
	}
	if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
		return run.queueFinalIssueState(ctx, b, &planned.answer)
	}); err != nil {
		return core.StatusChangeAnswer{}, err
	}
	if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
		return run.recovery.Queue(ctx, b, core.IssueStateRecovery{
			Finished: true, Answer: planned.answer,
		})
	}); err != nil {
		return core.StatusChangeAnswer{}, err
	}
	going := issuekit.Of(s).GoingIssueCommit(ctx, "field", planned.plan.Named, run.key, http.StatusOK)
	if err := ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx, appended []model.Event) error {
		if going != nil {
			if err := going(ctx, tx); err != nil {
				return err
			}
		}
		planned.answer = projectedStatusChange(ctx, tx, planned.answer)
		return run.last(tx, core.WriteAnswer{
			Status: http.StatusOK, Body: planned.answer, Events: slices.Concat(appended, core.AppendedEvents(planned.appended...)),
		})
	}); err != nil {
		return core.StatusChangeAnswer{}, err
	}
	return planned.answer, nil
}

func (run *issueStateRun) queueFinalIssueState(ctx context.Context, b *store.WriteBatch, answer *core.StatusChangeAnswer) error {
	issues := make(map[string][]*model.Issue)
	issues[answer.Issue.Key] = append(issues[answer.Issue.Key], &answer.Issue)
	for index := range answer.Changed {
		entry := &answer.Changed[index]
		if entry.Issue != nil {
			issues[entry.Key] = append(issues[entry.Key], entry.Issue)
		}
	}
	keys := slices.Sorted(maps.Keys(issues))
	form := issuekit.IssueRowFormAt(ctx, true)
	for _, key := range keys {
		targets := issues[key]
		b.Queue("read final atomic issue state", issuekit.IssueRowStatements[form], key).QueryRow(func(row pgx.Row) error {
			final, _, err := form.Scan(row)
			if err != nil {
				return err
			}
			for _, issue := range targets {
				final.ExternalLinks = issue.ExternalLinks
				*issue = final
			}
			return nil
		})
	}
	return nil
}

func (run *issueStateRun) publish(ctx context.Context, committed time.Time, planned *issueStatePlan) {
	s := run.server
	s.PublishAt(ctx, committed, core.AppendedEvents(planned.appended...)...)
	for key, bodies := range planned.displays {
		conversationkit.Of(s).StoreBodyDisplayTrees(ctx, key, bodies...)
	}
}
