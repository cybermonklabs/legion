//go:build testhooks

package rest_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/conversationkit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func TestTheSideQuestionOfALimitedMembersDefineNamesTheProjectOfTheLoginsThatGetIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	const person = "alice@example.com"
	defined := rig.Define(person, map[string]any{"ask_id": rig.Ask(apitest.RewriteQuestion + " The store holds it."), "words": []string{"store"}})
	testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), person, "restricted", "RWD")
	rig.OweSideQuestion(defined.ID)
	if err := api.ServerResumeSideQuestionForTest(rig.Served, t.Context(), t.Context(), defined.ID); err != nil {
		t.Fatalf("send the side question again: %v", err)
	}
	frames := rig.DefinitionFrames(defined.ID)
	if len(frames) != 2 {
		t.Fatalf("the listener got %d frames of the side question, want one for the full member and one for the limited one", len(frames))
	}
	if strings.Contains(frames[0].Payload, "protected_projects") {
		t.Errorf("the side question of a full member names a project: %s", frames[0].Payload)
	}
	if !strings.Contains(frames[1].Payload, `"protected_projects":["login:RWD"]`) {
		t.Errorf("the side question of a limited member is %s, want it to name the ask's project for the login", frames[1].Payload)
	}
}

func TestTheReviewersEventsNameThePersonWhoAskedForTheRewrite(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "aside", "steer"}, apitest.RefineRule(t))
	id := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(id)
	rig.WaitRewrite(id, model.RewriteRewritten)
	rig.SideQuestionOf(id)
	var got string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select coalesce(string_agg(distinct said, ', ' order by said), '') from (
			select type || ' ' || coalesce(caused_by::text, 'nobody') as said from events
			where actor->>'id' = $1 and type in ('ask.edited', 'message.created')
		) reviewed`, conversationkit.ReviewerActorForTest.ID).Scan(&got); err != nil {
		t.Fatalf("read the reviewer's events: %v", err)
	}
	if want := "ask.edited {alice}, message.created {alice}"; got != want {
		t.Errorf("the reviewer's events and their causes are %q, want %q", got, want)
	}
}
