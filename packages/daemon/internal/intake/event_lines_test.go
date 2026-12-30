package intake

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The intake writes one envoy.durable_ack line for each answer it sends on its legion-go-PROJECT-*
// durables, run in process: an applied Dispatch fact's acknowledgement, a listener wake's
// acknowledgement, the nak of a Dispatch fact whose handler fails, and that fact's give-up at its second delivery,
// which the server takes as a term, as its advisory of the terminated message shows, and which
// writes one give_up line and no term line. Each line names the durable's logical name, the
// stream sequence, the subject's family and the delivery count. A CONSUMER.INFO of a missing
// consumer writes one envoy.jetstream_api_error line, and no other line of that kind is written
// while it runs: a line names no consumer, and the start's own lookups of the durables it creates
// answer 10014 too. Every line carries the daemon's stamp, its lifetime start among it, the line
// numbers run from 1 with no gap, and a mark after the last of them names the number before it.
// On fresh names, where the consumer the server holds has a fresh name of its own, the lines of
// an acknowledgement, a nak and a give-up name the logical name, not that one.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheIntakeWritesOneLineForEachAnswerItSends(t *testing.T) {
	t.Run("on fixed names", answerLinesOnFixedNames)
	t.Run("on fresh names", answerLinesOnFreshNames)
}

// A missing notification stream is reported when the intake opens it and when a fresh wake
// consumer tries to recreate at its retained position. The first answer names STREAM.INFO
// and the second names CONSUMER.CREATE.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMissingStreamWritesTheLinesOfIntakeOpenAndWakeRecreate(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Daemon, "CAPTURE", time.Hour)
	pool := migratedPool(t)
	js := testnats.JetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	ctx := testwait.Context(t)
	if _, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec); !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Fatalf("OpenConsumers with no %s = %v, want %v", notificationStream, err, jetstream.ErrStreamNotFound)
	}
	d, err := newDurableNames(js, pool, spec, &remadeFailures{})
	if err != nil {
		t.Fatalf("the daemon's creator: %v", err)
	}
	defer d.close()
	wake := wakeConsumerName(spec.Project)
	create := d.create(jetstream.ConsumerConfig{Durable: wake, FilterSubject: legionWakeSubject, AckPolicy: jetstream.AckExplicitPolicy})
	if _, err := create(ctx, consumernames.FreshName(wake), consumernames.Start{Seq: 5}); !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Fatalf("the recreate of %s at stream sequence 5 on a server with no %s = %v, want %v", wake, notificationStream, err, jetstream.ErrStreamNotFound)
	}
	code := int(jetstream.JSErrCodeStreamNotFound)
	want := []eventlinetest.APIError{
		{Family: "STREAM.INFO", Code: code, Caller: "readNotificationStream"},
		{Family: "CONSUMER.CREATE", Code: code, Caller: "durableNames.create"},
	}
	if got := lines.APIErrors(t); !slices.Equal(got, want) {
		t.Fatalf("the missing stream wrote the API error lines %+v, want %+v", got, want)
	}
}

type goneAfterStreamRead struct{ jetstream.JetStream }

func (js goneAfterStreamRead) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := js.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return stream, js.DeleteStream(ctx, name)
}

// The read of the stream's deleted sequences asks for the stream's info a second time, and a stream
// that is gone by then writes one line for that answer.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestARefusedReadOfTheStreamsDeletedSequencesWritesOneLine(t *testing.T) {
	js, stream := testJetStream(t)
	ctx := testwait.Context(t)
	first := publish(t, js, "notifications.test.first", []byte("first")).Sequence
	deleted := publish(t, js, "notifications.test.deleted", []byte("deleted")).Sequence
	last := publish(t, js, "notifications.test.last", []byte("last")).Sequence
	if err := stream.DeleteMsg(ctx, deleted); err != nil {
		t.Fatalf("delete message %d: %v", deleted, err)
	}
	lines := eventlinetest.Install(t, eventline.Daemon, "CAPTURE", time.Hour)
	consumers := &Consumers{js: goneAfterStreamRead{js}}
	if _, err := consumers.taskStreamSequenceMissing(ctx, first, last); !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Fatalf("the read of a stream that is gone = %v, want %v", err, jetstream.ErrStreamNotFound)
	}
	want := []eventlinetest.APIError{{Family: "STREAM.INFO", Code: int(jetstream.JSErrCodeStreamNotFound), Caller: "readDeletedSequences"}}
	if got := lines.APIErrors(t); !slices.Equal(got, want) {
		t.Fatalf("the refused read wrote the API error lines %+v, want %+v", got, want)
	}
}

