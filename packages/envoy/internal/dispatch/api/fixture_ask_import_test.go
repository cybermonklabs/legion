package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var fixtureAskPaths = []string{"/api/v1/asks/_test/import", "/api/v2/_test/asks/import"}

// fixtureAskBody is an open standalone question on issue as bob's source created it, under fresh
// source and copy ids, its map holding its own entry.
func fixtureAskBody(issue, question string) fixtureAskInput {
	source, target := uuid.NewString(), uuid.NewString()
	return fixtureAskInput{
		Issue: &issue,
		Ask: fixtureAskRecord{
			SourceID: source, ID: target, Kind: "question", Author: fixtureBob,
			CreatedAt: importTime(4, 0), SourceQuestion: &question,
			SourceSHA256: fixtureDigest([]byte(question)), State: asks.StateOpen,
		},
		IDs: []fixtureImportIdentity{{Kind: "ask", Source: source, Target: target}},
	}
}

func readArtifactApproval(t *testing.T, handler http.Handler, artifactID string) *model.ArtifactApproval {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read artifact %s: status=%d body=%s", artifactID, response.Code, response.Body.String())
	}
	return decodeBody[model.Artifact](t, response).Approval
}

// Rejecting triggers verify that the ask's node is inserted before its row with source identity,
// author and created_at, that no later provenance or question patch runs, that metadata (options,
// multiple, urgency, edited_at, asked_of/asked_of_by/asked_of_at, session follow) is preserved,
// and that historical events are excluded from the outbox.
func TestFixtureAskImportUsesChosenIdentityAuthorAndTimeBeforeItsFirstWrites(t *testing.T) {
	t.Parallel()
	for _, path := range fixtureAskPaths {
		for _, documentOwned := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s document=%t", path, documentOwned), func(t *testing.T) {
				handler, database, _ := newTestServer(t, testServerOptions{
					testHooks: true, documentTestHooks: true, settle: time.Hour,
				})

				issue := createInteractionIssue(t, handler, "COPY", "Mapped asks", "The spec.\n")
				input := fixtureAskBody(issue.Key, "Which queue policy should apply?")
				if documentOwned {
					doc := createProjectDocument(t, handler, "COPY", "Runbook", "# Runbook\n\nStep one.\n")
					input.Issue = nil
					input.Artifact = &doc.ID
				}

				sessionAuthor := model.Actor{Kind: "session", ID: "ses_source_asker"}
				editedAt := importTime(4, 5)
				askedOf := "bob"
				askedOfBy := "alice"
				askedOfAt := importTime(4, 10)
				input.Ask.Author = sessionAuthor
				input.Ask.Options = []model.AskOption{
					{Label: "FIFO", Description: "Keep strict arrival order."},
					{Label: "Priority", Description: "Serve urgent work first."},
				}
				input.Ask.Multiple = true
				input.Ask.Urgency = "blocking"
				input.Ask.EditedAt = &editedAt
				input.Ask.AskedOf = &askedOf
				input.Ask.AskedOfBy = &askedOfBy
				input.Ask.AskedOfAt = &askedOfAt

				authorJSON, err := json.Marshal(sessionAuthor)
				if err != nil {
					t.Fatal(err)
				}
				seedExec(t, database, "the expected initial ask", `
					create table test_fixture_ask (id text, author jsonb, made_at timestamptz, question text, inserted integer default 0)
				`)
				seedExec(t, database, "the ask's expected provenance", `
					insert into test_fixture_ask (id, author, made_at, question) values ($1, $2, $3, $4)
				`, input.Ask.ID, authorJSON, input.Ask.CreatedAt, *input.Ask.SourceQuestion)
				seedExec(t, database, "rejecting first-insertion and later-patch triggers", `
					create function test_fixture_ask_node() returns trigger language plpgsql as $$
					declare wanted test_fixture_ask%rowtype;
					begin
					  select * into strict wanted from test_fixture_ask;
					  if new.kind = 'ask' then
					    if new.id <> wanted.id or new.made_by <> wanted.author or new.made_at <> wanted.made_at
					       or new.project_key <> 'COPY' or exists(select 1 from asks where id::text = wanted.id) then
					      raise exception 'wrong initial ask node provenance or order';
					    end if;
					    update test_fixture_ask set inserted = inserted + 1;
					  end if;
					  return new;
					end $$;
					create trigger test_fixture_ask_node after insert on graph_nodes
					  for each row execute function test_fixture_ask_node();
					create function test_fixture_ask_row() returns trigger language plpgsql as $$
					declare wanted test_fixture_ask%rowtype;
					begin
					  select * into strict wanted from test_fixture_ask;
					  if new.id::text <> wanted.id or new.author <> wanted.author or new.created_at <> wanted.made_at
					     or new.question <> wanted.question or not exists(select 1 from graph_nodes where kind = 'ask'
					       and id = wanted.id and made_by = wanted.author and made_at = wanted.made_at) then
					    raise exception 'wrong initial ask row identity, wording, provenance or node order';
					  end if;
					  return new;
					end $$;
					create trigger zz_fixture_ask_row before insert or update of id, author, created_at, question on asks
					  for each row execute function test_fixture_ask_row()
				`)

				receipt := requireFixtureItem[fixtureAskReceipt](t, handler, path, input)
				requireFixtureEventsPublished(t, database, receipt.ID, 1)
				if receipt.SourceID != input.Ask.SourceID || receipt.ID != input.Ask.ID || receipt.Ask.ID != input.Ask.ID ||
					!slices.Equal(receipt.Created, []string{input.Ask.ID}) || len(receipt.AllocatedNotCreated) != 0 ||
					receipt.SourceSHA256 != input.Ask.SourceSHA256 || receipt.StoredSHA256 != input.Ask.SourceSHA256 ||
					len(receipt.Unresolved) != 0 || len(receipt.Protected) != 0 {
					t.Fatalf("creation receipt = %+v, want chosen identity and verified/stored digests", receipt)
				}
				if !receipt.Ask.Author.SameAs(sessionAuthor) || !receipt.Ask.CreatedAt.Equal(input.Ask.CreatedAt) ||
					!receipt.Ask.Multiple || receipt.Ask.Urgency != "blocking" ||
					receipt.Ask.EditedAt == nil || *receipt.Ask.EditedAt != timestampValue(editedAt) ||
					deref(receipt.Ask.AskedOf) != "bob" || deref(receipt.Ask.AskedOfBy) != "alice" ||
					receipt.Ask.AskedOfAt == nil || !receipt.Ask.AskedOfAt.Equal(askedOfAt) ||
					receipt.Ask.OpenedEventID == nil || *receipt.Ask.OpenedEventID == 0 ||
					len(receipt.Ask.Options) != 2 || receipt.Ask.Options[0].ID == "" || receipt.Ask.Options[1].ID == "" ||
					receipt.Ask.Options[0].Label != "FIFO" || receipt.Ask.Options[0].Description != "Keep strict arrival order." {
					t.Fatalf("imported ask metadata = %+v", receipt.Ask)
				}
				var inserted int
				if err := database.Pool.QueryRow(t.Context(), `select inserted from test_fixture_ask`).Scan(&inserted); err != nil || inserted != 1 {
					t.Fatalf("initial ask node inserts = %d (%v), want 1", inserted, err)
				}
				var followSince time.Time
				if err := database.Pool.QueryRow(t.Context(), `
					select since from ask_followers where ask_id = $1::uuid and session_id = $2
				`, input.Ask.ID, sessionAuthor.ID).Scan(&followSince); err != nil || !followSince.Equal(input.Ask.CreatedAt) {
					t.Fatalf("author follow since = %s (%v), want source created_at %s", followSince, err, input.Ask.CreatedAt)
				}
				// Consumer read through GET /api/v1/asks/{id} works and agrees with receipt.
				read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+input.Ask.ID, nil, "alice")
				if read.Code != http.StatusOK {
					t.Fatalf("read imported ask: status=%d body=%s", read.Code, read.Body.String())
				}
			})
		}
	}
}

