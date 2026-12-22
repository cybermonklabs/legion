package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestChildRemovalReadBackPreparesItsCloseRead(t *testing.T) {
	t.Parallel()
	pair := childRemovalPair(t)
	for _, tc := range []struct {
		name   string
		failAt string
		reads  []string
		keys   []string
	}{
		{"read ancestors across a project boundary", "", []string{"ACME-1", "OTHER-3", "ACME-4"}, []string{"ACME-1", "ACME-4"}},
		{"the former parent could not be read", "ACME-1", []string{"ACME-1"}, []string{"ACME-1"}},
		{"an ancestor could not be read", "ACME-4", []string{"ACME-1", "OTHER-3", "ACME-4"}, []string{"ACME-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRankReadBack(t, "ACME")
			r.setIssueAnswer([]byte("[" + string(pair.event) + "]"))
			var reads []string
			var deadline time.Time
			r.run.spec.ReadDispatchIssueRow = func(ctx context.Context, key string) (dispatch.Issue, error) {
				at, ok := ctx.Deadline()
				switch {
				case !ok:
					t.Error("the issue-row read had no deadline")
				case deadline.IsZero():
					deadline = at
				case !deadline.Equal(at):
					t.Errorf("the read of %s changed the preparation deadline from %v to %v", key, deadline, at)
				}
				reads = append(reads, key)
				if key == tc.failAt {
					return dispatch.Issue{}, context.DeadlineExceeded
				}
				switch key {
				case "ACME-1":
					return dispatch.Issue{Key: key, Parent: new("OTHER-3")}, nil
				case "OTHER-3":
					return dispatch.Issue{Key: key, Parent: new("ACME-4")}, nil
				case "ACME-4":
					return dispatch.Issue{Key: key}, nil
				default:
					t.Fatalf("unexpected issue-row read of %s", key)
					return dispatch.Issue{}, nil
				}
			}
			d := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
			requireAsked(t, d, 1, 0, 0)
			r.requireRankReads(t, nil, []feedRead{pair.asked()})
			if !reflect.DeepEqual(reads, tc.reads) {
				t.Errorf("issue-row reads = %v, want %v", reads, tc.reads)
			}
			r.requireApplied(t, DispatchChildRemoved{CloseIssues: tc.keys})
		})
	}
}