// A scoped daemon's consumers each read one filter. The acknowledgement of a project event the
// daemon does not follow and that of a private Dispatch event write one line each, with the lane's
// logical name and the family dispatch.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAScopedIntakeWritesOneLineForAnEventItSkipsAndForAPrivateOne(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Daemon, "CAPTURE", time.Hour)
	pool := migratedPool(t)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	spec := consumerSpec(&lockedBuffer{})
	spec.Scoped = true
	spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
	spec.AckWait = testwait.Remaining(t)
	stop := runConsumers(t, openIntake(t, js, pool, spec), handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, nil }))

	projectSubject, projectEvent := capturedProjectEnvelope(t)
	skipped := publish(t, js, projectSubject, projectEvent)
	private := publish(t, js, "private."+spec.Project+".notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	projects := consumernames.DaemonConsumerName(spec.Project, consumernames.DaemonProject)
	privates := consumernames.DaemonConsumerName(spec.Project, consumernames.DaemonPrivateDispatch)
	assertAcknowledgedThrough(t, stream, projects, skipped)
	assertAcknowledgedThrough(t, stream, privates, private)
	stop()

	want := sortedAnswerLines(
		answerLine{projects, "dispatch", "ack", skipped.Sequence, 1},
		answerLine{privates, "dispatch", "ack", private.Sequence, 1},
	)
	if got := answerLinesOf(lines.Entries(t)); !slices.Equal(got, want) {
		t.Errorf("the scoped intake wrote the answer lines %+v, want %+v", got, want)
	}
}

