package going

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAKeptFirstLineIsItsReadersAsARunIsItsAskers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	found := map[string]agentloop.Decision{"wants": {Choice: "do"}}
	page := going.Page{Path: "/issues/DEMO-9", Issue: "DEMO-9", Project: "DEMO"}
	const words = "close DEMO-9"
	token := func(login, id string) model.Actor {
		credential := &model.Credential{Scopes: model.Scopes, TokenID: id}
		return model.Actor{Kind: "user", ID: login, Act: &model.ActorAct{TokenID: id}, Credential: credential}
	}
	signedIn := model.Actor{Kind: "user", ID: "ana@example.com", Credential: core.PersonCredential}
	const unmarked = "an agent that no mark names"
	readers := map[string]model.Actor{
		"ana at her sign-in":          signedIn,
		"ana's first personal token":  token("ana@example.com", "11111111-1111-1111-1111-111111111111"),
		"ana's second personal token": token("ana@example.com", "22222222-2222-2222-2222-222222222222"),
		"bo at his sign-in":           {Kind: "user", ID: "bo@example.com", Credential: core.PersonCredential},
		unmarked:                      {Kind: "user", ID: "ana@example.com", Act: &model.ActorAct{}, Credential: &model.Credential{Scopes: model.Scopes}},
	}
	runs := map[string]model.Actor{
		"ana's run at her sign-in":     GoingBarCaller(signedIn, true, "run-1").Actor,
		"ana's run of her first token": GoingBarCaller(token("ana@example.com", "11111111-1111-1111-1111-111111111111"), true, "run-2").Actor,
		"bo's run at his sign-in":      GoingBarCaller(readers["bo at his sign-in"], true, "run-3").Actor,
	}
	takes := map[string]string{
		"ana at her sign-in":         "ana's run at her sign-in",
		"ana's first personal token": "ana's run of her first token",
		"bo at his sign-in":          "bo's run at his sign-in",
	}
	for reader, actor := range readers {
		var kept goingkit.GoingLineAnswers
		kept.Keep(actor, words, page, found, now)
		for run, caller := range runs {
			got := kept.Held(caller, words, page, now.Add(time.Minute))
			if want := takes[reader] == run; (got != nil) != want {
				t.Errorf("a line read by %s holds %v for %s; want it held: %t", reader, got, run, want)
			}
		}
		for other, asker := range readers {
			got := kept.Held(asker, words, page, now.Add(time.Minute))
			if want := other == reader && reader != unmarked; (got != nil) != want {
				t.Errorf("a line read by %s holds %v for %s; want it held: %t", reader, got, other, want)
			}
		}
	}
}
