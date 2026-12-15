//go:build eventstorelive

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// Messages.

// liveMsg is one published message: its id, which its raw bytes carry first, and where the stream
// put it.
type liveMsg struct {
	tag     string
	id      string
	subject string
	data    []byte
	key     string
	seq     uint64
	sent    time.Time
}

var liveSubjects = [3]string{"notifications.legion.tok.state", "notifications.dispatch.issue.INFRA-1.updated", "notifications.github.org.repo.pr.1"}

// newLiveMsg is message n of tag: a Legion state event, a Dispatch issue event or a GitHub pull
// request event in turn, in the shape the store's views read.
func newLiveMsg(tag string, n int) liveMsg {
	id := fmt.Sprintf("%s-%08d", tag, n)
	subject := liveSubjects[n%len(liveSubjects)]
	var payload string
	switch n % 3 {
	case 0:
		payload = fmt.Sprintf(`{"project":"INFRA","run":"run-%d","at":"2026-12-15T18:00:00Z","events":[{"issue":"INFRA-%d","kind":"prompt","role":"implementer","session":"ses_%d","delivery":"del-%d","send":"send-%d","reason":"implementer start"}]}`, n, n%997, n, n, n)
	case 1:
		payload = fmt.Sprintf(`{"project":"INFRA","issue_key":"INFRA-%d","type":"issue.updated","actor":"legion-implementer","fields":{"status":"in_progress"}}`, n%997)
	default:
		payload = fmt.Sprintf(`{"kind":"pr","repository":"cybermonklabs/legion","number":%d,"head_ref":"legion/INFRA-%d","action":"synchronize","sha":"%040d"}`, n, n%997, n)
	}
	return liveMsg{tag: tag, id: id, subject: subject, data: fmt.Appendf(nil, `{"id":%q,"topic":%q,"payload":%s}`, id, subject, payload)}
}

// publish publishes messages from through to of tag, one at a time.
func (r *liveRig) publish(tag string, from, to int) []liveMsg {
	r.t.Helper()
	msgs := make([]liveMsg, 0, to-from+1)
	for n := from; n <= to; n++ {
		m := newLiveMsg(tag, n)
		m.key, m.sent = r.key(), time.Now()
		ack, err := r.js.Publish(m.subject, m.data)
		if err != nil {
			r.t.Fatalf("publish %s: %v", m.id, err)
		}
		m.seq = ack.Sequence
		msgs = append(msgs, m)
	}
	return msgs
}

// publishFast publishes count messages of tag from n = from as fast as the server takes them, and
// returns them with the rate it reached, counted to the last acknowledgement.
func (r *liveRig) publishFast(tag string, from, count int) ([]liveMsg, float64) {
	r.t.Helper()
	msgs := make([]liveMsg, count)
	futures := make([]nats.PubAckFuture, count)
	started := time.Now()
	for k := range count {
		msgs[k] = newLiveMsg(tag, from+k)
		msgs[k].key, msgs[k].sent = r.key(), time.Now()
		f, err := r.js.PublishAsync(msgs[k].subject, msgs[k].data, nats.StallWait(time.Minute))
		if err != nil {
			r.t.Fatalf("publish %s: %v", msgs[k].id, err)
		}
		futures[k] = f
	}
	select {
	case <-r.js.PublishAsyncComplete():
	case <-time.After(5 * time.Minute):
		r.t.Fatalf("%d publishes of %s unacknowledged after 5 minutes", r.js.PublishAsyncPending(), tag)
	}
	took := time.Since(started)
	for k, f := range futures {
		select {
		case ack := <-f.Ok():
			msgs[k].seq = ack.Sequence
		case err := <-f.Err():
			r.t.Fatalf("publish %s: %v", msgs[k].id, err)
		}
	}
	return msgs, float64(count) / took.Seconds()
}

// publisher publishes tag's messages at rate a second, limit of them or until stopped, each with
// its send time.
type publisher struct {
	r       *liveRig
	tag     string
	rate    float64
	limit   int
	onSend  func(liveMsg)
	mu      sync.Mutex
	msgs    []liveMsg
	futures []nats.PubAckFuture
	failure error
	once    sync.Once
	halted  chan struct{}
	done    chan struct{}
}

func (r *liveRig) startPublishing(tag string, rate float64, limit int, onSend func(liveMsg)) *publisher {
	p := &publisher{r: r, tag: tag, rate: rate, limit: limit, onSend: onSend, halted: make(chan struct{}), done: make(chan struct{})}
	key := r.key()
	go p.loop(key)
	return p
}

