package documents

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ArtifactDryRunV2 is what an upload would store: Markdown is that of a document, and MIME the type
// of a file or an image.
type ArtifactDryRunV2 struct {
	Kind     string  `json:"kind" enum:"doc,file,image"`
	MIME     string  `json:"mime,omitempty"`
	Markdown *string `json:"markdown,omitempty"`
}

func (s *Server) dryRunIssueUpload(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	s.answerDryRun(w, r, &core.ArtifactTarget{IssueKey: &key})
}

func (s *Server) dryRunProjectUpload(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerDryRun(w, r, &core.ArtifactTarget{Project: key})
}

func (s *Server) dryRunAgentUpload(w http.ResponseWriter, r *http.Request) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerDryRun(w, r, &core.ArtifactTarget{Session: session})
}

func (s *Server) dryRunOwnerlessUpload(w http.ResponseWriter, r *http.Request) {
	s.answerDryRun(w, r, nil)
}

type heldDocumentRefusal struct {
	error
	name, document string
}

func (s *Server) answerDryRun(w http.ResponseWriter, r *http.Request, owner *core.ArtifactTarget) {
	stored, ofText, err := s.uploadDryRun(r, owner)
	var held heldDocumentRefusal
	if errors.As(err, &held) {
		s.WriteUploadDocumentError(w, r, s.Deps.Store.Pool, held.error, held.name, held.document)
		return
	}
	if err != nil {
		if ofText {
			w.Header().Set(contracts.TextRefusalHeader, documentkit.TextRefusalMark)
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, stored)
}

func (s *Server) uploadDryRun(r *http.Request, owner *core.ArtifactTarget) (stored ArtifactDryRunV2, ofText bool, err error) {
	input, err := uploadInputV2(r)
	if err != nil {
		return stored, false, err
	}
	if !input.File {
		if refusal := core.UnstorableText("content", string(input.Content)); refusal != nil {
			return stored, true, refusal
		}
		if refusal := core.UnstorableJSON("", core.V2BodyBytes(r)); refusal != nil {
			return stored, false, refusal
		}
	}
	var kind, storedType string
	var newDocument bool
	if owner == nil {
		newDocument = core.V2Query[ownerlessDryRunQuery](r).NewDocument
		kind, storedType, err = kindStored(input, core.ArtifactTarget{})
	} else {
		kind, storedType, newDocument, err = s.ownedDryRun(r, *owner, input)
	}
	if err != nil {
		return stored, false, err
	}
	if kind != "doc" {
		if refusal := core.UnstorableText("file Content-Type", input.ContentType); refusal != nil {
			return stored, false, refusal
		}
		return ArtifactDryRunV2{Kind: kind, MIME: storedType}, false, nil
	}
	markdown, err := documentkit.MarkdownRoundTrip(input.Content, input.File, newDocument)
	if err != nil {
		return stored, true, err
	}
	return ArtifactDryRunV2{Kind: kind, Markdown: &markdown}, false, nil
}

func (s *Server) ownedDryRun(r *http.Request, owner core.ArtifactTarget, input documentkit.ArtifactUploadInput) (kind, storedType string, newDocument bool, err error) {
	if err := unnamedUploadRefusal(input); err != nil {
		return "", "", false, err
	}
	if kind, storedType, err = kindStored(input, owner); err != nil {
		return "", "", false, err
	}
	if input.Precondition != nil {
		if err := docs.ValidateUploadPrecondition(*input.Precondition); err != nil {
			return "", "", false, err
		}
	}
	destination, err := documentkit.Of(s.Server).UploadDestinationOf(r.Context(), s.Deps.Store.Pool, owner, input.Name, kind)
	if err != nil {
		return "", "", false, err
	}
	if input.Blank {
		if err := documentkit.BlankUploadRefusal(destination, input.Name, kind); err != nil {
			return "", "", false, err
		}
	}
	if err := documentkit.FirstUploadTokenRefusal(destination, input.Name, input.Precondition); err != nil {
		return "", "", false, err
	}
	if kind == "doc" {
		err = s.documentUploadRefusal(r, destination, input, destination.Uploaded(owner, kind))
	} else {
		err = DestinationFileRefusal(r.Context(), s.Deps.Store.Pool, destination, kind, input)
	}
	return kind, storedType, destination.Created || destination.Converted, err
}

func (s *Server) documentUploadRefusal(r *http.Request, destination documentkit.UploadDestination, input documentkit.ArtifactUploadInput, uploaded model.Artifact) error {
	ctx, pool := r.Context(), s.Deps.Store.Pool
	managed, err := documentkit.ManagedPlanDocument(ctx, pool, uploaded)
	if err != nil {
		return err
	}
	if managed {
		writer, err := s.RequestWriter(r, input.Supplied)
		if err != nil {
			return err
		}
		if _, err := documentkit.PlanDocumentWriteRefusal(ctx, pool, writer, uploaded); err != nil {
			return err
		}
	}
	if destination.Created || destination.Converted {
		return nil
	}
	document := destination.Artifact.ID
	if err := s.Deps.Docs.UploadRefusal(ctx, document, DocumentPrecondition(input.Precondition, input.DeleteCount)); err != nil {
		return heldDocumentRefusal{err, input.Name, document}
	}
	return nil
}
