//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const restoreSession = "ses_restore_approvals_agent"

const (
	copyBlock    = "q-c-shelf"
	copyQuestion = "Which shelf keeps the census?"
)

func restoreAsk(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n\n- First: The first way.\n- Second: The second way.\n:::\n"
}

func asAgentSession(t *testing.T, p *dispatchProcess, method, path string, body map[string]any, status int) httpAnswer {
	t.Helper()
	body["actor"] = map[string]string{"kind": "session", "id": restoreSession}
	answer := p.send(t, method, path, encodeJSON(t, body), agentBearer())
	if answer.status != status {
		t.Fatalf("the agent's %s %s: %s, want %d", method, path, answer, status)
	}
	return answer
}

func agentEdits(t *testing.T, p *dispatchProcess, document string, ops ...map[string]string) {
	t.Helper()
	asAgentSession(t, p, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", map[string]any{"ops": ops}, http.StatusOK)
}

func agentUpload(t *testing.T, p *dispatchProcess, issue, name, content string) string {
	t.Helper()
	answer := asAgentSession(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": name, "content": content}, http.StatusCreated)
	return uploadedID(t, answer)
}

func askOfBlock(t *testing.T, ctx context.Context, database *pgx.Conn, document, block string) string {
	t.Helper()
	var id string
	testwait.Until(t, fmt.Sprintf("an open ask to name block %s of %s", block, document), func() (error, bool) {
		err := database.QueryRow(ctx, `select id::text from asks where block_artifact_id = $1::uuid and block_id = $2 and state = 'open'`, document, block).Scan(&id)
		return err, err == nil
	})
	return id
}

type documentState struct {
	versions, latest, reviews int
	approval, asks            string
}

func readDocumentState(t *testing.T, ctx context.Context, database *pgx.Conn, document string, asks ...string) documentState {
	t.Helper()
	var state documentState
	if err := database.QueryRow(ctx, `
		select (select count(*) from artifact_versions where artifact_id = $1::uuid),
		       (select coalesce(max(number), 0) from artifact_versions where artifact_id = $1::uuid),
		       (select count(*) from artifact_reviews where artifact_id = $1::uuid),
		       coalesce((select artifact_reviews.id::text || ' ' || artifact_reviews.state || ' of version ' || artifact_reviews.version
		                 from artifact_reviews where artifact_id = $1::uuid order by `+docs.ReviewOrder+` limit 1), 'no review'),
		       coalesce((select string_agg(k.id || '@' || k.block_artifact_id || '#' || k.block_id ||
		                   '/tuples=' || (select count(*) from graph_tuples t where t.from_kind = 'ask' and t.from_id = k.id::text), ',' order by k.id)
		                 from asks k where k.id::text = any($2::text[])), '')
	`, document, asks).Scan(&state.versions, &state.latest, &state.reviews, &state.approval, &state.asks); err != nil {
		t.Fatalf("read the state of %s: %v", document, err)
	}
	return state
}

func requireApprovedNow(t *testing.T, p *dispatchProcess, document, what string) {
	t.Helper()
	if approval := approvalOf(t, p, document); !approval.approvedLatest() {
		t.Fatalf("%s: GET /api/v1/artifacts/%s answers %+v, want the current version approved", what, document, approval)
	}
}

func restoreLine(t *testing.T, out, issue string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "restore-answered-asks: issue="+issue+" ") {
			return line
		}
	}
	t.Fatalf("the restore printed no line for %s:\n%s", issue, out)
	return ""
}

func (run *namedBuildRun) runRestore(t *testing.T, databaseURL string, dry bool) string {
	t.Helper()
	code, out := run.runRestoreExit(t, databaseURL, dry)
	if code != 0 {
		t.Fatalf("restore-answered-asks (dry run %t) exited %d:\n%s", dry, code, out)
	}
	return out
}

func (run *namedBuildRun) runRestoreExit(t *testing.T, databaseURL string, dry bool) (int, string) {
	t.Helper()
	args := []string{"--project", "RST"}
	if dry {
		args = append(args, "--dry-run")
	}
	head := run.build(t, headBuild)
	head.requireRecordedBinary(t)
	code, out := runDispatchCommand(t, head.Binary, databaseURL, append([]string{"restore-answered-asks"}, args...)...)
	t.Logf("restore-answered-asks %v exited %d and printed:\n%s", args, code, out)
	return code, out
}

func (run *namedBuildRun) restoreProducerAnnouncement(t *testing.T, ctx context.Context, database *pgx.Conn) string {
	t.Helper()
	producer := run.build(t, restoreProducerBuild)
	if !testwait.HeldBeforeGiveUp(t, func() bool {
		if err := database.QueryRow(ctx, `select coalesce((select row_to_json(a)::text from server_build_announcements a order by seq desc limit 1), '')`).Scan(&producer.AnnouncementRead); err != nil {
			couldNotRun(t, fmt.Sprintf("read the legacy producer's announcement: %v", err))
		}
		return producer.AnnouncementRead != ""
	}) {
		couldNotRun(t, "the legacy producer announced no build before the test's deadline")
	}
	var announced struct {
		Commit string `json:"commit"`
	}
	if err := json.Unmarshal([]byte(producer.AnnouncementRead), &announced); err != nil {
		couldNotRun(t, fmt.Sprintf("decode the legacy producer's announcement: %v: %s", err, producer.AnnouncementRead))
	}
	producer.AnnouncementCommit = &announced.Commit
	if announced.Commit != producer.Commit {
		couldNotRun(t, fmt.Sprintf("%s's legacy producer announced %q, want %s", restoreProducerBuild.variable, announced.Commit, producer.Commit))
	}
	return announced.Commit
}

