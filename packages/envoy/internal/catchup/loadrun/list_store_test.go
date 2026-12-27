//go:build catchupload

package loadrun

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testport"
	"golang.org/x/sys/unix"
)

type listConfig struct {
	Disk, Questions, Sync, Fault                                                                                                                         string
	Bytes                                                                                                                                                int64
	Aged                                                                                                                                                 int
	Subjects, Payload, Present, Away, Long, ShortEntries, LongEntries, Replicas, Outage, Slices, Limit, Page, Blocks, Pending                            int
	Messages, Entries, BusyMessages, BusyEntries, State, AwayShare, OldReads, OldBlocks, CPU, Memory, ReturnMemory, GrowthShare, DropSignal, DropReceipt float64
	Steady, Busy, After, Pause, Heartbeat, Renew, Lease, Gather, CacheDrop, Cold, Ask, Settle, ReturnBy, Failover, Takeover, StopFor, FaultPart, RateFor time.Duration
	PublishBy, ListBy, PlaceBy, EntryBy, ReceiptBy                                                                                                       time.Duration
	RecordMax, GrowthSlack                                                                                                                               int64
	MemoryRecords                                                                                                                                        bool
	Rates                                                                                                                                                string
}

var listFlags = func() *listConfig {
	c := &listConfig{}
	flag.StringVar(&c.Disk, "list.disk", "", "One or three comma-separated store roots")
	flag.StringVar(&c.Questions, "list.questions", "1,3,4,5,6,last,rates", "Parts to run; store prepares only")
	flag.StringVar(&c.Sync, "list.sync", "always", "Server sync interval: always or 2m")
	flag.StringVar(&c.Fault, "list.fault", "", "Planted fault: drop, slow, hold, far, reverse, double")
	flag.Int64Var(&c.Bytes, "list.bytes", 100_000_000_000, "Log byte limit")
	flag.IntVar(&c.Aged, "list.aged", 124_000_000, "Present-list and place overwrites; reduced values are short runs, not a production result")
	for _, p := range []struct {
		v    *int
		n    string
		d    int
		help string
	}{
		{&c.Subjects, "subjects", 800_000, "Different log subjects"}, {&c.Payload, "message-bytes", 3250, "Log body bytes"}, {&c.Present, "present", 21700, "Present sessions"}, {&c.Away, "away", 4300, "Away sessions"}, {&c.Long, "long", 50, "Long away sessions"}, {&c.ShortEntries, "short-entries", 116, "Initial entries of each short away session"}, {&c.LongEntries, "long-entries", 1900, "Initial entries of each long away session"}, {&c.Replicas, "replicas", 12, "Replica processes"}, {&c.Outage, "outage", 40, "Unread entries per returning present session"}, {&c.Slices, "slices", 4, "Writer slices"}, {&c.Limit, "list-limit", 65536, "Maximum encoded list bytes"}, {&c.Page, "page", 100, "Messages per session read"}, {&c.Blocks, "blocks", 1, "Old blocks in flight"}, {&c.Pending, "pending", 2000, "Preparation publishes in flight"},
	} {
		flag.IntVar(p.v, "list."+p.n, p.d, p.help)
	}
	for _, p := range []struct {
		v    *float64
		n    string
		d    float64
		help string
	}{
		{&c.Messages, "messages", 270, "Steady log messages per second"}, {&c.Entries, "entries", 240, "Steady recipient entries per second, excluding the all-mail session"}, {&c.BusyMessages, "busy-messages", 700, "Peak log messages per second"}, {&c.BusyEntries, "busy-entries", 500, "Peak recipient entries per second"}, {&c.State, "state", 820, "State writes per second"}, {&c.AwayShare, "away-share", .2, "Recipient entries addressed to away sessions"}, {&c.OldReads, "old-reads", 1, "Cold reads per second"}, {&c.OldBlocks, "old-blocks", 10, "Evenly spaced old-block requests per second; aggregate safety cap with unaddressed direct gets"}, {&c.CPU, "cpu", 3.5, "Maximum CPUs per server"}, {&c.Memory, "memory", .7, "Server memory share for question 1"}, {&c.ReturnMemory, "return-memory", .85, "Server memory share for question 4"}, {&c.GrowthShare, "growth-share", .25, "Allowed growth divided by last-third record bytes"}, {&c.DropSignal, "drop-signal", 1000, "Lose every Nth signal; zero disables"}, {&c.DropReceipt, "drop-receipt", 1000, "Lose every Nth successful receipt answer; zero disables"},
	} {
		flag.Float64Var(p.v, "list."+p.n, p.d, p.help)
	}
	for _, p := range []struct {
		v    *time.Duration
		n    string
		d    time.Duration
		help string
	}{
		{&c.Steady, "steady", 30 * time.Minute, "Steady part"}, {&c.Busy, "busy", 2 * time.Minute, "Peak part"}, {&c.After, "after", 3 * time.Minute, "After-peak part"}, {&c.Pause, "pause", 100 * time.Millisecond, "Minimum session write-start spacing"}, {&c.Heartbeat, "heartbeat", 90 * time.Second, "Session heartbeat"}, {&c.Renew, "renew", 3 * time.Second, "Slice renewal"}, {&c.Lease, "lease", 9 * time.Second, "Slice expiry"}, {&c.Gather, "gather", 5 * time.Millisecond, "Replica gathering window"}, {&c.CacheDrop, "cache-drop", 10 * time.Second, "Page-cache eviction period during returns"}, {&c.Cold, "cold", time.Minute, "Minimum old-block idle interval"}, {&c.Ask, "ask", 2 * time.Second, "Session request timeout"}, {&c.Settle, "settle", 92 * time.Second, "Final present-session drain bound"}, {&c.ReturnBy, "return-by", 5 * time.Minute, "Question 4 completion bound"}, {&c.Failover, "failover", 2 * time.Minute, "Server write recovery bound"}, {&c.Takeover, "takeover", 15 * time.Second, "Replica and writer recovery bound"}, {&c.StopFor, "stop-for", 20 * time.Second, "Server stopped duration"}, {&c.FaultPart, "fault-part", time.Minute, "Load duration around process faults"}, {&c.RateFor, "rate-for", 2 * time.Minute, "Each final rate step"}, {&c.PublishBy, "publish-by", time.Second, "Publish p99 bound"}, {&c.ListBy, "list-by", time.Second, "List-write p99 bound"}, {&c.PlaceBy, "place-by", time.Second, "Place-write p99 bound"}, {&c.EntryBy, "entry-by", time.Second, "Store-to-list p99 bound"}, {&c.ReceiptBy, "receipt-by", 2 * time.Second, "Store-to-receipt p99 bound"},
	} {
		flag.DurationVar(p.v, "list."+p.n, p.d, p.help)
	}
	flag.Int64Var(&c.RecordMax, "list.record-max", 5_000_000_000, "Maximum record file bytes per server")
	flag.Int64Var(&c.GrowthSlack, "list.growth-slack", 16_000_000, "Record growth slack bytes")
	flag.BoolVar(&c.MemoryRecords, "list.memory-records", false, "Store lists and places in an R3 memory stream")
	flag.StringVar(&c.Rates, "list.rates", "750,1000,1500", "Recipient rates attempted after rows are stored")
	return c
}()

