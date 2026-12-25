package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var ErrLegacyTaskReportChanged = errors.New("the original launch already has different report facts")
var ErrLegacyTaskReportNotCurrent = errors.New("the claim no longer serves the imported launch")
var ErrTaskWorkflowImportSourceChanged = errors.New("the retained task workflow changed before the import was sealed")

type InvalidLegacyTaskReport struct {
	Refusal  *report.Refusal
	Conflict bool
}

func (e *InvalidLegacyTaskReport) Error() string { return e.Refusal.Message }

var legacyStepNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))

type TaskWorkflowImportStage struct {
	ID         string
	Generation int64
	Tasks      json.RawMessage
	Legacy     json.RawMessage
	Payload    json.RawMessage
	Imported   bool
}

type LegacyTaskRun struct {
	Generation  int64      `json:"generation"`
	Task        string     `json:"task"`
	Kind        string     `json:"kind"`
	Place       int        `json:"place"`
	Starts      int64      `json:"starts"`
	Entry       int64      `json:"entry"`
	PlanVersion *int       `json:"plan_version"`
	Claim       string     `json:"claim"`
	Role        string     `json:"role"`
	Branch      string     `json:"branch"`
	State       string     `json:"run"`
	StartedAt   *time.Time `json:"started_at"`
	StartCommit string     `json:"start_commit"`
	EndCommit   string     `json:"end_commit"`
	PRRepo      string     `json:"pr_repo"`
	PRNumber    int        `json:"pr_number"`
	Record      struct {
		ID        string     `json:"id"`
		Type      string     `json:"type"`
		Session   string     `json:"session"`
		Model     string     `json:"model"`
		EndedAt   *time.Time `json:"ended_at"`
		EndCommit string     `json:"endCommit"`
		Result    string     `json:"result"`
		Report    string     `json:"report"`
		ReturnTo  *int       `json:"returned_to"`
	} `json:"record"`
	Wait *struct {
		ID        string     `json:"id"`
		WaitingOn string     `json:"waitingOn"`
		WakeAt    time.Time  `json:"wakeAt"`
		Session   string     `json:"session"`
		EndedAt   *time.Time `json:"endedAt"`
	} `json:"declared_wait"`
}

func (r LegacyTaskRun) ID(issue string) string {
	if r.Record.ID != "" {
		return r.Record.ID
	}
	name := fmt.Sprintf("%s/%d/%s/%s/%d/%d", issue, r.Generation, r.Task, r.Kind, r.Place, r.Starts)
	return uuid.NewSHA1(legacyStepNamespace, []byte(name)).String()
}

type LegacyTaskClaim struct {
	Token                  string            `json:"token"`
	Session                string            `json:"session"`
	Generation             uint64            `json:"generation"`
	EndedAt                *time.Time        `json:"ended_at"`
	EndedGeneration        uint64            `json:"ended_generation"`
	Locator                *runtime.Locator  `json:"locator"`
	ReviewLaunchHead       string            `json:"review_launch_head"`
	ReviewLaunchGeneration uint64            `json:"review_launch_generation"`
	ReviewReportPlacement  *report.Placement `json:"review_report_placement,omitempty"`
}

type LegacyTaskSource struct {
	Runs         []LegacyTaskRun         `json:"runs"`
	Claims       []LegacyTaskClaim       `json:"claims"`
	Tasks        []LegacyTaskState       `json:"tasks"`
	Attestations []LegacyTaskAttestation `json:"attestations"`
}

type LegacyTaskBinding struct {
	Run     string
	Number  uint64
	Session string
	ID      string
	Retired bool
}

func ReadTaskWorkflowImport(ctx context.Context, pool TxPool, issue string) (TaskWorkflowImportStage, error) {
	return ReadOnly(ctx, pool, "read the staged task workflow", func(ctx context.Context, tx pgx.Tx) (TaskWorkflowImportStage, error) {
		var stage TaskWorkflowImportStage
		err := tx.QueryRow(ctx, `select import_id::text, generation, tasks, legacy, payload, imported_at is not null
			from task_workflow_imports where issue = $1`, issue).Scan(&stage.ID, &stage.Generation, &stage.Tasks, &stage.Legacy, &stage.Payload, &stage.Imported)
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		return stage, err
	})
}

