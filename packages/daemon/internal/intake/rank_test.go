package intake

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAProjectUpdateDecodesDispatchsCommittedOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		typ     string
		payload string
		want    Fact
		refused bool
	}{
		{name: "rank order", typ: "project.updated",
			payload: `{"key":"CAPTURE","changed":["rank_order"],"rank_order":{"revision":3,"keys":["CAPTURE-9","CAPTURE-1"]}}`,
			want:    RankOrder{Project: "CAPTURE", Seq: 6, Revision: 3, Keys: []string{"CAPTURE-9", "CAPTURE-1"}}},
		{name: "no key placed", typ: "project.updated", payload: `{"key":"CAPTURE","rank_order":{"revision":4,"keys":[]}}`,
			want: RankOrder{Project: "CAPTURE", Seq: 6, Revision: 4, Keys: []string{}}},
		{name: "other type", typ: "project.created", payload: `{"key":"CAPTURE","rank_order":{"revision":3,"keys":["CAPTURE-1"]}}`},
		{name: "revision 0", typ: "project.updated", payload: `{"key":"CAPTURE","rank_order":{"revision":0,"keys":["CAPTURE-1"]}}`, refused: true},
		{name: "negative revision", typ: "project.updated", payload: `{"key":"CAPTURE","rank_order":{"revision":-1,"keys":["CAPTURE-1"]}}`, refused: true},
		{name: "null keys", typ: "project.updated", payload: `{"key":"CAPTURE","rank_order":{"revision":3,"keys":null}}`, refused: true},
		{name: "no keys", typ: "project.updated", payload: `{"key":"CAPTURE","rank_order":{"revision":3}}`, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := fmt.Sprintf(`{"id":206,"project":"CAPTURE","seq":6,"type":%q,"payload":%s}`, tc.typ, tc.payload)
			live, liveErr := decodeMessage("notifications.dispatch.project.CAPTURE."+tc.typ, "CAPTURE", envelopeJSON(t, "dispatch-206", "dispatch", event))
			stored, storedErr := decodeProjectReadBack("CAPTURE", []byte(event))
			if tc.refused {
				if liveErr == nil || live.Fact != nil || storedErr == nil || stored.fact != nil {
					t.Fatalf("%s decoded live to %#v, %v and read back to %#v, %v; want both refused", tc.payload, live.Fact, liveErr, stored.fact, storedErr)
				}
				return
			}
			if liveErr != nil || !reflect.DeepEqual(live.Fact, tc.want) {
				t.Fatalf("decoded live = %#v, %v; want %#v", live.Fact, liveErr, tc.want)
			}
			if storedErr != nil || !reflect.DeepEqual(stored.fact, tc.want) {
				t.Fatalf("read back = %#v, %v; want %#v", stored.fact, storedErr, tc.want)
			}
			if tc.want != nil && (live.Source != "dispatch" || live.EventID != "rank:CAPTURE:dispatch-206" || live.ProjectKey != "CAPTURE" || live.ClaimedSeq != 6) {
				t.Errorf("decoded delivery = %+v, want dispatch's event dispatch-206 of project CAPTURE at sequence 6", live)
			}
		})
	}
}

