package daemon

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// idleRigPods runs the launchers of the pods that the rig's cluster starts, in this process.
type idleRigPods struct {
	t      *testing.T
	agents *idleRigAgents
	launch func(pod, podUID string) (connect string, ok bool)

	mu       sync.Mutex
	running  map[string]*idleRigPodLaunchers
	stopping map[string]bool
	logs     *syncBuffer
	started  map[string]int
	stopped  map[string]int
}

type idleRigPodLaunchers struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   sync.WaitGroup
}

func (launchers *idleRigPodLaunchers) run(f func(ctx context.Context)) {
	launchers.done.Add(1)
	go func() {
		defer launchers.done.Done()
		f(launchers.ctx)
	}()
}

func newIdleRigPods(t *testing.T, agents *idleRigAgents, launch func(pod, podUID string) (connect string, ok bool)) *idleRigPods {
	t.Helper()
	p := &idleRigPods{t: t, agents: agents, launch: launch, running: map[string]*idleRigPodLaunchers{}, stopping: map[string]bool{},
		logs: &syncBuffer{}, started: map[string]int{}, stopped: map[string]int{}}
	t.Cleanup(p.stopAll)
	return p
}

func idleRigPodKey(cluster, pod string) string { return cluster + "/" + pod }

// podReady starts a launcher for each role of a ready pod. The agents of the pod are under the key known.
func (p *idleRigPods) podReady(cluster, pod, podUID, known string, roles map[string]string, prepare func(context.Context) error) {
	connect, ok := p.launch(pod, podUID)
	if !ok {
		return
	}
	key := idleRigPodKey(cluster, pod)
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, live := p.running[key]; live {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	launchers := &idleRigPodLaunchers{ctx: ctx, cancel: cancel}
	p.running[key] = launchers
	p.started[pod]++
	launchers.run(func(ctx context.Context) {
		if prepare != nil {
			if err := prepare(ctx); err != nil {
				if ctx.Err() == nil {
					fmt.Fprintf(p.logs, "pod %s: its init containers failed, so no launcher of it starts: %v\n", key, err)
				}
				return
			}
		}
		for role, token := range roles {
			launcher := newIdleRigLauncher(p.agents, known, role, connect, shimwire.LauncherHello{Token: token, Sandbox: pod, PodUID: podUID}, p.logs)
			launchers.run(launcher.serve)
		}
	})
}

func (p *idleRigPods) podGone(cluster, pod string) {
	p.stop(idleRigPodKey(cluster, pod))
}

func (p *idleRigPods) stop(key string) {
	p.mu.Lock()
	launchers, live := p.running[key]
	delete(p.running, key)
	if live {
		p.stopping[key] = true
	}
	p.mu.Unlock()
	if !live {
		return
	}
	launchers.cancel()
	launchers.done.Wait()
	_, pod, _ := strings.Cut(key, "/")
	p.mu.Lock()
	delete(p.stopping, key)
	p.stopped[pod]++
	p.mu.Unlock()
}

func (p *idleRigPods) runs(cluster, pod string) bool {
	key := idleRigPodKey(cluster, pod)
	p.mu.Lock()
	defer p.mu.Unlock()
	_, live := p.running[key]
	return live || p.stopping[key]
}

func (p *idleRigPods) stopAll() {
	p.mu.Lock()
	keys := make([]string, 0, len(p.running))
	for key := range p.running {
		keys = append(keys, key)
	}
	p.mu.Unlock()
	for _, key := range keys {
		testwait.Returns(p.t, "the launchers of pod "+key+" to stop", func() { p.stop(key) })
	}
}

func (p *idleRigPods) starts(pod string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.started[pod]
}

func (p *idleRigPods) stops(pod string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopped[pod]
}

func (p *idleRigPods) log() string { return p.logs.String() }

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
