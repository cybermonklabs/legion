//go:build catchupload

package loadrun

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// fullReturnWithin is how long the files of a server that was stopped may take from the start of its process
	// until they hold the mailbox again.
	fullReturnWithin = 30 * time.Minute
	// fullSignsLate is how long the signs that nobody needs are waited for once the others have shown.
	fullSignsLate = 2 * time.Minute
	// fullMomentBehind is how far a server that has caught up may lie behind the leader while the load goes on. On a
	// slow disk it is never at the very last copy.
	fullMomentBehind = 5 * time.Second
	// fullCutBack is how many copies from before a stop are compared as well: NATS cuts the files of a killed server
	// back to its last snapshot, of which it takes one every 8 MB, and the server gets what follows anew.
	fullCutBack = 10_000
	// fullHealthyWithin is how long the hub's pods may take until /healthz answers 200 before Kubernetes ends them.
	fullHealthyWithin = 15 * time.Minute
)

// What says that a server is back. Only its files count. NATS calls a server current that has taken up the leader's
// log, and the leader cuts that log every 8 MB and sends a snapshot in place of what it cut, which holds numbers and
// no copies. So a server that was killed can be current for minutes while it has none of the copies of that time,
// neither in its files nor in its log.
const (
	fullSaysCurrent  = "NATS called every copy of the mailbox current"
	fullFilesHold    = "its files held the mailbox"
	fullSaysHealthy  = "its /healthz answered 200"
	fullSaysCaughtUp = "its log said that the mailbox's catch-up is complete"
)

// fullSign is one thing that says that a server is back. shown looks for it once, and needed says that it is waited
// for as long as the server may take.
type fullSign struct {
	name   string
	needed bool
	every  time.Duration
	shown  func(ctx context.Context) bool
}

// fullSigns is the four signs with how each is looked for.
func fullSigns(current, filesHold, healthy, caughtUp func(ctx context.Context) bool) []fullSign {
	return []fullSign{
		{fullSaysCurrent, false, 250 * time.Millisecond, current},
		{fullFilesHold, true, time.Second, filesHold},
		// As Kubernetes asks the hub's pods, whose start storage has to know.
		{fullSaysHealthy, true, 10 * time.Second, healthy},
		// A server that lacks little gets it from the leader's log, and says nothing.
		{fullSaysCaughtUp, false, time.Second, caughtUp},
	}
}

// awaitSigns waits for at most within until each sign that is needed has shown, and then for at most fullSignsLate for
// the others. It answers when it first saw each. seen is told of each at once.
func awaitSigns(ctx context.Context, within time.Duration, signs []fullSign, seen func(name string)) map[string]time.Time {
	ctx, stop := context.WithTimeout(ctx, within)
	var looking sync.WaitGroup
	defer looking.Wait()
	defer stop()
	needed := map[string]bool{}
	shown := make(chan string)
	for _, sign := range signs {
		if sign.needed {
			needed[sign.name] = true
		}
		looking.Go(func() {
			for ctx.Err() == nil {
				asked := time.Now()
				if sign.shown(ctx) {
					select {
					case shown <- sign.name:
					case <-ctx.Done():
					}
					return
				}
				fullSleep(ctx, sign.every-time.Since(asked))
			}
		})
	}
	at := map[string]time.Time{}
	var late <-chan time.Time
	for len(at) < len(signs) {
		select {
		case name := <-shown:
			at[name] = time.Now()
			seen(name)
			delete(needed, name)
			if len(needed) == 0 && late == nil {
				late = time.After(fullSignsLate)
			}
		case <-late:
			return at
		case <-ctx.Done():
			return at
		}
	}
	return at
}

// fullReturned is how a server that was stopped came back: when it was stopped and started, when each sign of its
// return first showed, and until when the program waited for them. A sign that did not come has no time.
type fullReturned struct {
	stopped, started, waited time.Time
	at                       map[string]time.Time
}

// holds says that the server has the mailbox again, so that a copy can be looked for in its files.
func (b fullReturned) holds() bool { return !b.at[fullFilesHold].IsZero() }

