//go:build catchupload

package loadrun

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// fullSlowWait is how long after the log's answer to a message's sender its last copy may be stored.
	fullSlowWait = 2.0
	// fullLevel is how many entries of a stream's log a follower lacks at most when it counts as level: a tenth of a
	// second of the steady load, some of which is always on its way.
	fullLevel     = 24
	fullRaftEvery = 500 * time.Millisecond
)

// fullLogs are the streams that the load writes to one entry at a time. Behind on any of them a follower is late with
// what it stores next, whichever stream the part looks at.
var fullLogs = []string{plainMail, plainMessages, fullFanout, plainPosition}

// fullWave has writes that come within a time go together at its end.
type fullWave struct {
	mu   sync.Mutex
	next chan struct{}
}

func (w *fullWave) wait(every time.Duration) {
	if every == 0 {
		return
	}
	w.mu.Lock()
	if w.next == nil {
		next := make(chan struct{})
		w.next = next
		time.AfterFunc(every, func() {
			w.mu.Lock()
			w.next = nil
			w.mu.Unlock()
			close(next)
		})
	}
	next := w.next
	w.mu.Unlock()
	<-next
}

// changeServers has the servers start from the next restart on with their processors, and those of the configuration with a
// slow disk.
func (r *fullRun) changeServers() {
	r.cluster.further = map[int][]string{}
	for server := range 3 {
		further := []string{"GOMAXPROCS=" + strconv.Itoa(r.c.ServerProcs)}
		if slices.Contains(r.c.Slowed, server) {
			further = append(further, "PLAIN_SERVER_BINARY="+*fullSlower, fmt.Sprintf("TESTER_SYNC_FLOOR_US=%d", r.c.Floor.Microseconds()))
			if r.c.ReadFloor != 0 {
				further = append(further, fmt.Sprintf("TESTER_READ_US_PER_MIB=%d", r.c.ReadFloor.Microseconds()))
			}
			if r.c.DiskOnly {
				further = append(further, "TESTER_READ_DISK_ONLY=1")
			}
		}
		r.cluster.further[server] = further
	}
}

// partSlow is the busiest two minutes and the three after them on servers of which some have a slow disk. A follower
// syncs each entry of a stream's log by itself, so it is the number of entries that its disk has to bear. Once all is
// stored one session gets many copies at once, which go one after the other.
func (r *fullRun) partSlow() {
	r.t.Helper()
	phase := r.label + " slow"
	began := time.Now()
	r.outOfMemory(phase, false)
	r.event("%s: servers with a slow disk: %v, each synced write at least %s; a group of writes leaves %s to %s after the last one, the key-value writes every %s", phase, r.c.Slowed, r.c.Floor, r.c.GateLeast, r.c.GateMost, r.c.StateEvery)
	defer r.leadLog()()
	stopLooking := r.watchRaft(fullLogs...)
	defer stopLooking()
	time.Sleep(r.c.Passes)
	r.reportEntries(phase, "before")
	from, busyUntil := r.offered(r.ctx, phase+", the busiest minutes", r.c.Busy, r.c.BusyCopies, r.c.BusyMessages)
	r.reportEntries(phase, "after")
	_, until := r.offered(r.ctx, phase+", after them", r.c.After, r.c.Copies, r.c.Messages)
	if !r.written(5 * time.Minute) {
		r.atMost(r.question(fullSlow), phase+": the writer came to the end of the log", 0, -1, "")
	}
	finish := r.beside(phase + ", one long chain")
	time.Sleep(10 * time.Second)
	chain := r.burst("waiting", fullBacklog, 0)
	time.Sleep(30 * time.Second)
	finish()
	ledger := r.settled(fullSlow, phase, false)
	stopLooking()
	seen := r.see(began)
	r.judgeSlow(phase, seen, from, busyUntil, until)
	r.judgeChain(phase, ledger, chain)
	r.judgeFaults(fullSlow, phase, ledger)
	r.judgeAlerts(fullSlow, phase, began)
	r.reportWrites(fullSlow, phase, seen, from, until)
	r.reportReceipts(fullSlow, phase, seen, from, until)
	r.reportLogged(phase, seen, from, busyUntil)
	r.reportLed(phase, r.logLooks()[plainMessages], from, until)
}

