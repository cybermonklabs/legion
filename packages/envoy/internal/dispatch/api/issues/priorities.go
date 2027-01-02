package issues

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/priorities"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const priorityIDMax = contracts.PriorityIDMax

var priorityIDPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func priorityIDRefusal(id string) string {
	characters := utf8.RuneCountInString(id)
	switch {
	case characters > priorityIDMax:
		return fmt.Sprintf("an id is at most %d characters, and this one is %d", priorityIDMax, characters)
	case !priorityIDPattern.MatchString(id):
		return fmt.Sprintf("%q is no priority id: an id is lowercase letters and digits in groups joined by single hyphens", id)
	case id == NoAdvancesFilter:
		return fmt.Sprintf("%q is no priority id: the issue listing reads advances=%s as the work under no priority, so no filter could ask for the work under a priority of that id",
			id, NoAdvancesFilter)
	case id == AnyAdvancesFilter:
		return fmt.Sprintf("%q is no priority id: the issue listing reads advances=%s as the work under any priority, so no filter could ask for the work under a priority of that id",
			id, AnyAdvancesFilter)
	}
	return ""
}

// refusePriorityTitle refuses a title longer than an issue title may be, counted as an issue
func refusePriorityTitle(title string) error {
	length := text.Units16(title)
	if length <= contracts.IssueTitleMax {
		return nil
	}
	return apicode.Refuse(apicode.PriorityInput,
		"a title is at most %d characters, as an issue title is, and this one is %d", contracts.IssueTitleMax, length)
}

func priorityFrom(node prioritystore.Node) displaymodel.Priority {
	return displaymodel.Priority{
		ID:          node.ID,
		Title:       node.Attributes.Title,
		Description: node.Attributes.Description,
		Owner:       node.Attributes.Owner,
		Rank:        node.Attributes.Rank,
		State:       node.State,
		MadeAt:      node.MadeAt,
		MadeBy:      node.MadeBy,
	}
}

func priorityAnswer(priority displaymodel.Priority, trees bool) displaymodel.Priority {
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		reader.TextExact(&priority.DescriptionTree, &priority.DescriptionTreeExact, priority.Description)
	})
	return priority
}

func (s *Server) readPriorityTrees(ctx context.Context, trees bool, rows []displaymodel.PriorityRow) {
	reader := s.ReadDisplayTrees(ctx, trees)
	for index := range rows {
		row := &rows[index]
		reader.TextExact(&row.DescriptionTree, &row.DescriptionTreeExact, row.Description)
	}
	reader.Resolve()
}

func (s *Server) readPriorityReferences(ctx context.Context, trees bool, rows []displaymodel.PriorityRow) {
	if !trees {
		return
	}
	cited := make([][]string, len(rows))
	at := make(map[string]int)
	var distinct []string
	for index := range rows {
		references, err := descriptionReferences(rows[index].Description, s.Deps.Origins)
		if err != nil {
			s.Log().Warn("dispatch: the priorities read names no reference of a description it could not read",
				"priority", rows[index].ID, "error", err)
			continue
		}
		cited[index] = references
		for _, reference := range references {
			if _, seen := at[reference]; !seen && len(distinct) < graphkit.ReferenceTargetsMax {
				at[reference] = len(distinct)
				distinct = append(distinct, reference)
			}
		}
	}
	if len(distinct) == 0 {
		return
	}
	var answers []displaymodel.ReferenceTarget
	err := core.ErrNoAdmittedCaller
	if actor, _, admitted := core.AdmittedCallerIn(ctx); admitted {
		texts := s.ReadDisplayTrees(ctx, true)
		if answers, err = graphkit.Of(s.Server).ReferenceTargets(ctx, actor, actor.Reader(), distinct, texts); err == nil {
			texts.Resolve()
		}
	}
	if err != nil {
		s.Log().Warn("dispatch: the priorities read names no reference, since it could not resolve them", "error", err)
		return
	}
	for index, references := range cited {
		for _, reference := range references {
			if place, resolved := at[reference]; resolved {
				rows[index].DescriptionReferences = append(rows[index].DescriptionReferences, answers[place])
			}
		}
	}
}

