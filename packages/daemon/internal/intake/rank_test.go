package intake

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testpg"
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
		{"revision", "project.updated", `{"key":"CAPTURE","rank_order":"board_rank_alone","rank_revision":3}`,
			ProjectUpdated{Project: "CAPTURE", Seq: 6, RankRevision: new(int64(3))}},
		{"setting", "project.updated", `{"key":"CAPTURE","rank_order":"board_rank_alone"}`, update},
		{"older Dispatch", "project.updated", `{"key":"CAPTURE"}`, update},
		{"unknown", "project.updated", `{"rank_order":"something_else"}`, update},
		{"null", "project.updated", `{"rank_order":null}`, update},
		{"visibility change", "project.access_changed", `{"project":"CAPTURE","change":"visibility","rank_revision":4}`,
			ProjectUpdated{Project: "CAPTURE", Seq: 6, RankRevision: new(int64(4))}},
		{"access change from an older Dispatch", "project.access_changed", `{"project":"CAPTURE","change":"owner"}`, update},
		{"other type", "project.created", `{"rank_order":"something_else"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := envelopeJSON(t, "dispatch-206", "dispatch", fmt.Sprintf(`{"id":206,"project":"CAPTURE","seq":6,"type":%q,"payload":%s}`, tc.typ, tc.payload))
			got, err := decodeMessage("notifications.dispatch.project.CAPTURE."+tc.typ, "CAPTURE", nil, nil, data, nil)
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
		got, err := decodeMessage(subject, "CAPTURE", nil, nil, data, func(key string, blockers []string) bool {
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
	// Another project's message is never this daemon's give-up: one that does not decode is no
	// fact, with or without the watch.
	for _, watch := range []func(string, []string) bool{nil, func(string, []string) bool { return true }} {
		if got, err := decodeMessage(subject, "CAPTURE", nil, nil, []byte("not an envelope"), watch); err != nil || got.Fact != nil {
			t.Errorf("watch %t: decoded %+v, %v, want no fact and no error", watch != nil, got, err)
		}
	}
}

func TestDispatchDescendantCuesReachTheParentsProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		typ, status, changed string
		cues                 bool
	}{
		{"issue.created", "triage", `[]`, true},
		{"issue.updated", "icebox", `["status"]`, true},
		{"issue.closed", "done", `[]`, true},
		{"issue.updated", "in_progress", `["parent"]`, true},
		{"issue.updated", "in_progress", `["title"]`, false},
	} {
		t.Run(tc.typ+" "+tc.changed, func(t *testing.T) {
			const foreign = "OTHER-7"
			raw := fmt.Sprintf(`{"id":301,"issue_key":"OTHER-7","seq":31,"type":%q,"payload":{"status":%q,"ancestors":["OTHER-3","CAPTURE-4","UNRELATED-1","CAPTURE-2"],"changed":%s}}`, tc.typ, tc.status, tc.changed)
			got, err := decodeForeignIssueEvent(foreign, "CAPTURE", []byte(raw), nil)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.cues {
				if got.fact != nil {
					t.Fatalf("unrelated event yielded %#v, want no cue", got.fact)
				}
				return
			}
			want := ForeignIssue{Key: foreign, Seq: 31, Status: tc.status, CloseAncestors: []string{"CAPTURE-4", "CAPTURE-2"}}
			if !reflect.DeepEqual(got.fact, want) {
				t.Fatalf("foreign issue event yielded %#v, want %#v", got.fact, want)
			}
		})
	}
}

func TestAChildRemovalDecodesAsAnOldParentCloseRead(t *testing.T) {
	t.Parallel()
	const subject = "notifications.dispatch.issue.CAPTURE.CAPTURE-7.child.removed"
	const foreignSubject = "notifications.dispatch.issue.OTHER.OTHER-7.child.removed"
	for _, tc := range []struct {
		name, subject, parent, payload string
		want                           []string
	}{
		{"former parent and local ancestors", subject, "CAPTURE-7", `{"child_key":"OTHER-9","ancestors":["CAPTURE-4","OTHER-3","CAPTURE-2"]}`, []string{"CAPTURE-7", "CAPTURE-4", "CAPTURE-2"}},
		{"older event", subject, "CAPTURE-7", `{"child_key":"OTHER-9"}`, []string{"CAPTURE-7"}},
		{"local ancestors above a foreign former parent", foreignSubject, "OTHER-7", `{"child_key":"CAPTURE-9","ancestors":["OTHER-4","CAPTURE-3","CAPTURE-2"]}`, []string{"CAPTURE-3", "CAPTURE-2"}},
		{"no local ancestor", foreignSubject, "OTHER-7", `{"child_key":"CAPTURE-9","ancestors":["OTHER-4"]}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := fmt.Sprintf(`{"id":303,"issue_key":%q,"seq":32,"notify":true,"type":"child.removed","payload":%s}`, tc.parent, tc.payload)
			data := envelopeJSON(t, "dispatch-303", "dispatch", raw)
			var watch func(string, []string) bool
			if tc.want == nil {
				watch = func(string, []string) bool { return true }
			}
			got, err := decodeMessage(tc.subject, "CAPTURE", nil, nil, data, watch)
			var want Fact
			if tc.want != nil {
				want = DispatchChildRemoved{CloseIssues: tc.want}
			}
			if err != nil || !reflect.DeepEqual(got.Fact, want) {
				t.Fatalf("decode child.removed = %#v, %v, want %#v", got.Fact, err, want)
			}
			if tc.want != nil {
				if key, ok := IssueOf(got.Fact); !ok || key != tc.want[0] {
					t.Fatalf("close-read cue names %q, %t, want %s", key, ok, tc.want[0])
				}
			}
			if tc.subject == subject {
				stored, _, err := DecodeDispatchEvent("CAPTURE", tc.parent, []byte(raw))
				if err != nil || !reflect.DeepEqual(stored, want) {
					t.Fatalf("stored child.removed = %#v, %v, want %#v", stored, err, want)
				}
			}
		})
	}
	const missingChild = `{"id":303,"issue_key":"CAPTURE-7","seq":32,"notify":true,"type":"child.removed","payload":{}}`
	invalid, err := decodeMessage(subject, "CAPTURE", nil, nil, envelopeJSON(t, "dispatch-303", "dispatch", missingChild), nil)
	if err == nil || invalid.Fact != nil {
		t.Fatalf("child.removed without child_key = %#v, %v, want an error and no cue", invalid.Fact, err)
	}
}

func TestRankRevisionIsReadFromAnIssueEvent(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"id":301,"issue_key":"OTHER-7","project":"OTHER","seq":31,"type":"issue.updated","payload":{"key":"OTHER-7","status":"todo","blocked_by":[],"rank_revision":4}}`)
	decoded, err := decodeForeignIssueEvent("OTHER-7", "CAPTURE", raw, func(string, []string) bool { return true })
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

// A project's update and another project's watched issue event are applied by every daemon that
// hears them, and the processed events of the daemons of one database share one table, so each
// daemon's fact is recorded under an id of its own: the first daemon to apply the event does not
// make it a duplicate for the next. Both daemons consume the captured cues through their stored
// event readers, then consume a duplicate with no further read.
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
