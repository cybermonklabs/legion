//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The rig of the cases over the fakes: one notification stream, in a NATS account no other case
// uses, a fake cluster, every message the case published, and the drivers that run a writer's loop
// of p one call of its own next at a time.

// rigSubject is the captured subject a rig publishes on unless a case names another.
const rigSubject = "notifications.legion.p.state"

// rigTiming is the writer's timing for the cases over the fakes: insert_quorum_timeout cut to
// 100 ms, so a quorum the fakes cannot meet fails within a case, and every pace of the writer's
// loops cut short. A case overrides what it measures.
func rigTiming() timing {
	tm := defaultTiming()
	tm.quorumTimeout = 100 * time.Millisecond
	tm.roundPace = 20 * time.Millisecond
	tm.setupRetry = 20 * time.Millisecond
	tm.catchUpRetry = 20 * time.Millisecond
	tm.tailPace = 20 * time.Millisecond
	return tm
}

// rigMsg is one message a case published: its payload and its sequence.
type rigMsg struct {
	raw string
	seq uint64
}

// names is prefix-from through prefix-to.
func names(prefix string, from, to int) []string {
	var list []string
	for i := from; i <= to; i++ {
		list = append(list, prefix+"-"+strconv.Itoa(i))
	}
	return list
}

// rigSample is the first few of names, and how many more there are.
func rigSample(names []string) string {
	if len(names) <= 8 {
		return strings.Join(names, " ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:8], " "), len(names)-8)
}

// rigInfos is the JetStream context a rig's writers read the stream's info through; it counts the
// info reads that ask for the stream's deleted details.
type rigInfos struct {
	nats.JetStreamContext
	mu      sync.Mutex
	details int
}

func (c *rigInfos) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	for _, opt := range opts {
		if request, ok := opt.(*nats.StreamInfoRequest); ok && request.DeletedDetails {
			c.mu.Lock()
			c.details++
			c.mu.Unlock()
		}
	}
	return c.JetStreamContext.StreamInfo(stream, opts...)
}

func (c *rigInfos) detailReads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.details
}

// rig is one case's notification stream and fake cluster. a and b are the replicas newRig named,
// the first listed first.
type rig struct {
	t       *testing.T
	ctx     context.Context
	url     string
	nc      *nats.Conn
	js      nats.JetStreamContext
	infos   *rigInfos
	id      string
	cluster *fakeCluster
	a, b    *fakeReplica
	// msgs is every message the case published, in order, and seqs the sequence each payload was
	// last published at.
	msgs []rigMsg
	seqs map[string]uint64
}

// newRig makes the notification stream under id, carrying notifications.>, and a cluster of the
// replicas named.
func newRig(t *testing.T, id string, replicas ...string) *rig {
	t.Helper()
	return newRigOn(t, id, []string{"notifications.>"}, replicas...)
}

// newRigOn is newRig with the stream carrying subjects, notifications.> when there are none.
func newRigOn(t *testing.T, id string, subjects []string, replicas ...string) *rig {
	t.Helper()
	if len(subjects) == 0 {
		subjects = []string{"notifications.>"}
	}
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	r := &rig{t: t, ctx: ctx, url: url, nc: nc, js: js, infos: &rigInfos{JetStreamContext: js}, id: id, cluster: newFakeCluster(t), seqs: map[string]uint64{}}
	for i, name := range replicas {
		replica := r.cluster.replica(name)
		switch i {
		case 0:
			r.a = replica
		case 1:
			r.b = replica
		}
	}
	r.addStream(subjects)
	return r
}

// addStream creates the stream in memory under the rig's id: a file stream deleted and created
// again at once under its name sometimes fails to create its store.
func (r *rig) addStream(subjects []string) {
	r.t.Helper()
	if _, err := r.js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: subjects, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: r.id}}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) key() string { return streamKey(streamName, r.id) }

