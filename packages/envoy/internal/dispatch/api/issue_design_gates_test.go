package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// publishDesignGatesResponse publishes on one issue the way the deployment's daemon does: over the
// credential the deployment configured, which acts for a machine and holds no personal scope. The
// body is given whole, so a row can send what a daemon never would.
func publishDesignGatesResponse(t *testing.T, handler http.Handler, issueKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return agentRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issueKey+"/design-gates", body, "agent-token")
}

// publishDesignGates publishes an issue's whole set of gates and answers what the route stored.
func publishDesignGates(t *testing.T, handler http.Handler, issueKey string, gates []issueDesignGate) issueDesignGates {
	t.Helper()
	response := publishDesignGatesResponse(t, handler, issueKey, map[string]any{"gates": gates, "actor": sessionActor()})
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", gates, issueKey, response.Code, response.Body.String())
	}
	return decodeBody[issueDesignGates](t, response)
}

// recordedDesignGates reads an issue's stored set back off GET /api/v1/issues/{key}, which is where
// a reader of Dispatch finds what each of the issue's gated steps records, rather than off the
// answer the publish gave back.
func recordedDesignGates(t *testing.T, handler http.Handler, issueKey string) []issueDesignGate {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		DesignGates []issueDesignGate `json:"design_gates"`
	}](t, response).DesignGates
}

// setIssueStatus moves an issue to one status of the lifecycle, as a person moves it in the
// dashboard; closeIssue is the `done` case of it, with the answer's own check beside it.
func setIssueStatus(t *testing.T, handler http.Handler, issueKey, status string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issueKey,
		map[string]string{"status": status}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("move %s to %s: status=%d body=%s", issueKey, status, response.Code, response.Body.String())
	}
}

// issueEventTypes is the issue's activity as a reader of it sees it, by event type, so a publish
// that moved that feed can be told from one that left it where it was.
func issueEventTypes(t *testing.T, handler http.Handler, issueKey string) []string {
	t.Helper()
	types := []string{}
	for _, event := range issueEvents(t, handler, issueKey) {
		types = append(types, event.Type)
	}
	return types
}

// createDesignGateChild creates a child issue with a spec of its own, the shape a hand-over leaves:
// the root's gate recorded the root's own document, and the child carries the work on.
func createDesignGateChild(t *testing.T, handler http.Handler, project, parent, title string) struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
} {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "parent": parent, "force": true,
		"spec": "# Child\n\nThe child's own design, as approved.\n",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the child of %s: status=%d body=%s", parent, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, response)
}

// supersededByEdit edits the document as a session, the way an agent's `dispatch doc-edit` reaches
// that route, and answers the approval that edit superseded. Every row below is about what rides
// that report, so a write that superseded nothing fails here rather than further down. Each row's
// markdown is a block its document's query takes (queryBlockMarkdown): R14's record carry carries
// an approval across a sentence of prose, which no query takes, and that write supersedes nothing.
func supersededByEdit(t *testing.T, handler http.Handler, artifactID, markdown string, approved int) *supersededApproval {
	t.Helper()
	superseded := editAdviceDocument(t, handler, artifactID, markdown).SupersededApproval
	if superseded == nil || superseded.ApprovedVersion != approved || superseded.Version != approved+1 {
		t.Fatalf("superseded_approval = %#v, want version %d superseding the approval of %d",
			superseded, approved+1, approved)
	}
	return superseded
}

// requireNoDesignGates fails unless the report names no gate. An absent list and an empty one say
// the one thing a reader acts on - Dispatch's record names no gate for this document - so the row
// is written over the list's length and not over which of the two the write sent.
func requireNoDesignGates(t *testing.T, superseded *supersededApproval, what string) {
	t.Helper()
	if len(superseded.DesignGates) != 0 {
		t.Fatalf("%s reports design_gates %#v, want none", what, superseded.DesignGates)
	}
}

