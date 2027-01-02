package goingkit

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAKeptFirstLineServesTheSameWordsOnTheSamePageOnly(t *testing.T) {
	t.Parallel()
	var kept GoingLineAnswers
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	found := map[string]agentloop.Decision{"wants": {Choice: "do"}}
	spec := going.Page{Path: "/issues/DEMO-9/spec", Issue: "DEMO-9", Project: "DEMO"}
	ana := model.Actor{Kind: "user", ID: "ana@example.com", Credential: sightkit.PersonCredential}
	kept.Keep(model.Actor{Kind: "user", ID: "Ana@example.com", Credential: sightkit.PersonCredential}, "cover the archived issues too", spec, found, now)
	if got := kept.Held(ana, " cover the archived issues too ", spec, now.Add(time.Minute)); got["wants"].Choice != "do" {
		t.Errorf("the same words on the same page hold %v, want the kept line", got)
	}
	for _, page := range []going.Page{
		{Path: "/issues/DEMO-9", Issue: "DEMO-9", Project: "DEMO"},
		{Path: "/issues/DEMO-9/artifacts/plan-md", Issue: "DEMO-9", Project: "DEMO"},
		{Issue: "DEMO-9", Project: "DEMO"},
		{Path: "/issues/DEMO-9/spec", Issue: "DEMO-9", Project: "DEMO", Block: "b-4"},
	} {
		if got := kept.Held(ana, "cover the archived issues too", page, now.Add(time.Minute)); got != nil {
			t.Errorf("the same words on %+v hold %v, want nothing: the line read them on another page", page, got)
		}
	}
	if got := kept.Held(ana, "cover the archived issues too", spec, now.Add(11*time.Minute)); got != nil {
		t.Errorf("a line read eleven minutes before holds %v, want nothing", got)
	}
}
