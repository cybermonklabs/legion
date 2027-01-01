package issues

import (
	"bytes"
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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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
func refusePriorityTitle(w http.ResponseWriter, r *http.Request, title string) bool {
	length := text.Units16(title)
	if length <= contracts.IssueTitleMax {
		return false
	}
	core.WriteError(w, r, apicode.PriorityInput, fmt.Sprintf(
		"a title is at most %d characters, as an issue title is, and this one is %d", contracts.IssueTitleMax, length))
	return true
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

func (s *Server) readPriorityTrees(r *http.Request, rows []displaymodel.PriorityRow) {
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range rows {
		row := &rows[index]
		reader.TextExact(&row.DescriptionTree, &row.DescriptionTreeExact, row.Description)
	}
	reader.Resolve()
}

func (s *Server) readPriorityReferences(r *http.Request, rows []displaymodel.PriorityRow) {
	if !texttrees.Wanted(r) {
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
	actor, _, ok := core.AdmittedCallerOf(r)
	err := core.ErrNoAdmittedCaller
	if ok {
		trees := s.ReadDisplayTrees(r.Context(), true)
		if answers, err = graphkit.Of(s.Server).ReferenceTargets(r.Context(), actor, actor.Reader(), distinct, trees); err == nil {
			trees.Resolve()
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
	body, _, err := s.ReadPriorities(r.Context(), projects, summary)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.readPriorityTrees(r, body.Priorities)
	s.readPriorityReferences(r, body.Priorities)
	core.WriteJSON(w, http.StatusOK, body)
}

type createPriorityInput struct {
	ID string `json:"id"`
	// contracts.IssueTitleMax UTF-16 units, as an issue title is (refusePriorityTitle).
	Title       string       `json:"title" required:"true"`
	Description string       `json:"description"`
	Owner       string       `json:"owner"`
	Actor       *model.Actor `json:"actor"`
}

func (s *Server) createPriority(w http.ResponseWriter, r *http.Request) {
	var input createPriorityInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.createPriorityFrom(w, r, input)
}

func (s *Server) createPriorityFrom(w http.ResponseWriter, r *http.Request, input createPriorityInput) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	input.Description = pmdoc.LineFeeds(input.Description)
	input.Title = strings.TrimSpace(pmdoc.LineFeeds(input.Title))
	if input.Title == "" {
		core.WriteError(w, r, apicode.PriorityInput, "title is required")
		return
	}
	if refusePriorityTitle(w, r, input.Title) {
		return
	}
	input.Owner = strings.TrimSpace(pmdoc.LineFeeds(input.Owner))
	id := strings.TrimSpace(input.ID)
	if id == "" {
		id = priorityIDFromTitle(input.Title)
	} else if refusal := priorityIDRefusal(id); refusal != "" {
		core.WriteError(w, r, apicode.PriorityInput, refusal)
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	order, err := prioritystore.RankAt(r.Context(), tx, id, "", "")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	at := s.Clock().Now().UTC()
	values := prioritystore.Attributes{
		Title:       input.Title,
		Description: input.Description,
		Owner:       input.Owner,
		Rank:        order,
	}
	if err := prioritystore.Create(r.Context(), tx, id, values, actor, at); err != nil {
		if errors.Is(err, prioritystore.ErrPriorityExists) {
			core.WriteError(w, r, apicode.PriorityExists,
				fmt.Sprintf("a priority with the id %q is already written", id))
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.AppendEvent(r.Context(), tx, priorityEvent(actor, id, model.PriorityCreated))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), event)
	answer := priorityAnswer(displaymodel.Priority{
		ID:          id,
		Title:       input.Title,
		Description: input.Description,
		Owner:       input.Owner,
		Rank:        order,
		State:       prioritystore.StateLive,
		MadeAt:      at,
		MadeBy:      actor,
	}, texttrees.Wanted(r))
	graphkit.Of(s.Server).StoreDisplayTrees(r.Context(), id, input.Description)
	core.WriteJSON(w, http.StatusCreated, answer)
}

type patchPriorityInput struct {
	Title       *string                `json:"title"`
	Description *string                `json:"description"`
	Owner       *string                `json:"owner"`
	Rank        *core.RankInput        `json:"rank"`
	Expected    *PatchPriorityExpected `json:"expected"`
	Actor       *model.Actor           `json:"actor"`
}

type PatchPriorityExpected struct {
	Title       json.RawMessage `json:"title"`
	Description json.RawMessage `json:"description"`
}

func expectedValues(name string, raw json.RawMessage) ([]string, string) {
	const refuses = "expected.%s is the %s an edit started from, a string, or a list of the strings it may go over"
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, ""
	}
	switch trimmed[0] {
	case '"':
		var one string
		if err := json.Unmarshal(trimmed, &one); err == nil {
			return []string{one}, ""
		}
	case '[':
		var elements []*string
		if err := json.Unmarshal(trimmed, &elements); err != nil {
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
	var input patchPriorityInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.patchPriorityFrom(w, r, input)
}

func (s *Server) patchPriorityFrom(w http.ResponseWriter, r *http.Request, input patchPriorityInput) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	patch := prioritystore.AttributesPatch{Description: input.Description}
	if input.Title != nil {
		title := strings.TrimSpace(pmdoc.LineFeeds(*input.Title))
		if title == "" {
			core.WriteError(w, r, apicode.PriorityInput,
				"title is required: a write renames a priority or leaves its name alone")
			return
		}
		if refusePriorityTitle(w, r, title) {
			return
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
		core.WriteError(w, r, apicode.PriorityInput, refusal)
		return
	}
	if patch == (prioritystore.AttributesPatch{}) && input.Rank == nil {
		core.WriteError(w, r, apicode.PriorityInput,
			"a write names at least one of title, description, owner and rank")
		return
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
			core.WriteError(w, r, apicode.RankInput,
				"rank names the priority this one lands above in before, the one it lands below in after, or both")
			return
		}
	}
	id := r.PathValue("id")
	ctx := r.Context()
	canFeed := s.Deps.ControllerFeedWrites && (patch.Title != nil || input.Rank != nil)
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	at := s.Clock().Now().UTC()
	if canFeed {
		if _, err := advisorystore.LockDeploymentIssueDependencies(advisorystore.Exclusive).Exec(ctx, tx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var stored prioritystore.Node
	if canFeed || len(expected) > 0 {
		stored, err = prioritystore.ReadForWrite(ctx, tx, id)
		if err != nil {
			s.RefusePriorityWrite(w, r, id, err)
			return
		}
		if refusal := priorityChangedRefusal(id, stored, expected); refusal != "" {
			core.WriteError(w, r, apicode.PriorityChanged, refusal)
			return
		}
	}
	var projects []string
	if canFeed && (input.Rank != nil || *patch.Title != stored.Attributes.Title) {
		projects, err = priorityMemberProjects(ctx, tx, id)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := core.LockPriorityFeedProjects(ctx, tx, projects); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var rank string
	if input.Rank != nil {
		rank, err = prioritystore.RankAt(ctx, tx, id, before, after)
		if err != nil {
			s.RefusePriorityWrite(w, r, id, err)
			return
		}
	}
	if err := prioritystore.SetAttributes(r.Context(), tx, id, patch, actor, at); err != nil {
		s.RefusePriorityWrite(w, r, id, err)
		return
	}
	if input.Rank != nil {
		if err := prioritystore.SetAttributes(ctx, tx, id, prioritystore.AttributesPatch{Rank: &rank}, actor, at); err != nil {
			s.RefusePriorityWrite(w, r, id, err)
			return
		}
	}
	node, held, err := prioritystore.Read(r.Context(), tx, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !held {
		core.WriteError(w, r, apicode.PriorityNotFound, fmt.Sprintf("no priority of the id %q", id))
		return
	}
	var feed core.ControllerFeed
	for _, project := range projects {
		if stored.Attributes.Title != node.Attributes.Title {
			feed.Add(project, model.ControllerFeedChange{
				Kind: "priority", Priority: id, Title: node.Attributes.Title, Field: "title",
				Before: &stored.Attributes.Title, After: &node.Attributes.Title,
			})
		}
		if stored.Attributes.Rank != node.Attributes.Rank {
			feed.Add(project, model.ControllerFeedChange{
				Kind: "priority", Priority: id, Title: node.Attributes.Title, Field: "rank",
				Before: &stored.Attributes.Rank, After: &node.Attributes.Rank,
			})
		}
	}
	event, err := s.AppendPriorityWithFeed(ctx, tx, priorityEvent(actor, id, model.PriorityChanged), &feed)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, event)
	s.PublishControllerFeed(&feed)
	answer := priorityAnswer(priorityFrom(node), texttrees.Wanted(r))
	if input.Description != nil {
		graphkit.Of(s.Server).StoreDisplayTrees(r.Context(), id, *input.Description)
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func patchExpected(input patchPriorityInput) (map[string][]string, string) {
	if input.Expected == nil {
		return nil, ""
	}
	expected := map[string][]string{}
	var refusals []string
	for _, attribute := range []struct {
		name    string
		raw     json.RawMessage
		written bool
	}{
		{prioritystore.AttributeTitle, input.Expected.Title, input.Title != nil},
		{prioritystore.AttributeDescription, input.Expected.Description, input.Description != nil},
	} {
		values, why := expectedValues(attribute.name, attribute.raw)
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

func (s *Server) deletePriority(w http.ResponseWriter, r *http.Request) {
	var input core.ActorInput
	if !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.deletePriorityAs(w, r, actor)
}

func (s *Server) deletePriorityAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	id := r.PathValue("id")
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	var feed core.ControllerFeed
	if s.Deps.ControllerFeedWrites {
		if _, err := advisorystore.LockDeploymentIssueDependencies(advisorystore.Exclusive).Exec(ctx, tx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		before, err := prioritystore.ReadForWrite(ctx, tx, id)
		if err != nil {
			s.RefusePriorityWrite(w, r, id, err)
			return
		}
		projects, err := priorityMemberProjects(ctx, tx, id)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := core.LockPriorityFeedProjects(ctx, tx, projects); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		for _, project := range projects {
			feed.Add(project, model.ControllerFeedChange{
				Kind: "priority", Priority: id, Title: before.Attributes.Title, Field: "deleted",
				Before: new(prioritystore.StateLive), After: new(prioritystore.StateGone),
			})
		}
	}
	if err := prioritystore.SetState(ctx, tx, id, prioritystore.StateGone, actor, s.Clock().Now().UTC()); err != nil {
		s.RefusePriorityWrite(w, r, id, err)
		return
	}
	event, err := s.AppendPriorityWithFeed(ctx, tx, priorityEvent(actor, id, model.PriorityDeleted), &feed)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, event)
	s.PublishControllerFeed(&feed)
	w.WriteHeader(http.StatusNoContent)
}

func priorityEvent(actor model.Actor, id, change string) model.Event {
	return model.PriorityUpdated.New(model.Event{}, actor, model.PriorityEventPayload{ID: id, Change: change})
}

// id answer (refusePriorityWrite). A priority somebody deleted still answers its history: the
func (s *Server) priorityHistory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	_, held, err := prioritystore.Read(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !held {
		core.WriteError(w, r, apicode.PriorityNotFound, fmt.Sprintf("no priority of the id %q", id))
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
	core.WriteJSON(w, http.StatusOK, acts)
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

// refusePriorityWrite is the answer a store refusal gives a caller: an id no row carries and an
func (s *Server) RefusePriorityWrite(w http.ResponseWriter, r *http.Request, id string, err error) {
	switch {
	case errors.Is(err, prioritystore.ErrNoPriority):
		core.WriteError(w, r, apicode.PriorityNotFound, fmt.Sprintf("no priority of the id %q", id))
	case errors.Is(err, prioritystore.ErrRankNeighbor):
		core.WriteError(w, r, apicode.RankInput, err.Error())
	default:
		s.WriteHandlerError(w, r, err)
	}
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

func (EveryKeyIsAnIssue) Questions() (map[string]text.Ref, error) { return nil, nil }

func (EveryKeyIsAnIssue) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }
