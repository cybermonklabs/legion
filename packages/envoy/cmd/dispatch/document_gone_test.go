//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type goneRequests interface {
	call(t *testing.T, method, path, body string, status int) []byte
	send(t *testing.T, method, path, body string, header http.Header) httpAnswer
}

type goneHandler struct{ http.Handler }

const goneOrigin = "http://dispatch.test"

func (h goneHandler) send(t *testing.T, method, path, body string, header http.Header) httpAnswer {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, goneOrigin+path, strings.NewReader(body))
	if header != nil {
		req.Header = header.Clone()
	}
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, req)
	return httpAnswer{status: response.Code, header: response.Header(), body: response.Body.Bytes()}
}

func (h goneHandler) call(t *testing.T, method, path, body string, status int) []byte {
	t.Helper()
	answer := h.send(t, method, path, body, asUser(dispatchTestLogin))
	if answer.status != status {
		t.Fatalf("%s %s: answered %s, want status %d", method, path, answer, status)
	}
	return answer.body
}

func goneRoutes(t *testing.T, database *store.Store) (goneHandler, func()) {
	t.Helper()
	boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{
		"DATABASE_URL":               database.Pool.Config().ConnString(),
		"DISPATCH_AGENT_TOKEN":       dispatchTestAgentToken,
		"DISPATCH_NATS_DISABLED":     "1",
		"DISPATCH_SIGNING_KEY":       previousBuildSigningKey,
		"DISPATCH_TEST_HOOKS":        "1",
		"DISPATCH_TEST_SETTLE_DELAY": oneAnswerSettleDelay.String(),
	})))
	if err != nil {
		t.Fatalf("resolve the candidate's settings: %v", err)
	}
	people, signingKey, err := openPeople(boot, t.TempDir(), database.Pool, nil)
	if err != nil {
		t.Fatalf("open the candidate's people store: %v", err)
	}
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	cache := identity.NewCache(clock.Real())
	requestIdentity := requestIdentityFor(boot, signingKey, people, sessions, nil, cache)
	broker := events.NewBroker()
	documents, _ := newDocumentService(boot, goneOrigin, docs.Deps{
		Store: database, Events: broker, Identity: requestIdentity, BuildCommit: headBuildStamp,
	})
	ctx, cancel := context.WithCancel(t.Context())
	var waitRoutes func()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := documents.Shutdown(testwait.Context(t)); err != nil {
			t.Errorf("shut down the candidate's document service: %v", err)
		}
		if waitRoutes != nil {
			testwait.Returns(t, "the candidate's route work to finish", waitRoutes)
		}
	})
	t.Cleanup(stop)
	app, err := routes.BuildAppContext(appContextOptions(boot, routes.AppContextOptions{
		Lifetime: ctx, Store: database, BuildCommit: headBuildStamp, ServerURL: goneOrigin,
		Docs: documents, Events: broker, Identity: requestIdentity, IdentityCache: cache,
		People: people, SigningKey: signingKey, Sessions: sessions,
	}))
	if err != nil {
		t.Fatalf("build the candidate's routes: %v", err)
	}
	router, background := routes.New(app)
	waitRoutes = background.Wait
	handler := goneHandler{dispatchHandler(router, metrics.New(), database, nil, clock.Deadline{},
		natsHealth{}, nil, nil, headBuildStamp, nil, issuers{}, nil)}
	if answer := handler.send(t, http.MethodGet, "/healthz", "", nil); answer.status != http.StatusOK {
		t.Fatalf("the candidate is not healthy: %s", answer)
	}
	return handler, stop
}

func createGoneBareIssue(t *testing.T, candidate goneRequests) string {
	t.Helper()
	created := candidate.call(t, http.MethodPost, "/api/v1/issues",
		`{"project":"GONE","title":"No decisions document","spec":"# Plan\n\nNothing is decided here.\n","force":true}`, http.StatusCreated)
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" || issue.PrimaryArtifactID == "" {
		t.Fatalf("create the issue with no decisions document: %v: %s", err, created)
	}
	return issue.Key
}

