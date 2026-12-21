package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type planUpdateInput struct {
	Note    *string          `json:"note" required:"true"`
	Changes []planItemChange `json:"changes" required:"true"`
}

type planItemChange struct {
	ItemID        string                 `json:"item_id,omitempty"`
	BlockID       string                 `json:"block_id,omitempty"`
	Revision      int64                  `json:"revision"`
	State         *docs.OwnerItemState   `json:"state,omitempty" enum:"open,waiting,done,dropped"`
	HolderSession *string                `json:"holder_session,omitempty"`
	WaitsOn       *docs.OwnerItemWait    `json:"waits_on,omitempty"`
	CheckAt       *time.Time             `json:"check_at,omitempty"`
	EvidenceURL   *string                `json:"evidence_url,omitempty"`
	Reason        *string                `json:"reason,omitempty"`
	DecidedBy     *docs.OwnerItemRequest `json:"decided_by,omitempty"`
	RequestedBy   *docs.OwnerItemRequest `json:"requested_by,omitempty"`
}

type planUpdateChange struct {
	ItemID   string         `json:"item_id"`
	Revision int64          `json:"revision"`
	From     docs.OwnerItem `json:"from"`
	To       docs.OwnerItem `json:"to"`
}

type planUpdatePayload struct {
	Note    string             `json:"note"`
	Changes []planUpdateChange `json:"changes"`
}

type planUpdateResult struct {
	Event model.Event `json:"event"`
}

type planItemWriter struct {
	Actor   model.Actor
	Session string
	All     bool
}

func (s *server) postPlanUpdate(w http.ResponseWriter, r *http.Request) {
	var input planUpdateInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Note == nil || utf8.RuneCountInString(*input.Note) > 500 || len(input.Changes) == 0 {
		writeError(w, r, apicode.PlanUpdateInput, "send a note of at most 500 characters and at least one item change")
		return
	}
	if key, present, _ := requestKeyHeader(r); !present || key == "" {
		writeError(w, r, apicode.PlanUpdateInput, "send an Idempotency-Key so a retry does not write a second check-in")
		return
	}
	writer, ok := s.planUpdateActor(w, r)
	if !ok {
		return
	}
	result, err := s.writePlanUpdate(r, writer, input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, planUpdateResult{Event: result})
}

func (s *server) planUpdateActor(w http.ResponseWriter, r *http.Request) (planItemWriter, bool) {
	session, proved := s.callerSession(r)
	if s.callerHoldsScope(r, model.ScopePerson) {
		actor, ok := s.actingPerson(w, r)
		return planItemWriter{Actor: actor, Session: session, All: true}, ok
	}
	if !proved || s.callerHoldsScope(r, model.ScopeLegionStatus) {
		writeError(w, r, apicode.PlanItemWriter, "a plan check-in requires a person's credential or a proven owner session")
		return planItemWriter{}, false
	}
	actor, ok := s.requireActor(w, r, nil)
	return planItemWriter{Actor: actor, Session: session}, ok
}