func (c listConfig) validate() error {
	if c.Present < 1 || c.Away < 1 || c.Long < 0 || c.Long > c.Away || c.Subjects < 1 || c.Payload < 1 || c.Payload > len(plainLetters) || c.Bytes < 1 || c.Aged < 1 || c.Replicas < 1 || c.Slices < 1 || c.Pending < 1 || c.Page < 1 || c.Blocks < 1 || c.Limit < 32 {
		return errors.New("invalid list store or session dimensions")
	}
	if c.Pause <= 0 || c.Heartbeat <= 0 || c.Gather <= 0 || c.Renew <= 0 || c.Lease <= c.Renew || c.Ask <= 0 || c.CacheDrop <= 0 || c.Settle <= 0 || c.OldBlocks <= 0 {
		return errors.New("invalid list timing or old-block rate")
	}
	if c.Sync != "always" && c.Sync != "2m" {
		return errors.New("list.sync must be always or 2m")
	}
	return nil
}
func (c listConfig) recordStream() string {
	if c.MemoryRecords {
		return listMemory
	}
	return listRecords
}
func (c listConfig) allSID() string { return listSession(c.Present + c.Away) }
func (c listConfig) group(sid string) string {
	if sid == c.allSID() {
		return "all"
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(sid, "s"))
	if n < c.Present {
		return "present"
	}
	if n >= c.Present+c.Away-c.Long {
		return "long"
	}
	return "away"
}