type goneDecisions struct {
	Entries []struct {
		Node struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"node"`
		Kind        string  `json:"kind"`
		Text        string  `json:"text"`
		TextSHA256  string  `json:"text_sha256"`
		KeptBy      *string `json:"kept_by"`
		KeptTextSum *string `json:"kept_text_sum"`
		Document    *struct {
			ArtifactID string `json:"artifact_id"`
			BlockID    string `json:"block_id"`
		} `json:"document"`
	} `json:"entries"`
	Document  *string `json:"document"`
	Decisions []struct {
		Ref           string `json:"ref"`
		Kind          string `json:"kind"`
		Text          string `json:"text"`
		WaitingReview bool   `json:"waiting_review"`
		Kept          *struct {
			KeptBy string `json:"kept_by"`
		} `json:"kept"`
		Links []struct {
			To struct {
				ID string `json:"id"`
			} `json:"to"`
		} `json:"links"`
	} `json:"decisions"`
}

func readGoneDecisions(t *testing.T, p goneRequests, issue string) goneDecisions {
	t.Helper()
	var read goneDecisions
	if err := json.Unmarshal(p.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/decisions", "", http.StatusOK), &read); err != nil {
		t.Fatalf("decode the Decisions read of %s: %v", issue, err)
	}
	return read
}

func issueDecisionsArtifactID(t *testing.T, p goneRequests, issue string) string {
	t.Helper()
	var read struct {
		DecisionsArtifactID string `json:"decisions_artifact_id"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodGet, "/api/v1/issues/"+issue, "", http.StatusOK), &read); err != nil {
		t.Fatalf("decode the issue read of %s: %v", issue, err)
	}
	return read.DecisionsArtifactID
}

func listedSteps(t *testing.T, p goneRequests) map[string][]string {
	t.Helper()
	var projects []struct {
		Key        string   `json:"key"`
		GatedSteps []string `json:"gated_steps"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK), &projects); err != nil {
		t.Fatalf("decode the project list: %v", err)
	}
	steps := map[string][]string{}
	for _, project := range projects {
		steps[project.Key] = project.GatedSteps
	}
	return steps
}

func storedSteps(t *testing.T, ctx context.Context, database *pgx.Conn, project string) []string {
	t.Helper()
	var steps []string
	if err := database.QueryRow(ctx, `select gated_steps from projects where key = $1`, project).Scan(&steps); err != nil {
		t.Fatalf("read the stored steps of %s: %v", project, err)
	}
	return steps
}

func healthzMembers(t *testing.T, p goneRequests) map[string]any {
	t.Helper()
	answer := p.send(t, http.MethodGet, "/healthz", "", nil)
	var members map[string]any
	if err := json.Unmarshal(answer.body, &members); err != nil {
		t.Fatalf("decode /healthz %s: %v", answer, err)
	}
	return members
}

func headingSection(t *testing.T, p goneRequests, document, heading, last string) (string, string) {
	t.Helper()
	var read struct {
		Markdown string `json:"markdown"`
	}
	path := "/api/v1/artifacts/" + document + "/text"
	answer := p.send(t, http.MethodGet, path, "", asReaderOfAsks(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("GET %s: status %d, want %d: %s", path, answer.status, http.StatusOK, answer.body)
	}
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode the text of %s: %v", document, err)
	}
	var blocks []struct {
		ID   string `json:"id"`
		From int    `json:"from"`
		To   int    `json:"to"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodGet, "/api/v1/artifacts/"+document+"/blocks", "", http.StatusOK), &blocks); err != nil {
		t.Fatalf("decode the blocks of %s: %v", document, err)
	}
	headingID, start, end := "", -1, -1
	for _, block := range blocks {
		switch read.Markdown[block.From:block.To] {
		case heading:
			headingID, start = block.ID, block.From
		case last:
			end = block.To
		}
	}
	if headingID == "" || start < 0 || end < start {
		t.Fatalf("the document %s holds no block %q followed by %q:\n%s", document, heading, last, read.Markdown)
	}
	return headingID, read.Markdown[start:end]
}

func keepAnswer(t *testing.T, p goneRequests, document, block, sum string) httpAnswer {
	t.Helper()
	body, err := json.Marshal(map[string]string{"text_sha256": sum})
	if err != nil {
		t.Fatal(err)
	}
	return p.send(t, http.MethodPost, "/api/v1/artifacts/"+document+"/blocks/"+block+"/keep", string(body), asUser(dispatchTestLogin))
}

