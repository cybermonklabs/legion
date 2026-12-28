//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedHiddenAnswers) }

func seedHiddenAnswers(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	seedExec(t, tour.database, "sign "+sightOutsider+" in", `insert into people (email) values ($1) on conflict (email) do nothing`, sightOutsider)
	for _, login := range []string{sightOutsider, sightControl} {
		asked := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+f.hidden.issue+"/asks", map[string]any{
			"question": "Which way does " + login + " take in HIDDEN?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, "alice")
		wantStatus(t, "ask "+login+" on HIDDEN's issue", asked, http.StatusCreated)
		ask := decodeBody[model.Ask](t, asked).ID
		browserAnswer(t, tour.handler, ask, login, "Yes", nil)
		agreeWith(t, tour.handler, login, ask, answerEventIDsOf(t, tour.database, ask)[0], true)
		f.walkMarkers = append(f.walkMarkers, ask)
	}
}
