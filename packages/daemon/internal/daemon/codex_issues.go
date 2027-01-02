package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

// CodexAdmissionSource names the processed events that say which issues of the project were admitted for scoped Codex.
func CodexAdmissionSource(project string) string { return "codex-issue-admission:" + project }

type codexAdmissionRecords struct {
	record.Store
	cfg config.Config
}

func (s codexAdmissionRecords) PutStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, standing record.PhaseCopy) error {
	if err := s.keepAdmission(ctx, tx, issue); err != nil {
		return err
	}
	return s.Store.PutStanding(ctx, tx, issue, standing)
}

func (s codexAdmissionRecords) PutStandingNotingGatewayClass(ctx context.Context, tx pgx.Tx, issue record.Issue, standing record.PhaseCopy) (record.StandingWrite, error) {
	if err := s.keepAdmission(ctx, tx, issue); err != nil {
		return record.StandingWrite{}, err
	}
	return s.Store.PutStandingNotingGatewayClass(ctx, tx, issue, standing)
}

func (s codexAdmissionRecords) keepAdmission(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if issue.OwnState != record.IssueAdmitted || issue.Project != s.cfg.Project || !s.cfg.CodexIssue(issue.Key) {
		return nil
	}
	before, err := s.Store.Issue(ctx, tx, issue.Key)
	if err != nil || before != nil {
		return err
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	if _, found, err := s.Store.TreeLifecycle(ctx, tx, project, issue.Key); err != nil || found {
		return err
	}
	claims, err := s.Store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil || len(claims) != 0 {
		return err
	}
	_, err = s.Store.MarkProcessed(ctx, tx, CodexAdmissionSource(issue.Project), issue.Key)
	return err
}

type codexIssuePolicy struct {
	cfg       config.Config
	pool      *store.Pool
	atBoot    []string
	sinceBoot sync.Map
}

func readCodexIssuePolicy(ctx context.Context, cfg config.Config, pool *store.Pool) (*codexIssuePolicy, error) {
	kept, err := store.ReadOnly(ctx, pool, "read scoped Codex admissions", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		return record.ProcessedUnder(ctx, tx, CodexAdmissionSource(cfg.Project), "")
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(kept)
	return &codexIssuePolicy{cfg: cfg, pool: pool, atBoot: kept}, nil
}

func (p *codexIssuePolicy) wasAdmitted(ctx context.Context, issue string) (bool, error) {
	if p == nil || issue == "" {
		return false, nil
	}
	if _, kept := slices.BinarySearch(p.atBoot, issue); kept {
		return true, nil
	}
	if !p.cfg.CodexIssue(issue) {
		return false, nil
	}
	kept, err := store.ReadOnly(ctx, p.pool, "read the scoped Codex admission of "+issue, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return record.NewStore().Processed(ctx, tx, CodexAdmissionSource(p.cfg.Project), issue)
	})
	if err == nil && kept {
		p.sinceBoot.Store(issue, struct{}{})
	}
	return kept, err
}

func (p *codexIssuePolicy) knowsAdmission(issue string) bool {
	if _, kept := slices.BinarySearch(p.atBoot, issue); kept {
		return true
	}
	_, kept := p.sinceBoot.Load(issue)
	return kept
}

func (p *codexIssuePolicy) admitted(ctx context.Context, issue string) (bool, error) {
	kept, err := p.wasAdmitted(ctx, issue)
	if err != nil || p == nil {
		return false, err
	}
	if kept == p.cfg.CodexIssue(issue) {
		return kept, nil
	}
	return false, &codexAdmissionMismatch{issue: issue, admitted: kept}
}

type codexAdmissionMismatch struct {
	issue    string
	admitted bool
}

func (e *codexAdmissionMismatch) Error() string {
	if e.admitted {
		return fmt.Sprintf("%s was admitted for scoped Codex; restore its key to codex_issues to launch or replace its pod", e.issue)
	}
	return fmt.Sprintf("%s has no fresh Legion admission for codex_issues; remove its key to keep the existing backend and workspace", e.issue)
}

func refuseScopedCodexAdmission(request string, err error) error {
	var mismatch *codexAdmissionMismatch
	if errors.As(err, &mismatch) {
		return &supervise.RefusedError{Request: request, Err: err}
	}
	return err
}

func (p *codexIssuePolicy) checkClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if claim.IsController(c.Role, c.Issue, c.Tree) {
		return false, nil
	}
	kept, err := p.admitted(ctx, c.Issue)
	if err != nil || !kept || c.Role != claim.RoleImplementer {
		return kept, err
	}
	if backend := c.RecordedSessionBackend(); backend != "" && backend != runtime.BackendCodex {
		return false, fmt.Errorf("%s was admitted for codex_issues but its current session records %s; refusing to switch backends", c.Token, backend)
	}
	return true, nil
}

type codexOperatorTrees struct {
	api.TreeLifecycles
	policy *codexIssuePolicy
}

func (s codexOperatorTrees) OpenOperatorTreeLifecycle(ctx context.Context, project, tree string, created func(context.Context, pgx.Tx) error) (treelifecycle.Lifecycle, error) {
	if _, err := s.policy.admitted(ctx, tree); err != nil {
		return treelifecycle.Lifecycle{}, refuseScopedCodexAdmission("open the operator tree", err)
	}
	return s.TreeLifecycles.OpenOperatorTreeLifecycle(ctx, project, tree, created)
}
