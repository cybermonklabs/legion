package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	issueStateSettleAttempts   = 3
	issueStateSettleBudget     = 3 * time.Second
	issueStateSettleRetryPause = 20 * time.Millisecond
)

func (s *server) putIssueStateV2(w http.ResponseWriter, r *http.Request) {
	input, ok := v2BodyArm(r).(issues.StateInput)
	if !ok {
		s.writeHandlerError(w, r, errorf(apicode.StateInvalid, "state must be one of %s", strings.Join(model.IssueStatuses, ", ")))
		return
	}
	writer, err := s.requestWriter(r, issueStateActor(input.Actor))
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	change, reason, err := parseIssueState(input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	run := &issueStateRun{
		server: s, key: r.PathValue("key"), change: change, reason: reason, writer: writer,
		callerName:  statusChangeCallerName(writer.actor),
		outliving:   outlivingTheClient(r),
		adviceRoute: routeName(r.Context()),
	}
	answer, err := run.write(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeStatusChangeAnswer(w, r, answer)
}

func issueStateActor(sent *issues.Actor) *model.Actor {
	if sent == nil {
		return nil
	}
	actor := model.Actor{Kind: sent.Kind, ID: sent.ID, Owner: sent.Owner, Service: sent.Service, Project: sent.Project, Proven: sent.Proven}
	if sent.Origin != nil {
		actor.Origin = &model.ActorOrigin{
			Host: sent.Origin.Host, Machine: sent.Origin.Machine, Cwd: sent.Origin.Cwd,
			Tmux: sent.Origin.Tmux, Pane: sent.Origin.Pane, SessionTitle: sent.Origin.SessionTitle,
		}
	}
	if sent.Act != nil {
		actor.Act = &model.ActorAct{
			Session: sent.Act.Session, SessionProven: sent.Act.SessionProven, TokenID: sent.Act.TokenID,
			TokenName: sent.Act.TokenName, Scopes: sent.Act.Scopes, Agent: sent.Act.Agent, Run: sent.Act.Run,
		}
	}
	return &actor
}

func parseIssueState(input issues.StateInput) (statusChange, *string, error) {
	change, err := parseStatusChange(statusChangeInput{
		Status: input.State, IncludeChildren: input.IncludeChildren, UnlinkChildren: input.UnlinkChildren,
		IncludeParent: input.IncludeParent, DryRun: input.DryRun, ExpectedSeq: input.ExpectedSeq,
	})
	if err != nil {
		return statusChange{}, nil, err
	}
	if input.Reason == nil {
		return change, nil, nil
	}
	note := createMessageInput{Body: *input.Reason}
	if _, err := validateCreateMessage(&note); err != nil {
		return statusChange{}, nil, err
	}
	if length := text.Units16(note.Body); length > contracts.DispatchEventBodyMax {
		return statusChange{}, nil, capExceededError("reason", length, contracts.DispatchEventBodyMax)
	}
	return change, &note.Body, nil
}

type issueStateRun struct {
	server      *server
	key         string
	change      statusChange
	reason      *string
	writer      issueWriter
	callerName  string
	outliving   context.Context
	adviceRoute string
}

type issueStateCheck struct {
	read       *closeCheckRead
	projection *issueStateVerification
}

type issueStatePreparation struct {
	reading  bool
	deferred []docs.CloseSnapshot
	failures map[string]int
	deadline map[string]time.Time
	issue    string
	checks   map[string]issueStateCheck
}

type issueStateDiscovery struct {
	projections map[string]*issueStateVerification
	keys        []string
}

func (run *issueStateRun) write(ctx context.Context) (statusChangeAnswer, error) {
	preparation := &issueStatePreparation{
		reading:  run.change.status == "done",
		failures: make(map[string]int), deadline: make(map[string]time.Time), checks: make(map[string]issueStateCheck),
	}
	contentions, checkAttempts := 0, 0
	for {
		answer, discovery, err := run.attempt(ctx, preparation)
		if err == nil && discovery == nil {
			return answer, nil
		}
		var failed *docs.ClosePreparationError
		switch {
		case errors.As(err, &failed):
			document := failed.Snapshot.DocumentID()
			preparation.failures[document]++
			if preparation.failures[document] >= issueStateSettleAttempts || !run.server.clock().Now().Before(preparation.deadline[preparation.issue]) {
				preparation.deferred = append(preparation.deferred, failed.Snapshot)
			} else if err := run.server.clock().Sleep(ctx, min(issueStateSettleRetryPause, preparation.deadline[preparation.issue].Sub(run.server.clock().Now()))); err != nil {
				return statusChangeAnswer{}, err
			}
			continue
		case errors.Is(err, errIssueStatePlanMoved):
			contentions++
			if contentions >= parentLockAttempts {
				return statusChangeAnswer{}, errorf(apicode.ParentContended,
					"the issues that the state write of %s changes moved while it waited to lock them; read the issue and retry", run.key)
			}
			continue
		case errors.Is(err, errStaleCloseChecks):
			preparation.checks, preparation.reading = make(map[string]issueStateCheck), true
		case err != nil && preparation.reading:
			preparation.reading = false
		case err != nil:
			return statusChangeAnswer{}, err
		}
		if discovery == nil {
			continue
		}
		checkAttempts++
		if checkAttempts > closeCheckAttempts {
			return statusChangeAnswer{}, closeCheckInputsChanged(run.key)
		}
		for _, key := range discovery.keys {
			projection := discovery.projections[key]
			read, err := run.server.readProjectedCloseChecks(ctx, key, nil, run.change.dryRun, projection)
			if err != nil {
				return statusChangeAnswer{}, err
			}
			preparation.checks[key] = issueStateCheck{read: read, projection: projection}
		}
		preparation.reading = false
	}
}

var errIssueStatePlanMoved = errors.New("the atomic issue-state plan needs different locks")

type issueStatePlan struct {
	plan     statusChangePlan
	joined   *issueWriteTransaction
	noOp     bool
	message  *storedMessagePlan
	summary  *preparedIssueComment
	results  []issueWriteResult
	checks   map[string]issueStateCheck
	appended []*model.Event
	displays map[string][]string
	answer   statusChangeAnswer
	sweeps   []issueStateSweep
}

func (run *issueStateRun) attempt(
	ctx context.Context, preparation *issueStatePreparation,
) (statusChangeAnswer, *issueStateDiscovery, error) {
	s := run.server
	pool, err := s.readyPool()
	if err != nil {
		return statusChangeAnswer{}, nil, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return statusChangeAnswer{}, nil, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	planned, discovery, err := run.plan(ctx, documentCtx, tx, ledger, preparation)
	if err != nil || discovery != nil {
		return statusChangeAnswer{}, discovery, err
	}
	if planned.noOp {
		return statusChangeAnswer{Issue: planned.plan.named, Changed: []statusChangeEntry{}}, nil, nil
	}
	if run.change.dryRun {
		return planned.plan.dryRunAnswer(), nil, nil
	}
	answer, err := run.apply(ctx, documentCtx, tx, ledger, planned)
	if err != nil {
		return statusChangeAnswer{}, nil, err
	}
	run.publish(ctx, planned)
	return answer, nil, nil
}

func (run *issueStateRun) plan(
	ctx, documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, preparation *issueStatePreparation,
) (*issueStatePlan, *issueStateDiscovery, error) {
	s, change := run.server, run.change
	read, err := readStatusChange(ctx, tx, run.key, change)
	if err != nil {
		return nil, nil, issueStateReadError(run.key, err)
	}
	provenSessions, err := run.readProvenSessions(ctx, tx, preparation, read.steps(change))
	if err != nil {
		return nil, nil, err
	}
	dependencies, err := run.lockDependencies(ctx, tx, preparation, read.steps(change))
	if err != nil {
		return nil, nil, err
	}
	if len(dependencies) != 0 {
		if read, err = readStatusChange(ctx, tx, run.key, change); err != nil {
			return nil, nil, issueStateReadError(run.key, err)
		}
	}
	held, _, err := issueStateLockKeys(ctx, tx, read.steps(change))
	if err != nil {
		return nil, nil, err
	}
	if err := lockIssueWriteOwners(ctx, tx, held); err != nil {
		return nil, nil, err
	}
	again, err := readStatusChange(ctx, tx, run.key, change)
	if err != nil {
		return nil, nil, issueStateReadError(run.key, err)
	}
	keys, chains, err := issueStateLockKeys(ctx, tx, again.steps(change))
	if err != nil {
		return nil, nil, err
	}
	for _, key := range keys {
		if _, found := slices.BinarySearch(held, key); !found {
			return nil, nil, errIssueStatePlanMoved
		}
	}
	needed, err := run.dependencyProjects(ctx, tx, preparation, again.steps(change))
	if err != nil {
		return nil, nil, err
	}
	for _, project := range needed {
		if _, locked := slices.BinarySearch(dependencies, project); !locked {
			return nil, nil, errIssueStatePlanMoved
		}
	}
	named, err := s.loadIssue(ctx, tx, run.key)
	if err != nil {
		return nil, nil, err
	}
	if run.writer.callerProject != "" {
		project, private, err := issueProject(ctx, tx, run.key)
		if err != nil {
			return nil, nil, err
		}
		if project == "" || !access.CredentialCovers(listedCredential(ctx, run.writer.callerProject), project, private) {
			return nil, nil, outsideProjectScopeError(run.writer.callerProject)
		}
	}
	if change.expectedSeq != nil && *change.expectedSeq != int64(named.LastSeq) {
		return nil, nil, errIssueChanged()
	}
	steps, writes, err := visibleStatusChangeSteps(ctx, tx, run.writer, again, again.steps(change))
	if err != nil {
		return nil, nil, err
	}
	if provenSessions != nil {
		for _, step := range steps {
			if _, read := provenSessions[step.project]; !read {
				return nil, nil, errIssueStatePlanMoved
			}
		}
	}
	if named.Status == change.status && !slices.ContainsFunc(steps, func(step statusChangeStep) bool {
		return step.key != run.key && (step.changesParent() || step.changesStatus())
	}) {
		setter, err := latestIssueStatusSetter(ctx, tx, run.key)
		if err != nil {
			return nil, nil, err
		}
		if setter != nil && setter.SameAs(run.writer.actor) {
			return &issueStatePlan{plan: statusChangePlan{named: named}, noOp: true}, nil, nil
		}
	}
	if named.ClosedAt != nil && change.status == "done" {
		return nil, nil, errorf(apicode.IssueClosed, "issue is closed")
	}
	plan, err := s.judgeStatusChangePlan(ctx, tx, named, change, run.writer, steps, writes, nil)
	if err != nil {
		return nil, nil, err
	}
	if plan.conflict != nil {
		return nil, nil, plan.conflict
	}
	joined := &issueWriteTransaction{
		plan: writes, chains: chains, owners: held,
		projected: make(map[string][]model.Ask), named: run.key, reason: run.reason,
		dependencies: dependencies, provenSessions: provenSessions,
	}
	planned := &issueStatePlan{
		plan: plan, joined: joined, checks: preparation.checks,
		displays: make(map[string][]string), sweeps: []issueStateSweep{},
	}
	discovery := &issueStateDiscovery{projections: make(map[string]*issueStateVerification)}
	for _, step := range steps {
		if !step.changesStatus() || *step.statusAfter != "done" {
			continue
		}
		var projection *issueStateVerification
		if !change.dryRun {
			preparation.issue = step.key
			if _, set := preparation.deadline[step.key]; !set {
				preparation.deadline[step.key] = s.clock().Now().Add(issueStateSettleBudget)
			}
			projected, err := s.deps.Docs.PrepareIssueClose(documentCtx, step.key, preparation.deferred)
			if err != nil {
				return nil, nil, err
			}
			joined.projected[step.key] = projected
			projection, err = s.preparedIssueVerification(ctx, tx, ledger, step.key)
			if err != nil {
				return nil, nil, err
			}
		}
		checked, held := preparation.checks[step.key]
		if !held || !sameIssueStateVerification(checked.projection, projection) {
			discovery.projections[step.key] = projection
			discovery.keys = append(discovery.keys, step.key)
		}
	}
	if len(discovery.projections) != 0 {
		return nil, discovery, nil
	}
	if change.dryRun {
		for _, step := range steps {
			if checked, held := preparation.checks[step.key]; held {
				if _, err := s.confirmCloseCheckRead(ctx, tx, step.key, checked.read); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	return planned, nil, nil
}

func issueStateReadError(key string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.IssueNotFound, "no issue %s", key)
	}
	return err
}

func (run *issueStateRun) dependencyProjects(
	ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation, steps []statusChangeStep,
) ([]string, error) {
	if run.change.dryRun || preparation.reading {
		return nil, nil
	}
	keys := make([]string, len(steps))
	for i, step := range steps {
		keys[i] = step.key
	}
	rows, err := readIssueWriteRows(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	var projects []string
	for _, step := range steps {
		row, found := rows[step.key]
		if !found {
			continue
		}
		open := row.status != "done" && !row.closed
		if step.reparent || step.statusAfter != nil && statusWriteLocksDependencies(row.status, open, *step.statusAfter) {
			projects = append(projects, row.project)
		}
	}
	slices.Sort(projects)
	return slices.Compact(projects), nil
}

func (run *issueStateRun) readProvenSessions(
	ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation, steps []statusChangeStep,
) (map[string]bool, error) {
	if run.change.dryRun || preparation.reading {
		return nil, nil
	}
	keys := make([]string, len(steps))
	for i, step := range steps {
		keys[i] = step.key
	}
	rows, err := readIssueWriteRows(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	projects := make([]string, 0, len(rows))
	for _, row := range rows {
		projects = append(projects, row.project)
	}
	slices.Sort(projects)
	settings := make(map[string]bool, 1)
	for _, project := range slices.Compact(projects) {
		if settings[project], err = readProvenSessionsShared(ctx, tx, project); err != nil {
			return nil, err
		}
	}
	return settings, nil
}

func (run *issueStateRun) lockDependencies(
	ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation, steps []statusChangeStep,
) ([]string, error) {
	projects, err := run.dependencyProjects(ctx, tx, preparation, steps)
	if err != nil || len(projects) == 0 {
		return nil, err
	}
	ordered, err := docs.ProjectsInLockOrder(ctx, tx, projects)
	if err != nil {
		return nil, err
	}
	for _, project := range ordered {
		if err := lockProjectIssueDependencies(ctx, tx, project); err != nil {
			return nil, err
		}
	}
	if err := lockDeploymentIssueDependencies(ctx, tx); err != nil {
		return nil, err
	}
	return projects, nil
}

func issueStateLockKeys(ctx context.Context, tx pgx.Tx, steps []statusChangeStep) ([]string, map[string][]string, error) {
	keys := issueWriteLocks(steps)
	chains := make(map[string][]string, len(steps))
	var blockers []string
	for _, step := range steps {
		chain, err := refs.IssueAncestors(ctx, tx, step.key)
		if err != nil {
			return nil, nil, err
		}
		chains[step.key] = chain
		keys = append(keys, chain...)
		if step.reparent {
			below, err := refs.IssueInheritingDescendantRows(ctx, tx, step.key)
			if err != nil {
				return nil, nil, err
			}
			for _, descendant := range below {
				keys = append(keys, descendant.Key)
			}
		}
		if step.statusAfter == nil {
			continue
		}
		if parkPlansStop(step.statusBefore, *step.statusAfter) {
			stopped, err := stopFanoutRecipients(ctx, tx, step.key)
			if err != nil {
				return nil, nil, err
			}
			keys = append(keys, stopped...)
		}
		if step.statusBefore == "done" {
			blockers = append(blockers, step.key)
			blockers = append(blockers, chain...)
		} else if *step.statusAfter == "done" {
			blockers = append(blockers, step.key)
		}
	}
	waiting, err := issuesWaitingOn(ctx, tx, blockers)
	if err != nil {
		return nil, nil, err
	}
	keys = append(keys, waiting...)
	slices.Sort(keys)
	return slices.Compact(keys), chains, nil
}

func latestIssueStatusSetter(ctx context.Context, tx pgx.Tx, key string) (*model.Actor, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `
		select actor from events where issue_key = $1
		and (type in ('issue.created', 'issue.closed') or (type = 'issue.updated' and payload->'changed' ? 'status'))
		order by seq desc limit 1
	`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		return nil, err
	}
	return &actor, nil
}

func (s *server) preparedIssueVerification(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, key string) (*issueStateVerification, error) {
	artifact, held, err := s.verificationDocument(ctx, tx, key, "")
	if err != nil || !held {
		return nil, err
	}
	markdown, version, prepared := ledger.PreparedDocumentMarkdown(artifact.ID)
	if !prepared {
		return nil, nil
	}
	projection := &issueStateVerification{artifact: artifact.ID, markdown: markdown, version: version}
	if review, queued := ledger.PendingReview(artifact.ID); queued && review.State == "approved" {
		projection.approved = review.Version
	}
	return projection, nil
}

func sameIssueStateVerification(left, right *issueStateVerification) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}

func (run *issueStateRun) apply(
	ctx, documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, planned *issueStatePlan,
) (statusChangeAnswer, error) {
	s := run.server
	var applies []preparedIssueWrite
	opened := openedIssueWrite{tx: tx, ledger: ledger, documentCtx: documentCtx}
	adapter := &statusChangeRun{
		server: s, key: run.key, writer: run.writer, change: run.change, callerName: run.callerName,
		outliving: run.outliving, adviceRoute: run.adviceRoute, closeReads: make(map[string]*closeCheckRead),
	}
	for _, step := range planned.plan.steps {
		adapter.closeReads[step.key] = planned.checks[step.key].read
		call := adapter.call(step, nil, nil)
		read, err := s.readIssueWrite(ctx, call)
		if err != nil {
			return statusChangeAnswer{}, err
		}
		_, err = s.prepareIssueWrite(ctx, call, read, opened, planned.joined, func(apply preparedIssueWrite) (issueWriteResult, error) {
			applies = append(applies, apply)
			return issueWriteResult{}, nil
		})
		if err != nil {
			return statusChangeAnswer{}, err
		}
		if step.option != "" {
			move := statusChangeMove{Key: step.key, Option: step.option}
			if step.statusAfter != nil {
				move.From, move.To = step.statusBefore, *step.statusAfter
			}
			adapter.moved = append(adapter.moved, move)
		}
	}
	ranks, err := s.lockRankOrders(ctx, tx, planned.joined.rankSeeds, run.writer.actor)
	if err != nil {
		return statusChangeAnswer{}, err
	}
	if run.reason != nil {
		var people []string
		input := createMessageInput{Body: *run.reason, mentionPeople: &people}
		var err error
		planned.message, err = s.prepareStoredMessage(documentCtx, tx, run.change.status, "", &run.key, input, "", false, run.writer.actor)
		if err != nil {
			return statusChangeAnswer{}, err
		}
	}
	if body := adapter.namedComment(); body != "" {
		var err error
		planned.summary, err = s.prepareIssueComment(documentCtx, tx, issueOwner(run.key), parentStatusRuleActor, body)
		if err != nil {
			return statusChangeAnswer{}, err
		}
	}
	for _, apply := range applies {
		written, err := apply()
		if err != nil {
			return statusChangeAnswer{}, err
		}
		if !written.wrote {
			continue
		}
		planned.results = append(planned.results, written)
		planned.appended = append(planned.appended, written.appended...)
		for key, body := range written.displays {
			planned.displays[key] = append(planned.displays[key], body)
		}
		if written.closed {
			planned.sweeps = append(planned.sweeps, issueStateSweep{
				Issue: written.issue.Key, Withdrawn: askIDs(written.withdrawn), Actor: run.writer.actor,
			})
		}
	}
	eligibility, err := events.IssueEligibilityNotices(ctx, tx, planned.joined.unblocked, issueEligibilityActor)
	if err != nil {
		return statusChangeAnswer{}, err
	}
	for _, notice := range eligibility {
		if !planned.joined.holdsOwner(*notice.IssueKey) {
			return statusChangeAnswer{}, errIssueStatePlanMoved
		}
		event, err := s.queueEvent(ledger, notice)
		if err != nil {
			return statusChangeAnswer{}, err
		}
		planned.appended = append(planned.appended, event)
	}
	if planned.summary != nil {
		event, body, err := s.queuePreparedIssueComment(documentCtx, tx, ledger, planned.summary)
		if err != nil {
			return statusChangeAnswer{}, err
		}
		planned.appended = append(planned.appended, event)
		planned.displays[run.key] = append(planned.displays[run.key], body)
	}
	if planned.message != nil {
		if err := ledger.Queue(planned.message.queue); err != nil {
			return statusChangeAnswer{}, err
		}
	}
	if err := s.queueRankOrderChanges(ctx, tx, ledger, run.writer.actor, ranks, &planned.appended); err != nil {
		return statusChangeAnswer{}, err
	}
	planned.answer = statusChangeAnswer{Issue: planned.plan.named, Changed: []statusChangeEntry{}}
	for _, written := range planned.results {
		planned.answer.Changed = append(planned.answer.Changed, answeredStatusChangeEntry(written.issue, written.previousLastSeq))
		planned.answer.Changed = written.reopenedAbove.appendEntries(ctx, planned.answer.Changed, run.writer.callerProject, nil)
		if written.issue.Key == run.key {
			planned.answer.Issue = written.issue
		}
	}
	if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
		return run.queueFinalIssueState(ctx, b, &planned.answer)
	}); err != nil {
		return statusChangeAnswer{}, err
	}
	if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
		return queueRequestKeyRecovery(ctx, b, issueStateRecovery{
			Finished: true, Answer: planned.answer, Sweeps: planned.sweeps,
		})
	}); err != nil {
		return statusChangeAnswer{}, err
	}
	if err := ledger.CommitReading(ctx, s.goingIssueCommit(ctx, "field", planned.plan.named, run.key, http.StatusOK)); err != nil {
		return statusChangeAnswer{}, err
	}
	return planned.answer, nil
}

