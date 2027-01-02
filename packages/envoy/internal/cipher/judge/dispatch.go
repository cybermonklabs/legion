package judge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
)

var ErrNoIssue = errors.New("dispatch holds no issue with this key")

var ErrNoAsk = errors.New("dispatch holds no ask with this id")

const maxDispatchAnswer = 1 << 20

const specSlug = "spec"

const documentKind = "doc"

type Dispatch struct {
	BaseURL string
	HTTP    *http.Client
	Commit  string
}

type Issue struct {
	Key, Title, Status string
	Spec               string
	HasSpec            bool
}

func (d Dispatch) Issue(ctx context.Context, key string) (Issue, error) {
	var row struct {
		Key    string `json:"key"`
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	if err := d.readIssue(ctx, d.at(IssuePath(key)), key, &row); err != nil {
		return Issue{}, err
	}
	issue := Issue{Key: row.Key, Title: row.Title, Status: row.Status}

	var documents struct {
		Items []struct {
			IssueKey string  `json:"issue_key"`
			Slug     string  `json:"slug"`
			Kind     string  `json:"kind"`
			Markdown *string `json:"markdown"`
		} `json:"items"`
	}
	if err := d.readIssue(ctx, d.at(SpecPath(key)), key, &documents); err != nil {
		return Issue{}, fmt.Errorf("read the spec: %w", err)
	}
	switch {
	case documents.Items == nil:
		return Issue{}, errors.New("dispatch's spec answer contains no list of documents")
	case len(documents.Items) == 0:
		return issue, nil
	case len(documents.Items) > 1:
		return Issue{}, fmt.Errorf("dispatch's spec answer contains %d documents, and an issue has one spec", len(documents.Items))
	}
	switch document := documents.Items[0]; {
	case document.IssueKey != key || document.Slug != specSlug:
		return Issue{}, errors.New("dispatch's spec answer contains a document of another issue or slug")
	case document.Kind != documentKind:
	case document.Markdown == nil:
		return Issue{}, errors.New("dispatch's spec answer contains no markdown")
	default:
		issue.Spec, issue.HasSpec = *document.Markdown, true
	}
	return issue, nil
}

func (d Dispatch) Assignee(ctx context.Context, key string) (string, error) {
	var row struct {
		Assignee string `json:"assignee"`
	}
	if err := d.readIssue(ctx, d.at(IssuePath(key)), key, &row); err != nil {
		return "", err
	}
	return row.Assignee, nil
}

// IssuePath is the path and query of the judge's read of an issue's own fields.
func IssuePath(key string) string {
	return "/api/v2/issues/" + url.PathEscape(key) + "?exclude=artifacts"
}

// SpecPath is the path and query of the judge's read of the text of an issue's spec.
func SpecPath(key string) string {
	return "/api/v2/artifacts?issue=" + url.QueryEscape(key) + "&slug=" + specSlug + "&include=text"
}

// AskPath is the path of the judge's read of an ask.
func AskPath(id string) string {
	return "/api/v2/asks/" + url.PathEscape(id)
}

func (d Dispatch) at(path string) string { return strings.TrimSuffix(d.BaseURL, "/") + path }

func (d Dispatch) readIssue(ctx context.Context, endpoint, key string, into any) error {
	switch status, code, err := d.get(ctx, endpoint, into); {
	case err != nil:
		return err
	case status == http.StatusNotFound && code == "ISSUE_NOT_FOUND":
		return fmt.Errorf("%w: %s", ErrNoIssue, key)
	case status != http.StatusOK:
		return fmt.Errorf("dispatch answered %d with the code %q for issue %s", status, code, key)
	}
	return nil
}

type Ask struct {
	ID, IssueKey, State string
	Question            string
	Options             []string
	AnsweredBy          string
	Selected            []string
	Text                string
}

func (d Dispatch) Ask(ctx context.Context, id string) (Ask, error) {
	var row struct {
		ID       string  `json:"id"`
		IssueKey *string `json:"issue_key"`
		State    string  `json:"state"`
		Question string  `json:"question"`
		Options  []struct {
			Label string `json:"label"`
		} `json:"options"`
		Answer *struct {
			User     string   `json:"user"`
			Selected []string `json:"selected"`
			Text     *string  `json:"text"`
		} `json:"answer"`
	}
	switch status, code, err := d.get(ctx, d.at(AskPath(id)), &row); {
	case err != nil:
		return Ask{}, err
	case status == http.StatusNotFound && code == "ASK_NOT_FOUND":
		return Ask{}, fmt.Errorf("%w: %s", ErrNoAsk, id)
	case status != http.StatusOK:
		return Ask{}, fmt.Errorf("dispatch answered %d with the code %q for ask %s", status, code, id)
	}
	ask := Ask{ID: row.ID, State: row.State, Question: row.Question}
	if row.IssueKey != nil {
		ask.IssueKey = *row.IssueKey
	}
	for _, option := range row.Options {
		ask.Options = append(ask.Options, option.Label)
	}
	if answer := row.Answer; answer != nil {
		ask.AnsweredBy, ask.Selected = answer.User, answer.Selected
		if answer.Text != nil {
			ask.Text = *answer.Text
		}
	}
	return ask, nil
}

func (d Dispatch) get(ctx context.Context, endpoint string, into any) (status int, code string, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, "", fmt.Errorf("the judge's Dispatch read could not be built: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	commit := d.Commit
	if commit == "" {
		commit = "(devel)"
	}
	request.Header.Set("User-Agent", "envoy-broker-judge/"+commit)
	if d.HTTP == nil {
		return 0, "", errors.New("the judge's Dispatch transport is not configured")
	}
	answer, err := d.HTTP.Do(request)
	if err != nil {
		return 0, "", fmt.Errorf("dispatch did not answer: %w", err)
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(answer.Body, maxDispatchAnswer))
		return answer.StatusCode, dispatchread.RefusalCode(body), nil
	}
	bounded := &io.LimitedReader{R: answer.Body, N: maxDispatchAnswer + 1}
	decoder := json.NewDecoder(bounded)
	if err := decoder.Decode(into); err != nil {
		return answer.StatusCode, "", fmt.Errorf("dispatch's answer could not be read: %w", err)
	}
	if err := decoder.Decode(new(struct{})); !errors.Is(err, io.EOF) || bounded.N == 0 {
		return answer.StatusCode, "", errors.New("dispatch's answer is too large or contains trailing data")
	}
	return answer.StatusCode, "", nil
}
