package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// FleetAlertLine is a row in fleet_alert_lines, keyed by project, case word and claim.
// Claim is empty for a case of the whole project. The daemon reads these rows at boot
// so it does not write another alert line for a case that is still open.
type FleetAlertLine struct {
	Project string
	Case    string
	Claim   string
}

// FleetAlertLines returns every open line of project, in order of case and claim.
func (s *Store) FleetAlertLines(ctx context.Context, project string) ([]FleetAlertLine, error) {
	return ReadOnly(ctx, s.pool, "read the open fleet alert lines of "+project, func(ctx context.Context, tx pgx.Tx) ([]FleetAlertLine, error) {
		if err := treelock.ProjectRead(ctx); err != nil {
			return nil, err
		}
		rows, err := tx.Query(ctx, `select case_word, claim_token from fleet_alert_lines
		where project = $1 order by case_word, claim_token`, project)
		if err != nil {
			return nil, fmt.Errorf("read the open fleet alert lines of %s: %w", project, err)
		}
		defer rows.Close()
		var lines []FleetAlertLine
		for rows.Next() {
			line := FleetAlertLine{Project: project}
			if err := rows.Scan(&line.Case, &line.Claim); err != nil {
				return nil, fmt.Errorf("read the open fleet alert lines of %s: %w", project, err)
			}
			lines = append(lines, line)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the open fleet alert lines of %s: %w", project, err)
		}
		return lines, nil
	})
}

// PutFleetAlertLine keeps line open. A line already open stays as it was.
func (s *Store) PutFleetAlertLine(ctx context.Context, line FleetAlertLine) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into fleet_alert_lines (project, case_word, claim_token) values ($1, $2, $3)
		on conflict (project, case_word, claim_token) do nothing`, line.Project, line.Case, line.Claim)
		return err
	})
	if err != nil {
		return fmt.Errorf("keep the %s fleet alert line of %s open: %w", line.Case, line.Project, err)
	}
	return nil
}

// DeleteFleetAlertLine removes the line for a case that has ended. If the line is not open, it does nothing.
func (s *Store) DeleteFleetAlertLine(ctx context.Context, line FleetAlertLine) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from fleet_alert_lines where project = $1 and case_word = $2 and claim_token = $3`,
			line.Project, line.Case, line.Claim)
		return err
	})
	if err != nil {
		return fmt.Errorf("forget the %s fleet alert line of %s: %w", line.Case, line.Project, err)
	}
	return nil
}
