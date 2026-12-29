package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func newOwedSpecRigHolding(t *testing.T, first, blocks string) owedSpecRig {
	t.Helper()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "OWED", "A spec past the block bound", first)
	if indexed := blockIndexVersion(t, database, issue.PrimaryArtifactID); indexed == nil || *indexed != 1 {
		t.Fatalf("the spec's first version is indexed at %v, want version 1, which its own write indexes", indexed)
	}
	uploaded := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "spec.md",
		blocks+"\n"+strings.Repeat("- x\n", itemsOverTheBlockBound))
	if indexed := blockIndexVersion(t, database, issue.PrimaryArtifactID); indexed != nil {
		t.Fatalf("version %d of the spec is indexed at %d, want its block index owed", uploaded.Version.Number, *indexed)
	}
	return owedSpecRig{t: t, handler: handler, database: database, deps: deps, issue: issue.Key,
		spec: "dispatch://" + issue.Key + "/spec", specID: issue.PrimaryArtifactID, refKey: issue.Key + "/spec", owed: uploaded.Version.Number}
}

func requireNoRetry(t *testing.T, name string, response *httptest.ResponseRecorder, code string, words ...string) {
	t.Helper()
	expectRefusal(t, name, response, http.StatusBadRequest, code, words...)
	if retry := response.Header().Get("Retry-After"); retry != "" {
		t.Fatalf("%s: Retry-After %q, want none: the same write is refused again", name, retry)
	}
}

func TestAPointerAtABlockTheOwedVersionRetypesAsksForARetry(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRigHolding(t,
		":::check{#r1 surface=\"cli\" run=\"true\"}\nA check before the type changes.\n:::\n",
		":::requirement{#r1}\nA requirement after the type changes.\n:::\n")
	upload := func() *httptest.ResponseRecorder { return rig.uploadChecks(checkServing("c1", rig.address("r1"))) }

	rig.requireOwed("an upload serving r1, which only the owed version holds as a requirement", upload())
	if id := rig.checksID(); id != "" {
		t.Fatalf("the refused upload left checks.md %s, want no document", id)
	}
	rig.reconcile()
	wantStatus(t, "the same upload once indexed", upload(), http.StatusCreated)
}

func TestAPointerAtARetiredDocumentsOwedBlockIsRefusedForGood(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRigHolding(t, "# Scope\n", "# Scope\n")
	owner := "/api/v1/issues/" + rig.issue
	notes := uploadDocument(t, rig.handler, owner, "notes.md",
		":::check{#r2 surface=\"cli\" run=\"true\"}\nA check before the type changes.\n:::\n")
	if indexed := blockIndexVersion(t, rig.database, notes.Artifact.ID); indexed == nil || *indexed != 1 {
		t.Fatalf("the notes' first version is indexed at %v, want version 1", indexed)
	}
	uploaded := uploadDocument(t, rig.handler, owner, "notes.md",
		twoRequirements+"\n"+strings.Repeat("- x\n", itemsOverTheBlockBound))
	if uploaded.Artifact.ID != notes.Artifact.ID || uploaded.Version.Number != 2 {
		t.Fatalf("the second notes upload wrote document %s version %d, want document %s version 2",
			uploaded.Artifact.ID, uploaded.Version.Number, notes.Artifact.ID)
	}
	if indexed := blockIndexVersion(t, rig.database, notes.Artifact.ID); indexed != nil {
		t.Fatalf("version 2 of the notes is indexed at %d, want its block index owed", *indexed)
	}
	target := rig
	target.spec, target.specID, target.refKey, target.owed =
		"dispatch://"+rig.issue+"/artifact/notes-md", notes.Artifact.ID, notes.Artifact.RefKey, uploaded.Version.Number
	cases := []struct {
		name, block string
		words       []string
	}{
		{"an unlisted requirement", "r1", []string{"which no document holds"}},
		{"a requirement listed as a check", "r2", []string{`"check"`, "points only at", "requirement"}},
	}
	for _, c := range cases {
		target.requireOwed(c.name+" while the notes are live and owed",
			target.uploadChecks(checkServing("c1", target.address(c.block))))
	}

	retireTestDocument(t, rig.database, notes.Artifact.ID)
	rig.reconcile()
	if indexed := blockIndexVersion(t, rig.database, notes.Artifact.ID); indexed != nil {
		t.Fatalf("one reconciliation pass indexed the retired notes at %d, want its block index still owed", *indexed)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			target := target
			target.t = t
			address := target.address(c.block)
			words := append([]string{`"serves"`, address}, c.words...)
			requireNoRetry(t, c.name+" after the notes are retired",
				target.uploadChecks(checkServing("c1", address)), "INVALID_MARKDOWN", words...)
		})
	}
	if id := rig.checksID(); id != "" {
		t.Fatalf("a refused upload left checks.md %s, want no document", id)
	}
}

