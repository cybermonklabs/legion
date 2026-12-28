package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestVerdictTimeWriterPassPagesRequireThePinnedCompleteChain(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for _, name := range []string{"complete", "pin lost", "pin changed", "missing middle", "missing tail", "incomplete", "wrong pull", "old API"} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.URL.Path != "/api/v2/merge-window/decisions" || q.Get("repo") != "acme/widgets" || q.Get("day") != "2026-12-07" || q.Get("pull_request") != "7" || q.Get("through_pass_id") != "12" {
					t.Errorf("unexpected history request %s", r.URL)
					http.Error(w, "wrong request", http.StatusBadRequest)
					return
				}
				if name == "old API" {
					http.Error(w, "unknown query key", http.StatusBadRequest)
					return
				}
				switch q.Get("after_pass_id") {
				case "":
					fmt.Fprint(w, `{"events":[],"pass_history":{"number":7,"through_pass_id":12,"next_after_pass_id":4,"observed_at":"2026-12-08T01:02:00Z","passes":[{"pass_id":4,"input":"start","decided_at":"2026-12-07T10:00:00Z","recorded_at":"2026-12-07T10:00:01Z","decision_count":0,"complete":true}]}}`)
				case "4":
					number, tip, previous, complete := 7, 12, 4, true
					switch name {
					case "pin lost":
						fmt.Fprint(w, `{"events":[],"pass_history":{"number":7,"observed_at":"2026-12-08T01:02:01Z","passes":[]}}`)
						return
					case "pin changed":
						tip = 15
					case "missing middle":
						previous = 9
					case "missing tail":
						fmt.Fprint(w, `{"events":[],"pass_history":{"number":7,"through_pass_id":12,"observed_at":"2026-12-08T01:02:01Z","passes":[{"pass_id":9,"previous_pass_id":4,"input":"before-tip","decided_at":"2026-12-07T11:00:00Z","recorded_at":"2026-12-07T11:00:01Z","decision_count":0,"complete":true}]}}`)
						return
					case "incomplete":
						complete = false
					case "wrong pull":
						number = 8
					}
					fmt.Fprintf(w, `{"events":[],"latest_committed_input":{"input":"newer","pass_id":51,"decided_at":"2026-12-08T01:01:00Z","judgement":0},"pass_history":{"number":%d,"through_pass_id":%d,"observed_at":"2026-12-08T01:02:01Z","passes":[{"pass_id":12,"previous_pass_id":%d,"input":"tip","decided_at":"2026-12-07T12:00:00Z","recorded_at":"2026-12-07T12:00:01Z","decision_count":1,"complete":%t,"decision":{"head":"h7","verdict":"held","holders":[],"mergeable":"MERGEABLE"}}]}}`, number, tip, previous, complete)
				default:
					t.Errorf("unexpected continuation %s", r.URL)
					http.Error(w, "wrong continuation", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			c := &apiClient{http: server.Client(), dispatch: server.URL}
			pin := &verdictCommittedInput{PassID: 12, Input: "tip", DecidedAt: day.Add(12 * time.Hour)}
			pages, err := c.readVerdictPassHistory(t.Context(), "acme/widgets", day, 7, pin)
			if name != "complete" {
				if err == nil || len(pages) != 0 {
					t.Fatalf("%s returned usable pages %+v, error %v", name, pages, err)
				}
				return
			}
			if err != nil || len(pages) != 2 || len(pages[1].Passes) != 1 {
				t.Fatalf("compatible pages %+v, error %v", pages, err)
			}
			pass := pages[1].Passes[0]
			if pass.ID != 12 || pass.Decision == nil || pass.Decision.Head != "h7" || pass.Decision.Verdict != "held" {
				t.Fatalf("pinned pass = %+v", pass)
			}
			encoded, err := json.Marshal(verdictTimeRecord{LatestCommittedInput: pin, DecisionPassPages: map[int][]verdictPassPage{7: pages}})
			if err != nil {
				t.Fatal(err)
			}
			var replay verdictTimeRecord
			if err := json.Unmarshal(encoded, &replay); err != nil || len(verifiedVerdictPasses(replay.DecisionPassPages[7], 7, replay.LatestCommittedInput)) != 2 {
				t.Fatalf("replay lost the original proof: %s, %v", encoded, err)
			}
		})
	}
}

