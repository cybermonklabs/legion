//go:build catchupload

package loadrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"
)

// plainSample is one second of the run: what each server has used and holds, and what the mailbox says
// of itself, over all of its streams and in each of them, in their order. A server that does not run has
// no reading.
type plainSample struct {
	at       time.Time
	phase    string
	cpu      [3]float64
	resident [3]uint64
	disk     [3]diskCount
	plainMailSample
	streams  []plainMailSample
	driver   float64
	memory   uint64
	replicas float64
}

type plainMailSample struct {
	files    [3]uint64
	leader   string
	messages uint64
	bytes    uint64
	deleted  int
}

// together adds up streams. Its leader names each server that leads one of them, so it is n1 only where
// n1 leads them all.
func together(streams []plainMailSample) (all plainMailSample) {
	leaders := make([]string, len(streams))
	for n, s := range streams {
		for i, bytes := range s.files {
			all.files[i] += bytes
		}
		all.messages, all.bytes, all.deleted = all.messages+s.messages, all.bytes+s.bytes, all.deleted+s.deleted
		leaders[n] = s.leader
	}
	slices.Sort(leaders)
	all.leader = strings.Join(slices.Compact(leaders), "+")
	return all
}

// plainCheck is one bound of the measurement, or with Judged false one number that is reported
// beside them.
type plainCheck struct {
	Question string  `json:"question"`
	What     string  `json:"what"`
	Got      float64 `json:"got"`
	Limit    float64 `json:"limit,omitempty"`
	Unit     string  `json:"unit"`
	Judged   bool    `json:"judged"`
	Pass     bool    `json:"pass"`
}

func (r *plainRun) atMost(question, what string, got, limit float64, unit string) {
	r.record(plainCheck{Question: question, What: what, Got: got, Limit: limit, Unit: unit, Judged: !r.comparing, Pass: got <= limit})
}

func (r *plainRun) atLeast(question, what string, got, limit float64, unit string) {
	r.record(plainCheck{Question: question, What: what, Got: got, Limit: limit, Unit: unit, Judged: !r.comparing, Pass: got >= limit})
}

func (r *plainRun) report(question, what string, got float64, unit string) {
	r.record(plainCheck{Question: question, What: what, Got: got, Unit: unit, Pass: true})
}

func (r *plainRun) record(check plainCheck) {
	if math.IsInf(check.Got, 0) {
		check.Got = 1e9
	}
	r.checks = append(r.checks, check)
	verdict := "REPORT"
	if check.Judged {
		verdict = map[bool]string{true: "PASS", false: "FAIL"}[check.Pass]
	}
	bound := ""
	if check.Limit != 0 || check.Judged {
		bound = fmt.Sprintf(" (bound %g, held: %t)", check.Limit, check.Pass)
	}
	fmt.Printf("PLAIN_CHECK question=%s %s %s: %.3f %s%s\n", check.Question, verdict, check.What, check.Got, check.Unit, bound)
}

// failed is each bound of question that did not hold.
func (r *plainRun) failed(question string) []plainCheck {
	return slices.DeleteFunc(slices.Clone(r.checks), func(c plainCheck) bool { return c.Pass || !c.Judged || c.Question != question })
}

// startSampling reads every server once a second until the run ends.
func (r *plainRun) startSampling() {
	names := r.config.mail.names()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-ticker.C:
			}
			sample := plainSample{at: time.Now(), phase: *r.phase.Load(), streams: make([]plainMailSample, len(names))}
			for i, member := range r.cluster.running() {
				for n, stream := range names {
					sample.streams[n].files[i] = r.cluster.streamFiles(i, stream)
				}
				sample.disk[i] = r.cluster.disk(i)
				if member != nil {
					sample.cpu[i], sample.resident[i] = member.usage()
				}
			}
			// All at once, so that one stream that stands still does not hold back the reading of the others.
			var asks sync.WaitGroup
			for n, stream := range names {
				asks.Go(func() {
					if info, err := r.info(stream); err == nil {
						each := &sample.streams[n]
						each.messages, each.bytes, each.deleted = info.State.Msgs, info.State.Bytes, info.State.NumDeleted
						if info.Cluster != nil {
							each.leader = info.Cluster.Leader
						}
					}
				})
			}
			asks.Wait()
			sample.plainMailSample = together(sample.streams)
			sample.driver, sample.memory = processUsage(os.Getpid())
			r.replicasMu.Lock()
			for _, replica := range r.replicas {
				seconds, _ := replica.usage()
				sample.replicas += seconds
			}
			r.replicasMu.Unlock()
			r.samplesMu.Lock()
			r.samples = append(r.samples, sample)
			r.samplesMu.Unlock()
		}
	}()
}

func (r *plainRun) samplesOf(from, until time.Time) []plainSample {
	r.samplesMu.Lock()
	defer r.samplesMu.Unlock()
	return slices.DeleteFunc(slices.Clone(r.samples), func(s plainSample) bool { return s.at.Before(from) || s.at.After(until) })
}

// plainTime is one answer, by the moment it was due. An answer that never came is infinite.
type plainTime struct {
	due  time.Time
	took float64
}

