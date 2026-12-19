package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// metricSample is the value of the sample named exactly series in a /metrics body, 0 where it has
// none.
func metricSample(t *testing.T, body, series string) float64 {
	t.Helper()
	for line := range strings.Lines(body) {
		name, value, found := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !found || name != series {
			continue
		}
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Fatalf("the sample %q: %v", line, err)
		}
		return parsed
	}
	return 0
}

// requireSendStampedAtItsCommit waits until process's /metrics shows a send of its outbox to
// destination, and fails the test unless every such send was observed in no more time than had
// passed since started, when the test started the process, and none in the top bucket alone, where
// a send whose event's commit time never came ends (events.StampWait). A commit the boot makes
// before the publisher starts is sent once it has, so its time holds that wait: it is bounded by
// the process's age and is no short time.
func requireSendStampedAtItsCommit(t *testing.T, process *dispatchProcess, destination string, started time.Time) {
	t.Helper()
	label := `{destination="` + destination + `"`
	var count, sum, top float64
	var waited time.Duration
	testwait.Until(t, "the outbox's send to "+destination+" to be observed", func() (string, bool) {
		body := string(process.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
		waited = time.Since(started)
		count = metricSample(t, body, outbox.SendTimeMetric+"_count"+label+"}")
		sum = metricSample(t, body, outbox.SendTimeMetric+"_sum"+label+"}")
		top = metricSample(t, body, outbox.SendTimeMetric+"_bucket"+label+`,le="+Inf"}`) -
			metricSample(t, body, outbox.SendTimeMetric+"_bucket"+label+`,le="60"}`)
		return fmt.Sprintf("%v sends summing %v s", count, sum), count >= 1
	})
	if top != 0 || sum > count*waited.Seconds() {
		t.Fatalf("%v sends to %s summed %v s with %v in the top bucket alone, %s after the process started; want each at most that, and none past the last bound",
			count, destination, sum, top, waited)
	}
}

// The boot's restoration of a decided ask's wording marks the ask's spec owed a settlement, which
// writes the decided wording back into the block and commits a version and its artifact.version.
// That commit is stamped where it returned, though it runs at boot, so the outbox's send of its
// event is observed from it: no longer than the process has run, and not in the top bucket a send
// with no commit time ends in. The database is seeded through Dispatch itself, so the spec has the
// room state a settlement loads: a first process creates the spec and answers its ask; a second,
// whose settlements wait an hour, rewords the block and is killed before settling it; then the
// ask's row is reworded as a release before LEGION-651 left it
// (TestDispatchBootRestoresADecidedAskAnEarlierReleaseReworded). The seeding processes' own events
// are marked sent before the third boots, so every send it observes is of an event it committed.
func TestABootSettlementIsStampedAtItsCommit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	databaseURL := database.Pool.Config().ConnString()
	first := startDispatchProcessWithSettleDelay(t, databaseURL, 200*time.Millisecond)
	first.waitHealthy(t)
	first.call(t, http.MethodPost, "/api/v1/projects", `{"key":"BOOT","name":"Boot"}`, http.StatusCreated)
	var issue struct {
		Key  string `json:"key"`
		Spec string `json:"primary_artifact_id"`
	}
	spec := `{"project":"BOOT","title":"Ship","spec":"Context\n\n:::ask{#ship urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n"}`
	if err := json.Unmarshal(first.call(t, http.MethodPost, "/api/v1/issues", spec, http.StatusCreated), &issue); err != nil || issue.Spec == "" {
		t.Fatalf("create the issue: %v", err)
	}
	ask := testwait.Until(t, "the spec's settlement to open its ask", func() (string, bool) {
		var id string
		err := database.Pool.QueryRow(ctx, `select id::text from asks where block_artifact_id = $1 and block_id = 'ship'`, issue.Spec).Scan(&id)
		return id, err == nil
	})
	first.call(t, http.MethodPost, "/api/v1/asks/"+ask+"/answer", `{"selected":["Yes"],"expected_edited_at":null}`, http.StatusOK)
	testwait.Until(t, "the spec to settle the answer", func() (bool, bool) {
		owed := settlementOwed(t, database, issue.Spec)
		return owed, !owed
	})
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")

	second := startDispatchProcessWithSettleDelay(t, databaseURL, time.Hour)
	second.waitHealthy(t)
	second.call(t, http.MethodPost, "/api/v1/artifacts/"+issue.Spec+"/edits",
		`{"ops":[{"op":"replace","find":"Ship on Monday?","with":"Ship on Tuesday?"}]}`, http.StatusOK)
	// A kill, not a stop: a stop settles what the documents owe before the process exits.
	if err := second.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the second process: %v", err)
	}
	second.WaitExit(t, "SIGKILL")
	monday := `{"question":"Ship on Monday?","options":[{"label":"Yes","description":"Monday."},{"label":"No","description":"Later."}],"multiple":false,"urgency":"med"}`
	tuesday := `{"question":"Ship on Tuesday?","options":[{"label":"Yes","description":"Monday."},{"label":"No","description":"Later."}],"multiple":false,"urgency":"med"}`
	if _, err := database.Pool.Exec(ctx, `
		update asks set question = $2::jsonb->>'question', edited_at = now() where id = $1::uuid
	`, ask, tuesday); err != nil {
		t.Fatalf("reword the decided ask's row: %v", err)
	}
	// The seq comes from the issue's counter, as every append takes it, so the boot's own appends
	// on the issue take the ones after it.
	if _, err := database.Pool.Exec(ctx, `
		with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select $1, last_seq, 'ask.edited', '{"kind":"system","id":"document-settlement"}', $2::jsonb, false, now()
		from next
	`, issue.Key, `{"id":"`+ask+`",`+tuesday[1:len(tuesday)-1]+`,"previous":`+monday+`}`); err != nil {
		t.Fatalf("seed the rewording's ask.edited: %v", err)
	}
	var last int64
	if err := database.Pool.QueryRow(ctx, `
		with sent as (update events set published_at = now() where published_at is null)
		select coalesce(max(id), 0) from events
	`).Scan(&last); err != nil {
		t.Fatalf("mark the first process's events sent: %v", err)
	}

	_, natsURL := testnats.Start(t)
	started := time.Now()
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: natsURL, SettleDelay: 200 * time.Millisecond})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	process.waitHealthy(t)
	process.WaitForOutput(t, `msg="dispatch: restored decided asks' wordings" restored=1`)
	testwait.Until(t, "the boot's settlement to commit the spec's next version and the outbox to send its event", func() (string, bool) {
		var committed, sent int
		if err := database.Pool.QueryRow(ctx, `
			select count(*), count(published_at) from events where type = 'artifact.version' and id > $1
		`, last).Scan(&committed, &sent); err != nil {
			t.Fatalf("read the spec's artifact.version events: %v", err)
		}
		return fmt.Sprintf("%d artifact.version committed by the boot, %d sent", committed, sent), committed > 0 && sent == committed
	})
	requireSendStampedAtItsCommit(t, process, "owner_topic", started)
}
