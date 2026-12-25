package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Over project BRK, target's count has two parts beside its first: one of alice's, for a
// child issue of target reserved for her, its author, and one of a session the broker proved and
// nobody owns (a job's token, liveJobNamedToken), for its comment citing target, whose node and
// whose citing block's node are reserved for it (the count reads a comment's links from its
// blocks, comment_block_refs). Each node is reserved straight in the store (reserveForItsAuthor).
// Once the worker settles, each reader's read with no form and in either form answers the stored
// first part plus that reader's own part, which equals the reader's live count: the read with no
// form of a second process over the same store that holds no definition, which sends the live
// statement:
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
	live := newBrokerTokenRigOn(t, testServerOptions{store: raw})
	caller := newBrokerCaller(t)
	const sessionToken = "a-job-token-proving-a-session-nobody-owns"
	rig.broker.Says(sessionToken, liveJobNamedToken(caller.jkt))
	live.broker.Says(sessionToken, liveJobNamedToken(caller.jkt))
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": brokerTestProject, "name": "Broker"}); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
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
	counted := func(t *testing.T, server *brokerTokenRig, issue, reader, form string) int {
		t.Helper()
		path := "/api/v1/issues/" + issue
		if form != "" {
			path = withCountForm(path, form)
		}
		response := server.serve(readers[reader](path))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", path, reader, response.Code, cutBody(response.Body.String()))
		}
		count := decodeBody[struct {
			ReferencedByCount *int `json:"referenced_by_count"`
		}](t, response).ReferencedByCount
		if count == nil {
			t.Fatalf("GET %s as %s answers a null referenced_by_count, want a count", path, reader)
		}
		return *count
	}
	requireSum := func(t *testing.T, issue string, public int, reader string, part func(int) bool) {
		t.Helper()
		liveCount := counted(t, live, issue, reader, "")
		if !part(liveCount - public) {
			t.Fatalf("%s's live count of %s is %d against Q(NULL) = %d, a part this row does not expect", reader, issue, liveCount, public)
		}
		for _, form := range []string{"", "stored", "stored_or_live"} {
			if got := counted(t, rig, issue, reader, form); got != liveCount {
				t.Errorf("%s's read of %s in the form %q answers %d, want %d, its own live count: Q(NULL) = %d plus its part", reader, issue, form, got, liveCount, public)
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
		var author string
		if err := raw.Pool.QueryRow(ctx, `select '`+refstest.BacklinkAuthorPart+`' || (`+graphstore.AuthorKeySQL("made_by")+`)::text from graph_nodes where kind = $1 and id = $2`,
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

func storedCountTexts(t *testing.T, definition refs.BacklinkDefinition) (stored string, named map[string]string) {
	t.Helper()
	refs.WithStoredBacklinkCount(func(column string) string {
		stored = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(column, ",")), "("), ")")
		return ""
	})
	if !storedReadStatement.MatchString(stored) {
		t.Fatalf("the column of the stored read holds no read of the stored counts: %s", stored)
	}
	named = map[string]string{stored: "the stored read alone"}
	for name, row := range map[string]refs.StoredBacklinkCountRow{
		"the issue's row, to a reader who may see every row":               issueRowStoredCountStatement,
		"the issue's row with progress, to a reader who may see every row": issueRowWithProgressStoredCountStatement,
		"the issue's row, to a reader who may not":                         issueRowVisibleStoredCountStatement,
		"the issue's row with progress, to a reader who may not":           issueRowWithProgressVisibleStoredCountStatement,
	} {
		batch := &pgx.Batch{}
		refs.QueueStoredBacklinkCountRow(batch, row, "ACME-1", definition, model.Actor{}, &refs.StoredBacklinkCount{}, nil)
		named[batch.QueuedQueries[0].SQL] = name
	}
	if len(named) != 5 {
		t.Fatalf("the stored read alone and the four statements of the issue's row that embed it are %d texts, want five", len(named))
	}
	return stored, named
}

func TestEveryStoredReadAnswersQOfItsReader(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	broker := ciphertokentest.NewStubBroker(t)
	caller := newBrokerCaller(t)
	const sessionToken, secondSessionToken = "a-token-of-a-session-alice-owns", "a-token-of-alices-second-session"
	broker.Says(sessionToken, liveNamedToken(caller.jkt))
	second := liveNamedToken(caller.jkt)
	second.Session = "ses_c2d3e4f5a6b7"
	broker.Says(secondSessionToken, second)
	sent := &storetest.SentStatements{}
	issuer := newServiceTokenIssuer(t)
	rig := newBacklinkRelayRig(t, testServerOptions{store: storetest.SentStore(t, storetest.Open(t), sent), brokerTokens: stubBrokerTokens(t, broker), oidc: issuer.verifier(t)})
	pool := rig.database.Pool
	createReferenceAPIProject(t, rig.handler, brokerTestProject)
	const restricted = "carol@example.com"
	seedMember(t, rig.database, rig.served.deps, restricted, "restricted", brokerTestProject)
	target, ledger := rig.issue(t, brokerTestProject, "Counted target", nil), rig.issue(t, brokerTestProject, "Standards ledger", nil)
	host := rig.issue(t, brokerTestProject, "Discussion host", nil)
	issues := []string{target, ledger}
	var child string
	for _, cited := range issues {
		rig.cite(t, host, cited)
		child = rig.issue(t, brokerTestProject, "Private child of "+cited, map[string]any{"parent": cited})
		rig.reserve(t, child)
	}
	serve := func(request *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response
	}
	madeBy := func(t *testing.T, kind, id string) model.Actor {
		t.Helper()
		var actor model.Actor
		if err := pool.QueryRow(ctx, `select made_by from graph_nodes where kind = $1 and id = $2`, kind, id).Scan(&actor); err != nil {
			t.Fatalf("read the made_by of the %s %s: %v", kind, id, err)
		}
		return actor
	}
	session := func(t *testing.T, token string) model.Actor {
		t.Helper()
		written := serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+host+"/comments", token, map[string]any{"body": "Noted."}))
		if written.Code != http.StatusCreated {
			t.Fatalf("a comment on %s: status=%d body=%s", host, written.Code, written.Body.String())
		}
		return madeBy(t, graphstore.KindComment, decodeBody[model.Comment](t, written).ID)
	}
	sessionActor := session(t, sessionToken)
	var interaction string
	if err := pool.QueryRow(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, project_key, source_event)
		values ($1, gen_random_uuid()::text, $1, $2, 'live', now(), $3, $4, 0) returning id
	`, graphstore.KindInteraction, graphstore.VisibilityAuthor, sessionActor, brokerTestProject).Scan(&interaction); err != nil {
		t.Fatalf("reserve an interaction for alice's session: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ($1, $2, 'issue', $3, 'mentions')`,
		graphstore.KindInteraction, interaction, target); err != nil {
		t.Fatalf("link the interaction into %s: %v", target, err)
	}
	var scopedInteraction string
	if err := pool.QueryRow(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, project_key, source_event, attributes)
		values ($1, gen_random_uuid()::text, $1, $2, 'live', now(), $3, $4, 0, jsonb_build_object('source', $5::text)) returning id
	`, graphstore.KindInteraction, graphstore.VisibilityAuthor, madeBy(t, "issue", child), brokerTestProject, graphstore.InteractionSourceAgentRun).Scan(&scopedInteraction); err != nil {
		t.Fatalf("reserve a going_runs interaction for alice: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ($1, $2, 'issue', $3, 'mentions')`,
		graphstore.KindInteraction, scopedInteraction, target); err != nil {
		t.Fatalf("link the going_runs interaction into %s: %v", target, err)
	}
	personToken := personalTokenOwnedBy(t, rig.database, brokerTestPerson, model.ScopePerson)
	unscopedToken := personalTokenOwnedBy(t, rig.database, brokerTestPerson)
	personActor, err := rig.served.personalTokenActor(ctx, personToken)
	if err != nil {
		t.Fatalf("resolve the person-scoped reader: %v", err)
	}
	unscopedActor, err := rig.served.personalTokenActor(ctx, unscopedToken)
	if err != nil {
		t.Fatalf("resolve the unscoped reader: %v", err)
	}
	if !personActor.SameCredential(unscopedActor) || !personActor.Credential.Holds(model.ScopePerson) || unscopedActor.Credential.Holds(model.ScopePerson) {
		t.Fatal("the scoped and unscoped readers must name the same credential and differ in person scope")
	}
	serviceToken := "Bearer " + issuer.mint(t, serviceTokenAudience)
	var serviceChild string
	for _, cited := range issues {
		serviceChild = createdIssue(t, "file the service's child of "+cited, serve(brokerRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": brokerTestProject, "title": "Service's private child of " + cited, "parent": cited, "force": true,
			"actor": map[string]any{"kind": "session", "id": brokerTestSession},
		}, serviceToken, ""))).Key
		rig.reserve(t, serviceChild)
	}
	readers := []struct {
		name       string
		credential any
		request    func(t *testing.T, path string) *http.Request
		dial       func(t *testing.T) *socketClient
	}{
		{"a", refs.VisibilityArg(model.BrowserActor(brokerTestPerson)),
			func(t *testing.T, path string) *http.Request {
				return withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), brokerTestPerson)
			},
			func(t *testing.T) *socketClient { return rig.dialBuild(t, "dev", asUser(brokerTestPerson)) }},
		{"bob", nil,
			func(t *testing.T, path string) *http.Request {
				return withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob")
			},
			func(t *testing.T) *socketClient { return rig.dialBuild(t, "dev", asUser("bob")) }},
		{"c", refs.VisibilityArg(sessionActor),
			func(t *testing.T, path string) *http.Request {
				return caller.presenting(t, http.MethodGet, path, sessionToken, nil)
			},
			func(t *testing.T) *socketClient {
				return rig.dial(t, caller.presenting(t, http.MethodGet, liveSocketPattern, sessionToken, nil).Header)
			}},
		{"c-prime", refs.VisibilityArg(session(t, secondSessionToken)),
			func(t *testing.T, path string) *http.Request {
				return caller.presenting(t, http.MethodGet, path, secondSessionToken, nil)
			},
			func(t *testing.T) *socketClient {
				return rig.dial(t, caller.presenting(t, http.MethodGet, liveSocketPattern, secondSessionToken, nil).Header)
			}},
		{"restricted", nil,
			func(t *testing.T, path string) *http.Request {
				return withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), restricted)
			},
			nil},
		{"service", refs.VisibilityArg(madeBy(t, "issue", serviceChild)),
			func(t *testing.T, path string) *http.Request {
				return brokerRequest(t, http.MethodGet, path, nil, serviceToken, "")
			},
			nil},
		{"person-scoped", refs.VisibilityArg(personActor),
			func(t *testing.T, path string) *http.Request {
				return brokerRequest(t, http.MethodGet, path, nil, "Bearer "+personToken, "")
			},
			func(t *testing.T) *socketClient { return rig.dial(t, withBearer(personToken)) }},
		{"without-person-scope", refs.VisibilityArg(unscopedActor),
			func(t *testing.T, path string) *http.Request {
				return brokerRequest(t, http.MethodGet, path, nil, "Bearer "+unscopedToken, "")
			},
			func(t *testing.T) *socketClient { return rig.dial(t, withBearer(unscopedToken)) }},
	}
	rig.settle(t)
	public, want := map[string]int{}, map[string]map[string]int{}
	for _, issue := range issues {
		public[issue] = refstest.BacklinkCount(t, pool, issue, nil)
		want[issue] = map[string]int{}
		for _, reader := range readers {
			want[issue][reader.name] = refstest.BacklinkCount(t, pool, issue, reader.credential)
		}
		if want[issue]["a"] <= public[issue] || want[issue]["bob"] != public[issue] {
			t.Fatalf("%s's Q(a) is %d and bob's Q %d against Q(NULL) = %d: want a's own part above it and bob at it", issue, want[issue]["a"], want[issue]["bob"], public[issue])
		}
		if want[issue]["service"] <= public[issue] {
			t.Fatalf("%s's Q for the service is %d against Q(NULL) = %d: want the service's own part above it", issue, want[issue]["service"], public[issue])
		}
	}
	author, _ := refstest.BacklinkReaderParts(t, pool, readers[2].credential)
	requireTheInteractionCounts := func(t *testing.T) {
		t.Helper()
		authored := author.Count(t, pool, target)
		if want[target]["c"] <= public[target]+authored || want[target]["c-prime"] != public[target]+authored {
			t.Fatalf("%s's Q(c) is %d and Q(c′) %d, against Q(NULL) = %d plus c's author part %d: want Q(c) above it and Q(c′) at it",
				target, want[target]["c"], want[target]["c-prime"], public[target], authored)
		}
		if scoped, unscoped := want[target]["person-scoped"], want[target]["without-person-scope"]; scoped != unscoped+1 || unscoped != public[target]+authored {
			t.Fatalf("%s's Q with person scope is %d and without it %d, want one going_runs link above the unscoped count %d", target, scoped, unscoped, public[target]+authored)
		}
	}
	requireQ := func(t *testing.T, what, reader, issue string, got int) {
		t.Helper()
		if wanted := want[issue][reader]; got != wanted {
			t.Errorf("%s as %s answers %d, want its Q, %d (Q(NULL) = %d): off by %+d", what, reader, got, wanted, public[issue], got-wanted)
		}
	}
	current, holds := rig.identity.Current()
	if !holds {
		t.Fatal("the process holds no count definition")
	}
	storedRead, named := storedCountTexts(t, current)
	sentBy, bound, partsRead := map[string][]string{}, map[string][]string{}, map[string]string{}
	requireTheStoredRead := func(t *testing.T, route, reader string, from int, issues ...string) {
		t.Helper()
		var read []string
		for _, statement := range sent.Statements()[from:] {
			if !storedCountsNamed.MatchString(statement.SQL) || statement.SQL == backlinkGenerationsSQL {
				continue
			}
			if strings.Count(statement.SQL, storedRead) != 1 || storedCountsNamed.MatchString(strings.Replace(statement.SQL, storedRead, "", 1)) {
				t.Errorf("%s as %s reads the stored counts by a statement that does not hold the stored read's text once and name them nowhere else:\n%s", route, reader, statement.SQL)
				continue
			}
			name, isNamed := named[statement.SQL]
			if !isNamed {
				t.Errorf("%s as %s sends the stored read in a statement that is none of the four of the issue's row, nor the read alone:\n%s", route, reader, statement.SQL)
				continue
			}
			sentBy[name] = append(sentBy[name], route+" as "+reader)
			parameters := make([]string, 6)
			for index := range parameters {
				parameters[index] = "null"
				if value, held := statement.Text(index); held {
					parameters[index] = strconv.Quote(value)
				}
			}
			issue, _ := statement.Text(0)
			read = append(read, issue)
			credential, _ := statement.Text(2)
			author, own := refstest.BacklinkReaderParts(t, pool, []byte(credential))
			var scope struct {
				Person bool `json:"person_scope"`
			}
			if credential != "" {
				if err := json.Unmarshal([]byte(credential), &scope); err != nil {
					t.Fatalf("%s as %s binds an invalid credential at $3: %v", route, reader, err)
				}
			}
			parts := author.Key + " and " + own.Key + " person_scope=" + strconv.FormatBool(scope.Person)
			parameters = slices.Delete(parameters, 2, 3)
			if bound[issue] == nil {
				bound[issue] = parameters
			}
			if !slices.Equal(parameters, bound[issue]) {
				t.Errorf("%s as %s binds %s's stored read at $1, $2, $4, $5 and $6 as\n%s\nwant what the first read of it bound:\n%s",
					route, reader, issue, strings.Join(parameters, "\n"), strings.Join(bound[issue], "\n"))
			}
			if first, isRead := partsRead[reader]; isRead && first != parts {
				t.Errorf("%s as %s binds at $3 a credential that names the parts %s, want those the reader's first read named, %s", route, reader, parts, first)
			}
			partsRead[reader] = parts
		}
		if want := slices.Sorted(slices.Values(issues)); !slices.Equal(slices.Sorted(slices.Values(read)), want) {
			t.Errorf("%s as %s sent the stored read of %q, want one of each of %q", route, reader, read, want)
		}
	}
	t.Run("sql-reader-person-scope", func(t *testing.T) {
		requireTheInteractionCounts(t)
		for _, reader := range []struct {
			name  string
			actor model.Actor
		}{
			{"person-scoped", personActor},
			{"without-person-scope", unscopedActor},
		} {
			for _, issue := range issues {
				from := len(sent.Statements())
				count, err := refs.ReadStoredBacklinkCount(ctx, pool, issue, current, reader.actor)
				if err != nil || !count.Stored {
					t.Fatalf("the SQL stored reader as %s answers %+v, %v", reader.name, count, err)
				}
				requireQ(t, "the SQL stored reader", reader.name, issue, count.Count)
				requireTheStoredRead(t, "sql-reader", reader.name, from, issue)
			}
		}
	})
	for _, form := range []struct {
		name string
		path func(issue string) string
	}{
		{"v1-no-form", func(issue string) string { return "/api/v1/issues/" + issue }},
		{"v1-stored-or-live", func(issue string) string { return withCountForm("/api/v1/issues/"+issue, "stored_or_live") }},
		{"v1-stored", func(issue string) string { return withCountForm("/api/v1/issues/"+issue, "stored") }},
		{"v2-count", func(issue string) string { return "/api/v2/issues/" + issue + "?include=referenced_by_count" }},
	} {
		t.Run(form.name, func(t *testing.T) {
			requireTheInteractionCounts(t)
			for _, issue := range issues {
				path := form.path(issue)
				for _, reader := range readers {
					from := len(sent.Statements())
					response := serve(reader.request(t, path))
					if response.Code != http.StatusOK {
						t.Fatalf("GET %s as %s: status=%d body=%s", path, reader.name, response.Code, cutBody(response.Body.String()))
					}
					count := decodeBody[struct {
						ReferencedByCount *int `json:"referenced_by_count"`
					}](t, response).ReferencedByCount
					if count == nil {
						t.Fatalf("GET %s as %s answers a null referenced_by_count, want its stored count", path, reader.name)
					}
					requireQ(t, "GET "+path, reader.name, issue, *count)
					requireTheStoredRead(t, form.name, reader.name, from, issue)
				}
			}
		})
	}
	t.Run("first-frame", func(t *testing.T) {
		requireTheInteractionCounts(t)
		for _, reader := range readers {
			if reader.dial == nil {
				continue
			}
			from := len(sent.Statements())
			client := reader.dial(t)
			for _, issue := range issues {
				client.send(t, backlinkSubscribe(t, issue, issue))
			}
			for range issues {
				members := client.backlinkMembers(t, reader.name+"'s first frames")
				var issue string
				var count *int
				if err := json.Unmarshal(members["sub"], &issue); err != nil {
					t.Fatalf("%s's first frame names the subscription %s: %v", reader.name, members["sub"], err)
				}
				if err := json.Unmarshal(members["count"], &count); err != nil || count == nil {
					t.Fatalf("%s's first frame of %s carries the count %s (%v), want its stored count", reader.name, issue, members["count"], err)
				}
				requireQ(t, "the first frame of "+issue, reader.name, issue, *count)
			}
			requireTheStoredRead(t, "first-frame", reader.name, from, issues...)
		}
	})
	t.Run("one-read-of-the-count", func(t *testing.T) {
		if blind := sent.Blind(); len(blind) > 0 {
			t.Fatalf("the recorder could not read what the server sent, so a read of the count may be unread: %v", blind)
		}
		var record strings.Builder
		for _, name := range slices.Sorted(maps.Values(named)) {
			if len(sentBy[name]) == 0 {
				t.Errorf("no read sent %s", name)
			}
			record.WriteString("\n" + name + ": " + strings.Join(sentBy[name], ", "))
		}
		readerOf := map[string]string{}
		for _, reader := range readers {
			parts, isRead := partsRead[reader.name]
			if other, taken := readerOf[parts]; !isRead || taken {
				t.Errorf("%s's reads name the parts %q at $3, want parts no other reader names, and %q names them", reader.name, parts, other)
			}
			readerOf[parts] = reader.name
		}
		t.Logf("the statements that carried the stored read, and the reads that sent each:%s", record.String())
	})
}

