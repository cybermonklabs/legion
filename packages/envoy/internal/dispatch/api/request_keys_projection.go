package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type keyedAnswerProjection struct {
	server *server
	ctx    context.Context
	seen   map[[2]string]bool
}

func (s *server) projectKeyedAnswer(ctx context.Context, body []byte) ([]byte, bool, error) {
	if len(body) == 0 || contextSeesEveryRow(ctx) {
		return body, false, nil
	}
	if trimmed := bytes.TrimSpace(body); !bytes.HasPrefix(trimmed, []byte("{")) && !bytes.HasPrefix(trimmed, []byte("[")) {
		return body, false, nil
	}
	// The projection below drops an object whose project the reader does not see, so a hidden actor
	// is replaced first and its item keeps an author.
	redacted, hidden, err := redactHiddenActors(ctx, body)
	if err != nil {
		return nil, false, fmt.Errorf("project a kept answer: %w", err)
	}
	projection := keyedAnswerProjection{server: s, ctx: ctx, seen: make(map[[2]string]bool)}
	projected, changed, _, err := projection.value(redacted, "", true)
	return projected, hidden || changed, err
}

func (p *keyedAnswerProjection) visible(relation, id string) (bool, error) {
	if relation == "" || id == "" {
		return true, nil
	}
	identity := [2]string{relation, id}
	if visible, found := p.seen[identity]; found {
		return visible, nil
	}
	var visible bool
	if err := p.server.deps.Store.Pool.QueryRow(p.ctx, `select exists (select 1 from `+
		pgx.Identifier{relation}.Sanitize()+` where `+pgx.Identifier{keyedSourceColumn(relation)}.Sanitize()+`::text = $1)`, id).Scan(&visible); err != nil {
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
			if err := p.server.deps.Store.Pool.QueryRow(p.ctx, `select count(*) from artifact_versions where artifact_id::text = $1`, text("id")).Scan(&count); err != nil {
				return nil, false, false, err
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
	rows, err := p.server.deps.Store.Pool.Query(p.ctx, `select number from artifact_versions where artifact_id::text = $1 and number = any($2::int[])`, artifact, numbers)
	if err != nil {
		return nil, false, err
	}
	visible, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, false, err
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
