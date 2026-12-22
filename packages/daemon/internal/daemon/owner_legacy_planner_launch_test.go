package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestTheOwnersLaunchExplainsHowToKeepOldPlannerBlocks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		parented bool
		register bool
	}{
		{name: "already parented", parented: true, register: true},
		{name: "unparented planner version"},
		{name: "parented before registration", parented: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
			doc := r.plannerAtTheTop()
			blocks := []string{"t1", "t2", "t3"}
			parent := `parent="dispatch://` + r.key + `/artifact/plan-md#b-default"`
			version, ids := 1, blocks
			if tc.parented {
				given := r.upload("plan.md", plannerTasks(r.key, "Keep the planner's work.", blocks...), r.live(doc).Token)
				if given.id != doc || given.version != 2 {
					t.Fatalf("normal owner plan write: %+v, want version 2 of %s", given, doc)
				}
				version, ids = given.version, append([]string{"default"}, blocks...)
				if tc.register {
					r.takesOne(doc, version, "default", stepAt(2, claim.RoleImplementer))
				}
			}
			stored := r.live(doc)
			got, renderings := taskRenderings(t, stored)
			if *stored.Version != version || !slices.Equal(got, ids) {
				t.Fatalf("pre-launch plan version %d has blocks %v, want version %d and %v", *stored.Version, got, version, ids)
			}
			for _, id := range blocks {
				if text := renderings[id]; (!tc.parented && strings.Contains(text, ` parent=`)) || (tc.parented && !strings.Contains(text, parent)) {
					t.Fatalf("pre-launch planner block %s in version %d has the wrong parent: %s", id, version, text)
				}
			}
			r.waitPhase(phase.Implementing)
			standing := r.taskRow("default")
			r.standsAsItWas("the stored planner version", "default", standing)

			owner := r.worker(claim.RoleArchitect)
			before := lastLaunch(t, r.rt, owner.token)
			owner.exit(false)
			after := lastLaunch(t, r.rt, owner.token)
			if after.Generation <= before.Generation || after.Issue != r.key || after.Role != claim.RoleArchitect {
				t.Fatalf("did not observe the next owner launch for %s: role %s, issue %s, generation %d after %d", r.key, after.Role, after.Issue, after.Generation, before.Generation)
			}
			text, err := runtime.ComposePrompt(after.Prompt)
			if err != nil || !strings.Contains(text, "Legion addressing:") {
				t.Fatalf("could not read the actual launch's composed owner text for %s: %v", r.key, err)
			}
			var found int
			for _, paragraph := range strings.Split(text, "\n\n") {
				words := strings.ToLower(paragraph)
				if strings.Contains(paragraph, parent) && strings.Contains(words, "planner") && strings.Contains(words, "each") &&
					strings.Contains(words, "next") && (strings.Contains(words, "edit") || strings.Contains(words, "version")) {
					found++
				}
			}
			want := 1
			if tc.parented {
				want = 0
			}
			if found != want {
				t.Fatalf("owner launch for %s at plan version %d has %d instructions to give each planner block %s on the next edit, want %d", r.key, version, found, parent, want)
			}
		})
	}
}
