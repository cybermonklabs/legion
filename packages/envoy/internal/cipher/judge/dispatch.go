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

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

var ErrNoIssue = errors.New("dispatch holds no issue with this key")

var ErrNoAsk = errors.New("dispatch holds no ask with this id")

const maxDispatchAnswer = 1 << 20

type Dispatch struct {
	BaseURL string
	Account ciphertoken.Account
	HTTP    *http.Client
	Commit  string
}

type Issue struct {
	Key, Title, Status string
	Spec               string
	HasSpec            bool
}

func (d Dispatch) Issue(ctx context.Context, key string) (Issue, error) {
	token, err := d.Account.Read()
	if err != nil {
		return Issue{}, err
	}
	base := issueURL(d.BaseURL, key)
	var row struct {
		Key    string `json:"key"`
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	if err := d.readIssue(ctx, base, token, key, &row); err != nil {
		return Issue{}, err
	}
	issue := Issue{Key: row.Key, Title: row.Title, Status: row.Status}

	var doc struct {
		Markdown string `json:"markdown"`
	}
	switch status, err := d.get(ctx, base+"/artifacts/spec/text", token, &doc); {
	case err != nil:
		return Issue{}, err
	case status == http.StatusOK:
		issue.Spec, issue.HasSpec = doc.Markdown, true
	case status == http.StatusNotFound, status == http.StatusBadRequest:
	default:
		return Issue{}, fmt.Errorf("dispatch answered %d for the spec of issue %s", status, key)
	}
	return issue, nil
}

func (d Dispatch) Assignee(ctx context.Context, key string) (string, error) {
	token, err := d.Account.Read()
	if err != nil {
		return "", err
	}
	var row struct {
		Assignee string `json:"assignee"`
	}
	if err := d.readIssue(ctx, issueURL(d.BaseURL, key), token, key, &row); err != nil {
		return "", err
	}
	return row.Assignee, nil
}

func issueURL(baseURL, key string) string {
	return strings.TrimSuffix(baseURL, "/") + "/api/v1/issues/" + url.PathEscape(key)
}

func (d Dispatch) readIssue(ctx context.Context, endpoint, token, key string, into any) error {
	switch status, err := d.get(ctx, endpoint, token, into); {
	case err != nil:
		return err
	case status == http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNoIssue, key)
	case status != http.StatusOK:
		return fmt.Errorf("dispatch answered %d for issue %s", status, key)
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
	token, err := d.Account.Read()
	if err != nil {
		return Ask{}, err
	}
	endpoint := strings.TrimSuffix(d.BaseURL, "/") + "/api/v1/asks/" + url.PathEscape(id)
	var row struct {
		Ask struct {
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
		} `json:"ask"`
	}
	switch status, err := d.get(ctx, endpoint, token, &row); {
	case err != nil:
		return Ask{}, err
	case status == http.StatusNotFound:
		return Ask{}, fmt.Errorf("%w: %s", ErrNoAsk, id)
	case status != http.StatusOK:
		return Ask{}, fmt.Errorf("dispatch answered %d for ask %s", status, id)
	}
	ask := Ask{ID: row.Ask.ID, State: row.Ask.State, Question: row.Ask.Question}
	if row.Ask.IssueKey != nil {
		ask.IssueKey = *row.Ask.IssueKey
	}
	for _, option := range row.Ask.Options {
		ask.Options = append(ask.Options, option.Label)
	}
	if answer := row.Ask.Answer; answer != nil {
		ask.AnsweredBy, ask.Selected = answer.User, answer.Selected
		if answer.Text != nil {
			ask.Text = *answer.Text
		}
	}
	return ask, nil
}

func (d Dispatch) get(ctx context.Context, endpoint, token string, into any) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, fmt.Errorf("the judge's Dispatch read could not be built: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	commit := d.Commit
	if commit == "" {
		commit = "(devel)"
	}
	request.Header.Set("User-Agent", "envoy-broker-judge/"+commit)
	client := d.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	answer, err := client.Do(request)
	if err != nil {
		return 0, fmt.Errorf("dispatch did not answer: %w", err)
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(answer.Body, maxDispatchAnswer))
		return answer.StatusCode, nil
	}
	if err := json.NewDecoder(io.LimitReader(answer.Body, maxDispatchAnswer)).Decode(into); err != nil {
		return answer.StatusCode, fmt.Errorf("dispatch's answer could not be read: %w", err)
	}
	return answer.StatusCode, nil
}