// byMinute is the worst p99 of the minutes since from, the longest single time, and how many there
// are. A last minute of under 20 s counts with the one before it.
func byMinute(times []plainTime, from, until time.Time) (worst, longest float64, count int) {
	minutes := max(1, int((until.Sub(from)+40*time.Second)/time.Minute))
	groups := make([][]float64, minutes)
	for _, each := range times {
		i := min(max(int(each.due.Sub(from)/time.Minute), 0), minutes-1)
		groups[i] = append(groups[i], each.took)
		longest = max(longest, each.took)
	}
	for _, group := range groups {
		worst = max(worst, measure(group, 0, nil).P99Seconds)
	}
	return worst, longest, len(times)
}

func longestTime(times []plainTime) (longest float64) {
	for _, each := range times {
		longest = max(longest, each.took)
	}
	return longest
}

func between(from, until time.Time) float64 {
	if from.IsZero() || until.IsZero() {
		return math.Inf(1)
	}
	return until.Sub(from).Seconds()
}

// judgeTimes compares each minute's p99 of the publishes, of the deletes and of the way from the
// store to the answer on the receipt with a second. A copy whose signal was lost on purpose waits
// for a heartbeat and is compared with plainLostSignal.
func (r *plainRun) judgeTimes(store, way, phase string, from, until time.Time) {
	var publishes, deletes, positions, ways, lost, receipts []plainTime
	twice := 0
	for _, e := range r.ledger.snapshot(phase) {
		publishes = append(publishes, plainTime{e.due, between(e.due, e.acked)})
		if e.reads > 1 {
			twice++
		}
		if e.acked.IsZero() {
			continue
		}
		took := plainTime{e.due, between(e.stored, e.confirmed)}
		if e.signal == "sent" {
			ways = append(ways, took)
		} else {
			lost = append(lost, plainTime{e.due, between(e.stored, e.read)})
		}
		if e.position && !e.receipt.IsZero() {
			positions = append(positions, plainTime{e.due, map[bool]float64{true: e.deleteTook.Seconds(), false: math.Inf(1)}[!e.confirmed.IsZero()]})
		}
		if !e.receipt.IsZero() && !e.position {
			deletes = append(deletes, plainTime{e.due, map[bool]float64{true: e.deleteTook.Seconds(), false: math.Inf(1)}[!e.confirmed.IsZero()]})
			receipts = append(receipts, plainTime{e.due, between(e.receipt, e.confirmed)})
		}
	}
	one := func(question, what string, times []plainTime) {
		worst, longest, count := byMinute(times, from, until)
		r.atMost(question, fmt.Sprintf("%s: worst minute's p99 of %d %s", phase, count, what), worst, 1, "s")
		r.report(question, fmt.Sprintf("%s: longest of the %s", phase, what), longest, "s")
	}
	one(store, "answers to a publish", publishes)
	if len(deletes) != 0 {
		one(store, "answers to a delete", deletes)
		worst, longest, _ := byMinute(receipts, from, until)
		r.report(store, phase+": worst minute's p99 of the answers to a receipt", worst, "s")
		r.report(store, phase+": longest answer to a receipt", longest, "s")
	}
	if len(positions) != 0 {
		one(store, "answers to a position write", positions)
	}
	one(way, "ways from the store to the receipt's answer", ways)
	r.atMost(way, fmt.Sprintf("%s: longest wait of the %d copies whose signal was lost, until read", phase, len(lost)), longestTime(lost), plainLostSignal, "s")
	r.report(store, phase+": copies that a session read twice", float64(twice), "copies")
	r.rowsMu.Lock()
	quiet := slices.DeleteFunc(slices.Clone(r.quiet), func(q plainTime) bool { return q.due.Before(from) || q.due.After(until) })
	r.rowsMu.Unlock()
	worst, longest, count := byMinute(quiet, from, until)
	r.report(store, fmt.Sprintf("%s: worst minute's p99 of %d reads at a heartbeat that found nothing", phase, count), worst, "s")
	r.report(store, phase+": longest read at a heartbeat that found nothing", longest, "s")
	r.judgeOthers(store, phase, from, until)
	r.reportStreams(store, phase)
}

// reportStreams tells the longest waits in each stream, where there are several.
func (r *plainRun) reportStreams(question, phase string) {
	if r.config.mail == 1 {
		return
	}
	type longest struct {
		copies                int
		publish, receipt, way float64
	}
	streams := make([]longest, r.config.mail)
	for _, e := range r.ledger.snapshot(phase) {
		in := &streams[r.config.mail.index(e.sid)]
		in.copies++
		in.publish = max(in.publish, between(e.due, e.acked))
		if e.acked.IsZero() {
			continue
		}
		if !e.receipt.IsZero() {
			in.receipt = max(in.receipt, between(e.receipt, e.confirmed))
		}
		if e.signal == "sent" {
			in.way = max(in.way, between(e.stored, e.confirmed))
		}
	}
	for i, in := range streams {
		stream := r.config.mail.name(i)
		r.report(question, fmt.Sprintf("%s: longest of the %d answers to a publish in %s", phase, in.copies, stream), in.publish, "s")
		r.report(question, fmt.Sprintf("%s: longest answer to a receipt in %s", phase, stream), in.receipt, "s")
		r.report(question, fmt.Sprintf("%s: longest way from the store to the receipt's answer in %s", phase, stream), in.way, "s")
	}
}

