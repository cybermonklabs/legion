package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

var uuidV4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// TestSeedAtTheCiCounts seeds databases from resolved counts files (--counts) and holds every
// promise of the shape seeder: each kind of the shape counted by SQL against the counts, the
// documents read back through docs.Service, the subjects file, the empty shape, flag and
// filled-database refusals, repeatability across two databases, and the owed work. The two seeds
// of testdata/counts-ci.json and a third of a variant of it (five block asks on A, and a copy of
// two documents whose blocks are all its largest's) run at once, each on a database of its own.
func TestSeedAtTheCiCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	ciPath := filepath.Join("testdata", "counts-ci.json")
	emptyPath := filepath.Join("testdata", "counts-empty.json")
	ciCounts, err := readShapeCounts(ciPath)
	if err != nil {
		t.Fatalf("read %s: %v", ciPath, err)
	}
	variant := ciCounts
	variant.SubjectIssue.BlockAsks = 5
	variant.InboxOpenAsks += variant.SubjectIssue.BlockAsks - ciCounts.SubjectIssue.BlockAsks
	variant.Copies.MostComments.Documents = 2
	variant.Copies.MostComments.DocumentBlocks = variant.Copies.MostComments.LargestDocumentBlocks

	first, second, third := storetest.Open(t), storetest.Open(t), storetest.Open(t)
	subjectsFirst := filepath.Join(t.TempDir(), "subjects-first.json")
	subjectsSecond := filepath.Join(t.TempDir(), "subjects-second.json")
	subjectsThird := filepath.Join(t.TempDir(), "subjects-third.json")
	seeds := []struct {
		database *store.Store
		shape    string
		counts   ShapeCounts
		subjects string
	}{{first, "ci", ciCounts, subjectsFirst}, {second, "ci", ciCounts, subjectsSecond}, {third, "", variant, subjectsThird}}
	failures := make([]error, len(seeds))
	started := time.Now()
	var seeding sync.WaitGroup
	for index, each := range seeds {
		seeding.Go(func() {
			failures[index] = seedCounts(ctx, each.database, each.shape, each.counts, each.subjects, io.Discard)
		})
	}
	seeding.Wait()
	for index, failure := range failures {
		if failure != nil {
			t.Fatalf("seed %d of %d: %v", index+1, len(seeds), failure)
		}
	}
	t.Logf("three seeds of the ci counts at once in %s", time.Since(started).Round(time.Millisecond))

	rawSubjects, err := os.ReadFile(subjectsFirst)
	if err != nil {
		t.Fatalf("read subjects file: %v", err)
	}
	var subj ShapeSubjects
	if err := json.Unmarshal(rawSubjects, &subj); err != nil {
		t.Fatalf("decode subjects file: %v", err)
	}
	count := func(t *testing.T, database *store.Store, query string, args ...any) int {
		t.Helper()
		var value int
		if err := database.Pool.QueryRow(ctx, query, args...).Scan(&value); err != nil {
			t.Fatalf("%s: %v", strings.Join(strings.Fields(query), " "), err)
		}
		return value
	}
	want := func(t *testing.T, kind string, found, wanted int) {
		t.Helper()
		if found != wanted {
			t.Errorf("%s: wanted %d, found %d", kind, wanted, found)
		}
	}

	t.Run("writes each count of the ci shape", func(t *testing.T) {
		want(t, "comments on "+subj.SubjectIssue, count(t, first, `select count(*) from comments where issue_key = $1`, subj.SubjectIssue),
			ciCounts.SubjectIssue.Comments)

		// Comments with a `#` candidate follow question-map-load's commentBody rule:
		// `candidates` comments hold a `#` token, and the even half of them name a block ask of
		// A's spec and are indexed into `refs` by the server's reference reader.
		want(t, "comments with a # candidate on "+subj.SubjectIssue, count(t, first, `
			select count(*) from comments where issue_key = $1 and body ~ '(^|[[:space:]])#[A-Za-z0-9_-]+'
		`, subj.SubjectIssue), ciCounts.SubjectIssue.Candidates)
		want(t, "comments with indexed block-ask refs on "+subj.SubjectIssue, count(t, first, `
			select count(distinct r.from_id)
			from refs r
			join comments c on c.id::text = r.from_id
			join asks a on a.id::text = r.to_id
			where r.from_kind = 'comment' and r.to_kind = 'ask' and c.issue_key = $1 and a.block_artifact_id = $2::uuid
		`, subj.SubjectIssue, subj.SpecArtifactID), (ciCounts.SubjectIssue.Candidates+1)/2)

		// One comment holds solely the GitHub issue URL so the issue page renders a GitHub card.
		want(t, "GitHub card comments on "+subj.SubjectIssue, count(t, first, `
			select count(*) from comments where issue_key = $1 and body = $2
		`, subj.SubjectIssue, subj.GitHubCardURL), 1)

		// The second comment that holds no candidate cites P's third issue, so the issue page reads
		// that issue's summary as it loads; no comment of A cites B, so the measure's
		// comment.created, which cites B, adds a reference the page did not hold.
		companion := shapeProjectKey + "-3"
		want(t, "comments on "+subj.SubjectIssue+" citing "+companion, count(t, first, `
			select count(*) from comments where issue_key = $1 and body ~ ('\m' || $2 || '\M')
		`, subj.SubjectIssue, companion), 1)
		want(t, "comments on "+subj.SubjectIssue+" indexed as a reference to "+companion, count(t, first, `
			select count(distinct r.from_id) from refs r join comments c on c.id::text = r.from_id
			where r.from_kind = 'comment' and r.to_kind = 'issue' and r.to_id = $2 and c.issue_key = $1
		`, subj.SubjectIssue, companion), 1)
		want(t, "references from comments on "+subj.SubjectIssue+" to "+subj.SecondIssue, count(t, first, `
			select count(*) from refs r join comments c on c.id::text = r.from_id
			where r.from_kind = 'comment' and r.to_kind = 'issue' and r.to_id = $2 and c.issue_key = $1
		`, subj.SubjectIssue, subj.SecondIssue), 0)

		want(t, "open regular asks on "+subj.SubjectIssue, count(t, first, `
			select count(*) from asks where issue_key = $1 and state = 'open' and block_id is null
		`, subj.SubjectIssue), ciCounts.SubjectIssue.Asks)
		want(t, "open block asks on "+subj.SubjectIssue, count(t, first, `
			select count(*) from asks where issue_key = $1 and state = 'open' and block_id is not null
		`, subj.SubjectIssue), ciCounts.SubjectIssue.BlockAsks)
	})

	t.Run("every removable document has its own upload create and caused node state", func(t *testing.T) {
		rows, err := first.Pool.Query(ctx, `
			select a.ref_key,
			       (select count(*) from events e where e.issue_key = a.issue_key
			          and e.type = 'artifact.created' and e.payload->'artifact'->>'id' = a.id::text),
			       coalesce((
			         select t.source_event <> $5 and t.to_kind = $4 and t.to_id = $1 and t.asserted
			                and e.issue_key = a.issue_key and e.type = 'artifact.created'
			                and e.payload->'artifact'->>'id' = a.id::text
			                and exists (select 1 from graph_nodes n where n.kind = $2 and n.id = a.ref_key
			                              and n.state = $1 and n.source_event = e.id)
			         from graph_tuples t left join events e on e.id = t.source_event
			         where t.from_kind = $2 and t.from_id = a.ref_key and t.kind = $3
			         order by t.seq desc limit 1), false)
			from artifacts a
			where a.issue_key is not null and not a.is_primary and a.role is null and a.kind = 'doc'
			order by a.ref_key
		`, graphstore.StateLive, graphstore.KindArtifact, graphstore.AttributeState, graphstore.KindValue, graphstore.NoEvent)
		if err != nil {
			t.Fatalf("read the removable documents' create events and newest node states: %v", err)
		}
		var key string
		var creates int
		var caused bool
		documents := 0
		if _, err := pgx.ForEachRow(rows, []any{&key, &creates, &caused}, func() error {
			documents++
			want(t, key+"'s artifact.created events naming its id", creates, 1)
			if !caused {
				t.Errorf("%s's newest node state is not live under its own artifact.created (or is missing or at the sentinel)", key)
			}
			return nil
		}); err != nil {
			t.Fatalf("read the removable documents: %v", err)
		}
		// A copy's first three documents are its spec, its Verification document and its plan, and
		// every other is removable; no other issue of the shape holds a removable document.
		wanted := 0
		for _, copy := range ciCounts.Copies.each() {
			wanted += max(copy.counts.Documents-3, 0)
		}
		want(t, "removable documents checked", documents, wanted)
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
		want(t, "bytes of the spec's markdown", len(got.Markdown), ciCounts.SubjectIssue.SpecBytes)
		want(t, "asks of the spec", len(got.Asks), ciCounts.SubjectIssue.BlockAsks)
	})

	t.Run("writes each project of the shape with its issues and open issues", func(t *testing.T) {
		wanted := []ShapeProject{{Key: shapeProjectKey, Issues: ciCounts.ProjectIssues, OpenIssues: ciCounts.ProjectOpenIssues}}
		for index, other := range ciCounts.OtherProjects {
			wanted = append(wanted, ShapeProject{Key: fmt.Sprintf("%s%d", shapeProjectKey, index+2), Issues: other.Issues, OpenIssues: other.OpenIssues})
		}
		wanted = append(wanted, ShapeProject{Key: shapeMarkerKey, Issues: 1, OpenIssues: 1})
		rows, err := first.Pool.Query(ctx, `
			select p.key, count(i.key)::int, (count(i.key) filter (where i.status <> 'done'))::int,
			       coalesce(max(i.number) filter (where i.status <> 'done'), 0),
			       coalesce(min(i.number) filter (where i.status = 'done'), 0),
			       (count(i.key) filter (where (i.status = 'done') <> (i.closed_at is not null)))::int
			from projects p left join issues i on i.project_key = p.key
			group by p.key
		`)
		if err != nil {
			t.Fatalf("count each project's issues: %v", err)
		}
		type held struct{ issues, open, lastOpen, firstDone, misclosed int }
		found := map[string]held{}
		var key string
		var each held
		if _, err := pgx.ForEachRow(rows, []any{&key, &each.issues, &each.open, &each.lastOpen, &each.firstDone, &each.misclosed}, func() error {
			found[key] = each
			return nil
		}); err != nil {
			t.Fatalf("count each project's issues: %v", err)
		}
		for _, project := range wanted {
			got, ok := found[project.Key]
			if !ok {
				t.Errorf("project %s: wanted %d issues, %d open; the database holds no such project", project.Key, project.Issues, project.OpenIssues)
				continue
			}
			want(t, "issues of "+project.Key, got.issues, project.Issues)
			want(t, "open issues of "+project.Key, got.open, project.OpenIssues)
			// The open issues are the project's first by number.
			want(t, "the highest number of an open issue of "+project.Key, got.lastOpen, project.OpenIssues)
			if project.OpenIssues < project.Issues {
				want(t, "the lowest number of a done issue of "+project.Key, got.firstDone, project.OpenIssues+1)
			}
			want(t, "issues of "+project.Key+" closed but not done or done but not closed", got.misclosed, 0)
			delete(found, project.Key)
		}
		for key := range found {
			t.Errorf("project %s is in the database and no project of the counts", key)
		}
		if !slices.Equal(subj.Projects, wanted) {
			t.Errorf("the subjects file's projects = %+v, want %+v", subj.Projects, wanted)
		}
	})

	t.Run("writes the open asks with the largest Inbox on the reader", func(t *testing.T) {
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
			t.Fatalf("count the Inbox's open asks: %v", err)
		}
		want(t, "open asks (inbox_open_asks)", inboxOpenAsks, ciCounts.InboxOpenAsks)
		want(t, "open asks waiting on "+subj.Reader+" (reader_waiting_asks)", readerWaiting, ciCounts.ReaderWaitingAsks)
		copies := []string{subj.Copies.MostComments, subj.Copies.MostParts, subj.Copies.P99Parts}
		want(t, "open asks of the copies asked of "+subj.Reader+" (the copies' waiting_asks)", count(t, first, `
			select count(*) from asks where issue_key = any($1) and state = 'open' and asked_of = $2
		`, copies, subj.Reader), ciCounts.Copies.waiting())
		want(t, "open question-block asks of "+subj.LargestIssue, count(t, first, `
			select count(*) from asks a join artifacts s on s.id = a.block_artifact_id
			where s.issue_key = $1 and s.is_primary and a.state = 'open'
		`, subj.LargestIssue), 0)
	})

	t.Run("writes the day's events in the day, over issues, asks and the roster's sessions", func(t *testing.T) {
		day, err := time.Parse(time.DateOnly, shapeEventsDay)
		if err != nil {
			t.Fatal(err)
		}
		if subj.EventsDay != shapeEventsDay || !day.Equal(baseTime.Add(seedSpan-24*time.Hour)) {
			t.Errorf("events_day = %q, want %s, the last whole UTC day of the seed's span", subj.EventsDay, shapeEventsDay)
		}
		const roster = `e.actor->>'kind' = 'session' and e.actor->>'id' = any($1)`
		want(t, "events whose actor is a roster session (day_events)", count(t, first,
			`select count(*) from events e where `+roster, subj.RosterSessions), ciCounts.DayEvents)
		want(t, "events of a roster session dated outside "+shapeEventsDay, count(t, first,
			`select count(*) from events e where `+roster+` and not (e.created_at >= $2 and e.created_at < $3)`,
			subj.RosterSessions, day, day.Add(24*time.Hour)), 0)
		want(t, "the day_events newest events whose actor is a roster session", count(t, first,
			`select count(*) from (select actor from events order by id desc limit $2) e where `+roster,
			subj.RosterSessions, ciCounts.DayEvents), ciCounts.DayEvents)
		if owned := count(t, first, `
			select count(*) from events e where `+roster+` and exists (select 1 from asks a where a.issue_key = e.issue_key)
		`, subj.RosterSessions); owned < 1 {
			t.Errorf("events of a roster session owned by an issue that holds an ask: wanted at least 1, found %d", owned)
		}
		// The rows the migrations wrote, which the seed chose nothing of, are read off a database
		// storetest made from the same migrated template and holding no shape.
		if late := timesOnOrAfter(t, first, storetest.Open(t), day, subj.RosterSessions); len(late) > 0 {
			t.Errorf("every time the seed chooses falls before %s, and these columns hold one that does not: %s", shapeEventsDay, strings.Join(late, "; "))
		}
	})

	t.Run("writes the INFRA-1196-shaped issue with each kind", func(t *testing.T) {
		largest, key := ciCounts.LargestIssue, subj.LargestIssue
		blocksOf := func(where, blockType string) int {
			return count(t, first, `
				select count(*) from document_blocks b join artifacts a on a.id = b.artifact_id
				where a.issue_key = $1 and `+where+` and b.type = $2
			`, key, blockType)
		}
		spec := `a.is_primary`
		role := func(role string) string { return fmt.Sprintf(`a.role = '%s'`, role) }
		for _, kind := range []struct {
			name         string
			found, count int
		}{
			{"requirements", blocksOf(spec, "requirement"), largest.Requirements},
			{"decisions", blocksOf(spec, "decision"), largest.Decisions},
			{"questions", blocksOf(spec, "ask"), largest.Questions},
			{"headings", blocksOf(spec, "heading"), largest.Headings},
			{"paragraphs", blocksOf(spec, "paragraph"), largest.Paragraphs},
			{"tables", blocksOf(spec, "table"), largest.Tables},
			{"checks", blocksOf(role(model.ArtifactRoleVerification), "check"), largest.Checks},
			{"plan_tasks", blocksOf(role(model.ArtifactRolePlan), "plan_task"), largest.PlanTasks},
			{"children", count(t, first, `select count(*) from issues where parent_key = $1`, key), largest.Children},
			{"asks", count(t, first, `select count(*) from asks where issue_key = $1`, key), largest.Asks},
			{"answered_asks", count(t, first, `select count(*) from asks where issue_key = $1 and state = 'answered'`, key), largest.AnsweredAsks},
			{"resolved_asks", count(t, first, `select count(*) from asks where issue_key = $1 and state = 'resolved'`, key), largest.ResolvedAsks},
			{"open_asks", count(t, first, `select count(*) from asks where issue_key = $1 and state = 'open'`, key), largest.OpenAsks},
			{"posts", count(t, first, `select count(*) from comments where issue_key = $1 and reply_to is null and anchor is null`, key), largest.Posts},
			{"replies", count(t, first, `select count(*) from comments where issue_key = $1 and reply_to is not null`, key), largest.Replies},
			{"text_comments", count(t, first, `select count(*) from comments where issue_key = $1 and reply_to is null and anchor is not null`, key), largest.TextComments},
			{"messages", count(t, first, `select count(*) from messages where issue_key = $1`, key), largest.Messages},
		} {
			want(t, key+"'s largest_issue."+kind.name, kind.found, kind.count)
		}
		// The question blocks' asks number its questions, each answered, and each block holds the
		// state answered.
		want(t, key+"'s question-block asks", count(t, first, `
			select count(*) from asks a join artifacts s on s.id = a.block_artifact_id where s.issue_key = $1 and s.is_primary
		`, key), largest.Questions)
		want(t, key+"'s question-block asks answered", count(t, first, `
			select count(*) from asks a join artifacts s on s.id = a.block_artifact_id
			where s.issue_key = $1 and s.is_primary and a.state = 'answered' and a.answer->>'user' = $2
		`, key, shapeOtherLogin), largest.Questions)
		var specID string
		if err := first.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, key).Scan(&specID); err != nil {
			t.Fatalf("read %s's spec: %v", key, err)
		}
		// The state a block holds is in the version the answer's settlement wrote, which keeps an
		// ask block's state where the ask is not open (docs' keptAskState).
		var latest string
		if err := first.Pool.QueryRow(ctx, `
			select markdown from artifact_versions where artifact_id = $1::uuid order by number desc limit 1
		`, specID).Scan(&latest); err != nil {
			t.Fatalf("read %s's spec's latest version: %v", key, err)
		}
		openers := regexp.MustCompile(`(?m)^:::ask\{[^\n]*\}$`).FindAllString(latest, -1)
		answered := 0
		for _, opener := range openers {
			if strings.Contains(opener, `state="answered"`) {
				answered++
			}
		}
		want(t, key+"'s question blocks whose state is answered", answered, largest.Questions)
		if t.Failed() {
			t.Logf("%s's spec's latest version:\n%s", key, latest)
		}
	})

	t.Run("writes the three copies with each kind and each floor", func(t *testing.T) {
		for _, copy := range []struct {
			key    string
			counts CopyCounts
		}{{subj.Copies.MostComments, ciCounts.Copies.MostComments}, {subj.Copies.MostParts, ciCounts.Copies.MostParts}, {subj.Copies.P99Parts, ciCounts.Copies.P99Parts}} {
			key, counts := copy.key, copy.counts
			blocks := func(aggregate string) int {
				return count(t, first, `
					select coalesce(`+aggregate+`, 0)::int from (
						select (select count(*) from document_blocks b where b.artifact_id = a.id) as blocks
						from artifacts a where a.issue_key = $1 and a.kind = 'doc') d
				`, key)
			}
			for _, kind := range []struct {
				name         string
				found, count int
			}{
				{"comments", count(t, first, `select count(*) from comments where issue_key = $1`, key), counts.Comments},
				{"asks", count(t, first, `select count(*) from asks where issue_key = $1`, key), counts.Asks},
				{"messages", count(t, first, `select count(*) from messages where issue_key = $1 and author->>'kind' <> 'session'`, key), counts.Messages},
				{"documents", count(t, first, `select count(*) from artifacts where issue_key = $1 and kind = 'doc'`, key), counts.Documents},
				{"document_blocks", blocks(`sum(blocks)`), counts.DocumentBlocks},
				{"largest_document_blocks", blocks(`max(blocks)`), counts.LargestDocumentBlocks},
				{"files", count(t, first, `select count(*) from artifacts where issue_key = $1 and kind in ('image', 'file')`, key), counts.Files},
				{"children", count(t, first, `select count(*) from issues where parent_key = $1`, key), counts.Children},
				{"replies", count(t, first, `
					select count(*) from comments where issue_key = $1 and reply_to = (
						select id from comments where issue_key = $1 order by created_at, id limit 1)
				`, key), counts.Replies},
				{"threads", count(t, first, `
					select count(*) from messages where issue_key = $1 and author->>'kind' = 'session' and in_reply_to is null
					  and author->>'id' = any($2)
				`, key, subj.RosterSessions), counts.Threads},
				{"waiting_asks", count(t, first, `select count(*) from asks where issue_key = $1 and state = 'open' and asked_of = $2`, key, subj.Reader), counts.WaitingAsks},
			} {
				want(t, key+"'s "+kind.name, kind.found, kind.count)
			}
		}
	})

	t.Run("the copies' documents read back through the document service", func(t *testing.T) {
		readCopies := func(t *testing.T, database *store.Store, subjects ShapeSubjects, counts ShapeCounts) {
			docService := docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Origins: seedOrigins})
			defer func() {
				if err := docService.Shutdown(ctx); err != nil {
					t.Errorf("shutdown document service: %v", err)
				}
			}()
			for _, copy := range []struct {
				key    string
				counts CopyCounts
			}{{subjects.Copies.MostComments, counts.Copies.MostComments}, {subjects.Copies.MostParts, counts.Copies.MostParts}, {subjects.Copies.P99Parts, counts.Copies.P99Parts}} {
				rows, err := database.Pool.Query(ctx, `
					select id::text from artifacts where issue_key = $1 and kind = 'doc' order by created_at, slug
				`, copy.key)
				if err != nil {
					t.Fatalf("list %s's documents: %v", copy.key, err)
				}
				ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("list %s's documents: %v", copy.key, err)
				}
				want(t, copy.key+"'s documents", len(ids), copy.counts.Documents)
				total := 0
				for index, id := range ids {
					blocks, err := docService.Blocks(ctx, id)
					if err != nil {
						t.Fatalf("read the blocks of %s's document %d through the document service: %v", copy.key, index+1, err)
					}
					// The last document holds the largest's blocks, and the others share the rest as
					// evenly as they can, the earlier ones taking the remainder.
					planned := copy.counts.LargestDocumentBlocks
					if index < len(ids)-1 {
						rest, others := copy.counts.DocumentBlocks-copy.counts.LargestDocumentBlocks, len(ids)-1
						planned = rest / others
						if index < rest%others {
							planned++
						}
					}
					want(t, fmt.Sprintf("blocks of %s's document %d of %d", copy.key, index+1, len(ids)), len(blocks), planned)
					total += len(blocks)
				}
				want(t, copy.key+"'s blocks of all its documents together", total, copy.counts.DocumentBlocks)
			}
		}
		readCopies(t, first, subj, ciCounts)
		// The variant's copy holds two documents and the largest's blocks alone: its first document
		// holds none, written with empty markdown, and reads back as no block.
		raw, err := os.ReadFile(subjectsThird)
		if err != nil {
			t.Fatal(err)
		}
		var subjects ShapeSubjects
		if err := json.Unmarshal(raw, &subjects); err != nil {
			t.Fatal(err)
		}
		readCopies(t, third, subjects, variant)
	})

	t.Run("every other issue holds one document of one version and its own events", func(t *testing.T) {
		subjects := []string{subj.SubjectIssue, subj.LargestIssue, subj.Copies.MostComments, subj.Copies.MostParts, subj.Copies.P99Parts}
		var others, documents, small, created, foreign, undated int
		if err := first.Pool.QueryRow(ctx, `
			with others as (select key, created_at from issues where key <> all($1))
			select (select count(*) from others),
			       (select count(*) from others o where (select count(*) from artifacts a where a.issue_key = o.key) <> 1),
			       (select count(*) from others o where not exists (
			          select 1 from artifacts a where a.issue_key = o.key and a.is_primary and a.kind = 'doc'
			            and (select count(*) from artifact_versions v where v.artifact_id = a.id) = 1
			            and (select count(*) from document_blocks b where b.artifact_id = a.id and b.type = 'paragraph') = $3)),
			       (select count(*) from others o where (select count(*) from events e where e.issue_key = o.key and e.type = 'issue.created') <> 1),
			       (select count(*) from events e join others o on o.key = e.issue_key
			         where e.type <> 'issue.created'
			           and not (e.type = 'ask.opened' and exists (select 1 from asks a where a.id::text = e.payload->>'id' and a.issue_key = e.issue_key))
			           and not (e.actor->>'kind' = 'session' and e.actor->>'id' = any($2))),
			       (select count(*) from others o where not exists (
			          select 1 from artifacts a
			          join artifact_versions v on v.artifact_id = a.id and v.number = 1
			          join events e on e.issue_key = o.key and e.type = 'issue.created'
			          where a.issue_key = o.key and a.is_primary and v.created_at = o.created_at and e.created_at = o.created_at))
		`, subjects, subj.RosterSessions, smallDocumentParagraphs).Scan(&others, &documents, &small, &created, &foreign, &undated); err != nil {
			t.Fatalf("read the other issues' documents and events: %v", err)
		}
		if others == 0 {
			t.Fatal("the shape holds no issue but its subject issues, so this row examined nothing")
		}
		want(t, fmt.Sprintf("other issues (of %d) holding other than one document", others), documents, 0)
		want(t, fmt.Sprintf("other issues (of %d) whose one document is not a primary document of one version in %d paragraphs", others, smallDocumentParagraphs), small, 0)
		want(t, fmt.Sprintf("other issues (of %d) holding other than one issue.created", others), created, 0)
		want(t, "events of the other issues that are none of their own: not their issue.created, an opening of an ask they hold or one of the day's events", foreign, 0)
		// An issue's create writes version 1 of its primary document and appends its issue.created in
		// one transaction, both dated at its now() (api's createIssueFrom, docs.Ledger.NextVersion),
		// and the keyword fill takes that version as the text of the issue's first version
		// (textversions' issueCreated), warning where the two times differ.
		want(t, fmt.Sprintf("other issues (of %d) whose primary document's version 1 and issue.created are not both dated at the issue's created_at", others), undated, 0)
	})

	t.Run("each live subject issue's spec is written in the transaction of its issue's create", func(t *testing.T) {
		// An issue's create appends its issue.created in the transaction that writes version 1 of
		// its spec (api's createIssueFrom), and the document service writes a live subject issue's
		// spec, so that transaction appends the issue's one issue.created (createLiveDocument): the
		// first event of the issue, its seq 1 and the lowest id of its events, as the issue's row
		// holds it, its title and its author, naming that spec as its primary document and dated at
		// the spec's version 1, the transaction's now(), which the keyword fill holds the two to
		// (textversions' issue.created rule).
		subjects := []string{subj.SubjectIssue, subj.LargestIssue, subj.Copies.MostComments, subj.Copies.MostParts, subj.Copies.P99Parts}
		rows, err := first.Pool.Query(ctx, `
			select s.key,
			       (select count(*) from events e where e.issue_key = s.key and e.type = 'issue.created'),
			       (select count(*) from events e
			          join issues i on i.key = e.issue_key
			          join artifacts a on a.issue_key = i.key and a.is_primary
			          join artifact_versions v on v.artifact_id = a.id and v.number = 1
			         where e.issue_key = s.key and e.type = 'issue.created'
			           and e.seq = 1 and (e.payload->>'last_seq')::integer = 1
			           and e.id = (select min(f.id) from events f where f.issue_key = s.key)
			           and e.payload->>'primary_artifact_id' = a.id::text
			           and e.payload->>'title' = i.title
			           and e.actor->>'kind' = i.created_by->>'kind' and e.actor->>'id' = i.created_by->>'id'
			           and e.created_at = v.created_at
			           and exists (select 1 from doc_updates u where u.artifact_id = a.id))
			from unnest($1::text[]) as s(key)
			order by s.key
		`, subjects)
		if err != nil {
			t.Fatalf("read the live subject issues' creates: %v", err)
		}
		var key string
		var created, written int
		read := 0
		if _, err := pgx.ForEachRow(rows, []any{&key, &created, &written}, func() error {
			read++
			want(t, key+"'s issue.created events", created, 1)
			want(t, key+"'s issue.created that is its first event, of seq 1, as its row holds it, naming its live spec and dated at that spec's version 1", written, 1)
			return nil
		}); err != nil {
			t.Fatalf("read the live subject issues' creates: %v", err)
		}
		want(t, "live subject issues read", read, len(subjects))
		if t.Failed() {
			held, err := first.Pool.Query(ctx, `
				select e.issue_key || ' event ' || e.id || ' seq ' || e.seq || ' ' || e.type || ' at ' || e.created_at
				       || coalesce(' naming ' || (e.payload->>'primary_artifact_id'), '')
				       || coalesce(', its spec''s version 1 at ' || (
				            select v.created_at::text from artifacts a join artifact_versions v on v.artifact_id = a.id and v.number = 1
				            where a.issue_key = e.issue_key and a.is_primary), '')
				from events e
				where e.issue_key = any($1) and e.seq <= 2
				order by e.issue_key, e.seq
			`, subjects)
			if err != nil {
				t.Fatalf("read the live subject issues' first events: %v", err)
			}
			firstEvents, err := pgx.CollectRows(held, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the live subject issues' first events: %v", err)
			}
			t.Logf("the live subject issues' first two events:\n%s", strings.Join(firstEvents, "\n"))
		}
	})

	t.Run("writes the priorities", func(t *testing.T) {
		want(t, "live priorities (priorities)", count(t, first, `
			select count(*) from priority_nodes where kind = $1 and state = $2
		`, prioritystore.KindPriority, prioritystore.StateLive), ciCounts.Priorities)
		want(t, "advances relations", count(t, first, `select count(*) from priority_tuples where kind = $1`, prioritystore.RelationAdvances), 0)
		want(t, "priorities of the subjects file's priority_id "+subj.PriorityID, count(t, first, `
			select count(*) from priority_nodes where kind = $1 and id = $2
		`, prioritystore.KindPriority, subj.PriorityID), 1)
	})

	t.Run("the subjects file names a row for each route parameter", func(t *testing.T) {
		if subj.Empty {
			t.Fatal("ci subjects marked empty")
		}
		if subj.Reader != shapeReaderLogin || subj.OtherPerson != shapeOtherLogin {
			t.Errorf("people = (%q, %q), want (%s, %s)", subj.Reader, subj.OtherPerson, shapeReaderLogin, shapeOtherLogin)
		}
		rowOf := func(what, query string, args ...any) {
			t.Helper()
			if found := count(t, first, query, args...); found != 1 {
				t.Errorf("%s: wanted 1 row, found %d", what, found)
			}
		}
		for _, login := range []string{subj.Reader, subj.OtherPerson} {
			rowOf("the person "+login, `select count(*) from people where email = $1`, login)
		}
		projects := []string{subj.Project, subj.MarkerProject}
		for _, project := range subj.Projects {
			projects = append(projects, project.Key)
		}
		for _, key := range projects {
			rowOf("the project "+key, `select count(*) from projects where key = $1`, key)
		}
		for label, key := range map[string]string{
			"subject_issue": subj.SubjectIssue, "second_issue": subj.SecondIssue, "marker_issue": subj.MarkerIssue,
			"largest_issue": subj.LargestIssue, "copies.most_comments": subj.Copies.MostComments,
			"copies.most_parts": subj.Copies.MostParts, "copies.p99_parts": subj.Copies.P99Parts,
		} {
			rowOf(label+" "+key, `select count(*) from issues where key = $1`, key)
		}
		rowOf("spec_artifact_id and spec_slug", `select count(*) from artifacts where id = $1::uuid and issue_key = $2 and slug = $3 and is_primary`,
			subj.SpecArtifactID, subj.SubjectIssue, subj.SpecSlug)
		rowOf("document_slug", `select count(*) from artifacts where issue_key = $1 and slug = $2`, subj.SubjectIssue, subj.DocumentSlug)
		rowOf("subject_ask_id", `select count(*) from asks where id = $1::uuid and issue_key = $2 and state = 'open'`, subj.SubjectAskID, subj.SubjectIssue)
		rowOf("priority_id", `select count(*) from priority_nodes where kind = $1 and id = $2`, prioritystore.KindPriority, subj.PriorityID)
		rowOf("pull_request_url", `select count(*) from issue_external_links where issue_key = $1 and url = $2 and kind = 'github_pr'`,
			subj.SubjectIssue, subj.PullRequestURL)
		for _, block := range subj.BlockIDs {
			rowOf("the block ask of "+block, `select count(*) from asks where block_artifact_id = $1::uuid and block_id = $2`, subj.SpecArtifactID, block)
		}
		want(t, "roster_sessions", len(subj.RosterSessions), ciCounts.RosterAgents)
		seen := map[string]bool{}
		for index, id := range subj.RosterSessions {
			if !uuidV4Pattern.MatchString(id) {
				t.Errorf("roster_sessions[%d] = %q, want a v4 UUID", index, id)
			}
			if seen[id] {
				t.Errorf("roster_sessions[%d] = %q duplicates an earlier session id", index, id)
			}
			seen[id] = true
		}
		// The roster is no table of Dispatch: each session id is the actor of one of the day's
		// events at least.
		want(t, "roster sessions that are the actor of none of the day's events", count(t, first, `
			select count(*) from unnest($1::text[]) s(id)
			where not exists (select 1 from events e where e.actor->>'kind' = 'session' and e.actor->>'id' = s.id)
		`, subj.RosterSessions), 0)
		if subj.EventsDay != shapeEventsDay {
			t.Errorf("events_day = %q, want %s", subj.EventsDay, shapeEventsDay)
		}
	})

	t.Run("the empty shape writes the harness's people alone", func(t *testing.T) {
		// A database storetest made from its migrated template, which --counts fills as it is,
		// with no migration of its own (the next subtest).
		emptyDB := storetest.Open(t)
		emptySubjectsPath := filepath.Join(t.TempDir(), "subjects-empty.json")
		if err := Seed(ctx, Options{
			DatabaseURL:  databaseURLOf(t, emptyDB),
			CountsPath:   emptyPath,
			SubjectsPath: emptySubjectsPath,
			Out:          io.Discard,
		}); err != nil {
			t.Fatalf("Seed empty shape: %v", err)
		}
		rows, err := emptyDB.Pool.Query(ctx, `select email from people order by email`)
		if err != nil {
			t.Fatalf("read the people: %v", err)
		}
		people, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the people: %v", err)
		}
		if !slices.Equal(people, []string{shapeReaderLogin, shapeOtherLogin}) {
			t.Errorf("people = %v, want [%s %s]", people, shapeReaderLogin, shapeOtherLogin)
		}
		for _, table := range []string{"projects", "issues", "asks", "comments", "events"} {
			want(t, table+" of the empty shape", count(t, emptyDB, `select count(*) from `+table), 0)
		}
		raw, err := os.ReadFile(emptySubjectsPath)
		if err != nil {
			t.Fatalf("read empty subjects file: %v", err)
		}
		var emptySubj ShapeSubjects
		if err := json.Unmarshal(raw, &emptySubj); err != nil {
			t.Fatalf("decode empty subjects file: %v", err)
		}
		if !emptySubj.Empty || emptySubj.Project != "" || emptySubj.SubjectIssue != "" || len(emptySubj.RosterSessions) != 0 || len(emptySubj.Projects) != 0 {
			t.Errorf("empty subjects = %+v, want Empty=true and empty fields", emptySubj)
		}
	})

	t.Run("the counts seed runs no migration and refuses a database the migrations have not reached", func(t *testing.T) {
		// A clone of the migrated template records every migration the build embeds, the newest
		// last.
		embedded := migrationVersionsOf(t, storetest.Open(t))
		if len(embedded) < 2 {
			t.Fatalf("the migrated template records the migrations %v; want two or more", embedded)
		}
		newest, older := embedded[len(embedded)-1], embedded[len(embedded)-2]

		// On a clone of the migrated template the seed says it ran no migration, and names none,
		// though Migrate asks for one.
		var out bytes.Buffer
		if err := Seed(ctx, Options{DatabaseURL: databaseURLOf(t, storetest.Open(t)), CountsPath: emptyPath, Migrate: true, Out: &out}); err != nil {
			t.Fatalf("Seed the empty shape on a clone of the migrated template: %v", err)
		}
		if !strings.Contains(out.String(), "dispatch-seed: the seed ran no migration\n") || strings.Contains(out.String(), "dispatch-seed: migrated ") {
			t.Errorf("the counts seed of a migrated database wrote %q; want its line that it ran no migration, and no migration's", out.String())
		}

		// A database migrated through the migration before the newest is refused before any write
		// and any migration, naming both.
		behindURL := storetest.Empty(t)
		behind, err := store.Open(ctx, behindURL)
		if err != nil {
			t.Fatalf("open the database to migrate: %v", err)
		}
		defer behind.Pool.Close()
		if err := behind.MigrateThrough(ctx, older); err != nil {
			t.Fatalf("migrate through %d: %v", older, err)
		}
		before := migrationVersionsOf(t, behind)
		out.Reset()
		err = Seed(ctx, Options{DatabaseURL: behindURL, CountsPath: ciPath, Migrate: true, Out: &out})
		if err == nil || !strings.Contains(err.Error(), strconv.Itoa(older)) || !strings.Contains(err.Error(), strconv.Itoa(newest)) {
			t.Errorf("the counts seed of a database migrated through %d answered %v; want a refusal naming %d and the build's newest, %d", older, err, older, newest)
		}
		if after := migrationVersionsOf(t, behind); !slices.Equal(after, before) {
			t.Errorf("schema_migrations holds %v after the refusal and held %v before it", after, before)
		}
		for _, table := range []string{"people", "projects", "issues"} {
			want(t, table+" of the refused database", count(t, behind, `select count(*) from `+table), 0)
		}
		if out.Len() != 0 {
			t.Errorf("the refused seed wrote %q", out.String())
		}
	})

	t.Run("--counts refuses --scale and --profile, and --counts refuses a database that holds rows", func(t *testing.T) {
		for _, flag := range [][]string{{"--scale", "0.01"}, {"--profile", expertPressProfile}} {
			var stdout, stderr bytes.Buffer
			code := run(ctx, append([]string{"--database-url", databaseURLOf(t, first), "--counts", ciPath}, flag...), &stdout, &stderr)
			if code != 2 {
				t.Errorf("run(--counts + %s) = %d, want 2; stderr=%q", flag[0], code, stderr.String())
			}
			if !strings.Contains(stderr.String(), "--counts") || !strings.Contains(stderr.String(), flag[0]) {
				t.Errorf("stderr = %q, want a refusal naming --counts and %s", stderr.String(), flag[0])
			}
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

		refused := func(name string, counts ShapeCounts, names ...string) {
			t.Helper()
			encoded, err := json.Marshal(counts)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), name+".json")
			if err := os.WriteFile(path, encoded, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = readShapeCounts(path)
			for _, want := range names {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("readShapeCounts(%s) = %v, want a refusal naming %s", name, err, want)
				}
			}
		}
		// An unknown field in the counts file is refused strictly.
		badPath := filepath.Join(t.TempDir(), "bad-counts.json")
		if err := os.WriteFile(badPath, []byte(`{"project_issues": 2, "unexpected": 1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readShapeCounts(badPath); err == nil {
			t.Errorf("readShapeCounts accepted an unknown field")
		}
		// The reader holds the copies' waiting asks and the rest of her Inbox among the other open
		// asks: a count above that, or below the copies', is refused.
		handed := ciCounts
		handed.ReaderWaitingAsks = ciCounts.Copies.waiting() + ciCounts.OtherOpenAsks + 1
		refused("handed", handed, "reader_waiting_asks", "other_open_asks")
		below := ciCounts
		below.ReaderWaitingAsks = ciCounts.Copies.waiting() - 1
		refused("below", below, "reader_waiting_asks", "waiting_asks")
		// The INFRA-1196-shaped spec's requirements and question blocks each hold a paragraph.
		paragraphs := ciCounts
		paragraphs.LargestIssue.Paragraphs = ciCounts.LargestIssue.Requirements + ciCounts.LargestIssue.Questions - 1
		refused("paragraphs", paragraphs, "largest_issue.paragraphs", "largest_issue.requirements", "largest_issue.questions")

		// A database that already holds rows is refused before migrating or writing.
		err := Seed(ctx, Options{DatabaseURL: databaseURLOf(t, first), CountsPath: ciPath, Migrate: true, Out: io.Discard})
		assertFilledDatabaseRefusal(t, err, fmt.Sprintf("%d projects rows", len(ciCounts.OtherProjects)+2))
	})

	t.Run("two seeds of one counts file write the same rows", func(t *testing.T) {
		assertSameShapeRows(t, first, second, nil, nil)
		secondRawSubjects, err := os.ReadFile(subjectsSecond)
		if err != nil {
			t.Fatalf("read second subjects file: %v", err)
		}
		if !bytes.Equal(rawSubjects, secondRawSubjects) {
			t.Errorf("subjects files differ across two runs:\nfirst:\n%s\nsecond:\n%s", rawSubjects, secondRawSubjects)
		}
	})

	t.Run("no owed work and no unpublished event remain", func(t *testing.T) {
		want(t, "unpublished events", count(t, first, `select count(*) from events where published_at is null`), 0)
		assertNoOwedWork(t, first, staleExcerptCounts)
		assertEventCountersMatch(t, first)
		assertEveryAskHasItsOpeningEvent(t, first)
		assertSearchTableHoldsEveryItem(t, first)
	})

	t.Run("the subject issue's block asks follow the counts file", func(t *testing.T) {
		raw, err := os.ReadFile(subjectsThird)
		if err != nil {
			t.Fatal(err)
		}
		var subjFive ShapeSubjects
		if err := json.Unmarshal(raw, &subjFive); err != nil {
			t.Fatal(err)
		}
		want(t, "open block asks on "+subjFive.SubjectIssue, count(t, third, `
			select count(*) from asks where issue_key = $1 and block_id is not null and state = 'open'
		`, subjFive.SubjectIssue), variant.SubjectIssue.BlockAsks)
		docService := docs.New(docs.Deps{Store: third, Events: events.NewBroker(), Origins: seedOrigins})
		defer func() {
			if err := docService.Shutdown(ctx); err != nil {
				t.Errorf("shutdown document service: %v", err)
			}
		}()
		got, err := docService.TextWithAsks(ctx, subjFive.SpecArtifactID, false)
		if err != nil {
			t.Fatalf("TextWithAsks: %v", err)
		}
		want(t, "asks of the spec", len(got.Asks), variant.SubjectIssue.BlockAsks)
		want(t, "bytes of the spec's markdown", len(got.Markdown), variant.SubjectIssue.SpecBytes)
	})

	t.Run("the keyword fill starts every issue's first version at its issue.created", func(t *testing.T) {
		// The seed runs the fill (textversions.FillToHorizonUnpaced, initialFills), which reads the
		// seeded log to its newest event, as a server started on the database would. An issue
		// whose log holds its create starts its first version there, from the event (body_from
		// 'event'), naming version 1 of its primary document; one whose first event is another
		// reads the issue's rows instead (textversions' seedIssue), from its title where that
		// event is an artifact.version (body_from 'row'), and warns that the log never created it.
		newest := count(t, first, `select coalesce(max(id), 0)::integer from events`)
		if cursor := textversionstest.Cursor(t, first); newest == 0 || cursor != int64(newest) {
			t.Fatalf("the keyword fill's cursor stands at event %d, want the newest event %d", cursor, newest)
		}
		issues := count(t, first, `select count(*) from issues`)
		if issues == 0 {
			t.Fatal("the shape holds no issue, so this row examined nothing")
		}
		rows, err := first.Pool.Query(ctx, `
			with firsts as (
				select distinct on (v.id) v.id, v.event_id, v.body_from, v.spec_artifact_id, v.spec_version
				from search_text_versions v where v.kind = 'issue'
				order by v.id, v.event_seq)
			select i.key || ': ' || coalesce('first version from event ' || f.event_id || ' (' || e.type || ', body from ' || f.body_from
			       || coalesce(', spec ' || f.spec_artifact_id || ' version ' || f.spec_version, '') || ')', 'no version')
			from issues i
			left join firsts f on f.id = i.key
			left join events e on e.id = f.event_id
			where not exists (
				select 1 from artifacts a
				where e.type = 'issue.created' and e.issue_key = i.key and f.body_from = 'event'
				  and a.issue_key = i.key and a.is_primary and a.id = f.spec_artifact_id and f.spec_version = 1)
			order by i.key
		`)
		if err != nil {
			t.Fatalf("read each issue's first keyword version: %v", err)
		}
		strays, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read each issue's first keyword version: %v", err)
		}
		if len(strays) > 0 {
			t.Errorf("of %d issues, %d have a first keyword version that is not their issue.created's, from the event and naming version 1 of their primary document:\n%s",
				issues, len(strays), strings.Join(strays[:min(len(strays), 10)], "\n"))
		}
		want(t, "issue versions the fill read off the issue's rows (body_from 'row')", count(t, first, `
			select count(*) from search_text_versions where kind = 'issue' and body_from = 'row'
		`), 0)
		if !t.Failed() {
			t.Logf("the keyword fill read all %d events and started each of the %d issues' first versions at its issue.created", newest, issues)
		}
	})
}

// TestCountsCopyDocumentsKeepTheirTotalsAndTheirLargest holds each counts file's copies to their
// layout: copyDocumentBlocks lays out exactly the copy's documents and its document_blocks, its
// largest document holds largest_document_blocks itself, with none of its blocks moved into the
// others, and the documents the seed grows past the new-document limit (growLiveDocument), those
// heavier than a new document may be, are the largest of INFRA-3149's copy at production-10x
// alone: its 56,000 blocks.
func TestCountsCopyDocumentsKeepTheirTotalsAndTheirLargest(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ci", "production", "production-10x", "empty"} {
		counts, err := readShapeCounts(filepath.Join("testdata", "counts-"+name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var grown []string
		for _, copy := range counts.Copies.each() {
			total, largest := 0, 0
			blocks := copyDocumentBlocks(copy.counts)
			for number, count := range blocks {
				total += count
				largest = max(largest, count)
				if heavierThanNew(copyDocumentMarkdown(number+1, count)) {
					grown = append(grown, fmt.Sprintf("copies.%s document %d of %d blocks", copy.name, number+1, count))
				}
			}
			if len(blocks) != copy.counts.Documents || total != copy.counts.DocumentBlocks || largest != copy.counts.LargestDocumentBlocks {
				t.Errorf("%s copies.%s lays out %d documents, %d blocks, largest %d; want %d, %d, %d",
					name, copy.name, len(blocks), total, largest, copy.counts.Documents, copy.counts.DocumentBlocks, copy.counts.LargestDocumentBlocks)
			}
			if len(blocks) > 0 && blocks[len(blocks)-1] != copy.counts.LargestDocumentBlocks {
				t.Errorf("%s copies.%s's last document holds %d blocks, not its largest_document_blocks %d", name, copy.name, blocks[len(blocks)-1], copy.counts.LargestDocumentBlocks)
			}
		}
		var want []string
		if name == "production-10x" {
			want = []string{fmt.Sprintf("copies.most_parts document %d of 56000 blocks", counts.Copies.MostParts.Documents)}
		}
		if !slices.Equal(grown, want) {
			t.Errorf("%s: the documents heavier than a new document may be are %q, want %q", name, grown, want)
		}
	}
}

// TestShapePlanPutsEachParentBeforeItsChildren holds the plans of the large shapes, which this pod
// does not seed, to the order writeIssues needs: for testdata/counts-production.json and
// counts-production-10x.json, which `shapes:counts` writes and shapes.test.ts's byte row holds,
// the counts validate, and every child's parent stands at a lower place in the plan and in a batch
// of batchRows no later than its own, since each batch commits on its own and
// issues_parent_key_fkey is not deferred.
func TestShapePlanPutsEachParentBeforeItsChildren(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"production", "production-10x"} {
		path := filepath.Join("testdata", "counts-"+name+".json")
		counts, err := readShapeCounts(path)
		if err != nil {
			t.Fatalf("%s does not validate: %v", path, err)
		}
		shape, err := newShapePlan(counts)
		if err != nil {
			t.Fatalf("plan %s: %v", name, err)
		}
		children := 0
		for index, issue := range shape.plan.issues {
			if issue.Parent < 0 {
				continue
			}
			children++
			parent := shape.plan.issues[issue.Parent]
			if issue.Parent >= index || issue.Parent/batchRows > index/batchRows {
				t.Errorf("%s: %s, at %d in the plan (batch %d), has its parent %s at %d (batch %d)",
					name, issue.Key, index, index/batchRows, parent.Key, issue.Parent, issue.Parent/batchRows)
			}
		}
		if want := counts.subjectChildren(); children != want {
			t.Errorf("%s: the plan holds %d children, and the counts %d", name, children, want)
		}
		t.Logf("%s: %d issues, %d of them children, each after its parent", name, len(shape.plan.issues), children)
	}
}

// Each writer of a --counts seed states an issue's or a document's node before it inserts the row,
// in the same transaction, so the trigger of object_nodes_owed (migration 20261208100000) finds the
// node and queues nothing, and a server's first object pass reads no seeded row: writeIssues'
// copy, writeDocument, createLiveDocument by each of its paths and writeShapeFiles. A trigger the
// test installs on the queue records every key an insert queues or queues again, whatever pass
// deletes it later in the seed, so a writer that inserts its row before its node fails here, naming
// the key; and every row each writer inserted holds its own node, not gone.
//
// Its control is writeIssues copying its rows before it writes their nodes: every issue's key is
// then recorded.
func TestCountsLeavesNoOwedObjectNode(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	counts, err := readShapeCounts(filepath.Join("testdata", "counts-ci.json"))
	if err != nil {
		t.Fatal(err)
	}
	shape, err := newShapePlan(counts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		create table test_counts_queue_record (kind text not null, key text not null);
		create function test_counts_queue_record() returns trigger language plpgsql as $$
		begin
		  insert into test_counts_queue_record (kind, key) values (new.kind, new.key);
		  return null;
		end $$;
		create trigger test_counts_queue_record after insert on object_nodes_owed for each row
		  execute function test_counts_queue_record();
	`); err != nil {
		t.Fatalf("install the record of the object queue's writes: %v", err)
	}
	seedErr := seedCounts(ctx, database, "ci", counts, "", io.Discard)
	rows, err := database.Pool.Query(ctx, `select kind || ' ' || key from test_counts_queue_record order by kind, key`)
	if err != nil {
		t.Fatalf("read the record of the object queue's writes: %v", err)
	}
	queued, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the record of the object queue's writes: %v", err)
	}
	if len(queued) != 0 {
		t.Errorf("the seed queued %d rows in object_nodes_owed (first %q), want none: each writer states the row's node before it inserts the row",
			len(queued), queued[:min(len(queued), 5)])
	}
	if seedErr != nil {
		t.Fatalf("seed ci with the object queue's writes recorded: %v", seedErr)
	}
	var objectsOwed, documentsOwed int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from object_nodes_owed), (select count(*) from document_nodes_owed)
	`).Scan(&objectsOwed, &documentsOwed); err != nil {
		t.Fatalf("read both object-pass queues after the seed: %v", err)
	}
	if objectsOwed != 0 || documentsOwed != 0 {
		t.Errorf("after the seed object_nodes_owed holds %d rows and document_nodes_owed holds %d, want both empty", objectsOwed, documentsOwed)
	}
	inventory := []struct {
		writer, table, key, kind, address string
		ids                               []string
	}{
		{writer: "writeIssues CopyFrom", table: "issues", key: "key", kind: graphstore.KindIssue, address: "key"},
		{writer: "writeDocument ordinary documents", table: "artifacts", key: "id", kind: graphstore.KindArtifact, address: "ref_key"},
		{writer: "createLiveDocument primary documents", table: "artifacts", key: "id", kind: graphstore.KindArtifact, address: "ref_key"},
		{writer: "createLiveDocument role and project documents", table: "artifacts", key: "id", kind: graphstore.KindArtifact, address: "ref_key"},
		{writer: "createLiveDocument shared upload steps", table: "artifacts", key: "id", kind: graphstore.KindArtifact, address: "ref_key"},
		{writer: "writeShapeFiles uploads", table: "artifacts", key: "id", kind: graphstore.KindArtifact, address: "ref_key"},
	}
	for _, issue := range shape.plan.issues {
		inventory[0].ids = append(inventory[0].ids, issue.Key)
	}
	for _, document := range shape.plan.documents {
		path := 1
		switch {
		case document.LiveSpec == nil:
		case document.Primary:
			path = 2
		case document.LiveSpec.Role != "" || document.Issue < 0:
			path = 3
		default:
			path = 4
		}
		inventory[path].ids = append(inventory[path].ids, document.ID)
	}
	for _, file := range shape.files {
		inventory[5].ids = append(inventory[5].ids, file.ID)
	}
	for _, writer := range inventory {
		t.Run(writer.writer, func(t *testing.T) {
			if len(writer.ids) == 0 {
				t.Fatal("the writer inventory holds no row of this writer, so its proof is empty")
			}
			var found, standing int
			if err := database.Pool.QueryRow(ctx, `
				select count(*), count(*) filter (where n.state is not null and n.state <> 'gone')
				from `+writer.table+` o
				left join graph_nodes n on n.kind = $2 and n.id = o.`+writer.address+`
				where o.`+writer.key+`::text = any($1::text[])
			`, writer.ids, writer.kind).Scan(&found, &standing); err != nil {
				t.Fatal(err)
			}
			if found != len(writer.ids) || standing != found {
				t.Fatalf("%d of the %d rows the writer inserted hold their own node standing, of %d planned; want every one",
					standing, found, len(writer.ids))
			}
			t.Logf("%s: %d rows hold their own (%s, %s) node and queued nothing", writer.writer, found, writer.kind, writer.address)
		})
	}
}

// leftOutValue is a value the repeat row leaves out of its comparison of two seeds of one counts
// file: a value a writer of the server makes by itself on its write path, with no input from the
// seed, in the column column of table, or the part of it part names. rows, where set, picks
// the rows whose value that writer makes, for a column whose other rows hold a value the seed
// chose; where unset, every row's. keep, where set, is the part of the value the comparison keeps,
// for a composed value; where unset, the whole value is left out.
type leftOutValue struct {
	table, column, part, writer string
	rows                        func(row map[string]any, reading *shapeReading) bool
	keep                        func(value any, row map[string]any) any
}

// shapeReading is what a database's rows say of who wrote them, which leftOut's rows read.
type shapeReading struct {
	// live, liveRefKeys and liveAuthors are the documents the document service wrote (those
	// holding a doc_updates row), by id and by ref_key, and the people who wrote them; blockAsks
	// and blockAskIssues are the block asks its settlement opened and the issues that hold them.
	live, liveRefKeys, liveAuthors, blockAsks, blockAskIssues map[string]bool
	// uploaded is the removable documents (an issue's, not primary, with no role, of kind doc)
	// whose row the upload's shared steps made at the database clock (docs.QueueNewArtifact),
	// by id (uploadedDocument), and uploadedRefKeys the same documents by ref_key: the id of the
	// node that writer states and the from_id of its statements (nodeDatedByTheServer,
	// tupleDatedByTheServer).
	uploaded, uploadedRefKeys map[string]bool
	// serverDated is, by column (updated_at, last_event_at), the issues whose column holds the
	// time of an event the server appended on them (issueDatedByTheServer).
	serverDated map[string]map[string]bool
	// liveSpecIssues is the issues whose spec the document service wrote in their create, and
	// createDated those whose updated_at holds the time of the issue.created that create appended;
	// serverTimed is the events, by id, whose created_at the comparison leaves out.
	liveSpecIssues, createDated, serverTimed map[string]bool
}

// leftOutMark stands in a kept value for the part of it a writer makes.
const leftOutMark = "<left out>"

// leftOut is every value the repeat row leaves out. Every other value of every table that holds a
// row after the seed is compared, an id and a time the seed's own writer supplies included, an
// event's id among them. The ids the document service mints with no input from the seed - a block
// ask's (gen_random_uuid in its settlement), a block's whose markdown names none (pmdoc's
// newBlockID, a random UUID) and a version's it writes (gen_random_uuid) - are compared under
// their natural keys wherever they stand (mintedNames).
var leftOut = []leftOutValue{
	{table: "artifacts", column: "created_at", rows: uploadedDocument,
		writer: "the upload's docs.QueueNewArtifact, which reads graphstore.StatementTime from the database clock under the issue's owner lock; the plan's id, slug, name and author remain compared"},
	{table: "artifact_versions", column: "created_at", rows: ofLiveDocument("artifact_id"),
		writer: "the document service's version write, dated by its ledger at the transaction's now() (docs.Ledger.QueueVersion, Ledger.NextVersion)"},
	{table: "artifact_versions", column: "doc_update_row", rows: ofLiveDocument("artifact_id"),
		writer: "the document service's render stamp, the position of the doc_updates row the version renders, which Postgres numbers (docs.RenderStampColumns)"},
	{table: "ask_blocks", column: "created_at", writer: "the column's default, now()"},
	{table: "ask_blocks", column: "made_at", rows: ofBlockAsk("ask_id"),
		writer: "the part index of an ask a settlement opens, at the ask's time, the settlement's now() (refs.AskPartsAt)"},
	{table: "ask_blocks", column: "changed_at", rows: ofBlockAsk("ask_id"),
		writer: "the part index of an ask a settlement opens, at the ask's time, the settlement's now() (refs.AskPartsAt)"},
	{table: "asks", column: "created_at", rows: ofBlockAsk("id"),
		writer: "the settlement that opens a question block's ask, at its transaction's now()"},
	{table: "block_index_event_cursors", column: "event_at", rows: atAServerTimedEvent,
		writer: "the block index tick, which records the created_at of the event at its cursor (docs' startAgainIfTheEventLogWasReset, migration 20261206092814): an event whose created_at the entries below leave out, dated by events.Broker at its transaction's now()"},
	{table: "block_refs", column: "created_at", rows: ofLiveDocument("artifact_id"),
		writer: "the document service's block index, at its statement's now() (docs.Service.IndexDocumentReferences)"},
	{table: "comment_blocks", column: "created_at", writer: "the column's default, now()"},
	{table: "doc_ask_block_authors", column: "recorded_at", rows: ofLiveDocument("artifact_id"),
		writer: "the credited decision block's durable author record, whose recorded_at column defaults to now() (docs.askAuthorsStatement, migration 20261101181501); the seed supplies its block id and actor, which remain compared"},
	{table: "doc_updates", column: "update", part: "its client id and clock, but in a grown document's editing-room updates",
		writer: "the document service's ygo update: compared in its decoded content (decoded_content), left out in its client id and clock, which the service's own CRDT documents draw (crdt.New in docs' encodeDocumentTree for SeedText, and in ygo's provider/websocket server.go for the room a settlement writes into; docs.decodeStoredState). An editing-room update of a document grown past the new-document limit is the seed's (growLiveDocument): it is compared struct by struct as well (editing_room_update), its client id and clocks included, but for the client id of the document's creation, which an origin of its first update names"},
	{table: "doc_updates", column: "created_at", writer: "the column's default, now()"},
	{table: "document_blocks", column: "created_at", writer: "the column's default, now()"},
	{table: "document_blocks", column: "changed_at", rows: ofLiveDocument("artifact_id"),
		writer: "the document service's block index, at the time of the version it indexes, its ledger's now()"},
	{table: "document_edit_notices", column: "due_at",
		writer: "the settlement's edit notice of a person's version, due a delay after its transaction's now() (docs' settledEditNotice)"},
	{table: "document_search", column: "created_at", rows: ofLiveDocument("artifact_id"),
		writer: "20261101182454's trigger on a version the document service writes, now()"},
	{table: "embedding_window_states", column: "written_at",
		writer: "the window writes' now() (refs.WriteDocumentWindows, refs.WriteItemWindows and its queued form, refs.ItemIndexing.QueueWindows, the block index tick's window arm)"},
	{table: "embeddings", column: "created_at", writer: "the embedding queue's default, now()"},
	{table: "embeddings", column: "next_attempt_at", writer: "the embedding queue's triggers, now()"},
	{table: "embeddings", column: "pending_since", writer: "the embedding queue's triggers, now()"},
	{table: "events", column: "created_at", rows: appendedByTheServer,
		writer: "the server's append of a block ask's ask.opened, a version's artifact.version or the upload's artifact.created, at its transaction's now() (events.Broker, api.QueueArtifactEvent)"},
	{table: "events", column: "published_at", rows: appendedByTheServer,
		writer: "publishShapeEvents, which copies created_at of the server's append (events.Broker, api.QueueArtifactEvent for an upload's artifact.created)"},
	{table: "events", column: "payload", part: "the created_at of a block ask, of the version an artifact.version records, and of the artifact and version its upload creates",
		rows: holdingAServerTime, keep: withoutServerTimes,
		writer: "the settlement that opens a block ask, the document service's version write and the upload's docs.QueueNewArtifact, at the database clock they read"},
	{table: "events", column: "created_at", rows: createdWithItsLiveSpec,
		writer: "events.Broker's append of a live subject issue's issue.created in the transaction that writes the issue's spec through the document service, at that transaction's now(), the time the spec's version 1 holds (createLiveDocument, as api's createIssueFrom appends it)"},
	{table: "events", column: "published_at", rows: createdWithItsLiveSpec,
		writer: "publishShapeEvents, which copies the created_at of that append of a live subject issue's issue.created"},
	{table: "graph_nodes", column: "made_at", rows: nodeDatedByTheServer,
		writer: "the document service's statements of a block, a block ask and a person, and the upload's docs.QueueNewArtifact for a removable document, at the database clock they read"},
	{table: "graph_tuples", column: "at", rows: tupleDatedByTheServer,
		writer: "the block index's statements of a document's blocks (refs.IndexBlocks), the document service's of a block ask and a person, and the upload's new document node (docs.QueueNewArtifact, api.QueueArtifactEvent), at the database clock they read"},
	{table: "graph_tuples", column: "seq",
		writer: "the bigserial's sequence at each append's insert, which numbers the tuples in the order the appends of the issue and document batches, committing on several connections at once, run (inPreparedBatches, shapeBatchWriters)"},
	{table: "issue_resolved_fill", column: "completed_at",
		writer: "the fill's last batch, which records it finished at its transaction's now() (store.Store.FillIssueResolved, store.CursorFill)"},
	{table: "issues", column: "updated_at", rows: issueDatedByTheServer("updated_at"),
		writer: "the trigger that dates an issue's row at now() when the server's append moves its last_seq (events.Broker, api.QueueArtifactEvent for an upload's artifact.created): an issue holding a block ask, or one whose updated_at is the time of such an event"},
	{table: "issues", column: "updated_at", rows: issueDatedByItsLiveCreate,
		writer: "events.Broker's append of a live subject issue's issue.created, which moves the issue's updated_at to the event's time, its transaction's now() (createLiveDocument): an issue whose updated_at is that event's time, no later append having moved it"},
	{table: "issues", column: "last_event_at", rows: issueDatedByTheServer("last_event_at"),
		writer: "the trigger that moves an issue's last_event_at to its newest event, where that event is the server's artifact.version, ask.opened or upload's artifact.created at its transaction's now() (events.Broker, api.QueueArtifactEvent)"},
	{table: "message_blocks", column: "created_at", writer: "the column's default, now()"},
	{table: "priority_members_fields_fill", column: "completed_at",
		writer: "the fill's last batch, which records it finished at its transaction's now() (store.Store.FillPriorityMembersFields, store.CursorFill)"},
	{table: "priority_members_fill", column: "completed_at",
		writer: "the fill's last batch, which records it finished at its transaction's now() (store.Store.FillPriorityMembers, store.CursorFill)"},
	{table: "question_document_revisions", column: "xid",
		writer: "the column's default, pg_current_xact_id(), the id of the transaction whose trigger bumped the document's question-map revision (20261203165018_question_map_revisions)"},
	{table: "question_owner_revisions", column: "xid",
		writer: "the column's default, pg_current_xact_id(), the id of the transaction whose trigger bumped the owner's question-map revision (20261203165018_question_map_revisions)"},
	{table: "question_project_revisions", column: "xid",
		writer: "the column's default, pg_current_xact_id(), the id of the transaction whose trigger bumped the project's question-map revision (20261203165018_question_map_revisions)"},
	{table: "question_version_revisions", column: "xid",
		writer: "the column's default, pg_current_xact_id(), the id of the transaction whose trigger bumped the document version's question-map revision (20261203165018_question_map_revisions)"},
	{table: "refs", column: "created_at", rows: referenceOfALiveDocument,
		writer: "the document service's reference index of a document it writes, at its statement's now() (docs.Service.IndexDocumentReferences)"},
	{table: "refs_forms_owed", column: "enqueued_at", writer: "the forms queue's trigger, now()"},
	{table: "refs_grammar_owed", column: "enqueued_at", writer: "the grammar queue's trigger, now()"},
	{table: "search_coverage_deltas", column: "id",
		writer: "the identity at each insert of search_coverage_count_rows and the coverage triggers, which numbers the deltas in the order the statements of the issue and document batches, committing on several connections at once, run (inPreparedBatches, shapeBatchWriters)"},
	{table: "search_coverage_filled", column: "done_at",
		writer: "the coverage counts fill's record that it ended, at its last transaction's now() (embedqueue.FillCoverage, markFilled)"},
	{table: "search_coverage_issues", column: "waited_since", writer: "the coverage counts' trigger, now()"},
	{table: "search_coverage_issues", column: "inputs", part: "the xmin of the issue's embedding row and of its spec's version",
		keep: withoutCoverageXmins, writer: "search_coverage_issue_inputs (20261124011834), which reads the rows' xmin"},
	{table: "search_items", column: "written_at", rows: itemOfTheDocumentService,
		writer: "the search table's batch over a document the document service writes or a block ask, at the item's time, that service's now() (store.DrainSearchItemsQueue)"},
	{table: "search_term_queue", column: "xid",
		writer: "the column's default, pg_current_xact_id(), the id of the transaction that queued the row (20261101182508_search_term_queue), which a seed's term statistics build consumes and a grow row leaves queued"},
	{table: "search_term_totals", column: "refreshed_at", writer: "the related-terms build's now() (api.RefreshEverySearchTermStats)"},
	{table: "search_term_totals", column: "snapshot_at", writer: "the related-terms build's now() (api.RefreshEverySearchTermStats)"},
	{table: "search_term_totals", column: "snapshot", writer: "the related-terms build, the transaction snapshot (txids) it read"},
	{table: "search_text_versions", column: "started_at", rows: atAServerTimedEvent,
		writer: "the keyword fill, which starts a version at its event's time (textversions.FillToHorizonUnpaced): an event whose created_at the entries above leave out, dated by events.Broker at its transaction's now(), including api.QueueArtifactEvent's artifact.created"},
	{table: "search_text_versions_fill", column: "reach",
		writer: "the keyword fill's reach, the moment through which it has read the event log whole, which each batch takes from the database's clock (textversions.FillToHorizonUnpaced, advanceCursorQuery)"},
	{table: "search_text_versions_fill", column: "token",
		writer: "the column's default, gen_random_uuid(), which the keyword fill's cursor row takes as the fill creates it (textversions' createCursorQuery, migration 20261202072449)"},
	{table: "search_text_versions_fill", column: "updated_at",
		writer: "the keyword fill's batch, which writes the cursor row at its transaction's now() (textversions.FillToHorizonUnpaced, advanceCursorQuery)"},
	{table: "text_trees", column: "created_at", writer: "the column's default, now()"},
	{table: "user_threads", column: "read_through", rows: ofBlockAsk("thread_id"),
		writer: "the Replies trigger on a block ask the settlement opens, at its transaction's now()"},
}

// ofLiveDocument picks the rows whose column names a document the document service wrote.
func ofLiveDocument(column string) func(map[string]any, *shapeReading) bool {
	return func(row map[string]any, reading *shapeReading) bool { return reading.live[fmt.Sprint(row[column])] }
}

// uploadedDocument picks the artifacts whose row docs.QueueNewArtifact queued
// (shapeReading.uploaded), not a spec or a role document, whose created_at the seed supplies.
func uploadedDocument(row map[string]any, reading *shapeReading) bool {
	return reading.uploaded[fmt.Sprint(row["id"])]
}

// ofBlockAsk picks the rows whose column names a block ask a settlement opened.
func ofBlockAsk(column string) func(map[string]any, *shapeReading) bool {
	return func(row map[string]any, reading *shapeReading) bool {
		return reading.blockAsks[fmt.Sprint(row[column])]
	}
}

// appendedByTheServer picks the events the server's writers append at their transaction's now().
// The document service appends a block ask's ask.opened and a version's artifact.version.
// api.QueueArtifactEvent queues the upload's artifact.created. The seed writes none of its own.
func appendedByTheServer(row map[string]any, _ *shapeReading) bool {
	payload, _ := row["payload"].(map[string]any)
	return row["type"] == "artifact.created" || row["type"] == "artifact.version" || (row["type"] == "ask.opened" && payload["block_id"] != nil)
}

// createdWithItsLiveSpec picks the issue.created of an issue whose spec the document service wrote:
// the event that spec's create appends through events.Broker, at its transaction's now()
// (createLiveDocument). The seed writes every other issue.created of its own, dated at its issue
// (writeShapeIssueEvents).
func createdWithItsLiveSpec(row map[string]any, reading *shapeReading) bool {
	return row["type"] == "issue.created" && reading.liveSpecIssues[fmt.Sprint(row["issue_key"])]
}

// holdingAServerTime picks the events whose payload holds a time a server's writer chose.
// A block ask's event carries the ask whole, and an artifact.version carries its version.
// The upload's artifact.created carries the artifact and version from docs.QueueNewArtifact
// and docs.WriteDocumentText, whose created_at values use the database clock.
func holdingAServerTime(row map[string]any, _ *shapeReading) bool {
	payload, _ := row["payload"].(map[string]any)
	return row["type"] == "artifact.created" || row["type"] == "artifact.version" || (strings.HasPrefix(fmt.Sprint(row["type"]), "ask.") && payload["block_id"] != nil)
}

// atAServerTimedEvent picks the rows that name, by event_id, an event whose created_at the
// comparison leaves out (shapeReading.serverTimed): the keyword fill's versions that start at it,
// and the block index's cursor that stands at it.
func atAServerTimedEvent(row map[string]any, reading *shapeReading) bool {
	return reading.serverTimed[fmt.Sprint(row["event_id"])]
}

// withoutServerTimes is an event's payload with the times a server's writer chose taken out
// (holdingAServerTime): a version's, an artifact's and each of its versions', and a block ask's.
func withoutServerTimes(value any, _ map[string]any) any {
	payload, _ := value.(map[string]any)
	if version, ok := payload["version"].(map[string]any); ok {
		version["created_at"] = leftOutMark
	}
	if artifact, ok := payload["artifact"].(map[string]any); ok {
		artifact["created_at"] = leftOutMark
		versions, _ := artifact["versions"].([]any)
		for _, entry := range versions {
			if version, ok := entry.(map[string]any); ok {
				version["created_at"] = leftOutMark
			}
		}
	}
	if payload["block_id"] != nil {
		payload["created_at"] = leftOutMark
	}
	return value
}

// nodeDatedByTheServer picks the nodes whose times a server's writer chose.
// docs.QueueNewArtifact queues a removable document's node. The document service dates each block
// of a document it wrote, each block ask and the person who first writes through that service.
func nodeDatedByTheServer(row map[string]any, reading *shapeReading) bool {
	id := fmt.Sprint(row["id"])
	switch row["kind"] {
	case "artifact":
		return reading.uploadedRefKeys[id]
	case "block":
		document, _, _ := strings.Cut(id, "#")
		return reading.liveRefKeys[document]
	case "ask":
		return reading.blockAsks[id]
	case "person":
		return reading.liveAuthors[id]
	}
	return false
}

// tupleDatedByTheServer picks the tuples whose times a server's writer chose.
// The block index dates every document's block statements. docs.QueueNewArtifact dates a
// removable document's node statements, which api.QueueArtifactEvent queues under artifact.created.
// The document service dates statements of a block ask and the person who first writes through it.
func tupleDatedByTheServer(row map[string]any, reading *shapeReading) bool {
	from := fmt.Sprint(row["from_id"])
	switch row["from_kind"] {
	case "artifact":
		return reading.uploadedRefKeys[from]
	case "block":
		return true
	case "ask":
		return reading.blockAsks[from]
	case "person":
		return reading.liveAuthors[from]
	}
	return false
}

// issueDatedByTheServer picks the issues whose column holds a time a server's append dated it at:
// an issue holding a block ask, on which the document service appends, where the column is
// updated_at, and any issue whose column holds the time of an event a server's writer appended on
// it (shapeReading.serverDated).
func issueDatedByTheServer(column string) func(map[string]any, *shapeReading) bool {
	return func(row map[string]any, reading *shapeReading) bool {
		key := fmt.Sprint(row["key"])
		return (column == "updated_at" && reading.blockAskIssues[key]) || reading.serverDated[column][key]
	}
}

// issueDatedByItsLiveCreate picks the issues whose updated_at holds the time of the issue.created
// that their spec's create appended (createdWithItsLiveSpec): the broker's append dates updated_at
// at its event where that time is later, and no later append moved it on.
func issueDatedByItsLiveCreate(row map[string]any, reading *shapeReading) bool {
	return reading.createDated[fmt.Sprint(row["key"])]
}

// referenceOfALiveDocument picks the references a document the document service wrote holds.
func referenceOfALiveDocument(row map[string]any, reading *shapeReading) bool {
	return row["from_kind"] == "artifact" && reading.live[fmt.Sprint(row["from_id"])]
}

// itemOfTheDocumentService picks the search table's rows of a document the document service wrote
// and of a block ask.
func itemOfTheDocumentService(row map[string]any, reading *shapeReading) bool {
	id := fmt.Sprint(row["id"])
	return (row["kind"] == "document" && reading.live[id]) || (row["kind"] == "ask" && reading.blockAsks[id])
}

// withoutCoverageXmins is search_coverage_issue_inputs's text with the two xmins it holds taken
// out: `<created_at epoch>:<embedding id>:<embedding xmin>:<spec version id>:<spec version
// xmin>:<content hash>:<title>`.
func withoutCoverageXmins(value any, _ map[string]any) any {
	fields := strings.SplitN(fmt.Sprint(value), ":", 7)
	if len(fields) == 7 {
		fields[2], fields[4] = leftOutMark, leftOutMark
	}
	return strings.Join(fields, ":")
}

