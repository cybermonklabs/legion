package embedqueue

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/embed"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

//go:embed testdata/main_coverage_query.sql
var mainCoverageQuery string

type coverageRow struct {
	kind                   string
	indexed                bool
	items, current, failed int64
	oldest                 *int64
}

func (r coverageRow) String() string {
	oldest := "null"
	if r.oldest != nil {
		oldest = strconv.FormatInt(*r.oldest, 10)
	}
	return fmt.Sprintf("%s indexed=%t items=%d current=%d failed=%d oldest=%s", r.kind, r.indexed, r.items, r.current, r.failed, oldest)
}

func coverageRowsOf(t *testing.T, tx pgx.Tx, statement, identity string) ([]string, map[string]coverageRow) {
	t.Helper()
	rows, err := tx.Query(context.Background(), statement, identity)
	if err != nil {
		t.Fatalf("run the coverage statement for %q: %v", identity, err)
	}
	defer rows.Close()
	var rendered []string
	byKind := map[string]coverageRow{}
	for rows.Next() {
		var row coverageRow
		if err := rows.Scan(&row.kind, &row.indexed, &row.items, &row.current, &row.failed, &row.oldest); err != nil {
			t.Fatalf("scan a coverage row: %v", err)
		}
		if row.oldest != nil && *row.oldest < 0 {
			*row.oldest = 0
		}
		rendered = append(rendered, row.String())
		byKind[row.kind] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the coverage statement for %q: %v", identity, err)
	}
	slices.Sort(rendered)
	return rendered, byKind
}

func reportRowsOf(report model.SearchCoverage) ([]string, map[string]coverageRow) {
	var rendered []string
	byKind := map[string]coverageRow{}
	for kind, counts := range map[string]model.SearchCoverageCounts{
		"issue": report.Kinds.Issue, "document_block": report.Kinds.DocumentBlock, "comment_block": report.Kinds.CommentBlock,
		"message_block": report.Kinds.MessageBlock, "ask_part": report.Kinds.AskPart,
	} {
		if counts == (model.SearchCoverageCounts{}) {
			continue
		}
		row := coverageRow{kind: kind, indexed: true, items: counts.Items, current: counts.Current, failed: counts.Failed, oldest: counts.OldestLackingSeconds}
		line := row.String()
		if counts.Lacking != counts.Items-counts.Current-counts.Failed {
			line += fmt.Sprintf(" lacking=%d", counts.Lacking)
		}
		rendered = append(rendered, line)
		byKind[kind] = row
	}
	for _, kind := range report.NotIndexed {
		row := coverageRow{kind: kind.Kind, items: kind.Items}
		rendered = append(rendered, row.String())
		byKind[kind.Kind] = row
	}
	slices.Sort(rendered)
	return rendered, byKind
}

