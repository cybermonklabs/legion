package daemon

import (
	"encoding/json"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var drainFacts = flag.Int("drain-facts", 0, "how many review comments TestTheConsumerDrainsCommentsWhileItsAgentInATurnHoldsItsAnswer publishes and times; 0 skips it")

//nolint:paralleltest // it times the consumer's drain on the wall clock, and runs only where -drain-facts names a count
func TestTheConsumerDrainsCommentsWhileItsAgentInATurnHoldsItsAnswer(t *testing.T) {
	facts := *drainFacts
	if facts <= 0 {
		t.Skip("-drain-facts names no count of review comments to time")
	}
	r := newStepRecordsRig(t, 1)
	planner := r.worker(claim.RolePlanner)
	planner.take()
	architect := r.worker(claim.RoleArchitect)
	architect.awaitAlone(architect.workedAlone())
	planner.waitState(supervise.StateWorking)
	planner.holdReads.Store(true)
	t.Cleanup(func() { planner.holdReads.Store(false) })
	mark := len(r.emptyReads())
	subject := fmt.Sprintf("%s.pr.%d.review", intake.GitHubRepositoryPrefix(ghrepo.MustParse(liveRepo)), r.number)
	ids := make([]string, 0, facts)
	began := time.Now()
	for i := range facts {
		payload, err := json.Marshal(map[string]string{
			"action": "submitted", "kind": "review", "repo": liveRepo, "number": strconv.Itoa(r.number), "state": "COMMENTED",
			"commit_id": stepRecordsHead, "head_sha": stepRecordsHead, "author": stepRecordsPerson, "body": fmt.Sprintf("drain comment %d", i+1),
			"review_id": strconv.Itoa(r.number*1000 + i + 1), "submitted_at": time.Now().UTC().Format(time.RFC3339),
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.publish(subject, "github", fmt.Sprintf("drain-%d-%d", r.number, i+1), string(payload)))
	}
	published := time.Since(began)
	applied := 0
	if !testwait.Holds(testwait.Bounded(t, time.Hour, testwait.Margin), 50*time.Millisecond, func() bool {
		got, err := intake.Applied(t.Context(), r.st.Pool(), "github", ids)
		if err != nil {
			t.Fatalf("read which review comments applied: %v", err)
		}
		applied = 0
		for _, ok := range got {
			if ok {
				applied++
			}
		}
		return applied == facts
	}) {
		t.Fatalf("%d of %d review comments applied within %s of the first publish", applied, facts, time.Since(began).Round(time.Millisecond))
	}
	drained := time.Since(began)
	rows, err := r.st.Pool().Query(t.Context(), "select processed_at from processed_events where source = 'github' and event_id = any($1) order by processed_at", ids)
	if err != nil {
		t.Fatalf("read the processed_at of the review comments: %v", err)
	}
	at, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil || len(at) != facts {
		t.Fatalf("read %d processed_at rows of %d review comments: %v", len(at), facts, err)
	}
	offsets := make([]string, 0, len(at))
	for _, when := range at {
		offsets = append(offsets, when.Sub(at[0]).Round(time.Millisecond).String())
	}
	span := at[len(at)-1].Sub(at[0])
	reasons := map[string]int{}
	var least, most time.Duration
	for _, line := range r.emptyReads()[mark:] {
		if line.Claim != string(planner.token) {
			continue
		}
		reasons[line.Reason]++
		if least == 0 || line.Waited < least {
			least = line.Waited
		}
		most = max(most, line.Waited)
	}
	t.Logf("drain: %d review comments of %s while %s (%s) held every answer: published in %s; all applied %s after the first publish, %.1f facts per minute",
		facts, r.key, planner.token, r.d.claim(planner.token).State, published.Round(time.Millisecond), drained.Round(time.Millisecond), float64(facts)/drained.Minutes())
	t.Logf("drain: processed_at runs %s from the first comment to the last, %.1f facts per minute over its %d gaps", span.Round(time.Millisecond), float64(facts-1)/span.Minutes(), facts-1)
	t.Logf("drain: the planner's reads that gave no totals: %v, waited from %s to %s", reasons, least, most)
	t.Logf("drain: each comment's processed_at after the first: %s", strings.Join(offsets, " "))
}
