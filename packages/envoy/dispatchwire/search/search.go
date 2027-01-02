// Package search holds the request and response shapes of Dispatch search.
package search

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
)

// SearchOwner identifies the issue or standalone project document that owns a search result.
// An issue owner carries Key, Title and Status; a document owner carries Project, Slug,
// ArtifactID and Name.
type SearchOwner struct {
	Kind       string `json:"kind" enum:"issue,document"`
	Key        string `json:"key,omitempty"`
	Title      string `json:"title,omitempty"`
	Status     string `json:"status,omitempty" closedset:"issue_status"`
	Project    string `json:"project,omitempty"`
	Slug       string `json:"slug,omitempty"`
	ArtifactID string `json:"artifact_id,omitempty"`
	Name       string `json:"name,omitempty"`
}

// SearchArtifact identifies an artifact attached to a global search result.
type SearchArtifact struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// SearchIssue is the legacy issue-owner shape of a search hit.
type SearchIssue struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status" closedset:"issue_status"`
}

// SearchQueryReading is how GET /api/v1/search and GET /api/v2/search-results read the words they
// were given: Operators names the operator forms the query was read as using
// (contracts.SearchOperatorPhrase, SearchOperatorOr, SearchOperatorExclude), empty for a query that
// wrote none. A caller showing a person what was done with their words reads it rather than
// parsing them again. Mirrors contracts' SearchQueryReading.
//
// Broadened is whether the answer came from the query's words read with no condition: a search of
// the present whose query writes an operator (a phrase, an OR, an exclusion), and whose conditions
// no item the search keeps meets, drops those conditions and reads the query's words as plain
// words, ranked as a query of those words ranks them, where any item holds one (api.readBM25). Its
// keyword hits each hold one of the words, and its meaning hits are held to no word. It is false
// for every other answer: one whose words no item holds either, and a search at a past time's,
// which runs no such read.
//
// WordsLeftOut is how many of the search's different words its keyword half did not rank by, and is
// absent where it ranked by all of them: that half ranks by at most searchkit.SearchRankedWordsMax.
// The keyword matches in the answer's total are then those of the words it used alone. A phrase or a -word still
// holds whole, and the meaning half reads every word.
type SearchQueryReading struct {
	Operators    []string `json:"operators"`
	Broadened    bool     `json:"broadened"`
	WordsLeftOut int      `json:"words_left_out,omitempty"`
}

// SearchFilters is what one search narrowed every leg of itself by: the project, the issue
// status a row belongs to, who wrote the item it names, and the time the item was last written
// (RFC 3339). Each is absent when the request named it not at all. Mirrors contracts'
// SearchFilters.
type SearchFilters struct {
	Project      string `json:"project,omitempty"`
	Status       string `json:"status,omitempty"`
	Author       string `json:"author,omitempty"`
	UpdatedSince string `json:"updated_since,omitempty"`
}

// DuplicateCandidate is a potential duplicate issue.
type DuplicateCandidate struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Status      string `json:"status" closedset:"issue_status"`
	Snippet     string `json:"snippet"`
	SharedTerms int    `json:"shared_terms"`
	Href        string `json:"href"`
}

// RelatedAsk records the state of a matching ask.
type RelatedAsk struct {
	State string `json:"state" closedset:"ask_state,v1"`
}

// SearchResult is one ranked hit, with optional detail for its kind.
type SearchResult[Actor, Ask, Tree, Scope any] struct {
	Kind                    string          `json:"kind"`
	Owner                   SearchOwner     `json:"owner"`
	Issue                   *SearchIssue    `json:"issue,omitempty"`
	Artifact                *SearchArtifact `json:"artifact,omitempty"`
	ID                      string          `json:"id"`
	BlockID                 *string         `json:"block_id,omitempty"`
	Snippet                 string          `json:"snippet"`
	SnippetTree             Tree            `json:"snippet_tree,omitempty"`
	SnippetTreeTaskComments []int           `json:"snippet_tree_task_comments,omitempty"`
	Rank                    float64         `json:"rank"`
	Href                    string          `json:"href"`
	EditedAt                *time.Time      `json:"edited_at,omitempty"`
	DeletedAt               *time.Time      `json:"deleted_at,omitempty"`
	DeletedBy               *Actor          `json:"deleted_by,omitempty"`
	Ask                     *Ask            `json:"ask,omitempty"`
	Author                  *Actor          `json:"author,omitempty"`
	QuestionDocument        Scope           `json:"question_document,omitzero"`
}

