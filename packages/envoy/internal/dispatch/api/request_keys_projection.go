package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type keyedAnswerProjection struct {
	server *server
	ctx    context.Context
	seen   map[[2]string]bool
}

func (s *server) projectKeyedAnswer(ctx context.Context, body []byte) ([]byte, bool, error) {
	if len(body) == 0 || !viewerHidesRows(ctx) {
		return body, false, nil
	}
	if access.SeesEveryRow(viewerFrom(ctx)) {
		return body, false, nil
	}
	if trimmed := bytes.TrimSpace(body); !bytes.HasPrefix(trimmed, []byte("{")) && !bytes.HasPrefix(trimmed, []byte("[")) {
		return body, false, nil
	}
	redacted, hidden, err := s.redactHiddenActors(ctx, body)
	if err != nil {
		return nil, false, fmt.Errorf("project a kept answer: %w", err)
	}
	projection := keyedAnswerProjection{server: s, ctx: ctx, seen: make(map[[2]string]bool)}
	projected, changed, _, err := projection.value(redacted, "", true)
	if err != nil {
		return nil, false, err
	}
	projected, withheld, err := s.projectKeyedSessions(ctx, projected)
	return projected, hidden || changed || withheld, err
}

func (s *server) projectKeyedSessions(ctx context.Context, body []byte) ([]byte, bool, error) {
	route, mounted := mountedRoute(ctx)
	if !mounted {
		return body, false, nil
	}
	switch route.Shape.Response.(type) {
	case projectControllerRecord:
		return s.projectKeyedController(ctx, body)
	case model.StepRecord:
		return s.projectKeyedStep(ctx, body)
	case issueRoleHolders, issueRoleHolderSet:
	default:
		return body, false, nil
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
		return body, false, err
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, false, fmt.Errorf("read a kept role-holder answer: %w", err)
	}
	raw, present := answer["holders"]
	if !present {
		return body, false, nil
	}
	var holders []json.RawMessage
	if err := json.Unmarshal(raw, &holders); err != nil {
		return nil, false, fmt.Errorf("read the holders of a kept answer: %w", err)
	}
	sessions := make([]string, len(holders))
	for index, encoded := range holders {
		var holder issueRoleHolder
		if err := json.Unmarshal(encoded, &holder); err != nil {
			return nil, false, fmt.Errorf("read a holder of a kept answer: %w", err)
		}
		sessions[index] = holder.Session
	}
	seen, err := s.sessionsInList(ctx, sessions, viewer)
	if err != nil {
		return nil, false, err
	}
	visible := make([]json.RawMessage, 0, len(holders))
	for index, encoded := range holders {
		if seen[sessions[index]] {
			visible = append(visible, encoded)
		}
	}
	if len(visible) == len(holders) {
		return body, false, nil
	}
	if answer["holders"], err = json.Marshal(visible); err != nil {
		return nil, false, err
	}
	projected, err := json.Marshal(answer)
	return projected, true, err
}

func (s *server) projectKeyedStep(ctx context.Context, body []byte) ([]byte, bool, error) {
	var answer map[string]json.RawMessage
	var session string
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, false, fmt.Errorf("read a kept step answer: %w", err)
	}
	if json.Unmarshal(answer["session"], &session) != nil || session == "" {
		return body, false, nil
	}
	shown, err := s.shownSessions(ctx, []string{session})
	if err != nil || shown(session) {
		return body, false, err
	}
	answer["session"] = json.RawMessage(`""`)
	projected, err := json.Marshal(answer)
	return projected, true, err
}

func (p *keyedAnswerProjection) visible(relation, id string) (bool, error) {
	if relation == "" || id == "" {
		return true, nil
	}
	identity := [2]string{relation, id}
	if visible, found := p.seen[identity]; found {
		return visible, nil
	}
	visible, err := keyedSourceExists(p.ctx, p.server.deps.Store.Pool, relation, id)
	if err != nil {
		return false, fmt.Errorf("project a source in a kept answer: %w", err)
	}
	p.seen[identity] = visible
	return visible, nil
}