func descriptionReferences(description string, origins text.Origins) ([]string, error) {
	located, err := mentions.Mentions(description, origins, EveryKeyIsAnIssue{})
	if err != nil {
		return nil, err
	}
	var references []string
	seen := make(map[string]bool)
	for _, mention := range located {
		if mention.InCode {
			continue
		}
		reference := text.ReferenceAt(description, mention.Offset)
		if reference == "" {
			if mention.Kind != "issue" {
				continue
			}
			reference = "dispatch://" + mention.IssueKey
		}
		if seen[reference] {
			continue
		}
		seen[reference] = true
		if _, err := graphkit.ParseRequestRef(reference, origins); err != nil {
			continue
		}
		references = append(references, reference)
	}
	return references, nil
}

func (s *Server) listPriorities(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	projects := make([]string, 0, len(query["project"]))
	for _, project := range query["project"] {
		if named := strings.TrimSpace(project); named != "" {
			projects = append(projects, named)
		}
	}
	summary := query.Get("summary") == "true"
	accesslog.NotePrioritiesForm(r.Context(), accesslog.PrioritiesV1, accesslog.PrioritiesForm(summary))
	if !summary {
		httpanswer.DeclareReadBound(w, priorityReadBound)
	}
	body, _, err := s.ReadPriorities(r.Context(), w, projects, summary)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.readPriorityTrees(r.Context(), texttrees.Wanted(r), body.Priorities)
	s.readPriorityReferences(r.Context(), texttrees.Wanted(r), body.Priorities)
	routing.WriteJSON(w, http.StatusOK, body)
}

func expectedValues(name string, sent *priorities.ExpectedText) ([]string, string) {
	const refuses = "expected.%s is the %s an edit started from, a string, or a list of the strings it may go over"
	if sent == nil {
		return nil, ""
	}
	switch text := *sent; text[0] {
	case '"':
		var one string
		if err := json.Unmarshal(text, &one); err == nil {
			return []string{one}, ""
		}
	case '[':
		var elements []*string
		if err := json.Unmarshal(text, &elements); err != nil {
			break
		}
		if len(elements) == 0 {
			return nil, fmt.Sprintf("expected.%s names no %s: a list holds at least one value the write may go over", name, name)
		}
		values := make([]string, len(elements))
		for i, element := range elements {
			if element == nil {
				return nil, fmt.Sprintf(refuses, name, name)
			}
			values[i] = *element
		}
		return values, ""
	}
	return nil, fmt.Sprintf(refuses, name, name)
}

func (s *Server) patchPriority(w http.ResponseWriter, r *http.Request) {
	var input priorities.PatchPriorityInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	priority, err := s.changePriority(r.Context(), actor, r.PathValue("id"), input, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, priority)
}

