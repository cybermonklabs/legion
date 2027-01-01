package documents

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

const specFormText = "The answer names the scope, the root, the part the document plays, the count of each kind of text and the findings: findings holds at most 500 of them, and findings_total counts them all. finding_lines are the lines that list those findings, as dispatch spec-form prints them: a head that counts the texts that break the form when Dispatch refuses the approval, then one line for each finding, as the refusal of an approval request writes it, then a line that says how many it lists when it lists fewer than findings_total. It also names the list of terms of the root. The scope is covered, list, no_root, root, outside or not_spec. It lists the findings of a document out of scope too. refuses_approval says if Dispatch refuses an approval request or an approval of that version. A version that the document does not have is 404 VERSION_NOT_FOUND." +
	" The response fields are artifact_id, name, version, in_scope, scope, plays, root, texts, findings, " +
	"findings_total, finding_lines, terms, unread and refuses_approval. The scope is covered for a " +
	"descendant issue's spec or Verification document, or list for the root's terms.md. Only these two " +
	"are in_scope. no_root means that no root is configured. root means another document of the root " +
	"issue. outside means the document has no issue or has no named root. not_spec means the document is " +
	"under a root but plays neither role. The plays field is spec, verification or the empty string. The " +
	"root field names the nearest configured root or is null if there is none, or if the caller may not " +
	"read its issue. For a limited member the person rule checks only their own name, the project's " +
	"owner, and people who have written or acted there. Email addresses are checked without a " +
	"person lookup. What a caller is told is also held to what they may read: terms and unread entries " +
	"of an issue they may not read are left out, and a finding " +
	"that names the document of such an issue no longer names that document or its issue, and says that " +
	"a document the caller may not read is the cause. The refuses_approval field " +
	"is true only if the document is in scope and has a finding. Dispatch checks the document even if no " +
	"root is configured. It stops the check when the client cancels the request. Each term entry contains " +
	"term, definition, document, version and issue. Dispatch sorts the list by term and returns an empty " +
	"list when the document has no root. unread lists each approved version under the root that Dispatch " +
	"could not read while it made the term list. This can include a version of the document this route " +
	"checks. An unreadable latest approved version supplies no terms. An unreadable older approved " +
	"version affects only the order of competing definitions from readable latest versions. "

type specFormQuery struct {
	Version int `query:"version"`
}

type specFormV2Query struct {
	Version *int `query:"version" min:"1" max:"2147483647"`
}

func (s *Server) getArtifactSpecForm(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.specFormDocument(w, r)
	if !ok {
		return
	}
	version, present, valid := apiform.QueryInt(r.URL.Query(), "version", 1, maxApprovalVersion)
	if present && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "version must be a whole number of 1 or more")
		return
	}
	var chosen *int
	if present {
		chosen = &version
	}
	read, err := s.readSpecForm(r.Context(), s.Deps.Store.Pool, artifact, chosen)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

const specFormOfAFile = "only a document holds texts of The Spec"

func (s *Server) getArtifactSpecFormV2(w http.ResponseWriter, r *http.Request) {
	version := core.V2Query[specFormV2Query](r).Version
	ctx := r.Context()
	var artifact model.Artifact
	var read specFormRead
	if err := s.readSeenArtifact(r, &ctx, func(b *pgx.Batch, id string) {
		queueArtifactRow(b, core.ArtifactByIDStatement, id, &artifact)
	}, func(q core.Queryer, _ *pgx.Batch) (err error) {
		if err := requireDocument(artifact, specFormOfAFile); err != nil {
			return err
		}
		read, err = s.readSpecForm(ctx, q, artifact, version)
		return err
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

func (s *Server) specFormDocument(w http.ResponseWriter, r *http.Request) (model.Artifact, bool) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, specFormOfAFile)
		return model.Artifact{}, false
	}
	return artifact, true
}

// readSpecForm reads the form of one version of a document, or of its latest settled version for nil.
func (s *Server) readSpecForm(ctx context.Context, q core.Queryer, artifact model.Artifact, chosen *int) (specFormRead, error) {
	var version int
	var err error
	if chosen != nil {
		version = *chosen
	} else if version, err = documentkit.SettledVersionNumber(ctx, q, artifact.ID); err != nil {
		return specFormRead{}, err
	} else if version == 0 {
		return specFormRead{}, core.Errorf(apicode.NoVersion, "the document has no settled version to read yet")
	}
	result, err := s.Deps.SpecForm.SpecFormOf(ctx, q, conversationkit.TermsUnheld(), []model.AskApprovalDocument{{ArtifactID: artifact.ID, Name: artifact.Name, Version: version}}, core.ActRead)
	if err != nil {
		return specFormRead{}, err
	}
	document := result.Documents[0]
	plays := ""
	switch {
	case core.IsSpecDocument(artifact):
		plays = "spec"
	case core.DocumentPlays(artifact, model.ArtifactRoleVerification):
		plays = model.ArtifactRoleVerification
	}
	root, held, list, err := core.SpecFormAnswerFor(ctx, q, artifact.ID, document.Root, document.Findings, document.List)
	if err != nil {
		return specFormRead{}, err
	}
	findings := held[:min(len(held), core.SpecFormFindingsHeld)]
	refuses := document.InScope() && len(held) > 0
	return specFormRead{
		ArtifactID:      artifact.ID,
		Name:            artifact.Name,
		Version:         version,
		InScope:         document.InScope(),
		Scope:           document.Scope,
		Plays:           plays,
		Root:            root,
		Texts:           document.Texts,
		Findings:        findings,
		FindingsTotal:   len(held),
		FindingLines:    specform.Listing(artifact.Name, version, refuses, core.PlainFindings(findings), len(held)),
		SpecFormList:    list,
		RefusesApproval: refuses,
	}, nil
}
