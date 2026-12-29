package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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
			confirmed := r.newsTask("outbox:7")
			if tc.unmarked {
				var copied record.DeliveryNews
				if err := json.Unmarshal(confirmed.News, &copied); err != nil {
					t.Fatal(err)
				}
				plain := map[string]any{"task": copied.Task,
					"items": []map[string]any{
						{"issue": toldChild, "audience": "holder", "step": "spec", "artifact": "artifact-spec", "from": 3, "to": 5},
						{"issue": toldRoot, "audience": "architect", "step": "criteria", "artifact": "artifact-checks", "from": nil, "to": 2},
					},
					"openings": []map[string]any{{"issue": toldChild, "audience": "holder", "seq": 0}}}
				encoded, err := json.Marshal(plain)
				if err != nil {
					t.Fatal(err)
				}
				confirmed.News, confirmed.Carried = encoded, encoded
			}
			confirmed.ConfirmedAt = r.at.Add(time.Minute)
			if _, err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, confirmed); err != nil {
				t.Fatalf("confirm the task: %v", err)
			}
			if !tc.unmarked {
				r.wantTold("after the confirmation, in the run the copy was rendered in", toldChild, record.AudienceHolder,
					map[record.DesignStep]int{record.DesignStepSpec: 5}, false)
				r.wantTold("after the confirmation, in the run the copy was rendered in", toldRoot, record.AudienceArchitect, rootTold, false)
			}
			if tc.moved != "" {
				r.exec(`update issues set generation = generation + 1,
					tree_generation = case when key = tree then generation + 1 else tree_generation end where key = $1`, tc.moved)
			}
			r.wantTold("while the credit stands", toldChild, record.AudienceHolder, childSeed, true)
			r.wantTold("while the credit stands", toldRoot, record.AudienceArchitect, tc.root, false)

			final := confirmed
			final.Ran = true
			if err := r.store.PutDelivery(r.ctx, r.reviewer.Token, final); err != nil {
				t.Fatalf("record that the turn ran: %v", err)
			}
			if _, err := r.store.RetireDelivery(r.ctx, r.reviewer, final.ID); err != nil {
				t.Fatalf("retire the task: %v", err)
			}
			r.wantTold("after the fold and the retirement", toldChild, record.AudienceHolder, childSeed, true)
			r.wantTold("after the fold and the retirement", toldRoot, record.AudienceArchitect, tc.root, false)
		})
	}
}
