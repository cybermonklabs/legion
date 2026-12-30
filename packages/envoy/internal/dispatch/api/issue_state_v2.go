package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	issueStateSettleAttempts   = 3
	issueStateSettleBudget     = 3 * time.Second
	issueStateSettleRetryPause = 20 * time.Millisecond
)

func issueStateArms() map[string]reflect.Type {
	arms := make(map[string]reflect.Type, len(model.IssueStatuses))
	for _, status := range model.IssueStatuses {
		arms[status] = reflect.TypeFor[issues.StateInput]()
	}
	return arms
}

func (s *server) putIssueStateV2(w http.ResponseWriter, r *http.Request) {
	input, ok := core.V2BodyArm(r).(issues.StateInput)
	if !ok {
		s.WriteHandlerError(w, r, core.Errorf(apicode.StateInvalid, "state must be one of %s", strings.Join(model.IssueStatuses, ", ")))
		return
	}
	writer, err := s.RequestWriter(r, issueStateActor(input.Actor))
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	change, reason, err := parseIssueState(input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	run := &issueStateRun{
		server: s, key: r.PathValue("key"), change: change, reason: reason, writer: writer,
		callerName:  statusChangeCallerName(writer.Actor),
		outliving:   core.OutlivingTheClient(r),
		adviceRoute: core.RouteName(r.Context()),
	}
	answer, err := run.write(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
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

func parseIssueState(input issues.StateInput) (core.StatusChange, *string, error) {
	change, err := core.ParseStatusChange(core.StatusChangeInput{
		Status: input.State, IncludeChildren: input.IncludeChildren, UnlinkChildren: input.UnlinkChildren,
		IncludeParent: input.IncludeParent, DryRun: input.DryRun, ExpectedSeq: input.ExpectedSeq,
	})
	if err != nil {
		return core.StatusChange{}, nil, err
	}
	if input.Reason == nil {
		return change, nil, nil
	}
	note := core.CreateMessageInput{Body: *input.Reason}
	if _, err := core.ValidateCreateMessage(&note); err != nil {
		return core.StatusChange{}, nil, err
	}
	if length := text.Units16(note.Body); length > contracts.DispatchEventBodyMax {
		return core.StatusChange{}, nil, apiform.CapExceeded("reason", length, contracts.DispatchEventBodyMax)
	}
	return change, &note.Body, nil
}

type issueStateRun struct {
	server      *server
	key         string
	change      core.StatusChange
	reason      *string
	writer      core.IssueWriter
	callerName  string
	outliving   context.Context
	adviceRoute string
}

type issueStateCheck struct {
	read       *core.CloseCheckRead
	projection *core.IssueStateVerification
}

type issueStatePreparation struct {
	reading  bool
	deferred []docs.CloseSnapshot
	failures map[string]int
	deadline map[string]time.Time
	issue    string
	checks   map[string]issueStateCheck
}

func (preparation *issueStatePreparation) lockDeploys(ctx context.Context, tx pgx.Tx) error {
	reads := make([]*core.CloseCheckRead, 0, len(preparation.checks))
	for _, check := range preparation.checks {
		reads = append(reads, check.read)
	}
	return core.LockCloseReads(ctx, tx, reads...)
}

type issueStateDiscovery struct {
	projections map[string]*core.IssueStateVerification
	keys        []string
}

func (run *issueStateRun) write(ctx context.Context) (core.StatusChangeAnswer, error) {
	preparation := &issueStatePreparation{
		reading:  run.change.Status == "done",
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
			if preparation.failures[document] >= issueStateSettleAttempts || !run.server.Clock().Now().Before(preparation.deadline[preparation.issue]) {
				preparation.deferred = append(preparation.deferred, failed.Snapshot)
			} else if err := run.server.Clock().Sleep(ctx, min(issueStateSettleRetryPause, preparation.deadline[preparation.issue].Sub(run.server.Clock().Now()))); err != nil {
				return core.StatusChangeAnswer{}, err
			}
			if err := run.server.Deps.Docs.AwaitRoomCleared(ctx, document); err != nil {
				return core.StatusChangeAnswer{}, err
			}
			continue
		case errors.Is(err, core.ErrIssueStatePlanMoved):
			contentions++
			if contentions >= core.ParentLockAttempts {
				return core.StatusChangeAnswer{}, core.Errorf(apicode.ParentContended,
					"the issues that the state write of %s changes moved while it waited to lock them; read the issue and retry", run.key)
			}
			continue
		case errors.Is(err, core.ErrStaleCloseChecks):
			preparation.checks, preparation.reading = make(map[string]issueStateCheck), true
		case err != nil && preparation.reading:
			preparation.reading = false
		case err != nil:
			return core.StatusChangeAnswer{}, err
		}
		if discovery == nil {
			continue
		}
		checkAttempts++
		if checkAttempts > core.CloseCheckAttempts {
			return core.StatusChangeAnswer{}, core.CloseCheckInputsChanged(run.key)
		}
		for _, key := range discovery.keys {
			projection := discovery.projections[key]
			read, err := run.server.ReadProjectedCloseChecks(ctx, key, nil, run.change.DryRun, projection)
			if err != nil {
				return core.StatusChangeAnswer{}, err
			}
			preparation.checks[key] = issueStateCheck{read: read, projection: projection}
		}
		preparation.reading = false
	}
}

type issueStatePlan struct {
	plan     statusChangePlan
	joined   *core.IssueWriteTransaction
	noOp     bool
	message  *core.StoredMessagePlan
	summary  *core.PreparedIssueComment
	results  []core.IssueWriteResult
	checks   map[string]issueStateCheck
	appended []*model.Event
	displays map[string][]string
	answer   core.StatusChangeAnswer
	sweeps   []core.IssueStateSweep
}

func (run *issueStateRun) attempt(
	ctx context.Context, preparation *issueStatePreparation,
) (core.StatusChangeAnswer, *issueStateDiscovery, error) {
	s := run.server
	pool, err := s.ReadyPool()
	if err != nil {
		return core.StatusChangeAnswer{}, nil, err
	}
	var opening issueStateOpening
	tx, err := pool.BeginInTurnAt(ctx, pgx.ReadCommitted, func(ctx context.Context, tx pgx.Tx) (err error) {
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
		return core.StatusChangeAnswer{Issue: planned.plan.named, Changed: []core.StatusChangeEntry{}}, nil, nil
	}
	if run.change.DryRun {
		return planned.plan.dryRunAnswer(), nil, nil
	}
	answer, err := run.apply(ctx, documentCtx, tx, ledger, planned)
	if err != nil {
		return core.StatusChangeAnswer{}, nil, err
	}
	run.publish(ctx, planned)
	return answer, nil, nil
}

type issueStateOpening struct {
	read                       core.StatusChangeRead
	owners                     []string
	chains                     map[string][]string
	provenSessions             map[string]bool
	dependencies, rankProjects []string
}

func (run *issueStateRun) open(ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation) (opening issueStateOpening, err error) {
	change := run.change
	if !change.DryRun {
		if err := preparation.lockDeploys(ctx, tx); err != nil {
			return opening, err
		}
	}
	read, err := core.ReadStatusChange(ctx, tx, run.key, change)
	if err != nil {
		return opening, issueStateReadError(run.key, err)
	}
	if opening.provenSessions, err = run.readProvenSessions(ctx, tx, preparation, read.Steps(change)); err != nil {
		return opening, err
	}
	if opening.dependencies, err = run.lockDependencies(ctx, tx, preparation, read.Steps(change)); err != nil {
		return opening, err
	}
	if len(opening.dependencies) != 0 {
		if read, err = core.ReadStatusChange(ctx, tx, run.key, change); err != nil {
			return opening, issueStateReadError(run.key, err)
		}
	}
	locks, err := readIssueStateLocks(ctx, tx, read.Steps(change))
	if err != nil {
		return opening, err
	}
	opening.owners = locks.owners
	if err := lockIssueWriteOwners(ctx, tx, opening.owners); err != nil {
		return opening, err
	}
	if opening.read, err = core.ReadStatusChange(ctx, tx, run.key, change); err != nil {
		return opening, issueStateReadError(run.key, err)
	}
	if locks, err = readIssueStateLocks(ctx, tx, opening.read.Steps(change)); err != nil {
		return opening, err
	}
	opening.chains = locks.chains
	for _, key := range locks.owners {
		if _, found := slices.BinarySearch(opening.owners, key); !found {
			return opening, core.ErrIssueStatePlanMoved
		}
	}
	needed, err := run.dependencyProjects(ctx, tx, preparation, opening.read.Steps(change))
	if err != nil {
		return opening, err
	}
	for _, project := range needed {
		if _, locked := slices.BinarySearch(opening.dependencies, project); !locked {
			return opening, core.ErrIssueStatePlanMoved
		}
	}
	if !change.DryRun && !preparation.reading {
		_, err := withIssueBlockers(ctx, tx, locks.rankSeeds)
		if err != nil {
			return opening, err
		}
		if opening.rankProjects, err = core.LockRankProjects(ctx, tx, locks.rankSeeds); err != nil {
			return opening, err
		}
	}
	return opening, nil
}

func withIssueBlockers(ctx context.Context, tx pgx.Tx, keys []string) ([]string, error) {
	var seeds []string
	if err := tx.QueryRow(ctx, `
		select array(
			select unnest($1::text[])
			union
			select target_key from issue_links where kind = 'blocked_by' and issue_key = any($1::text[])
		)
	`, keys).Scan(&seeds); err != nil {
		return nil, fmt.Errorf("read what the issues of a status change wait for: %w", err)
	}
	return seeds, nil
}

func (run *issueStateRun) plan(
	ctx, documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, preparation *issueStatePreparation, opening issueStateOpening,
) (*issueStatePlan, *issueStateDiscovery, error) {
	s, change, provenSessions := run.server, run.change, opening.provenSessions
	named, err := s.LoadIssue(ctx, tx, run.key)
	if err != nil {
		return nil, nil, err
	}
	if run.writer.CallerProject != "" {
		project, private, err := core.IssueProject(ctx, tx, run.key)
		if err != nil {
			return nil, nil, err
		}
		if project == "" || !access.CredentialCovers(core.ListedCredential(ctx, run.writer.CallerProject), project, private) {
			return nil, nil, core.OutsideProjectScopeError(run.writer.CallerProject)
		}
	}
	if change.ExpectedSeq != nil && *change.ExpectedSeq != int64(named.LastSeq) {
		return nil, nil, core.ErrIssueChanged()
	}
	steps, writes, err := visibleStatusChangeSteps(ctx, tx, run.writer, opening.read, opening.read.Steps(change))
	if err != nil {
		return nil, nil, err
	}
	if provenSessions != nil {
		for _, step := range steps {
			if _, read := provenSessions[step.Project]; !read {
				return nil, nil, core.ErrIssueStatePlanMoved
			}
		}
	}
	if named.Status == change.Status && !slices.ContainsFunc(steps, func(step core.StatusChangeStep) bool {
		return step.Key != run.key && (step.ChangesParent() || step.ChangesStatus())
	}) {
		setter, err := latestIssueStatusSetter(ctx, tx, run.key)
		if err != nil {
			return nil, nil, err
		}
		if setter != nil && setter.SameAs(run.writer.Actor) {
			return &issueStatePlan{plan: statusChangePlan{named: named}, noOp: true}, nil, nil
		}
	}
	if named.ClosedAt != nil && change.Status == "done" {
		return nil, nil, core.Errorf(apicode.IssueClosed, "issue is closed")
	}
	plan, err := s.judgeStatusChangePlan(ctx, tx, named, change, run.writer, steps, writes, nil)
	if err != nil {
		return nil, nil, err
	}
	if plan.conflict != nil {
		return nil, nil, plan.conflict
	}
	joined := &core.IssueWriteTransaction{
		Plan: writes, Chains: opening.chains, Owners: opening.owners,
		Named: run.key, Reason: run.reason,
		Dependencies: opening.dependencies, ProvenSessions: provenSessions, RankProjects: opening.rankProjects,
	}
	planned := &issueStatePlan{
		plan: plan, joined: joined, checks: preparation.checks,
		displays: make(map[string][]string), sweeps: []core.IssueStateSweep{},
	}
	discovery := &issueStateDiscovery{projections: make(map[string]*core.IssueStateVerification)}
	for _, step := range steps {
		if !step.ChangesStatus() || *step.StatusAfter != "done" {
			continue
		}
		var projection *core.IssueStateVerification
		if !change.DryRun {
			preparation.issue = step.Key
			if _, set := preparation.deadline[step.Key]; !set {
				preparation.deadline[step.Key] = s.Clock().Now().Add(issueStateSettleBudget)
			}
			if err := s.Deps.Docs.PrepareIssueClose(documentCtx, step.Key, preparation.deferred); err != nil {
				return nil, nil, err
			}
			projection, err = s.preparedIssueVerification(ctx, tx, ledger, step.Key)
			if err != nil {
				return nil, nil, err
			}
		}
		checked, held := preparation.checks[step.Key]
		if !held || !sameIssueStateVerification(checked.projection, projection) {
			discovery.projections[step.Key] = projection
			discovery.keys = append(discovery.keys, step.Key)
		}
	}
	if len(discovery.projections) != 0 {
		return nil, discovery, nil
	}
	if change.DryRun {
		for _, step := range steps {
			if checked, held := preparation.checks[step.Key]; held {
				if _, err := s.ConfirmCloseCheckRead(ctx, tx, step.Key, checked.read); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	return planned, nil, nil
}

func issueStateReadError(key string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Errorf(apicode.IssueNotFound, "no issue %s", key)
	}
	return err
}

func (run *issueStateRun) dependencyProjects(
	ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation, steps []core.StatusChangeStep,
) ([]string, error) {
	if run.change.DryRun || preparation.reading {
		return nil, nil
	}
	keys := make([]string, len(steps))
	for i, step := range steps {
		keys[i] = step.Key
	}
	rows, err := core.ReadIssueWriteRows(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	var projects []string
	for _, step := range steps {
		row, found := rows[step.Key]
		if !found {
			continue
		}
		open := row.Status != "done" && !row.Closed
		if step.Reparent || step.StatusAfter != nil && core.StatusWriteLocksDependencies(row.Status, open, *step.StatusAfter) {
			projects = append(projects, row.Project)
		}
	}
	slices.Sort(projects)
	return slices.Compact(projects), nil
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
	rows, err := core.ReadIssueWriteRows(ctx, tx, keys)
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
	ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation, steps []core.StatusChangeStep,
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
		if err := core.LockProjectIssueDependencies(ctx, tx, project); err != nil {
			return nil, err
		}
	}
	if err := core.LockDeploymentIssueDependencies(ctx, tx); err != nil {
		return nil, err
	}
	return projects, nil
}

type issueStateLocks struct {
	owners, rankSeeds []string
	chains            map[string][]string
}

func readIssueStateLocks(ctx context.Context, tx pgx.Tx, steps []core.StatusChangeStep) (issueStateLocks, error) {
	locks := issueStateLocks{owners: issueWriteLocks(steps), chains: make(map[string][]string, len(steps))}
	var blockers []string
	for _, step := range steps {
		chain, err := refs.IssueAncestors(ctx, tx, step.Key)
		if err != nil {
			return issueStateLocks{}, err
		}
		locks.chains[step.Key] = chain
		locks.owners = append(locks.owners, chain...)
		locks.rankSeeds = append(locks.rankSeeds, step.Key)
		if step.Reparent {
			below, err := refs.IssueInheritingDescendantRows(ctx, tx, step.Key)
			if err != nil {
				return issueStateLocks{}, err
			}
			for _, descendant := range below {
				locks.owners = append(locks.owners, descendant.Key)
				locks.rankSeeds = append(locks.rankSeeds, descendant.Key)
			}
		}
		if step.StatusAfter == nil {
			continue
		}
		if core.ParkPlansStop(step.StatusBefore, *step.StatusAfter) {
			stopped, err := core.StopFanoutRecipients(ctx, tx, step.Key)
			if err != nil {
				return issueStateLocks{}, err
			}
			locks.owners = append(locks.owners, stopped...)
		}
		if step.StatusBefore == "done" {
			blockers = append(blockers, step.Key)
			blockers = append(blockers, chain...)
			locks.rankSeeds = append(locks.rankSeeds, chain...)
		} else if *step.StatusAfter == "done" {
			blockers = append(blockers, step.Key)
		}
	}
	waiting, err := core.IssuesWaitingOn(ctx, tx, blockers)
	if err != nil {
		return issueStateLocks{}, err
	}
	locks.owners = append(locks.owners, waiting...)
	slices.Sort(locks.owners)
	locks.owners = slices.Compact(locks.owners)
	return locks, nil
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

func (s *server) preparedIssueVerification(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, key string) (*core.IssueStateVerification, error) {
	artifact, held, err := s.VerificationDocument(ctx, tx, key, "")
	if err != nil || !held {
		return nil, err
	}
	markdown, version, prepared := ledger.PreparedDocumentMarkdown(artifact.ID)
	if !prepared {
		return nil, nil
	}
	projection := &core.IssueStateVerification{Artifact: artifact.ID, Markdown: markdown, Version: version}
	if review, queued := ledger.PendingReview(artifact.ID); queued && review.State == "approved" {
		projection.Approved = review.Version
	}
	return projection, nil
}

func sameIssueStateVerification(left, right *core.IssueStateVerification) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}

func (run *issueStateRun) apply(
	ctx, documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, planned *issueStatePlan,
) (core.StatusChangeAnswer, error) {
	s := run.server
	var applies []core.PreparedIssueWrite
	opened := core.OpenedIssueWrite{Tx: tx, Ledger: ledger, DocumentCtx: documentCtx}
	adapter := &statusChangeRun{
		server: s, key: run.key, writer: run.writer, change: run.change, callerName: run.callerName,
		outliving: run.outliving, adviceRoute: run.adviceRoute, closeReads: make(map[string]*core.CloseCheckRead),
	}
	for _, step := range planned.plan.steps {
		adapter.closeReads[step.Key] = planned.checks[step.Key].read
		call := adapter.call(step, nil, nil)
		read, err := core.ReadIssueWrite(ctx, tx, call)
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
		_, err = s.PrepareIssueWrite(ctx, call, read, opened, planned.joined, func(apply core.PreparedIssueWrite) (core.IssueWriteResult, error) {
			applies = append(applies, apply)
			return core.IssueWriteResult{}, nil
		})
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
		if step.Option != "" {
			move := core.StatusChangeMove{Key: step.Key, Option: step.Option}
			if step.StatusAfter != nil {
				move.From, move.To = step.StatusBefore, *step.StatusAfter
			}
			adapter.moved = append(adapter.moved, move)
		}
	}
	ranks, err := planned.joined.ReadRankOrders(ctx, tx)
	if err != nil {
		return core.StatusChangeAnswer{}, err
	}
	if run.reason != nil {
		var people []string
		input := core.CreateMessageInput{Body: *run.reason, MentionPeople: &people}
		var err error
		planned.message, err = s.PrepareStoredMessage(documentCtx, tx, run.change.Status, "", &run.key, input, "", false, run.writer.Actor)
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
	}
	if body := adapter.namedComment(); body != "" {
		var err error
		planned.summary, err = s.PrepareIssueComment(documentCtx, tx, core.IssueOwner(run.key), core.ParentStatusRuleActor, body)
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
				Issue: written.Issue.Key, Withdrawn: core.AskIDs(written.Withdrawn), Actor: run.writer.Actor,
			})
		}
	}
	eligibility, err := events.IssueEligibilityNotices(ctx, tx, planned.joined.Unblocked, core.IssueEligibilityActor)
	if err != nil {
		return core.StatusChangeAnswer{}, err
	}
	for _, notice := range eligibility {
		if !planned.joined.HoldsOwner(*notice.IssueKey) {
			return core.StatusChangeAnswer{}, core.ErrIssueStatePlanMoved
		}
		event, err := s.QueueEvent(ledger, notice)
		if err != nil {
			return core.StatusChangeAnswer{}, err
		}
		planned.appended = append(planned.appended, event)
	}
	if planned.summary != nil {
		event, body, err := s.QueuePreparedIssueComment(documentCtx, tx, ledger, planned.summary)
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
	if err := s.QueueRankOrderChanges(ctx, tx, ledger, run.writer.Actor, ranks, &planned.appended); err != nil {
		return core.StatusChangeAnswer{}, err
	}
	planned.answer = core.StatusChangeAnswer{Issue: planned.plan.named, Changed: []core.StatusChangeEntry{}}
	for _, written := range planned.results {
		planned.answer.Changed = append(planned.answer.Changed, core.AnsweredStatusChangeEntry(written.Issue, written.PreviousLastSeq))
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
	if err := ledger.CommitReading(ctx, s.GoingIssueCommit(ctx, "field", planned.plan.named, run.key, http.StatusOK)); err != nil {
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
	form := core.IssueRowFormAt(ctx, true)
	for _, key := range keys {
		targets := issues[key]
		b.Queue("read final atomic issue state", core.IssueRowStatements[form], key).QueryRow(func(row pgx.Row) error {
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
			s.StoreBodyDisplayTrees(ctx, planned.message.Message.ID, planned.message.Message.Body)
		}
	}
	for key, bodies := range planned.displays {
		s.StoreBodyDisplayTrees(ctx, key, bodies...)
	}
	for _, sweep := range planned.sweeps {
		withdrawn := make([]asks.Ask, 0, len(sweep.Withdrawn))
		for _, id := range sweep.Withdrawn {
			withdrawn = append(withdrawn, asks.Ask{ID: id})
		}
		s.SweepClosedIssueAsks(run.outliving, sweep.Issue, withdrawn, sweep.Actor)
	}
}
