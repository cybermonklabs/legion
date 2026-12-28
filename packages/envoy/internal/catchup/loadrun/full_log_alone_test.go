//go:build catchupload

package loadrun

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
)

const (
	fullAlone = "log"
	fullAfter = "after"
	// fullAloneWait is how long 99 of 100 senders may wait for the log's answer in the steady load.
	fullAloneWait = 1.0
	// fullAfterRate is the messages a second that go on while the followers catch up.
	fullAfterRate = 240
	fullCatchUp   = 20 * time.Minute
	// fullChainFor is how long the load of the part slow goes on for its long chain, once its three minutes are over.
	fullChainFor = 44 * time.Second
	// fullStaysLevel is how long both followers have to be level before they count as caught up. The leader's last entry
	// says nothing of the messages that it has not written itself yet, so a follower can be level while many still wait.
	fullStaysLevel = 10 * time.Second
	// fullMinuteLater is as long after the load as judgeEachServerOf waits for the servers to hold the same.
	fullMinuteLater = time.Minute
	// fullAloneAnswer is far longer than any wait that is expected, so that no message counts as refused for its wait.
	fullAloneAnswer = 10 * time.Minute
)

var (
	fullLeadFloor = flag.Duration("full.lead-floor", 0, "TestFullLogAlone: how long each synced write of n1 takes at least, which leads the log; 0 leaves it at its own disk")
	fullLogLoad   = flag.String("full.log-load", "", "TestFullLogAlone, which runs only with it: its loads, one after the other: steady, busiest, rest for what the part slow has after its busiest minutes, and after for a small one until both followers have caught up")
)

// fullAloneLoad is one load of the log alone.
type fullAloneLoad struct {
	name     string
	duration time.Duration
	rate     float64
}

func (c fullConfig) loadsOfLog(names string) (loads []fullAloneLoad, err error) {
	long := func(whole time.Duration) time.Duration { return time.Duration(float64(whole) * c.Time) }
	for _, name := range strings.Split(names, ",") {
		load, ok := map[string]fullAloneLoad{
			"steady":  {name, long(5 * time.Minute), c.Messages},
			"busiest": {name, c.Busy, c.BusyMessages},
			"rest":    {name, c.After + long(fullChainFor), c.Messages},
			fullAfter: {name, fullCatchUp, fullAfterRate},
		}[name]
		if !ok || len(loads) != 0 && loads[len(loads)-1].name == fullAfter {
			return nil, fmt.Errorf("-full.log-load is %q: it names steady, busiest, rest and %s, and nothing comes behind %s", names, fullAfter, fullAfter)
		}
		loads = append(loads, load)
	}
	return loads, nil
}

// fullAlonePart is a time with one load.
type fullAlonePart struct {
	name        string
	from, until time.Time
}

// TestFullLogAlone gives the log of messages the loads of -full.log-load with nothing beside it. The senders of the steady
// one have a bound. Where the last one does not wait for the followers, each server has to hold the whole log a minute
// after it, as at the end of every other run.
func TestFullLogAlone(t *testing.T) {
	if *fullLogLoad == "" {
		t.Skip("the log runs alone only with -full.log-load")
	}
	c, err := fullConfigOfFlags()
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(c.Slowed, 0) {
		t.Fatalf("-full.slow is %q, and n1 leads the log: its synced writes have -full.lead-floor", *fullSlowed)
	}
	loads, err := c.loadsOfLog(*fullLogLoad)
	if err != nil {
		t.Fatal(err)
	}
	r := startFullRun(t, c, artifactDir(t))
	defer r.writeReport()
	r.openRows("log alone")
	r.changeServers()
	if *fullLeadFloor != 0 {
		r.cluster.further[0] = append(r.cluster.further[0], "PLAIN_SERVER_BINARY="+*fullSlower, fmt.Sprintf("TESTER_SYNC_FLOOR_US=%d", fullLeadFloor.Microseconds()))
	}
	r.restart("always")
	defer r.leadLog()()
	r.event("the log alone: a synced write takes at least %s on n1, which leads it (0s: as long as its disk needs), and %s on the slow servers %v", *fullLeadFloor, c.Floor, c.Slowed)
	stopLooking := r.watchRaft(plainMessages)
	defer stopLooking()

	began := time.Now()
	var answers sync.WaitGroup
	var parts []fullAlonePart
	for _, each := range loads {
		part := fullAlonePart{name: fmt.Sprintf("%s, %g messages a second", each.name, each.rate)}
		r.event("%s for %s", part.name, each.duration)
		r.reportOwnEntries(part.name, "before")
		ctx, stop := context.WithTimeout(r.ctx, each.duration)
		caught := make(chan time.Time, 1)
		if each.name == fullAfter {
			go func() {
				defer stop()
				logs := map[string]fullLog{}
				caught <- fullLevelFrom(ctx, func() (fullLogLook, error) { return r.lookAtLog(plainMessages, logs) })
			}()
		}
		part.from = time.Now()
		r.send(ctx, &answers, part.from.Add(each.duration), each.rate)
		part.until = time.Now()
		if each.name == fullAfter {
			took := math.Inf(1)
			if level := <-caught; !level.IsZero() {
				took = between(part.from, level)
			}
			r.report(fullAlone, fmt.Sprintf("%s: time until both followers were level with the log, of at most %s", part.name, each.duration), took, "s")
		}
		stop()
		r.reportOwnEntries(part.name, "after")
		parts = append(parts, part)
	}
	until := parts[len(parts)-1].until
	leaves := loads[len(loads)-1].name != fullAfter
	if leaves {
		r.judgeEachServerOf(fullAlone, "the log alone", plainMessages, plainMessages)
		fullSleep(r.ctx, time.Until(until.Add(fullMinuteLater+fullRaftEvery)))
	}
	answers.Wait()
	stopLooking()

	sends, looks := r.sends(), r.logLooks()[plainMessages]
	for i, part := range parts {
		r.judgeSends(part, sends, loads[i].name == "steady")
		r.reportBehind(part, looks)
		if leaves {
			r.reportLater(part, looks)
		}
	}
	r.judgeLed("the log alone", plainMessages, looks, began, until)
	r.judgeServers(fullAlone, "the log alone", began, until)
	if *fullLeadFloor != 0 {
		r.reportLeaderSyncs(began, until)
	}
	r.finish(nil)
}

