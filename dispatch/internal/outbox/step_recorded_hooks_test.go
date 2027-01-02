//go:build testhooks

package outbox

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

const recordOwner = "4c3b2a1d-5f6e-4b7a-9d8c-9f0e1a2b3c4d"

func writeRecordedRun(t *testing.T, handler http.Handler) {
	t.Helper()
	start := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	step := func(more map[string]any) map[string]any {
		body := map[string]any{
			"task": "default", "step": 3, "kind": "step", "role": "tester", "type": "testing", "generation": 1,
		}
		for key, value := range more {
			body[key] = value
		}
		return body
	}
	plan := "/api/v1/issues/" + recordIssueKey + "/plans/" + recordPlanID
	run := "/api/v1/issues/" + recordIssueKey + "/steps/" + recordStepID
	recordWrite(t, handler, plan, map[string]any{
		"generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer", "tester", "reviewer"}}},
	})
	recordWrite(t, handler, run, step(map[string]any{"agent": "legion-tt-tt-1-tester", "started_at": start}))
	recordWrite(t, handler, run, step(map[string]any{
		"result": "failed", "ended_at": start.Add(25 * time.Minute), "returned_to": 1, "model": "anthropic/claude-opus-5",
	}))
	recordWrite(t, handler, plan, map[string]any{
		"generation": 1, "source": "owner", "artifact_id": recordOwner, "version": 2,
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "tester"}}},
	})
}