func (p *keyedAnswerProjection) value(raw json.RawMessage, field string, root bool) (json.RawMessage, bool, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return raw, false, false, nil
	}
	switch trimmed[0] {
	case '[':
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return raw, false, false, nil
		}
		kept := make([]json.RawMessage, 0, len(items))
		changed := false
		for _, item := range items {
			fresh, edited, hidden, err := p.value(item, field, false)
			if err != nil {
				return nil, false, false, err
			}
			changed = changed || edited || hidden
			if !hidden {
				kept = append(kept, fresh)
			}
		}
		if !changed {
			return raw, false, false, nil
		}
		encoded, err := json.Marshal(kept)
		return encoded, true, false, err
	case '{':
		var object map[string]json.RawMessage
		if json.Unmarshal(raw, &object) != nil {
			return raw, false, false, nil
		}
		text := func(name string) string {
			var value string
			_ = json.Unmarshal(object[name], &value)
			return value
		}
		if !root {
			relation, id := "", text("id")
			switch field {
			case "your_open_asks", "declined_asks", "asks":
				relation = "asks"
			case "title_matches", "likely_duplicate", "duplicate":
				relation, id = "issues", text("key")
			}
			switch text("kind") {
			case "ask", "comment", "message":
				relation = text("kind") + "s"
			case "issue":
				relation, id = "issues", text("key")
				if id == "" {
					id = text("id")
				}
			case "document", "document_block":
				relation = "artifacts"
				id, _, _ = strings.Cut(id, "#")
			}
			if field == "owner" && relation != "" {
				visible, err := p.visible(relation, id)
				return raw, false, !visible, err
			}
			if relation == "" && searchIssueKeyPattern.MatchString(text("key")) {
				relation, id = "issues", text("key")
			}
			identities := [][2]string{{relation, id}, {"asks", text("ask_id")}, {"comments", text("comment_id")},
				{"messages", text("message_id")}, {"artifacts", text("artifact_id")}, {"issues", text("issue_key")}}
			if owner, ok := object["owner"]; ok && len(owner) > 0 && owner[0] == '{' {
				_, _, hidden, err := p.value(owner, "owner", false)
				if err != nil || hidden {
					return nil, false, hidden, err
				}
			}
			if project := text("project"); project != "" && text("kind") != "project" {
				identities = append(identities, [2]string{"projects", project})
			}
			for _, identity := range identities {
				visible, err := p.visible(identity[0], identity[1])
				if err != nil || !visible {
					return nil, false, !visible, err
				}
			}
		}
		changed, err := p.attempt(object)
		if err != nil {
			return nil, false, false, err
		}
		if field == "superseded_approval" {
			hidden, err := p.hiddenApprover(text("approved_by"))
			if err != nil {
				return nil, false, false, err
			}
			if hidden {
				object["approved_by"] = json.RawMessage(`"` + contracts.DispatchHiddenWorkflowActorID + `"`)
				changed = true
			}
		}
		if versions, found := object["versions"]; found && text("id") != "" && (object["slug"] != nil || object["kind"] != nil) {
			fresh, edited, err := p.versions(text("id"), versions)
			if err != nil {
				return nil, false, false, err
			}
			if edited {
				object["versions"] = fresh
				changed = true
			}
		}
		if prior, found := object["version_count"]; found && text("id") != "" {
			var count int
			if artifact, addressed := postgresUUID(text("id")); addressed {
				if err := p.server.deps.Store.Pool.QueryRow(p.ctx, `select count(*) from artifact_versions where artifact_id = $1::uuid`, artifact).Scan(&count); err != nil {
					return nil, false, false, err
				}
			}
			fresh, err := json.Marshal(count)
			if err != nil {
				return nil, false, false, err
			}
			if !bytes.Equal(prior, fresh) {
				object["version_count"] = fresh
				changed = true
			}
		}
		for name, value := range object {
			fresh, edited, hidden, err := p.value(value, name, false)
			if err != nil {
				return nil, false, false, err
			}
			if hidden {
				fresh = json.RawMessage("null")
			}
			if edited || hidden {
				object[name] = fresh
				changed = true
			}
		}
		if !changed {
			return raw, false, false, nil
		}
		encoded, err := json.Marshal(object)
		return encoded, true, false, err
	}
	return raw, false, false, nil
}

