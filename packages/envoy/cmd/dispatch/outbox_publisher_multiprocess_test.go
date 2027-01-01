//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

const (
	takeOverWithin       = 10 * time.Second
	outboxDeliveryWithin = 60 * time.Second
	sceneWritesAtOnce    = 8

	outboxLogPrefix = "dispatch outbox: "
	tookHold        = "took the publisher hold"
	releasedHold    = "released the publisher hold"
	lostHold        = "lost the publisher hold"
	sentBatch       = "sent batch"
)

type healthReport struct {
	NATS            *bool     `json:"nats"`
	OutboxInbox     *string   `json:"outbox_inbox"`
	MissingStreams  *[]string `json:"missing_streams"`
	OutboxPublisher *bool     `json:"outbox_publisher"`
}

func (r healthReport) publishing() bool { return r.OutboxPublisher != nil && *r.OutboxPublisher }

func (r healthReport) String() string {
	if r.OutboxPublisher == nil {
		return "no outbox_publisher field"
	}
	return fmt.Sprintf("outbox_publisher %v", *r.OutboxPublisher)
}

func (p *dispatchProcess) readHealthReport(ctx context.Context) (healthReport, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url("/healthz"), nil)
	if err != nil {
		return healthReport{}, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return healthReport{}, err
	}
	defer response.Body.Close()
	var report healthReport
	if err := json.NewDecoder(response.Body).Decode(&report); err != nil {
		return healthReport{}, fmt.Errorf("decode /healthz (status %d): %w", response.StatusCode, err)
	}
	return report, nil
}

func (p *dispatchProcess) natsReading(ctx context.Context) (string, bool) {
	report, err := p.readHealthReport(ctx)
	if err != nil {
		return fmt.Sprintf("/healthz error: %v", err), false
	}
	if report.NATS == nil {
		return "no nats field in /healthz", false
	}
	if report.OutboxInbox == nil {
		return fmt.Sprintf("nats=%t, no outbox_inbox field in /healthz", *report.NATS), false
	}
	return fmt.Sprintf("nats=%t outbox_inbox=%s", *report.NATS, *report.OutboxInbox), *report.NATS && *report.OutboxInbox == "confirmed"
}

func publisherRound(ctx context.Context, pair *dispatchPair) (*dispatchProcess, time.Time, string) {
	issuedA := time.Now()
	a, errA := pair.a.readHealthReport(ctx)
	issuedB := time.Now()
	b, errB := pair.b.readHealthReport(ctx)
	if errA == nil && errB == nil && a.publishing() != b.publishing() {
		if a.publishing() {
			return pair.a, issuedA, ""
		}
		return pair.b, issuedB, ""
	}
	return nil, time.Time{}, fmt.Sprintf("A: %v %v; B: %v %v", a, errA, b, errB)
}

func waitForPublisher(t *testing.T, pair *dispatchPair) (*dispatchProcess, time.Time) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	var publisher *dispatchProcess
	var issued time.Time
	testwait.Until(t, "exactly one process of the pair to report outbox_publisher true", func() (string, bool) {
		var last string
		publisher, issued, last = publisherRound(reading, pair)
		return "the last reads: " + last, publisher != nil
	})
	return publisher, issued
}

func waitForPublisherWithin(t *testing.T, pair *dispatchPair, within time.Duration) (*dispatchProcess, time.Time) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	var publisher *dispatchProcess
	var issued time.Time
	untilWithin(t, within, 100*time.Millisecond, "exactly one process of the pair to report outbox_publisher true", func() (string, bool) {
		var last string
		publisher, issued, last = publisherRound(reading, pair)
		return "the last reads: " + last, publisher != nil
	})
	return publisher, issued
}