// designGateEditRequest builds the one insert at a document's end that editAdviceDocument sends, as
// a request its caller serves itself. The row that locks the gate read out runs the edit on a
// goroutine of its own, and a request built in there would have to fail the test from it.
func designGateEditRequest(t *testing.T, artifactID, markdown string) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"actor": adviceSessionActor("session-editor"),
		"ops":   []map[string]any{{"op": "insert", "markdown": markdown, "after": "end"}},
	})
	if err != nil {
		t.Fatalf("encode the edit: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

// What a Legion deployment's gate records on an issue is what decides the design-gate clause of
// Dispatch's `superseded_approval` advice. The daemon publishes the document each gated step
// records and whether that row holds the issue's tree (PUT /api/v1/issues/{key}/design-gates), the
// issue read answers that record, and a write that supersedes a person's approval names the live
// issues whose gates record the document it rewrote, on a row that holds its tree - as its daemon
// says, or as the deployment's list says of a row whose daemon said nothing - and stays quiet
// about every other document. The rows below are that whole path, driven over the routes a
// daemon, a person and an agent each reach, and never over the table itself.
func TestDesignGateRecordDecidesTheSupersededApprovalAdvice(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createAdviceProject(t, handler, "DGATE")
	// The deployment serving DGATE gates both steps, and its rows say nothing of holding their
	// tree, so the rows below turn on the record alone; the rows at the end are the ones that move
	// this list or give that answer.
	publishGatedSteps(t, handler, "DGATE", []string{model.GatedStepCriteria, model.GatedStepSpec})
	spec := "# Design\n\nThe design, as approved.\n"

	t.Run("a publish replaces the issue's whole set", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Replaced set", &spec)
		criteria := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")

		both := []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: criteria.Artifact.ID},
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		}
		publishDesignGates(t, handler, issue.Key, both)
		if got := recordedDesignGates(t, handler, issue.Key); !slices.Equal(got, both) {
			t.Fatalf("%s records %#v, want %#v", issue.Key, got, both)
		}

		// The daemon publishes the issue's whole set, so a publish that names the Verification
		// document alone is the set the issue has: the spec's row above is gone, not merged with.
		criteriaOnly := []issueDesignGate{{Step: model.GatedStepCriteria, ArtifactID: criteria.Artifact.ID}}
		publishDesignGates(t, handler, issue.Key, criteriaOnly)
		if got := recordedDesignGates(t, handler, issue.Key); !slices.Equal(got, criteriaOnly) {
			t.Fatalf("%s records %#v after the replacing publish, want %#v", issue.Key, got, criteriaOnly)
		}
	})

	t.Run("an empty list removes every row", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Cleared set", &spec)
		gated := []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}}
		publishDesignGates(t, handler, issue.Key, gated)
		if got := recordedDesignGates(t, handler, issue.Key); !slices.Equal(got, gated) {
			t.Fatalf("%s records %#v, want %#v", issue.Key, got, gated)
		}

		// A deployment whose gate no longer records anything here says so with `[]`, which is the
		// one publish that clears an issue's record.
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{})
		if got := recordedDesignGates(t, handler, issue.Key); len(got) != 0 {
			t.Fatalf("%s records %#v after the empty publish, want none", issue.Key, got)
		}
	})

	t.Run("a document of another issue is stored as given", func(t *testing.T) {
		root := createAdviceIssue(t, handler, "DGATE", "Handed-over root", &spec)
		child := createDesignGateChild(t, handler, "DGATE", root.Key, "Hand-over child")

		// A hand-over records the root's own document on the child, so the document a gate names
		// need not be one of the issue that records it, and Dispatch stores the id it was given.
		handed := []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: root.PrimaryArtifactID}}
		publishDesignGates(t, handler, child.Key, handed)
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child.Key, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", child.Key, response.Code, response.Body.String())
		}
		read := decodeBody[struct {
			DesignGates []issueDesignGate `json:"design_gates"`
			Artifacts   []struct {
				ID string `json:"id"`
			} `json:"artifacts"`
		}](t, response)
		if !slices.Equal(read.DesignGates, handed) {
			t.Fatalf("%s records %#v, want the root's document %#v", child.Key, read.DesignGates, handed)
		}
		for _, document := range read.Artifacts {
			if document.ID == root.PrimaryArtifactID {
				t.Fatalf("%s holds the root's document itself, so the row proves nothing about a document of another issue", child.Key)
			}
		}
	})

	t.Run("an issue Dispatch does not know is refused ISSUE_NOT_FOUND", func(t *testing.T) {
		// The daemon ends a publication on this code alone, and a Dispatch serving no such route
		// answers the router's own 404 under the code NOT_FOUND, which it retries; so the code,
		// and not the status, is the whole of what it reads here.
		response := publishDesignGatesResponse(t, handler, "DGATE-9999", map[string]any{
			"gates": []issueDesignGate{}, "actor": sessionActor(),
		})
		code, _ := refusalOf(t, response)
		if response.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
			t.Fatalf("publish on an unknown issue: status=%d body=%s, want 404 ISSUE_NOT_FOUND",
				response.Code, response.Body.String())
		}
	})

	t.Run("no publish appends an issue event", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Quiet publish", &spec)
		// The creation's own document settlement is the only other writer of this issue's log;
		// waiting it out here leaves the publishes below as the only thing that could move it.
		if err := deps.Docs.Quiesce(context.Background()); err != nil {
			t.Fatalf("settle the issue's documents: %v", err)
		}
		before := issueEventTypes(t, handler, issue.Key)

		gated := []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}}
		publishDesignGates(t, handler, issue.Key, gated)
		if after := issueEventTypes(t, handler, issue.Key); !slices.Equal(after, before) {
			t.Fatalf("a publish that changed the set left %v, want the %v already there: the record is the daemon's own fact about its own gate", after, before)
		}
		// A daemon republishes at every boot, and a boot must leave every gated issue's feed where
		// it was.
		publishDesignGates(t, handler, issue.Key, gated)
		if after := issueEventTypes(t, handler, issue.Key); !slices.Equal(after, before) {
			t.Fatalf("a republish of the same set left %v, want the %v already there", after, before)
		}
	})

	t.Run("the credential the deployment configured publishes", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Machine publish", &spec)
		// Such a credential holds no scope at all, so a row the person scope opens refuses it.
		if inbox := agentRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "agent-token"); inbox.Code != http.StatusForbidden {
			t.Fatalf("the deployment's credential on the inbox: status=%d body=%s, want 403", inbox.Code, inbox.Body.String())
		}
		// This row declares no personal scope, as the project's gated-steps row does, because what
		// it writes is what a machine's gate did and not a choice a person makes here.
		published := publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		if published.Issue != issue.Key || len(published.Gates) != 1 || published.Gates[0].Step != model.GatedStepSpec {
			t.Fatalf("the publish answered %#v, want %s gating its spec", published, issue.Key)
		}
	})

	t.Run("the issue read answers the stored pairs in step order", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Read in step order", &spec)
		if none := recordedDesignGates(t, handler, issue.Key); none == nil || len(none) != 0 {
			t.Fatalf("%s, whose gates record nothing, reads design_gates %#v, want []: a missing list would say the read never asked", issue.Key, none)
		}

		criteria := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
			{Step: model.GatedStepCriteria, ArtifactID: criteria.Artifact.ID},
		})
		// Published spec first, read back in the order a gate runs the steps.
		want := []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: criteria.Artifact.ID},
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		}
		if got := recordedDesignGates(t, handler, issue.Key); !slices.Equal(got, want) {
			t.Fatalf("%s records %#v, want %#v", issue.Key, got, want)
		}
	})

	t.Run("a Verification document no gate records", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Approved verification", &spec)
		verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne check.\n")
		approved := approveAdviceDocument(t, handler, verification.Artifact.ID)

		superseded := supersededByEdit(t, handler, verification.Artifact.ID, queryBlockMarkdown("check", "k-more", "One more check."), approved)
		requireNoDesignGates(t, superseded, "a Verification document no gate records")
	})

	t.Run("a plan a plan review approved, which no gate records", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Approved plan", &spec)
		plan := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne task.\n")
		recorded := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews",
			map[string]any{"actor": sessionActor(), "version": plan.Version.Number})
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record the plan review: status=%d body=%s", recorded.Code, recorded.Body.String())
		}

		superseded := supersededByEdit(t, handler, plan.Artifact.ID, queryBlockMarkdown("plan_task", "t-more", "One more task."), plan.Version.Number)
		requireNoDesignGates(t, superseded, "a plan a plan review approved")
	})

	t.Run("a child issue's primary document no gate records", func(t *testing.T) {
		parent := createAdviceIssue(t, handler, "DGATE", "Parent of the child", &spec)
		child := createDesignGateChild(t, handler, "DGATE", parent.Key, "Child with its own spec")
		approved := approveAdviceDocument(t, handler, child.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, child.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-gained", "A requirement the child gained."), approved)
		requireNoDesignGates(t, superseded, "a child issue's primary document")
	})

	t.Run("a live issue's gate names that issue and its step", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Gated spec", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-unseen", "A requirement the gate had not seen."), approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the write reopened that issue's spec gate", superseded.DesignGates, want)
		}
	})

	t.Run("two live issues' gates name both, each with its step", func(t *testing.T) {
		// Two projects, so the two keys order the list as plainly as a reader reads it: the gates
		// come back by issue key, and GATEA-1 stands before GATEB-1.
		createAdviceProject(t, handler, "GATEA")
		createAdviceProject(t, handler, "GATEB")
		publishGatedSteps(t, handler, "GATEA", []string{model.GatedStepSpec})
		publishGatedSteps(t, handler, "GATEB", []string{model.GatedStepCriteria})
		owner := createAdviceIssue(t, handler, "GATEA", "The issue the document belongs to", &spec)
		other := createAdviceIssue(t, handler, "GATEB", "The issue handed that same document", &spec)
		publishDesignGates(t, handler, owner.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: owner.PrimaryArtifactID},
		})
		publishDesignGates(t, handler, other.Key, []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: owner.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, owner.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, owner.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-unseen", "A requirement neither gate had seen."), approved)
		want := []supersededApprovalGate{
			{Issue: owner.Key, Step: model.GatedStepSpec},
			{Issue: other.Key, Step: model.GatedStepCriteria},
		}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the write reopened both gates", superseded.DesignGates, want)
		}
	})

	t.Run("a done issue's gate beside a live one leaves the live one alone", func(t *testing.T) {
		live := createAdviceIssue(t, handler, "DGATE", "The gate still open", &spec)
		closed := createAdviceIssue(t, handler, "DGATE", "The gate that closed with its issue", &spec)
		publishDesignGates(t, handler, live.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: live.PrimaryArtifactID},
		})
		publishDesignGates(t, handler, closed.Key, []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: live.PrimaryArtifactID},
		})
		closeIssue(t, handler, closed.Key)
		approved := approveAdviceDocument(t, handler, live.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, live.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-open", "A requirement the open gate had not seen."), approved)
		want := []supersededApprovalGate{{Issue: live.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: a gate on a done issue holds no READY back", superseded.DesignGates, want)
		}
	})

	t.Run("a gate on an issue parked out of the workflow is named", func(t *testing.T) {
		// A gate is live while its issue is not done, so a parked tree's gate is named as a running
		// tree's is.
		for _, status := range []string{model.IssueStatusTriage, "icebox", "backlog"} {
			t.Run(status, func(t *testing.T) {
				document := createAdviceIssue(t, handler, "DGATE", "The document's own issue", &spec)
				parked := createAdviceIssue(t, handler, "DGATE", "The gate of a tree that runs nothing", &spec)
				publishDesignGates(t, handler, parked.Key, []issueDesignGate{
					{Step: model.GatedStepSpec, ArtifactID: document.PrimaryArtifactID},
				})
				setIssueStatus(t, handler, parked.Key, status)
				approved := approveAdviceDocument(t, handler, document.PrimaryArtifactID)

				superseded := supersededByEdit(t, handler, document.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-parked", "A requirement the parked gate had not seen."), approved)
				want := []supersededApprovalGate{{Issue: parked.Key, Step: model.GatedStepSpec}}
				if !slices.Equal(superseded.DesignGates, want) {
					t.Fatalf("design_gates = %#v, want %#v: a gate whose issue is in %s, not done, is live",
						superseded.DesignGates, want, status)
				}
			})
		}
	})

	t.Run("a gate only a done issue records names none", func(t *testing.T) {
		live := createAdviceIssue(t, handler, "DGATE", "The issue the document belongs to", &spec)
		closed := createAdviceIssue(t, handler, "DGATE", "The only issue whose gate records it", &spec)
		publishDesignGates(t, handler, closed.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: live.PrimaryArtifactID},
		})
		closeIssue(t, handler, closed.Key)
		approved := approveAdviceDocument(t, handler, live.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, live.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-unwaited", "A requirement no open gate waits on."), approved)
		requireNoDesignGates(t, superseded, "a document only a done issue's gate records")
	})

	t.Run("a cleared record names none", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "The gate the daemon withdrew", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-after", "A requirement written after the gate went."), approved)
		requireNoDesignGates(t, superseded, "a document whose gate record the daemon cleared")
	})

	t.Run("a gate on a step the deployment does not gate names none", func(t *testing.T) {
		// A daemon records a gate row for a step it does not gate - under `gates.design: off` the
		// registration records the spec step and approves it, and no later event ever moves it -
		// and such a gate refuses no READY. These rows say nothing of holding their tree, so the
		// project's own list is what says so.
		createAdviceProject(t, handler, "GATEONE")
		publishGatedSteps(t, handler, "GATEONE", []string{model.GatedStepSpec})
		issue := createAdviceIssue(t, handler, "GATEONE", "Gated on its spec alone", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: issue.PrimaryArtifactID},
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-spec", "A requirement the spec gate had not seen."), approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the criteria gate of a deployment that gates the spec alone holds no READY back",
				superseded.DesignGates, want)
		}
	})

	t.Run("a criteria row the daemon says holds its tree is named though the list gates the spec alone", func(t *testing.T) {
		// A root's architect may register its Verification document as criteria beside a
		// deployment that gates the spec alone, and from then on that row holds the tree as the
		// spec's does. The project's list does not name the step, so the daemon's own answer is
		// what says so, and the issue read shows it beside each document.
		createAdviceProject(t, handler, "GATEHOLD")
		publishGatedSteps(t, handler, "GATEHOLD", []string{model.GatedStepSpec})
		issue := createAdviceIssue(t, handler, "GATEHOLD", "Gated on its spec and its Verification document", &spec)
		verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne check.\n")
		gates := []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: verification.Artifact.ID, Holds: new(true)},
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID, Holds: new(true)},
		}
		if published := publishDesignGates(t, handler, issue.Key, gates); !reflect.DeepEqual(published.Gates, gates) {
			t.Fatalf("the publish answered %s, want %s", asJSON(t, published.Gates), asJSON(t, gates))
		}
		if got := recordedDesignGates(t, handler, issue.Key); !reflect.DeepEqual(got, gates) {
			t.Fatalf("%s records %s, want %s", issue.Key, asJSON(t, got), asJSON(t, gates))
		}
		approved := approveAdviceDocument(t, handler, verification.Artifact.ID)

		superseded := supersededByEdit(t, handler, verification.Artifact.ID, queryBlockMarkdown("check", "k-more", "One more check."), approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepCriteria}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the write reopened the criteria gate that holds this tree",
				superseded.DesignGates, want)
		}
	})

	t.Run("PATCH /api/v2/issues/{key}'s design_gates stores holds as the publish does", func(t *testing.T) {
		// The /api/v2 write of the set takes each entry the publish takes, holds among its
		// members: an entry's holds is stored as it was given and one that gives none as null, and
		// the rows it stores decide the advice as the publish's rows do.
		createAdviceProject(t, handler, "GATEPATCH")
		publishGatedSteps(t, handler, "GATEPATCH", []string{model.GatedStepSpec})
		issue := createAdviceIssue(t, handler, "GATEPATCH", "Gated through the /api/v2 write", &spec)
		verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne check.\n")
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{
			"design_gates": []map[string]any{
				{"step": model.GatedStepCriteria, "artifact_id": verification.Artifact.ID, "holds": true},
				{"step": model.GatedStepSpec, "artifact_id": issue.PrimaryArtifactID},
			},
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("PATCH /api/v2/issues/%s with design_gates: status=%d body=%s", issue.Key, response.Code, response.Body.String())
		}
		stored := []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: verification.Artifact.ID, Holds: new(true)},
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		}
		if got := recordedDesignGates(t, handler, issue.Key); !reflect.DeepEqual(got, stored) {
			t.Fatalf("%s records %s after the /api/v2 write, want %s", issue.Key, asJSON(t, got), asJSON(t, stored))
		}
		approved := approveAdviceDocument(t, handler, verification.Artifact.ID)
		superseded := supersededByEdit(t, handler, verification.Artifact.ID, queryBlockMarkdown("check", "k-more", "One more check."), approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepCriteria}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the /api/v2 write said the criteria row holds this tree",
				superseded.DesignGates, want)
		}
	})

	t.Run("a row the daemon says holds nothing names none though the list names its step", func(t *testing.T) {
		// Where the daemon gave an answer, its answer is the rule, and the list is not asked: the
		// list names this row's step, and the daemon that published the row says it holds nothing,
		// as the daemon of a deployment that gates no step says of every row it keeps.
		createAdviceProject(t, handler, "GATEFREE")
		publishGatedSteps(t, handler, "GATEFREE", []string{model.GatedStepSpec})
		issue := createAdviceIssue(t, handler, "GATEFREE", "Recorded by a daemon whose gate holds nothing here", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID, Holds: new(false)},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-free", "A requirement no gate waits on."), approved)
		requireNoDesignGates(t, superseded, "a document whose one gate row the daemon says holds nothing")
	})

	t.Run("a row an older daemon published keeps the answer the list gives", func(t *testing.T) {
		// A daemon older than holds sends each entry with its step and its document alone. Each
		// such entry is stored with no answer, replacing whatever answer an earlier publish gave
		// the row, and the advice reads it as every row was read before the daemon said: by the
		// project's list, which names the spec and not criteria. So either side deploys first.
		createAdviceProject(t, handler, "GATEOLD")
		publishGatedSteps(t, handler, "GATEOLD", []string{model.GatedStepSpec})
		issue := createAdviceIssue(t, handler, "GATEOLD", "Recorded by an older daemon", &spec)
		verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne check.\n")
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: verification.Artifact.ID, Holds: new(true)},
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID, Holds: new(true)},
		})
		response := publishDesignGatesResponse(t, handler, issue.Key, map[string]any{
			"gates": []map[string]string{
				{"step": model.GatedStepCriteria, "artifact_id": verification.Artifact.ID},
				{"step": model.GatedStepSpec, "artifact_id": issue.PrimaryArtifactID},
			},
			"actor": sessionActor(),
		})
		if response.Code != http.StatusOK {
			t.Fatalf("the older daemon's publish on %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
		}
		stored := []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: verification.Artifact.ID},
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		}
		if got := recordedDesignGates(t, handler, issue.Key); !reflect.DeepEqual(got, stored) {
			t.Fatalf("%s records %s after the older daemon's publish, want %s", issue.Key, asJSON(t, got), asJSON(t, stored))
		}

		approvedSpec := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)
		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-spec", "A requirement the spec gate had not seen."), approvedSpec)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the list names the spec of a row that says nothing of it",
				superseded.DesignGates, want)
		}
		approvedVerification := approveAdviceDocument(t, handler, verification.Artifact.ID)
		superseded = supersededByEdit(t, handler, verification.Artifact.ID, queryBlockMarkdown("check", "k-more", "One more check."), approvedVerification)
		requireNoDesignGates(t, superseded, "a Verification document whose criteria row says nothing of holding its tree")
	})

	t.Run("a project whose deployment gates nothing names none", func(t *testing.T) {
		// The empty list is what a deployment with `gates.design: off` publishes, and it is also
		// what a project reads as before its daemon has published anything at all.
		createAdviceProject(t, handler, "GATENONE")
		issue := createAdviceIssue(t, handler, "GATENONE", "Recorded by a daemon that gates nothing", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-none", "A requirement no gate waits on."), approved)
		requireNoDesignGates(t, superseded, "a document a gate of a deployment that gates nothing records")
	})

	t.Run("a gate read that never answers costs the gate list and never the write", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Locked-out gate read", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		// The gate read is one statement on the advice savepoint, under the 500 ms
		// statement_timeout that savepoint sets. A lock no part of the write path takes holds that
		// one statement off until the bound ends it, which is the failure a stuck or slow read
		// would be, with nothing in the production path arranged for the test.
		lockTx, err := database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatalf("begin the lock's transaction: %v", err)
		}
		defer func() { _ = lockTx.Rollback(context.Background()) }()
		if _, err := lockTx.Exec(context.Background(), "lock table design_gates in access exclusive mode"); err != nil {
			t.Fatalf("lock design_gates: %v", err)
		}
		// The edit runs on a goroutine of its own so the lock's holder can watch the gate read
		// queue behind it while the write is still open. It writes a requirement, as supersededByEdit's
		// rows do, so the approval goes stale.
		request := designGateEditRequest(t, issue.PrimaryArtifactID,
			queryBlockMarkdown("requirement", "r-locked", "A requirement written while the gate read is locked out."))
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		waitForDatabaseLocks(t, lockTx, 1)
		response := <-answered

		superseded := adviceFromResponse(t, response.Code, response.Body.String()).SupersededApproval
		if superseded == nil || superseded.ApprovedVersion != approved || superseded.Version != approved+1 {
			t.Fatalf("superseded_approval = %#v, want version %d superseding the approval of %d: the approval is true whatever Dispatch holds about gates",
				superseded, approved+1, approved)
		}
		requireNoDesignGates(t, superseded, "a write whose gate read was locked out")
		// The write itself commits: the version is stored, and the approval it superseded reads as
		// stale on the document a person opens next.
		if read := readApproval(t, handler, issue.PrimaryArtifactID); read.Approval == nil ||
			read.Approval.LatestVersion != approved+1 || read.Approval.State != "stale" {
			t.Fatalf("the document's approval = %#v, want version %d stored and that approval stale",
				read.Approval, approved+1)
		}
	})
}