func TestVerdictTimeWriterCollectsEvidenceThroughTheOrdinaryReadTip(t *testing.T) {
	t.Parallel()
	sim, subject := simulateRecordedVerdictCloser(verdictSimCommittedCloser)
	record := sim.Record
	passes := record.DecisionPassPages[1][0]
	origin := passes.Passes[0]
	sent := origin.DecidedAt.Add(time.Second)
	write := labelWrite{Number: 1, Head: origin.Decision.Head, Action: "add", WrittenAt: sent.Add(2 * time.Second),
		Outcome: "written", DecidedAt: &origin.DecidedAt, SentAt: &sent, PassID: origin.ID}
	attributed := journalRow{Number: 1, Head: origin.Decision.Head, Kind: "labeled", Source: "github", EventAt: sent,
		LabelName: heldLabel, ActorLogin: "merge-window[bot]", ActorAppID: labelWriterAppID}
	day, err := time.Parse(time.DateOnly, record.Day)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encode := func(body any) { _ = json.NewEncoder(w).Encode(body) }
		q := r.URL.Query()
		switch r.URL.Path {
		case "/api/v2/merge-window/decisions":
			if q.Get("pull_request") != "" {
				if q.Get("pull_request") != "1" || q.Get("through_pass_id") != fmt.Sprint(record.LatestCommittedInput.PassID) {
					t.Errorf("history did not request the ordinary read's pin: %s", r.URL)
					http.Error(w, "wrong pin", http.StatusBadRequest)
					return
				}
				encode(map[string]any{"events": []any{}, "pass_history": passes})
				return
			}
			rows := []journalRow{}
			for _, row := range record.Decisions {
				if row.EventAt.Format(time.DateOnly) == q.Get("day") {
					rows = append(rows, row)
				}
			}
			if q.Get("day") == record.Day {
				rows = append(rows, attributed)
			}
			encode(map[string]any{"events": rows, "latest_committed_input": record.LatestCommittedInput})
		case "/api/v2/merge-window/labels":
			writes := []labelWrite{}
			if q.Get("day") == record.Day {
				writes = append(writes, write)
			}
			encode(map[string]any{"writes": writes})
		case "/api/v2/design-gate-changes", "/api/v2/workflow-changes":
			encode(map[string]any{"changes": []any{}})
		case "/api/v2/merge-bot/staging":
			encode(map[string]any{"stagings": []any{}})
		case "/api/v2/events":
			encode(map[string]any{"items": []any{}})
		default:
			t.Errorf("unexpected collection request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := &apiClient{http: server.Client(), dispatch: server.URL}
	collected := &verdictTimeRecord{Repo: record.Repo, Day: record.Day, PullRequests: record.PullRequests, SourceManifest: record.SourceManifest}
	client.collectVerdictDispatch(t.Context(), collected, day)
	if len(collected.ReadErrors) != 0 || len(collected.DecisionPassNotes) != 0 || len(collected.DecisionPassPages[1]) != 1 {
		t.Fatalf("collector did not retain the pinned pass history: %+v", collected)
	}
	if len(collected.LabelWrites) != 1 || !reflect.DeepEqual(collected.LabelWrites[0], write) ||
		len(collected.Decisions) == 0 || !reflect.DeepEqual(collected.Decisions[len(collected.Decisions)-1], attributed) {
		t.Fatalf("collector lost optional attempt or webhook fields: %+v, %+v", collected.LabelWrites, collected.Decisions)
	}
	if answer := checkerLabelDecisions(*collected, true)[labelDecisionKey{1, subject}]; answer.verdict != labelMissed {
		t.Fatalf("the collected pass did not rule out repair: %+v", answer)
	}
}

func TestVerdictTimeWriterOnlyExcludesComparableTriggerCandidates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		source     labelAttribution
		event      labelAttribution
		compatible bool
	}{
		{"different labels", labelAttribution{Name: "priority"}, labelAttribution{Name: "merge-window:held"}, false},
		{"different app IDs", labelAttribution{AppID: 42}, labelAttribution{AppID: 17}, false},
		{"different actor logins", labelAttribution{Login: "octocat"}, labelAttribution{Login: "bob"}, false},
		{"GitHub ghost", labelAttribution{Login: "ghost"}, labelAttribution{Login: "bob"}, true},
		{"matching actor login", labelAttribution{Login: "Octocat"}, labelAttribution{Login: "octocat"}, true},
		{"same app with different login", labelAttribution{Login: "old[bot]", AppID: 42}, labelAttribution{Login: "new[bot]", AppID: 42}, true},
		{"sender compared with an App", labelAttribution{Login: "octocat"}, labelAttribution{AppID: 42}, true},
		{"missing attribution", labelAttribution{}, labelAttribution{Name: "merge-window:held", Login: "octocat", AppID: 42}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := labelAttributionsCompatible(tc.source, tc.event); got != tc.compatible {
				t.Fatalf("compatible = %t, want %t", got, tc.compatible)
			}
		})
	}
	at := time.Date(2026, 12, 7, 13, 0, 0, 0, time.UTC)
	row := journalRow{Number: 7, DecidedAt: &at, Verdict: "held"}
	source := journalRow{Number: 7, Source: "github", Kind: "unlabeled", DecidedAt: &at, LabelName: "priority"}
	got, missing := labelTriggerCandidates(row, []journalRow{row, source}, labelTimelineEvent{name: "merge-window:held"})
	if got || !missing {
		t.Fatalf("a possible deduplicated trigger became impossible: compatible=%t missing=%t", got, missing)
	}
}