type databaseWrites struct {
	migrations, unmarkedAsks, events, tuples int
}

func readDatabaseWrites(t *testing.T, ctx context.Context, database *pgx.Conn) databaseWrites {
	t.Helper()
	var writes databaseWrites
	var tuples bool
	if err := database.QueryRow(ctx, `
		select (select count(*) from schema_migrations),
		       (select count(*) from asks k where to_jsonb(k) ->> 'node_kind' is null),
		       (select count(*) from events),
		       to_regclass('graph_tuples') is not null
	`).Scan(&writes.migrations, &writes.unmarkedAsks, &writes.events, &tuples); err != nil {
		t.Fatalf("read what the database holds: %v", err)
	}
	if tuples {
		if err := database.QueryRow(ctx, `select count(*) from graph_tuples`).Scan(&writes.tuples); err != nil {
			t.Fatalf("count the tuples: %v", err)
		}
	}
	return writes
}

func seedAskWithoutNode(t *testing.T, ctx context.Context, database *store.Store, project string) {
	t.Helper()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ($1 || '-1', $1, 1, 'One', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into asks (issue_key, author, question) values ($1 || '-1', '{"kind":"user","id":"alice"}', 'Ship it?')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, project); err != nil {
			t.Fatalf("seed an ask with no graph node in the project %s: %s: %v", project, statement, err)
		}
	}
}

func requireFirstPhaseOwed(t *testing.T, ctx context.Context, database *store.Store, when string, want bool) {
	t.Helper()
	owed, err := graphcensus.ObjectsOwed(ctx, database)
	if err != nil {
		t.Fatalf("read whether the step's first phase is owed %s: %v", when, err)
	}
	if owed != want {
		t.Fatalf("%s the step's first phase is owed: %t, want %t", when, owed, want)
	}
}

type restoredDocument struct {
	name, id string
	written  bool
}

func keptBlockOf(t *testing.T, ctx context.Context, database *pgx.Conn, document, blockID string) (keptBlock, bool) {
	t.Helper()
	var own, source, copied string
	if err := database.QueryRow(ctx, `
		with block as (
			select (select a.id::text from asks a where a.block_artifact_id = $1::uuid and a.block_id = $2) as own,
			       (select c.to_id from document_blocks d
			          cross join lateral (
			            select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted from graph_tuples t
			            where t.from_kind = d.node_kind and t.from_id = d.node_address and t.kind = 'copied_from' and t.to_kind = 'ask'
			            order by t.to_kind, t.to_id, t.seq desc) c
			          where d.artifact_id = $1::uuid and d.block_id = $2 and d.node_address is not null and c.asserted
			          limit 1) as copied
		)
		select coalesce(own, ''), coalesce(case when own is null then copied end, ''),
		       coalesce((select case when sa.session_id is not null then 'dispatch://agent/' || sa.session_id || '/artifact/' || sa.slug
		                             when sa.issue_key is null then 'dispatch://' || sa.project_key || '/artifact/' || sa.slug
		                             when sa.is_primary and sa.kind = 'doc' then 'dispatch://' || sa.issue_key || '/spec'
		                             else 'dispatch://' || sa.issue_key || '/artifact/' || sa.slug end
		                 from asks s join artifacts sa on sa.id = s.block_artifact_id
		                 where own is null and s.id::text = copied), '')
		from block
	`, document, blockID).Scan(&own, &source, &copied); err != nil {
		t.Fatalf("read the ask of the ask block %s of %s: %v", blockID, document, err)
	}
	switch {
	case own != "":
		return keptBlock{block: blockID, ask: own}, true
	case source != "":
		return keptBlock{block: blockID, ask: source, copied: copied}, true
	}
	return keptBlock{block: blockID}, false
}

