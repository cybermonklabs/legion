package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type handoffBodies struct {
	Bodies []handoffBody `json:"bodies"`
	Left   []string      `json:"left"`
}

type handoffBody struct {
	ID         string                              `json:"id"`
	Body       *string                             `json:"body"`
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

func (s *server) getHandoffBodies(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.serveHandoffBodies(w, r, r.PathValue("key"), r.URL.Query()["ids"])
}

func (s *server) getHandoffBodiesV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, key) {
		return
	}
	s.serveHandoffBodies(w, r, key, []string{v2Query[handoffBodiesQuery](r).IDs})
}

func (s *server) serveHandoffBodies(w http.ResponseWriter, r *http.Request, key string, values []string) {
	ids, err := parseHandoffBodyIDs(values)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	stored, err := s.readHandoffBodies(r.Context(), key, ids)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := answerHandoffBodies(ids, stored, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func parseHandoffBodyIDs(values []string) ([]string, error) {
	switch {
	case len(values) > 1:
		return nil, errorf(apicode.InvalidQuery,
			"ids is given once, its handoff ids separated by commas")
	case len(values) == 0 || values[0] == "":
		return nil, errorf(apicode.InvalidQuery,
			"ids is required: the handoff ids to read, separated by commas, 1 to %d of them", contracts.HandoffBodiesMaxIDs)
	}
	parts := strings.Split(values[0], ",")
	ids := make([]string, len(parts))
	asked := make(map[string]bool, len(parts))
	notUUID := ""
	for index, part := range parts {
		id := strings.TrimSpace(part)
		if id == "" {
			return nil, errorf(apicode.InvalidQuery, "ids holds an empty id")
		}
		if parsed, err := uuid.Parse(id); err == nil {
			id = parsed.String()
		} else if notUUID == "" {
			notUUID = id
		}
		if asked[id] {
			return nil, errorf(apicode.InvalidQuery, "ids names %s twice", id)
		}
		asked[id] = true
		ids[index] = id
	}
	if len(ids) > contracts.HandoffBodiesMaxIDs {
		return nil, errorf(apicode.InvalidQuery,
			"ids names at most %d handoff ids (%d named)", contracts.HandoffBodiesMaxIDs, len(ids))
	}
	if notUUID != "" {
		return nil, errorf(apicode.HandoffIDInput, "ids holds %q: %s", notUUID, idPathProblem("handoff"))
	}
	return ids, nil
}

func (s *server) readHandoffBodies(ctx context.Context, key string, ids []string) (map[string]string, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var issue string
	if err := tx.QueryRow(ctx, `select key from issues where key = $1`, key).Scan(&issue); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select id::text, body from handoffs where issue_key = $1 and id = any($2::uuid[])`, key, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bodies := make(map[string]string, len(ids))
	for rows.Next() {
		var id, body string
		if err := rows.Scan(&id, &body); err != nil {
			return nil, err
		}
		bodies[id] = body
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return bodies, tx.Commit(ctx)
}

func answerHandoffBodies(ids []string, stored map[string]string, trees bool) (handoffBodies, error) {
	entries := make([]handoffBody, 0, len(ids))
	sizes := make([]int, 0, len(ids))
	count := 0
	for _, id := range ids {
		entry := handoffBody{ID: id}
		if body, held := stored[id]; held {
			entry.Body = &body
		}
		size, err := encodedLength(entry.Body)
		if err != nil {
			return handoffBodies{}, err
		}
		if len(entries) > 0 && count+size > contracts.HandoffBodiesMaxBytes {
			break
		}
		count += size
		entries = append(entries, entry)
		sizes = append(sizes, size)
	}
	if trees {
		reads := make([]handoffRead, len(entries))
		shapeBuilt(true, func(reader *displayTreeReader) {
			for index, entry := range entries {
				if entry.Body != nil {
					reads[index].Body = *entry.Body
					reads[index].shape(reader)
				}
			}
		})
		count = 0
		for index := range entries {
			treesSize := 0
			if reads[index].FieldTrees != nil {
				var err error
				if treesSize, err = encodedLength(reads[index].FieldTrees); err != nil {
					return handoffBodies{}, err
				}
			}
			if index > 0 && count+sizes[index]+treesSize > contracts.HandoffBodiesMaxBytes {
				return handoffBodies{Bodies: entries[:index], Left: ids[index:]}, nil
			}
			entries[index].FieldTrees = reads[index].FieldTrees
			count += sizes[index] + treesSize
		}
	}
	return handoffBodies{Bodies: entries, Left: ids[len(entries):]}, nil
}

func encodedLength(value any) (int, error) {
	var counted byteCount
	if err := json.NewEncoder(&counted).Encode(value); err != nil {
		return 0, fmt.Errorf("measure an answer's entry: %w", err)
	}
	return int(counted) - 1, nil
}

type byteCount int

func (c *byteCount) Write(written []byte) (int, error) {
	*c += byteCount(len(written))
	return len(written), nil
}