// Rank cues authenticate their raw envelope id before they can consume a scoped processed marker.
// Each delivery finishes synchronously through consumeMessage before the row reads its effects.
func TestRankCuesAreReadBackBeforeTheyApply(t *testing.T) {
	t.Parallel()
	t.Run("stored_project_fields", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "RANK")
		subject, envelope := capturedProjectEnvelope(t)
		delivered := editedEnvelope(t, envelope, func(event map[string]any) { event["seq"], event["id"] = 102, 9005 })
		r.setProjectAnswer(readBackCapture(t, "project-updated.log.json"))
		d := r.deliver(r.message(subject, delivered, 10, readBackStored))
		r.requireRankReads(t, []feedRead{{"ACME", 5}}, nil)
		r.requireApplied(t, ProjectUpdated{Project: "ACME", Seq: 2})
		r.requireProcessedOnce(t, "rank:RANK:dispatch-5")
		r.requireNothingPrepared(t)
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("project_gap", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "RANK")
		subject, envelope := capturedProjectEnvelope(t)
		envelope = envelopeWithID(t, editedEnvelope(t, envelope, func(event map[string]any) { event["seq"] = 102 }), "dispatch-4")
		r.setProjectAnswer(readBackCapture(t, "log-gap.json"))
		d := r.deliver(r.message(subject, envelope, 10, readBackStored))
		r.requireRankReads(t, []feedRead{{"ACME", 4}}, nil)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNotStoredLine(t, notStoredWant{subject: subject, eventID: "dispatch-4", read: true, seq: 102})
		lines := r.linesSaying(DispatchEventNotStoredLine)
		if len(lines) == 1 && (lines[0]["project"] != "ACME" || !strings.Contains(fmt.Sprint(lines[0]["dispatch_answer"]), "higher than 4")) {
			t.Errorf("gap diagnostic = %v, want subject project ACME and a higher first id, never an empty page", lines[0])
		}
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("project_beyond_horizon_redelivery", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "ACME")
		subject, envelope := capturedProjectEnvelope(t)
		first := r.deliver(r.message(subject, envelope, 10, readBackStored))
		requireAsked(t, first, 0, 0, 1)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNoNotStoredLine(t)
		if failure, found := r.openFailure(10); !found || failure.GivenUp() || !strings.Contains(failure.LastError, dispatch.ErrEventBeyondHorizon.Error()) {
			t.Errorf("failed future lookup = %+v (found %t), want an open beyond-horizon failure", failure, found)
		}
		again := r.deliver(first.deliveredAgain(2))
		requireAsked(t, again, 0, 0, 1)
		r.requireNotProcessed(t)
		r.setProjectAnswer(readBackCapture(t, "project-updated.log.json"))
		real := r.deliver(first.deliveredAgain(3))
		r.requireRankReads(t, []feedRead{{"ACME", 5}, {"ACME", 5}, {"ACME", 5}}, nil)
		r.requireApplied(t, ProjectUpdated{Project: "ACME", Seq: 2})
		r.requireProcessedOnce(t, "rank:ACME:dispatch-5")
		if failure, found := r.openFailure(10); found {
			t.Errorf("successful redelivery left an open failure: %+v", failure)
		}
		requireAsked(t, real, 1, 0, 0)
	})

	t.Run("project_beyond_horizon_giveup", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "ACME")
		subject, envelope := capturedProjectEnvelope(t)
		clock := clocktest.New(readBackNow)
		r.run.spec.Clock = clock
		r.run.spec.GiveUpDeliveries, r.run.spec.GiveUpAfter = 2, time.Second
		first := r.deliver(r.message(subject, envelope, 10, readBackStored))
		requireAsked(t, first, 0, 0, 1)
		clock.Advance(time.Second)
		last := r.deliver(first.deliveredAgain(2))
		requireAsked(t, last, 0, 1, 0)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNoNotStoredLine(t)
		given, found := r.openFailure(10)
		if !found || !given.GivenUp() || given.GiveUpReason != record.GiveUpBound {
			t.Fatalf("future lookup give-up = %+v (found %t), want the existing bound", given, found)
		}
		r.setProjectAnswer(readBackCapture(t, "project-updated.log.json"))
		real := r.deliver(r.message(subject, envelope, 11, readBackStored))
		r.requireApplied(t, ProjectUpdated{Project: "ACME", Seq: 2})
		r.requireProcessedOnce(t, "rank:ACME:dispatch-5")
		requireAsked(t, real, 1, 0, 0)
	})

	t.Run("stored_foreign_fields", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "RANK")
		pair := readBackPair(t, "issue-updated")
		r.setIssueAnswer(readBackCapture(t, "issue-updated.ids.json"))
		delivered := editedEnvelope(t, pair.envelope, func(event map[string]any) {
			event["seq"] = 102
			payload := object(t, event, "payload")
			payload["status"], payload["blocked_by"] = "backlog", []string{"RANK-9"}
		})
		d := r.deliver(r.message(pair.subject, delivered, 10, readBackStored))
		r.requireRankReads(t, nil, []feedRead{pair.asked()})
		r.requireApplied(t, ForeignIssue{Key: pair.key, Seq: pair.seq, Status: "todo", Blockers: []string{}})
		r.requireProcessedOnce(t, "rank:RANK:dispatch-4")
		r.requireNothingPrepared(t)
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("stored_foreign_not_watched", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "RANK")
		pair := readBackPair(t, "issue-updated")
		r.setIssueAnswer(readBackCapture(t, "issue-updated.ids.json"))
		delivered := editedEnvelope(t, pair.envelope, func(event map[string]any) {
			object(t, event, "payload")["blocked_by"] = []string{"RANK-9"}
		})
		r.run.spec.RankWatch = func(_ string, blockers []string) bool {
			return len(blockers) > 0
		}
		d := r.deliver(r.message(pair.subject, delivered, 10, readBackStored))
		r.requireRankReads(t, nil, []feedRead{pair.asked()})
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNoNotStoredLine(t)
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("foreign_not_stored_then_real", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "RANK")
		pair := readBackPair(t, "issue-updated")
		delivered := editedEnvelope(t, pair.envelope, func(event map[string]any) { event["seq"] = 102 })
		first := r.deliver(r.message(pair.subject, delivered, 10, readBackStored))
		r.requireRankReads(t, nil, []feedRead{pair.asked()})
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNotStoredLine(t, notStoredWant{subject: pair.subject, eventID: pair.eventID(), read: true, issue: pair.key, seq: 102})
		requireAsked(t, first, 1, 0, 0)
		r.setIssueAnswer(readBackCapture(t, "issue-updated.ids.json"))
		real := r.deliver(r.message(pair.subject, pair.envelope, 11, readBackStored))
		r.requireRankReads(t, nil, []feedRead{pair.asked(), pair.asked()})
		r.requireApplied(t, ForeignIssue{Key: pair.key, Seq: pair.seq, Status: "todo", Blockers: []string{}})
		r.requireProcessedOnce(t, "rank:RANK:dispatch-4")
		requireAsked(t, real, 1, 0, 0)
	})

	t.Run("scoped_duplicates_make_no_read", func(t *testing.T) {
		t.Parallel()
		for _, cue := range []string{"project", "foreign"} {
			t.Run(cue, func(t *testing.T) {
				t.Parallel()
				r := newRankReadBack(t, "RANK")
				subject, envelope := capturedProjectEnvelope(t)
				if cue == "foreign" {
					pair := readBackPair(t, "issue-updated")
					subject, envelope = pair.subject, pair.envelope
				}
				decoded, err := decodeMessage(subject, "RANK", nil, nil, envelope, r.run.spec.RankWatch)
				if err != nil || decoded.Fact == nil {
					t.Fatalf("decode duplicate cue = %+v, %v", decoded, err)
				}
				if _, err := ApplyFact(context.Background(), r.pool, decoded.Source, decoded.EventID, decoded.Fact); err != nil {
					t.Fatal(err)
				}
				d := r.deliver(r.message(subject, envelope, 10, readBackStored))
				r.requireRankReads(t, nil, nil)
				r.requireNothingHandled(t)
				r.requireProcessedOnce(t, decoded.EventID)
				if len(r.linesSaying(droppedDuplicateLine)) != 1 {
					t.Errorf("duplicate did not log its scoped marker: %s", r.logs.String())
				}
				requireAsked(t, d, 1, 0, 0)
			})
		}
	})

	t.Run("future_project_giveup_replay", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "ACME")
		subject, envelope := capturedProjectEnvelope(t)
		given := r.givenUp(subject, envelope, 10)
		if replayed := r.replay(given.ID); replayed.Outcome != ReplayFailed || !strings.Contains(replayed.Error, dispatch.ErrEventBeyondHorizon.Error()) {
			t.Errorf("future project replay = %+v, want a beyond-horizon failure", replayed)
		}
		kept := replayedRecord(t, r.raw, given.ID)
		if !kept.ClosedAt.IsZero() || !strings.Contains(kept.LastError, dispatch.ErrEventBeyondHorizon.Error()) {
			t.Errorf("future project give-up = %+v, want it open with its failed read", kept)
		}
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.setProjectAnswer(readBackCapture(t, "project-updated.log.json"))
		if replayed := r.replay(given.ID); replayed.Outcome != ReplayApplied {
			t.Errorf("stored project replay = %+v, want applied", replayed)
		}
		r.requireRankReads(t, []feedRead{{"ACME", 5}, {"ACME", 5}}, nil)
		r.requireApplied(t, ProjectUpdated{Project: "ACME", Seq: 2})
		r.requireProcessedOnce(t, "rank:ACME:dispatch-5")
		if closed := replayedRecord(t, r.raw, given.ID); closed.ClosedHow != record.IntakeApplied {
			t.Errorf("stored project's replayed give-up = %+v, want closed as applied", closed)
		}
	})

	t.Run("rank_markers_are_not_wire_ids", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "RANK")
		subject, envelope := capturedProjectEnvelope(t)
		envelope = envelopeWithID(t, envelope, "rank:RANK:dispatch-5")
		d := r.deliver(r.message(subject, envelope, 10, readBackStored))
		r.requireRankReads(t, nil, nil)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNotStoredLine(t, notStoredWant{subject: subject, eventID: "rank:RANK:dispatch-5"})
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("stored_project_with_no_fact", func(t *testing.T) {
		t.Parallel()
		r := newRankReadBack(t, "ACME")
		subject, envelope := capturedProjectEnvelope(t)
		r.setProjectAnswer(editedProjectAnswer(t, func(event map[string]any) { event["type"] = "project.created" }))
		d := r.deliver(r.message(subject, envelope, 10, readBackStored))
		r.requireRankReads(t, []feedRead{{"ACME", 5}}, nil)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNoNotStoredLine(t)
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("failed_stored_rank_decode", func(t *testing.T) {
		t.Parallel()
		for _, cue := range []string{"project", "foreign"} {
			t.Run(cue, func(t *testing.T) {
				t.Parallel()
				r := newRankReadBack(t, "RANK")
				subject, envelope := capturedProjectEnvelope(t)
				var projects, issues []feedRead
				if cue == "project" {
					r.setProjectAnswer(editedProjectAnswer(t, func(event map[string]any) { event["seq"] = "not a sequence" }))
					projects = []feedRead{{"ACME", 5}}
				} else {
					pair := readBackPair(t, "issue-updated")
					subject, envelope = pair.subject, pair.envelope
					event := editedJSON(t, pair.event, func(event map[string]any) { object(t, event, "payload")["status"] = 1 })
					answer, err := json.Marshal([]json.RawMessage{event})
					if err != nil {
						t.Fatal(err)
					}
					r.setIssueAnswer(answer)
					issues = []feedRead{pair.asked()}
				}
				d := r.deliver(r.message(subject, envelope, 10, readBackStored))
				r.requireRankReads(t, projects, issues)
				r.requireNothingHandled(t)
				r.requireNotProcessed(t)
				r.requireNoNotStoredLine(t)
				requireAsked(t, d, 0, 0, 1)
			})
		}
	})
}

// rankReadBack uses the existing delivery rig with both real HTTP readers. Answers come from the
// capture files. An empty project page retries, unlike the empty issue-feed answer.
// The mutex protects answers and request records shared with the HTTP server.
type rankReadBack struct {
	*readBack
	projectAnswer, issueAnswer []byte
	mu                         sync.Mutex
	projectReads, issueReads   []feedRead
	requests                   []string
}

func newRankReadBack(t *testing.T, daemon string) *rankReadBack {
	t.Helper()
	return newRankReadBackOn(t, daemon, migratedPool(t))
}

// newRankReadBackOn is newRankReadBack on the database raw, which another daemon's rig may share.
func newRankReadBackOn(t *testing.T, daemon string, raw *pgxpool.Pool) *rankReadBack {
	t.Helper()
	r := &rankReadBack{readBack: newReadBackOn(t, raw), projectAnswer: readBackCapture(t, "log-beyond-horizon.json"),
		issueAnswer: readBackCapture(t, "not-stored-id.ids.json")}
	r.run.spec.Project = daemon
	r.run.spec.RankWatch = func(string, []string) bool { return true }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		r.mu.Lock()
		r.requests = append(r.requests, request.Method+" "+request.URL.RequestURI())
		var answer []byte
		switch request.URL.Path {
		case "/api/v1/events/log":
			answer = r.projectAnswer
		case "/api/v1/issues/ACME-1/events":
			answer = r.issueAnswer
		default:
			r.mu.Unlock()
			t.Errorf("unexpected Dispatch read %s", request.URL)
			http.NotFound(w, request)
			return
		}
		r.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, server.Client().Transport)
	r.run.spec.ReadDispatchProjectEvent = func(ctx context.Context, project string, id int64) (json.RawMessage, bool, error) {
		r.mu.Lock()
		r.projectReads = append(r.projectReads, feedRead{project, id})
		r.mu.Unlock()
		return client.ProjectEvent(ctx, project, id)
	}
	r.run.spec.ReadDispatchEvent = func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
		r.mu.Lock()
		r.issueReads = append(r.issueReads, feedRead{key, id})
		r.mu.Unlock()
		return client.IssueEvent(ctx, key, id)
	}
	return r
}