// reportWhole tells the p99 over all of phases together, where judgeTimes compares each minute's: of the
// publishes, of the receipts for their copies, and of those for old copies since from.
func (r *plainRun) reportWhole(question, label string, from time.Time, phases ...string) {
	var publishes, receipts, old []float64
	for _, phase := range phases {
		for _, e := range r.ledger.snapshot(phase) {
			publishes = append(publishes, between(e.due, e.acked))
			if !e.receipt.IsZero() {
				receipts = append(receipts, between(e.receipt, e.confirmed))
			}
		}
	}
	r.rowsMu.Lock()
	for _, l := range r.late {
		if !l.sent.Before(from) {
			old = append(old, between(l.sent, l.answered))
		}
	}
	r.rowsMu.Unlock()
	for _, each := range []struct {
		what  string
		times []float64
	}{{"answers to a publish", publishes}, {"answers to a receipt for a new copy", receipts}, {"answers to a receipt for an old copy", old}} {
		r.report(question, fmt.Sprintf("%s: p99 of %d %s", label, len(each.times), each.what), measure(each.times, 0, nil).P99Seconds, "s")
	}
}

func (r *plainRun) judgeOthers(question, phase string, from, until time.Time) {
	r.rowsMu.Lock()
	defer r.rowsMu.Unlock()
	for _, kind := range []string{"message", "state"} {
		var times []plainTime
		for _, w := range r.writes {
			if w.kind == kind && !w.due.Before(from) && !w.due.After(until) {
				times = append(times, plainTime{w.due, between(w.due, w.answered)})
			}
		}
		worst, longest, count := byMinute(times, from, until)
		what := fmt.Sprintf("%s: worst minute's p99 of %d %s writes beside the copies", phase, count, kind)
		if question == "positions" && kind == "message" {
			r.atMost(question, what, worst, 1, "s")
		} else {
			r.report(question, what, worst, "s")
		}
		r.report(question, fmt.Sprintf("%s: longest of the %s writes", phase, kind), longest, "s")
	}
}

func (r *plainRun) reportListings(question, phase string, from, until time.Time) {
	r.rowsMu.Lock()
	defer r.rowsMu.Unlock()
	for _, stream := range r.config.mail.names() {
		longest, count, subjects := 0.0, 0, 0
		for _, l := range r.listings {
			if l.stream == stream && !l.asked.Before(from) && l.asked.Before(until) {
				longest, count, subjects = max(longest, between(l.asked, l.answered)), count+1, max(subjects, l.subjects)
			}
		}
		if count != 0 {
			r.report(question, fmt.Sprintf("%s: longest of %d listings of every subject%s, at most %d of them", phase, count, r.config.mail.tell(" in ", stream), subjects), longest, "s")
		}
	}
}

// reportLate tells how long the receipts for old copies took, and the longest wait of a publish that
// one of them ran beside.
func (r *plainRun) reportLate(question, phase string, from, until time.Time) {
	r.rowsMu.Lock()
	late := slices.DeleteFunc(slices.Clone(r.late), func(l plainLate) bool { return l.sent.Before(from) || l.sent.After(until) })
	r.rowsMu.Unlock()
	if len(late) == 0 {
		return
	}
	times := make([]plainTime, len(late))
	for i, l := range late {
		times[i] = plainTime{l.sent, between(l.sent, l.answered)}
	}
	beside := 0.0
	for _, e := range r.ledger.snapshot(phase) {
		i, _ := slices.BinarySearchFunc(late, e.due, func(l plainLate, due time.Time) int { return l.answered.Compare(due) })
		if i < len(late) && late[i].sent.Before(e.acked) {
			beside = max(beside, between(e.due, e.acked))
		}
	}
	worst, longest, count := byMinute(times, from, until)
	r.report(question, fmt.Sprintf("%s: worst minute's p99 of %d receipts for old copies", phase, count), worst, "s")
	r.report(question, phase+": longest receipt for an old copy", longest, "s")
	r.report(question, phase+": longest answer to a publish beside a receipt for an old copy", beside, "s")
	if r.config.mail == 1 {
		return
	}
	for _, stream := range r.config.mail.names() {
		longest, count := 0.0, 0
		for i, l := range late {
			if r.config.mail.of(l.sid) == stream {
				longest, count = max(longest, times[i].took), count+1
			}
		}
		r.report(question, fmt.Sprintf("%s: longest of %d receipts for old copies in %s", phase, count, stream), longest, "s")
	}
}