// readShape is what database's rows say of who wrote them (shapeReading).
func readShape(t *testing.T, database *store.Store) *shapeReading {
	t.Helper()
	reading := &shapeReading{live: map[string]bool{}, liveRefKeys: map[string]bool{}, liveAuthors: map[string]bool{},
		blockAsks: map[string]bool{}, blockAskIssues: map[string]bool{},
		uploaded: map[string]bool{}, uploadedRefKeys: map[string]bool{},
		serverDated:    map[string]map[string]bool{"updated_at": {}, "last_event_at": {}},
		liveSpecIssues: map[string]bool{}, createDated: map[string]bool{}, serverTimed: map[string]bool{}}
	rows, err := database.Pool.Query(context.Background(), `
		select 'live', a.id::text, a.ref_key, a.created_by->>'id' from artifacts a
		where exists (select 1 from doc_updates u where u.artifact_id = a.id)
		union all
		select 'uploaded', a.id::text, a.ref_key, '' from artifacts a
		where a.issue_key is not null and not a.is_primary and a.role is null and a.kind = 'doc'
		union all
		select 'ask', id::text, coalesce(issue_key, ''), '' from asks where block_id is not null
	`)
	if err != nil {
		t.Fatalf("read who wrote the documents and the block asks: %v", err)
	}
	var kind, id, key, author string
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id, &key, &author}, func() error {
		switch kind {
		case "live":
			reading.live[id], reading.liveRefKeys[key], reading.liveAuthors[author] = true, true, true
		case "uploaded":
			reading.uploaded[id], reading.uploadedRefKeys[key] = true, true
		default:
			reading.blockAsks[id], reading.blockAskIssues[key] = true, true
		}
		return nil
	}); err != nil {
		t.Fatalf("read who wrote the documents and the block asks: %v", err)
	}
	// The events a server's writer dates: a version's, a block ask's and the upload's create.
	dated, err := database.Pool.Query(context.Background(), `
		select i.key, bool_or(e.created_at = i.updated_at), bool_or(e.created_at = i.last_event_at)
		from issues i join events e on e.issue_key = i.key
		where e.type in ('artifact.created', 'artifact.version') or (e.type = 'ask.opened' and e.payload->>'block_id' is not null)
		group by i.key
	`)
	if err != nil {
		t.Fatalf("read the issue times the server's events dated: %v", err)
	}
	var updated, lastEvent bool
	if _, err := pgx.ForEachRow(dated, []any{&key, &updated, &lastEvent}, func() error {
		reading.serverDated["updated_at"][key], reading.serverDated["last_event_at"][key] = updated, lastEvent
		return nil
	}); err != nil {
		t.Fatalf("read the issue times the server's events dated: %v", err)
	}
	// The issues whose spec the document service wrote, whose create appended their issue.created
	// in that spec's transaction (createdWithItsLiveSpec), and whether each one's updated_at is
	// still that event's time.
	created, err := database.Pool.Query(context.Background(), `
		select i.key, bool_or(e.created_at = i.updated_at)
		from issues i
		join artifacts a on a.issue_key = i.key and a.is_primary
		join events e on e.issue_key = i.key and e.type = 'issue.created'
		where exists (select 1 from doc_updates u where u.artifact_id = a.id)
		group by i.key
	`)
	if err != nil {
		t.Fatalf("read the issues whose spec the document service wrote in their create: %v", err)
	}
	if _, err := pgx.ForEachRow(created, []any{&key, &updated}, func() error {
		reading.liveSpecIssues[key], reading.createDated[key] = true, updated
		return nil
	}); err != nil {
		t.Fatalf("read the issues whose spec the document service wrote in their create: %v", err)
	}
	// The events whose created_at the comparison leaves out, picked by the same rules as those
	// rows of events (appendedByTheServer, createdWithItsLiveSpec), read whole.
	timed, err := database.Pool.Query(context.Background(), `
		select row_to_json(e)::text from events e where e.type in ('artifact.created', 'artifact.version', 'ask.opened', 'issue.created')
	`)
	if err != nil {
		t.Fatalf("read the events the server dated: %v", err)
	}
	var text string
	if _, err := pgx.ForEachRow(timed, []any{&text}, func() error {
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.UseNumber()
		var row map[string]any
		if err := decoder.Decode(&row); err != nil {
			return err
		}
		if appendedByTheServer(row, reading) || createdWithItsLiveSpec(row, reading) {
			reading.serverTimed[fmt.Sprint(row["id"])] = true
		}
		return nil
	}); err != nil {
		t.Fatalf("read the events the server dated: %v", err)
	}
	return reading
}