// SearchResponse is a version 1 search page.
type SearchResponse[Hit any] struct {
	Results        []Hit              `json:"results"`
	Total          int                `json:"total"`
	Reachable      int                `json:"reachable"`
	TotalCapped    bool               `json:"total_capped,omitempty"`
	Limit          int                `json:"limit"`
	Offset         int                `json:"offset"`
	TookMS         int64              `json:"took_ms"`
	Degraded       string             `json:"degraded,omitempty"`
	RerankFallback string             `json:"rerank_fallback,omitempty" enum:"timed_out,failed"`
	Query          SearchQueryReading `json:"query"`
	Filters        SearchFilters      `json:"filters"`
	SearchID       string             `json:"search_id,omitempty"`
}

// WriteSuggestion is one related match of a draft.
type WriteSuggestion[Tree any] struct {
	Kind        string          `json:"kind"`
	Owner       SearchOwner     `json:"owner"`
	Artifact    *SearchArtifact `json:"artifact,omitempty"`
	ID          string          `json:"id"`
	Snippet     string          `json:"snippet"`
	SnippetTree Tree            `json:"snippet_tree,omitempty"`
	Href        string          `json:"href"`
	Ask         *RelatedAsk     `json:"ask,omitempty"`
}

// Suggestions reports the result of checking a draft.
type Suggestions[Hit any] struct {
	Outcome         string               `json:"outcome"`
	Search          string               `json:"search,omitempty"`
	SearchNote      string               `json:"search_note,omitempty"`
	SearchQuery     string               `json:"search_query,omitempty"`
	Related         []Hit                `json:"related"`
	OtherProjects   []Hit                `json:"other_projects,omitempty"`
	Missing         string               `json:"missing,omitempty"`
	TitleMatches    []DuplicateCandidate `json:"title_matches,omitempty"`
	LikelyDuplicate *DuplicateCandidate  `json:"likely_duplicate,omitempty"`
	NearCopyCheck   string               `json:"near_copy_check,omitempty"`
}

// SearchResultsV2Query selects one page of current search results.
type SearchResultsV2Query struct {
	Limit         int        `query:"limit"`
	Offset        int        `query:"offset"`
	Q             string     `query:"q"`
	Project       []string   `query:"project"`
	NumberProject string     `query:"number_project"`
	Status        *string    `query:"status"`
	Author        *string    `query:"author"`
	From          *time.Time `query:"from"`
	To            *time.Time `query:"to"`
	KeywordsOnly  bool       `query:"keywords_only"`
	Kind          []string   `query:"kind" enum:"issue,document,comment,ask,message"`
}

// SearchFiltersV2 reports the current filters the search used.
type SearchFiltersV2 struct {
	Project []string `json:"project"`
	Status  string   `json:"status,omitempty" closedset:"issue_status"`
	Author  string   `json:"author,omitempty"`
	From    string   `json:"from,omitempty"`
	To      string   `json:"to,omitempty"`
}

// SearchResultsV2 is a version 2 search page.
type SearchResultsV2[Hit any] struct {
	dispatchwire.Page[Hit] `dispatch:"private"`
	Reachable              int                `json:"reachable"`
	TotalCapped            bool               `json:"total_capped,omitempty"`
	TookMS                 int64              `json:"took_ms"`
	Degraded               string             `json:"degraded,omitempty"`
	RerankFallback         string             `json:"rerank_fallback,omitempty" enum:"timed_out,failed"`
	Query                  SearchQueryReading `json:"query"`
	Filters                SearchFiltersV2    `json:"filters"`
	SearchID               string             `json:"search_id,omitempty"`
}

