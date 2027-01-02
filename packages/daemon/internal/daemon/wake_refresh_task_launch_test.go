package daemon

import (
	"context"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type olderPluginConfirmation struct {
	number       uint64
	binding      report.Binding
	startsBefore int
}

type olderPluginConfirmations struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	placement report.Placement
	starts    func() int
	mu        sync.Mutex
	made      []olderPluginConfirmation
	retired   []uint64
}

func (c *olderPluginConfirmations) ConfirmTaskLaunch(_ context.Context, _, _ string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.made = append(c.made, olderPluginConfirmation{number: number, binding: binding, startsBefore: c.starts()})
	return report.Confirmation{Placement: &c.placement, TaskText: boundTaskText(binding)}, nil
}

func (c *olderPluginConfirmations) RetireReportLaunch(_ context.Context, _, _ string, number uint64) (report.Retirement, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retired = append(c.retired, number)
	return report.Retirement{}, nil
}

func (c *olderPluginConfirmations) seen() []olderPluginConfirmation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.made)
}

func (c *olderPluginConfirmations) retirements() []uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.retired)
}