// Historical citations in imported questions and answers keep their source timestamps on refs and
// ask_block_refs, so they are not counted as later actions on a suggestion.
func TestFixtureAskImportPreservesHistoricalReferenceCreationDates(t *testing.T) {
	t.Parallel()
	for _, path := range fixtureAskPaths {
		t.Run(path, func(t *testing.T) {
			handler, database, deps := newTestServer(t, testServerOptions{
				testHooks: true, documentTestHooks: true, settle: time.Hour,
			})
			srv := directServer(deps)
			issue := createInteractionIssue(t, handler, "COPY", "Historical ask citations", "The spec.\n")
			target := createOutcomeIssue(t, handler, "COPY", "The cited destination")
			secondTarget := createOutcomeIssue(t, handler, "COPY", "The answer destination")

			question := "Should we follow dispatch://" + target + "?"
			answerText := "Yes, and check dispatch://" + secondTarget + "."
			answerDigest := fixtureDigest([]byte(answerText))

			input := fixtureAskBody(issue.Key, question)
			input.Ask.Options = []model.AskOption{{Label: "Yes"}, {Label: "No"}}
			input.Ask.State = asks.StateAnswered
			// Answer as a third actor (carol) so neither ask.opened (bob) nor ask.answered (carol)
			// triggers the unrelated same-actor override rule on alice's suggestion.
			input.Ask.Answer = &fixtureAskAnswer{
				User: "carol", Selected: []string{"Yes"},
				SourceText: &answerText, SourceSHA256: &answerDigest,
				At: importTime(4, 5),
			}

			suggestedAt := seedOutcomeSuggestion(t, database, issue.Key, target, fixtureAlice)
			if !input.Ask.CreatedAt.Before(suggestedAt) || !input.Ask.Answer.At.Before(suggestedAt) {
				t.Fatal("the imported citations must genuinely predate the suggestion")
			}

			requireFixtureItem[fixtureAskReceipt](t, handler, path, input)
			if err := sweepSuggestionOutcomes(t, srv); err != nil {
				t.Fatalf("judge the historical ask citation: %v", err)
			}
			if outcome := readSuggestionOutcome(t, srv, issue.Key, target); outcome.Outcome != "ignored" {
				t.Fatalf("historical ask citation outcome = %+v, want ignored", outcome)
			}

			var refAt time.Time
			if err := database.Pool.QueryRow(t.Context(), `
				select created_at from refs
				 where from_kind = 'ask' and from_id = $1 and to_kind = 'issue' and to_id = $2
			`, input.Ask.ID, target).Scan(&refAt); err != nil {
				t.Fatalf("read imported ask reference time: %v", err)
			}
			if !refAt.Equal(input.Ask.CreatedAt) {
				t.Fatalf("imported ask refs.created_at = %s, want source created_at %s", refAt, input.Ask.CreatedAt)
			}

			var answerBlockRefAt time.Time
			if err := database.Pool.QueryRow(t.Context(), `
				select created_at from ask_block_refs
				 where ask_id = $1::uuid and to_kind = 'issue' and to_id = $2
			`, input.Ask.ID, secondTarget).Scan(&answerBlockRefAt); err != nil {
				t.Fatalf("read imported answer block reference time: %v", err)
			}
			if !answerBlockRefAt.Equal(input.Ask.Answer.At) {
				t.Fatalf("imported answer ask_block_refs.created_at = %s, want source answer.at %s", answerBlockRefAt, input.Ask.Answer.At)
			}
		})
	}
}

// References in question, answer text and resolution reason are derived from the whole preassigned
// map after SHA-256 verification; future targets remain uncreated, unmapped citations are listed in
// unresolved, and an anchored question stores its historical anchor without adding a document
// version.
func TestFixtureAskImportDerivesReferencesFromWholeMapAndReportsUnresolved(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	versionsBefore := documentVersions(t, handler, issue.PrimaryArtifactID)

	futureSource, futureTarget, outside := uuid.NewString(), uuid.NewString(), uuid.NewString()
	sourceQuestion := "Review dispatch://" + issue.Key + "/ask/" + futureSource + " and dispatch://" + issue.Key + "/comment/" + outside + ".\r\n"
	sourceAnswer := "Confirmed against dispatch://" + issue.Key + "/ask/" + futureSource + "."
	answerDigest := fixtureDigest([]byte(sourceAnswer))

	input := fixtureAskBody(issue.Key, sourceQuestion)
	input.IDs = append(input.IDs, fixtureImportIdentity{Kind: "ask", Source: futureSource, Target: futureTarget})
	input.Ask.Options = []model.AskOption{{Label: "Confirm"}, {Label: "Defer"}}
	input.Ask.Anchor = &model.Anchor{
		ArtifactID: issue.PrimaryArtifactID,
		MarkID:     "mark-historical-1",
		Version:    1,
		Quote:      "The spec",
	}
	input.Ask.State = asks.StateAnswered
	input.Ask.Answer = &fixtureAskAnswer{
		User: "alice", Selected: []string{"Confirm"},
		SourceText: &sourceAnswer, SourceSHA256: &answerDigest,
		At: importTime(4, 2),
	}

	receipt := requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], input)
	wantQuestion := strings.ReplaceAll(strings.ReplaceAll(sourceQuestion, futureSource, futureTarget), "\r\n", "\n")
	wantAnswer := strings.ReplaceAll(sourceAnswer, futureSource, futureTarget)
	if receipt.Ask.Question != wantQuestion || receipt.Ask.Answer == nil || deref(receipt.Ask.Answer.Text) != wantAnswer {
		t.Fatalf("derived wording = question %q answer %q, want %q / %q",
			receipt.Ask.Question, deref(receipt.Ask.Answer.Text), wantQuestion, wantAnswer)
	}
	if receipt.SourceSHA256 != fixtureDigest([]byte(sourceQuestion)) ||
		receipt.StoredSHA256 != fixtureDigest([]byte(wantQuestion)) ||
		receipt.SourceSHA256 == receipt.StoredSHA256 {
		t.Fatalf("digests source=%s stored=%s, want distinct verified and stored hashes", receipt.SourceSHA256, receipt.StoredSHA256)
	}
	if !slices.Equal(receipt.AllocatedNotCreated, []string{futureTarget}) || len(receipt.Unresolved) != 1 || receipt.Unresolved[0].Source != outside {
		t.Fatalf("receipt allocation/unresolved = not_created=%v unresolved=%+v", receipt.AllocatedNotCreated, receipt.Unresolved)
	}
	if receipt.Ask.Anchor == nil || receipt.Ask.Anchor.ArtifactID != issue.PrimaryArtifactID || receipt.Ask.Anchor.MarkID != "mark-historical-1" {
		t.Fatalf("imported anchor = %+v, want preserved historical anchor", receipt.Ask.Anchor)
	}
	if versionsAfter := documentVersions(t, handler, issue.PrimaryArtifactID); !reflect.DeepEqual(versionsAfter, versionsBefore) {
		t.Fatalf("anchored ask import wrote document versions: before %v after %v", versionsBefore, versionsAfter)
	}

	// The preassigned future target was not consumed and imports cleanly afterwards.
	future := fixtureAskBody(issue.Key, "The future ask created later at its preassigned id.")
	future.Ask.SourceID, future.Ask.ID, future.IDs = futureSource, futureTarget, input.IDs
	future.Ask.CreatedAt = importTime(4, 3)
	requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], future)
}