// If this test fails because it is brittle, delete it.
func TestNoReadReachesTheDecisionsDocument(t *testing.T) {
	ctx := context.Background()
	databaseURL := storetest.Empty(t)
	base := baseRelease(t)
	head := cmdtest.BuildStamped(t, "envoy-dispatch", headBuildStamp, serverTag)
	database, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the run's database: %v", err)
	}
	defer database.Close(ctx)

	previous := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: base, SigningKey: previousBuildSigningKey, SettleDelay: oneAnswerSettleDelay})
	previous.waitHealthy(t)
	baseCommit := announcedBaseCommit(t, ctx, database)
	for _, project := range []string{"GONE", "GSA", "GSB"} {
		previous.call(t, http.MethodPost, "/api/v1/projects", `{"key":"`+project+`","name":"`+project+` project"}`, http.StatusCreated)
	}
	issue, _ := createCensusIssue(t, previous, "GONE", "A decisions document", "# Plan\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
	const (
		linkedHeading = "## The store holds the corpus"
		otherHeading  = "## The census runs first"
		otherBody     = "The census reads the corpus before any view of it."
	)
	linkedBody := "We chose Postgres. This shapes dispatch://" + issue + "/spec#b-r1."
	decisions := agentUpload(t, previous, issue, "decisions.md", "# Decisions\n\n"+linkedHeading+"\n\n"+linkedBody+"\n\n"+otherHeading+"\n\n"+otherBody+"\n")
	settledDocument(t, ctx, previous, database, decisions)
	previous.call(t, http.MethodPut, "/api/v1/projects/GSA/gated-steps", `{"steps":["decisions","criteria","spec"]}`, http.StatusOK)
	previous.call(t, http.MethodPut, "/api/v1/projects/GSB/gated-steps", `{"steps":["decisions"]}`, http.StatusOK)
	t.Logf("the base release %s wrote %s's decisions.md %s and the two projects' steps", baseCommit, issue, decisions)
	stopProcess(t, previous)
	waitNoLiveProcess(t, ctx, database)

	if _, err := database.Exec(ctx, `update artifacts set role = null where id = $1::uuid`, decisions); err != nil {
		t.Fatalf("clear the decisions document's role: %v", err)
	}
	migrated, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the run's database: %v", err)
	}
	t.Cleanup(migrated.Pool.Close)
	if err := migrated.Migrate(ctx); err != nil {
		t.Fatalf("apply this build's migrations: %v", err)
	}
	var role *string
	if err := database.QueryRow(ctx, `select role from artifacts where id = $1::uuid`, decisions).Scan(&role); err != nil || role != nil {
		t.Fatalf("after this branch's migrations the decisions document's role reads %v (%v), want null: no migration rewrites a row", role, err)
	}
	var found []string
	rows, err := database.Query(ctx, `select id::text from decisions_documents() where issue_key = $1`, issue)
	if err != nil {
		t.Fatalf("read decisions_documents(): %v", err)
	}
	found, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(found, []string{decisions}) {
		t.Fatalf("decisions_documents() answers %v (%v) for %s, want the roleless document %s by its slug", found, err, issue, decisions)
	}
	if a, b := storedSteps(t, ctx, database, "GSA"), storedSteps(t, ctx, database, "GSB"); !slices.Equal(a, []string{"decisions", "criteria", "spec"}) || !slices.Equal(b, []string{"decisions"}) {
		t.Fatalf("after this branch's migrations the stored steps read %v and %v, want them as the base release published them", a, b)
	}

	installedNumbersOf(t, ctx, migrated.Pool)
	standing, closeStanding := goneRoutes(t, migrated)
	const stepMember = "decisions_step_owed"
	if member, present := healthzMembers(t, standing)[stepMember]; present {
		t.Fatalf("/healthz answers %s %v, want no such member: this build has no decisions step", stepMember, member)
	}
	before := readGoneDecisions(t, standing, issue)
	if len(before.Entries) != 0 || len(before.Decisions) != 0 {
		t.Fatalf("the Decisions read answers %d entries and %d decisions, want none: no section of the document reaches a caller", len(before.Entries), len(before.Decisions))
	}
	documentRef := "dispatch://" + issue + "/artifact/decisions-md"
	if before.Document == nil || *before.Document != documentRef {
		t.Fatalf("the old document member reads %v, want %s while the document stands", before.Document, documentRef)
	}
	if id := issueDecisionsArtifactID(t, standing, issue); id != decisions {
		t.Fatalf("the issue read names decisions_artifact_id %q, want %s while the document stands", id, decisions)
	}

	linkedHeadingID, linkedSection := headingSection(t, standing, decisions, linkedHeading, linkedBody)
	if kept := keepAnswer(t, standing, decisions, linkedHeadingID, decisionread.TextSum(linkedSection)); kept.status != http.StatusNotFound || kept.code() != "TARGET_NOT_FOUND" {
		t.Fatalf("a Keep of the heading %q answered %s, want 404 TARGET_NOT_FOUND: a heading is no decision node", linkedHeading, kept)
	}
	var keeps int
	if err := database.QueryRow(ctx, `select count(*) from decision_keeps where artifact_id = $1::uuid`, decisions).Scan(&keeps); err != nil || keeps != 0 {
		t.Fatalf("the refused heading Keep left %d decision_keeps rows (%v), want none", keeps, err)
	}

	const server = "https://dispatch.test"
	for _, form := range []string{"dispatch://CORE-1/decisions", server + "/issues/CORE-1/decisions"} {
		refs := text.Extract(form, text.NewOrigins(server))
		if len(refs) != 1 || refs[0].Kind != "issue" || refs[0].IssueKey != "CORE-1" || refs[0].ID != "CORE-1" {
			t.Fatalf("%s reads as %#v, want the issue CORE-1 (Ref{Kind:\"issue\"})", form, refs)
		}
	}
	var hrefs []struct {
		Href string `json:"href"`
		Ref  string `json:"ref"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "dispatch", "text", "testdata", "dispatch-href-references.json"))
	if err != nil || json.Unmarshal(raw, &hrefs) != nil {
		t.Fatalf("read the shared href table: %v", err)
	}
	if !slices.ContainsFunc(hrefs, func(row struct {
		Href string `json:"href"`
		Ref  string `json:"ref"`
	}) bool {
		return row.Href == "/issues/CORE-1/decisions" && row.Ref == "dispatch://CORE-1/decisions"
	}) {
		t.Fatalf("the shared href table holds no row naming /issues/CORE-1/decisions as dispatch://CORE-1/decisions: %s", raw)
	}

	for _, write := range []struct {
		published string
		stored    []string
	}{
		{`["decisions","criteria","spec"]`, []string{"criteria", "spec"}},
		{`["decisions"]`, []string{"spec"}},
	} {
		standing.call(t, http.MethodPut, "/api/v1/projects/GONE/gated-steps", `{"steps":`+write.published+`}`, http.StatusOK)
		if got := storedSteps(t, ctx, database, "GONE"); !slices.Equal(got, write.stored) {
			t.Fatalf("publishing %s stored %v, want %v", write.published, got, write.stored)
		}
	}
	listed := listedSteps(t, standing)
	if !slices.Equal(listed["GSA"], []string{"criteria", "spec"}) || !slices.Equal(listed["GSB"], []string{"spec"}) {
		t.Fatalf("this build reads the stored steps as %v and %v, want [criteria spec] and [spec]", listed["GSA"], listed["GSB"])
	}
	closeStanding()

	if _, err := graphcensus.Backfill(ctx, migrated, io.Discard); err != nil {
		t.Fatalf("backfill the graph store over the base release's rows: %v", err)
	}
	retirement, err := migrated.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	if _, err := docs.RetireDocument(ctx, retirement, decisions, model.Actor{Kind: "user", ID: dispatchTestLogin}, "The test retires it."); err != nil {
		_ = retirement.Rollback(ctx)
		t.Fatalf("retire the decisions document: %v", err)
	}
	if err := retirement.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}

	current, _ := goneRoutes(t, migrated)
	var retired bool
	if err := database.QueryRow(ctx, `select a.role, exists (select 1 from artifact_retirements r where r.artifact_id = a.id) from artifacts a where a.id = $1::uuid`, decisions).Scan(&role, &retired); err != nil || role != nil || !retired {
		t.Fatalf("after the retirement the document reads role %v and retired %t (%v), want no role and retired", role, retired, err)
	}
	var refKey string
	if err := database.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, decisions).Scan(&refKey); err != nil {
		t.Fatalf("read the document's ref_key: %v", err)
	}
	if node, stands, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database, graphstore.KindArtifact, refKey); err != nil || !stands || node.State != graphstore.StateGone {
		t.Fatalf("after the retirement the document's node is held %t in state %q (%v), want gone", stands, node.State, err)
	}
	var listing []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(current.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/artifacts", "", http.StatusOK), &listing); err != nil {
		t.Fatalf("decode the document list: %v", err)
	}
	for _, document := range listing {
		if document.ID == decisions {
			t.Fatalf("after the retirement the issue's document list still holds the decisions document %s", decisions)
		}
	}
	var versions int
	if err := database.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1::uuid`, decisions).Scan(&versions); err != nil || versions == 0 {
		t.Fatalf("the retired document holds %d versions (%v)", versions, err)
	}
	for number := 1; number <= versions; number++ {
		current.call(t, http.MethodGet, "/api/v1/artifacts/"+decisions+"/versions/"+strconv.Itoa(number), "", http.StatusOK)
	}
	if retiredKeep := keepAnswer(t, current, decisions, linkedHeadingID, decisionread.TextSum(linkedSection)); retiredKeep.status != http.StatusNotFound || retiredKeep.code() != "TARGET_NOT_FOUND" {
		t.Fatalf("a Keep on a heading of the retired document answered %s, want 404 TARGET_NOT_FOUND", retiredKeep)
	}

	bare := createGoneBareIssue(t, current)
	for _, target := range []string{issue, bare} {
		for _, name := range []string{"decisions.md", "decisions-md"} {
			body, _ := json.Marshal(map[string]string{"name": name, "content": "# Decisions\n\nOne.\n"})
			refused := current.send(t, http.MethodPost, "/api/v1/issues/"+target+"/artifacts", string(body), asUser(dispatchTestLogin))
			if refused.status != http.StatusConflict || refused.code() != "DECISIONS_ARE_NODES" ||
				!strings.Contains(string(refused.body), "`decision` block") || !strings.Contains(string(refused.body), "spec") {
				t.Fatalf("a new document named %s on %s answered %s, want 409 DECISIONS_ARE_NODES saying to write a `decision` block in the spec", name, target, refused)
			}
		}
	}
	current.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", `{"name":"notes.md","content":"# Notes\n\nOne.\n"}`, http.StatusCreated)

	compat := readGoneDecisions(t, current, issue)
	if len(compat.Entries) != 0 || len(compat.Decisions) != 0 {
		t.Errorf("after the retirement the Decisions read answers %d entries and %d decisions, want none", len(compat.Entries), len(compat.Decisions))
	}
	if compat.Document != nil {
		t.Errorf("after the retirement the old document member reads %q, want null", *compat.Document)
	}
	if id := issueDecisionsArtifactID(t, current, issue); id != "" {
		t.Errorf("after the retirement the issue read names decisions_artifact_id %q, want \"\"", id)
	}

	tx, err := database.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, write := range []struct{ what, statement string }{
		{"artifacts_role_check", `update artifacts set role = 'decisions' where id = '` + decisions + `'::uuid`},
		{"the check on projects.gated_steps", `update projects set gated_steps = '{decisions}' where key = 'GSA'`},
		{"the check on design_gates.step", `insert into design_gates (issue, step, artifact_id) values ('` + issue + `', 'decisions', '` + decisions + `')`},
	} {
		if _, err := tx.Exec(ctx, "savepoint probe"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, write.statement); err != nil {
			t.Errorf("%s refuses decisions (%v), want it still admitted for one release", write.what, err)
		}
		if _, err := tx.Exec(ctx, "rollback to savepoint probe"); err != nil {
			t.Fatal(err)
		}
	}
	_ = tx.Rollback(ctx)
	var stored int
	if err := database.QueryRow(ctx, `
		select (select count(*) from artifacts where role = 'decisions')
		     + (select count(*) from projects where 'decisions' = any(gated_steps) and key not in ('GSA', 'GSB'))
		     + (select count(*) from design_gates where step = 'decisions')
	`).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("%d rows hold decisions after this head's routes ran (%v), want none: no route stores it", stored, err)
	}
}

func waitNoLiveProcess(t *testing.T, ctx context.Context, database *pgx.Conn) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		var live int
		if err := database.QueryRow(ctx, `select count(*) from server_processes where heartbeat_at > now() - interval '15 seconds'`).Scan(&live); err != nil {
			t.Fatalf("read the live processes: %v", err)
		}
		if live == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d processes still read live", live)
		}
	}
}
