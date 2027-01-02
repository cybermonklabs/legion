//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestWhatOneReturnCosts(t *testing.T) {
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
	after := make([]map[string]uint64, count)
	for i, name := range names {
		sessions[i] = h.session(name)
		lists[i] = sessions[i].signIn(ownTopic)
	}
	h.answersRead(names, lists)
	for i, name := range names {
		for range 3 {
			place := h.stores(name, posted{})
			if after[i] == nil {
				after[i] = map[string]uint64{name: place.Seq}
			}
		}
		h.rowNamesAll(name)
	}
	h.fanoutPassesAll()
	returns := func(i int) string {
		s := sessions[i]
		got := s.call(startOn(&lists[i].SessionListBase))
		if got.Refusal != nil {
			return "list " + got.Refusal.Code
		}
		lists[i] = got.Result.List
		beat := s.beats(native.HeartbeatMailRequest{})
		page := s.asksForMail(native.SessionMailRequest{After: after[i]})()
		if page.Refusal != nil {
			return "page " + page.Refusal.Code
		}
		return fmt.Sprintf("%s, beat %s, %d copies", got.Result.Status, beat.State, len(page.Result.Copies))
	}

	wire := make(chan *natsgo.Msg, 8192)
	for _, subject := range []string{"$JS.API.>", "$KV.>", native.SessionListPrefix + ">"} {
		_, err := h.admin.ChanSubscribe(subject, wire)
		require.NoError(t, err)
	}
	require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
	shows := func(what string, asks func() string) {
		for len(wire) != 0 {
			<-wire
		}
		began := time.Now()
		outcome := asks()
		took := time.Since(began)
		require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
		t.Logf("QUESTIONS of %s (%s) after %s: %d", what, outcome, took, len(wire))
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
	shows("one return", func() string { return returns(0) })
	for range 1100 {
		h.says("notifications.agent.ses_999")
	}
	lists[1] = sessions[1].ask(native.SessionListStatusStored, startOn(&lists[1].SessionListBase)).List
	h.answersRead(names, lists)
	shows("one return whose group nobody has read", func() string { return returns(1) })
	h.answersRead(names, lists)

	allocs := func(name string) {
		runtime.GC()
		runtime.GC()
		out, err := os.Create(filepath.Join(dir, name))
		require.NoError(t, err)
		require.NoError(t, pprof.Lookup("allocs").WriteTo(out, 0))
		require.NoError(t, out.Close())
	}
	var mu sync.Mutex
	outcomes := map[string]int{}
	var whole time.Duration
	allocs("return-allocs-before")
	for round := range rounds {
		out, err := os.Create(filepath.Join(dir, fmt.Sprintf("return-%d.pprof", round)))
		require.NoError(t, err)
		require.NoError(t, pprof.StartCPUProfile(out))
		began := time.Now()
		var busy sync.WaitGroup
		for w := range atOnce {
			busy.Go(func() {
				for i := w; i < count; i += atOnce {
					outcome := returns(i)
					mu.Lock()
					outcomes[outcome]++
					mu.Unlock()
				}
			})
		}
		busy.Wait()
		whole += time.Since(began)
		pprof.StopCPUProfile()
		require.NoError(t, out.Close())
		if round == 0 {
			allocs("return-allocs-after")
		}
		h.answersRead(names, lists)
	}
	t.Logf("PHASE return: %d returns in %s, outcomes %v", rounds*count, whole, outcomes)
}

func (h *mailHub) answersRead(names []string, lists []*native.SessionList) {
	h.t.Helper()
	read := h.lastNumber()
	for i, name := range names {
		row, before := h.rows[name], ""
		if row.List != nil {
			if before = row.List.WriteID; before == lists[i].Write {
				continue
			}
		}
		row.LogID = h.logName()
		row.List = &native.FanoutListEntry{
			LogSeq: lists[i].ListSeq, WriteID: lists[i].Write, FirstSeq: lists[i].ListSeq, WriteBefore: before, StoredAt: 1,
			LogID: h.logName(), RecordsID: h.ids[recordsStream],
		}
		h.putRow(name, row)
	}
	h.fanoutPasses(read)
}
