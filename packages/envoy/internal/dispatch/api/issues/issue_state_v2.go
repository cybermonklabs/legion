package issues

import (
	"context"

	"errors"
	"maps"
	"net/http"

	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/treelocks"
)

func (s *Server) putIssueStateV2(w http.ResponseWriter, r *http.Request) {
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
		facts:       checkkit.IssueGitHubFacts{},
	}
	s.UnderDecodedWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		attempt := run
		var err error
		if attempt.reason, err = checkedIssueStateReason(input.Reason); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer, err := attempt.write(r.Context())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		(&Server{Server: s.Server}).WriteStatusChangeAnswer(w, r, answer)
	})
}

func checkedIssueStateReason(sent *string) (*string, error) {
	if sent == nil {
		return nil, nil
	}
	note := core.CreateMessageInput{Body: *sent}
	if _, err := conversationkit.ValidateCreateMessage(&note); err != nil {
		return nil, err
	}
	if length := text.Units16(note.Body); length > contracts.DispatchEventBodyMax {
		return nil, apiform.CapExceeded("reason", length, contracts.DispatchEventBodyMax)
	}
	return &note.Body, nil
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
	issuekit.MarkDependencyWrite(ctx)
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
	noOp     bool
	message  *conversationkit.StoredMessagePlan
	summary  *conversationkit.PreparedIssueComment
	results  []issuekit.IssueWriteResult
	checks   map[string]requestkit.IssueStateCheck
	appended []*model.Event
	displays map[string][]string
	answer   core.StatusChangeAnswer
	sweeps   []core.IssueStateSweep
}

func (run *issueStateRun) attempt(
	ctx context.Context, preparation *issueStatePreparation,
) (core.StatusChangeAnswer, *requestkit.IssueStateDiscovery, error) {
	s := run.server
	pool, err := s.ReadyPool()
	if err != nil {
		return core.StatusChangeAnswer{}, nil, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return core.StatusChangeAnswer{}, nil, err
	}
	defer tx.Rollback(ctx)
	tx = docs.FenceTransactionSchema(ctx, tx)
	if !run.change.DryRun {
		if err := preparation.lockDeploys(ctx, tx); err != nil {
			return core.StatusChangeAnswer{}, nil, err
		}
	}
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	planned, discovery, err := run.plan(ctx, documentCtx, tx, ledger, preparation)
	if err != nil || discovery != nil {
		return core.StatusChangeAnswer{}, discovery, err
	}
	if planned.noOp {
		return core.StatusChangeAnswer{Issue: planned.plan.Named, Changed: []core.StatusChangeEntry{}}, nil, nil
	}
	if run.change.DryRun {
		return planned.plan.DryRunAnswer(), nil, nil
	}
	answer, err := run.apply(ctx, documentCtx, tx, ledger, planned)
	if err != nil {
		return core.StatusChangeAnswer{}, nil, err
	}
	run.publish(ctx, planned)
	return answer, nil, nil
}

