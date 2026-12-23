package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The window's new check run settles the same head again. Its success wakes the
// released merger through the existing settlement path, and its failure records
// no backward move. Returning early from wakeOnSettlement for merging must fail
// the success row.
func TestWindowSuccessWakesTheMerger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		wasFailing bool
		failing    bool
		check      string
	}{
		{name: "the window clears a held head", check: "merge-window", wasFailing: true},
		{name: "the window holds a head without sending it back", check: "merge-window", failing: true},
		{name: "the renamed window clears a held head", check: "Legion merge order", wasFailing: true},
		{name: "the renamed window holds a head without sending it back", check: "Legion merge order", failing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			setWakeIssuePhase(t, rig.pool, phase.Merging)
			settled := func(generation int64, failing bool) intake.PullRequestChecks {
				fact := laterSettlement("head1", generation)
				fact.CheckRuns = []record.AttemptRun{{Name: tc.check, ID: generation, Conclusion: record.RunSucceeded}}
				if failing {
					fact.CheckRuns[0].Conclusion = record.RunFailed
					fact.Failing = []string{tc.check}
				}
				return fact
			}
			rig.apply("before-window-change", settled(1, tc.wasFailing))
			seedReleasedClaim(t, rig.pool, claim.RoleMerger, "session-merger")

			// Read the role wakeOnSettlement returns without committing its wake.
			// The real intake application below must owe the same start exactly once.
			fact := settled(2, tc.failing)
			var woken []claim.Token
			rollback := errors.New("read wake without committing")
			err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				woken, err = rig.engine.wakeOnSettlement(ctx, tx, fact)
				if err != nil {
					return err
				}
				return rollback
			})
			if !errors.Is(err, rollback) {
				t.Fatalf("read the settlement's woken role: %v", err)
			}
			if merger := wakeToken(t, claim.RoleMerger); !slices.Equal(woken, []claim.Token{merger}) {
				t.Fatalf("wakeOnSettlement returned %q, want the merger's claim %s alone", woken, merger)
			}

			rig.apply("window-change", fact)
			oneWake(t, rig.pool, claim.RoleMerger, pods.WakeChecks, "head1")
			assertPhase(t, rig.pool, phase.Merging)
			pr := recordedPR(t, rig.pool, "LEGION-208")
			want := record.RunSucceeded
			if tc.failing {
				want = record.RunFailed
			}
			if pr.CheckedHead != "head1" || slices.Contains(pr.Failing, tc.check) != tc.failing ||
				len(pr.CheckRuns) != 1 || pr.CheckRuns[0].Name != tc.check || pr.CheckRuns[0].Conclusion != want {
				t.Fatalf("the head's recorded settlement = %+v, want %s at head1 with conclusion %s", pr, tc.check, want)
			}
			assertOutboxCount(t, rig.pool, "dispatch_status", 0)
		})
	}
}

func TestAMarkedRunsConclusionChangeWakesTheMerger(t *testing.T) {
	t.Parallel()
	const name = "Dispatch verification"
	rig := newWakeRigForPR(t, nil, 70)
	setWakeIssuePhase(t, rig.pool, phase.Merging)
	fact := laterSettlement("head1", 1)
	fact.Number = 70
	fact.CheckRuns = append(fact.CheckRuns, record.AttemptRun{
		Name: name, ID: 10, InNoGroup: true,
	})
	rig.apply("first-verification-settlement", fact)
	seedReleasedClaim(t, rig.pool, claim.RoleMerger, "session-merger")

	fact.Generation++
	fact.CheckRuns[1].Conclusion, fact.CheckRuns[1].GitHubConclusion = record.RunFailed, "failure"
	// A newly seen skipped job alone would not wake the merger. The new conclusion of the
	// existing verification run is what makes this settlement worth waking for.
	fact.CheckRuns = append(fact.CheckRuns, record.AttemptRun{
		Name: "skipped-job", ID: 11, Conclusion: record.RunSkipped, GitHubConclusion: "skipped",
	})
	rig.apply("updated-verification-settlement", fact)
	oneWake(t, rig.pool, claim.RoleMerger, pods.WakeChecks, "head1")
	assertPhase(t, rig.pool, phase.Merging)
	pr := recordedPR(t, rig.pool, "LEGION-208")
	marked := slices.IndexFunc(pr.CheckRuns, func(run record.AttemptRun) bool { return run.Name == name })
	if pr.Number != 70 || marked < 0 || pr.CheckRuns[marked].ID != 10 || pr.CheckRuns[marked].Conclusion != record.RunFailed || len(pr.Failing)+len(pr.Cancelled) != 0 {
		t.Fatalf("the merger was woken without the newer conclusion on the same verification run: %+v", pr)
	}
}

