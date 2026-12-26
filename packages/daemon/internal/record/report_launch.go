package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type ReportLaunch struct {
	Issue       string
	Run         string
	Launch      uint64
	Claim       string
	Role        string
	Session     string
	BindingID   string
	TaskContext []byte
	Retired     bool
	BindStarted bool
}

const reportLaunchColumns = `issue, run::text, launch, claim, role, session, binding_id::text, task_context, retired, bind_started`

func scanReportLaunch(row pgx.Row) (ReportLaunch, error) {
	var launch ReportLaunch
	err := row.Scan(&launch.Issue, &launch.Run, &launch.Launch, &launch.Claim, &launch.Role, &launch.Session, &launch.BindingID, &launch.TaskContext, &launch.Retired, &launch.BindStarted)
	return launch, err
}

func PrepareReportLaunch(ctx context.Context, tx pgx.Tx, launch ReportLaunch) (ReportLaunch, bool, error) {
	row := tx.QueryRow(ctx, `
		insert into workflow_report_launches (issue,run,launch,claim,role,session,binding_id)
		values ($1,$2,$3,$4,$5,$6,$7)
		on conflict (run,launch) do update set binding_id=workflow_report_launches.binding_id
		where not workflow_report_launches.prepared and not workflow_report_launches.retired
		and workflow_report_launches.session = excluded.session
		returning `+reportLaunchColumns,
		launch.Issue, launch.Run, launch.Launch, launch.Claim, launch.Role, launch.Session, launch.BindingID)
	prepared, err := scanReportLaunch(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReportLaunch{}, false, nil
	}
	return prepared, err == nil, err
}

func StartReportBind(ctx context.Context, tx pgx.Tx, launch ReportLaunch) error {
	tag, err := tx.Exec(ctx, `update workflow_report_launches set bind_started=true
		where run=$1 and launch=$2 and binding_id=$3 and not prepared and not retired`, launch.Run, launch.Launch, launch.BindingID)
	if err == nil && tag.RowsAffected() != 1 {
		return fmt.Errorf("report binding %s/%d no longer stands", launch.Run, launch.Launch)
	}
	return err
}

func AcknowledgeReportLaunch(ctx context.Context, tx pgx.Tx, launch ReportLaunch) (bool, error) {
	var ready bool
	err := tx.QueryRow(ctx, `update workflow_report_launches set prepared=true, bind_started=true
		where run=$1 and launch=$2 and binding_id=$3 and not retired and not prepared
		returning given is null`, launch.Run, launch.Launch, launch.BindingID).Scan(&ready)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return ready, err
}

func ChooseReportLaunch(ctx context.Context, tx pgx.Tx, launch ReportLaunch) (ReportLaunch, bool, error) {
	row := tx.QueryRow(ctx, `
		insert into workflow_report_launches (issue,run,launch,claim,role,session,binding_id,given)
		values ($1,$2,$3,$4,$5,$6,$7,false)
		on conflict (run,launch) do update set given=coalesce(workflow_report_launches.given,workflow_report_launches.prepared),
			task_context=case when coalesce(workflow_report_launches.given,workflow_report_launches.prepared)
				then coalesce(workflow_report_launches.task_context,$8::jsonb) end
		where not workflow_report_launches.retired and workflow_report_launches.session=excluded.session
		returning `+reportLaunchColumns+`, given`, launch.Issue, launch.Run, launch.Launch, launch.Claim, launch.Role, launch.Session, launch.BindingID, launch.TaskContext)
	var got ReportLaunch
	var given bool
	err := row.Scan(&got.Issue, &got.Run, &got.Launch, &got.Claim, &got.Role, &got.Session, &got.BindingID, &got.TaskContext, &got.Retired, &got.BindStarted, &given)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReportLaunch{}, false, nil
	}
	return got, given, err
}

func GivenReportLaunch(ctx context.Context, tx pgx.Tx, run string) (ReportLaunch, bool, error) {
	row := tx.QueryRow(ctx, `select `+reportLaunchColumns+` from workflow_report_launches
		where run=$1 and given and not retired order by launch desc limit 1`, run)
	launch, err := scanReportLaunch(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReportLaunch{}, false, nil
	}
	return launch, err == nil, err
}

func ReadReportLaunch(ctx context.Context, tx pgx.Tx, run string, number uint64) (ReportLaunch, bool, error) {
	row := tx.QueryRow(ctx, `select `+reportLaunchColumns+` from workflow_report_launches
		where run=$1 and given and ($2::bigint = 0 or launch=$2) order by launch desc limit 1`, run, number)
	launch, err := scanReportLaunch(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReportLaunch{}, false, nil
	}
	return launch, err == nil, err
}