func (s *Server) changePriority(ctx context.Context, actor model.Actor, id string, input priorities.PatchPriorityInput, trees bool) (displaymodel.Priority, error) {
	var none displaymodel.Priority
	patch := prioritystore.AttributesPatch{Description: input.Description}
	if input.Title != nil {
		title := strings.TrimSpace(pmdoc.LineFeeds(*input.Title))
		if title == "" {
			return none, apicode.Refuse(apicode.PriorityInput, "title is required: a write renames a priority or leaves its name alone")
		}
		if err := refusePriorityTitle(title); err != nil {
			return none, err
		}
		patch.Title = &title
	}
	if input.Description != nil {
		description := pmdoc.LineFeeds(*input.Description)
		input.Description = &description
		patch.Description = &description
	}
	if input.Owner != nil {
		owner := strings.TrimSpace(pmdoc.LineFeeds(*input.Owner))
		patch.Owner = &owner
	}
	expected, refusal := patchExpected(input)
	if refusal != "" {
		return none, apicode.Refuse(apicode.PriorityInput, "%s", refusal)
	}
	if patch == (prioritystore.AttributesPatch{}) && input.Rank == nil {
		return none, apicode.Refuse(apicode.PriorityInput, "a write names at least one of title, description, owner and rank")
	}
	var before, after string
	if input.Rank != nil {
		if input.Rank.Before != nil {
			before = strings.TrimSpace(*input.Rank.Before)
		}
		if input.Rank.After != nil {
			after = strings.TrimSpace(*input.Rank.After)
		}
		if before == "" && after == "" {
			return none, apicode.Refuse(apicode.RankInput, "rank names the priority this one lands above in before, the one it lands below in after, or both")
		}
	}
	tx, err := s.beginPriorityWrite(ctx, id, input.Rank != nil)
	if err != nil {
		return none, err
	}
	defer tx.Rollback(ctx)
	at := s.Clock().Now().UTC()
	if len(expected) > 0 {
		stored, err := prioritystore.ReadForWrite(ctx, tx, id)
		if err != nil {
			return none, priorityWriteRefusal(id, err)
		}
		if refusal := priorityChangedRefusal(id, stored, expected); refusal != "" {
			return none, apicode.Refuse(apicode.PriorityChanged, "%s", refusal)
		}
	}
	if err := prioritystore.SetAttributes(ctx, tx, id, patch, actor, at); err != nil {
		return none, priorityWriteRefusal(id, err)
	}
	if input.Rank != nil {
		if _, err := prioritystore.Move(ctx, tx, id, before, after, actor, at); err != nil {
			return none, priorityWriteRefusal(id, err)
		}
	}
	node, held, err := prioritystore.Read(ctx, tx, id)
	if err != nil {
		return none, err
	}
	if !held {
		return none, apicode.Refuse(apicode.PriorityNotFound, "no priority of the id %q", id)
	}
	event, err := s.AppendEvent(ctx, tx, priorityEvent(actor, id, model.PriorityChanged))
	if err != nil {
		return none, err
	}
	answer := priorityAnswer(priorityFrom(node), trees)
	if err := s.CommitIn(ctx, tx, core.WriteAnswer{Status: http.StatusOK, Body: answer, Events: []model.Event{event}}); err != nil {
		return none, err
	}
	if input.Description != nil {
		graphkit.Of(s.Server).StoreDisplayTrees(ctx, id, *input.Description)
	}
	return answer, nil
}

func (s *Server) beginPriorityWrite(ctx context.Context, id string, isMoved bool) (pgx.Tx, error) {
	return s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if isMoved {
			if err := prioritystore.LockRankOrder(ctx, tx); err != nil {
				return err
			}
		}
		if err := core.LockOwnersServing(ctx, tx, id); err != nil {
			return err
		}
		if _, err := store.LockRows(ctx, tx, `select 1 from priority_nodes where kind = $1 and id = $2 for update`,
			prioritystore.KindPriority, id); err != nil {
			return err
		}
		return core.LockProjectsServing(ctx, tx, id)
	})
}

func patchExpected(input priorities.PatchPriorityInput) (map[string][]string, string) {
	if input.Expected == nil {
		return nil, ""
	}
	expected := map[string][]string{}
	var refusals []string
	for _, attribute := range []struct {
		name    string
		sent    *priorities.ExpectedText
		written bool
	}{
		{prioritystore.AttributeTitle, input.Expected.Title, input.Title != nil},
		{prioritystore.AttributeDescription, input.Expected.Description, input.Description != nil},
	} {
		values, why := expectedValues(attribute.name, attribute.sent)
		switch {
		case why != "":
			refusals = append(refusals, why)
		case values == nil:
		case !attribute.written:
			refusals = append(refusals, fmt.Sprintf("expected.%s is the %s an edit started from, and this write writes no %s",
				attribute.name, attribute.name, attribute.name))
		default:
			for index, value := range values {
				values[index] = pmdoc.LineFeeds(value)
			}
			expected[attribute.name] = values
		}
	}
	return expected, strings.Join(refusals, "; ")
}

const priorityChangedQuoteMax = 200

func priorityChangedRefusal(id string, stored prioritystore.Node, expected map[string][]string) string {
	var changed []string
	for _, field := range [...]struct{ name, value string }{
		{prioritystore.AttributeTitle, stored.Attributes.Title},
		{prioritystore.AttributeDescription, stored.Attributes.Description},
	} {
		values, named := expected[field.name]
		if !named {
			continue
		}
		if !slices.Contains(values, pmdoc.LineFeeds(field.value)) {
			changed = append(changed, fmt.Sprintf("its %s is now %s", field.name, priorityChangedQuote(field.value)))
		}
	}
	if len(changed) == 0 {
		return ""
	}
	return fmt.Sprintf("priority %q was written after this edit began, so nothing was written: %s",
		id, strings.Join(changed, " and "))
}

