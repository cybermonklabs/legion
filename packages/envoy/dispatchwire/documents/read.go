package documents

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
)

// Version is an immutable artifact version.
type Version[Actor any] struct {
	Number    int       `json:"number"`
	Named     bool      `json:"named"`
	Summary   *string   `json:"summary"`
	Authors   []Actor   `json:"authors"`
	CreatedAt time.Time `json:"created_at"`
	Size      *int      `json:"size,omitempty"`
	MIME      *string   `json:"mime,omitempty"`
	SHA256    *string   `json:"sha256,omitempty"`
	Token     *string   `json:"token,omitempty"`
}

// ArtifactBlock locates a typed block within document Markdown.
type ArtifactBlock[References, Attribute, Table any] struct {
	ID            string      `json:"id"`
	BlockID       string      `json:"block_id,omitempty"`
	Type          string      `json:"type"`
	From          int         `json:"from"`
	To            int         `json:"to"`
	Token         string      `json:"token"`
	References    References  `json:"references"`
	Attributes    []Attribute `json:"attributes,omitempty"`
	Table         *Table      `json:"table,omitempty"`
	Embedding     string      `json:"embedding,omitempty"`
	DescendantIDs []string    `json:"-"`
}

// ArtifactApproval is a document version’s review state.
type ArtifactApproval[Actor, ApprovalDocument any] struct {
	State               string             `json:"state"`
	LatestVersion       int                `json:"latest_version"`
	Version             *int               `json:"version,omitempty"`
	By                  *Actor             `json:"by,omitempty"`
	At                  *string            `json:"at,omitempty"`
	Seq                 *int64             `json:"seq,omitempty"`
	Reason              *string            `json:"reason,omitempty"`
	AskID               *string            `json:"ask_id,omitempty"`
	ContentSHA256       *string            `json:"content_sha256,omitempty"`
	ContentSHA256Source *string            `json:"content_sha256_source,omitempty"`
	RequestedBy         *Actor             `json:"requested_by,omitempty"`
	WaitingOn           string             `json:"waiting_on,omitempty"`
	Kind                string             `json:"kind,omitempty"`
	CarriesVersion      *int               `json:"carries_version"`
	Documents           []ApprovalDocument `json:"documents,omitempty"`
	DocumentsUnknown    bool               `json:"-"`
}

// TextAsk holds the recorded state of one ask block.
type TextAsk struct {
	BlockID            string    `json:"block_id"`
	State              string    `json:"state,omitempty" closedset:"ask_state,v1"`
	AnsweredBy         string    `json:"answered_by,omitempty"`
	AnsweredAt         string    `json:"answered_at,omitempty"`
	Selected           *[]string `json:"selected,omitempty"`
	Answer             *string   `json:"answer,omitempty"`
	CopiedFrom         string    `json:"copied_from,omitempty"`
	CopiedFromDocument string    `json:"copied_from_document,omitempty"`
}

// ArtifactApprovalWithTree adds a rendering of the review reason.
type ArtifactApprovalWithTree[Actor, ApprovalDocument, Tree any] struct {
	ArtifactApproval[Actor, ApprovalDocument]
	ReasonTree Tree `json:"reason_tree,omitempty"`
}

// TextAskWithTrees adds renderings of the recorded selected options and answer.
type TextAskWithTrees[Tree any] struct {
	TextAsk
	SelectedTrees []Tree `json:"selected_trees,omitempty"`
	AnswerTree    Tree   `json:"answer_tree,omitempty"`
}

// ArtifactV2 is the v2 row of a document or file.
type ArtifactV2[Actor, Approval, Tree, Ask, Block any] struct {
	ArtifactAddress
	RefKey            string     `json:"ref_key"`
	CreatedBy         Actor      `json:"created_by"`
	CreatedAt         time.Time  `json:"created_at"`
	Retired           bool       `json:"retired,omitempty"`
	DeletedBy         *Actor     `json:"deleted_by,omitempty"`
	LatestVersionAt   *time.Time `json:"latest_version_at"`
	LatestVersionSize *int       `json:"latest_version_size"`
	VersionCount      int        `json:"version_count"`
	Approval          *Approval  `json:"approval,omitempty"`
	Markdown          *string    `json:"markdown,omitempty"`
	MarkdownTree      Tree       `json:"markdown_tree,omitempty"`
	Token             *string    `json:"token,omitempty"`
	DeleteCount       *int64     `json:"delete_count,omitempty"`
	Version           *int       `json:"version,omitempty"`
	Unsettled         *bool      `json:"unsettled"`
	Asks              []Ask      `json:"asks,omitzero"`
	Blocks            *[]Block   `json:"blocks,omitempty"`
}

// ArtifactReadV2Query selects a document’s text, blocks or stored version.
type ArtifactReadV2Query struct {
	dispatchwire.AsOfQuery `dispatch:"private"`
	Version                *int     `query:"version" min:"1" max:"2147483647"`
	Include                []string `query:"include,comma" enum:"text,blocks,task_identities"`
}