// Answered asks preserve current answer (including Act) and full answer history through
// ask.answered events; resolved asks preserve all four resolution kinds (resolved, retracted,
// withdrawn, declined with dispatch_words); node and row agree on every consumer read; and a
// failure after FlushImport rolls back the whole transaction with zero intermediate open ask.
func TestFixtureAskImportImportsAnsweredAndResolvedStateAtomicallyWithAnswerHistory(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Lifecycle and history", "The spec.\n")

	firstText := "Hold until metrics settle."
	firstDigest := fixtureDigest([]byte(firstText))
	secondText := "Metrics are green; ship it."
	secondDigest := fixtureDigest([]byte(secondText))
	act := &model.ActorAct{
		Session: "ses_proxy", SessionProven: true,
		TokenID: "tok_123", TokenName: "agent-proxy",
		Scopes: []string{model.ScopePerson},
	}

	answeredInput := fixtureAskBody(issue.Key, "Should we ship the queue change?")
	answeredInput.Ask.Options = []model.AskOption{{Label: "Ship"}, {Label: "Hold"}}
	answeredInput.Ask.State = asks.StateAnswered
	answeredInput.Ask.AnswerHistory = []fixtureAskAnswer{
		{User: "alice", Selected: []string{"Hold"}, SourceText: &firstText, SourceSHA256: &firstDigest, At: importTime(4, 1)},
	}
	answeredInput.Ask.Answer = &fixtureAskAnswer{
		User: "alice", Selected: []string{"Ship"}, SourceText: &secondText, SourceSHA256: &secondDigest, At: importTime(4, 2), Act: act,
	}

	answeredReceipt := requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], answeredInput)
	requireFixtureEventsPublished(t, database, answeredReceipt.ID, 3)
	requireTheAnswerOnTheNode(t, database, "imported answered ask with history", answeredReceipt.ID, "ask.answered")
	if answeredReceipt.Ask.State != asks.StateAnswered || answeredReceipt.Ask.Answer == nil ||
		!slices.Equal(answeredReceipt.Ask.Answer.Selected, []string{"Ship"}) ||
		deref(answeredReceipt.Ask.Answer.Text) != secondText ||
		answeredReceipt.Ask.Answer.Act == nil || answeredReceipt.Ask.Answer.Act.Session != "ses_proxy" {
		t.Fatalf("imported answered ask = %+v", answeredReceipt.Ask)
	}

	// Open list excludes it; answered list includes it; thread=1 exposes both historical answers.
	openList := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?state=open", nil, "alice")
	if openList.Code != http.StatusOK || len(decodeBody[[]model.Ask](t, openList)) != 0 {
		t.Fatalf("open asks = %d %s, want empty", openList.Code, openList.Body.String())
	}
	allList := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?state=all&thread=1", nil, "alice")
	if allList.Code != http.StatusOK {
		t.Fatalf("list issue asks with thread: status=%d body=%s", allList.Code, allList.Body.String())
	}
	rows := decodeBody[[]issueAskRow](t, allList)
	if len(rows) != 1 || rows[0].Thread == nil || len(rows[0].Thread.Answers) != 2 ||
		deref(rows[0].Thread.Answers[0].Text) != firstText || deref(rows[0].Thread.Answers[1].Text) != secondText ||
		rows[0].Thread.Answers[1].Act == nil || rows[0].Thread.Answers[1].Act.Session != "ses_proxy" {
		t.Fatalf("answer history read = %+v, want [firstText, secondText] with Act preserved", rows)
	}

	// All four resolution kinds preserve kind, reason, dispatch_words, actor and at on node and row.
	for index, tc := range []struct {
		kind, reason, words string
	}{
		{"resolved", "Settled in design review.", ""},
		{"retracted", "No longer relevant after refactor.", ""},
		{model.AskResolutionWithdrawn, "Issue closed before answer.", ""},
		{model.AskResolutionDeclined, "Not my call.", model.DeclineDispatchWords},
	} {
		input := fixtureAskBody(issue.Key, fmt.Sprintf("Resolved ask %d (%s)?", index, tc.kind))
		input.Ask.State = asks.StateResolved
		digest := fixtureDigest([]byte(tc.reason))
		input.Ask.Resolution = &fixtureAskResolution{
			Kind: tc.kind, SourceReason: tc.reason, SourceSHA256: &digest,
			DispatchWords: tc.words, Actor: fixtureAlice, At: importTime(5, index),
		}
		receipt := requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], input)
		requireFixtureEventsPublished(t, database, receipt.ID, 2)
		requireTheAnswerOnTheNode(t, database, "imported "+tc.kind+" ask", receipt.ID, "ask.resolved")
		res := receipt.Ask.Resolution
		if receipt.Ask.State != asks.StateResolved || res == nil || res.Kind != tc.kind ||
			res.Reason != tc.reason || res.DispatchWords != tc.words ||
			!res.Actor.SameAs(fixtureAlice) || !res.At.Equal(importTime(5, index)) {
			t.Fatalf("imported %s resolution = %+v", tc.kind, res)
		}
	}

	// Atomicity control: a failure on the Phase 2 settle update (after FlushImport ran Phase 1)
	// rolls back creation too, leaving zero intermediate open ask.
	seedExec(t, database, "phase-2 settle refusal trigger", `
		create function test_fixture_ask_phase2_fail() returns trigger language plpgsql as $$
		begin
		  raise exception 'simulated phase-2 failure after FlushImport';
		end $$;
		create trigger test_fixture_ask_phase2_fail before update on asks
		  for each row execute function test_fixture_ask_phase2_fail()
	`)
	atomicInput := fixtureAskBody(issue.Key, "Must never commit as open if settle fails.")
	atomicInput.Ask.Options = []model.AskOption{{Label: "Yes"}, {Label: "No"}}
	atomicInput.Ask.State = asks.StateAnswered
	atomicInput.Ask.Answer = &fixtureAskAnswer{User: "alice", Selected: []string{"Yes"}, At: importTime(6, 0)}
	before := fixtureState(t, database)
	failed := dispatchRequest(t, handler, http.MethodPost, fixtureAskPaths[0], atomicInput, "alice")
	if failed.Code != http.StatusInternalServerError {
		t.Fatalf("phase-2 failure = %d %s, want 500", failed.Code, failed.Body.String())
	}
	if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
		t.Fatalf("phase-2 failure committed intermediate state: before %v after %v", before, after)
	}
	seedExec(t, database, "drop phase-2 failure trigger", `drop trigger test_fixture_ask_phase2_fail on asks`)
	requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], atomicInput)
	requireFixtureEventsPublished(t, database, atomicInput.Ask.ID, 2)
}