func (p *publisher) loop(key string) {
	defer close(p.done)
	started := time.Now()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for n := 0; ; {
		due := int(p.rate * time.Since(started).Seconds())
		if p.limit > 0 {
			due = min(due, p.limit)
		}
		for ; n < due; n++ {
			m := newLiveMsg(p.tag, n)
			m.key, m.sent = key, time.Now()
			f, err := p.r.js.PublishAsync(m.subject, m.data, nats.StallWait(time.Minute))
			p.mu.Lock()
			if err != nil {
				p.failure = fmt.Errorf("publish %s: %w", m.id, err)
				p.mu.Unlock()
				return
			}
			p.msgs, p.futures = append(p.msgs, m), append(p.futures, f)
			p.mu.Unlock()
			if p.onSend != nil {
				p.onSend(m)
			}
		}
		if p.limit > 0 && n >= p.limit {
			return
		}
		select {
		case <-p.halted:
			return
		case <-ticker.C:
		}
	}
}

func (p *publisher) halt() { p.once.Do(func() { close(p.halted) }) }

// stop ends the publishing and returns every message with its sequence; wait returns them once
// the limit is published.
func (p *publisher) stop() []liveMsg { p.halt(); return p.wait() }

func (p *publisher) wait() []liveMsg {
	p.r.t.Helper()
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failure != nil {
		p.r.t.Fatal(p.failure)
	}
	for k, f := range p.futures {
		select {
		case ack := <-f.Ok():
			p.msgs[k].seq = ack.Sequence
		case err := <-f.Err():
			p.r.t.Fatalf("publish %s: %v", p.msgs[k].id, err)
		case <-time.After(2 * time.Minute):
			p.r.t.Fatalf("publish %s unacknowledged after 2 minutes", p.msgs[k].id)
		}
	}
	return slices.Clone(p.msgs)
}

func idsOf(msgs []liveMsg) []string {
	ids := make([]string, len(msgs))
	for k, m := range msgs {
		ids[k] = m.id
	}
	return ids
}

func tagsOf(msgs []liveMsg) []string {
	var tags []string
	for _, m := range msgs {
		if !slices.Contains(tags, m.tag) {
			tags = append(tags, m.tag)
		}
	}
	return tags
}

// sample is at most the first ten of list.
func sample(list []string) string {
	if len(list) <= 10 {
		return strings.Join(list, " ")
	}
	return strings.Join(list[:10], " ") + fmt.Sprintf(" … (%d in all)", len(list))
}

// What the store holds.

// storedIDs counts, by id, the events.bus FINAL rows replica i holds of messages of tags.
func (r *liveRig) storedIDs(i int, tags ...string) map[string]int {
	r.t.Helper()
	ids := map[string]int{}
	if len(tags) == 0 {
		return ids
	}
	conditions := make([]string, len(tags))
	for k, tag := range tags {
		conditions[k] = "startsWith(raw, " + quote(`{"id":"`+tag+"-") + ")"
	}
	answer := r.must(i, fmt.Sprintf("SELECT JSONExtractString(raw, 'id') AS id, count() FROM events.bus FINAL WHERE stream = %s AND (%s) GROUP BY id FORMAT TabSeparated", quote(streamName), strings.Join(conditions, " OR ")))
	for line := range strings.SplitSeq(answer, "\n") {
		if id, count, found := strings.Cut(line, "\t"); found {
			ids[id], _ = strconv.Atoi(count)
		}
	}
	return ids
}

// gapsOf is replica i's events.gaps FINAL rows of key.
func (r *liveRig) gapsOf(i int, key string) []gapRow {
	r.t.Helper()
	answer := r.must(i, fmt.Sprintf("SELECT first_seq, last_seq, reason FROM events.gaps FINAL WHERE stream = %s ORDER BY first_seq, last_seq FORMAT TabSeparated", quote(key)))
	var gaps []gapRow
	for line := range strings.SplitSeq(answer, "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 {
			continue
		}
		first, _ := strconv.ParseUint(fields[0], 10, 64)
		last, _ := strconv.ParseUint(fields[1], 10, 64)
		gaps = append(gaps, gapRow{stream: key, first: first, last: last, reason: fields[2]})
	}
	return gaps
}

