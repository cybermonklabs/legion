package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
)

const (
	issueStateSettleAttempts   = 3
	issueStateSettleBudget     = 3 * time.Second
	issueStateSettleRetryPause = 20 * time.Millisecond
)

type IssueClosureInput struct {
	Reason          *string             `json:"reason,omitempty"`
	Fields          *IssueClosureFields `json:"fields,omitempty"`
	IncludeChildren bool                `json:"include_children,omitempty"`
	UnlinkChildren  bool                `json:"unlink_children,omitempty"`
	ExpectedSeq     *int64              `json:"expected_sequence,omitempty"`
	Actor           *issues.Actor       `json:"actor,omitempty"`
}

type IssueClosureFields struct {
	Title            *string               `json:"title,omitempty"`
	Rank             *core.RankInput       `json:"rank,omitempty"`
	Labels           *[]string             `json:"labels,omitempty"`
	LabelsAdd        *[]string             `json:"labels_add,omitempty"`
	Priority         json.RawMessage       `json:"priority,omitempty"`
	Route            *string               `json:"route,omitempty"`
	ExternalLinks    *[]model.ExternalLink `json:"external_links,omitempty"`
	Assignee         json.RawMessage       `json:"assignee,omitempty"`
	Parent           json.RawMessage       `json:"parent,omitempty"`
	Advances         *[]string             `json:"advances,omitempty"`
	AdvancesRevision *int64                `json:"advances_revision,omitempty"`
	Components       json.RawMessage       `json:"components,omitempty"`
	Repo             json.RawMessage       `json:"repo,omitempty"`
	DueDate          json.RawMessage       `json:"due_date,omitempty"`
}

func (fields IssueClosureFields) patch(change core.StatusChange) core.UpdateIssueInput {
	return core.UpdateIssueInput{
		Status: &change.Status, ExpectedSeq: change.ExpectedSeq,
		Title: fields.Title, Rank: fields.Rank, Labels: fields.Labels, LabelsAdd: fields.LabelsAdd,
		Priority: fields.Priority, Route: fields.Route, ExternalLinks: fields.ExternalLinks,
		Assignee: fields.Assignee, Parent: fields.Parent, Advances: fields.Advances,
		AdvancesRevision: fields.AdvancesRevision, Components: fields.Components, Repo: fields.Repo, DueDate: fields.DueDate,
	}
}

func issueStateArms() map[string]reflect.Type {
	arms := make(map[string]reflect.Type, len(model.IssueStatuses))
	for _, status := range model.IssueStatuses {
		arms[status] = reflect.TypeFor[issues.StateInput]()
	}
	return arms
}