func backlinkState(t *testing.T, world *driveWorld) string {
	t.Helper()
	var state string
	if err := world.raw.Pool.QueryRow(context.Background(), `
		select jsonb_build_object(
		  'definitions', (select coalesce(jsonb_agg(to_jsonb(d) order by d.id), '[]') from issue_backlink_count_definitions d),
		  'counts', (select coalesce(jsonb_agg(to_jsonb(c) order by c.issue_key, c.definition_id, c.part), '[]') from issue_backlink_counts c),
		  'marks', (select count(*) from issue_backlink_marks),
		  'queued', (select count(*) from issue_backlink_mark_queue),
		  'issue_marks', (select count(*) from issue_backlink_issue_marks),
		  'claims', (select count(*) from issue_backlink_count_claims))::text`).Scan(&state); err != nil {
		t.Fatalf("read the count's state: %v", err)
	}
	return state
}

var storedReadStatement = statementOf(`\bpublic\.issue_backlink_counts\b`)

var storedCountsNamed = statementOf(`\bissue_backlink_counts\b`)

// Each form of the count, the read with no form among them, uses the drive rig (newDriveRig), whose
// tracer records every statement the whole pool runs, whatever its context:
// over a drive project issue that a comment cites, counted by the worker, each form is read by an
// ordinary credential (the drive's writer token), by a read-only one (its read-only token) and at
// a cut (as_of, by the writer token), each in a window of its own that holds every statement the
// read and its background work ran. Each window holds no write a read may not make
// (requireReadsWrites), no write of the count's tables, so no registration and no fill, and the
// stored read where the read is neither at a cut nor in the form none, and none where it is; and
// the store's whole state of the count after every read is what it was before them.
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
	if stored, err := refs.ReadStoredBacklinkCount(context.Background(), world.raw.Pool, target, refs.BacklinkDefinition{ID: world.backlinkWorker.Definition}, model.Actor{}); err != nil || !stored.Stored {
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
			for _, form := range []struct{ name, value string }{{"no-form", ""}, {"stored", "stored"}, {"stored-or-live", "stored_or_live"}, {"none", "none"}} {
				t.Run(form.name, func(t *testing.T) {
					target := "/api/v1/issues/" + target
					if form.value != "" {
						target = withCountForm(target, form.value)
					}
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
					want := !credential.cut && form.value != "none"
					if read := holdsStatement(statements, storedReadStatement); read != want {
						t.Errorf("%s: the window holds the stored read %s, want %s:\n%s", what, strconv.FormatBool(read), strconv.FormatBool(want), statementList(statements))
					}
					if after := backlinkState(t, world); after != before {
						t.Errorf("%s changed the count's state from\n%s\nto\n%s", what, before, after)
					}
				})
			}
		})
	}
}

