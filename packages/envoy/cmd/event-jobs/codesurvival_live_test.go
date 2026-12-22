package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

func TestCodeSurvivalLive(t *testing.T) {
	ctx := t.Context()
	live := telemetrytest.Start(t, telemetrytest.EnvOptions())
	live.Migrate(t)
	const user = "events_code_survival"
	const password = "code-survival-test"
	login := telemetry.Login{User: user, Password: password}
	admin := &clickhouseCodeStore{client: live.Client(telemetrytest.Admin)}
	store, err := newClickhouseCodeStore(ctx, live.URL, login)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(t *testing.T, sql string) {
		t.Helper()
		if err := admin.client.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	text, err := os.ReadFile("testdata/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	for statement := range strings.SplitSeq(string(text), ";") {
		if statement = strings.TrimSpace(statement); statement != "" {
			exec(t, statement)
		}
	}
	exec(t, `INSERT INTO events.code_repositories (version, project, repository, former_names, start_at)
VALUES (1, 'ALPHA', 'example-org/retired', [], '2026-01-01 00:00:00.000'),
       (2, 'ALPHA', 'Example-Org/Example-Repo', [], '2026-01-04 00:00:00.000'),
       (2, 'BETA', 'Example-Org/Example-Repo', ['Example-Org/Old-Name'], '2026-01-01 00:00:00.000')`)

	h := buildSurvivalHistory(t)
	stashed := h.storedMessages("example-org/old-name")
	seq := 0
	message := func(m fakeBusMessage, kind, author string, received time.Time) map[string]any {
		t.Helper()
		seq++
		payload, err := json.Marshal(map[string]string{
			"kind": kind, "action": "closed", "merged": "true", "repo": m.repo,
			"number": strconv.FormatUint(m.pull.Number, 10), "merge_commit_sha": m.pull.MergeCommit,
			"head_ref": m.pull.HeadRef, "author": author, "title": m.pull.Title, "body": m.pull.Body,
			"body_truncated": strconv.FormatBool(m.pull.BodyTruncated), "base_ref": "main", "state": "closed",
		})
		if err != nil {
			t.Fatal(err)
		}
		return map[string]any{"fact_key": strconv.Itoa(seq), "repository": m.repo, "kind": kind,
			"number": m.pull.Number, "received_at": received.Format(millisLayout), "payload": string(payload)}
	}
	other := fakeBusMessage{repo: "example-org/other", pull: pullMessage{Number: 2, MergeCommit: h.m2, Author: "elsewhere"}}
	wrongKind := other
	wrongKind.repo = survivalRepo
	var bodies bytes.Buffer
	encoder := json.NewEncoder(&bodies)
	for _, row := range []map[string]any{
		message(stashed[0], "pr", "older-author", at(0.9)),
		message(stashed[0], "pr", "legion-bot", at(1)),
		message(stashed[1], "pr", "legion-bot", at(4)),
		message(stashed[2], "pr", "legion-bot", at(40)),
		message(other, "pr", "elsewhere", at(2)),
		message(wrongKind, "issue", "elsewhere", at(2)),
	} {
		if err := encoder.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := admin.insert(ctx, "github_deliveries", bodies.Bytes()); err != nil {
		t.Fatal(err)
	}
	github := historyGitHub(t, h, "test-token")
	jobAt := func(t *testing.T, day float64) *codeSurvivalJob {
		return survivalJobAt(t, store, h.remote, github, at(day))
	}
	read := func(t *testing.T) (survivalView, []string, [4]int) {
		t.Helper()
		where := " WHERE repository = " + quote(survivalRepo)
		lines, err := queryRows[linesRecord](ctx, admin, "SELECT * FROM events.code_line_versions"+where+jsonRows)
		if err != nil {
			t.Fatal(err)
		}
		removals, err := queryRows[removalRecord](ctx, admin, "SELECT * FROM events.code_removals"+where+jsonRows)
		if err != nil {
			t.Fatal(err)
		}
		tips, err := queryRows[tipRecord](ctx, admin, "SELECT * FROM events.code_tips"+where+" ORDER BY read_at"+jsonRows)
		if err != nil {
			t.Fatal(err)
		}
		answers, err := queryRows[commitPullRow](ctx, admin, "SELECT * FROM events.code_commit_pulls"+where+jsonRows)
		if err != nil {
			t.Fatal(err)
		}
		var tipList []string
		for _, tip := range tips {
			tipList = append(tipList, tip.Tip)
		}
		return viewOf(lines, removals, tips, survivalRepo), tipList, [4]int{len(lines), len(removals), len(tips), len(answers)}
	}
	check := func(t *testing.T, want survivalView, tips []string) {
		t.Helper()
		got, kept, _ := read(t)
		requireView(t, "stored measurement", got, want)
		if !slices.Equal(kept, tips) {
			t.Fatalf("kept tips = %v, want %v", kept, tips)
		}
	}

	// Hold physical rows so merges cannot hide a repeated insert; CommittedVersionsSurviveAMerge
	// starts them again.
	for _, table := range []string{"code_line_versions", "code_removals", "code_tips", "code_commit_pulls"} {
		exec(t, "SYSTEM STOP MERGES events."+table)
	}
	full := h.historyView()
	if !t.Run("SchemaAndLeastPrivilege", func(t *testing.T) {
		for _, target := range []string{"github_deliveries", "code_repositories"} {
			query := "SELECT count() FROM events." + target
			if _, err := admin.client.Query(ctx, query); err != nil {
				t.Fatalf("control: admin could not read %s: %v", target, err)
			}
			if _, err := store.client.Query(ctx, query); !telemetry.IsCode(err, 497) {
				t.Fatalf("job login read %s: %v, want access denied", target, err)
			}
		}
		if raw := live.Query(t, telemetrytest.Admin, "SELECT count() FROM events.github_deliveries"); raw != "6" {
			t.Fatalf("control: raw deliveries = %q, want six including a different kind and an unlisted repository", raw)
		}
		if visible := live.Query(t, login, "SELECT count() FROM events.github_pull_messages"); visible != "4" {
			t.Fatalf("scoped messages = %q, want four from the listed repository and its former name", visible)
		}
		list, err := store.listedRepositories(ctx)
		if err != nil || len(list) != 2 || slices.ContainsFunc(list, func(row listedRepository) bool { return row.Repository != survivalRepo }) {
			t.Fatalf("repository list = %+v, %v; want only version 2 under the normalized name", list, err)
		}
		for _, lack := range []struct{ make, mend, want string }{
			{"ALTER TABLE events.code_removals DROP COLUMN remover_login", "ALTER TABLE events.code_removals ADD COLUMN remover_login String AFTER remover_head_branch", "events.code_removals has no column remover_login"},
			{"REVOKE SELECT ON events.github_pull_messages FROM " + user, "GRANT SELECT ON events.github_pull_messages TO " + user, "events.github_pull_messages"},
		} {
			exec(t, lack.make)
			err := jobAt(t, 79).run(ctx)
			_, _, rows := read(t)
			if err == nil || !strings.Contains(err.Error(), lack.want) || rows != [4]int{} || github.requests != 0 {
				t.Fatalf("after %s: run = %v, rows = %v, requests = %d; want refusal naming %q, no rows and no requests", lack.make, err, rows, github.requests, lack.want)
			}
			exec(t, lack.mend)
		}
		names := []string{survivalRepo, "example-org/old-name"}
		coverage, err := store.githubCoverage(ctx, names)
		if err != nil || coverage != (githubCoverage{Messages: 4, OldestMillis: at(0.9).UnixMilli()}) {
			t.Fatalf("githubCoverage = %+v, %v; want 4 messages, oldest at day 0.9", coverage, err)
		}
		pulls, err := store.mergedPulls(ctx, names)
		if err != nil || len(pulls) != 3 || !slices.ContainsFunc(pulls, func(p pullMessage) bool { return p.Number == 1 && p.Author == "legion-bot" }) {
			t.Fatalf("mergedPulls = %+v, %v; want the three matching pull requests, with #1's newest author", pulls, err)
		}
	}) {
		return
	}
	if !t.Run("MissingPullRequestMessageUsesGitHub", func(t *testing.T) {
		github.refuse(h.m2)
		if err := jobAt(t, 79).run(ctx); err == nil || !slices.Equal(github.commitReads, []string{h.m2}) {
			t.Fatalf("control: GitHub refused #2, run = %v, commit reads = %v", err, github.commitReads)
		}
		if _, _, rows := read(t); rows != [4]int{} {
			t.Fatalf("control: refused run wrote rows: %v", rows)
		}
		github.refuse("")
		runJob(t, jobAt(t, 80))
		check(t, full, []string{h.m4})
		if github.listReads != 0 || !slices.Equal(github.commitReads, []string{h.m2, h.m2, h.d, h.e}) {
			t.Fatalf("GitHub list reads = %d, commit reads = %v; want only #2 twice (one refusal) and both direct commits once", github.listReads, github.commitReads)
		}
	}) {
		return
	}
	if !t.Run("AncestorPushMarksPullRequestsGone", func(t *testing.T) {
		one, two := full.lines[1], full.lines[2]
		one.LinesSurvived, two.LinesSurvived = 7, 8
		want := survivalView{
			lines:    map[uint64]linesRecord{1: one, 2: two, 3: gone(full.lines[3]), 4: gone(full.lines[4])},
			removals: map[uint64][]removalRecord{1: {h.removedBy2(1, 3)}},
		}
		before, _, _ := read(t)
		if equalViews(before, want) {
			t.Fatal("control: the old tip already looks like the force-pushed history")
		}
		h.remote.push(h.m2)
		runJob(t, jobAt(t, 81))
		check(t, want, []string{h.m4, h.m2})
	}) {
		return
	}
	if !t.Run("RestoringTheTipClearsGone", func(t *testing.T) {
		before, _, _ := read(t)
		if equalViews(before, full) {
			t.Fatal("control: the shortened branch already looks like the restored history")
		}
		h.remote.push(h.m4)
		runJob(t, jobAt(t, 82))
		check(t, full, []string{h.m4, h.m2, h.m4})
	}) {
		return
	}
	x := h.remote.merge(at(100), h.m1, h.m4)
	if !t.Run("SecondParentPushMarksSkippedMergesGoneAndCachesZero", func(t *testing.T) {
		one := full.lines[1]
		one.LinesSurvived = 10
		want := survivalView{
			lines:    map[uint64]linesRecord{1: one, 2: gone(full.lines[2]), 3: gone(full.lines[3]), 4: gone(full.lines[4])},
			removals: map[uint64][]removalRecord{},
		}
		before, _, _ := read(t)
		if equalViews(before, want) {
			t.Fatal("control: keeping rows reachable through the second parent already matches the first-parent result")
		}
		h.remote.push(x)
		// A failed GitHub read must not become a cached answer of zero.
		github.refuse(x)
		asked := len(github.commitReads)
		if err := jobAt(t, 140).run(ctx); err == nil || !slices.Equal(github.commitReads[asked:], []string{x}) {
			t.Fatalf("control: GitHub refused the merge, run = %v, new reads = %v", err, github.commitReads[asked:])
		}
		if got := live.Query(t, telemetrytest.Admin, "SELECT count() FROM events.code_commit_pulls WHERE commit = "+quote(x)); got != "0" {
			t.Fatalf("control: refused answer became a cached row: %s", got)
		}
		github.refuse("")
		asked = len(github.commitReads)
		runJob(t, jobAt(t, 141))
		check(t, want, []string{h.m4, h.m2, h.m4, x})
		if !slices.Equal(github.commitReads[asked:], []string{x}) {
			t.Fatalf("new commit reads = %v; want only %s once", github.commitReads[asked:], x)
		}
		if got := live.Query(t, telemetrytest.Admin, "SELECT pull_request FROM events.code_commit_pulls WHERE commit = "+quote(x)); got != "0" {
			t.Fatalf("stored answer = %q; want one row with pull_request = 0", got)
		}
	}) {
		return
	}
	if !t.Run("SecondRunAsksAndWritesNothing", func(t *testing.T) {
		before, _, rows := read(t)
		if slices.Contains(rows[:], 0) || github.requests == 0 {
			t.Fatalf("control: first runs did not write every table and ask GitHub: rows %v, requests %d", rows, github.requests)
		}
		asked := github.requests
		work := t.TempDir()
		cmd := testCommand(t, "code-survival")
		cmd.Env = append(cmd.Env,
			"EVENT_JOBS_CLICKHOUSE_URL="+live.URL, "EVENT_JOBS_CLICKHOUSE_USER="+user,
			"EVENT_JOBS_CLICKHOUSE_PASSWORD="+password, "EVENT_JOBS_WORK_DIR="+work,
			"GITHUB_TOKEN=test-token", "GITHUB_API_URL="+github.server.URL, "CODE_SURVIVAL_GIT_BASE="+h.remote.base)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("event-jobs code-survival: %v: %s", err, out)
		}
		after, _, got := read(t)
		requireView(t, "repeated run", after, before)
		if got != rows || github.requests != asked {
			t.Fatalf("repeat changed row counts from %v to %v and sent %d GitHub requests", rows, got, github.requests-asked)
		}
		if left, err := os.ReadDir(work); err != nil || len(left) != 0 {
			t.Fatalf("files left in work directory: %v, %v", left, err)
		}
	}) {
		return
	}
	// A stopped run's newer row of #1, stamped after every stored row, with no tip, and then a
	// merge: the stamp is in the key, so the merge keeps both rows, and the job and the readers
	// read the committed run's row. The control: the newer row is the newest #1 holds.
	if !t.Run("CommittedVersionsSurviveAMerge", func(t *testing.T) {
		before, _, _ := read(t)
		stored, err := store.storedPulls(ctx, survivalRepo)
		if err != nil {
			t.Fatal(err)
		}
		newest, err := store.newestStamp(ctx, survivalRepo)
		if err != nil {
			t.Fatal(err)
		}
		stamp := time.UnixMilli(newest + 1000).UTC().Format(millisLayout)
		row := before.lines[1]
		row.CountedAt, row.LinesSurvived = stamp, 0
		body, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		exec(t, "INSERT INTO events.code_line_versions FORMAT JSONEachRow\n"+string(body))
		exec(t, "SYSTEM START MERGES events.code_line_versions")
		exec(t, "OPTIMIZE TABLE events.code_line_versions FINAL")
		if got := live.Query(t, telemetrytest.Admin, "SELECT count() > 1, toString(max(counted_at)) FROM events.code_line_versions WHERE repository = "+
			quote(survivalRepo)+" AND pull_request = 1"); got != "1\t"+stamp {
			t.Fatalf("control: #1's rows after the merge read %q, want several, the newest the stopped run's %s", got, stamp)
		}
		after, _, _ := read(t)
		requireView(t, "committed rows after the merge", after, before)
		again, err := store.storedPulls(ctx, survivalRepo)
		if err != nil || !slices.EqualFunc(again, stored, func(a, b storedPull) bool { return reflect.DeepEqual(a, b) }) {
			t.Fatalf("the job's stored pull requests after the merge = %+v, %v; want %+v", again, err, stored)
		}
	}) {
		return
	}
	// An insert of the job's login that its client left: it reads a row a second, and the store
	// keeps running it after the client goes. A sync leaves it running (the control), and the next
	// run's settle ends it before the run stamps, so nothing of it lands.
	t.Run("AStatementLeftRunningEndsBeforeTheRunStamps", func(t *testing.T) {
		newest, err := store.newestStamp(ctx, survivalRepo)
		if err != nil {
			t.Fatal(err)
		}
		stamp := time.UnixMilli(newest + 1000).UTC().Format(millisLayout)
		running := func() string {
			return live.Query(t, telemetrytest.Admin, "SELECT count() FROM system.processes WHERE user = "+quote(user)+
				" AND query LIKE 'INSERT INTO events.code_line_versions%'")
		}
		left, leave := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			done <- store.client.Exec(left, "INSERT INTO events.code_line_versions (repository, pull_request, counted_at) SELECT "+
				quote(survivalRepo)+", 900 + number, toDateTime64("+quote(stamp)+", 3, 'UTC') FROM numbers(60) WHERE sleepEachRow(1) = 0 SETTINGS max_block_size = 1")
		}()
		for deadline := time.Now().Add(30 * time.Second); running() != "1"; time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the slow insert never ran")
			}
		}
		leave()
		<-done
		time.Sleep(time.Second)
		exec(t, "SYSTEM SYNC REPLICA events.code_line_versions")
		if got := running(); got != "1" {
			t.Fatalf("control: after its client left and a sync, the insert runs %s times, want once", got)
		}
		runJob(t, jobAt(t, 142))
		if got := running(); got != "0" {
			t.Fatalf("after the run the left insert still runs %s times", got)
		}
		if got := live.Query(t, telemetrytest.Admin, "SELECT count() FROM events.code_line_versions WHERE counted_at = toDateTime64("+
			quote(stamp)+", 3, 'UTC')"); got != "0" {
			t.Fatalf("the left insert landed %s rows", got)
		}
	})
}