// publish publishes each of raws on rigSubject, in order.
func (r *rig) publish(raws ...string) []rigMsg {
	r.t.Helper()
	return r.publishOn(rigSubject, raws...)
}

// publishOnce is publish for a case whose every payload names one message, also once a restore
// reuses its sequence: a payload published before fails the case.
func (r *rig) publishOnce(raws ...string) []rigMsg {
	r.t.Helper()
	for _, raw := range raws {
		if _, published := r.seqs[raw]; published {
			r.t.Fatalf("payload %s published twice", raw)
		}
	}
	return r.publish(raws...)
}

// publishOn publishes each of raws on subject, in order, and returns them with their sequences.
func (r *rig) publishOn(subject string, raws ...string) []rigMsg {
	r.t.Helper()
	msgs := make([]rigMsg, 0, len(raws))
	for _, raw := range raws {
		ack, err := r.js.Publish(subject, []byte(raw))
		if err != nil {
			r.t.Fatal(err)
		}
		msgs = append(msgs, rigMsg{raw: raw, seq: ack.Sequence})
		r.seqs[raw] = ack.Sequence
	}
	r.msgs = append(r.msgs, msgs...)
	return msgs
}

// seq is the sequence raw was last published at.
func (r *rig) seq(raw string) uint64 {
	seq, published := r.seqs[raw]
	if !published {
		r.t.Fatalf("%s was never published", raw)
	}
	return seq
}

// msgsOf is the message last published with each of raws, each once.
func (r *rig) msgsOf(raws ...string) []rigMsg {
	var msgs []rigMsg
	named := map[string]bool{}
	for _, raw := range raws {
		if !named[raw] {
			named[raw] = true
			msgs = append(msgs, rigMsg{raw: raw, seq: r.seq(raw)})
		}
	}
	return msgs
}

func (r *rig) info() *nats.StreamInfo {
	r.t.Helper()
	info, err := r.js.StreamInfo(streamName)
	if err != nil {
		r.t.Fatal(err)
	}
	return info
}

func (r *rig) last() uint64 { return r.info().State.LastSeq }

func (r *rig) snapshot() testnats.StreamSnapshot { return snapshotStream(r.t, r.nc) }

// restore restores the stream under its id from snapshot, which changes its created time.
func (r *rig) restore(snapshot testnats.StreamSnapshot) {
	r.t.Helper()
	before := r.info().Created
	restoreStream(r.t, r.nc, r.js, snapshot)
	if after := r.info().Created; after.Equal(before) {
		r.t.Fatalf("the restore kept the stream's created time %s", before)
	}
}

func (r *rig) deleteMsg(seq uint64) {
	r.t.Helper()
	if err := r.js.DeleteMsg(streamName, seq); err != nil {
		r.t.Fatal(err)
	}
}

// purgeBelow removes every message below seq, as an expiry does.
func (r *rig) purgeBelow(seq uint64) {
	r.t.Helper()
	if err := r.js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: seq}); err != nil {
		r.t.Fatal(err)
	}
}

// setSubjects changes the subjects the stream carries; its id and created time stay.
func (r *rig) setSubjects(subjects ...string) {
	r.t.Helper()
	config := r.info().Config
	config.Subjects = subjects
	if _, err := r.js.UpdateStream(&config); err != nil {
		r.t.Fatal(err)
	}
}

// recreate deletes the stream and creates it again with its subjects under id: a new key,
// sequences from 1.
func (r *rig) recreate(id string) {
	r.t.Helper()
	subjects := r.info().Config.Subjects
	if err := r.js.DeleteStream(streamName); err != nil {
		r.t.Fatal(err)
	}
	r.id = id
	r.addStream(subjects)
}

// writer is a new writer process with filters over the replicas, in that order, under tm.
func (r *rig) writer(tm timing, filters []string, replicas ...*fakeReplica) *writer {
	r.t.Helper()
	urls := make([]string, len(replicas))
	for i, replica := range replicas {
		urls[i] = replica.URL()
	}
	stream := natsStream{name: streamName, js: func() nats.JetStreamContext { return r.infos }, get: storedReader(r.t, r.url)}
	return newWriter(stream, filters, newClickhouse(urls, "", "", tm), tm)
}