// Each of the two scoped reads asks again while an earlier probe still holds its probe's name, and
// each such answer of the server writes one line: every request to create the probe but the last,
// which makes it.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAScopedReadWritesALineForEachAnswerThatItsProbesNameIsTaken(t *testing.T) {
	const logical, filter = "legion-go-CAPTURE-dispatch", "notifications.dispatch.issue.>"
	for _, row := range []struct {
		caller, probe string
		read          func(context.Context, jetstream.JetStream, *jetstream.ConsumerInfo) (uint64, error)
	}{
		{"scopedReads.firstStoredAfter", logical + "-probe", func(ctx context.Context, js jetstream.JetStream, info *jetstream.ConsumerInfo) (uint64, error) {
			return new(scopedReads).firstStoredAfter(ctx, js, info, 0)
		}},
		{"leaderProbe", logical + "-probe-leader", func(ctx context.Context, js jetstream.JetStream, info *jetstream.ConsumerInfo) (uint64, error) {
			return new(scopedReads).lastStored(ctx, js, info)
		}},
	} {
		t.Run(row.caller, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Daemon, "CAPTURE", time.Hour)
			ctx := testwait.Context(t)
			js := testnats.JetStream(t)
			stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
			stored := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", []byte("the filter's one message"))
			if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
				Name: row.probe, Description: "an earlier probe", FilterSubject: filter,
				AckPolicy: jetstream.AckNonePolicy, InactiveThreshold: time.Minute,
			}); err != nil {
				t.Fatalf("create the earlier probe: %v", err)
			}
			creates, err := js.Conn().SubscribeSync("$JS.API.CONSUMER.CREATE." + notificationStream + "." + row.probe + ".>")
			if err != nil {
				t.Fatalf("watch the requests that create the probe: %v", err)
			}
			if err := js.Conn().FlushWithContext(ctx); err != nil {
				t.Fatalf("register the watch: %v", err)
			}
			type answer struct {
				seq uint64
				err error
			}
			answered := make(chan answer, 1)
			go func() {
				seq, err := row.read(ctx, js, &jetstream.ConsumerInfo{Name: logical, Stream: notificationStream, Config: jetstream.ConsumerConfig{FilterSubject: filter}})
				answered <- answer{seq, err}
			}()
			testwait.Eventually(t, "a line for the name that is taken", func() bool { return len(lines.APIErrors(t)) > 0 })
			if err := stream.DeleteConsumer(ctx, row.probe); err != nil {
				t.Fatalf("delete the earlier probe: %v", err)
			}
			if got := testwait.Receive(t, "the read's answer", answered); got.err != nil || got.seq != stored.Sequence {
				t.Fatalf("the read once the name was free = %+v, want message %d", got, stored.Sequence)
			}
			if err := js.Conn().FlushWithContext(ctx); err != nil {
				t.Fatalf("receive every watched request: %v", err)
			}
			requests, _, err := creates.Pending()
			if err != nil {
				t.Fatalf("count the watched requests: %v", err)
			}
			taken := eventlinetest.APIError{Family: "CONSUMER.CREATE", Caller: row.caller, Code: int(jetstream.JSErrCodeConsumerExists)}
			want := slices.Repeat([]eventlinetest.APIError{taken}, requests-1)
			if got := lines.APIErrors(t); !slices.Equal(got, want) {
				t.Errorf("%d requests to create the probe wrote the API error lines %+v, want %d of %+v", requests, got, len(want), taken)
			}
		})
	}
}

// The read that settles an update whose answer was lost writes the line of its own answer: one of
// family CONSUMER.INFO and caller writeEachTry. The open whose update it settles writes none for that
// answer, which was no answer to its update. The try that got no answer carries no code and writes none.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheReadThatSettlesALostUpdateWritesTheLineOfItsAnswer(t *testing.T) {
	unavailable := &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
	for _, row := range []struct {
		name    string
		answer  error
		code    int
		want    error
		updates int
	}{
		{name: "the consumer is gone, so the update is sent again", answer: jetstream.ErrConsumerNotFound, code: 10014, updates: 2},
		{name: "another error, which ends the open", answer: unavailable, code: 10008, want: unavailable, updates: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Daemon, "CAPTURE", time.Hour)
			clk := clocktest.New(time.Now())
			config := jetstream.ConsumerConfig{Durable: keptConsumerName("P"), FilterSubject: keptNoticeFilter("P"), AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Minute}
			stream := &silentStream{stored: &jetstream.ConsumerInfo{Config: config}, silentUpdates: 1, settling: row.answer}
			step, cancel := clock.WithShownTimeout(clk, context.Background(), 30*time.Second)
			defer cancel()
			got := openThroughSilence(t, step, clk, stream, config, 1)
			if !errors.Is(got.err, row.want) || stream.updates != row.updates {
				t.Errorf("the open = %v after %d updates, want %v after %d", got.err, stream.updates, row.want, row.updates)
			}
			want := []eventlinetest.APIError{{Family: "CONSUMER.INFO", Caller: "writeEachTry", Code: row.code}}
			if written := lines.APIErrors(t); !slices.Equal(written, want) {
				t.Errorf("the open wrote the API error lines %+v, want %+v", written, want)
			}
		})
	}
}