// mintedNames is the natural key of each id the document service minted in database with no
// input from the seed, by the id: a block ask by its document and block id, a block whose
// markdown names no id by its document, its type and the digest of its text (blocks alike in all
// three are interchangeable in a comparison of rows as a multiset), and a version of a document
// it wrote by its number and document.
func mintedNames(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select id::text, 'block ask of ' || block_artifact_id::text || '#' || block_id from asks where block_id is not null
		union all
		select block_id, 'block of ' || artifact_id::text || ' ' || type || ' ' || text_sha256 from document_blocks
		where block_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
		union all
		select id::text, 'version ' || number || ' of ' || artifact_id::text from artifact_versions
		where artifact_id in (select artifact_id from doc_updates)
	`)
	if err != nil {
		t.Fatalf("read the ids the document service minted: %v", err)
	}
	names := map[string]string{}
	var id, name string
	if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error {
		names[id] = "<" + name + ">"
		return nil
	}); err != nil {
		t.Fatalf("read the ids the document service minted: %v", err)
	}
	return names
}

// uuidText is a UUID inside a text, which mintedNames may name.
var uuidText = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// shapeTable is the rows of one table of a seeded database as the repeat row compares them, each
// row its values by column, read whole (row_to_json) and canonical: the values leftOut names
// taken out or cut to the part kept, and each minted id named by its natural key.
type shapeTable struct {
	columns []string
	types   map[string]string
	rows    []map[string]any
}

// shapeRows reads every table of database's schema that holds a row, by name, and answers the
// tables pg_class lists with a row, which the comparison must read: a table the catalogue's
// columns name no column of, or whose every column leftOut takes out, is one it does not read.
// grown is the documents database's seed grew past the new-document limit, by artifact id, with
// the versions their editing-room updates were stored at (their shape-seed-document lines): each
// of those rows of doc_updates is compared struct by struct too (editing_room_update).
func shapeRows(t *testing.T, database *store.Store, grown map[string]editingRoomSpan) (map[string]*shapeTable, []string) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = current_schema() and c.relkind in ('r', 'p') order by c.relname
	`)
	if err != nil {
		t.Fatalf("list the tables from pg_class: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the tables from pg_class: %v", err)
	}
	var held []string
	for _, table := range tables {
		var any bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from `+pgx.Identifier{table}.Sanitize()+`)`).Scan(&any); err != nil {
			t.Fatalf("read whether %s holds a row: %v", table, err)
		}
		if any {
			held = append(held, table)
		}
	}
	columnRows, err := database.Pool.Query(ctx, `
		select table_name, column_name, data_type from information_schema.columns
		where table_schema = current_schema() order by table_name, ordinal_position
	`)
	if err != nil {
		t.Fatalf("list the columns: %v", err)
	}
	read := map[string]*shapeTable{}
	var table, column, dataType string
	if _, err := pgx.ForEachRow(columnRows, []any{&table, &column, &dataType}, func() error {
		if read[table] == nil {
			read[table] = &shapeTable{types: map[string]string{}}
		}
		read[table].columns = append(read[table].columns, column)
		read[table].types[column] = dataType
		return nil
	}); err != nil {
		t.Fatalf("list the columns: %v", err)
	}
	names := mintedNames(t, database)
	reading := readShape(t, database)
	compared := map[string]*shapeTable{}
	for _, name := range held {
		each := read[name]
		if each == nil {
			continue
		}
		query := `select row_to_json(t)::text from ` + pgx.Identifier{name}.Sanitize() + ` t`
		if name == "doc_updates" {
			// Replay each document's updates in the order docs.eachUpdateThrough reads them.
			query += ` order by artifact_id, version`
			each.columns = append(each.columns, "decoded_content", "editing_room_update")
		}
		rows, err := database.Pool.Query(ctx, query)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var artifact string
		var document *crdt.Doc
		// creation is the clients of the update the document was made with, its first, which the
		// document service encoded in a CRDT document of its own (docs' encodeDocumentTree).
		var creation map[uint64]bool
		for _, text := range texts {
			decoder := json.NewDecoder(strings.NewReader(text))
			decoder.UseNumber()
			var row map[string]any
			if err := decoder.Decode(&row); err != nil {
				t.Fatalf("decode a row of %s: %v", name, err)
			}
			if name == "doc_updates" {
				if id := fmt.Sprint(row["artifact_id"]); document == nil || artifact != id {
					artifact = id
					// As docs.newDocumentCopy does, replay without adding format-cleanup writes.
					document = crdt.New(crdt.WithFormatCleanup(false))
					creation = nil
				}
				row["decoded_content"] = decodedShapeUpdate(t, document, row)
				version, err := strconv.ParseInt(fmt.Sprint(row["version"]), 10, 64)
				if err != nil {
					t.Fatalf("read the version of a doc_updates row of %s: %v", artifact, err)
				}
				if span, ok := grown[artifact]; ok {
					if version == 1 {
						creation = updateClients(t, rowUpdate(t, row))
					}
					if version >= span.first && version <= span.last {
						row["editing_room_update"] = editingRoomUpdate(t, rowUpdate(t, row), creation)
					}
				}
			}
			for _, value := range leftOut {
				if value.table != name || (value.rows != nil && !value.rows(row, reading)) {
					continue
				}
				if value.keep == nil {
					delete(row, value.column)
				} else if held, ok := row[value.column]; ok {
					row[value.column] = value.keep(held, row)
				}
			}
			for column, value := range row {
				row[column] = renamed(value, names)
			}
			each.rows = append(each.rows, row)
		}
		if len(each.rows) > 0 && len(each.rows[0]) > 0 {
			compared[name] = each
		}
	}
	return compared, held
}

// rowUpdate is the update a row of doc_updates, read whole (row_to_json), stores.
func rowUpdate(t *testing.T, row map[string]any) []byte {
	t.Helper()
	update, err := hex.DecodeString(strings.TrimPrefix(fmt.Sprint(row["update"]), `\x`))
	if err != nil {
		t.Fatalf("decode doc_updates bytea for %s at version %s: %v", row["artifact_id"], row["version"], err)
	}
	return update
}

// decodedShapeUpdate reads the content after this row's update, not its random CRDT client id or
// clock. It uses the server's decoder (docs.decodeStoredState) and Proof reader (docs.treeOf).
func decodedShapeUpdate(t *testing.T, document *crdt.Doc, row map[string]any) string {
	t.Helper()
	update := rowUpdate(t, row)
	if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
		t.Fatalf("apply doc_updates for %s at version %s: %v", row["artifact_id"], row["version"], err)
	}
	tree, err := pmdoc.Read(document.GetXmlFragment(liveFragment))
	if err != nil {
		t.Fatalf("read doc_updates content for %s at version %s: %v", row["artifact_id"], row["version"], err)
	}
	content, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render doc_updates content for %s at version %s: %v", row["artifact_id"], row["version"], err)
	}
	return content
}

// renamed is value with each minted id it holds, at any depth, named by its natural key.
func renamed(value any, names map[string]string) any {
	switch held := value.(type) {
	case string:
		return uuidText.ReplaceAllStringFunc(held, func(id string) string {
			if name, ok := names[id]; ok {
				return name
			}
			return id
		})
	case []any:
		for index := range held {
			held[index] = renamed(held[index], names)
		}
	case map[string]any:
		for key := range held {
			held[key] = renamed(held[key], names)
		}
	}
	return value
}

// canonicalRows is each row of table as one text, its columns in their order (json.Marshal sorts
// the keys of a map), sorted, so two tables holding the same rows in any order answer one list.
func canonicalRows(t *testing.T, table *shapeTable) []string {
	t.Helper()
	texts := make([]string, 0, len(table.rows))
	for _, row := range table.rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("encode a row: %v", err)
		}
		texts = append(texts, string(encoded))
	}
	sort.Strings(texts)
	return texts
}

// assertSameShapeRows checks that every column of every table that holds a row after
// either seed holds the same values in both, the values leftOut names aside. Its inventory comes
// first: each table pg_class lists with a row that the comparison does not read fails, by name,
// so a table a later writer fills cannot be left out unseen. A table whose rows differ is named,
// with the columns whose values differ and up to three rows only one seed holds. firstGrown and
// secondGrown are the documents each seed grew past the new-document limit (shapeRows), nil for
// none.
func assertSameShapeRows(t *testing.T, first, second *store.Store, firstGrown, secondGrown map[string]editingRoomSpan) {
	t.Helper()
	firstTables, firstHeld := shapeRows(t, first, firstGrown)
	secondTables, secondHeld := shapeRows(t, second, secondGrown)
	for _, held := range [][]string{firstHeld, secondHeld} {
		for _, table := range held {
			if firstTables[table] == nil || secondTables[table] == nil {
				t.Errorf("%s holds rows and the comparison reads no column of it in both seeds", table)
			}
		}
	}
	if len(firstTables) == 0 {
		t.Fatal("the comparison read no table, so it proves nothing")
	}
	for _, table := range slices.Sorted(func(yield func(string) bool) {
		for name := range firstTables {
			if !yield(name) {
				return
			}
		}
	}) {
		firstRows, secondRows := firstTables[table], secondTables[table]
		if secondRows == nil {
			continue
		}
		a, b := canonicalRows(t, firstRows), canonicalRows(t, secondRows)
		if slices.Equal(a, b) {
			continue
		}
		t.Errorf("%s: the two seeds write different rows (%d and %d); the columns that differ: %v; rows only in the first: %q; rows only in the second: %q",
			table, len(a), len(b), differingColumns(firstRows, secondRows), onlyIn(a, b), onlyIn(b, a))
	}
}

// differingColumns is each column whose values, as a multiset, differ between two reads of one
// table.
func differingColumns(first, second *shapeTable) []string {
	values := func(table *shapeTable, column string) []string {
		held := make([]string, 0, len(table.rows))
		for _, row := range table.rows {
			encoded, _ := json.Marshal(row[column])
			held = append(held, string(encoded))
		}
		sort.Strings(held)
		return held
	}
	var differ []string
	for _, column := range first.columns {
		if !slices.Equal(values(first, column), values(second, column)) {
			differ = append(differ, column)
		}
	}
	return differ
}

// onlyIn is up to three of the rows a holds more often than b.
func onlyIn(a, b []string) []string {
	counts := map[string]int{}
	for _, row := range b {
		counts[row]++
	}
	var only []string
	for _, row := range a {
		if counts[row] > 0 {
			counts[row]--
			continue
		}
		if len(only) < 3 {
			only = append(only, row)
		}
	}
	return only
}

// timesOnOrAfter is each timestamp column whose values the seed chooses - each one the repeat
// row compares, leftOut's aside - that holds a value on or after day, named by its table and
// column with the first such value, in the order of the tables' names and the columns'. The day's
// events are the one set of rows dated in it, with what is read off them: an event whose actor is
// a session of roster is one of them, since no other event of the shape has one as its actor; a
// row that names a roster session is one a trigger writes from them (issue_sessions,
// events_session_actor's projection); an issue's last_event_at is the time of its newest
// event, which settleEventCounters reads off the events, the day's among them; and the keyword
// fill's search_text_versions_fill.event_at and the block index's
// block_index_event_cursors.event_at are the time of the event at each one's cursor, the newest
// event, which each reads off it. Those columns, and the cursor the seed opens the display tree
// fill at, are passed over (cursorColumns). A row template holds as it stands, template being
// a database of the same migrated template that holds no shape, is one the migrations wrote at
// their own time (schema_migrations, the store's attribute nodes), and is passed over too.
func timesOnOrAfter(t *testing.T, database, template *store.Store, day time.Time, roster []string) []string {
	t.Helper()
	tables, _ := shapeRows(t, database, nil)
	migrated := map[string]map[string]bool{}
	templateTables, _ := shapeRows(t, template, nil)
	for name, table := range templateTables {
		migrated[name] = map[string]bool{}
		for _, row := range canonicalRows(t, table) {
			migrated[name][row] = true
		}
	}
	var late []string
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range tables {
			if !yield(name) {
				return
			}
		}
	}) {
		table := tables[name]
		for _, column := range table.columns {
			if !strings.HasPrefix(table.types[column], "timestamp") && table.types[column] != "date" {
				continue
			}
			if slices.Contains(cursorColumns, name+"."+column) {
				continue
			}
		rows:
			for _, row := range table.rows {
				if actor, ok := row["actor"].(map[string]any); ok && actor["kind"] == "session" && slices.Contains(roster, fmt.Sprint(actor["id"])) {
					continue
				}
				for _, value := range row {
					if text, ok := value.(string); ok && slices.Contains(roster, text) {
						continue rows
					}
				}
				text, ok := row[column].(string)
				if !ok {
					continue
				}
				if encoded, err := json.Marshal(row); err == nil && migrated[name][string(encoded)] {
					continue
				}
				at, err := time.Parse(time.RFC3339Nano, text)
				if err != nil {
					if at, err = time.Parse(time.DateOnly, text); err != nil {
						t.Fatalf("read %s.%s %q as a time: %v", name, column, text, err)
					}
				}
				if !at.Before(day) {
					late = append(late, fmt.Sprintf("%s.%s (%s)", name, column, text))
					break
				}
			}
		}
	}
	return late
}

// cursorColumns are the timestamp columns timesOnOrAfter passes over, each by its table and its
// column: the time of an issue's newest event (issues.last_event_at) and of the event at the
// keyword fill's cursor (search_text_versions_fill.event_at) and at the block index's
// (block_index_event_cursors.event_at), each the time of a day's event where that is the newest,
// and the cursor the seed opens the display tree fill at (text_tree_rebuild.through,
// shapeTextTreeCursor), past every stored text and the database's clock, which no row of the shape
// is dated at.
var cursorColumns = []string{"block_index_event_cursors.event_at", "issues.last_event_at", "search_text_versions_fill.event_at", "text_tree_rebuild.through"}
