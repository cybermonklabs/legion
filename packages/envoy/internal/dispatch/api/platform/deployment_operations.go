package platform

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/deployment"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DeploymentOperations binds the operations of Dispatch's own programs on the deployment to handlers that
// run on the server that server answers.
func DeploymentOperations(server func() *core.Server) []routing.Binding {
	handle := deploymentHandlers{server}
	return []routing.Binding{
		routing.Bind(deployment.Processes, handle.processes, routing.Hooks{}),
		routing.Bind(deployment.ForwardRUM, handle.forwardRUM, routing.Hooks{}).WithInputReader(handle.readRUMBatch),
	}
}

type deploymentHandlers struct{ server func() *core.Server }

func (h deploymentHandlers) processes(ctx context.Context, in *deployment.ProcessesInput) (*deployment.ProcessesAnswer, error) {
	page, err := deployment.ProcessesPaging.Open(in.Address(), in.Limit)
	if err != nil {
		return nil, err
	}
	pool := h.server().Deps.Store.Pool
	live, err := processes.Live(ctx, pool)
	if err != nil {
		return nil, err
	}
	total := len(live)
	live, next := keyset.Sort(page.Page, live, func(process processes.Process) keyset.Place {
		return keyset.Place{keyset.IntegerValue(process.StartedAt.UnixMicro()), keyset.TextValue(process.ID)}
	})
	entries, err := dashboardEntriesOf(ctx, pool, live)
	if err != nil {
		return nil, err
	}
	items := make([]deployment.RunningProcess, len(live))
	for index, process := range live {
		items[index] = deployment.RunningProcess{ID: process.ID, Commit: process.Commit, DashboardEntry: entries[process.DashboardBuild]}
	}
	return &deployment.ProcessesAnswer{Body: dispatchwire.List[deployment.RunningProcess]{Items: items, Total: total, Next: next}}, nil
}

func dashboardEntriesOf(ctx context.Context, db store.Queryer, live []processes.Process) (map[string]string, error) {
	builds := make([]string, len(live))
	for index, process := range live {
		builds[index] = process.DashboardBuild
	}
	rows, err := db.Query(ctx, `select build, entry from dashboard_builds where build = any($1::text[]) and build <> ''`, builds)
	if err != nil {
		return nil, fmt.Errorf("read the entries of the dashboard builds that run: %w", err)
	}
	entries := make(map[string]string, len(live))
	var build, entry string
	_, err = pgx.ForEachRow(rows, []any{&build, &entry}, func() error {
		entries[build] = entry
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the entries of the dashboard builds that run: %w", err)
	}
	return entries, nil
}

func (h deploymentHandlers) forwardRUM(ctx context.Context, in *deployment.ForwardRUMInput) (*deployment.ForwardRUMAnswer, error) {
	batch, err := in.ReadInput()
	if err != nil {
		return nil, err
	}
	status, err := batch.(RUMBatch).Forward(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}
	return &deployment.ForwardRUMAnswer{Status: status}, nil
}

func (h deploymentHandlers) readRUMBatch(r *http.Request) (any, error) {
	batch, err := ReadRUMBatch(r, h.server().Deps.RUMIntake)
	if err != nil {
		return nil, err
	}
	if err := h.server().CallerStillResolves(r.WithContext(context.WithoutCancel(r.Context()))); err != nil {
		core.ForgetEndedCaller(r.Context(), nil, err)
		return nil, err
	}
	return batch, nil
}
