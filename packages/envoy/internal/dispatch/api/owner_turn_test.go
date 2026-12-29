package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const turnWriters = 30

func turnProject(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	created(t, "create project "+key, dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": key, "name": key}, "alice"))
}

func turnIssue(t *testing.T, handler http.Handler, project, title, spec string) model.Issue {
	t.Helper()
	return decodeBody[model.Issue](t, created(t, "create issue "+title, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": title, "spec": spec, "force": true}, "alice")))
}

func turnIssueDocument(t *testing.T, handler http.Handler, issue, name, content string) string {
	t.Helper()
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created(t, "add document "+name, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]any{"name": name, "content": content}, "alice"))).Artifact.ID
}

func turnParagraph(index int) string { return fmt.Sprintf("paragraph %02d", index) }

func turnParagraphs(count int) string {
	var text strings.Builder
	for index := range count {
		text.WriteString(turnParagraph(index) + "\n\n")
	}
	return text.String()
}

func turnEdits(t *testing.T, handler http.Handler, artifactID string, count int) []turnRequest {
	t.Helper()
	blocks := readDocumentPreconditionBlocks(t, handler, artifactID)
	if len(blocks) != count {
		t.Fatalf("document %s holds %d blocks, want one for each of its %d edits", artifactID, len(blocks), count)
	}
	return turnRequests(count, func(i int) turnRequest {
		if i%2 == 1 {
			return turnConditionalEdit(artifactID, turnParagraph(i), blocks[i])
		}
		return turnEdit(artifactID, turnParagraph(i))
	})
}

func turnConditionalEdit(artifactID, paragraph string, block documentPreconditionBlock) turnRequest {
	edit := turnEdit(artifactID, paragraph)
	edit.name = "conditional " + edit.name
	edit.body.(map[string]any)["precondition"] = map[string]any{
		"blocks": []map[string]string{{"id": block.ID, "token": block.Token}},
	}
	return edit
}

