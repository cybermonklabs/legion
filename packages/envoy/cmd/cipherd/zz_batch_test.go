//go:build unix

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	batchMailEvery  = time.Second
	batchBeatEvery  = 3 * time.Second
	batchProbeEvery = 200 * time.Millisecond
)

var (
	batchDrawn  = strings.Repeat("3", 32)
	batchNumber = regexp.MustCompile(`mail-(\d+)-end`)
)

type batchHeard struct {
	n  int
	at time.Time
}

type batchSession struct {
	pathSession
	id, follows string
	brokers     []*liveBroker
	old, native *nats.Conn
	sub         *nats.Subscription
	gone        atomic.Bool

	mu       sync.Mutex
	seqs     []uint64
	sentAt   []time.Time
	heard    []batchHeard
	beats    map[string]int
	refused  int
	list     uint64
	finished uint64
	unread   uint64
	places   [3]uint64
	served   time.Time
}

type batchSample struct {
	phase, what string
	took        time.Duration
}

type batch struct {
	*moveStand
	t       *testing.T
	admin   string
	beatsBy *http.Client
	log     string
	created int

	mu       sync.Mutex
	phase    string
	samples  []batchSample
	faults   map[string]int
	answers  map[string]int
	sessions map[string]*batchSession
	most     map[string]int
}

func (b *batch) inPhase(phase string) {
	b.mu.Lock()
	b.phase = phase
	b.mu.Unlock()
}

func (b *batch) sample(what string, took time.Duration) {
	b.mu.Lock()
	b.samples = append(b.samples, batchSample{b.phase, what, took})
	b.mu.Unlock()
}

func (b *batch) fault(what string) {
	b.mu.Lock()
	b.faults[b.phase+": "+what]++
	b.mu.Unlock()
}

func ownAddress(k int) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 1, byte(k/250), byte(1+k%250))}}).DialContext
	return transport
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func newBatch(t *testing.T) *batch {
	t.Helper()
	b := &batch{moveStand: newMoveStand(t), t: t, faults: map[string]int{}, answers: map[string]int{}, sessions: map[string]*batchSession{}, most: map[string]int{}}
	asDeployed := []string{offersNative, "GOMAXPROCS=1"}
	b.pathStand.start(t, asDeployed, asDeployed, asDeployed)
	b.admin = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Dir: "../envoy-admin"})
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 1024
	b.beatsBy = &http.Client{Transport: transport}
	counted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder, began := &statusRecorder{ResponseWriter: w}, time.Now()
		b.carry(recorder, r)
		b.sample("a move's request to the sign-in service", time.Since(began))
		b.mu.Lock()
		b.answers[fmt.Sprintf("%s: %s %d %s", b.phase, r.Method, recorder.status, w.Header().Get("Retry-After"))]++
		b.mu.Unlock()
	}))
	t.Cleanup(counted.Close)
	b.signIn = counted.URL

	info, err := b.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	b.log = info.Config.Metadata[bus.StreamIDMetadataKey]
	t.Logf("the log is %q with %d copies and takes %q", b.log, info.Config.Replicas, info.Config.Subjects)
	if !slices.ContainsFunc(info.Config.Subjects, func(s string) bool { return strings.HasPrefix(s, native.SessionListPrefix) }) {
		info.Config.Subjects = append(info.Config.Subjects, native.SessionListPrefix+"*")
		if _, err := b.js.UpdateStream(&info.Config); err != nil {
			t.Fatal(err)
		}
	}
	records := *topology.SessionRecords().Stream
	records.MaxBytes, records.Replicas = -1, 1
	for _, config := range []nats.StreamConfig{
		{Name: "KV_" + native.FanoutBucket, Subjects: []string{"$KV." + native.FanoutBucket + ".>"}, Storage: nats.MemoryStorage, MaxMsgsPerSubject: 1},
		records,
	} {
		config.Metadata = map[string]string{bus.StreamIDMetadataKey: "the-one"}
		if _, err := b.js.AddStream(&config); err != nil {
			t.Fatal(err)
		}
	}
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	b.fanout(key, err, native.FanoutLoss{Value: batchDrawn, At: 1, StreamID: b.log})
	b.answersForTheReadService()
	return b
}

