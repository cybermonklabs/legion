package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/atefake"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/quiet/quiettest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

// atefakeClient serves an Agent Substrate fake on a loopback port, and answers a client of it.
func atefakeClient(t *testing.T) substrate.Client {
	t.Helper()
	ate, err := atefake.New(atefake.Config{StateDir: t.TempDir(), Templates: map[string]atefake.Template{
		"legion-issue": {Command: []string{"sleep", "3600"}, ExternalVolume: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ate.Close() })
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	ate.Register(server)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return substrate.New(conn)
}

// v-own-job-wait, the actor half: the actor runtime that the daemon builds (prepareActors), over atefake and the
// daemon's store, with the daemon's one own-job read, under the daemon's quiet decision (quietConfig and
// startQuiet). An issue whose one agent has an open declared wait for its own job, and no other hold, keeps its
// actor running through the quiet period and after it; once the daemon's read finds the wait ended, the actor
// suspends after the quiet period, the same actor. Its state is read from atefake.
//
// Controls (run first): the same actor with the wait ended, with a wait on CI (own_job false), and with a wait whose
// own_job is not known suspends after the quiet period, so the test sees a suspend; a read that ignores own_job
// keeps running the actor of the wait on CI; a read that counts no wait suspends the actor of the wait for the
// agent's own job; each fails its case.
func TestAnActorWhoseAgentWaitsForItsOwnJobDoesNotSuspend(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	client := atefakeClient(t)
	cfg := config.Config{
		Project: testpg.Project, Bind: "127.0.0.1", WorkerStreamPort: 13372, WorkerStopTimeout: 45 * time.Second,
		Runtime: config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()},
	}
	reads, err := readActors(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := &plan{project: "legion", ownJobPods: &ownJobPods{}}
	rt, err := prepareActors(cfg, overrides{}, reads, quietLogger(), p).runtime(client, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	quietCfg, ok := quietConfig(rt, p.ownJobPods, quietLogger())
	if !ok {
		t.Fatal("the daemon runs no quiet decision for the actor runtime")
	}
	timers := &quiettest.ManualTimers{}
	// The agents' launchers are played, and so are their connections: the actor's PID 1 runs no launcher in atefake,
	// so no fence reads them.
	quietCfg.Admit, quietCfg.Timers, quietCfg.Fence = &quiettest.Launchers{}, timers, nil
	life, end := context.WithCancel(ctx)
	t.Cleanup(end)
	d := startQuiet(life, quietCfg, p.ownJobPods, &taskwayRuns{})
	waitReady(t, d)

	owners := actorOwners{st: st, project: testpg.Project}
	atespace, err := actors.Atespace(testpg.Project)
	if err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	type issueCase struct {
		name     string
		wait     func(report.TaskWait) report.TaskWait
		suspends bool
		issue    string
		actor    substrate.Actor
	}
	cases := []*issueCase{
		{name: "a wait for the agent's own job", wait: func(w report.TaskWait) report.TaskWait { return w }},
		{name: "a wait on CI (own_job false)", wait: func(w report.TaskWait) report.TaskWait { w.OwnJob = &no; return w }, suspends: true},
		{name: "a wait whose own_job is not known", wait: func(w report.TaskWait) report.TaskWait { w.OwnJob = nil; return w }, suspends: true},
		{name: "a wait that ended", wait: func(w report.TaskWait) report.TaskWait { w.Current = false; return w }, suspends: true},
	}
	for i, tc := range cases {
		tc.issue = fmt.Sprintf("%s-%d", testpg.Project, i+1)
		putOutboxIssue(t, pool, record.NewStore(), record.Issue{Key: tc.issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testpg.Project, Tree: tc.issue, Title: tc.issue, Phase: phase.Planning, Generation: 1, Status: "in_progress"})
		name := strings.ToLower(tc.issue) + "-aaaaaaaa"
		if _, _, err := owners.Reserve(ctx, actors.Owner{Atespace: atespace, Name: name, Kind: actors.OwnerIssue, Key: tc.issue, Template: "legion-issue"}); err != nil {
			t.Fatal(err)
		}
		created, err := client.CreateActor(ctx, atespace, name, "legion-issue")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owners.Bind(ctx, atespace, name, created.UID); err != nil {
			t.Fatal(err)
		}
		if tc.actor, err = client.ResumeActor(ctx, created.Ref); err != nil || tc.actor.State != substrate.StateRunning {
			t.Fatalf("the actor of %s is %+v (%v), want running", tc.issue, tc.actor, err)
		}
		launch := ownJobLaunch(tc.issue)
		p.ownJobPods.read(waitsOn(launch, tc.wait(openWaitOf(launch, &yes))), []store.SavedTaskLaunch{launch})
		token, err := claim.AgentToken("legion", tc.issue, "tester")
		if err != nil {
			t.Fatal(err)
		}
		d.Told(quiet.Report{Agent: quiet.Agent{Token: token, PodUID: created.UID, Generation: 3}, Admits: true})
	}
	d.Wait()
	state := func(tc *issueCase) substrate.Actor {
		t.Helper()
		actor, err := client.GetActor(ctx, tc.actor.Ref)
		if err != nil {
			t.Fatalf("the state of the actor of %s in atefake: %v", tc.issue, err)
		}
		if actor.UID != tc.actor.UID {
			t.Fatalf("the actor of %s has uid %s, want the same actor %s", tc.issue, actor.UID, tc.actor.UID)
		}
		return actor
	}

	timers.Advance(2 * quiet.Period)
	d.Wait()
	for _, tc := range cases {
		want := substrate.StateRunning
		if tc.suspends {
			want = substrate.StateSuspended
		}
		if got := state(tc).State; got != want {
			t.Errorf("through the quiet period and after it with %s, the actor is %s, want %s", tc.name, got, want)
		}
	}
	if t.Failed() {
		return
	}

	held := cases[0]
	launch := ownJobLaunch(held.issue)
	ended := openWaitOf(launch, &yes)
	ended.Current = false
	p.ownJobPods.read(waitsOn(launch, ended), []store.SavedTaskLaunch{launch})
	timers.Advance(quiet.Period - time.Second)
	d.Wait()
	if got := state(held).State; got != substrate.StateRunning {
		t.Fatalf("a second before the quiet period after the wait ended, the actor is %s, want running", got)
	}
	timers.Advance(time.Second)
	d.Wait()
	if got := state(held).State; got != substrate.StateSuspended {
		t.Fatalf("the quiet period after the wait ended, the actor is %s, want suspended", got)
	}
}
