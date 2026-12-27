package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var ErrRetainedTaskInput = errors.New("the retained task input cannot be identified")
var ErrLegacyTaskReportChanged = errors.New("the original launch already has different report facts")
var ErrLegacyTaskReportNotCurrent = errors.New("the claim no longer serves the imported launch")
var ErrTaskWorkflowImportSourceChanged = errors.New("the retained task workflow changed before the import was sealed")

type InvalidLegacyTaskReport struct {
	Refusal *report.Refusal
}

func (e *InvalidLegacyTaskReport) Error() string { return e.Refusal.Message }

var legacyStepNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))

type TaskWorkflowImportStage struct {
	PendingRun     string
	PendingRequest json.RawMessage
	ID             string
	Generation     int64
	Tasks          json.RawMessage
	Legacy         json.RawMessage
	PreparedBasis  json.RawMessage
	Payload        json.RawMessage
	Imported       bool
}

type LegacyTaskRun struct {
	Generation  int64      `json:"generation"`
	Task        string     `json:"task"`
	BlockID     string     `json:"block_id"`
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
	Token             string           `json:"token"`
	Session           string           `json:"session"`
	Generation        uint64           `json:"generation"`
	Role              string           `json:"role"`
	State             string           `json:"state"`
	Locator           *json.RawMessage `json:"locator"`
	EndedAt           *time.Time       `json:"ended_at"`
	EndedGeneration   uint64           `json:"ended_generation"`
	ServingGeneration int64            `json:"serving_generation"`
	ServedEntry       int64            `json:"served_entry"`
	RoleEntries       map[string]struct {
		Served int64 `json:"served"`
	} `json:"role_entries"`
}

func (c LegacyTaskClaim) live() bool {
	return c.Token != "" && c.Session != "" && c.Generation > 0 && c.EndedGeneration != c.Generation &&
		c.State != "failed" && c.State != "retired"
}

type LegacyTaskDelivery struct {
	Claim                string     `json:"claim_token"`
	ID                   string     `json:"delivery_id"`
	Generation           int64      `json:"generation"`
	Entry                int64      `json:"entry"`
	PhaseAssignmentEntry int64      `json:"phase_assignment_entry"`
	Role                 string     `json:"role"`
	PlanTask             string     `json:"plan_task"`
	NewsOnly             bool       `json:"news_only"`
	CheckLook            int        `json:"check_look"`
	RetroRun             int64      `json:"retro_run"`
	QueuedAt             *time.Time `json:"queued_at"`
	DeliveredAt          *time.Time `json:"delivered_at"`
	ConfirmedAt          *time.Time `json:"confirmed_at"`
}

func (d LegacyTaskDelivery) namesRun(run LegacyTaskRun, role string) bool {
	return !d.NewsOnly && d.CheckLook == 0 && d.RetroRun == 0 && d.ID != "" && run.Entry > 0 &&
		d.Claim == run.Claim && d.Generation == run.Generation && cmp.Or(d.Entry, d.PhaseAssignmentEntry) == run.Entry &&
		(cmp.Or(d.Role, role) == "" || cmp.Or(d.Role, role) == run.Role) && (d.PlanTask == "" || d.PlanTask == run.Task)
}

type LegacyTaskState struct {
	Task          string `json:"task"`
	BlockID       string `json:"block_id"`
	Generation    int64  `json:"generation"`
	State         string `json:"state"`
	PassedHead    string `json:"passed_head"`
	EndedUnmerged bool   `json:"ended_unmerged"`
	JoinReported  []int  `json:"join_reported"`
	JoinReturnTo  int    `json:"join_return_to"`
}

type LegacyTaskSource struct {
	Runs       []LegacyTaskRun      `json:"runs"`
	Claims     []LegacyTaskClaim    `json:"claims"`
	Tasks      []LegacyTaskState    `json:"tasks"`
	Deliveries []LegacyTaskDelivery `json:"deliveries"`
	Outbox     json.RawMessage      `json:"outbox"`

	endedReportsNormalized bool
}

