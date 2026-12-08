package daemon

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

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

// supersedes is whether o replaces held, an observation of the same issue: it differs, and its
// committed sequence (wakepace.Priority.Seq) is no older.
func (o issueWakePriority) supersedes(held issueWakePriority) bool {
	return o != held && o.priority.Seq >= held.priority.Seq
}

// readWakePriority is the observation of the issue key as records holds it in tx, and the zero
// observation, below P0, where records holds no issue key.
func readWakePriority(ctx context.Context, tx pgx.Tx, records record.Store, key string) (issueWakePriority, error) {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return issueWakePriority{}, err
	}
	return wakePriorityOf(*issue), nil
}

// wakePriorities is the latest committed observation of each issue, by its key: the supervisor's
// and the catch-up pacing's, each under its owner's lock.
type wakePriorities map[string]issueWakePriority

// apply stores observation for issue where none is held or it supersedes the one held, and reports
// whether it stored it: the same observation, or one of an older sequence, is ignored.
func (p *wakePriorities) apply(issue string, observation issueWakePriority) bool {
	if held, ok := (*p)[issue]; ok && !observation.supersedes(held) {
		return false
	}
	if *p == nil {
		*p = make(wakePriorities)
	}
	(*p)[issue] = observation
	return true
}

// newest is observation, an observation of issue read from the store, or the one held for issue
// where that supersedes it: a notification committed while the read ran.
func (p wakePriorities) newest(issue string, observation issueWakePriority) issueWakePriority {
	if held, ok := p[issue]; ok && held.supersedes(observation) {
		return held
	}
	return observation
}

// priorityChanged runs only after PutIssue commits, for both independent
// catch-ups and machines. Before attach, the catch-up registry retains the
// observation; attach replays it after publishing the supervisor pointer.
// A commit hook can run inside a machine's own decision (terminal applies a
// claim's ready or failure there), so it reaches each machine through
// SetWakePriority, which waits on no decision.
func (w *workflowRuntime) priorityChanged(issue record.Issue) {
	observation := wakePriorityOf(issue)
	w.catchUps.priorityChanged(issue.Key, observation)
	if r := w.outboxWake.Load(); r != nil {
		r.supervisor.priorityChanged(issue.Key, observation)
	}
}

func (s *supervisor) priorityChanged(issue string, observation issueWakePriority) {
	s.priorityMu.Lock()
	applied := s.priorities.apply(issue, observation)
	s.priorityMu.Unlock()
	if !applied {
		return
	}
	// Never hold the registry lock or s.mu while waiting on an existing machine.
	for _, m := range s.supervised() {
		if m.Published().Issue == issue {
			m.SetWakePriority(observation.class, observation.priority)
		}
	}
}

// setInitialPriority gives m, the new machine of a claim of issue, the latest notification for
// issue, if one came.
func (s *supervisor) setInitialPriority(m *supervise.Machine, issue string) {
	s.priorityMu.Lock()
	observation, known := s.priorities[issue]
	s.priorityMu.Unlock()
	if known {
		m.SetWakePriority(observation.class, observation.priority)
	}
}

// newMachine builds c's machine with observation, its issue's, already its own
// (supervise.Deps.WakeClass, WakePriority), before the build arms any timer, so
// no early decision of the machine places a P0 claim's wake below P0. Create
// reads the observation of its one claim (readPriority), and restore those of
// every stored claim in one read (bootPriorities). A notification committed
// after the read reaches it in add (setInitialPriority).
func (s *supervisor) newMachine(c supervise.Claim, observation issueWakePriority) (*supervise.Machine, error) {
	deps := s.deps
	deps.WakeClass, deps.WakePriority = observation.class, observation.priority
	return supervise.NewMachine(s.ctx, deps, c)
}

// bootPriorities is the observation of the issue of each of claims, by the issue's key, read once
// for every machine restore builds (readPriorities): an issue the read finds no record of is left
// out, and its claim's machine starts with the zero observation, below P0, as one Create builds
// does. A supervisor that reads no observation (readPriorities nil) reads nothing.
func (s *supervisor) bootPriorities(ctx context.Context, claims []supervise.Claim) (map[string]issueWakePriority, error) {
	if s.readPriorities == nil || len(claims) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(claims))
	for _, c := range claims {
		keys = append(keys, c.Issue)
	}
	slices.Sort(keys)
	return s.readPriorities(ctx, slices.Compact(keys))
}