func inSavepoint(t *testing.T, tx pgx.Tx, read func(savepoint pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("open a savepoint: %v", err)
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	read(savepoint)
}

func headRowsOf(t *testing.T, tx pgx.Tx, identity string) (rendered []string, byKind map[string]coverageRow) {
	t.Helper()
	inSavepoint(t, tx, func(savepoint pgx.Tx) {
		ctx := context.Background()
		if err := planCoverage(ctx, savepoint); err != nil {
			t.Fatalf("plan Coverage's read as Coverage does: %v", err)
		}
		report, err := coverageRead(ctx, savepoint, identity)
		if err != nil {
			t.Fatalf("Coverage's read (coverageRead) for %q answers %v, want the counts", identity, err)
		}
		rendered, byKind = reportRowsOf(report)
	})
	return rendered, byKind
}

func mainRouteRowsOf(t *testing.T, tx pgx.Tx, identity string) (rendered []string, byKind map[string]coverageRow) {
	t.Helper()
	inSavepoint(t, tx, func(savepoint pgx.Tx) {
		mustExec(t, savepoint, mainRouteCoverageSettings)
		rendered, byKind = coverageRowsOf(t, savepoint, mainRouteCoverageStatement, identity)
	})
	return rendered, byKind
}

const (
	headSide      = "Coverage's read (coverageRead)"
	mainRouteSide = "main's route statement (mainRouteCoverageStatement)"
	mainSide      = "the statement before it (mainCoverageQuery)"
)

func requireCoverageSidesAgree(t *testing.T, tx pgx.Tx, stage, identity string) (mains, heads map[string]coverageRow) {
	t.Helper()
	mainRows, mains := coverageRowsOf(t, tx, mainCoverageQuery, identity)
	routeRows, _ := mainRouteRowsOf(t, tx, identity)
	headRows, heads := headRowsOf(t, tx, identity)
	headRoute, headMain, routeMain := slices.Equal(headRows, routeRows), slices.Equal(headRows, mainRows), slices.Equal(routeRows, mainRows)
	var differs string
	switch {
	case headRoute && headMain:
		return mains, heads
	case routeMain:
		differs = headSide + " differs from the other two"
	case headMain:
		differs = mainRouteSide + " differs from the other two"
	case headRoute:
		differs = mainSide + " differs from the other two"
	default:
		differs = "all three sides differ"
	}
	t.Errorf("%s, identity %q, in one snapshot: %s:\n%s:\n  %s\n%s:\n  %s\n%s:\n  %s", stage, identity, differs,
		headSide, strings.Join(headRows, "\n  "), mainRouteSide, strings.Join(routeRows, "\n  "), mainSide, strings.Join(mainRows, "\n  "))
	return mains, heads
}

func requireMainsAnswer(t *testing.T, database *store.Store, stage string) (mains, heads map[string]coverageRow) {
	t.Helper()
	return requireMainsAnswerFor(t, database, stage, configuredIdentity)
}

func requireMainsAnswerFor(t *testing.T, database *store.Store, stage, identity string) (mains, heads map[string]coverageRow) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("%s: begin the snapshot every side reads: %v", stage, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	identities := []string{identity, "", foreignIdentity}
	if identity != configuredIdentity {
		identities = append(identities, configuredIdentity)
	}
	for _, compared := range identities {
		mainKinds, headKinds := requireCoverageSidesAgree(t, tx, stage, compared)
		if compared == identity {
			mains, heads = mainKinds, headKinds
		}
	}
	return mains, heads
}

func updateRow(t *testing.T, q querier, kind, id, set string, args ...any) {
	t.Helper()
	tag, err := q.Exec(context.Background(), `update embeddings set `+set+` where kind = $1 and id = $2`, append([]any{kind, id}, args...)...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("update %s %s set %s: %v (rows %d)", kind, id, set, err, tag.RowsAffected())
	}
}

func embedRowAs(t *testing.T, q querier, kind, id, identity string) {
	t.Helper()
	updateRow(t, q, kind, id, `embedding = $3::vector, model = $4, embedded_hash = content_hash, embedded_at = now()`,
		embed.Literal(oneVector()), identity)
}

func seedWindowStates(t *testing.T, q querier) {
	t.Helper()
	for position, kind := range windowCoverageKinds {
		owner := kind + "/oracle"
		window := func(state, text string) string {
			t.Helper()
			enqueueWindow(t, q, kind, owner, state, text, "b1")
			return owner + "#" + state
		}
		waited := func(hours int) string { return strconv.Itoa(position+hours) + " hours" }
		embedRowAs(t, q, kind, window("current", "A window embedded at its current text"), configuredIdentity)
		updateRow(t, q, kind, window("pending", "A window waiting for its first vector"), `pending_since = now() - $3::interval`, waited(1))
		updateRow(t, q, kind, window("dead", "A window whose text the model refused"),
			`dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $3`, configuredIdentity)
		older := window("dead-older", "A window that died at a text after the one it was embedded at")
		embedRowAs(t, q, kind, older, configuredIdentity)
		updateRow(t, q, kind, older, `embedded_hash = 'an older text', dead = true, confirmed_failures = 10, dead_model = $3`, configuredIdentity)
		embedRowAs(t, q, kind, window("foreign", "A window another identity embedded"), foreignIdentity)
		stale := window("stale", "A window embedded at an older text")
		embedRowAs(t, q, kind, stale, configuredIdentity)
		updateRow(t, q, kind, stale, `embedded_hash = 'an older text', pending_since = now() - $3::interval`, waited(2))
		updateRow(t, q, kind, window("blank", " \n\t "), `pending_since = now() - $3::interval`, waited(30))
		embedRowAs(t, q, kind, window("blank-embedded", "\t"), configuredIdentity)
		embedRowAs(t, q, kind, window("leading-space", "\n  A window that begins with white space"), configuredIdentity)
		updateRow(t, q, kind, window("non-ascii", "Ünïcödé, a window that begins outside ASCII"), `pending_since = now() - $3::interval`, waited(5))
	}
}

type coverageStates struct {
	titleRestored, specRestored, specRestoredDocument string
	titleEdited, specVersioned, specVersionedDocument string
	rowGone                                           string
}

func seedEveryCoverageState(t *testing.T, database *store.Store) coverageStates {
	t.Helper()
	const project = "ORCL"
	q := database.Pool
	number := 0
	issue := func(title, spec string) (key, document string) {
		t.Helper()
		number++
		key = fmt.Sprintf("%s-%d", project, number)
		seedIssue(t, database, project, key, title)
		if spec != "" {
			document = seedSpec(t, q, project, key, spec)
		}
		return key, document
	}
	current := func(title, spec string) string {
		t.Helper()
		key, _ := issue(title, spec)
		embedRowAs(t, q, "issue", key, configuredIdentity)
		return key
	}

	current("An issue embedded at its title and spec", "## Summary\n\nThe spec it was embedded at.\n")
	current("An issue with no primary document", "")
	noVersion, _ := issue("An issue whose primary document has no version", "")
	mustExec(t, q, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')`, noVersion, project)
	embedRowAs(t, q, "issue", noVersion, configuredIdentity)
	current("An issue whose spec is blank", " \n\t\n")
	current("", "A spec under a blank title")
	current("\t", "A spec under a white-space title")
	issue("", "")
	issue(" \t ", "")
	current("  A title that begins with white space", "")
	current("Ünïcödé, a title that begins outside ASCII", "## Summary\n\nNaïve café.\n")
	dead, _ := issue("An issue whose text the model refused", "")
	updateRow(t, q, "issue", dead, `dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $3`, configuredIdentity)
	pending, _ := issue("An issue waiting for its first vector", "")
	updateRow(t, q, "issue", pending, `pending_since = now() - interval '3 hours'`)
	foreign, _ := issue("An issue another identity embedded", "")
	embedRowAs(t, q, "issue", foreign, foreignIdentity)
	older := current("An issue embedded at an older text", "")
	updateRow(t, q, "issue", older, `embedded_hash = 'an older text'`)
	noRow, _ := issue("An issue the queue holds no row of", "")
	mustExec(t, q, `delete from embeddings where kind = 'issue' and id = $1`, noRow)
	mustExec(t, q, `update issues set created_at = now() - interval '7 hours' where key = $1`, noRow)

	var states coverageStates
	states.titleRestored = current("A title the trigger saw", "## Summary\n\nA spec.\n")
	states.specRestored, states.specRestoredDocument = issue("A spec changed in place", "## Summary\n\nThe first version.\n")
	addVersion(t, q, states.specRestoredDocument, 2, "## Summary\n\nThe latest version, as it was embedded.\n")
	embedRowAs(t, q, "issue", states.specRestored, configuredIdentity)
	states.titleEdited = current("A title its trigger sees edited", "")
	states.specVersioned, states.specVersionedDocument = issue("A spec that takes a new version", "## Summary\n\nThe first version.\n")
	embedRowAs(t, q, "issue", states.specVersioned, configuredIdentity)
	states.rowGone = current("An issue whose row goes once its source is recorded", "")

	seedWindowStates(t, q)
	return states
}

func requireStateCounts(t *testing.T, database *store.Store, stage string, want map[string]model.SearchCoverageCounts) {
	t.Helper()
	_, counted := reportRowsOf(readHeadCoverage(t, database, configuredIdentity))
	for kind, counts := range want {
		got := counted[kind]
		if got.items != counts.Items || got.current != counts.Current || got.failed != counts.Failed {
			t.Errorf("%s: %s, want items=%d current=%d failed=%d", stage, got, counts.Items, counts.Current, counts.Failed)
		}
	}
	requireHeadAnswer(t, database, stage)
}

func TestCoverageCountsEveryStateBeforeAndAfterItsInputsChange(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	states := seedEveryCoverageState(t, database)
	enqueueLegacyFixtures(t, database)
	stop := headCoverageWorker(t, database, nil)()
	waitForHeadCoverage(t, database)
	stop()
	want := map[string]model.SearchCoverageCounts{issueKind: {Items: 18, Current: 13, Failed: 1}}
	for _, kind := range windowCoverageKinds {
		want[kind] = model.SearchCoverageCounts{Items: 8, Current: 2, Failed: 2}
	}
	requireStateCounts(t, database, "after the activation", want)

	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = 'A title restored with its trigger off' where key = $1`, states.titleRestored)
	})
	withTableTriggersOff(t, database, "artifact_versions", func(q querier) {
		mustExec(t, q, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 2`,
			states.specRestoredDocument, "## Summary\n\nThe latest version, changed in place.\n")
	})
	mustExec(t, database.Pool, `update issues set title = 'A title edited with its trigger on' where key = $1`, states.titleEdited)
	addVersion(t, database.Pool, states.specVersionedDocument, 2, "## Summary\n\nA new version.\n")
	mustExec(t, database.Pool, `delete from embeddings where kind = 'issue' and id = $1`, states.rowGone)
	seedIssue(t, database, "ORCL", "ORCL-ADDED", "An issue embedded after the activation")
	saveHeadIssueVector(t, database.Pool, "ORCL-ADDED", configuredIdentity)
	mustExec(t, database.Pool, `select embedding_windows_enqueue('document_block', 'document_block/oracle',
		'[{"suffix":"current","text":"A window rewritten at a new text","covers":["b1"]}]')`)

	if active, err := (CountsDeps{Store: database}).recountUpkeep(t.Context()); err != nil || !active {
		t.Fatalf("recount returned active=%t, %v", active, err)
	}
	want[issueKind] = model.SearchCoverageCounts{Items: 19, Current: 9, Failed: 1}
	want["document_block"] = model.SearchCoverageCounts{Items: 8, Current: 1, Failed: 2}
	requireStateCounts(t, database, "after the inputs changed and one recount", want)
}