// judgeServers compares each server's resident memory with share of a production server's limit,
// and the leader's processors, over span, with 70% of its 5.
func (r *plainRun) judgeServers(question, phase string, from, until time.Time, share float64, span time.Duration) {
	samples := r.samplesOf(from, until)
	var resident float64
	for _, s := range samples {
		for _, bytes := range s.resident {
			resident = max(resident, float64(bytes))
		}
	}
	elsewhere := 0
	for _, s := range samples {
		if s.leader != plainMember(0) {
			elsewhere++
		}
	}
	r.report(question, phase+": seconds in which "+r.config.mail.or("the", "a")+" mailbox stream did not name n1 as its leader", float64(elsewhere), "s")
	r.atMost(question, phase+": largest resident memory of a server", resident/(1<<30), share*plainServerMemory/(1<<30), "GiB")
	for i := range 3 {
		mean, worst := processors(samples, i, span)
		what := fmt.Sprintf("%s: processors of %s, worst %s", phase, plainMember(i), span)
		switch {
		case i == 0 && (question == "1" || question == "D2"):
			r.atMost(question, what+", the leader", worst, 0.7*plainServerProcs, "CPUs")
		case question == "positions":
			r.atMost(question, what, worst, 0.7*plainServerProcs, "CPUs")
		default:
			r.report(question, what, worst, "CPUs")
		}
		r.report(question, fmt.Sprintf("%s: processors of %s, mean", phase, plainMember(i)), mean, "CPUs")
	}
}

// processors is the mean of server i's processors over samples and over the worst span of them.
func processors(samples []plainSample, i int, span time.Duration) (mean, worst float64) {
	samples = slices.DeleteFunc(slices.Clone(samples), func(s plainSample) bool { return s.cpu[i] == 0 })
	if len(samples) < 2 {
		return 0, 0
	}
	rate := func(a, b plainSample) float64 { return (b.cpu[i] - a.cpu[i]) / b.at.Sub(a.at).Seconds() }
	first, last := samples[0], samples[len(samples)-1]
	mean = rate(first, last)
	if last.at.Sub(first.at) <= span {
		return mean, mean
	}
	from := 0
	for to := range samples {
		for from+1 < to && samples[to].at.Sub(samples[from+1].at) >= span {
			from++
		}
		if samples[to].at.Sub(samples[from].at) >= span {
			worst = max(worst, rate(samples[from], samples[to]))
		}
	}
	return mean, worst
}

// reportDisks tells, for each server's disk, the writes and the flushes of a second, and how many of
// them one write to the streams makes: a copy, a delete, a stored message or a key-value write.
func (r *plainRun) reportDisks(question, phase string, from, until time.Time) {
	samples := r.samplesOf(from, until)
	if len(samples) < 2 {
		return
	}
	first, last := samples[0], samples[len(samples)-1]
	seconds := last.at.Sub(first.at).Seconds()
	made := 0.0
	in := func(t time.Time) {
		if !t.IsZero() && !t.Before(first.at) && !t.After(last.at) {
			made++
		}
	}
	for _, e := range r.ledger.snapshot(phase) {
		in(e.acked)
		in(e.confirmed)
	}
	r.rowsMu.Lock()
	for _, w := range r.writes {
		in(w.answered)
	}
	r.rowsMu.Unlock()
	r.report(question, phase+": writes to the streams", made/seconds, "a second")
	for i := range 3 {
		writes, flushes := float64(last.disk[i].Writes-first.disk[i].Writes), float64(last.disk[i].Flushes-first.disk[i].Flushes)
		r.report(question, fmt.Sprintf("%s: writes of the disk of %s", phase, plainMember(i)), writes/seconds, "a second")
		r.report(question, fmt.Sprintf("%s: writes of the disk of %s for each write to the streams", phase, plainMember(i)), writes/max(made, 1), "writes")
		r.report(question, fmt.Sprintf("%s: flushes of the disk of %s", phase, plainMember(i)), flushes/seconds, "a second")
		r.report(question, fmt.Sprintf("%s: flushes of the disk of %s for each write to the streams", phase, plainMember(i)), flushes/max(made, 1), "flushes")
	}
}

// judgeFiles compares the largest size of the mailbox stream's files in the last third of the
// window with the largest in the middle third, and with what a server may take in production.
func (r *plainRun) judgeFiles(question, phase string, from, until time.Time) {
	third := until.Sub(from) / 3
	var middle, last, largest [3]float64
	samples := r.samplesOf(from, until)
	for _, s := range samples {
		for i, bytes := range s.files {
			size := float64(bytes)
			largest[i] = max(largest[i], size)
			if s.at.After(from.Add(2 * third)) {
				last[i] = max(last[i], size)
			} else if s.at.After(from.Add(third)) {
				middle[i] = max(middle[i], size)
			}
		}
	}
	for i := range 3 {
		if middle[i] == 0 {
			continue
		}
		growth := fmt.Sprintf("%s: largest files of %s in the last third against the middle third", phase, plainMember(i))
		if r.config.small {
			r.report(question, growth, last[i]/middle[i], "times")
		} else {
			r.atMost(question, growth, last[i]/middle[i], 1.05, "times")
		}
		r.atMost(question, fmt.Sprintf("%s: largest files of %s", phase, plainMember(i)), largest[i]/1e9, 100, "GB")
	}
	if len(samples) != 0 {
		end := samples[len(samples)-1]
		r.report(question, phase+": bytes of the unread copies at the end", float64(end.bytes)/1e9, "GB")
		r.report(question, phase+": deleted copies between the first and the last", float64(end.deleted), "copies")
	}
}