func describeGaps(gaps []gapRow) string {
	text := make([]string, len(gaps))
	for k, g := range gaps {
		text[k] = fmt.Sprintf("[%d, %d] %q", g.first, g.last, g.reason)
	}
	return "[" + strings.Join(text, ", ") + "]"
}

// stillInStream reports whether the stream holds m at its sequence now.
func (r *liveRig) stillInStream(m liveMsg) bool {
	if m.key != r.key() {
		return false
	}
	msg, err := r.js.GetMsg(streamName, m.seq)
	return err == nil && string(msg.Data) == string(m.data)
}

// lacking lists, of msgs, each replica i holds neither in events.bus FINAL nor inside a gap row of
// its stream key, and each the stream still holds that replica i does not hold in events.bus: a gap
// is no excuse for a message the stream still holds.
func (r *liveRig) lacking(i int, msgs []liveMsg) []string {
	r.t.Helper()
	stored := r.storedIDs(i, tagsOf(msgs)...)
	gaps := map[string][]gapRow{}
	var missing []string
	for _, m := range msgs {
		if stored[m.id] > 0 {
			continue
		}
		if r.stillInStream(m) {
			missing = append(missing, m.id+" (still in the stream)")
			continue
		}
		if _, read := gaps[m.key]; !read {
			gaps[m.key] = r.gapsOf(i, m.key)
		}
		if !slices.ContainsFunc(gaps[m.key], func(g gapRow) bool { return g.first <= m.seq && m.seq <= g.last }) {
			missing = append(missing, m.id)
		}
	}
	return missing
}

// unheld lists, of msgs, each replica i does not hold in events.bus itself: rule 7's assertion.
func (r *liveRig) unheld(i int, msgs []liveMsg) []string {
	r.t.Helper()
	stored := r.storedIDs(i, tagsOf(msgs)...)
	var missing []string
	for _, m := range msgs {
		if stored[m.id] == 0 {
			missing = append(missing, m.id)
		}
	}
	return missing
}

func (r *liveRig) waitStored(i int, msgs []liveMsg, within time.Duration) {
	r.t.Helper()
	r.until(fmt.Sprintf("%d messages of %v stored on the %s replica", len(msgs), tagsOf(msgs), liveServices[i]), within, func() (bool, string) {
		missing := r.unheld(i, msgs)
		return len(missing) == 0, "missing " + sample(missing)
	})
}

// liveMark is a mark as a case reads it.
type liveMark struct {
	through, seen uint64
	writer        string
	at            time.Time
}

// newestMark is replica i's newest mark of the stream key NATS carries now, by at.
func (r *liveRig) newestMark(i int) (liveMark, bool) {
	answer, err := r.sql(i, fmt.Sprintf("SELECT through, seen, writer, toString(at) FROM events.writer_marks FINAL WHERE stream = %s ORDER BY at DESC LIMIT 1 FORMAT TabSeparated", quote(r.key())))
	fields := strings.Split(answer, "\t")
	if err != nil || len(fields) != 4 {
		return liveMark{}, false
	}
	m := liveMark{writer: fields[2]}
	m.through, _ = strconv.ParseUint(fields[0], 10, 64)
	m.seen, _ = strconv.ParseUint(fields[1], 10, 64)
	m.at, _ = time.ParseInLocation(chTimeLayout, fields[3], time.UTC)
	return m, true
}

// marksAfter counts replica i's marks of the stream key NATS carries now whose at is after after.
func (r *liveRig) marksAfter(i int, after time.Time) int {
	r.t.Helper()
	n, _ := strconv.Atoi(r.must(i, fmt.Sprintf("SELECT count() FROM events.writer_marks FINAL WHERE stream = %s AND at > toDateTime64(%s, 3, 'UTC')", quote(r.key()), quote(after.UTC().Format(millisLayout)))))
	return n
}

func (r *liveRig) waitMarkThrough(i int, seq uint64, within time.Duration) liveMark {
	r.t.Helper()
	var newest liveMark
	r.until(fmt.Sprintf("a mark through %d on the %s replica", seq, liveServices[i]), within, func() (bool, string) {
		m, ok := r.newestMark(i)
		newest = m
		return ok && m.through >= seq, fmt.Sprintf("%+v", m)
	})
	return newest
}

