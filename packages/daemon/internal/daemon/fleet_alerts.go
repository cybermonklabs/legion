package daemon

import (
	"context"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fleetalert"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// loadFleetAlerts builds the project's writer and loads the lines the last daemon left open.
func loadFleetAlerts(ctx context.Context, log *slog.Logger, st *store.Store, project string) (*fleetalert.Writer, error) {
	alerts := fleetalert.New(log, project)
	if err := alerts.Load(ctx, fleetAlertLines{st: st, project: project}); err != nil {
		return nil, err
	}
	return alerts, nil
}

// fleetAlertLines adapts a project's open lines in the store to fleetalert.Lines.
// A daemon that boots again can then suppress lines for cases that are still open.
type fleetAlertLines struct {
	st      *store.Store
	project string
}

func (l fleetAlertLines) OpenLines(ctx context.Context) ([]fleetalert.Line, error) {
	held, err := l.st.FleetAlertLines(ctx, l.project)
	if err != nil {
		return nil, err
	}
	lines := make([]fleetalert.Line, 0, len(held))
	for _, line := range held {
		lines = append(lines, fleetalert.Line{Word: line.Case, Claim: line.Claim})
	}
	return lines, nil
}

func (l fleetAlertLines) PutLine(ctx context.Context, line fleetalert.Line) error {
	return l.st.PutFleetAlertLine(ctx, l.stored(line))
}

func (l fleetAlertLines) DeleteLine(ctx context.Context, line fleetalert.Line) error {
	return l.st.DeleteFleetAlertLine(ctx, l.stored(line))
}

// stored is line as the store keeps it, under the project.
func (l fleetAlertLines) stored(line fleetalert.Line) store.FleetAlertLine {
	return store.FleetAlertLine{Project: l.project, Case: line.Word, Claim: line.Claim}
}
