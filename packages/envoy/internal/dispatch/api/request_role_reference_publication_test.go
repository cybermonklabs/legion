//go:build requestroletiming

package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const requestRoleCitationFrom = `
	from comment_block_refs br
	join comments c on c.id = br.comment_id
	join issues citation_owner on citation_owner.key = c.issue_key
	join refs r on r.from_kind = 'comment' and r.from_id = c.id::text
		and r.kind = br.kind and r.to_kind = br.to_kind and r.to_id = br.to_id
	join comment_blocks b on b.comment_id = br.comment_id and b.block_id = br.block_id
		and b.position is not null and b.node_id = br.from_node
	cross join lateral (
		select bt.text from comment_block_texts bt
		where bt.comment_id = b.comment_id and bt.block_id = b.block_id
		order by bt.revision desc limit 1
	) words
	where r.kind = 'mentions' and r.to_kind = 'issue' and r.to_id = %[1]s
		and r.source_seq is null and br.source_seq is null
		and c.deleted_at is null and c.ask_id is null and c.artifact_id is null and c.anchor is null
		and c.issue_key is not null and c.author->>'kind' = 'user' and c.author->>'id' = %[2]s
		and left(c.body, length('dispatch://' || %[1]s) + 1) = 'dispatch://' || %[1]s || ' '
		and words.text is not null and b.excerpt <> ''
		and left(words.text, length('dispatch://' || %[1]s) + 1) = 'dispatch://' || %[1]s || ' '
`

type requestRoleReferenceSource struct {
	Kind      string      `json:"kind"`
	ID        string      `json:"id"`
	Issue     string      `json:"issue"`
	Target    string      `json:"target_issue"`
	Body      string      `json:"body"`
	SHA256    string      `json:"body_sha256"`
	Author    model.Actor `json:"author"`
	CreatedAt time.Time   `json:"created_at"`
	BlockID   string      `json:"block_id"`
	NodeID    string      `json:"block_node_id"`
	BlockText string      `json:"block_text"`
	Excerpt   string      `json:"excerpt"`
	EdgeAt    time.Time   `json:"edge_created_at"`
}

type requestRoleReferenceReader struct {
	name   string
	server *rlsServer
	cookie *http.Cookie
	login  string
}

func requestRoleReadReferenceSource(t *testing.T, database *store.Store, issue, person string) requestRoleReferenceSource {
	t.Helper()
	source := requestRoleReferenceSource{Kind: "comment", Target: issue}
	var author []byte
	if err := database.Pool.QueryRow(t.Context(), fmt.Sprintf(`
		select c.id::text, c.issue_key, c.body, c.author, c.created_at,
		       b.block_id, b.node_id, words.text, b.excerpt, br.created_at`+
		requestRoleCitationFrom+`
		order by c.created_at, c.id, b.position, b.block_id collate "C"
		limit 1`, "$1", "$2"), issue, person).Scan(&source.ID, &source.Issue, &source.Body, &author,
		&source.CreatedAt, &source.BlockID, &source.NodeID, &source.BlockText, &source.Excerpt, &source.EdgeAt); err != nil {
		t.Fatalf("bind an existing unpublished citation of %s written by %s: %v", issue, person, err)
	}
	if err := json.Unmarshal(author, &source.Author); err != nil {
		t.Fatalf("decode the citing comment's author: %v", err)
	}
	digest := sha256.Sum256([]byte(source.Body))
	source.SHA256 = hex.EncodeToString(digest[:])
	return source
}

func requestRoleReferenceSubjects(source requestRoleReferenceSource, event int64) map[string]string {
	return map[string]string{
		"reference_issue": source.Target, "reference_comment": source.ID,
		"reference_node": source.NodeID, "reference_block": source.BlockID,
		"reference_excerpt": source.Excerpt, "reference_event": fmt.Sprint(event),
	}
}

func requestRoleReferenceRow(issue string) requestRoleRow {
	return requestRoleRow{pattern: "/api/v1/references",
		target: "/api/v1/references?to=" + url.QueryEscape("dispatch://"+issue) + "&since=0"}
}

func requestRoleReferenceHTTP(t *testing.T, reader requestRoleReferenceReader, method, target string, input any) *httptest.ResponseRecorder {
	t.Helper()
	var body []byte
	if input != nil {
		var err error
		if body, err = json.Marshal(input); err != nil {
			t.Fatal(err)
		}
	}
	request := httptest.NewRequestWithContext(testwait.Context(t), method, target, bytes.NewReader(body))
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if reader.cookie != nil {
		request.AddCookie(reader.cookie)
	}
	if reader.login != "" {
		request.Header.Set("X-Dispatch-User", reader.login)
	}
	response := httptest.NewRecorder()
	reader.server.handler.ServeHTTP(response, request)
	reader.server.awaitWork(t)
	return response
}

