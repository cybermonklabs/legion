package backlog

import (
	"testing"
	"time"
)

func TestServedReturnWithinAndAfterMinute(t *testing.T) {
	for _, row := range []struct {
		name       string
		after      time.Duration
		newSession bool
	}{
		{"within", time.Minute - time.Nanosecond, false},
		{"at", time.Minute, true},
		{"after", time.Minute + time.Nanosecond, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			at := time.Unix(1000, 0)
			m := New[fullText](0, 100, 100, playWait, func(string, string) {})
			m.SetMailbox("first")
			request := Request{SID: "one", Listed: []uint64{10}, Whole: true, Old: 20, Last: 10, Mailbox: "first"}
			m.Ask(at, 1, request, func(Answer[fullText]) {})
			work := m.Work(at)
			m.Brought(at, work, []Read[fullText]{{Session: 1, Text: fullText{Number: 10}}}, 10, 1)
			m.Answered(1)
			m.drop(m.sessions[1])
			m.came = nil
			m.Tick(at.Add(row.after))
			m.Ask(at.Add(row.after), 1, request, func(Answer[fullText]) {})
			if got := len(m.came) != 0; got != row.newSession {
				t.Fatalf("return after %s counts as new: %t, want %t", row.after, got, row.newSession)
			}
		})
	}
}

func TestServedMemoryExpiresAndRefreshes(t *testing.T) {
	at := time.Unix(1000, 0)
	m := New[fullText](0, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("first")
	serve := func(now time.Time, id int) {
		request := Request{SID: playSID(id), Listed: []uint64{uint64(id)}, Whole: true, Old: 1001, Last: 1000, Mailbox: "first"}
		m.Ask(now, id, request, func(Answer[fullText]) {})
		work := m.Work(now)
		if work.Count == 0 {
			t.Fatalf("session %d has no work", id)
		}
		m.Brought(now, work, []Read[fullText]{{Session: id, Text: fullText{Number: uint64(id)}}}, uint64(id), 1)
		m.Answered(1)
	}
	for id := 1; id <= 180; id++ {
		now := at.Add(time.Duration(id) * time.Second)
		m.Tick(now)
		serve(now, id)
		m.drop(m.sessions[id])
		if len(m.served) > 120 {
			t.Fatalf("held %d served times, want at most two minutes of arrivals", len(m.served))
		}
	}
	m.Tick(at.Add(181 * time.Second))
	serve(at.Add(181*time.Second), 1)
	request := Request{SID: playSID(1), Listed: []uint64{1}, Whole: true, Old: 1001, Last: 1000, Mailbox: "first"}
	for range 100 {
		m.Ask(at.Add(182*time.Second), 1, request, func(Answer[fullText]) {})
		m.Answered(1)
	}
	if !m.served[1].Equal(at.Add(182*time.Second)) || len(m.served) > 120 {
		t.Fatalf("repeated pages did not refresh one retained time: %v", m.served)
	}
	m.drop(m.sessions[1])
	m.Tick(at.Add(241 * time.Second))
	if len(m.served) != 1 || !m.served[1].Equal(at.Add(182*time.Second)) {
		t.Fatalf("after expiry retained %v, want only the refreshed page", m.served)
	}
	m.Tick(at.Add(242 * time.Second))
	if len(m.served) != 1 {
		t.Fatal("served timestamps were scanned again before the next minute")
	}
	m.came = nil
	m.Ask(at.Add(242*time.Second), 1, request, func(Answer[fullText]) {})
	if len(m.came) != 1 {
		t.Fatal("a one-minute-old served time did not count as a new session")
	}
	m.Tick(at.Add(301 * time.Second))
	if len(m.served) != 0 {
		t.Fatalf("expired times remain: %v", m.served)
	}
}

func TestMailboxChangeForgetsServedRush(t *testing.T) {
	at := time.Unix(1000, 0)
	m := New[fullText](0, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("first")
	for id := 1; id <= Rush; id++ {
		m.Ask(at, id, Request{SID: playSID(id), Listed: []uint64{uint64(id)}, Whole: true, Old: 101, Last: 100, Mailbox: "first"}, func(Answer[fullText]) {})
	}
	work := m.Work(at.Add(RushHold))
	var reads []Read[fullText]
	for id := 1; id <= Rush; id++ {
		reads = append(reads, Read[fullText]{Session: id, Text: fullText{Number: uint64(id)}})
	}
	m.Brought(at.Add(RushHold), work, reads, 100, 1)
	m.Answered(Rush)
	if len(m.served) != Rush {
		t.Fatalf("served %d sessions, want %d", len(m.served), Rush)
	}
	m.SetMailbox("second")
	now := at.Add(RushHold + time.Second)
	for id := 1; id <= Rush; id++ {
		m.Ask(now, id, Request{SID: playSID(id), Listed: []uint64{uint64(id)}, Whole: true, Old: 101, Last: 100, Mailbox: "second"}, func(Answer[fullText]) {})
	}
	if work := m.Work(now); work.Count != 0 {
		t.Fatalf("a new mailbox reads during the returning crowd: %+v", work)
	}
}