func breakTurnDocument(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	for _, statement := range []string{
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_updates where artifact_id = $1 and version < (select max(version) from doc_updates where artifact_id = $1)`,
		`update doc_updates set update = decode('deadbeef', 'hex') where artifact_id = $1`,
	} {
		if _, err := database.Pool.Exec(testwait.Context(t), statement, artifactID); err != nil {
			t.Fatalf("break the history of document %s: %s: %v", artifactID, statement, err)
		}
	}
}

type turnScene struct {
	holds, free turnRequest
	wait        []turnRequest
}

// If this test fails because it is brittle, delete it.
func TestWritersThatWaitForABusyOwnerHoldNoConnection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		scene func(t *testing.T, process *turnProcess) turnScene
	}{
		{"an issue's comments, asks, messages and reviews", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n")
			return turnScene{
				holds: turnComment(busy.Key, "the comment that holds the issue"),
				wait: slices.Concat(
					turnRequests(9, func(i int) turnRequest { return turnComment(busy.Key, fmt.Sprintf("comment %d", i)) }),
					turnRequests(9, func(i int) turnRequest { return turnAsk(busy.Key, fmt.Sprintf("Question %d?", i)) }),
					turnRequests(9, func(i int) turnRequest { return turnMessage(busy.Key, fmt.Sprintf("message %d", i)) }),
					turnRequests(3, func(i int) turnRequest { return turnReview(busy.PrimaryArtifactID, fmt.Sprintf("review %d", i)) }),
				),
			}
		}},
		{"an issue's records", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: slices.Concat(
					turnRequests(turnWriters/2, func(i int) turnRequest {
						return turnRequest{
							name: fmt.Sprintf("constraint %d", i), method: http.MethodPost, target: "/api/v1/issues/" + busy + "/constraints",
							body: map[string]any{"standard": fmt.Sprintf("Standard %d", i), "reference": "section 1"},
						}
					}),
					turnRequests(turnWriters/2, func(i int) turnRequest {
						return turnRequest{
							name: fmt.Sprintf("lens %d", i), method: http.MethodPost, target: "/api/v1/issues/" + busy + "/lenses",
							body: map[string]any{"on": "dispatch://" + busy, "kind": "trade-off"},
						}
					}),
				),
			}
		}},
		{"an issue's positional plans", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					request := newDispatchRequest(t, http.MethodPut, "/api/v1/issues/"+busy+"/plans/"+uuid.NewString(),
						defaultPlanBody(daemonSessionOf("TEST"), 1), "")
					request.Header.Set("Authorization", "Bearer agent-token")
					return turnRequest{name: fmt.Sprintf("positional plan %d", i), request: request}
				}),
			}
		}},
		{"an issue's task plans", func(t *testing.T, process *turnProcess) turnScene {
			rig := turnWorkflowRig(t, process)
			id := uuid.NewString()
			body := map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
			wantStatus(t, "select the task plan", rig.call(t, http.MethodPut, "/plans/"+id, rig.daemon, body), http.StatusOK)
			return turnScene{
				holds: turnComment(rig.issue.Key, "the comment that holds the task plan's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("task plan %d", i), request: rig.requestFor(t, http.MethodPut, "/plans/"+id, rig.daemon, body)}
				}),
			}
		}},
		{"an issue's task takes", func(t *testing.T, process *turnProcess) turnScene {
			rig := turnWorkflowRig(t, process)
			rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
			body := takeTaskBody(uuid.NewString(), uuid.NewString(), rig.revision(t, "work"))
			wantStatus(t, "take the task", rig.call(t, http.MethodPost, "/tasks/work/take", rig.daemon, body), http.StatusOK)
			return turnScene{
				holds: turnComment(rig.issue.Key, "the comment that holds the task's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("task take %d", i), request: rig.requestFor(t, http.MethodPost, "/tasks/work/take", rig.daemon, body)}
				}),
			}
		}},
		{"an issue's run reports", func(t *testing.T, process *turnProcess) turnScene {
			rig := turnWorkflowRig(t, process)
			rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
			team := uuid.NewString()
			attempt := rig.take(t, "work", team)
			worker := rig.worker(t, "session-turn-worker")
			binding := rig.confirm(t, attempt, team, worker)
			submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Finished work", Commit: taskWorkflowHead, Body: "{}"}}
			return turnScene{
				holds: turnComment(rig.issue.Key, "the comment that holds the report's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("run report %d", i), request: rig.reportRequest(t, attempt, worker, submission, uuid.NewString())}
				}),
			}
		}},
		{"an issue's ask waits", func(t *testing.T, process *turnProcess) turnScene {
			rig := turnWorkflowRig(t, process)
			architect := rig.worker(t, "session-turn-architect")
			wantStatus(t, "publish the architect", rig.call(t, http.MethodPut, "/role-holder-session-set", rig.daemon,
				map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
			ask := decodeBody[model.Ask](t, wantStatus(t, "open the architect's ask", rig.call(t, http.MethodPost, "/asks", architect,
				map[string]any{"question": "Which branch ships?"}), http.StatusCreated))
			snapshot := readPeopleSnapshot(t, rig.routeTour, rig.issue, tourPerson("alice"))
			var revision int
			for _, row := range snapshot.People.Asks {
				if row.ID == ask.ID {
					revision = row.Revision
				}
			}
			id := uuid.NewString()
			return turnScene{
				holds: turnComment(rig.issue.Key, "the comment that holds the ask wait's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("ask wait %d", i), request: rig.requestFor(t, http.MethodPut, "/workflow/waits/"+id, architect,
						map[string]any{"ask_id": ask.ID, "ask_revision": revision})}
				}),
			}
		}},
		{"an issue's task waits", func(t *testing.T, process *turnProcess) turnScene {
			rig := turnWorkflowRig(t, process)
			rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
			team := uuid.NewString()
			attempt := rig.take(t, "work", team)
			worker := rig.worker(t, "session-turn-worker")
			binding := rig.confirm(t, attempt, team, worker)
			workflow := decodeBody[report.IssueWorkflowSnapshot](t, wantStatus(t, "read the task key",
				rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
			var task string
			for _, held := range workflow.Attempts {
				if held.ID == attempt {
					task = held.TaskKey
				}
			}
			wait := report.TaskWaitDeclaration{TaskWaitProof: report.TaskWaitProof{
				Task: task, Attempt: attempt, Launch: 1, Session: worker.Token, TeamRun: team, BindingID: binding,
			}, WaitingOn: "The next check run", WakeAt: time.Now().Add(time.Hour)}
			return turnScene{
				holds: turnComment(rig.issue.Key, "the comment that holds the task wait's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("task wait %d", i), request: rig.requestFor(t, http.MethodPut, "/workflow/waits/"+uuid.NewString(), rig.daemon,
						map[string]any{"task_wait": wait})}
				}),
			}
		}},
		{"an issue's result supersessions", func(t *testing.T, process *turnProcess) turnScene {
			options, github := afterMergeGitHubOptions(t, nil)
			options.store, options.tracer = process.store, process.observer
			handler, database, _, served := newRegisteredTestServer(t, options)
			process.handler, process.store = handler, database
			rig := &afterMergeRig{handler: handler, database: database, served: served, github: github}
			issue := rig.issue(t, "Repeated measurements", branchNewestChecks)
			github.carry("main", branchNewestC)
			earlier := recordBranchResultAsPerson(t, handler, issue, "bob",
				resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run_branch": "main"}))
			later := recordBranchResultAsPerson(t, handler, issue, "bob",
				resultBody("c9", "pass", branchNewestC, map[string]any{"run_branch": "main"}))
			return turnScene{
				holds: turnComment(issue, "the comment that holds the measurement's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("supersession %d", i), method: http.MethodPut,
						target: "/api/v2/results/" + later.ID + "/supersession",
						body:   supersessionBody(earlier.ID, "The second measurement repeats the check after the gateway was repaired.")}
				}),
			}
		}},
		{"the gate's task carry", func(t *testing.T, process *turnProcess) turnScene {
			r, gate, head := turnJoinedGate(t, process)
			evidence := turnGateEvidence(t, gate, r.issue.Key, head, r.base)
			return turnScene{
				holds: turnOwnerHold(process, r.issue.Key),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("withdraw unrecorded carry %d", i), run: func(ctx context.Context) error {
						return gate.recordTaskCarry(ctx, r.issue.Key, mergewindowtest.Repo, settlementPull, r.base, head, evidence, false)
					}}
				}),
			}
		}},
		{"the gate's joined approval", func(t *testing.T, process *turnProcess) turnScene {
			r, gate, head := turnJoinedGate(t, process)
			evidence := turnGateEvidence(t, gate, r.issue.Key, head, r.base)
			if err := gate.recordTaskCarry(t.Context(), r.issue.Key, mergewindowtest.Repo, settlementPull, r.base, head, evidence, true); err != nil {
				t.Fatal(err)
			}
			evidence = turnGateEvidence(t, gate, r.issue.Key, head, r.base)
			return turnScene{
				holds: turnOwnerHold(process, r.issue.Key),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("confirm joined approval %d", i), run: func(ctx context.Context) error {
						return gate.confirmJoinedApproval(ctx, r.issue.Key, mergewindowtest.Repo, settlementPull, "main", r.base, head, evidence, false)
					}}
				}),
			}
		}},
		{"the gate's returned task head", func(t *testing.T, process *turnProcess) turnScene {
			r, gate, head := turnJoinedGate(t, process)
			snapshot, err := gate.s.readIssueWorkflow(t.Context(), r.issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			producer := snapshot.TaskWorkflow.MergeProducer(mergewindowtest.Repo, settlementPull)
			return turnScene{
				holds: turnOwnerHold(process, r.issue.Key),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("keep task head %d", i), run: func(ctx context.Context) error {
						_, err := gate.returnTaskHead(ctx, r.issue.Key, mergewindowtest.Repo, settlementPull, head, r.base, producer)
						return err
					}}
				}),
			}
		}},
		{"the gate's landed task carry", func(t *testing.T, process *turnProcess) turnScene {
			r, gate, head := turnJoinedGate(t, process)
			evidence := turnGateEvidence(t, gate, r.issue.Key, head, r.base)
			if err := gate.recordTaskCarry(t.Context(), r.issue.Key, mergewindowtest.Repo, settlementPull, r.base, head, evidence, true); err != nil {
				t.Fatal(err)
			}
			r.writeFact(t, settlementPull, "joined", head, "merged", head)
			snapshot, err := gate.s.readIssueWorkflow(t.Context(), r.issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			before := snapshot.TaskWorkflow
			pull := before.Pull(mergewindowtest.Repo, settlementPull)
			source := before.MergeProducer(mergewindowtest.Repo, settlementPull)
			if !before.JoinedDeliveryOwed(pull, source.Report) {
				t.Fatal("the protected merge owes no joined delivery")
			}
			if err := gate.recordLandedTaskCarry(t.Context(), before, pull, source, evidence.joinedProof.Tree, nil); err != nil {
				t.Fatal(err)
			}
			snapshot, err = gate.s.readIssueWorkflow(t.Context(), r.issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			current := snapshot.TaskWorkflow
			if current.JoinedDeliveryOwed(current.Pull(mergewindowtest.Repo, settlementPull), source.Report) {
				t.Fatal("the joined delivery was not recorded")
			}
			pull = current.Pull(mergewindowtest.Repo, settlementPull)
			source = current.MergeProducer(mergewindowtest.Repo, settlementPull)
			return turnScene{
				holds: turnOwnerHold(process, r.issue.Key),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("landed task carry %d", i), run: func(ctx context.Context) error {
						return gate.recordLandedTaskCarry(ctx, current, pull, source, evidence.joinedProof.Tree, nil)
					}}
				}),
			}
		}},
		{"the gate's merged joined inputs", func(t *testing.T, process *turnProcess) turnScene {
			r, gate, head := turnJoinedGate(t, process)
			r.writeFact(t, settlementPull, "joined", head, "merged", head)
			snapshot, err := gate.s.readIssueWorkflow(t.Context(), r.issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			prior := snapshot.TaskWorkflow
			pull := prior.Pull(mergewindowtest.Repo, settlementPull)
			source := prior.MergeProducer(mergewindowtest.Repo, settlementPull)
			if len(prior.UnheldJoinedInputs(source, pull)) == 0 {
				t.Fatal("the protected merge owes no input proof")
			}
			wait := turnRequests(turnWriters-1, func(i int) turnRequest {
				request := turnOwnerHold(process, r.issue.Key)
				request.name = fmt.Sprintf("unchanged issue %d", i)
				return request
			})
			wait = append(wait, turnRequest{name: "settle merged joined inputs", run: func(ctx context.Context) error {
				return gate.settleMergedJoinedInputs(ctx, prior, pull)
			}})
			return turnScene{holds: turnOwnerHold(process, r.issue.Key), wait: wait}
		}},
		{"a project's settings", func(t *testing.T, process *turnProcess) turnScene {
			repository := func(repo string) turnRequest {
				return turnRequest{
					name: "the default repository " + repo, method: http.MethodPut, target: "/api/v1/projects/TEST/default-repository",
					body: map[string]any{"repo": repo},
				}
			}
			return turnScene{
				holds: repository("acme/held"),
				wait: slices.Concat(
					turnRequests(turnWriters/2, func(i int) turnRequest { return repository(fmt.Sprintf("acme/widgets-%d", i)) }),
					turnRequests(turnWriters/2, func(i int) turnRequest {
						return turnRequest{
							name: fmt.Sprintf("default assignee %d", i), method: http.MethodPut, target: "/api/v1/projects/TEST/default-assignee",
							body: map[string]any{"assignee": "alice"},
						}
					}),
				),
			}
		}},
		{"a project's document", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			document := createProjectDocument(t, handler, "TEST", "handbook.md", "alpha\n").ID
			return turnScene{
				holds: turnDocumentComment(document, "the comment that holds the document"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnDocumentComment(document, fmt.Sprintf("comment %d", i))
				}),
			}
		}},
		{"the edits of an issue's two documents, and its comments", func(t *testing.T, process *turnProcess) turnScene {
			busy := turnIssue(t, process.handler, "TEST", "Busy", turnParagraphs(10))
			notes := turnIssueDocument(t, process.handler, busy.Key, "notes.md", turnParagraphs(10))
			return turnScene{
				holds: turnComment(busy.Key, "the comment that holds the issue"),
				wait: slices.Concat(
					turnEdits(t, process.handler, busy.PrimaryArtifactID, 10),
					turnEdits(t, process.handler, notes, 10),
					turnRequests(10, func(i int) turnRequest { return turnComment(busy.Key, fmt.Sprintf("comment %d", i)) }),
				),
			}
		}},
		{"the edits and named versions of a project's document, and its comments", func(t *testing.T, process *turnProcess) turnScene {
			document := createProjectDocument(t, process.handler, "TEST", "handbook.md", turnParagraphs(15)).ID
			edits := turnEdits(t, process.handler, document, 15)
			return turnScene{
				holds: edits[0],
				wait: slices.Concat(
					edits[1:],
					turnRequests(6, func(i int) turnRequest { return turnVersion(document, fmt.Sprintf("version %d", i)) }),
					turnRequests(10, func(i int) turnRequest { return turnDocumentComment(document, fmt.Sprintf("comment %d", i)) }),
				),
			}
		}},
		{"the uploads to a project's documents, and their renames", func(t *testing.T, process *turnProcess) turnScene {
			const project = "/api/v1/projects/TEST"
			createProjectDocument(t, process.handler, "TEST", "handbook.md", "alpha\n")
			renamed := make([]string, 6)
			for index := range renamed {
				renamed[index] = createProjectDocument(t, process.handler, "TEST", fmt.Sprintf("draft-%d.md", index), "alpha\n").ID
			}
			return turnScene{
				holds: turnUpload(project, "handbook.md", "the text that holds the documents\n"),
				wait: slices.Concat(
					turnRequests(12, func(i int) turnRequest {
						return turnUpload(project, fmt.Sprintf("new-%d.md", i), fmt.Sprintf("text %d\n", i))
					}),
					turnRequests(12, func(i int) turnRequest { return turnUpload(project, "handbook.md", fmt.Sprintf("text %d\n", i)) }),
					turnRequests(6, func(i int) turnRequest { return turnRename(renamed[i], fmt.Sprintf("title-%d.md", i)) }),
				),
			}
		}},
		{"the uploads to an issue, its named versions and renames", func(t *testing.T, process *turnProcess) turnScene {
			busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n")
			target := "/api/v1/issues/" + busy.Key
			notes := turnIssueDocument(t, process.handler, busy.Key, "notes.md", "alpha\n")
			renamed := make([]string, 6)
			for index := range renamed {
				renamed[index] = turnIssueDocument(t, process.handler, busy.Key, fmt.Sprintf("draft-%d.md", index), "alpha\n")
			}
			return turnScene{
				holds: turnUpload(target, "notes.md", "the text that holds the issue\n"),
				wait: slices.Concat(
					turnRequests(8, func(i int) turnRequest {
						return turnUpload(target, fmt.Sprintf("new-%d.md", i), fmt.Sprintf("text %d\n", i))
					}),
					turnRequests(8, func(i int) turnRequest { return turnUpload(target, "notes.md", fmt.Sprintf("text %d\n", i)) }),
					turnRequests(8, func(i int) turnRequest { return turnVersion(notes, fmt.Sprintf("version %d", i)) }),
					turnRequests(6, func(i int) turnRequest { return turnRename(renamed[i], fmt.Sprintf("title-%d.md", i)) }),
				),
			}
		}},
		{"the files of an agent's conversation", func(*testing.T, *turnProcess) turnScene {
			return turnScene{
				holds: turnFile("the-file-that-holds-the-conversation.txt"),
				wait:  turnRequests(turnWriters, func(i int) turnRequest { return turnFile(fmt.Sprintf("file-%d.txt", i)) }),
			}
		}},
		{"the rebuilds of an issue's documents", func(t *testing.T, process *turnProcess) turnScene {
			busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n")
			broken := make([]string, 12)
			for index := range broken {
				broken[index] = turnIssueDocument(t, process.handler, busy.Key, fmt.Sprintf("broken-%d.md", index), "alpha\n")
				breakTurnDocument(t, process.seen, broken[index])
			}
			return turnScene{
				holds: turnComment(busy.Key, "the comment that holds the issue"),
				wait: turnRequests(len(broken), func(i int) turnRequest {
					rebuild := turnRequest{
						name: "the rebuild of " + broken[i], method: http.MethodPost,
						target: "/api/v1/artifacts/" + broken[i] + "/rebuild", body: map[string]any{},
					}
					if i%2 == 1 {
						rebuild.body = map[string]any{"markdown": "beta\n"}
					}
					return rebuild
				}),
			}
		}},
		{"an issue's fields, status and claim", turnsOnOneIssue},
		{"the blockers and parents of a project's issues", turnsOnDependencies},
		{"a project's new issues and a person's state of its issues", turnsOnOneProject},
		{"an issue that its GitHub reference names again", turnsOnOneImport},
		{"Inbox read marks", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			seedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Read this thread")
			through := time.Now().UTC().Format(time.RFC3339Nano)
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("Inbox read %d", i), method: http.MethodPost, target: "/api/v1/me/inbox/read",
						body: map[string]any{"read_through": through, "issue": busy},
					}
				}),
			}
		}},
		{"Inbox dismissals", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			seedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Dismiss this thread")
			through := time.Now().UTC().Format(time.RFC3339Nano)
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("Inbox dismissal %d", i), method: http.MethodPost, target: "/api/v1/me/inbox/dismiss",
						body: map[string]any{"dismiss_through": through, "issue": busy},
					}
				}),
			}
		}},
		{"named Inbox marks", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			thread := seedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Mark this thread")
			through := time.Now().UTC().Format(time.RFC3339Nano)
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("named mark %d", i), method: http.MethodPatch, target: "/api/v2/me/marks/thread/" + thread,
						body: map[string]any{"read_through": through},
					}
				}),
			}
		}},
		{"thread read marks", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			thread := seedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Read this thread")
			through := time.Now().UTC().Format(time.RFC3339Nano)
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("thread read %d", i), method: http.MethodPut, target: "/api/v1/me/threads/" + thread + "/read",
						body: map[string]any{"read_through": through},
					}
				}),
			}
		}},
		{"project access", func(t *testing.T, process *turnProcess) turnScene {
			add := func(person string) turnRequest {
				return turnRequest{
					name: "give access to " + person, method: http.MethodPut,
					target: "/api/v2/projects/TEST/access/persons/" + person,
				}
			}
			return turnScene{
				holds: add("holder@example.com"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return add(fmt.Sprintf("reader-%d@example.com", i))
				}),
			}
		}},
		{"test events", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("test event %d", i), method: http.MethodPost,
						target: "/api/v1/issues/" + busy + "/_test/events", body: map[string]any{"type": "artifact.restored"},
					}
				}),
			}
		}},
		{"subscription removal requests", func(t *testing.T, process *turnProcess) turnScene {
			busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
			session := model.Actor{Kind: "session", ID: "ses_b1c2d3e4f5a6"}
			seedUnsubscribeEvent(t, process.store, issueOwner(busy), "subscription.remove_requested", session,
				map[string]any{"session_id": session.ID, "topics": []string{"dispatch.issue." + busy}}, time.Time{})
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("subscription removal request %d", i), method: http.MethodDelete,
						target: "/api/v2/issues/" + busy + "/subscribers/" + session.ID,
					}
				}),
			}
		}},
		{"subscription removal reports", func(t *testing.T, process *turnProcess) turnScene {
			busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
			session := model.Actor{Kind: "session", ID: "ses_b1c2d3e4f5a6"}
			request := seedUnsubscribeEvent(t, process.store, issueOwner(busy), "subscription.remove_requested", session,
				map[string]any{"session_id": session.ID, "topics": []string{"dispatch.issue." + busy}}, time.Time{})
			path := "/api/v2/agents/" + session.ID + "/unsubscribe-requests/" + events.EnvelopeEventID(request.ID) + "/report"
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					req := newDispatchRequest(t, http.MethodPut, path, map[string]any{"actor": session}, "")
					req.Header.Set("Authorization", "Bearer agent-token")
					return turnRequest{name: fmt.Sprintf("subscription removal report %d", i), request: req}
				}),
			}
		}},
		{"joins to an existing outage", func(t *testing.T, process *turnProcess) turnScene {
			rig := newBrokerTokenRigOn(t, testServerOptions{
				store: process.store, settle: time.Hour, testHooks: true,
				issueCreateScope: true, outageIssueProjects: []string{"TEST"},
			})
			process.handler = rig.handler
			caller := newBrokerCaller(t)
			rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "TEST"))
			path := "/api/v2/projects/TEST/legion-outages"
			joined := rig.serve(caller.presenting(t, http.MethodPost, path, "daemon", outageJoin(1, 1, "TEST-1/task", "launch refused")))
			wantStatus(t, "open the outage", joined, http.StatusOK)
			return turnScene{
				holds: turnRequest{
					name: "the project access write that holds the project", method: http.MethodPut,
					target: "/api/v2/projects/TEST/access/persons/holder@example.com",
				},
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("outage join %d", i),
						request: caller.presenting(t, http.MethodPost, path, "daemon",
							outageJoin(1, int64(i+2), fmt.Sprintf("TEST-1/task-%d", i), "launch refused")),
					}
				}),
			}
		}},
		{"a repository's deploys", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			created(t, "create the issue that names the repository", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "TEST", "title": "Deployed", "spec": "alpha\n", "repo": "acme/widgets", "force": true}, "alice"))
			deploy := func(program string) turnRequest {
				return turnRequest{name: "the deploy of " + program, method: http.MethodPost, target: "/api/v2/deploys", body: deployBody(program, afterMergeC2)}
			}
			return turnScene{
				holds: deploy("holder"),
				wait:  turnRequests(turnWriters, func(i int) turnRequest { return deploy(fmt.Sprintf("program-%d", i)) }),
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			turnProject(t, process.handler, "FREE")
			scene := test.scene(t, process)
			free := turnIssue(t, process.handler, "FREE", "Free", "alpha\n").Key
			requireTurnsSucceed(t, process.send(t, turnComment(free, "alice's first comment, which stores her node of the graph")))
			scene.free = turnComment(free, "the comment on a free issue")

			holder := process.sendHeld(t, scene.holds)
			waiting := process.sendAll(t, scene.wait)
			count := process.awaitPlaces(t, "each writer of the busy owner to wait somewhere", waiting...)
			if count.AtLock != 0 || count.ForConnection != 0 || count.InMemory != len(waiting) {
				t.Fatalf("of %d writers behind %s, %s; want all of them in memory", len(waiting), holder.name, count)
			}
			used := process.store.Pool.Stat().AcquiredConns()
			if count.InMemory == len(waiting) {
				used = testwait.Until(t, "the pool to have back each connection that the waiting writers released", func() (int32, bool) {
					used := process.store.Pool.Stat().AcquiredConns()
					return used, used == 1
				})
			}
			if used != 1 {
				t.Errorf("%d of the pool's %d connections are in use while one writer works, want 1", used, turnPoolSize)
			}
			process.requireAnswered(t, process.send(t, scene.free), "while another owner is busy")
			holder.holds.release()
			requireTurnsSucceed(t, append(waiting, holder)...)
		})
	}
}

func turnWorkflowRig(t *testing.T, process *turnProcess) taskWorkflowRig {
	t.Helper()
	tour := newRouteTourOn(t, process.observer, process.store)
	process.handler, process.store = tour.handler, tour.database
	issue := tour.issue(t)
	return taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
}

func turnOwnerHold(process *turnProcess, issue string) turnRequest {
	return turnRequest{name: "the unchanged issue's holder", run: func(ctx context.Context) error {
		tx, err := process.store.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return store.LockOwner(ctx, tx, store.IssueOwner(issue))
		})
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		return tx.Commit(ctx)
	}}
}

func turnJoinedGate(t *testing.T, process *turnProcess) (joinedInputRig, *GateReader, string) {
	t.Helper()
	r := newJoinedInputRigOn(t, turnWorkflowRig(t, process))
	const inputPull = settlementPull + 1
	input := r.commit(t, r.base, "The joined input", map[string]string{"input.txt": "input\n"})
	head := r.commit(t, input, "The joined delivery", map[string]string{"joined.txt": "joined\n"})
	r.open(t, inputPull, "input", input)
	r.open(t, settlementPull, "joined", head)
	r.h.Exec(`update pull_request_heads
		set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
		where repo = $1 and number = any($2)`, mergewindowtest.Repo, []int{inputPull, settlementPull}, r.base)
	r.setPlan(t, map[string]any{"id": "input", "role": "implementer"},
		map[string]any{"id": "input-review", "role": "reviewer", "attests": []string{"input"}},
		map[string]any{"id": "joined", "role": "joiner", "needs": []string{"input"}, "merges": true},
		map[string]any{"id": "joined-review", "role": "reviewer", "attests": []string{"joined"}})
	r.run(t, "input", "session-turn-input", input, inputPull, "{}")
	r.run(t, "input-review", "session-turn-input-review", input, inputPull, "{}")
	r.run(t, "joined", "session-turn-joined", head, settlementPull, "")
	r.run(t, "joined-review", "session-turn-joined-review", head, settlementPull, "{}")
	r.deps.Store = process.store
	return r, NewGateReader(r.deps, nil), head
}

func turnGateEvidence(t *testing.T, gate *GateReader, issue, head, base string) taskGateResult {
	t.Helper()
	snapshot, err := gate.s.readIssueWorkflow(t.Context(), issue)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := gate.taskMergeEvidence(t.Context(), snapshot.TaskWorkflow, head, mergewindowtest.Repo, base, settlementPull)
	if err != nil || !evidence.accepted || len(evidence.missing) != 0 || evidence.joinedProof == nil {
		t.Fatalf("the joined carry evidence is %+v, %v", evidence, err)
	}
	evidence.verificationBasis.Branch = "joined"
	return evidence
}

func TestAnInboxMarkWaitsForAnEarlierWriterOfItsItem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-marks", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	first := turnIssue(t, process.handler, "TEST", "First", "alpha\n").Key
	second := turnIssue(t, process.handler, "TEST", "Second", "alpha\n").Key
	thread := seedUnreadThread(t, process.handler, "/api/v1/issues/"+second+"/comments", "Mark after the earlier writer")
	hold := holdIssueElsewhere(t, database, first)
	granted := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	testcleanup.Add(t, func() {
		select {
		case <-release:
		default:
			close(release)
		}
		hold.Release()
		testwait.ReceiveInCleanup(t, "the earlier writer to finish", done)
	})
	go func() {
		tx, err := process.store.Pool.BeginInTurn(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
			return store.LockOwners(ctx, tx, store.IssueOwner(first), store.IssueOwner(second))
		})
		if err == nil {
			close(granted)
			<-release
			err = tx.Commit(context.Background())
		}
		done <- err
		close(done)
	}()
	testwait.Until(t, "the earlier writer to wait on the first issue", func() (int, bool) {
		count := lockWaitersOf(t, hold, process)
		return count, count == 1
	})
	mark := process.send(t, turnRequest{
		name: "the later mark of the second issue", method: http.MethodPut,
		target: "/api/v1/me/threads/" + thread + "/read",
		body:   map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)},
	})
	count := process.awaitPlaces(t, "the later mark to wait for the earlier writer", mark)
	if count.InMemory != 1 || count.Answered != 0 || count.AtLock != 0 {
		t.Fatalf("the later mark: %s; want it waiting in memory behind the earlier writer", count)
	}
	hold.Release()
	testwait.Receive(t, "the earlier writer to hold both items", granted)
	if mark.answered() {
		t.Fatalf("the mark passed the earlier writer: %s", mark.answer())
	}
	close(release)
	if err := testwait.Receive(t, "the earlier writer to commit", done); err != nil {
		t.Fatalf("the earlier writer: %v", err)
	}
	requireTurnsSucceed(t, mark)
}

func TestAnInboxMarkOfAFreeItemNeedsNoWaitingPlace(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-free-mark", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	var owners []store.Owner
	var requests []turnRequest
	var busyThread string
	for index := range 8 {
		issue := turnIssue(t, process.handler, "TEST", fmt.Sprintf("Busy %d", index), "alpha\n").Key
		owners = append(owners, store.IssueOwner(issue))
		requests = append(requests, turnComment(issue, fmt.Sprintf("waiting comment %d", index)))
		if index == 0 {
			busyThread = seedUnreadThread(t, process.handler, "/api/v1/issues/"+issue+"/comments", "A busy thread")
		}
	}
	free := turnIssue(t, process.handler, "TEST", "Free", "alpha\n").Key
	seedUnreadThread(t, process.handler, "/api/v1/issues/"+free+"/comments", "A free thread")
	hold := holdElsewhere(t, database, owners...)
	waiting := process.sendAll(t, requests)
	testwait.Until(t, "all eight waiting places to be taken", func() (int, bool) {
		count := lockWaitersOf(t, hold, process)
		return count, count == 8
	})
	markOfBusyItem := process.send(t, turnRequest{
		name: "the Inbox mark of a busy item", method: http.MethodPut,
		target: "/api/v1/me/threads/" + busyThread + "/read",
		body:   map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)},
	})
	count := process.awaitPlaces(t, "the mark of the busy item to wait while all eight places are taken", markOfBusyItem)
	if count.InMemory != 1 || count.AtLock != 0 || count.ForConnection != 0 || count.Answered != 0 {
		t.Fatalf("the mark of the busy item: %s; want it waiting in memory", count)
	}
	process.requireAnswered(t, process.send(t, turnRequest{
		name: "the Inbox mark of a free item", method: http.MethodPost, target: "/api/v1/me/inbox/read",
		body: map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano), "issue": free},
	}), "while all eight waiting places are taken")
	hold.Release()
	requireTurnsSucceed(t, append(waiting, markOfBusyItem)...)
}

func TestAnInboxMarkIsNeitherRefusedNorCountedAtAFullQueue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-full-marks", turnPoolSize)
	limits := process.store.Pool.TurnLimits()
	limits.Requests = 2
	process.store.Pool.SetTurnLimitsForTest(limits)
	turnProject(t, process.handler, "TEST")
	busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
	thread := seedUnreadThread(t, process.handler, "/api/v1/issues/"+busy+"/comments", "Mark this thread")
	through := time.Now().UTC().Format(time.RFC3339Nano)
	marks := []turnRequest{
		{name: "a thread's read mark", method: http.MethodPut, target: "/api/v1/me/threads/" + thread + "/read", body: map[string]any{"read_through": through}},
		{name: "a named mark", method: http.MethodPatch, target: "/api/v2/me/marks/thread/" + thread, body: map[string]any{"read_through": through}},
		{name: "a read of the Inbox", method: http.MethodPost, target: "/api/v1/me/inbox/read", body: map[string]any{"read_through": through, "issue": busy}},
		{name: "a dismissal", method: http.MethodPost, target: "/api/v1/me/inbox/dismiss", body: map[string]any{"dismiss_through": through, "issue": busy}},
	}
	hold := holdIssueElsewhere(t, database, busy)
	waiting := process.sendAll(t, marks)
	if count := process.awaitPlaces(t, "the marks to wait before any other write", waiting...); count.Answered != 0 {
		t.Fatalf("the marks before any other write: %s; want each of them waiting", count)
	}
	for index := range limits.Requests {
		waiting = append(waiting, process.send(t, turnComment(busy, fmt.Sprintf("comment %d beside the marks", index))))
	}
	if count := process.awaitPlaces(t, "as many comments as may wait", waiting...); count.Answered != 0 {
		t.Fatalf("the marks and %d comments: %s; want each of them waiting", limits.Requests, count)
	}
	full := process.send(t, turnComment(busy, "the comment that finds the queue full"))
	testwait.Receive(t, "the comment that finds the queue full to be answered", full.done)
	if full.response.Code != http.StatusTooManyRequests {
		t.Fatalf("the comment that finds the queue full: %s, want 429", full.answer())
	}
	late := process.sendAll(t, marks)
	if count := process.awaitPlaces(t, "the marks at a full queue to wait", late...); count.Answered != 0 {
		t.Fatalf("the marks at a full queue: %s; want each of them waiting", count)
	}
	hold.Release()
	requireTurnsSucceed(t, append(waiting, late...)...)
}

func TestAnInboxMarkWaitsForHeldRowsWithoutAConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-held-rows", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Unread", "alpha\n").Key
	first := seedUnreadThread(t, process.handler, "/api/v1/issues/"+issue+"/comments", "First unread thread")
	seedUnreadThread(t, process.handler, "/api/v1/issues/"+issue+"/comments", "Second unread thread")
	held := holdGateRow(t, database, "the first unread thread",
		`select 1 from user_threads where login = 'alice' and thread_id = $1 for no key update`, first)
	mark := process.send(t, turnRequest{
		name: "the mark of held rows", method: http.MethodPost, target: "/api/v1/me/inbox/read",
		body: map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano), "issue": issue},
	})
	count := process.awaitPlaces(t, "the mark to give its connection back while rows are held", mark)
	if count.InMemory != 1 || count.AtLock != 0 || count.ForConnection != 0 || count.Answered != 0 {
		t.Fatalf("the mark of held rows: %s; want it waiting in memory with no connection", count)
	}
	held.release()
	requireTurnsSucceed(t, mark)
	if got := markedBy(t, mark.response); got != 2 {
		t.Fatalf("the mark changed %d threads once the rows were free, want both", got)
	}
}

// The writers fill the queue of the busy issue, and wait for longer than the time after which each
// of them keeps its place at that issue alone.
func TestOneWriterOfAProcessStandsAtALockAnotherProcessHolds(t *testing.T) {
	t.Parallel()
	const writers = turnQueue
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-one", writers+turnPoolSize)
	turnProject(t, process.handler, "TEST")
	busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n")
	other := holdIssueElsewhere(t, database, busy.Key)

	waiting := process.sendAll(t, turnRequests(writers, func(i int) turnRequest {
		request := turnComment(busy.Key, fmt.Sprintf("comment %d", i))
		request.key = fmt.Sprintf("behind-another-process-%d", i)
		return request
	}))
	requireOneStands := func(when string) {
		t.Helper()
		count := process.awaitPlaces(t, "each writer of the busy issue to wait somewhere", waiting...)
		if count.AtLock != 1 || count.ForConnection != 0 || count.InMemory != writers-1 {
			t.Errorf("%s, of %d writers behind another process's lock, %s; want 1 at the lock and %d in memory", when, writers, count, writers-1)
		}
		if standing := lockWaitersOf(t, other, process); standing != 1 {
			t.Errorf("%s, pg_stat_activity shows %d connections of the process at the lock, want 1", when, standing)
		}
	}
	requireOneStands("at once")
	release := process.store.Pool.TurnLimits().Release
	testwait.Span(t, release+time.Second, "each writer waits past the release of what is free")
	requireOneStands(fmt.Sprintf("after more than %s", release))
	other.Release()
	requireTurnsSucceed(t, waiting...)
	for _, call := range waiting {
		if stored := commentsNamed(t, process.seen, busy.Key, call.name); stored != 1 {
			t.Errorf("%s is stored %d times, want once", call.name, stored)
		}
	}
}

func whoWaitsForWhom(t *testing.T, database *store.Store) string {
	t.Helper()
	var waits string
	if err := database.Pool.QueryRow(testwait.ReadingContext(t), `
		select coalesce(string_agg(format('%s waits on %s for %s, whose last statement is %s', w.pid, w.query, b.pid, b.query), E'\n'), '')
		from pg_stat_activity w, unnest(pg_blocking_pids(w.pid)) blocker join pg_stat_activity b on b.pid = blocker
		where w.datname = current_database() and w.wait_event_type = 'Lock'`).Scan(&waits); err != nil {
		t.Fatalf("read who waits for whom: %v", err)
	}
	return waits
}

func holdIssueElsewhere(t *testing.T, database *store.Store, keys ...string) *lockstep.Hold {
	t.Helper()
	owners := make([]store.Owner, len(keys))
	for index, key := range keys {
		owners[index] = store.IssueOwner(key)
	}
	return holdElsewhere(t, database, owners...)
}

func holdElsewhere(t *testing.T, database *store.Store, owners ...store.Owner) *lockstep.Hold {
	t.Helper()
	hold := &lockstep.Hold{Name: fmt.Sprintf("the locks of %v in another process", owners), Step: lockstep.StepOwner}
	lockstep.Begin(t, database, hold)
	if err := storetest.LetSitIdle(context.Background(), hold.Tx); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwners(context.Background(), hold.Tx, owners...); err != nil {
		t.Fatalf("hold %s: %v", hold.Name, err)
	}
	return hold
}

func lockWaitersOf(t *testing.T, hold *lockstep.Hold, process *turnProcess) int {
	t.Helper()
	standing, err := storetest.LockWaitersFrom(testwait.ReadingContext(t), hold.Tx, process.application)
	if err != nil {
		t.Fatal(err)
	}
	return standing
}

const (
	turnPlaces     = 8
	turnBusyIssues = 20
)

// If this test fails because it is brittle, delete it.
func TestTheWritersOfManyBusyIssuesHoldAtMostEightConnections(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	turnProject(t, process.handler, "FREE")
	free := turnIssue(t, process.handler, "FREE", "Free", "alpha\n")
	keys := make([]string, turnBusyIssues)
	for index := range keys {
		keys[index] = turnIssue(t, process.handler, "TEST", fmt.Sprintf("Busy %d", index), "alpha\n").Key
	}
	other := holdIssueElsewhere(t, database, keys...)

	requests := turnRequests(2*turnBusyIssues, func(i int) turnRequest {
		return turnComment(keys[i%turnBusyIssues], fmt.Sprintf("comment %d", i))
	})
	waiting := process.sendAll(t, requests)
	process.awaitPlaces(t, "each write to a busy issue to wait somewhere", waiting...)
	standing := testwait.Until(t, "the process to stand at the busy issues' locks", func() (int, bool) {
		standing := lockWaitersOf(t, other, process)
		return standing, standing >= turnPlaces
	})
	if standing != turnPlaces {
		t.Errorf("%d connections of the process wait at a lock for %d busy issues, want %d", standing, turnBusyIssues, turnPlaces)
	}
	process.requireAnswered(t, process.send(t, turnComment(free.Key, "the comment on a free issue")), fmt.Sprintf("while %d issues are busy", turnBusyIssues))
	other.Release()
	requireTurnsSucceed(t, waiting...)
}

// If this test fails because it is brittle, delete it.
func TestAWriterHoldsNoConnectionWhileAnotherStillPublishesItsDocument(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Marked", "alpha\n")
	document := issue.PrimaryArtifactID
	if err := process.documents.ArmLiveWritePause(document, docs.PauseAfterCommit); err != nil {
		t.Fatalf("arm the pause before the publish: %v", err)
	}
	release := func() (bool, error) { return process.documents.ReleaseLiveWritePause(document, docs.PauseAfterCommit) }
	testcleanup.Add(t, func() { _, _ = release() })
	marks := turnComment(issue.Key, "the comment that marks the document")
	marks.body = map[string]any{"body": marks.name, "anchor": map[string]any{"artifact": "spec", "quote": "alpha"}}
	marking := process.send(t, marks)
	if err := process.documents.AwaitLiveWriteParked(testwait.Context(t), document, docs.PauseAfterCommit); err != nil {
		t.Fatalf("the comment never came to publish its mark: %v", err)
	}
	next := process.send(t, turnComment(issue.Key, "the next comment"))
	if place := process.awaitPlaces(t, "the next writer to answer or to wait", next); place.InMemory != 1 {
		t.Errorf("while the document is still to publish, its next writer is not in memory: %s", place)
	}
	if _, err := release(); err != nil {
		t.Fatalf("let the document publish: %v", err)
	}
	requireTurnsSucceed(t, marking, next)
}

// If this test fails because it is brittle, delete it.
func TestAWriterHoldsNoConnectionWhileAnotherStillPublishesItsSecondDocument(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	documents := make([]string, 2)
	owners := make([]store.Owner, len(documents))
	for index := range documents {
		documents[index] = createProjectDocument(t, process.handler, "TEST", fmt.Sprintf("document-%d.md", index), turnParagraphs(2)).ID
		owners[index] = store.ArtifactOwner(documents[index])
	}
	second := documents[1]
	if err := process.documents.ArmLiveWritePause(second, docs.PauseAfterCommit); err != nil {
		t.Fatalf("arm the pause before the second publish: %v", err)
	}
	release := func() (bool, error) { return process.documents.ReleaseLiveWritePause(second, docs.PauseAfterCommit) }
	wrote := make(chan error, 1)
	testcleanup.Add(t, func() { _, _ = release() })
	go func() {
		wrote <- func() error {
			ctx := testwait.Context(t)
			tx, err := process.store.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwners(ctx, tx, owners...)
			})
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			joined, ledger := process.documents.Join(ctx, tx)
			defer ledger.Discard()
			for _, document := range documents {
				edit := []model.EditOp{{Op: "replace", Find: turnParagraph(0), With: "both changed"}}
				if _, err := process.documents.ApplyOps(joined, document, edit, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
					return err
				}
			}
			return ledger.Commit(ctx)
		}()
	}()
	if err := process.documents.AwaitLiveWriteParked(testwait.Context(t), second, docs.PauseAfterCommit); err != nil {
		t.Fatalf("the write of both documents never came to publish the second: %v", err)
	}
	next := process.send(t, turnEdit(second, turnParagraph(1)))
	if place := process.awaitPlaces(t, "the next writer of the second document to answer or to wait", next); place.InMemory != 1 {
		t.Errorf("while the second document is still to publish, its next writer is not in memory: %s", place)
	}
	if used := process.store.Pool.Stat().AcquiredConns(); used != 0 {
		t.Errorf("%d connections are in use while the only work left is a publish, want none", used)
	}
	if _, err := release(); err != nil {
		t.Fatalf("let the second document publish: %v", err)
	}
	if err := testwait.Receive(t, "the write of both documents to return", wrote); err != nil {
		t.Errorf("write both documents: %v", err)
	}
	requireTurnsSucceed(t, next)
}

// If this test fails because it is brittle, delete it.
func TestARemovalThatWaitsForABusyIssueHoldsNoConnection(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n")
	document := emptyDocument(t, process.handler, busy.Key, "Draft notes")
	holder := process.sendHeld(t, turnComment(busy.Key, "the comment that holds the issue"))
	removal := process.send(t, turnRequest{
		name: "the removal", method: http.MethodDelete, target: "/api/v1/artifacts/" + document.ID,
	})
	if place := process.awaitPlaces(t, "the removal to answer or to wait", removal); place.InMemory != 1 {
		t.Errorf("behind a writer of its issue the removal is not in memory: %s", place)
	}
	holder.holds.release()
	requireTurnsSucceed(t, holder, removal)
}

const turnQueue = 32

func (p *turnProcess) requireToldToTryAgain(t *testing.T, call *turnCall, names string) {
	t.Helper()
	if code := refusalCode(call.response.Body.Bytes()); call.response.Code != http.StatusTooManyRequests || code != turnQueueFull {
		t.Errorf("%s answered %s, want 429 %s", call.name, call.answer(), turnQueueFull)
	}
	if body := call.response.Body.String(); !strings.Contains(body, names) {
		t.Errorf("%s answered %s, want a text that names %s", call.name, body, names)
	}
	if after := call.response.Header().Get("Retry-After"); after != "1" && after != "2" && after != "3" {
		t.Errorf("%s carries Retry-After %q, want 1 to 3 seconds", call.name, after)
	}
	p.requireOneRefusalCounted(t, call.name)
}

const turnQueueFull = "EDIT_QUEUE_FULL"

func (p *turnProcess) requireOneRefusalCounted(t *testing.T, after string) {
	t.Helper()
	counted := fmt.Sprintf("error=%q} 1\n", turnQueueFull)
	if served := string(p.metrics.Text(accesslog.OverloadRefusalsMetric)); strings.Count(served, counted) != 1 {
		t.Errorf("the count of refused answers after %s is not one %s:\n%s", after, turnQueueFull, served)
	}
}

func (p *turnProcess) awaitNoneAnswered(t *testing.T, what string, calls ...*turnCall) {
	t.Helper()
	p.awaitPlaces(t, what, calls...)
	for _, call := range calls {
		if call.answered() {
			t.Errorf("%s: %s answered %s, want it waiting", what, call.name, call.answer())
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

func (p *turnProcess) releaseAfter(limit time.Duration) {
	limits := p.store.Pool.TurnLimits()
	limits.Release = limit
	p.store.Pool.SetTurnLimitsForTest(limits)
}

func turnChildIssue(t *testing.T, handler http.Handler, parent, title string) model.Issue {
	t.Helper()
	return decodeBody[model.Issue](t, created(t, "create issue "+title, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": legionProjectOf(parent), "title": title, "parent": parent, "force": true}, "alice")))
}

type turnWait struct {
	write  turnRequest
	stored func(t *testing.T) int
}

type turnWaits func(t *testing.T, process *turnProcess, issue model.Issue, count int) []turnWait

func commentsThatWait(_ *testing.T, process *turnProcess, issue model.Issue, count int) []turnWait {
	waits := make([]turnWait, count)
	for index := range waits {
		name := fmt.Sprintf("comment %d", index)
		waits[index] = turnWait{turnComment(issue.Key, name), func(t *testing.T) int { return commentsNamed(t, process.seen, issue.Key, name) }}
	}
	return waits
}

func conditionalEditsThatWait(t *testing.T, process *turnProcess, issue model.Issue, count int) []turnWait {
	t.Helper()
	blocks := readDocumentPreconditionBlocks(t, process.handler, issue.PrimaryArtifactID)
	if len(blocks) != count {
		t.Fatalf("the spec of %s holds %d blocks, want one for each of its %d edits", issue.Key, len(blocks), count)
	}
	waits := make([]turnWait, count)
	for index := range waits {
		waits[index] = turnWait{turnConditionalEdit(issue.PrimaryArtifactID, turnParagraph(index), blocks[index]), func(t *testing.T) int {
			stored := 0
			for line := range strings.SplitSeq(readDocumentPrecondition(t, process.handler, issue.PrimaryArtifactID).Markdown, "\n") {
				if line == turnParagraph(index)+", edited" {
					stored++
				}
			}
			return stored
		}}
	}
	return waits
}

func marksThatWait(t *testing.T, process *turnProcess, issue model.Issue, count int) []turnWait {
	t.Helper()
	waits := make([]turnWait, count)
	for index := range waits {
		thread := seedUnreadThread(t, process.handler, "/api/v1/issues/"+issue.Key+"/comments", fmt.Sprintf("Unread thread %d", index))
		waits[index] = turnWait{turnRequest{
			name: fmt.Sprintf("Inbox mark %d", index), method: http.MethodPut, target: "/api/v1/me/threads/" + thread + "/read",
			body: map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)},
		}, func(t *testing.T) int {
			return int(countRows(t, process.seen, `select count(*) from user_threads where login = 'alice' and thread_id = $1 and not unread`, thread))
		}}
	}
	return waits
}

// If this test fails because it is brittle, delete it.
func TestTheWriterPastTheQueuesLengthIsToldToTryAgain(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		waits turnWaits
	}{
		{"a comment", commentsThatWait},
		{"an edit with a precondition", conditionalEditsThatWait},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			busy := turnIssue(t, process.handler, "TEST", "Busy", turnParagraphs(turnQueue+1))
			waits := test.waits(t, process, busy, turnQueue+1)
			holder := process.sendHeld(t, turnComment(busy.Key, "the comment that holds the issue"))
			sent := process.sendAll(t, turnRequests(len(waits), func(i int) turnRequest {
				request := waits[i].write
				request.key = fmt.Sprintf("past-the-queue-%d", i)
				return request
			}))
			testwait.Until(t, "one write to be refused and the others to wait in memory (where each stood)", func() (turnCount, bool) {
				count := process.count(t, sent)
				return count, count.Answered == 1 && count.InMemory == turnQueue
			})
			past := slices.IndexFunc(sent, (*turnCall).answered)
			process.requireToldToTryAgain(t, sent[past], "issue "+busy.Key)
			holder.holds.release()
			requireTurnsSucceed(t, append(slices.Delete(slices.Clone(sent), past, past+1), holder)...)
			if stored := waits[past].stored(t); stored != 0 {
				t.Errorf("%s was refused and is stored %d times, want nothing of it stored", sent[past].name, stored)
			}
			for range 2 {
				requireTurnsSucceed(t, process.send(t, sent[past].turnRequest))
			}
			for index, call := range sent {
				if stored := waits[index].stored(t); stored != 1 {
					t.Errorf("%s is stored %d times, want once", call.name, stored)
				}
			}
			process.requireOneRefusalCounted(t, "each write is stored")
		})
	}
}

func commentsNamed(t *testing.T, database *store.Store, issue, body string) int {
	t.Helper()
	var stored int
	if err := database.Pool.QueryRow(testwait.ReadingContext(t),
		`select count(*) from comments where issue_key = $1 and body = $2`, issue, body).Scan(&stored); err != nil {
		t.Fatalf("count the comments of %s: %v", issue, err)
	}
	return stored
}

const turnTestRelease = 200 * time.Millisecond

// If this test fails because it is brittle, delete it.
func TestAWriterIsNeverRefusedForTheTimeThatItWaits(t *testing.T) {
	t.Parallel()
	for _, hold := range []struct {
		name string
		hold func(t *testing.T, process *turnProcess, issue string) (release func())
	}{
		{"in memory, behind a writer of its process", func(t *testing.T, process *turnProcess, issue string) func() {
			return process.sendHeld(t, turnComment(issue, "the comment that holds the issue")).holds.release
		}},
		{"in line, behind another process", func(t *testing.T, process *turnProcess, issue string) func() {
			return holdIssueElsewhere(t, process.seen, issue).Release
		}},
		{"with no place in line, behind another process", func(t *testing.T, process *turnProcess, issue string) func() {
			keys := make([]string, turnPlaces)
			for index := range keys {
				keys[index] = turnIssue(t, process.handler, "TEST", fmt.Sprintf("Busy too %d", index), "alpha\n").Key
			}
			other := holdIssueElsewhere(t, process.seen, append(slices.Clone(keys), issue)...)
			standing := process.sendAll(t, turnRequests(turnPlaces, func(i int) turnRequest { return turnComment(keys[i], fmt.Sprintf("comment %d", i)) }))
			testwait.Until(t, "the writers of the other issues to take each place in line", func() (int, bool) {
				taken := lockWaitersOf(t, other, process)
				return taken, taken == turnPlaces
			})
			return func() {
				other.Release()
				requireTurnsSucceed(t, standing...)
			}
		}},
	} {
		for _, test := range []struct {
			name  string
			waits turnWaits
		}{
			{"a comment", commentsThatWait},
			{"an edit with a precondition", conditionalEditsThatWait},
			{"an Inbox mark", marksThatWait},
		} {
			t.Run(test.name+" "+hold.name, func(t *testing.T) {
				t.Parallel()
				process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
				process.releaseAfter(turnTestRelease)
				turnProject(t, process.handler, "TEST")
				issue := turnIssue(t, process.handler, "TEST", "Busy", turnParagraphs(1))
				wait := test.waits(t, process, issue, 1)[0]
				wait.write.key = "waits-past-the-release"
				release := hold.hold(t, process, issue.Key)
				waiting := process.send(t, wait.write)
				process.awaitPlaces(t, "the writer to wait", waiting)
				testwait.Span(t, 3*turnTestRelease, "the writer waits past the release of what is free")
				if waiting.answered() {
					t.Fatalf("%s answered %s while its issue was busy", waiting.name, waiting.answer())
				}
				release()
				requireTurnsSucceed(t, waiting)
				requireTurnsSucceed(t, process.send(t, wait.write))
				if stored := wait.stored(t); stored != 1 {
					t.Errorf("%s, sent again under its key, is stored %d times, want once", waiting.name, stored)
				}
			})
		}
	}
}

func TestAWriterInLineForTwoLocksIsNotRefusedForTheTimeOfBoth(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-two", turnPoolSize)
	process.releaseAfter(turnTestRelease)
	turnProject(t, process.handler, "TEST")
	parent := turnIssue(t, process.handler, "TEST", "Parent", "alpha\n").Key
	child := turnChildIssue(t, process.handler, parent, "Child").Key
	holds := []*lockstep.Hold{holdIssueElsewhere(t, database, parent), holdIssueElsewhere(t, database, child)}
	write := turnPatch(child, "the status that needs the issue and its parent", map[string]any{"status": "in_progress"})
	write.key = "waits-for-two"
	before := countRows(t, database, `select count(*) from events where issue_key = $1`, child)
	waiting := process.send(t, write)
	for len(holds) > 0 {
		at := testwait.Until(t, "the write to stand in line for a lock that is still held", func() (int, bool) {
			at := slices.IndexFunc(holds, func(hold *lockstep.Hold) bool { return lockWaitersOf(t, hold, process) == 1 })
			return at, at >= 0
		})
		testwait.Span(t, 3*turnTestRelease, "the writer waits past the release of what is free, at each lock")
		if waiting.answered() {
			t.Fatalf("%s answered %s with %d of its locks held", write.name, waiting.answer(), len(holds))
		}
		holds[at].Release()
		holds = slices.Delete(holds, at, at+1)
	}
	requireTurnsSucceed(t, waiting)
	requireTurnsSucceed(t, process.send(t, write))
	if stored := countRows(t, database, `select count(*) from events where issue_key = $1`, child) - before; stored != 1 {
		t.Errorf("%s, sent again under its key, wrote %d events of its issue, want one", write.name, stored)
	}
}

func TestAWriterThatIsExemptIsNeitherRefusedNorCountedAtAFullQueue(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		exemptFirst bool
	}{
		{"behind the ordinary writers", false},
		{"before the ordinary writers", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			process := newTurnProcess(t, database, "turn-exempt", turnPoolSize)
			stream := agentstream.NewMemory()
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
				store: process.store, settle: time.Hour, testHooks: true, agentStream: stream, envoyURL: withdrawalListenerURL(t),
			})
			process.handler = handler
			turnProject(t, handler, "TEST")
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n")
			child := turnChildIssue(t, handler, busy.Key, "Child").Key
			mark := marksThatWait(t, process, busy, 1)[0]
			message := sendWithdrawalMessage(t, handler, busy.Key, interruptTestSession)
			setStopped(t, stream, interruptTestSession, message.ID)

			reached, let := make(chan struct{}), make(chan struct{})
			goOn := sync.OnceFunc(func() { close(let) })
			defer goOn()
			served.statusChangeAfterStep = func(_ context.Context, step int) {
				if step == 0 {
					close(reached)
					<-let
				}
			}
			committed := process.send(t, turnStatusChange(busy.Key, "the status change that has committed its first step",
				map[string]any{"status": "in_progress", "include_children": true}))
			testwait.Receive(t, "the status change to commit its first step", reached)
			hold := holdIssueElsewhere(t, database, busy.Key)

			comments := commentsThatWait(t, process, busy, turnQueue)
			var sent []*turnCall
			sendOrdinary := func() {
				sent = append(sent, process.sendAll(t, turnRequests(turnQueue, func(i int) turnRequest { return comments[i].write }))...)
				process.awaitNoneAnswered(t, "as many ordinary writers as may wait", sent...)
			}
			if !test.exemptFirst {
				sendOrdinary()
			}
			process.observer.forgetWait(committed)
			goOn()
			stop := process.send(t, turnRequest{
				name: "the stop", method: http.MethodPost, target: "/api/v1" + interruptTestPath, body: agentInterruptInput{TurnID: "turn"},
			})
			sent = append(sent, committed, stop, process.send(t, mark.write))
			process.awaitNoneAnswered(t, "the exempt writers", sent...)
			if test.exemptFirst {
				sendOrdinary()
			}
			past := process.send(t, turnComment(busy.Key, "the comment past the queue's length"))
			testwait.Receive(t, "the comment past the queue's length to be refused", past.done)
			if code := refusalCode(past.response.Body.Bytes()); past.response.Code != http.StatusTooManyRequests || code != turnQueueFull {
				t.Errorf("%s answered %s, want 429 %s", past.name, past.answer(), turnQueueFull)
			}

			hold.Release()
			requireTurnsSucceed(t, sent...)
			for index, comment := range comments {
				if stored := comment.stored(t); stored != 1 {
					t.Errorf("comment %d is stored %d times, want once", index, stored)
				}
			}
			if stored := mark.stored(t); stored != 1 {
				t.Errorf("%s is stored %d times, want once", mark.write.name, stored)
			}
			expectInterrupt(t, stop.response, "turn", agentstream.Stopped, []string{message.ID}, "")
			if asked := stream.Interrupts(interruptTestSession); !slices.Equal(asked, []string{"turn"}) {
				t.Errorf("the session was asked to stop the turns %v, want one turn once", asked)
			}
			if events := withdrawalEvents(t, database); len(events) != 1 {
				t.Errorf("the stop recorded %+v, want one withdrawal", events)
			}
			if moved := countRows(t, database, `select count(*) from issues where key = any($1) and status = 'in_progress'`, []string{busy.Key, child}); moved != 2 {
				t.Errorf("the status change moved %d issues, want the issue and its child", moved)
			}
			if told := countRows(t, database, `select count(*) from comments where issue_key = $1 and body like 'Dispatch changed the issues below%'`, busy.Key); told != 1 {
				t.Errorf("the status change is told %d times on its issue, want once", told)
			}
		})
	}
}

func TestAWriterCountsAtItsBusyIssueAloneOnceItHasWaitedLong(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-counts", turnPoolSize)
	process.releaseAfter(time.Second)
	turnProject(t, process.handler, "TEST")
	stuck := turnIssue(t, process.handler, "TEST", "Stuck", "alpha\n").Key
	wanted := turnChildIssue(t, process.handler, stuck, "Wanted").Key
	next := turnIssue(t, process.handler, "TEST", "Next", "alpha\n").Key
	requireTurnsSucceed(t, process.send(t, turnPatch(next, "the blocker of the next issue", map[string]any{"blocked_by": []string{wanted}})))

	holdStuck := holdIssueElsewhere(t, database, stuck)
	closes := turnPatch(wanted, "the close that learns of the next issue late", map[string]any{"status": "done"})
	closes.key = "learns-late"
	late := process.send(t, closes)
	process.awaitNoneAnswered(t, "the close to wait for the stuck issue", late)
	unmarked := turnOwnerHold(process, wanted)
	unmarked.name = "a write of the server's own that needs the wanted issue alone"
	early := process.send(t, unmarked)
	process.awaitNoneAnswered(t, "the server's own write to wait behind the close", early)
	testwait.Span(t, 500*time.Millisecond, "the others come well before the close gives back")
	others := process.sendAll(t, turnRequests(turnQueue-1, func(i int) turnRequest {
		return turnPatch(wanted, fmt.Sprintf("status %d of the wanted issue", i), map[string]any{"status": "in_progress"})
	}))
	process.awaitNoneAnswered(t, "as many writers of the stuck and the wanted issue as may wait", append(others, late)...)
	process.requireAnswered(t, early, "once the close has given the wanted issue back")

	holdWanted := holdIssueElsewhere(t, database, wanted)
	alone := process.send(t, turnComment(wanted, "the comment that needs the wanted issue alone"))
	process.awaitNoneAnswered(t, "the comment to wait for the wanted issue", alone)
	holdWanted.Release()
	process.requireAnswered(t, alone, "while the stuck issue is still busy")
	if stored := commentsNamed(t, database, wanted, alone.name); stored != 1 {
		t.Errorf("%s is stored %d times, want once", alone.name, stored)
	}

	holdNext := holdIssueElsewhere(t, database, next)
	behindNext := process.sendAll(t, turnRequests(turnQueue, func(i int) turnRequest { return turnComment(next, fmt.Sprintf("comment %d", i)) }))
	process.awaitNoneAnswered(t, "as many writers of the next issue as may wait", behindNext...)
	holdStuck.Release()
	testwait.Receive(t, "the close to be refused at the next issue", late.done)
	process.requireToldToTryAgain(t, late, "issue "+next)
	closed := func() int64 {
		return countRows(t, database, `select count(*) from issues where key = $1 and status = 'done'`, wanted)
	}
	requireTurnsSucceed(t, others...)
	if closed() != 0 {
		t.Error("the refused close is stored")
	}
	holdNext.Release()
	requireTurnsSucceed(t, behindNext...)
	requireTurnsSucceed(t, process.send(t, closes))
	if closed() != 1 {
		t.Error("the close, sent again under its key, is not stored")
	}
}