// A daemon older than holds publishes each entry with its step and its document alone, and the
// route stores such an entry with holds null (the older daemon's row of
// TestDesignGateRecordDecidesTheSupersededApprovalAdvice). So the contract a client is generated
// from takes an entry with no holds, while each entry the route answers carries one: the entry of
// the publish's body requires its step and its document and not holds, and the entry of the
// answer requires all three. PATCH /api/v2/issues/{key} writes the same set as its design_gates
// member, each entry the publish's own, so the /api/v2 document says the same of that member.
func TestADesignGateEntryOfAPublishMayLeaveOutHolds(t *testing.T) {
	t.Parallel()
	for _, written := range []struct {
		version        apiVersion
		body, property string
	}{
		{apiV1, "IssueDesignGatesInput", "gates"},
		{apiV2, "PatchIssueV2Input", "design_gates"},
	} {
		_, document := readOpenAPI(t, written.version)
		schema := func(name string) map[string]any {
			t.Helper()
			var read map[string]any
			if err := json.Unmarshal(document.Components.Schemas[name], &read); err != nil {
				t.Fatalf("read the /api/v%d schema %s: %v", written.version, name, err)
			}
			return read
		}
		properties, _ := schema(written.body)["properties"].(map[string]any)
		gates, _ := properties[written.property].(map[string]any)
		items, _ := gates["items"].(map[string]any)
		ref, _ := items["$ref"].(string)
		entry, found := strings.CutPrefix(ref, "#/components/schemas/")
		if !found {
			t.Fatalf("/api/v%d %s.%s holds %v, want a list of one named schema", written.version, written.body, written.property, gates)
		}
		if got, want := openAPIRequiredOf(t, entry, schema(entry)), []string{"artifact_id", "step"}; !slices.Equal(got, want) {
			t.Fatalf("an entry of the /api/v%d write (%s) requires %v, want %v: the route takes an entry with no holds and stores it as null",
				written.version, entry, got, want)
		}
		if got, want := openAPIRequiredOf(t, "IssueDesignGate", schema("IssueDesignGate")), []string{"artifact_id", "holds", "step"}; !slices.Equal(got, want) {
			t.Fatalf("an entry of the /api/v%d answer (IssueDesignGate) requires %v, want %v: every entry the route answers carries holds",
				written.version, got, want)
		}
	}
}

