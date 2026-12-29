package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	changePageLimit    = 200
	changeIssuesMax    = 5000
	changePageReads    = 4
	changeClosestMax   = 100
	changeQueryUnits   = 500
	changeCommentsRead = 50
	changeTextUnits    = 24000
	changeAgentsRead   = 200
	changeAgentPages   = 25
	changeRecordsRead  = 100
)

var _ changeplan.Source = (*changeWork)(nil)

func (w *changeWork) read(ctx context.Context, path string, query url.Values, into any) (bool, error) {
	answer, err := w.answer(ctx, path, query)
	if err != nil {
		return false, err
	}
	return w.decode(ctx, path, answer, into)
}

func (w *changeWork) answer(ctx context.Context, path string, query url.Values) (agentwire.CallAnswer, error) {
	caller, refusal := w.a.authorizeCall(ctx, w.request(agentwire.KindRoute))
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	caller.actor = goingVisibilityActor(caller.actor)
	asked := path
	if len(query) != 0 {
		asked += "?" + query.Encode()
	}
	return w.a.serveRead(ctx, caller, asked), nil
}

// readListed reads a list that the route may refuse the person (403), such as the projects, the
// people or the agents a restricted member may not list; a refused list reads as empty.
func (w *changeWork) readListed(ctx context.Context, path string, query url.Values, into any) (bool, error) {
	answer, err := w.answer(ctx, path, query)
	if err != nil || answer.Status == http.StatusForbidden {
		return false, err
	}
	return w.decode(ctx, path, answer, into)
}

func (w *changeWork) decode(ctx context.Context, path string, answer agentwire.CallAnswer, into any) (bool, error) {
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case answer.Status == http.StatusNotFound || answer.Status == http.StatusGone:
		return false, nil
	case answer.Status != http.StatusOK || answer.Cut:
		return false, goingAgentRefusal(agentwire.CodeCallFailed, "read %s: status %d, cut %t", path, answer.Status, answer.Cut)
	}
	if err := json.Unmarshal(answer.Body, into); err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return true, nil
}

type changeIssue struct {
	changeplan.Issue
	Claim             json.RawMessage `json:"claim"`
	PrimaryArtifactID string          `json:"primary_artifact_id"`
}

func (i changeIssue) planned() changeplan.Issue {
	issue := i.Issue
	issue.Project, _, _ = strings.Cut(issue.Key, "-")
	issue.Claimed = len(i.Claim) != 0 && string(i.Claim) != "null"
	return issue
}

func (w *changeWork) Issue(ctx context.Context, key string) (changeplan.Issue, bool, error) {
	var issue changeIssue
	found, err := w.read(ctx, "/api/v2/issues/"+url.PathEscape(key), nil, &issue)
	if err != nil || !found {
		return changeplan.Issue{}, false, err
	}
	return issue.planned(), true, nil
}

func (w *changeWork) Issues(ctx context.Context, filter changeplan.Filter) ([]changeplan.Issue, int, error) {
	query := url.Values{"limit": {strconv.Itoa(changePageLimit)}}
	for _, status := range filter.Statuses {
		query.Add("status", status)
	}
	for _, label := range filter.Labels {
		query.Add("label", label)
	}
	for _, priority := range filter.Priorities {
		query.Add("priority", strconv.Itoa(priority))
	}
	if filter.Parent != "" {
		query.Set("parent", filter.Parent)
	}
	if filter.Open {
		query.Set("open", "true")
	}
	type page struct {
		Items []changeIssue `json:"items"`
		Total int           `json:"total"`
	}
	pageAt := func(ctx context.Context, offset int) (page, error) {
		var got page
		asked := url.Values{"offset": {strconv.Itoa(offset)}}
		for name, values := range query {
			asked[name] = values
		}
		path := "/api/v2/issues"
		if filter.Project != "" {
			path = "/api/v2/projects/" + url.PathEscape(filter.Project) + "/issues"
		}
		listed, err := w.read(ctx, path, asked, &got)
		if err == nil && !listed {
			err = goingAgentRefusal(agentwire.CodeCallFailed, "read %s: no such list", path)
		}
		return got, err
	}
	first, err := pageAt(ctx, 0)
	if err != nil {
		return nil, 0, err
	}
	pages := make([]page, 1+max(0, min(first.Total, changeIssuesMax)-1)/changePageLimit)
	pages[0] = first
	reads, reading := errgroup.WithContext(ctx)
	reads.SetLimit(changePageReads)
	for at := 1; at < len(pages); at++ {
		reads.Go(func() (err error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					w.a.s.log().Error("dispatch: a read of a project's issues panicked", "run", w.run.ID, "stack", string(debug.Stack()))
					err = goingAgentRefusal(agentwire.CodeCallPanicked, "%v", recovered)
				}
			}()
			pages[at], err = pageAt(reading, at*changePageLimit)
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, 0, err
	}
	var issues []changeplan.Issue
	seen := make(map[string]bool)
	for _, got := range pages {
		for _, issue := range got.Items {
			if !seen[issue.Key] {
				seen[issue.Key] = true
				issues = append(issues, issue.planned())
			}
		}
	}
	return issues, max(first.Total, len(issues)), nil
}