// A daemon with an issue worker offers it each notification of its own issues, and each kept role wake
// once the wake is applied. Each answer that the intake then sends writes one line: an
// acknowledgement where the worker settled the event, and a nak where the worker failed or did not
// take it, with the acknowledgement of the next delivery after it. A notification of the daemon's
// issue that names no event is acknowledged with one line and is not offered.
//
// This test and the two others of this file that compare the intake's answer lines set spec.AckWait to
// testwait.Remaining(t). In five runs of the three on a pod with 2 processors that built Go beside
// them, the slowest took 20.8 s and most took less than 3 s, far below the window.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAnEventForTheIssueWorkerWritesOneLineForEachAnswer(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Daemon, "CAPTURE", time.Hour)
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
	spec.AckWait = testwait.Remaining(t)
	dispatch, wake := dispatchConsumerName(spec.Project), wakeConsumerName(spec.Project)

	type firstOffer struct {
		taken bool
		err   error
	}
	var mu sync.Mutex
	first, offers := map[string]firstOffer{}, map[string]int{}
	spec.HandoffIssue = func(_ context.Context, hint IssueHint, done func(error)) bool {
		mu.Lock()
		offers[hint.Issue]++
		offer, isFirst := first[hint.Issue]
		delete(first, hint.Issue)
		mu.Unlock()
		if !isFirst {
			offer.taken = true
		}
		if offer.taken {
			done(offer.err)
		}
		return offer.taken
	}
	stop := startConsume(t, js, spec, pool, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, nil }))

	var want []answerLine
	wantOffers := map[string]int{}
	last := map[string]*jetstream.PubAck{}
	feed := newDispatchFeed()
	for i, row := range []struct {
		durable string
		offer   firstOffer
	}{
		{dispatch, firstOffer{taken: true}},
		{dispatch, firstOffer{taken: true, err: errAlwaysFails}},
		{dispatch, firstOffer{}},
		{wake, firstOffer{taken: true}},
		{wake, firstOffer{taken: true, err: errAlwaysFails}},
		{wake, firstOffer{}},
	} {
		number := 7101 + i
		issue := fmt.Sprintf("CAPTURE-%d", number)
		mu.Lock()
		first[issue] = row.offer
		mu.Unlock()
		family, subject, event := "dispatch", replayIssueSubject(issue), []byte(nil)
		if row.durable == wake {
			family, subject = "legion", legionWakeSubject
			event = envelopeJSON(t, "wake-"+issue, "envoy", fmt.Sprintf(`{"kind":%q,"role":"legion-capture-capture-%d-architect","at":%d,"kept":true}`, ListenerWakeRole, number, time.Now().UnixMilli()))
		} else {
			event = replayIssueEnvelope(t, feed, issue, int64(number))
		}
		sent := publish(t, js, subject, event)
		last[row.durable] = sent
		wantOffers[issue] = 1
		if row.offer.taken && row.offer.err == nil {
			want = append(want, answerLine{row.durable, family, "ack", sent.Sequence, 1})
			continue
		}
		wantOffers[issue] = 2
		want = append(want, answerLine{row.durable, family, "nak", sent.Sequence, 1}, answerLine{row.durable, family, "ack", sent.Sequence, 2})
	}
	last[dispatch] = publish(t, js, replayIssueSubject("CAPTURE-7100"), []byte(`{`))
	want = append(want, answerLine{dispatch, "dispatch", "ack", last[dispatch].Sequence, 1})
	for durable, sent := range last {
		assertAcknowledgedThrough(t, stream, durable, sent)
	}
	stop()

	if !maps.Equal(offers, wantOffers) {
		t.Errorf("the intake offered the worker each issue this many times: %v, want %v", offers, wantOffers)
	}
	if got := answerLinesOf(lines.Entries(t)); !slices.Equal(got, sortedAnswerLines(want...)) {
		t.Errorf("the intake wrote the answer lines %+v, want %+v", got, sortedAnswerLines(want...))
	}
}