// The publish replaces the issue's whole set, so two publishes of one issue at the same time leave
// one of the two sets, whole, and never a mix, and each answers the set it stored: the same rule as
// the role-holder publish (issue_role_holders.go), whose acceptance found the mix. Twenty rounds,
// because one round can pass by the order the two happen to run in.
func TestTwoDesignGatePublishesOfOneIssueAtOnceLeaveOneWholeSet(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	createAdviceProject(t, handler, "DGATE")
	issue := createAdviceIssue(t, handler, "DGATE", "Racing publishes", nil).Key
	sets := [][]issueDesignGate{
		{{Step: model.GatedStepCriteria, ArtifactID: "artifact-a"}},
		{{Step: model.GatedStepSpec, ArtifactID: "artifact-b"}},
	}
	for round := range 20 {
		publishDesignGates(t, handler, issue, []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: "artifact-z"},
			{Step: model.GatedStepSpec, ArtifactID: "artifact-z"},
		})
		codes := make([]int, 2)
		answers := make([][]issueDesignGate, 2)
		var start, done sync.WaitGroup
		start.Add(1)
		for index, set := range sets {
			done.Add(1)
			go func() {
				defer done.Done()
				start.Wait()
				response := publishDesignGatesResponse(t, handler, issue, map[string]any{"gates": set, "actor": sessionActor()})
				codes[index] = response.Code
				if response.Code == http.StatusOK {
					answers[index] = decodeBody[issueDesignGates](t, response).Gates
				}
			}()
		}
		start.Done()
		done.Wait()
		stored := recordedDesignGates(t, handler, issue)
		if !slices.Equal(stored, sets[0]) && !slices.Equal(stored, sets[1]) {
			t.Errorf("round %d: the issue records %v, want exactly %v or %v", round+1, stored, sets[0], sets[1])
		}
		for index, set := range sets {
			if codes[index] != http.StatusOK {
				t.Errorf("round %d: publish %d answered %d, want 200", round+1, index, codes[index])
			} else if !slices.Equal(answers[index], set) {
				t.Errorf("round %d: publish %d of %v answered %v, want the set it stored", round+1, index, set, answers[index])
			}
		}
	}
}