func (s *server) putIssueStateV2(w http.ResponseWriter, r *http.Request) {
	request := core.V2Body[issues.StateInput](r)
	writer, err := s.RequestWriter(r, issueStateActor(request.Actor))
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	change, err := core.ParseStatusChange(core.StatusChangeInput{
		Status: request.State, IncludeChildren: request.IncludeChildren, UnlinkChildren: request.UnlinkChildren,
		IncludeParent: request.IncludeParent, DryRun: request.DryRun, ExpectedSeq: request.ExpectedSeq,
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	run := issueStateRun{
		server: s, key: r.PathValue("key"), change: change, writer: writer,
		callerName:  apiissues.StatusChangeCallerName(writer.Actor),
		outliving:   core.OutlivingTheClient(r),
		adviceRoute: core.RouteName(r.Context()),
	}
	r = r.WithContext(core.ShareGitHubFacts(r.Context()))
	s.UnderDecodedWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		attempt := run
		reason, err := checkedIssueStateReason(request.Reason)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		attempt.reason, attempt.reasonBody = reason, reason
		answer, err := attempt.write(r.Context())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		(&apiissues.Server{Server: s.Server}).WriteStatusChangeAnswer(w, r, answer.StatusChangeAnswer)
	})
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

func checkedIssueStateReason(sent *string) (*string, error) {
	if sent == nil {
		return nil, nil
	}
	note := core.CreateMessageInput{Body: *sent}
	if _, err := core.ValidateCreateMessage(&note); err != nil {
		return nil, err
	}
	if length := text.Units16(note.Body); length > contracts.DispatchEventBodyMax {
		return nil, apiform.CapExceeded("reason", length, contracts.DispatchEventBodyMax)
	}
	return &note.Body, nil
}

type issueStateRun struct {
	server      *server
	key         string
	change      core.StatusChange
	reason      *string
	reasonBody  *string
	fields      *IssueClosureFields
	requireOpen bool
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
	projections   map[string]*core.IssueStateVerification
	keys          []string
	checksChanged bool
	edit          *core.CloseBasisEdit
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

func (run *issueStateRun) write(ctx context.Context) (core.IssueStateAnswer, error) {
	core.MarkDependencyWrite(ctx)
	preparation := &issueStatePreparation{
		reading:  run.change.Status == "done",
		failures: make(map[string]int), deadline: make(map[string]time.Time), checks: make(map[string]issueStateCheck),
	}
	rounds, contentions, lookups, stale := 0, 0, 0, false
	var rankRetry core.IssueRankRetry
	for {
		answer, discovery, err := run.attempt(ctx, preparation)
		if run.fields != nil && run.fields.Rank != nil {
			var again bool
			again, err = rankRetry.AfterAttempt(ctx, run.server.Server, err)
			if again {
				continue
			}
		}
		if err == nil && discovery == nil {
			return answer, nil
		}
		var failed *docs.ClosePreparationError
		var missed *issueStateTreesMissedError
		switch {
		case docs.IsTransactionSchemaChanged(err):
			return core.IssueStateAnswer{}, err
		case errors.As(err, &failed):
			document := failed.Snapshot.DocumentID()
			preparation.failures[document]++
			if errors.Is(err, docs.ErrDocumentTooLarge) || preparation.failures[document] >= issueStateSettleAttempts || !run.server.Clock().Now().Before(preparation.deadline[preparation.issue]) {
				preparation.deferred = append(preparation.deferred, failed.Snapshot)
			} else if err := run.server.Clock().Sleep(ctx, min(issueStateSettleRetryPause, preparation.deadline[preparation.issue].Sub(run.server.Clock().Now()))); err != nil {
				return core.IssueStateAnswer{}, err
			}
			continue
		case errors.As(err, &missed):
			rounds++
			if err := run.server.RefuseMissedTrees(ctx, rounds, missed.trees, missed.needed); err != nil {
				return core.IssueStateAnswer{}, err
			}
			continue
		case errors.Is(err, core.ErrIssueStatePlanMoved):
			contentions++
			if contentions >= core.ParentLockAttempts {
				return core.IssueStateAnswer{}, run.planContended()
			}
			continue
		case errors.Is(err, core.ErrStaleCloseChecks):
			ctx = core.ShareGitHubFacts(ctx)
			preparation.checks, preparation.reading, stale = make(map[string]issueStateCheck), true, true
		case err != nil && preparation.reading:
			preparation.reading = false
		case err != nil:
			if run.fields != nil {
				err = run.server.RefuseWriteConflict(ctx, err)
			}
			return core.IssueStateAnswer{}, err
		}
		if discovery == nil {
			continue
		}
		if lookups == core.CloseCheckAttempts {
			if stale || discovery.checksChanged {
				return core.IssueStateAnswer{}, core.CloseCheckInputsChanged(run.key)
			}
			return core.IssueStateAnswer{}, run.planContended()
		}
		lookups, stale = lookups+1, false
		for _, key := range discovery.keys {
			projection := discovery.projections[key]
			read, err := run.server.ReadProjectedCloseChecks(ctx, key, discovery.edit, run.change.DryRun, projection)
			if err != nil {
				return core.IssueStateAnswer{}, err
			}
			preparation.checks[key] = issueStateCheck{read: read, projection: projection}
		}
		preparation.reading = false
	}
}

type issueStatePlan struct {
	plan     apiissues.StatusChangePlan
	joined   *core.IssueWriteTransaction
	patch    core.PreparedIssueWrite
	noOp     bool
	message  *core.StoredMessagePlan
	summary  *core.PreparedIssueComment
	results  []core.IssueWriteResult
	checks   map[string]issueStateCheck
	appended []*model.Event
	displays map[string][]string
	answer   core.IssueStateAnswer
	sweeps   []core.IssueStateSweep
}

func (run *issueStateRun) attempt(
	ctx context.Context, preparation *issueStatePreparation,
) (core.IssueStateAnswer, *issueStateDiscovery, error) {
	s := run.server
	pool, err := s.ReadyPool()
	if err != nil {
		return core.IssueStateAnswer{}, nil, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return core.IssueStateAnswer{}, nil, err
	}
	defer tx.Rollback(ctx)
	tx = docs.FenceTransactionSchema(ctx, tx)
	if !run.change.DryRun {
		if err := preparation.lockDeploys(ctx, tx); err != nil {
			return core.IssueStateAnswer{}, nil, err
		}
	}
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	var planned *issueStatePlan
	var discovery *issueStateDiscovery
	if run.fields != nil {
		planned, discovery, err = run.planPatch(ctx, core.OpenedIssueWrite{Tx: tx, Ledger: ledger, DocumentCtx: documentCtx}, preparation)
	} else {
		planned, discovery, err = run.plan(ctx, documentCtx, tx, ledger, preparation)
	}
	if err != nil || discovery != nil {
		return core.IssueStateAnswer{}, discovery, err
	}
	if planned.noOp {
		return core.IssueStateAnswer{StatusChangeAnswer: core.StatusChangeAnswer{Issue: planned.plan.Named, Changed: []core.StatusChangeEntry{}}}, nil, nil
	}
	if run.change.DryRun {
		return core.IssueStateAnswer{StatusChangeAnswer: planned.plan.DryRunAnswer()}, nil, nil
	}
	answer, err := run.apply(ctx, documentCtx, tx, ledger, planned)
	if err != nil {
		return core.IssueStateAnswer{}, nil, err
	}
	run.publish(ctx, planned)
	return answer, nil, nil
}

var errIssueStateNeedsCheck = errors.New("the atomic close needs a check read")

func (run *issueStateRun) planPatch(
	ctx context.Context, opened core.OpenedIssueWrite, preparation *issueStatePreparation,
) (*issueStatePlan, *issueStateDiscovery, error) {
	planned := &issueStatePlan{displays: make(map[string][]string), sweeps: []core.IssueStateSweep{}}
	call := core.IssueWriteCall{Writer: run.writer, Key: run.key, Fields: run.fields.patch(run.change),
		Outliving: run.outliving, AdviceRoute: run.adviceRoute}
	var discovery *issueStateDiscovery
	check := func(before model.Issue, edit *core.CloseBasisEdit) (*core.CloseCheckRead, error) {
		planned.plan.Named = before
		projection, err := run.prepareVerification(ctx, opened, preparation, run.key)
		if err != nil {
			return nil, err
		}
		checked := preparation.checks[run.key]
		if checked.read == nil || !sameIssueStateVerification(checked.projection, projection) {
			discovery = &issueStateDiscovery{
				projections: map[string]*core.IssueStateVerification{run.key: projection},
				keys:        []string{run.key}, checksChanged: checked.read != nil, edit: edit,
			}
			return nil, errIssueStateNeedsCheck
		}
		return checked.read, nil
	}
	_, err := run.server.PrepareIssueStatePatch(ctx, call, opened, run.reason, check, func(apply core.PreparedIssueWrite) (core.IssueWriteResult, error) {
		planned.patch = apply
		return core.IssueWriteResult{}, nil
	})
	if errors.Is(err, errIssueStateNeedsCheck) {
		return nil, discovery, nil
	}
	if err != nil {
		return nil, nil, issueStateReadError(run.key, err)
	}
	return planned, nil, nil
}

func (run *issueStateRun) prepareVerification(
	ctx context.Context, opened core.OpenedIssueWrite, preparation *issueStatePreparation, key string,
) (*core.IssueStateVerification, error) {
	if run.change.DryRun {
		return nil, nil
	}
	s := run.server
	preparation.issue = key
	if _, set := preparation.deadline[key]; !set {
		preparation.deadline[key] = s.Clock().Now().Add(issueStateSettleBudget)
	}
	if err := s.Deps.Docs.PrepareIssueClose(opened.DocumentCtx, key, preparation.deferred); err != nil {
		return nil, err
	}
	return s.preparedIssueVerification(ctx, opened.Tx, opened.Ledger, key)
}

func (run *issueStateRun) plan(
	ctx, documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, preparation *issueStatePreparation,
) (*issueStatePlan, *issueStateDiscovery, error) {
	s, change := run.server, run.change
	read, err := core.ReadStatusChange(ctx, tx, run.key, change)
	if err != nil {
		return nil, nil, issueStateReadError(run.key, err)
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
	if err := apiissues.LockIssueWriteOwners(ctx, tx, held); err != nil {
		return nil, nil, err
	}
	again, err := core.ReadStatusChange(ctx, tx, run.key, change)
	if err != nil {
		return nil, nil, issueStateReadError(run.key, err)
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
			return nil, nil, core.ErrIssueStatePlanMoved
		}
	}
	named, err := (&apiissues.Server{Server: s.Server}).LoadStatusChangeIssue(ctx, tx, run.key, change, run.writer, nil)
	if err != nil {
		return nil, nil, err
	}
	if named.ClosedAt != nil && run.requireOpen {
		return nil, nil, core.Errorf(apicode.IssueClosed, "issue is closed")
	}
	steps, writes, err := apiissues.VisibleStatusChangeSteps(ctx, tx, run.writer, again, again.Steps(change))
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
			return &issueStatePlan{plan: apiissues.StatusChangePlan{Named: named}, noOp: true}, nil, nil
		}
	}
	if named.ClosedAt != nil && change.Status == "done" {
		return nil, nil, core.Errorf(apicode.IssueClosed, "issue is closed")
	}
	plan, err := (&apiissues.Server{Server: s.Server}).JudgeStatusChangePlan(ctx, tx, named, change, run.writer, steps, writes, nil)
	if err != nil {
		return nil, nil, err
	}
	if plan.Conflict != nil {
		return nil, nil, plan.Conflict
	}
	joined := &core.IssueWriteTransaction{
		Server: s.Server,
		Chains: chains, Owners: held,
		Named: run.key, Reason: run.reason, HasReason: run.reasonBody != nil,
		Trees: trees, ProvenSessions: provenSessions,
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
		projection, err := run.prepareVerification(ctx, core.OpenedIssueWrite{Tx: tx, Ledger: ledger, DocumentCtx: documentCtx}, preparation, step.Key)
		if err != nil {
			return nil, nil, err
		}
		checked := preparation.checks[step.Key]
		if checked.read == nil || !sameIssueStateVerification(checked.projection, projection) {
			discovery.projections[step.Key] = projection
			discovery.keys = append(discovery.keys, step.Key)
			discovery.checksChanged = discovery.checksChanged || checked.read != nil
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

func (run *issueStateRun) dependencyTrees(
	ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation, read core.StatusChangeRead,
) (treelocks.Write, error) {
	if run.change.DryRun || preparation.reading {
		return treelocks.Write{}, nil
	}
	steps, _, err := apiissues.VisibleStatusChangeSteps(ctx, tx, run.writer, read, read.Steps(run.change))
	if err != nil {
		return treelocks.Write{}, err
	}
	return core.StatusChangeTrees(ctx, tx, steps)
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
	ctx context.Context, tx pgx.Tx, preparation *issueStatePreparation, read core.StatusChangeRead,
) (*treelocks.Trees, core.StatusChangeRead, error) {
	write, err := run.dependencyTrees(ctx, tx, preparation, read)
	if err != nil || len(write.Exclusive) == 0 {
		return treelocks.NoTrees(tx), read, err
	}
	write.Again = func(ctx context.Context, tx pgx.Tx) (treelocks.Write, error) {
		again, err := core.ReadStatusChange(ctx, tx, run.key, run.change)
		if err != nil {
			return treelocks.Write{}, issueStateReadError(run.key, err)
		}
		read = again
		return run.dependencyTrees(ctx, tx, preparation, again)
	}
	trees, err := run.server.LockDependencyWrite(ctx, tx, write, apicode.CapExceeded)
	return trees, read, err
}

func issueStateLockKeys(ctx context.Context, tx pgx.Tx, steps []core.StatusChangeStep) ([]string, map[string][]string, error) {
	keys := apiissues.IssueWriteLocks(steps)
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
		if core.ParkPlansStop(step.StatusBefore, *step.StatusAfter) {
			stopped, err := core.StopFanoutRecipients(ctx, tx, step.Key)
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
	waiting, err := core.IssuesWaitingOn(ctx, tx, blockers)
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
) (core.IssueStateAnswer, error) {
	s := run.server
	var applies []core.PreparedIssueWrite
	opened := core.OpenedIssueWrite{Tx: tx, Ledger: ledger, DocumentCtx: documentCtx}
	if planned.patch != nil {
		applies = append(applies, planned.patch)
	}
	adapter := &apiissues.StatusChangeRun{
		Server: s.Server, Key: run.key, Writer: run.writer, Change: run.change, CallerName: run.callerName,
		Outliving: run.outliving, AdviceRoute: run.adviceRoute, CloseReads: make(map[string]*core.CloseCheckRead),
	}
	for _, step := range planned.plan.Steps {
		adapter.CloseReads[step.Key] = planned.checks[step.Key].read
		call := adapter.Call(step, nil, nil)
		read, err := core.ReadIssueWrite(ctx, tx, call)
		if err != nil {
			return core.IssueStateAnswer{}, err
		}
		_, err = s.PrepareIssueWrite(ctx, call, read, opened, planned.joined, func(apply core.PreparedIssueWrite) (core.IssueWriteResult, error) {
			applies = append(applies, apply)
			return core.IssueWriteResult{}, nil
		})
		if err != nil {
			return core.IssueStateAnswer{}, err
		}
		if step.Option != "" {
			move := core.StatusChangeMove{Key: step.Key, Option: step.Option}
			if step.StatusAfter != nil {
				move.From, move.To = step.StatusBefore, *step.StatusAfter
			}
			adapter.Moved = append(adapter.Moved, move)
		}
	}
	var rankSeeds []string
	if planned.joined != nil {
		rankSeeds = planned.joined.RankSeeds
	}
	ranks, err := s.LockRankOrders(ctx, tx, rankSeeds, run.writer.Actor)
	if err != nil {
		return core.IssueStateAnswer{}, err
	}
	if run.reasonBody != nil {
		var people []string
		input := core.CreateMessageInput{Body: *run.reasonBody, MentionPeople: &people}
		var err error
		planned.message, err = s.PrepareStoredMessage(documentCtx, tx, run.change.Status, "", &run.key, input, "", false, run.writer.Actor)
		if err != nil {
			return core.IssueStateAnswer{}, err
		}
	}
	if body := adapter.NamedComment(); body != "" {
		var err error
		planned.summary, err = s.PrepareIssueComment(documentCtx, tx, core.IssueOwner(run.key), core.ParentStatusRuleActor, body)
		if err != nil {
			return core.IssueStateAnswer{}, err
		}
	}
	for _, apply := range applies {
		written, err := apply()
		if err != nil {
			return core.IssueStateAnswer{}, s.RefuseWriteConflict(ctx, err)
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
	if planned.joined != nil {
		eligibility, err := events.IssueEligibilityNotices(ctx, tx, planned.joined.Unblocked, core.IssueEligibilityActor)
		if err != nil {
			return core.IssueStateAnswer{}, err
		}
		for _, notice := range eligibility {
			if !planned.joined.HoldsOwner(*notice.IssueKey) {
				return core.IssueStateAnswer{}, core.ErrIssueStatePlanMoved
			}
			event, err := s.QueueEvent(ledger, notice)
			if err != nil {
				return core.IssueStateAnswer{}, err
			}
			planned.appended = append(planned.appended, event)
		}
	}
	if planned.summary != nil {
		event, body, err := s.QueuePreparedIssueComment(documentCtx, tx, ledger, planned.summary)
		if err != nil {
			return core.IssueStateAnswer{}, err
		}
		planned.appended = append(planned.appended, event)
		planned.displays[run.key] = append(planned.displays[run.key], body)
	}
	if planned.message != nil {
		if err := ledger.Queue(planned.message.Queue); err != nil {
			return core.IssueStateAnswer{}, err
		}
	}
	if err := s.QueueRankOrderChanges(ctx, tx, ledger, run.writer.Actor, ranks, &planned.appended); err != nil {
		return core.IssueStateAnswer{}, err
	}
	planned.answer.StatusChangeAnswer = core.StatusChangeAnswer{Issue: planned.plan.Named, Changed: []core.StatusChangeEntry{}}
	if planned.message != nil {
		planned.answer.ReasonMessageID = planned.message.Message.ID
	}
	for _, written := range planned.results {
		planned.answer.Changed = append(planned.answer.Changed, core.AnsweredStatusChangeEntry(written.Issue, written.PreviousLastSeq))
		planned.answer.Changed = written.ReopenedAbove.AppendEntries(ctx, planned.answer.Changed, run.writer.CallerProject, nil)
		if written.Issue.Key == run.key {
			planned.answer.Issue = written.Issue
			planned.answer.Advice = written.Advice
		}
	}
	if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
		return run.queueFinalIssueState(ctx, b, &planned.answer.StatusChangeAnswer)
	}); err != nil {
		return core.IssueStateAnswer{}, err
	}
	if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
		point := core.IssueStateRecovery{Finished: true, Answer: planned.answer.StatusChangeAnswer, Sweeps: planned.sweeps}
		if run.requireOpen {
			point.ReasonMessageID, point.Advice = planned.answer.ReasonMessageID, planned.answer.Advice
			for _, event := range planned.appended {
				point.EventIDs = append(point.EventIDs, event.ID)
			}
			if planned.message != nil {
				point.EventIDs = append(point.EventIDs, planned.message.Event.ID)
			}
		}
		return core.QueueRequestKeyRecovery(ctx, b, point)
	}); err != nil {
		return core.IssueStateAnswer{}, err
	}
	if err := ledger.CommitReading(ctx, s.GoingIssueCommit(ctx, "field", planned.plan.Named, run.key, http.StatusOK)); err != nil {
		return core.IssueStateAnswer{}, err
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
	for _, written := range planned.results {
		if written.AfterCommit != nil {
			written.AfterCommit()
		}
	}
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
