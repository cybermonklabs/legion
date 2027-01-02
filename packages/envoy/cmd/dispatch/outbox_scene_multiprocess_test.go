//go:build multiprocess && testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

type outboxLine struct {
	at        time.Time
	message   string
	instance  string
	reason    string
	started   time.Time
	stopped   time.Time
	stoppedBy time.Time
	text      string
}

func (p *dispatchProcess) outboxLines(t *testing.T) []outboxLine {
	t.Helper()
	var lines []outboxLine
	for _, logged := range p.linesMatching(logLineStarting(outboxLogPrefix)) {
		line := outboxLine{
			at: lineTime(t, logged), message: strings.TrimPrefix(logged.Message, outboxLogPrefix), text: logged.Raw,
		}
		line.instance, _ = logged.Field("instance")
		line.reason, _ = logged.Field("reason")
		moment := func(key string, required bool) time.Time {
			value, ok := logged.Field(key)
			if !ok {
				if required {
					t.Fatalf("the line %q carries no %s, so the publishing period it bounds cannot be read", logged.Raw, key)
				}
				return time.Time{}
			}
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				t.Fatalf("read the %s of the line %q: %v", key, logged.Raw, err)
			}
			return at
		}
		ends := line.message == releasedHold || line.message == lostHold
		line.started = moment("started", line.message == tookHold)
		line.stopped = moment("stopped", ends)
		line.stoppedBy = moment("stopped_by", ends)
		lines = append(lines, line)
	}
	return lines
}

func (p *dispatchProcess) waitForOutboxLine(t *testing.T, message string, since time.Time) outboxLine {
	t.Helper()
	from := since.Truncate(time.Millisecond)
	var logged outboxLine
	testwait.Until(t, fmt.Sprintf("the process to log %q at or after %s", outboxLogPrefix+message, since.Format(time.RFC3339Nano)), func() (noneAmongOutboxLines, bool) {
		lines := p.outboxLines(t)
		for _, line := range lines {
			if line.message == message && !line.at.Before(from) {
				logged = line
				return 0, true
			}
		}
		return noneAmongOutboxLines(len(lines)), false
	})
	return logged
}

type noneAmongOutboxLines int

func (n noneAmongOutboxLines) String() string {
	return fmt.Sprintf("none among its %d outbox lines", int(n))
}

type publishingPeriod struct {
	instance                    string
	from, to                    time.Time
	started, stopped, stoppedBy time.Time
	open                        bool
}

func publishingPeriods(lines []outboxLine) []publishingPeriod {
	var periods []publishingPeriod
	for _, line := range lines {
		switch line.message {
		case tookHold:
			periods = append(periods, publishingPeriod{
				instance: line.instance, from: line.at, started: line.started, open: true,
			})
		case releasedHold, lostHold:
			if last := len(periods) - 1; last >= 0 && periods[last].open {
				periods[last].to, periods[last].open = line.at, false
				periods[last].stopped, periods[last].stoppedBy = line.stopped, line.stoppedBy
			}
		}
	}
	return periods
}

func (p publishingPeriod) end(now time.Time) time.Time {
	if p.open {
		return now
	}
	return p.to
}

func (p publishingPeriod) holds(at, now time.Time) bool {
	return !at.Before(p.from) && !at.After(p.end(now))
}

const logResolution = time.Millisecond

func publishingAt(periods []publishingPeriod, read readBracket, openUntil time.Time) (publishing, decided bool) {
	for _, period := range periods {
		began, inside := period.started, period.from.Add(logResolution)
		to, by := period.stopped, period.stoppedBy
		if period.open {
			to, by = openUntil, openUntil
		}
		switch {
		case !read.issued.Before(inside) && !read.answered.After(to):
			return true, true
		case read.answered.Before(began) || read.issued.After(by):
		default:
			return false, false
		}
	}
	return false, true
}

type outboxScene struct {
	pair                    *dispatchPair
	rig                     *sessionRig
	role                    string
	issues                  []string
	roleIssues              map[string]bool
	roots                   map[string]string
	watcher, holder, author *testSession

	mu      sync.Mutex
	written []sceneWrite
}

type sceneWrite struct {
	commentID string
	issue     string
	started   time.Time
}