// leadLog has n1 lead the log of messages as well as the mailbox, so that the slow servers follow in both.
func (r *fullRun) leadLog() (back func()) {
	r.t.Helper()
	given := r.config.leaders
	r.config.leaders = maps.Clone(given)
	r.config.leaders[plainMessages] = plainMember(0)
	r.place()
	return func() { r.config.leaders = given }
}

// reportEntries reports the last entry of the log of messages that each server has, by its own word.
func (r *fullRun) reportEntries(phase, when string) {
	r.t.Helper()
	entries, err := r.ownEntries(plainMessages)
	if err != nil {
		r.event("%s: the last entries %s the busiest minutes: %v", phase, when, err)
	}
	for _, server := range slices.Sorted(maps.Keys(entries)) {
		r.report(r.question(fullSlow), fmt.Sprintf("%s: last entry (pindex) of the log of %s on %s right %s the busiest minutes", phase, plainMessages, server, when), float64(entries[server]), "")
	}
}

// reportLogged reports how long the senders waited for the log. A message counts where it was sent in the time, however
// late its answer came.
func (r *fullRun) reportLogged(phase string, seen *fullSeen, from, until time.Time) {
	var waits []float64
	for _, each := range seen.publishes {
		if each.kind != "state" && !each.sent.Before(from) && !each.sent.After(until) {
			waits = append(waits, between(each.sent, each.answered))
		}
	}
	r.reportTimes(fullSlow, phase+": a message's wait for the log's answer in the busiest minutes", waits)
}

// reportLed says how often another server than n1 was seen to lead the log of messages, and when.
func (r *fullRun) reportLed(phase string, looks []fullLogLook, from, until time.Time) {
	var others []time.Time
	all := 0
	for _, look := range looks {
		if look.at.Before(from) || look.at.After(until) {
			continue
		}
		all++
		if _, follows := look.behind[plainMember(0)]; follows {
			others = append(others, look.at)
		}
	}
	r.report(r.question(fullSlow), fmt.Sprintf("%s: looks at the log of %s, of %d, at which %s did not lead it", phase, plainMessages, all, plainMember(0)), float64(len(others)), "looks")
	if len(others) != 0 {
		r.event("%s: %s did not lead the log of %s from %s to %s", phase, plainMember(0), plainMessages, others[0].UTC().Format("15:04:05.0"), others[len(others)-1].UTC().Format("15:04:05.0"))
	}
}

// fullLog is the Raft group that keeps a stream's log, and the account that it belongs to.
type fullLog struct{ account, group string }

// fullLogLook is what the leader of a stream's log said at one time: its last entry, and how many each server lacks.
type fullLogLook struct {
	at     time.Time
	entry  uint64
	behind map[string]uint64
}

func (r *fullRun) judgeSlow(phase string, seen *fullSeen, from, busyUntil, until time.Time) {
	r.t.Helper()
	question := r.question(fullSlow)
	var waits []plainTime
	longest := 0.0
	stored := map[int]int{}
	for _, each := range slices.Concat(seen.appends, seen.found) {
		if minute := int(math.Floor(each.answered.Sub(from).Minutes())); !each.answered.Before(from) {
			stored[minute]++
		}
		if each.session == fullBusySession || each.queued.Before(from) || each.queued.After(until) {
			continue
		}
		took := between(each.queued, each.answered)
		waits, longest = append(waits, plainTime{each.queued, took}), max(longest, took)
	}
	if len(waits) == 0 {
		longest = math.Inf(1)
	}
	r.judgeStored(fullSlow, phase, seen, from, until)
	comparing := r.comparing
	r.comparing = true
	what := "a copy's wait, from the message in the writer's hand until it is stored"
	r.eachMinute(fullSlow, phase, what, waits, from, until, fullSlowWait, "s")
	r.atMost(question, fmt.Sprintf("%s: %s: the longest of %d", phase, what, len(waits)), longest, fullSlowWait, "s")
	r.comparing = comparing

	looks := r.logLooks()
	for _, stream := range fullLogs {
		r.judgeLog(phase, stream, looks[stream], stored, from, busyUntil, until)
	}
	r.judgeLed(phase, plainMail, looks[plainMail], from, until)
	if r.c.GateMost != 0 {
		r.reportGates(fullSlow, phase, from, until)
	}
	r.judgeServers(fullSlow, phase, from, busyUntil)
}

