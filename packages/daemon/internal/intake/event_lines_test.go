package intake

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The intake writes one envoy.durable_ack line for each answer it sends on its legion-go-PROJECT-*
// durables, run in process as TestAWatchedRunsAlertWithNoTopicIsAcknowledgedAndGivesNothingUp
// runs it: an applied Dispatch fact's acknowledgement and a watched run's on the GitHub durable,
// the nak of a Dispatch fact whose handler fails, and that fact's give-up at its second delivery,
// which the server takes as a term and which writes one give_up line and no term line. Each line
// names the durable's logical name, the stream sequence, the subject's family and the delivery
// count. A CONSUMER.INFO of a missing consumer writes one envoy.jetstream_api_error line, and no
// other line of that kind is written while it runs: a line names no consumer, and the start's own
// lookups of the durables it creates answer 10014 too. Every line carries the daemon's stamp, its
// lifetime start among it, the line numbers run from 1 with no gap, and a mark after the last of
// them names the number before it. On fresh names, where the consumer the server holds has a
// fresh name of its own, an acknowledgement's line names the logical name, not that one.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheIntakeWritesOneLineForEachAnswerItSends(t *testing.T) {
	t.Run("on fixed names", answerLinesOnFixedNames)
	t.Run("on fresh names", answerLinesOnFreshNames)
}

// A daemon on fresh names that recreates its GitHub durable at a saved stream sequence first reads
// the info of ENVOY_NOTIFICATIONS, to learn whether the stream still holds that sequence. That
// read's answer writes its own envoy.jetstream_api_error line, of family STREAM.INFO and caller
// durableNames.create, and no create follows it: here the server holds no such stream, so it
// answers 10059.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheGitHubRecreateWritesTheLineOfItsStreamRead(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Daemon, "CAPTURE", time.Hour)
	pool := migratedPool(t)
	js := testnats.JetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	spec.GitHubGap = func(context.Context) error { return nil }
	d, err := newDurableNames(js, pool, spec, &remadeFailures{})
	if err != nil {
		t.Fatalf("the daemon's creator: %v", err)
	}
	defer d.close()
	github := githubConsumerName(spec.Project)
	create := d.create(jetstream.ConsumerConfig{Durable: github, AckPolicy: jetstream.AckExplicitPolicy})
	if _, err := create(testwait.Context(t), consumernames.FreshName(github), consumernames.Start{Seq: 5}); !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Fatalf("the recreate of %s at stream sequence 5 on a server with no %s = %v, want %v", github, notificationStream, err, jetstream.ErrStreamNotFound)
	}
	var written []map[string]any
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.jetstream_api_error" {
			written = append(written, entry)
		}
	}
	if len(written) != 1 || written[0]["family"] != "STREAM.INFO" || written[0]["code"] != float64(10059) || written[0]["caller"] != "durableNames.create" {
		t.Fatalf("the recreate wrote the API error lines %v, want one of family STREAM.INFO, code 10059 and caller durableNames.create", written)
	}
}

func answerLinesOnFreshNames(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Daemon, "CAPTURE", time.Hour)
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
	spec.AckWait = testwait.Remaining(t)
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers on fresh names: %v", err)
	}
	t.Cleanup(consumers.Close)
	stop := runConsumers(t, consumers, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, nil }))

	dispatch := dispatchConsumerName(spec.Project)
	physical := currentName(t, pool, dispatch)
	if physical == dispatch {
		t.Fatalf("on fresh names %s's consumer is %s, its logical name, so the row tests nothing", dispatch, physical)
	}
	applied := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, physical, applied)
	stop()

	var acks []map[string]any
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.durable_ack" && entry["stream_seq"] == float64(applied.Sequence) {
			acks = append(acks, entry)
		}
	}
	if len(acks) != 1 || acks[0]["durable"] != dispatch || acks[0]["outcome"] != "ack" || acks[0]["delivery_count"] != float64(1) {
		t.Fatalf("the acknowledgement of stream sequence %d through %s wrote the lines %v, want one ack line at delivery 1 naming the logical name %s", applied.Sequence, physical, acks, dispatch)
	}
}

func answerLinesOnFixedNames(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Daemon, "CAPTURE", 20*time.Millisecond)
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
	spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
	spec.AckWait = testwait.Remaining(t)
	spec.WatchedWorkflows = []config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}},
	}
	handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		if issue, ok := fact.(DispatchIssue); ok && issue.Key == "CAPTURE-3" {
			return Result{}, errAlwaysFails
		}
		return Result{}, nil
	})
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	stop := runConsumers(t, consumers, handler)

	dispatch, github := dispatchConsumerName(spec.Project), githubConsumerName(spec.Project)
	applied := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	run := publish(t, js, "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule",
		watchedRunEnvelope(t, "watched-run-succeeded", map[string]any{
			"repo": "acme/gadgets", "path": ".github/workflows/nightly.yaml", "event": "schedule", "conclusion": "success", "run_id": "71"}))
	failing := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	waitGivenUp(t, pool, dispatch, failing.Sequence)
	assertAcknowledgedThrough(t, stream, dispatch, failing)
	assertAcknowledgedThrough(t, stream, github, run)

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

	type answer struct {
		durable, family, outcome string
		seq, delivered           uint64
	}
	want := []answer{
		{dispatch, "dispatch", "ack", applied.Sequence, 1},
		{github, "github", "ack", run.Sequence, 1},
		{dispatch, "dispatch", "nak", failing.Sequence, 1},
		{dispatch, "dispatch", "give_up", failing.Sequence, 2},
	}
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

	var got []answer
	for _, entry := range events {
		if entry["event"] == "envoy.durable_ack" {
			got = append(got, answer{durable: fmt.Sprint(entry["durable"]), family: fmt.Sprint(entry["subject_family"]), outcome: fmt.Sprint(entry["outcome"]),
				seq: uint64(entry["stream_seq"].(float64)), delivered: uint64(entry["delivery_count"].(float64))})
		}
	}
	order := func(a, b answer) int {
		return strings.Compare(fmt.Sprint(a.seq, a.delivered, a.outcome, a.durable), fmt.Sprint(b.seq, b.delivered, b.outcome, b.durable))
	}
	slices.SortFunc(got, order)
	slices.SortFunc(want, order)
	if !slices.Equal(got, want) {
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