// Keep the archived field types so malformed positional records cannot authorize imports.
type legacyStepCompletion struct {
	ID         string  `json:"id"`
	Task       string  `json:"task"`
	Step       int     `json:"step"`
	Kind       string  `json:"kind"`
	Role       string  `json:"role"`
	Type       string  `json:"type"`
	Agent      string  `json:"agent"`
	Generation uint64  `json:"generation"`
	Reportable bool    `json:"reportable"`
	Session    *string `json:"session"`
	Model      *string `json:"model"`
	SetModel   *string `json:"set_model"`
	Answers    *[]struct {
		Model string `json:"model"`
		Calls uint64 `json:"calls"`
	} `json:"answers"`
	Profile      *string    `json:"profile"`
	StartedAt    *time.Time `json:"started_at"`
	EndedAt      *time.Time `json:"ended_at"`
	Result       *string    `json:"result"`
	ReturnedTo   *int       `json:"returned_to"`
	Report       *string    `json:"report"`
	StartCommit  *string    `json:"startCommit"`
	EndCommit    *string    `json:"endCommit"`
	Rating       int        `json:"rating"`
	RatingReason string     `json:"rating_reason"`
	Experiment   string     `json:"experiment"`
	Variant      string     `json:"variant"`
	*LegacyCompletionPull
}

// LegacyCompletionPull is the optional pull identity flattened into a stored step record.
type LegacyCompletionPull struct {
	Repo   string `json:"repo"`
	Number int    `json:"pull_request"`
}

// WithEndedReports recovers exact pending positional completions in the decoded import source.
func (s LegacyTaskSource) WithEndedReports(issue string) (LegacyTaskSource, error) {
	if s.endedReportsNormalized || len(s.Outbox) == 0 {
		return s, nil
	}
	var rows []struct {
		ID             int64
		Kind           string
		Issue          string
		Payload        json.RawMessage
		Attempts       int
		NextAt         time.Time
		LastError      string
		CreatedAt      time.Time
		LeaseToken     string
		LeaseUntil     *time.Time
		HeldByPause    int64
		AwaitsPodSince *time.Time
		StateSeq       int64
		StateAt        time.Time
		StateTx        int64
		FirstPublish   *struct {
			Message   string `json:"message"`
			Payload   string `json:"payload"`
			DedupeKey string `json:"dedupe_key"`
		}
	}
	if err := json.Unmarshal(s.Outbox, &rows); err != nil {
		return LegacyTaskSource{}, fmt.Errorf("decode retained completion outbox of %s: %w", issue, err)
	}
	type completion struct {
		legacyStepCompletion
		ambiguous bool
	}
	ended := make(map[string]completion)
	for _, row := range rows {
		if row.Kind != "step_record" || row.Issue != issue {
			continue
		}
		var write legacyStepCompletion
		if json.Unmarshal(row.Payload, &write) != nil || write.ID == "" || write.EndedAt == nil || write.Result == nil {
			continue
		}
		if prior, found := ended[write.ID]; found &&
			(prior.ambiguous || *prior.Result != *write.Result || legacyText(prior.EndCommit) != legacyText(write.EndCommit) ||
				legacyText(prior.Report) != legacyText(write.Report) || legacyText(prior.Session) != legacyText(write.Session) ||
				!sameLegacyReturn(prior.ReturnedTo, write.ReturnedTo) ||
				!sameLegacyPull(prior.LegacyCompletionPull, write.LegacyCompletionPull)) {
			ended[write.ID] = completion{legacyStepCompletion: write, ambiguous: true}
			continue
		}
		ended[write.ID] = completion{legacyStepCompletion: write}
	}
	runs := slices.Clone(s.Runs)
	for i := range runs {
		run := &runs[i]
		write, found := ended[run.Record.ID]
		if !found || write.ambiguous || run.State != "ended" || run.Kind != "step" || run.Record.Result != "" ||
			run.StartedAt == nil || write.StartedAt == nil || run.StartedAt.UnixMicro() != write.StartedAt.UnixMicro() ||
			write.EndedAt.Before(*run.StartedAt) || write.Generation != uint64(run.Generation) ||
			write.Task != run.Task || write.Kind != run.Kind || write.Step != run.Place || write.Role != run.Role ||
			write.Agent != run.Claim || (*write.Result != "passed" && (*write.Result != "failed" || run.Role != "tester")) || write.EndCommit == nil ||
			!commitid.Valid(run.EndCommit) || *write.EndCommit != run.EndCommit {
			continue
		}
		if target := write.LegacyCompletionPull; target != nil {
			known := run.PRRepo != "" || run.PRNumber != 0
			if target.Number <= 0 || target.Repo == "" ||
				known && !sameLegacyPull(target, &LegacyCompletionPull{Repo: run.PRRepo, Number: run.PRNumber}) {
				continue
			}
			run.PRNumber, run.PRRepo = target.Number, target.Repo
		}
		run.Record.EndedAt, run.Record.Result, run.Record.EndCommit = write.EndedAt, *write.Result, *write.EndCommit
		run.Record.ReturnTo = write.ReturnedTo
		run.Record.Session, run.Record.Model, run.Record.Report = legacyText(write.Session), legacyText(write.Model), legacyText(write.Report)
	}
	s.Runs = runs
	s.endedReportsNormalized = true
	return s, nil
}