// driver is a new writer process of the capture filters over the replicas, under tm, that the case
// drives.
func (r *rig) driver(tm timing, replicas ...*fakeReplica) *driver {
	r.t.Helper()
	return &driver{writer: r.writer(tm, captureFilters, replicas...), r: r}
}

func (r *rig) setup(w *writer) {
	r.t.Helper()
	if err := w.setup(r.ctx); err != nil {
		r.t.Fatalf("setup: %v", err)
	}
}

func (r *rig) round(w *writer) roundOutcome {
	r.t.Helper()
	out, err := w.round(r.ctx)
	if err != nil {
		r.t.Fatalf("round: %v", err)
	}
	return out
}

// serve runs the writer's two loops, as the command does, until the returned stop.
func (r *rig) serve(w *writer) (stop func()) {
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = w.serve(ctx)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	r.t.Cleanup(stop)
	return stop
}

// unheldOn is the payload of each of msgs that rep's events.bus FINAL lacks, whatever gap covers
// it: rule 7's assertion.
func unheldOn(rep *fakeReplica, msgs []rigMsg) []string {
	held := rep.raws()
	var unheld []string
	for _, m := range msgs {
		if held[m.raw] == 0 {
			unheld = append(unheld, m.raw)
		}
	}
	return unheld
}

// lacking is the no-loss assertion on rep: the payload of each of msgs that rep holds neither in
// events.bus FINAL nor, once the stream no longer holds it, inside a gap row of the stream's key.
// A gap excuses no message the stream still holds.
func (r *rig) lacking(rep *fakeReplica, msgs []rigMsg) []string {
	return r.lackingUnder(r.key(), rep, msgs)
}

// lackingUnder is lacking for msgs published under key, which may be a key the stream no longer
// carries: no stream holds such a key's messages, so a gap of that key excuses each.
func (r *rig) lackingUnder(key string, rep *fakeReplica, msgs []rigMsg) []string {
	held, gaps := rep.raws(), rep.gapsFinal()
	info, err := r.js.StreamInfo(streamName)
	current := err == nil && streamKey(streamName, info.Config.Metadata[bus.StreamIDMetadataKey]) == key
	var lacking []string
	for _, m := range msgs {
		if held[m.raw] > 0 {
			continue
		}
		inStream := false
		if current {
			stored, err := r.js.GetMsg(streamName, m.seq)
			inStream = err == nil && string(stored.Data) == m.raw
		}
		if !inStream && slices.ContainsFunc(gaps, func(g fakeGap) bool { return g.Stream == key && g.First <= m.seq && m.seq <= g.Last }) {
			continue
		}
		lacking = append(lacking, m.raw)
	}
	return lacking
}

// lacksNone fails the case when rep lacks any message the case published.
func (r *rig) lacksNone(rep *fakeReplica) {
	r.t.Helper()
	if lacking := r.lacking(rep, r.msgs); len(lacking) > 0 {
		r.t.Errorf("%s lacks %d messages: %s", rep.name, len(lacking), rigSample(lacking))
	}
}

// gapsOn is rep's events.gaps FINAL rows of the stream's key.
func (r *rig) gapsOn(rep *fakeReplica) []fakeGap {
	return slices.DeleteFunc(rep.gapsFinal(), func(g fakeGap) bool { return g.Stream != r.key() })
}

// restoredGaps is every gap row of the stream's key on rep whose reason is "stream restored".
func (r *rig) restoredGaps(rep *fakeReplica) []fakeGap {
	return slices.DeleteFunc(r.gapsOn(rep), func(g fakeGap) bool { return !strings.HasPrefix(g.Reason, reasonRestored) })
}