func (b *batch) put(bucket, key string, body []byte, err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
	if _, err := b.js.Publish("$KV."+bucket+"."+key, body); err != nil {
		b.t.Fatal(err)
	}
}

func (b *batch) fanout(key string, keyErr error, value interface{ Encode() ([]byte, error) }) {
	b.t.Helper()
	body, err := value.Encode()
	b.put(native.FanoutBucket, key, body, cmp.Or(keyErr, err))
}

func (b *batch) states(session string, count, after uint64, list listentry.List) (uint64, error) {
	list.ContextID, list.ListID, list.Scope, list.TakenOff = strings.Repeat("c", 64), "list-a", json.RawMessage("{}"), map[string][]string{}
	entry := listentry.Entry{Write: fmt.Sprintf("%032x", count), Count: count, Before: after, List: list}
	if after > 0 {
		entry.WriteBefore = fmt.Sprintf("%032x", count-1)
	}
	header, body, err := listentry.Encode(entry)
	if err != nil {
		return 0, err
	}
	ack, err := b.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body})
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}

func (b *batch) answersForTheReadService() {
	b.t.Helper()
	if _, err := b.moveStand.oldSide.admin.Subscribe(native.CatchupMoveEndPrefix+"*", func(msg *nats.Msg) {
		go func() {
			request, err := native.DecodeMoveEndRequest(msg.Data)
			if err != nil {
				b.t.Error(err)
				return
			}
			b.mu.Lock()
			m := b.sessions[strings.TrimPrefix(msg.Subject, native.CatchupMoveEndPrefix)]
			b.mu.Unlock()
			said := native.SessionCallAnswer[native.MoveEndResult]{RequestID: request.RequestID}
			left := &native.MoveEndLeft{Known: true, Messages: 1, OldestAt: uint64(time.Now().UnixMilli()), Sessions: []string{}, Senders: []string{}}
			said.Result = &native.MoveEndResult{Status: native.MoveEndStatusCounted, Left: left}
			if !request.CountOnly {
				cameBy := uint64(1)
				end, err := b.states(m.id, 2, m.list, listentry.List{Topics: []string{m.follows}, Ended: "move", CameBy: &cameBy, LeftBy: &request.Move})
				if err != nil {
					b.t.Error(err)
					return
				}
				said.Result = &native.MoveEndResult{Status: native.MoveEndStatusEnded, End: &native.LogPlace{LogID: b.log + "." + batchDrawn, LogSeq: end}, Left: left}
			}
			body, err := native.EncodeMoveEndAnswer(said)
			if err = cmp.Or(err, msg.Respond(body)); err != nil {
				b.t.Error(err)
			}
		}()
	}); err != nil {
		b.t.Fatal(err)
	}
}

func (m *batchSession) retried(what string, ask func(k int) (int, map[string]any)) map[string]any {
	for try := 0; ; try++ {
		status, answer := ask(try)
		if status == http.StatusOK {
			return answer
		}
		m.mu.Lock()
		m.refused++
		m.mu.Unlock()
		if status != http.StatusTooManyRequests && status < 500 || try > 60 {
			return map[string]any{"refused": fmt.Sprintf("%s of %s: %d %v", what, m.id, status, answer)}
		}
		testwait.Pause(time.Second)
	}
}

func (b *batch) tokenOf(t *testing.T, m *batchSession, first int) (token, path string, err error) {
	answer := m.retried("the token request", func(try int) (int, map[string]any) {
		return m.brokers[(first+try)%len(m.brokers)].exchange(t, m.form(t))
	})
	token, _ = answer["access_token"].(string)
	path, _ = answer["envoy_path"].(string)
	if token == "" {
		return "", "", fmt.Errorf("no token: %v", answer)
	}
	m.keepContext(t, token, answer)
	return token, path, nil
}