// Approval requests preserve mapped multi-document version/requested_version, prior approved
// snapshot, handed_back_reply_id, and record real artifact_reviews through QueueReview without
// adding any artifact version so applyApprovals reports approved/stale/changes_requested accurately.
func TestFixtureAskImportImportsApprovalRequestsAndStanding(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Approval standing", "Spec v1\n")
	// Add a second version on the spec and a Verification document on the same issue.
	reviseDocument(t, handler, issue.PrimaryArtifactID, "Spec v1", "Spec v2", 2)
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "Verification v1\n").Artifact

	specVersionsBefore := documentVersions(t, handler, issue.PrimaryArtifactID)
	verifVersionsBefore := documentVersions(t, handler, verification.ID)

	// Open approval request with version > requested_version (waiting_on == "agent") and a
	// prior approved snapshot preserved verbatim (no destination review yet).
	openApproval := fixtureAskBody(issue.Key, "Approve spec.md v2 and verification.md v1?")
	openApproval.Ask.Kind = "approval"
	openApproval.Ask.Approval = &fixtureAskApproval{
		Documents: []model.AskApprovalDocument{
			{ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Version: 2, RequestedVersion: 1},
			{ArtifactID: verification.ID, Name: "verification.md", Version: 1, RequestedVersion: 1},
		},
		Approved: &model.AskApprovalApproved{
			Version: 1, At: timestampValue(importTime(3, 0)), By: fixtureBob,
		},
	}
	openReceipt := requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], openApproval)
	requireFixtureEventsPublished(t, database, openReceipt.ID, 1)
	if openReceipt.Ask.Kind != "approval" || openReceipt.Ask.WaitingOn != "agent" ||
		openReceipt.Ask.Approval == nil || len(openReceipt.Ask.Approval.Documents) != 2 ||
		openReceipt.Ask.Approval.Documents[0].Version != 2 || openReceipt.Ask.Approval.Documents[0].RequestedVersion != 1 ||
		openReceipt.Ask.Approval.Approved == nil || openReceipt.Ask.Approval.Approved.Version != 1 ||
		!openReceipt.Ask.Approval.Approved.By.SameAs(fixtureBob) {
		t.Fatalf("open approval receipt = %+v", openReceipt.Ask)
	}
	// 2. Answered approval request approving v1 of spec (stale because latest is v2) and v1 of
	// verification (approved because latest is v1).
	answeredApproval := fixtureAskBody(issue.Key, "Approve spec.md v1 and verification.md v1?")
	answeredApproval.Ask.Kind = "approval"
	answeredApproval.Ask.CreatedAt = importTime(4, 1)
	answeredApproval.Ask.State = asks.StateAnswered
	answeredApproval.Ask.Approval = &fixtureAskApproval{
		Documents: []model.AskApprovalDocument{
			{ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Version: 1, RequestedVersion: 1},
			{ArtifactID: verification.ID, Name: "verification.md", Version: 1, RequestedVersion: 1},
		},
	}
	answeredApproval.Ask.Answer = &fixtureAskAnswer{
		User: "alice", Selected: []string{docs.ApprovalOptionApprove}, At: importTime(4, 2),
	}
	ansReceipt := requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], answeredApproval)
	requireFixtureEventsPublished(t, database, ansReceipt.ID, 4)
	requireTheAnswerOnTheNode(t, database, "imported answered approval ask", ansReceipt.ID, "ask.answered")

	// Verification stands approved at v1; spec has stale approval at v1 (with open request overlaying awaiting).
	if verifStanding := readArtifactApproval(t, handler, verification.ID); verifStanding == nil || verifStanding.State != "approved" || verifStanding.Version == nil || *verifStanding.Version != 1 {
		t.Fatalf("verification approval standing = %+v, want approved v1", verifStanding)
	}
	var reviewAt time.Time
	var reviewSeq *int64
	var contentSHA *string
	if err := database.Pool.QueryRow(t.Context(), `
		select created_at, event_seq, content_sha256 from artifact_reviews
		 where artifact_id = $1::uuid and ask_id = $2::uuid
	`, issue.PrimaryArtifactID, ansReceipt.ID).Scan(&reviewAt, &reviewSeq, &contentSHA); err != nil {
		t.Fatalf("read imported spec review: %v", err)
	}
	if !reviewAt.Equal(answeredApproval.Ask.Answer.At) || reviewSeq == nil || *reviewSeq == 0 || contentSHA == nil {
		t.Fatalf("imported spec review created_at=%s seq=%v sha=%v, want source time, sequenced and hashed", reviewAt, reviewSeq, contentSHA)
	}

	// 3. Unlinked project document: answered approval with explicit reviews (v1 approved, then v2
	// changes_requested) so applyApprovals reports changes_requested at v2, and a second answered
	// approval approving v2 leaves it approved.
	projectDoc := createProjectDocument(t, handler, "COPY", "Architecture", "Arch v1\n")
	reviseDocument(t, handler, projectDoc.ID, "Arch v1", "Arch v2", 2)
	docVersionsBefore := documentVersions(t, handler, projectDoc.ID)

	changesReason := "Clarify failure modes."
	changesDigest := fixtureDigest([]byte(changesReason))
	projChanges := fixtureAskBody("", "Approve Architecture v2?")
	projChanges.Issue = nil
	projChanges.Artifact = &projectDoc.ID
	projChanges.Ask.Kind = "approval"
	projChanges.Ask.CreatedAt = importTime(4, 3)
	projChanges.Ask.State = asks.StateAnswered
	projChanges.Ask.Approval = &fixtureAskApproval{
		Documents: []model.AskApprovalDocument{
			{ArtifactID: projectDoc.ID, Name: "Architecture", Version: 2, RequestedVersion: 2},
		},
		Reviews: []fixtureAskReview{
			{ArtifactID: projectDoc.ID, Version: 1, State: "approved", Actor: fixtureBob, At: importTime(4, 4)},
			{ArtifactID: projectDoc.ID, Version: 2, State: "changes_requested", Actor: fixtureAlice, SourceReason: &changesReason, SourceSHA256: &changesDigest, At: importTime(4, 5)},
		},
	}
	projChanges.Ask.Answer = &fixtureAskAnswer{
		User: "alice", Selected: []string{docs.ApprovalOptionRequestChanges},
		SourceText: &changesReason, SourceSHA256: &changesDigest, At: importTime(4, 5),
	}
	requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[1], projChanges)
	requireFixtureEventsPublished(t, database, projChanges.Ask.ID, 4)
	if standing := readArtifactApproval(t, handler, projectDoc.ID); standing == nil || standing.State != "changes_requested" || standing.Version == nil || *standing.Version != 2 || deref(standing.Reason) != changesReason {
		t.Fatalf("project doc standing after changes_requested = %+v", standing)
	}

	// Stale check on a fresh project document approved at v1 while latest is v2.
	staleDoc := createProjectDocument(t, handler, "COPY", "Runbook", "Runbook v1\n")
	reviseDocument(t, handler, staleDoc.ID, "Runbook v1", "Runbook v2", 2)
	staleApproval := fixtureAskBody("", "Approve Runbook v1?")
	staleApproval.Issue = nil
	staleApproval.Artifact = &staleDoc.ID
	staleApproval.Ask.Kind = "approval"
	staleApproval.Ask.State = asks.StateAnswered
	staleApproval.Ask.Approval = &fixtureAskApproval{
		Documents: []model.AskApprovalDocument{
			{ArtifactID: staleDoc.ID, Name: "Runbook", Version: 1, RequestedVersion: 1},
		},
	}
	staleApproval.Ask.Answer = &fixtureAskAnswer{
		User: "alice", Selected: []string{docs.ApprovalOptionApprove}, At: importTime(4, 6),
	}
	requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], staleApproval)
	requireFixtureEventsPublished(t, database, staleApproval.Ask.ID, 3)
	if standing := readArtifactApproval(t, handler, staleDoc.ID); standing == nil || standing.State != "stale" || standing.Version == nil || *standing.Version != 1 {
		t.Fatalf("stale doc standing = %+v, want stale v1", standing)
	}

	// No extra document version was added to any document.
	if !reflect.DeepEqual(documentVersions(t, handler, issue.PrimaryArtifactID), specVersionsBefore) ||
		!reflect.DeepEqual(documentVersions(t, handler, verification.ID), verifVersionsBefore) ||
		!reflect.DeepEqual(documentVersions(t, handler, projectDoc.ID), docVersionsBefore) {
		t.Fatalf("approval ask import added unexpected document versions")
	}
}

