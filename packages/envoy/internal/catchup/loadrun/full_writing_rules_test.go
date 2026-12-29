//go:build catchupload

package loadrun

import (
	"encoding/json"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// TestFullWritingOverlap holds back the log's answer to the hour's message until every session has asked for its mail. An
// hour that is stored before the sessions come back waits for that in vain. The writer always owes a copy, as it does beside
// the steady load, so the hour is stored once the numbers up to its last message are.
func TestFullWritingOverlap(t *testing.T) {
	server := fullRulesServer(t, false)
	nc := fullRulesConn(t, server)
	r := fullRulesRun(t)
	r.ctx, r.askWait, r.c.Lose = t.Context(), 5*time.Second, math.MaxInt
	port := server.Addr().(*net.TCPAddr).Port
	r.cluster = &plainCluster{client: []int{port, port, port}}
	r.conns = []*natsgo.Conn{nc, nc, nc}
	for range r.conns {
		r.streams = append(r.streams, must(jetstream.New(nc)))
	}
	r.watchLinks()
	r.writers = []*plainProcess{{name: "writer"}}
	sessions := []int{0, 1, 2}

	all := make(chan struct{})
	var mu sync.Mutex
	asked := map[string]bool{}
	must(nc.Subscribe(fullReadSubject, func(msg *natsgo.Msg) {
		var request fullReadRequest
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		if !asked[request.SID] {
			asked[request.SID] = true
			if len(asked) == len(sessions) {
				close(all)
			}
		}
		mu.Unlock()
		_ = msg.Respond(encodePlain(fullReadAnswer{}))
	}))
	var beside atomic.Bool
	must(nc.Subscribe(fullLogPrefix+">", func(msg *natsgo.Msg) {
		select {
		case <-all:
			beside.Store(true)
		case <-time.After(2 * time.Second):
		}
		_ = msg.Respond(encodePlain(map[string]any{"stream": plainMessages, "seq": fullLogFirst}))
	}))
	var said atomic.Int64
	must(nc.Subscribe(fullControl+"writer", func(msg *natsgo.Msg) {
		marked := uint64(fullLogFirst - 1)
		if said.Add(1) > 2 {
			marked = fullLogFirst
		}
		_ = msg.Respond(encodePlain(fullStanding{Owner: true, Behind: 1, Read: fullLogFirst, Marked: marked}))
	}))
	must(0, nc.Flush())

	back, _ := r.letInWriting(sessions, []int{0, 1, 2})
	defer letOut(back)
	if !beside.Load() {
		t.Error("the hour is stored before all sessions are back: nobody asked while its message waited for the log's answer")
	}
	if said.Load() < 3 {
		t.Error("the hour counts as stored before the writer has stored the numbers up to its last message")
	}
}

// TestFullWritingThrough has one session that came to the end of its mail only before the hour was stored, and one that does
// so again afterwards.
func TestFullWritingThrough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before, after := &fullSession{caught: make(chan time.Time, 1)}, &fullSession{caught: make(chan time.Time, 1)}
		before.caught <- time.Now()
		after.caught <- time.Now()
		time.AfterFunc(time.Second, func() { after.caught <- time.Now() })
		if late := fullThroughAgain(t.Context(), map[int]*fullSession{0: before, 1: after}, time.Minute); late != 1 {
			t.Errorf("%d sessions are late, and only the one that was through before the hour was stored is", late)
		}
	})
}

func TestFullWritingMoments(t *testing.T) {
	at := func(seconds float64) time.Time { return fullSeconds(time.Unix(1000, 0), seconds) }
	c := fullConfigOf(0.004, 1, 1)
	ledger := newFullLedger(c, "log", make([]uint64, c.sessions()))
	for session := range 4 {
		ledger.got[session] = []fullStored{{number: uint64(10 + session), message: 100}, {number: uint64(20 + session), message: 200}, {number: uint64(30 + session), message: 300}}
	}
	ledger.got[4] = []fullStored{{number: 14, message: 100}}
	seen := &fullSeen{
		// Message 300 is one of the steady load.
		kinds: map[uint64]string{100: "outage", 200: "outage"},
		received: []fullReceived{
			{session: 0, number: 10, got: at(2)},
			{session: 0, number: 20, got: at(4)},
			{session: 0, number: 30, got: at(5), confirmed: at(6)},
			{session: 1, number: 11, got: at(2), confirmed: at(3)},
			{session: 1, number: 31, got: at(5), confirmed: at(6)},
			{session: 2, number: 12, got: at(2), confirmed: at(3)},
			{session: 2, number: 22, got: at(7)},
			{session: 3, number: 13, got: at(2)},
			{session: 3, number: 13, got: at(3)},
			{session: 3, number: 23, got: at(4), confirmed: at(5)},
			{session: 4, number: 14, got: at(2), confirmed: at(3)},
		},
	}
	want := []fullWritingMoment{
		{had: at(4), caught: at(6)},
		{missing: 1},
		{had: at(7)},
		{had: at(4), caught: at(5), twice: 1},
		// Fan-out stored one of its two copies.
		{missing: 1},
	}
	for i, got := range fullWritingMoments([]int{0, 1, 2, 3, 4}, 2, ledger, seen) {
		if got != want[i] {
			t.Errorf("session %d: %+v, want %+v", i, got, want[i])
		}
	}
}

// TestFullWritingReports has the new form miss a bound between two forms that miss the same one. Only those two count.
func TestFullWritingReports(t *testing.T) {
	r := fullRulesRun(t)
	from := time.Unix(1000, 0)
	r.atMost("3", "a form before it", 2, 1, "s")
	first := len(r.checks)
	r.reported(func() { r.atMost("3", "the new form", 2, 1, "s") })
	r.reportWriting("collect writing", []int{0}, map[int]*fullSession{0: {returned: from}}, from, from.Add(time.Minute), newFullLedger(r.c, "log", r.newest), &fullSeen{})
	for _, check := range r.checks[first:] {
		if check.Judged {
			t.Errorf("the new form is judged: %+v", check)
		}
	}
	r.atMost("3", "a form after it", 2, 1, "s")
	if judged, broken, _ := r.count(); judged != 2 || broken != 2 {
		t.Errorf("%d bounds are judged and %d do not hold, and both are 2 without the new form", judged, broken)
	}
}

func TestFullWritingForms(t *testing.T) {
	before := *fullBacks
	defer func() { *fullBacks = before }()
	for _, row := range []struct {
		forms string
		known bool
	}{
		{"", true},
		{"collect+writing", true},
		{"collect,collect+writing,collect+even,collect+late", true},
		{"copy+writing", false},
		{"collect+writing+even", false},
		{"collect+far+writing", false},
	} {
		*fullBacks = row.forms
		if err := fullConfigOf(0.004, 1, 1).validate(); (err == nil) != row.known {
			t.Errorf("-full.backs=%s: %v, and the run takes it: %t", row.forms, err, row.known)
		}
	}
}