func (b *batch) session(t *testing.T, name string) *batchSession {
	t.Helper()
	b.mu.Lock()
	b.created++
	k := b.created
	b.mu.Unlock()
	m := &batchSession{
		pathSession: pathSession{pathStand: b.pathStand, name: "ses_" + name, account: podAccount, proof: proofKey(t)},
		id:          "ses_" + name, follows: "notifications.team.ses_" + name, beats: map[string]int{},
	}
	transport := ownAddress(k)
	for _, broker := range b.pathStand.brokers {
		m.brokers = append(m.brokers, &liveBroker{base: "http://" + broker.Addr, plain: &http.Client{Transport: transport},
			dpop: &http.Client{Transport: cipherclient.NewDPoPTransport(m.proof, transport)}})
	}
	pod, registrar := mintPodToken(t, b.cluster, b.key, podAccount, enrolmentAudience, "pod-of-"+m.name), accountToken(t, b.cluster, b.key, registrarAccount)
	if answer := m.retried("the pod's registration", func(try int) (int, map[string]any) {
		return m.brokers[(k+try)%len(m.brokers)].registerPodSession(t, pod, m.name, "", registrar)
	}); answer["refused"] != nil {
		t.Fatal(answer["refused"])
	}
	token, path, err := b.tokenOf(t, m, k)
	if err != nil || path != "legacy" {
		t.Fatalf("the token of %s names %q: %v", m.id, path, err)
	}
	m.old = m.admitted(t, token, "legacy")
	b.mu.Lock()
	b.sessions[m.id] = m
	b.mu.Unlock()
	b.listens(t, m)
	if status, body := b.registers(m); status != http.StatusOK {
		t.Fatalf("the registration of %s answered %d %s", m.id, status, body)
	}
	return m
}