func TestEveryProcessOfAPairReportsALostStream(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	waitForPublisher(t, pair)
	_, js := streamCheckBus(t, pair.nats)

	waitForBoth := func(want []string) {
		t.Helper()
		matches := func(report healthReport, err error) bool {
			return err == nil && report.NATS != nil && *report.NATS &&
				report.MissingStreams != nil && slices.Equal(*report.MissingStreams, want)
		}
		describe := func(report healthReport, err error) string {
			if err != nil {
				return err.Error()
			}
			if report.MissingStreams == nil {
				return "missing_streams null or absent"
			}
			return fmt.Sprintf("missing_streams %q", *report.MissingStreams)
		}
		reading := testwait.ReadingContext(t)
		testwait.UntilPolling(t, 100*time.Millisecond, fmt.Sprintf("both processes to report nats true and missing_streams %q", want), func() (withOutput[string], bool) {
			a, errA := pair.a.readHealthReport(reading)
			b, errB := pair.b.readHealthReport(reading)
			return readWith(fmt.Sprintf("A: %s; B: %s", describe(a, errA), describe(b, errB)), outputs{{"A", pair.a}, {"B", pair.b}}),
				matches(a, errA) && matches(b, errB)
		})
		pair.requireRunning(t)
	}

	waitForBoth([]string{})
	envoybustest.RemoveStream(t, js)
	waitForBoth([]string{testnatsstream.NotificationsStream})
	testnats.AwaitStreamDeleteCleanups(t)
	envoybustest.ProvisionStream(t, []string{pair.nats}, testnatsstream.Settings{})
	waitForBoth([]string{})
}

// If this test fails because it is brittle, delete it.
func TestOneProcessPublishesTheOutboxAtATime(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const samplingSpan = 12 * time.Second
	pair := startOutboxPair(t)
	samples := sampleOutboxPublisher(testwait.Context(t), pair, samplingSpan)
	scene := newOutboxScene(t, pair, 3, 1, 1)
	stop := scene.writeAtRate(t, 4, pair.a, pair.b)
	defer stop()
	sampled := samples()
	_, sawPublisher := waitForPublisherWithin(t, pair, takeOverWithin)
	stop()

	held := map[*dispatchProcess][]publishingPeriod{}
	logged := map[*dispatchProcess][]outboxLine{}
	pair.awaitLinesQueuedSoFar(t)
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		logged[process] = process.outboxLines(t)
	}
	now := time.Now()
	owners := map[string]*dispatchProcess{}
	batches := 0
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		lines := logged[process]
		instances := map[string]bool{}
		for _, line := range lines {
			switch line.message {
			case tookHold, releasedHold, lostHold, sentBatch:
			default:
				continue
			}
			if line.instance == "" {
				t.Errorf("process %s logged %q with no instance: %s", pair.name(process), line.message, line.text)
				continue
			}
			instances[line.instance] = true
			if owner, ok := owners[line.instance]; ok && owner != process {
				t.Errorf("both processes logged lines of instance %q", line.instance)
			}
			owners[line.instance] = process
		}
		if len(instances) > 1 {
			t.Errorf("process %s's outbox lines name the instances %v, want its one", pair.name(process), slices.Collect(maps.Keys(instances)))
		}
		own := publishingPeriods(lines)
		held[process] = own
		for _, line := range lines {
			if line.message != sentBatch {
				continue
			}
			batches++
			inside := slices.ContainsFunc(own, func(period publishingPeriod) bool {
				return period.instance == line.instance && period.holds(line.started, now) && period.holds(line.at, now)
			})
			if line.started.IsZero() || !inside {
				t.Errorf("process %s logged a batch outside every period it held the publisher hold: %s", pair.name(process), line.text)
			}
		}
	}
	for _, one := range held[pair.a] {
		for _, other := range held[pair.b] {
			if one.from.Before(other.end(now)) && other.from.Before(one.end(now)) {
				t.Errorf("process %s held the publisher hold from %s to %s, and process %s from %s to %s",
					pair.name(pair.a), one.from.Format(time.RFC3339Nano), one.end(now).Format(time.RFC3339Nano),
					pair.name(pair.b), other.from.Format(time.RFC3339Nano), other.end(now).Format(time.RFC3339Nano))
			}
		}
	}
	if batches == 0 {
		t.Errorf("neither process logged %q", outboxLogPrefix+sentBatch)
	}

	if len(sampled) == 0 {
		t.Fatalf("the sampler read /healthz not once in %v", samplingSpan)
	}
	if reached := sampled[len(sampled)-1].after; reached < takeOverWithin {
		t.Fatalf("the %d reads of /healthz reached only %v in, short of the %v take-over bound the row judges gaps against",
			len(sampled), reached.Round(time.Millisecond), takeOverWithin)
	}
	requireOnePublisherOverTheSamples(t, pair, logged, sampled, sawPublisher)
	requireHealthAgreesWithTheLog(t, pair, held, logged, sampled, now)

	scene.waitDelivered(t)
	scene.requireOnceAndInOrder(t)
}