func sameLegacyReturn(a, b *int) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func legacyText(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func sameLegacyPull(a, b *LegacyCompletionPull) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Number == b.Number && strings.EqualFold(a.Repo, b.Repo)
}

type LegacyTaskBinding struct {
	Run     string
	Number  uint64
	Claim   string
	Session string
	ID      string
	Given   bool
	Retired bool
}

func (s LegacyTaskSource) open(run LegacyTaskRun) bool {
	if run.State != "open" || run.Starts < 1 {
		return false
	}
	for _, task := range s.Tasks {
		if run.Kind == "step" && task.Generation == run.Generation && task.Task == run.Task &&
			(run.BlockID == "" || task.BlockID == "" || run.BlockID == task.BlockID) &&
			(task.State == "stopped" || task.State == "done") {
			return false
		}
	}
	return true
}

func (s LegacyTaskSource) DeliveryForRun(run LegacyTaskRun) *LegacyTaskDelivery {
	var role string
	for _, c := range s.Claims {
		if c.Token == run.Claim {
			role = c.Role
			break
		}
	}
	for i := range s.Deliveries {
		if s.Deliveries[i].namesRun(run, role) {
			return &s.Deliveries[i]
		}
	}
	return nil
}

func (s LegacyTaskSource) QueuedTaskRuns(issue string) (map[string]LegacyTaskDelivery, error) {
	queued := make(map[string]LegacyTaskDelivery)
	seen := make(map[string]string)
	for _, run := range s.Runs {
		if !s.open(run) {
			continue
		}
		d := s.DeliveryForRun(run)
		if d == nil || d.QueuedAt == nil || d.ConfirmedAt != nil || d.DeliveredAt != nil {
			continue
		}
		id := run.ID(issue)
		if previous, ok := seen[d.ID]; ok && previous != id {
			return nil, fmt.Errorf("%w: delivery %s of %s names runs %s and %s", ErrRetainedTaskInput, d.ID, issue, previous, id)
		}
		seen[d.ID] = id
		queued[id] = *d
	}
	return queued, nil
}

func (s LegacyTaskSource) servedRun(c LegacyTaskClaim, run LegacyTaskRun) (known, matches bool) {
	for _, d := range s.Deliveries {
		if d.Claim == c.Token && !d.NewsOnly && d.ConfirmedAt != nil {
			return true, d.namesRun(run, c.Role)
		}
	}
	entry := c.ServedEntry
	if c.Role != "" && c.Role != run.Role {
		entry = c.RoleEntries[run.Role].Served
	}
	if c.ServingGeneration > 0 && entry > 0 {
		return true, c.ServingGeneration == run.Generation && entry == run.Entry
	}
	return false, false
}