func TestASecondaryVerificationAppChangeWakesTheMergerBesideASkip(t *testing.T) {
	t.Parallel()
	for _, changes := range []bool{true, false} {
		t.Run(fmt.Sprintf("secondary_changes=%t", changes), func(t *testing.T) {
			rig := newWakeRigForPR(t, nil, 70)
			setWakeIssuePhase(t, rig.pool, phase.Merging)
			js := testJetStream(t)
			defer startConsume(t, js, rig.pool, rig.engine, nil)()
			const name = "Dispatch verification"
			const subject = "notifications.github.sjawhar.legion.pr.70.checks"
			publish := func(generation int, secondary string, skipped bool) {
				t.Helper()
				type run = map[string]any
				primary := run{"name": name, "id": 300, "app_id": 5341240, "conclusion": "success"}
				other := run{"name": name, "id": 200, "app_id": 5341305, "conclusion": secondary}
				named := []run{primary}
				skips := []string{}
				if skipped {
					named = append(named, run{"name": "skipped-job", "id": 301, "conclusion": "skipped"})
					skips = append(skips, "skipped-job")
				}
				group := func(names []string) map[string]any {
					return map[string]any{"count": len(names), "checks": names}
				}
				payload, err := json.Marshal(map[string]any{
					"kind": "checks", "repo": "sjawhar/legion", "number": "70", "sha": "head1",
					"generation": generation, "snapshot": fmt.Sprintf("snapshot-%d", generation),
					"check_runs": named, "check_runs_by_app": []run{other, primary},
					"failed": group([]string{}), "cancelled": group([]string{}), "passed": group([]string{}),
					"queued": group([]string{}), "running": group([]string{}), "skipped": group(skips),
				})
				if err != nil {
					t.Fatal(err)
				}
				id := fmt.Sprintf("secondary-app-settlement-%d", generation)
				wire, err := json.Marshal(map[string]any{"event_id": id, "source_event_id": id, "source": "github",
					"topic": subject, "dedupe_key": id, "issued_at": wakeAt.UnixMilli(),
					"payload_summary": "checks settled", "payload": string(payload), "trace_id": id})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := js.Publish(t.Context(), subject, wire); err != nil {
					t.Fatal(err)
				}
			}
			publish(1, "failure", false)
			testwait.Eventually(t, "initial settlement recorded", func() bool {
				return recordedPR(t, rig.pool, "LEGION-208").CheckedHead == "head1"
			})
			seedReleasedClaim(t, rig.pool, claim.RoleMerger, "session-merger")
			word := "failure"
			if changes {
				word = "success"
			}
			publish(2, word, true)
			testwait.Eventually(t, "skipped job recorded", func() bool {
				pr := recordedPR(t, rig.pool, "LEGION-208")
				return slices.ContainsFunc(pr.CheckRuns, func(run record.AttemptRun) bool {
					return run.ID == 301 && run.Conclusion == record.RunSkipped
				})
			})
			if changes {
				oneWake(t, rig.pool, claim.RoleMerger, pods.WakeChecks, "head1")
			} else if got := wakeStarts(t, rig.pool); len(got) != 0 {
				t.Fatalf("skip alone woke a worker: %+v", got)
			}
		})
	}
}

