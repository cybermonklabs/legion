package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type readinessHistoryDispatch struct {
	*pacedLaunchDispatch
	events []json.RawMessage
	last   int64
}

func newReadinessHistoryDispatch(t *testing.T, board *pacedLaunchDispatch, heads map[int64]string) readinessHistoryDispatch {
	t.Helper()
	d := readinessHistoryDispatch{pacedLaunchDispatch: board}
	for _, seq := range slices.Sorted(maps.Keys(heads)) {
		payload, err := json.Marshal(report.TaskGitHubReadinessWake{Repository: pacedLaunchRepo, Number: pacedLaunchPull, Head: heads[seq]})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(dispatch.Event{ID: 100 + seq, Seq: seq, Type: report.TaskGitHubReadinessChangedEvent, IssueKey: custodyTestIssue,
			Project: "LEGION", Actor: dispatch.EventActor{Actor: dispatch.Actor{Kind: "system", ID: "github-readiness"}},
			CreatedAt: time.Unix(1_800_000_000+seq, 0).UTC(), Payload: payload})
		if err != nil {
			t.Fatal(err)
		}
		d.events, d.last = append(d.events, raw), seq
	}
	return d
}

func (d readinessHistoryDispatch) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	page := dispatch.EventPage{Last: max(after, d.last)}
	for _, raw := range d.events {
		var event dispatch.Event
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.EventPage{}, err
		}
		if event.IssueKey == issue && event.Seq > after {
			page.Events = append(page.Events, raw)
		}
	}
	return page, nil
}

func (d readinessHistoryDispatch) EventsAfter(ctx context.Context, issue string, after int64) ([]json.RawMessage, error) {
	page, err := d.EventsPage(ctx, issue, after)
	return page.Events, err
}

func (d readinessHistoryDispatch) IssueEvent(_ context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	for _, raw := range d.events {
		var event dispatch.Event
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, false, err
		}
		if event.IssueKey == issue && event.ID == id {
			return raw, true, nil
		}
	}
	return nil, false, nil
}

func showReadinessOfThePull(s *dispatch.WorkflowSnapshot, revision int64, head, state string, ready bool) {
	s.Revision = revision
	s.PullRequests = openPullAt(head)
	s.PullRequests[0].GitHubReadiness = &report.GitHubReadiness{Head: head, State: state}
	s.Tasks[0].LaunchReady, s.Tasks[0].ReadinessRevision = ready, revision
}

// TestAnOlderReadinessOfAPullRequestAfterItsCurrentOneStartsNoWork: while the issue worker applies an
// earlier change, the current readiness of acme/widgets#41 (a new head that GitHub does not find
// ready) arrives, then its older readiness (the earlier head, found ready), and Dispatch's read still
// shows the older one. The worker holds the read to the current readiness, so the older readiness
// starts no reviewer; once Dispatch shows the current readiness, the worker applies it and starts none.
func TestAnOlderReadinessOfAPullRequestAfterItsCurrentOneStartsNoWork(t *testing.T) {
	t.Parallel()
	const earlier, older, current = int64(pacedLaunchRevision), int64(pacedLaunchRevision + 1), int64(pacedLaunchRevision + 2)
	task := dispatch.WorkflowTask{ID: "check", Role: "reviewer", Type: "review", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	p := newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
		showReadinessOfThePull(s, earlier, pacedLaunchHead, report.GitHubReadinessUnknown, false)
	})
	p.w.dispatch = newReadinessHistoryDispatch(t, p.dispatch, map[int64]string{older: pacedLaunchHead, current: pacedLaunchNextHead})
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var applied []int64
	p.w.taskIssues.apply = func(ctx context.Context, read dispatch.WorkflowSnapshot) error {
		mu.Lock()
		applied = append(applied, read.Revision)
		mu.Unlock()
		if read.Revision == earlier {
			once.Do(func() { close(entered) })
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		var failures []error
		for _, slot := range read.Tasks {
			failures = append(failures, p.w.launchSelectedTask(ctx, read, slot))
		}
		return errors.Join(failures...)
	}
	deliver := func(revision int64, kind string) <-chan error {
		t.Helper()
		settled := make(chan error, 1)
		hint := intake.IssueHint{Issue: p.issue, Revision: revision, Event: 100 + revision, Kind: kind, Reload: true}
		if !p.w.taskIssues.offer(p.ctx, hint, func(err error) { settled <- err }) {
			t.Fatalf("the issue queue did not take the %s at revision %d", kind, revision)
		}
		return settled
	}
	appliedRevisions := func() []int64 {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(applied)
	}

	earlierSettled := deliver(earlier, report.TaskChangedEvent)
	testwait.Receive(t, "the earlier change to reach the launch decision", entered)
	currentSettled := deliver(current, report.TaskGitHubReadinessChangedEvent)
	olderSettled := deliver(older, report.TaskGitHubReadinessChangedEvent)
	p.dispatch.change(func() {
		showReadinessOfThePull(p.dispatch.snapshot, older, pacedLaunchHead, report.GitHubReadinessYes, true)
	})
	close(release)
	if err := testwait.Receive(t, "the earlier change to settle", earlierSettled); err != nil {
		t.Fatalf("the earlier change at revision %d settled with %v", earlier, err)
	}
	answer := testwait.Receive(t, "the current readiness to settle", currentSettled)
	testwait.Receive(t, "the older readiness to settle", olderSettled)
	if spawns, confirmed := p.rt.CallsOf("Spawn"), p.dispatch.asked(); len(spawns) != 0 || confirmed != 0 {
		t.Fatalf("a launch of the reviewer of %s#%d started from the older readiness at revision %d while the current readiness at revision %d blocks it: %d spawns, %d launch confirmations, applied revisions %v",
			pacedLaunchRepo, pacedLaunchPull, older, current, len(spawns), confirmed, appliedRevisions())
	}
	if got := appliedRevisions(); !slices.Equal(got, []int64{earlier}) {
		t.Fatalf("the issue worker applied revisions %v, want only %d while Dispatch's read is behind the current readiness at %d", got, earlier, current)
	}
	var behind *intake.DispatchEventUnconfirmedError
	if !errors.As(answer, &behind) || behind.Revision != current || behind.Event != 100+current {
		t.Fatalf("the current readiness settled with %v, want it given back unconfirmed at revision %d while Dispatch's read shows %d", answer, current, older)
	}

	p.dispatch.change(func() {
		showReadinessOfThePull(p.dispatch.snapshot, current, pacedLaunchNextHead, report.GitHubReadinessNo, false)
	})
	if err := testwait.Receive(t, "the current readiness to settle again", deliver(current, report.TaskGitHubReadinessChangedEvent)); err != nil {
		t.Fatalf("the current readiness at revision %d settled with %v once Dispatch shows it", current, err)
	}
	if got := appliedRevisions(); !slices.Equal(got, []int64{earlier, current}) {
		t.Fatalf("the issue worker applied revisions %v, want %d and then the current readiness at %d", got, earlier, current)
	}
	if spawns, confirmed := p.rt.CallsOf("Spawn"), p.dispatch.asked(); len(spawns) != 0 || confirmed != 0 {
		t.Fatalf("the current readiness at revision %d, which blocks the reviewer, started it: %d spawns, %d launch confirmations", current, len(spawns), confirmed)
	}
}