type listBlock struct {
	Index, First, Last uint64
	Bytes              int64
}
type listStore struct {
	t                       *testing.T
	ctx                     context.Context
	cancel                  context.CancelFunc
	c                       listConfig
	cluster                 *plainCluster
	nc                      *natsgo.Conn
	js                      jetstream.JetStream
	out                     string
	identity                [16]byte
	away                    [][]listItem
	blocks                  []listBlock
	tail                    uint64
	fillSeconds, ageSeconds float64
	fillCount               int
	eventsMu                sync.Mutex
	events                  []plainEvent
}

func (s *listStore) event(format string, args ...any) {
	e := plainEvent{At: time.Now(), What: fmt.Sprintf(format, args...)}
	s.eventsMu.Lock()
	s.events = append(s.events, e)
	s.eventsMu.Unlock()
	fmt.Printf("LIST %s %s\n", e.At.UTC().Format("15:04:05.000"), e.What)
}
func startListStore(t *testing.T, c listConfig, out string) *listStore {
	t.Helper()
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0755); err != nil {
		t.Fatal(err)
	}
	given := strings.Split(c.Disk, ",")
	if c.Disk == "" {
		given = []string{t.TempDir()}
	}
	if len(given) != 1 && len(given) != 3 {
		t.Fatal("list.disk needs one or three roots")
	}
	roots := make([]string, 3)
	for i := range roots {
		roots[i] = must(os.MkdirTemp(given[i%len(given)], "list-"))
		t.Cleanup(func() { _ = os.RemoveAll(roots[i]) })
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := &listStore{t: t, ctx: ctx, cancel: cancel, c: c, out: out, away: make([][]listItem, c.Away)}
	var disks []plainDisk
	for i := range given {
		disks = append(disks, measureDisk(t, roots[i]))
	}
	mustWriteList(t, filepath.Join(out, "machine.json"), encodePlain(map[string]any{"config": c, "disks": disks, "server_memory": plainServerMemory, "server_go_limit": plainServerGoLimit, "server_cpus": plainServerProcs}))
	cluster := &plainCluster{roots: roots, logs: out, sync: "2m", members: make([]*plainProcess, 3)}
	s.cluster = cluster
	held := make([][]net.Listener, 3)
	routes := make([]string, 3)
	hosts := make([]string, 3)
	routePorts := make([]int, 3)
	for i := range 3 {
		port := func() int {
			l := must(testport.ListenLoopback())
			held[i] = append(held[i], l)
			return l.Addr().(*net.TCPAddr).Port
		}
		cluster.client = append(cluster.client, port())
		cluster.monitor = append(cluster.monitor, port())
		cluster.profile = append(cluster.profile, port())
		routePorts[i] = port()
		hosts[i], _, _ = net.SplitHostPort(held[i][3].Addr().String())
		routes[i] = fmt.Sprintf("nats-route://%s", held[i][3].Addr())
	}
	for i := range 3 {
		mustMkdirList(t, cluster.dir(i))
		for _, setting := range []string{"always", "2m"} {
			config := fmt.Sprintf("server_name: n%d\nlisten: 127.0.0.1:%d\nhttp: 127.0.0.1:%d\nprof_port: %d\nmax_connections: 200000\njetstream { store_dir: %q, max_file_store: 400GB, max_memory_store: 1GB, sync_interval: %q }\ncluster { name: list, listen: %q, routes: [%q,%q,%q] }\n", i+1, cluster.client[i], cluster.monitor[i], cluster.profile[i], cluster.dir(i), setting, net.JoinHostPort(hosts[i], strconv.Itoa(routePorts[i])), routes[0], routes[1], routes[2])
			mustWriteList(t, cluster.config(i, setting), []byte(config))
		}
	}
	for i := range 3 {
		for _, l := range held[i] {
			_ = l.Close()
		}
		cluster.startMember(t, i)
	}
	s.nc = must(natsgo.Connect(cluster.urls(), plainOptions("list-driver")...))
	t.Cleanup(s.nc.Close)
	s.js = must(jetstream.New(s.nc, jetstream.WithPublishAsyncMaxPending(c.Pending)))
	s.create(jetstream.StreamConfig{Name: listLog, Subjects: []string{"list.log.>"}, Storage: jetstream.FileStorage, Replicas: 3, MaxBytes: c.Bytes, Discard: jetstream.DiscardOld, AllowDirect: true, Duplicates: 2 * time.Minute})
	subjects := []string{"list.*", "place.*", "topics.*", "slice.*"}
	if c.MemoryRecords {
		subjects = []string{"topics.*", "slice.*"}
	}
	s.create(jetstream.StreamConfig{Name: listRecords, Subjects: subjects, Storage: jetstream.FileStorage, Replicas: 3, MaxMsgsPerSubject: 1, AllowRollup: true, Discard: jetstream.DiscardNew, AllowDirect: true})
	s.create(jetstream.StreamConfig{Name: plainState, Subjects: []string{"$KV.plain_state.>"}, Storage: jetstream.FileStorage, Replicas: 3, MaxMsgsPerSubject: 1, AllowRollup: true, Discard: jetstream.DiscardNew})
	info := s.info(listLog)
	copy(s.identity[:], []byte(info.Created.UTC().Format("20060102150405.000000000")))
	s.place(false)
	return s
}
func mustMkdirList(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
}
func mustWriteList(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0644); err != nil {
		t.Fatal(err)
	}
}
func (s *listStore) create(c jetstream.StreamConfig) {
	deadline := time.Now().Add(time.Minute)
	for {
		ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
		_, err := s.js.CreateStream(ctx, c)
		cancel()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
func (s *listStore) info(name string) *jetstream.StreamInfo {
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	st, err := s.js.Stream(ctx, name)
	if err != nil {
		s.t.Fatal(err)
	}
	return st.CachedInfo()
}
func (s *listStore) place(all bool) {
	for _, name := range []string{listRecords, listLog, plainState, listMemory} {
		if name == listMemory && !s.c.MemoryRecords {
			continue
		}
		want := "n1"
		if !all {
			if name == listLog {
				want = "n2"
			}
			if name == plainState {
				want = "n3"
			}
		}
		s.lead(name, want)
	}
}
func (s *listStore) lead(name, want string) {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
		var info jetstream.StreamInfo
		err := plainAPI(ctx, s.nc, "STREAM.INFO."+name, nil, &info)
		cancel()
		if err == nil && info.Cluster != nil && info.Cluster.Leader == want && currentCopies(&info) == 2 {
			s.event("%s leader=%s", name, want)
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("%s leader %s: %+v %v", name, want, info.Cluster, err)
		}
		if err == nil && info.Cluster != nil && info.Cluster.Leader != "" && info.Cluster.Leader != want {
			ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
			_ = plainAPI(ctx, s.nc, "STREAM.LEADER.STEPDOWN."+name, map[string]any{"placement": map[string]string{"preferred": want}}, nil)
			cancel()
		}
		time.Sleep(200 * time.Millisecond)
	}
}
func (s *listStore) msg(n int, recipients []string) *natsgo.Msg {
	m := natsgo.NewMsg(fmt.Sprintf("list.log.%06d", n%s.c.Subjects))
	if len(recipients) > 0 {
		m.Header.Set(listRecipients, strings.Join(recipients, ","))
	}
	m.Header.Set(listMessageID, fmt.Sprintf("fill-%d", n))
	m.Data = plainLetters[:s.c.Payload]
	return m
}
func (s *listStore) fill() {
	began := time.Now()
	estimated := max(1, int(s.c.Bytes/int64(s.c.Payload+110)))
	totalAway := (s.c.Away-s.c.Long)*s.c.ShortEntries + s.c.Long*s.c.LongEntries
	if totalAway > estimated {
		s.t.Fatalf("%d away entries cannot spread over about %d log messages; reduce short-run session dimensions", totalAway, estimated)
	}
	type sent struct {
		future jetstream.PubAckFuture
		away   int
	}
	pending := make(chan sent, s.c.Pending)
	var acks sync.WaitGroup
	var failures int
	var failMu sync.Mutex
	acks.Go(func() {
		for p := range pending {
			select {
			case ack := <-p.future.Ok():
				if p.away >= 0 {
					s.away[p.away] = append(s.away[p.away], listItem{Seq: ack.Sequence, Direct: true, Project: 1})
				}
				s.tail = max(s.tail, ack.Sequence)
			case err := <-p.future.Err():
				failMu.Lock()
				failures++
				if failures < 5 {
					s.event("fill error: %v", err)
				}
				failMu.Unlock()
			}
		}
	})
	nextAway := 0
	awayAt := 0
	remaining := make([]int, s.c.Away)
	for i := range remaining {
		remaining[i] = s.c.ShortEntries
		if i >= s.c.Away-s.c.Long {
			remaining[i] = s.c.LongEntries
		}
	}
	count := 0
	lastReport := time.Now()
	for {
		batch := min(s.c.Pending, estimated/20+1)
		for range batch {
			n := count
			var recipients []string
			a := -1
			if nextAway < totalAway && n >= int(int64(nextAway)*int64(estimated)/int64(max(1, totalAway))) {
				found := false
				for range len(remaining) {
					j := awayAt % len(remaining)
					awayAt++
					if remaining[j] > 0 {
						remaining[j]--
						a = j
						found = true
						break
					}
				}
				if !found {
					s.t.Fatal("away assignment exhausted before its declared count")
				}
				recipients = []string{listSession(s.c.Present + a)}
				nextAway++
			}
			future, err := s.js.PublishMsgAsync(s.msg(n, recipients), jetstream.WithStallWait(time.Minute))
			if err != nil {
				s.t.Fatal(err)
			}
			pending <- sent{future, a}
			count++
		}
		<-s.js.PublishAsyncComplete()
		if count >= estimated {
			info := s.info(listLog)
			if info.State.FirstSeq > 1 {
				break
			}
		}
		if time.Since(lastReport) >= time.Minute {
			s.event("fill messages=%d seconds=%.3f", count, time.Since(began).Seconds())
			lastReport = time.Now()
		}
	}
	close(pending)
	acks.Wait()
	if failures != 0 {
		s.t.Fatalf("%d fill publishes failed", failures)
	}
	if nextAway != totalAway {
		s.t.Fatalf("fill assigned %d of %d away entries", nextAway, totalAway)
	}
	s.fillCount = count
	s.fillSeconds = time.Since(began).Seconds()
	s.event("fill messages=%d seconds=%.6f messages_per_second=%.3f payload_bytes_per_second=%.3f", count, s.fillSeconds, float64(count)/s.fillSeconds, float64(count*s.c.Payload)/s.fillSeconds)
	s.blocks = s.scanBlocks()
	s.writeBlocks()
	s.census("filled")
}
func (s *listStore) scanBlocks() []listBlock {
	dir := filepath.Join(s.cluster.dir(0), "jetstream", "$G", "streams", listLog, "msgs")
	names, err := filepath.Glob(filepath.Join(dir, "*.blk"))
	if err != nil {
		s.t.Fatal(err)
	}
	var blocks []listBlock
	for _, name := range names {
		file, err := os.Open(name)
		if err != nil {
			s.t.Fatal(err)
		}
		stat := must(file.Stat())
		var first, last uint64
		offset := int64(0)
		var hdr [22]byte
		for offset+22 <= stat.Size() {
			if _, err := file.ReadAt(hdr[:], offset); err != nil {
				s.t.Fatal(err)
			}
			length := binary.LittleEndian.Uint32(hdr[:4]) &^ uint32(1<<31)
			seq := binary.LittleEndian.Uint64(hdr[4:12])
			if length < 30 || offset+int64(length) > stat.Size() {
				s.t.Fatalf("invalid log block %s at %d", name, offset)
			}
			if seq&(uint64(3)<<62) == 0 && seq > 0 {
				if first == 0 {
					first = seq
				}
				last = seq
			}
			offset += int64(length)
		}
		_ = file.Close()
		if first != 0 {
			idx := must(strconv.ParseUint(strings.TrimSuffix(filepath.Base(name), ".blk"), 10, 64))
			blocks = append(blocks, listBlock{idx, first, last, stat.Size()})
		}
	}
	slices.SortFunc(blocks, func(a, b listBlock) int {
		if a.First < b.First {
			return -1
		}
		return 1
	})
	return blocks
}
func (s *listStore) writeBlocks() {
	mustWriteList(s.t, filepath.Join(s.out, "blocks.json"), encodePlain(s.blocks))
}
func (s *listStore) age() {
	began := time.Now()
	stream := s.c.recordStream()
	present := s.c.Present + 1
	revisions := make([][2]uint64, present)
	seq := s.info(stream).State.LastSeq
	type quiet struct {
		subject string
		body    []byte
	}
	quietRecords := make([]quiet, 0, (s.c.Present+s.c.Away+1)+2*s.c.Away)
	for i := range s.c.Present + s.c.Away + 1 {
		quietRecords = append(quietRecords, quiet{"topics." + listSession(i), plainLetters[:400]})
	}
	for i, entries := range s.away {
		body := must(encodeList(listRecord{Identity: s.identity, Looked: s.tail, Entries: entries}, s.c.Limit))
		quietRecords = append(quietRecords, quiet{"list." + listSession(s.c.Present+i), body}, quiet{"place." + listSession(s.c.Present+i), encodeListPlace(listPlace{Identity: s.identity})})
	}
	// The quiet records must pin blocks throughout the complete overwrite history.
	next := 0
	lastReport := time.Now()
	var futures []jetstream.PubAckFuture
	futures = make([]jetstream.PubAckFuture, 0, s.c.Pending)
	flush := func() {
		for _, f := range futures {
			select {
			case <-f.Ok():
			case err := <-f.Err():
				s.t.Fatalf("ageing publish: %v", err)
			}
		}
		futures = futures[:0]
	}
	publish := func(subject string, body []byte, revision uint64, conditional bool) uint64 {
		m := natsgo.NewMsg(subject)
		m.Data = body
		if conditional {
			m.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(revision, 10))
		}
		f, err := s.js.PublishMsgAsync(m, jetstream.WithStallWait(time.Minute))
		if err != nil {
			s.t.Fatal(err)
		}
		futures = append(futures, f)
		if len(futures) == cap(futures) {
			flush()
		}
		seq++
		return seq
	}
	for n := range s.c.Aged {
		i := (n / 2) % present
		kind := n % 2
		sid := listSession(i)
		if i == s.c.Present {
			sid = s.c.allSID()
		}
		subject := "list." + sid
		var body []byte
		if kind == 0 {
			body = must(encodeList(listRecord{Identity: s.identity, Looked: s.tail}, s.c.Limit))
		} else {
			subject = "place." + sid
			body = encodeListPlace(listPlace{Identity: s.identity, Floor: s.tail})
		}
		revisions[i][kind] = publish(subject, body, revisions[i][kind], true)
		for next < len(quietRecords) && int64(next)*int64(s.c.Aged) <= int64(n)*int64(len(quietRecords)) {
			q := quietRecords[next]
			if s.c.MemoryRecords && strings.HasPrefix(q.subject, "topics.") {
				flush()
				must(s.js.Publish(s.ctx, q.subject, q.body))
				seq = s.info(stream).State.LastSeq
			} else {
				publish(q.subject, q.body, 0, false)
			}
			next++
		}
		if time.Since(lastReport) >= time.Minute {
			flush()
			s.census(fmt.Sprintf("ageing-%d", n))
			s.event("ageing overwrites=%d seconds=%.3f rate=%.3f", n, time.Since(began).Seconds(), float64(n)/time.Since(began).Seconds())
			lastReport = time.Now()
		}
	}
	for next < len(quietRecords) {
		q := quietRecords[next]
		if s.c.MemoryRecords && strings.HasPrefix(q.subject, "topics.") {
			flush()
			must(s.js.Publish(s.ctx, q.subject, q.body))
			seq = s.info(stream).State.LastSeq
		} else {
			publish(q.subject, q.body, 0, false)
		}
		next++
	}
	flush()
	s.ageSeconds = time.Since(began).Seconds()
	s.event("ageing overwrites=%d seconds=%.6f overwrites_per_second=%.3f", s.c.Aged, s.ageSeconds, float64(s.c.Aged)/s.ageSeconds)
	s.census("aged")
}
func (s *listStore) prepare() {
	s.fill()
	if !s.c.MemoryRecords {
		s.age()
	}
	s.cluster.restartAll(s.t, s.c.Sync)
	if s.c.MemoryRecords {
		s.create(jetstream.StreamConfig{Name: listMemory, Subjects: []string{"list.*", "place.*"}, Storage: jetstream.MemoryStorage, Replicas: 3, MaxMsgsPerSubject: 1, AllowRollup: true, AllowDirect: true})
		s.age()
	}
	s.place(false)
	s.dropCache()
	s.census("before-measured")
}
func (s *listStore) files(i int, name string) (count int, size int64) {
	_ = filepath.WalkDir(filepath.Join(s.cluster.dir(i), "jetstream", "$G", "streams", name, "msgs"), func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !e.IsDir() {
			if st, err := e.Info(); err == nil {
				size += st.Size()
				if strings.HasSuffix(path, ".blk") {
					count++
				}
			}
		}
		return nil
	})
	return
}
func (s *listStore) census(label string) {
	for _, name := range []string{listRecords, listLog} {
		info := s.info(name)
		for i := range 3 {
			blocks, size := s.files(i, name)
			s.event("%s server=%s stream=%s blocks=%d file_bytes=%d removed=%d first=%d last=%d messages=%d", label, plainMember(i), name, blocks, size, info.State.NumDeleted, info.State.FirstSeq, info.State.LastSeq, info.State.Msgs)
		}
	}
}
func (s *listStore) dropCache() {
	var count int
	var size int64
	for i := range 3 {
		dir := filepath.Join(s.cluster.dir(i), "jetstream", "$G", "streams", listLog, "msgs")
		err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() || !strings.HasSuffix(path, ".blk") {
				return nil
			}
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				return err
			}
			defer f.Close()
			if err = f.Sync(); err != nil {
				return err
			}
			if err = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED); err != nil {
				return err
			}
			st, err := f.Stat()
			if err == nil {
				count++
				size += st.Size()
			}
			return err
		})
		if err != nil {
			s.t.Errorf("drop log page cache: %v", err)
		}
	}
	s.event("page-cache DONTNEED blocks=%d bytes=%d", count, size)
}
func (s *listStore) ownState(i int, name string) (natsserver.StreamState, error) {
	client := http.Client{Timeout: 5 * time.Second}
	response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/jsz?accounts=true&streams=true", s.cluster.monitor[i]))
	if err != nil {
		return natsserver.StreamState{}, err
	}
	defer response.Body.Close()
	var info natsserver.JSInfo
	if err = json.NewDecoder(response.Body).Decode(&info); err != nil {
		return natsserver.StreamState{}, err
	}
	for _, a := range info.AccountDetails {
		for _, st := range a.Streams {
			if st.Name == name {
				return st.State, nil
			}
		}
	}
	return natsserver.StreamState{}, fmt.Errorf("%s has no %s", plainMember(i), name)
}
func listProcessIO(pid int) (uint64, uint64) {
	f, err := os.Open(fmt.Sprintf("/proc/%d/io", pid))
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	var chars, disk uint64
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		k, v, _ := strings.Cut(scanner.Text(), ":")
		n, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
		if k == "rchar" {
			chars = n
		}
		if k == "read_bytes" {
			disk = n
		}
	}
	return chars, disk
}
func listBlockFor(blocks []listBlock, seq uint64) uint64 {
	n, _ := slices.BinarySearchFunc(blocks, seq, func(b listBlock, s uint64) int {
		if b.Last < s {
			return -1
		}
		if b.First > s {
			return 1
		}
		return 0
	})
	if n < len(blocks) && seq >= blocks[n].First && seq <= blocks[n].Last {
		return blocks[n].Index
	}
	return 0
}
func listBlockOwner(block uint64, replicas int) int { return int(block % uint64(replicas)) }

