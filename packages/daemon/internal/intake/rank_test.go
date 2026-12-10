package intake

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestDecodeProjectUpdatedRankOrder(t *testing.T) {
	t.Parallel()
	update := ProjectUpdated{Project: "CAPTURE", Seq: 6}
	for _, tc := range []struct {
		name    string
		typ     string
		payload string
		want    Fact
	}{
		{"setting", "project.updated", `{"key":"CAPTURE","rank_order":"board_rank_alone"}`, update},
		{"older Dispatch", "project.updated", `{"key":"CAPTURE"}`, update},
		{"unknown", "project.updated", `{"rank_order":"something_else"}`, update},
		{"null", "project.updated", `{"rank_order":null}`, update},
		{"other type", "project.created", `{"rank_order":"something_else"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := envelopeJSON(t, "dispatch-206", "dispatch", fmt.Sprintf(`{"id":206,"project":"CAPTURE","seq":6,"type":%q,"payload":%s}`, tc.typ, tc.payload))
			got, err := decodeMessage("notifications.dispatch.project.CAPTURE."+tc.typ, "CAPTURE", nil, data, nil)
			if err != nil || !reflect.DeepEqual(got.Fact, tc.want) {
				t.Fatalf("decodeMessage = %v, %v, want %v and no error", got.Fact, err, tc.want)
			}
			if tc.want != nil && (got.EventID != "rank:CAPTURE:dispatch-206" || got.Source != "dispatch") {
				t.Errorf("decoded event = %s/%s, want dispatch/rank:CAPTURE:dispatch-206", got.Source, got.EventID)
			}
		})
	}
}

func TestDecodeOnlyWatchedForeignIssues(t *testing.T) {
	t.Parallel()
	const payload = `{"id":301,"issue_key":"OTHER-7","project":"OTHER","seq":31,"type":"issue.updated","payload":{"key":"OTHER-7","status":"todo","blocked_by":["CAPTURE-3"],"labels":123,"resolved_repo":false}}`
	data := envelopeJSON(t, "dispatch-301", "dispatch", payload)
	const subject = "notifications.dispatch.issue.OTHER.OTHER-7.issue.updated"
	for _, watched := range []bool{false, true} {
		calls := 0
		got, err := decodeMessage(subject, "CAPTURE", nil, data, func(key string, blockers []string) bool {
			calls++
			if key != "OTHER-7" || !slices.Equal(blockers, []string{"CAPTURE-3"}) {
				t.Errorf("RankWatch = %q, %v, want OTHER-7 and CAPTURE-3", key, blockers)
			}
			return watched
		})
		var want Fact
		eventID := ""
		if watched {
			want, eventID = ForeignIssue{Key: "OTHER-7", Seq: 31, Status: "todo", Blockers: []string{"CAPTURE-3"}}, "rank:CAPTURE:dispatch-301"
		}
		if err != nil || calls != 1 || got.EventID != eventID || !reflect.DeepEqual(got.Fact, want) {
			t.Errorf("watched %t: decoded %+v, calls %d, error %v; want %v and one call", watched, got, calls, err, want)
		}
	}
	// Another project's message is never this daemon's give-up: one that does not decode is no
	// fact, with or without the watch.
	for _, watch := range []func(string, []string) bool{nil, func(string, []string) bool { return true }} {
		if got, err := decodeMessage(subject, "CAPTURE", nil, []byte("not an envelope"), watch); err != nil || got.Fact != nil {
			t.Errorf("watch %t: decoded %+v, %v, want no fact and no error", watch != nil, got, err)
		}
	}
}

// A project's update and another project's watched issue event are applied by every daemon that
// hears them, and the processed events of the daemons of one database share one table, so each
// daemon's fact is recorded under an id of its own: the first daemon to apply the event does not
// make it a duplicate for the next. Control: with Dispatch's own id kept, the second decode below
// names the same id as the first.
func TestARankInputIsProcessedOncePerDaemon(t *testing.T) {
	t.Parallel()
	update := envelopeJSON(t, "dispatch-406", "dispatch", `{"id":406,"project":"SHARED","seq":9,"type":"project.updated","payload":{"key":"SHARED"}}`)
	issue := envelopeJSON(t, "dispatch-407", "dispatch",
		`{"id":407,"issue_key":"SHARED-2","project":"SHARED","seq":12,"type":"issue.updated","payload":{"key":"SHARED-2","status":"todo","blocked_by":[]}}`)
	watch := func(string, []string) bool { return true }
	ids := map[string]string{}
	for _, daemon := range []string{"ALPHA", "BETA"} {
		heard, err := decodeMessage("notifications.dispatch.project.SHARED.project.updated", daemon, nil, update, watch)
		if err != nil || heard.Fact == nil {
			t.Fatalf("%s decoded the project update to %+v, %v; want a fact", daemon, heard, err)
		}
		foreign, err := decodeMessage("notifications.dispatch.issue.SHARED.SHARED-2.issue.updated", daemon, nil, issue, watch)
		if err != nil || foreign.Fact == nil {
			t.Fatalf("%s decoded the issue event to %+v, %v; want a fact", daemon, foreign, err)
		}
		for _, id := range []string{heard.EventID, foreign.EventID} {
			if other, seen := ids[id]; seen {
				t.Errorf("%s and %s record a rank input under one processed-event id %q", other, daemon, id)
			}
			ids[id] = daemon
		}
	}
}

func TestRankProjectFiltersKeepAnIssueOnlyDurablesPosition(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	ctx := testwait.Context(t)
	spec := consumerSpec(&lockedBuffer{})
	// The window is the test's hang guard, so excluded-message delivery counts cannot include a
	// redelivery before the test ends.
	spec.AckWait = testwait.Remaining(t)
	name := dispatchConsumerName(spec.Project)
	old, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: name, FilterSubject: "notifications.dispatch.issue.>",
		AckPolicy: jetstream.AckExplicitPolicy, AckWait: spec.AckWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	first := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	batch, err := old.Fetch(1, jetstream.FetchMaxWait(testwait.Remaining(t)))
	if err != nil {
		t.Fatal(err)
	}
	message := testwait.Receive(t, "the original consumer's message", batch.Messages())
	if message == nil {
		t.Fatalf("the original consumer's fetch returned no message: %v", batch.Error())
	}
	if err := message.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	last := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))

	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatalf("upgrade the issue-only consumer: %v", err)
	}
	check := func() {
		t.Helper()
		info := consumerInfo(t, stream, name)
		if info.Delivered.Stream != first.Sequence || info.AckFloor.Stream != first.Sequence || info.NumPending != 1 {
			t.Fatalf("cursor = %v, floor = %v, pending = %d; want delivered and acknowledged through %d, with stream sequence %d pending",
				info.Delivered, info.AckFloor, info.NumPending, first.Sequence, last.Sequence)
		}
	}
	check()
	if err := consumers.SetRankProjects(ctx, []string{"OTHER", spec.Project, "ALPHA", "OTHER"}); err != nil {
		t.Fatal(err)
	}
	check()

	var mu sync.Mutex
	var facts []string
	var updates []ProjectUpdated
	stop := runConsumers(t, consumers, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		facts = append(facts, fmt.Sprintf("%T", fact))
		if update, ok := fact.(ProjectUpdated); ok {
			updates = append(updates, update)
		}
		return Result{}, nil
	}))
	defer stop()
	projectUpdate := func(id int, project string) *jetstream.PubAck {
		data := envelopeJSON(t, fmt.Sprintf("dispatch-%d", id), "dispatch", fmt.Sprintf(
			`{"id":%d,"project":%q,"seq":%d,"type":"project.updated","payload":{"key":%q}}`, id, project, id, project))
		return publish(t, js, "notifications.dispatch.project."+project+".project.updated", data)
	}
	defaultAssignee := envelopeJSON(t, "dispatch-80", "dispatch",
		`{"id":80,"project":"CAPTURE","seq":8,"type":"settings.project_default_assignee.updated","created_at":"2026-10-16T18:00:00Z","payload":{"project":"CAPTURE","assignee":"smoke"}}`)
	publish(t, js, defaultAssigneeSubject(spec.Project), defaultAssignee)
	projectUpdate(81, "ALPHA")
	projectUpdate(82, "OTHER")
	projectUpdate(83, "UNWATCHED")
	last = projectUpdate(84, spec.Project)
	assertAcknowledgedThrough(t, stream, name, last)

	before := consumerInfo(t, stream, name)
	if err := consumers.SetRankProjects(ctx, nil); err != nil {
		t.Fatal(err)
	}
	after := consumerInfo(t, stream, name)
	if after.Delivered.Stream != before.Delivered.Stream || after.Delivered.Consumer != before.Delivered.Consumer ||
		after.AckFloor.Stream != before.AckFloor.Stream || after.AckFloor.Consumer != before.AckFloor.Consumer || after.NumPending != 0 {
		t.Fatalf("removing rank projects changed the cursor: before %+v, after %+v", before, after)
	}
	projectUpdate(85, "ALPHA")
	projectUpdate(86, "OTHER")
	last = projectUpdate(87, spec.Project)
	assertAcknowledgedThrough(t, stream, name, last)
	if info := consumerInfo(t, stream, name); info.Delivered.Consumer != 7 {
		t.Fatalf("the consumer delivered %d messages, want the original acknowledged issue, its backlog, the default assignee, two watched projects and two own-project updates", info.Delivered.Consumer)
	}
	mu.Lock()
	defer mu.Unlock()
	wantFacts := []string{"intake.DispatchIssue", "intake.DispatchDefaultAssignee", "intake.ProjectUpdated", "intake.ProjectUpdated", "intake.ProjectUpdated", "intake.ProjectUpdated"}
	if !reflect.DeepEqual(facts, wantFacts) {
		t.Fatalf("applied facts = %v, want the backlog, own default assignee and watched project updates %v", facts, wantFacts)
	}
	wantUpdates := []ProjectUpdated{{Project: "ALPHA", Seq: 81}, {Project: "OTHER", Seq: 82}, {Project: spec.Project, Seq: 84}, {Project: spec.Project, Seq: 87}}
	if !reflect.DeepEqual(updates, wantUpdates) {
		t.Fatalf("project updates = %+v, want %+v, with removed and unwatched projects excluded", updates, wantUpdates)
	}
}
