package main

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

var (
	stepStartFields = []string{"op", "tree", "role", "claim", "generation", "phase", "entry", "resendEntry", "task", "roundNamed", "planTask",
		"branch", "agent", "needsSlot", "startAt", "owedEffect", "obligation", "obligationGeneration"}
	resumeFields = []string{"op", "tree", "role", "claim", "generation", "task", "roundNamed", "ruleResume", "wakeKind", "wakeDetail", "pause"}
	stopFields   = []string{"op", "tree", "role", "claim", "generation", "reason", "turnStart"}
)

func saysOnlyJudgedFields(row record.OutboxRow, op record.SuperviseOp, derived bool) bool {
	judged := resumeFields
	if op == "end_session" {
		judged = stopFields
	} else if derived {
		judged = stepStartFields
	}
	var said fields
	if json.Unmarshal(row.Payload, &said) != nil {
		return false
	}
	for name := range said {
		if !slices.Contains(judged, name) {
			return false
		}
	}
	return true
}

func waitsForAPerson(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token, payload record.SuperviseRequest, stored bool, held supervise.Claim) (bool, error) {
	if issue.StoppedBy != "" || payload.Role == claim.RoleArchitect && architectAsksDispatch(issue, stored, held) {
		return true, nil
	}
	if bound, err := boundElsewhere(ctx, tx, issue, token, payload, held); err != nil || bound {
		return true, err
	}
	if payload.Task != "" && claim.IsTreeArchitect(payload.Role, issue.Key, issue.Tree) {
		if hears, err := architectHears(ctx, tx, issue); err != nil || !hears {
			return true, err
		}
	}
	if payload.Role == claim.RoleMerger {
		if waits, err := mergerWaits(ctx, tx, issue, token, payload); err != nil || waits {
			return true, err
		}
	}
	if !payload.NeedsSlot {
		return false, nil
	}
	next, err := standsInLineForASlot(ctx, tx, issue)
	return !next, err
}

func architectAsksDispatch(issue record.Issue, stored bool, held supervise.Claim) bool {
	first := issue.Phase == phase.Admitted && held.ServingGeneration == 0 || !stored && !claim.IsTreeRoot(issue.Key, issue.Tree)
	return first || issue.ClosedOnChecksAt != nil && issue.Readmitted() != nil && held.ServingGeneration != issue.Generation
}

func architectHears(ctx context.Context, tx pgx.Tx, root record.Issue) (bool, error) {
	for _, steps := range gateSettings() {
		if hears, err := workflow.ArchitectHears(ctx, tx, record.NewStore(), root, steps); err != nil || !hears {
			return false, err
		}
	}
	return true, nil
}

func boundElsewhere(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token, payload record.SuperviseRequest, held supervise.Claim) (bool, error) {
	if codex, err := record.NewStore().Processed(ctx, tx, daemon.CodexAdmissionSource(issue.Project), issue.Key); err != nil || codex {
		return true, err
	}
	var bound, commanded bool
	err := tx.QueryRow(ctx, `select exists (select from task_agent_launches where claim_token = $1)
			or exists (select from workflow_report_launches where claim = $1 and not retired),
		exists (select from taskway_runs where claim_token = $1 and generation = $2)`, string(token), int64(held.Generation)).Scan(&bound, &commanded)
	return bound || commanded && payload.Task != "" && supervise.TaskByCommand(held, true, true), err
}

func mergerWaits(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token, payload record.SuperviseRequest) (bool, error) {
	records := record.NewStore()
	if payload.Phase == "" {
		if queued, err := store.SignOffStartQueued(ctx, tx, issue.Key, token, payload.Generation); err != nil || queued {
			return true, err
		}
	}
	gates, err := records.GatesOf(ctx, tx, issue.Tree)
	if err != nil {
		return true, err
	}
	for _, gate := range gates {
		if !record.GateOpen(gate) || !gate.OnBasis() && !gate.Carried {
			return true, nil
		}
	}
	for _, steps := range gateSettings() {
		facts, err := record.TreeNewsFacts(ctx, records, tx, steps, issue.Tree)
		if err != nil {
			return true, err
		}
		if slices.ContainsFunc(record.OwedNews(facts).Members, func(news record.MemberNews) bool { return news.Issue == issue.Key && len(news.Items) > 0 }) {
			return true, nil
		}
	}
	return false, nil
}

func standsInLineForASlot(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	records := record.NewStore()
	issues, err := records.LiveIssues(ctx, tx, issue.Project)
	if err != nil {
		return false, err
	}
	slots, err := records.Slots(ctx, tx)
	if err != nil {
		return false, err
	}
	slots = slices.DeleteFunc(slots, func(slot record.Slot) bool { return slot.Issue == issue.Key })
	for _, steps := range gateSettings() {
		facts, err := record.ReadLineFactsUnder(ctx, tx, records, issue.Project, issues, steps, record.MainRule)
		if err != nil {
			return false, err
		}
		line, _ := record.Waiting(issues, slots, facts)
		if !slices.ContainsFunc(line, func(next record.LineEntry) bool {
			return next.Issue.Key == issue.Key && next.Kind == record.LineReturning
		}) {
			return false, nil
		}
	}
	return true, nil
}

func gateSettings() [][]record.DesignStep {
	settings := [][]record.DesignStep{nil}
	for _, step := range record.DesignSteps() {
		for _, others := range settings {
			settings = append(settings, append(slices.Clone(others), step))
		}
	}
	return settings
}