// storedRows is the row count of each insert into table after the first since that left a part,
// in arrival order.
func (r *rig) storedRows(table string, since int) []int {
	var rows []int
	for _, insert := range r.cluster.inserts(table)[since:] {
		if insert.Stored {
			rows = append(rows, insert.Rows)
		}
	}
	return rows
}

// wantRows fails the case unless the inserts into table that left a part are exactly rows.
func (r *rig) wantRows(table string, rows ...int) {
	r.t.Helper()
	if got := r.storedRows(table, 0); !slices.Equal(got, rows) {
		r.t.Fatalf("stored inserts into events.%s = %v rows, want %v", table, got, rows)
	}
}

func (r *rig) inserts(table string) int { return len(r.cluster.inserts(table)) }

// storedSince is the row count of each insert into table after the first since that left a
// part, and fails the case on any of them that was not a quorum insert answered with success.
func (r *rig) storedSince(table string, since int) []int {
	r.t.Helper()
	for _, insert := range r.cluster.inserts(table)[since:] {
		if insert.Stored && (insert.Quorum == 0 || insert.Code != 0) {
			r.t.Errorf("an insert into events.%s left a part without a quorum success: %+v", table, insert)
		}
	}
	return r.storedRows(table, since)
}

// wantStored fails the case unless the inserts into table after the first since that left a part
// are exactly rows, in order, each a quorum success.
func (r *rig) wantStored(table string, since int, rows ...int) {
	r.t.Helper()
	if got := r.storedSince(table, since); !slices.Equal(got, rows) {
		r.t.Errorf("inserts into events.%s that left a part: %v rows, want %v", table, got, rows)
	}
}

// requireGapsOn fails the case unless rep's events.gaps FINAL holds exactly want, each as a mark's
// gap canary names it.
func (r *rig) requireGapsOn(what string, rep *fakeReplica, want ...string) {
	r.t.Helper()
	want = slices.Sorted(slices.Values(want))
	if got := gapRowsOn(rep); !slices.Equal(got, want) {
		r.t.Fatalf("%s: %s holds the gap rows %q; want %q", what, rep.name, got, want)
	}
}

// requireGaps is requireGapsOn on each of the rig's replicas.
func (r *rig) requireGaps(what string, want ...string) {
	r.t.Helper()
	r.requireGapsOn(what, r.a, want...)
	r.requireGapsOn(what, r.b, want...)
}

// requireStoredOn fails the case unless rep holds each of msgs in events.bus FINAL.
func (r *rig) requireStoredOn(what string, rep *fakeReplica, msgs []rigMsg) {
	r.t.Helper()
	if unheld := unheldOn(rep, msgs); len(unheld) > 0 {
		r.t.Fatalf("%s: %s lacks %d messages in events.bus: %s", what, rep.name, len(unheld), rigSample(unheld))
	}
}

// requireStored is requireStoredOn on each of the rig's replicas.
func (r *rig) requireStored(what string, msgs []rigMsg) {
	r.t.Helper()
	r.requireStoredOn(what, r.a, msgs)
	r.requireStoredOn(what, r.b, msgs)
}

// requireNoneLackingOn fails the case unless no message of msgs, published under key, lacks on
// rep (lackingUnder).
func (r *rig) requireNoneLackingOn(what string, rep *fakeReplica, key string, msgs []rigMsg) {
	r.t.Helper()
	if lacking := r.lackingUnder(key, rep, msgs); len(lacking) > 0 {
		r.t.Fatalf("%s: %s lacks %d messages of %s: %s", what, rep.name, len(lacking), key, rigSample(lacking))
	}
}

// requireLanded fails the case unless inserts are one quorum insert of rows rows that landed: the
// case relies on that read being one batch.
func (r *rig) requireLanded(what string, inserts []fakeInsert, rows int) {
	r.t.Helper()
	if len(inserts) != 1 || inserts[0].Quorum == 0 || inserts[0].Code != 0 || inserts[0].Rows != rows {
		r.t.Fatalf("%s: the writer sent the events.bus inserts %q; want one quorum insert of %d rows that landed", what, insertSummary(inserts), rows)
	}
}

