package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDeliveryLiveViewsHideHiddenSessionGroupsAndHiddenPRCheckRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const (
		alice = "alice"
		bob   = "bob@example.com"
	)
	seedPeople(t, database, alice, bob)
	clock := clocktest.New(noonToday())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	rig.hubOnClock(clock)
	openIssue := createPlainIssue(t, rig.handler, "OPEN")
	vaultIssue := createPlainIssue(t, rig.handler, "VAULT")
	hideSocketProject(t, rig)
	seedHubSettings(t, database)
	// VAULT's pull requests name the repository too, so bob reads it only while a project that he sees opens it.
	seedExec(t, database, "let OPEN open the repository", `update projects set default_repo = 'acme/widgets' where key = 'OPEN'`)

	for _, use := range []store.SessionUse{
		{Session: "open-crew-session", Person: alice, Project: "OPEN", Broker: true},
		{Session: "open-crew-session-2", Person: alice, Project: "OPEN", Broker: true},
		{Session: "vault-crew-session", Person: alice, Project: "VAULT", Broker: true},
	} {
		if _, err := store.RecordSessionUse(t.Context(), database.Pool, use); err != nil {
			t.Fatalf("record session use %s: %v", use.Session, err)
		}
	}
	visibleGroup := createSessionGroup(t, database, "Visible crew", "open-crew-session")
	mixedGroup := createSessionGroup(t, database, "Mixed crew", "open-crew-session-2", "vault-crew-session")

	now := clock.Now()
	openPR := hubPR(101, now.Add(-2*time.Hour))
	openPR.IssueKey = &openIssue
	openPR.Sessions = []string{"open-crew-session"}
	upsertPR(t, database, openPR)

	for _, head := range []struct {
		number int
		issue  string
	}{
		{101, openIssue},
		{202, vaultIssue},
	} {
		if _, err := database.Pool.Exec(t.Context(), `
			insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at)
			values ('acme/widgets', $1, $2, 'open', $3, $4)
		`, head.number, strings.Repeat("a", 37)+string(rune('0'+head.number/100))+"01", head.issue, now); err != nil {
			t.Fatalf("seed pull_request_heads #%d: %v", head.number, err)
		}
		readHeadWords(t, database, head.number)
	}

	failure := delivery.DeliveryRunConclusionFailure
	jobFailure := delivery.DeliveryJobConclusionFailure
	started, done := now.Add(-3*time.Hour), now.Add(-2*time.Hour)
	for _, run := range []struct {
		id     int64
		pr     int
		job    string
		runURL string
	}{
		{701, 101, "visible-pr-failing-job", "https://github.com/acme/widgets/actions/runs/701"},
		{702, 202, "vault-secret-failing-job", "https://github.com/acme/widgets/actions/runs/702"},
	} {
		prNum := run.pr
		if err := delivery.UpsertRun(t.Context(), database.Pool, delivery.DeliveryRun{
			Repo: "acme/widgets", RunID: run.id, Kind: delivery.DeliveryRunKindPRChecks,
			HeadSHA: "sha" + string(rune('0'+run.id%10)), HeadCommitAt: started, StartedAt: started, CompletedAt: &done,
			Conclusion: &failure, URL: run.runURL, HeadBranch: new("feature"), Event: new("pull_request"), PRNumber: &prNum,
		}); err != nil {
			t.Fatalf("seed check run %d: %v", run.id, err)
		}
		if err := delivery.UpsertRunJobs(t.Context(), database.Pool, "acme/widgets", run.id, nil, []delivery.DeliveryRunJob{{
			Repo: "acme/widgets", RunID: run.id, Name: run.job, StartedAt: &started, CompletedAt: &done, Conclusion: &jobFailure,
		}}, delivery.ListedAfterEnd(nil)); err != nil {
			t.Fatalf("seed check job %d: %v", run.id, err)
		}
	}

	readViews := func(login string) (timelineRaw, pipelineRaw string, groupIDs map[string]bool, failingJobs map[string]int) {
		t.Helper()
		client := rig.dialBuild(t, "dev", asUser(login))
		takeSnapshot := func(sub string) DeliveryLiveSnapshot {
			t.Helper()
			for {
				switch frame := client.next(t, login+" "+sub+" snapshot").(type) {
				case DeliveryLiveFreshness:
				case DeliveryLiveSnapshot:
					if frame.Sub == sub {
						return frame
					}
					t.Fatalf("%s snapshot sub = %q, want %q", login, frame.Sub, sub)
				default:
					t.Fatalf("%s frame = %+v, want the snapshot of %s", login, frame, sub)
				}
			}
		}
		client.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
		tSnap := takeSnapshot("timeline")
		var tl struct {
			SessionGroups []delivery.SessionGroup `json:"session_groups"`
		}
		if err := json.Unmarshal(tSnap.Body, &tl); err != nil {
			t.Fatalf("%s timeline body: %v", login, err)
		}
		groupIDs = map[string]bool{}
		for _, g := range tl.SessionGroups {
			groupIDs[g.ID] = true
		}

		at := now
		client.send(t, deliverySubscribe("pipeline", livePipelineView(&at)))
		pSnap := takeSnapshot("pipeline")
		var pl deliveryPipelineResponse
		if err := json.Unmarshal(pSnap.Body, &pl); err != nil {
			t.Fatalf("%s pipeline body: %v", login, err)
		}
		failingJobs = map[string]int{}
		for _, fj := range pl.PRChecks.FailingJobs {
			failingJobs[fj.Name] = fj.Failures
		}
		return string(tSnap.Body), string(pSnap.Body), groupIDs, failingJobs
	}

	bobTimeline, bobPipeline, bobGroups, bobJobs := readViews(bob)
	if !bobGroups[visibleGroup.ID] {
		t.Errorf("outsider timeline omitted visible group %s: %v", visibleGroup.ID, bobGroups)
	}
	if bobGroups[mixedGroup.ID] || strings.Contains(bobTimeline, "Mixed crew") || strings.Contains(bobTimeline, "vault-crew-session") {
		t.Errorf("outsider timeline leaked mixed group %s: %s", mixedGroup.ID, bobTimeline)
	}
	if bobJobs["visible-pr-failing-job"] != 1 {
		t.Errorf("outsider pipeline missing visible failing job: %v", bobJobs)
	}
	for _, leaked := range []string{"vault-secret-failing-job", "actions/runs/702", vaultIssue} {
		if strings.Contains(bobPipeline, leaked) {
			t.Errorf("outsider pipeline leaked %q: %s", leaked, bobPipeline)
		}
	}
	if count, present := bobJobs["vault-secret-failing-job"]; present || count != 0 {
		t.Errorf("outsider pipeline counted hidden failing job: %v", bobJobs)
	}

	_, _, aliceGroups, aliceJobs := readViews(alice)
	if !aliceGroups[visibleGroup.ID] || !aliceGroups[mixedGroup.ID] {
		t.Errorf("insider timeline groups = %v, want both %s and %s", aliceGroups, visibleGroup.ID, mixedGroup.ID)
	}
	if aliceJobs["visible-pr-failing-job"] != 1 || aliceJobs["vault-secret-failing-job"] != 1 {
		t.Errorf("insider pipeline failing jobs = %v, want both visible and hidden PR failures", aliceJobs)
	}
}
