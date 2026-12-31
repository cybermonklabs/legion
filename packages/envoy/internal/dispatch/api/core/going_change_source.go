package core

import (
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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
)

var _ changeplan.Source = (*changeWork)(nil)

func (w *changeWork) read(ctx context.Context, path string, query url.Values, into any) (bool, error) {
	caller, refusal := w.a.authorizeCall(ctx, w.request(agentwire.KindRoute))
	if refusal != nil {
		return false, refusal
	}
	asked := path
	if len(query) != 0 {
		asked += "?" + query.Encode()
	}
	before, err := w.a.S.ViewerOf(ctx, caller.Actor)
	if err != nil {
		return false, err
	}
	answer := w.a.serveRead(ctx, caller, asked)
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case answer.Status == http.StatusNotFound || answer.Status == http.StatusGone:
		return false, nil
	case answer.Status != http.StatusOK || answer.Cut:
		return false, goingAgentRefusal(agentwire.CodeCallFailed, "read %s: status %d, cut %t", path, answer.Status, answer.Cut)
	}
	if err := w.recordRead(ctx, caller.Actor, before, asked, answer); err != nil {
		return false, err
	}
	if err := json.Unmarshal(answer.Body, into); err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return true, nil
}

func goingNamesList(names []string) string {
	slices.Sort(names)
	return strings.Join(slices.Compact(names), " ")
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
					w.a.S.Log().Error("dispatch: a read of a project's issues panicked", "run", w.run.ID, "stack", string(debug.Stack()))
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
	var answer struct {
		Labels []string `json:"labels"`
	}
	_, err := w.read(ctx, "/api/v2/projects/"+url.PathEscape(project)+"/labels", nil, &answer)
	return answer.Labels, err
}

func (w *changeWork) asAnswerer(ctx context.Context) (context.Context, error) {
	origin, err := goingrun.OriginOf(ctx, w.a.S.Deps.Store.Pool, w.run.ID)
	return searchorigin.WithAnswerer(ctx, origin), err
}

func (w *changeWork) Closest(ctx context.Context, project, words string) ([]string, error) {
	ctx, err := w.asAnswerer(ctx)
	if err != nil {
		return nil, err
	}
	asked, _ := text.HeadUnits16(words, changeQueryUnits)
	var keys []string
	for offset := 0; offset < changeClosestMax; offset += SearchMaxLimit {
		var found struct {
			Items []struct {
				Issue *struct{ Key string } `json:"issue"`
			} `json:"items"`
		}
		_, err := w.read(ctx, "/api/v2/search-results", url.Values{"q": {asked}, "project": {project}, "kind": {"issue"},
			"limit": {strconv.Itoa(SearchMaxLimit)}, "offset": {strconv.Itoa(offset)}}, &found)
		if err != nil {
			return nil, err
		}
		for _, item := range found.Items {
			if item.Issue != nil && !slices.Contains(keys, item.Issue.Key) {
				keys = append(keys, item.Issue.Key)
			}
		}
		if len(found.Items) < SearchMaxLimit {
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

func (w *changeWork) selection(ctx context.Context, page *goingrun.Context) (string, error) {
	named := page.Blocks
	if len(named) == 0 && page.Block != "" {
		named = []string{page.Block}
	}
	if len(named) == 0 || page.Selection == "" {
		return "", nil
	}
	held := make([]string, 0, len(named))
	for _, ref := range named {
		var answer struct {
			Node struct{ Text string } `json:"node"`
		}
		found, err := w.read(ctx, "/api/v2/references", url.Values{"to": {ref}, "limit": {"1"}}, &answer)
		if err != nil || !found {
			return "", err
		}
		held = append(held, answer.Node.Text)
	}
	if !selectionHeld(page.Selection, held) {
		return "", nil
	}
	return page.Selection, w.Note(ctx, "Read the selected text")
}

func selectionHeld(selection string, blocks []string) bool {
	var shown strings.Builder
	for _, markdown := range blocks {
		writeShownWords(pmdoc.ReadForDisplay(markdown, pmdoc.DisplayLatest), &shown)
	}
	want := strings.Join(strings.Fields(selection), " ")
	return want != "" && strings.Contains(strings.Join(strings.Fields(shown.String()), " "), want)
}

func writeShownWords(node *pmdoc.Node, into *strings.Builder) {
	switch {
	case node == nil:
	case node.Type == "text":
		into.WriteString(node.Text)
	case node.Type == "hardbreak":
		into.WriteString("\n")
	case len(node.Children) != 0:
		for _, child := range node.Children {
			writeShownWords(child, into)
		}
		into.WriteString("\n")
	}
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

func (w *changeWork) People(ctx context.Context) ([]changeplan.Person, error) {
	var people []changeplan.Person
	_, err := w.read(ctx, "/api/v1/people", nil, &people)
	return people, err
}

func (w *changeWork) Projects(ctx context.Context) ([]string, error) {
	var answer struct{ Items []struct{ Key, Name string } }
	_, err := w.read(ctx, "/api/v2/projects", url.Values{"limit": {strconv.Itoa(changePageLimit)}}, &answer)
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
		var answer agentwire.CallAnswer
		if err := w.whileSeen(ctx, func(ctx context.Context) error {
			var refusal *agentwire.Error
			if answer, refusal = w.retried(ctx, request); refusal != nil {
				return refusal
			}
			return nil
		}); err != nil {
			return nil, err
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
	w.sources.passOn(input)
	var written string
	err := w.whileSeen(ctx, func(ctx context.Context) (err error) {
		var tokens int
		written, tokens, err = w.a.S.Deps.ChangeWriter.Write(ctx, system, input)
		w.tokens += tokens
		return err
	})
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
	return w.modelStep(ctx, note, agentwire.Frame{Name: frame, Data: encoded})
}

func (w *changeWork) keepStep(ctx context.Context, body json.RawMessage, note string, frames ...agentwire.Frame) error {
	var taken int
	if err := w.a.S.Deps.Store.Pool.QueryRow(ctx, `select coalesce(max(step), 0) from (
		select step from going_run_steps where run_id = $1::uuid
		union all select step from going_plans where run_id = $1::uuid
		union all select step from going_plan_landings where run_id = $1::uuid) taken`, w.run.ID).Scan(&taken); err != nil {
		return err
	}
	w.step = max(w.step, taken) + 1
	_, refusal := w.a.saveStep(ctx, agentwire.StepRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step,
		Kind: agentwire.StepModel, Body: body, Note: note, Frames: frames}, false)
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