var requestRoleCorpusTables = []string{"projects", "issues", "artifacts", "artifact_versions", "asks", "comments", "messages"}

func requestRoleReferenceCounts(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	counts := make(map[string]int64, len(requestRoleCorpusTables)+2)
	for _, table := range append(append([]string{}, requestRoleCorpusTables...), "events", "post_body_history") {
		var count int64
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from `+pgx.Identifier{table}.Sanitize()).Scan(&count); err != nil {
			t.Fatalf("count %s around the citation publication: %v", table, err)
		}
		counts[table] = count
	}
	return counts
}

func requestRoleReferenceSnapshot(t *testing.T, database *store.Store, source requestRoleReferenceSource) json.RawMessage {
	t.Helper()
	var snapshot []byte
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'comment', (select to_jsonb(c) from comments c where c.id = $2::uuid),
		'refs', coalesce((select jsonb_agg(to_jsonb(r) order by r.to_kind, r.to_id, r.kind)
			from refs r where r.from_kind = 'comment' and r.from_id = $1), '[]'::jsonb),
		'block_refs', coalesce((select jsonb_agg(to_jsonb(r) order by r.block_id, r.to_kind, r.to_id, r.kind)
			from comment_block_refs r where r.comment_id = $2::uuid), '[]'::jsonb),
		'blocks', coalesce((select jsonb_agg(to_jsonb(b) order by b.block_id)
			from comment_blocks b where b.comment_id = $2::uuid), '[]'::jsonb),
		'block_state', (select to_jsonb(s) from comment_block_state s where s.comment_id = $2::uuid),
		'block_texts', coalesce((select jsonb_agg(to_jsonb(bt) order by bt.block_id, bt.revision)
			from comment_block_texts bt where bt.comment_id = $2::uuid), '[]'::jsonb),
		'graph_nodes', coalesce((select jsonb_agg(to_jsonb(n) order by n.kind, n.id)
			from graph_nodes n where (n.kind = 'comment' and n.id = $1)
			or n.id in (select b.node_id from comment_blocks b where b.comment_id = $2::uuid)), '[]'::jsonb),
		'graph_tuples', coalesce((select jsonb_agg(to_jsonb(g) order by g.seq)
			from graph_tuples g where (g.from_kind = 'comment' and g.from_id = $1)
			or g.from_id in (select b.node_id from comment_blocks b where b.comment_id = $2::uuid)), '[]'::jsonb),
		'graph_edges', coalesce((select jsonb_agg(to_jsonb(g) order by g.from_kind, g.from_id, g.kind, g.to_kind, g.to_id)
			from graph_edges g where (g.from_kind = 'comment' and g.from_id = $1)
			or (g.from_kind = 'comment_block' and g.from_id in
				(select b.node_id from comment_blocks b where b.comment_id = $2::uuid))), '[]'::jsonb),
		'source_events', coalesce((select jsonb_agg(to_jsonb(e) order by e.id)
			from events e where e.payload->>'id' = $1), '[]'::jsonb),
		'event_head', (select coalesce(max(id), 0) from events)
	)`, source.ID, source.ID).Scan(&snapshot); err != nil {
		t.Fatalf("capture the citation's stored publication state: %v", err)
	}
	return snapshot
}