func TestAPointerNoIndexCanMakeValidIsRefusedForGoodWhileItsTargetIsOwed(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRigHolding(t, "# Scope\n",
		":::requirement{#r1}\nEvery write is idempotent.\n:::\n\n:::plan_task{#b1}\nBuild the part.\n:::\n")
	requirement, task := rig.address("r1"), rig.address("b1")
	child := createChildIssue(t, rig.handler, "OWED", rig.issue, "# Scope\n")
	apart := requireCreatedIssue(t, createIssueRequest(t, rig.handler, map[string]any{
		"project": "OWED", "title": "Work under no parent", "spec": "# Scope\n", "force": true,
	}))
	notes := createProjectDocument(t, rig.handler, "OWED", "notes.md", "Notes.\n")
	needing := func(id, ref string) string {
		return ":::plan_task{#" + id + " needs=\"" + ref + "\"}\nUse the part.\n:::\n"
	}
	upload := func(owner, content string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/"+owner+"/artifacts",
			map[string]any{"name": "pointers.md", "content": content}, "alice")
	}
	absent := refs.BlockRef("dispatch://"+rig.issue+"/artifact/absent-md", "r1")
	cases := []struct {
		name, code string
		write      func() *httptest.ResponseRecorder
		words      []string
	}{
		{"an upload of a project document", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder { return upload("projects/OWED", checkServing("c1", requirement)) },
			[]string{`"serves"`, requirement, "a block of itself"}},
		{"an edit of a project document", "INVALID_OP",
			func() *httptest.ResponseRecorder {
				return rig.insertIn(notes.ID, "end", checkServing("c1", requirement))
			},
			[]string{`"serves"`, requirement, "a block of itself"}},
		{"a check of an issue the target's issue is not above", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder { return upload("issues/"+apart.Key, checkServing("c1", requirement)) },
			[]string{`"serves"`, requirement, "of an issue above it"}},
		{"a need of another document of the same issue", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder { return upload("issues/"+rig.issue, needing("t1", task)) },
			[]string{`"needs"`, task, "its own document"}},
		{"a need of another issue tree", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder { return upload("issues/"+apart.Key, needing("t1", task)) },
			[]string{`"needs"`, task, "this issue tree"}},
		{"a need the shipped schema does not create yet", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder { return upload("issues/"+child.Key, needing("t1", task)) },
			[]string{`"needs"`, task, "cannot introduce needs"}},
		{"an owed pointer before one out of scope", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder {
				return upload("issues/"+rig.issue, checkServing("c1", requirement)+"\n"+needing("t1", task))
			},
			[]string{`"needs"`, task, "its own document"}},
		{"an owed pointer before one at a document that does not exist", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder {
				return upload("issues/"+rig.issue, checkServing("c1", requirement)+"\n"+checkServing("c2", absent))
			},
			[]string{`"serves"`, absent, "which no document holds"}},
	}
	for _, c := range cases {
		requireNoRetry(t, c.name+", while owed", c.write(), c.code, c.words...)
	}
	rig.reconcile()
	for _, c := range cases {
		requireNoRetry(t, c.name+", once indexed", c.write(), c.code, c.words...)
	}
}

func TestAnOutOfScopePointerIntoAnOwedDocumentTheCallerMayNotSeeNamesNoDocument(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRigHolding(t, "# Scope\n",
		":::requirement{#r1}\nEvery write is idempotent.\n:::\n\n:::plan_task{#b1}\nBuild the part.\n:::\n")
	child := createChildIssue(t, rig.handler, "OWED", rig.issue, "# Scope\n")
	upload := func(owner, content string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/"+owner+"/artifacts",
			map[string]any{"name": "pointers.md", "content": content}, "bob")
	}
	withHiddenDocument(t, rig.database, rig.refKey, func() {
		requireNoRetry(t, "bob's project document serving r1 of the spec alice keeps to herself",
			upload("projects/OWED", checkServing("c1", rig.address("r1"))), "INVALID_MARKDOWN", rig.address("r1"), "which no document holds")
		requireNoRetry(t, "bob's child issue needing b1 of the spec alice keeps to herself",
			upload("issues/"+child.Key, ":::plan_task{#t1 needs=\""+rig.address("b1")+"\"}\nUse the part.\n:::\n"),
			"INVALID_MARKDOWN", rig.address("b1"), "which no document holds")
	})
}

func TestAWriteWithNoCallerIsNotAskedToRetryWhileItsPointersDocumentIsOwed(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	notes := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "notes.md", "Notes.\n").Artifact.ID
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := rig.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	_, err = rig.deps.Docs.ApplyOps(joined, notes,
		[]model.EditOp{{Op: "insert", After: "end", Markdown: checkServing("c1", rig.address("r1"))}},
		model.Actor{Kind: "user", ID: "alice"}, nil)
	var owed *docs.BlockIndexOwedError
	if errors.As(err, &owed) || !errors.Is(err, pmdoc.ErrBlockPointer) || !strings.Contains(err.Error(), "which no document holds") {
		t.Fatalf("a write that carries no caller = %v, want the refusal of a block that no document holds", err)
	}
}
