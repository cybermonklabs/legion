package census

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/natsholdwire"
	"github.com/stretchr/testify/require"
)

func TestStartJudgesAReleaseByTheDatabaseClock(t *testing.T) {
	for _, age := range []time.Duration{30 * time.Second, 70 * time.Second} {
		t.Run(age.String(), func(t *testing.T) {
			w := newStartWorld(t)
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/v1/nats-hold" {
					out.Header().Set("Date", wtime().Add(time.Hour).Format(http.TimeFormat))
					out.Header().Set(natsholdwire.SnapshotHeader, natsholdwire.SnapshotVersion)
					response(out, 200, released(1, age))
					return true
				}
				return false
			}
			result := w.run(t)
			if age < time.Minute {
				noReading(t, result, ReasonHoldRecentRelease)
			} else {
				require.NotNil(t, result.Reading)
			}
		})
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
	w.fixture.SetLog(framed(startBody(t, "start-closed-session.txt")))
	result := w.run(t)
	require.NotNil(t, result.Reading)
	require.Equal(t, "180000000000", result.Reading.GuardLookbackNanos)
	require.Len(t, result.Reading.Servers[0].Connections, 1)
}