// Control: omit CarriesVersion in validateFixtureAskApproval; a carried snapshot becomes null.
// Both import routes preserve the source snapshot without a matching destination review.
func TestFixtureAskImportPreservesPriorApprovedCarriesVersion(t *testing.T) {
	t.Parallel()
	for _, path := range fixtureAskPaths {
		for _, carried := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/carried=%t", path, carried), func(t *testing.T) {
				t.Parallel()
				handler, database, _ := fixtureImportServer(t)
				issue := createInteractionIssue(t, handler, "COPY", "Prior approval provenance", "Spec v1\n")
				reviseDocument(t, handler, issue.PrimaryArtifactID, "Spec v1", "Spec v2", 2)
				reviseDocument(t, handler, issue.PrimaryArtifactID, "Spec v2", "Spec v3", 3)
				versionsBefore := documentVersions(t, handler, issue.PrimaryArtifactID)

				approved := model.AskApprovalApproved{
					Version: 2, At: timestampValue(importTime(3, 0)), By: fixtureBob,
				}
				wantCarry := "null"
				if carried {
					approved.CarriesVersion = new(1)
					wantCarry = "1"
				}
				input := fixtureAskBody(issue.Key, "Approve spec.md v3?")
				input.Ask.Kind = "approval"
				input.Ask.Approval = &fixtureAskApproval{
					Documents: []model.AskApprovalDocument{
						{ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Version: 3, RequestedVersion: 3},
					},
					Approved: &approved,
				}
				requireSnapshot := func(where string, raw json.RawMessage) {
					t.Helper()
					var members map[string]json.RawMessage
					if err := json.Unmarshal(raw, &members); err != nil {
						t.Fatalf("%s: decode prior-approved snapshot: %v", where, err)
					}
					if got := carriesVersionOf(t, where, members); got != wantCarry {
						t.Fatalf("%s holds carries_version %s, want %s", where, got, wantCarry)
					}
					var got model.AskApprovalApproved
					if err := json.Unmarshal(raw, &got); err != nil {
						t.Fatalf("%s: decode prior-approved provenance: %v", where, err)
					}
					if !reflect.DeepEqual(got, approved) {
						t.Fatalf("%s prior-approved snapshot = %+v, want %+v", where, got, approved)
					}
				}
				type approvalRead struct {
					Approval struct {
						Approved json.RawMessage `json:"approved"`
					} `json:"approval"`
				}
				receipt := requireFixtureItem[struct {
					Ask approvalRead `json:"ask"`
				}](t, handler, path, input)
				requireSnapshot("import receipt", receipt.Ask.Approval.Approved)

				var stored []byte
				if err := database.Pool.QueryRow(t.Context(), `
					select approval -> 'approved' from asks where id = $1::uuid
				`, input.Ask.ID).Scan(&stored); err != nil {
					t.Fatalf("read stored prior-approved snapshot: %v", err)
				}
				requireSnapshot("stored ask", stored)

				for _, prefix := range []string{"/api/v1", "/api/v2"} {
					route := prefix + "/asks/" + input.Ask.ID
					read := dispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
					if read.Code != http.StatusOK {
						t.Fatalf("GET %s: status=%d body=%s", route, read.Code, read.Body.String())
					}
					var snapshot json.RawMessage
					if prefix == "/api/v1" {
						snapshot = decodeBody[struct {
							Ask approvalRead `json:"ask"`
						}](t, read).Ask.Approval.Approved
					} else {
						snapshot = decodeBody[approvalRead](t, read).Approval.Approved
					}
					requireSnapshot("GET "+route, snapshot)
				}
				if after := documentVersions(t, handler, issue.PrimaryArtifactID); !reflect.DeepEqual(after, versionsBefore) {
					t.Fatalf("approval snapshot import changed document versions: before %+v, after %+v", versionsBefore, after)
				}
			})
		}
	}
}

func TestFixtureAskImportRefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Refused asks", "The spec.\n")
	other := createInteractionIssue(t, handler, "OTHER", "Another issue", "Other spec.\n")

	// 1. Block ask refused (block_id != nil belongs to artifact import).
	blockAsk := fixtureAskBody(issue.Key, "A block ask belongs to artifact import.")
	blockID := "b-decision"
	blockAsk.Ask.BlockID = &blockID
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], blockAsk, http.StatusBadRequest, apicode.ArtifactInput)

	// 2. Unknown nested JSON field refused.
	raw := map[string]any{
		"issue": issue.Key,
		"ask": map[string]any{
			"source_id": uuid.NewString(), "id": uuid.NewString(), "kind": "question",
			"author": fixtureBob, "created_at": importTime(4, 0),
			"source_question": "Hello?", "source_sha256": fixtureDigest([]byte("Hello?")),
			"state": "open", "unexpected_nested": true,
		},
		"ids": []fixtureImportIdentity{},
	}
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], raw, http.StatusBadRequest, apicode.InvalidJSON)

	// 3. Wrong question SHA-256 refused before deriving references.
	badDigest := fixtureAskBody(issue.Key, "Wrong digest?")
	badDigest.Ask.SourceSHA256 = fixtureDigest([]byte("Different question"))
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], badDigest, http.StatusBadRequest, apicode.ArtifactInput)

	// 4. Wrong answer text SHA-256 and wrong resolution reason SHA-256 refused.
	badAnswerDigest := fixtureAskBody(issue.Key, "Answer digest check?")
	badAnswerDigest.Ask.State = asks.StateAnswered
	ansText := "Yes."
	wrongAnsSHA := fixtureDigest([]byte("No."))
	badAnswerDigest.Ask.Answer = &fixtureAskAnswer{User: "alice", SourceText: &ansText, SourceSHA256: &wrongAnsSHA, At: importTime(4, 1)}
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], badAnswerDigest, http.StatusBadRequest, apicode.ArtifactInput)

	badResDigest := fixtureAskBody(issue.Key, "Resolution digest check?")
	badResDigest.Ask.State = asks.StateResolved
	wrongResSHA := fixtureDigest([]byte("Other reason"))
	badResDigest.Ask.Resolution = &fixtureAskResolution{Kind: "resolved", SourceReason: "Real reason.", SourceSHA256: &wrongResSHA, Actor: fixtureBob, At: importTime(4, 1)}
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], badResDigest, http.StatusBadRequest, apicode.ArtifactInput)

	// A resolved source ask holds no current answer: one that names one is refused before any
	// write, and the same earlier answer imports as answer_history (the paired case).
	for _, path := range fixtureAskPaths {
		resolvedAnswer := fixtureAskBody(issue.Key, "Resolved with a current answer?")
		resolvedAnswer.Ask.Options = []model.AskOption{{Label: "Yes"}, {Label: "No"}}
		resolvedAnswer.Ask.State = asks.StateResolved
		resolvedAnswer.Ask.Answer = &fixtureAskAnswer{User: "alice", Selected: []string{"Yes"}, At: importTime(4, 1)}
		resolvedAnswer.Ask.Resolution = &fixtureAskResolution{Kind: "resolved", SourceReason: "Settled.", SourceSHA256: new(fixtureDigest([]byte("Settled."))), Actor: fixtureBob, At: importTime(4, 2)}
		requireFixtureRefusal(t, handler, database, path, resolvedAnswer, http.StatusBadRequest, apicode.ArtifactInput)
		resolvedAnswer.Ask.AnswerHistory, resolvedAnswer.Ask.Answer = []fixtureAskAnswer{*resolvedAnswer.Ask.Answer}, nil
		requireFixtureItem[fixtureAskReceipt](t, handler, path, resolvedAnswer)
	}

	// 5. Missing/mismatched owners: both owners, issue-linked artifact passed as artifact, unknown issue.
	bothOwners := fixtureAskBody(issue.Key, "Both owners?")
	bothOwners.Artifact = &issue.PrimaryArtifactID
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], bothOwners, http.StatusBadRequest, apicode.ArtifactInput)

	linkedAsDoc := fixtureAskBody("", "Linked doc as artifact owner?")
	linkedAsDoc.Issue = nil
	linkedAsDoc.Artifact = &issue.PrimaryArtifactID
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], linkedAsDoc, http.StatusBadRequest, apicode.ArtifactLinked)

	unknownIssue := fixtureAskBody(issue.Key+"999", "Unknown issue?")
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], unknownIssue, http.StatusNotFound, apicode.NotFound)

	// 6. Mismatched approval document (belongs to other issue) and missing version.
	wrongDoc := fixtureAskBody(issue.Key, "Approve other issue's spec?")
	wrongDoc.Ask.Kind = "approval"
	wrongDoc.Ask.Approval = &fixtureAskApproval{
		Documents: []model.AskApprovalDocument{
			{ArtifactID: other.PrimaryArtifactID, Name: "spec.md", Version: 1, RequestedVersion: 1},
		},
	}
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], wrongDoc, http.StatusBadRequest, apicode.ArtifactInput)

	missingVer := fixtureAskBody(issue.Key, "Approve nonexistent version 9?")
	missingVer.Ask.Kind = "approval"
	missingVer.Ask.Approval = &fixtureAskApproval{
		Documents: []model.AskApprovalDocument{
			{ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Version: 9, RequestedVersion: 1},
		},
	}
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], missingVer, http.StatusBadRequest, apicode.ArtifactInput)

	// 7. Invalid metadata: partial asked_of_by without asked_of_at, sub-microsecond timestamp, open with answer.
	partialHandoff := fixtureAskBody(issue.Key, "Partial handoff?")
	by := "alice"
	partialHandoff.Ask.AskedOfBy = &by
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], partialHandoff, http.StatusBadRequest, apicode.ArtifactInput)

	openWithAnswer := fixtureAskBody(issue.Key, "Open with answer?")
	openWithAnswer.Ask.Answer = &fixtureAskAnswer{User: "alice", SourceText: &ansText, SourceSHA256: new(fixtureDigest([]byte(ansText))), At: importTime(4, 1)}
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], openWithAnswer, http.StatusBadRequest, apicode.ArtifactInput)

	// 8. Row collision, retained graph node collision, and unorderable clock (OrdersAt).
	existing := fixtureAskBody(issue.Key, "First ask at this id.")
	requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], existing)
	collision := fixtureAskBody(issue.Key, "Second ask colliding on row id.")
	collision.Ask.SourceID, collision.Ask.ID, collision.IDs = existing.Ask.SourceID, existing.Ask.ID, existing.IDs
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], collision, http.StatusBadRequest, apicode.ArtifactInput)

	retained := fixtureAskBody(issue.Key, "Cannot restate a retained ask node.")
	seedExec(t, database, "a retained ask node", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ('ask', $1, 'ask', 'project', 'gone', '{}', $2, '{"kind":"user","id":"alice"}', 0, 'COPY')
	`, retained.Ask.ID, importTime(2, 0))
	node, found, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, graphstore.KindAsk, retained.Ask.ID)
	if err != nil || !found {
		t.Fatalf("read the retained ask node: found=%t err=%v", found, err)
	}
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], retained, http.StatusBadRequest, apicode.ArtifactInput)
	afterNode, found, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, graphstore.KindAsk, retained.Ask.ID)
	if err != nil || !found || !reflect.DeepEqual(afterNode, node) {
		t.Fatalf("the retained ask node changed: before %+v after %+v (%v)", node, afterNode, err)
	}

	clock := fixtureAskBody(issue.Key, "Predates a retained ask statement.")
	seedExec(t, database, "a retained ask statement without a node", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('ask', $1, 'state', 'value', 'gone', $2, '{"kind":"user","id":"alice"}', 0, true)
	`, clock.Ask.ID, importTime(5, 0))
	requireFixtureRefusal(t, handler, database, fixtureAskPaths[0], clock, http.StatusBadRequest, apicode.ArtifactInput)
	clock.Ask.CreatedAt = importTime(6, 0)
	requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], clock)
}

func TestFixtureAskImportKeepsBothHookGuardsAndAuthenticationBeforeDecoding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                           string
		global, service, authenticated bool
		status                         int
		code                           string
	}{
		{"global off", false, true, true, http.StatusNotFound, ""},
		{"service off", true, false, true, http.StatusNotFound, apicode.TestHooksOff.Name()},
		{"unauthenticated", true, true, false, http.StatusUnauthorized, apicode.NoIdentity.Name()},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{testHooks: row.global, documentTestHooks: row.service, settle: time.Hour})
			before := fixtureState(t, database)
			for _, path := range fixtureAskPaths {
				request := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{"))
				request.Header.Set("Content-Type", "application/json")
				if row.authenticated {
					request.Header.Set("X-Dispatch-User", "alice")
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != row.status || row.code != "" && !strings.Contains(response.Body.String(), row.code) ||
					row.code == "" && strings.Contains(response.Body.String(), apicode.TestHooksOff.Name()) {
					t.Fatalf("guard at %s = %d %s, want %d %s", path, response.Code, response.Body.String(), row.status, row.code)
				}
			}
			if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
				t.Fatalf("guard refusal changed facts from %v to %v", before, after)
			}
		})
	}
}

