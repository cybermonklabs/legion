package issues

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"

	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
)

type IssueTreeQuery struct {
	Branch         string   `query:"branch"`
	Kind           string   `query:"kind" enum:"issue"`
	Cursor         string   `query:"cursor"`
	CommentsBefore string   `query:"comments_before"`
	View           string   `query:"view" enum:"plan,conversation"`
	Include        []string `query:"include,comma" enum:"criteria"`
}

const treeIncludeCriteria = "criteria"

type TreeQuery struct {
	Branch, Kind, View, Reader string               `json:"-" dispatch:"private"`
	Criteria                   bool                 `json:"-" dispatch:"private"`
	Before                     *treeCommentPosition `json:"-" dispatch:"private"`
	Cursor                     *TreeCursor          `json:"-" dispatch:"private"`
}

type TreeCursor struct {
	Issue, Branch, Kind, Reader, Source, Before string
	BranchDigest                                string                     `json:",omitempty"`
	SourceArtifact                              string                     `json:",omitempty"`
	Window                                      *issuetree.CommentWindow   `json:",omitempty"`
	View, Snapshot                              string                     `json:",omitempty"`
	Criteria                                    bool                       `json:",omitempty"`
	Offset                                      int                        `json:",omitempty"`
	Placement                                   int64                      `json:",omitempty"`
	Node                                        *displaymodel.IssueTreeEnd `json:",omitempty"`
}

func (c TreeCursor) Encode(compactSource func(string) (string, bool)) *string {
	raw, _ := json.Marshal(c)
	if base64.RawURLEncoding.EncodedLen(len(raw)) > 4096 && c.Source != "" && compactSource != nil {
		if id, ok := compactSource(c.Source); ok {
			c.SourceArtifact, c.Source = id, ""
			raw, _ = json.Marshal(c)
		}
	}
	if base64.RawURLEncoding.EncodedLen(len(raw)) > 4096 && c.Branch != "" {
		c.BranchDigest, c.Branch = treeBranchDigest(c.Branch), ""
		raw, _ = json.Marshal(c)
	}
	text := base64.RawURLEncoding.EncodeToString(raw)
	return &text
}

func treeBranchDigest(branch string) string {
	digest := sha256.Sum256([]byte(branch))
	return hex.EncodeToString(digest[:])
}

func (c TreeCursor) MatchesBranch(branch string) bool {
	if c.BranchDigest != "" {
		return c.Branch == "" && c.BranchDigest == treeBranchDigest(branch)
	}
	return c.Branch == branch
}

func ParseIssueTreeQuery(query IssueTreeQuery, who model.Actor, projectScope string) (TreeQuery, error) {
	asked := TreeQuery{Branch: query.Branch, Kind: query.Kind, View: query.View}
	credential, _ := graphstore.ActingCredentialBytes(who)
	identity, err := json.Marshal(credential)
	if err != nil {
		return TreeQuery{}, err
	}
	digest := sha256.Sum256(append(append(identity, 0), projectScope...))
	asked.Reader = hex.EncodeToString(digest[:16])
	if asked.View != "" && (asked.Branch != "" || asked.Kind != "" || query.CommentsBefore != "") {
		return TreeQuery{}, core.Errorf(apicode.InvalidQuery, "view=%s does not go beside branch, kind or comments_before", asked.View)
	}
	asked.Criteria = slices.Contains(query.Include, treeIncludeCriteria)
	if asked.Criteria && asked.View != requestkit.ConversationView {
		return TreeQuery{}, core.Errorf(apicode.InvalidQuery, "include=%s goes only with view=%s", treeIncludeCriteria, requestkit.ConversationView)
	}
	if before := query.CommentsBefore; before != "" {
		if asked.Branch != "" || asked.Kind != "" {
			return TreeQuery{}, core.Errorf(apicode.InvalidQuery, "comments_before does not go beside branch or kind")
		}
		at, id, _ := strings.Cut(before, ",")
		stamp, timeErr := time.Parse(threadpage.ActivityTime, at)
		parsed, idErr := uuid.Parse(id)
		if timeErr != nil || idErr != nil || stamp.UTC().Format(threadpage.ActivityTime)+","+parsed.String() != before {
			return TreeQuery{}, core.Errorf(apicode.InvalidQuery, "comments_before must be <made_at>,<id>")
		}
		asked.Before = &treeCommentPosition{MadeAt: stamp, Id: parsed.String()}
	}
	if text := query.Cursor; text != "" {
		if len(text) > 4096 {
			return TreeQuery{}, core.Errorf(apicode.InvalidQuery, "invalid cursor")
		}
		data, err := base64.RawURLEncoding.DecodeString(text)
		var cursor TreeCursor
		if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.Reader != asked.Reader || cursor.Kind != asked.Kind || cursor.View != asked.View ||
			cursor.Criteria && !asked.Criteria || cursor.Before != query.CommentsBefore {
			return TreeQuery{}, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
		}
		if cursor.SourceArtifact != "" && (cursor.Source != "" || uuid.Validate(cursor.SourceArtifact) != nil) {
			return TreeQuery{}, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
		}
		asked.Cursor = &cursor
	}
	return asked, nil
}

func ValidCommentWindow(window *issuetree.CommentWindow, before *treeCommentPosition) bool {
	if window == nil {
		return false
	}
	first, last := window.Oldest, window.Newest
	if first == nil || last == nil {
		return first == nil && last == nil && !window.HasOlder
	}
	for _, pos := range []*issuetree.CommentPosition{first, last} {
		id, err := uuid.Parse(pos.ID)
		if pos.MadeAt.IsZero() || err != nil || id.String() != pos.ID {
			return false
		}
	}
	if first.MadeAt.After(last.MadeAt) || first.MadeAt.Equal(last.MadeAt) && first.ID > last.ID {
		return false
	}
	return before == nil || last.MadeAt.Before(before.MadeAt) || last.MadeAt.Equal(before.MadeAt) && last.ID < before.Id
}

type treeCommentPosition struct {
	MadeAt time.Time `json:"-" dispatch:"private"`
	Id     string    `json:"-" dispatch:"private"`
}
