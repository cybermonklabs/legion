package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

type keyedAnswerProjection struct {
	server *server
	ctx    context.Context
	seen   map[[2]string]bool
}

func (s *server) projectKeyedAnswer(ctx context.Context, body []byte) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}
<<<<<<< 05a4f6ee
	if trimmed := bytes.TrimSpace(body); !bytes.HasPrefix(trimmed, []byte("{")) && !bytes.HasPrefix(trimmed, []byte("[")) {
		return body, false, nil
	}
	redacted, hidden, err := redactHiddenActors(ctx, body)
	if err != nil {
		return nil, false, fmt.Errorf("project a kept answer: %w", err)
	}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	if viewer, held := viewerFrom(ctx); held && viewerSeesEveryRow(viewer) {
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
>>>>>>> origin/legion/i19-e812
	projection := keyedAnswerProjection{server: s, ctx: ctx, seen: make(map[[2]string]bool)}
<<<<<<< 05a4f6ee
	projected, changed, _, err := projection.value(redacted, "", true)
	return projected, hidden || changed, err
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	projected, changed, _, err := projection.value(body, "", true)
	return projected, changed, err
=======
	projected, changed, _, err := projection.value(redacted, "", true)
	if err != nil {
		return nil, false, err
	}
	projected, withheld, err := s.projectKeyedRoleHolders(ctx, projected)
	return projected, hidden || changed || withheld, err
}

func (s *server) projectKeyedRoleHolders(ctx context.Context, body []byte) ([]byte, bool, error) {
	route, mounted := mountedRoute(ctx)
	if !mounted {
		return body, false, nil
	}
	switch route.Shape.Response.(type) {
	case issueRoleHolders, issueRoleHolderSet:
	default:
		return body, false, nil
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil || viewerSeesEveryRow(viewer) {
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
>>>>>>> origin/legion/i19-e812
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
		changed := false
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