func TestVerdictTimeWriterSendBoundsAnAttemptAndDoesNotAssignIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 7, 13, 0, 0, 0, time.UTC)
	actor := &struct {
		ID int64 `json:"id"`
	}{5341240}
	event := issueEvent{Event: "labeled", CreatedAt: at.Add(-20 * time.Second), App: actor}
	write := labelWrite{Number: 7, Action: "add", Outcome: "written", WrittenAt: at.Add(time.Second), SentAt: &at}
	if labelAttemptCandidate(write, event) {
		t.Fatal("the candidate mutation was before the Dispatch send even with clock skew")
	}
	if attempts, unmatched, _ := labelUnmatchedWrites([]labelWrite{write}, map[int]*dayPull{7: {IssueEvents: []issueEvent{event}}}, at.Add(-time.Hour), at.Add(time.Hour)); attempts != 1 || len(unmatched) != 1 {
		t.Fatalf("a successful add without a matching event was lost: attempts=%d unmatched=%d", attempts, len(unmatched))
	}
	write.SentAt = nil
	if !labelAttemptCandidate(write, event) {
		t.Fatal("the legacy row rejected a formerly possible event")
	}
	write.SentAt, write.Outcome = &at, "unknown"
	event.CreatedAt = at.Add(time.Minute)
	if !labelAttemptCandidate(write, event) {
		t.Fatal("an unknown attempt lost the possibility of a late mutation")
	}
}

func TestVerdictTimeWriterPassesRevealACommittedCloser(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		kind  verdictSimCloserKind
		strip func(*verdictTimeRecord)
		want  labelVerdict
	}{
		{"positive committed closer", verdictSimCommittedCloser, nil, labelMissed},
		{"legacy record", verdictSimCommittedCloser, func(r *verdictTimeRecord) { r.DecisionPassPages = nil }, labelUnresolved},
		{"latest input alone", verdictSimCommittedCloser, func(r *verdictTimeRecord) { r.DecisionPassPages[1][0].Passes = nil }, labelUnresolved},
		{"missing lower bound", verdictSimCommittedCloser, func(r *verdictTimeRecord) { p := &r.DecisionPassPages[1][0]; p.Passes = p.Passes[1:] }, labelUnresolved},
		{"incomplete pass", verdictSimCommittedCloser, func(r *verdictTimeRecord) { r.DecisionPassPages[1][0].Passes[2].Complete = false }, labelUnresolved},
		{"missing full count", verdictSimCommittedCloser, func(r *verdictTimeRecord) { r.DecisionPassPages[1][0].Passes[2].DecisionCount = nil }, labelUnresolved},
		{"missing tail", verdictSimCommittedCloser, func(r *verdictTimeRecord) { p := &r.DecisionPassPages[1][0]; p.Passes = p.Passes[:3] }, labelUnresolved},
		{"no strictly later sample", verdictSimCommittedCloser, func(r *verdictTimeRecord) {
			p := &r.DecisionPassPages[1][0]
			p.Passes[3].DecidedAt = p.Passes[2].DecidedAt.Add(2 * verdictPassProcessSkew)
			r.LatestCommittedInput.DecidedAt = p.Passes[3].DecidedAt
		}, labelUnresolved},
		{"rolled-back closer", verdictSimRolledBackCloser, nil, labelUnresolved},
		{"not-yet-visible closer", verdictSimInFlightCloser, nil, labelUnresolved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sim, subject := simulateRecordedVerdictCloser(tc.kind)
			if sim.Truth[verdictSimKey{Number: 1, DecidedAt: subject}].Status != verdictSimMissed {
				t.Fatal("the independent simulator did not observe the opposing evaluation before the repair")
			}
			if tc.strip != nil {
				tc.strip(&sim.Record)
			}
			answer := checkerLabelDecisions(sim.Record, true)[labelDecisionKey{1, subject}]
			if answer.verdict != tc.want {
				t.Fatalf("verdict = %v (%s), want %v", answer.verdict, answer.reason, tc.want)
			}
		})
	}
}