func (w *changeWork) Labels(ctx context.Context, project string) ([]string, error) {
	var answer projectLabelsAnswer
	_, err := w.read(ctx, "/api/v2/projects/"+url.PathEscape(project)+"/labels", nil, &answer)
	return answer.Labels, err
}

func (w *changeWork) Closest(ctx context.Context, project, words string) ([]string, error) {
	origin, err := goingrun.OriginOf(ctx, w.a.s.deps.Store.Pool, w.run.ID)
	if err != nil {
		return nil, err
	}
	ctx = searchorigin.WithAnswerer(ctx, origin)
	asked, _ := text.HeadUnits16(words, changeQueryUnits)
	var keys []string
	for offset := 0; offset < changeClosestMax; offset += searchMaxLimit {
		var found struct {
			Items []struct {
				Issue *struct{ Key string } `json:"issue"`
			} `json:"items"`
		}
		_, err := w.read(ctx, "/api/v2/search-results", url.Values{"q": {asked}, "project": {project}, "kind": {"issue"},
			"limit": {strconv.Itoa(searchMaxLimit)}, "offset": {strconv.Itoa(offset)}}, &found)
		if err != nil {
			return nil, err
		}
		for _, item := range found.Items {
			if item.Issue != nil && !slices.Contains(keys, item.Issue.Key) {
				keys = append(keys, item.Issue.Key)
			}
		}
		if len(found.Items) < searchMaxLimit {
			break
		}
	}
	return keys, nil
}

func (w *changeWork) Text(ctx context.Context, key string) (string, error) {
	var issue changeIssue
	found, err := w.read(ctx, "/api/v2/issues/"+url.PathEscape(key), nil, &issue)
	if err != nil || !found {
		return "", err
	}
	var told strings.Builder
	if issue.PrimaryArtifactID != "" {
		var spec struct{ Markdown string }
		if _, err := w.read(ctx, "/api/v2/artifacts/"+url.PathEscape(issue.PrimaryArtifactID), url.Values{"include": {"text"}}, &spec); err != nil {
			return "", err
		}
		written, _ := text.HeadUnits16(spec.Markdown, changeTextUnits)
		told.WriteString(written)
	}
	comments, err := w.comments(ctx, key, 0)
	if unread := comments.Total - changeCommentsRead; err == nil && unread > 0 {
		comments, err = w.comments(ctx, key, unread)
	}
	if err != nil {
		return "", err
	}
	for _, comment := range slices.Backward(comments.Items) {
		fmt.Fprintf(&told, "\ncomment by %s: %s", comment.Author.ID, comment.Body)
	}
	all, _ := text.HeadUnits16(told.String(), 2*changeTextUnits)
	return all, nil
}

type changeComments struct {
	Items []struct {
		Author struct{ ID string }
		Body   string
	}
	Total int
}