func (run *issueStateRun) queueFinalIssueState(ctx context.Context, b *store.WriteBatch, answer *statusChangeAnswer) error {
	issues := make(map[string][]*model.Issue)
	issues[answer.Issue.Key] = append(issues[answer.Issue.Key], &answer.Issue)
	for index := range answer.Changed {
		entry := &answer.Changed[index]
		if entry.Issue != nil {
			issues[entry.Key] = append(issues[entry.Key], entry.Issue)
		}
	}
	keys := slices.Sorted(maps.Keys(issues))
	form := issueRowFormAt(ctx, true)
	for _, key := range keys {
		targets := issues[key]
		b.Queue("read final atomic issue state", issueRowStatements[form], key).QueryRow(func(row pgx.Row) error {
			final, _, err := form.scan(row)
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
	s.publish(ctx, appendedEvents(planned.appended...)...)
	if planned.message != nil {
		s.publish(ctx, planned.message.event)
		if payload, ok := planned.message.event.Payload.(model.MessageEventPayload); ok && payload.BodyTruncated {
			s.storeBodyDisplayTrees(ctx, planned.message.message.ID, planned.message.message.Body)
		}
	}
	for key, bodies := range planned.displays {
		s.storeBodyDisplayTrees(ctx, key, bodies...)
	}
	for _, sweep := range planned.sweeps {
		withdrawn := make([]model.Ask, 0, len(sweep.Withdrawn))
		for _, id := range sweep.Withdrawn {
			withdrawn = append(withdrawn, model.Ask{ID: id})
		}
		s.sweepClosedIssueAsks(run.outliving, sweep.Issue, withdrawn, sweep.Actor)
	}
}