func requireOnePublisherOverTheSamples(t *testing.T, pair *dispatchPair,
	logged map[*dispatchProcess][]outboxLine, sampled []publisherSample, sawPublisher time.Time) {
	t.Helper()
	var run []publisherSample
	endRun := func(end time.Time) {
		if len(run) == 0 {
			return
		}
		first := run[0]
		length := end.Sub(first.at())
		if length >= takeOverWithin {
			t.Errorf("no process reported outbox_publisher true from %v to %v in (%v, at or past the %v take-over bound):\n%s",
				first.after.Round(time.Millisecond), (first.after + length).Round(time.Millisecond),
				length.Round(time.Millisecond), takeOverWithin,
				outboxLinesAround(pair, logged, first.at().Add(-time.Second), end.Add(time.Second)))
		}
		run = nil
	}
	for _, sample := range sampled {
		if sample.err != nil {
			t.Errorf("the read of /healthz %v in failed: %v", sample.after.Round(time.Millisecond), sample.err)
			endRun(sample.at())
			continue
		}
		publishing := 0
		for _, read := range sample.reads {
			if read.report.publishing() {
				publishing++
			}
		}
		switch {
		case publishing > 1:
			t.Errorf("/healthz %v in: both processes report outbox_publisher true", sample.after.Round(time.Millisecond))
			endRun(sample.at())
		case publishing == 0:
			run = append(run, sample)
		default:
			endRun(sample.at())
		}
	}
	endRun(sawPublisher)
}

func requireHealthAgreesWithTheLog(t *testing.T, pair *dispatchPair, held map[*dispatchProcess][]publishingPeriod,
	logged map[*dispatchProcess][]outboxLine, sampled []publisherSample, openUntil time.Time) {
	t.Helper()
	undecided := map[*dispatchProcess]int{}
	for _, sample := range sampled {
		if sample.err != nil {
			continue
		}
		for _, process := range []*dispatchProcess{pair.a, pair.b} {
			read := sample.reads[process]
			want, decided := publishingAt(held[process], read.bracket, openUntil)
			if !decided {
				undecided[process]++
				continue
			}
			if got := read.report.publishing(); got != want {
				t.Errorf("process %s read %v in reports outbox_publisher %t, and its outbox lines say %t over the whole read (issued %s, answered %s):\n%s",
					pair.name(process), sample.after.Round(time.Millisecond), got, want,
					read.bracket.issued.Format(time.RFC3339Nano), read.bracket.answered.Format(time.RFC3339Nano),
					outboxLinesAround(pair, logged, read.bracket.issued.Add(-time.Second), read.bracket.answered.Add(time.Second)))
			}
		}
	}
	t.Logf("of %d reads of /healthz each, %d of A's and %d of B's straddled an edge of a publishing period and decided nothing",
		len(sampled), undecided[pair.a], undecided[pair.b])
}

func outboxLinesAround(pair *dispatchPair, logged map[*dispatchProcess][]outboxLine, from, to time.Time) string {
	var out strings.Builder
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		for _, line := range logged[process] {
			if line.at.Before(from) || line.at.After(to) {
				continue
			}
			fmt.Fprintf(&out, "%s: %s\n", pair.name(process), line.text)
		}
	}
	if out.Len() == 0 {
		return fmt.Sprintf("neither process logged an outbox line between %s and %s",
			from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano))
	}
	return out.String()
}

func TestEachSessionTakesEachEventOnceAndInOrderAcrossTwoProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	scene := newOutboxScene(t, pair, 10, 4, 3)
	scene.writeAll(t, 200, pair.a, pair.b)
	scene.waitDelivered(t)
	scene.requireOnceAndInOrder(t)
	addressed := scene.addressed()
	t.Logf("the watcher took %d comments, the role's holder %d, the thread's author %d",
		len(addressed[scene.watcher]), len(addressed[scene.holder]), len(addressed[scene.author]))
}

// If this test fails because it is brittle, delete it.
func TestAKilledPublisherIsReplacedWithin10Seconds(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	scene := newOutboxScene(t, pair, 3, 1, 1)
	publisher, _ := waitForPublisher(t, pair)
	survivor := pair.other(publisher)
	stop := scene.writeAtRate(t, 4, survivor)
	defer stop()
	waitUntil(t, outboxDeliveryWithin, "the publisher publishing the first comments", func() bool { return scene.deliveredCount() >= 4 })

	killed := publisher.signal(t, syscall.SIGKILL)
	publisher.WaitExit(t, "SIGKILL")
	scene.requireTakeOver(t, survivor, killed, "the publisher was killed")
	written := scene.writtenCount()
	waitUntil(t, outboxDeliveryWithin, "eight more comments written", func() bool { return scene.writtenCount() >= written+8 })
	stop()
	scene.waitDelivered(t)
	scene.requireOnceAndInOrder(t)
}

const restartedPublishesWithin = 10 * time.Second

// If this test fails because it is brittle, delete it.
func TestAPublisherKilledMidBatchAndRestartedPublishesTheIssuesCommentsInOrderWithin10Seconds(t *testing.T) {
	t.Parallel()
	pair := newPair(t)
	tap := startNATSTap(t, pair.nats)
	killed := startDispatchProcessWith(t, pair.databaseURL(t),
		dispatchOptions{NATSURL: tap.url, SkipProvision: true, SigningKey: multiprocessSigningKey})
	var restarted *dispatchProcess
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		t.Logf("the killed process's output:\n%s", killed.Output.String())
		if restarted != nil {
			t.Logf("the restarted process's output:\n%s", restarted.Output.String())
		}
	})
	killed.waitHealthy(t)

	rig := newSessionRig(t, pair.nats)
	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	head := streamHead(t, js)
	project := uniqueProjectKey(t, "KMB")
	killed.createProject(t, project, "Killed mid-batch "+project)
	key, _ := killed.createIssueIn(t, project, "Killed mid-batch", "Killed mid-batch.")
	family := contracts.DispatchIssueSubject(project, key, "")
	watcher := newTestSession(t, rig, "ses_"+strings.ToLower(project)+"_watcher", family+">")
	waitForEveryEventPublished(t, pair.database)

	tap.freezeAt(family)
	first := rig.postComment(killed, key, "Comment 1.")
	if first.err != nil {
		t.Fatalf("write comment 1: %v", first.err)
	}
	firstEvent := commentEventID(t, pair.database, first.commentID)
	firstNeedle := fmt.Sprintf(`"event_id":%q`, firstEvent)
	withheld := testwait.Until(t, "the tap withholding comment 1's envelope", func() (bool, bool) {
		if hasExited(killed) {
			t.Fatalf("the process exited before the tap withheld comment 1's envelope (%s)", firstEvent)
		}
		sent, withheld := tap.envelopeStatus(firstNeedle)
		return withheld, sent
	})
	if !withheld {
		t.Fatalf("comment 1's envelope (%s) was observed by the NATS tap without being withheld", firstEvent)
	}
	second := rig.postComment(killed, key, "Comment 2.")
	if second.err != nil {
		t.Fatalf("write comment 2: %v", second.err)
	}
	secondEvent := commentEventID(t, pair.database, second.commentID)
	killedAt := killed.signal(t, syscall.SIGKILL)
	killed.WaitExit(t, "SIGKILL")

	ctx := testwait.Context(t)
	for _, comment := range []struct {
		name, event string
	}{{"comment 1", firstEvent}, {"comment 2", secondEvent}} {
		at, ok, err := eventPublishedAt(ctx, pair.database, comment.event)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			t.Fatalf("%s (%s) was already marked published at %v before the replacement started", comment.name, comment.event, at)
		}
	}
	for _, message := range readStreamMessagesFrom(t, js, head) {
		if strings.HasPrefix(message.item.Topic, family) &&
			(message.item.EventID == firstEvent || message.item.EventID == secondEvent) {
			t.Fatalf("the stream already holds %s on %s at sequence %d before the replacement started",
				message.item.EventID, message.item.Topic, message.seq)
		}
	}
	preTaken := watcher.takenComments()
	for _, comment := range []struct {
		name, id string
	}{{"comment 1", first.commentID}, {"comment 2", second.commentID}} {
		if frame, ok := preTaken[comment.id]; ok {
			t.Fatalf("the watching session already received %s (%s) before the replacement started", comment.name, frame.event)
		}
	}

	restarted = pair.startProcess(t, nil)
	restarted.waitHealthy(t)
	healthy := time.Now()
	t.Logf("the restarted process was healthy %v after the kill", healthy.Sub(killedAt).Round(time.Millisecond))

	published := map[string]time.Time{}
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "both comments marked published and taken by the session following the issue", func() (string, bool) {
		if hasExited(restarted) {
			t.Fatalf("the restarted process exited before both comments were published and taken")
		}
		for _, event := range []string{firstEvent, secondEvent} {
			at, ok, err := eventPublishedAt(reading, pair.database, event)
			if err != nil {
				failOnAnswer(t, err)
				return err.Error(), false
			}
			if ok {
				published[event] = at
			}
		}
		taken := watcher.takenComments()
		_, hasFirst := taken[first.commentID]
		_, hasSecond := taken[second.commentID]
		if len(published) == 2 && hasFirst && hasSecond {
			return "", true
		}
		return fmt.Sprintf("published=%d takenFirst=%v takenSecond=%v", len(published), hasFirst, hasSecond), false
	})

	sequences := map[string]uint64{}
	for _, message := range readStreamMessagesFrom(t, js, head) {
		if _, seen := sequences[message.item.EventID]; !seen && strings.HasPrefix(message.item.Topic, family) {
			sequences[message.item.EventID] = message.seq
		}
	}
	firstSeq, secondSeq := sequences[firstEvent], sequences[secondEvent]
	t.Logf("on the issue's topic family the stream holds comment 1 (%s) at sequence %d and comment 2 (%s) at %d",
		firstEvent, firstSeq, secondEvent, secondSeq)
	switch {
	case firstSeq == 0 || secondSeq == 0:
		t.Errorf("the stream does not hold both comments on the issue's topic family: comment 1 at sequence %d, comment 2 at %d", firstSeq, secondSeq)
	case secondSeq < firstSeq:
		t.Errorf("the stream holds comment 2 at sequence %d and comment 1 at %d: the restarted process published the issue's comments out of the order they were written",
			secondSeq, firstSeq)
	}

	taken := watcher.takenComments()
	firstTaken, secondTaken := taken[first.commentID], taken[second.commentID]
	if !secondTaken.at.After(firstTaken.at) {
		t.Errorf("the session following the issue took comment 2 (%s) %v after the restarted process was healthy and comment 1 (%s) %v after: want comment 1 first",
			secondEvent, secondTaken.at.Sub(healthy).Round(time.Millisecond), firstEvent, firstTaken.at.Sub(healthy).Round(time.Millisecond))
	}
	watcher.requireInOrder(t)

	for _, comment := range []struct {
		name, event string
	}{{"comment 1", firstEvent}, {"comment 2", secondEvent}} {
		after := published[comment.event].Sub(healthy)
		t.Logf("%s (%s) was marked published %v after the restarted process was healthy", comment.name, comment.event, after.Round(time.Millisecond))
		if after > restartedPublishesWithin {
			t.Errorf("%s (%s) was marked published %v after the restarted process was healthy, past the %v bound",
				comment.name, comment.event, after.Round(time.Millisecond), restartedPublishesWithin)
		}
	}
	requireStoredComments(t, js, head, pair.database, key, 2)
}

func commentEventID(t *testing.T, database *store.Store, commentID string) string {
	t.Helper()
	var row int64
	if err := database.Pool.QueryRow(context.Background(),
		`select id from events where type = 'comment.created' and payload ->> 'id' = $1`, commentID).Scan(&row); err != nil {
		t.Fatalf("read the event row of comment %s: %v", commentID, err)
	}
	return fmt.Sprintf("dispatch-%d", row)
}

func eventPublishedAt(ctx context.Context, database *store.Store, eventID string) (time.Time, bool, error) {
	row, err := strconv.ParseInt(strings.TrimPrefix(eventID, "dispatch-"), 10, 64)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the event row of event id %q: %w", eventID, err)
	}
	var published *time.Time
	if err := database.Pool.QueryRow(ctx,
		`select published_at from event_delivery where id = $1`, row).Scan(&published); err != nil {
		return time.Time{}, false, fmt.Errorf("read event %s's published_at: %w", eventID, err)
	}
	if published == nil {
		return time.Time{}, false, nil
	}
	return *published, true, nil
}
