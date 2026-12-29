package api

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
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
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
	case id == noAdvancesFilter:
		return fmt.Sprintf("%q is no priority id: the issue listing reads advances=%s as the work under no priority, so no filter could ask for the work under a priority of that id",
			id, noAdvancesFilter)
	case id == anyAdvancesFilter:
		return fmt.Sprintf("%q is no priority id: the issue listing reads advances=%s as the work under any priority, so no filter could ask for the work under a priority of that id",
			id, anyAdvancesFilter)
	}
	return ""
}

// refusePriorityTitle refuses a title longer than an issue title may be, counted as an issue
func refusePriorityTitle(w http.ResponseWriter, r *http.Request, title string) bool {
	length := text.Units16(title)
	if length <= contracts.IssueTitleMax {
		return false
	}
	writeError(w, r, apicode.PriorityInput, fmt.Sprintf(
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
	shapeBuilt(trees, func(reader *displayTreeReader) {
		reader.textExact(&priority.DescriptionTree, &priority.DescriptionTreeExact, priority.Description)
	})
	return priority
}

func (s *server) readPriorityTrees(r *http.Request, rows []displaymodel.PriorityRow) {
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	for index := range rows {
		row := &rows[index]
		reader.textExact(&row.DescriptionTree, &row.DescriptionTreeExact, row.Description)
	}
	reader.resolve()
}

func (s *server) readPriorityReferences(r *http.Request, rows []displaymodel.PriorityRow) {
	if !wantsDisplayTrees(r) {
		return
	}
	cited := make([][]string, len(rows))
	at := make(map[string]int)
	var distinct []string
	for index := range rows {
		references, err := descriptionReferences(rows[index].Description, s.deps.Origins)
		if err != nil {
			s.log().Warn("dispatch: the priorities read names no reference of a description it could not read",
				"priority", rows[index].ID, "error", err)
			continue
		}
		cited[index] = references
		for _, reference := range references {
			if _, seen := at[reference]; !seen && len(distinct) < referenceTargetsMax {
				at[reference] = len(distinct)
				distinct = append(distinct, reference)
			}
		}
	}
	if len(distinct) == 0 {
		return
	}
	var answers []displaymodel.ReferenceTarget
	actor, _, ok := admittedCallerOf(r)
	err := errNoAdmittedCaller
	if ok {
		trees := s.readDisplayTrees(r.Context(), true)
		if answers, err = s.referenceTargets(r.Context(), actor, actor.Reader(), distinct, trees); err == nil {
			trees.resolve()
		}
	}
	if err != nil {
		s.log().Warn("dispatch: the priorities read names no reference, since it could not resolve them", "error", err)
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
	located, err := mentions.Mentions(description, origins, everyKeyIsAnIssue{})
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
		if _, err := parseRequestRef(reference, origins); err != nil {
			continue
		}
		references = append(references, reference)
	}
	return references, nil
}

type everyKeyIsAnIssue struct{}

func (everyKeyIsAnIssue) Issues(keys []string) (map[string]bool, error) {
	issues := make(map[string]bool, len(keys))
	for _, key := range keys {
		issues[key] = true
	}
	return issues, nil
}

func (everyKeyIsAnIssue) Questions() (map[string]text.Ref, error) { return nil, nil }

func (everyKeyIsAnIssue) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }

func (s *server) listPriorities(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	projects := make([]string, 0, len(query["project"]))
	for _, project := range query["project"] {
		if named := strings.TrimSpace(project); named != "" {
			projects = append(projects, named)
		}
	}
	summary := query.Get("summary") == "true"
	accesslog.NotePrioritiesForm(r.Context(), accesslog.PrioritiesV1, accesslog.PrioritiesForm(summary))
	body, _, err := s.readPriorities(r.Context(), projects, summary)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.readPriorityTrees(r, body.Priorities)
	s.readPriorityReferences(r, body.Priorities)
	WriteJSON(w, http.StatusOK, body)
}

type createPriorityInput struct {
	ID string `json:"id"`
	// contracts.IssueTitleMax UTF-16 units, as an issue title is (refusePriorityTitle).
	Title       string       `json:"title" required:"true"`
	Description string       `json:"description"`
	Owner       string       `json:"owner"`
	Actor       *model.Actor `json:"actor"`
}

func (s *server) createPriority(w http.ResponseWriter, r *http.Request) {
	var input createPriorityInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.createPriorityFrom(w, r, input)
}

func (s *server) createPriorityFrom(w http.ResponseWriter, r *http.Request, input createPriorityInput) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	input.Description = pmdoc.LineFeeds(input.Description)
	input.Title = strings.TrimSpace(pmdoc.LineFeeds(input.Title))
	if input.Title == "" {
		writeError(w, r, apicode.PriorityInput, "title is required")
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
		writeError(w, r, apicode.PriorityInput, refusal)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	order, err := prioritystore.RankAt(r.Context(), tx, id, "", "")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	at := s.clock().Now().UTC()
	values := prioritystore.Attributes{
		Title:       input.Title,
		Description: input.Description,
		Owner:       input.Owner,
		Rank:        order,
	}
	if err := prioritystore.Create(r.Context(), tx, id, values, actor, at); err != nil {
		if errors.Is(err, prioritystore.ErrPriorityExists) {
			writeError(w, r, apicode.PriorityExists,
				fmt.Sprintf("a priority with the id %q is already written", id))
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.appendEvent(r.Context(), tx, priorityEvent(actor, id, model.PriorityCreated))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	answer := priorityAnswer(displaymodel.Priority{
		ID:          id,
		Title:       input.Title,
		Description: input.Description,
		Owner:       input.Owner,
		Rank:        order,
		State:       prioritystore.StateLive,
		MadeAt:      at,
		MadeBy:      actor,
	}, wantsDisplayTrees(r))
	s.storeDisplayTrees(r.Context(), id, input.Description)
	WriteJSON(w, http.StatusCreated, answer)
}

type patchPriorityInput struct {
	Title       *string                `json:"title"`
	Description *string                `json:"description"`
	Owner       *string                `json:"owner"`
	Rank        *rankInput             `json:"rank"`
	Expected    *patchPriorityExpected `json:"expected"`
	Actor       *model.Actor           `json:"actor"`
}

type patchPriorityExpected struct {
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

func (s *server) patchPriority(w http.ResponseWriter, r *http.Request) {
	var input patchPriorityInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.patchPriorityFrom(w, r, input)
}

func (s *server) patchPriorityFrom(w http.ResponseWriter, r *http.Request, input patchPriorityInput) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	patch := prioritystore.AttributesPatch{Description: input.Description}
	if input.Title != nil {
		title := strings.TrimSpace(pmdoc.LineFeeds(*input.Title))
		if title == "" {
			writeError(w, r, apicode.PriorityInput,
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
		writeError(w, r, apicode.PriorityInput, refusal)
		return
	}
	if patch == (prioritystore.AttributesPatch{}) && input.Rank == nil {
		writeError(w, r, apicode.PriorityInput,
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
			writeError(w, r, apicode.RankInput,
				"rank names the priority this one lands above in before, the one it lands below in after, or both")
			return
		}
	}
	id := r.PathValue("id")
	ctx := r.Context()
	canFeed := s.deps.ControllerFeedWrites && (patch.Title != nil || input.Rank != nil)
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	at := s.clock().Now().UTC()
	if canFeed {
		if err := lockDeploymentIssueDependencies(ctx, tx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	var stored prioritystore.Node
	if canFeed || len(expected) > 0 {
		stored, err = prioritystore.ReadForWrite(ctx, tx, id)
		if err != nil {
			s.refusePriorityWrite(w, r, id, err)
			return
		}
		if refusal := priorityChangedRefusal(id, stored, expected); refusal != "" {
			writeError(w, r, apicode.PriorityChanged, refusal)
			return
		}
	}
	var projects []string
	if canFeed && (input.Rank != nil || *patch.Title != stored.Attributes.Title) {
		projects, err = priorityMemberProjects(ctx, tx, id)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := lockPriorityFeedProjects(ctx, tx, projects); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	var rank string
	if input.Rank != nil {
		rank, err = prioritystore.RankAt(ctx, tx, id, before, after)
		if err != nil {
			s.refusePriorityWrite(w, r, id, err)
			return
		}
	}
	if err := prioritystore.SetAttributes(r.Context(), tx, id, patch, actor, at); err != nil {
		s.refusePriorityWrite(w, r, id, err)
		return
	}
	if input.Rank != nil {
		if err := prioritystore.SetAttributes(ctx, tx, id, prioritystore.AttributesPatch{Rank: &rank}, actor, at); err != nil {
			s.refusePriorityWrite(w, r, id, err)
			return
		}
	}
	node, held, err := prioritystore.Read(r.Context(), tx, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !held {
		writeError(w, r, apicode.PriorityNotFound, fmt.Sprintf("no priority of the id %q", id))
		return
	}
	var feed controllerFeed
	for _, project := range projects {
		if stored.Attributes.Title != node.Attributes.Title {
			feed.add(project, model.ControllerFeedChange{
				Kind: "priority", Priority: id, Title: node.Attributes.Title, Field: "title",
				Before: &stored.Attributes.Title, After: &node.Attributes.Title,
			})
		}
		if stored.Attributes.Rank != node.Attributes.Rank {
			feed.add(project, model.ControllerFeedChange{
				Kind: "priority", Priority: id, Title: node.Attributes.Title, Field: "rank",
				Before: &stored.Attributes.Rank, After: &node.Attributes.Rank,
			})
		}
	}
	event, err := s.appendPriorityWithFeed(ctx, tx, priorityEvent(actor, id, model.PriorityChanged), &feed)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	s.publishControllerFeed(feed.written)
	answer := priorityAnswer(priorityFrom(node), wantsDisplayTrees(r))
	if input.Description != nil {
		s.storeDisplayTrees(r.Context(), id, *input.Description)
	}
	WriteJSON(w, http.StatusOK, answer)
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

func (s *server) deletePriority(w http.ResponseWriter, r *http.Request) {
	var input actorInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.deletePriorityAs(w, r, actor)
}

func (s *server) deletePriorityAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	id := r.PathValue("id")
	ctx := r.Context()
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	var feed controllerFeed
	if s.deps.ControllerFeedWrites {
		if err := lockDeploymentIssueDependencies(ctx, tx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		before, err := prioritystore.ReadForWrite(ctx, tx, id)
		if err != nil {
			s.refusePriorityWrite(w, r, id, err)
			return
		}
		projects, err := priorityMemberProjects(ctx, tx, id)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := lockPriorityFeedProjects(ctx, tx, projects); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		for _, project := range projects {
			feed.add(project, model.ControllerFeedChange{
				Kind: "priority", Priority: id, Title: before.Attributes.Title, Field: "deleted",
				Before: new(prioritystore.StateLive), After: new(prioritystore.StateGone),
			})
		}
	}
	if err := prioritystore.SetState(r.Context(), tx, id, prioritystore.StateGone, actor, s.clock().Now().UTC()); err != nil {
		s.refusePriorityWrite(w, r, id, err)
		return
	}
	event, err := s.appendPriorityWithFeed(ctx, tx, priorityEvent(actor, id, model.PriorityDeleted), &feed)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	s.publishControllerFeed(feed.written)
	w.WriteHeader(http.StatusNoContent)
}

func priorityEvent(actor model.Actor, id, change string) model.Event {
	return model.Event{
		Type:    "priority.updated",
		Actor:   actor,
		Payload: model.PriorityEventPayload{ID: id, Change: change},
	}
}

// id answer (refusePriorityWrite). A priority somebody deleted still answers its history: the
func (s *server) priorityHistory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	_, held, err := prioritystore.Read(r.Context(), s.deps.Store.Pool, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !held {
		writeError(w, r, apicode.PriorityNotFound, fmt.Sprintf("no priority of the id %q", id))
		return
	}
	acts, err := priorityActsOf(r.Context(), s.deps.Store.Pool, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	shapePriorityActs(reader, acts)
	reader.resolve()
	WriteJSON(w, http.StatusOK, acts)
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
	return acts, nil
}

func shapePriorityActs(reader *displayTreeReader, acts []displaymodel.PriorityAct) {
	for index := range acts {
		if acts[index].Field == prioritystore.AttributeDescription {
			reader.text(&acts[index].ValueTree, acts[index].Value)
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
func (s *server) refusePriorityWrite(w http.ResponseWriter, r *http.Request, id string, err error) {
	switch {
	case errors.Is(err, prioritystore.ErrNoPriority):
		writeError(w, r, apicode.PriorityNotFound, fmt.Sprintf("no priority of the id %q", id))
	case errors.Is(err, prioritystore.ErrRankNeighbor):
		writeError(w, r, apicode.RankInput, err.Error())
	default:
		s.writeHandlerError(w, r, err)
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
	if id == noAdvancesFilter || id == anyAdvancesFilter {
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