// The design_gates rows of the retired `decisions` step stay, and this build ignores them. A row
// of that step, written beside a `spec` row as a
// daemon of the release before stored it, is in neither the issue's gates nor the
// superseded-approval advice, which name the `spec` step alone, and no read deletes it. The
// project's stored list of that step alone reads as [spec], so the spec gate still names its
// clause. A publish of a set holding the step, which a daemon of the release before still sends,
// is taken: the step is dropped, and that publish's own rule takes the issue's row of it away. The
// edit writes a requirement: R14's record carry carries the spec's approval across prose.
func TestADesignGateRowOfTheDecisionsStepIsIgnored(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	createAdviceProject(t, handler, "DROW")
	if _, err := database.Pool.Exec(ctx, `update projects set gated_steps = array['decisions'] where key = 'DROW'`); err != nil {
		t.Fatalf("store the project's list as the release before published it: %v", err)
	}
	spec := "# Design\n\nThe design, as approved.\n"
	issue := createAdviceIssue(t, handler, "DROW", "Gated before the release", &spec)
	publishDesignGates(t, handler, issue.Key, []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}})
	if _, err := database.Pool.Exec(ctx, `insert into design_gates (issue, step, artifact_id) values ($1, 'decisions', $2)`,
		issue.Key, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("store a row of the decisions step as the release before wrote it: %v", err)
	}
	decisionsRows := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from design_gates where issue = $1 and step = 'decisions'`, issue.Key).Scan(&count); err != nil {
			t.Fatalf("count the decisions rows: %v", err)
		}
		return count
	}

	specOnly := []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}}
	if got := recordedDesignGates(t, handler, issue.Key); !slices.Equal(got, specOnly) {
		t.Fatalf("%s records %#v beside a row of the decisions step, want the spec's row alone %#v", issue.Key, got, specOnly)
	}
	approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)
	superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, queryBlockMarkdown("requirement", "r-unseen", "A requirement the gate had not seen."), approved)
	if want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}; !slices.Equal(superseded.DesignGates, want) {
		t.Fatalf("the superseded-approval advice names %#v, want %#v: the spec step alone, on a list of the decisions step alone read as [spec]",
			superseded.DesignGates, want)
	}
	if rows := decisionsRows(); rows != 1 {
		t.Fatalf("%s holds %d rows of the decisions step after the reads, want the one stored: no read deletes it", issue.Key, rows)
	}
	projects := decodeBody[[]model.Project](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice"))
	for _, project := range projects {
		if project.Key == "DROW" && !slices.Equal(project.GatedSteps, []string{model.GatedStepSpec}) {
			t.Fatalf("the project list reads DROW's stored [decisions] as %v, want [spec]", project.GatedSteps)
		}
	}

	published := publishDesignGates(t, handler, issue.Key, []issueDesignGate{
		{Step: "decisions", ArtifactID: issue.PrimaryArtifactID},
		{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
	})
	if !slices.Equal(published.Gates, specOnly) || decisionsRows() != 0 {
		t.Fatalf("a publish holding the decisions step answered %#v and left %d rows of it, want %#v and none",
			published.Gates, decisionsRows(), specOnly)
	}
}