// TestTheStoredReadKeepsAPrivateParentHidden reads a visible child of a private parent, once its
// stored count is settled, in each form that reads the stored count (no form, stored,
// stored_or_live and /api/v2's include=referenced_by_count), as the private project's owner and
// through a token scoped to the child's project, a session she owns. The child is cited by a
// comment of the child's project and mentioned by an interaction of the private project reserved
// for the owner's own credential, which an interaction compares whole, so the owner's live count
// is one more than the scoped token's. Each answer must equal, count included, the live read of a
// process over the same store that holds no definition: main's visible issue row for that reader
// and the base statement's count for that reader. The owner sees the parent; the scoped reader
// sees neither the parent nor the priority source.
func TestTheStoredReadKeepsAPrivateParentHidden(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	raw := storetest.Open(t)
	identity := refs.NewBacklinkIdentity(raw.Pool, "backlink-private-parent", slog.New(slog.DiscardHandler))
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the count definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process registered no count definition over a database its own build migrated")
	}
	rig := newPrivateProjectRig(t, testServerOptions{store: raw, backlinkCounts: identity})
	live := newBrokerTokenRigOn(t, testServerOptions{store: raw})
	scoped := liveNamedToken(rig.caller.jkt)
	scoped.Projects = []string{brokerTestProject}
	live.broker.Says(scopedToken, scoped)
	parent := rig.issue(t, privateTestProject, "Private parent with priority", map[string]any{"priority": 1})
	child := rig.issue(t, brokerTestProject, "Visible child of the private parent", map[string]any{"parent": parent})
	host := rig.issue(t, brokerTestProject, "Discussion host", nil)
	createThreadComment(t, rig.handler, host, map[string]any{"body": "Waits on dispatch://" + child + "."}, brokerTestPerson)
	rig.makePrivate(t)
	if _, err := raw.Pool.Exec(ctx, `
		with interaction as (
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, project_key, source_event)
			select $1, gen_random_uuid()::text, $1, $2, 'live', now(), made_by, $3, 0
			from graph_nodes where kind = 'issue' and id = $4
			returning id
		)
		insert into refs (from_kind, from_id, to_kind, to_id, kind)
		select $1, id, 'issue', $5, 'mentions' from interaction
	`, graphstore.KindInteraction, graphstore.VisibilityAuthor, privateTestProject, parent, child); err != nil {
		t.Fatalf("mention %s by an interaction reserved for the owner's credential: %v", child, err)
	}
	worker := &refs.BacklinkWorker{Pool: raw.Pool, Definition: definition.ID, Process: "backlink-private-parent", Logger: slog.New(slog.DiscardHandler)}
	refstest.SettleBacklinks(t, raw.Pool, func(ctx context.Context) error {
		_, err := worker.Pass(ctx)
		return err
	}, definition.ID)

	type row struct {
		Parent       *string `json:"parent"`
		PriorityFrom *string `json:"priority_from"`
	}
	v1, v2 := "/api/v1/issues/"+child, "/api/v2/issues/"+child+"?include=referenced_by_count"
	liveCount := func(t *testing.T, what string, base *httptest.ResponseRecorder) int {
		t.Helper()
		requireTaken(t, "the live "+what, base, http.StatusOK)
		count, isNumber := decodeAnswerObject(t, base)["referenced_by_count"].(json.Number)
		q, err := strconv.Atoi(string(count))
		if !isNumber || err != nil {
			t.Fatalf("the live %s answers no count: %s", what, base.Body)
		}
		return q
	}
	owner := liveCount(t, "GET "+v1+" as the owner", live.asPerson(t, http.MethodGet, v1, nil))
	outside := liveCount(t, "GET "+v1+" through the scoped token", live.serve(rig.caller.presenting(t, http.MethodGet, v1, scopedToken, nil)))
	if owner != outside+1 {
		t.Fatalf("the live count of %s is %d for the owner and %d for the scoped token, want the owner's one more: the interaction reserved for her credential",
			child, owner, outside)
	}
	for _, read := range []struct{ target, base string }{
		{v1, v1},
		{v1 + "?referenced_by_count=stored", v1},
		{v1 + "?referenced_by_count=stored_or_live", v1},
		{v2, v2},
	} {
		for _, authorized := range []bool{true, false} {
			what := "GET " + read.target + " (authorized=" + strconv.FormatBool(authorized) + ")"
			var answered, base *httptest.ResponseRecorder
			if authorized {
				answered, base = rig.asPerson(t, http.MethodGet, read.target, nil), live.asPerson(t, http.MethodGet, read.base, nil)
			} else {
				answered = rig.send(t, scopedToken, http.MethodGet, read.target, nil)
				base = live.serve(rig.caller.presenting(t, http.MethodGet, read.base, scopedToken, nil))
			}
			requireTaken(t, what, answered, http.StatusOK)
			q := liveCount(t, what, base)
			requireAnswerButCount(t, what, answered, base, "the live read of a process that holds no definition", &q)
			got := decodeBody[row](t, answered)
			shown := got.Parent != nil && *got.Parent == parent && got.PriorityFrom != nil && *got.PriorityFrom == parent
			if authorized && !shown {
				t.Errorf("%s: the owner's read lost the parent or the priority source: %s", what, answered.Body)
			}
			if !authorized && (got.Parent != nil || got.PriorityFrom != nil) {
				t.Errorf("%s: the scoped read disclosed the private parent or priority source: %s", what, answered.Body)
			}
		}
	}
}