func newOutboxScene(t *testing.T, pair *dispatchPair, issues, roleIssues, replyIssues int) *outboxScene {
	t.Helper()
	rig := newSessionRig(t, pair.nats)
	project := uniqueProjectKey(t, "OBX")
	name := strings.ToLower(project)
	scene := &outboxScene{pair: pair, rig: rig, role: "outbox-" + name, roleIssues: map[string]bool{}, roots: map[string]string{}}
	pair.a.createProject(t, project, "Outbox "+project)
	var families []string
	for index := range issues {
		key, _ := pair.a.createIssueIn(t, project, fmt.Sprintf("Outbox %d", index+1), "Outbox.")
		scene.issues = append(scene.issues, key)
		families = append(families, contracts.DispatchIssueSubject(project, key, ">"))
	}
	scene.watcher = newTestSession(t, rig, "ses_"+name+"_watcher", families...)
	holder, author := "ses_"+name+"_holder", "ses_"+name+"_author"
	scene.holder = newTestSession(t, rig, holder, contracts.LegacyAgentSubject(holder))
	scene.author = newTestSession(t, rig, author, contracts.LegacyAgentSubject(author))
	rig.registerHolder(t, scene.role, holder)
	for index, key := range scene.issues {
		switch {
		case index < roleIssues:
			scene.roleIssues[key] = true
			pair.a.call(t, http.MethodPatch, "/api/v1/issues/"+key,
				fmt.Sprintf(`{"route":"role:%s"}`, scene.role), http.StatusOK)
		case index < roleIssues+replyIssues:
			root := rig.writeComment(pair.a, key, map[string]any{"body": "The thread every comment here replies to."}, author)
			if root.err != nil {
				t.Fatalf("write the root comment on %s as %s: %v", key, author, root.err)
			}
			scene.roots[key] = root.commentID
		}
	}
	waitForEveryEventPublished(t, pair.database)
	return scene
}

func (s *outboxScene) sessions() []*testSession {
	return []*testSession{s.watcher, s.holder, s.author}
}

func (s *outboxScene) write(p *dispatchProcess, issue, body string) error {
	fields := map[string]any{"body": body}
	if root, ok := s.roots[issue]; ok {
		fields["reply_to"] = root
	}
	started := time.Now()
	write := s.rig.writeComment(p, issue, fields, "")
	if write.err != nil {
		return write.err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written = append(s.written, sceneWrite{commentID: write.commentID, issue: issue, started: started})
	return nil
}

func writerFor(index, issues int, writers []*dispatchProcess) *dispatchProcess {
	return writers[(index/issues+index%issues)%len(writers)]
}

func (s *outboxScene) writeAll(t *testing.T, count int, writers ...*dispatchProcess) {
	t.Helper()
	failures := make(chan error, count)
	slots := make(chan struct{}, sceneWritesAtOnce)
	var writes sync.WaitGroup
	for index := range count {
		slots <- struct{}{}
		writes.Go(func() {
			defer func() { <-slots }()
			issue := s.issues[index%len(s.issues)]
			if err := s.write(writerFor(index, len(s.issues), writers), issue, fmt.Sprintf("Comment %d.", index)); err != nil {
				failures <- err
			}
		})
	}
	writes.Wait()
	close(failures)
	for err := range failures {
		t.Errorf("write a comment: %v", err)
	}
}

func (s *outboxScene) writeAtRate(t *testing.T, rate int, writers ...*dispatchProcess) (stop func()) {
	t.Helper()
	done, stopped := make(chan struct{}), make(chan struct{})
	var failures []error
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(time.Second / time.Duration(rate))
		defer ticker.Stop()
		for index := 0; ; index++ {
			issue := s.issues[index%len(s.issues)]
			if err := s.write(writerFor(index, len(s.issues), writers), issue, fmt.Sprintf("Comment %d at %d a second.", index, rate)); err != nil {
				failures = append(failures, err)
			}
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(done)
		<-stopped
		for _, err := range failures {
			t.Errorf("write a comment: %v", err)
		}
	})
}

func (s *outboxScene) writtenCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.written)
}

func (s *outboxScene) addressed() map[*testSession][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	addressed := map[*testSession][]string{}
	for _, write := range s.written {
		addressed[s.watcher] = append(addressed[s.watcher], write.commentID)
		if s.roleIssues[write.issue] {
			addressed[s.holder] = append(addressed[s.holder], write.commentID)
		}
		if _, ok := s.roots[write.issue]; ok {
			addressed[s.author] = append(addressed[s.author], write.commentID)
		}
	}
	return addressed
}

func (s *outboxScene) deliveredCount() int {
	taken := s.watcher.takenComments()
	count := 0
	for _, id := range s.addressed()[s.watcher] {
		if _, ok := taken[id]; ok {
			count++
		}
	}
	return count
}

func (s *outboxScene) delivered() bool {
	for session, ids := range s.addressed() {
		taken := session.takenComments()
		for _, id := range ids {
			if _, ok := taken[id]; !ok {
				return false
			}
		}
	}
	return true
}

type undelivered struct{ scene *outboxScene }

func (u undelivered) String() string {
	addressed := u.scene.addressed()
	var missing []string
	for _, session := range u.scene.sessions() {
		ids := addressed[session]
		if untaken := session.untaken(ids); len(untaken) > 0 {
			missing = append(missing, fmt.Sprintf("session %s has not taken %d of the %d comments addressed to it: %v",
				session.id, len(untaken), len(ids), untaken))
		}
	}
	return strings.Join(missing, "; ")
}

func (s *outboxScene) waitDelivered(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the written comments to reach every session they are addressed to", func() (undelivered, bool) {
		return undelivered{s}, s.delivered()
	})
}

func (s *outboxScene) requireOnceAndInOrder(t *testing.T) {
	t.Helper()
	addressed := s.addressed()
	for _, session := range s.sessions() {
		session.requireTakenOnce(t, addressed[session])
		session.requireInOrder(t)
	}
}