// attempt takes from a kept delivery attempt what hideDeliverySessions takes from a fresh one.
func (p *keyedAnswerProjection) attempt(object map[string]json.RawMessage) (bool, error) {
	if object["attempt"] == nil || object["session_id"] == nil || !viewerHidesRows(p.ctx) {
		return false, nil
	}
	var attempt model.CommentDelivery
	var messageID *string
	for name, field := range map[string]any{
		"target": &attempt.Target, "session_id": &attempt.SessionID, "envelope_id": &attempt.EnvelopeID,
		"error": &attempt.Error, "resolve_error": &attempt.ResolveError, "message_id": &messageID,
	} {
		if raw := object[name]; raw != nil && json.Unmarshal(raw, field) != nil {
			return false, nil
		}
	}
	if messageID != nil {
		if err := p.server.deps.Store.Pool.QueryRow(p.ctx, `
			select coalesce((select target from messages where id::text = $1), '')
		`, *messageID).Scan(&attempt.Target); err != nil {
			return false, fmt.Errorf("read what a kept message attempt is addressed to: %w", err)
		}
	}
	shown := attempt
	if err := p.server.hideDeliverySessions(p.ctx, p.server.deps.Store.Pool, []deliveryIdentity{commentDeliveryIdentity(&shown)}); err != nil {
		return false, err
	}
	changed := false
	for name, member := range map[string]struct{ kept, shown *string }{
		"session_id": {attempt.SessionID, shown.SessionID}, "envelope_id": {attempt.EnvelopeID, shown.EnvelopeID},
		"error": {attempt.Error, shown.Error}, "resolve_error": {attempt.ResolveError, shown.ResolveError},
	} {
		if object[name] == nil || equalStringPointers(member.kept, member.shown) {
			continue
		}
		if name == "session_id" && messageID != nil {
			member.shown = new(string)
		}
		encoded, err := json.Marshal(member.shown)
		if err != nil {
			return false, err
		}
		object[name], changed = encoded, true
	}
	return changed, nil
}

// hiddenApprover judges the bare id of an approver: a person signs in with an email, so an id
// without one is a session's.
func (p *keyedAnswerProjection) hiddenApprover(id string) (bool, error) {
	if id == "" || id == contracts.DispatchHiddenWorkflowActorID || strings.Contains(id, "@") {
		return false, nil
	}
	approver := model.Actor{Kind: "session", ID: id}
	hides, err := hiddenActorsOf(p.ctx, p.server.deps.Store.Pool, approver)
	if err != nil {
		return false, fmt.Errorf("project the approver in a kept answer: %w", err)
	}
	return hides(approver), nil
}

func (p *keyedAnswerProjection) versions(artifact string, raw json.RawMessage) (json.RawMessage, bool, error) {
	var versions []json.RawMessage
	if json.Unmarshal(raw, &versions) != nil {
		return raw, false, nil
	}
	numbers := make([]int, 0, len(versions))
	for _, version := range versions {
		var item struct {
			Number int `json:"number"`
		}
		if err := json.Unmarshal(version, &item); err != nil {
			return raw, false, err
		}
		numbers = append(numbers, item.Number)
	}
	if len(numbers) == 0 {
		return raw, false, nil
	}
	var visible []int
	if id, addressed := postgresUUID(artifact); addressed {
		rows, err := p.server.deps.Store.Pool.Query(p.ctx, `select number from artifact_versions where artifact_id = $1::uuid and number = any($2::int[])`, id, numbers)
		if err != nil {
			return nil, false, err
		}
		if visible, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
			return nil, false, err
		}
	}
	kept := make([]json.RawMessage, 0, len(versions))
	for index, number := range numbers {
		found := false
		for _, candidate := range visible {
			if number == candidate {
				found = true
				break
			}
		}
		if found {
			kept = append(kept, versions[index])
		}
	}
	if len(kept) == len(versions) {
		return raw, false, nil
	}
	body, err := json.Marshal(kept)
	return body, true, err
}
