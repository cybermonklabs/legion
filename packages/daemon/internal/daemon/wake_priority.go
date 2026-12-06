package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// issueWakePriority is one committed scheduler observation. Admission owns the
// P0 rule, including inherited priority; the pacing never walks an ancestor tree.
type issueWakePriority struct {
	class    wakepace.Class
	priority wakepace.Priority
}

func wakePriorityOf(issue record.Issue) issueWakePriority {
	class := wakepace.Below
	if issue.StartsNow() {
		class = wakepace.P0
	}
	return issueWakePriority{class: class, priority: wakepace.Priority{
		ResolvedPriority: issue.AdmissionPriority().String(), Seq: issue.LastDispatchSeq}}
}

// priorityChanged runs only after PutIssue commits, for both independent
// catch-ups and machines. Before attach, the catch-up registry retains the
// observation; attach replays it after publishing the supervisor pointer.
// A commit hook can run inside a machine's own decision (terminal applies a
// claim's ready or failure there), so it reaches each machine through
// SetWakePriority, which waits on no decision.
func (w *workflowRuntime) priorityChanged(issue record.Issue) {
	w.catchUps.priorityChanged(issue)
	if r := w.outboxWake.Load(); r != nil {
		r.supervisor.priorityChanged(issue.Key, wakePriorityOf(issue))
	}
}

func (s *supervisor) priorityChanged(issue string, observation issueWakePriority) {
	s.priorityMu.Lock()
	if held, ok := s.priorities[issue]; ok && (held == observation || held.priority.Seq > observation.priority.Seq) {
		s.priorityMu.Unlock()
		return
	}
	if s.priorities == nil {
		s.priorities = make(map[string]issueWakePriority)
	}
	s.priorities[issue] = observation
	s.priorityMu.Unlock()
	// Never hold the registry lock or s.mu while waiting on an existing machine.
	for _, m := range s.supervised() {
		if m.View().Claim.Issue == issue {
			m.SetWakePriority(observation.class, observation.priority)
		}
	}
}

func (s *supervisor) setInitialPriority(m *supervise.Machine) {
	s.priorityMu.Lock()
	observation, known := s.priorities[m.View().Claim.Issue]
	s.priorityMu.Unlock()
	if known {
		m.SetWakePriority(observation.class, observation.priority)
	}
}

// newMachine builds c's machine with its issue's observation already its own
// (supervise.Deps.WakeClass, WakePriority), before the build arms any timer, so
// no early decision of the machine places a P0 claim's wake below P0. A
// notification committed after the read reaches it in add (setInitialPriority).
func (s *supervisor) newMachine(ctx context.Context, c supervise.Claim) (*supervise.Machine, error) {
	deps := s.deps
	if s.readPriority != nil {
		observation, err := s.readPriority(ctx, c.Issue)
		if err != nil {
			return nil, err
		}
		deps.WakeClass, deps.WakePriority = observation.class, observation.priority
	}
	return supervise.NewMachine(s.ctx, deps, c)
}
