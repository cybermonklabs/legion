package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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

type handoffBodiesV2Query struct {
	IDs string `query:"ids" required:"true"`
}

func (s *Server) getHandoffBodies(w http.ResponseWriter, r *http.Request) {
	ids, err := parseHandoffBodyIDs(r.URL.Query()["ids"], apicode.InvalidQuery, apicode.HandoffIDInput, apicode.InvalidQuery)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writeHandoffBodies(w, r, ids)
}

func (s *Server) getHandoffBodiesV2(w http.ResponseWriter, r *http.Request) {
	ids, err := parseHandoffBodyIDs([]string{core.V2Query[handoffBodiesV2Query](r).IDs}, apicode.InvalidQuery, apicode.HandoffIDInput, apicode.InvalidQuery)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.writeHandoffBodies(w, r, ids)
}

func (s *Server) writeHandoffBodies(w http.ResponseWriter, r *http.Request, ids []string) {
	stored, err := s.readHandoffBodies(r.Context(), r.PathValue("key"), ids)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := answerHandoffBodies(ids, stored, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func parseHandoffBodyIDs(values []string, invalid, malformed, pastBound apicode.Code) ([]string, error) {
	switch {
	case len(values) > 1:
		return nil, core.InputErrorf("ids", invalid,
			"ids is given once, its handoff ids separated by commas")
	case len(values) == 0 || values[0] == "":
		return nil, core.InputErrorf("ids", invalid,
			"ids is required: the handoff ids to read, separated by commas, 1 to %d of them", contracts.HandoffBodiesMaxIDs)
	}
	parts := strings.Split(values[0], ",")
	ids := make([]string, len(parts))
	asked := make(map[string]bool, len(parts))
	notUUID := ""
	for index, part := range parts {
		id := strings.TrimSpace(part)
		if id == "" {
			return nil, core.InputErrorf("ids", invalid, "ids holds an empty id")
		}
		if parsed, err := uuid.Parse(id); err == nil {
			id = parsed.String()
		} else if notUUID == "" {
			notUUID = id
		}
		if asked[id] {
			return nil, core.InputErrorf("ids", invalid, "ids names %s twice", id)
		}
		asked[id] = true
		ids[index] = id
	}
	if len(ids) > contracts.HandoffBodiesMaxIDs {
		return nil, core.InputErrorf("ids", pastBound,
			"ids names at most %d handoff ids (%d named)", contracts.HandoffBodiesMaxIDs, len(ids))
	}
	if notUUID != "" {
		return nil, core.InputErrorf("ids", malformed, "ids holds %q: %s", notUUID, apiform.IDPathProblem("handoff"))
	}
	return ids, nil
}

func (s *Server) readHandoffBodies(ctx context.Context, key string, ids []string) (map[string]string, error) {
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, issueKeyQuery, key).Scan(new(string)); err != nil {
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
		reads := make([]documentkit.HandoffRead, len(entries))
		texttrees.ShapeBuilt(true, func(reader *texttrees.Reader) {
			for index, entry := range entries {
				if entry.Body != nil {
					reads[index].Body = *entry.Body
					reads[index].Shape(reader)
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
