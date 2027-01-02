package access

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/dispatchsettings"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type patchedProjectV2 struct {
	projectV2
	*projects.DaemonPart
}

// ProjectDaemonInput is the Legion daemon that a patch of a project names.
type ProjectDaemonInput struct {
	StateURL string `json:"state_url" required:"true"`
}

type daemonPatch struct {
	stateURL string
	written  *legion.Settings
	changed  bool
}

func daemonPatchOf(sent json.RawMessage) (*daemonPatch, error) {
	if len(sent) == 0 {
		return nil, nil
	}
	if string(sent) == "null" {
		return &daemonPatch{}, nil
	}
	var input ProjectDaemonInput
	if err := json.Unmarshal(sent, &input); err != nil {
		return nil, apicode.RefuseInput("daemon", apicode.InvalidInput, `body.daemon: it is {"state_url": "<URL>"}, or null for no daemon`)
	}
	stateURL, refusal := dispatchsettings.StateURL(input.StateURL)
	if refusal != "" {
		return nil, apicode.RefuseInput("daemon", apicode.InvalidInput, "body.daemon.state_url: the daemon's address %s", refusal)
	}
	return &daemonPatch{stateURL: stateURL}, nil
}

func (patch *daemonPatch) write(ctx context.Context, tx pgx.Tx, project string, actor model.Actor) error {
	if patch.stateURL == "" {
		removed, err := legion.RemoveSettings(ctx, tx, project)
		patch.changed = removed
		return err
	}
	written, err := legion.WriteSettings(ctx, tx, project, patch.stateURL, actor)
	patch.written, patch.changed = &written, true
	return err
}

func (patch *daemonPatch) announce(ctx context.Context, pool *store.Pool, project string) {
	if !patch.changed {
		return
	}
	if err := legion.NotifySettings(ctx, pool); err != nil {
		slog.Warn("dispatch: announce a Legion setting write", "project", project, "error", err)
	}
}

func (patch *daemonPatch) answer(ctx context.Context) *projects.DaemonPart {
	if patch.written == nil {
		return &projects.DaemonPart{}
	}
	return daemonPart(ctx, *patch.written)
}

// ReadProjectDaemon is the Legion daemon that project key names, or null for none.
func ReadProjectDaemon(ctx context.Context, q core.Queryer, key string) (*projects.DaemonPart, error) {
	held, err := legion.GetSettings(ctx, q, key)
	if errors.Is(err, legion.ErrNoSettings) {
		return &projects.DaemonPart{}, nil
	}
	if err != nil {
		return nil, err
	}
	return daemonPart(ctx, held), nil
}

func daemonPart(ctx context.Context, held legion.Settings) *projects.DaemonPart {
	return &projects.DaemonPart{Daemon: &projects.Daemon{
		StateURL: held.StateURL, CreatedBy: core.VisibleActor(ctx, held.Project, held.CreatedBy), UpdatedAt: held.UpdatedAt,
	}}
}