func TestVerdictTimeWriterCommittedHistoryCannotRuleOutARollback(t *testing.T) {
	t.Parallel()
	noCloser, subject := simulateRecordedVerdictCloser(verdictSimNoCloser)
	rolledBack, _ := simulateRecordedVerdictCloser(verdictSimRolledBackCloser)
	if !reflect.DeepEqual(noCloser.Record, rolledBack.Record) {
		t.Fatal("the simulated rollback changed the collected evidence")
	}
	key := verdictSimKey{Number: 1, DecidedAt: subject}
	if met, missed := noCloser.Truth[key].Status, rolledBack.Truth[key].Status; met != verdictSimMet || missed != verdictSimMissed {
		t.Fatalf("simulated outcomes with and without the closer were %v and %v", missed, met)
	}
	answer := checkerLabelDecisions(noCloser.Record, true)[labelDecisionKey{1, subject}]
	if answer.verdict != labelUnresolved {
		t.Fatalf("the same evidence yielded a definite answer: %+v", answer)
	}
}

func TestVerdictTimeWriterRepeatedGapKeepsLateWriteUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		nextVerdict string
		newDeadline time.Duration
		want        labelVerdict
		wantClose   time.Duration
	}{
		{"unchanged gap", "unread", 0, labelUnresolved, 15 * time.Minute},
		{"ended gap", "free", 0, labelMet, 14 * time.Second},
		{"different gap deadline", "unread", 10 * time.Minute, labelMet, 14 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newVerdictSimHistory(verdictSimOptions{}, 1)
			h.recordPasses = true
			start := 12 * time.Hour
			h.pass(start-30*time.Second, 0, time.Second, 0, 0, false, []verdictSimPlan{
				{verdict: "held", reply: verdictSimApplyAfterTimeout, applyAfter: 3 * time.Minute},
			})
			h.rank(0, start)
			h.pass(start, 0, time.Second, 0, 0, false, []verdictSimPlan{{verdict: "unread", peer: true}})
			h.pass(start+10*time.Second, 0, time.Second, 0, 0, false, []verdictSimPlan{
				{verdict: tc.nextVerdict, peer: tc.nextVerdict == "unread"},
			})
			h.pass(start+time.Minute, 0, time.Second, 0, 0, false, []verdictSimPlan{{verdict: "unread", peer: true}})
			sim := h.collectWithPasses(start + 5*time.Minute)
			if tc.newDeadline != 0 {
				deadline := h.process(start + tc.newDeadline)
				sim.Record.DecisionPassPages[1][0].Passes[2].Decision.PeerReadUntil = &deadline
			}
			subject := labelDecisionKey{1, h.process(start)}
			answer, ok := checkerLabelDecisions(sim.Record, true)[subject]
			if !ok {
				t.Fatal("the gap-opening decision is absent")
			}
			wantClose := h.process(start + tc.wantClose)
			if answer.verdict != tc.want || !answer.closer.Equal(wantClose) {
				t.Fatalf("gap decision = %v (%s), closer %v, want %v through %v", answer.verdict, answer.reason, answer.closer, tc.want, wantClose)
			}
			if tc.want == labelUnresolved && !strings.HasPrefix(answer.reason, "S2:") {
				t.Fatalf("late pre-gap write gave %q, want S2", answer.reason)
			}
		})
	}
}
