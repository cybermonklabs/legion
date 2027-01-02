package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	workershim "github.com/cybermonklabs/legion/packages/daemon/internal/shim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const lostEndTurn = `
	await start
	printf '{"type":"agent_start"}\n'
	await end
	printf '{"type":"agent_end"}\n'
`

const retriedTurn = `
	await start
	printf '{"type":"agent_start"}\n'
	await agent-end
	printf '{"type":"agent_end","messages":[],"isTerminal":false,"yielded":false}\n'
	printf '{"type":"agent_start"}\n'
	printf '{"type":"tool_execution_start","toolCallId":"in-the-retry","toolName":"read","args":{}}\n'
	await end
	cp "$dir/stdin" "$dir/stdin-before-the-end"
	printf '{"type":"agent_end","messages":[],"isTerminal":true,"yielded":true}\n'
`

const waitingTurn = `
	await start
	printf '{"type":"agent_start"}\n'
	await agent-end
	printf '{"type":"agent_end","messages":[],"isTerminal":false,"yielded":true,"awaitingAsyncWork":true}\n'
`

func turnHarness(turn string) string {
	return `dir=$LEGION_TEST_HARNESS
: >"$dir/stdin"
answer() { printf '{"type":"response","id":"%s","command":"%s","success":true%s}\n' "$1" "$2" "$3"; }
await() { until [ -e "$dir/$1" ]; do [ -d "$dir" ] || exit; sleep 0.02; done; }
(` + turn + `) &
while IFS= read -r line; do
	printf '%s\n' "$line" >>"$dir/stdin"
	id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
	case $line in
	*'"type":"negotiate_protocol"'*) answer "$id" negotiate_protocol "" ;;
	*'"type":"prompt"'*) answer "$id" prompt "" ;;
	*'"type":"get_state"'*)
		streaming=false
		if [ -e "$dir/start" ] && [ ! -e "$dir/end" ]; then streaming=true; fi
		answer "$id" get_state ",\"data\":{\"isStreaming\":$streaming}" ;;
	esac