// judgeServers has no result where a server was not as slow, or had not the processors, that the configuration gives it.
func (r *fullRun) judgeServers(part, phase string, from, until time.Time) {
	r.t.Helper()
	question := r.question(part)
	for server, port := range r.cluster.monitor {
		var said struct {
			Version string `json:"version"`
			Procs   int    `json:"gomaxprocs"`
		}
		if err := fullMonitored(port, "/varz", &said); err != nil || said.Procs != r.c.ServerProcs {
			r.lacks(true, "%s: %s was to use %d processors and says %d: %v", phase, plainMember(server), r.c.ServerProcs, said.Procs, err)
			continue
		}
		r.report(question, fmt.Sprintf("%s: processors that %s, version %s, uses at most", phase, plainMember(server), said.Version), float64(said.Procs), "CPUs")
	}
	for _, server := range r.c.Slowed {
		means, err := fullSlowSyncs(filepath.Join(r.cluster.logs, plainMember(server)+".log"), from, until)
		if err != nil || len(means) == 0 || means[0] < r.c.Floor.Seconds() {
			r.lacks(true, "%s: %s was to need %s for a synced write, and the means of each 500 of them are %v s: %v", phase, plainMember(server), r.c.Floor, means, err)
			continue
		}
		r.report(question, fmt.Sprintf("%s: a synced write of %s, median of %d means of 500", phase, plainMember(server), len(means)), means[(len(means)-1)/2]*1000, "ms")
	}
	if r.c.ReadFloor != 0 {
		r.judgeLoads(question, phase, from, until)
	}
}

// judgeLoads has no result where the servers loaded their blocks faster than the configuration says. A load that
// the page cache answers is quick in production too, so its wait is too strict, and the share of these loads says whether
// that matters.
func (r *fullRun) judgeLoads(question, phase string, from, until time.Time) {
	r.t.Helper()
	counted := false
	for _, server := range r.c.Slowed {
		said, counts, err := fullLoadsOf(filepath.Join(r.cluster.logs, plainMember(server)+".log"), from, until)
		if err != nil {
			r.t.Fatal(err)
		}
		counted = counted || counts
		name := fmt.Sprintf("%s: loads of blocks by %s", phase, plainMember(server))
		r.report(question, name, float64(said.loads), "loads")
		if said.loads == 0 {
			continue
		}
		cached := 100 * float64(said.loads-said.fromDisk) / float64(said.loads)
		r.report(question, name+" that the page cache answered", cached, "%")
		r.report(question, name+", mean without the wait", said.read/float64(said.loads)*1000, "ms")
		r.report(question, name+", mean with it", said.waited/float64(said.loads)*1000, "ms")
		if cached > 10 && !r.c.DiskOnly {
			r.event("%s: the page cache answered more than a tenth of the loads of %s: where a bound misses here, the part runs again with -full.read-disk-only before that is a fail", phase, plainMember(server))
		}
		slowed := said.bytes
		if r.c.DiskOnly {
			// The disk reads whole pages, so of each load up to one page can be more than the load itself.
			slowed = max(0, said.diskBytes-4096*said.fromDisk)
		}
		// The server cuts the mean of each second down to whole microseconds.
		least := r.c.ReadFloor.Seconds()*float64(slowed)/(1<<20) - 1e-6*float64(said.loads)
		if said.waited < least {
			r.lacks(true, "%s: %s was to need %s for each MiB of a block, and loaded %d bytes that had to wait in %.3f s", phase, plainMember(server), r.c.ReadFloor, slowed, said.waited)
		}
	}
	if !counted {
		r.lacks(true, "%s: no server says what it loaded, so nothing shows that the loads were slowed", phase)
	}
}

