package record

import (
	"context"
	"errors"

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
}

const reportLaunchColumns = `issue, run::text, launch, claim, role, session, binding_id::text, task_context, retired`

func scanReportLaunch(row pgx.Row) (ReportLaunch, error) {
	var launch ReportLaunch
	err := row.Scan(&launch.Issue, &launch.Run, &launch.Launch, &launch.Claim, &launch.Role, &launch.Session, &launch.BindingID, &launch.TaskContext, &launch.Retired)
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

func AcknowledgeReportLaunch(ctx context.Context, tx pgx.Tx, launch ReportLaunch) (bool, error) {
	var ready bool
	err := tx.QueryRow(ctx, `update workflow_report_launches set prepared=true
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
	err := row.Scan(&got.Issue, &got.Run, &got.Launch, &got.Claim, &got.Role, &got.Session, &got.BindingID, &got.TaskContext, &got.Retired, &given)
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

func SetReportLaunchRetired(ctx context.Context, tx pgx.Tx, launch ReportLaunch) error {
	_, err := tx.Exec(ctx, `update workflow_report_launches set retired=true
		where run=$1 and launch=$2`, launch.Run, launch.Launch)
	return err
}

func KeepReportReturn(ctx context.Context, tx pgx.Tx, issue, receipt string) (bool, error) {
	written, err := tx.Exec(ctx, `insert into workflow_report_return_notices (issue,receipt)
		values ($1,$2) on conflict (receipt) do nothing`, issue, receipt)
	return written.RowsAffected() > 0, err
}

type RunReportRead struct {
	Run      string `json:"run"`
	Receipt  string `json:"receipt,omitempty"`
	Launch   uint64 `json:"launch,omitempty"`
	Cancel   bool   `json:"cancel,omitempty"`
	Returned bool   `json:"returned,omitempty"`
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
	Native  bool        `json:"native,omitempty"`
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
