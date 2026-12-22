package api

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)


// issueFactsChange is one delivery_changes row of the stored per-issue Legion facts: the project
// in Repo and the issue in Ref, with the issue's close before and after the change (migration
// 20261117100002).
func issueFactsChange(project, issue string, closedBefore, closedAfter time.Time) delivery.Change {
	return delivery.Change{Seq: 1, Kind: delivery.ChangeKindIssueFacts, Repo: project, Ref: issue, TOld: &closedBefore, TNew: &closedAfter}
}

// boardViewShowing is a Legion board of project naming the issues given, as a recompute's answer
// leaves them.
func boardViewShowing(project string, issues ...string) *deliveryView {
	return viewShowingIssues(deliveryLiveSpec{kind: legionBoardView, project: project}, issues)
}

func viewShowingIssues(spec deliveryLiveSpec, issues []string) *deliveryView {
	view := &deliveryView{spec: spec, issues: map[string]struct{}{}}
	for _, issue := range issues {
		view.issues[issue] = struct{}{}
	}
	return view
}

// TestAnIssueFactsChangeTouchesTheLegionBoardOfItsProject: a write of one issue's stored Legion
// facts marks the Legion board of that issue's project and no other view at all. The board's
// answer reads no stored facts row, so its recompute sends nothing where nothing it shows moved;
// the mark is how the change log's outbox, which only the facts consumer and the filings write,
// still wakes a view while that consumer runs (TestTheHubDrainsBeforeItReadsTheLog).
//
// No delivery view is woken, whichever issue it names: no timeline, measures or pipeline answer
// can move when a facts row does. That matters on a burst: a build's whole read of a project
// rewrites every row whose values or writer moved, and the build a project's record names computes
// again every row the other build of a roll wrote, and each rewrite logs a change, so one such
// pass would otherwise force a whole Delivery recompute on every subscribed page.
func TestAnIssueFactsChangeTouchesTheLegionBoardOfItsProject(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	change := issueFactsChange("INFRA", "INFRA-7", now.Add(-26*time.Hour), now.Add(-2*time.Hour))

	type viewCase struct {
		what string
		view *deliveryView
		want bool
	}
	tests := []viewCase{
		{"a Legion board of the project that shows the issue", boardViewShowing("INFRA", "INFRA-7", "INFRA-8"), true},
		{"a Legion board of the project that shows other issues", boardViewShowing("INFRA", "INFRA-8"), true},
		{"a Legion board of the project that shows none", boardViewShowing("INFRA"), true},
		{"a Legion board of another project", boardViewShowing("OPS", "OPS-7"), false},
	}
	for _, kind := range slices.Sorted(maps.Keys(deliveryLiveKinds)) {
		if kind == legionBoardView {
			continue
		}
		for _, key := range []string{change.Ref, "INFRA-8"} {
			spec := deliveryLiveSpec{kind: kind, project: change.Repo, issue: key, preset: 7}
			tests = append(tests, viewCase{kind + " showing " + key, viewShowingIssues(spec, []string{key}), false})
		}
	}
	woken, left := 0, 0
	for _, test := range tests {
		got := test.view.touchedBy(change, now)
		if got != test.want {
			t.Errorf("%s: touchedBy = %t, want %t", test.what, got, test.want)
		}
		if got {
			woken++
		} else {
			left++
		}
	}

	// The board still judges no freshness: the worker reads classes.reads for that
	// (delivery_live_hub_worker.go), this change moves no delivery row, and the board reads the
	// Legion source and not the delivery rows, so the verdict stays the one the delivery views'
	// own reads set.
	if reads := deliveryLiveKinds[legionBoardView].reads; reads != viewReadsLegion {
		t.Errorf("the Legion board reads %d, want viewReadsLegion: it reads no delivery row, so it must judge no freshness", reads)
	}
	t.Logf("a change of %s in %s: %d of %d views woken, %d left, Legion board reads %d",
		change.Ref, change.Repo, woken, len(tests), left, deliveryLiveKinds[legionBoardView].reads)
}

func TestAnIssueFilingsChangeRecomputesNoView(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	change := delivery.Change{Seq: 1, Kind: delivery.ChangeKindIssueFilings, Repo: "INFRA", Ref: "INFRA-7", TNew: &now}
	for kind := range deliveryLiveKinds {
		view := viewShowingIssues(deliveryLiveSpec{kind: kind, project: change.Repo, issue: change.Ref, preset: 7}, []string{change.Ref})
		if view.touchedBy(change, now) {
			t.Errorf("an issue_filings change touched the %s view", kind)
		}
	}
}


