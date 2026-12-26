package api

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type completionLocation struct {
	pool    *store.Pool
	records record.Store
	project string
	renames ghrepo.Renames
}

type completionWork struct {
	completionLocation
	handlers         []intake.Handler
	completions      workflowcore.CompletionRunner
	tokens           appauth.Source
	serving          func(ghrepo.Repository) ghrepo.Repository
	githubAPI        string
	streamPoint      func(context.Context) (intake.StreamPoint, error)
	workingCopyArg   func(record.Issue, string) string
	waitForRequester func(context.Context, intake.Fact)
	handoffCompleted func(string, string)
	now              func() time.Time
	log              *slog.Logger
}

func (s *server) completionLocation() completionLocation {
	return completionLocation{pool: s.pool, records: s.records, project: s.project, renames: s.renames}
}

func (s *server) completionWork() completionWork {
	return completionWork{completionLocation: s.completionLocation(), handlers: s.handlers,
		completions: s.completions, tokens: s.tokens, serving: s.serving, githubAPI: s.githubAPI,
		streamPoint: s.streamPoint, workingCopyArg: s.workingCopyArg, waitForRequester: s.waitForRequester,
		handoffCompleted: s.handoffCompleted, now: s.now, log: s.log}
}

func reportWork(opts Options) completionWork {
	if opts.Serving == nil {
		opts.Serving = func(repo ghrepo.Repository) ghrepo.Repository { return repo }
	}
	if opts.WorkingCopyArg == nil {
		opts.WorkingCopyArg = func(record.Issue, string) string { return `"$LEGION_WORKSPACE"` }
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Record == nil {
		opts.Record = record.NewStore()
	}
	return completionWork{
		completionLocation: completionLocation{pool: opts.Pool, records: opts.Record, project: opts.Project, renames: opts.RepositoryRenames},
		handlers:           opts.Handlers, completions: opts.Completions, tokens: opts.Tokens,
		serving:   opts.Serving,
		githubAPI: opts.GitHubAPI, streamPoint: opts.StreamPoint,
		workingCopyArg: opts.WorkingCopyArg, handoffCompleted: opts.HandoffCompleted,
		now: opts.Now, log: cmp.Or(opts.Log, slog.Default()),
	}
}

type completionProblem struct {
	refusal  intake.Refusal
	tryAgain bool
}

func refusingCompletion(status int, code, message string) *completionProblem {
	return &completionProblem{refusal: intake.Refusal{Status: status, Code: code, Message: message}}
}

func retryingCompletion(status int, code, message string) *completionProblem {
	return &completionProblem{refusal: intake.Refusal{Status: status, Code: code, Message: message}, tryAgain: true}
}

func (p *completionProblem) Error() string { return p.refusal.Code + ": " + p.refusal.Message }

func (p *completionWork) completionEvidence(ctx context.Context, position completionPosition, req HandoffCompleteRequest, role claim.Role, entry int64, eventID string, exactHead bool, completionKey func(pass int) string) (*intake.AttestationRead, bool, *completionProblem) {
	proof, problem := p.readAttestation(ctx, position, req, role, entry, completionKey)
	if problem != nil || role != claim.RoleImplementer || position.phase != phase.Implementing || position.lingers || req.Report == "" {
		return proof, false, problem
	}
	unread, problem := p.implementationPullRequest(ctx, position, req.Commit, eventID, exactHead)
	return proof, unread, problem
}

func phaseReportFact(position completionPosition, grant credential.Grant, req HandoffCompleteRequest, role claim.Role, serving uint64, entry int64, notCurrent string, returnTo int, proof *intake.AttestationRead, githubUnread bool, receivedAt time.Time) intake.HandoffComplete {
	issue := position.issue
	return intake.HandoffComplete{Generation: issue.Generation, Serving: serving, ClaimHolds: notCurrent,
		OwnClaim: ownClaim(*issue, role, grant.Claim), Issue: grant.Issue, Role: role, Claim: grant.Claim, Task: position.task, Place: position.runStep(),
		Summary: req.Summary, Verdict: req.Verdict, Commit: req.Commit, GitHubUnread: githubUnread, Report: req.Report,
		ReturnTo: returnTo, Entry: entry, FailedTasks: req.FailedTasks, AttestationRead: proof, Received: receivedAt}
}

func (p *completionWork) apply(ctx context.Context, source, key string, fact intake.Fact, ahead ...intake.Handler) (intake.Result, error) {
	if p.waitForRequester != nil {
		p.waitForRequester(ctx, fact)
	}
	return applyCompletionFact(ctx, p.pool, p.handlers, source, key, fact, ahead...)
}

func (p *completionWork) applyCompletion(ctx context.Context, key string, fact intake.HandoffComplete) (intake.Result, error) {
	if p.completions != nil {
		return p.apply(ctx, "api", key, fact, workflowcore.Completion(p.completions, key))
	}
	return p.apply(ctx, "api", key, fact)
}

func (p *completionWork) previousReport(ctx context.Context, issue, key string) (*intake.Refusal, bool, error) {
	applied, err := intake.Applied(ctx, p.pool, "api", []string{key})
	if err != nil || !applied[key] {
		return nil, false, err
	}
	var refusal *intake.Refusal
	err = store.TransactWith(ctx, p.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		refusal, err = workflowcore.CompletionRefusal(ctx, tx, issue, key)
		return err
	})
	if err != nil {
		return nil, false, fmt.Errorf("read the report's decision: %w", err)
	}
	return refusal, true, nil
}