func TestFixtureAskImportKeepsItsReceiptOnAKeyedRepeat(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	for index, path := range fixtureAskPaths {
		input := fixtureAskBody(issue.Key, fmt.Sprintf("Keyed approval %d?", index))
		input.Ask.Kind = "approval"
		input.Ask.State = asks.StateAnswered
		input.Ask.Approval = &fixtureAskApproval{
			Documents: []model.AskApprovalDocument{
				{ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Version: 1, RequestedVersion: 1},
			},
		}
		input.Ask.Answer = &fixtureAskAnswer{
			User: "alice", Selected: []string{docs.ApprovalOptionApprove}, At: importTime(4, index+1),
		}
		key := uuid.NewString()
		first := pressedAs(t, handler, http.MethodPost, path, input, "alice", nil, key)
		repeated := pressedAs(t, handler, http.MethodPost, path, input, "alice", nil, key)
		if first.Code != http.StatusCreated || repeated.Code != http.StatusCreated || first.Body.String() != repeated.Body.String() {
			t.Fatalf("keyed receipt at %s: first %d %s, repeat %d %s", path, first.Code, first.Body.String(), repeated.Code, repeated.Body.String())
		}
		var askRows, reviewRows int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from asks where id = $1::uuid`, input.Ask.ID).Scan(&askRows); err != nil || askRows != 1 {
			t.Fatalf("keyed ask rows at %s = %d (%v), want 1", path, askRows, err)
		}
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from artifact_reviews where ask_id = $1::uuid`, input.Ask.ID).Scan(&reviewRows); err != nil || reviewRows != 1 {
			t.Fatalf("keyed review rows at %s = %d (%v), want 1", path, reviewRows, err)
		}
	}
}

// The first approval document holds the ordinary request's path-document role, so a deleted one
// is refused 410 ARTIFACT_DELETED under its owner's lock. A deleted second document is kept,
// as the ordinary request keeps its second document. Both versions use the same writer.
// Control: writeFixtureAsk's artifactDeletedError check for index == 0.
func TestFixtureAskImportRefusesAnApprovalOfADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Deleted approval document", "Spec v1\n")
	design := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "design.md", "Design v1\n").Artifact
	removedDocument(t, handler, design.ID)
	deleted := model.AskApprovalDocument{ArtifactID: design.ID, Name: "design.md", Version: 1, RequestedVersion: 1}
	spec := model.AskApprovalDocument{ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Version: 1, RequestedVersion: 1}
	for _, path := range fixtureAskPaths {
		approval := fixtureAskBody(issue.Key, "Approve the deleted lead document at "+path+"?")
		approval.Ask.Kind = "approval"
		approval.Ask.Approval = &fixtureAskApproval{Documents: []model.AskApprovalDocument{deleted}}
		requireFixtureRefusal(t, handler, database, path, approval, http.StatusGone, apicode.ArtifactDeleted)

		approval = fixtureAskBody(issue.Key, "Approve the spec with a deleted second document at "+path+"?")
		approval.Ask.Kind = "approval"
		approval.Ask.Approval = &fixtureAskApproval{Documents: []model.AskApprovalDocument{spec, deleted}}
		receipt := requireFixtureItem[fixtureAskReceipt](t, handler, path, approval)
		if receipt.Ask.Approval == nil || len(receipt.Ask.Approval.Documents) != 2 ||
			receipt.Ask.Approval.Documents[1].ArtifactID != design.ID {
			t.Fatalf("approval at %s = %+v, want its deleted second document retained", path, receipt.Ask.Approval)
		}
	}
}

