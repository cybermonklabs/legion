package daemon

import (
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
)

func flowLiveSets(flow *api.FlowAdmission, repo string, now time.Time) (inFlight, delivered []int64) {
	for _, run := range flow.Runs {
		if run.Repo == repo && !run.BeganAt.After(now) && (run.EndedAt == nil || run.EndedAt.After(now)) {
			inFlight = append(inFlight, run.ID)
		}
		if run.DeliveryRepo != nil && *run.DeliveryRepo == repo && run.DeliveredAt != nil &&
			run.DeliveredAt.After(now.Add(-24*time.Hour)) && !run.DeliveredAt.After(now) {
			delivered = append(delivered, run.ID)
		}
	}
	slices.Sort(inFlight)
	slices.Sort(delivered)
	return inFlight, delivered
}

func (r *flowLive) compareFlowReference(step string, flow *api.FlowAdmission, now time.Time, repo string, target *string) {
	r.t.Helper()
	sql, err := os.ReadFile("testdata/flow_reference.sql")
	if err != nil {
		r.t.Fatal(err)
	}
	var wantInFlight, wantDelivered []int64
	var wantLimit *int
	if err := r.st.Pool().QueryRow(r.t.Context(), string(sql), r.cfg.Project, now, repo, target).Scan(&wantInFlight, &wantDelivered, &wantLimit); err != nil {
		r.t.Fatalf("%s: SQL reference for %s: %v", step, repo, err)
	}
	gotInFlight, gotDelivered := flowLiveSets(flow, repo, now)
	if !slices.Equal(gotInFlight, wantInFlight) || !slices.Equal(gotDelivered, wantDelivered) {
		r.t.Fatalf("%s %s: got in flight %v, delivered %v, want %v and %v from SQL", step, repo, gotInFlight, gotDelivered, wantInFlight, wantDelivered)
	}
	for _, reading := range flow.Repositories {
		if reading.Repo != repo {
			continue
		}
		if reading.InFlight != len(wantInFlight) {
			r.t.Fatalf("%s %s in flight: got %d, want %d (SQL run identities %v, published run rows %+v)", step, repo, reading.InFlight, len(wantInFlight), wantInFlight, flow.Runs)
		}
		if reading.Delivered != len(wantDelivered) {
			r.t.Fatalf("%s %s delivered: got %d, want %d (SQL run identities %v)", step, repo, reading.Delivered, len(wantDelivered), wantDelivered)
		}
		if (reading.Limit == nil) != (wantLimit == nil) || wantLimit != nil && *reading.Limit != fmt.Sprint(*wantLimit) {
			r.t.Fatalf("%s %s: got flow limit %v, want %v from SQL", step, repo, reading.Limit, wantLimit)
		}
		return
	}
	r.t.Fatalf("%s %s: no repository reading in state", step, repo)
}