// judgeLed has no result where another server than n1 led stream for a time. A leader that is slow itself bundles the
// entries for its followers, so single writes hold there that do not under a fast one.
func (r *fullRun) judgeLed(phase, stream string, looks []fullLogLook, from, until time.Time) {
	r.t.Helper()
	// A slow leader sends its followers no more entries than it can sync itself, so it does not matter which one leads.
	if slices.Contains(r.c.Slowed, 0) {
		return
	}
	for _, look := range looks {
		if _, follows := look.behind[plainMember(0)]; follows && !look.at.Before(from) && !look.at.After(until) {
			r.noResult("%s: %s did not lead %s at %s", phase, plainMember(0), stream, look.at.UTC().Format("15:04:05"))
			return
		}
	}
}

func (r *fullRun) logLooks() map[string][]fullLogLook {
	r.t.Helper()
	looks := map[string][]fullLogLook{}
	if err := fullEachRow(r.rowsDir, "raft", func(_ string, row fullCells) {
		stream, at := row.text("stream"), row.time("at")
		all := looks[stream]
		if len(all) == 0 || !all[len(all)-1].at.Equal(at) {
			all = append(all, fullLogLook{at, row.number("entry"), map[string]uint64{}})
		}
		all[len(all)-1].behind[row.text("server")] = row.number("behind")
		looks[stream] = all
	}); err != nil {
		r.t.Fatal(err)
	}
	return looks
}

// fullLookAt is the last look up to a time, and says whether it is fresh enough to stand for that time.
func fullLookAt(looks []fullLogLook, when time.Time) (look fullLogLook, ok bool) {
	for _, each := range looks {
		if each.at.After(when) {
			break
		}
		look, ok = each, true
	}
	return look, ok && when.Sub(look.at) < 5*time.Second
}

// reportFollowers says how much of a time the slow servers spent in synced writes, all their streams together, and how far
// each server came to be behind with the mailbox.
func (r *fullRun) reportFollowers(part, phase string, from, until time.Time) {
	r.t.Helper()
	question := r.question(part)
	for _, server := range r.c.Slowed {
		means, err := fullSlowSyncs(filepath.Join(r.cluster.logs, plainMember(server)+".log"), from, until)
		if err != nil {
			r.t.Fatal(err)
		}
		busy := 0.0
		for _, mean := range means {
			busy += 500 * mean
		}
		r.report(question, fmt.Sprintf("%s: time that %s spent in synced writes, of each second", phase, plainMember(server)), busy/until.Sub(from).Seconds(), "s")
	}
	most := map[string]uint64{}
	for _, look := range r.logLooks()[plainMail] {
		for server, behind := range look.behind {
			if !look.at.Before(from) && !look.at.After(until) {
				most[server] = max(most[server], behind)
			}
		}
	}
	for _, server := range slices.Sorted(maps.Keys(most)) {
		r.report(question, fmt.Sprintf("%s: the most entries of the log of PLAIN_MAIL that %s lacked at one time", phase, server), float64(most[server]), "entries")
	}
}

// reportReceipts reports how long a session's receipt waits for its answer. Where that takes long the session asks and
// reads again, which is work for the server that leads the mailbox.
func (r *fullRun) reportReceipts(part, phase string, seen *fullSeen, from, until time.Time) {
	var took []float64
	for _, place := range seen.places {
		if !place.at.Before(from) && !place.at.After(until) {
			took = append(took, place.took)
		}
	}
	r.reportTimes(part, phase+": a receipt's wait for its answer", took)
}