func TestFixtureAskImportLeavesOrdinaryAsksAndApprovalsUnchanged(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Ordinary asks stay ordinary", "A spec.\n")
	var ordinaryIDs []string
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		fixture := fixtureAskBody(issue.Key, "Ordinary input cannot choose fixture provenance.")
		before := time.Now().UTC()
		response := pressedAs(t, handler, http.MethodPost, prefix+"/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Ordinary question?",
			"id":       fixture.Ask.ID, "source_id": fixture.Ask.SourceID,
			"created_at": fixture.Ask.CreatedAt, "author": fixture.Ask.Author,
			"state": "answered", "source_question": *fixture.Ask.SourceQuestion,
		}, "alice", nil, uuid.NewString())
		if response.Code != http.StatusCreated {
			t.Fatalf("ordinary ask at %s = %d %s", prefix, response.Code, response.Body.String())
		}
		written := decodeBody[model.Ask](t, response)
		ordinaryIDs = append(ordinaryIDs, written.ID)
		if _, err := uuid.Parse(written.ID); err != nil || written.ID == fixture.Ask.ID ||
			!written.Author.SameAs(fixtureAlice) || written.CreatedAt.Before(before) ||
			written.State != asks.StateOpen || written.Question != "Ordinary question?" {
			t.Fatalf("ordinary ask at %s = %+v (%v), want minted id, caller, current clock and open state", prefix, written, err)
		}
	}

	// Ordinary approval request refuses unknown fixture provenance or ignores it on v1 and mints its own id.
	fixtureID := uuid.NewString()
	before := time.Now().UTC()
	resp := bearerRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"},
		"id":    fixtureID, "created_at": importTime(1, 0),
	})
	if resp.Code != http.StatusCreated {
		t.Fatalf("ordinary approval request = %d %s", resp.Code, resp.Body.String())
	}
	approvalResp := decodeBody[approvalRequestResponse](t, resp)
	if approvalResp.Ask == nil || approvalResp.Ask.ID == fixtureID || approvalResp.Ask.CreatedAt.Before(before) || approvalResp.Ask.State != asks.StateOpen {
		t.Fatalf("ordinary approval request = %+v, want minted id, current clock and open state", approvalResp.Ask)
	}
	ordinaryIDs = append(ordinaryIDs, approvalResp.Ask.ID)
	var total, unpublished int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where published_at is null)
		from events where payload->>'id' = any($1::text[]) or payload->>'ask_id' = any($1::text[])
	`, ordinaryIDs).Scan(&total, &unpublished); err != nil {
		t.Fatalf("read ordinary ask event publication: %v", err)
	}
	if total != len(ordinaryIDs) || unpublished != total {
		t.Fatalf("ordinary asks have %d events, %d unpublished; want all %d pending for the outbox", total, unpublished, len(ordinaryIDs))
	}
}

// Controls: omit FinishImportedAsk's refs.QueueStamp (the answered subtests' source_seq and
// incremental reads fail), or omit the block_artifact prepared by openImportedAsks (every block
// subtest fails). A resolved source ask holds no current answer: a standalone import keeps its
// earlier answer as answer_history, which indexes no answer part, and a block import has no
// history member. So the resolved subtests hold the decision event's mapped resolution, its
// metadata and the node; the held clock makes each answered incremental read final.
func TestFixtureImportedDecisionsStampMappedReferencesAndKeepBlockMetadata(t *testing.T) {
	t.Parallel()
	for alias, askPath := range fixtureAskPaths {
		for _, block := range []bool{false, true} {
			for _, state := range []string{asks.StateAnswered, asks.StateResolved} {
				t.Run(fmt.Sprintf("%s block=%t %s", askPath, block, state), func(t *testing.T) {
					handler, database, _ := newTestServer(t, testServerOptions{
						testHooks: true, documentTestHooks: true, settle: time.Hour, clock: clocktest.Held(),
					})
					issue := createArtifactIssue(t, handler)
					cited := fixtureAskBody(issue.Key, "The mapped reference destination.")
					requireFixtureItem[fixtureAskReceipt](t, handler, askPath, cited)
					sourceText := "Use dispatch://" + issue.Key + "/ask/" + cited.Ask.SourceID + "."
					decision := &fixtureAskAnswer{
						User: "alice", Selected: []string{"REST"}, SourceText: &sourceText,
						SourceSHA256: new(fixtureDigest([]byte(sourceText))), At: importTime(4, 1),
					}
					answer, earlier := decision, []fixtureAskAnswer(nil)
					var resolution *fixtureAskResolution
					if state == asks.StateResolved {
						answer, earlier = nil, []fixtureAskAnswer{*decision}
						resolution = &fixtureAskResolution{
							Kind: "resolved", Actor: fixtureAlice, At: importTime(4, 2),
							SourceReason: sourceText, SourceSHA256: new(fixtureDigest([]byte(sourceText))),
						}
					}
					mapping := fixtureImportIdentity{Kind: "ask", Source: cited.Ask.SourceID, Target: cited.Ask.ID}
					var askID string
					var wantBlock *model.AskBlockArtifact
					scope := issue.PrimaryArtifactID
					before := eventHead(t, database)
					if block {
						input := fixtureBlockDocument(t, handler, issue.Key, state)
						input.BlockAsks[0].Answer, input.BlockAsks[0].Resolution = answer, resolution
						input.IDs = []fixtureImportIdentity{mapping}
						askID, scope = input.BlockAsks[0].ID, input.Artifact.ID
						wantBlock = &model.AskBlockArtifact{ID: input.Artifact.ID, Slug: input.Artifact.Slug, Primary: input.Artifact.Primary}
						importPath := []string{fixtureImportPath, "/api/v2/_test/artifacts/import"}[alias]
						requireFixtureItem[fixtureImportReceipt](t, handler, importPath, input)
					} else {
						input := fixtureAskBody(issue.Key, "Which transport should the copy retain?")
						input.Ask.Options = []model.AskOption{{Label: "REST"}, {Label: "gRPC"}}
						input.Ask.State, input.Ask.Answer, input.Ask.Resolution = state, answer, resolution
						input.Ask.AnswerHistory = earlier
						input.IDs = append(input.IDs, mapping)
						askID = input.Ask.ID
						requireFixtureItem[fixtureAskReceipt](t, handler, askPath, input)
					}
					ask := readBlockAsk(t, handler, askID)
					mappedText := strings.ReplaceAll(sourceText, cited.Ask.SourceID, cited.Ask.ID)
					if ask.State != state {
						t.Fatalf("imported decision state = %q, want %q", ask.State, state)
					}
					if state == asks.StateAnswered {
						if ask.Answer == nil || deref(ask.Answer.Text) != mappedText {
							t.Fatalf("imported answer = %+v, want the mapped source text", ask.Answer)
						}
					} else if ask.Answer != nil || ask.Resolution == nil || ask.Resolution.Reason != mappedText {
						t.Fatalf("imported resolution = %+v with answer %+v, want only the mapped source resolution on the consumer read", ask.Resolution, ask.Answer)
					}
					eventType := "ask.answered"
					if state == asks.StateResolved {
						eventType = "ask.resolved"
					}
					var eventID int64
					var body []byte
					var published bool
					if err := database.Pool.QueryRow(t.Context(), `
						select id, payload, published_at is not null from events
						where type = $2 and payload->>'id' = $1
					`, askID, eventType).Scan(&eventID, &body, &published); err != nil {
						t.Fatal(err)
					}
					var payload model.AskEventPayload
					if err := json.Unmarshal(body, &payload); err != nil {
						t.Fatal(err)
					}
					decided := payload.Answer != nil && deref(payload.Answer.Text) == mappedText
					if state == asks.StateResolved {
						decided = payload.Answer == nil && payload.Resolution != nil && payload.Resolution.Reason == mappedText
					}
					if !published || payload.ScopeArtifactID != scope || !reflect.DeepEqual(payload.BlockArtifact, wantBlock) ||
						!decided || !slices.Contains(payload.ThreadLogins, "bob") {
						t.Fatalf("%s payload=%s published=%t, want the mapped decision, source scope/block metadata, thread logins and historical publication", eventType, body, published)
					}
					requireTheAnswerOnTheNode(t, database, "the imported decision", askID, eventType)
					if state == asks.StateResolved {
						return
					}
					var sourceSeq *int64
					var partID string
					if err := database.Pool.QueryRow(t.Context(), `
						select source_seq, block_id from ask_block_refs
						where ask_id = $1::uuid and to_kind = 'ask' and to_id = $2
					`, askID, cited.Ask.ID).Scan(&sourceSeq, &partID); err != nil {
						t.Fatal(err)
					}
					if sourceSeq == nil || *sourceSeq != eventID {
						t.Fatalf("mapped answer reference source_seq=%v, want decision event %d", sourceSeq, eventID)
					}
					askRef := "dispatch://" + issue.Key + "/ask/" + askID
					wholeSinceRead(t, "the imported decision's mapped answer reference", handler,
						func(bounded http.Handler) model.GraphReferences {
							return readGraph(t, bounded, url.Values{"from": {askRef}, "since": {strconv.FormatInt(before, 10)}})
						},
						func(read model.GraphReferences) bool {
							if len(read.Edges) != 1 {
								return false
							}
							edge := read.Edges[0]
							return edge.Kind == "mentions" && edge.Node.ID == cited.Ask.ID && edge.Block != nil &&
								edge.Block.BlockID == partID && edge.SourceSeq != nil && *edge.SourceSeq == eventID
						})
					wholeSinceRead(t, "references after the imported decision's own event", handler,
						func(bounded http.Handler) model.GraphReferences {
							return readGraph(t, bounded, url.Values{"from": {askRef}, "since": {strconv.FormatInt(eventID, 10)}})
						},
						func(read model.GraphReferences) bool { return len(read.Edges) == 0 })
				})
			}
		}
	}
}

// Control: return a selection refusal without the failing current/history member and index.
func TestFixtureAskImportSelectionRefusalNamesTheAnswerMember(t *testing.T) {
	t.Parallel()
	for _, path := range fixtureAskPaths {
		for _, member := range []string{"ask.answer", "ask.answer_history[1]"} {
			t.Run(path+" "+member, func(t *testing.T) {
				handler, database, _ := fixtureImportServer(t)
				issue := createArtifactIssue(t, handler)
				input := fixtureAskBody(issue.Key, "Choose exactly one transport.")
				input.Ask.Options = []model.AskOption{{Label: "REST"}, {Label: "gRPC"}}
				input.Ask.State = asks.StateAnswered
				input.Ask.Answer = &fixtureAskAnswer{User: "alice", Selected: []string{"REST"}, At: importTime(4, 3)}
				if member == "ask.answer" {
					input.Ask.Answer.Selected = []string{"REST", "gRPC"}
				} else {
					input.Ask.AnswerHistory = []fixtureAskAnswer{
						{User: "alice", Selected: []string{"REST"}, At: importTime(4, 1)},
						{User: "alice", Selected: []string{"REST", "gRPC"}, At: importTime(4, 2)},
					}
				}
				before := fixtureState(t, database)
				response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
				requireRefused(t, response, http.StatusBadRequest, apicode.InvalidAnswer.Name())
				if refusal := decodeBody[refusedAnswer](t, response); !strings.Contains(refusal.Error, member+".selected: ") {
					t.Fatalf("selection refusal = %q, want %s.selected", refusal.Error, member)
				}
				if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
					t.Fatalf("selection refusal changed state: before %v after %v", before, after)
				}
			})
		}
	}
}
