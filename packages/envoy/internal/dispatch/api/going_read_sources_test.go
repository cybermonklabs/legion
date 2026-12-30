package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnAnswerFromThePersonsOwnReadsIsWithheldFromEveryoneElse(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	person := func(login string) model.Actor {
		return model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true}
	}
	wanted := goingSources{{sourceOwn, commandWitnessBob}: true, {sourceOpen, "/api/v2/me/inbox"}: true, {"outside", "nowhere"}: true}
	for reader, want := range map[string]goingSources{
		commandWitnessBob:   {{"outside", "nowhere"}: true},
		commandWitnessAlice: {{sourceOwn, commandWitnessBob}: true, {"outside", "nowhere"}: true},
	} {
		hidden, err := w.server.hiddenSources(ctx, person(reader), wanted)
		if err != nil {
			t.Fatal(err)
		}
		if len(hidden) != len(want) {
			t.Errorf("%s: hidden %v, want %v", reader, hidden, want)
		}
		for source := range want {
			if !hidden[source] {
				t.Errorf("%s: %v is not hidden", reader, source)
			}
		}
	}
	seedMember(t, w.db, w.server.deps, commandWitnessBob, "restricted", commandWitnessProject)
	hidden, err := w.server.hiddenSources(ctx, person(commandWitnessBob), goingSources{{sourceOpen, "/api/v2/me/inbox"}: true})
	if err != nil {
		t.Fatal(err)
	}
	if !hidden[goingSource{sourceOpen, "/api/v2/me/inbox"}] {
		t.Errorf("a read that answers no restricted member is not hidden from one: %v", hidden)
	}
}