func (r *fullRun) reportTimes(part, what string, times []float64) {
	if len(times) == 0 {
		r.noResult("%s: nobody measured one", what)
		return
	}
	each := slices.Sorted(slices.Values(times))
	for _, share := range []struct {
		name string
		of   float64
	}{{"median", 0.5}, {"p99", 0.99}, {"longest", 1}} {
		r.report(r.question(part), fmt.Sprintf("%s, %s of %d", what, share.name, len(each)), each[int(math.Ceil(float64(len(each))*share.of))-1], "s")
	}
}

// judgeLog reports the entries of a stream's log a second, and how far each server is behind its leader.
func (r *fullRun) judgeLog(phase, stream string, looks []fullLogLook, stored map[int]int, from, busyUntil, until time.Time) {
	r.t.Helper()
	question := r.question(fullSlow)
	end, known := fullLookAt(looks, busyUntil)
	if _, ok := fullLookAt(looks, from); !known || !ok {
		r.noResult("%s: nobody knows how far the servers are with the log of %s", phase, stream)
		return
	}
	for minute := 0; !from.Add(time.Duration(minute+1) * time.Minute).After(until.Add(time.Second)); minute++ {
		first, ok := fullLookAt(looks, from.Add(time.Duration(minute)*time.Minute))
		last, also := fullLookAt(looks, from.Add(time.Duration(minute+1)*time.Minute))
		if !ok || !also {
			continue
		}
		seconds := last.at.Sub(first.at).Seconds()
		line := fmt.Sprintf("the leader wrote %.0f entries a second", float64(last.entry-first.entry)/seconds)
		for _, server := range slices.Sorted(maps.Keys(last.behind)) {
			had, has := first.entry-first.behind[server], last.entry-last.behind[server]
			line += fmt.Sprintf(", %s stored %.0f and lacks %d", server, float64(has-had)/seconds, last.behind[server])
		}
		if stream == plainMail {
			line += fmt.Sprintf("; %.0f copies stored a second", float64(stored[minute])/60)
		}
		r.event("%s, minute %d, log of %s: %s", phase, minute, stream, line)
	}
	for _, server := range slices.Sorted(maps.Keys(end.behind)) {
		r.report(question, fmt.Sprintf("%s: entries of %s that %s lacks at the end of the busiest minutes", phase, stream, server), float64(end.behind[server]), "entries")
		level := math.Inf(1)
		for _, look := range looks {
			if behind, ok := look.behind[server]; ok && !look.at.Before(end.at) && behind <= fullLevel {
				level = max(0, look.at.Sub(busyUntil).Seconds())
				break
			}
		}
		r.report(question, fmt.Sprintf("%s: time from there until %s is level with the log of %s", phase, server, stream), level, "s")
	}
}