func requireEveryAskBlockKept(t *testing.T, ctx context.Context, database *pgx.Conn, what, document, markdown string) (map[string]string, map[string]keptBlock) {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("%s: read the version: %v\n%s", what, err, markdown)
	}
	var blocks []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "ask" {
			return true
		}
		if id := node.ID(); id != "" {
			blocks = append(blocks, id)
		} else {
			t.Errorf("%s: an ask block holds no id, so no ask's node can be read for it:\n%s", what, markdown)
		}
		return true
	})
	states, copies := map[string]string{}, map[string]keptBlock{}
	for _, block := range blocks {
		if kept, asked := keptBlockOf(t, ctx, database, document, block); asked {
			states[block] = requireKeptForm(t, ctx, database, what, markdown, kept)
			if kept.copied != "" {
				copies[block] = kept
			}
			continue
		}
		states[block] = ""
		var held []string
		for name, value := range storedAskBlock(t, markdown, block).Attrs.Block {
			if slices.Contains(serverOwnedAskAttributes, name) {
				held = append(held, name+"="+mustJSON(t, value))
			}
		}
		if len(held) > 0 {
			slices.Sort(held)
			t.Errorf("%s: the ask block %s has no ask row and is no copy of an ask, and holds %s, want none of the eight server-owned attributes:\n%s",
				what, block, strings.Join(held, " "), askBlockText(markdown, block))
		}
	}
	return states, copies
}