func (s *Store) PendingTaskWorkflowImports(ctx context.Context, project string) ([]string, error) {
	return ReadOnly(ctx, s.pool, "read issues still owing task import or a report receipt", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select issue from task_workflow_imports i where project = $1 and
			(imported_at is null or exists (select 1 from task_workflow_import_reports r where r.issue = i.issue and r.receipt is null))
			order by issue`, project)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

func ReadLegacyTaskBindings(ctx context.Context, pool TxPool, issue string) ([]LegacyTaskBinding, error) {
	return ReadOnly(ctx, pool, "read earlier launch bindings", func(ctx context.Context, tx pgx.Tx) ([]LegacyTaskBinding, error) {
		rows, err := tx.Query(ctx, `select run::text, launch, session, binding_id::text, retired
			from workflow_report_launches where issue = $1 order by run, launch`, issue)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (LegacyTaskBinding, error) {
			var b LegacyTaskBinding
			err := row.Scan(&b.Run, &b.Number, &b.Session, &b.ID, &b.Retired)
			return b, err
		})
	})
}

func ReserveImportedTaskTeam(ctx context.Context, pool TxPool, issue string) (string, error) {
	var team string
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, issue); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select team_run::text from task_issue_custody where issue = $1`, issue).Scan(&team)
	})
	return team, err
}

func KeepTaskWorkflowImport(ctx context.Context, pool TxPool, issue string, stage TaskWorkflowImportStage, payload json.RawMessage) (json.RawMessage, error) {
	var kept json.RawMessage
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `update task_workflow_imports set payload = coalesce(payload, $3::jsonb)
			where issue = $1 and import_id = $2::uuid and (payload is not null or legacy = $4::jsonb)
			returning payload`, issue, stage.ID, payload, stage.Legacy).Scan(&kept)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskWorkflowImportSourceChanged
		}
		return err
	})
	return kept, err
}

type ImportedTaskProcess struct {
	claim.TaskLaunch
	claim.TaskLaunchProof
	Claim      string
	Session    string
	Generation uint64
	DeliveryID string
	Fenced     bool
	Locator    *runtime.Locator
}

func CompleteTaskWorkflowImport(ctx context.Context, pool TxPool, issue, id string, receipt json.RawMessage, processes []ImportedTaskProcess) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, p := range processes {
			if _, err := tx.Exec(ctx, `insert into task_agent_launches
				(issue, task_key, attempt, launch, binding_id, claim_token, session, process_generation, team_run, process_locator)
				values ($1, $2, $3::uuid, $4, $5::uuid, $6, case when $10 then '' else $7 end, $8, $9::uuid,
					coalesce((select locator from claims where token = $6 and issue = $1 and session = $7 and generation = $8),
						case when $10 then $11::jsonb end))
				on conflict (issue, attempt, launch) do nothing`, issue, p.Task, p.Attempt, p.Launch, p.BindingID,
				p.Claim, p.Session, int64(p.Generation), p.TeamRun, p.Fenced, p.Locator); err != nil {
				return err
			}
			if !p.Fenced && p.DeliveryID != "" {
				launch := storedTaskLaunch{DeliveryID: p.DeliveryID, TaskLaunch: p.TaskLaunch, TaskLaunchProof: p.TaskLaunchProof}
				if _, err := tx.Exec(ctx, `update pending_task_deliveries set task_launch = $3::jsonb
					where claim_token = $1 and delivery_id = $2 and confirmed_at is null and task_launch is null`,
					p.Claim, p.DeliveryID, launch); err != nil {
					return err
				}
			}
		}
		_, err := tx.Exec(ctx, `update task_workflow_imports set imported_at = clock_timestamp(), receipt = $3::jsonb
			where issue = $1 and import_id = $2::uuid and imported_at is null`, issue, id, receipt)
		return err
	})
}

type StagedTaskWorkflowReport struct {
	Attempt string
	Launch  uint64
	Session string
	Facts   report.Facts
}

