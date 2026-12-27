package api

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestDeliveryLiveMeasuresExcludeHiddenItemClaimsFromDerivedValues(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	settings := pipelineSettings()
	if _, err := delivery.PutSettings(t.Context(), f.database.Pool, settings, model.BrowserActor(accessOwner)); err != nil {
		t.Fatal(err)
	}
	merged := f.at.Add(-2 * time.Hour)
	for _, row := range []struct {
		number  int
		minutes int
		rework  bool
	}{
		{7101, 30, false},
		{7102, 120, true},
		{7103, 180, true},
		{7104, 240, true},
		{7105, 300, true},
	} {
		created := merged.Add(-time.Duration(row.minutes) * time.Minute)
		if err := delivery.UpsertPullRequest(t.Context(), f.database.Pool, delivery.DeliveryPullRequest{
			Repo: itemConsumerRepo, Number: row.number, Title: "Measured work",
			URL: fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, row.number), Author: "octocat",
			CreatedAt: &created, MergedAt: &merged, FirstCommitAt: &created, IssueKey: &f.visible, Rework: row.rework,
		}); err != nil {
			t.Fatal(err)
		}
	}
	from, to := f.at.Add(-24*time.Hour), f.at.Add(time.Hour)
	for _, phase := range []struct {
		name    string
		private bool
	}{
		{"no private projects", false},
		{"hidden additional claims", true},
	} {
		if phase.private {
			f.makePrivate(t, "ITEMHIDE")
		}
		t.Run(phase.name, func(t *testing.T) {
			for _, reader := range []struct {
				name, login string
				partial     bool
			}{
				{"full member", accessFull, phase.private},
				{"limited member", accessRestricted, true},
				{"every-project owner", accessOwner, false},
				{"full member again", accessFull, phase.private},
			} {
				t.Run(reader.name, func(t *testing.T) {
					wantTotal, wantShare := 5, 0.8
					wantMedian, wantP90, wantMax, wantMet := 180.0, 276.0, 300.0, false
					if reader.partial {
						wantTotal, wantShare = 1, 0
						wantMedian, wantP90, wantMax, wantMet = 30, 30, 30, true
					}
					for _, view := range []DeliveryLiveView{measuresRange(from, to, ""), timelineRange(from, to, "")} {
						t.Run(view.Kind, func(t *testing.T) {
							if reader.login == accessRestricted {
								assertRelationshipDeliveryViewRefusal(t, f.handler, view, reader.login)
								return
							}
							raw := readRelationshipDeliveryView(t, f.handler, view, reader.login)
							var answer deliveryMeasuresResponse
							if view.Kind == deliveryLiveTimeline {
								var timeline deliveryTimelineWithMeasures
								if err := json.Unmarshal(raw, &timeline); err != nil {
									t.Fatal(err)
								}
								answer = timeline.Measures
							} else if err := json.Unmarshal(raw, &answer); err != nil {
								t.Fatal(err)
							}
							if got := answer.Measures.ChangeFailureRate.PerPR.Total; got != wantTotal {
								t.Errorf("per-PR measure denominator = %d, want %d: %s", got, wantTotal, raw)
							}
							if got := answer.Measures.ReworkShare; math.Abs(got-wantShare) > 1e-9 {
								t.Errorf("rework share = %g, want %g: %s", got, wantShare, raw)
							}
							opened := answer.Measures.LeadTime.OpenedToMerge
							for _, spread := range []struct {
								name string
								got  *float64
								want float64
							}{
								{"median", opened.MedianMinutes, wantMedian},
								{"p90", opened.P90Minutes, wantP90},
								{"maximum", opened.MaxMinutes, wantMax},
							} {
								if spread.got == nil {
									t.Errorf("opened-to-merge %s is null, want %g: %s", spread.name, spread.want, raw)
								} else if math.Abs(*spread.got-spread.want) > 1e-9 {
									t.Errorf("opened-to-merge %s = %g, want %g: %s", spread.name, *spread.got, spread.want, raw)
								}
							}
							if answer.Status.OpenedToMerge == nil || *answer.Status.OpenedToMerge != wantMet {
								t.Errorf("opened-to-merge target = %v, want %t: %s", answer.Status.OpenedToMerge, wantMet, raw)
							}
							if answer.Measures.DeployFrequency.SuccessfulDeploys != 0 || answer.Measures.ChangeFailureRate.PerDeploy.Total != 0 {
								t.Errorf("PR item filtering changed the empty deploy population: %s", raw)
							}
							if answer.FlagsSource != deliveryFlagsSourceNone {
								t.Errorf("flags source = %q, want %q", answer.FlagsSource, deliveryFlagsSourceNone)
							}
						})
					}
				})
			}
		})
	}
}
