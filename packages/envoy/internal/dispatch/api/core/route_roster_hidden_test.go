package core

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAHiddenHolderReadsAsAMissingOneWhileNoAbsenceIsKnown(t *testing.T) {
	t.Parallel()
	now := time.Now()
	roster := buildRouteRoster([]envoy.Session{
		{SessionID: "live", State: envoy.StateLive, LastSeen: now.UnixMilli()},
		{SessionID: "silent", State: envoy.StateUnresponsive, LastSeen: now.Add(-30 * time.Minute).UnixMilli()},
	})
	roster.Reason, roster.hidden = model.RouteReasonAbsenceUnknown, map[string]bool{"live": true, "silent": true}
	reads := func(sessionID string) string {
		read, err := json.Marshal([]any{
			roster.Reach(new("session:" + sessionID)),
			roster.ClaimLiveness(&model.IssueClaim{Actor: model.Actor{Kind: "session", ID: sessionID}}, now),
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(read)
	}
	missing := reads("missing")
	for _, hidden := range []string{"live", "silent"} {
		if got := reads(hidden); got != missing {
			t.Errorf("a hidden holder that is %s reads as %s, want %s, as a missing one", hidden, got, missing)
		}
	}
}