// TestListAge ages the stream of small records alone, with no log, writer, replica or session, and
// fails unless every quiet record lies evenly spread among the overwrites.
func TestListAge(t *testing.T) {
	if !explicitlySet("list.questions") || listFlags.Questions != "age" {
		t.Skip("the ageing alone requires -list.questions=age")
	}
	if listFlags.MemoryRecords {
		t.Fatal("the ageing alone runs on the stream on disk")
	}
	s := startListStore(t, *listFlags, artifactDir(t))
	s.tail = 30_000_000
	for i := range s.away {
		n := s.c.ShortEntries
		if i >= s.c.Away-s.c.Long {
			n = s.c.LongEntries
		}
		for j := range n {
			s.away[i] = append(s.away[i], listItem{Seq: uint64(j+1) * s.tail / uint64(n+1), Direct: true, Project: 1})
		}
	}
	var before [3]float64
	for i, member := range s.cluster.running() {
		before[i], _ = member.usage()
	}
	driver, _ := processUsage(os.Getpid())
	s.age()
	for i, member := range s.cluster.running() {
		after, _ := member.usage()
		s.event("ageing processors of %s: %.2f", plainMember(i), (after-before[i])/s.ageSeconds)
	}
	after, _ := processUsage(os.Getpid())
	s.event("ageing processors of the driver: %.2f", (after-driver)/s.ageSeconds)

	var quiet []uint64
	for i := range s.c.Present + s.c.Away + 1 {
		kinds := []string{"topics."}
		if i >= s.c.Present && i < s.c.Present+s.c.Away {
			kinds = append(kinds, "list.", "place.")
		}
		for _, kind := range kinds {
			ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
			stored, err := listGetRecord(ctx, s.nc, listRecords, kind+listSession(i))
			cancel()
			if err != nil {
				t.Fatalf("read %s%s: %v", kind, listSession(i), err)
			}
			quiet = append(quiet, stored.Seq)
		}
	}
	slices.Sort(quiet)
	state := s.info(listRecords).State
	if want := uint64(s.c.Aged + len(quiet)); state.LastSeq != want {
		t.Errorf("the stream ends at %d, want %d", state.LastSeq, want)
	}
	if want := uint64(min(s.c.Aged, 2*(s.c.Present+1)) + len(quiet)); state.Msgs != want {
		t.Errorf("the stream holds %d records, want %d", state.Msgs, want)
	}
	widest, last := uint64(0), uint64(0)
	for _, seq := range append(quiet, state.LastSeq) {
		widest, last = max(widest, seq-last), seq
	}
	if limit := uint64(s.c.Aged/len(quiet) + 2); widest > limit {
		t.Errorf("%d sequences lie between two quiet records, want at most %d", widest, limit)
	}
	s.event("quiet records=%d widest gap=%d sequences", len(quiet), widest)
}

func TestListStore(t *testing.T) {
	if !explicitlySet("list.questions") || listFlags.Questions != "store" {
		t.Skip("store stage requires -list.questions=store")
	}
	s := startListStore(t, *listFlags, artifactDir(t))
	s.prepare()
	for i := range 3 {
		state, err := s.ownState(i, listLog)
		if err != nil || state.FirstSeq <= 1 {
			t.Fatalf("log is not full on %s: %+v %v", plainMember(i), state, err)
		}
	}
	mustWriteList(t, filepath.Join(s.out, "preparation.json"), encodePlain(map[string]any{"fill_seconds": s.fillSeconds, "age_seconds": s.ageSeconds, "messages": s.fillCount, "overwrites": s.c.Aged}))
	_ = io.Discard
	_ = rand.IntN
}
