package daemon

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheRetroOfAClosedIssueRunsAgainWhenTheEndOfTheStartAPauseCutLandsAfterTheResume drives, for the retro of a
// closed root and of a closed child, this order: the retro's start reaches the runtime; the project is paused, and the
// pause's stop row of the retro's claim, an end of any run that names the pause, cuts that start while the pause
// stands; the project resumes while the cut start still holds the claim's machine; only then does the stop's end
// reach the machine, end the cut start and run the resume's pass again, which asks for the task roster's read; that
// read starts the retro again under the same launch. No start reaches the runtime while the pause stands, the cut
// start leaves no process, the launch is never ended without the new start it carries, and the claim is left
// launching its one new process.
func TestTheRetroOfAClosedIssueRunsAgainWhenTheEndOfTheStartAPauseCutLandsAfterTheResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, root string }{
		{name: "the retro of a closed root", root: ""},
		{name: "the retro of a closed child", root: closedRetroRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t, tc.root)
			p.closeTheIssue()
			service, err := pause.New(pause.Options{Store: p.st, Records: record.NewStore(), Project: "LEGION", Log: quietLogger()})
			if err != nil {
				t.Fatal(err)
			}
			pauses := &projectPause{service: service, store: p.st, project: "LEGION", now: time.Now, log: quietLogger(), workflow: p.w,
				supervisor: p.sup}
			p.sup.deps.Paused, p.sup.deps.PausedController = service.Paused, service.ControllerPaused
			p.sup.deps.PauseStands, p.sup.deps.PauseLaunchOwed = pauses.pauseStands, pauses.launchOwed

			var mu sync.Mutex
			var pausedAtStart []bool
			entered, cut, resumed := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
			resume := sync.OnceFunc(func() { close(resumed) })
			t.Cleanup(resume)
			p.rt.OnSpawn = func(ctx context.Context) error {
				_, paused, err := p.st.OpenPause(context.Background(), "LEGION")
				if err != nil {
					return err
				}
				mu.Lock()
				pausedAtStart = append(pausedAtStart, paused)
				first := len(pausedAtStart) == 1
				mu.Unlock()
				if !first {
					return nil
				}
				entered <- struct{}{}
				<-ctx.Done()
				cut <- struct{}{}
				<-resumed
				return ctx.Err()
			}

			settled := make(chan error, 1)
			hint := intake.IssueHint{Issue: p.issue, Revision: pacedLaunchRevision, Event: 1, Kind: report.TaskGitHubReadinessChangedEvent}
			if !p.w.taskIssues.offer(p.ctx, hint, func(err error) { settled <- err }) {
				t.Fatal("the queue did not take the event that the retro is ready")
			}
			select {
			case <-entered:
			case err := <-settled:
				t.Fatalf("the retro's launch ended (%v) before its start reached the runtime; log:\n%s", err, p.logs.String())
			case <-testwait.Context(t).Done():
				t.Fatalf("the retro's start never reached the runtime; log:\n%s", p.logs.String())
			}
			cutLaunch := p.launch()
			starting, found, err := p.st.ReadClaim(p.ctx, cutLaunch.Claim)
			if err != nil || !found || starting.State != supervise.StateLaunching || starting.Locator != nil ||
				cutLaunch.ProcessGeneration != starting.Generation || cutLaunch.EndedAt != nil {
				t.Fatalf("the start in flight: claim %+v (found %t, %v), launch %+v; want the claim launching with no process and launch %d bound to its generation",
					starting, found, err, cutLaunch, cutLaunch.Launch)
			}

			held, _, err := p.st.Pause(p.ctx, store.PauseRequest{Project: "LEGION", By: pauseOperator, Reason: "the model provider is down",
				At: time.Now(), StopRow: pause.StopRow})
			if err != nil {
				t.Fatalf("pause LEGION: %v", err)
			}
			if err := service.Refresh(p.ctx); err != nil {
				t.Fatalf("set the pause's flag: %v", err)
			}
			row := record.OutboxRow{Kind: record.OutboxKindSupervise}
			if err := p.st.Pool().QueryRow(p.ctx, `select id, issue, payload from outbox where kind = 'supervise'
				and payload->>'op' = 'pause_stop' and issue = $1`, p.issue).Scan(&row.ID, &row.Issue, &row.Payload); err != nil {
				t.Fatalf("read the pause's stop row of the retro's claim: %v", err)
			}
			logs, passes := &testlog.Buffer{}, &factCollector{}
			runner := &outbox{pool: p.st.Pool(), records: record.NewStore(), supervisor: p.sup, trees: p.st, project: p.project,
				dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logs, nil)), now: time.Now, handlers: []intake.Handler{passes},
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, requestRoster: p.w.taskIssues.requestRoster}
			stopped := make(chan error, 1)
			go func() { stopped <- runner.execute(p.ctx, row) }()
			testwait.Receive(t, "the pause's stop cutting the retro's start", cut)
			if spawns, resumes := len(p.rt.CallsOf("Spawn")), len(p.rt.CallsOf("Resume")); spawns != 1 || resumes != 0 {
				t.Fatalf("while the pause stands the runtime got %d new and %d resumed processes, want only the cut start", spawns, resumes)
			}

			ended, _, err := service.Resume(p.ctx, pauseOperator)
			if err != nil || ended.ID != held.ID {
				t.Fatalf("resume LEGION = pause %d, %v; want pause %d ended", ended.ID, err, held.ID)
			}
			resume()
			testwait.Receive(t, "the cut launch's pass to end", p.applied)
			testwait.Receive(t, "the cut launch's event to settle", settled)
			if err := testwait.Receive(t, "the stop row's answer", stopped); err != nil {
				t.Fatalf("the stop whose end landed after the resume = %v, want it answered; log:\n%s", err, logs.String())
			}
			late, found, err := p.st.ReadClaim(p.ctx, cutLaunch.Claim)
			if err != nil || !found || late.State != supervise.StateQueued || late.Locator != nil || late.Generation != starting.Generation {
				t.Fatalf("after the late end the retro's claim is %+v (found %t, %v); want it queued at generation %d with no process: the end ended the start it cut",
					late, found, err, starting.Generation)
			}
			if _, kept, err := p.rt.FindTaskProcess(p.ctx, cutLaunch.Claim, starting.Generation); err != nil || kept {
				t.Fatalf("the runtime holds a process of the cut start (%t, %v), want none", kept, err)
			}
			if launch := p.launch(); launch.Launch != cutLaunch.Launch || launch.EndedAt != nil {
				t.Fatalf("after the late end the retro's launch is %+v, want launch %d not ended: no new start has replaced it yet", launch, cutLaunch.Launch)
			}
			if got := loggedLines(t, logs.String(), "outbox pause stop's end landed after its pause's resume"); len(got) != 1 {
				t.Fatalf("the stop's lines that its late end ran the resume's pass again = %d, want 1; log:\n%s", len(got), logs.String())
			}
			var again []int64
			for _, fact := range passes.facts {
				if pass, ok := fact.(intake.ProjectResumed); ok {
					again = append(again, pass.Pause)
				}
			}
			if len(again) != 1 || again[0] != held.ID {
				t.Fatalf("the late end ran the resume's pass for pauses %v, want it once for pause %d", again, held.ID)
			}
			if spawns := len(p.rt.CallsOf("Spawn")); spawns != 1 {
				t.Fatalf("before the roster's read the runtime got %d new processes, want only the cut start", spawns)
			}

			p.w.taskIssues.retained = p.st.HeldTaskIssues
			reading, stopReading := context.WithCancel(context.Background())
			read := make(chan struct{})
			go func() {
				defer close(read)
				p.w.taskIssues.runRoster(reading)
			}()
			t.Cleanup(func() { stopReading(); <-read })
			testwait.Receive(t, "the task roster's read the late end asked for to reach the retro", p.applied)

			launch, spawns, resumes := p.launch(), len(p.rt.CallsOf("Spawn")), len(p.rt.CallsOf("Resume"))
			worker, found, err := p.st.ReadClaim(p.ctx, launch.Claim)
			if err != nil || !found {
				t.Fatalf("read the retro's claim: found %t, %v", found, err)
			}
			if spawns != 2 || resumes != 0 || worker.State != supervise.StateLaunching || worker.Locator == nil ||
				worker.Generation <= starting.Generation || launch.Launch != cutLaunch.Launch || launch.EndedAt != nil ||
				launch.ProcessGeneration != worker.Generation {
				t.Fatalf("after the roster's read the retro's claim is %s at generation %d with process %t, its launch %+v, after %d new and %d resumed processes; want launch %d's one new process running past generation %d; log:\n%s",
					worker.State, worker.Generation, worker.Locator != nil, launch, spawns, resumes, cutLaunch.Launch, starting.Generation, p.logs.String())
			}
			mu.Lock()
			defer mu.Unlock()
			if len(pausedAtStart) != 2 || slices.Contains(pausedAtStart, true) {
				t.Fatalf("a pause stood as the starts reached the runtime: %v, want two starts and no pause standing at either", pausedAtStart)
			}
		})
	}
}