func answerLinesOnFreshNames(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Daemon, "CAPTURE", time.Hour)
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	spec.GiveUpDeliveries, spec.GiveUpAfter = 2, time.Nanosecond
	spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
	spec.AckWait = testwait.Remaining(t)
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers on fresh names: %v", err)
	}
	t.Cleanup(consumers.Close)
	stop := runConsumers(t, consumers, handlerFunc(failsOnCAPTURE3))

	dispatch := dispatchConsumerName(spec.Project)
	wake := wakeConsumerName(spec.Project)
	physical := currentName(t, pool, dispatch)
	physicalWake := currentName(t, pool, wake)
	if physical == dispatch {
		t.Fatalf("on fresh names %s's consumer is %s, its logical name, so the row tests nothing", dispatch, physical)
	}
	if physicalWake == wake {
		t.Fatalf("on fresh names %s's consumer is %s, its logical name, so the row tests nothing", wake, physicalWake)
	}
	applied := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	woken := publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "wake-fresh-answer"))
	failing := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	waitGivenUp(t, pool, dispatch, failing.Sequence)
	assertAcknowledgedThrough(t, stream, physical, failing)
	assertAcknowledgedThrough(t, stream, physicalWake, woken)
	stop()

	want := sortedAnswerLines(
		answerLine{dispatch, "dispatch", "ack", applied.Sequence, 1},
		answerLine{wake, "legion", "ack", woken.Sequence, 1},
		answerLine{dispatch, "dispatch", "nak", failing.Sequence, 1},
		answerLine{dispatch, "dispatch", "give_up", failing.Sequence, 2},
	)
	if got := answerLinesOf(lines.Entries(t)); !slices.Equal(got, want) {
		t.Errorf("through %s and %s the intake wrote the answer lines %+v, want %+v: two acknowledgements, a nak and a give-up, each naming its logical consumer", physical, physicalWake, got, want)
	}
}

func answerLinesOnFixedNames(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Daemon, "CAPTURE", 20*time.Millisecond)
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
	spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
	spec.AckWait = testwait.Remaining(t)
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	stop := runConsumers(t, consumers, handlerFunc(failsOnCAPTURE3))

	dispatch, wake := dispatchConsumerName(spec.Project), wakeConsumerName(spec.Project)
	nextTerm := watchTerms(t, js, dispatch)
	applied := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	woken := publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "wake-fixed-answer"))
	failing := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	waitGivenUp(t, pool, dispatch, failing.Sequence)
	assertAcknowledgedThrough(t, stream, dispatch, failing)
	assertAcknowledgedThrough(t, stream, wake, woken)
	if term := nextTerm(); term.StreamSeq != failing.Sequence || term.Deliveries != 2 {
		t.Errorf("the first message %s terminated is %+v, want the given-up fact's, stream sequence %d at its delivery 2", dispatch, term, failing.Sequence)
	}

	const missing = "legion-go-CAPTURE-missing"
	before := len(lines.Entries(t))
	if _, err := consumers.consumerInfo(testwait.Context(t), missing); err == nil {
		t.Fatalf("the info of %s, which the stream does not hold, answered no error", missing)
	}
	var apiErrors []map[string]any
	for _, entry := range lines.Entries(t)[before:] {
		if entry["event"] == "envoy.jetstream_api_error" {
			apiErrors = append(apiErrors, entry)
		}
	}
	stop()

	want := sortedAnswerLines(
		answerLine{dispatch, "dispatch", "ack", applied.Sequence, 1},
		answerLine{wake, "legion", "ack", woken.Sequence, 1},
		answerLine{dispatch, "dispatch", "nak", failing.Sequence, 1},
		answerLine{dispatch, "dispatch", "give_up", failing.Sequence, 2},
	)
	var events []map[string]any
	last := testwait.Until(t, "a mark after every line the intake wrote", func() (map[string]any, bool) {
		events = lines.Entries(t)
		highest, mark := 0.0, map[string]any(nil)
		for _, entry := range events {
			line, _ := entry["line"].(float64)
			highest = max(highest, line)
			if entry["event"] == "envoy.mark" && (mark == nil || line > mark["line"].(float64)) {
				mark = entry
			}
		}
		return mark, mark != nil && mark["line"].(float64) == highest
	})

	if got := answerLinesOf(events); !slices.Equal(got, want) {
		t.Errorf("the intake wrote the answer lines %+v, want %+v: one line for each acknowledgement, nak and give-up, and no term line", got, want)
	}
	if len(apiErrors) != 1 || apiErrors[0]["family"] != "CONSUMER.INFO" || apiErrors[0]["code"] != float64(10014) || apiErrors[0]["caller"] != "fixedNaming.info" {
		t.Errorf("while it ran, the info of %s wrote the API error lines %v, want one of family CONSUMER.INFO, code 10014 and caller fixedNaming.info", missing, apiErrors)
	}

	hex := regexp.MustCompile(`^[0-9a-f]{32}$`)
	lifetime := events[0]["lifetime_id"]
	started, _ := events[0]["lifetime_start"].(string)
	numbers := make([]int, 0, len(events))
	for _, entry := range events {
		if entry["program"] != "daemon" || entry["replica"] != "CAPTURE" || entry["severity"] != "INFO" || entry["message"] != entry["event"] ||
			entry["lifetime_id"] != lifetime || entry["lifetime_start"] != started || !hex.MatchString(fmt.Sprint(lifetime)) || started == "" {
			t.Errorf("the line %v does not carry the daemon's stamp (program daemon, replica CAPTURE, lifetime %v started %v)", entry, lifetime, started)
		}
		numbers = append(numbers, int(entry["line"].(float64)))
	}
	slices.Sort(numbers)
	for i, number := range numbers {
		if number != i+1 {
			t.Fatalf("the lines are numbered %v, want 1 to %d with no gap", numbers, len(numbers))
		}
	}
	if last["last_line"] != last["line"].(float64)-1 {
		t.Errorf("the last mark %v names %v, want the number issued before it, %v", last, last["last_line"], last["line"].(float64)-1)
	}
}

