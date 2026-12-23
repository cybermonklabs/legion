package census

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestStartDetectsHoldSetAndClearAtTheSameStep(t *testing.T) {
	w := newStartWorld(t)
	reads := 0
	w.hook = func(out http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
			reads++
			version := "100"
			if reads > 1 {
				version = "102"
			}
			response(out, 200, layout(version, map[string]string{"step": "none"}))
			return true
		}
		return false
	}
	noReading(t, w.run(t), "layout_changed")
}

func TestStartUsesDatabaseClockForEveryEffectiveRelease(t *testing.T) {
	for _, bound := range []bool{false, true} {
		for _, age := range []time.Duration{30 * time.Second, 70 * time.Second} {
			t.Run(fmt.Sprintf("bound=%t age=%s", bound, age), func(t *testing.T) {
				w := newStartWorld(t)
				row := released(1, age)
				if bound {
					row["phase"] = "held"
					row["hold_id"] = "dead-backup"
					row["updated_at"] = wtime().Add(-2 * time.Hour).Format(time.RFC3339Nano)
					row["effective_reason"] = "bound"
				}
				w.hook = func(out http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path == "/v1/nats-hold" {
						out.Header().Set("Date", wtime().Add(time.Hour).Format(http.TimeFormat))
						response(out, 200, row)
						return true
					}
					return false
				}
				result := w.run(t)
				if age < time.Minute {
					noReading(t, result, "hold_recent_release")
				} else {
					require.NotNil(t, result.Reading)
				}
			})
		}
	}
}

func TestStartMeasuresGuardThroughJobEndedBeforeLogRead(t *testing.T) {
	w := newStartWorld(t)
	fake := w.deps.clock.(advancingClock).fake
	advanced := false
	w.hook = func(out http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs/nats-census-read") && !advanced {
			fake.Advance(3 * time.Minute)
			advanced = true
		}
		if strings.HasSuffix(r.URL.Path, "/log") {
			fake.Advance(5 * time.Minute)
		}
		return false
	}
	reading := fixtureReading(t)
	reading.Servers[0].Connections = []Connection{{CID: "99", State: "closed", AuthorizedUser: "session/real", Class: "auth-service", Kind: "session", Type: "client", Start: "2026-12-23T11:00:00Z", Stop: "2026-12-23T11:57:00Z", Reason: "Client Closed"}}
	w.fixture.SetLog(framed(machineBody(t, reading)))
	result := w.run(t)
	require.NotNil(t, result.Reading)
	require.Equal(t, "180000000000", result.Reading.GuardLookbackNanos)
	require.Len(t, result.Reading.Servers[0].Connections, 1)
	w.req.DropKinds = []string{"session"}
	reason := evaluate(*result.Reading, w.req.DropKinds, nil, fixtureRule())
	require.NotNil(t, reason)
	require.Equal(t, "closed_recent", reason.Code)
}
