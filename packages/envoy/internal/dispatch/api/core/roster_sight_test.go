package core

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestARosterKeepsItsReaderWhereTheContextNamesNone(t *testing.T) {
	t.Parallel()
	const agent, reader = "01a0e090-4848-7473-acc5-0000000000a1", "dan@example.com"
	read := RouteRoster{Sessions: []envoy.Session{{SessionID: agent}}, entries: map[string]int{agent: 0}, sight: &rosterSight{viewer: model.Viewer{Person: reader}}}
	shown := []RouteAndClaim{{Claim: &model.IssueClaim{Actor: model.Actor{Kind: "session", ID: agent}}}}
	var asked []string
	roster, err := read.seeingAgentsOf(t.Context(), shown, func(_ []string, viewer model.Viewer) (told, named map[string]bool, err error) {
		asked = append(asked, viewer.Person)
		return nil, nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != reader || !roster.hides(agent) {
		t.Errorf("asked for %q, and the agent is hidden: %t; want one question for %s and a hidden agent", asked, roster.hides(agent), reader)
	}
}