// SearchQuery is the query supported by the earlier search endpoint.
type SearchQuery struct {
	Q       string `query:"q"`
	Project string `query:"project"`
	Limit   int    `query:"limit"`
	Offset  int    `query:"offset"`
}

// HistoricalSearchQuery selects one page of results, optionally at a past time.
type HistoricalSearchQuery struct {
	Q             string   `query:"q"`
	Project       string   `query:"project"`
	NumberProject string   `query:"number_project"`
	Status        string   `query:"status"`
	Author        string   `query:"author"`
	UpdatedSince  string   `query:"updated_since"`
	KeywordsOnly  bool     `query:"keywords_only"`
	Limit         int      `query:"limit"`
	Offset        int      `query:"offset"`
	Kind          []string `query:"kind" enum:"issue,document,comment,ask,message"`
	AsOf          string   `query:"as_of"`
}

// RelatedQuery selects optional related result groups.
type RelatedQuery struct {
	Include []string `query:"include,comma" enum:"other_projects"`
}

// RelatedRequest is the draft and exclusions for a related-item check.
type RelatedRequest struct {
	Title         string   `json:"title,omitempty"`
	Text          string   `json:"text,omitempty"`
	ExcludeIssue  string   `json:"exclude_issue,omitempty"`
	ExcludeIssues []string `json:"exclude_issues,omitempty"`
	KeywordsOnly  bool     `json:"keywords_only,omitempty"`
}

// CheckText joins a draft title and body for matching.
func (request RelatedRequest) CheckText() string {
	title, text := strings.TrimSpace(request.Title), strings.TrimSpace(request.Text)
	if title == "" || text == "" {
		return title + text
	}
	return title + "\n" + text
}

// Values returns the current search query as URL parameters.
func (q SearchResultsV2Query) Values() url.Values {
	v := searchValues(q.Q, q.Project, q.Kind, q.Limit, q.Offset)
	if q.NumberProject != "" {
		v.Set("number_project", q.NumberProject)
	}
	if q.Status != nil {
		v.Set("status", *q.Status)
	}
	if q.Author != nil {
		v.Set("author", *q.Author)
	}
	if q.From != nil {
		v.Set("from", q.From.Format(time.RFC3339Nano))
	}
	if q.To != nil {
		v.Set("to", q.To.Format(time.RFC3339Nano))
	}
	if q.KeywordsOnly {
		v.Set("keywords_only", "true")
	}
	return v
}

// Values returns the historical search query as URL parameters.
func (q HistoricalSearchQuery) Values() url.Values {
	var project []string
	if q.Project != "" {
		project = []string{q.Project}
	}
	v := searchValues(q.Q, project, q.Kind, q.Limit, q.Offset)
	if q.AsOf != "" {
		v.Set("as_of", q.AsOf)
	}
	if q.NumberProject != "" {
		v.Set("number_project", q.NumberProject)
	}
	if q.Status != "" {
		v.Set("status", q.Status)
	}
	if q.Author != "" {
		v.Set("author", q.Author)
	}
	if q.UpdatedSince != "" {
		v.Set("updated_since", q.UpdatedSince)
	}
	if q.KeywordsOnly {
		v.Set("keywords_only", "true")
	}
	return v
}

func searchValues(query string, projects, kinds []string, limit, offset int) url.Values {
	v := url.Values{"q": {query}, "limit": {strconv.Itoa(limit)}}
	if len(projects) > 0 {
		v["project"] = projects
	}
	if len(kinds) > 0 {
		v["kind"] = kinds
	}
	if offset != 0 {
		v.Set("offset", strconv.Itoa(offset))
	}
	return v
}

// Values returns the related-item query as URL parameters.
func (q RelatedQuery) Values() url.Values {
	if len(q.Include) == 0 {
		return nil
	}
	return url.Values{"include": {strings.Join(q.Include, ",")}}
}