func TestASecondaryVerificationAppChangeTellsTheLiveMerger(t *testing.T) {
	t.Parallel()
	rig := newWakeRigForPR(t, nil, 70)
	setWakeIssuePhase(t, rig.pool, phase.Merging)
	merger := string(wakeToken(t, claim.RoleMerger))
	if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, 'LEGION-208', 'LEGION-208', $3, 1, 'session-merger-live', '', 'working', $4, 0, 0, 0, 0)`,
		merger, wakeProjectToken(t), string(claim.RoleMerger), wakeIssueGeneration); err != nil {
		t.Fatalf("seed the live merger claim: %v", err)
	}

	fact := laterSettlement("head1", 1)
	fact.Number = 70
	fact.CheckRuns = []record.AttemptRun{{
		Name: "Dispatch verification", ID: 300, AppID: 5341240, InNoGroup: true,
		Conclusion: record.RunSucceeded, GitHubConclusion: "success",
		SecondaryVerificationAppResults: "5341305:200:failure;",
	}}
	messages := func() []string {
		var bodies []string
		for _, message := range roleMessagesOf(t, rig.pool, "LEGION-208") {
			if message.Role == merger {
				bodies = append(bodies, message.Body)
			}
		}
		return bodies
	}
	rig.apply("first-verification-result", fact)
	if got := len(messages()); got != 1 {
		t.Fatalf("role messages to the live merger after the first settlement = %d, want 1", got)
	}
	fact.Generation++
	fact.CheckRuns[0].SecondaryVerificationAppResults = "5341305:200:success;"
	rig.apply("secondary-app-result-changed", fact)
	notices := messages()
	afterChange := len(notices)
	if afterChange != 2 {
		t.Errorf("role messages to the live merger after only the secondary App changed = %d, want 2", afterChange)
	} else if body := notices[1]; !strings.Contains(body, `"Dispatch verification" from GitHub App 5341305 is now success`) || strings.Contains(body, "Nothing moved on it") {
		t.Errorf("secondary verification notice omitted the change: %q", body)
	}
	fact.Generation++
	rig.apply("secondary-app-result-repeated", fact)
	if got := len(messages()); got != afterChange {
		t.Errorf("role messages to the live merger after repeating the result = %d, want the unchanged count %d", got, afterChange)
	}
}

func TestConfiguredSettlementReplacesAnOlderForeignVerificationView(t *testing.T) {
	t.Parallel()
	rig := newWakeRigForPR(t, nil, 70)
	js := testJetStream(t)
	defer startConsume(t, js, rig.pool, rig.engine, nil)()
	const subject = "notifications.github.sjawhar.legion.pr.70.checks"
	const name = "Dispatch verification"
	publish := func(generation int, apps string, runs, failed string) {
		t.Helper()
		payload := fmt.Sprintf(`{"kind":"checks","repo":"sjawhar/legion","number":"70","sha":"head1","generation":%d,"snapshot":"snapshot-%d",
			"check_runs":[{"name":"ci-ok","id":1,"conclusion":"success"},%s],"verification_apps":%s,
			"failed":%s,"passed":{"count":1,"checks":["ci-ok"]},"cancelled":{"count":0,"checks":[]},
			"queued":{"count":0,"checks":[]},"running":{"count":0,"checks":[]},"skipped":{"count":0,"checks":[]}}`,
			generation, generation, runs, apps, failed)
		id := fmt.Sprintf("configured-app-settlement-%d", generation)
		wire, err := json.Marshal(map[string]any{"event_id": id, "source_event_id": id, "source": "github",
			"topic": subject, "dedupe_key": id, "issued_at": wakeAt.UnixMilli(),
			"payload_summary": "checks settled", "payload": payload, "trace_id": id})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.Publish(t.Context(), subject, wire); err != nil {
			t.Fatal(err)
		}
	}
	readGeneration := func(generation int64) record.PullRequest {
		t.Helper()
		var pr record.PullRequest
		testwait.Eventually(t, "settlement recorded", func() bool {
			pr = recordedPR(t, rig.pool, "LEGION-208")
			return pr.Generation == generation
		})
		return pr
	}
	const foreign = `{"name":"Dispatch verification","id":300,"app_id":41,"conclusion":"failure"}`
	const failure = `{"count":1,"checks":["Dispatch verification"]}`
	publish(1, "null", foreign, failure)
	if pr := readGeneration(1); !slices.Contains(pr.Failing, name) {
		t.Fatalf("the unset settlement did not record the foreign failure: %v", pr.Failing)
	}
	publish(2, `["5341305"]`, `{"name":"Dispatch verification","id":200,"app_id":5341305,"conclusion":"success"}`, `{"count":0,"checks":[]}`)
	// A delayed envelope from an older listener has no App policy. A new ordinary run on
	// it proves it was applied; the remembered policy must still exclude its foreign result.
	publish(3, "null", foreign+`,{"name":"marker","id":301,"app_id":42,"conclusion":"success"}`, failure)
	pr := readGeneration(3)
	i := slices.IndexFunc(pr.CheckRuns, func(run record.AttemptRun) bool { return run.Name == name })
	if i < 0 || pr.CheckRuns[i].AppID != 5341305 || slices.Contains(pr.Failing, name) {
		t.Errorf("configured settlement kept the foreign verification run: runs=%+v, failing=%v", pr.CheckRuns, pr.Failing)
	}
	publish(4, "[]", foreign, failure)
	if pr := readGeneration(4); !slices.Contains(pr.Failing, name) {
		t.Errorf("explicit rollback failed to restore ordinary verification grouping: %v", pr.Failing)
	}
}