func (s LegacyTaskSource) LiveTaskLaunches(issue string, generation int64, bindings []LegacyTaskBinding) (map[string]LegacyTaskBinding, error) {
	queued, err := s.QueuedTaskRuns(issue)
	if err != nil {
		return nil, err
	}
	live := make(map[string]LegacyTaskBinding)
	for _, c := range s.Claims {
		if !c.live() {
			continue
		}
		var held LegacyTaskBinding
		var unknown []LegacyTaskRun
		for _, run := range s.Runs {
			if run.Claim != c.Token || !s.open(run) {
				continue
			}
			if run.Kind == "merge" && c.State == "queued" && c.Locator == nil {
				continue
			}
			id := run.ID(issue)
			known, served := s.servedRun(c, run)
			var bound LegacyTaskBinding
			var recorded bool
			for _, binding := range bindings {
				if binding.Run != id || !binding.Given {
					continue
				}
				recorded = true
				if binding.Claim == c.Token && binding.Session == c.Session && binding.Number == c.Generation && !binding.Retired {
					bound = binding
				}
			}
			_, waiting := queued[id]
			if known && !served || recorded && bound.Run == "" || waiting && !served {
				continue
			}
			if !served && bound.Run == "" {
				unknown = append(unknown, run)
				continue
			}
			if held.Run != "" {
				return nil, fmt.Errorf("%w: session %s of %s still names runs %s and %s", ErrRetainedTaskInput, c.Session, issue, held.Run, id)
			}
			held = bound
			if held.Run == "" {
				held = LegacyTaskBinding{Run: id, Claim: c.Token, Number: c.Generation, Session: c.Session}
			}
		}
		if held.Run == "" && len(unknown) > 0 {
			if len(unknown) != 1 || unknown[0].Generation != generation || c.Role != "" {
				return nil, fmt.Errorf("%w: session %s of %s has no exact binding or served entry for run %s (%d candidates)", ErrRetainedTaskInput, c.Session, issue, unknown[0].ID(issue), len(unknown))
			}
			held = LegacyTaskBinding{Run: unknown[0].ID(issue), Claim: c.Token, Number: c.Generation, Session: c.Session}
		}
		if held.Run != "" {
			if _, duplicate := live[held.Run]; duplicate {
				return nil, fmt.Errorf("%w: run %s of %s has two serving claims", ErrRetainedTaskInput, held.Run, issue)
			}
			live[held.Run] = held
		}
	}
	return live, nil
}

func ReadTaskWorkflowImport(ctx context.Context, pool TxPool, issue string) (TaskWorkflowImportStage, error) {
	return ReadOnly(ctx, pool, "read the staged task workflow", func(ctx context.Context, tx pgx.Tx) (TaskWorkflowImportStage, error) {
		var stage TaskWorkflowImportStage
		err := tx.QueryRow(ctx, `select import_id::text, generation, tasks, legacy, payload, imported_at is not null,
			coalesce(pending_run::text, ''), pending_request from task_workflow_recovery where issue = $1`, issue).
			Scan(&stage.ID, &stage.Generation, &stage.Tasks, &stage.Legacy, &stage.Payload, &stage.Imported, &stage.PendingRun, &stage.PendingRequest)
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		return stage, err
	})
}

