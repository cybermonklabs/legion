package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func publishDesignGatesResponse(t *testing.T, handler http.Handler, issueKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return agentRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issueKey+"/design-gates", body, "agent-token")
}

func publishDesignGates(t *testing.T, handler http.Handler, issueKey string, gates []issueDesignGate) issueDesignGates {
	t.Helper()
	response := publishDesignGatesResponse(t, handler, issueKey, map[string]any{"gates": gates, "actor": sessionActor()})
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", gates, issueKey, response.Code, response.Body.String())
	}
	return decodeBody[issueDesignGates](t, response)
}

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

func setIssueStatus(t *testing.T, handler http.Handler, issueKey, status string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issueKey,
		map[string]string{"status": status}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("move %s to %s: status=%d body=%s", issueKey, status, response.Code, response.Body.String())
	}
}

func issueEventTypes(t *testing.T, handler http.Handler, issueKey string) []string {
	t.Helper()
	types := []string{}
	for _, event := range issueEvents(t, handler, issueKey) {
		types = append(types, event.Type)
	}
	return types
}

<<<<<<< ours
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
||||||| base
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

func supersededByEdit(t *testing.T, handler http.Handler, artifactID, markdown string, approved int) *supersededApproval {
	t.Helper()
	superseded := editAdviceDocument(t, handler, artifactID, markdown).SupersededApproval
	if superseded == nil || superseded.ApprovedVersion != approved || superseded.Version != approved+1 {
		t.Fatalf("superseded_approval = %#v, want version %d superseding the approval of %d",
			superseded, approved+1, approved)
	}
	return superseded
}