func requestRoleReferenceCensus(t *testing.T, database *store.Store, target string) json.RawMessage {
	t.Helper()
	var census []byte
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'refs', (select jsonb_build_object('rows', count(*),
			'unpublished', count(*) filter (where source_seq is null),
			'published', count(*) filter (where source_seq > 0), 'max_source_seq', max(source_seq)) from refs),
		'comment_block_refs', (select jsonb_build_object('rows', count(*),
			'unpublished', count(*) filter (where source_seq is null),
			'published', count(*) filter (where source_seq > 0), 'max_source_seq', max(source_seq)) from comment_block_refs),
		'block_refs', (select jsonb_build_object('rows', count(*),
			'unpublished', count(*) filter (where source_seq is null),
			'published', count(*) filter (where source_seq > 0), 'max_source_seq', max(source_seq)) from block_refs),
		'target_mentions', (select jsonb_build_object('rows', count(*),
			'unpublished', count(*) filter (where source_seq is null),
			'published', count(*) filter (where source_seq > 0), 'max_source_seq', max(source_seq))
			from graph_edges where kind = 'mentions' and to_kind = 'issue' and to_id = $1)
	)`, target).Scan(&census); err != nil {
		t.Fatalf("count the reference publication of %s: %v", target, err)
	}
	return census
}

func requestRolePublishReference(t *testing.T, database *store.Store, source requestRoleReferenceSource, readers []requestRoleReferenceReader, output string) int64 {
	t.Helper()
	if len(readers) != 2 || readers[0].name != "owner" || readers[1].name != store.RequestRole {
		t.Fatal("the citation publication needs the owner and dispatch_app mounted servers, in that order")
	}
	requestRoleWriteFile(t, output, "reference-source-body.txt", []byte(source.Body))
	requestRoleJSON(t, output, "reference-source.json", source)
	countsBefore := requestRoleReferenceCounts(t, database)
	requestRoleJSON(t, output, "reference-census-before.json", requestRoleReferenceCensus(t, database, source.Target))
	requestRoleJSON(t, output, "reference-state-before.json", requestRoleReferenceSnapshot(t, database, source))
	row := requestRoleReferenceRow(source.Target)
	before := map[string]any{}
	expectations := requestRoleReferenceSubjects(source, 1)
	for _, reader := range readers {
		safe, err := reader.server.served.horizon().Await(testwait.Context(t))
		if err != nil {
			t.Fatalf("%s must prove the event horizon before publication: %v", reader.name, err)
		}
		response := requestRoleReferenceHTTP(t, reader, http.MethodGet, row.target, nil)
		requestRoleWriteFile(t, output, "reference-before-"+reader.name+".json", response.Body.Bytes())
		answer := decodeBody[model.GraphReferences](t, response)
		refused := checkRequestRoleAnswer(row, response.Code, response.Body.Bytes(), expectations)
		if response.Code != http.StatusOK || answer.Node.ID != source.Target || len(answer.Edges) != 0 || refused == nil {
			t.Fatalf("%s before publication: status=%d edges=%d populated-assertion=%v body=%s; want the node, no edge and the harness's own refusal",
				reader.name, response.Code, len(answer.Edges), refused, response.Body.String())
		}
		before[reader.name] = map[string]any{"status": response.Code, "target": row.target,
			"edges": len(answer.Edges), "proven_safe_horizon": safe, "populated_assertion_error": refused.Error()}
		requestRoleJSON(t, output, "reference-before-"+reader.name+"-metadata.json", before[reader.name])
	}
	var head int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&head); err != nil {
		t.Fatalf("read the event head before publication: %v", err)
	}
	write := requestRoleReferenceHTTP(t, readers[1], http.MethodPatch, "/api/v1/comments/"+source.ID,
		map[string]string{"body": source.Body})
	requestRoleWriteFile(t, output, "reference-publication-write.json", write.Body.Bytes())
	if write.Code != http.StatusOK {
		t.Fatalf("publish the existing citation through PATCH /api/v1/comments/%s as %s: status=%d body=%s",
			source.ID, readers[1].name, write.Code, write.Body.String())
	}
	var event int64
	var stored json.RawMessage
	if err := database.Pool.QueryRow(t.Context(), `select id, to_jsonb(e) from events e
		where e.id > $1 and e.type = 'comment.edited' and e.payload->>'id' = $2 order by e.id`, head, source.ID).Scan(&event, &stored); err != nil {
		t.Fatalf("the publication must append one genuine comment.edited event for %s: %v", source.ID, err)
	}
	var written struct {
		Type    string      `json:"type"`
		Issue   *string     `json:"issue_key"`
		Actor   model.Actor `json:"actor"`
		Payload struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(stored, &written); err != nil {
		t.Fatalf("decode the publication event: %v", err)
	}
	if written.Type != "comment.edited" || written.Payload.ID != source.ID || written.Payload.Body != source.Body ||
		written.Issue == nil || *written.Issue != source.Issue || !written.Actor.SameAs(source.Author) {
		t.Fatalf("the publication event does not carry the same source, author and stored body: %s", stored)
	}
	requestRoleJSON(t, output, "reference-publication-event.json", stored)
	expectations["reference_event"] = fmt.Sprint(event)
	var body, blockText, excerpt string
	var refSeq, blockSeq int64
	var edgeAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select c.body, words.text, b.excerpt, r.source_seq, br.source_seq, br.created_at
		from comments c
		join refs r on r.from_kind = 'comment' and r.from_id = c.id::text
			and r.kind = 'mentions' and r.to_kind = 'issue' and r.to_id = $2
		join comment_block_refs br on br.comment_id = c.id and br.block_id = $3
			and br.kind = 'mentions' and br.to_kind = 'issue' and br.to_id = $2
		join comment_blocks b on b.comment_id = c.id and b.block_id = $3 and b.position is not null
		cross join lateral (
			select bt.text from comment_block_texts bt
			where bt.comment_id = c.id and bt.block_id = $3 order by bt.revision desc limit 1
		) words
		where c.id = $1::uuid`, source.ID, source.Target, source.BlockID).
		Scan(&body, &blockText, &excerpt, &refSeq, &blockSeq, &edgeAt); err != nil {
		t.Fatalf("read the published citation of %s: %v", source.ID, err)
	}
	if body != source.Body || blockText != source.BlockText || excerpt != source.Excerpt {
		t.Fatalf("the publication changed the citation's stored text: body=%q block=%q excerpt=%q", body, blockText, excerpt)
	}
	if refSeq != event || blockSeq != event {
		t.Fatalf("the citation's publication position is refs=%d block_refs=%d, want its own event %d", refSeq, blockSeq, event)
	}
	requestRoleJSON(t, output, "reference-state-after.json", requestRoleReferenceSnapshot(t, database, source))
	requestRoleJSON(t, output, "reference-census-after.json", requestRoleReferenceCensus(t, database, source.Target))
	countsAfter := requestRoleReferenceCounts(t, database)
	for _, table := range requestRoleCorpusTables {
		if countsAfter[table] != countsBefore[table] {
			t.Fatalf("the citation publication changed the %s row count: before=%d after=%d", table, countsBefore[table], countsAfter[table])
		}
	}
	if countsAfter["events"] != countsBefore["events"]+1 || countsAfter["post_body_history"] != countsBefore["post_body_history"]+1 {
		t.Fatalf("one disclosed publication must add one event and one kept body: before=%v after=%v", countsBefore, countsAfter)
	}
	after := map[string]any{}
	for _, reader := range readers {
		safe, err := reader.server.served.horizon().Await(testwait.Context(t))
		if err != nil || safe < event {
			t.Fatalf("%s must prove a safe horizon at or above the publication event: horizon=%d event=%d error=%v", reader.name, safe, event, err)
		}
		response := requestRoleReferenceHTTP(t, reader, http.MethodGet, row.target, nil)
		requestRoleWriteFile(t, output, "reference-after-"+reader.name+".json", response.Body.Bytes())
		if err := checkRequestRoleAnswer(row, response.Code, response.Body.Bytes(), expectations); err != nil {
			t.Fatalf("%s after publication: %v", reader.name, err)
		}
		answer := decodeBody[model.GraphReferences](t, response)
		found := 0
		for _, edge := range answer.Edges {
			if edge.Node.ID != source.NodeID {
				continue
			}
			found++
			if edge.Kind != "mentions" || edge.Direction != "in" || edge.Node.Kind != "block" ||
				edge.Node.BlockID != source.BlockID || edge.Node.Parent == nil ||
				edge.Node.Parent.Kind != "comment" || edge.Node.Parent.ID != source.ID ||
				edge.Node.Ref != "dispatch://"+source.Issue+"/comment/"+source.ID+"#b-"+source.BlockID ||
				edge.Excerpt == nil || edge.Excerpt.BlockID != source.BlockID || edge.Excerpt.Text != source.Excerpt ||
				edge.SourceSeq == nil || *edge.SourceSeq != event || *edge.SourceSeq > safe || !edge.CreatedAt.Equal(edgeAt) {
				t.Fatalf("%s returned the wrong citation or provenance: %+v", reader.name, edge)
			}
		}
		if found != 1 {
			t.Fatalf("%s returned %d edges of the published citation %s, want one: %s", reader.name, found, source.NodeID, response.Body.String())
		}
		at := requestRoleReferenceHTTP(t, reader, http.MethodGet,
			"/api/v1/references?to="+url.QueryEscape("dispatch://"+source.Target)+"&since="+fmt.Sprint(event), nil)
		requestRoleWriteFile(t, output, "reference-at-event-"+reader.name+".json", at.Body.Bytes())
		cursor := decodeBody[model.GraphReferences](t, at)
		if at.Code != http.StatusOK || cursor.Node.ID != source.Target || len(cursor.Edges) != 0 {
			t.Fatalf("%s read from the publication event answered %d edges, want none: status=%d body=%s",
				reader.name, len(cursor.Edges), at.Code, at.Body.String())
		}
		after[reader.name] = map[string]any{"status": response.Code, "target": row.target,
			"edges": len(answer.Edges), "published_edges_of_the_source": found,
			"proven_safe_horizon": safe, "source_event_id": event, "edges_above_its_own_event": len(cursor.Edges)}
		requestRoleJSON(t, output, "reference-after-"+reader.name+"-metadata.json", after[reader.name])
	}
	requestRoleJSON(t, output, "reference-publication.json", map[string]any{
		"source": source, "before": before, "after": after,
		"counts_before": countsBefore, "counts_after": countsAfter, "source_event_id": event,
		"setup": "one existing seeded citing comment, sent back with its own stored body through PATCH /api/v1/comments/{id} on the mounted " +
			store.RequestRole + " server as its seeded author, before either measured arm and outside every timed request",
		"writes":    "one comment.edited event, one post_body_history row keeping the identical replaced body, and the publication stamp of this comment's own mention rows",
		"preserved": "seed, profile, stages, source text, block text, excerpt, projects/issues/artifacts/artifact_versions/asks/comments/messages row counts, route query, cursor and direction",
	})
	return event
}
