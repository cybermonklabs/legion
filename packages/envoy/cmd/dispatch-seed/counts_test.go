package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var uuidV4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// TestSeedAtTheCiCounts seeds databases from resolved counts files (--counts) and holds every
// promise of the shape seeder: row counts, live document text through docs.Service, the subjects
// file, the empty shape, flag and filled-database refusals, repeatability across two databases,
// and variable block-ask counts.
func TestSeedAtTheCiCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	ciPath := filepath.Join("testdata", "counts-ci.json")
	emptyPath := filepath.Join("testdata", "counts-empty.json")
	ciCounts, err := readShapeCounts(ciPath)
	if err != nil {
		t.Fatalf("read %s: %v", ciPath, err)
	}

	first, second := storetest.Open(t), storetest.Open(t)
	subjectsFirst := filepath.Join(t.TempDir(), "subjects-first.json")
	subjectsSecond := filepath.Join(t.TempDir(), "subjects-second.json")

	if err := seedCounts(ctx, first, ciCounts, subjectsFirst, io.Discard); err != nil {
		t.Fatalf("seed first ci database: %v", err)
	}
	if err := seedCounts(ctx, second, ciCounts, subjectsSecond, io.Discard); err != nil {
		t.Fatalf("seed second ci database: %v", err)
	}

	rawSubjects, err := os.ReadFile(subjectsFirst)
	if err != nil {
		t.Fatalf("read subjects file: %v", err)
	}
	var subj ShapeSubjects
	if err := json.Unmarshal(rawSubjects, &subj); err != nil {
		t.Fatalf("decode subjects file: %v", err)
	}

	t.Run("writes each count of the ci shape", func(t *testing.T) {
		var projectIssues int
		if err := first.Pool.QueryRow(ctx, `select count(*) from issues where project_key = $1`, subj.Project).Scan(&projectIssues); err != nil {
			t.Fatalf("count issues of %s: %v", subj.Project, err)
		}
		if projectIssues != ciCounts.ProjectIssues {
			t.Errorf("issues of %s = %d, want %d", subj.Project, projectIssues, ciCounts.ProjectIssues)
		}

		var markerIssues int
		if err := first.Pool.QueryRow(ctx, `select count(*) from issues where project_key = $1`, subj.MarkerProject).Scan(&markerIssues); err != nil {
			t.Fatalf("count issues of marker project %s: %v", subj.MarkerProject, err)
		}
		if markerIssues != 1 {
			t.Errorf("issues of marker project %s = %d, want 1", subj.MarkerProject, markerIssues)
		}

		var comments int
		if err := first.Pool.QueryRow(ctx, `select count(*) from comments where issue_key = $1`, subj.SubjectIssue).Scan(&comments); err != nil {
			t.Fatalf("count comments on %s: %v", subj.SubjectIssue, err)
		}
		if comments != ciCounts.SubjectIssue.Comments {
			t.Errorf("comments on %s = %d, want %d", subj.SubjectIssue, comments, ciCounts.SubjectIssue.Comments)
		}

		// Comments with a `#` candidate follow question-map-load's commentBody rule:
		// `candidates` comments hold a `#` token, and the even half of them name a block ask of
		// A's spec and are indexed into `refs` by the server's reference reader.
		var candidateBodies int
		if err := first.Pool.QueryRow(ctx, `
			select count(*) from comments where issue_key = $1 and body ~ '(^|[[:space:]])#[A-Za-z0-9_-]+'
		`, subj.SubjectIssue).Scan(&candidateBodies); err != nil {
			t.Fatalf("count candidate comments on %s: %v", subj.SubjectIssue, err)
		}
		if candidateBodies != ciCounts.SubjectIssue.Candidates {
			t.Errorf("comments with a # candidate on %s = %d, want %d", subj.SubjectIssue, candidateBodies, ciCounts.SubjectIssue.Candidates)
		}

		var indexedRefs int
		if err := first.Pool.QueryRow(ctx, `
			select count(distinct r.from_id)
			from refs r
			join comments c on c.id::text = r.from_id
			join asks a on a.id::text = r.to_id
			where r.from_kind = 'comment'
			  and r.to_kind = 'ask'
			  and c.issue_key = $1
			  and a.block_artifact_id = $2::uuid
		`, subj.SubjectIssue, subj.SpecArtifactID).Scan(&indexedRefs); err != nil {
			t.Fatalf("count indexed # candidate refs on %s: %v", subj.SubjectIssue, err)
		}
		wantResolved := (ciCounts.SubjectIssue.Candidates + 1) / 2
		if indexedRefs != wantResolved {
			t.Errorf("comments with indexed block-ask refs on %s = %d, want %d", subj.SubjectIssue, indexedRefs, wantResolved)
		}

		// One comment holds solely the GitHub issue URL so the issue page renders a GitHub card.
		var cardComments int
		if err := first.Pool.QueryRow(ctx, `
			select count(*) from comments where issue_key = $1 and body = $2
		`, subj.SubjectIssue, subj.GitHubCardURL).Scan(&cardComments); err != nil {
			t.Fatalf("count GitHub card comments on %s: %v", subj.SubjectIssue, err)
		}
		if cardComments != 1 {
			t.Errorf("GitHub card comments on %s = %d, want 1", subj.SubjectIssue, cardComments)
		}

		// The second comment that holds no candidate cites P's third issue, so the issue page reads
		// that issue's summary as it loads; no comment of A cites B, so the measure's
		// comment.created, which cites B, adds a reference the page did not hold.
		companion := shapeProjectKey + "-3"
		var companionComments, companionRefs, secondRefs int
		if err := first.Pool.QueryRow(ctx, `
			select (select count(*) from comments where issue_key = $1 and body ~ ('\m' || $2 || '\M')),
			       (select count(distinct r.from_id) from refs r join comments c on c.id::text = r.from_id
			        where r.from_kind = 'comment' and r.to_kind = 'issue' and r.to_id = $2 and c.issue_key = $1),
			       (select count(*) from refs r join comments c on c.id::text = r.from_id
			        where r.from_kind = 'comment' and r.to_kind = 'issue' and r.to_id = $3 and c.issue_key = $1)
		`, subj.SubjectIssue, companion, subj.SecondIssue).Scan(&companionComments, &companionRefs, &secondRefs); err != nil {
			t.Fatalf("count the comments on %s that cite %s and %s: %v", subj.SubjectIssue, companion, subj.SecondIssue, err)
		}
		if companionComments != 1 || companionRefs != 1 {
			t.Errorf("comments on %s citing %s = %d, indexed as a reference to it = %d, want 1 and 1", subj.SubjectIssue, companion, companionComments, companionRefs)
		}
		if secondRefs != 0 {
			t.Errorf("references from comments on %s to %s = %d, want 0", subj.SubjectIssue, subj.SecondIssue, secondRefs)
		}

		var regularAsks, blockAsks int
		if err := first.Pool.QueryRow(ctx, `
			select count(*) filter (where block_id is null),
			       count(*) filter (where block_id is not null)
			from asks
			where issue_key = $1 and state = 'open'
		`, subj.SubjectIssue).Scan(&regularAsks, &blockAsks); err != nil {
			t.Fatalf("count asks on %s: %v", subj.SubjectIssue, err)
		}
		if regularAsks != ciCounts.SubjectIssue.Asks {
			t.Errorf("open regular asks on %s = %d, want %d", subj.SubjectIssue, regularAsks, ciCounts.SubjectIssue.Asks)
		}
		if blockAsks != ciCounts.SubjectIssue.BlockAsks {
			t.Errorf("open block asks on %s = %d, want %d", subj.SubjectIssue, blockAsks, ciCounts.SubjectIssue.BlockAsks)
		}

		var inboxOpenAsks, readerWaiting int
		if err := first.Pool.QueryRow(ctx, `
			select count(*),
			       count(*) filter (where coalesce(a.asked_of, i.assignee, p.default_assignee) = $1)
			from asks a
			left join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			join projects p on p.key = coalesce(i.project_key, ar.project_key)
			where a.state = 'open' and (i.key is null or i.closed_at is null)
		`, subj.Reader).Scan(&inboxOpenAsks, &readerWaiting); err != nil {
			t.Fatalf("count inbox open asks: %v", err)
		}
		if inboxOpenAsks != ciCounts.InboxOpenAsks {
			t.Errorf("inbox open asks = %d, want %d", inboxOpenAsks, ciCounts.InboxOpenAsks)
		}
		if readerWaiting != ciCounts.ReaderWaitingAsks {
			t.Errorf("open asks waiting on %s = %d, want %d", subj.Reader, readerWaiting, ciCounts.ReaderWaitingAsks)
		}

		// Every seeded event is already published and no background work remains owed.
		var unpublished int
		if err := first.Pool.QueryRow(ctx, `select count(*) from events where published_at is null`).Scan(&unpublished); err != nil {
			t.Fatalf("count unpublished events: %v", err)
		}
		if unpublished != 0 {
			t.Errorf("unpublished events = %d, want 0", unpublished)
		}
		assertNoOwedWork(t, first, staleExcerptCounts)
		assertEventCountersMatch(t, first)
		assertEveryAskHasItsOpeningEvent(t, first)
		assertSearchTableHoldsEveryItem(t, first)
	})

	t.Run("the subject issue's spec reads back whole through the document service", func(t *testing.T) {
		docService := docs.New(docs.Deps{Store: first, Events: events.NewBroker(), Origins: seedOrigins})
		defer func() {
			if err := docService.Shutdown(ctx); err != nil {
				t.Errorf("shutdown document service: %v", err)
			}
		}()
		got, err := docService.TextWithAsks(ctx, subj.SpecArtifactID, false)
		if err != nil {
			t.Fatalf("TextWithAsks(%s): %v", subj.SpecArtifactID, err)
		}
		if len(got.Markdown) != ciCounts.SubjectIssue.SpecBytes {
			t.Errorf("len(spec markdown) = %d, want %d", len(got.Markdown), ciCounts.SubjectIssue.SpecBytes)
		}
		if len(got.Asks) != ciCounts.SubjectIssue.BlockAsks {
			t.Errorf("len(spec asks) = %d, want %d", len(got.Asks), ciCounts.SubjectIssue.BlockAsks)
		}
	})

	t.Run("the subjects file names a row for each route parameter it seeds", func(t *testing.T) {
		if subj.Empty {
			t.Fatal("ci subjects marked empty")
		}
		if subj.Reader != "alice" || subj.OtherPerson != "bob" {
			t.Errorf("people = (%q, %q), want (alice, bob)", subj.Reader, subj.OtherPerson)
		}
		for _, login := range []string{subj.Reader, subj.OtherPerson} {
			var exists bool
			if err := first.Pool.QueryRow(ctx, `select exists(select 1 from people where email = $1)`, login).Scan(&exists); err != nil || !exists {
				t.Errorf("people row for %q missing (err=%v)", login, err)
			}
		}
		for label, key := range map[string]string{"project": subj.Project, "marker_project": subj.MarkerProject} {
			var exists bool
			if err := first.Pool.QueryRow(ctx, `select exists(select 1 from projects where key = $1)`, key).Scan(&exists); err != nil || !exists {
				t.Errorf("%s %q missing from projects (err=%v)", label, key, err)
			}
		}
		if subj.Project == subj.MarkerProject {
			t.Errorf("project and marker_project collide on %q", subj.Project)
		}
		for label, key := range map[string]string{
			"subject_issue": subj.SubjectIssue,
			"second_issue":  subj.SecondIssue,
			"marker_issue":  subj.MarkerIssue,
		} {
			var exists bool
			if err := first.Pool.QueryRow(ctx, `select exists(select 1 from issues where key = $1)`, key).Scan(&exists); err != nil || !exists {
				t.Errorf("%s %q missing from issues (err=%v)", label, key, err)
			}
		}
		if subj.SubjectIssue == subj.SecondIssue {
			t.Errorf("subject_issue and second_issue collide on %q", subj.SubjectIssue)
		}
		var specSlug string
		if err := first.Pool.QueryRow(ctx, `
			select slug from artifacts where id = $1::uuid and issue_key = $2 and is_primary
		`, subj.SpecArtifactID, subj.SubjectIssue).Scan(&specSlug); err != nil {
			t.Fatalf("read primary spec artifact %s: %v", subj.SpecArtifactID, err)
		}
		if specSlug != subj.SpecSlug {
			t.Errorf("spec_slug = %q, database holds %q", subj.SpecSlug, specSlug)
		}
		var askExists bool
		if err := first.Pool.QueryRow(ctx, `
			select exists(select 1 from asks where id = $1::uuid and issue_key = $2 and state = 'open')
		`, subj.SubjectAskID, subj.SubjectIssue).Scan(&askExists); err != nil || !askExists {
			t.Errorf("subject_ask_id %q missing on %s (err=%v)", subj.SubjectAskID, subj.SubjectIssue, err)
		}
		var prKind string
		if err := first.Pool.QueryRow(ctx, `
			select kind from issue_external_links where issue_key = $1 and url = $2
		`, subj.SubjectIssue, subj.PullRequestURL).Scan(&prKind); err != nil || prKind != "github_pr" {
			t.Errorf("pull_request_url %q not linked as github_pr on %s (kind=%q, err=%v)", subj.PullRequestURL, subj.SubjectIssue, prKind, err)
		}
		if len(subj.RosterSessions) != ciCounts.RosterAgents {
			t.Errorf("len(roster_sessions) = %d, want %d", len(subj.RosterSessions), ciCounts.RosterAgents)
		}
		seen := map[string]bool{}
		for i, id := range subj.RosterSessions {
			if !uuidV4Pattern.MatchString(id) {
				t.Errorf("roster_sessions[%d] = %q, want a v4 UUID", i, id)
			}
			if seen[id] {
				t.Errorf("roster_sessions[%d] = %q duplicates an earlier session id", i, id)
			}
			seen[id] = true
		}
	})

	t.Run("the empty shape writes no row", func(t *testing.T) {
		// A migrated database, which Seed migrates again as it does any (store.Migrate is a no-op
		// at the head): dropping the public schema to make it unmigrated would take the `vector`
		// extension with it, which the test role may not create.
		emptyDB := storetest.Open(t)
		emptySubjectsPath := filepath.Join(t.TempDir(), "subjects-empty.json")
		if err := Seed(ctx, Options{
			DatabaseURL:  databaseURLOf(t, emptyDB),
			CountsPath:   emptyPath,
			SubjectsPath: emptySubjectsPath,
			Migrate:      true,
			Out:          io.Discard,
		}); err != nil {
			t.Fatalf("Seed empty shape: %v", err)
		}
		var projects, issues int
		if err := emptyDB.Pool.QueryRow(ctx, `select (select count(*) from projects), (select count(*) from issues)`).Scan(&projects, &issues); err != nil {
			t.Fatalf("count projects and issues after empty seed: %v", err)
		}
		if projects != 0 || issues != 0 {
			t.Errorf("empty shape wrote %d projects and %d issues, want 0 and 0", projects, issues)
		}
		raw, err := os.ReadFile(emptySubjectsPath)
		if err != nil {
			t.Fatalf("read empty subjects file: %v", err)
		}
		var emptySubj ShapeSubjects
		if err := json.Unmarshal(raw, &emptySubj); err != nil {
			t.Fatalf("decode empty subjects file: %v", err)
		}
		if !emptySubj.Empty || emptySubj.Project != "" || emptySubj.SubjectIssue != "" || len(emptySubj.RosterSessions) != 0 {
			t.Errorf("empty subjects = %+v, want Empty=true and empty fields", emptySubj)
		}
	})

	t.Run("--counts refuses --scale and --profile, and --counts refuses a database that holds rows", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(ctx, []string{
			"--database-url", databaseURLOf(t, first),
			"--counts", ciPath,
			"--scale", "0.01",
		}, &stdout, &stderr)
		if code != 2 {
			t.Errorf("run(--counts + --scale) = %d, want 2; stderr=%q", code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "--counts") || !strings.Contains(stderr.String(), "--scale") {
			t.Errorf("stderr = %q, want a refusal naming --counts and --scale", stderr.String())
		}

		stdout.Reset()
		stderr.Reset()
		code = run(ctx, []string{
			"--database-url", databaseURLOf(t, first),
			"--counts", ciPath,
			"--profile", expertPressProfile,
		}, &stdout, &stderr)
		if code != 2 {
			t.Errorf("run(--counts + --profile) = %d, want 2; stderr=%q", code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "--counts") || !strings.Contains(stderr.String(), "--profile") {
			t.Errorf("stderr = %q, want a refusal naming --counts and --profile", stderr.String())
		}

		// A shape given a profile is refused before the database is opened: first already holds
		// the shape's rows, so a refusal that names them came after the profile was let through.
		if err := Seed(ctx, Options{
			DatabaseURL: databaseURLOf(t, first),
			CountsPath:  ciPath,
			Profile:     expertPressProfile,
			Migrate:     true,
			Out:         io.Discard,
		}); err == nil || !strings.Contains(err.Error(), "profile") || strings.Contains(err.Error(), "projects rows") {
			t.Errorf("Seed(CountsPath + Profile %q) = %v, want a refusal naming the profile, not the database's rows", expertPressProfile, err)
		}

		// Unknown field in counts file is refused strictly.
		badPath := filepath.Join(t.TempDir(), "bad-counts.json")
		if err := os.WriteFile(badPath, []byte(`{"project_issues": 2, "unexpected": 1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readShapeCounts(badPath); err == nil {
			t.Errorf("readShapeCounts accepted an unknown field")
		}

		// More asks handed to the reader than other open asks is refused: A's asks wait on bob, so
		// the reader is handed the other issues' asks alone.
		handed := ciCounts
		handed.ReaderWaitingAsks = handed.OtherOpenAsks + 1
		handedJSON, err := json.Marshal(handed)
		if err != nil {
			t.Fatal(err)
		}
		handedPath := filepath.Join(t.TempDir(), "handed-counts.json")
		if err := os.WriteFile(handedPath, handedJSON, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readShapeCounts(handedPath); err == nil || !strings.Contains(err.Error(), "reader_waiting_asks") {
			t.Errorf("readShapeCounts(reader_waiting_asks %d, other_open_asks %d) = %v, want a refusal naming reader_waiting_asks",
				handed.ReaderWaitingAsks, handed.OtherOpenAsks, err)
		}

		// A database that already holds rows is refused before migrating or writing.
		err = Seed(ctx, Options{
			DatabaseURL: databaseURLOf(t, first),
			CountsPath:  ciPath,
			Migrate:     true,
			Out:         io.Discard,
		})
		assertFilledDatabaseRefusal(t, err, "2 projects rows")
	})

	t.Run("two seeds of one counts file write the same rows", func(t *testing.T) {
		assertSameRowCounts(t, first, second)
		assertSameShapeChecksums(t, first, second)
		secondRawSubjects, err := os.ReadFile(subjectsSecond)
		if err != nil {
			t.Fatalf("read second subjects file: %v", err)
		}
		if !bytes.Equal(rawSubjects, secondRawSubjects) {
			t.Errorf("subjects files differ across two runs:\nfirst:\n%s\nsecond:\n%s", rawSubjects, secondRawSubjects)
		}
	})

	t.Run("the subject issue's block asks follow the counts file", func(t *testing.T) {
		five := ciCounts
		five.SubjectIssue.BlockAsks = 5
		five.InboxOpenAsks = five.SubjectIssue.Asks + five.SubjectIssue.BlockAsks + five.OtherOpenAsks

		dbFive := storetest.Open(t)
		subjPath := filepath.Join(t.TempDir(), "subjects-five.json")
		if err := seedCounts(ctx, dbFive, five, subjPath, io.Discard); err != nil {
			t.Fatalf("seed with block_asks=5: %v", err)
		}
		raw, err := os.ReadFile(subjPath)
		if err != nil {
			t.Fatal(err)
		}
		var subjFive ShapeSubjects
		if err := json.Unmarshal(raw, &subjFive); err != nil {
			t.Fatal(err)
		}
		var blockAsks int
		if err := dbFive.Pool.QueryRow(ctx, `
			select count(*) from asks where issue_key = $1 and block_id is not null and state = 'open'
		`, subjFive.SubjectIssue).Scan(&blockAsks); err != nil {
			t.Fatalf("count block asks: %v", err)
		}
		if blockAsks != 5 {
			t.Errorf("open block asks = %d, want 5", blockAsks)
		}
		docService := docs.New(docs.Deps{Store: dbFive, Events: events.NewBroker(), Origins: seedOrigins})
		defer func() {
			if err := docService.Shutdown(ctx); err != nil {
				t.Errorf("shutdown document service: %v", err)
			}
		}()
		got, err := docService.TextWithAsks(ctx, subjFive.SpecArtifactID, false)
		if err != nil {
			t.Fatalf("TextWithAsks: %v", err)
		}
		if len(got.Asks) != 5 {
			t.Errorf("len(spec asks) = %d, want 5", len(got.Asks))
		}
		if len(got.Markdown) != five.SubjectIssue.SpecBytes {
			t.Errorf("len(spec markdown) = %d, want %d", len(got.Markdown), five.SubjectIssue.SpecBytes)
		}
	})
}

// shapeChecksums are the content digests compared across two seeds of one counts file. Two things
// the document service writes, as it writes them in a server, are not a function of the counts:
// the ids it mints for A's block asks (gen_random_uuid) and the database's clock it dates its rows
// and events with, which also moves A's updated_at when settlement appends A's events. So a block
// ask is named by its block id, and no clock of those rows is read; every other column of every
// row is compared.
var shapeChecksums = []struct {
	table string
	query string
}{
	{"people", `select concat_ws(':', email, signed_in_at) as row_text from people`},
	{"projects", `select concat_ws(':', key, name, default_assignee, default_repo, next_number, created_at, last_seq) as row_text from projects`},
	{"issues", `select concat_ws(':', key, project_key, number, title, status, parent_key, created_by::text, created_at, closed_at, rank, repo, priority, last_seq, tasks_done, tasks_total, tasks_version, md5(search::text), title_lexemes::text) as row_text from issues`},
	{"issue_external_links", `select concat_ws(':', issue_key, url, kind) as row_text from issue_external_links`},
	{"artifacts", `select concat_ws(':', id::text, issue_key, project_key, slug, name, kind, is_primary, created_by::text, created_at, ref_key, last_seq) as row_text from artifacts`},
	{"artifact_versions", `select concat_ws(':', artifact_id::text, number, md5(markdown), named, md5(search::text)) as row_text from artifact_versions`},
	{"document_blocks", `select concat_ws(':', artifact_id::text, case when type = 'ask' then block_id else '' end, type, text_sha256, md5(excerpt), changed_version) as row_text from document_blocks`},
	{"asks", `select concat_ws(':', case when block_id is null then id::text else 'block:' || block_id end, issue_key, artifact_id::text, author::text, md5(question), options::text, state, asked_of, asked_of_by, case when block_id is null then created_at::text else '' end, block_id, block_artifact_id::text, md5(search::text)) as row_text from asks`},
	{"comments", `select concat_ws(':', id::text, issue_key, artifact_id::text, author::text, md5(body), anchor::text, reply_to::text, answers::text, resolved, created_at, ask_id::text, replies_to_block, edited_at, written_version, md5(search::text)) as row_text from comments`},
	{"comment_blocks", `select concat_ws(':', comment_id::text, block_id, node_id, position, type, text_sha256, md5(excerpt), made_at, changed_revision, changed_at, removed_at) as row_text from comment_blocks`},
	{"comment_block_texts", `select concat_ws(':', comment_id::text, block_id, revision, md5(text)) as row_text from comment_block_texts`},
	{"comment_block_state", `select concat_ws(':', comment_id::text, revision, next_block, body_sha256, owed_at) as row_text from comment_block_state`},
	{"refs", `select concat_ws(':', from_kind, from_id, to_kind, coalesce((select 'block:' || a.block_id from asks a where r.to_kind = 'ask' and a.id::text = r.to_id and a.block_id is not null), r.to_id), kind) as row_text from refs r`},
	{"comment_block_refs", `select concat_ws(':', comment_id::text, block_id, from_node, to_kind, coalesce((select 'block:' || a.block_id from asks a where r.to_kind = 'ask' and a.id::text = r.to_id and a.block_id is not null), r.to_id), kind) as row_text from comment_block_refs r`},
	{"events", `select concat_ws(':', issue_key, artifact_id::text, project_key, seq, type, actor::text, notify, published_at is not null, case when type = 'ask.opened' and payload->>'block_id' is null then payload::text else coalesce(payload->>'block_id', '') end) as row_text from events`},
	{"search_term_stats", `select concat_ws(':', project_key, lexeme, ndoc) as row_text from search_term_stats`},
	{"search_term_totals", `select concat_ws(':', project_key, items) as row_text from search_term_totals`},
	{"search_items", `select concat_ws(':', kind, coalesce((select 'block:' || a.block_id from asks a where s.kind = 'ask' and a.id::text = s.id and a.block_id is not null), s.id), project_key, issue_key, author::text, name, md5(text), md5(search::text)) as row_text from search_items s`},
}

func assertSameShapeChecksums(t *testing.T, first, second *store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, item := range shapeChecksums {
		query := fmt.Sprintf(`select coalesce(md5(string_agg(row_text, '|' order by row_text)), 'empty') from (%s) sample`, item.query)
		var firstSum, secondSum string
		if err := first.Pool.QueryRow(ctx, query).Scan(&firstSum); err != nil {
			t.Fatalf("checksum first %s: %v", item.table, err)
		}
		if err := second.Pool.QueryRow(ctx, query).Scan(&secondSum); err != nil {
			t.Fatalf("checksum second %s: %v", item.table, err)
		}
		if firstSum != secondSum {
			t.Errorf("%s: the two runs checksum differently (%s and %s); rows only in the first run: %q; rows only in the second: %q",
				item.table, firstSum, secondSum, rowsOnlyIn(t, first, second, item.query), rowsOnlyIn(t, second, first, item.query))
		}
		if firstSum == "empty" {
			t.Errorf("%s: both runs left the table empty, so its checksum proves nothing", item.table)
		}
	}
}

// rowsOnlyIn is up to three rows of query that database holds and other does not, to say what two
// seeds that checksum differently differ in.
func rowsOnlyIn(t *testing.T, database, other *store.Store, query string) []string {
	t.Helper()
	ctx := context.Background()
	read := func(from *store.Store) map[string]bool {
		rows, err := from.Pool.Query(ctx, `select row_text from (`+query+`) sample`)
		if err != nil {
			t.Fatalf("read the rows of %s: %v", query, err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the rows of %s: %v", query, err)
		}
		set := make(map[string]bool, len(held))
		for _, row := range held {
			set[row] = true
		}
		return set
	}
	mine, theirs := read(database), read(other)
	var only []string
	for row := range mine {
		if !theirs[row] && len(only) < 3 {
			only = append(only, row)
		}
	}
	return only
}