// judgeReturn compares how long the files of n1 took with what they may take, and reports the other signs.
func (r *fullRun) judgeReturn(question, phase string, back fullReturned) {
	r.t.Helper()
	r.report(question, phase+": time from the stop until the server started again", back.started.Sub(back.stopped).Seconds(), "s")
	r.atMost(question, phase+": time from its start until "+fullFilesHold, between(back.started, back.at[fullFilesHold]), r.c.Return.Seconds(), "s")
	for _, sign := range []string{fullSaysCurrent, fullSaysCaughtUp, fullSaysHealthy} {
		took := between(back.started, back.at[sign])
		r.report(question, phase+": time from its start until "+sign, took, "s")
		if back.at[sign].IsZero() {
			r.event("%s: n1 was waited for %s after its start, and this did not come: %s", phase, back.waited.Sub(back.started).Round(time.Second), sign)
			took = back.waited.Sub(back.started).Seconds()
		}
		if sign == fullSaysHealthy && took > fullHealthyWithin.Seconds() {
			r.event("%s: Kubernetes ends a hub's pod whose /healthz does not answer 200 within %s, and here that took %.0f s or longer: this is for storage, and no miss", phase, fullHealthyWithin, took)
		}
	}
}

// stopAndReturn stops n1, which leads the mailbox, while the load goes on, with kill as a crash does. It starts it
// again on its store and waits until its files hold the mailbox. Where they do not in time, the run goes on with n2
// in its place.
func (r *fullRun) stopAndReturn(phase string, kill bool) fullReturned {
	r.t.Helper()
	leader := r.cluster.running()[0]
	back := fullReturned{stopped: time.Now()}
	r.late, r.lateFrom = true, max(r.filled, fullCutBack)-fullCutBack+1
	if kill {
		leader.signal(r.t, syscall.SIGKILL)
		<-leader.ended
		r.event("n1, which led the mailbox stream, is killed")
	} else {
		r.event("n1, which leads the mailbox stream, is asked to stop")
		leader.stop(r.t)
		r.event("n1 has ended")
	}
	time.Sleep(20 * time.Second)
	if kill && r.c.BreakOff {
		r.t.Fatal("the parts end here on purpose, with n1 killed and the load under way")
	}
	log := strings.TrimSuffix(r.cluster.config(0, r.cluster.sync), ".conf") + ".log"
	var logged int64
	if stat, err := os.Stat(log); err == nil {
		logged = stat.Size()
	}
	back.started = time.Now()
	r.event("n1 starts again")
	member := r.launchFirst()
	// A small mailbox is complete before anybody looks. So where n1 is halted, its files count from two seconds after
	// that: by then the others hold copies that it lacks.
	var halted atomic.Int64
	back.at = r.await(member, "its start", fullSigns(
		func(context.Context) bool {
			info, err := r.info(plainMail)
			if err != nil || info.Cluster == nil || info.Cluster.Leader == "" || currentCopies(info) != 2 {
				return false
			}
			if r.c.Halted != 0 {
				r.halt(member)
				halted.Store(time.Now().UnixNano())
			}
			return true
		},
		func(ctx context.Context) bool {
			if r.c.Halted != 0 && (halted.Load() == 0 || time.Since(time.Unix(0, halted.Load())) < 2*time.Second) {
				return false
			}
			return r.filesHold(ctx, 0)
		},
		func(ctx context.Context) bool { return fullHealthy(ctx, r.cluster.monitor[0]) },
		func(context.Context) bool {
			return fullLogSays(log, logged, "Catchup for stream '$G > "+plainMail+"' complete")
		},
	))
	back.waited = time.Now()
	for _, sign := range []string{fullSaysCurrent, fullSaysCaughtUp, fullFilesHold, fullSaysHealthy} {
		r.currentRows().row("signs", phase, plainMember(0), sign, back.started, back.at[sign])
	}
	if !back.holds() {
		r.event("%s: n1 does not hold the mailbox %s after its start: that is a miss, and the run goes on with n2 in its place", phase, r.c.Return)
		r.leadBy(1)
		return back
	}
	r.late = false
	return back
}