// judgePlaces compares what the stream holds with what the program knows where receipts write a place:
// of a present session's copies, those below its last purge are gone and all others are there, and each
// was read.
func (r *plainRun) judgePlaces(question, label string) {
	held := r.holding(label)
	ids := make(map[string]uint64, len(held))
	away := 0
	for at, id := range held {
		if kind := plainKind(id); kind == 'u' || kind == 'o' {
			away++
		} else {
			ids[id] = at.seq
		}
	}
	r.rowsMu.Lock()
	cut := maps.Clone(r.cut)
	r.rowsMu.Unlock()
	lost, kept, unread := 0, 0, 0
	judge := func(id, sid string, seq uint64) {
		_, there := ids[id]
		delete(ids, id)
		switch gone := seq < cut[sid]; {
		case !there && !gone:
			lost++
			if lost <= 20 {
				r.event("%s: lost %s of %s at %d, its last purge ended below %d", label, id, sid, seq, cut[sid])
			}
		case there && gone:
			kept++
			if kept <= 20 {
				r.event("%s: %s of %s at %d is still there after a purge below %d", label, id, sid, seq, cut[sid])
			}
		}
	}
	for n, seq := range r.hour {
		judge(r.hourID(n), presentSession(n%r.config.present), seq)
	}
	for _, e := range r.ledger.snapshot("") {
		if e.seq == 0 {
			delete(ids, e.id)
			continue
		}
		judge(e.id, e.sid, e.seq)
		if e.confirmed.IsZero() && !e.left {
			unread++
		}
	}
	r.atMost(question, label+": copies lost, gone though no purge reached them", float64(lost), 0, "copies")
	r.atMost(question, label+": copies still there after the purge that was to end them", float64(kept), 0, "copies")
	r.atMost(question, label+": copies that no session read and confirmed", float64(unread), 0, "copies")
	r.atMost(question, label+": unread copies missing of the sessions that are away", math.Abs(float64(r.config.unread+plainOldSessions-away)), 0, "copies")
	r.atMost(question, label+": deleted copies of the ageing that are there", float64(len(ids)), 0, "copies")
	r.judgeEachServer(question, label)
}

// blockCopies is about how many copies one of the store's blocks of 8 MB holds.
const blockCopies = 8 << 20 / 1900

// judgeClears compares each minute's p99 of the purges over a branch with a second, and reports the
// lists before them and how many blocks lie between the first and the last copy of a branch.
func (r *plainRun) judgeClears(question, phase string, from, until time.Time) {
	r.rowsMu.Lock()
	clears := slices.DeleteFunc(slices.Clone(r.clears), func(c plainCleared) bool { return c.due.Before(from) || c.due.After(until) })
	r.rowsMu.Unlock()
	if len(clears) == 0 {
		return
	}
	var purges, lists []plainTime
	listed, blocked := 0, 0
	var ended, blocks float64
	for _, c := range clears {
		took := c.took.Seconds()
		if c.answered.IsZero() {
			took = math.Inf(1)
		}
		purges, lists = append(purges, plainTime{c.due, took}), append(lists, plainTime{c.due, c.listTook.Seconds()})
		if c.unfinished {
			blocked = max(blocked, c.listed)
			continue
		}
		listed = max(listed, c.listed)
		ended += float64(c.ended)
		blocks += float64(c.last-c.first)/blockCopies + 1
	}
	worst, longest, count := byMinute(purges, from, until)
	r.atMost(question, fmt.Sprintf("%s: worst minute's p99 of %d purges over a branch", phase, count), worst, 1, "s")
	r.report(question, phase+": longest purge over a branch", longest, "s")
	worst, longest, _ = byMinute(lists, from, until)
	r.report(question, phase+": worst minute's p99 of the lists before a purge", worst, "s")
	r.report(question, phase+": longest list before a purge, in time", longest, "s")
	r.report(question, phase+": most copies in the list of a session before its purge", float64(listed), "copies")
	r.report(question, phase+": most copies in the list of a session with an unfinished copy", float64(blocked), "copies")
	r.report(question, phase+": copies that a purge ended, mean", ended/float64(len(clears)), "copies")
	r.report(question, phase+": blocks between the first and the last copy of a branch, mean, by blocks of 8 MB", blocks/float64(len(clears)), "blocks")
}