func (s *Store) PendingTaskWorkflowImports(ctx context.Context, project string) ([]string, error) {
	return ReadOnly(ctx, s.pool, "read issues still owing task import or a report receipt", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select issue from task_workflow_imports i where project = $1 and
			(imported_at is null or exists (select 1 from task_workflow_import_reports r where r.issue = i.issue and r.receipt is null)
				or exists (select from task_workflow_continuations c where c.issue = i.issue and c.receipt is null))
			order by issue`, project)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

func ReadLegacyTaskBindings(ctx context.Context, pool TxPool, issue string) ([]LegacyTaskBinding, error) {
	return ReadOnly(ctx, pool, "read earlier launch bindings", func(ctx context.Context, tx pgx.Tx) ([]LegacyTaskBinding, error) {
		return readLegacyTaskBindings(ctx, tx, issue)
	})
}

func readLegacyTaskBindings(ctx context.Context, tx pgx.Tx, issue string) ([]LegacyTaskBinding, error) {
	rows, err := tx.Query(ctx, `select run::text, launch, claim, session, binding_id::text, coalesce(given, false), retired
		from workflow_report_launches where issue = $1 order by run, launch`, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (LegacyTaskBinding, error) {
		var b LegacyTaskBinding
		err := row.Scan(&b.Run, &b.Number, &b.Claim, &b.Session, &b.ID, &b.Given, &b.Retired)
		return b, err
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
	seal := func(ctx context.Context, tx pgx.Tx) error {
		kept = nil
		if len(stage.PreparedBasis) != 0 {
			if err := tx.QueryRow(ctx, `select payload from task_workflow_imports
				where issue = $1 and import_id = $2::uuid for update`, issue, stage.ID).Scan(&kept); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrTaskWorkflowImportSourceChanged
				}
				return err
			}
			if kept != nil {
				return nil
			}
			current, err := readTaskImportPreparedBasis(ctx, tx, issue, stage.Generation, true)
			if err != nil {
				return err
			}
			if !bytes.Equal(current, stage.PreparedBasis) {
				return fmt.Errorf("%w: stale_inputs for %s", ErrTaskWorkflowImportSourceChanged, issue)
			}
		}
		err := tx.QueryRow(ctx, `update task_workflow_imports set payload = coalesce(payload, $3::jsonb)
			where issue = $1 and import_id = $2::uuid and
				(payload is not null or (legacy = $4::jsonb and tasks = $5::jsonb and generation = $6))
			returning payload`, issue, stage.ID, payload, stage.Legacy, stage.Tasks, stage.Generation).Scan(&kept)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskWorkflowImportSourceChanged
		}
		return err
	}
	if len(stage.PreparedBasis) == 0 {
		err := Transact(ctx, pool, seal)
		return kept, err
	}
	var basis struct {
		Issue struct {
			Tree string `json:"tree"`
		} `json:"issue"`
	}
	if err := json.Unmarshal(stage.PreparedBasis, &basis); err != nil || basis.Issue.Tree == "" {
		return nil, ErrTaskWorkflowImportSourceChanged
	}
	err := TransactScoped(ctx, pool, "seal the prepared task import under its legacy tree", treelock.ForTrees(basis.Issue.Tree), seal)
	return kept, err
}

type ImportedTaskProcess struct {
	claim.TaskLaunch
	claim.TaskLaunchProof
	Claim      string
	Session    string
	Generation uint64
	DeliveryID string
}

func CompleteTaskWorkflowImport(ctx context.Context, pool TxPool, issue, id string, receipt json.RawMessage, processes []ImportedTaskProcess) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, p := range processes {
			if _, err := tx.Exec(ctx, `insert into task_agent_launches
				(issue, task_key, attempt, launch, binding_id, claim_token, session, process_generation, team_run, process_locator)
				values ($1, $2, $3::uuid, $4, $5::uuid, $6, $7, $8, $9::uuid,
					(select locator from claims where token = $6 and issue = $1 and session = $7 and generation = $8))
				on conflict (issue, attempt, launch) do nothing`, issue, p.Task, p.Attempt, p.Launch, p.BindingID,
				p.Claim, p.Session, int64(p.Generation), p.TeamRun); err != nil {
				return err
			}
			if p.DeliveryID != "" {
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

type legacyImportStep struct {
	ID         string `json:"id"`
	BlockID    string `json:"block_id"`
	Role       string `json:"role"`
	Agent      string `json:"agent"`
	Generation int64  `json:"generation"`
	LegacyTask string `json:"legacy_task"`
	Place      int    `json:"legacy_place"`
	Stopped    bool   `json:"stopped"`
}

func (s LegacyTaskSource) SelectedTaskForRun(issue string, tasks json.RawMessage, issueGeneration int64, run LegacyTaskRun) (id string, stopped bool, err error) {
	var steps []legacyImportStep
	if err := json.Unmarshal(tasks, &steps); err != nil {
		return "", false, fmt.Errorf("decode selected steps of %s: %w", issue, err)
	}
	var generation int64
	for _, step := range steps {
		generation = max(generation, step.Generation)
	}
	block := run.BlockID
	if block == "" {
		for _, task := range s.Tasks {
			if task.Generation == run.Generation && task.Task == run.Task {
				block = task.BlockID
				break
			}
		}
	}
	blocks := make(map[string]string)
	for _, step := range steps {
		if step.Generation == generation && step.BlockID != "" {
			blocks[step.LegacyTask] = step.BlockID
		}
	}
	for _, step := range steps {
		if step.Generation != generation || step.Place != run.Place ||
			step.Role != run.Role && !(run.Role == "architect" && step.Agent == "owner") {
			continue
		}
		if block != "" {
			if blocks[step.LegacyTask] != block {
				continue
			}
		} else if run.Generation != issueGeneration || step.LegacyTask != run.Task {
			continue
		}
		if id != "" {
			return "", false, fmt.Errorf("%w: run %s of %s matches selected steps %s and %s", ErrRetainedTaskInput, run.ID(issue), issue, id, step.ID)
		}
		id, stopped = step.ID, step.Stopped
	}
	if id == "" {
		return "", false, fmt.Errorf("%w: run %s of %s (%s, generation %d, place %d) has no matching selected step", ErrRetainedTaskInput, run.ID(issue), issue, run.Task, run.Generation, run.Place)
	}
	return id, stopped, nil
}

type StagedTaskWorkflowReport struct {
	Attempt string
	Launch  uint64
	Session string
	Facts   report.Facts
}

func StageLegacyTaskWorkflowReport(ctx context.Context, pool TxPool, issue string, token claim.Token, session string, generation uint64, facts report.Facts) (bool, error) {
	return stageLegacyTaskWorkflowReport(ctx, pool, issue, token, session, generation, LegacyReviewReplay{}, facts)
}

type LegacyReviewReplay struct {
	Session    string
	Generation uint64
	Entry      int64
}

func StageResumedLegacyTaskWorkflowReport(ctx context.Context, pool TxPool, issue string, token claim.Token, session string, generation uint64, prior LegacyReviewReplay, facts report.Facts) (bool, error) {
	return stageLegacyTaskWorkflowReport(ctx, pool, issue, token, session, generation, prior, facts)
}

func stageLegacyTaskWorkflowReport(ctx context.Context, pool TxPool, issue string, token claim.Token, session string, generation uint64, prior LegacyReviewReplay, facts report.Facts) (bool, error) {
	var scoped bool
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var legacy, tasks, payload json.RawMessage
		var issueGeneration int64
		err := tx.QueryRow(ctx, `select r.legacy, r.tasks,
			case when r.pending_run is null then r.payload end, r.generation
			from task_workflow_imports i join task_workflow_recovery r using (issue) where i.issue = $1 for update of i`, issue).
			Scan(&legacy, &tasks, &payload, &issueGeneration)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var source LegacyTaskSource
		if err := json.Unmarshal(legacy, &source); err != nil {
			return err
		}
		var hasClaim bool
		for _, c := range source.Claims {
			if c.live() && c.Token == string(token) && c.Session == session && c.Generation == generation {
				hasClaim = true
				break
			}
		}
		replay := !hasClaim && prior.Session != "" && prior.Entry > 0
		if replay {
			for _, c := range source.Claims {
				if c.live() && c.Token == string(token) && c.Session == prior.Session && c.Generation < generation {
					session, generation, hasClaim = c.Session, c.Generation, true
					break
				}
			}
		}
		if !hasClaim {
			return nil
		}
		var attempt string
		if len(payload) == 0 {
			bindings, err := readLegacyTaskBindings(ctx, tx, issue)
			if err != nil {
				return err
			}
			live, err := source.LiveTaskLaunches(issue, issueGeneration, bindings)
			if err != nil {
				return err
			}
			for id, held := range live {
				if held.Claim == string(token) && held.Session == session && held.Number == generation {
					attempt = id
					break
				}
			}
		} else {
			attempt, err = retainedReportAttempt(payload, issue, session, generation, string(token))
			if err != nil {
				return err
			}
		}
		if attempt == "" {
			return nil
		}
		var selected *LegacyTaskRun
		for i := range source.Runs {
			run := &source.Runs[i]
			if run.Claim == string(token) && source.open(*run) && run.ID(issue) == attempt {
				selected = run
				break
			}
		}
		if selected == nil {
			return nil
		}
		if replay && (selected.Role != string(claim.RoleReviewer) || selected.Entry != prior.Entry ||
			selected.Generation != int64(prior.Generation) || selected.Generation != issueGeneration) {
			return ErrLegacyTaskReportNotCurrent
		}
		if len(payload) == 0 && selected.Kind == "step" {
			_, stopped, err := source.SelectedTaskForRun(issue, tasks, issueGeneration, *selected)
			if err != nil || stopped {
				return err
			}
		}
		scoped = true
		facts.Summary = lineending.ToLF(facts.Summary)
		facts.Body = lineending.ToLF(facts.Body)
		if selected.Role == string(claim.RoleReviewer) && selected.Entry > 0 && commitid.Valid(facts.Commit) {
			pull, err := importedSideReview(ctx, tx, issue, token, session, *selected, facts.Commit)
			if err != nil {
				return err
			}
			facts.PullRequest = pull
		}
		toValidate := facts
		if facts.PullRequest != nil {
			if (facts.Verdict != "" && facts.Verdict != "pass" && facts.Verdict != "fail") || facts.ReturnTo != nil || len(facts.FailedTasks) != 0 {
				return &InvalidLegacyTaskReport{Refusal: &report.Refusal{Code: "REVIEW_REPORT_INVALID", Message: "an assigned side review records its verdict without returning or failing the task's inputs"}}
			}
			toValidate.Verdict = ""
		}
		if refusal := report.Validate(selected.Role, claim.IsPlanRoleName(claim.Role(selected.Role)), toValidate); refusal != nil {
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
		body, err := json.Marshal(facts)
		if err != nil {
			return err
		}
		if replay {
			if facts.PullRequest == nil {
				return ErrLegacyTaskReportNotCurrent
			}
			var same bool
			err := tx.QueryRow(ctx, `select session = $4 and facts = $5::jsonb from task_workflow_import_reports
				where issue = $1 and attempt = $2::uuid and launch = $3`, issue, attempt, int64(generation), session, body).Scan(&same)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrLegacyTaskReportNotCurrent
			}
			if err == nil && !same {
				return ErrLegacyTaskReportChanged
			}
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

func importedSideReview(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, session string, run LegacyTaskRun, head string) (*report.ResultPullRequest, error) {
	rows, err := tx.Query(ctx, `select distinct lower(repo), number from submitted_reviews
		where issue = $1 and claim = $2 and session = $3 and entry = $4 and head = $5
		  and assigned and review_id is not null and number <> $6
		  and ($7::timestamptz is null or recorded_at >= $7)`,
		issue, token, session, run.Entry, head, run.PRNumber, run.StartedAt)
	if err != nil {
		return nil, err
	}
	pull, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (*report.ResultPullRequest, error) {
		var pull report.ResultPullRequest
		err := row.Scan(&pull.Repository, &pull.Number)
		return &pull, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if errors.Is(err, pgx.ErrTooManyRows) {
		return nil, fmt.Errorf("%w: more than one assigned pull was reviewed at %s", ErrLegacyTaskReportNotCurrent, head)
	}
	return pull, err
}

func retainedReportAttempt(payload json.RawMessage, issue, session string, generation uint64, token string) (string, error) {
	var saved struct {
		Attempts []struct {
			ID       string `json:"id"`
			Current  bool   `json:"current"`
			Launches []struct {
				Number  uint64 `json:"number"`
				Session string `json:"session"`
				Agent   string `json:"agent_key"`
				Retired bool   `json:"retired"`
			} `json:"launches"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(payload, &saved); err != nil {
		return "", fmt.Errorf("decode the saved task import of %s: %w", issue, err)
	}
	var id string
	for _, attempt := range saved.Attempts {
		if !attempt.Current {
			continue
		}
		for _, launch := range attempt.Launches {
			if launch.Retired || launch.Session != session || launch.Number != generation || launch.Agent != token {
				continue
			}
			if id != "" && id != attempt.ID {
				return "", fmt.Errorf("%w: the import of %s gives session %s both %s and %s", ErrRetainedTaskInput, issue, session, id, attempt.ID)
			}
			id = attempt.ID
		}
	}
	return id, nil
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
	if staged.Facts.PullRequest != nil && receipt.Status == report.Historical {
		if !receipt.Facts.SameAs(staged.Facts) {
			return fmt.Errorf("Dispatch returned different facts for the assigned review of %s", issue)
		}
		return completeAssignedReviewReport(ctx, pool, issue, staged, receipt)
	}
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update task_workflow_import_reports set receipt = $4::jsonb where
			issue = $1 and attempt = $2::uuid and launch = $3 and receipt is null`, issue, staged.Attempt, int64(staged.Launch), receipt)
		return err
	})
}

func completeAssignedReviewReport(ctx context.Context, pool TxPool, issue string, staged StagedTaskWorkflowReport, receipt report.Receipt) error {
	return TransactScoped(ctx, pool, "finish an assigned side review", treelock.ForIssues(issue), func(ctx context.Context, tx pgx.Tx) error {
		var legacy json.RawMessage
		if err := tx.QueryRow(ctx, `select legacy from task_workflow_imports where issue = $1 for update`, issue).Scan(&legacy); err != nil {
			return err
		}
		var source LegacyTaskSource
		if err := json.Unmarshal(legacy, &source); err != nil {
			return err
		}
		for _, run := range source.Runs {
			if run.Kind != "step" || run.Role != string(claim.RoleReviewer) || run.ID(issue) != staged.Attempt {
				continue
			}
			if _, err := tx.Exec(ctx, `update step_starts set run = 'ended', end_commit = $8
				where issue = $1 and generation = $2 and task = $3 and kind = 'step'
				  and attempt = row($4::integer, $5::bigint)::retained_attempt and claim = $6 and entry = $7 and run = 'open'`,
				issue, run.Generation, run.Task, run.Place, run.Starts, run.Claim, run.Entry, receipt.Commit); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update task_workflow_import_reports set receipt = $4::jsonb
				where issue = $1 and attempt = $2::uuid and launch = $3 and receipt is null`,
				issue, staged.Attempt, int64(staged.Launch), receipt)
			return err
		}
		return fmt.Errorf("the historical report of %s names no imported reviewer entry", issue)
	})
}