func (b *batch) listens(t *testing.T, m *batchSession) {
	t.Helper()
	sub, err := b.moveStand.oldSide.admin.Subscribe(bus.DeliverSubject(m.id), func(msg *nats.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			_ = msg.Respond([]byte(bus.RelayReplyDone))
			return
		}
		at := time.Now()
		_ = msg.Respond([]byte(bus.RelayReplyReceived))
		n := -1
		if found := batchNumber.FindSubmatch(msg.Data); found != nil {
			n, _ = strconv.Atoi(string(found[1]))
		}
		m.mu.Lock()
		m.heard = append(m.heard, batchHeard{n, at})
		m.mu.Unlock()
		_ = msg.Respond([]byte(bus.RelayReplyDone))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.moveStand.oldSide.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	m.sub = sub
}

func (b *batch) registers(m *batchSession) (int, string) {
	raw, _ := json.Marshal(map[string]any{
		"session_id": m.id, "self_subscribed": true, "topics": []string{m.follows}, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	})
	request, err := http.NewRequest(http.MethodPost, b.registerURL(), bytes.NewReader(raw))
	if err != nil {
		return 0, err.Error()
	}
	request.Header = sharedCredential()
	request.Header.Set("Content-Type", "application/json")
	began := time.Now()
	answer, err := b.beatsBy.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer answer.Body.Close()
	text, _ := io.ReadAll(answer.Body)
	said := fmt.Sprint(answer.StatusCode)
	if answer.StatusCode != http.StatusOK {
		var refusal struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(text, &refusal)
		said += " " + cmp.Or(refusal.Code, refusal.Error)
	}
	b.mu.Lock()
	phase := b.phase
	b.mu.Unlock()
	m.mu.Lock()
	m.beats[phase+": "+said]++
	m.mu.Unlock()
	if m.name == "ses_probe" {
		b.sample("a registration of another session", time.Since(began))
	} else {
		b.sample("a registration of the sessions themselves: "+said, time.Since(began))
	}
	return answer.StatusCode, string(text)
}

func (b *batch) mails(m *batchSession) (uint64, error) {
	m.mu.Lock()
	n := len(m.seqs)
	m.seqs, m.sentAt = append(m.seqs, 0), append(m.sentAt, time.Now())
	m.mu.Unlock()
	event := "evt-" + id.New()
	text := fmt.Sprintf("mail-%d-end", n)
	raw, err := json.Marshal(contracts.Envelope{
		EventID: event, Source: "example", SourceEventID: event, Topic: m.follows, DedupeKey: event, IssuedAt: contracts.NowMillis(),
		PayloadSummary: text, Payload: text, TraceID: event,
	})
	if err != nil {
		return 0, err
	}
	stored, err := b.js.Publish(m.follows, raw)
	if err != nil {
		return 0, err
	}
	m.mu.Lock()
	m.seqs[n] = stored.Sequence
	m.mu.Unlock()
	return stored.Sequence, nil
}

func (b *batch) every(wait *sync.WaitGroup, stop <-chan struct{}, interval, offset time.Duration, act func(k int)) {
	wait.Go(func() {
		select {
		case <-stop:
			return
		case <-time.After(offset):
		}
		ticks := time.NewTicker(interval)
		defer ticks.Stop()
		for k := 0; ; k++ {
			act(k)
			select {
			case <-stop:
				return
			case <-ticks.C:
			}
		}
	})
}

func (b *batch) watch(probe *batchSession, stop <-chan struct{}) *sync.WaitGroup {
	t, wait := b.t, new(sync.WaitGroup)
	token, _, err := b.tokenOf(t, probe, 0)
	if err != nil {
		t.Fatal(err)
	}
	b.every(wait, stop, batchProbeEvery, 0, func(int) {
		began := time.Now()
		conn, err := probe.signIn(token)
		b.sample("a sign-in of another session at the hub", time.Since(began))
		if err != nil {
			b.fault("the probe's sign-in at the hub: " + err.Error())
			return
		}
		conn.Close()
	})
	b.every(wait, stop, time.Second, 50*time.Millisecond, func(k int) {
		began := time.Now()
		status, answer := probe.brokers[k%3].exchange(t, probe.form(t))
		b.sample("a token request of another session", time.Since(began))
		if status != http.StatusOK {
			b.fault(fmt.Sprintf("the probe's token request: %d %v", status, answer["error"]))
		}
	})
	b.every(wait, stop, batchProbeEvery, 100*time.Millisecond, func(int) {
		if status, body := b.registers(probe); status != http.StatusOK {
			b.fault(fmt.Sprintf("the probe's registration: %d %s", status, body))
		}
	})
	b.every(wait, stop, batchProbeEvery, 150*time.Millisecond, func(int) {
		if _, err := b.mails(probe); err != nil {
			b.fault("the probe's mail: " + err.Error())
		}
	})
	db, err := pgx.Connect(t.Context(), b.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	var limit string
	if err := db.QueryRow(t.Context(), "show max_connections").Scan(&limit); err != nil {
		t.Fatal(err)
	}
	t.Logf("the database allows %s connections", limit)
	b.every(wait, stop, batchProbeEvery, 0, func(int) {
		rows, err := db.Query(t.Context(), `select count(*), count(*) filter (where state = 'active'), count(*) filter (where state like 'idle in%')
			from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`)
		if err != nil {
			b.fault("the count of connections: " + err.Error())
			return
		}
		counts, err := pgx.CollectOneRow(rows, func(row pgx.CollectableRow) (c [3]int, err error) { return c, row.Scan(&c[0], &c[1], &c[2]) })
		if err != nil {
			b.fault("the count of connections: " + err.Error())
			return
		}
		b.mu.Lock()
		for i, what := range []string{"open", "at work", "in a transaction"} {
			b.most[b.phase+": "+what] = max(b.most[b.phase+": "+what], counts[i])
		}
		b.mu.Unlock()
	})
	return wait
}

type batchRun struct {
	out, errout string
	code        int
	took        time.Duration
}

func (b *batch) command(session string, args ...string) batchRun {
	c := exec.CommandContext(b.t.Context(), b.admin, append([]string{"session", "move", session, "--servers", b.hub, "--sign-in-url", b.signIn, "--token-file", b.token}, args...)...)
	var out, errout bytes.Buffer
	c.Stdout, c.Stderr = &out, &errout
	began := time.Now()
	err := c.Run()
	code := -1
	if c.ProcessState != nil {
		code = c.ProcessState.ExitCode()
	}
	if code < 0 {
		fmt.Fprintf(&errout, "the command did not end by itself: %v", err)
	}
	return batchRun{out.String(), errout.String(), code, time.Since(began)}
}

func (b *batch) cpu() []time.Duration {
	used := []time.Duration{}
	for _, process := range []int{b.pathStand.brokers[0].Cmd.Process.Pid, b.pathStand.brokers[1].Cmd.Process.Pid, b.pathStand.brokers[2].Cmd.Process.Pid, b.listener.Cmd.Process.Pid} {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", process))
		if err != nil {
			b.t.Logf("the processor time of %d: %v", process, err)
			return nil
		}
		fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		user, _ := strconv.Atoi(fields[11])
		system, _ := strconv.Atoi(fields[12])
		used = append(used, time.Duration(user+system)*10*time.Millisecond)
	}
	return used
}

func (b *batch) moves(name, to string, sessions []*batchSession, want string) {
	t := b.t
	runs, back := make([]batchRun, len(sessions)), make([]time.Duration, len(sessions))
	var wait sync.WaitGroup
	began, before := time.Now(), b.cpu()
	for i, m := range sessions {
		wait.Go(func() {
			runs[i] = b.command(m.id, "--to", to)
			if runs[i].code != 0 || m.gone.Load() {
				return
			}
			ended := time.Now()
			token, path, err := b.tokenOf(t, m, i)
			if err != nil || path != want {
				t.Errorf("%s: after its move %s is told %q: %v", name, m.id, path, err)
				return
			}
			conn := m.admitted(t, token, want)
			back[i] = time.Since(ended)
			if want == "native" {
				m.native = conn
			} else {
				m.old = conn
			}
		})
	}
	wait.Wait()
	whole := time.Since(began)
	after := b.cpu()
	for i := range after {
		after[i] -= before[i]
	}
	t.Logf("RESULT %s: processor time of the three sign-in processes and the listener in %s: %s", name, whole.Round(time.Millisecond), after)
	took := make([]time.Duration, len(runs))
	slowest, failed := 0, 0
	for i, run := range runs {
		took[i] = run.took
		if run.took > runs[slowest].took {
			slowest = i
		}
		if run.code != 0 {
			if failed++; failed <= 5 {
				t.Errorf("%s: the move of %s ended with %d after %s\n%s%s", name, sessions[i].id, run.code, run.took, run.errout, run.out)
			}
		}
	}
	t.Logf("RESULT %s: %d moves to %s, %d failed, all over after %s; one move took %s; then to be in on the new side %s", name, len(runs), to, failed, whole.Round(10*time.Millisecond), spread(took), spread(back))
	t.Logf("%s, the slowest move, %s:\n%s%s", name, runs[slowest].took, runs[slowest].errout, runs[slowest].out)
}

func spread(took []time.Duration) string {
	if len(took) == 0 {
		return "no samples"
	}
	took = slices.Clone(took)
	slices.Sort(took)
	at := func(q float64) time.Duration { return took[int(q*float64(len(took)-1))].Round(100 * time.Microsecond) }
	return fmt.Sprintf("n=%d min %s, median %s, p95 %s, p99 %s, max %s", len(took), at(0), at(0.5), at(0.95), at(0.99), at(1))
}

func (b *batch) start(t *testing.T, m *batchSession) native.TransferStart {
	t.Helper()
	stored, err := b.js.GetLastMsg("KV_"+native.TransfersBucket, movesRecords+m.id)
	if err != nil {
		t.Fatal(err)
	}
	record, err := native.DecodeTransfer(stored.Data)
	if err != nil || record.State != native.TransferClosed || record.Change == nil || record.Change.Start == nil {
		t.Errorf("the record of %s is %+v: %v", m.id, record, err)
		return native.TransferStart{}
	}
	return *record.Change.Start
}

func (b *batch) storedAt(t *testing.T, seq uint64) int64 {
	t.Helper()
	message, err := b.js.GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatal(err)
	}
	return message.Time.UnixNano()
}

func (b *batch) newSideHasServed(t *testing.T, sessions []*batchSession) {
	t.Helper()
	var wait sync.WaitGroup
	each := func(act func(m *batchSession) error) {
		t.Helper()
		for _, m := range sessions {
			wait.Go(func() {
				if err := act(m); err != nil {
					t.Error(err)
				}
			})
		}
		wait.Wait()
	}
	cameBy := uint64(1)
	each(func(m *batchSession) (err error) {
		m.list, err = b.states(m.id, 1, 0, listentry.List{Topics: []string{m.follows}, CameBy: &cameBy})
		return err
	})
	each(func(m *batchSession) (err error) { m.finished, err = b.mails(m); return err })
	each(func(m *batchSession) (err error) { m.unread, err = b.mails(m); return err })
	name := b.log + "." + batchDrawn
	var look, last uint64
	for _, m := range sessions {
		look, last = max(look, m.finished), max(last, m.unread)
	}
	info, err := b.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	last = max(last, info.State.LastSeq)
	sum := signkey.Sum(0)
	var lookAt, lastAt int64
	lookAt = b.storedAt(t, look)
	for seq := look + 1; seq <= last; seq++ {
		message, err := b.js.GetMsg(bus.Stream, seq)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		lastAt = message.Time.UnixNano()
		sum = sum.With(seq, lastAt)
	}
	for _, m := range sessions {
		key, err := native.FanoutRowKey(topology.FanoutSliceOf(m.id), m.id)
		b.fanout(key, err, native.FanoutRow{
			Copy: 2, StoredAt: 1, MailboxID: "box-one.a1", MessageID: strings.Repeat("b", 64), LogID: name, LogSeq: m.unread, LogTime: b.storedAt(t, m.unread), Change: 1, Steps: []uint64{1},
		})
		body, err := stores.EncodeSession(stores.Session{
			MailboxID: "box-one.a1", LogID: name, RecordsID: "the-one", FanoutID: "the-one", Place: stores.CopyPosition{Seq: 1, LogSeq: m.finished},
		})
		b.put(topology.SessionRecordsBucket, "session."+m.id, body, err)
	}
	for slice := range native.FanoutSlices {
		key, err := native.FanoutPlaceKey(slice)
		b.fanout(key, err, native.FanoutPlace{
			LogID: name, LogSeq: last, LogAt: lastAt, LookSeq: look, LookAt: lookAt, LookSum: sum.String(),
			MailboxID: "box-one.a1", Began: &native.FanoutBegan{LogID: name},
		})
	}
}

func (m *batchSession) divided(from, to uint64, heardFrom int) (missing, outside, twice []string, got int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	times := map[int]int{}
	for _, h := range m.heard[heardFrom:] {
		if h.n < 0 {
			continue
		}
		times[h.n]++
		if seq := m.seqs[h.n]; seq <= from || seq > to {
			outside = append(outside, fmt.Sprintf("message %d (%d, heard %s after it was sent)", h.n, seq, h.at.Sub(m.sentAt[h.n]).Round(time.Millisecond)))
		}
	}
	for n, seq := range m.seqs {
		if seq > from && seq <= to {
			got++
			if times[n] == 0 {
				missing = append(missing, fmt.Sprintf("message %d (%d)", n, seq))
			}
		}
		if times[n] > 1 {
			twice = append(twice, fmt.Sprintf("message %d (%d) %d times", n, seq, times[n]))
		}
	}
	return missing, outside, twice, got
}

func (b *batch) divides(name string, sessions []*batchSession, side func(m *batchSession) (from, to uint64, heardFrom int)) {
	t := b.t
	var messages, lost, other, twice, with int
	for _, m := range sessions {
		from, to, heardFrom := side(m)
		missing, outside, again, got := m.divided(from, to, heardFrom)
		messages, lost, other, twice = messages+got, lost+len(missing), other+len(outside), twice+len(again)
		if len(missing)+len(outside)+len(again) > 0 {
			if with++; with <= 8 {
				t.Logf("%s: %s has the old side from %d to %d: missing %q, delivered outside %q, more than once %q", name, m.id, from, to, missing, outside, again)
			}
		}
	}
	t.Logf("RESULT %s: %d sessions, %d messages belong to the old side; of these the old side left out %d; it delivered %d that belong to the new side, and %d more than once; %d sessions have such a message", name, len(sessions), messages, lost, other, twice, with)
	if lost > 0 {
		t.Errorf("%s: %d messages were lost", name, lost)
	}
}

func (b *batch) cycle(name string, sessions []*batchSession) {
	t := b.t
	quietly := func(what string, d time.Duration) { b.inPhase(name + ", " + what); testwait.Pause(d) }
	traffic := func() (end func()) {
		stop, wait := make(chan struct{}), new(sync.WaitGroup)
		for i, m := range sessions {
			share := func(d time.Duration) time.Duration { return d * time.Duration(i) / time.Duration(len(sessions)) }
			b.every(wait, stop, batchMailEvery, share(batchMailEvery), func(int) {
				if _, err := b.mails(m); err != nil {
					b.fault("mail: " + err.Error())
				}
			})
			b.every(wait, stop, batchBeatEvery, share(batchBeatEvery), func(int) {
				if !m.gone.Load() {
					b.registers(m)
				}
			})
		}
		return func() { close(stop); wait.Wait() }
	}
	end := traffic()
	quietly("before", 5*time.Second)
	b.inPhase(name + ", to native")
	b.moves(name+", to native", "native", sessions, "native")
	quietly("on native", 3*time.Second)
	end()
	testwait.Pause(3 * time.Second)
	for _, m := range sessions {
		start := b.start(t, m)
		m.places[1] = start.Seq
		if start.Source != native.StartSourceServer || len(start.Lost) > 0 {
			t.Errorf("%s: the new side of %s starts at %+v", name, m.id, start)
		}
		if !m.old.IsClosed() {
			t.Errorf("%s: the old login of %s is still at the hub", name, m.id)
		}
	}
	b.divides(name+", to native", sessions, func(m *batchSession) (uint64, uint64, int) { return 0, m.places[1], 0 })
	b.newSideHasServed(t, sessions)
	before := map[*batchSession]int{}
	for _, m := range sessions {
		m.mu.Lock()
		before[m] = len(m.heard)
		m.mu.Unlock()
	}
	end = traffic()
	b.inPhase(name + ", to legacy")
	b.moves(name+", to legacy", "legacy", sessions, "legacy")
	quietly("on legacy again", 5*time.Second)
	end()
	for _, m := range sessions {
		start := b.start(t, m)
		m.places[2] = start.Seq
		if start.Source != native.StartSourceNewSide || start.Seq != m.finished || len(start.Lost) > 0 {
			t.Errorf("%s: the old side of %s starts again at %+v, and native had finished message %d", name, m.id, start, m.finished)
		}
		if m.native != nil && !m.native.IsClosed() {
			t.Errorf("%s: the login of %s on native is still at the hub", name, m.id)
		}
	}
	testwait.Until(t, "the old side to deliver all that native left", func() (string, bool) {
		for _, m := range sessions {
			if missing, _, _, _ := m.divided(m.places[2], ^uint64(0), before[m]); len(missing) > 0 {
				return fmt.Sprintf("%s still waits for %q", m.id, missing), false
			}
		}
		return "", true
	})
	testwait.Pause(2 * time.Second)
	b.divides(name+", to legacy", sessions, func(m *batchSession) (uint64, uint64, int) { return m.places[2], ^uint64(0), before[m] })
	beats, refused := map[string]int{}, 0
	for _, m := range sessions {
		m.mu.Lock()
		for what, n := range m.beats {
			beats[what] += n
		}
		refused += m.refused
		m.mu.Unlock()
	}
	t.Logf("%s: the sessions' own registrations were answered %s; %d requests to the sign-in service were repeated", name, batchCounts(beats), refused)
	b.inPhase("between")
}

func batchCounts(of map[string]int) string {
	var lines []string
	for what, n := range of {
		lines = append(lines, fmt.Sprintf("\n  %s: %d", what, n))
	}
	slices.Sort(lines)
	return strings.Join(lines, "")
}

func (b *batch) report() {
	t := b.t
	b.mu.Lock()
	defer b.mu.Unlock()
	by := map[string][]time.Duration{}
	for _, s := range b.samples {
		by[s.what+" | "+s.phase] = append(by[s.what+" | "+s.phase], s.took)
	}
	var lines []string
	for what, took := range by {
		lines = append(lines, fmt.Sprintf("\n  %s: %s", what, spread(took)))
	}
	slices.Sort(lines)
	t.Logf("RESULT times:%s", strings.Join(lines, ""))
	t.Logf("RESULT the sign-in service's answers to the moves (method, status, Retry-After):%s", batchCounts(b.answers))
	t.Logf("RESULT the most database connections of the three sign-in processes together:%s", batchCounts(b.most))
	t.Logf("RESULT faults of the probe:%s", batchCounts(b.faults))
	for _, broker := range b.pathStand.brokers {
		errs := strings.Split(strings.TrimSpace(broker.loggedErrors()), "\n")
		t.Logf("the sign-in process at %s logged %d errors; the first: %q", broker.Addr, len(errs), errs[:min(3, len(errs))])
	}
	warned := map[string]int{}
	for line := range strings.Lines(b.listener.Output.String()) {
		if record, ok := logRecord(line); ok && (record["severity"] == "ERROR" || record["severity"] == "WARNING" || record["level"] == "ERROR" || record["level"] == "WARN") {
			warned[fmt.Sprint(cmp.Or(record["message"], record["msg"]))]++
		}
	}
	t.Logf("the listener's warnings and errors:%s", batchCounts(warned))
}

func (b *batch) sessionsNamed(t *testing.T, name string, count int) []*batchSession {
	t.Helper()
	sessions := make([]*batchSession, count)
	var wait sync.WaitGroup
	free := make(chan struct{}, 12)
	for i := range sessions {
		wait.Go(func() {
			free <- struct{}{}
			defer func() { <-free }()
			sessions[i] = b.session(t, fmt.Sprintf("%s_%d", name, i))
		})
	}
	wait.Wait()
	if t.Failed() {
		t.FailNow()
	}
	return sessions
}

func runBatch(t *testing.T, count int) {
	b := newBatch(t)
	probe := b.session(t, "probe")
	stop := make(chan struct{})
	b.inPhase("nothing moves")
	wait := b.watch(probe, stop)
	t.Cleanup(func() {
		close(stop)
		wait.Wait()
		probe.mu.Lock()
		var late []time.Duration
		for _, h := range probe.heard {
			if h.n >= 0 {
				late = append(late, h.at.Sub(probe.sentAt[h.n]))
			}
		}
		t.Logf("RESULT the probe got %d of its %d messages, each after %s", len(late), len(probe.seqs), spread(late))
		probe.mu.Unlock()
		b.report()
	})
	alone := b.sessionsNamed(t, "alone", 3)
	began := time.Now()
	all := b.sessionsNamed(t, "batch", count)
	t.Logf("%d sessions signed in and registered in %s", count, time.Since(began).Round(time.Second))
	for i, m := range alone {
		b.cycle(fmt.Sprintf("alone %d", i+1), []*batchSession{m})
	}
	b.cycle(fmt.Sprintf("batch of %d", count), all)
}

func TestZBatchOf100(t *testing.T) { runBatch(t, 100) }

func TestZBatchOf300(t *testing.T) { runBatch(t, 300) }
