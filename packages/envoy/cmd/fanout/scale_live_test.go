//go:build natslive && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func number(name string, standard int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return standard
}

func (c *copying) listFast(session, old, to string, topics []string, js nats.JetStreamContext) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if old != "" {
		at, _, err := c.records.ReadReplaced(ctx, session)
		if err != nil {
			return err
		}
		if written, err := c.records.WriteReplaced(ctx, 5*time.Second, at, stores.Replaced{Sessions: []stores.ReplacedName{{Session: old, Since: 1}}}, false); err != nil || written.WriteError != nil {
			return fmt.Errorf("names: %v %v", err, written.WriteError)
		}
	}
	at, _, err := c.records.ReadListCopy(ctx, session)
	if err != nil {
		return err
	}
	scope, err := json.Marshal(native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, BindingGeneration: 1, OnBehalfOf: "person:alex@example.com", Member: native.TokenMemberFull})
	if err != nil {
		return err
	}
	change := uint64(1)
	entry := listentry.Entry{Write: id.New(), Count: 1, List: listentry.List{
		ContextID: rights, Scope: scope, Topics: topics, ListID: "list-" + session, TakenOff: map[string][]string{}, SignIn: true, CameBy: &change,
	}}
	if to != "" {
		entry.List.Topics, entry.List.Handover = nil, &listentry.HandoverTo{To: to, Since: 1, OfList: 1}
	}
	header, body, err := listentry.Encode(entry)
	if err != nil {
		return err
	}
	ack, err := js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body})
	if err != nil {
		return err
	}
	written, err := c.records.WriteListCopy(ctx, 5*time.Second, at, stores.ListCopy{
		RecordsID: at.StoreID, LogID: c.logID,
		Newest: &stores.FinishedList{Seq: ack.Sequence, FirstSeq: ack.Sequence, Write: entry.Write, FirstWrite: entry.Write, Count: 1, LoggedAt: time.Now().UnixMilli(), List: body},
	}, false)
	if err == nil {
		err = written.WriteError
	}
	return err
}

func taken(p *replica, from int) (lines []string, all int) {
	for _, line := range strings.Split(p.logs.String(), "\n") {
		if strings.Contains(line, "a slice is taken and begins") || strings.Contains(line, "read to the log's end for the first time") {
			lines = append(lines, line)
		}
	}
	return lines[min(from, len(lines)):], len(lines)
}

type piece struct {
	at   time.Time
	data []byte
}

func carry(from, to net.Conn, delay time.Duration) {
	pieces := make(chan piece, 1<<14)
	go func() {
		defer close(pieces)
		for {
			b := make([]byte, 32<<10)
			n, err := from.Read(b)
			if n > 0 {
				pieces <- piece{time.Now().Add(delay), b[:n]}
			}
			if err != nil {
				return
			}
		}
	}()
	for p := range pieces {
		if d := time.Until(p.at); d > 0 {
			time.Sleep(d)
		}
		if _, err := to.Write(p.data); err != nil {
			break
		}
	}
	_ = to.Close()
	_ = from.Close()
	for range pieces {
	}
}

func farther(t *testing.T, target string, delay time.Duration) string {
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			go carry(client, server, delay)
			go carry(server, client, delay)
		}
	}()
	return listener.Addr().String()
}

// compareLists records that the read service has compared every list with the log, as it has in normal running.
func (c *copying) compareLists(t *testing.T) {
	ctx, end := context.WithTimeout(t.Context(), 20*time.Second)
	defer end()
	info, err := c.logJS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	at, _, err := c.records.ReadDuty(ctx, stores.DutyLists)
	if err != nil {
		t.Fatal(err)
	}
	done, err := stores.EncodeCompared(stores.Compared{LogID: "the-log", RecordsID: at.StoreID, LogLast: info.State.LastSeq})
	if err != nil {
		t.Fatal(err)
	}
	duty := stores.Duty{Holder: strings.Repeat("0a", 16), Since: 1, DoneFor: done}
	if written, err := c.records.WriteDuty(ctx, 5*time.Second, at, duty, false); err != nil || written.WriteError != nil {
		t.Fatalf("the comparison of the lists: %v %v", err, written.WriteError)
	}
	t.Logf("every list is compared up to message %d", info.State.LastSeq)
}

func profileOf(i int) string {
	return fmt.Sprintf("SCALE_PROFILE=%s/fanout-%d", os.Getenv("SCALE_PROFILES"), i)
}

func (p *replica) profile() { _ = p.command.Process.Signal(syscall.SIGUSR1) }

func used(p *replica) time.Duration {
	text, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", p.command.Process.Pid))
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(text[strings.LastIndexByte(string(text), ')')+1:]))
	user, _ := strconv.Atoi(fields[11])
	system, _ := strconv.Atoi(fields[12])
	return time.Duration(user+system) * 10 * time.Millisecond
}

