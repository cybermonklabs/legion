package access

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/statetoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// patchedProjectV2 has the member daemon only where the patch names it.
type patchedProjectV2 struct {
	projectV2
	*projects.DaemonPart
}

// ProjectDaemonInput is the Legion daemon that a patch of a project names.
type ProjectDaemonInput struct {
	StateURL string `json:"state_url" required:"true"`
}

// daemonPatch is the change of a project's Legion daemon that a patch asks for: the daemon at stateURL, or none
// where stateURL is empty.
type daemonPatch struct {
	stateURL string
	written  *legion.Settings
	changed  bool
}

// daemonPatchOf is the change that sent, the member daemon of a patch, asks for, and nil where the patch has no
// such member.
func daemonPatchOf(sent json.RawMessage) (*daemonPatch, error) {
	if len(sent) == 0 {
		return nil, nil
	}
	if string(sent) == "null" {
		return &daemonPatch{}, nil
	}
	var input ProjectDaemonInput
	decoder := json.NewDecoder(bytes.NewReader(sent))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return nil, core.Errorf(apicode.LegionSettingInput, `daemon is {"state_url": "<URL>"}, or null for no daemon`)
	}
	stateURL, refusal := statetoken.StateURL(input.StateURL)
	if refusal != "" {
		return nil, core.Errorf(apicode.LegionSettingInput, "daemon.state_url %s", refusal)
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

// announce tells the open boards of a change that is committed. The change stands where that fails.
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
	return &projects.DaemonPart{Daemon: &projects.Daemon{
		StateURL:  patch.written.StateURL,
		CreatedBy: core.VisibleActor(ctx, patch.written.Project, patch.written.CreatedBy),
		UpdatedAt: patch.written.UpdatedAt,
	}}
}