func (s *server) writePlanUpdate(r *http.Request, writer planItemWriter, input planUpdateInput) (model.Event, error) {
	ctx, issue := r.Context(), r.PathValue("key")
	tx, err := s.begin(ctx)
	if err != nil {
		return model.Event{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := s.lockIssue(ctx, tx, issue); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.Event{}, errorf(apicode.IssueNotFound, "no issue %s", issue)
		}
		return model.Event{}, err
	}
	if !writer.All {
		role, err := heldRole(ctx, tx, issue, writer.Session)
		if err != nil {
			return model.Event{}, err
		}
		writer.All = role == "architect"
	}
	_, versions, err := selectedItemPlan(ctx, tx, issue)
	if err != nil {
		return model.Event{}, err
	}
	selected := itemPlan(versions)
	if _, err := docs.SyncOwnerItems(ctx, tx, issue, selected); err != nil {
		return model.Event{}, err
	}
	items, err := docs.ReadOwnerItems(ctx, tx, issue)
	if err != nil {
		return model.Event{}, err
	}
	type itemSelector struct {
		id      string
		byBlock bool
	}
	lookup := make(map[itemSelector]int, len(items)*2)
	for index, item := range items {
		lookup[itemSelector{id: item.ItemID}] = index
		lookup[itemSelector{id: item.BlockID, byBlock: true}] = index
	}
	legion := legionItemIDs(selected)
	seen := make(map[string]bool, len(input.Changes))
	payload := planUpdatePayload{Note: *input.Note, Changes: make([]planUpdateChange, 0, len(input.Changes))}
	viewer, _, err := s.optionalActor(r)
	if err != nil {
		return model.Event{}, err
	}
	now := s.clock().Now().UTC().Truncate(time.Microsecond)
	for _, change := range input.Changes {
		if (change.ItemID == "") == (change.BlockID == "") || change.Revision < 1 {
			return model.Event{}, errorf(apicode.PlanUpdateInput, "each change must name exactly one item_id or block_id and a positive revision")
		}
		if legion[change.BlockID] != "" || (change.ItemID != "" && hasLegionItemID(legion, change.ItemID)) {
			return model.Event{}, errorf(apicode.PlanItemLegion, "Legion records the state of its own tasks")
		}
		selector := itemSelector{id: change.ItemID}
		if change.BlockID != "" {
			selector = itemSelector{id: change.BlockID, byBlock: true}
		}
		index, ok := lookup[selector]
		if !ok {
			return model.Event{}, errorf(apicode.PlanItemRevision, "the issue no longer holds this item; read its items and retry")
		}
		previous := items[index]
		if legion[previous.BlockID] != "" {
			return model.Event{}, errorf(apicode.PlanItemLegion, "Legion records the state of its own tasks")
		}
		if seen[previous.ItemID] {
			return model.Event{}, errorf(apicode.PlanUpdateInput, "a check-in can change an item only once")
		}
		seen[previous.ItemID] = true
		if !writer.All && previous.HolderSession != "" && previous.HolderSession != writer.Session {
			return model.Event{}, errorf(apicode.PlanItemWriter, "only the item holder, the architect or a person can change this item")
		}
		if previous.Revision != change.Revision {
			return model.Event{}, errorf(apicode.PlanItemRevision, "the item's revision changed; read its current revision and retry")
		}
		next, err := s.changedOwnerItem(ctx, tx, viewer, writer, previous, change, now)
		if err != nil {
			return model.Event{}, err
		}
		payload.Changes = append(payload.Changes, planUpdateChange{ItemID: next.ItemID, Revision: next.Revision, From: previous, To: next})
	}
	for _, change := range payload.Changes {
		saved, err := docs.SaveOwnerItem(ctx, tx, change.To, change.From.Revision)
		if err != nil {
			return model.Event{}, err
		}
		if !saved {
			return model.Event{}, errorf(apicode.PlanItemRevision, "the item's revision changed; read its current revision and retry")
		}
	}
	event, err := s.appendEvent(ctx, tx, model.Event{IssueKey: &issue, Type: "plan.updated", Actor: writer.Actor, Payload: payload})
	if err != nil {
		return model.Event{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.Event{}, err
	}
	s.publish(ctx, event)
	return event, nil
}

func hasLegionItemID(legion map[string]string, itemID string) bool {
	_, task, ok := strings.Cut(itemID, "/")
	return ok && legion[task] == itemID
}

func (s *server) changedOwnerItem(ctx context.Context, tx pgx.Tx, viewer model.Actor, writer planItemWriter, previous docs.OwnerItem, change planItemChange, now time.Time) (docs.OwnerItem, error) {
	next := previous
	if change.State != nil {
		next.State = *change.State
	}
	if !writer.All && next.HolderSession == "" {
		if change.HolderSession != nil && *change.HolderSession != writer.Session {
			return docs.OwnerItem{}, errorf(apicode.PlanItemWriter, "an unheld item can only be taken by the writing session")
		}
		next.HolderSession = writer.Session
	}
	if change.HolderSession != nil {
		next.HolderSession = *change.HolderSession
		if next.HolderSession != "" && !text.IsSessionID(next.HolderSession) {
			return docs.OwnerItem{}, errorf(apicode.PlanUpdateInput, "holder_session is not a session ID")
		}
	}
	if change.WaitsOn != nil {
		wait := *change.WaitsOn
		ref, err := s.planWaitRef(ctx, tx, viewer, wait.Kind, wait.Ref)
		if err != nil {
			return docs.OwnerItem{}, err
		}
		wait.Ref = ref
		next.WaitsOn = &wait
	}
	if change.CheckAt != nil {
		at := change.CheckAt.UTC().Truncate(time.Microsecond)
		next.CheckAt = &at
	}
	if change.EvidenceURL != nil {
		next.EvidenceURL = *change.EvidenceURL
	}
	if change.Reason != nil {
		next.Reason = *change.Reason
	}
	if change.DecidedBy != nil {
		next.DecidedBy = &docs.OwnerItemDecision{Person: model.CanonicalLogin(change.DecidedBy.Person), Link: change.DecidedBy.Link}
	}
	if change.RequestedBy != nil {
		request := *change.RequestedBy
		request.Person = model.CanonicalLogin(request.Person)
		if request.Person == "" || !planItemLink(request.Link) {
			return docs.OwnerItem{}, errorf(apicode.PlanUpdateInput, "requested_by needs a person and a link to their request")
		}
		next.RequestedBy = &request
	}
	if next.State != docs.OwnerItemWaiting {
		if change.WaitsOn != nil || change.CheckAt != nil {
			return docs.OwnerItem{}, errorf(apicode.PlanUpdateInput, "waits_on and check_at are only for waiting items")
		}
		next.WaitsOn, next.CheckAt = nil, nil
	}
	if next.State != docs.OwnerItemDone {
		if change.EvidenceURL != nil {
			return docs.OwnerItem{}, errorf(apicode.PlanUpdateInput, "evidence_url is only for done items")
		}
		next.EvidenceURL = ""
	}
	if next.State != docs.OwnerItemDropped {
		if change.Reason != nil || change.DecidedBy != nil {
			return docs.OwnerItem{}, errorf(apicode.PlanUpdateInput, "reason and decided_by are only for dropped items")
		}
		next.Reason, next.DecidedBy = "", nil
	}
	switch next.State {
	case docs.OwnerItemOpen:
	case docs.OwnerItemWaiting:
		if next.WaitsOn == nil || next.CheckAt == nil || next.CheckAt.IsZero() || next.CheckAt.After(now.Add(24*time.Hour)) {
			return docs.OwnerItem{}, errorf(apicode.PlanUpdateInput, "a waiting item needs waits_on and a check_at no more than 24 hours ahead")
		}
	case docs.OwnerItemDone:
		if !planItemLink(next.EvidenceURL) {
			return docs.OwnerItem{}, errorf(apicode.PlanUpdateInput, "a done item needs a link to its evidence")
		}
	case docs.OwnerItemDropped:
		if strings.TrimSpace(next.Reason) == "" || next.DecidedBy == nil || next.DecidedBy.Person == "" || !planItemLink(next.DecidedBy.Link) {
			return docs.OwnerItem{}, errorf(apicode.PlanUpdateInput, "a dropped item needs a reason, a decider and a link to the decision")
		}
		if change.DecidedBy != nil || change.RequestedBy != nil {
			decision := *next.DecidedBy
			decision.Confirmed = false
			if next.RequestedBy != nil && decision.Person == next.RequestedBy.Person {
				confirmed, err := s.planDecisionAuthored(ctx, tx, viewer, decision)
				if err != nil {
					return docs.OwnerItem{}, err
				}
				decision.Confirmed = confirmed
			}
			next.DecidedBy = &decision
		}
	default:
		return docs.OwnerItem{}, errorf(apicode.PlanUpdateInput, "state must be open, waiting, done or dropped")
	}
	next.Revision++
	next.UpdatedAt = now
	next.UpdatedBy = writer.Actor
	return next, nil
}

func planItemLink(link string) bool {
	parsed, err := url.Parse(link)
	return err == nil && parsed.Host != "" && parsed.User == nil &&
		(parsed.Scheme == "https" || parsed.Scheme == "http" || parsed.Scheme == "dispatch")
}

func (s *server) planWaitRef(ctx context.Context, tx pgx.Tx, viewer model.Actor, kind docs.OwnerItemWaitKind, raw string) (string, error) {
	value := strings.TrimSpace(raw)
	switch kind {
	case docs.OwnerItemWaitTime:
		if value == "" {
			return "", nil
		}
	case docs.OwnerItemWaitAsk:
		if id, err := uuid.Parse(value); err == nil {
			return id.String(), nil
		}
		if ref, ok := text.ParseRef(value, s.deps.Origins); ok && ref.Kind == "ask" {
			id, err := s.planItemRecordID(ctx, tx, viewer, ref)
			if err != nil || id != "" {
				return id, err
			}
		}
	case docs.OwnerItemWaitIssue:
		if ref, ok := text.ParseRef(value, s.deps.Origins); ok && ref.Kind == "issue" {
			value = ref.ID
		}
		if key := strings.ToUpper(value); text.IsIssueKey(key) {
			return key, nil
		}
	case docs.OwnerItemWaitPullRequest:
		if link, err := url.Parse(value); err == nil && strings.EqualFold(link.Host, "github.com") && link.Scheme == "https" && link.User == nil {
			path := strings.Split(strings.Trim(link.Path, "/"), "/")
			if len(path) == 4 && path[2] == "pull" {
				value = path[0] + "/" + path[1] + "#" + path[3]
			}
		}
		if repo, number, ok := refs.ParseExternalRef(value); ok {
			if owner, name, err := refs.SplitGitHubRepo(repo); err == nil {
				if _, err := strconv.ParseInt(number, 10, 64); err == nil {
					return owner + "/" + name + "#" + number, nil
				}
			}
		}
	}
	return "", errorf(apicode.PlanUpdateInput, "waits_on must name an ask, issue or pull request, or use check_at alone for a time wait")
}

func (s *server) planDecisionAuthored(ctx context.Context, tx pgx.Tx, viewer model.Actor, decision docs.OwnerItemDecision) (bool, error) {
	ref, ok := text.ParseRef(decision.Link, s.deps.Origins)
	if !ok {
		return false, nil
	}
	visibility, err := access.Resolve(ctx, tx, viewer)
	if err != nil {
		return false, err
	}
	if ref.Kind == "ask" || ref.Kind == "comment" || ref.Kind == "message" {
		id, err := s.planItemRecordID(ctx, tx, viewer, ref)
		if err != nil || id == "" {
			return false, err
		}
		ref.ID = id
	}
	target, ok := refs.TargetOf(ref)
	if !ok {
		return false, nil
	}
	node, found, err := refs.Node(ctx, tx, viewer, target.Kind, target.ID, target.Kind == "artifact")
	if err != nil || !found || node.DeletedAt != nil || node.Project == "" || !viewerReads(visibility, node.Project) ||
		(ref.IssueKey != "" && (node.IssueKey == nil || *node.IssueKey != ref.IssueKey)) {
		return false, err
	}
	if node.Kind == "ask" {
		var yes bool
		err := tx.QueryRow(ctx, `select coalesce((`+asks.NodeAnswererOf("a")+`) = $2, false) from asks a where a.id = $1`, node.ID, decision.Person).Scan(&yes)
		if err != nil {
			return false, fmt.Errorf("read the decision's answerer: %w", err)
		}
		return yes, nil
	}
	authors := node.MadeBy
	switch {
	case ref.Kind == "artifact":
		version, valid := ref.ArtifactVersion(decision.Link)
		if !valid || !fitsIntegerColumn(version) || node.Kind != "artifact" {
			return false, nil
		}
		authors, err = s.planArtifactDecisionAuthors(ctx, tx, node.ID, version)
	case ref.Kind == "block" && ref.Item == "" && ref.Pin != 0:
		// The historical block read has text, not provenance for that text.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(authors) != 1 {
		return false, nil
	}
	author := authors[0]
	return author.Kind == "user" && author.Proven && model.CanonicalLogin(author.ID) == decision.Person, nil
}

func (s *server) planArtifactDecisionAuthors(ctx context.Context, tx pgx.Tx, id string, version int) ([]model.Actor, error) {
	var authors []model.Actor
	var document bool
	var err error
	if version != 0 {
		err = tx.QueryRow(ctx, `select authors from artifact_versions where artifact_id = $1 and number = $2`, id, version).Scan(&authors)
	} else {
		err = tx.QueryRow(ctx, `
			select number, authors, markdown is not null
			from artifact_versions where artifact_id = $1 order by number desc limit 1
		`, id).Scan(&version, &authors, &document)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the decision's version authors: %w", err)
	}
	if document {
		// The check-in already holds the shared connection and issue lock. Read room
		// text without ask enrichment or waiting for recovery, then match on tx.
		current, err := s.deps.Docs.Text(docs.WithoutRecoveryWait(ctx), id)
		if errors.Is(err, docs.ErrServiceUnavailable) || errors.Is(err, docs.ErrDocumentUnloadable) || errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var matches bool
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from artifact_versions where artifact_id = $1 and number = $2 and markdown = $3
		)`, id, version, current).Scan(&matches); err != nil {
			return nil, fmt.Errorf("match live decision text to its version: %w", err)
		}
		if !matches {
			return nil, nil
		}
	}
	return authors, nil
}

func (s *server) planItemRecordID(ctx context.Context, tx pgx.Tx, viewer model.Actor, ref text.Ref) (string, error) {
	if id, err := uuid.Parse(ref.ID); err == nil {
		return id.String(), nil
	}
	visibility, err := access.Resolve(ctx, tx, viewer)
	if err != nil {
		return "", err
	}
	scope := refs.Scope{IssueKey: ref.IssueKey}
	if ref.Document != "" {
		scope.Document = ref.Project + "/" + ref.Document
	}
	candidate, err := refs.ResolvePrefix(ctx, tx, viewer, ref.Kind, scope, ref.ID, refs.Viewer{Origins: s.deps.Origins, Projects: visibility})
	var ambiguous *refs.ErrPrefixAmbiguous
	if errors.Is(err, pgx.ErrNoRows) || errors.As(err, &ambiguous) {
		return "", nil
	}
	return candidate.ID, err
}