// TestWhatTheLegionViewSendsForEachChange: the board is sent field by field, each whole, and a
// recompute that moved only the clock sends nothing: the body's computed_at is left out of every
// delta, and the telemetry block's revision leaves out its window, the seven days up to the read.
// A card that moves sends the columns, and a number of the event store that moves sends the
// telemetry block, with the window of the recompute that sent it.
func TestWhatTheLegionViewSendsForEachChange(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	later := at.Add(time.Hour)
	const key = "ACME-1"
	body := func(column, phase string, minutes float64, clock time.Time) legionBoardResponse {
		population := &legionBoardPopulation{
			project: "ACME",
			cards:   map[string][]legionBoardCard{column: {{Key: key, Phase: phase}}},
			telemetry: legionBoardTelemetry{
				State:  telemetryConfigured,
				Window: delivery.DeliveryWindowView{From: clock.AddDate(0, 0, -legionBoardTelemetryDays), To: clock},
				Segments: []telemetry.IssueSegment{{
					Project: "ACME", IssueKey: key, Kind: "stage", Segment: "implementing", Segments: 1, Minutes: minutes, ComputedAt: at,
				}},
				Stages: []telemetry.IssueStage{}, StageStats: []telemetry.StageStat{}, TypeSummaries: []telemetry.TypeSummary{},
			},
		}
		return legionBoardCompute(population, clock)
	}
	held := mustEncodeLive(t, legionBoardView, body(legion.ColumnImplementing, legion.PhaseImplementing, 60, at))
	for _, row := range []struct {
		name  string
		after legionBoardResponse
		set   []string
	}{
		{"only the clock moves", body(legion.ColumnImplementing, legion.PhaseImplementing, 60, later), nil},
		{"a card moves", body(legion.ColumnTesting, legion.PhaseTesting, 60, later), []string{"columns"}},
		{"a number moves", body(legion.ColumnImplementing, legion.PhaseImplementing, 120, later), []string{"telemetry"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			delta, sent := diffDeliveryBody(mustEncodeLive(t, legionBoardView, row.after), held.revs)
			if sent != (row.set != nil) {
				t.Fatalf("sent = %t, want %t: %+v", sent, row.set != nil, delta)
			}
			if !sent {
				return
			}
			if set, items, maps, counts := liveSections(delta); !slices.Equal(set, row.set) || len(items)+len(maps)+len(counts) != 0 {
				t.Fatalf("set, items, maps, counts = %v, %v, %v, %v, want %v and nothing else", set, items, maps, counts, row.set)
			}
		})
	}
}

// writeIssueFacts writes one issue's stored Legion facts, in the tree of root, whose work falls
// between first and last, closed at closed or open where it is nil, as the facts consumer writes
// one issue's row (legionfacts.WriteProject). The row is written by hand rather than computed, so
// the row a check reads is the one it states.
func writeIssueFacts(t *testing.T, database *store.Store, project, issue, root string, first, last time.Time, closed *time.Time) {
	t.Helper()
	row := legionfacts.Row{
		Project: project, Issue: issue, UpdatedAt: time.Now().UTC(),
		ClosedFacts: metrics.ClosedFacts{IssueFacts: metrics.IssueFacts{
			OpenedAt: first, ClosedAt: closed, Root: root == issue, Tree: root, WorkFirstAt: &first, WorkLastAt: &last,
		}},
	}
	if _, err := legionfacts.WriteProject(t.Context(), database.Pool,
		legionfacts.ProjectWrite{Project: project, Rows: []legionfacts.Row{row}, Stated: []string{issue}}); err != nil {
		t.Fatalf("write the stored facts of %s: %v", issue, err)
	}
}

// recomputeOfView matches a change's recompute of the one view the frame names, by the key
// identical views share; a legion view's is the key of its subscribers who see its project alone,
// as subscribeFrame subscribes them.
func recomputeOfView(t *testing.T, frame DeliveryLiveView) func(deliveryHubNote) bool {
	t.Helper()
	spec, refusal := parseDeliveryLiveView(frame)
	if refusal == nil && spec.kind == legionBoardView {
		refusal = spec.seenBy([]string{spec.project})
	}
	if refusal != nil {
		t.Fatalf("read the %s view: %+v", frame.Kind, refusal)
	}
	return func(note deliveryHubNote) bool {
		return note.what == "recompute begin" && note.view == spec.key && note.cause == deliveryCauseChange
	}
}
