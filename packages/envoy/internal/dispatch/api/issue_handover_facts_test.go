package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// handoverMembers is the three handover members of one answer, raw.
type handoverMembers struct {
	StatusSeq      json.RawMessage `json:"status_seq"`
	LegionLabelSeq json.RawMessage `json:"legion_label_seq"`
	LegionLabelBy  json.RawMessage `json:"legion_label_by"`
}

func (m handoverMembers) String() string {
	return "status_seq " + string(m.StatusSeq) + ", legion_label_seq " + string(m.LegionLabelSeq) + ", legion_label_by " + string(m.LegionLabelBy)
}

// One issue's handover facts are equal on its v1 read, its v2 reads and its rows of the
// listings the Legion daemon reads, and follow the issue's writes: a person's label at creation, a
// comment that moves neither status nor labels, and a status move. Neither a write's answer nor an
// event's payload carries them. A label whose addition Dispatch does not know, as the facts'
// migration leaves each labelled issue stored before it, is served as unknown, not as an absent
// label, until a person sets the label again.
func TestAnIssuesHandoverFactsAreEqualOnItsReadsAndItsListingRows(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "HAND", "name": "HAND"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project HAND: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "HAND", "title": "Handed over at creation", "labels": []string{"legion"}, "force": true}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	createdFields := decodeBody[map[string]json.RawMessage](t, created)
	var key string
	if err := json.Unmarshal(createdFields["key"], &key); err != nil {
		t.Fatalf("read the created issue's key: %v (%s)", err, created.Body.String())
	}

	listingRow := func(path string) handoverMembers {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		var rows []struct {
			Key string `json:"key"`
			handoverMembers
		}
		if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode the listing %s: %v (%s)", path, err, response.Body.String())
		}
		for _, row := range rows {
			if row.Key == key {
				return row.handoverMembers
			}
		}
		t.Fatalf("the listing %s has no row of %s: %s", path, key, response.Body.String())
		return handoverMembers{}
	}
	read := func(path string) handoverMembers {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return decodeBody[handoverMembers](t, response)
	}
	agree := func(what, want string, listings ...string) {
		t.Helper()
		answers := map[string]handoverMembers{
			"/api/v1/issues/" + key:                        read("/api/v1/issues/" + key),
			"/api/v2/issues/" + key:                        read("/api/v2/issues/" + key),
			"/api/v2/issues/" + key + "?exclude=artifacts": read("/api/v2/issues/" + key + "?exclude=artifacts"),
		}
		for _, listing := range append([]string{"/api/v1/issues?project=HAND"}, listings...) {
			answers[listing] = listingRow(listing)
		}
		for path, answer := range answers {
			if answer.String() != want {
				t.Fatalf("after %s, %s answers %s; want %s on every read and listing row", what, path, answer, want)
			}
		}
	}

	agree("a person's creation of the issue in triage with the label", `status_seq 1, legion_label_seq 1, legion_label_by "user"`)
	for _, member := range []string{"status_seq", "legion_label_seq", "legion_label_by"} {
		if _, ok := createdFields[member]; ok {
			t.Fatalf("the create's answer carries %s: %s; want none, a write's answer carries no handover fact", member, created.Body.String())
		}
		if _, ok := newestEventPayload[map[string]json.RawMessage](t, database, "issue.created", key)[member]; ok {
			t.Fatalf("the issue.created payload of %s carries %s; want none", key, member)
		}
	}

	if commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Read the export again."}, "bob"); commented.Code != http.StatusCreated {
		t.Fatalf("comment on %s: status=%d body=%s", key, commented.Code, commented.Body.String())
	}
	agree("a comment", `status_seq 1, legion_label_seq 1, legion_label_by "user"`)

	moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "backlog"}, "alice")
	if moved.Code != http.StatusOK {
		t.Fatalf("move %s to backlog: status=%d body=%s", key, moved.Code, moved.Body.String())
	}
	if _, ok := decodeBody[map[string]json.RawMessage](t, moved)["status_seq"]; ok {
		t.Fatalf("the patch's answer carries status_seq: %s; want none", moved.Body.String())
	}
	var movedSeq int64
	if err := database.Pool.QueryRow(t.Context(), `select max(seq) from events where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'status'`,
		key).Scan(&movedSeq); err != nil {
		t.Fatalf("read the seq of %s's status move: %v", key, err)
	}
	moveSeq, _ := json.Marshal(movedSeq)
	agree("a status move to backlog", `status_seq `+string(moveSeq)+`, legion_label_seq 1, legion_label_by "user"`,
		"/api/v1/issues?project=HAND&label=legion&status=backlog&status=icebox")

	if _, err := database.Pool.Exec(t.Context(), `insert into issue_handover_facts (issue_key, legion_label_by) values ($1, 'unknown')
		on conflict (issue_key) do update set status_seq = null, legion_label_seq = null, legion_label_by = 'unknown'`, key); err != nil {
		t.Fatalf("leave %s's facts as the migration leaves a labelled issue stored before it: %v", key, err)
	}
	agree("the migration's marking of a labelled issue stored before it", `status_seq null, legion_label_seq null, legion_label_by "unknown"`,
		"/api/v1/issues?project=HAND&label=legion&status=backlog&status=icebox")

	for _, labels := range [][]string{{}, {"legion"}} {
		if relabelled := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"labels": labels}, "alice"); relabelled.Code != http.StatusOK {
			t.Fatalf("set %s's labels to %v: status=%d body=%s", key, labels, relabelled.Code, relabelled.Body.String())
		}
	}
	var labelSeq int64
	if err := database.Pool.QueryRow(t.Context(), `select max(seq) from events where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'labels'`,
		key).Scan(&labelSeq); err != nil {
		t.Fatalf("read the seq of %s's newest label change: %v", key, err)
	}
	labelledSeq, _ := json.Marshal(labelSeq)
	agree("a person's label set again", `status_seq null, legion_label_seq `+string(labelledSeq)+`, legion_label_by "user"`,
		"/api/v1/issues?project=HAND&label=legion&status=backlog&status=icebox")
}