func (w *changeWork) comments(ctx context.Context, key string, offset int) (changeComments, error) {
	var found changeComments
	_, err := w.read(ctx, "/api/v2/issues/"+url.PathEscape(key)+"/comments",
		url.Values{"limit": {strconv.Itoa(changeCommentsRead)}, "offset": {strconv.Itoa(offset)}}, &found)
	return found, err
}

// Agents reads the agents on an issue from every page of its collaborators, a role holder another
// session replaced marked so, or, for no issue, the agents the person may list. A person who may
// not list agents (403), or a listener that does not answer (503), leaves the list empty, so the
// agents on the person's issues still count.
func (w *changeWork) Agents(ctx context.Context, issue string) ([]changeplan.Agent, error) {
	if issue == "" {
		return w.listedAgents(ctx)
	}
	size := cmp.Or(w.agentPage, changeAgentsRead)
	var agents []changeplan.Agent
	for page := range changeAgentPages {
		var worked struct {
			Items []struct {
				Kind      string `json:"kind"`
				SessionID string `json:"session_id"`
				Title     string `json:"title"`
				Legion    *struct {
					Role       string  `json:"role"`
					ReplacedBy *string `json:"replaced_by"`
				} `json:"legion"`
			}
			Total int `json:"total"`
		}
		query := url.Values{"limit": {strconv.Itoa(size)}, "offset": {strconv.Itoa(page * size)}}
		found, err := w.read(ctx, "/api/v2/issues/"+url.PathEscape(issue)+"/collaborators", query, &worked)
		if err != nil || !found {
			return agents, err
		}
		for _, one := range worked.Items {
			if one.Kind != "session" {
				continue
			}
			agent := changeplan.Agent{ID: one.SessionID, Title: one.Title, Issues: []string{issue}}
			if one.Legion != nil {
				agent.Role, agent.Replaced = one.Legion.Role, one.Legion.ReplacedBy != nil
			}
			agents = append(agents, agent)
		}
		if read := (page + 1) * size; len(worked.Items) < size || read >= worked.Total {
			return agents, nil
		}
	}
	return agents, w.Note(ctx, fmt.Sprintf("Read the first %d people and agents on %s", changeAgentPages*size, issue))
}

func (w *changeWork) listedAgents(ctx context.Context) ([]changeplan.Agent, error) {
	const path = "/api/v2/agents"
	size := cmp.Or(w.agentPage, changeAgentsRead)
	var agents []changeplan.Agent
	for page := range changeAgentPages {
		answer, err := w.answer(ctx, path, url.Values{"limit": {strconv.Itoa(size)}, "offset": {strconv.Itoa(page * size)}})
		switch {
		case err != nil:
			return nil, err
		case answer.Status == http.StatusForbidden:
			return nil, nil
		case answer.Status == http.StatusServiceUnavailable:
			return nil, changeplan.ErrAgentsUnread
		}
		var listed struct {
			Items []struct {
				SessionID string   `json:"session_id"`
				Title     string   `json:"title"`
				State     string   `json:"state"`
				Roles     []string `json:"roles"`
			}
			Total int `json:"total"`
		}
		if _, err := w.decode(ctx, path, answer, &listed); err != nil {
			return nil, err
		}
		for _, agent := range listed.Items {
			agents = append(agents, changeplan.Agent{ID: agent.SessionID, Title: agent.Title, State: agent.State, Role: strings.Join(agent.Roles, ", ")})
		}
		if read := (page + 1) * size; len(listed.Items) < size || read >= listed.Total {
			return agents, nil
		}
	}
	return agents, w.Note(ctx, fmt.Sprintf("Read the first %d agents of the list", changeAgentPages*size))
}

func (w *changeWork) People(ctx context.Context) ([]changeplan.Person, error) {
	var people []changeplan.Person
	_, err := w.readListed(ctx, "/api/v1/people", nil, &people)
	return people, err
}