done`
}

const lostEndBound = 20 * time.Second

func TestATaskHeldByATurnEndTheSocketLostReachesItsWorkerOnceTheShimReconnects(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	rec := &built{}
	logs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, fakeRuntime(rt, rec), slog.New(slog.NewJSONHandler(logs, nil)))
	spawn := architect()
	token := d.spawn(spawn)
	admitIssue(t, cfg, spawn.Issue, claim.RoleArchitect, token)

	relay := newLostEndRelay(t, rec.address)
	harness := t.TempDir()
	shimLog := runTurnShim(t, relay.address, lastLaunch(t, rt, token).BootToken, harness, lostEndTurn)
	testwait.Eventually(t, "the shim's hello to reach the claim's machine", func() bool {
		return claimHeldIn(d.claim(token), supervise.StateShimConnected, d.stored(token))
	})
	readyClaim(t, d, rt, token)

	touchHarness(t, filepath.Join(harness, "start"))
	testwait.Eventually(t, "the agent's own turn to start", func() bool {
		return claimHeldIn(d.claim(token), supervise.StateWorking, nil)
	})
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: "the task held behind the turn"}, true); status != http.StatusOK {
		t.Fatalf("deliver = %d; body %s", status, body)
	}
	var held api.OperatorClaim
	testwait.Eventually(t, "the task to be held behind the turn", func() bool {
		held = d.claim(token)
		return held.Pending != nil
	})
	task := held.Pending.ID
	if !held.InTurn || held.Pending.DeliveredAt != nil || harnessPrompted(t, harness, "stdin", task) {
		t.Fatalf("the claim is %s (inTurn %t) holding %+v, and the agent read a prompt of it: %t; want the task held, unsent, behind the turn",
			held.State, held.InTurn, held.Pending, harnessPrompted(t, harness, "stdin", task))
	}

	dropped := relay.dropTurnEnd()
	touchHarness(t, filepath.Join(harness, "end"))
	link := testwait.Receive(t, "the relay to drop the turn's agent_end and cut its connection", dropped)

	if !testwait.Holds(lostEndBound, testwait.Poll, func() bool { return harnessPrompted(t, harness, "stdin", task) }) {
		c := d.claim(token)
		lastEnd := "none"
		if c.LastTurnEnd != nil {
			lastEnd = c.LastTurnEnd.UTC().Format(time.RFC3339Nano)
		}
		t.Fatalf("the task %s never reached the agent within %s of the agent_end the socket lost on connection %d: the claim is %s (inTurn %t, last turn end %s); "+
			"the relay carried agent_end on connections %v after the drop; the shim logged:\n%s",
			task, lostEndBound, link, c.State, c.InTurn, lastEnd, relay.endsCarried(), shimLog)
	}
	if carried := relay.endsCarried(); !slices.ContainsFunc(carried, func(n int) bool { return n > link }) {
		t.Fatalf("the relay carried agent_end on connections %v, want one on a connection after %d, where the end was lost: the task reached the agent without the end sent again", carried, link)
	}
	testwait.Eventually(t, "the claim to record the turn's end", func() bool {
		c := d.claim(token)
		return !c.InTurn && c.LastTurnEnd != nil && c.Pending != nil && c.Pending.ID == task
	})
}

func TestARetrysAgentEndLeavesTheTurnOpenAndTheTaskHeldBehindIt(t *testing.T) {
	t.Parallel()
	d, token, harness, task := taskHeldBehindATurn(t, retriedTurn)

	touchHarness(t, filepath.Join(harness, "agent-end"))
	testwait.Eventually(t, "the daemon to read the tool call that follows the retry's agent_end", func() bool {
		step := d.claim(token).Step
		return step != nil && step.CallID == "in-the-retry"
	})
	prompted := testwait.Holds(time.Second, testwait.Poll, func() bool { return harnessPrompted(t, harness, "stdin", task) })
	if retried := d.claim(token); !retried.InTurn || retried.LastTurnEnd != nil || retried.Pending == nil || retried.Pending.DeliveredAt != nil || prompted {
		t.Fatalf("while the agent retries the claim is %s (inTurn %t, last turn end %v) holding %+v, and the agent read a prompt of the task: %t; want the turn open and the task unsent",
			retried.State, retried.InTurn, retried.LastTurnEnd, retried.Pending, prompted)
	}

	touchHarness(t, filepath.Join(harness, "end"))
	testwait.Eventually(t, "the turn's own end to send the task", func() bool { return harnessPrompted(t, harness, "stdin", task) })
	if harnessPrompted(t, harness, "stdin-before-the-end", task) {
		t.Fatalf("the agent read the task %s before it sent the turn's own end", task)
	}
}

func TestTheAgentEndOfAnAgentThatWaitsForABackgroundJobSendsTheHeldTask(t *testing.T) {
	t.Parallel()
	d, token, harness, task := taskHeldBehindATurn(t, waitingTurn)

	touchHarness(t, filepath.Join(harness, "agent-end"))
	if !testwait.Holds(lostEndBound, testwait.Poll, func() bool { return harnessPrompted(t, harness, "stdin", task) }) {
		c := d.claim(token)
		t.Fatalf("the task %s did not reach the agent within %s of the agent_end of an agent that waits for a background job: the claim is %s (inTurn %t) holding %+v",
			task, lostEndBound, c.State, c.InTurn, c.Pending)
	}
}

func taskHeldBehindATurn(t *testing.T, turn string) (d *daemon, token claim.Token, harness, task string) {
	t.Helper()
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	rec := &built{}
	d = startDaemonLogging(t, cfg, fakeRuntime(rt, rec), slog.New(slog.NewJSONHandler(&syncBuffer{}, nil)))
	spawn := architect()
	token = d.spawn(spawn)
	admitIssue(t, cfg, spawn.Issue, claim.RoleArchitect, token)
	harness = t.TempDir()
	runTurnShim(t, rec.address, lastLaunch(t, rt, token).BootToken, harness, turn)
	testwait.Eventually(t, "the shim's hello to reach the claim's machine", func() bool {
		return claimHeldIn(d.claim(token), supervise.StateShimConnected, d.stored(token))
	})
	readyClaim(t, d, rt, token)

	touchHarness(t, filepath.Join(harness, "start"))
	testwait.Eventually(t, "the agent's own turn to start", func() bool {
		return claimHeldIn(d.claim(token), supervise.StateWorking, nil)
	})
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: "the task held behind the turn"}, true); status != http.StatusOK {
		t.Fatalf("deliver = %d; body %s", status, body)
	}
	var held api.OperatorClaim
	testwait.Eventually(t, "the task to be held behind the turn", func() bool {
		held = d.claim(token)
		return held.Pending != nil
	})
	if !held.InTurn || held.Pending.DeliveredAt != nil || harnessPrompted(t, harness, "stdin", held.Pending.ID) {
		t.Fatalf("the claim is %s (inTurn %t) holding %+v; want the task held, unsent, behind the turn", held.State, held.InTurn, held.Pending)
	}
	return d, token, harness, held.Pending.ID
}

func runTurnShim(t *testing.T, address, bootToken, harness, turn string) *syncBuffer {
	t.Helper()
	network, path, err := workershim.ParseAddress(address)
	if err != nil {
		t.Fatalf("parse the relay's address %s: %v", address, err)
	}
	log := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = workershim.Run(ctx, workershim.Config{
			Network: network, Address: path, BootToken: bootToken,
			Argv: []string{"/bin/sh", "-c", turnHarness(turn)},
			Env:  append(os.Environ(), "LEGION_TEST_HARNESS="+harness),
			Log:  log,
		})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the worker shim to return after its cancel", ended)
	})
	return log
}

func touchHarness(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func harnessPrompted(t *testing.T, harness, input, delivery string) bool {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(harness, input))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(body)) {
		var frame struct{ Type, DeliveryID string }
		if json.Unmarshal([]byte(line), &frame) == nil && frame.Type == shimwire.TypePrompt && frame.DeliveryID == delivery {
			return true
		}
	}
	return false
}

type lostEndRelay struct {
	t        *testing.T
	address  string
	upstream string

	mu      sync.Mutex
	links   int
	drop    chan int
	spent   bool
	carried []int
}

func newLostEndRelay(t *testing.T, upstream string) *lostEndRelay {
	t.Helper()
	path := filepath.Join(shortTempDir(t), "relay.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	r := &lostEndRelay{t: t, address: "unix://" + path, upstream: strings.TrimPrefix(upstream, "unix://")}
	var carrying sync.WaitGroup
	t.Cleanup(func() {
		_ = ln.Close()
		carrying.Wait()
	})
	carrying.Go(func() {
		for {
			shim, err := ln.Accept()
			if err != nil {
				return
			}
			carrying.Go(func() { r.carry(shim) })
		}
	})
	return r
}

func (r *lostEndRelay) dropTurnEnd() <-chan int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drop != nil {
		r.t.Fatal("the relay already has a drop armed; it arms one")
	}
	r.drop = make(chan int, 1)
	return r.drop
}

func (r *lostEndRelay) endsCarried() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.carried)
}

func (r *lostEndRelay) carry(shim net.Conn) {
	r.mu.Lock()
	r.links++
	link := r.links
	r.mu.Unlock()
	daemon, err := net.Dial("unix", r.upstream)
	if err != nil {
		_ = shim.Close()
		return
	}
	cut := sync.OnceFunc(func() {
		_ = shim.Close()
		_ = daemon.Close()
	})
	defer cut()
	go func() {
		defer cut()
		copyRelayed(bufio.NewReader(daemon), shim, func([]byte) bool { return true })
	}()
	copyRelayed(bufio.NewReader(shim), daemon, func(line []byte) bool { return r.passes(link, line) })
}

func (r *lostEndRelay) passes(link int, line []byte) bool {
	var head struct{ Type string }
	if json.Unmarshal(line, &head) != nil || head.Type != shimwire.TypeAgentEnd {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drop != nil && !r.spent {
		r.spent = true
		r.drop <- link
		return false
	}
	r.carried = append(r.carried, link)
	return true
}

func copyRelayed(from *bufio.Reader, to net.Conn, passes func([]byte) bool) {
	for {
		line, err := from.ReadBytes('\n')
		if len(line) > 0 {
			if !passes(line) {
				return
			}
			if _, werr := to.Write(line); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
