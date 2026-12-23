//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// referencePositions is the source_seq of every reference row of the document, its own refs rows
// and its block_refs rows, by a name of each row: "refs <to_kind>:<to_id>", or
// "block_refs <block_id> <kind> <to_kind>:<to_id>". nil is a row with no source_seq.
func referencePositions(t *testing.T, database *store.Store, artifactID string) map[string]*int64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select 'refs ' || to_kind || ':' || to_id, source_seq
		from refs where from_kind = 'artifact' and from_id = $1
		union all
		select 'block_refs ' || block_id || ' ' || kind || ' ' || to_kind || ':' || to_id, source_seq
		from block_refs where artifact_id = $2
	`, artifactID, artifactID)
	if err != nil {
		t.Fatalf("read the reference rows of %s: %v", artifactID, err)
	}
	defer rows.Close()
	positions := map[string]*int64{}
	for rows.Next() {
		var row string
		var seq *int64
		if err := rows.Scan(&row, &seq); err != nil {
			t.Fatalf("scan a reference row of %s: %v", artifactID, err)
		}
		positions[row] = seq
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the reference rows of %s: %v", artifactID, err)
	}
	return positions
}

// positionText is a source_seq as a failure message names it: its id, or null.
func positionText(seq *int64) string {
	if seq == nil {
		return "null"
	}
	return strconv.FormatInt(*seq, 10)
}

// eventsNamed is each event query selects as its id and type, oldest first, named as a failure
// message names an event: "event <id> (<type>)".
func eventsNamed(t *testing.T, database *store.Store, query string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("read the events (%s): %v", query, err)
	}
	defer rows.Close()
	var named []string
	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			t.Fatalf("scan an event (%s): %v", query, err)
		}
		named = append(named, fmt.Sprintf("event %d (%s)", id, kind))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events (%s): %v", query, err)
	}
	return named
}

func publicationWholeRead(t *testing.T, handler http.Handler, version, target string, cursor int64, want int) model.GraphReferences {
	t.Helper()
	return wholeSinceRead(t, fmt.Sprintf("%s reader's next whole since=%d read of %s wants %d mentions", version, cursor, target, want), handler, func(bounded http.Handler) model.GraphReferences {
		query := url.Values{"to": {"dispatch://" + target}, "kind": {"mentions"}}
		if version == "v1" {
			query.Set("since", strconv.FormatInt(cursor, 10))
			return graphEdges(t, bounded, query)
		}
		query.Set("after", strconv.FormatInt(cursor, 10))
		response := dispatchRequest(t, bounded, http.MethodGet, "/api/v2/references?"+query.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("v2 references = %d %s", response.Code, response.Body.String())
		}
		answer := decodeBody[struct {
			Items []model.GraphEdge `json:"items"`
			Node  model.GraphNode   `json:"node"`
		}](t, response)
		return model.GraphReferences{Node: answer.Node, Edges: answer.Items}
	}, func(answer model.GraphReferences) bool { return len(answer.Edges) == want })
}