func requireNoDesignGates(t *testing.T, superseded *supersededApproval, what string) {
	t.Helper()
	if len(superseded.DesignGates) != 0 {
		t.Fatalf("%s reports design_gates %#v, want none", what, superseded.DesignGates)
	}
}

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

		publishDesignGates(t, handler, issue.Key, []issueDesignGate{})
		if got := recordedDesignGates(t, handler, issue.Key); len(got) != 0 {
			t.Fatalf("%s records %#v after the empty publish, want none", issue.Key, got)
		}
	})

	t.Run("a document of another issue is stored as given", func(t *testing.T) {
		root := createAdviceIssue(t, handler, "DGATE", "Handed-over root", &spec)
		child := createDesignGateChild(t, handler, "DGATE", root.Key, "Hand-over child")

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
		if err := deps.Docs.Quiesce(context.Background()); err != nil {
			t.Fatalf("settle the issue's documents: %v", err)
		}
		before := issueEventTypes(t, handler, issue.Key)

		gated := []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}}
		publishDesignGates(t, handler, issue.Key, gated)
		if after := issueEventTypes(t, handler, issue.Key); !slices.Equal(after, before) {
			t.Fatalf("a publish that changed the set left %v, want the %v already there: the record is the daemon's own fact about its own gate", after, before)
		}
		publishDesignGates(t, handler, issue.Key, gated)
		if after := issueEventTypes(t, handler, issue.Key); !slices.Equal(after, before) {
			t.Fatalf("a republish of the same set left %v, want the %v already there", after, before)
		}
	})

	t.Run("the credential the deployment configured publishes", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Machine publish", &spec)
		if inbox := agentRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "agent-token"); inbox.Code != http.StatusForbidden {
			t.Fatalf("the deployment's credential on the inbox: status=%d body=%s, want 403", inbox.Code, inbox.Body.String())
		}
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

		superseded := supersededByEdit(t, handler, verification.Artifact.ID, "One more check.", approved)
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

		superseded := supersededByEdit(t, handler, plan.Artifact.ID, "One more task.", plan.Version.Number)
		requireNoDesignGates(t, superseded, "a plan a plan review approved")
	})

	t.Run("a child issue's primary document no gate records", func(t *testing.T) {
		parent := createAdviceIssue(t, handler, "DGATE", "Parent of the child", &spec)
		child := createDesignGateChild(t, handler, "DGATE", parent.Key, "Child with its own spec")
		approved := approveAdviceDocument(t, handler, child.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, child.PrimaryArtifactID, "A sentence the child gained.", approved)
		requireNoDesignGates(t, superseded, "a child issue's primary document")
	})

	t.Run("a live issue's gate names that issue and its step", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Gated spec", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence the gate had not seen.", approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the write reopened that issue's spec gate", superseded.DesignGates, want)
		}
	})

	t.Run("two live issues' gates name both, each with its step", func(t *testing.T) {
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

		superseded := supersededByEdit(t, handler, owner.PrimaryArtifactID, "A sentence neither gate had seen.", approved)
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

		superseded := supersededByEdit(t, handler, live.PrimaryArtifactID, "A sentence the open gate had not seen.", approved)
		want := []supersededApprovalGate{{Issue: live.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: a gate on a done issue holds no READY back", superseded.DesignGates, want)
		}
	})

	t.Run("a gate on an issue parked out of the workflow is named", func(t *testing.T) {
		for _, status := range []string{model.IssueStatusTriage, "icebox", "backlog"} {
			t.Run(status, func(t *testing.T) {
				document := createAdviceIssue(t, handler, "DGATE", "The document's own issue", &spec)
				parked := createAdviceIssue(t, handler, "DGATE", "The gate of a tree that runs nothing", &spec)
				publishDesignGates(t, handler, parked.Key, []issueDesignGate{
					{Step: model.GatedStepSpec, ArtifactID: document.PrimaryArtifactID},
				})
				setIssueStatus(t, handler, parked.Key, status)
				approved := approveAdviceDocument(t, handler, document.PrimaryArtifactID)

				superseded := supersededByEdit(t, handler, document.PrimaryArtifactID, "A sentence the parked gate had not seen.", approved)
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

		superseded := supersededByEdit(t, handler, live.PrimaryArtifactID, "A sentence no open gate waits on.", approved)
		requireNoDesignGates(t, superseded, "a document only a done issue's gate records")
	})

	t.Run("a cleared record names none", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "The gate the daemon withdrew", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence written after the gate went.", approved)
		requireNoDesignGates(t, superseded, "a document whose gate record the daemon cleared")
	})

	t.Run("a gate on a step the deployment does not gate names none", func(t *testing.T) {
		createAdviceProject(t, handler, "GATEONE")
		publishGatedSteps(t, handler, "GATEONE", []string{model.GatedStepSpec})
		issue := createAdviceIssue(t, handler, "GATEONE", "Gated on its spec alone", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: issue.PrimaryArtifactID},
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence the spec gate had not seen.", approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the criteria gate of a deployment that gates the spec alone holds no READY back",
				superseded.DesignGates, want)
		}
	})

	t.Run("a criteria row the daemon says holds its tree is named though the list gates the spec alone", func(t *testing.T) {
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

		superseded := supersededByEdit(t, handler, verification.Artifact.ID, "One more check.", approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepCriteria}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the write reopened the criteria gate that holds this tree",
				superseded.DesignGates, want)
		}
	})

	t.Run("PATCH /api/v2/issues/{key}'s design_gates stores holds as the publish does", func(t *testing.T) {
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
		superseded := supersededByEdit(t, handler, verification.Artifact.ID, "One more check.", approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepCriteria}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the /api/v2 write said the criteria row holds this tree",
				superseded.DesignGates, want)
		}
	})

	t.Run("a row the daemon says holds nothing names none though the list names its step", func(t *testing.T) {
		createAdviceProject(t, handler, "GATEFREE")
		publishGatedSteps(t, handler, "GATEFREE", []string{model.GatedStepSpec})
		issue := createAdviceIssue(t, handler, "GATEFREE", "Recorded by a daemon whose gate holds nothing here", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID, Holds: new(false)},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence no gate waits on.", approved)
		requireNoDesignGates(t, superseded, "a document whose one gate row the daemon says holds nothing")
	})

	t.Run("a row an older daemon published keeps the answer the list gives", func(t *testing.T) {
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
		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence the spec gate had not seen.", approvedSpec)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the list names the spec of a row that says nothing of it",
				superseded.DesignGates, want)
		}
		approvedVerification := approveAdviceDocument(t, handler, verification.Artifact.ID)
		superseded = supersededByEdit(t, handler, verification.Artifact.ID, "One more check.", approvedVerification)
		requireNoDesignGates(t, superseded, "a Verification document whose criteria row says nothing of holding its tree")
	})

	t.Run("a project whose deployment gates nothing names none", func(t *testing.T) {
		createAdviceProject(t, handler, "GATENONE")
		issue := createAdviceIssue(t, handler, "GATENONE", "Recorded by a daemon that gates nothing", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence no gate waits on.", approved)
		requireNoDesignGates(t, superseded, "a document a gate of a deployment that gates nothing records")
	})

	t.Run("a gate read that never answers costs the gate list and never the write", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Locked-out gate read", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		lockTx, err := database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatalf("begin the lock's transaction: %v", err)
		}
		defer func() { _ = lockTx.Rollback(context.Background()) }()
		if _, err := lockTx.Exec(context.Background(), "lock table design_gates in access exclusive mode"); err != nil {
			t.Fatalf("lock design_gates: %v", err)
		}
		request := designGateEditRequest(t, issue.PrimaryArtifactID, "A sentence written while the gate read is locked out.")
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
=======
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

func supersededByEdit(t *testing.T, handler http.Handler, artifactID, markdown string, approved int) *supersededApproval {
	t.Helper()
	superseded := editAdviceDocument(t, handler, artifactID, markdown).SupersededApproval
	if superseded == nil || superseded.ApprovedVersion != approved || superseded.Version != approved+1 {
		t.Fatalf("superseded_approval = %#v, want version %d superseding the approval of %d",
			superseded, approved+1, approved)
	}
	return superseded
}

func requireNoDesignGates(t *testing.T, superseded *supersededApproval, what string) {
	t.Helper()
	if len(superseded.DesignGates) != 0 {
		t.Fatalf("%s reports design_gates %#v, want none", what, superseded.DesignGates)
	}
}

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

func TestDesignGateRecordDecidesTheSupersededApprovalAdvice(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createAdviceProject(t, handler, "DGATE")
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

		publishDesignGates(t, handler, issue.Key, []issueDesignGate{})
		if got := recordedDesignGates(t, handler, issue.Key); len(got) != 0 {
			t.Fatalf("%s records %#v after the empty publish, want none", issue.Key, got)
		}
	})

	t.Run("a document of another issue is stored as given", func(t *testing.T) {
		root := createAdviceIssue(t, handler, "DGATE", "Handed-over root", &spec)
		child := createDesignGateChild(t, handler, "DGATE", root.Key, "Hand-over child")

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
		if err := deps.Docs.Quiesce(context.Background()); err != nil {
			t.Fatalf("settle the issue's documents: %v", err)
		}
		before := issueEventTypes(t, handler, issue.Key)

		gated := []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}}
		publishDesignGates(t, handler, issue.Key, gated)
		if after := issueEventTypes(t, handler, issue.Key); !slices.Equal(after, before) {
			t.Fatalf("a publish that changed the set left %v, want the %v already there: the record is the daemon's own fact about its own gate", after, before)
		}
		publishDesignGates(t, handler, issue.Key, gated)
		if after := issueEventTypes(t, handler, issue.Key); !slices.Equal(after, before) {
			t.Fatalf("a republish of the same set left %v, want the %v already there", after, before)
		}
	})

	t.Run("the credential the deployment configured publishes", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Machine publish", &spec)
		if inbox := agentRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "agent-token"); inbox.Code != http.StatusForbidden {
			t.Fatalf("the deployment's credential on the inbox: status=%d body=%s, want 403", inbox.Code, inbox.Body.String())
		}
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

		superseded := supersededByEdit(t, handler, verification.Artifact.ID, "One more check.", approved)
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

		superseded := supersededByEdit(t, handler, plan.Artifact.ID, "One more task.", plan.Version.Number)
		requireNoDesignGates(t, superseded, "a plan a plan review approved")
	})

	t.Run("a child issue's primary document no gate records", func(t *testing.T) {
		parent := createAdviceIssue(t, handler, "DGATE", "Parent of the child", &spec)
		child := createDesignGateChild(t, handler, "DGATE", parent.Key, "Child with its own spec")
		approved := approveAdviceDocument(t, handler, child.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, child.PrimaryArtifactID, "A sentence the child gained.", approved)
		requireNoDesignGates(t, superseded, "a child issue's primary document")
	})

	t.Run("a live issue's gate names that issue and its step", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Gated spec", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence the gate had not seen.", approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the write reopened that issue's spec gate", superseded.DesignGates, want)
		}
	})

	t.Run("two live issues' gates name both, each with its step", func(t *testing.T) {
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

		superseded := supersededByEdit(t, handler, owner.PrimaryArtifactID, "A sentence neither gate had seen.", approved)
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

		superseded := supersededByEdit(t, handler, live.PrimaryArtifactID, "A sentence the open gate had not seen.", approved)
		want := []supersededApprovalGate{{Issue: live.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: a gate on a done issue holds no READY back", superseded.DesignGates, want)
		}
	})

	t.Run("a gate on an issue parked out of the workflow is named", func(t *testing.T) {
		for _, status := range []string{model.IssueStatusTriage, "icebox", "backlog"} {
			t.Run(status, func(t *testing.T) {
				document := createAdviceIssue(t, handler, "DGATE", "The document's own issue", &spec)
				parked := createAdviceIssue(t, handler, "DGATE", "The gate of a tree that runs nothing", &spec)
				publishDesignGates(t, handler, parked.Key, []issueDesignGate{
					{Step: model.GatedStepSpec, ArtifactID: document.PrimaryArtifactID},
				})
				setIssueStatus(t, handler, parked.Key, status)
				approved := approveAdviceDocument(t, handler, document.PrimaryArtifactID)

				superseded := supersededByEdit(t, handler, document.PrimaryArtifactID, "A sentence the parked gate had not seen.", approved)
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

		superseded := supersededByEdit(t, handler, live.PrimaryArtifactID, "A sentence no open gate waits on.", approved)
		requireNoDesignGates(t, superseded, "a document only a done issue's gate records")
	})

	t.Run("a cleared record names none", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "The gate the daemon withdrew", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence written after the gate went.", approved)
		requireNoDesignGates(t, superseded, "a document whose gate record the daemon cleared")
	})

	t.Run("a gate on a step the deployment does not gate names none", func(t *testing.T) {
		createAdviceProject(t, handler, "GATEONE")
		publishGatedSteps(t, handler, "GATEONE", []string{model.GatedStepSpec})
		issue := createAdviceIssue(t, handler, "GATEONE", "Gated on its spec alone", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: issue.PrimaryArtifactID},
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence the spec gate had not seen.", approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the criteria gate of a deployment that gates the spec alone holds no READY back",
				superseded.DesignGates, want)
		}
	})

	t.Run("a criteria row the daemon says holds its tree is named though the list gates the spec alone", func(t *testing.T) {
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

		superseded := supersededByEdit(t, handler, verification.Artifact.ID, "One more check.", approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepCriteria}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the write reopened the criteria gate that holds this tree",
				superseded.DesignGates, want)
		}
	})

	t.Run("PATCH /api/v2/issues/{key}'s design_gates stores holds as the publish does", func(t *testing.T) {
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
		superseded := supersededByEdit(t, handler, verification.Artifact.ID, "One more check.", approved)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepCriteria}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the /api/v2 write said the criteria row holds this tree",
				superseded.DesignGates, want)
		}
	})

	t.Run("a row the daemon says holds nothing names none though the list names its step", func(t *testing.T) {
		createAdviceProject(t, handler, "GATEFREE")
		publishGatedSteps(t, handler, "GATEFREE", []string{model.GatedStepSpec})
		issue := createAdviceIssue(t, handler, "GATEFREE", "Recorded by a daemon whose gate holds nothing here", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID, Holds: new(false)},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence no gate waits on.", approved)
		requireNoDesignGates(t, superseded, "a document whose one gate row the daemon says holds nothing")
	})

	t.Run("a row an older daemon published keeps the answer the list gives", func(t *testing.T) {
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
		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence the spec gate had not seen.", approvedSpec)
		want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}
		if !slices.Equal(superseded.DesignGates, want) {
			t.Fatalf("design_gates = %#v, want %#v: the list names the spec of a row that says nothing of it",
				superseded.DesignGates, want)
		}
		approvedVerification := approveAdviceDocument(t, handler, verification.Artifact.ID)
		superseded = supersededByEdit(t, handler, verification.Artifact.ID, "One more check.", approvedVerification)
		requireNoDesignGates(t, superseded, "a Verification document whose criteria row says nothing of holding its tree")
	})

	t.Run("a project whose deployment gates nothing names none", func(t *testing.T) {
		createAdviceProject(t, handler, "GATENONE")
		issue := createAdviceIssue(t, handler, "GATENONE", "Recorded by a daemon that gates nothing", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence no gate waits on.", approved)
		requireNoDesignGates(t, superseded, "a document a gate of a deployment that gates nothing records")
	})

	t.Run("a gate read that never answers costs the gate list and never the write", func(t *testing.T) {
		issue := createAdviceIssue(t, handler, "DGATE", "Locked-out gate read", &spec)
		publishDesignGates(t, handler, issue.Key, []issueDesignGate{
			{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
		})
		approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)

		lockTx, err := database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatalf("begin the lock's transaction: %v", err)
		}
		defer func() { _ = lockTx.Rollback(context.Background()) }()
		if _, err := lockTx.Exec(context.Background(), "lock table design_gates in access exclusive mode"); err != nil {
			t.Fatalf("lock design_gates: %v", err)
		}
		request := designGateEditRequest(t, issue.PrimaryArtifactID, "A sentence written while the gate read is locked out.")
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
		if read := readApproval(t, handler, issue.PrimaryArtifactID); read.Approval == nil ||
			read.Approval.LatestVersion != approved+1 || read.Approval.State != "stale" {
			t.Fatalf("the document's approval = %#v, want version %d stored and that approval stale",
				read.Approval, approved+1)
		}
	})
}

>>>>>>> theirs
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
<<<<<<< ours
||||||| base

// The design_gates rows of the retired `decisions` step stay, and this build ignores them. A row
// of that step, written beside a `spec` row as a
// daemon of the release before stored it, is in neither the issue's gates nor the
// superseded-approval advice, which name the `spec` step alone, and no read deletes it. The
// project's stored list of that step alone reads as [spec], so the spec gate still names its
// clause. A publish of a set holding the step, which a daemon of the release before still sends,
// is taken: the step is dropped, and that publish's own rule takes the issue's row of it away.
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
	superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence the gate had not seen.", approved)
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
=======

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
	superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence the gate had not seen.", approved)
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
>>>>>>> theirs