func priorityChangedQuote(value string) string {
	head := text.HeadRunes(value, priorityChangedQuoteMax)
	if head != value {
		head += "…"
	}
	return fmt.Sprintf("%q", head)
}

func priorityEvent(actor model.Actor, id, change string) model.Event {
	return model.PriorityUpdated.New(model.Event{}, actor, model.PriorityEventPayload{ID: id, Change: change})
}

func (s *Server) priorityHistory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.priorityHeld(r.Context(), id); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	acts, err := priorityActsOf(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	shapePriorityActs(reader, acts)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, acts)
}

func priorityActsOf(ctx context.Context, q store.Queryer, id string) ([]displaymodel.PriorityAct, error) {
	tuples, err := prioritystore.Timeline(ctx, q, id)
	if err != nil {
		return nil, err
	}
	acts := make([]displaymodel.PriorityAct, 0, len(tuples))
	for _, tuple := range tuples {
		acts = append(acts, priorityActFrom(tuple, id))
	}
	if !core.ViewerHidesRows(ctx) {
		return acts, nil
	}
	issues := make([]string, 0, len(acts))
	for _, act := range acts {
		if act.Issue != "" {
			issues = append(issues, act.Issue)
		}
	}
	hidden, err := core.HiddenIssueKeys(ctx, q, issues)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(acts, func(act displaymodel.PriorityAct) bool { return hidden[act.Issue] }), nil
}

func shapePriorityActs(reader *texttrees.Reader, acts []displaymodel.PriorityAct) {
	for index := range acts {
		if acts[index].Field == prioritystore.AttributeDescription {
			reader.Text(&acts[index].ValueTree, acts[index].Value)
		}
	}
}

func priorityActFrom(tuple prioritystore.Tuple, id string) displaymodel.PriorityAct {
	act := displaymodel.PriorityAct{
		Field:    tuple.Kind,
		Asserted: tuple.Asserted,
		Actor:    tuple.Who,
		At:       tuple.At,
	}
	switch {
	case tuple.ToKind == prioritystore.KindValue:
		act.Value = tuple.ToID
	case tuple.ToKind == prioritystore.KindPriority && tuple.ToID == id:
		act.Issue = tuple.FromID
	default:
		act.Issue = tuple.ToID
	}
	return act
}

func priorityWriteRefusal(id string, err error) error {
	switch {
	case errors.Is(err, prioritystore.ErrNoPriority):
		return apicode.Refuse(apicode.PriorityNotFound, "no priority of the id %q", id)
	case errors.Is(err, prioritystore.ErrRankNeighbor):
		return apicode.Refuse(apicode.RankInput, "%s", err)
	}
	return err
}

// title refusePriorityTitle allows derives an id, and the title itself is written whole. The
func priorityIDFromTitle(title string) string {
	if !strings.ContainsFunc(title, func(character rune) bool {
		return ('a' <= character && character <= 'z') ||
			('A' <= character && character <= 'Z') ||
			('0' <= character && character <= '9')
	}) {
		return priorityIDHash(title)
	}
	id := priorityIDCut(model.ArtifactSlug(title))
	if id == NoAdvancesFilter || id == AnyAdvancesFilter {
		return priorityIDHash(title)
	}
	return id
}

func priorityIDCut(slug string) string {
	if len(slug) <= priorityIDMax {
		return slug
	}
	if end := strings.LastIndexByte(slug[:priorityIDMax+1], '-'); end > 0 {
		return slug[:end]
	}
	return slug[:priorityIDMax]
}

func priorityIDHash(title string) string {
	sum := sha256.Sum256([]byte(title))
	return "priority-" + hex.EncodeToString(sum[:6])
}

type EveryKeyIsAnIssue struct{}

func (EveryKeyIsAnIssue) Issues(keys []string) (map[string]bool, error) {
	issues := make(map[string]bool, len(keys))
	for _, key := range keys {
		issues[key] = true
	}
	return issues, nil
}

func (EveryKeyIsAnIssue) Questions() (mentions.Questions, error) { return mentions.Questions{}, nil }

func (EveryKeyIsAnIssue) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }
