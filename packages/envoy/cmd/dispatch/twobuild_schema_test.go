//go:build twobuild

// The schema half of the two-build suite: the earlier build serving alone on this tree's schema,
// which has no repository mapping table and no index of the events that once shadowed it
// (twobuild_harness_test.go holds the harness every twobuild_*_test.go starts its builds with).

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/testnats"
)

// defaultRepoMigration is migration 20261119000230, which added projects.default_repo and filled
// it with no event. A read at a cut before its applied_at finds no record of a project's default
// repository, so it answers none (asof's projectsShadow, as the earlier build carries it).
const defaultRepoMigration = 20261119000230

// schemaPullRequest is the number of the acme/deploy pull request the row publishes a merge of.
const schemaPullRequest = 7001

// headAttributedWithin is how long the row waits for the earlier build's intake to write that pull
// request's head row, attributed to the row's issue.
const headAttributedWithin = 60 * time.Second

// The earlier build serves this tree's schema, which has no repository mapping table: while a
// release rolls, the build before it serves the database the rollout migrated, so it boots on that
// schema and answers each read that once read the table. The row takes the lane database, which
// the earlier build (DISPATCH_PREVIOUS_BUILD) migrated from empty and this tree then migrated
// forward (laneDatabase), and starts only the earlier build on it, with a GitHub App, the loopback
// GitHub of the bus half (pullRequestFake) and the delivery settings its intake routes by
// (seedPullRequestSettings).
//
// Through that build it makes a project whose default repository is acme/deploy and an issue of
// it that names no repository of its own, and reads the issue: 200, resolved_repo acme/deploy. It
// then moves the applied_at of migration 20261119000230 past the issue's creation, as
// TestAnIssueReadAtACutResolvesNoDefaultWithTheMappingTableDropped in internal/dispatch/api does
// (in a fresh database that migration ran before any issue existed), and reads the issue at a cut
// between the two: 200, resolved_repo null, since no record gives the project's default before
// that migration. A build whose read at a cut still reads the mapping table fails that read:
// legion-envoy-v35.65.4, whose shadow of a project's default repository reads it, is such a build.
//
// It publishes a merge of an acme/deploy pull request whose head branch is legion/<key> and whose
// body cites dispatch://<key>, which are what the intake's head write attributes a pull request by
// (Intake.recordPullRequestHead, attributeHead), and waits for the build to store the pull
// request's head row with the issue as its issue_key. Last, the build's log holds no line at
// ERROR that a database statement failed with (a SQLSTATE): a read of a dropped table fails so,
// as legion-envoy-v35.65.4's does (relation "public.repo_projects" does not exist, 42P01). The
// row reads only those lines, because the delivery reconcile's first pass starts at a random
// moment of the build's first 5 minutes and reads GitHub calls the loopback GitHub does not
// answer (the App's installations, the deploy and PR-checks workflow runs), and logs each at
// ERROR when it falls inside the row. The read at the cut and the wait for the head row report
// and go on, so the log is read whatever they found.
func TestAnEarlierBuildServesTheSchemaWithNoMappingTable(t *testing.T) {
	builds := newTwoBuilds(t)
	seedPullRequestSettings(t, builds)
	fake := startPullRequestFake(0)
	previous := builds.startPrevious(t, githubAppEnv(t, fake.serve(t, builds.previousName())))
	ctx := context.Background()

	project := uniqueProjectKey(t, "DROP")
	previous.createProject(t, project, "No mapping table")
	previous.call(t, http.MethodPut, "/api/v1/projects/"+project+"/default-repository",
		jsonBody(t, map[string]string{"repo": "acme/deploy"}), http.StatusOK)
	key, _ := previous.createIssueIn(t, project, "An issue with no repository of its own", "A spec.")
	issuePath := "/api/v1/issues/" + key
	read := getJSON(t, previous, issuePath, nil)
	if got := resolvedRepoMember(read); got != `"acme/deploy"` {
		t.Fatalf("GET %s on the %s answered resolved_repo %s, want \"acme/deploy\", the default repository of project %s: %s",
			issuePath, builds.previousName(), got, project, read)
	}

	// The cut is just before the migration's new applied_at, and after the issue's creation.
	var appliedAt time.Time
	if err := builds.database.Pool.QueryRow(ctx,
		`update schema_migrations set applied_at = clock_timestamp() where version = $1 returning applied_at`,
		defaultRepoMigration).Scan(&appliedAt); err != nil {
		t.Fatalf("move the applied_at of migration %d past %s's events: %v", defaultRepoMigration, key, err)
	}
	cut := asof.CutAt(appliedAt.Add(-time.Microsecond))
	var created time.Time
	if err := builds.database.Pool.QueryRow(ctx,
		`select created_at from events where issue_key = $1 and type = 'issue.created'`, key).Scan(&created); err != nil {
		t.Fatalf("read the time of %s's issue.created: %v", key, err)
	}
	if created.After(cut.Time()) {
		t.Fatalf("%s was created at %s, after the cut %s, which is just before migration %d's applied_at %s: want the issue created at or before the cut",
			key, created.Format(time.RFC3339Nano), cut, defaultRepoMigration, appliedAt.Format(time.RFC3339Nano))
	}
	atCut := issuePath + "?" + url.Values{"as_of": {cut.String()}}.Encode()
	answer := previous.send(t, http.MethodGet, atCut, "", asUser(dispatchTestLogin))
	if got := resolvedRepoMember(answer.body); answer.status != http.StatusOK || got != "null" {
		t.Errorf("GET %s on the %s answered %s (resolved_repo %s), want 200 with resolved_repo null: at a cut before migration %d's applied_at (%s) no record gives the default repository of project %s",
			atCut, builds.previousName(), answer, got, defaultRepoMigration, appliedAt.Format(time.RFC3339Nano), project)
	}

	js, err := testnats.Connect(t, builds.nats).JetStream()
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	waitForBound(t, previous, builds.previousName(), bus.DispatchDeliveryDurable, 0, 60*time.Second)
	publishMergedPullRequestWith(t, js, schemaPullRequest, "twobuild-schema-"+key, map[string]string{
		"head_ref": "legion/" + key,
		"body":     "The work of dispatch://" + key + ".",
	})
	waitForHeadIssue(t, builds, schemaPullRequest, key, headAttributedWithin)

	for _, line := range previous.logLines("level=ERROR", "SQLSTATE") {
		t.Errorf("the %s logged a database error, want none while it serves this tree's schema: %s", builds.previousName(), line)
	}
}

// resolvedRepoMember is the resolved_repo member of an issue read's answer, as the JSON the answer
// sends it in (`"owner/name"` or `null`), and a phrase saying so where the answer carries none.
func resolvedRepoMember(answer []byte) string {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(answer, &members); err != nil {
		return "absent (the answer is no JSON object: " + err.Error() + ")"
	}
	raw, present := members["resolved_repo"]
	if !present {
		return "absent"
	}
	return string(raw)
}

// waitForHeadIssue waits up to within for pull_request_heads to hold acme/deploy's pull request
// number with issue as its issue_key, polling the database, and fails the test with the row it
// read last and the earlier build's output when within passes first.
func waitForHeadIssue(t *testing.T, builds *twoBuilds, number int, issue string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		var stored *string
		err := builds.database.Pool.QueryRow(context.Background(),
			`select issue_key from pull_request_heads where repo = $1 and number = $2`, "acme/deploy", number).Scan(&stored)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the head row of acme/deploy#%d: %v", number, err)
		}
		if stored != nil && *stored == issue {
			return
		}
		if time.Now().After(deadline) {
			held := "no row"
			switch {
			case err == nil && stored == nil:
				held = "a row with no issue_key"
			case err == nil:
				held = "a row with issue_key " + *stored
			}
			t.Errorf("pull_request_heads holds %s for acme/deploy#%d %v after its merge was published, want a row with issue_key %s, which its head branch legion/%s and its body cite; the %s's output:\n%s",
				held, number, within, issue, issue, builds.previousName(), builds.previous().Output.String())
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}