// deliveries watches, on one replica, when each published message of a tag is first stored: it
// reads events.bus every half second for the ids of the rows written since its last read, and holds
// the first time it saw each. A message seen at a read was stored by then, so each delay it reports
// is at most the read's period later than the store's own. It records the first messages to go
// unstored past deliveryBound, which the case's check reports.
type deliveries struct {
	r       *liveRig
	replica int
	prefix  string
	mu      sync.Mutex
	sent    map[string]time.Time
	stored  map[string]time.Time
	since   time.Time
	late    []string
	failure error
	reads   int
	halted  chan struct{}
	done    chan struct{}
}

func (r *liveRig) watchDeliveries(replica int, tag string) *deliveries {
	d := &deliveries{r: r, replica: replica, prefix: `{"id":"` + tag + "-", sent: map[string]time.Time{}, stored: map[string]time.Time{}, since: time.Now(), halted: make(chan struct{}), done: make(chan struct{})}
	go d.loop()
	return d
}

func (d *deliveries) add(m liveMsg) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sent[m.id] = m.sent
}

func (d *deliveries) loop() {
	defer close(d.done)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-d.halted:
			return
		case <-ticker.C:
		}
		d.read()
	}
}

func (d *deliveries) halt() {
	select {
	case <-d.halted:
	default:
		close(d.halted)
	}
	<-d.done
}

// read reads the rows written since the last read, less a margin wider than any insert's wait (a
// quorum's timeout, then rule 7's insert), so a row whose insert returned late is still read.
func (d *deliveries) read() {
	d.mu.Lock()
	cut := d.since.Add(-90 * time.Second)
	d.mu.Unlock()
	began := time.Now()
	answer, err := d.r.sql(d.replica, fmt.Sprintf("SELECT DISTINCT JSONExtractString(raw, 'id') FROM events.bus WHERE stream = %s AND written_at >= toDateTime64(%s, 3, 'UTC') AND startsWith(raw, %s) FORMAT TabSeparated",
		quote(streamName), quote(cut.UTC().Format(millisLayout)), quote(d.prefix)))
	seen := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads++
	if err != nil {
		d.failure = err
		return
	}
	d.failure, d.since = nil, began
	for id := range strings.FieldsSeq(answer) {
		if _, known := d.stored[id]; !known {
			d.stored[id] = seen
		}
	}
	if d.late != nil {
		return
	}
	for id, at := range d.sent {
		if _, ok := d.stored[id]; !ok && seen.Sub(at) > deliveryBound {
			d.late = append(d.late, id)
		}
	}
}

// check fails the case once a message went unstored past deliveryBound.
func (d *deliveries) check() {
	d.r.t.Helper()
	d.mu.Lock()
	late := slices.Sorted(slices.Values(d.late))
	d.mu.Unlock()
	if len(late) > 0 {
		d.r.t.Fatalf("%d messages were not stored within %s of their publish on the %s replica: %s", len(late), deliveryBound, liveServices[d.replica], sample(late))
	}
}

// waitAll waits until every message sent so far is stored, checking the bound throughout.
func (d *deliveries) waitAll(within time.Duration) {
	d.r.t.Helper()
	d.r.until("every published message stored", within, func() (bool, string) {
		d.check()
		d.mu.Lock()
		defer d.mu.Unlock()
		unstored := 0
		for id := range d.sent {
			if _, ok := d.stored[id]; !ok {
				unstored++
			}
		}
		return unstored == 0, fmt.Sprintf("%d of %d unstored after %d reads (last read error: %v)", unstored, len(d.sent), d.reads, d.failure)
	})
}

// slowest is the longest delay from a send to the read that first saw the message, and its id.
func (d *deliveries) slowest() (time.Duration, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var worst time.Duration
	var worstID string
	for id, at := range d.stored {
		if sent, ok := d.sent[id]; ok && at.Sub(sent) > worst {
			worst, worstID = at.Sub(sent), id
		}
	}
	return worst, worstID
}

// timedStep is something a case does at a time into its publishing.
type timedStep struct {
	at time.Duration
	do func()
}