func RelaunchReportLaunches(ctx context.Context, tx pgx.Tx, claim string, generation uint64) ([]ReportLaunch, error) {
	rows, err := tx.Query(ctx, `select `+reportLaunchColumns+` from workflow_report_launches
		where claim=$1 and given and (not retired or launch=$2) order by launch`, claim, generation)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReportLaunch, error) { return scanReportLaunch(row) })
}

func ProjectReportLaunches(ctx context.Context, tx pgx.Tx, project string) ([]ReportLaunch, error) {
	rows, err := tx.Query(ctx, `select `+reportLaunchColumns+` from workflow_report_launches as holding
		where given and not retired and exists (
			select 1 from issues where key=holding.issue and project=$1
		) order by issue,run,launch`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReportLaunch, error) { return scanReportLaunch(row) })
}

func BeginReportDowngrade(ctx context.Context, tx pgx.Tx, project string) error {
	_, err := tx.Exec(ctx, `insert into workflow_report_downgrades(project) values ($1) on conflict do nothing`, project)
	return err
}

func EndReportDowngrade(ctx context.Context, tx pgx.Tx, project string) error {
	_, err := tx.Exec(ctx, `delete from workflow_report_downgrades where project=$1`, project)
	return err
}

func ReportDowngradeStarted(ctx context.Context, tx pgx.Tx, project string) (bool, error) {
	var started bool
	err := tx.QueryRow(ctx, `select exists (select 1 from workflow_report_downgrades where project=$1)`, project).Scan(&started)
	return started, err
}

func ReportDowngradeLaunches(ctx context.Context, tx pgx.Tx, project string) ([]ReportLaunch, error) {
	rows, err := tx.Query(ctx, `select `+reportLaunchColumns+` from workflow_report_launches as holding
		where not downgrade_verified and exists (
			select 1 from issues where key=holding.issue and project=$1
		) order by issue,run,launch`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReportLaunch, error) { return scanReportLaunch(row) })
}

// UnverifiedReportReissueSuccessors reads attempted bindings that never gave work to a replacement process.
func UnverifiedReportReissueSuccessors(ctx context.Context, tx pgx.Tx, project string) ([]ReportLaunch, error) {
	rows, err := tx.Query(ctx, `select `+reportLaunchColumns+` from workflow_report_launches as successor
		where successor.bind_started and successor.given is null and not successor.downgrade_verified
		and exists (
			select 1 from issues i
			join workflow_report_downgrades d on d.project=i.project
			join claims c on c.issue=i.key and c.token=successor.claim and c.session=successor.session and c.role=successor.role
			join step_starts s on s.issue=i.key and s.generation=i.generation and s.claim=c.token
			join outbox q on q.issue=i.key and q.kind=$2 and q.payload->>'reissue'='true'
				and q.payload->>'run'=successor.run::text
			join workflow_report_launches original on original.issue=i.key and original.run=successor.run
				and original.claim=c.token and original.session=c.session and original.role=c.role
				and original.launch::text=q.payload->>'launch'
			where i.key=successor.issue and i.project=$1 and s.run='open'
				and s.record->>'id'=successor.run::text and s.record->>'reportable'='true'
				and (c.state not in ('retired', 'failed', 'suspended') or
					(c.state='suspended' and c.suspended_by in ('operator', 'controller') and c.locator is null))
				and original.given and original.downgrade_verified
				and original.launch<=c.generation and successor.launch>=c.generation
		) order by successor.issue, successor.run, successor.launch`, project, string(OutboxKindReportRead))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReportLaunch, error) { return scanReportLaunch(row) })
}

func VerifyRetiredReportLaunch(ctx context.Context, tx pgx.Tx, launch ReportLaunch) error {
	tag, err := tx.Exec(ctx, `update workflow_report_launches set retired=true, downgrade_verified=true
		where issue=$1 and run=$2 and launch=$3 and binding_id=$4`, launch.Issue, launch.Run, launch.Launch, launch.BindingID)
	if err == nil && tag.RowsAffected() != 1 {
		return fmt.Errorf("report binding %s/%d disappeared before retirement was recorded", launch.Run, launch.Launch)
	}
	return err
}

func ReportDowngradeReissues(ctx context.Context, tx pgx.Tx, project string) ([]ReportLaunch, error) {
	rows, err := tx.Query(ctx, `select `+reportLaunchColumns+` from workflow_report_launches as binding
		where binding.given and binding.downgrade_verified and binding.retired
		and exists (select 1 from workflow_report_downgrades where project=$1)
		and exists (
			select 1 from issues i
			join step_starts s on s.issue=i.key and s.generation=i.generation
			join claims c on c.token=s.claim and c.issue=i.key
			where i.key=binding.issue and i.project=$1 and s.run='open'
			and s.record->>'id'=binding.run::text and c.token=binding.claim
			and s.record->>'reportable'='true'
			and c.generation=binding.launch and c.session=binding.session and c.locator is not null
			and c.state in ('registered','ready','working','idle')
		)
		and not exists (
			select 1 from outbox as queued where queued.issue=binding.issue and queued.kind=$2
			and queued.payload->>'reissue'='true' and queued.payload->>'run'=binding.run::text
			and queued.payload->>'launch'=binding.launch::text
		) order by issue,run,launch`, project, string(OutboxKindReportRead))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReportLaunch, error) { return scanReportLaunch(row) })
}

