//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const newlyWaitingAsk = ":::ask{#q-install}\nA newly waiting question.\n:::\n"

func schemaWithAttribute(t *testing.T, typ, name string, change func(*pmdoc.BlockAttribute)) pmdoc.BlockSchema {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the served block schema: %v", err)
	}
	for i := range schema.Types {
		if schema.Types[i].Name != typ {
			continue
		}
		for j := range schema.Types[i].Attributes {
			if attribute := &schema.Types[i].Attributes[j]; attribute.Name == name {
				change(attribute)
				return schema
			}
		}
	}
	t.Fatalf("the served schema declares no %s attribute of %s", name, typ)
	return schema
}

func hideFromMarkdown(attribute *pmdoc.BlockAttribute) { attribute.Markdown = new(false) }

func quietTour(t *testing.T, tour *routeTour) {
	t.Helper()
	awaitBackgroundWrites(t, tour.served)
	awaitSettledDocuments(t, tour.database)
	awaitRelayAndOutboxIdle(t, tour.database)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestANoticeCommentAnInstallOvertakesIsJudgedAgain(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	rig := newNoticeReceiverRig(t)
	before := rig.fingerprint()
	checks := installAtDirectCommit(t, waiting)
	response := rig.send("notice-daemon", "", rig.input(newlyWaitingAsk+"\n<!-- legion-outbox:7 -->"))
	requireNoticeAnswer(t, response, http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")
	if checks.Load() == 0 {
		t.Fatal("the notice reached no commit, so no install overtook it")
	}
	if after := rig.fingerprint(); after != before {
		t.Fatalf("the refused notice changed the stored rows from %s to %s", before, after)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAMessageRefusalAnInstallOvertakesIsJudgedAgain(t *testing.T) {
	for _, route := range []string{"issue", "agent"} {
		t.Run(route, func(t *testing.T) {
			ordinary := pmdoctest.WaitingCopySchema("poll")
			pmdoctest.UseBlockSchema(t, pmdoctest.BothWaitingSchema("poll"))
			tour := newRouteTour(t)
			path, input := "/api/v1/agents/"+tourRecipient+"/messages", map[string]any{"body": newlyWaitingAsk, "delivery": "btw"}
			if route == "issue" {
				path, input = "/api/v1/issues/"+tour.issue(t).Key+"/messages", map[string]any{"body": newlyWaitingAsk}
			}
			attempts := 0
			tour.served.decodedWriteStepped = func() {
				attempts++
				if attempts == 1 {
					if err := pmdoc.Install(ordinary); err != nil {
						t.Errorf("install the schema whose ask waits on nobody: %v", err)
					}
				}
			}
			response := dispatchRequest(t, tour.handler, http.MethodPost, path, input, "alice")
			tour.served.decodedWriteStepped = nil
			if response.Code != http.StatusCreated {
				t.Fatalf("the message = %d %s, want 201 under the installed schema", response.Code, response.Body.String())
			}
			if attempts != 2 {
				t.Fatalf("the message was judged %d times, want 2", attempts)
			}
			var stored int
			if err := tour.database.Pool.QueryRow(t.Context(), `select count(*) from messages where body like '%A newly waiting question.%'`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != 1 {
				t.Fatalf("%d messages are stored, want 1", stored)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestARepeatedWriteAnswersOnlyThePeopleItsLastAttemptReached(t *testing.T) {
	link := "For [@Reader](dispatch://person/" + namedPersonSilent + ")."
	for _, kind := range []string{"message", "ask", "answer"} {
		t.Run(kind, func(t *testing.T) {
			useServedBlockSchema(t)
			f := newNamedPersonFixture(t)
			namedPersonStatus(t, "the owner names the person", f.send(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
				"body": "The notes are here.", "mentions": []map[string]string{{"target": "person:" + namedPersonSilent}},
			}, accessOwner), http.StatusCreated)
			path, input, status := "/api/v1/issues/"+f.issue+"/messages", map[string]any{"body": link}, http.StatusCreated
			switch kind {
			case "ask":
				path, input = "/api/v1/issues/"+f.issue+"/asks", map[string]any{"question": "Can you review the notes? " + link}
			case "answer":
				path, input, status = "/api/v1/asks/"+f.openAsk(t, f.issue)+"/answer", map[string]any{"text": link, "expected_edited_at": nil}, http.StatusOK
			}
			installed := pmdoctest.CalloutKindCreatableSince(t, 2)
			attempts := 0
			docs.OnTransactionSchemaCheckForTest(func() {
				attempts++
				if attempts > 1 {
					return
				}
				if err := pmdoc.Install(installed); err != nil {
					t.Errorf("install a schema at the first commit: %v", err)
				}
				if _, err := f.database.Pool.Exec(context.Background(), `delete from item_person_mentions where login = $1`, namedPersonSilent); err != nil {
					t.Errorf("remove the one row that shows the person to the writer: %v", err)
				}
			})
			testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
			response := f.send(t, http.MethodPost, path, input, accessRestricted)
			docs.OnTransactionSchemaCheckForTest(nil)
			namedPersonStatus(t, "the write that an install overtook", response, status)
			if attempts < 2 {
				t.Fatalf("the write reached %d commits, want a repeat after the first", attempts)
			}
			requireMentionPeople(t, response)
			var recorded int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from item_person_mentions where login = $1`, namedPersonSilent).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded != 0 {
				t.Fatalf("%d mentions of the person are stored, want none", recorded)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestARefusedRepeatOfACommandRowKeepsNoEffectOfItsFirstAttempt(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	f := newCommandDocument(t)
	path, client := f.propose(t, commandDocumentWords, agentwire.PlanChange{Tool: commandSuggestTool, Arguments: commandJSON(t, map[string]string{
		"issue": f.issue, "artifact": f.artifact, "quote": commandDocumentQuote,
		"replace_with": commandDocumentReplacement, "body": newlyWaitingAsk,
	})})
	plan := f.readPlan(t, path)
	requireCommandStatus(t, "approve the suggestion's row", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	checks := installAtDirectCommit(t, waiting)
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments,
	})
	if err != nil || answer.Status != http.StatusBadRequest || !strings.Contains(string(answer.Body), "DECISION_BLOCK_IN_BODY") {
		t.Fatalf("the row = %d %s, %v; want 400 DECISION_BLOCK_IN_BODY", answer.Status, answer.Body, err)
	}
	if checks.Load() == 0 {
		t.Fatal("the row reached no commit, so no install overtook it")
	}
	landings, err := goingplan.Landings(t.Context(), f.db.Pool, plan.Run)
	if err != nil || len(landings) != 1 {
		t.Fatalf("landings = %+v (%v), want the refused row's", landings, err)
	}
	if landings[0].Answer.Status != http.StatusBadRequest || landings[0].Effect != nil {
		t.Fatalf("the refused row is recorded with status %d and effect %+v, want 400 and no effect", landings[0].Answer.Status, landings[0].Effect)
	}
	f.requireSuggestions(t, 0, 0)
}

//nolint:paralleltest // it sets a process-wide commit hook and swaps the default logger.
func TestAnUnkeyedWriteItsClientClosedIsLoggedAs499(t *testing.T) {
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "SCHEMA", "A closed client", "Plain spec.")
	logged := captureDebugLog(t)
	ctx, closeClient := context.WithCancel(context.Background())
	defer closeClient()
	docs.OnTransactionSchemaCheckForTest(closeClient)
	testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": "A message whose client leaves."}, "alice")
	handler.ServeHTTP(httptest.NewRecorder(), request.WithContext(ctx))
	if lines := routeLines(t, logged, http.MethodPost, "/api/v1/issues/{key}/messages"); !oneLineReads(lines, accesslog.StatusClientClosed) {
		t.Errorf("request lines %q, want one with status %d", lines, accesslog.StatusClientClosed)
	}
	if faults := errorLines(logged); len(faults) != 0 {
		t.Errorf("a write its client closed wrote level=ERROR lines:\n%s", strings.Join(faults, "\n"))
	}
	var stored int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from messages where issue_key = $1`, issue.Key).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("%d messages are stored after the client closed before the commit, want none", stored)
	}
}

func closeRigOnALiveDefaultBranchCheck(t *testing.T) closeRig {
	t.Helper()
	rig := newCloseRig(t, "VCLI")
	publishGatedSteps(t, rig.handler, rig.project, []string{})
	rig.verification(t, closeDocumentCheck)
	rig.protectedMerge(t, 70)
	rig.record(t, "d1", "pass", mergeCommit)
	rig.passStands(t, "d1", model.PassStandsYes)
	awaitBackgroundWrites(t, rig.served)
	awaitSettledDocuments(t, rig.database)
	return rig
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAVerifiedCloseAnInstallOvertakesReadsItsChecksAgain(t *testing.T) {
	useServedBlockSchema(t)
	rig := closeRigOnALiveDefaultBranchCheck(t)
	checks := installAtDirectCommit(t, schemaWithAttribute(t, "check", "when", hideFromMarkdown))
	response := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
	docs.OnTransactionSchemaCheckForTest(nil)
	wantCloseRefused(t, response, apicode.CloseCheckPending, "d1")
	if checks.Load() < 2 {
		t.Fatalf("the close reached %d commits, want the close that the install overtook and the recorded refusal", checks.Load())
	}
	if records, closed := rig.closeRecords(t), rig.events(t, "issue.closed"); records != 1 || closed != 0 || rig.status(t) == "done" {
		t.Fatalf("%d close answers and %d issue.closed events are stored, status %s; want one answer, no event and an open issue", records, closed, rig.status(t))
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAStatusCloseAnInstallOvertakesReadsItsChecksAgain(t *testing.T) {
	useServedBlockSchema(t)
	rig := closeRigOnALiveDefaultBranchCheck(t)
	checks := installAtDirectCommit(t, schemaWithAttribute(t, "check", "when", hideFromMarkdown))
	response := closeCheckPatch(t, rig.handler, rig.issue, "done")
	docs.OnTransactionSchemaCheckForTest(nil)
	closeCheckRefusal(t, response, http.StatusConflict, closeCheckNotPassing, "d1")
	if checks.Load() == 0 {
		t.Fatal("the close reached no commit, so no install overtook it")
	}
	if closed := rig.events(t, "issue.closed"); closed != 0 || rig.status(t) == "done" {
		t.Fatalf("%d issue.closed events are stored, status %s; want none and an open issue", closed, rig.status(t))
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestARepeatedVerifiedCloseReadsGitHubOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newInclusionCloseRig(t)
	attempt := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
	awaitBackgroundWrites(t, rig.served)
	awaitSettledDocuments(t, rig.database)
	checks := installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	response := rig.requestClose(t)
	docs.OnTransactionSchemaCheckForTest(nil)
	wantClosed(t, response, closeOutcomeClosed)
	if checks.Load() < 2 {
		t.Fatalf("the close reached %d commits, want a repeat after the first", checks.Load())
	}
	rig.requireDelivered(t, attempt, true)
	rig.requireCompares(t, 1)
	if records, closed := rig.closeRecords(t), rig.events(t, "issue.closed"); records != 1 || closed != 1 {
		t.Fatalf("%d close answers and %d issue.closed events are stored, want one of each", records, closed)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAPlanSelectionAnInstallOvertakesReadsItsBlocksAgain(t *testing.T) {
	useServedBlockSchema(t)
	rig := newTaskWorkflowRig(t)
	rig.serveRepositoryRead("acme/widgets")
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), "acme/widgets")
	pulls := serveOriginalPull(t, rig, http.StatusOK, "acme/widgets")
	document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md",
		":::plan_task{#check role=\"reviewer\"}\nCheck the pull request.\n:::\n")
	quietTour(t, rig.routeTour)
	checks := installAtDirectCommit(t, schemaWithAttribute(t, "plan_task", "workspace", func(attribute *pmdoc.BlockAttribute) {
		attribute.Default, attribute.CreatableSince = "worktree", attribute.Since
	}))
	response := rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
		"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
	})
	docs.OnTransactionSchemaCheckForTest(nil)
	selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select the plan that an install overtook", response, http.StatusOK))
	if checks.Load() < 2 {
		t.Fatalf("the selection reached %d commits, want a repeat after the first", checks.Load())
	}
	stored := readOriginalPullWorkflow(t, rig).Plan
	if stored == nil || stored.ID != selected.ID {
		t.Fatalf("the stored plan is %+v, want the selected plan %s", stored, selected.ID)
	}
	for _, plan := range []*model.PlanRecord{&selected, stored} {
		if len(plan.Tasks) != 1 || plan.Tasks[0].Workspace == nil || *plan.Tasks[0].Workspace != "worktree" {
			t.Fatalf("the plan's tasks are %+v, want the workspace that the installed schema gives the block", plan.Tasks)
		}
	}
	if reads := pulls.Load(); reads != 1 {
		t.Fatalf("the selection read the pull request from GitHub %d times, want 1", reads)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestATaskTakeAnInstallOvertakesJudgesItsSourceApprovalAgain(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		hidden        bool
		status, takes int
	}{
		{"the installed schema shows a citation of an unapproved version", "@v3", true, http.StatusConflict, 0},
		{"the installed schema changes no citation", "@v2", false, http.StatusOK, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useServedBlockSchema(t)
			rig := newTaskWorkflowRig(t)
			assignIssue(t, rig.handler, rig.issue.Key, "alice")
			publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{model.GatedStepSpec})
			writeTaskApprovalSpec(t, rig, rig.issue, 2, "Return two entries from this archive.")
			approveVersion(t, rig.handler, rig.issue.Document, "alice", 2)
			writeTaskApprovalSpec(t, rig, rig.issue, 3, "Return three entries from this archive.")
			keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{
				{id: "work", serves: "dispatch://" + rig.issue.Key + "/spec#b-limit" + tc.version},
			})
			installed := pmdoctest.CalloutKindCreatableSince(t, 2)
			if tc.hidden {
				installed = pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion())
				if err := pmdoc.Install(schemaWithAttribute(t, "plan_task", "serves", hideFromMarkdown)); err != nil {
					t.Fatalf("install the schema that hides the citation: %v", err)
				}
			}
			quietTour(t, rig.routeTour)
			checks := installAtDirectCommit(t, installed)
			response := takeTaskApprovalFixture(t, rig, "work", keys["work"], uuid.NewString())
			docs.OnTransactionSchemaCheckForTest(nil)
			wantStatus(t, "take the task that an install overtook", response, tc.status)
			if tc.status == http.StatusConflict {
				if code, reason := refusalOf(t, response); !strings.Contains(reason, "still needs its spec approval") {
					t.Fatalf("the refusal is %s %s, want the source's missing approval", code, reason)
				}
			}
			if checks.Load() < int32(1+tc.takes) {
				t.Fatalf("the take reached %d commits, want at least %d", checks.Load(), 1+tc.takes)
			}
			if attempts := rig.snapshot(t).Attempts; len(attempts) != tc.takes {
				t.Fatalf("the take stored %d attempts, want %d", len(attempts), tc.takes)
			}
		})
	}
}