func failsOnCAPTURE3(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
	if issue, ok := fact.(DispatchIssue); ok && issue.Key == "CAPTURE-3" {
		return Result{}, errAlwaysFails
	}
	return Result{}, nil
}

type answerLine struct {
	durable, family, outcome string
	seq, delivered           uint64
}

func answerLinesOf(entries []map[string]any) []answerLine {
	var lines []answerLine
	for _, entry := range entries {
		if entry["event"] == "envoy.durable_ack" {
			lines = append(lines, answerLine{durable: fmt.Sprint(entry["durable"]), family: fmt.Sprint(entry["subject_family"]), outcome: fmt.Sprint(entry["outcome"]),
				seq: uint64(entry["stream_seq"].(float64)), delivered: uint64(entry["delivery_count"].(float64))})
		}
	}
	return sortedAnswerLines(lines...)
}

func sortedAnswerLines(lines ...answerLine) []answerLine {
	return slices.SortedFunc(slices.Values(lines), func(a, b answerLine) int {
		return cmp.Or(cmp.Compare(a.seq, b.seq), cmp.Compare(a.delivered, b.delivered), strings.Compare(a.outcome, b.outcome), strings.Compare(a.durable, b.durable))
	})
}

type termAdvisory struct {
	StreamSeq  uint64 `json:"stream_seq"`
	Deliveries uint64 `json:"deliveries"`
}

func watchTerms(t *testing.T, js jetstream.JetStream, consumer string) func() termAdvisory {
	t.Helper()
	subject := "$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED." + notificationStream + "." + consumer
	terms, err := js.Conn().SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	if err := js.Conn().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", subject, err)
	}
	return func() termAdvisory {
		t.Helper()
		message, err := terms.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("no message of %s was terminated: no advisory came on %s: %v", consumer, subject, err)
		}
		var advisory termAdvisory
		if err := json.Unmarshal(message.Data, &advisory); err != nil {
			t.Fatalf("decode the advisory %s on %s: %v", message.Data, subject, err)
		}
		return advisory
	}
}