// launchFirst starts n1 and does not wait for it: it takes no connection before it has read its whole mailbox, and
// that can take longer than r.c.Return.
func (r *fullRun) launchFirst() *plainProcess {
	r.t.Helper()
	member, _ := launchPlainProcess(r.t, plainMember(0), "TestPlainServerProcess", r.cluster.logs, append(r.cluster.environment(0), "PLAIN_SERVER_WITHIN="+(4*fullReturnWithin).String())...)
	r.cluster.takeIn(0, member)
	return member
}

// await waits for signs for as long as n1 may take, and no longer than its process lives. since says what the wait
// begins with.
func (r *fullRun) await(member *plainProcess, since string, signs []fullSign) map[string]time.Time {
	ctx, stop := context.WithCancel(r.ctx)
	defer stop()
	go func() {
		select {
		case <-member.ended:
			r.event("n1 has ended by itself")
			stop()
		case <-ctx.Done():
		}
	}()
	began := time.Now()
	at := awaitSigns(ctx, r.c.Return, signs, func(name string) {
		r.event("n1, %s after %s: %s", time.Since(began).Round(time.Millisecond), since, name)
	})
	// A server that was killed cuts its files back and writes new ones under the same names.
	maps.DeleteFunc(r.firsts, func(name string, _ uint64) bool {
		return strings.HasPrefix(name, r.cluster.dir(0)+string(filepath.Separator))
	})
	return at
}

// halt stops the process of n1 for as long as the run says, and has it go on then. There is no result where n1 still
// answers: the state of a process would not tell that the halt has reached another one.
func (r *fullRun) halt(member *plainProcess) {
	_ = member.send(syscall.SIGSTOP)
	r.event("n1 is halted for %s", r.c.Halted)
	time.AfterFunc(r.c.Halted, func() {
		_ = member.send(syscall.SIGCONT)
		r.event("n1 goes on")
	})
	// The kernel takes a connection for a halted process too, so only an answer counts.
	monitor := http.Client{Timeout: min(2*time.Second, r.c.Halted/2)}
	response, err := monitor.Get(fmt.Sprintf("http://127.0.0.1:%d/varz", r.cluster.monitor[0]))
	if err != nil {
		r.event("n1 does not answer while it is halted: %v", err)
		return
	}
	_ = response.Body.Close()
	r.noResult("n1 is halted and still answers")
}

// comeTogether waits until n1 holds the mailbox again, where a stop left that open, and has it lead again where it holds
// every copy. A restart before that would have n1 read its mailbox from the beginning. The answer is false where n1
// still is behind.
func (r *fullRun) comeTogether() bool {
	r.t.Helper()
	if !r.late {
		return true
	}
	member := r.cluster.running()[0]
	if member == nil {
		r.event("n1 does not run, and starts again")
		member = r.launchFirst()
	}
	_ = member.send(syscall.SIGCONT)
	at := r.await(member, "the program looked again", []fullSign{{fullFilesHold, true, time.Second, func(ctx context.Context) bool { return r.filesHold(ctx, 0) }}})
	if at[fullFilesHold].IsZero() {
		r.event("n1 still does not hold the mailbox after %s more", r.c.Return)
		return false
	}
	r.late = false
	r.leadAgain(*r.phase.Load())
	return true
}

// leadAgain gives n1 the lead back where its files hold the same copies as those of n2, up to the end that the leader
// named when n1 came to it: the writers can go on meanwhile. That both end at the same copy says less: a server that
// lacks one in the middle would, once it leads, take an older one for a session's last.
func (r *fullRun) leadAgain(phase string) {
	r.t.Helper()
	for _, files := range r.files {
		files.setBlind(true)
		defer files.setBlind(false)
	}
	from, until := max(r.lateFrom, r.heldAt.FirstSeq), r.heldAt.LastSeq
	held, err := [2]map[uint64]fullStored{}, error(nil)
	for server := range held {
		if held[server], err = r.copiesOf(server, from, until); err != nil {
			r.noResult("%s: nobody compared the copies of n1 with those of n2: %v", phase, err)
			r.leadBy(1)
			return
		}
	}
	unlike := fullUnlike(held[0], held[1])
	for _, number := range unlike[:min(len(unlike), 10)] {
		r.event("%s: at %d n1 holds %+v, and n2 %+v", phase, number, held[0][number], held[1][number])
	}
	r.atMost(r.question("7"), fmt.Sprintf("%s: of %d copies from %d on, before the stop, those that n1 does not hold as n2 does", phase, len(held[1]), from), float64(len(unlike)), 0, "copies")
	r.leadBy(min(len(unlike), 1))
}

