package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// noticeReports is the intake handler of Envoy's reports of the notices the outbox's notice core
// published under the daemon's own session (intake.NoticeReport), which the notice-report consumer
// reads off the project's report subject: Envoy's dead letter of a copy of a notice that no session
// took, which moves the notice on from that target (notice.EventExpired), and Envoy's receipt that
// a session took a copy, which ends it (notice.EventTaken). Every other fact it leaves.
type noticeReports struct{ r *outbox }

func (h noticeReports) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	report, ok := fact.(intake.NoticeReport)
	if !ok {
		return intake.Result{}, nil
	}
	return intake.Result{}, h.r.applyNoticeReport(ctx, tx, report)
}

// applyNoticeReport gives the notice core report in tx, the fact's transaction: the notice of the
// outbox row the report's key names (record.NoticeRowOfKey), at the target the report's role is -
// the project's controller for the controller's token, else that role. The core judges it: a dead
// letter of a target the notice has left, or one that comes while its publish awaits its answer,
// changes nothing, and a report of a notice the core holds no more changes nothing. Where the core
// asks an effect, its row is made due at once (stepNoticeIn); where the notice left, its row is
// too, so its next attempt finishes it as the core ended it. A key that names no row of the
// daemon's is a report of nothing the core decides, and changes nothing.
func (r *outbox) applyNoticeReport(ctx context.Context, tx pgx.Tx, report intake.NoticeReport) error {
	row, ok := record.NoticeRowOfKey(report.Key)
	if !ok {
		return nil
	}
	if report.Kind != intake.NoticeReportTaken && report.Kind != intake.NoticeReportExpired {
		return nil
	}
	id := record.NoticeID(row)
	target := notice.RoleTarget(report.Role)
	if claim.Token(report.Role) == claim.ControllerToken(r.project) {
		target = notice.ControllerTarget
	}
	var affected []string
	run, err := r.stepNoticeIn(ctx, tx, func(ctx context.Context, tx pgx.Tx, run *noticeRun, at core.Time) ([]notice.Event, error) {
		if !report.At.IsZero() {
			at = min(at, core.Time(report.At.UnixMilli()))
		}
		var events []notice.Event
		for _, x := range run.State.Notices {
			key, explicit := run.Keys[x.ID]
			matches := explicit && key == report.Key || !explicit && x.ID == id && report.Key == record.OutboxKey(row)
			if !matches || x.To != target {
				continue
			}
			affected = append(affected, x.ID)
			switch report.Kind {
			case intake.NoticeReportExpired:
				events = append(events, notice.ExpiredEvent(x.ID, target, at))
			case intake.NoticeReportTaken:
				if report.Session != "" && (run.Attempts[x.ID].TrackLaunch || run.Launches[x.ID] != 0) {
					if err := r.creditNoticeTake(ctx, tx, run, x, report); err != nil {
						return nil, err
					}
				}
				events = append(events, notice.TakenEvent(x.ID, target, at))
			}
		}
		return events, nil
	})
	if err != nil {
		return fmt.Errorf("give the notice core Envoy's %s of %s: %w", report.Kind, id, err)
	}
	now := r.now().UTC()
	for _, ended := range affected {
		if coreHolds(run.State, ended) {
			continue
		}
		row, ok := record.NoticeOutboxRow(ended)
		if !ok {
			return fmt.Errorf("invalid held notice ID %q", ended)
		}
		var queued record.OutboxRow
		err = tx.QueryRow(ctx, `select id, kind, issue, next_at from outbox where id = $1`, row).Scan(&queued.ID, &queued.Kind, &queued.Issue, &queued.NextAt)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read the row of %s, which Envoy's %s ended: %w", ended, report.Kind, err)
		}
		if queued.NextAt.After(now) {
			if _, err := r.records.ExpediteOutbox(ctx, tx, queued, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *outbox) creditNoticeTake(ctx context.Context, tx pgx.Tx, run *noticeRun, x notice.Notice, report intake.NoticeReport) error {
	attempt := run.Attempts[x.ID]
	attempt.TakingSession = report.Session
	run.keepAttempt(x.ID, attempt)
	held := r.supervisedClaim(claim.Token(report.Role))
	if runsNoticeSession(held) && held.Generation != 0 && held.HoldsSession(report.Session) && !report.At.IsZero() {
		// The ready fact marks the precise launch and is dated on the database's clock, not
		// the supervisor's scheduling clock. A delayed receipt from a launch that reused the
		// same session must not earn credit for a newer ready. A missing mark proves nothing.
		var ready time.Time
		err := tx.QueryRow(ctx, `select processed_at from processed_events where source = $1 and event_id = $2`,
			terminalSource, terminalEventID(held.Claim, supervise.StateReady)).Scan(&ready)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read ready of %s launch %d for a notice take: %w", held.Token, held.Generation, err)
		}
		if err == nil && report.At.UnixMilli() > ready.UnixMilli() {
			run.creditLaunch(x.ID, held.Generation)
			return nil
		}
	}
	if attempt.StoredTo != report.Session || core.Time(report.At.UnixMilli()) < x.Sent {
		run.creditLaunch(x.ID, 0)
	}
	return nil
}