// judgeHolding compares what the mailbox holds with what the program knows. A copy that a session was to
// read is gone, and its own receipt removed it: a receipt that was sent once found the copy there. A
// copy of a session that is away is there, unless a receipt for it was answered.
func (r *plainRun) judgeHolding(question, label string) {
	held := r.holding(label)
	ids := make(map[string]plainAt, len(held))
	r.rowsMu.Lock()
	ended := maps.Clone(r.ended)
	r.rowsMu.Unlock()
	// missing begins as every copy of a session that is away that has to be there.
	type tally struct{ lost, kept, missing int }
	streams := map[string]*tally{}
	for _, stream := range r.config.mail.names() {
		streams[stream] = &tally{}
	}
	for n := range r.config.unread {
		if !ended[n] {
			streams[r.config.mail.of(r.config.awaySession(n))].missing++
		}
	}
	for i := range plainOldSessions {
		streams[r.config.mail.of(oldSession(i))].missing++
	}
	undone := 0
	for at, id := range held {
		switch {
		case plainKind(id) == 'u' && ended[r.config.unreadIndex(id)]:
			undone++
			streams[at.stream].kept++
		case plainKind(id) == 'u' || plainKind(id) == 'o':
			streams[at.stream].missing--
		default:
			ids[id] = at
		}
	}
	missing := 0.0
	for _, in := range streams {
		missing += math.Abs(float64(in.missing))
	}
	lost, kept, repeated, late, unanswered, waiting, nothing := 0, undone, 0, 0, 0, 0, 0
	r.rowsMu.Lock()
	olds := slices.Clone(r.late)
	r.rowsMu.Unlock()
	for _, l := range olds {
		if l.tries == 1 && l.ended == 0 && !l.answered.IsZero() && !l.position {
			nothing++
			r.event("%s: the only receipt for the old copy at %s removed none", label, r.config.mail.at(l.sid, l.seq))
		}
	}
	for _, e := range r.ledger.snapshot("") {
		at, there := ids[e.id]
		if e.receiptTries == 1 && e.ended == 0 && !e.position {
			nothing++
			if nothing <= 20 {
				r.event("%s: the only receipt for %s of %s at %s removed none", label, e.id, e.sid, r.config.mail.at(e.sid, e.seq))
			}
		}
		switch {
		case e.acked.IsZero() && !there && e.reads == 0:
			unanswered++
		case !there && !e.swept && (e.receipt.IsZero() || e.position):
			lost++
			streams[r.config.mail.of(e.sid)].lost++
			if lost <= 20 {
				r.event("%s: lost %s of %s at %s, stored %s, signal %s, read %d times", label, e.id, e.sid, r.config.mail.at(e.sid, e.seq), e.acked.UTC().Format(time.RFC3339Nano), e.signal, e.reads)
			}
		case there && (e.swept || !e.confirmed.IsZero() && !e.position):
			// A receipt can be answered while the stream is listed, so the leader has the last word.
			ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
			_, _, err := plainGetAt(ctx, r.conns[0], r.config.mail, e.sid, at.seq)
			cancel()
			if errors.Is(err, errPlainNoCopy) {
				late++
				break
			}
			if at.seq > e.readSeq && e.publishTries > 1 {
				repeated++
				break
			}
			kept++
			streams[at.stream].kept++
			if kept <= 20 {
				r.event("%s: %s at %s is still there after the answer on its receipt; the leader's own answer: %v", label, e.id, r.config.mail.at(e.sid, at.seq), err)
			}
		case there && !e.position && !e.left:
			waiting++
			if waiting <= 20 {
				r.event("%s: %s of %s at %s is there and unread, stored %s, signal %s", label, e.id, e.sid, r.config.mail.at(e.sid, e.seq), e.acked.UTC().Format(time.RFC3339Nano), e.signal)
			}
		}
		delete(ids, e.id)
	}
	r.atMost(question, label+": copies lost, gone with no receipt of their own", float64(lost), 0, "copies")
	r.atMost(question, label+": copies still there after the answer on their receipt", float64(kept), 0, "copies")
	r.report(question, label+": copies that the server listed still had, and the leader no longer when it was asked again", float64(late), "copies")
	r.report(question, label+": copies stored a second time after their receipt, since the publish had no answer in time and was sent again", float64(repeated), "copies")
	r.atMost(question, label+": unread copies missing of the sessions that are away", missing, 0, "copies")
	r.atMost(question, label+": deleted copies of the ageing that are there", float64(len(ids)), 0, "copies")
	r.atMost(question, label+": copies lost between a read and their receipt, which removed none", float64(nothing), 0, "copies")
	r.atMost(question, label+": copies that no session read, still there after the time for it", float64(waiting), 0, "copies")
	r.report(question, label+": publishes that never had an answer and stored nothing", float64(unanswered), "copies")
	if r.config.mail > 1 {
		for _, stream := range r.config.mail.names() {
			in := streams[stream]
			r.report(question, label+": copies lost in "+stream, float64(in.lost), "copies")
			r.report(question, label+": copies still there after their receipt in "+stream, float64(in.kept), "copies")
			r.report(question, label+": unread copies missing in "+stream, math.Abs(float64(in.missing)), "copies")
		}
	}
	r.judgeEachServer(question, label)
}

// judgeEachServer compares what each server itself says that it holds of each mailbox stream. The listing
// reads one of the three, which the servers choose, so a copy that another one lost shows only here.
func (r *plainRun) judgeEachServer(question, label string) {
	r.t.Helper()
	for _, stream := range r.config.mail.names() {
		r.judgeEachServerOf(question, label+r.config.mail.tell(" ", stream), stream, "mailbox stream")
	}
}

