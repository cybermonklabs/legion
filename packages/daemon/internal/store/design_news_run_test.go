package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestACopyCountsAndFoldsOnlyWhileTheRecordHoldsTheRunItWasRenderedIn(t *testing.T) {
	t.Parallel()
	childSeed := map[record.DesignStep]int{record.DesignStepSpec: 3}
	rootSeed := map[record.DesignStep]int{record.DesignStepSpec: 5}
	rootTold := map[record.DesignStep]int{record.DesignStepSpec: 5, record.DesignStepCriteria: 2}
	for _, tc := range []struct {
		name     string
		unmarked bool
		moved    string
		root     map[record.DesignStep]int
	}{
		{name: "the issue's own generation moved", moved: toldChild, root: rootTold},
		{name: "its tree root's generation moved", moved: toldRoot, root: rootSeed},
		{name: "the copy names no run", unmarked: true, root: rootSeed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newToldRig(t)
			r.seedTold()
			news := r.newsOf(r.news())
			if tc.unmarked {
				plain := map[string]any{"task": "Review the change.",
					"items": []map[string]any{
						{"issue": toldChild, "audience": "holder", "step": "spec", "artifact": "artifact-spec", "from": 3, "to": 5},
						{"issue": toldRoot, "audience": "architect", "step": "criteria", "artifact": "artifact-checks", "from": nil, "to": 2},
					},
					"openings": []map[string]any{{"issue": toldChild, "audience": "holder", "seq": 0}}}
				encoded, err := json.Marshal(plain)
				if err != nil {
					t.Fatal(err)
				}
				news = encoded
			}
			if tc.moved != "" {
				r.exec(`update issues set generation = generation + 1,
					tree_generation = case when key = tree then generation + 1 else tree_generation end where key = $1`, tc.moved)
			}
			r.tellNews("tell the news", news, r.at.Add(time.Minute))
			r.wantTold("after a tell of news rendered in another run", toldChild, record.AudienceHolder, childSeed, true)
			r.wantTold("after a tell of news rendered in another run", toldRoot, record.AudienceArchitect, tc.root, false)
		})
	}
}
