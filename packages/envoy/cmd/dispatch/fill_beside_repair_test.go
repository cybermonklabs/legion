package main

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startNewVectorsFake answers another vector at every call, so a copy of an earlier vector shows.
func startNewVectorsFake(t *testing.T) *azureEmbeddingsFake {
	t.Helper()
	var calls atomic.Uint64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []string `json:"input"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			http.Error(w, `{"error":{"code":"BadRequest"}}`, http.StatusBadRequest)
			return
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		var answer struct {
			Data []item `json:"data"`
		}
		call := calls.Add(1)
		for index := range request.Input {
			random := rand.New(rand.NewPCG(call, uint64(index)))
			vector := make([]float32, embed.Dimension)
			for at := range vector {
				vector[at] = float32(random.NormFloat64() / 40)
			}
			answer.Data = append(answer.Data, item{index, vector})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	roots := filepath.Join(t.TempDir(), "azure-fake.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return &azureEmbeddingsFake{endpoint: server.URL + "/models", roots: roots}
}

// TestFillBesideRepairInRealServers restarts the fill and the repair in two real servers, with their own leases, loops
// and pacing, while API writes go on.
func TestFillBesideRepairInRealServers(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	env := startNewVectorsFake(t).settings("embed-x")
	env["DISPATCH_TEST_LEASE_INTERVAL"] = "2s"
	env["DISPATCH_MEANING_FILL_DUTY"] = "0.05"
	start := func(label string) *dispatchProcess {
		p := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{SigningKey: multiprocessSigningKey, Env: env})
		t.Cleanup(func() {
			if t.Failed() {
				output := p.Output.String()
				t.Logf("%s (%s):\n%s", dispatchOutputHeading, label, output[max(0, len(output)-20000):])
			}
		})
		p.waitHealthy(t)
		return p
	}
	exec := func(sql string, args ...any) int64 {
		t.Helper()
		tag, err := database.Pool.Exec(ctx, sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return tag.RowsAffected()
	}
	lines := func(sql string) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		read, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return read
	}
	differences := func() []string {
		return lines(`with source as materialized (
				select o.project_key, e.kind, e.id, o.owner_id, o.author_kind, e.model, e.embedding::halfvec(1536) as embedding
				from embeddings e cross join lateral meaning_vectors_owner(e.kind, e.id) o where e.embedding is not null and e.model is not null
			)
			select coalesce(s.kind, v.kind) || ': missing ' || count(*) filter (where v.id is null) || ', extra ' || count(*) filter (where s.id is null)
				|| ', other ' || count(*) filter (where s.id is not null and v.id is not null)
			from source s full join meaning_vectors v on v.project_key = s.project_key and v.kind = s.kind and v.id = s.id
			where v.id is null or s.id is null or (s.model, s.embedding, s.owner_id, s.author_kind) is distinct from (v.model, v.embedding, v.owner_id, v.author_kind)
			group by coalesce(s.kind, v.kind)`)
	}

	first := start("the server that wrote the texts")
	first.createProject(t, "BESD", "Beside")
	text := func(words string) string {
		var body strings.Builder
		for part := range 5 {
			fmt.Fprintf(&body, "## Part %d of %s\n\nThe text of part %d.\n\n", part, words, part)
		}
		return body.String()
	}
	issues := make([]string, 24)
	for at := range issues {
		issues[at], _ = first.createIssueIn(t, "BESD", fmt.Sprintf("Issue %d", at), text(fmt.Sprintf("issue %d", at)))
	}
	paragraphs := `(select string_agg('Paragraph ' || p || ' of ' || n || '. ' || repeat('The window holds this sentence of the text. ', 18), E'\n\n') from generate_series(1, 4) p)`
	exec(`insert into comments (issue_key, author, body) select $1, '{"kind":"user","id":"alice"}', `+paragraphs+` from generate_series(1, 300) n`, issues[0])
	exec(`insert into messages (issue_key, author, body) select $1, '{"kind":"user","id":"alice"}', `+paragraphs+` from generate_series(1, 300) n`, issues[1])
	exec(`insert into asks (issue_key, author, question, options) select $1, '{"kind":"session","id":"asker"}', `+paragraphs+`, '[{"label":"eu"}]' from generate_series(1, 300) n`, issues[2])
	until := func(what string, holds func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Minute); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if holds() {
				return
			}
		}
		t.Logf("TEST servers stuck: %v", lines(`select 'fill at ' || f.kind || ' ' || f.id || ' done ' || f.done || '; repair complete ' || (r.completed_at is not null) || ', owed ' || (select count(*) from embedding_window_membership_owed)
			|| '; windows before the fill ' || (select count(*) from embeddings e where (e.kind, e.id) <= (f.kind, f.id)) || ' of ' || (select count(*) from embeddings) from meaning_vectors_fill f, embedding_window_membership_repair r`))
		t.Logf("TEST servers stuck: %v", lines(`select kind || ' queued ' || count(*) || ' dead ' || count(*) filter (where dead) || ' attempts ' || max(attempt_count) from embedding_queue group by kind`))
		t.Fatalf("gave up waiting for %s", what)
	}
	waitFor := func(what, sql string, args ...any) {
		t.Helper()
		until(what, func() bool { return upkeepSQLBool(t, database, sql, args...) })
	}
	const (
		repaired = `select completed_at is not null from embedding_window_membership_repair where id`
		filled   = `select done from meaning_vectors_fill where singleton`
		settled  = `select not exists (select from embedding_queue) and not exists (select from embedding_window_membership_owed)
			and not exists (select from document_block_versions where version is null or windows_owed_at is not null)
			and not exists (select from comment_block_state where owed_at is not null or windows_owed_at is not null)
			and not exists (select from message_block_state where owed_at is not null or windows_owed_at is not null)
			and not exists (select from ask_block_state where owed_at is not null or windows_owed_at is not null)
			and not exists (select from search_upkeep_marks where source = any($1)) and not exists (select from doc_settlements_pending)`
	)
	waitFor("the first server to window and embed every text", settled, upkeep.OwnSources)
	waitFor("the first server's repair", repaired)
	waitFor("the first server's fill", filled)
	t.Logf("TEST servers fixture: %v; differences %v", lines(`select kind || ' windows ' || count(*) || ' owners ' || count(distinct split_part(id, '#', 1)) from embeddings group by kind order by 1`), differences())
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")

	for round := range 3 {
		exec(`update embeddings set covers = array['obsolete'] where kind <> 'issue' and hashtext(split_part(id, '#', 1)) % 2 = 0`)
		const everyTwentieth = ` and abs(hashtext(split_part(id, '#', 1))) % 20 = `
		const isFirst = ` and id = (select min(f.id) from embeddings f where f.kind = e.kind and split_part(f.id, '#', 1) = split_part(e.id, '#', 1))`
		planted := exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select kind, split_part(id, '#', 1) || '#planted', 'planted', 'planted', 'planted', model, embedding, now(), array['obsolete'], project_key from embeddings e where kind <> 'issue'` + everyTwentieth + `1` + isFirst)
		deleted := exec(`delete from embeddings e where kind <> 'issue'` + everyTwentieth + `3` + isFirst)
		changed := exec(`update embeddings e set text_snapshot = 'planted text', content_hash = 'planted', embedded_hash = 'planted' where kind <> 'issue'` + everyTwentieth + `5` + isFirst)
		exec(`truncate meaning_vectors`)
		exec(`truncate meaning_vectors_repeat_queue`)
		exec(`update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false`)
		restartWindowMembershipRepair(ctx, t, database)
		deadlocks := func() (n int64) {
			if err := database.Pool.QueryRow(ctx, `select deadlocks from pg_stat_database where datname = current_database()`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		before := deadlocks()

		servers := []*dispatchProcess{start("server A"), start("server B")}
		began := time.Now()
		var filledAt, repairedAt time.Duration
		writes, refusedWrites, samples, together := 0, 0, 0, 0
		places := map[string]bool{}
		until("the fill and the repair to end", func() bool {
			if filledAt == 0 && upkeepSQLBool(t, database, filled) {
				filledAt = time.Since(began)
			}
			if repairedAt == 0 && upkeepSQLBool(t, database, repaired) {
				repairedAt = time.Since(began)
			}
			if filledAt > 0 && repairedAt > 0 {
				return true
			}
			samples++
			var place string
			var going bool
			if err := database.Pool.QueryRow(ctx, `select f.kind || f.id, f.kind <> '' and not f.done and r.completed_at is null and exists (select from embedding_window_membership_owed)
			from meaning_vectors_fill f, embedding_window_membership_repair r`).Scan(&place, &going); err != nil {
				t.Fatal(err)
			}
			if going {
				together++
				places[place] = true
			}
			if samples%6 != 0 || writes >= 400 {
				return false
			}
			body, _ := json.Marshal(map[string]string{"body": fmt.Sprintf("The body of write %d.", writes)})
			if answer, err := servers[writes%2].trySend(http.MethodPost, "/api/v1/issues/"+issues[3+writes%20]+"/comments", string(body), asUser(dispatchTestLogin)); err != nil || answer.status >= 300 {
				refusedWrites++
				if refusedWrites < 4 {
					t.Logf("TEST servers: a write answered %d %.300s, %v", answer.status, answer.body, err)
				}
			}
			writes++
			upkeepRequire(t, touchItem(t, database, writes))
			return false
		})
		atEnd := differences()
		waitFor("the servers to empty their queues", settled, upkeep.OwnSources)
		waitFor("the owners' repairs to end", `select not exists (select from meaning_vectors_owner_repairs)`)
		after := differences()
		left := lines(`select kind || ' ' || count(*) from embeddings where covers = array['obsolete'] or id like '%#planted' or content_hash = 'planted' group by kind`)
		time.Sleep(1500 * time.Millisecond)
		seen := map[string]int{}
		watched := regexp.MustCompile(`"message":"(dispatch: (?:meaning vector fill|window membership)[^"]*)"|(40P01|55P03|deadlock)`)
		for _, server := range servers {
			for _, found := range watched.FindAllStringSubmatch(server.Output.String(), -1) {
				seen[found[1]+found[2]]++
			}
		}
		for _, server := range servers {
			for _, line := range strings.Split(server.Output.String(), "\n") {
				if strings.Contains(line, "dispatch: meaning vector fill") || strings.Contains(line, "left an owner owed") {
					t.Logf("TEST servers log round %d: %.400s", round, line[max(0, strings.Index(line, `"time"`)):])
				}
			}
		}
		t.Logf("TEST servers round %d: both under way in %d of %d samples, with the fill at %d places; %d windows to remove, %d to add, %d with another text; the fill ended after %s, the repair after %s; %d API writes (%d refused); at the end of both %v; after the queues %v; planted windows left %v; deadlocks %d; log lines %v",
			round, together, samples, len(places), planted, deleted, changed, filledAt.Round(time.Millisecond), repairedAt.Round(time.Millisecond), writes, refusedWrites, atEnd, after, left, deadlocks()-before, seen)
		if len(atEnd)+len(after)+len(left) != 0 || deadlocks() != before || slices.Contains([]int64{planted, deleted, changed}, 0) || together == 0 {
			t.Error("the fill beside the repair left differences, deadlocks, no planted change or no time together")
		}
		for _, server := range servers {
			server.Terminate(t)
			server.WaitExit(t, "SIGTERM")
		}
	}
}

// touchItem gives one comment, message or ask another text, as a save of it does under its issue's lock.
func touchItem(t *testing.T, database *store.Store, at int) error {
	t.Helper()
	item := []struct{ table, column string }{{"comments", "body"}, {"messages", "body"}, {"asks", "question"}}[at%3]
	return pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		var id, issue string
		if err := tx.QueryRow(t.Context(), `select id::text, issue_key from `+item.table+` where issue_key is not null order by md5(id::text || $1::text) limit 1`, fmt.Sprint(at)).Scan(&id, &issue); err != nil {
			return err
		}
		if err := store.LockOwner(t.Context(), tx, store.IssueOwner(issue)); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update `+item.table+` set `+item.column+` = $2 where id = $1::uuid`, id, strings.Repeat(fmt.Sprintf("Another text %d. ", at), 90))
		return err
	})
}