func (r *plainRun) judgeEachServerOf(question, label, name, called string) {
	r.t.Helper()
	type holding struct{ Messages, First, Last uint64 }
	read := func(i int) (holding, error) {
		response, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/jsz?accounts=true&streams=true", r.cluster.monitor[i]))
		if err != nil {
			return holding{}, err
		}
		defer func() { _ = response.Body.Close() }()
		var info natsserver.JSInfo
		if err := json.NewDecoder(response.Body).Decode(&info); err != nil {
			return holding{}, err
		}
		for _, account := range info.AccountDetails {
			for _, stream := range account.Streams {
				if stream.Name == name {
					return holding{stream.State.Msgs, stream.State.FirstSeq, stream.State.LastSeq}, nil
				}
			}
		}
		return holding{}, fmt.Errorf("%s names no stream %s", plainMember(i), name)
	}
	var held [3]holding
	var errs [3]error
	differ := 0
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
		differ = 0
		for i := range held {
			held[i], errs[i] = read(i)
			if errs[i] != nil || held[i] != held[0] {
				differ++
			}
		}
		if differ == 0 || time.Now().After(deadline) {
			break
		}
	}
	r.event("%s: n1, n2 and n3 say that they hold %+v (%v)", label, held, errors.Join(errs[:]...))
	r.atMost(question, label+": servers whose own count of the "+called+" is not that of n1 a minute after the load", float64(differ), 0, "servers")
}

