package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// keepStartLaunch keeps which launch of its agent a run began on.
func (e *Engine) keepStartLaunch(ctx context.Context, tx pgx.Tx, ref record.StepRef, agent claim.Token) error {
	if agent == "" {
		return nil
	}
	launches, err := e.store.AgentLaunchNow(ctx, tx, agent)
	if err != nil {
		return err
	}
	return e.store.KeepStartLaunch(ctx, tx, ref, launches.StartLaunch())
}

func runProfile(began record.StartLaunch, now record.AgentLaunches) string {
	if first := firstLaunch(began, now); first != nil {
		return first.Profile
	}
	return ""
}

func firstLaunch(began record.StartLaunch, now record.AgentLaunches) *record.Launch {
	for i := range now.Launches {
		launch := &now.Launches[i]
		if launch.Generation <= now.Generation &&
			((began.Live && launch.Generation == began.Generation) || launch.Generation >= began.FromZero) {
			return launch
		}
	}
	return nil
}

func switchedAt(began record.StartLaunch, now record.AgentLaunches) uint64 {
	first := firstLaunch(began, now)
	if first == nil {
		return 0
	}
	roles := profileRoles(first.Profile)
	for _, launch := range now.Launches {
		if launch.Generation > first.Generation && launch.Generation <= now.Generation && profileRoles(launch.Profile) != roles {
			return launch.Generation
		}
	}
	return 0
}

func (e *Engine) runLaunches(ctx context.Context, tx pgx.Tx, agent claim.Token, began record.StartLaunch, before uint64) (record.AgentLaunches, error) {
	now, err := e.store.AgentLaunches(ctx, tx, agent, began.Generation)
	if err != nil {
		return record.AgentLaunches{}, err
	}
	if switched := switchedAt(began, now); switched != 0 && (before == 0 || switched < before) {
		before = switched
	}
	if before != 0 {
		now.Generation = before - 1
		now.Launches = slices.DeleteFunc(now.Launches, func(launch record.Launch) bool { return launch.Generation >= before })
	}
	return now, nil
}

func (e *Engine) latestProfile(ctx context.Context, tx pgx.Tx, agent claim.Token, before uint64) (string, error) {
	launches, err := e.store.AgentLaunches(ctx, tx, agent, 0)
	if err != nil {
		return "", err
	}
	profile := ""
	for _, launch := range launches.Launches {
		if before == 0 || launch.Generation < before {
			profile = launch.Profile
		}
	}
	return profile, nil
}

// writeProfile names in the record of an ended run the role profile that its agent ran it on.
func (e *Engine) writeProfile(ctx context.Context, tx pgx.Tx, run record.Run, before uint64, write *record.StepRecord) error {
	if run.Claim == "" {
		return nil
	}
	var profile string
	if run.StartLaunch == nil {
		latest, err := e.latestProfile(ctx, tx, run.Claim, before)
		if err != nil {
			return err
		}
		profile = latest
	} else {
		launches, err := e.runLaunches(ctx, tx, run.Claim, *run.StartLaunch, before)
		if err != nil {
			return err
		}
		profile = runProfile(*run.StartLaunch, launches)
	}
	if profile != "" {
		write.Profile = &profile
	}
	return nil
}