// If this test fails because it is brittle, delete it.
func TestTheRestoreCarriesOrSupersedesTheApprovalOfBothDocuments(t *testing.T) {
	ctx := context.Background()
	builds := prepareRestoreBuilds(t)
	databaseURL := storetest.Empty(t)
	database, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the run's database: %v", err)
	}
	defer database.Close(ctx)

	previous := builds.start(t, restoreProducerBuild, databaseURL, dispatchOptions{SettleDelay: oneAnswerSettleDelay})
	producerCommit := builds.restoreProducerAnnouncement(t, ctx, database)
	previous.call(t, http.MethodPost, "/api/v1/projects", `{"key":"RST","name":"The restore"}`, http.StatusCreated)
	pointer := func(issue string) map[string]string {
		return map[string]string{"op": "insert", "after": "end",
			"markdown": "## Decisions\n\nThe decisions this spec rests on are in dispatch://" + issue + "/artifact/decisions-md."}
	}
	remove := func(block string) map[string]string { return map[string]string{"op": "delete", "block": block} }

	issueA, specA := createCensusIssue(t, previous, "RST", "Both shapes", "# Both shapes\n\n:::requirement{#r-one}\nThe restore returns what was moved.\n:::\n\n"+
		restoreAsk("q-main", "Which store holds the corpus?")+"\n"+restoreAsk("q-moved", "Which reader reads the corpus first?")+"\n"+
		restoreAsk("q-kept", "Which colour does the census print in?")+"\n"+restoreAsk("q-open", "Which day does the census run on?")+"\n"+
		restoreAsk("q-declined", "Which team reads the census first?"))
	mainAsk, movedAsk, keptAsk := blockAskOf(t, previous, issueA, "q-main"), blockAskOf(t, previous, issueA, "q-moved"), blockAskOf(t, previous, issueA, "q-kept")
	answerAsk(t, previous, mainAsk, "First", "The database we run.")
	answerAsk(t, previous, movedAsk, "Second", "The view reads it first.")
	answerAsk(t, previous, keptAsk, "First", "Plain text.")
	blockAskOf(t, previous, issueA, "q-open")
	previous.call(t, http.MethodPost, "/api/v1/asks/"+blockAskOf(t, previous, issueA, "q-declined")+"/decline", `{"note":"Not this census."}`, http.StatusOK)
	approvedA := approveAndCapture(t, ctx, previous, database, issueA, specA, "spec A")
	for _, name := range []string{"state", "answered_by", "answered_at", "selected", "answer"} {
		if !strings.Contains(approvedA.markdown, " "+name+`="`) {
			t.Fatalf("the legacy producer's approved spec A holds no %s on its ask blocks:\n%s", name, approvedA.markdown)
		}
	}
	agentEdits(t, previous, specA, remove("q-main"), remove("q-moved"))
	agentEdits(t, previous, specA, pointer(issueA))
	decisionsA := agentUpload(t, previous, issueA, "decisions.md", "# Decisions\n\n## Which store holds the corpus\n\n"+
		"The person chose the database, and we add that it is backed up nightly. This shapes dispatch://"+issueA+"/spec#b-r-one. "+
		"Decided in dispatch://"+issueA+"/ask/"+mainAsk+".\n\n## Which reader reads the corpus first\n\n"+restoreAsk("q-moved", "Which reader reads the corpus first?"))
	settledDocument(t, ctx, previous, database, decisionsA)
	approvedDecisions := approveAndCapture(t, ctx, previous, database, issueA, decisionsA, "decisions.md of A")

	issueB, specB := createCensusIssue(t, previous, "RST", "No Decisions part", "# No Decisions part\n\n:::requirement{#r-b}\nThe corpus is written once.\n:::\n\n"+
		restoreAsk("q-b", "Which build writes the corpus?"))
	answerAsk(t, previous, blockAskOf(t, previous, issueB, "q-b"), "First", "The base release.")
	approvedB := approveAndCapture(t, ctx, previous, database, issueB, specB, "spec B")
	agentEdits(t, previous, specB, remove("q-b"))
	decisionsB := agentUpload(t, previous, issueB, "decisions.md", "# Decisions\n\n## The base release writes the corpus\n\n"+
		"The older build writes it. This shapes dispatch://"+issueB+"/spec#b-r-b. Decided in dispatch://"+issueB+"/ask/"+blockAskOf(t, previous, issueB, "q-b")+".\n")
	settledDocument(t, ctx, previous, database, decisionsB)

	issueC, specC := createCensusIssue(t, previous, "RST", "Approved after the move", "# Approved after the move\n\n"+restoreAsk("q-c", "Which census runs first?"))
	askC := blockAskOf(t, previous, issueC, "q-c")
	answerAsk(t, previous, askC, "First", "The store census.")
	questionsC := agentUpload(t, previous, issueC, "questions.md", "# Questions\n\n"+restoreAsk(copyBlock, copyQuestion))
	copiedAsk := askOfBlock(t, ctx, database, questionsC, copyBlock)
	answerAsk(t, previous, copiedAsk, "Second", "The second shelf.")
	settledDocument(t, ctx, previous, database, questionsC)
	agentEdits(t, previous, specC, remove("q-c"))
	agentEdits(t, previous, specC, map[string]string{"op": "insert", "after": "end", "markdown": strings.TrimSuffix(restoreAsk(copyBlock, copyQuestion), "\n")})
	agentEdits(t, previous, specC, pointer(issueC))
	approvedC := approveAndCapture(t, ctx, previous, database, issueC, specC, "spec C")
	var copyRows int
	if err := database.QueryRow(ctx, `select count(*) from asks where block_artifact_id = $1::uuid and block_id = $2`, specC, copyBlock).Scan(&copyRows); err != nil {
		t.Fatalf("read the ask rows of the block %s of spec C: %v", copyBlock, err)
	}
	if copied := askBlockText(approvedC.markdown, copyBlock); copyRows != 0 || !strings.Contains(copied, ` copied_from="`+copiedAsk+`"`) ||
		!strings.Contains(copied, ` copied_from_document="`) || !strings.Contains(copied, ` state="answered"`) {
		t.Fatalf("the legacy producer settled the block %s of spec C under %d ask rows and wrote it as:\n%s\nwant a copy no row names, answered, naming the ask %s of questions.md and its document",
			copyBlock, copyRows, copied, copiedAsk)
	}
	if blockOpener(approvedC.markdown, "q-c") != "" {
		t.Fatalf("the approved version %d of spec C holds the block q-c, want the version the person approved after the ask left it:\n%s", approvedC.version, approvedC.markdown)
	}
	var questionsSlug string
	if err := database.QueryRow(ctx, `select slug from artifacts where id = $1::uuid`, questionsC).Scan(&questionsSlug); err != nil {
		t.Fatalf("read the slug of questions.md of %s: %v", issueC, err)
	}
	copySource := keptBlock{block: copyBlock, ask: copiedAsk, copied: "dispatch://" + issueC + "/artifact/" + questionsSlug}

	issueD, specD := createCensusIssue(t, previous, "RST", "Collisions", "# Collisions\n\n"+restoreAsk("q-dmain", "Which line names a move?"))
	answerAsk(t, previous, blockAskOf(t, previous, issueD, "q-dmain"), "First", "One line a move.")
	agentEdits(t, previous, specD, remove("q-dmain"))
	agentEdits(t, previous, specD, map[string]string{"op": "insert", "after": "end", "markdown": ":::callout{#q-dmain kind=\"note\" title=\"\"}\nA callout took the id.\n:::\n\n" +
		":::callout{#q-dmove kind=\"note\" title=\"\"}\nAnother callout took the second id.\n:::"})
	agentEdits(t, previous, specD, pointer(issueD))
	decisionsD := agentUpload(t, previous, issueD, "decisions.md", "# Decisions\n\n## Which way the census reads\n\n"+restoreAsk("q-dmove", "Which way does the census read?"))
	answerAsk(t, previous, askOfBlock(t, ctx, database, decisionsD, "q-dmove"), "Second", "Backwards.")
	approvedD := approveAndCapture(t, ctx, previous, database, issueD, specD, "spec D")

	issueE, specE := createCensusIssue(t, previous, "RST", "Edited after the move", "# Edited after the move\n\n:::requirement{#r-e}\nThe question is asked once.\n:::\n\n"+
		restoreAsk("q-e", "Which census reads the moves?"))
	declined := blockAskOf(t, previous, issueE, "q-e")
	approvedE := approveAndCapture(t, ctx, previous, database, issueE, specE, "spec E")
	previous.call(t, http.MethodPost, "/api/v1/asks/"+declined+"/decline", `{"note":"Ask it again once it names the census."}`, http.StatusOK)
	settledDocument(t, ctx, previous, database, specE)
	agentEdits(t, previous, specE, remove("q-e"))
	decisionsE := agentUpload(t, previous, issueE, "decisions.md", "# Decisions\n\n## Which census reads the moves\n\n"+restoreAsk("q-e", "Which census reads the moves?"))
	settledDocument(t, ctx, previous, database, decisionsE)
	agentEdits(t, previous, decisionsE, map[string]string{"op": "replace", "find": "Which census reads the moves?", "with": "Which census reads every move, and when?"})
	settledDocument(t, ctx, previous, database, decisionsE)
	edited := askOfBlock(t, ctx, database, decisionsE, "q-e")
	answerAsk(t, previous, edited, "First", "The store census, at each deploy.")
	settledDocument(t, ctx, previous, database, decisionsE)
	var question string
	if err := database.QueryRow(ctx, `select question from asks where id = $1::uuid`, edited).Scan(&question); err != nil || question != "Which census reads every move, and when?" {
		t.Fatalf("the edited ask reads %q (%v), want the question the agent edited in the decisions.md", question, err)
	}

	issueF, specF := createCensusIssue(t, previous, "RST", "Reworded before the answer", "# Reworded before the answer\n\n:::requirement{#r-f}\nThe census counts each move.\n:::\n\n"+
		restoreAsk("q-f", "Which census counts the moves?"))
	reworded := blockAskOf(t, previous, issueF, "q-f")
	approvedF := approveAndCapture(t, ctx, previous, database, issueF, specF, "spec F")
	agentEdits(t, previous, specF, map[string]string{"op": "replace", "find": "Which census counts the moves?", "with": "Which census counts every move?"})
	settledDocument(t, ctx, previous, database, specF)
	if err := database.QueryRow(ctx, `select question from asks where id = $1::uuid`, reworded).Scan(&question); err != nil || question != "Which census counts every move?" {
		t.Fatalf("the reworded ask reads %q (%v), want the question the agent reworded in the spec", question, err)
	}
	var revision struct {
		Ask struct {
			EditedAt json.RawMessage `json:"edited_at"`
		} `json:"ask"`
	}
	if err := json.Unmarshal(previous.call(t, http.MethodGet, "/api/v1/asks/"+reworded, "", http.StatusOK), &revision); err != nil {
		t.Fatalf("read the reworded ask: %v", err)
	}
	if answered := previous.send(t, http.MethodPost, "/api/v1/asks/"+reworded+"/answer", encodeJSON(t, map[string]any{
		"selected": []string{"First"}, "text": "The store census.", "expected_edited_at": revision.Ask.EditedAt,
	}), asUser("restore-approvals-other")); answered.status != http.StatusOK {
		t.Fatalf("another person's answer of the reworded ask: %s, want 200", answered)
	}
	settledDocument(t, ctx, previous, database, specF)
	agentEdits(t, previous, specF, remove("q-f"))
	t.Logf("the legacy producer %s=%s wrote the fixture: spec A approved at version %d, its decisions.md at version %d, B at %d, C at %d, D at %d, E at %d, F at %d",
		restoreProducerBuild.variable, producerCommit, approvedA.version, approvedDecisions.version, approvedB.version, approvedC.version, approvedD.version, approvedE.version, approvedF.version)
	stopProcess(t, previous)
	testwait.Until(t, "no process to read live after the legacy producer stopped", func() (string, bool) {
		var live int
		if err := database.QueryRow(ctx, `select count(*) from server_processes where heartbeat_at > now() - interval '15 seconds'`).Scan(&live); err != nil {
			t.Fatalf("read the live processes: %v", err)
		}
		return fmt.Sprintf("%d live", live), live == 0
	})

	asksOfA := []string{mainAsk, movedAsk, keptAsk}
	beforeWrites := readDatabaseWrites(t, ctx, database)
	beforeSpec := readDocumentState(t, ctx, database, specA, asksOfA...)
	if code, printed := builds.runRestoreExit(t, databaseURL, true); code != 1 || !strings.Contains(printed, "--dry-run writes nothing") || !strings.Contains(printed, "still to apply") {
		t.Fatalf("the dry run over a database with migrations to apply exited %d and printed:\n%s\nwant exit 1 refusing it", code, printed)
	}
	if after := readDatabaseWrites(t, ctx, database); after != beforeWrites {
		t.Fatalf("after the refused dry run the database reads %+v, want it as it was: %+v", after, beforeWrites)
	}
	if after := readDocumentState(t, ctx, database, specA, asksOfA...); after != beforeSpec {
		t.Fatalf("after the refused dry run spec A reads %+v, want it as it was: %+v", after, beforeSpec)
	}
	migrated, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the run's database: %v", err)
	}
	storetest.WithTestDeadline(t, migrated)
	defer migrated.Pool.Close()
	if err := migrated.Migrate(ctx); err != nil {
		t.Fatalf("apply this build's migrations: %v", err)
	}
	seedAskWithoutNode(t, ctx, migrated, "OWED")
	requireFirstPhaseOwed(t, ctx, migrated, "after an ask with no graph node was written", true)
	beforeWrites = readDatabaseWrites(t, ctx, database)
	if code, printed := builds.runRestoreExit(t, databaseURL, true); code != 1 || !strings.Contains(printed, docs.ErrDryRunOwesBackfill.Error()) {
		t.Fatalf("the dry run over a database whose first phase is owed exited %d and printed:\n%s\nwant exit 1 refusing it", code, printed)
	}
	if after := readDatabaseWrites(t, ctx, database); after != beforeWrites {
		t.Fatalf("after the dry run the first phase owes, the database reads %+v, want it as it was: %+v", after, beforeWrites)
	}
	if _, err := graphcensus.BackfillObjects(ctx, migrated); err != nil {
		t.Fatalf("run the step's first phase: %v", err)
	}
	requireFirstPhaseOwed(t, ctx, migrated, "after the step's first phase ran", false)
	beforeWrites = readDatabaseWrites(t, ctx, database)
	beforeSpec = readDocumentState(t, ctx, database, specA, asksOfA...)
	beforeDecisions := readDocumentState(t, ctx, database, decisionsA)
	dry := builds.runRestore(t, databaseURL, true)
	if line := restoreLine(t, dry, issueA); !strings.Contains(line, "restored=2") || !strings.Contains(line, "dry_run=true") {
		t.Fatalf("the dry run printed %q for %s, want both asks restored, rolled back", line, issueA)
	}
	if after := readDatabaseWrites(t, ctx, database); after != beforeWrites {
		t.Fatalf("after the dry run the database reads %+v, want it as it was: %+v", after, beforeWrites)
	}
	if after := readDocumentState(t, ctx, database, specA, asksOfA...); after != beforeSpec {
		t.Fatalf("after the dry run spec A reads %+v, want it as it was: %+v", after, beforeSpec)
	}
	if after := readDocumentState(t, ctx, database, decisionsA); after != beforeDecisions {
		t.Fatalf("after the dry run the decisions.md of A reads %+v, want it as it was: %+v", after, beforeDecisions)
	}
	t.Logf("the dry run rolled back: spec A %+v, its decisions.md %+v, the database %+v", beforeSpec, beforeDecisions, beforeWrites)

	restored := []restoredDocument{
		{"spec A", specA, true}, {"the decisions.md of A", decisionsA, true}, {"spec B", specB, true}, {"the decisions.md of B", decisionsB, false},
		{"spec C", specC, true}, {"spec D", specD, true}, {"the decisions.md of D", decisionsD, true},
		{"spec E", specE, true}, {"the decisions.md of E", decisionsE, true}, {"spec F", specF, true},
	}
	beforeRestore, afterRestore := map[string]int{}, map[string]int{}
	for _, document := range restored {
		beforeRestore[document.id] = readDocumentState(t, ctx, database, document.id).latest
	}
	specBVersions := readDocumentState(t, ctx, database, specB).versions
	decisionsBVersions := readDocumentState(t, ctx, database, decisionsB).versions
	out := builds.runRestore(t, databaseURL, false)
	for _, document := range restored {
		afterRestore[document.id] = readDocumentState(t, ctx, database, document.id).latest
	}

	current := builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: oneAnswerSettleDelay,
		Env: map[string]string{"DISPATCH_TEST_HOLD_DECISIONS_STEP": "1"}})

	versionMarkdown := func(document string, number int) string {
		t.Helper()
		var version struct {
			Markdown string `json:"markdown"`
		}
		readJSON(t, current, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", document, number), &version)
		return version.Markdown
	}
	for number := beforeRestore[specC] + 1; number <= afterRestore[specC]; number++ {
		requireKeptForm(t, ctx, database, fmt.Sprintf("the copy %s in version %d of spec C, which the restore wrote", copyBlock, number),
			versionMarkdown(specC, number), copySource)
	}
	settledOnTheNextLoad(t, ctx, current, database, specC, copyQuestion)
	testwait.Eventually(t, fmt.Sprintf("a settlement of this build to state the copied_from of the block %s of spec C to the ask %s", copyBlock, copiedAsk), func() bool {
		var claimed bool
		if err := database.QueryRow(ctx, `
			select exists (select 1 from document_blocks d
				join graph_tuples t on t.from_kind = d.node_kind and t.from_id = d.node_address
				where d.artifact_id = $1::uuid and d.block_id = $2 and t.kind = 'copied_from' and t.to_kind = 'ask' and t.to_id = $3 and t.asserted)
		`, specC, copyBlock, copiedAsk).Scan(&claimed); err != nil {
			t.Fatalf("read the copied_from of the block %s of spec C: %v", copyBlock, err)
		}
		return claimed
	})

	keptStates := map[string]bool{}
	answeredCopies := 0
	for _, document := range restored {
		if document.written && afterRestore[document.id] == beforeRestore[document.id] {
			t.Errorf("the restore wrote no version of %s, which still stands at version %d", document.name, beforeRestore[document.id])
		}
		for number := beforeRestore[document.id] + 1; number <= afterRestore[document.id]; number++ {
			markdown := versionMarkdown(document.id, number)
			what := fmt.Sprintf("version %d of %s, which the restore wrote", number, document.name)
			states, copies := requireEveryAskBlockKept(t, ctx, database, what, document.id, markdown)
			for _, state := range states {
				keptStates[state] = true
			}
			for block := range copies {
				if states[block] == asks.StateAnswered {
					answeredCopies++
				}
			}
			if read, copied := copies[copyBlock]; document.id == specC && (!copied || read != copySource) {
				t.Errorf("%s: its block %s reads as the copy %+v (a copy: %t), want the copy %+v of the ask of questions.md:\n%s",
					what, copyBlock, read, copied, copySource, askBlockText(markdown, copyBlock))
			}
			t.Logf("%s: the answer state of the ask of each of its ask blocks: %v, and the copies among them: %v", what, states, copies)
		}
	}
	if answeredCopies == 0 {
		t.Errorf("no ask block of a version the restore wrote reads as a copy of an answered ask, so the form R10 keeps for a copy is never read")
	}
	for _, state := range []string{asks.StateAnswered, asks.StateResolved, asks.StateOpen} {
		if !keptStates[state] {
			t.Errorf("no ask block of a version the restore wrote stands for an ask whose node is %s, so the form R10 keeps for it is never read", state)
		}
	}

	lineA := restoreLine(t, out, issueA)
	if !strings.Contains(lineA, "restored=2 moved=1") || !strings.Contains(lineA, "spec_approval=carried") ||
		!strings.Contains(lineA, "superseded=dispatch://"+issueA+"/artifact/decisions-md/review=") {
		t.Fatalf("the restore printed %q for %s, want two asks restored, one moved out of the decisions.md, the spec's approval carried and the decisions.md's superseded", lineA, issueA)
	}
	if want := "/approved_version=" + strconv.Itoa(approvedDecisions.version) + "/carries_version=null/"; !strings.Contains(lineA, want) {
		t.Fatalf("the superseded entry of the decisions.md of %s reports no carries_version: want %q in %q", issueA, want, lineA)
	}
	numberA, markdownA := latestMarkdown(t, current, specA)
	requireApprovedNow(t, current, specA, "spec A")
	for _, name := range []string{"selected", "answer"} {
		if strings.Contains(markdownA, " "+name+`="`) {
			t.Fatalf("the restored spec A still holds the legacy producer's %s on an ask block:\n%s", name, markdownA)
		}
	}
	for _, block := range []string{"q-main", "q-moved", "q-kept"} {
		if !strings.Contains(markdownA, "#"+block+` urgency="med" multiple="false" state="answered" answered_by="`) {
			t.Fatalf("the restored spec A's block %s keeps no answered state and answerer (R10's kept form):\n%s", block, markdownA)
		}
	}
	decisionsPart := markdownA[strings.Index(markdownA, "## Decisions"):]
	if !strings.Contains(decisionsPart, "#q-main ") || !strings.Contains(decisionsPart, "#q-moved ") || strings.Contains(markdownA, "artifact/decisions-md") {
		t.Fatalf("the restored spec A holds no restored blocks in its Decisions part in place of the pointer line:\n%s", markdownA)
	}
	newest := newestReviewOf(t, current, specA)
	carriedFrom := fmt.Sprintf("Carried forward from the approval of version %d: ", approvedA.version)
	if newest.Version != numberA || newest.State != "approved" || newest.Reason == nil || !strings.HasPrefix(*newest.Reason, carriedFrom) ||
		!strings.Contains(*newest.Reason, "the server-owned attributes of its ask blocks") || !strings.Contains(*newest.Reason, "the ask blocks its Decisions part holds again") {
		t.Fatalf("the newest review of spec A is %+v, want the carry to version %d of the approval of version %d across the restore and the attribute removal", newest, numberA, approvedA.version)
	}
	t.Logf("spec A: version %d reads approved: %s", numberA, *newest.Reason)
	if approval := approvalOf(t, current, decisionsA); approval.approvedLatest() {
		t.Fatalf("the decisions.md of A reads %+v, want its approval superseded by the restore", approval)
	}
	var xmins, authors []string
	rows, err := database.Query(ctx, `
		select v.xmin::text, v.authors::text from artifact_versions v
		where (v.artifact_id = $1::uuid and v.number = $2) or (v.artifact_id = $3::uuid and v.number = (select max(number) from artifact_versions where artifact_id = $3::uuid))
	`, specA, numberA, decisionsA)
	if err != nil {
		t.Fatalf("read the restore's versions: %v", err)
	}
	for rows.Next() {
		var xmin, author string
		if err := rows.Scan(&xmin, &author); err != nil {
			t.Fatal(err)
		}
		xmins, authors = append(xmins, xmin), append(authors, author)
	}
	rows.Close()
	if len(xmins) != 2 || xmins[0] != xmins[1] || authors[0] != authors[1] {
		t.Fatalf("the restore's two versions read xmin %v and authors %v, want one transaction's and one writer's", xmins, authors)
	}
	t.Logf("spec A and its decisions.md: versions written in one transaction (xmin %s) by %s", xmins[0], authors[0])

	if line := restoreLine(t, out, issueB); !strings.Contains(line, "restored=1") || !strings.Contains(line, "spec_approval=carried") || !strings.Contains(line, "decisions_version=0") {
		t.Fatalf("the restore printed %q for %s, want one ask restored into the spec alone, its approval carried", line, issueB)
	}
	if got := readDocumentState(t, ctx, database, specB).versions; got != specBVersions+1 {
		t.Fatalf("spec B holds %d versions, want %d: the main shape writes one version of the spec", got, specBVersions+1)
	}
	if got := readDocumentState(t, ctx, database, decisionsB).versions; got != decisionsBVersions {
		t.Fatalf("the decisions.md of B holds %d versions, want the %d it held: the main shape writes the spec alone", got, decisionsBVersions)
	}
	_, markdownB := latestMarkdown(t, current, specB)
	if heading := strings.Index(markdownB, "## Decisions\n"); heading < 0 || !strings.Contains(markdownB[heading:], "#q-b ") {
		t.Fatalf("the restored spec B holds no Decisions part with the ask under it:\n%s", markdownB)
	}
	requireApprovedNow(t, current, specB, "spec B")

	if line := restoreLine(t, out, issueC); !strings.Contains(line, "restored=1 moved=0 new_ids=0") || !strings.Contains(line, "spec_approval=carried") {
		t.Fatalf("the restore printed %q for %s, want one ask restored under its own block id and the approval carried", line, issueC)
	}
	restoredC := versionMarkdown(specC, afterRestore[specC])
	if blockOpener(restoredC, "q-c") == "" || !strings.Contains(askBlockText(restoredC, "q-c"), "Which census runs first?") {
		t.Fatalf("version %d of spec C, which the restore wrote, holds no block q-c asking %q:\n%s", afterRestore[specC], "Which census runs first?", restoredC)
	}
	requireApprovedNow(t, current, specC, "spec C")

	if line := restoreLine(t, out, issueD); !strings.Contains(line, "restored=2 moved=1 new_ids=2") || !strings.Contains(line, "spec_approval=carried") || !strings.Contains(line, "superseded= ") {
		t.Fatalf("the restore printed %q for %s, want both colliding asks given new ids, the approval carried and nothing superseded", line, issueD)
	}
	requireApprovedNow(t, current, specD, "spec D")

	lineE := restoreLine(t, out, issueE)
	if !strings.Contains(lineE, "spec_approval=superseded") || !strings.Contains(lineE, "superseded=dispatch://"+issueE+"/spec/review=") ||
		!strings.Contains(lineE, "asks=dispatch://"+issueE+"/ask/"+edited) || !strings.Contains(lineE, "/nodes=dispatch://"+issueE+"/spec#b-") ||
		!strings.Contains(lineE, "approved_version="+strconv.Itoa(approvedE.version)) {
		t.Fatalf("the restore printed %q for %s, want the spec's approval of version %d superseded and reported with the ask %s and its node", lineE, issueE, approvedE.version, edited)
	}
	if want := "approved_version=" + strconv.Itoa(approvedE.version) + "/carries_version=null/"; !strings.Contains(lineE, want) {
		t.Fatalf("the superseded entry of spec E (%s) reports no carries_version: want %q in %q", issueE, want, lineE)
	}
	_, markdownE := latestMarkdown(t, current, specE)
	if !strings.Contains(markdownE, "Which census reads every move, and when?") {
		t.Fatalf("the restored spec E holds no edited question:\n%s", markdownE)
	}
	if approval := approvalOf(t, current, specE); approval.approvedLatest() {
		t.Fatalf("spec E reads %+v, want the restore that changed the question's words to supersede its approval", approval)
	}
	t.Logf("spec E: %s", lineE)

	lineF := restoreLine(t, out, issueF)
	if !strings.Contains(lineF, "restored=1 moved=0 new_ids=0") || !strings.Contains(lineF, "spec_approval=superseded") ||
		!strings.Contains(lineF, "superseded=dispatch://"+issueF+"/spec/review=") || !strings.Contains(lineF, "asks=dispatch://"+issueF+"/ask/"+reworded) ||
		!strings.Contains(lineF, "/nodes=dispatch://"+issueF+"/spec#b-q-f") ||
		!strings.Contains(lineF, "approved_version="+strconv.Itoa(approvedF.version)) {
		t.Fatalf("the restore printed %q for %s, want the ask returned under q-f and the spec's approval of version %d superseded for its words, reported with the ask %s", lineF, issueF, approvedF.version, reworded)
	}
	if want := "approved_version=" + strconv.Itoa(approvedF.version) + "/carries_version=null/"; !strings.Contains(lineF, want) {
		t.Fatalf("the superseded entry of spec F (%s) reports no carries_version: want %q in %q", issueF, want, lineF)
	}
	_, markdownF := latestMarkdown(t, current, specF)
	if !strings.Contains(markdownF, "#q-f ") || !strings.Contains(markdownF, "Which census counts every move?") {
		t.Fatalf("the restored spec F holds no ask q-f asking the reworded question:\n%s", markdownF)
	}
	if approval := approvalOf(t, current, specF); approval.approvedLatest() {
		t.Fatalf("spec F reads %+v, want the restore that returned other words under the approved block id to supersede its approval", approval)
	}
	t.Logf("spec F: %s", lineF)
}
