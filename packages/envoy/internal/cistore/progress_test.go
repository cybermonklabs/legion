package cistore

//ci:reads packages/contracts/fixtures/checks-progress/* progressFixture reads failure-beside-running.json

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// progressFixtureFile is packages/contracts/fixtures/checks-progress/failure-beside-running.json:
// what reaches the listener for one head, and the progress payload it publishes for it.
type progressFixtureFile struct {
	CheckRuns []struct {
		ID         uint64 `json:"id"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		ObservedAt string `json:"observed_at"`
		URL        string `json:"url"`
	} `json:"checkRuns"`
	Statuses []struct {
		Context   string `json:"context"`
		State     string `json:"state"`
		CreatedAt string `json:"created_at"`
	} `json:"statuses"`
	Topic   string         `json:"topic"`
	Payload map[string]any `json:"payload"`
}

func progressFixture(t *testing.T) progressFixtureFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-progress", "failure-beside-running.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture progressFixtureFile
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// openProgressStore is openStore with the progress publication on (WithProgress), as the
// listener opens it.
func openProgressStore(t *testing.T, conn *natsgo.Conn) *Store {
	t.Helper()
	st, err := Open(t.Context(), conn, logging.New("test"), WithReplicas(1), WithTTL(time.Hour), WithProgress(true))
	if err != nil {
		t.Fatalf("open cistore: %v", err)
	}
	t.Cleanup(func() { forgetTestSummarizer(st) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := st.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("cache not ready: %v", err)
	}
	return st
}

// deliverFixture records the fixture's check runs and statuses on its head through store.
func deliverFixture(t *testing.T, store *Store, fixture progressFixtureFile) (owner, repo, number, sha string) {
	t.Helper()
	owner, repo, _ = strings.Cut(fixture.Payload["repo"].(string), "/")
	number, sha = fixture.Payload["number"].(string), fixture.Payload["sha"].(string)
	for _, run := range fixture.CheckRuns {
		if err := recordCheck(store, owner, repo, number, sha, run.Name, strconv.FormatUint(run.ID, 10), run.URL, run.Status, run.Conclusion, run.ObservedAt); err != nil {
			t.Fatalf("record %s: %v", run.Name, err)
		}
	}
	for _, status := range fixture.Statuses {
		if _, err := store.recordStatus(context.Background(), contracts.StatusObservation{Owner: owner, Repo: repo, Number: number, SHA: sha,
			Context: status.Context, State: status.State, CreatedAt: status.CreatedAt}); err != nil {
			t.Fatalf("record status %s: %v", status.Context, err)
		}
	}
	waitCacheChecks(t, store, owner, repo, number, sha, len(fixture.CheckRuns))
	return owner, repo, number, sha
}

// published splits pub's envelopes into the progress ones and the settlements.
func published(pub *recPub) (progress, settlements []contracts.Envelope) {
	for _, env := range pub.all() {
		switch {
		case strings.HasSuffix(env.Topic, ".checks-progress"):
			progress = append(progress, env)
		case strings.HasSuffix(env.Topic, ".checks"):
			settlements = append(settlements, env)
		}
	}
	return progress, settlements
}

// A failure beside a check that has not finished is no settlement, and the listener publishes
// none; it publishes the head's progress at once instead, on the pull request's checks-progress
// subject, as the shared fixture says: each check's newest observation with the listener's own
// rule for whether it failed, and each status. The snapshot is the record's.
func TestAFailureBesideARunningCheckPublishesProgressAndNoSettlement(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openProgressStore(t, conn)
	pub := &recPub{}
	fixture := progressFixture(t)
	owner, repo, number, sha := deliverFixture(t, store, fixture)
	runSummaryTick(store, pub, 0, logging.New("test"))
	progress, settlements := published(pub)
	if len(settlements) != 0 || len(progress) != 1 {
		t.Fatalf("published %d settlements and %d progress envelopes, want no settlement and one progress", len(settlements), len(progress))
	}
	if progress[0].Topic != fixture.Topic {
		t.Fatalf("progress topic = %q, want %q", progress[0].Topic, fixture.Topic)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(progress[0].Payload), &got); err != nil {
		t.Fatalf("decode the progress: %v", err)
	}
	state, ok := store.cachedState(Key(owner, repo, number, sha))
	if !ok || got["snapshot"] != state.Hash() {
		t.Fatalf("progress snapshot = %v, want the record's %q", got["snapshot"], state.Hash())
	}
	want := fixture.Payload
	for _, apart := range []string{"snapshot", "observed_at"} {
		delete(got, apart)
		delete(want, apart)
	}
	// The accepted observation's wall-clock order is assigned by the store, not the fixture.
	for _, payload := range []map[string]any{got, want} {
		for _, status := range payload["statuses"].([]any) {
			delete(status.(map[string]any), "observed_at")
		}
	}
	if !reflect.DeepEqual(got, want) {
		gotText, _ := json.Marshal(got)
		wantText, _ := json.Marshal(want)
		t.Fatalf("progress payload =\n%s\nwant\n%s", gotText, wantText)
	}
}

// A progress is published once for each snapshot of the record: a pass over an unchanged record
// publishes none, a repair (the failed check re-run, the running one passing) publishes the new
// observations, and a listener started after the publication publishes nothing again.
func TestProgressIsPublishedOncePerSnapshotAndForEachRepair(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openProgressStore(t, conn)
	pub := &recPub{}
	fixture := progressFixture(t)
	owner, repo, number, sha := deliverFixture(t, store, fixture)
	runSummaryTick(store, pub, time.Hour, logging.New("test"))
	runSummaryTick(store, pub, time.Hour, logging.New("test"))
	if progress, _ := published(pub); len(progress) != 1 {
		t.Fatalf("published %d progress envelopes over an unchanged record, want one", len(progress))
	}
	if err := recordCheck(store, owner, repo, number, sha, "unit", "75", "https://github.com/sjawhar/legion/runs/75", "in_progress", "", "2026-11-29T21:05:00Z"); err != nil {
		t.Fatalf("record the rerun: %v", err)
	}
	waitForRun := func() {
		deadline := time.After(5 * time.Second)
		for {
			if st, ok := store.cachedState(Key(owner, repo, number, sha)); ok && st.Checks["unit"].CheckRunID == 75 {
				return
			}
			select {
			case <-deadline:
				t.Fatal("the cache never took the rerun")
			case <-time.After(15 * time.Millisecond):
			}
		}
	}
	waitForRun()
	runSummaryTick(store, pub, time.Hour, logging.New("test"))
	progress, settlements := published(pub)
	if len(progress) != 2 || len(settlements) != 0 {
		t.Fatalf("published %d progress envelopes and %d settlements after the rerun, want two and none", len(progress), len(settlements))
	}
	var repaired Progress
	if err := json.Unmarshal([]byte(progress[1].Payload), &repaired); err != nil {
		t.Fatalf("decode the repair: %v", err)
	}
	matches := 0
	for _, run := range repaired.CheckRuns {
		if run.Name != "unit" {
			continue
		}
		matches++
		if run.ID != 75 || run.Status != "in_progress" || run.Conclusion != "" || run.Failed {
			t.Fatalf("the repair names unit as %+v, want run 75 in progress and not failed", run)
		}
	}
	if matches != 1 {
		t.Fatalf("repair contains %d unit entries, want exactly one", matches)
	}

	restarted := openProgressStore(t, conn)
	again := &recPub{}
	runSummaryTick(restarted, again, time.Hour, logging.New("test"))
	if progress, _ := published(again); len(progress) != 0 {
		t.Fatalf("a restarted listener published %d progress envelopes of a reported snapshot, want none", len(progress))
	}
}

// A progress's identity is its observations, each with its clock: the same observations keep one
// event id, so a consumer takes a progress published twice once, and a commit status that fails,
// passes and fails again is three progresses, the third with an id of its own. The consumer drops
// an event id it has taken for good, so a recurrence that took the first failure's id would never
// be applied, although its failure is newer than the pass.
func TestARecurringStatusFailureIsANewProgress(t *testing.T) {
	s := State{Owner: "o", Repo: "r", Number: "42", SHA: "head", Statuses: map[string]Status{
		"required": {Context: "required", State: "failure", CreatedAt: "2026-11-29T00:00:00Z"},
	}}
	first, _, err := progressEnvelope(s, 1)
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, err := progressEnvelope(s, 2)
	if err != nil {
		t.Fatal(err)
	}
	if first.EventID != repeated.EventID || first.DedupeKey != repeated.DedupeKey {
		t.Fatalf("the same observations published twice took ids %q and %q, want one", first.EventID, repeated.EventID)
	}
	status := s.Statuses["required"]
	status.State, status.CreatedAt = "success", "2026-11-29T00:01:00Z"
	s.Statuses["required"] = status
	repaired, _, err := progressEnvelope(s, 3)
	if err != nil {
		t.Fatal(err)
	}
	if repaired.EventID == first.EventID {
		t.Fatal("the pass took the failure's event id")
	}
	status.State, status.CreatedAt = "failure", "2026-11-29T00:02:00Z"
	s.Statuses["required"] = status
	recurred, _, err := progressEnvelope(s, 4)
	if err != nil {
		t.Fatal(err)
	}
	if recurred.EventID == first.EventID || recurred.SourceEventID == first.SourceEventID || recurred.DedupeKey == first.DedupeKey {
		t.Fatalf("the later failure took the first failure's event id %q after a pass", recurred.EventID)
	}
}

// Through the summary loop, a status that fails, passes and fails again beside a running check is
// published three times under three event ids, and the receipt of the last publication is its own:
// a listener started after it publishes nothing again.
func TestAStatusThatFailsPassesAndFailsAgainIsPublishedEachTime(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openProgressStore(t, conn)
	pub := &recPub{}
	owner, repo, number, sha := "sjawhar", "legion", "42", "4242424242424242424242424242424242424242"
	if err := recordCheck(store, owner, repo, number, sha, "build", "80", "https://github.com/sjawhar/legion/runs/80", "in_progress", "", "2026-11-29T00:00:00Z"); err != nil {
		t.Fatalf("record the running check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	for i, observed := range []struct{ state, at string }{
		{"failure", "2026-11-29T00:01:00Z"}, {"success", "2026-11-29T00:02:00Z"}, {"failure", "2026-11-29T00:03:00Z"},
	} {
		if _, err := store.recordStatus(context.Background(), contracts.StatusObservation{Owner: owner, Repo: repo, Number: number, SHA: sha,
			Context: "required", State: observed.state, CreatedAt: observed.at}); err != nil {
			t.Fatalf("record the status: %v", err)
		}
		deadline := time.After(5 * time.Second)
		for {
			if st, ok := store.cachedState(Key(owner, repo, number, sha)); ok && st.Statuses["required"].CreatedAt == observed.at {
				break
			}
			select {
			case <-deadline:
				t.Fatalf("the cache never took the status created at %s", observed.at)
			case <-time.After(15 * time.Millisecond):
			}
		}
		runSummaryTick(store, pub, time.Hour, logging.New("test"))
		if progress, _ := published(pub); len(progress) != i+1 {
			t.Fatalf("published %d progress envelopes after the status %s at %s, want %d", len(progress), observed.state, observed.at, i+1)
		}
	}
	progress, _ := published(pub)
	ids := map[string]bool{}
	for _, env := range progress {
		ids[env.EventID] = true
	}
	if len(ids) != 3 {
		t.Fatalf("three progresses took %d event ids, want three: %v", len(ids), ids)
	}
	restarted := openProgressStore(t, conn)
	again := &recPub{}
	runSummaryTick(restarted, again, time.Hour, logging.New("test"))
	if progress, _ := published(again); len(progress) != 0 {
		t.Fatalf("a listener started after the third publication published %d progress envelopes, want none", len(progress))
	}
}

// A progress whose publication failed is published again: by the next pass of the same listener,
// and by a listener started after the failure, since nothing marked it published.
func TestAnUnpublishedProgressIsPublishedAgain(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openProgressStore(t, conn)
	fixture := progressFixture(t)
	deliverFixture(t, store, fixture)
	refused := &recPub{}
	refused.setErr(errors.New("nats: no responders"))
	runSummaryTick(store, refused, time.Hour, logging.New("test"))

	restarted := openProgressStore(t, conn)
	pub := &recPub{}
	runSummaryTick(restarted, pub, time.Hour, logging.New("test"))
	if progress, _ := published(pub); len(progress) != 1 {
		t.Fatalf("a listener started after a failed publication published %d progress envelopes, want one", len(progress))
	}
	refused.setErr(nil)
	runSummaryTick(store, refused, time.Hour, logging.New("test"))
	if progress, _ := published(refused); len(progress) > 1 {
		t.Fatalf("the first listener published %d progress envelopes on its retry, want at most one", len(progress))
	}
}

// A progress too large for the bus is refused whole and logged, never cut into a payload that
// reads as the head's whole progress; and a store opened without progress publishes none.
func TestAProgressPastItsBoundIsRefusedAndOffPublishesNone(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openProgressStore(t, conn)
	store.progressBound = 64
	fixture := progressFixture(t)
	deliverFixture(t, store, fixture)
	pub := &recPub{}
	runSummaryTick(store, pub, time.Hour, logging.New("test"))
	if progress, _ := published(pub); len(progress) != 0 {
		t.Fatalf("published %d progress envelopes past the bound, want none", len(progress))
	}

	off := openStore(t, conn)
	quiet := &recPub{}
	runSummaryTick(off, quiet, time.Hour, logging.New("test"))
	if progress, _ := published(quiet); len(progress) != 0 {
		t.Fatalf("a store opened without progress published %d progress envelopes, want none", len(progress))
	}
}