// driver is one writer process the case drives: setup and p's steps run when the case calls
// step, through the writer's own next, as roundLoop runs them; the tail runs only when the case
// calls tailRound.
type driver struct {
	*writer
	r *rig
	// errs is each step's error, which made setup due.
	errs []error
}

// step runs one call of next and returns its error, which makes setup due.
func (d *driver) step() error {
	if _, err := d.next(d.r.ctx); err != nil {
		d.r.t.Logf("p's loop, setup runs next: %v", err)
		d.errs = append(d.errs, err)
		return err
	}
	return nil
}

func (d *driver) steps(n int) {
	for range n {
		_ = d.step()
	}
}

// until runs steps until done holds, at most limit of them, and reports whether it holds.
func (d *driver) until(limit int, done func() bool) bool {
	for range limit {
		if done() {
			return true
		}
		_ = d.step()
	}
	return done()
}

// mustUntil is until for a step the case builds on.
func (d *driver) mustUntil(what string, limit int, done func() bool) {
	d.r.t.Helper()
	if !d.until(limit, done) {
		d.r.t.Fatalf("%s: not after %d steps", what, limit)
	}
}

// stepUntil steps, then checks done, until done holds, and fails the case when limit steps do not
// get there.
func (d *driver) stepUntil(what string, limit int, done func() bool) {
	d.r.t.Helper()
	for range limit {
		_ = d.step()
		if done() {
			return
		}
	}
	d.r.t.Fatalf("%s: not reached in %d steps", what, limit)
}

// markedAt reports whether the writer's newest mark, landed or chosen, is at through.
func (d *driver) markedAt(through uint64) func() bool {
	return func() bool {
		v := d.view()
		return v.newest != nil && v.newest.through == through
	}
}

// setupNow runs setup outside next; setup is no longer due once it succeeds.
func (d *driver) setupNow() error {
	if err := d.setup(d.r.ctx); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	d.setupDue = false
	return nil
}

func (d *driver) mustSetup() {
	d.r.t.Helper()
	if err := d.setupNow(); err != nil {
		d.r.t.Fatal(err)
	}
}

// roundNow runs one round of p outside next; an error makes setup due, as next's would.
func (d *driver) roundNow() (roundOutcome, error) {
	out, err := d.round(d.r.ctx)
	if err != nil {
		d.setupDue = true
		d.errs = append(d.errs, err)
	}
	return out, err
}

func (d *driver) mustRound() roundOutcome {
	d.r.t.Helper()
	out, err := d.roundNow()
	if err != nil {
		d.r.t.Fatalf("round: %v", err)
	}
	return out
}

// tailNext runs one round of the tail's loop.
func (d *driver) tailNext() tailOutcome {
	out, err := d.tailRound(d.r.ctx)
	if err != nil {
		d.r.t.Logf("tail round: %v", err)
	}
	return out
}

// roundErr is roundNow's error alone.
func (d *driver) roundErr() error {
	_, err := d.roundNow()
	return err
}

// caughtUp reports that p is at the stream's last sequence with no re-read waiting and no gap
// held.
func (d *driver) caughtUp() bool {
	v := d.view()
	return !d.setupDue && v.ready && v.p >= d.r.last() && v.reread == nil && len(v.gaps) == 0
}

// catchUp runs p's loop until it has caught up, in at most limit steps.
func (d *driver) catchUp(limit int) {
	d.r.t.Helper()
	for range limit {
		_ = d.step()
		if d.caughtUp() {
			return
		}
	}
	v := d.view()
	d.r.t.Errorf("p's loop did not catch up in %d steps: p %d, last %d, re-read %v, gaps held %v", limit, v.p, d.r.last(), v.reread, v.gaps)
}