func StageLegacyTaskWorkflowReport(ctx context.Context, pool TxPool, issue string, token claim.Token, session string, generation uint64, facts report.Facts) (bool, error) {
	var scoped bool
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var stage, tasks, sealed json.RawMessage
		var stagedGeneration int64
		err := tx.QueryRow(ctx, `select legacy, tasks, payload, generation from task_workflow_imports where issue = $1 for update`, issue).
			Scan(&stage, &tasks, &sealed, &stagedGeneration)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var source LegacyTaskSource
		if err := json.Unmarshal(stage, &source); err != nil {
			return err
		}
		claimIndex := -1
		for i, c := range source.Claims {
			if c.Token == string(token) && c.Session == session && c.Generation == generation && session != "" && generation > 0 {
				claimIndex = i
				break
			}
		}
		if claimIndex < 0 {
			return nil
		}
		var selected *LegacyTaskRun
		for i := range source.Runs {
			run := &source.Runs[i]
			if run.State != "open" || run.Claim != string(token) || run.Starts < 1 {
				continue
			}
			if run.Role == string(claim.RoleReviewer) && run.Generation != stagedGeneration {
				continue
			}
			if selected != nil {
				return fmt.Errorf("more than one retained run uses claim %s", token)
			}
			selected = run
		}
		if selected == nil {
			return nil
		}
		scoped = true
		attempt := selected.ID(issue)
		facts.Summary = lineending.ToLF(facts.Summary)
		facts.Body = lineending.ToLF(facts.Body)
		if refusal := validateLegacyTaskReport(selected, facts); refusal != nil {
			return &InvalidLegacyTaskReport{Refusal: refusal}
		}
		var replaced bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from task_agent_launches
			where issue = $1 and claim_token = $2 and session = $3 and process_generation = $4
			and ended_at is null and attempt <> $5::uuid)`, issue, token, session, int64(generation), attempt).Scan(&replaced); err != nil {
			return err
		}
		if replaced {
			return ErrLegacyTaskReportNotCurrent
		}
		if selected.Role == string(claim.RoleReviewer) {
			if err := retainReviewPlacement(ctx, tx, issue, attempt, selected, source.Claims[claimIndex], claimIndex, sealed, facts); err != nil {
				return err
			}
			if err := source.RequireRetainedReviewCoverage(tasks, *selected, facts.Commit); err != nil {
				return legacyReviewConflict("HANDOFF_REVIEW_INPUT_UNCOVERED", err.Error()+"; no task report was staged and no GitHub review changed")
			}
			if err := source.RequireFrozenReviewCoverage(sealed, issue, attempt, *selected, facts.Commit); err != nil {
				return legacyReviewConflict("HANDOFF_REVIEW_INPUT_UNCOVERED", err.Error()+"; no task report was staged and no GitHub review changed")
			}
		}
		body, err := json.Marshal(facts)
		if err != nil {
			return err
		}
		var same bool
		err = tx.QueryRow(ctx, `insert into task_workflow_import_reports as kept (issue, attempt, launch, session, facts)
			values ($1, $2::uuid, $3, $4, $5::jsonb)
			on conflict (issue, attempt, launch) do update set session = kept.session
			returning kept.session = $4 and kept.facts = $5::jsonb`, issue, attempt, int64(generation), session, body).Scan(&same)
		if err == nil && !same {
			return ErrLegacyTaskReportChanged
		}
		return err
	})
	return scoped, err
}

func validateLegacyTaskReport(run *LegacyTaskRun, facts report.Facts) *report.Refusal {
	role := claim.Role(run.Role)
	if role != claim.RoleReviewer {
		return report.Validate(run.Role, claim.IsPlanRoleName(role), facts)
	}
	switch {
	case facts.Verdict != "pass" && facts.Verdict != "fail":
		return &report.Refusal{Code: "REVIEW_VERDICT_REQUIRED", Message: "the retained reviewer report requires a verdict of pass or fail; nothing was recorded"}
	case facts.ReturnTo != nil && *facts.ReturnTo > 0:
		return &report.Refusal{Code: "RETURN_TO_ROLE_FORBIDDEN", Message: "a retained reviewer report cannot choose a positional return; send it again without returnTo; nothing was recorded"}
	case facts.Commit != "" && !commitid.Valid(facts.Commit):
		return &report.Refusal{Code: "HANDOFF_COMMIT_INVALID", Message: "the reviewer report must name a full commit; nothing was recorded"}
	}
	withoutVerdict := facts
	withoutVerdict.Verdict = ""
	return report.Validate(run.Role, false, withoutVerdict)
}

func ReadTaskWorkflowReports(ctx context.Context, pool TxPool, issue string) ([]StagedTaskWorkflowReport, error) {
	return ReadOnly(ctx, pool, "read legacy reports without Dispatch receipts", func(ctx context.Context, tx pgx.Tx) ([]StagedTaskWorkflowReport, error) {
		rows, err := tx.Query(ctx, `select attempt::text, launch, session, facts from task_workflow_import_reports
			where issue = $1 and receipt is null order by attempt, launch`, issue)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (StagedTaskWorkflowReport, error) {
			var r StagedTaskWorkflowReport
			err := row.Scan(&r.Attempt, &r.Launch, &r.Session, &r.Facts)
			return r, err
		})
	})
}

func CompleteTaskWorkflowReport(ctx context.Context, pool TxPool, issue string, staged StagedTaskWorkflowReport, receipt report.Receipt) error {
	if !receipt.ForLaunch(issue, staged.Attempt, staged.Launch, staged.Session) {
		return fmt.Errorf("Dispatch returned another report identity for %s launch %d", staged.Attempt, staged.Launch)
	}
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update task_workflow_import_reports set receipt = $4::jsonb where
			issue = $1 and attempt = $2::uuid and launch = $3 and receipt is null`, issue, staged.Attempt, int64(staged.Launch), receipt)
		return err
	})
}
