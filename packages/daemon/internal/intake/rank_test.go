package intake

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
			live, liveErr := decodeMessage("notifications.dispatch.project.CAPTURE."+tc.typ, "CAPTURE", envelopeJSON(t, "dispatch-206", "dispatch", event), nil)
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

func TestAProjectUpdateDecodesAnOrderThatWaitedForItsEvent(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-events", "project-rank-order-late.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	event := fmt.Sprintf(`{"id":206,"project":"ACME","seq":6,"type":%q,"payload":%s}`, recorded.Type, recorded.Payload)
	decoded, err := decodeMessage("notifications.dispatch.project.ACME."+recorded.Type, "ACME", envelopeJSON(t, "dispatch-206", "dispatch", event), nil)
	if want := (RankOrder{Project: "ACME", Seq: 6, Revision: 7, Keys: []string{"ACME-1", "ACME-2"}}); err != nil || !reflect.DeepEqual(decoded.Fact, want) {
		t.Fatalf("decoded %#v, %v; want %#v", decoded.Fact, err, want)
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
			ProjectUpdated{Project: "CAPTURE", Seq: 6, RankRevision: new(int64(3))}},
		{"setting", "project.updated", `{"key":"CAPTURE","rank_order":"board_rank_alone"}`, update},
		{"older Dispatch", "project.updated", `{"key":"CAPTURE"}`, update},
		{"unknown", "project.updated", `{"rank_order":"something_else"}`, update},
		{"null", "project.updated", `{"rank_order":null}`, update},
		{"a reread", "project.updated", `{"key":"CAPTURE","changed":["rank_order"],"rank_revision":7}`,
			ProjectUpdated{Project: "CAPTURE", Seq: 6, RankRevision: new(int64(7)), AsksReread: true}},
		{"visibility change", "project.access_changed", `{"project":"CAPTURE","change":"visibility","rank_revision":4}`,
			ProjectUpdated{Project: "CAPTURE", Seq: 6, RankRevision: new(int64(4))}},
		{"access change from an older Dispatch", "project.access_changed", `{"project":"CAPTURE","change":"owner"}`, update},
		{"other type", "project.created", `{"rank_order":"something_else"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := envelopeJSON(t, "dispatch-206", "dispatch", fmt.Sprintf(`{"id":206,"project":"CAPTURE","seq":6,"type":%q,"payload":%s}`, tc.typ, tc.payload))
			got, err := decodeMessage("notifications.dispatch.project.CAPTURE."+tc.typ, "CAPTURE", data, nil)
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

func TestDecodeOnlyWatchedForeignIssues(t *testing.T) {
	t.Parallel()
	const payload = `{"id":301,"issue_key":"OTHER-7","project":"OTHER","seq":31,"type":"issue.updated","payload":{"key":"OTHER-7","status":"todo","blocked_by":["CAPTURE-3"],"labels":123,"resolved_repo":false}}`
	data := envelopeJSON(t, "dispatch-301", "dispatch", payload)
	const subject = "notifications.dispatch.issue.OTHER.OTHER-7.issue.updated"
	for _, watched := range []bool{false, true} {
		calls := 0
		got, err := decodeMessage(subject, "CAPTURE", data, func(key string, blockers []string) bool {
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
		if got.EnvelopeID != "dispatch-301" || watched && (got.IssueKey != "OTHER-7" || got.ClaimedSeq != 31) {
			t.Errorf("decoded delivery identity = %+v, want raw dispatch-301 and the watched event's foreign key and sequence", got)
		}
	}
	for _, watch := range []func(string, []string) bool{nil, func(string, []string) bool { return true }} {
		if got, err := decodeMessage(subject, "CAPTURE", []byte("not an envelope"), watch); err != nil || got.Fact != nil {
			t.Errorf("watch %t: decoded %+v, %v, want no fact and no error", watch != nil, got, err)
		}
	}
}

func TestRankRevisionIsReadFromAnIssueEvent(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"id":301,"issue_key":"OTHER-7","project":"OTHER","seq":31,"type":"issue.updated","payload":{"key":"OTHER-7","status":"todo","blocked_by":[],"rank_revision":4}}`)
	decoded, err := decodeForeignIssueEvent("OTHER-7", raw, func(string, []string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	fact, ok := decoded.fact.(ForeignIssue)
	if !ok || fact.RankRevision == nil || *fact.RankRevision != 4 {
		t.Fatalf("foreign event = %#v, want rank revision 4", decoded.fact)
	}
	own := []byte(`{"id":302,"issue_key":"CAPTURE-7","project":"CAPTURE","seq":32,"notify":false,"type":"issue.updated","payload":{"key":"CAPTURE-7","status":"todo","rank_revision":5}}`)
	observed, _, err := DecodeDispatchEvent("CAPTURE", "CAPTURE-7", own)
	if err != nil {
		t.Fatal(err)
	}
	issue, ok := observed.(DispatchIssue)
	if !ok || issue.RankRevision == nil || *issue.RankRevision != 5 {
		t.Fatalf("own event = %#v, want rank revision 5", observed)
	}
}

func TestARankInputIsProcessedOncePerDaemon(t *testing.T) {
	t.Parallel()
	alpha := newRankReadBack(t, "ALPHA")
	beta := newRankReadBackOn(t, "BETA", alpha.raw)
	subject, envelope := capturedProjectEnvelope(t)
	pair := readBackPair(t, "issue-updated")
	for i, r := range []*rankReadBack{alpha, beta} {
		t.Run(r.run.spec.Project, func(t *testing.T) {
			r.setProjectAnswer(readBackCapture(t, "project-updated.log.json"))
			r.setIssueAnswer(readBackCapture(t, "issue-updated.ids.json"))
			for _, cue := range []struct {
				subject string
				data    []byte
			}{{subject, envelope}, {pair.subject, pair.envelope}} {
				for _, seq := range []uint64{10, 11} {
					d := r.deliver(r.message(cue.subject, cue.data, seq, readBackStored))
					requireAsked(t, d, 1, 0, 0)
				}
			}
			r.requireRankReads(t, []feedRead{{"ACME", 5}}, []feedRead{pair.asked()})
			want := []Fact{ProjectUpdated{Project: "ACME", Seq: 2},
				ForeignIssue{Key: pair.key, Seq: pair.seq, Status: "todo", Blockers: []string{}}}
			read, applied := r.facts.handed()
			if !reflect.DeepEqual(read, want) || !reflect.DeepEqual(applied, want) {
				t.Errorf("%s read %v and applied %v, want each cue once: %v", r.run.spec.Project, read, applied, want)
			}
			for _, id := range []string{"dispatch-5", pair.eventID()} {
				marker := rankEventID(r.run.spec.Project, id)
				if all, these := r.processed(marker); all != 2*(i+1) || these != 1 {
					t.Errorf("processed events = %d, %d for %s, want %d and 1", all, these, marker, 2*(i+1))
				}
			}
		})
	}
}

func TestRankProjectFiltersKeepAnIssueOnlyDurablesPosition(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	ctx := testwait.Context(t)
	spec := consumerSpec(&lockedBuffer{})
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

	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("upgrade the issue-only consumer: %v", err)
	}
	check := func(filters ...string) {
		t.Helper()
		info := consumerInfo(t, stream, name)
		if info.Config.FilterSubject != "" || !slices.Equal(info.Config.FilterSubjects, filters) {
			t.Fatalf("filters = %q %v, want %v", info.Config.FilterSubject, info.Config.FilterSubjects, filters)
		}
		if info.Delivered.Stream != first.Sequence || info.AckFloor.Stream != first.Sequence || info.NumPending != 1 {
			t.Fatalf("cursor = %v, floor = %v, pending = %d; want delivered and acknowledged through %d, with stream sequence %d pending",
				info.Delivered, info.AckFloor, info.NumPending, first.Sequence, last.Sequence)
		}
	}
	const issueFilter = "notifications.dispatch.issue.>"
	const ownFilter = "notifications.dispatch.project.CAPTURE.project.updated"
	const ownAccess = "notifications.dispatch.project.CAPTURE.project.access_changed"
	check(issueFilter, ownFilter, ownAccess)
	if err := consumers.SetRankProjects(ctx, []string{"OTHER", spec.Project, "ALPHA", "OTHER"}); err != nil {
		t.Fatal(err)
	}
	check(issueFilter, "notifications.dispatch.project.ALPHA.project.updated", "notifications.dispatch.project.ALPHA.project.access_changed",
		ownFilter, ownAccess, "notifications.dispatch.project.OTHER.project.updated", "notifications.dispatch.project.OTHER.project.access_changed")
	if err := consumers.SetRankProjects(ctx, nil); err != nil {
		t.Fatal(err)
	}
	check(issueFilter, ownFilter, ownAccess)

	stop := runConsumers(t, consumers)
	defer stop()
	assertAcknowledgedThrough(t, stream, name, last)
}