// publishFor publishes tag's messages at rate for d while it watches each stored within
// deliveryBound on replica, failing at the first late one, runs each step at its time, then waits
// until every message is stored.
func (r *liveRig) publishFor(tag string, rate float64, d time.Duration, replica int, steps ...timedStep) []liveMsg {
	r.t.Helper()
	watch := r.watchDeliveries(replica, tag)
	defer watch.halt()
	pub := r.startPublishing(tag, rate, 0, watch.add)
	defer pub.halt()
	started := time.Now()
	for time.Since(started) < d {
		time.Sleep(time.Second)
		watch.check()
		for len(steps) > 0 && time.Since(started) >= steps[0].at {
			steps[0].do()
			steps = steps[1:]
		}
	}
	msgs := pub.stop()
	watch.waitAll(deliveryBound + time.Minute)
	worst, id := watch.slowest()
	r.note("%d messages of %s published at %.0f a second over %s, each stored within %s of its publish on the %s replica: the slowest %s after %s",
		len(msgs), tag, rate, d, deliveryBound, liveServices[replica], id, worst.Round(time.Millisecond))
	return msgs
}

// hostLoad is the host's load averages and CPU count.
func hostLoad() string {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return "UNKNOWN (" + err.Error() + ")"
	}
	return fmt.Sprintf("%s on %d CPUs", strings.Join(strings.Fields(string(data))[:3], " "), runtime.NumCPU())
}

// mutantEdit is one edit of a mutant writer: old, which must occur once in file, becomes new.
type mutantEdit struct{ file, old, new string }

// markBeforeInsert is the k-no-loss control's mutant: the round appends its mark before the
// round's inserts return.
var markBeforeInsert = []mutantEdit{{
	file: "round.go",
	old:  "\t\tvar stored bool\n\t\tlanded, stored = w.insertBatch(ctx, loopRound, read.rows, quorum, &w.roundBody)",
	new: "\t\tif m, err := w.appendMark(ctx, loopRound, mark{stream: key, filters: w.filterList, through: read.through, throughKey: bKey, created: info.created, seen: info.last, seenKey: lastKey, canaries: w.roundCanaries(read.rows), prevCanaries: w.prevCanaries()}, quorum); err == nil {\n" +
		"\t\t\tw.locked(func() { w.newest, w.claimed, w.ownMarkAt, w.p, w.pKey = &m, nil, m.at, read.through, bKey })\n\t\t}\n" +
		"\t\tvar stored bool\n\t\tlanded, stored = w.insertBatch(ctx, loopRound, read.rows, quorum, &w.roundBody)",
}}

// noCanaryCheck is the check of no canary, neither in validity nor in the round's store check.
var noCanaryCheck = []mutantEdit{
	{file: "round.go", old: "\tif w.newest == nil {\n\t\treturn nil\n\t}\n\tpresent, err := w.newCanaryLookups()", new: "\tif true {\n\t\treturn nil\n\t}\n\tpresent, err := w.newCanaryLookups()"},
	{file: "marks.go", old: "valid, err := lookups.all(ctx, m.canaries, m.prevCanaries)", new: "valid, err := true, error(nil)"},
}

// buildMutant builds this test binary with edits applied through -overlay, so a case can run a
// writer process with them; the workspace is never written.
func (r *liveRig) buildMutant(name string, edits []mutantEdit) string {
	r.t.Helper()
	dir := filepath.Join(r.logDir, "mutant-"+name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	contents := map[string]string{}
	for _, e := range edits {
		text, edited := contents[e.file]
		if !edited {
			data, err := os.ReadFile(e.file)
			if err != nil {
				r.t.Fatal(err)
			}
			text = string(data)
		}
		if n := strings.Count(text, e.old); n != 1 {
			r.t.Fatalf("mutant %s: the old text occurs %d times in %s, want once: %q", name, n, e.file, e.old)
		}
		contents[e.file] = strings.Replace(text, e.old, e.new, 1)
	}
	replace := map[string]string{}
	for file, text := range contents {
		abs, err := filepath.Abs(file)
		if err != nil {
			r.t.Fatal(err)
		}
		edited := filepath.Join(dir, file)
		if err := os.WriteFile(edited, []byte(text), 0o644); err != nil {
			r.t.Fatal(err)
		}
		replace[abs] = edited
	}
	overlay, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		r.t.Fatal(err)
	}
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o644); err != nil {
		r.t.Fatal(err)
	}
	binary := filepath.Join(dir, "event-store.test")
	started := time.Now()
	if out, err := exec.Command("go", "test", "-c", "-tags", "eventstorelive", "-overlay", overlayPath, "-o", binary, ".").CombinedOutput(); err != nil {
		r.t.Fatalf("build mutant %s: %v: %s", name, err, out)
	}
	r.note("mutant %s built in %s: %s", name, time.Since(started).Round(time.Second), binary)
	return binary
}
