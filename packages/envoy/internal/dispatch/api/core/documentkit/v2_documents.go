package documentkit

import (
	"context"

	"net/http"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	BlockMissingRefusal   = apicode.Refusal{Condition: apicode.BlockMissing, Code: apicode.BlockNotFound}
	VersionMissingRefusal = apicode.Refusal{Condition: apicode.VersionMissing, Code: apicode.VersionNotFound}
	IssueMissingRefusal   = apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}
)

var (
	DocumentPreconditionRefusal = apicode.Refusal{Condition: apicode.RevisionMoved, Code: apicode.PreconditionFailed}
	RevisionMissingRefusal      = apicode.Refusal{Condition: apicode.RevisionMissing, Code: apicode.PreconditionRequired}
	SpecFormBrokenRefusal       = apicode.Refusal{Condition: apicode.SpecFormBroken, Code: apicode.SpecForm}
)

type ArtifactV2 struct {
	ID                string                                 `json:"id"`
	IssueKey          *string                                `json:"issue_key"`
	Project           string                                 `json:"project"`
	SessionID         *string                                `json:"session_id"`
	RefKey            string                                 `json:"ref_key"`
	Slug              string                                 `json:"slug"`
	Name              string                                 `json:"name"`
	Kind              string                                 `json:"kind"`
	Primary           bool                                   `json:"primary"`
	Role              string                                 `json:"role,omitempty"`
	CreatedBy         model.Actor                            `json:"created_by"`
	CreatedAt         time.Time                              `json:"created_at"`
	Retired           bool                                   `json:"retired,omitempty"`
	DeletedAt         *time.Time                             `json:"deleted_at,omitempty"`
	DeletedBy         *model.Actor                           `json:"deleted_by,omitempty"`
	LatestVersion     *int                                   `json:"latest_version"`
	LatestVersionAt   *time.Time                             `json:"latest_version_at"`
	LatestVersionSize *int                                   `json:"latest_version_size"`
	VersionCount      int                                    `json:"version_count"`
	Approval          *displaymodel.ArtifactApprovalWithTree `json:"approval,omitempty"`
	Markdown          *string                                `json:"markdown,omitempty"`
	MarkdownTree      displaymodel.DisplayTree               `json:"markdown_tree,omitempty"`
	Token             *string                                `json:"token,omitempty"`
	DeleteCount       *int64                                 `json:"delete_count,omitempty"`
	Version           *int                                   `json:"version,omitempty"`
	Unsettled         *bool                                  `json:"unsettled"`
	Asks              []displaymodel.TextAskWithTrees        `json:"asks,omitzero"`
	Blocks            *[]model.ArtifactBlock                 `json:"blocks,omitempty"`
}

// CarriesContents reports whether the row holds some of what its document says, and not only facts
// about the document.
func (row ArtifactV2) CarriesContents() bool { return row.Markdown != nil || row.Blocks != nil }

type ArtifactV2Include struct {
	Text, Blocks bool `json:"-" dispatch:"private"`
}

func NewArtifactV2(ctx context.Context, artifact model.Artifact, head ArtifactHead) ArtifactV2 {
	artifact = core.VisibleArtifactAttribution(ctx, artifact)
	row := ArtifactV2{
		ID: artifact.ID, IssueKey: artifact.IssueKey, Project: artifact.Project, SessionID: artifact.SessionID,
		RefKey: artifact.RefKey, Slug: artifact.Slug, Name: artifact.Name, Kind: artifact.Kind,
		Primary: artifact.Primary, Role: artifact.Role, CreatedBy: artifact.CreatedBy, CreatedAt: artifact.CreatedAt,
		Retired: artifact.Retired, DeletedAt: artifact.DeletedAt, DeletedBy: artifact.DeletedBy,
		LatestVersion: head.Number, LatestVersionAt: head.WrittenAt, LatestVersionSize: head.Size, VersionCount: head.Count,
	}
	row.Approval = ArtifactApprovalWithTree(artifact.Approval)
	return row
}

// ArtifactRowsV2 reads artifacts as /api/v2 shows them. A read at a past time names what it leaves
// out of a row by the row's JSON pointer in the answer, which at gives.
func (s *Server) ArtifactRowsV2(ctx context.Context, r *http.Request, artifacts []model.Artifact, heads map[string]ArtifactHead, include ArtifactV2Include, at func(index int) string) ([]ArtifactV2, error) {
	rows := make([]ArtifactV2, len(artifacts))
	var textRows []int
	var ids, places []string
	if include.Text {
		textRows = make([]int, 0, len(artifacts))
		ids = make([]string, 0, len(artifacts))
		places = make([]string, 0, len(artifacts))
	}
	for index := range artifacts {
		row := &rows[index]
		*row = NewArtifactV2(ctx, artifacts[index], heads[artifacts[index].ID])
		ApprovalAtTheCut(ctx, artifacts[index].Approval, at(index))
		if row.Kind != "doc" || row.DeletedAt != nil {
			continue
		}
		switch {
		case include.Text:
			textRows = append(textRows, index)
			ids = append(ids, row.ID)
			places = append(places, at(index))
		case include.Blocks:
			blocks, err := s.DocumentBlocks(ctx, row.ID, at(index)+"/blocks")
			if err != nil {
				return nil, core.UnreadDocument(row.ID, err)
			}
			row.Blocks = textBlocks(blocks)
		}
	}
	if len(textRows) > 0 {
		// kept for one release: stored-ask-state
		texts, err := s.documentTexts(ctx, ids, places, include.Blocks, !ReadsAsks(r))
		if err != nil {
			return nil, err
		}
		deletes, err := s.DocumentDeleteCounts(ctx, ids)
		if err != nil {
			return nil, err
		}
		for position, index := range textRows {
			row, text := &rows[index], &texts[position]
			row.Markdown, row.Token, row.Version, row.Unsettled, row.Blocks = &text.Markdown, &text.Token, text.Version, &text.Unsettled, text.Blocks
			row.Asks, row.DeleteCount = text.Asks, &deletes[position]
		}
	}
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	for index := range rows {
		if approval := rows[index].Approval; approval != nil {
			reader.TextOf(&approval.ReasonTree, approval.Reason)
		}
		if rows[index].Markdown != nil {
			reader.Text(&rows[index].MarkdownTree, *rows[index].Markdown)
		}
		ShapeTextAsks(reader, rows[index].Asks)
	}
	reader.Resolve()
	return rows, nil
}

func (s *Server) RequireArtifactV2(w http.ResponseWriter, r *http.Request, id string) bool {
	if _, err := LoadLiveArtifactRowByID(r.Context(), s.Deps.Store.Pool, id); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func V2DocumentIDs() *routing.IDRoute {
	return &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound}
}
