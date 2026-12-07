package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// reserveForItsAuthor moves the store's node of kind and id to visibility author and keeps its
// author, so a count the node links into holds a part of that author's own. The store's writers
// take no issue, comment or block reserved for its author (graphstore.ErrVisibilityNotAdmitted),
// so the move is seeded straight into the store as such a write would store it, the visibility
// tuple beside it (graphseedtest.SeedAuthorOnly), as reserveAskForItsAuthor reserves an ask.
func reserveForItsAuthor(t *testing.T, database *store.Store, kind, id string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadNode(ctx, tx, kind, id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the store holds no node of %s %s", kind, id)
		}
		return graphseedtest.SeedAuthorOnly(ctx, tx, node)
	}); err != nil {
		t.Fatalf("reserve %s %s for its author: %v", kind, id, err)
	}
}

// TestTheStoredReadAddsTheReadersPart holds R4's "a read answers the reader's sum" through the
// route: over project BRK, target's count has two parts beside its first: one of alice's, for a
// child issue of target reserved for her, its author, and one of a session the broker proved and
// nobody owns (a job's token, liveJobNamedToken), for its comment citing target, whose node and
// whose citing block's node are reserved for it (the count reads a comment's links from its
// blocks, comment_block_refs). Each node is reserved straight in the store (reserveForItsAuthor).
// Once the worker settles, each reader's read in either form answers the stored first part plus
// that reader's own part, which equals the reader's own read with no form, the live count:
//
//   - author: alice's answers Q(NULL) + 1;
//   - other-reader: bob's, who wrote neither node, answers Q(NULL);
//   - no-credential: the deployment's shared token, which proves nobody and binds null, answers
//     Q(NULL);
//   - proved-session: the session's answers Q(NULL) plus its part, which is not 0, and is stored
//     under the key the bound side of the author rule renders for that session, and bob's both
//     forms answer Q(NULL);
//   - authors-own-constraint: a constraint alice writes under ledger, an issue nothing else links
//     into, reserved for her (POST /api/v1/issues/{key}/constraints, visibility author), counts
//     only through its part_of tuple, which places it under ledger. Once the worker settles again,
//     her stored part of ledger's count, under the key the stored side of the author rule renders
//     for the constraint's own made_by, is one more than before it, and the first part is ledger's
//     Q(NULL) as before; her read in either form answers her live count, Q(NULL) + 1, and bob's,
//     the shared token's and the session's answer Q(NULL).
func TestTheStoredReadAddsTheReadersPart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	raw := storetest.Open(t)
	identity := refs.NewBacklinkIdentity(raw.Pool, "backlink-parts", slog.New(slog.DiscardHandler))
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the count definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process registered no count definition over a database its own build migrated")
	}
	rig := newBrokerTokenRigOn(t, testServerOptions{store: raw, backlinkCounts: identity})
	caller := newBrokerCaller(t)
	const sessionToken = "a-job-token-proving-a-session-nobody-owns"
	rig.broker.Says(sessionToken, liveJobNamedToken(caller.jkt))
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": brokerTestProject, "name": "Broker"}); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	// Each title shares no word with another, so no create is refused as a possible duplicate.
	issue := func(fields map[string]any) string {
		t.Helper()
		fields["project"] = brokerTestProject
		created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", fields)
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue %v: status=%d body=%s", fields["title"], created.Code, created.Body.String())
		}
		return decodeBody[model.Issue](t, created).Key
	}
	target, host := issue(map[string]any{"title": "Counted target"}), issue(map[string]any{"title": "Discussion host"})
	ledger := issue(map[string]any{"title": "Standards ledger"})
	reserveForItsAuthor(t, raw, "issue", issue(map[string]any{"title": "Private child", "parent": target}))
	createThreadComment(t, rig.handler, host, map[string]any{"body": "Waits on dispatch://" + target + "."}, brokerTestPerson)
	written := rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+host+"/comments", sessionToken, map[string]any{
		"body": "The job waits on dispatch://" + target + " too.",
	}))
	if written.Code != http.StatusCreated {
		t.Fatalf("the session's comment: status=%d body=%s", written.Code, written.Body.String())
	}
	comment := decodeBody[model.Comment](t, written).ID
	reserveForItsAuthor(t, raw, "comment", comment)
	rows, err := raw.Pool.Query(ctx, `select distinct from_node from comment_block_refs where comment_id = $1 and to_kind = 'issue' and to_id = $2`, comment, target)
	if err != nil {
		t.Fatalf("read the session's comment's citing blocks: %v", err)
	}
	blocks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(blocks) == 0 {
		t.Fatalf("the session's comment holds the citing blocks %v (%v), want at least one", blocks, err)
	}
	// Dispatch writes no graph_nodes row of kind comment_block (only the comment's own node is
	// written), while comment_block_refs's visibility check reads comment_block nodes; write each
	// citing block's node reserved for the comment's recorded author.
	for _, block := range blocks {
		tag, err := raw.Pool.Exec(ctx, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, project_key, source_event)
			select $1, $2, 'paragraph', 'author', 'live', made_at, made_by, project_key, 0
			from graph_nodes where kind = 'comment' and id = $3
		`, refs.ItemComment.BlockKind(), block, comment)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("reserve %s %s for its author: rows=%d err=%v", refs.ItemComment.BlockKind(), block, tag.RowsAffected(), err)
		}
	}
	worker := &refs.BacklinkWorker{Pool: raw.Pool, Definition: definition.ID, Process: "backlink-parts", Logger: slog.New(slog.DiscardHandler)}
	settle := func(t *testing.T) {
		t.Helper()
		refstest.SettleBacklinks(t, raw.Pool, func(ctx context.Context) error {
			_, err := worker.Pass(ctx)
			return err
		}, definition.ID)
	}
	settle(t)
	q := refstest.BacklinkCount(t, raw.Pool, target, nil)
	parts := refstest.StoredBacklinkParts(t, raw.Pool, target, definition.ID)
	if parts[""] != q || len(parts) != 3 {
		t.Fatalf("definition %s stores %s's parts %v, want Q(NULL) = %d and two authors' parts", definition.ID, target, parts, q)
	}

	readers := map[string]func(target string) *http.Request{
		"alice": func(target string) *http.Request {
			return withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), brokerTestPerson)
		},
		"bob": func(target string) *http.Request {
			return withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), "bob")
		},
		"nobody": func(target string) *http.Request {
			return brokerRequest(t, http.MethodGet, target, nil, "Bearer agent-token", "")
		},
		"session": func(target string) *http.Request {
			return caller.presenting(t, http.MethodGet, target, sessionToken, nil)
		},
	}
	// counted is reader's referenced_by_count of issue in form, "" for no form.
	counted := func(t *testing.T, issue, reader, form string) int {
		t.Helper()
		path := "/api/v1/issues/" + issue
		if form != "" {
			path = withCountForm(path, form)
		}
		response := rig.serve(readers[reader](path))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", path, reader, response.Code, cutBody(response.Body.String()))
		}
		count := decodeBody[struct {
			ReferencedByCount *int `json:"referenced_by_count"`
		}](t, response).ReferencedByCount
		if count == nil {
			t.Fatalf("GET %s as %s answers a null referenced_by_count, want the stored count", path, reader)
		}
		return *count
	}
	// requireSum holds reader's both forms of issue's count to its live count, which is public,
	// the issue's Q(NULL), plus part.
	requireSum := func(t *testing.T, issue string, public int, reader string, part func(int) bool) {
		t.Helper()
		live := counted(t, issue, reader, "")
		if !part(live - public) {
			t.Fatalf("%s's live count of %s is %d against Q(NULL) = %d, a part this row does not expect", reader, issue, live, public)
		}
		for _, form := range []string{"stored", "stored_or_live"} {
			if got := counted(t, issue, reader, form); got != live {
				t.Errorf("%s's read of %s in the form %s answers %d, want %d, its own live count: Q(NULL) = %d plus its part", reader, issue, form, got, live, public)
			}
		}
	}
	none := func(part int) bool { return part == 0 }
	t.Run("author", func(t *testing.T) {
		requireSum(t, target, q, "alice", func(part int) bool { return part == 1 })
	})
	t.Run("other-reader", func(t *testing.T) {
		requireSum(t, target, q, "bob", none)
	})
	t.Run("no-credential", func(t *testing.T) {
		requireSum(t, target, q, "nobody", none)
	})
	t.Run("proved-session", func(t *testing.T) {
		requireSum(t, target, q, "session", func(part int) bool { return part != 0 })
		var keyed bool
		for part := range parts {
			keyed = keyed || (strings.Contains(part, `"session"`) && strings.Contains(part, brokerTestSession))
		}
		if !keyed {
			t.Errorf("no stored part of %s is keyed by the session %s: %v", target, brokerTestSession, parts)
		}
		requireSum(t, target, q, "bob", none)
	})
	t.Run("authors-own-constraint", func(t *testing.T) {
		public := refstest.BacklinkCount(t, raw.Pool, ledger, nil)
		before := refstest.StoredBacklinkParts(t, raw.Pool, ledger, definition.ID)
		written := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+ledger+"/constraints", map[string]any{
			"standard": "Every count answers its own reader", "reference": "the ledger's notes", "visibility": graphstore.VisibilityAuthor,
		})
		if written.Code != http.StatusCreated {
			t.Fatalf("write alice's constraint under %s: status=%d body=%s", ledger, written.Code, written.Body.String())
		}
		constraint := decodeBody[constraintRead](t, written)
		if constraint.Visibility != graphstore.VisibilityAuthor {
			t.Fatalf("alice's constraint answers visibility %q, want author", constraint.Visibility)
		}
		// The key the worker stores the constraint's author's part under: the stored side of the
		// author rule over the constraint's own made_by (graphstore.AuthorSQL).
		var author string
		if err := raw.Pool.QueryRow(ctx, `select (`+graphstore.AuthorSQL("made_by")+`)::text from graph_nodes where kind = $1 and id = $2`,
			graphstore.KindConstraint, constraint.ID).Scan(&author); err != nil {
			t.Fatalf("read the author key of alice's constraint %s: %v", constraint.ID, err)
		}
		settle(t)
		after := refstest.StoredBacklinkParts(t, raw.Pool, ledger, definition.ID)
		if after[""] != public || after[""] != before[""] || after[author] != before[author]+1 || len(after) != len(before)+1 {
			t.Fatalf("definition %s stores %s's parts %v after alice's constraint and %v before it, want the first part Q(NULL) = %d both times and her part under %s one more",
				definition.ID, ledger, after, before, public, author)
		}
		requireSum(t, ledger, public, "alice", func(part int) bool { return part == 1 })
		for _, reader := range []string{"bob", "nobody", "session"} {
			requireSum(t, ledger, public, reader, none)
		}
	})
}

// backlinkState is what the drive's store holds of the count kept in the background: each
// definition's row, the stored counts with their generations and times, and every mark, take,
// issue mark and claim, as one text a read that writes nothing leaves as it was.
func backlinkState(t *testing.T, world *driveWorld) string {
	t.Helper()
	var state string
	if err := world.raw.Pool.QueryRow(context.Background(), `
		select jsonb_build_object(
		  'definitions', (select coalesce(jsonb_agg(to_jsonb(d) order by d.id), '[]') from backlink_count_definitions d),
		  'counts', (select coalesce(jsonb_agg(to_jsonb(c) order by c.issue_key, c.definition_id, c.part), '[]') from issue_backlink_counts c),
		  'marks', (select count(*) from backlink_marks),
		  'takes', (select count(*) from backlink_mark_takes),
		  'issue_marks', (select count(*) from backlink_issue_marks),
		  'claims', (select count(*) from backlink_count_claims))::text`).Scan(&state); err != nil {
		t.Fatalf("read the count's state: %v", err)
	}
	return state
}

// storedReadStatement is a statement that reads the counts kept in the background.
var storedReadStatement = statementOf(`\bpublic\.issue_backlink_counts\b`)

// TestIssueReadWritesNothingInEitherForm holds R3's "the issue read stays a read that writes
// nothing, for a read-only credential too" for both forms of its count, on the drive rig
// (newDriveRig), whose tracer records every statement the whole pool runs, whatever its context:
// over a drive project issue that a comment cites, counted by the worker, each form is read by an
// ordinary credential (the drive's writer token), by a read-only one (its read-only token) and at
// a cut (as_of, by the writer token), each in a window of its own that holds every statement the
// read and its background work ran. Each window holds no write a read may not make
// (requireReadsWrites), no write of the count's tables, so no registration and no fill, and the
// stored read where the read is not at a cut and none where it is; and the store's whole state of
// the count after every read is what it was before them.
func TestIssueReadWritesNothingInEitherForm(t *testing.T) {
	t.Parallel()
	world := newDriveRig(t)
	world.as(t, "alice", http.MethodPost, "/api/v1/projects", map[string]any{"key": driveProject, "name": "The " + driveProject + " project"}, http.StatusCreated)
	issue := func(title string) string {
		t.Helper()
		return decodeBody[model.Issue](t, world.as(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{"project": driveProject, "title": title}, http.StatusCreated)).Key
	}
	target, host := issue("Counted by the drive"), issue("Where the drive's comment stands")
	createThreadComment(t, world.rig.handler, host, map[string]any{"body": "Waits on dispatch://" + target + "."}, "alice")
	awaitSettledDocuments(t, world.raw)
	world.settleBacklinks(t)
	if stored, err := refs.ReadStoredBacklinkCount(context.Background(), world.raw.Pool, target, world.backlinkWorker.Definition, model.Actor{}); err != nil || !stored.Stored {
		t.Fatalf("the stored read of %s answers %+v, %v: want its count stored", target, stored, err)
	}
	var now time.Time
	if err := world.raw.Pool.QueryRow(context.Background(), `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	cut := asof.CutAt(now)
	before := backlinkState(t, world)
	for _, credential := range []struct {
		name string
		send driveSend
		cut  bool
	}{
		{"ordinary", world.brokerSend("the drive's writer token", world.writer), false},
		{"read-only", world.brokerSend("the drive's read-only token", world.readOnly), false},
		{"as-of", world.brokerSend("the drive's writer token", world.writer), true},
	} {
		t.Run(credential.name, func(t *testing.T) {
			for _, form := range []struct{ name, value string }{{"stored", "stored"}, {"stored-or-live", "stored_or_live"}} {
				t.Run(form.name, func(t *testing.T) {
					target := withCountForm("/api/v1/issues/"+target, form.value)
					if credential.cut {
						target = withAsOf(t, target, cut)
					}
					what := credential.send.who + " on " + target
					world.tracer.settle(t, "before "+what)
					var answer *httptest.ResponseRecorder
					statements := world.tracer.window(t, what, 0, func() { answer = world.rig.serve(credential.send.request(t, target)) })
					if answer.Code != http.StatusOK {
						t.Fatalf("%s answered %d %s", what, answer.Code, cutBody(answer.Body.String()))
					}
					for _, write := range requireReadsWrites(t, what, statements) {
						if strings.Contains(write, "backlink") {
							t.Errorf("%s wrote %s: the read registers, fills and marks nothing", what, write)
						}
					}
					if read := holdsStatement(statements, storedReadStatement); read == credential.cut {
						t.Errorf("%s: the window holds the stored read %s, want it %s:\n%s", what, strconv.FormatBool(read),
							map[bool]string{true: "absent at the cut", false: "there"}[credential.cut], statementList(statements))
					}
					if after := backlinkState(t, world); after != before {
						t.Errorf("%s changed the count's state from\n%s\nto\n%s", what, before, after)
					}
				})
			}
		})
	}
}