func (w *changeWork) Projects(ctx context.Context) ([]string, error) {
	var answer struct{ Items []struct{ Key, Name string } }
	_, err := w.readListed(ctx, "/api/v2/projects", url.Values{"limit": {strconv.Itoa(changePageLimit)}}, &answer)
	keys := make([]string, len(answer.Items))
	for i, project := range answer.Items {
		keys[i] = strings.TrimSpace(project.Key + " " + project.Name)
	}
	return keys, err
}

func (w *changeWork) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	request := w.request(agentwire.KindDecision)
	request.Decision = &agentwire.DecisionRequest{State: state, Questions: questions}
	var fault agentloop.Fault
	for range changeTries {
		answer, refusal := w.retried(ctx, request)
		if refusal != nil {
			return nil, refusal
		}
		if fault = answer.Decision.Fault; fault == "" {
			return answer.Decision.Answers, nil
		}
		if err := pauseFor(ctx, changeRetryPause); err != nil {
			return nil, err
		}
	}
	return nil, changeplan.ModelFault{Fault: fault, Detail: "a typed decision"}
}

func (w *changeWork) Write(ctx context.Context, system, input string) (string, error) {
	if _, refusal := w.a.authorizeCall(ctx, w.request(agentwire.KindRoute)); refusal != nil {
		return "", refusal
	}
	written, tokens, err := w.a.s.deps.ChangeWriter.Write(ctx, system, input)
	w.tokens += tokens
	return written, err
}

func (w *changeWork) Note(ctx context.Context, label string) error {
	return w.show(ctx, label, "call", map[string]string{"label": label})
}

func (w *changeWork) show(ctx context.Context, note, frame string, data map[string]string) error {
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	w.step++
	_, refusal := w.a.step(ctx, agentwire.StepRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step,
		Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: note, Frames: []agentwire.Frame{{Name: frame, Data: encoded}}})
	if refusal != nil {
		return refusal
	}
	return nil
}

func pauseFor(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Records reads the documents, the comment threads and the asks of an issue through the routes
// of its page, so a person reads only what that page shows them. An issue the person may not
// read leaves the list empty.
func (w *changeWork) Records(ctx context.Context, issue string) ([]changeplan.Record, error) {
	if issue == "" {
		return nil, nil
	}
	page := url.Values{"limit": {strconv.Itoa(changeRecordsRead)}}
	at := "/api/v2/issues/" + url.PathEscape(issue)
	var documents struct {
		Items []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			LatestVersion *int   `json:"latest_version"`
		}
	}
	if _, err := w.readListed(ctx, at+"/artifacts", page, &documents); err != nil {
		return nil, err
	}
	records := make([]changeplan.Record, 0, len(documents.Items))
	for _, document := range documents.Items {
		version := 0
		if document.LatestVersion != nil {
			version = *document.LatestVersion
		}
		records = append(records, changeplan.Record{
			ID: document.ID, Kind: "document", Name: document.Name, Version: version,
		})
	}
	var threads struct {
		Items []struct {
			ID         string `json:"id"`
			Body       string `json:"body"`
			Resolved   bool   `json:"resolved"`
			Suggestion *struct {
				State string `json:"state"`
			} `json:"suggestion"`
		}
	}
	if _, err := w.readListed(ctx, at+"/comments", page, &threads); err != nil {
		return nil, err
	}
	for _, thread := range threads.Items {
		state := "open"
		switch {
		case thread.Suggestion != nil:
			state = "suggesting"
		case thread.Resolved:
			state = "resolved"
		}
		records = append(records, changeplan.Record{ID: thread.ID, Kind: "thread", Name: thread.Body, State: state})
	}
	var asks struct {
		Items []struct {
			ID       string `json:"id"`
			Question string `json:"question"`
			State    string `json:"state"`
		}
	}
	if _, err := w.readListed(ctx, at+"/asks", page, &asks); err != nil {
		return nil, err
	}
	for _, one := range asks.Items {
		records = append(records, changeplan.Record{ID: one.ID, Kind: "ask", Name: one.Question, State: one.State})
	}
	return records, w.Note(ctx, fmt.Sprintf("Read %d documents, comment threads and asks", len(records)))
}
