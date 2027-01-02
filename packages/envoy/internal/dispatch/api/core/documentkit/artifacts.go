package documentkit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//carry:part document_names.go

//carry:part upload_input.go

//carry:part upload_destination.go

func (s *Server) WithDocumentWriter(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	ctx, err := s.DocumentWriterIn(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return r, false
	}
	return r.WithContext(ctx), true
}

// DocumentWriterIn is ctx whose writes to a document judge what they point at as the caller that ctx
// carries sees it.
func (s *Server) DocumentWriterIn(ctx context.Context) (context.Context, error) {
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return ctx, core.ErrNoAdmittedCaller
	}
	return s.WithWriterOfDocuments(ctx, caller), nil
}

// WithWriterOfDocuments is ctx for a write of a document's text by caller, as whom the text's block
// pointers are read.
func (s *Server) WithWriterOfDocuments(ctx context.Context, caller model.Actor) context.Context {
	return docs.WithPointerCaller(ctx, caller, func(ctx context.Context) (model.Actor, error) { return s.GraphReader(ctx, caller) })
}

//carry:part upload_destination.go

//carry:part document_text.go

func (s *Server) CommitArtifactVersionEvent(
	ledger *docs.Ledger,
	eventOwner core.Owner,
	actor model.Actor,
	artifactID, name string,
	written docs.VersionResult,
	diff *string,
) (*model.Event, error) {
	event, err := s.QueueStampedEvent(ledger, model.ArtifactVersion.New(
		eventOwner.Event(actor), actor.After(written.Version.Authors...),
		docs.ArtifactVersionEventPayload(artifactID, name, written.Version, diff, written.Changes),
	), "artifact", artifactID)
	if err != nil {
		return nil, err
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, written.Blocks, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return nil, err
	}
	return event, nil
}

type EditArtifactInput struct {
	Ops          []model.EditOp          `json:"ops"`
	Summary      string                  `json:"summary"`
	Precondition *model.EditPrecondition `json:"precondition"`
	Actor        *model.Actor            `json:"actor"`
	DeleteCount  *int64                  `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the batch was made at; absent is 0. A batch is refused 409 DOCUMENT_DELETED_SINCE_READ when made at a count below the document's, and 400 DELETE_COUNT_NOT_READ when it names a count above it, which no read printed. From a page of an earlier build, either is refused 409 EARLIER_PAGE_REFUSED. No refusal stores anything."`
}

type jsonMember struct {
	Null bool `json:"-" dispatch:"private"`
}

func (m *jsonMember) UnmarshalJSON(data []byte) error {
	m.Null = string(data) == "null"
	return nil
}

func replaceTakes(member string) bool {
	switch member {
	case "op", "find", "with", "occurrence":
		return true
	}
	return false
}

func ReplaceFieldsRefusal(ops []model.EditOp, body []byte) error {
	if !slices.ContainsFunc(ops, func(op model.EditOp) bool { return op.Op == "replace" }) {
		return nil
	}
	var named struct {
		Ops []map[string]jsonMember `json:"ops"`
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&named); err != nil {
		return fmt.Errorf("read the edit's members: %w", err)
	}
	if len(named.Ops) != len(ops) {
		return fmt.Errorf("read the edit's members: the second read found %d operations, the first %d", len(named.Ops), len(ops))
	}
	for index, op := range ops {
		if op.Op != "replace" {
			continue
		}
		with, withNamed := named.Ops[index]["with"]
		omitted := !withNamed || with.Null
		var foreign []string
		for member := range named.Ops[index] {
			if !replaceTakes(member) {
				foreign = append(foreign, member)
			}
		}
		if !omitted && len(foreign) == 0 {
			continue
		}
		var problems []string
		if omitted {
			problems = append(problems, "names no with, which would delete the text find matches")
		}
		if len(foreign) > 0 {
			slices.Sort(foreign)
			problems = append(problems, fmt.Sprintf("carries %s, which replace does not take", strings.Join(foreign, " and ")))
		}
		refusal := core.Errorf(apicode.ReplaceFields,
			`operation %d: replace %s; a replace takes find, with and occurrence alone: write the new text in with, or with "" to delete the match on purpose`,
			index, strings.Join(problems, ", and "))
		if !withNamed && len(foreign) == 0 {
			refusal.Input = "ops.with"
		}
		return refusal
	}
	return nil
}

func (s *Server) NoteStoredHistory(ctx context.Context, onLine accesslog.Edit, artifactID string) {
	bytes, err := s.Deps.Docs.StoredHistoryBytes(ctx, s.Deps.Store.Pool, artifactID)
	if err != nil {
		if ctx.Err() == nil {
			s.Log().Warn("dispatch: read the size of an edited document's stored history for its request line", "artifact", artifactID, "error", docs.LoggedError(err))
		}
		return
	}
	onLine.ReadHistory(bytes)
}

//carry:part artifact_lists.go

//carry:part artifact_versions.go

//carry:part document_lookup.go

//carry:part artifact_versions.go

//carry:part document_names.go
