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

// handoffBodies is what GET /api/v1/issues/{key}/handoffs/bodies and GET
// /api/v2/issues/{key}/handoffs/bodies answer: the bodies of the handoffs it answered, and the ids
// it left for a later request.
type handoffBodies struct {
	// Bodies holds one entry for each id answered, in the order asked.
	Bodies []handoffBody `json:"bodies"`
	// Left is each id asked that Bodies holds no entry of, in the order asked: the id whose entry
	// would have taken the answer past contracts.HandoffBodiesMaxBytes, and every id after it.
	Left []string `json:"left"`
}

// handoffBody is one id the answer answered: the handoff's body, the text as stored, or null
// for an id that is no handoff of the issue the path names. FieldTrees is the tree of each text
// the body's card draws, as handoffRead carries them, for a caller that sent `Dispatch-Trees: 1`;
// it is nil for a caller that did not, and for an entry whose body draws no text at all, a null
// body among them. An entry whose trees would take the answer past its limit is not answered: it
// and the ids after it are left for a later request (answerHandoffBodies), so no entry here
// carries a body with its trees missing.
type handoffBody struct {
	ID         string                              `json:"id"`
	Body       *string                             `json:"body"`
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

// handoffBodiesReadText is the description of version's read of an issue's handoff bodies. Each
// version's own are the handoff read it names (GET <prefix>/handoffs/{id}) and its refusals, in
// the order it answers them: /api/v2 refuses a key no issue has first, /api/v1 once the ids are
// held to their rules.
func handoffBodiesReadText(version apiVersion) string {
	ids := fmt.Sprintf("ids absent, empty or given twice, an empty id, or an id asked twice, 400 INVALID_QUERY; more than %d ids, "+
		"400 INVALID_QUERY; an id that is not a uuid, 400 HANDOFF_ID_INPUT", contracts.HandoffBodiesMaxIDs)
	refusals := ids + "; a key no issue has, 404 NOT_FOUND, as GET /api/v1/issues/{key} answers it"
	if version == apiV2 {
		refusals = "a key no issue has, 404 ISSUE_NOT_FOUND; " + ids
	}
	return fmt.Sprintf("The bodies of the issue's handoffs ?ids= names, comma-separated, 1 to %[1]d whole uuids, in one answer: "+
		"{bodies: [{id, body}], left: [id]}. bodies holds one entry for each id answered, in the order asked, body the text as "+
		"stored, or null for an id that is no handoff of this issue, another issue's handoff included. The answer adds "+
		"each entry's size as sent to a count - its body as a JSON string, each <, > and & written as six bytes, and its "+
		"field_trees where it carries them - and stops before the first entry that would take the count past %[2]d bytes: "+
		"that id and each id after it are left, in the order asked, for a later request. The first id asked is always "+
		"answered whole, whatever its size. With Dispatch-Trees: 1 each entry also carries field_trees, the tree of each text "+
		"its card draws, as GET %[3]s/handoffs/{id} carries them, counted beside its body; the first entry carries its trees "+
		"whatever their size, and a later entry whose body and trees together would pass the limit is left, with each id "+
		"after it. Refusals, in this order: %[4]s. A closed issue's read too. The route writes nothing, and reads the issue "+
		"and the bodies in one read-only transaction."+
		"\n\n"+
		"With Dispatch-Trees: 1, each entry includes field_trees as a single handoff read does. The trees "+
		"count toward the response limit. The first entry always comes with its trees; a later entry that "+
		"would pass the limit is left for a later request.",
		contracts.HandoffBodiesMaxIDs, contracts.HandoffBodiesMaxBytes, versionPrefix(version), refusals)
}

// getHandoffBodies is GET /api/v1/issues/{key}/handoffs/bodies?ids=<id>,<id>: the bodies of up to
// contracts.HandoffBodiesMaxIDs handoffs of one issue in one answer, so the issue page reads the
// bodies of the entries in view in one request rather than one GET /api/v1/handoffs/{id} each
// (serveHandoffBodies). The ids are held to their rules before anything is read, and a key that
// names no issue is 404 NOT_FOUND, as GET /api/v1/issues/{key} answers it.
func (s *server) getHandoffBodies(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.serveHandoffBodies(w, r, r.PathValue("key"), r.URL.Query()["ids"])
}

// getHandoffBodiesV2 is GET /api/v2/issues/{key}/handoffs/bodies: the answer GET
// /api/v1/issues/{key}/handoffs/bodies gives for the same ids (serveHandoffBodies), of the decoded
// query's ids, once the issue is held to exist: a key that names no issue is 404 ISSUE_NOT_FOUND
// whatever the ids hold, as every /api/v2 path that names no stored object answers.
func (s *server) getHandoffBodiesV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	// The decoder reads ids as one value, "" where the query leaves it out, which
	// parseHandoffBodyIDs refuses as it refuses /api/v1's absent ids.
	s.serveHandoffBodies(w, r, key, []string{v2Query[handoffBodiesQuery](r).IDs})
}

// serveHandoffBodies answers the bodies of the handoffs ids names of the issue key names, ids the
// values of the request's one `ids`, which both versions' routes read.
//
// The answer adds each entry's size as it is sent to a count: its body as a JSON string as
// WriteJSON's encoder writes it, HTML escaping included, and its trees where it carries them. It
// stops before the first entry that would take the count past contracts.HandoffBodiesMaxBytes,
// and names that id and every id after it in Left. The first id asked is always answered whole,
// with its body and its trees, whatever their size, so the page always moves on and never reads a
// text of its own; the entry after it is the first the limit can leave.
//
// The ids are held to their rules before anything is read (parseHandoffBodyIDs), and a key that
// names no issue is 404 NOT_FOUND, as GET /api/v1/issues/{key} answers it. The route writes
// nothing: the trees are read where they stand (shapeBuilt), since they are values inside a
// stored text, which no writer stores a tree of.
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

// readHandoffBodies is the body of each of ids that is a handoff of the issue key names, by id, in
// one read-only transaction that first reads the issue, so the two answer one moment. A key that
// names no issue is pgx.ErrNoRows, which writeHandlerError answers 404 NOT_FOUND in the words GET
// /api/v1/issues/{key} refuses it with.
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

// answerHandoffBodies is the answer for ids, each answered from stored, the bodies of those that
// are handoffs of the issue. It counts the bodies first, so the trees are read only for the
// entries whose bodies alone fit; then, for a caller that asked for the trees, it counts each of
// those entries' trees beside its body and stops again at the first entry past the first whose
// body and trees together pass the limit. The first entry is answered whole whatever its size,
// bodies and trees alike, so one oversized handoff never stops the page.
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

// encodedLength is how many bytes WriteJSON's encoder writes for value, HTML escaping included and
// the newline it ends with left out, counted rather than kept.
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