// copiesOf is the copies in the files of server with the numbers from from to until, once it has come so far.
func (r *fullRun) copiesOf(server int, from, until uint64) (map[uint64]fullStored, error) {
	if !r.comesTo(r.ctx, server, until) {
		return nil, fmt.Errorf("%s does not come to copy %d", plainMember(server), until)
	}
	held := map[uint64]fullStored{}
	_, err := r.scanStream(server, plainMail, from, func(record fullRecord) error {
		if record.number > until {
			return nil
		}
		copied, err := r.c.stored(record)
		held[copied.number] = copied
		return err
	})
	return held, err
}

// fullUnlike is the numbers under which two servers do not hold the same copy, or one of them none.
func fullUnlike(one, other map[uint64]fullStored) (numbers []uint64) {
	for number, copied := range other {
		if got, ok := one[number]; !ok || got != copied {
			numbers = append(numbers, number)
		}
	}
	for number := range one {
		if _, ok := other[number]; !ok {
			numbers = append(numbers, number)
		}
	}
	slices.Sort(numbers)
	return numbers
}

// leadBy has server lead what n1 leads in a sound run, and has the program read its files. Where that is another one,
// nobody waits for n1 to be current.
func (r *fullRun) leadBy(server int) {
	leaders := maps.Clone(fullLeaders)
	for stream, leader := range leaders {
		if leader == plainMember(0) {
			leaders[stream] = plainMember(server)
		}
	}
	r.lead, r.config.leaders, r.config.behind = server, leaders, min(server, 1)
}

// filesHold says whether the files of server come up to the last copy that the leader names, at most fullMomentBehind
// later. It keeps its openings out of what the servers read.
func (r *fullRun) filesHold(ctx context.Context, server int) bool {
	info, err := r.info(plainMail)
	if err != nil {
		return false
	}
	r.files[server].setBlind(true)
	defer r.files[server].setBlind(false)
	if !r.comesTo(ctx, server, info.State.LastSeq) {
		return false
	}
	r.heldAt = info.State
	return true
}

func (r *fullRun) comesTo(ctx context.Context, server int, number uint64) bool {
	return fullComesTo(ctx, number, func() (uint64, error) { return fullLastOf(r.blocksDir(server, plainMail)) })
}

// fullComesTo says whether last answers number or a later one within fullMomentBehind.
func fullComesTo(ctx context.Context, number uint64, last func() (uint64, error)) bool {
	ctx, stop := context.WithTimeout(ctx, fullMomentBehind)
	defer stop()
	for {
		if got, err := last(); err == nil && got >= number {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		fullSleep(ctx, 250*time.Millisecond)
	}
}

// fullLastOf is the last number in the blocks of dir, which it reads from the newest one on.
func fullLastOf(dir string) (last uint64, err error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.blk"))
	if err != nil {
		return 0, err
	}
	index := func(name string) uint64 {
		n, _ := strconv.ParseUint(strings.TrimSuffix(filepath.Base(name), ".blk"), 10, 32)
		return n
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Compare(index(b), index(a)) })
	for _, name := range names {
		data, err := fullReadFile(name, nil)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if err := fullScanBlock(data, func(record fullRecord) error {
			last = max(last, record.number)
			return nil
		}); err != nil {
			return 0, fmt.Errorf("%s: %w", name, err)
		}
		if last != 0 {
			return last, nil
		}
	}
	return 0, nil
}

func fullHealthy(ctx context.Context, port int) bool {
	ctx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/healthz", port), nil)
	if err != nil {
		return false
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

// fullLogSays says whether text stands in the file name behind its first from bytes.
func fullLogSays(name string, from int64, text string) bool {
	file, err := os.Open(name)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	body, err := io.ReadAll(io.NewSectionReader(file, from, 1<<40))
	return err == nil && bytes.Contains(body, []byte(text))
}