// NextReportReissueLaunch skips only consecutive, verified retirements of this exact work.
func NextReportReissueLaunch(ctx context.Context, tx pgx.Tx, old ReportLaunch) (uint64, error) {
	rows, err := tx.Query(ctx, `select launch from workflow_report_launches
		where issue=$1 and run=$2 and claim=$3 and session=$4 and role=$5 and launch>$6
		and retired and downgrade_verified order by launch`, old.Issue, old.Run, old.Claim, old.Session, old.Role, old.Launch)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	next := old.Launch + 1
	for rows.Next() {
		var retired uint64
		if err := rows.Scan(&retired); err != nil {
			return 0, err
		}
		if retired != next {
			break
		}
		next++
	}
	return next, rows.Err()
}

func ReportLaunchPrepared(ctx context.Context, tx pgx.Tx, launch ReportLaunch) (bool, error) {
	var ready bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from workflow_report_launches where issue=$1 and run=$2 and launch=$3 and claim=$4
		and session=$5 and prepared and not retired
	)`, launch.Issue, launch.Run, launch.Launch, launch.Claim, launch.Session).Scan(&ready)
	return ready, err
}

func ReportReturnPending(ctx context.Context, tx pgx.Tx, launch ReportLaunch) (bool, error) {
	var pending bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from outbox where issue=$1 and kind=$2 and payload->>'run'=$3
			and payload->>'launch'=$4::bigint::text and payload->>'session'=$5
	)`, launch.Issue, string(OutboxKindReportReturn), launch.Run, launch.Launch, launch.Session).Scan(&pending)
	return pending, err
}

func SetReportLaunchRetired(ctx context.Context, tx pgx.Tx, launch ReportLaunch) error {
	_, err := tx.Exec(ctx, `update workflow_report_launches set retired=true
		where run=$1 and launch=$2`, launch.Run, launch.Launch)
	return err
}

// ReportWorkPending includes leased and delayed report reads and return notices for this launch.
func ReportWorkPending(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, launch uint64, session string) (bool, error) {
	var pending bool
	err := tx.QueryRow(ctx, `
		select exists (
			select 1 from outbox as queued where queued.issue = $1 and (
				(queued.kind = $5 and queued.payload->>'claim' = $2 and queued.payload->>'session' = $4
					and queued.payload->>'launch' = $3::bigint::text)
				or (queued.kind = $6 and coalesce(queued.payload->>'cancel', 'false') = 'false'
					and coalesce(queued.payload->>'launch', $3::bigint::text) = $3::bigint::text
					and exists (
						select 1 from workflow_report_launches as binding
						where binding.issue = $1 and binding.claim = $2 and binding.launch = $3 and binding.session = $4
							and binding.given and not binding.retired and binding.run::text = queued.payload->>'run'
					))
			)
		)`, issue, string(token), launch, session, string(OutboxKindReportReturn), string(OutboxKindReportRead)).Scan(&pending)
	return pending, err
}

type RunReportRead struct {
	Run     string `json:"run"`
	Receipt string `json:"receipt,omitempty"`
	Launch  uint64 `json:"launch,omitempty"`
	Cancel  bool   `json:"cancel,omitempty"`
	Reissue bool   `json:"reissue,omitempty"`
}

func (RunReportRead) OutboxKind() OutboxKind { return OutboxKindReportRead }

type ReturnedReport struct {
	Role    claim.Role  `json:"role"`
	Claim   claim.Token `json:"claim"`
	Session string      `json:"session"`
	Run     string      `json:"run"`
	Launch  uint64      `json:"launch"`
	Receipt string      `json:"receipt"`
	Reason  string      `json:"reason"`
}

func (ReturnedReport) OutboxKind() OutboxKind { return OutboxKindReportReturn }

func TaskReportLaunches(ctx context.Context, tx pgx.Tx, issue, task string) ([]ReportLaunch, error) {
	rows, err := tx.Query(ctx, `select `+reportLaunchColumns+` from workflow_report_launches as launch
		where launch.issue=$1 and launch.given and not launch.retired
		and exists (select 1 from step_starts as step
			where step.issue=launch.issue and step.task=$2 and step.record->>'id'=launch.run::text)`, issue, task)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReportLaunch, error) { return scanReportLaunch(row) })
}