func (r *plainRun) writeMachine() {
	r.t.Helper()
	machine := map[string]any{"disks": r.disks, "server_go_memory_limit": plainServerGoLimit, "server_gomaxprocs": plainServerProcs, "cpus": runtime.NumCPU(), "config": fmt.Sprintf("%+v", r.config)}
	if info, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for line := range strings.Lines(string(info)) {
			if name, model, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(name) == "model name" {
				machine["cpu"] = strings.TrimSpace(model)
				break
			}
		}
	}
	var system syscall.Utsname
	if syscall.Uname(&system) == nil {
		release := make([]byte, 0, len(system.Release))
		for _, c := range system.Release {
			if c != 0 {
				release = append(release, byte(c))
			}
		}
		machine["kernel"] = string(release)
	}
	body := must(json.MarshalIndent(machine, "", "  "))
	fmt.Printf("PLAIN_MACHINE %s\n", encodePlain(machine))
	if err := os.WriteFile(r.artifact("machine.json"), body, 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// writeHolding writes what the stream that info describes holds.
func (r *plainRun) writeHolding(label string, info *jetstream.StreamInfo, held map[plainAt]string) error {
	stream := info.Config.Name
	label += r.config.mail.tell("-", stream)
	if err := os.WriteFile(r.artifact("stream-"+label+".json"), must(json.MarshalIndent(info, "", "  ")), 0o644); err != nil {
		return err
	}
	sequences := make([]uint64, 0, info.State.Msgs)
	for at := range held {
		if at.stream == stream {
			sequences = append(sequences, at.seq)
		}
	}
	slices.Sort(sequences)
	return r.writeRows("sequences-"+label+".tsv", "seq\tid", func(row func(string, ...any)) {
		for _, seq := range sequences {
			row("%d\t%s", seq, held[plainAt{stream, seq}])
		}
	})
}

func (r *plainRun) writeRows(name, header string, rows func(row func(string, ...any))) error {
	file, err := os.Create(r.artifact(name))
	if err != nil {
		return err
	}
	out := bufio.NewWriterSize(file, 1<<20)
	_, _ = fmt.Fprintln(out, header)
	rows(func(format string, args ...any) { _, _ = fmt.Fprintf(out, format+"\n", args...) })
	if err := out.Flush(); err != nil {
		return err
	}
	return file.Close()
}

// writeAll writes every row of the run and the report beside them. Times are nanoseconds of one
// clock; an answer that never came is empty. Where the copies lie in several streams, the last column of
// a row that has a sequence or a listing names the stream.
func (r *plainRun) writeAll() {
	at := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return fmt.Sprint(t.UnixNano())
	}
	keep := func(err error) {
		if err != nil {
			r.t.Errorf("write the rows: %v", err)
		}
	}
	if r.config.stored {
		keep(r.writePositions())
	}
	in := r.config.mail.tell
	keep(r.writeRows("copies.tsv", "id\tsession\tphase\tseq\tdue\tpublish_answered\tpublish_tries\tsignal\tstored\tread_answered\tread_replica\treads\treceipt_sent\treceipt_answered\treceipt_replica\treceipt_tries\treceipt_unanswered\tpurged\tdelete_ns\tposition\tswept\tread_seq"+in("\t", "stream"), func(row func(string, ...any)) {
		for _, e := range r.ledger.snapshot("") {
			took, seq := "", ""
			if !e.confirmed.IsZero() {
				took = fmt.Sprint(int64(e.deleteTook))
			}
			if e.seq != 0 {
				seq = fmt.Sprint(e.seq)
			}
			row("%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%d\t%d\t%d\t%s\t%t\t%t\t%d%s", e.id, e.sid, e.phase, seq, at(e.due), at(e.acked), e.publishTries, e.signal, at(e.stored), at(e.read), e.readReplica, e.reads, at(e.receipt), at(e.confirmed), e.receiptReplica, e.receiptTries, e.receiptTimeouts, e.ended, took, e.position, e.swept, e.readSeq, in("\t", r.config.mail.of(e.sid)))
		}
	}))
	r.rowsMu.Lock()
	defer r.rowsMu.Unlock()
	keep(r.writeRows("writes.tsv", "kind\tdue\tanswered", func(row func(string, ...any)) {
		for _, w := range r.writes {
			row("%s\t%s\t%s", w.kind, at(w.due), at(w.answered))
		}
	}))
	keep(r.writeRows("waits.tsv", "phase\tsession\tfirst_asked\tanswered\tunanswered\tcopies", func(row func(string, ...any)) {
		for _, w := range r.waits {
			row("%s\t%s\t%s\t%s\t%d\t%d", w.phase, w.sid, at(w.first), at(w.answered), w.timeouts, w.copies)
		}
	}))
	keep(r.writeRows("quiet-reads.tsv", "asked\tseconds", func(row func(string, ...any)) {
		for _, q := range r.quiet {
			row("%s\t%.6f", at(q.due), q.took)
		}
	}))
	keep(r.writeRows("listings.tsv", "asked\tanswered\tsubjects"+in("\t", "stream"), func(row func(string, ...any)) {
		for _, l := range r.listings {
			row("%s\t%s\t%d%s", at(l.asked), at(l.answered), l.subjects, in("\t", l.stream))
		}
	}))
	keep(r.writeRows("late-receipts.tsv", "seq\tsent\tanswered\ttries\tpurged\tposition"+in("\t", "stream"), func(row func(string, ...any)) {
		for _, l := range r.late {
			row("%d\t%s\t%s\t%d\t%d\t%t%s", l.seq, at(l.sent), at(l.answered), l.tries, l.ended, l.position, in("\t", r.config.mail.of(l.sid)))
		}
	}))
	keep(r.writeRows("clears.tsv", "session\tdue\tanswered\ttries\tbefore\tunfinished\tlisted\tpurged\tlist_ns\tpurge_ns", func(row func(string, ...any)) {
		for _, c := range r.clears {
			row("%s\t%s\t%s\t%d\t%d\t%t\t%d\t%d\t%d\t%d", c.sid, at(c.due), at(c.answered), c.tries, c.before, c.unfinished, c.listed, c.ended, int64(c.listTook), int64(c.took))
		}
	}))
	keep(r.writeRows("returns.tsv", "phase\tsession\tconnected\tcaught_up", func(row func(string, ...any)) {
		for _, b := range r.back {
			row("%s\t%s\t%s\t%s", b.phase, b.sid, at(b.connected), at(b.caught))
		}
	}))
	r.samplesMu.Lock()
	defer r.samplesMu.Unlock()
	keep(r.writeRows("servers.tsv", "at\tphase\tserver\tcpu_seconds\tresident_bytes\tstream_file_bytes\tleader\tstream_messages\tstream_bytes\tstream_deleted\tdisk_writes\tdisk_bytes\tdisk_flushes\tdriver_cpu_seconds\tdriver_resident_bytes\treplica_cpu_seconds", func(row func(string, ...any)) {
		for _, s := range r.samples {
			for i := range 3 {
				row("%s\t%s\t%s\t%.2f\t%d\t%d\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%.2f\t%d\t%.2f", at(s.at), s.phase, plainMember(i), s.cpu[i], s.resident[i], s.files[i], s.leader, s.messages, s.bytes, s.deleted, s.disk[i].Writes, s.disk[i].Bytes, s.disk[i].Flushes, s.driver, s.memory, s.replicas)
			}
		}
	}))
	if r.config.mail > 1 {
		keep(r.writeRows("streams.tsv", "at\tphase\tstream\tleader\tmessages\tbytes\tdeleted\tn1_file_bytes\tn2_file_bytes\tn3_file_bytes", func(row func(string, ...any)) {
			for _, s := range r.samples {
				for i, each := range s.streams {
					row("%s\t%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d", at(s.at), s.phase, r.config.mail.name(i), each.leader, each.messages, each.bytes, each.deleted, each.files[0], each.files[1], each.files[2])
				}
			}
		}))
	}
	report := map[string]any{"checks": r.checks, "events": r.events, "asks_unanswered": r.timeouts.Load(), "ask_errors": r.askErrors.Load(), "busy_answers": r.busy.Load(), "error_answers": r.refused.Load(), "copies_read_unknown_to_the_program": r.ledger.unknown, "listed_and_gone_when_read": r.unfound.Load()}
	keep(os.WriteFile(r.artifact("plain-report.json"), must(json.MarshalIndent(report, "", "  ")), 0o644))
}
