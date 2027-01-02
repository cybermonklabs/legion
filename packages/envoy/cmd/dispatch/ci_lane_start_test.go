package main

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAServerWithNoWholeCILaneSaysSoAndStarts(t *testing.T) {
	t.Parallel()
	const control = `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, backfill_completed_at, serving) values `
	const served = `(1, 'activate', 'first', 'd1', now() - interval '2 days', 1, 1, 'lane-control:1:first', '{}', now() - interval '1 day', true)`
	for _, row := range []struct {
		name, controls, want string
	}{
		{"no control", "", "no activation of the CI lane is recorded"},
		{"a suspension after a serve", control + served + `,
			(2, 'suspend', 'second', 'd2', now() - interval '1 hour', 1, 2, 'lane-control:2:second', '{}', null, false)`, "the CI lane is suspended"},
		{"an activation without its backfill", control + `
			(1, 'activate', 'first', 'd1', now() - interval '1 hour', 1, 1, 'lane-control:1:first', '{}', null, false)`, "no full backfill of the CI lane's latest activation is recorded"},
		{"a whole lane", control + served, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			if row.controls != "" {
				if _, err := database.Pool.Exec(t.Context(), row.controls); err != nil {
					t.Fatalf("record the lane's controls: %v", err)
				}
			}
			_, natsURL := testnats.Start(t)
			makeCIStateBucket(t, natsURL)
			github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/app/hook/deliveries" {
					_, _ = io.WriteString(w, `[]`)
					return
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			}})
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(),
				dispatchOptions{NATSURL: natsURL, Env: githubAppEnv(t, github.URL)})
			process.waitHealthy(t)
			process.readHealthz(t, testwait.Context(t))

			var said []string
			for line := range strings.Lines(process.Output.String()) {
				if strings.Contains(line, "level=ERROR") && strings.Contains(line, "no head's CI reads whole") {
					said = append(said, line)
				}
			}
			if row.want == "" {
				if len(said) != 0 {
					t.Fatalf("a server with a whole lane logged %q", said)
				}
				return
			}
			if len(said) != 1 || !strings.Contains(said[0], row.want) || !strings.Contains(said[0], "ci-lane.md") || !strings.Contains(said[0], "Recovery") {
				t.Fatalf("the server logged %q; want one line that says %q and names Recovery in ci-lane.md", said, row.want)
			}
		})
	}
}