// Before the switch the counts come from the kept triggers alone: a fold moves them, and nothing
// counts the source again.
func TestCoverageBeforeTheSwitchAnswersWhatMainsStatementAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	states := seedEveryCoverageState(t, database)
	requireIssuesCurrent := func(stage string, want int64) {
		t.Helper()
		mains, heads := requireMainsAnswer(t, database, stage)
		for name, rows := range map[string]map[string]coverageRow{"main's statement": mains, "Coverage's read": heads} {
			if got := rows[issueKind].current; got != want {
				t.Errorf("%s: %s counts %d issues current, want %d: %v", stage, name, got, want, rows[issueKind])
			}
		}
	}
	requireIssuesCurrent("before any fold", 13)
	foldCounts(t, database)
	requireIssuesCurrent("after the first fold", 13)

	mustExec(t, database.Pool, `update issues set title = 'A new title' where key = $1`, states.titleEdited)
	addVersion(t, database.Pool, states.specVersionedDocument, 2, "## Summary\n\nA new version.\n")
	mustExec(t, database.Pool, `delete from embeddings where kind = 'issue' and id = $1`, states.rowGone)
	seedIssue(t, database, "ORCL", "ORCL-ADDED", "An issue embedded after the fold")
	embedRowAs(t, database.Pool, issueKind, "ORCL-ADDED", configuredIdentity)
	enqueueWindow(t, database.Pool, "document_block", "document_block/oracle", "current", "A window rewritten at a new text", "b1")
	requireIssuesCurrent("after the inputs changed", 11)
	foldCounts(t, database)
	requireIssuesCurrent("after the inputs changed and one fold", 11)
}