func (r *rankReadBack) setProjectAnswer(answer []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.projectAnswer = answer
}

func (r *rankReadBack) setIssueAnswer(answer []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.issueAnswer = answer
}

func editedProjectAnswer(t *testing.T, edit func(map[string]any)) []byte {
	t.Helper()
	var events []json.RawMessage
	if err := json.Unmarshal(readBackCapture(t, "project-updated.log.json"), &events); err != nil || len(events) != 1 {
		t.Fatalf("read captured project log: %v, %d events", err, len(events))
	}
	event := editedJSON(t, events[0], edit)
	answer, err := json.Marshal([]json.RawMessage{event})
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func (r *rankReadBack) requireRankReads(t *testing.T, projects, issues []feedRead) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !reflect.DeepEqual(r.projectReads, projects) || !reflect.DeepEqual(r.issueReads, issues) {
		t.Errorf("rank reads = project %v, issue %v; want project %v, issue %v", r.projectReads, r.issueReads, projects, issues)
	}
	var want []string
	for _, read := range projects {
		want = append(want, fmt.Sprintf("GET /api/v1/events/log?after=%d&limit=1", read.id-1))
	}
	for _, read := range issues {
		want = append(want, fmt.Sprintf("GET /api/v1/issues/%s/events?ids=%d", read.key, read.id))
	}
	if !reflect.DeepEqual(r.requests, want) {
		t.Errorf("Dispatch requests = %v, want %v", r.requests, want)
	}
}

func readBackCapture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(readBackDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func capturedProjectEnvelope(t *testing.T) (string, []byte) {
	t.Helper()
	envelope := readBackCapture(t, "project-updated.envelope.json")
	var head envoyEnvelope
	if err := json.Unmarshal(envelope, &head); err != nil {
		t.Fatal(err)
	}
	return head.Topic, envelope
}