// send has messages come to the log at random moments until the time is over or ctx ends. Each goes once: a second try
// would be more load than the rate says, and hide how long the log needs.
func (r *fullRun) send(ctx context.Context, answers *sync.WaitGroup, until time.Time, rate float64) {
	poisson(ctx, time.Now(), until, rate, func(due time.Time) {
		answers.Go(func() {
			msg := natsgo.NewMsg(fmt.Sprintf("%s%d", fullLogPrefix, rand.IntN(1000)))
			msg.Header.Set(natsgo.MsgIdHdr, nuid.Next())
			msg.Data = plainLetters[:r.c.MessageBytes]
			wait, cancel := context.WithTimeout(r.ctx, fullAloneAnswer)
			defer cancel()
			refusal := ""
			if _, err := r.streams[rand.IntN(len(r.streams))].PublishMsg(wait, msg, jetstream.WithRetryAttempts(0)); err != nil {
				refusal = strings.ReplaceAll(err.Error(), "\t", " ")
			}
			r.currentRows().row("sends", due, time.Now(), refusal)
		})
	})
}

// fullLevelFrom looks at the log until both followers have been level with it for a while, and answers since when. It
// answers no time where ctx ends before.
func fullLevelFrom(ctx context.Context, look func() (fullLogLook, error)) time.Time {
	var since time.Time
	for ; ctx.Err() == nil; fullSleep(ctx, fullRaftEvery) {
		seen, err := look()
		switch {
		case err != nil || len(seen.behind) != 2 || slices.Max(slices.Collect(maps.Values(seen.behind))) > fullLevel:
			since = time.Time{}
		case since.IsZero():
			since = seen.at
		case seen.at.Sub(since) >= fullStaysLevel:
			return since
		}
	}
	return time.Time{}
}

// fullSend is one message for the log. Without a refusal answered is when the log had it.
type fullSend struct {
	due, answered time.Time
	refusal       string
}

func (r *fullRun) sends() (sends []fullSend) {
	r.t.Helper()
	if err := fullEachRow(r.rowsDir, "sends", func(_ string, row fullCells) {
		sends = append(sends, fullSend{row.time("due"), row.time("answered"), row.text("refusal")})
	}); err != nil {
		r.t.Fatal(err)
	}
	return sends
}