// restoreAt makes the writer's first insert that matches at restore the cluster's tables to saved
// before it is sent, and returns whether that happened.
func (d *driver) restoreAt(match func(insertPoint) bool, saved fakeBackup, tables ...string) (done func() bool) {
	restored := false
	d.hooks.beforeInsert = func(_ context.Context, at insertPoint) {
		if !restored && match(at) {
			restored = true
			d.r.cluster.restore(saved, tables...)
		}
	}
	return func() bool { return restored }
}

// storeClock records when each payload was first stored: the moment a replica answered 200 to an
// insert into events.bus that carried it.
type storeClock struct {
	mu     sync.Mutex
	stored map[string]time.Time
}

func newStoreClock() *storeClock { return &storeClock{stored: map[string]time.Time{}} }

func (k *storeClock) note(body []byte, at time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		var row struct {
			Raw string `json:"raw"`
		}
		if json.Unmarshal(line, &row) != nil || row.Raw == "" {
			continue
		}
		if _, known := k.stored[row.Raw]; !known {
			k.stored[row.Raw] = at
		}
	}
}

// delays is how long after its publish each of published was first stored, and the payloads not
// stored at all.
func (k *storeClock) delays(published map[string]time.Time) (map[string]time.Duration, []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delays := map[string]time.Duration{}
	var unstored []string
	for _, raw := range slices.Sorted(maps.Keys(published)) {
		at, ok := k.stored[raw]
		if !ok {
			unstored = append(unstored, raw)
			continue
		}
		delays[raw] = at.Sub(published[raw])
	}
	return delays, unstored
}

// clockedProxy is an address that forwards every request to r and records in clock the payloads of
// each events.bus insert r took. When r hangs up, the proxy hangs up on its caller.
func clockedProxy(t *testing.T, r *fakeReplica, clock *storeClock) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			fakeHangUp(w)
			return
		}
		forward, err := http.NewRequestWithContext(req.Context(), req.Method, r.URL()+req.URL.RequestURI(), bytes.NewReader(body))
		if err != nil {
			fakeHangUp(w)
			return
		}
		resp, err := http.DefaultClient.Do(forward)
		if err != nil {
			fakeHangUp(w)
			return
		}
		defer resp.Body.Close()
		answer, err := io.ReadAll(resp.Body)
		if err != nil {
			fakeHangUp(w)
			return
		}
		maps.Copy(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(answer)
		if resp.StatusCode == http.StatusOK && req.URL.Query().Get("query") == "INSERT INTO events.bus FORMAT JSONEachRow" {
			clock.note(body, time.Now())
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// servedWriter runs a writer of s's stream over urls, both its loops, until the test ends.
func servedWriter(s *rig, tm timing, urls ...string) *writer {
	stream := natsStream{name: streamName, js: func() nats.JetStreamContext { return s.js }, get: storedReader(s.t, s.url)}
	w := newWriter(stream, captureFilters, newClickhouse(urls, "", "", tm), tm)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = w.serve(ctx)
	}()
	s.t.Cleanup(func() {
		cancel()
		<-done
	})
	return w
}

// publishPaced publishes count payloads prefix-0.. one every pace, and returns when each was
// published.
func publishPaced(s *rig, prefix string, count int, pace time.Duration) map[string]time.Time {
	s.t.Helper()
	published := map[string]time.Time{}
	next := time.Now()
	for i := range count {
		time.Sleep(time.Until(next))
		raw := prefix + "-" + strconv.Itoa(i)
		s.publishOnce(raw)
		published[raw] = time.Now()
		next = next.Add(pace)
	}
	return published
}

// lateBeyond is each payload stored later than bound after its publish, with its delay, and each
// not stored at all.
func lateBeyond(delays map[string]time.Duration, unstored []string, bound time.Duration) []string {
	late := slices.Clone(unstored)
	for _, raw := range slices.Sorted(maps.Keys(delays)) {
		if delays[raw] > bound {
			late = append(late, raw+" after "+delays[raw].Round(time.Millisecond).String())
		}
	}
	return late
}