func (s *outboxScene) firstArrivalSince(at time.Time) (time.Time, bool) {
	s.mu.Lock()
	since := map[string]bool{}
	for _, write := range s.written {
		if !write.started.Before(at) {
			since[write.commentID] = true
		}
	}
	s.mu.Unlock()
	var first time.Time
	for _, session := range s.sessions() {
		for id, frame := range session.takenComments() {
			if since[id] && (first.IsZero() || frame.at.Before(first)) {
				first = frame.at
			}
		}
	}
	return first, !first.IsZero()
}

func (s *outboxScene) framesSince(at time.Time) map[*testSession][]sessionFrame {
	frames := map[*testSession][]sessionFrame{}
	for _, session := range s.sessions() {
		for _, frame := range session.allFrames() {
			if !frame.at.Before(at) {
				frames[session] = append(frames[session], frame)
			}
		}
	}
	return frames
}

func (s *outboxScene) requireTakeOver(t *testing.T, p *dispatchProcess, since time.Time, what string) {
	t.Helper()
	took := p.waitForOutboxLine(t, tookHold, since)
	batch := p.waitForOutboxLine(t, sentBatch, took.at)
	arrived := testwait.Until(t, "a session taking a comment written after "+what, func() (time.Time, bool) {
		return s.firstArrivalSince(since)
	})
	t.Logf("after %s, the other process took the publisher hold in %v and logged its first batch in %v, and a session took a comment written since in %v",
		what, took.at.Sub(since).Round(time.Millisecond), batch.at.Sub(since).Round(time.Millisecond), arrived.Sub(since).Round(time.Millisecond))
	for _, step := range []struct {
		what string
		at   time.Time
	}{
		{"the other process took the publisher hold", took.at},
		{"the other process logged its first batch", batch.at},
		{"a session took a comment written since", arrived},
	} {
		if after := step.at.Sub(since); after > takeOverWithin {
			t.Errorf("%s %v after %s, past the %v bound", step.what, after.Round(time.Millisecond), what, takeOverWithin)
		}
	}
}

type readBracket struct{ issued, answered time.Time }

type publisherRead struct {
	report  healthReport
	bracket readBracket
	err     error
}

func readPublisher(ctx context.Context, process *dispatchProcess) publisherRead {
	read := publisherRead{bracket: readBracket{issued: time.Now()}}
	read.report, read.err = process.readHealthReport(ctx)
	read.bracket.answered = time.Now()
	return read
}

type publisherSample struct {
	after time.Duration
	reads map[*dispatchProcess]publisherRead
	err   error
}

func (s publisherSample) at() time.Time {
	var earliest time.Time
	for _, read := range s.reads {
		if earliest.IsZero() || read.bracket.issued.Before(earliest) {
			earliest = read.bracket.issued
		}
	}
	return earliest
}

func sampleOutboxPublisher(ctx context.Context, pair *dispatchPair, span time.Duration) func() []publisherSample {
	started := time.Now()
	done := make(chan []publisherSample, 1)
	go func() {
		processes := []*dispatchProcess{pair.a, pair.b}
		var samples []publisherSample
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for range tick.C {
			after := time.Since(started)
			if after > span {
				break
			}
			got := make([]publisherRead, len(processes))
			var reads sync.WaitGroup
			for i, process := range processes {
				reads.Go(func() { got[i] = readPublisher(ctx, process) })
			}
			reads.Wait()
			sample := publisherSample{after: after, reads: make(map[*dispatchProcess]publisherRead, len(processes))}
			for i, process := range processes {
				sample.reads[process] = got[i]
				sample.err = errors.Join(sample.err, got[i].err)
			}
			samples = append(samples, sample)
		}
		done <- samples
	}()
	return func() []publisherSample { return <-done }
}

func startOutboxPair(t *testing.T) *dispatchPair {
	t.Helper()
	return startOutboxPairOn(t, newPair(t))
}

// startOutboxPairOn starts both processes of pair, and logs their output when the test fails.
func startOutboxPairOn(t *testing.T, pair *dispatchPair) *dispatchPair {
	t.Helper()
	pair.start(t, nil)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("A's output:\n%s\nB's output:\n%s", pair.a.Output.String(), pair.b.Output.String())
		}
	})
	return pair
}

// newKeptNoticesPair is a pair whose hub holds the kept-notices stream and Dispatch's durable when
// kept is true, as after the topology Job made them, and neither when it is false, as before that
// Job runs a release that declares them. It fails the test when the hub's state is not the one
// asked for.
func newKeptNoticesPair(t *testing.T, kept bool) *dispatchPair {
	t.Helper()
	pair := newPair(t)
	_, js := streamCheckBus(t, pair.nats)
	if kept {
		if err := envoybustest.ProvisionKeptNotices(js, 1); err != nil {
			t.Fatalf("provision the kept-notices stream and Dispatch's durable: %v", err)
		}
	}
	_, err := js.StreamInfo(topology.KeptNoticesStream)
	if absent := errors.Is(err, natsgo.ErrStreamNotFound); absent == kept || (err != nil && !absent) {
		t.Fatalf("read the pair's kept-notices stream: %v; want it held %t", err, kept)
	}
	return pair
}
