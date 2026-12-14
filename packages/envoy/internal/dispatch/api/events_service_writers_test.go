package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (f *eventsFixture) writeServiceProducerCases(t *testing.T, tour *routeTour) {
	t.Helper()
	f.writeSupplementalAPIProducers(t, tour)
	f.writeAccessProducers(t, tour)
	f.writeArchitectureProducers(t)
	f.writeDocumentServiceProducers(t)
	f.writeDeliveryProducers(t, tour)
	f.writePullCloseProducer(t, tour)
	f.writeRoleExpiryProducer(t, tour)
}

func (f *eventsFixture) writeSupplementalAPIProducers(t *testing.T, tour *routeTour) {
	t.Helper()
	f.observeWriter(t, "defaultAssignee/PUT", []string{"settings.project_default_assignee.updated"}, func() {
		response := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+eventsProject+"/default-assignee", map[string]any{"assignee": "bob"}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("change the default assignee: %d %s", response.Code, response.Body.String())
		}
	})
	// A new issue's create writes issue.created alone: child.added comes from the patch that gives
	// an issue its parent.
	var child model.Issue
	f.observeWriter(t, "createIssue", []string{"issue.created"}, func() {
		created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": eventsProject, "title": "A real child status producer", "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the real child issue: %d %s", created.Code, created.Body.String())
		}
		child = decodeBody[model.Issue](t, created)
	})
	f.producerReads = append(f.producerReads, "/api/v1/issues/"+child.Key)
	f.observeWriter(t, "patchIssue/attachChild", []string{"child.added"}, func() {
		response := dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"parent": eventsIssue}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("attach the child: %d %s", response.Code, response.Body.String())
		}
	})
	f.observeWriter(t, "patchIssue/childStatus", []string{"child.status"}, func() {
		response := dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "in_progress"}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("change the child's status: %d %s", response.Code, response.Body.String())
		}
	})
	f.observeWriter(t, "patchIssue/detachChild", []string{"child.removed"}, func() {
		response := dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"parent": nil}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("detach the child: %d %s", response.Code, response.Body.String())
		}
	})
	comment := createThreadComment(t, tour.handler, eventsIssue, map[string]any{"body": "A real follower producer."}, "alice")
	for _, change := range []struct{ method, eventType string }{
		{http.MethodPut, "thread.follower_added"}, {http.MethodDelete, "thread.follower_removed"},
	} {
		f.observeWriter(t, "threadFollower/"+change.method, []string{change.eventType}, func() {
			response := dispatchRequest(t, tour.handler, change.method, "/api/v1/comments/"+comment.ID+"/followers/r3-follower", nil, "alice")
			if response.Code != http.StatusNoContent {
				t.Fatalf("change the real thread follower: %d %s", response.Code, response.Body.String())
			}
		})
	}
	f.observeWriter(t, "createHandoff", []string{"handoff.recorded"}, func() {
		recordedHandoff(t, tour.handler, eventsIssue, "implementer", `{"schemaVersion":1,"body":"eventwriterquartz real handoff"}`)
	})
	caller := newBrokerCaller(t)
	const daemonToken = "r3-controller-daemon"
	daemon := liveDaemonToken(caller.jkt)
	daemon.Session, daemon.Projects = legionDaemonSessionPrefix+eventsProject, []string{eventsProject}
	tour.brokerTokens.Says(daemonToken, daemon)
	f.observeWriter(t, "storeProjectController", []string{"project.controller_changed"}, func() {
		request := caller.presenting(t, http.MethodPut, "/api/v1/projects/"+eventsProject+"/controller", daemonToken,
			map[string]any{"session": "r3-controller-session", "revision": 1})
		response := httptest.NewRecorder()
		tour.handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("publish the real controller: %d %s", response.Code, response.Body.String())
		}
	})
	// The stop route takes a session uuid, and the tour's listener delivers to tourRecipient alone,
	// so the withdrawal runs on a second server over the same database whose listener holds a
	// session uuid.
	stream := agentstream.NewMemory()
	stopHandler, _, _, stopServed := newRegisteredTestServer(t, testServerOptions{
		store: f.database, agentStream: stream, envoyURL: withdrawalListenerURL(t),
	})
	message := sendWithdrawalMessage(t, stopHandler, eventsIssue, interruptTestSession)
	f.observeWriter(t, "recordWithdrawals/interrupt", []string{"message.withdrawn"}, func() {
		setStopped(t, stream, interruptTestSession, message.ID)
		response := dispatchRequest(t, stopHandler, http.MethodPost, "/api/v1"+interruptTestPath, agentInterruptInput{TurnID: "r3-real-turn"}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("stop the real delivered message: %d %s", response.Code, response.Body.String())
		}
		awaitStopWork(t, stopServed)
	})
}

func (f *eventsFixture) writeAccessProducers(t *testing.T, tour *routeTour) {
	t.Helper()
	const accessProject = "R3ACCESS"
	createReferenceAPIProject(t, tour.handler, accessProject)
	for _, group := range []bool{true, false} {
		eventType, source := "project.access_changed", "access.SetVisibility"
		if group {
			eventType, source = "access_group.changed", "access.PutGroup"
		}
		f.observeWriter(t, source, []string{eventType}, func() {
			tx, err := f.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			if group {
				_, _, err = access.PutGroup(t.Context(), tx, f.broker, "r3-event-writers", "alice", nil, eventsPerson)
			} else {
				_, _, err = access.SetVisibility(t.Context(), tx, f.broker, accessProject, "private", eventsPerson)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func (f *eventsFixture) writeArchitectureProducers(t *testing.T) {
	t.Helper()
	const repository = "acme/r3-architecture"
	fake := &fakeGitHubApp{
		installations: map[string]string{repository: "read"},
		repos:         map[string]*fakeArchitectureRepo{repository: {commit: shaArch, files: archFiles()}},
	}
	options := architectureAppOptions(t, fake)
	options.store, options.settle = f.database, time.Hour
	handler, _, _, served := newRegisteredTestServer(t, options)
	f.observeWriter(t, "architecture.Sync/success", []string{"settings.architecture_source.updated", "architecture.synced"}, func() {
		response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/"+eventsProject+"/architecture-sources/"+repository, map[string]any{"branch": "main"}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("save the real architecture source: %d %s", response.Code, response.Body.String())
		}
		response = dispatchRequest(t, handler, http.MethodPost, "/api/v2/projects/"+eventsProject+"/architecture-syncs", map[string]any{"repos": []string{repository}}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("sync the real architecture source: %d %s", response.Code, response.Body.String())
		}
		settleServed(t, served)
	})
	fake.repos[repository].commit = shaBroken
	fake.repos[repository].files = map[string]string{"broken.md": "---\ntitle: [\n---\nA malformed architecture model.\n"}
	f.observeWriter(t, "architecture.Sync/failure", []string{"architecture.sync_failed"}, func() {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/projects/"+eventsProject+"/architecture-syncs", map[string]any{"repos": []string{repository}}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("record the real import failure: %d %s", response.Code, response.Body.String())
		}
		settleServed(t, served)
	})
	f.observeWriter(t, "putSpecSource", []string{"settings.spec_source.updated"}, func() {
		response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/"+eventsProject+"/spec-sources/"+repository, map[string]any{"branch": "main"}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("save the real spec source: %d %s", response.Code, response.Body.String())
		}
	})
}

func (f *eventsFixture) writeDocumentServiceProducers(t *testing.T) {
	t.Helper()
	stand := modeltest.New(t, modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: "not a JSON rewrite"}})
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: f.database, settle: time.Hour, browserPeers: true,
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	documents := served.deps.Docs.(*docs.Service)
	f.writeNamedProducerCases(t, handler, served)
	anchored := createIssueDocument(t, handler, eventsIssue, "anchor-refresh-producer.md", "The anchor target remains.")
	for _, kind := range []string{"asks", "comments"} {
		input := map[string]any{"anchor": map[string]string{"artifact": anchored.ID, "quote": "The anchor target remains."}}
		if kind == "asks" {
			input["question"] = "Whom should the real anchor ask?"
		} else {
			input["body"] = "The real anchor comment."
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+eventsIssue+"/"+kind, input, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create the %s refresh target: %d %s", kind, response.Code, response.Body.String())
		}
		if kind == "asks" {
			ask := decodeBody[model.Ask](t, response)
			f.observeWriter(t, "putAskAskedOf", []string{"ask.asked_of"}, func() {
				response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+ask.ID+"/asked-of", map[string]any{"asked_of": "bob"}, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("hand on the real question: %d %s", response.Code, response.Body.String())
				}
			})
		}
	}
	f.observeWriter(t, "applyEdits/anchorRefresh", []string{"ask.anchor_refreshed", "comment.anchor_refreshed"}, func() {
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+anchored.ID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "replace", "find": "target", "with": "target revised"}}, "summary": "Refresh both real anchors", "actor": sessionActor(),
		})
		if response.Code != http.StatusOK {
			t.Fatalf("write the real anchor refresh: %d %s", response.Code, response.Body.String())
		}
		settleEventsFixture(t, f.database, served)
	})
	approval := createIssueDocument(t, handler, eventsIssue, "hand-back-producer.md", "A real approval proposal.")
	approvalPath := "/api/v1/artifacts/" + approval.ID + "/approval-requests"
	response := sessionRequest(t, handler, http.MethodPost, approvalPath, map[string]any{"actor": sessionActor(), "summary": "The initial proposal"})
	if response.Code != http.StatusCreated {
		t.Fatalf("open the actual approval request: %d %s", response.Code, response.Body.String())
	}
	response = sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+approval.ID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "proposal", "with": "revised proposal"}}, "summary": "A newer real proposal", "actor": sessionActor(),
	})
	if response.Code != http.StatusOK {
		t.Fatalf("move the approval request to its agent: %d %s", response.Code, response.Body.String())
	}
	f.observeWriter(t, "requestApproval/handBack", []string{"ask.handed_back"}, func() {
		response := sessionRequest(t, handler, http.MethodPost, approvalPath, map[string]any{"actor": sessionActor(), "summary": "The revised proposal is ready"})
		if response.Code != http.StatusCreated {
			t.Fatalf("hand back the real approval request: %d %s", response.Code, response.Body.String())
		}
	})
	f.observeWriter(t, "runAskRewrite/failure", []string{"ask.rewriting", "ask.rewrite_failed"}, func() {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+eventsIssue+"/asks", map[string]any{"question": "A real failed rewrite?"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create the rewrite question: %d %s", response.Code, response.Body.String())
		}
		ask := decodeBody[model.Ask](t, response)
		response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/rewrites", map[string]any{}, "alice")
		if response.Code != http.StatusAccepted {
			t.Fatalf("start the failed rewrite: %d %s", response.Code, response.Body.String())
		}
		settleServed(t, served)
	})
	invalid := createIssueDocument(t, handler, eventsIssue, "invalid-block-producer.md", "Before the invalid block.")
	f.observeWriter(t, "settlement/block.invalid", []string{"block.invalid"}, func() {
		writeBrowserDocument(t, documents, invalid.ID, "Before.\n\n"+malformedAsk)
		settleEventsFixture(t, f.database, served)
	})
	repair := createIssueDocument(t, handler, eventsIssue, "repair-block-producer.md", ":::ask{#r3-repair urgency=\"med\" multiple=\"false\"}\nWhich real repair?\n:::\n")
	settleEventsFixture(t, f.database, served)
	askID := eventsScalar[string](t, f.database, "the indexed repair ask", `select id::text from asks where block_artifact_id = $1 and block_id = 'r3-repair'`, repair.ID)
	response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{"text": "The real answer."}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer the repair ask: %d %s", response.Code, response.Body.String())
	}
	settleEventsFixture(t, f.database, served)
	// A write that rewords an answered ask's block gets the wording the ask was decided on back
	// from the settlement, which records the repair.
	f.observeWriter(t, "settlement/block.repaired", []string{"block.repaired"}, func() {
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+repair.ID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "replace", "find": "Which real repair?", "with": "Which real repair, reworded?"}}, "summary": "Reword the answered question", "actor": sessionActor(),
		})
		if response.Code != http.StatusOK {
			t.Fatalf("reword the answered question: %d %s", response.Code, response.Body.String())
		}
		settleEventsFixture(t, f.database, served)
	})
	notice := createIssueDocument(t, handler, eventsIssue, "human-notice-producer.md", "Before the human edit.")
	writeBrowserDocument(t, documents, notice.ID, "After the real human edit.\n")
	settleEventsFixture(t, f.database, served)
	if _, err := f.database.Pool.Exec(t.Context(), `update document_edit_notices set due_at = clock_timestamp() - interval '1 second' where artifact_id = $1`, notice.ID); err != nil {
		t.Fatal(err)
	}
	f.observeWriter(t, "RunEditNotices/sendEditNotice", []string{"artifact.human_edited"}, func() {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		leases := storetest.Leases(t, f.database.Pool)
		done := make(chan struct{})
		go func() {
			defer close(done)
			documents.RunEditNotices(ctx, leases, nil)
		}()
		testwait.Until(t, "the real human edit notice writer", func() (int64, bool) {
			count := eventsScalar[int64](t, f.database, "the human notice events", `select count(*) from events where type = 'artifact.human_edited' and payload->>'artifact_id' = $1`, notice.ID)
			return count, count > 0
		})
		cancel()
		testwait.Receive(t, "the edit notice service to stop", done)
	})
	retired := createIssueDocument(t, handler, eventsIssue, "retirement-producer.md", "A document retired by its actual writer.")
	f.observeWriter(t, "docs.RetireDocument", []string{"document.retired"}, func() { retireTestDocument(t, f.database, retired.ID) })
	mentioned := createReferenceAPIIssue(t, handler, eventsProject)
	heavy := createIssueDocument(t, handler, eventsIssue, "late-index-producer.md", deferralList(itemsOverTheBlockBound, "dispatch://"+mentioned.Key))
	// The late pass publishes only references that no event stamped. Every API write stamps its
	// own, so the fixture clears the heavy document's stamps: the state a version written with no
	// event leaves (versionEventID's NoEvent).
	if _, err := f.database.Pool.Exec(t.Context(), `update refs set source_seq = null where from_kind = 'artifact' and from_id = $1`, heavy.ID); err != nil {
		t.Fatal(err)
	}
	f.observeWriter(t, "ReconcileBlockIndex/references.published", []string{"references.published"}, func() {
		if tick, err := documents.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil); err != nil || tick.Documents < 1 {
			t.Fatalf("the real block-index publication: %+v, %v", tick, err)
		}
	})
	if indexed := blockIndexVersion(t, f.database, heavy.ID); indexed == nil {
		t.Error("the real late index writer left the heavy document owed")
	}
	project := "R3CONVERT"
	createReferenceAPIProject(t, handler, project)
	issue := createSpecIssue(t, handler, project, "# Spec\n\n:::requirement{#r-real}\nA real conversion keeps its history.\n:::\n")
	seedDecisionsDocument(t, f.database, documents, issue.Key, "# Decisions\n\n## The real writer runs first\n\nThe conversion preserves the original decision.\n")
	f.observeWriter(t, "DecisionStep/restoreIssueDecisions", []string{"artifact.version", "document.retired"}, func() {
		step := docs.NewDecisionStep(f.database, "", nil)
		step.UseDocuments(documents)
		pass, err := step.RestoreAndConvert(t.Context(), project, true, false)
		if err != nil || len(pass.Failed) != 0 || len(pass.Done) != 1 {
			t.Fatalf("the real conversion pass: %+v, %v", pass, err)
		}
	})
	f.writeRebuildProducer(t)
}

func (f *eventsFixture) writeRebuildProducer(t *testing.T) {
	t.Helper()
	var broken *invalidLoadOnceStore
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{
		store: f.database, settle: time.Hour,
		persistence: func(database *store.Store) docs.VersionedStore {
			broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: map[string]bool{}}
			return broken
		},
	})
	document := createIssueDocument(t, handler, eventsIssue, "rebuild-producer.md", "Before the unreadable history.")
	broken.failNextLoad(document.ID)
	f.observeWriter(t, "rebuildDocument/suppliedMarkdown", []string{"artifact.version"}, func() {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/rebuild", map[string]any{"markdown": "The actual rebuild producer restored this text."}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("the real rebuild route: %d %s", response.Code, response.Body.String())
		}
	})
	f.producerReads = append(f.producerReads, "/api/v1/artifacts/"+document.ID+"/versions/2")
}