// reportGates reports the groups of each stream, and with two gates those of each: their sum does not show whether one of
// them has nearly all.
func (r *fullRun) reportGates(part, phase string, from, until time.Time) {
	r.t.Helper()
	question, seconds := r.question(part), until.Sub(from).Seconds()
	shut, writes, latest := map[string][]float64{}, map[string]uint64{}, map[string]int{}
	through := map[string][2]float64{}
	if err := fullEachRow(r.rowsDir, "gates", func(_ string, row fullCells) {
		if at := row.time("at"); at.Before(from) || at.After(until) {
			return
		}
		stream := row.text("stream")
		shut[stream] = append(shut[stream], float64(row.number("shut_ns"))/1e9)
		writes[stream] += row.number("writes")
		groups := through[stream]
		groups[row.number("gate")]++
		through[stream] = groups
		if row.text("latest") == "true" {
			latest[stream]++
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	for _, stream := range []string{plainMail, fullFanout} {
		times := slices.Sorted(slices.Values(shut[stream]))
		if len(times) == 0 {
			r.noResult("%s: no group of writes went to %s", phase, stream)
			continue
		}
		r.report(question, fmt.Sprintf("%s: groups of writes to %s", phase, stream), float64(len(times))/seconds, "a second")
		if r.c.Gates == 2 {
			for i, groups := range through[stream] {
				r.report(question, fmt.Sprintf("%s: groups through gate %d of %s", phase, i+1, stream), groups/seconds, "a second")
			}
		}
		r.report(question, fmt.Sprintf("%s: writes in a group to %s, mean", phase, stream), float64(writes[stream])/float64(len(times)), "writes")
		r.report(question, fmt.Sprintf("%s: how long the gate of %s stayed shut for the first that waited, p99", phase, stream), times[int(math.Ceil(float64(len(times))*.99))-1], "s")
		r.report(question, fmt.Sprintf("%s: how long the gate of %s stayed shut for the first that waited, longest", phase, stream), times[len(times)-1], "s")
		r.report(question, fmt.Sprintf("%s: groups to %s, of %d, that left with an answer missing since %s were over", phase, stream, len(times), r.c.GateMost), float64(latest[stream]), "groups")
	}
}

// judgeChain reports how long one session's copies took that all waited at once, each of which stands on the one before.
func (r *fullRun) judgeChain(phase string, ledger *fullLedger, chain fullBurst) {
	r.t.Helper()
	question := r.question(fullSlow)
	var first, last int64
	got := 0
	for _, copied := range ledger.got[fullBusySession] {
		if chain[copied.message] {
			if got == 0 {
				first = copied.at
			}
			last = copied.at
			got++
		}
	}
	r.atLeast(question, phase+": copies stored of those that one session waited for at once", float64(got), fullBacklog, "copies")
	if got == fullBacklog {
		r.report(question, fmt.Sprintf("%s: time from the first to the last of %d waiting copies of one session", phase, fullBacklog), time.Unix(0, last).Sub(time.Unix(0, first)).Seconds(), "s")
	}
}

// watchRaft writes down twice a second how far each server is with the log of each stream, as its leader knows it.
func (r *fullRun) watchRaft(streams ...string) (stop func()) {
	ended := make(chan struct{})
	var watching sync.WaitGroup
	watching.Go(func() {
		logs, failed := map[string]fullLog{}, map[string]bool{}
		ticker := time.NewTicker(fullRaftEvery)
		defer ticker.Stop()
		for {
			for _, stream := range streams {
				look, err := r.lookAtLog(stream, logs)
				if err != nil {
					if !failed[stream] {
						r.event("the look at the log of %s: %v", stream, err)
					}
					failed[stream] = true
					continue
				}
				failed[stream] = false
				for server, behind := range look.behind {
					r.currentRows().row("raft", look.at, stream, server, look.entry, behind)
				}
			}
			select {
			case <-ended:
				return
			case <-ticker.C:
			}
		}
	})
	return sync.OnceFunc(func() {
		close(ended)
		watching.Wait()
		r.currentRows().flush()
	})
}

// lookAtLog asks the servers for the one that leads the log of stream. logs keeps what the servers call each log.
func (r *fullRun) lookAtLog(stream string, logs map[string]fullLog) (fullLogLook, error) {
	if logs[stream].group == "" {
		if err := r.findLogs(logs); err != nil {
			return fullLogLook{}, err
		}
	}
	for _, port := range r.cluster.monitor {
		at := time.Now()
		group, err := fullGroupOf(port, logs[stream])
		if err != nil {
			return fullLogLook{}, err
		}
		if strings.EqualFold(group.State, "leader") {
			look := fullLogLook{at, group.Entry, map[string]uint64{}}
			for _, peer := range group.Peers {
				look.behind[peer.Name] = group.Entry - min(group.Entry, peer.Stored)
			}
			return look, nil
		}
	}
	return fullLogLook{}, fmt.Errorf("no server leads its log %+v", logs[stream])
}

func (r *fullRun) findLogs(logs map[string]fullLog) error {
	var said struct {
		Accounts []struct {
			Name    string `json:"name"`
			Streams []struct {
				Name  string `json:"name"`
				Group string `json:"stream_raft_group"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	}
	if err := fullMonitored(r.cluster.monitor[0], "/jsz?accounts=true&streams=true&raft=true", &said); err != nil {
		return err
	}
	for _, account := range said.Accounts {
		for _, each := range account.Streams {
			logs[each.Name] = fullLog{account.Name, each.Group}
		}
	}
	return nil
}

// ownEntries is the last entry of a stream's log on each server. The leader counts an entry for a follower only once it
// has the follower's answer, so it knows less than the follower says itself.
func (r *fullRun) ownEntries(stream string) (map[string]uint64, error) {
	logs := map[string]fullLog{}
	if err := r.findLogs(logs); err != nil {
		return nil, err
	}
	entries := map[string]uint64{}
	for server, port := range r.cluster.monitor {
		group, err := fullGroupOf(port, logs[stream])
		if err != nil {
			return entries, err
		}
		entries[plainMember(server)] = group.Entry
	}
	return entries, nil
}

// fullRaftSaid is what a server says of its part in a stream's log.
type fullRaftSaid struct {
	State string `json:"state"`
	Entry uint64 `json:"pindex"`
	Peers map[string]struct {
		Name   string `json:"name"`
		Stored uint64 `json:"last_replicated_index"`
	} `json:"peers"`
}

func fullGroupOf(port int, log fullLog) (fullRaftSaid, error) {
	var said map[string]map[string]fullRaftSaid
	err := fullMonitored(port, "/raftz?acc="+url.QueryEscape(log.account)+"&group="+url.QueryEscape(log.group), &said)
	return said[log.account][log.group], err
}

func fullMonitored(port int, path string, into any) error {
	response, err := fullMonitor.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, path))
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answers %s", path, response.Status)
	}
	return json.NewDecoder(response.Body).Decode(into)
}

// fullSlowSyncs is what the slow server says of its synced writes in a time, in order of length: for every 500 of them the
// mean time that one took with its wait.
func fullSlowSyncs(log string, from, until time.Time) (means []float64, err error) {
	body, err := os.ReadFile(log)
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(body)) {
		var all, disk, wait, at int64
		if n, _ := fmt.Sscanf(line, "TESTER syncs %d disk_mean_us %d with_wait_mean_us %d at %d", &all, &disk, &wait, &at); n != 4 {
			continue
		}
		if when := time.UnixMilli(at); !when.Before(from) && !when.After(until) {
			means = append(means, float64(wait)/1e6)
		}
	}
	slices.Sort(means)
	return means, nil
}

// fullLoaded is what a slow server says of the blocks that it loaded in a time. read is how long the loads took by
// themselves, and waited with their wait, each in seconds and for all of them together.
type fullLoaded struct {
	loads, fromDisk, bytes, diskBytes int64
	read, waited                      float64
}

// fullLoadsOf adds up the lines of a server's log from a time. The server counts on from its start and gives the mean times
// of the loads since its last line. counts says that it counted loads at all, at whatever time.
func fullLoadsOf(log string, from, until time.Time) (all fullLoaded, counts bool, err error) {
	body, err := os.ReadFile(log)
	if err != nil {
		return all, false, err
	}
	var before fullLoaded
	for line := range strings.Lines(string(body)) {
		var now fullLoaded
		var read, waited, at int64
		if n, _ := fmt.Sscanf(line, "TESTER reads %d from_disk %d bytes %d disk_bytes %d read_mean_us %d with_wait_mean_us %d at %d",
			&now.loads, &now.fromDisk, &now.bytes, &now.diskBytes, &read, &waited, &at); n != 7 {
			continue
		}
		counts = true
		// A server that was started again counts from 0.
		if now.loads < before.loads || now.bytes < before.bytes {
			before = fullLoaded{}
		}
		if when := time.UnixMilli(at); !when.Before(from) && !when.After(until) {
			loads := now.loads - before.loads
			all.loads += loads
			all.fromDisk += now.fromDisk - before.fromDisk
			all.bytes += now.bytes - before.bytes
			all.diskBytes += now.diskBytes - before.diskBytes
			all.read += float64(loads*read) / 1e6
			all.waited += float64(loads*waited) / 1e6
		}
		before = now
	}
	return all, counts, nil
}