// KeepTaskContinuation freezes the earlier writer's launch before Dispatch can receive it.
func KeepTaskContinuation(ctx context.Context, pool TxPool, issue string, stage TaskWorkflowImportStage, request json.RawMessage) (json.RawMessage, error) {
	var kept json.RawMessage
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `update task_workflow_continuations c set request = coalesce(c.request, $4::jsonb)
			from task_workflow_imports i where i.issue = $1 and i.import_id = $2::uuid and c.issue = i.issue
			and c.run = $3::uuid and i.imported_at is not null and c.legacy = $5::jsonb returning c.request`,
			issue, stage.ID, stage.PendingRun, request, stage.Legacy).Scan(&kept)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskWorkflowImportSourceChanged
		}
		return err
	})
	return kept, err
}

// CompleteTaskContinuation binds the existing process to the continued attempt and records its receipt atomically.
func CompleteTaskContinuation(ctx context.Context, pool TxPool, issue string, stage TaskWorkflowImportStage, p *ImportedTaskProcess, receipt json.RawMessage) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var same bool
		err := tx.QueryRow(ctx, `update task_workflow_continuations c set receipt = coalesce(c.receipt, $5::jsonb)
			from task_workflow_imports i where i.issue = $1 and i.import_id = $2::uuid and c.issue = i.issue
			and c.run = $3::uuid and c.request = $4::jsonb returning c.receipt = $5::jsonb`,
			issue, stage.ID, stage.PendingRun, stage.PendingRequest, receipt).Scan(&same)
		if err != nil {
			return err
		}
		if !same {
			return ErrTaskWorkflowImportSourceChanged
		}
		if p == nil {
			return nil
		}
		if p.Attempt != stage.PendingRun || p.Issue != issue || p.Generation != p.Launch {
			return ErrTaskWorkflowImportSourceChanged
		}
		tag, err := tx.Exec(ctx, `insert into task_agent_launches as kept
			(issue, task_key, attempt, launch, binding_id, claim_token, session, process_generation, team_run, process_locator)
			select $1, $2, $3::uuid, $4, $5::uuid, $6, $7, $4, $8::uuid, c.locator
			from claims c join task_issue_custody t on t.issue = c.issue and t.team_run = $8::uuid
			where c.issue = $1 and c.token = $6 and c.session = $7 and c.generation = $4
			and not exists (select from task_agent_launches active where active.issue = $1 and active.attempt <> $3::uuid
				and active.ended_at is null and (active.task_key = $2 or active.claim_token = $6 and active.process_generation = $4))
			on conflict (issue, attempt, launch) do update set binding_id = kept.binding_id
			where (kept.task_key, kept.binding_id, kept.claim_token, kept.session, kept.process_generation, kept.team_run)
				= ($2, $5::uuid, $6, $7, $4, $8::uuid)`, issue, p.Task, p.Attempt, int64(p.Launch), p.BindingID, p.Claim, p.Session, p.TeamRun)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrTaskWorkflowImportSourceChanged
		}
		return nil
	})
}
