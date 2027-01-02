//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestWhatACallCosts(t *testing.T) {
	const count, atOnce, rounds = 200, 8, 8
	dir := os.Getenv("COST_DIR")
	require.NotEmpty(t, dir)
	names := make([]string, count)
	for i := range names {
		names[i] = fmt.Sprintf("ses_%03d", i)
	}
	h := startMailHub(t, names...)
	pprof.Do(context.Background(), pprof.Labels("who", "service"), func(context.Context) { h.run(runsAs{}) })
	sessions := make([]*mailSession, count)
	lists := make([]*native.SessionList, count)
	all := func(do func(i int)) {
		var busy sync.WaitGroup
		for w := range atOnce {
			busy.Go(func() {
				for i := w; i < count; i += atOnce {
					do(i)
				}
			})
		}
		busy.Wait()
	}
	for i, name := range names {
		sessions[i] = h.session(name)
	}
	all(func(i int) { lists[i] = sessions[i].signIn(ownTopic) })
	h.answersRead(names, lists)

	wire := make(chan *natsgo.Msg, 8192)
	for _, subject := range []string{"$JS.API.>", "$KV.>", native.SessionListPrefix + ">"} {
		_, err := h.admin.ChanSubscribe(subject, wire)
		require.NoError(t, err)
	}
	require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
	shows := func(what string, asks func()) {
		for len(wire) != 0 {
			<-wire
		}
		began := time.Now()
		asks()
		took := time.Since(began)
		require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
		t.Logf("QUESTIONS of %s, after %s: %d", what, took, len(wire))
		for len(wire) != 0 {
			msg := <-wire
			line := msg.Subject
			if strings.HasPrefix(line, "$JS.API.") {
				line += " " + string(msg.Data)
			} else {
				line += fmt.Sprintf(" (%d bytes)", len(msg.Data))
			}
			t.Logf("QUESTION %s: %.200s", what, line)
		}
	}
	shows("one repeated sign-in", func() {
		lists[0] = sessions[0].ask(native.SessionListStatusStored, startOn(&lists[0].SessionListBase)).List
	})
	h.answersRead(names, lists)
	shows("one list without a change", func() {
		lists[0] = sessions[0].ask(native.SessionListStatusStored, follows(&lists[0].SessionListBase)).List
	})
	h.answersRead(names, lists)
	shows("one heartbeat with mail", func() { sessions[0].stands() })

	var mu sync.Mutex
	phase := func(name string, settles bool, do func(i int) string) {
		outcomes := map[string]int{}
		var took []time.Duration
		var whole time.Duration
		for round := range rounds {
			out, err := os.Create(filepath.Join(dir, fmt.Sprintf("%s-%d.pprof", name, round)))
			require.NoError(t, err)
			require.NoError(t, pprof.StartCPUProfile(out))
			began := time.Now()
			all(func(i int) {
				asked := time.Now()
				outcome := do(i)
				mu.Lock()
				defer mu.Unlock()
				outcomes[outcome]++
				took = append(took, time.Since(asked))
			})
			whole += time.Since(began)
			pprof.StopCPUProfile()
			require.NoError(t, out.Close())
			if settles {
				h.answersRead(names, lists)
			}
		}
		slices.Sort(took)
		t.Logf("PHASE %s: %d calls in %s, outcomes %v, median %s, 99%% %s", name, len(took), whole, outcomes, took[len(took)/2], took[len(took)*99/100])
	}
	list := func(request func(*native.SessionListBase) native.SessionListRequest) func(int) string {
		return func(i int) string {
			got := sessions[i].call(request(&lists[i].SessionListBase))
			if got.Refusal != nil {
				return got.Refusal.Code
			}
			if got.Result.List != nil {
				lists[i] = got.Result.List
			}
			return got.Result.Status
		}
	}
	phase("signin", true, list(startOn))
	phase("same", true, list(func(base *native.SessionListBase) native.SessionListRequest { return follows(base) }))
	phase("beat", false, func(i int) string { return sessions[i].beats(native.HeartbeatMailRequest{}).State })

	idle, err := os.Create(filepath.Join(dir, "idle-0.pprof"))
	require.NoError(t, err)
	require.NoError(t, pprof.StartCPUProfile(idle))
	time.Sleep(20 * time.Second)
	pprof.StopCPUProfile()
	require.NoError(t, idle.Close())
}