func TestAMilestoneRecordGoesOutQuietOnItsRecordSubjectAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, subscriber, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	broker := events.NewBroker()
	route := "role:tester"
	seedIssue(t, database, recordIssueKey, &route)
	const subject = "notifications.dispatch.record.TT.TT-1.milestone.recorded"
	messages := subscribe(t, subscriber, subject)
	payload := model.MilestoneRecordedEventPayload{Issue: recordIssueKey, ID: "first-eval"}
	event := appendEvent(t, database, broker, model.MilestoneRecorded.New(model.Event{}, model.Actor{Kind: "user", ID: "alice"}, payload))

	holding(t, Deps{Store: database, Publisher: client, Broker: broker}).scan(t.Context(), unfenced{})
	published := readEventRow(t, database, event.ID)
	if published.publishedAt == nil || !slices.Equal(published.destinations, []string{subject}) {
		t.Fatalf("milestone event %d published at %v to %v, want %s alone", event.ID, published.publishedAt, published.destinations, subject)
	}
	stream, err := client.JS().StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the notifications stream: %v", err)
	}
	if stream.State.Msgs != 1 {
		t.Fatalf("the notifications stream holds %d messages, want only the milestone record", stream.State.Msgs)
	}
	message := testwait.Receive(t, subject, messages)
	var envelope contracts.Envelope
	if err := json.Unmarshal(message.Data, &envelope); err != nil {
		t.Fatal(err)
	}
	var carried struct {
		Issue   string                              `json:"issue_key"`
		Project string                              `json:"project"`
		Type    string                              `json:"type"`
		Quiet   bool                                `json:"quiet"`
		Payload model.MilestoneRecordedEventPayload `json:"payload"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &carried); err != nil {
		t.Fatal(err)
	}
	if message.Subject != subject || envelope.Topic != subject || sourceEventID(t, envelope) != event.ID ||
		carried.Issue != recordIssueKey || carried.Project != "TT" || carried.Type != "milestone.recorded" || !carried.Quiet || carried.Payload != payload {
		t.Errorf("milestone envelope on %s = %+v carrying %+v", message.Subject, envelope, carried)
	}
}

func TestAStepRecordedGoesOutQuietOnItsRecordSubjectAlone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	broker := events.NewBroker()
	route := "role:tester"
	seedIssue(t, database, recordIssueKey, &route)
	if _, err := database.Pool.Exec(ctx, `update issues set claimed_by = '{"kind":"session","id":"claimant"}', claimed_at = now() where key = $1`,
		recordIssueKey); err != nil {
		t.Fatalf("claim %s: %v", recordIssueKey, err)
	}
	writeRecordedRun(t, answerRoute(t, database, broker))
	recorded := recordRowsOf(t, database, recordIssueKey)
	wantTypes := []string{"plan.recorded", "step.recorded", "step.recorded", "plan.recorded"}
	if len(recorded) != len(wantTypes) {
		t.Fatalf("the run's writes appended %d record events, want %d", len(recorded), len(wantTypes))
	}

	holding(t, Deps{Store: database, Publisher: client, Broker: broker}).scan(ctx, unfenced{})
	for index, row := range recorded {
		if row.typ != wantTypes[index] || row.issue != nil || row.seq != 0 {
			t.Fatalf("record event %d is a %s of issue %v at seq %d, want a %s no issue owns at seq 0",
				row.id, row.typ, row.issue, row.seq, wantTypes[index])
		}
		published := readEventRow(t, database, row.id)
		want := []string{contracts.DispatchRecordSubject("TT", recordIssueKey, row.typ)}
		if row.typ == model.PlanRecordedEventType {
			// A plan's record also wakes the plan's own issue, whose daemon follows no record subject.
			want = append(want, contracts.DispatchIssueSubject("TT", recordIssueKey, report.TaskDependencyChangedEvent))
		}
		if published.publishedAt == nil ||
			!slices.Equal(slices.Sorted(slices.Values(published.destinations)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("record event %d has published_at %v and published_destinations %v, want it published to %v alone",
				row.id, published.publishedAt, published.destinations, want)
		}
	}

	js := client.JS()
	issueConsumer, err := js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable: "record-issue", FilterSubject: "notifications.dispatch.issue.>", AckPolicy: natsgo.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("create the issue consumer: %v", err)
	}
	var plans []int64
	for _, row := range recorded {
		if row.typ == model.PlanRecordedEventType {
			plans = append(plans, row.id)
		}
	}
	if issueConsumer.NumPending != uint64(len(plans)) {
		t.Fatalf("the issue subjects hold %d messages, want %d: a record goes out on its record subject alone, and a plan's record wakes its own issue besides",
			issueConsumer.NumPending, len(plans))
	}
	issueSub, err := js.PullSubscribe("notifications.dispatch.issue.>", "record-issue", natsgo.Bind(testnatsstream.NotificationsStream, "record-issue"))
	if err != nil {
		t.Fatalf("bind to the issue consumer: %v", err)
	}
	t.Cleanup(func() { _ = issueSub.Unsubscribe() })
	wakes, err := issueSub.Fetch(len(plans), natsgo.Context(ctx))
	if err != nil || len(wakes) != len(plans) {
		t.Fatalf("fetched %d issue messages, want %d: %v", len(wakes), len(plans), err)
	}
	wakeSubject := contracts.DispatchIssueSubject("TT", recordIssueKey, report.TaskDependencyChangedEvent)
	var woke []int64
	for _, message := range wakes {
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatalf("decode %s: %v", message.Subject, err)
		}
		var wake report.TaskDependencyWake
		if err := json.Unmarshal([]byte(envelope.Payload), &wake); err != nil {
			t.Fatalf("decode the wake on %s: %v", message.Subject, err)
		}
		id := sourceEventID(t, envelope)
		eventID := "dispatch-" + strconv.FormatInt(id, 10)
		if message.Subject != wakeSubject || envelope.Topic != wakeSubject || envelope.EventID != eventID ||
			envelope.DedupeKey != eventID+":dependency:"+recordIssueKey ||
			wake != report.NewTaskDependencyWake(id, recordIssueKey, "TT") {
			t.Fatalf("the issue message on %s is %+v carrying %+v, want the wake of %s in project TT for its plan event",
				message.Subject, envelope, wake, recordIssueKey)
		}
		woke = append(woke, id)
	}
	slices.Sort(woke)
	if !slices.Equal(woke, plans) {
		t.Fatalf("the issue subjects hold wakes of events %v, want one for each plan event %v", woke, plans)
	}
	if _, err := js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable: "record-family", FilterSubject: "notifications.dispatch.record.>", AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create the record consumer: %v", err)
	}
	sub, err := js.PullSubscribe("notifications.dispatch.record.>", "record-family", natsgo.Bind(testnatsstream.NotificationsStream, "record-family"))
	if err != nil {
		t.Fatalf("bind to the record consumer: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	messages, err := sub.Fetch(len(recorded), natsgo.Context(ctx))
	if err != nil || len(messages) != len(recorded) {
		t.Fatalf("fetched %d record messages, want %d: %v", len(messages), len(recorded), err)
	}
	captured := map[string][]json.RawMessage{}
	for index, message := range messages {
		row := recorded[index]
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatalf("decode %s: %v", message.Subject, err)
		}
		if want := contracts.DispatchRecordSubject("TT", recordIssueKey, row.typ); message.Subject != want || sourceEventID(t, envelope) != row.id {
			t.Fatalf("record message %d is %s of event %s, want %s of event %d", index, message.Subject, envelope.SourceEventID, want, row.id)
		}
		var published struct {
			ID       int64           `json:"id"`
			IssueKey *string         `json:"issue_key"`
			Project  string          `json:"project"`
			Seq      int             `json:"seq"`
			Type     string          `json:"type"`
			Notify   bool            `json:"notify"`
			Quiet    bool            `json:"quiet"`
			Payload  json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &published); err != nil {
			t.Fatalf("decode the event of %s: %v", message.Subject, err)
		}
		if published.ID != row.id || published.IssueKey == nil || *published.IssueKey != recordIssueKey ||
			published.Project != "TT" || published.Seq != 0 || published.Type != row.typ || published.Notify || !published.Quiet {
			t.Fatalf("the event on %s is %+v, want event %d, a quiet %s of issue %s in project TT at seq 0 that notifies nobody",
				message.Subject, published, row.id, row.typ, recordIssueKey)
		}
		var carried model.Event
		if err := json.Unmarshal([]byte(envelope.Payload), &carried); err != nil {
			t.Fatalf("decode the event of %s as a model.Event: %v", message.Subject, err)
		}
		if carried.Payload, err = model.DecodeEventPayload(carried.Type, published.Payload); err != nil {
			t.Fatalf("decode the payload of %s: %v", message.Subject, err)
		}
		rebuilt, subjects, err := Envelope(carried, "")
		if err != nil || !reflect.DeepEqual(rebuilt, envelope) || !slices.Equal(subjects, []string{message.Subject}) {
			t.Fatalf("Envelope of the event on %s answers %+v (%v) on %v, want the envelope published, %+v, on %s alone",
				message.Subject, rebuilt, err, subjects, envelope, message.Subject)
		}
		captured[row.typ] = append(captured[row.typ], json.RawMessage(envelope.Payload))
		if index != 2 {
			continue
		}
		if summary := recordIssueKey + " step recorded: tester step 3 failed, back to step 1"; envelope.PayloadSummary != summary {
			t.Fatalf("the end's summary is %q, want %q", envelope.PayloadSummary, summary)
		}
		var run model.StepRecordedEventPayload
		if err := json.Unmarshal(published.Payload, &run); err != nil {
			t.Fatalf("decode the end's record: %v", err)
		}
		if run.ID != recordStepID || run.Issue != recordIssueKey || run.Result != "failed" || run.ReturnedTo == nil ||
			*run.ReturnedTo != 1 || run.Role != "tester" || run.Step != 3 || run.Attempt != 1 ||
			!slices.Contains(run.Changed, workflowstore.AttributeResult) || !slices.Contains(run.Changed, workflowstore.AttributeReturnedTo) {
			t.Fatalf("the end carries %+v, want run %s of %s: the tester's step 3, attempt 1, failed back to step 1", run, recordStepID, recordIssueKey)
		}
	}
	for _, fixture := range []struct{ name, typ string }{
		{"step-recorded.json", "step.recorded"},
		{"plan-recorded.json", "plan.recorded"},
	} {
		holdRecordFixture(t, fixture.name, captured[fixture.typ])
	}
}

func holdRecordFixture(t *testing.T, name string, captured []json.RawMessage) {
	t.Helper()
	path := filepath.Join(recordFixtures, name)
	if *update {
		written, err := json.MarshalIndent(captured, "", "  ")
		if err != nil {
			t.Fatalf("encode %s: %v", name, err)
		}
		if err := os.WriteFile(path, append(written, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		return
	}
	committed, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var want, got []map[string]any
	if err := json.Unmarshal(committed, &want); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	for _, event := range captured {
		var decoded map[string]any
		if err := json.Unmarshal(event, &decoded); err != nil {
			t.Fatalf("decode a captured event of %s: %v", name, err)
		}
		got = append(got, decoded)
	}
	for _, events := range [][]map[string]any{want, got} {
		for _, event := range events {
			delete(event, "id")
			delete(event, "created_at")
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the events published differ from %s but for their ids and times; rewrite it with -update:\ngot  %v\nwant %v", path, got, want)
	}
}
