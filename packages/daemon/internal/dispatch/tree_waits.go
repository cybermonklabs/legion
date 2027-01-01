package dispatch

import (
	"encoding/json"
	"net/url"
)

// TreeIssue is what `legion tree-waits` reads of an issue through `dispatch api`.
type TreeIssue struct {
	Key          string          `json:"key"`
	Parent       json.RawMessage `json:"parent"`
	Status       string          `json:"status"`
	Title        string          `json:"title"`
	Needs        []string        `json:"needs"`
	BlockedBy    []string        `json:"blocked_by"`
	ResolvedRepo string          `json:"resolved_repo"`
	Links        []IssueLink     `json:"external_links"`
}

// NeededIssues is the issues that i needs, done ones included: its needs, or the blocked_by of an
// answer that holds no needs. It is nil where the answer holds neither.
func (i *TreeIssue) NeededIssues() []string { return neededIssues(i.Needs, i.BlockedBy) }

// TreeIssuePath is the address that answers the issue key as a TreeIssue.
func TreeIssuePath(key string) string {
	return "/api/v2/issues/" + url.PathEscape(key) + "?exclude=artifacts"
}

// TreeNote is what `legion tree-waits` reads of a comment through `dispatch api`.
type TreeNote struct {
	ID      string          `json:"id"`
	Issue   string          `json:"issue_key"`
	Body    string          `json:"body"`
	Deleted json.RawMessage `json:"deleted_at"`
}

// TreeNotePath is the address that answers the comment id as a TreeNote.
func TreeNotePath(id string) string { return "/api/v2/comments/" + url.PathEscape(id) }
