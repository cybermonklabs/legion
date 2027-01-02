package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/architecture/notes"
	"github.com/cybermonklabs/legion/dispatch/internal/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

type RefFile struct {
	Ref, Path string
}

type FileAtRef struct {
	Candidate  int
	Commit     string
	Content    string
	Repository Repository
}

type Repository struct {
	ID         int64
	Visibility string
}

type MissingFile struct {
	Commit, Path string
}

type NoFileError struct {
	Owner, Repo string
	Missing     []MissingFile
}

func (e *NoFileError) Error() string {
	return fmt.Sprintf("%s: no ref read names a commit holding its path as a file in %s/%s (%d read)",
		ErrRepositoryUnreadable, e.Owner, e.Repo, len(e.Missing))
}

// FailureKind is what sort of failure of a GitHub read the error is.
func (e *NoFileError) FailureKind() githubreads.Kind { return githubreads.NotFound }

func (e *NoFileError) Is(target error) bool { return target == ErrRepositoryUnreadable }

var ErrNotText = errors.New("GitHub answers no whole text of the file: it is binary, cut short or not its bytes")

const (
	fileAtRefsTextBytes      = 6*notes.MaxFileSize + 2
	fileAtRefsCandidateBytes = 1 << 10
	fileAtRefsEnvelopeBytes  = 4 << 10
)

func fileAtRefsResponseLimit(candidates []RefFile) int64 {
	limit := int64(fileAtRefsEnvelopeBytes)
	for _, candidate := range candidates {
		limit += fileAtRefsTextBytes + fileAtRefsCandidateBytes + 6*int64(len(candidate.Ref)+len(candidate.Path))
	}
	return limit
}

const fileAtRefsField = `c%[1]d: object(expression: $e%[1]d) { ... on Commit { oid file(path: $p%[1]d) { object { ... on Blob { byteSize isBinary isTruncated text } } } } }`

func fileAtRefsQuery(count int) string {
	var query strings.Builder
	query.WriteString("query GitHubSnippet($owner: String!, $name: String!")
	for index := range count {
		fmt.Fprintf(&query, ", $e%[1]d: String!, $p%[1]d: String!", index)
	}
	query.WriteString(") { repository(owner: $owner, name: $name) { databaseId visibility")
	for index := range count {
		query.WriteString(" ")
		fmt.Fprintf(&query, fileAtRefsField, index)
	}
	query.WriteString(" } }")
	return query.String()
}

type fileAtRefsVariables struct {
	owner, name string
	candidates  []RefFile
}

func (v fileAtRefsVariables) MarshalJSON() ([]byte, error) {
	variables := make(map[string]string, 2+2*len(v.candidates))
	variables["owner"] = v.owner
	variables["name"] = v.name
	for index, candidate := range v.candidates {
		variables["e"+strconv.Itoa(index)] = candidate.Ref
		variables["p"+strconv.Itoa(index)] = candidate.Path
	}
	return json.Marshal(variables)
}

type fileAtRefsCandidate struct {
	OID  string `json:"oid"`
	File *struct {
		Object *struct {
			ByteSize    *int64  `json:"byteSize"`
			IsBinary    bool    `json:"isBinary"`
			IsTruncated bool    `json:"isTruncated"`
			Text        *string `json:"text"`
		} `json:"object"`
	} `json:"file"`
}

func (c *Client) FileAtRefs(ctx context.Context, as Credential, owner, repo string, candidates []RefFile) (FileAtRef, error) {
	if c == nil {
		return FileAtRef{}, ErrNoAppKey
	}
	if len(candidates) == 0 {
		return FileAtRef{}, fmt.Errorf("%w: no ref and path to read in %s/%s", ErrNoBranch, owner, repo)
	}
	variables := fileAtRefsVariables{owner: owner, name: repo, candidates: candidates}
	body, status, _, _, err := c.graphQLAs(ctx, as, fileAtRefsQuery(len(candidates)), variables, fileAtRefsResponseLimit(candidates), GraphQLTargeted)
	if err != nil {
		return FileAtRef{}, err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound {
		return FileAtRef{}, ErrRepositoryUnreadable
	}
	if status != http.StatusOK {
		return FileAtRef{}, fmt.Errorf("POST /graphql for files of %s/%s: %s", owner, repo, StatusText(status, body))
	}
	var answer struct {
		Data struct {
			Repository map[string]json.RawMessage `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Path    []any  `json:"path"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return FileAtRef{}, fmt.Errorf("decode the files of %s/%s: %w", owner, repo, ShownErr(err))
	}
	absent := answer.Data.Repository == nil
	for _, entry := range answer.Errors {
		if entry.Type == "NOT_FOUND" && len(entry.Path) > 0 && entry.Path[0] == "repository" &&
			((absent && len(entry.Path) == 1) || (!absent && len(entry.Path) == 3 && entry.Path[2] == "file")) {
			continue
		}
		return FileAtRef{}, fmt.Errorf("POST /graphql for files of %s/%s: GitHub answered an error: %s", owner, repo, ShownBody(entry.Message))
	}
	if absent {
		return FileAtRef{}, fmt.Errorf("%w: %s/%s", ErrRepositoryUnreadable, owner, repo)
	}
	found := answer.Data.Repository
	var repository struct {
		ID         int64  `json:"databaseId"`
		Visibility string `json:"visibility"`
	}
	if raw := found["databaseId"]; raw != nil {
		if err := json.Unmarshal(raw, &repository.ID); err != nil {
			return FileAtRef{}, fmt.Errorf("decode repository id: %w", ShownErr(err))
		}
	}
	if repository.ID <= 0 {
		return FileAtRef{}, fmt.Errorf("%w of %s/%s", ErrNoRepositoryID, owner, repo)
	}
	if raw := found["visibility"]; raw != nil {
		if err := json.Unmarshal(raw, &repository.Visibility); err != nil {
			return FileAtRef{}, fmt.Errorf("decode repository visibility: %w", ShownErr(err))
		}
	}
	repoAnswer := Repository{ID: repository.ID, Visibility: repository.Visibility}
	var missing []MissingFile
	for index, candidate := range candidates {
		var named *fileAtRefsCandidate
		if raw := found["c"+strconv.Itoa(index)]; raw != nil {
			if err := json.Unmarshal(raw, &named); err != nil {
				return FileAtRef{}, fmt.Errorf("decode file candidate: %w", ShownErr(err))
			}
		}
		if named == nil || !commitid.Valid(named.OID) {
			continue
		}
		if named.File == nil || named.File.Object == nil || named.File.Object.ByteSize == nil {
			missing = append(missing, MissingFile{Commit: named.OID, Path: candidate.Path})
			continue
		}
		blob := named.File.Object
		at := FileAtRef{Candidate: index, Commit: named.OID, Repository: repoAnswer}
		if err := notes.CheckSize(ShownBody(candidate.Path), *blob.ByteSize); err != nil {
			return at, err
		}
		if blob.IsBinary || blob.IsTruncated || blob.Text == nil || int64(len(*blob.Text)) != *blob.ByteSize {
			return at, fmt.Errorf("%w: %s of %s/%s at %s", ErrNotText, ShownBody(candidate.Path), owner, repo, named.OID)
		}
		at.Content = *blob.Text
		return at, nil
	}
	if missing == nil {
		return FileAtRef{Repository: repoAnswer}, fmt.Errorf("%w: no ref of %d read names a commit of %s/%s", ErrNoBranch, len(candidates), owner, repo)
	}
	return FileAtRef{Repository: repoAnswer}, &NoFileError{Owner: owner, Repo: repo, Missing: missing}
}