// judgeSends says how long the senders of a part waited, however late their answers came, and how many were refused. Where
// they have a bound a refused one counts as one that waits for ever.
func (r *fullRun) judgeSends(part fullAlonePart, sends []fullSend, bound bool) {
	r.t.Helper()
	var answered, all []float64
	refused := map[string]int{}
	late := 0
	for _, each := range sends {
		if each.due.Before(part.from) || each.due.After(part.until) {
			continue
		}
		if each.refusal != "" {
			refused[each.refusal]++
			all = append(all, math.Inf(1))
			continue
		}
		took := between(each.due, each.answered)
		answered, all = append(answered, took), append(all, took)
		if each.answered.After(part.until) {
			late++
		}
	}
	r.reportTimes(fullAlone, part.name+": a message's wait for the log's answer", answered)
	r.report(fullAlone, part.name+": messages that came", float64(len(all))/part.until.Sub(part.from).Seconds(), "a second")
	r.report(fullAlone, fmt.Sprintf("%s: messages, of %d, that had no answer yet at the end", part.name, len(all)), float64(late), "messages")
	r.report(fullAlone, fmt.Sprintf("%s: messages, of %d, that the log refused", part.name, len(all)), float64(len(all)-len(answered)), "messages")
	for _, refusal := range slices.Sorted(maps.Keys(refused)) {
		r.event("%s: %d messages were refused with %q", part.name, refused[refusal], refusal)
	}
	if !bound {
		return
	}
	p99 := math.Inf(1)
	if slices.Sort(all); len(all) != 0 {
		p99 = all[int(math.Ceil(float64(len(all))*.99))-1]
	}
	r.atMost(fullAlone, fmt.Sprintf("%s: a message's wait with the refused ones, p99 of %d", part.name, len(all)), p99, fullAloneWait, "s")
}

// reportBehind says how many entries each follower lacked in the course of a part, and how many seconds of its own writes
// that is at the end.
func (r *fullRun) reportBehind(part fullAlonePart, looks []fullLogLook) {
	r.t.Helper()
	const steps = 8
	begin, ok := fullLookAt(looks, part.from.Add(fullRaftEvery))
	end, also := fullLookAt(looks, part.until)
	if !ok || !also || !end.at.After(begin.at) {
		r.noResult("%s: nobody knows how far the servers were with the log", part.name)
		return
	}
	seconds := end.at.Sub(begin.at).Seconds()
	r.report(fullAlone, part.name+": new entries of the log", float64(end.entry-begin.entry)/seconds, "a second")
	for _, server := range slices.Sorted(maps.Keys(end.behind)) {
		var course []string
		for step := range steps {
			at := part.from.Add(part.until.Sub(part.from) * time.Duration(step+1) / steps)
			if look, ok := fullLookAt(looks, at); ok {
				course = append(course, fmt.Sprintf("%d after %.0f s", look.behind[server], between(part.from, at)))
			}
		}
		r.event("%s: %s lacks %s", part.name, server, strings.Join(course, ", "))
		lacks := float64(end.behind[server])
		stored := (float64(end.entry) - lacks - float64(begin.entry) + float64(begin.behind[server])) / seconds
		r.report(fullAlone, fmt.Sprintf("%s: entries that %s stored", part.name, server), stored, "a second")
		r.report(fullAlone, fmt.Sprintf("%s: entries that %s lacks at the end", part.name, server), lacks, "entries")
		if lacks != 0 {
			r.report(fullAlone, fmt.Sprintf("%s: time that %s needs for these at its rate", part.name, server), lacks/stored, "s")
		}
	}
}

// reportLater says how many entries each follower lacks a minute after the end of a part.
func (r *fullRun) reportLater(part fullAlonePart, looks []fullLogLook) {
	r.t.Helper()
	look, ok := fullLookAt(looks, part.until.Add(fullMinuteLater))
	if !ok {
		r.noResult("%s: nobody knows how far the servers were with the log %s after it", part.name, fullMinuteLater)
		return
	}
	for _, server := range slices.Sorted(maps.Keys(look.behind)) {
		r.report(fullAlone, fmt.Sprintf("%s: entries that %s lacks %s after its end", part.name, server, fullMinuteLater), float64(look.behind[server]), "entries")
	}
}

// reportOwnEntries reports the last entry of the log that each server has, by its own word.
func (r *fullRun) reportOwnEntries(part, when string) {
	r.t.Helper()
	entries, err := r.ownEntries(plainMessages)
	if err != nil {
		r.event("%s: the last entries %s it: %v", part, when, err)
	}
	for _, server := range slices.Sorted(maps.Keys(entries)) {
		r.report(fullAlone, fmt.Sprintf("%s: last entry (pindex) of the log on %s right %s it", part, server, when), float64(entries[server]), "")
	}
}

// reportLeaderSyncs has no result where the leader was faster than it was to be. How much slower it was shows in the
// number, since a machine whose own writes take longer makes the run easier for the followers.
func (r *fullRun) reportLeaderSyncs(from, until time.Time) {
	r.t.Helper()
	means, err := fullSlowSyncs(filepath.Join(r.cluster.logs, plainMember(0)+".log"), from, until)
	if err != nil || len(means) == 0 || means[0] < fullLeadFloor.Seconds() {
		r.noResult("n1 was to need %s for a synced write, and the means of each 500 of them are %v s: %v", *fullLeadFloor, means, err)
		return
	}
	r.report(fullAlone, fmt.Sprintf("the log alone: a synced write of n1, median of %d means of 500", len(means)), means[(len(means)-1)/2]*1000, "ms")
}