// ArtifactReadV2 is the v2 answer for one artifact.
type ArtifactReadV2[Actor, Approval, Tree, Ask, Block, Version any] struct {
	ArtifactV2[Actor, Approval, Tree, Ask, Block]
	SelectedVersion *Version `json:"selected_version,omitempty"`
}

// ArtifactListV2Query filters the documents and files of one issue.
type ArtifactListV2Query struct {
	dispatchwire.AsOfQuery `dispatch:"private"`
	dispatchwire.PageQuery `dispatch:"private"`
	Slug                   string   `query:"slug"`
	IncludeDeleted         bool     `query:"include_deleted"`
	Include                []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

// ProjectArtifactsV2Query filters the documents and files of one project.
type ProjectArtifactsV2Query[Filter any] struct {
	dispatchwire.AsOfQuery `dispatch:"private"`
	dispatchwire.PageQuery `dispatch:"private"`
	Issue                  Filter   `query:"issue"`
	Slug                   string   `query:"slug"`
	Reference              *string  `query:"reference"`
	IncludeDeleted         bool     `query:"include_deleted"`
	Include                []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

// AgentArtifactsV2Query filters the files of one agent.
type AgentArtifactsV2Query[Sort any] struct {
	dispatchwire.PageQuery `dispatch:"private"`
	Slug                   string `query:"slug"`
	Sort                   Sort   `query:"sort" enum:"created_at" default:"created_at"`
}

// ArtifactReferencesV2Query selects a page of incoming or outgoing references.
type ArtifactReferencesV2Query struct {
	dispatchwire.PageQuery `dispatch:"private"`
	Direction              string `query:"direction" enum:"in,out" default:"in"`
}

// ArtifactCommentsV2Query selects a page of a document’s comments.
type ArtifactCommentsV2Query struct {
	dispatchwire.PageQuery `dispatch:"private"`
}

// ArtifactReferenceV2 identifies the other end of a document reference.
type ArtifactReferenceV2[Artifact, Tree any] struct {
	Kind        string    `json:"kind"`
	ID          string    `json:"id,omitempty"`
	IssueKey    *string   `json:"issue_key,omitempty"`
	Project     string    `json:"project,omitempty"`
	Excerpt     string    `json:"excerpt,omitempty"`
	ExcerptTree Tree      `json:"excerpt_tree,omitempty"`
	RefKey      string    `json:"ref_key,omitempty"`
	ToID        string    `json:"to_id,omitempty"`
	Artifact    *Artifact `json:"artifact,omitempty"`
}

// Values encodes the query for one artifact.
func (q ArtifactReadV2Query) Values() url.Values {
	values := make(url.Values)
	if q.AsOf != "" {
		values.Set("as_of", q.AsOf)
	}
	if q.Version != nil {
		values.Set("version", strconv.Itoa(*q.Version))
	}
	if len(q.Include) > 0 {
		values.Set("include", strings.Join(q.Include, ","))
	}
	return values
}

// Values encodes the query for an issue's documents.
func (q ArtifactListV2Query) Values() url.Values {
	return artifactListValues(q.Slug, q.AsOf, q.IncludeDeleted, q.Include, q.PageQuery)
}

// Values encodes the document selector, cut and page for a project's documents.
func (q ProjectArtifactsV2Query[Filter]) Values() url.Values {
	values := artifactListValues(q.Slug, q.AsOf, q.IncludeDeleted, q.Include, q.PageQuery)
	if q.Reference != nil {
		values.Set("reference", *q.Reference)
	}
	return values
}

// Values encodes the slug and page for an agent's files.
func (q AgentArtifactsV2Query[Sort]) Values() url.Values {
	return artifactListValues(q.Slug, "", false, nil, q.PageQuery)
}

func artifactListValues(slug, asOf string, includeDeleted bool, include []string, page dispatchwire.PageQuery) url.Values {
	values := pageValues(page)
	if slug != "" {
		values.Set("slug", slug)
	}
	if asOf != "" {
		values.Set("as_of", asOf)
	}
	if includeDeleted {
		values.Set("include_deleted", "true")
	}
	if len(include) > 0 {
		values.Set("include", strings.Join(include, ","))
	}
	return values
}

// Values encodes one page of references in a direction.
func (q ArtifactReferencesV2Query) Values() url.Values {
	values := pageValues(q.PageQuery)
	if q.Direction != "" {
		values.Set("direction", q.Direction)
	}
	return values
}

// Values encodes one page of document comments.
func (q ArtifactCommentsV2Query) Values() url.Values { return pageValues(q.PageQuery) }

func pageValues(page dispatchwire.PageQuery) url.Values {
	values := url.Values{"limit": {strconv.Itoa(page.Limit)}}
	if page.Offset > 0 {
		values.Set("offset", strconv.Itoa(page.Offset))
	}
	return values
}