func TestScaleTakeover(t *testing.T) {
	sessions, rate := number("SCALE_SESSIONS", 21700), number("SCALE_RATE", 340)
	c := newCopying(t, number("SCALE_SETS", 1))
	if delay := time.Duration(number("SCALE_DELAY_US", 0)) * time.Microsecond; delay > 0 {
		c.log.target = farther(t, c.log.target, delay)
	}
	c.createRecords(t)
	first := c.start(t, "GOMAXPROCS=2", profileOf(1))
	first.awaitReady(t)
	c.awaitPlaces(t)
	c.sessions = map[string]int{}
	names := make([]string, sessions)
	for i := range names {
		names[i] = fmt.Sprintf("ses_scale%d", i)
		c.sessions[names[i]] = topology.FanoutSliceOf(names[i])
	}
	topics := make([]string, 20)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.github.example.repository.pull.%d.>", 10000+i)
	}
	began := time.Now()
	todo := make(chan int)
	var workers sync.WaitGroup
	for range 48 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range todo {
				old, to := "", ""
				switch {
				case i%20 == 1:
					old = names[i-1]
				case i%20 == 0 && i+1 < len(names):
					to = names[i+1]
				}
				if err := c.listFast(names[i], old, to, topics, c.logJS); err != nil {
					t.Errorf("the list of %s: %v", names[i], err)
				}
			}
		}()
	}
	for i := range names {
		todo <- i
	}
	close(todo)
	workers.Wait()
	t.Logf("%d lists after %s", sessions, time.Since(began))
	if t.Failed() {
		return
	}
	if number("SCALE_COMPARED", 0) != 0 {
		c.compareLists(t)
	}
	stop, ended := make(chan struct{}), make(chan struct{})
	sent := 0
	go func() {
		defer close(ended)
		tick := time.NewTicker(time.Second / 20)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			for range rate / 20 {
				name := names[sent%len(names)]
				if _, err := c.logJS.PublishAsync("notifications.agent."+name, []byte(fmt.Sprintf(`{"event_id":"e%d","source":"agent","source_event_id":"e%d","topic":"notifications.agent.%s","dedupe_key":"e%d","issued_at":%d,"payload_summary":"text","trace_id":"t"}`, sent, sent, name, sent, time.Now().UnixMilli()))); err != nil {
					t.Errorf("mail: %v", err)
					return
				}
				sent++
			}
		}
	}()
	written, writes := make(chan struct{}), 0
	go func() {
		defer close(written)
		tick := time.NewTicker(time.Second / 20)
		defer tick.Stop()
		for i := 2; ; i++ {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			if i %= len(names); i%20 < 2 {
				continue
			}
			if err := c.listFast(names[i], "", "", topics, c.logJS); err != nil {
				t.Logf("the later list of %s: %v", names[i], err)
				continue
			}
			writes++
		}
	}()
	defer func() {
		close(stop)
		<-ended
		<-written
		t.Logf("%d messages sent, %d copies, %d later lists", sent, c.copies(t), writes)
	}()
	wait := func(p *replica, from, want int) (int, time.Duration) {
		since, before := time.Now(), used(p)
		defer func() { t.Logf("   the process used %s of processors", used(p)-before) }()
		got, all := taken(p, from)
		for ; len(got) < want && time.Since(since) < 3*time.Minute; got, all = taken(p, from) {
			testwait.Pause(50 * time.Millisecond)
		}
		for _, line := range got {
			t.Logf("   %s", line)
		}
		for _, line := range strings.Split(p.logs.String(), "\n") {
			if strings.Contains(line, "handovers that the log holds") {
				t.Logf("   %s", line)
			}
		}
		return all, time.Since(since)
	}
	settle := time.Duration(number("SCALE_SETTLE", 30)) * time.Second
	testwait.Pause(settle)
	second := c.start(t, "GOMAXPROCS=2", profileOf(2))
	_, took := wait(second, 0, 8)
	second.awaitReady(t)
	t.Logf("== the second replica took its four slices in %s", took)
	testwait.Pause(settle)
	_, secondSaid := taken(second, 0)
	before, since := used(second), time.Now()
	second.profile()
	testwait.Pause(settle)
	second.profile()
	t.Logf("with four slices and no takeover the process used %s of processors in %s", used(second)-before, time.Since(since))
	testwait.Pause(time.Second)
	second.profile()
	if err := first.command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	secondSaid, took = wait(second, secondSaid, 8)
	second.profile()
	t.Logf("== the other took four slices after a stop in %s", took)
	testwait.Pause(settle)
	third := c.start(t, "GOMAXPROCS=2", profileOf(3))
	_, took = wait(third, 0, 8)
	t.Logf("== a new one took four slices in %s", took)
	testwait.Pause(settle)
	_, secondSaid = taken(second, 0)
	if err := third.command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, took = wait(second, secondSaid, 8)
	t.Logf("== the other took four slices after a kill in %s", took)
}