func TestDecodeProjectUpdatedRankOrder(t *testing.T) {
	t.Parallel()
	update := ProjectUpdated{Project: "CAPTURE", Seq: 6}
	for _, tc := range []struct {
		name    string
		typ     string
		payload string
		want    Fact
	}{
		{"revision", "project.updated", `{"key":"CAPTURE","rank_order":"board_rank_alone","rank_revision":3}`,
			ProjectUpdated{Project: "CAPTURE", Seq: 6}},
		{"setting", "project.updated", `{"key":"CAPTURE","rank_order":"board_rank_alone"}`, update},
		{"older Dispatch", "project.updated", `{"key":"CAPTURE"}`, update},
		{"unknown", "project.updated", `{"rank_order":"something_else"}`, update},
		{"null", "project.updated", `{"rank_order":null}`, update},
		{"a reread", "project.updated", `{"key":"CAPTURE","changed":["rank_order"],"rank_revision":7}`,
			ProjectUpdated{Project: "CAPTURE", Seq: 6, AsksReread: true}},
		{"visibility change", "project.access_changed", `{"project":"CAPTURE","change":"visibility","rank_revision":4}`,
			ProjectUpdated{Project: "CAPTURE", Seq: 6}},
		{"access change from an older Dispatch", "project.access_changed", `{"project":"CAPTURE","change":"owner"}`, update},
		{"other type", "project.created", `{"rank_order":"something_else"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := envelopeJSON(t, "dispatch-206", "dispatch", fmt.Sprintf(`{"id":206,"project":"CAPTURE","seq":6,"type":%q,"payload":%s}`, tc.typ, tc.payload))
			got, err := decodeMessage("notifications.dispatch.project.CAPTURE."+tc.typ, "CAPTURE", data)
			if err != nil || !reflect.DeepEqual(got.Fact, tc.want) {
				t.Fatalf("decodeMessage = %v, %v, want %v and no error", got.Fact, err, tc.want)
			}
			if tc.want != nil && (got.EventID != "rank:CAPTURE:dispatch-206" || got.Source != "dispatch") {
				t.Errorf("decoded event = %s/%s, want dispatch/rank:CAPTURE:dispatch-206", got.Source, got.EventID)
			}
			if tc.want != nil && (got.EnvelopeID != "dispatch-206" || got.ProjectKey != "CAPTURE" || got.ClaimedSeq != 6) {
				t.Errorf("decoded delivery identity = %+v, want raw dispatch-206, subject project CAPTURE and claimed sequence 6", got)
			}
		})
	}
}

func TestAnIssueEventOfAnotherProjectHoldsNoFact(t *testing.T) {
	t.Parallel()
	pair := readBackPair(t, "issue-updated")
	if own, err := decodeMessage(pair.subject, "ACME", pair.envelope); err != nil || own.Fact == nil {
		t.Fatalf("control: the event decodes for its own project to %+v, %v, want a fact", own, err)
	}
	if got, err := decodeMessage(pair.subject, "CAPTURE", pair.envelope); err != nil || got.Fact != nil {
		t.Errorf("the event decodes for another project to %+v, %v, want no fact", got, err)
	}
}

func TestAnUpgradedDaemonHearsItsOwnProjectAloneAndKeepsItsPosition(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	ctx := testwait.Context(t)
	spec := consumerSpec(&lockedBuffer{})
	name := dispatchConsumerName(spec.Project)
	old, err := stream.CreateConsumer(ctx, hearing(dispatchConsumerConfig(spec), "OTHER"))
	if err != nil {
		t.Fatal(err)
	}
	first := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	message, err := old.Next(jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := message.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	last := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))

	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("open the intake over the older daemon's consumer: %v", err)
	}
	info := consumerInfo(t, stream, name)
	want := []string{"notifications.dispatch.issue.>", "notifications.dispatch.project.CAPTURE.project.updated", "notifications.dispatch.project.CAPTURE.project.access_changed"}
	if !slices.Equal(info.Config.FilterSubjects, want) {
		t.Fatalf("filters = %v, want %v", info.Config.FilterSubjects, want)
	}
	if info.Delivered.Stream != first.Sequence || info.AckFloor.Stream != first.Sequence || info.NumPending != 1 {
		t.Fatalf("cursor = %v, floor = %v, pending = %d; want delivered and acknowledged through %d, with stream sequence %d pending",
			info.Delivered, info.AckFloor, info.NumPending, first.Sequence, last.Sequence)
	}
	defer runConsumers(t, consumers)()
	assertAcknowledgedThrough(t, stream, name, last)
}

// hearing adds the events of projects to the filters of a Dispatch consumer.
func hearing(config jetstream.ConsumerConfig, projects ...string) jetstream.ConsumerConfig {
	config.FilterSubjects = slices.Clone(config.FilterSubjects)
	for _, project := range projects {
		for _, eventType := range projectRankEventTypes {
			config.FilterSubjects = append(config.FilterSubjects, projectEventSubject(project, eventType))
		}
	}
	return config
}

// projectEnvelopeOf is the captured event of ACME as an event of project.
func projectEnvelopeOf(t *testing.T, project string) (string, []byte) {
	t.Helper()
	subject, envelope := capturedProjectEnvelope(t)
	return strings.ReplaceAll(subject, "ACME", project), bytes.ReplaceAll(envelope, []byte("ACME"), []byte(project))
}
