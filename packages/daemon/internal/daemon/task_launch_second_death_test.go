package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	secondDeathTask = "build"
	secondDeathRepo = "acme/widgets"
	secondDeathHead = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	secondDeathPull = 41
)

type secondDeathSpecs struct {
	supervise.Specs
	refusal error
}

func (s *secondDeathSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	if err := s.refusal; err != nil {
		s.refusal = nil
		return runtime.SpawnSpec{}, err
	}
	return s.Specs.SpawnSpec(ctx, c)
}

type secondDeathDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	store            *store.Store
	placement        report.Placement
	team             string
	confirmed        map[uint64]report.Binding
	retired          []uint64
	refuseFinalThird error
}

func (d *secondDeathDispatch) TakeTask(_ context.Context, issue, task string, input dispatch.TaskTake) (dispatch.TaskGrant, error) {
	if issue != custodyTestIssue || task != secondDeathTask || input.ReadinessRevision != 5 || input.RequestID == "" || input.TeamRun == "" {
		return dispatch.TaskGrant{}, fmt.Errorf("unexpected selected task take: issue=%s task=%s input=%+v", issue, task, input)
	}
	d.team = input.TeamRun
	return dispatch.TaskGrant{Task: task, Attempt: custodyTestAttempt, TeamRun: d.team}, nil
}

func (d *secondDeathDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || binding.TeamRun != d.team || binding.BindingID == "" ||
		binding.ReadinessRevision != 6 || binding.AgentKey == "" || binding.Repository != d.placement.Repository ||
		binding.PullRequest != d.placement.PullRequest || binding.Revision != d.placement.Revision ||
		number > 1 && !slices.Contains(d.retired, number-1) {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation of launch %d: binding=%+v retired=%v", number, binding, d.retired)
	}
	key := claim.TaskLaunch{Issue: issue, Task: secondDeathTask, Attempt: attempt, Launch: number}
	l, err := d.store.ReadTaskLaunch(ctx, key, d.team)
	if err != nil || l.BindingID != binding.BindingID || l.EndedAt != nil {
		return report.Confirmation{}, fmt.Errorf("launch %d confirmation has no matching active reservation: launch=%+v err=%v", number, l, err)
	}
	if number == 3 && d.refuseFinalThird != nil {
		if _, placed := d.confirmed[number]; placed {
			err := d.refuseFinalThird
			d.refuseFinalThird = nil
			return report.Confirmation{}, err
		}
	}
	d.confirmed[number] = binding
	return report.Confirmation{Placement: &d.placement, TaskText: boundTaskText(binding)}, nil
}

func (d *secondDeathDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	if slices.Contains(d.retired, number) {
		return report.Retirement{}, nil
	}
	key := claim.TaskLaunch{Issue: issue, Task: secondDeathTask, Attempt: attempt, Launch: number}
	l, err := d.store.ReadTaskLaunch(ctx, key, d.team)
	if err != nil || l.EndedAt == nil || l.ProcessGeneration == 0 || l.ProcessLocator == nil ||
		l.BindingID != d.confirmed[number].BindingID {
		return report.Retirement{}, fmt.Errorf("retirement of launch %d has no matching durable end: launch=%+v err=%v", number, l, err)
	}
	c, found, err := d.store.ReadClaim(ctx, l.Claim)
	if err != nil || !found || c.ProcessEndedAt().IsZero() || c.ProcessEnded.Generation != l.ProcessGeneration ||
		c.ProcessEnded.Incarnation != l.ProcessLocator.Incarnation || !l.EndedAt.Equal(c.ProcessEnded.At) {
		return report.Retirement{}, fmt.Errorf("retirement of launch %d used different process-end evidence: end=%+v found=%t err=%v", number, c.ProcessEnded, found, err)
	}
	d.retired = append(d.retired, number)
	return report.Retirement{}, nil
}