func (run *issueStateRun) plan(
	ctx, documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, preparation *issueStatePreparation,
) (*issueStatePlan, *requestkit.IssueStateDiscovery, error) {
	s, change := run.server, run.change
	read, err := issuekit.ReadStatusChange(ctx, tx, run.key, change)
	if err != nil {
		return nil, nil, requestkit.IssueStateReadError(run.key, err)
	}
	provenSessions, err := run.readProvenSessions(ctx, tx, preparation, read.Steps(change))
	if err != nil {
		return nil, nil, err
	}
	trees, read, err := run.lockDependencies(ctx, tx, preparation, read)
	if err != nil {
		return nil, nil, err
	}
	held, _, err := issueStateLockKeys(ctx, tx, read.Steps(change))
	if err != nil {
		return nil, nil, err
	}
	if err := LockIssueWriteOwners(ctx, tx, held); err != nil {
		return nil, nil, err
	}
	again, err := issuekit.ReadStatusChange(ctx, tx, run.key, change)
	if err != nil {
		return nil, nil, requestkit.IssueStateReadError(run.key, err)
	}
	write, err := run.dependencyTrees(ctx, tx, preparation, again)
	if err != nil {
		return nil, nil, err
	}
	missed, needed, err := trees.Missing(ctx, write)
	if err != nil {
		return nil, nil, err
	}
	if len(missed) != 0 {
		return nil, nil, &issueStateTreesMissedError{missed, needed}
	}
	keys, chains, err := issueStateLockKeys(ctx, tx, again.Steps(change))
	if err != nil {
		return nil, nil, err
	}
	for _, key := range keys {
		if _, found := slices.BinarySearch(held, key); !found {
			return nil, nil, issuekit.ErrIssueStatePlanMoved
		}
	}
	named, err := (&Server{Server: s}).LoadStatusChangeIssue(ctx, tx, run.key, change, run.writer, nil)
	if err != nil {
		return nil, nil, err
	}
	steps, writes, err := VisibleStatusChangeSteps(ctx, tx, run.writer, again, again.Steps(change))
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
		Chains: chains, Owners: held,
		Named: run.key, Reason: run.reason,
		Trees: trees, ProvenSessions: provenSessions,
	}
	planned := &issueStatePlan{
		plan: plan, joined: joined, checks: preparation.checks,
		displays: make(map[string][]string), sweeps: []core.IssueStateSweep{},
	}
	discovery := &requestkit.IssueStateDiscovery{Projections: make(map[string]*checkkit.IssueStateVerification)}
	for _, step := range steps {
		if !step.ChangesStatus() || *step.StatusAfter != "done" {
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

func issueStateLockKeys(ctx context.Context, tx pgx.Tx, steps []core.StatusChangeStep) ([]string, map[string][]string, error) {
	keys := IssueWriteLocks(steps)
	chains := make(map[string][]string, len(steps))
	var blockers []string
	for _, step := range steps {
		chain, err := refs.IssueAncestors(ctx, tx, step.Key)
		if err != nil {
			return nil, nil, err
		}
		chains[step.Key] = chain
		keys = append(keys, chain...)
		if step.Reparent {
			below, err := refs.IssueInheritingDescendantRows(ctx, tx, step.Key)
			if err != nil {
				return nil, nil, err
			}
			for _, descendant := range below {
				keys = append(keys, descendant.Key)
			}
		}
		if step.StatusAfter == nil {
			continue
		}
		if issuekit.ParkPlansStop(step.StatusBefore, *step.StatusAfter) {
			stopped, err := issuekit.StopFanoutRecipients(ctx, tx, step.Key)
			if err != nil {
				return nil, nil, err
			}
			keys = append(keys, stopped...)
		}
		if step.StatusBefore == "done" {
			blockers = append(blockers, step.Key)
			blockers = append(blockers, chain...)
		} else if *step.StatusAfter == "done" {
			blockers = append(blockers, step.Key)
		}
	}
	waiting, err := issuekit.IssuesWaitingOn(ctx, tx, blockers)
	if err != nil {
		return nil, nil, err
	}
	keys = append(keys, waiting...)
	slices.Sort(keys)
	return slices.Compact(keys), chains, nil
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
	ranks, err := issuekit.Of(s).LockRankOrders(ctx, tx, planned.joined.RankSeeds, run.writer.Actor)
	if err != nil {
		return core.StatusChangeAnswer{}, err
	}
	if run.reason != nil {
		var people []string
		input := core.CreateMessageInput{Body: *run.reason, MentionPeople: &people}
		var err error
		planned.message, err = conversationkit.Of(s).PrepareStoredMessage(documentCtx, tx, run.change.Status, "", &run.key, input, "", false, run.writer.Actor)
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
	}
	if body := adapter.NamedComment(); body != "" {
		var err error
		planned.summary, err = conversationkit.Of(s).PrepareIssueComment(documentCtx, tx, core.IssueOwner(run.key), core.ParentStatusRuleActor, body)
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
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
		if written.Closed {
			planned.sweeps = append(planned.sweeps, core.IssueStateSweep{
				Issue: written.Issue.Key, Withdrawn: issuekit.AskIDs(written.Withdrawn), Actor: run.writer.Actor,
			})
		}
	}
	eligibility, err := events.IssueEligibilityNotices(ctx, tx, planned.joined.Unblocked, issuekit.IssueEligibilityActor)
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
	if planned.summary != nil {
		event, body, err := conversationkit.Of(s).QueuePreparedIssueComment(documentCtx, tx, ledger, planned.summary)
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
		planned.appended = append(planned.appended, event)
		planned.displays[run.key] = append(planned.displays[run.key], body)
	}
	if planned.message != nil {
		if err := ledger.Queue(planned.message.Queue); err != nil {
			return core.StatusChangeAnswer{}, err
		}
	}
	if err := issuekit.Of(s).QueueRankOrderChanges(ctx, tx, ledger, run.writer.Actor, ranks, &planned.appended); err != nil {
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
		return core.QueueRequestKeyRecovery(ctx, b, core.IssueStateRecovery{
			Finished: true, Answer: planned.answer, Sweeps: planned.sweeps,
		})
	}); err != nil {
		return core.StatusChangeAnswer{}, err
	}
	if err := ledger.CommitReading(ctx, issuekit.Of(s).GoingIssueCommit(ctx, "field", planned.plan.Named, run.key, http.StatusOK)); err != nil {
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

func (run *issueStateRun) publish(ctx context.Context, planned *issueStatePlan) {
	s := run.server
	s.Publish(ctx, core.AppendedEvents(planned.appended...)...)
	if planned.message != nil {
		s.Publish(ctx, planned.message.Event)
		if payload, ok := planned.message.Event.Payload.(model.MessageEventPayload); ok && payload.BodyTruncated {
			conversationkit.Of(s).StoreBodyDisplayTrees(ctx, planned.message.Message.ID, planned.message.Message.Body)
		}
	}
	for key, bodies := range planned.displays {
		conversationkit.Of(s).StoreBodyDisplayTrees(ctx, key, bodies...)
	}
	for _, sweep := range planned.sweeps {
		withdrawn := make([]asks.Ask, 0, len(sweep.Withdrawn))
		for _, id := range sweep.Withdrawn {
			withdrawn = append(withdrawn, asks.Ask{ID: id})
		}
		issuekit.Of(s).SweepClosedIssueAsks(run.outliving, sweep.Issue, withdrawn, sweep.Actor)
	}
}
